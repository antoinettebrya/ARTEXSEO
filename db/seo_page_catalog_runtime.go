package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/searchsync"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

type SEOPageCatalogRequest struct {
	Site string
	Kind string
}

type SEOPageCatalogPlan struct {
	Kind           string                      `json:"kind"`
	Cycle          int64                       `json:"cycle"`
	Cursor         wordpress.InventoryCursor   `json:"cursor"`
	Limit          int                         `json:"limit"`
	Assets         []SEOPageAsset              `json:"assets,omitempty"`
	Settings       SEOPageOperationSettings    `json:"settings"`
	TemplatePolicy *SEOTemplateDiscoveryPolicy `json:"template_policy,omitempty"`
	TemplateRoutes []string                    `json:"template_routes,omitempty"`
}

type SEOPageCatalogWork struct {
	Plan       SEOPageCatalogPlan
	Connection SEOBridgeConnection
	Result     json.RawMessage
}

type SEOPageCheckResult struct {
	Asset             SEOPageAsset
	Status            string
	Reason            string
	Public            wordpress.PublicPage
	Original          *SEOOriginalContent
	Reasons           []string
	BodyLinks         []string
	CapabilityVersion string
}

const dueSEOPageCatalog = `WITH due AS (
 SELECT s.id AS site,c.id AS connection,
        CASE WHEN c.revision IS DISTINCT FROM cycle.connection_revision THEN '-infinity'::timestamptz
          ELSE cycle.next_at END AS inventory_due, checked.due AS check_due
 FROM seo.sites s JOIN seo.cms_connections c ON c.site_id=s.id AND c.is_current AND c.status='verified' AND c.bridge_v2
 JOIN LATERAL (SELECT * FROM seo.page_operation_policies WHERE site_id=s.id ORDER BY revision DESC LIMIT 1) p ON true
 JOIN seo.site_memberships m ON (m.site_id,m.account_id,m.revision)=(s.id,p.actor_id,p.membership_revision)
    AND m.revoked_at IS NULL AND m.role='site_owner'
 JOIN seo.accounts a ON (a.id,a.status)=(m.account_id,'active')
 LEFT JOIN seo.page_catalog_cycles cycle ON (cycle.site_id,cycle.connection_id)=(s.id,c.id)
 LEFT JOIN LATERAL (
  SELECT min(next_due_at) AS due FROM seo.page_assets x WHERE (x.site_id,x.connection_id)=(s.id,c.id)
  AND asset_state='published' AND cycle.connection_revision=c.revision
 ) checked ON true
 WHERE s.status='active' AND p.settings->>'enabled'='true'
 AND NOT EXISTS(SELECT 1 FROM seo.tasks t WHERE t.site_id=s.id AND t.state IN ('queued','running'))
)`

func (d *DB) DueSEOPageCatalog(ctx context.Context) ([]SEOPageCatalogRequest, error) {
	rows, err := d.QueryContext(ctx, dueSEOPageCatalog+`
SELECT due.site, CASE WHEN due.inventory_due<=clock_timestamp() AND
(due.check_due IS NULL OR due.check_due>clock_timestamp() OR last.kind IS DISTINCT FROM 'inventory') THEN 'inventory' ELSE 'check' END
FROM due LEFT JOIN LATERAL (
 SELECT kind FROM seo.page_catalog_runs WHERE site_id=due.site AND kind<>'template' ORDER BY created_at DESC LIMIT 1
) last ON true
WHERE inventory_due<=clock_timestamp() OR check_due<=clock_timestamp()
ORDER BY LEAST(inventory_due,check_due),due.site LIMIT 12`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOPageCatalogRequest
	for rows.Next() {
		var x SEOPageCatalogRequest
		if err := rows.Scan(&x.Site, &x.Kind); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (d *DB) CreateSEOPageCatalogTask(ctx context.Context, request SEOPageCatalogRequest) (*Task, error) {
	if request.Kind != "inventory" && request.Kind != "check" && request.Kind != "template" {
		return nil, ErrSEOTaskInput
	}
	task := SEOTaskRequest{SiteID: request.Site, Kind: SEOWorkflowKind, Goal: "按站点策略采集页面资产和更新证据", Paths: []string{"/"}}
	_, shared, err := d.createSEOSharedTask(ctx, task, "page-catalog-"+uuid.NewString(), "", "", nil, nil, nil, nil, &request, nil)
	return shared, err
}

func (x *SEOBridgeTx) prepareSEOPageCatalog(req *SEOPageCatalogRequest) (SEOPageCatalogWork, int, error) {
	var work SEOPageCatalogWork
	if req.Kind == "template" {
		return x.prepareSEOTemplateCatalog()
	}
	p, err := readSEOPagePolicy(x.ctx, x.q, x.Site.ID)
	if err != nil {
		return work, 0, err
	}
	if err := requireSEOPagePolicyOwner(x.ctx, x.q, p); err != nil {
		return work, 0, err
	}
	c, err := x.Connection("")
	if err != nil {
		return work, 0, err
	}
	if c.Status != "verified" || !c.Version2 || c.Origin != x.Site.Origin {
		return work, 0, ErrSEOBridgeState
	}
	work.Connection = c
	plan := SEOPageCatalogPlan{Kind: req.Kind, Settings: p.Settings}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.page_catalog_cycles(site_id,connection_id,connection_revision)
VALUES($1,$2,$3) ON CONFLICT(site_id,connection_id) DO UPDATE SET
 connection_revision=EXCLUDED.connection_revision,cycle=seo.page_catalog_cycles.cycle+1,
 cursor=NULL,scanned=0,next_at=clock_timestamp(),watermark='',failure=''
WHERE seo.page_catalog_cycles.connection_revision<>EXCLUDED.connection_revision`, c.Site, c.ID, c.Revision)
	if err != nil {
		return work, 0, err
	}
	var current []byte
	var next time.Time
	var full *time.Time
	var watermark string
	err = x.q.QueryRowContext(x.ctx, `SELECT cycle,cursor,next_at,last_full_at,watermark
FROM seo.page_catalog_cycles WHERE (site_id,connection_id)=($1,$2)`, c.Site, c.ID).
		Scan(&plan.Cycle, &current, &next, &full, &watermark)
	if err != nil {
		return work, 0, err
	}
	now, err := x.Clock()
	if err != nil {
		return work, 0, err
	}
	switch req.Kind {
	case "inventory":
		if next.After(now) {
			return work, 0, ErrSEOTaskInactive
		}
		plan.Limit = p.Settings.InventoryBatch
		if len(current) > 0 {
			if err := json.Unmarshal(current, &plan.Cursor); err != nil {
				return work, 0, err
			}
		} else if full != nil && now.Sub(*full) < 7*24*time.Hour {
			plan.Cursor.ModifiedSince = watermark
		}
	case "check":
		plan.Limit = p.Settings.CheckBatch
		rows, err := x.q.QueryContext(x.ctx, `SELECT `+seoPageAssetColumns+`
FROM seo.page_assets p WHERE (site_id,connection_id)=($1,$2) AND asset_state='published'
AND next_due_at<=clock_timestamp() ORDER BY next_due_at,object_id LIMIT $3`, c.Site, c.ID, plan.Limit)
		if err != nil {
			return work, 0, err
		}
		defer rows.Close()
		for rows.Next() {
			var asset SEOPageAsset
			if err := rows.Scan(asset.scanTargets()...); err != nil {
				return work, 0, err
			}
			plan.Assets = append(plan.Assets, asset)
		}
		if err := rows.Err(); err != nil {
			return work, 0, err
		}
		if len(plan.Assets) == 0 {
			return work, 0, ErrSEOTaskInactive
		}
	default:
		return work, 0, ErrSEOTaskInput
	}
	work.Plan = plan
	return work, p.Revision, nil
}

func (x *SEOBridgeTx) saveSEOPageCatalogRun(task string, work SEOPageCatalogWork, revision int) error {
	raw, err := json.Marshal(work.Plan)
	if err != nil {
		return err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.page_catalog_runs
(site_id,task_id,connection_id,connection_revision,policy_revision,kind,plan,template_policy_revision)
VALUES ($1,$2,$3,$4,CASE WHEN $6='template' THEN NULL ELSE $5::integer END,$6,$7,CASE WHEN $6='template' THEN $5::integer ELSE NULL END)`,
		x.Site.ID, task, work.Connection.ID, work.Connection.Revision, revision, work.Plan.Kind, raw)
	return err
}

func (x *SEOBridgeTx) readSEOPageCatalogWork(task string) (SEOPageCatalogWork, error) {
	var work SEOPageCatalogWork
	var raw, result []byte
	var connection string
	var revision, policy int
	err := x.q.QueryRowContext(x.ctx, `SELECT connection_id,connection_revision,COALESCE(policy_revision,template_policy_revision),plan,result
FROM seo.page_catalog_runs WHERE (site_id,task_id)=($1,$2) FOR UPDATE`, x.Site.ID, task).
		Scan(&connection, &revision, &policy, &raw, &result)
	if err != nil {
		return work, err
	}
	if len(result) > 0 {
		work.Result = result
		return work, nil
	}
	if err := json.Unmarshal(raw, &work.Plan); err != nil {
		return work, err
	}
	if err := x.requireSEOPageCatalogPolicy(work.Plan.Kind, policy); err != nil {
		return work, err
	}
	c, err := x.Connection("")
	if err != nil {
		return work, err
	}
	if x.Site.Status != "active" || c.ID != connection || c.Revision != revision || c.Status != "verified" ||
		!c.Version2 || c.Origin != x.Site.Origin {
		return work, ErrSEOBridgeState
	}
	work.Connection = c
	return work, nil
}

func (x *SEOBridgeTx) requireSEOPageCatalogPolicy(kind string, revision int) error {
	if kind == "template" {
		p, err := readSEOTemplatePolicy(x.ctx, x.q, x.Site.ID)
		if err != nil {
			return err
		}
		if p == nil || p.Revision != revision {
			return ErrSEOReleaseAuthority
		}
		return requireSEOTemplatePolicyOwner(x.ctx, x.q, p)
	}
	p, err := readSEOPagePolicy(x.ctx, x.q, x.Site.ID)
	if err != nil {
		return err
	}
	if p == nil || p.Revision != revision {
		return ErrSEOReleaseAuthority
	}
	return requireSEOPagePolicyOwner(x.ctx, x.q, p)
}

func (d *DB) BeginSEOPageCatalog(ctx context.Context, shared, intent int64, token string) (SEOPageCatalogWork, error) {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOPageCatalogStage)
	if err != nil {
		return SEOPageCatalogWork{}, err
	}
	defer tx.Close()
	work, err := tx.readSEOPageCatalogWork(task.task)
	if err != nil {
		return work, err
	}
	return work, tx.Commit()
}

func (d *DB) FinishSEOPageCatalog(ctx context.Context, shared, intent int64, token string,
	page wordpress.InventoryPage, checks []SEOPageCheckResult, failure string) (json.RawMessage, error) {
	return d.finishSEOPageCatalog(ctx, shared, intent, token, page, checks, nil, failure)
}

func (d *DB) FinishSEOTemplateCatalog(ctx context.Context, shared, intent int64, token string,
	observations []SEOTemplateObservation) (json.RawMessage, error) {
	return d.finishSEOPageCatalog(ctx, shared, intent, token, wordpress.InventoryPage{}, nil, observations, "")
}

func (d *DB) finishSEOPageCatalog(ctx context.Context, shared, intent int64, token string,
	page wordpress.InventoryPage, checks []SEOPageCheckResult, observations []SEOTemplateObservation, failure string) (json.RawMessage, error) {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOPageCatalogStage)
	if err != nil {
		return nil, err
	}
	defer tx.Close()
	work, err := tx.readSEOPageCatalogWork(task.task)
	if err != nil {
		return nil, err
	}
	if len(work.Result) > 0 {
		return work.Result, tx.Commit()
	}
	summary := map[string]any{"kind": work.Plan.Kind, "cycle": work.Plan.Cycle, "reason": failure, "status": "recorded"}
	if failure != "" {
		summary["status"] = "waiting_evidence"
	}
	switch work.Plan.Kind {
	case "inventory":
		if err := tx.finishSEOPageInventory(work, page, failure); err != nil {
			return nil, err
		}
		summary["count"], summary["pagination_complete"] = len(page.Items), page.Complete && failure == ""
	case "check":
		checked := make(map[string]int)
		if failure != "" {
			checks = make([]SEOPageCheckResult, 0, len(work.Plan.Assets))
			for _, asset := range work.Plan.Assets {
				checks = append(checks, SEOPageCheckResult{Asset: asset, Status: "waiting_evidence", Reason: failure})
			}
		}
		if len(checks) != len(work.Plan.Assets) {
			return nil, ErrSEOTaskInput
		}
		for i, result := range checks {
			asset := work.Plan.Assets[i]
			if asset.Kind != result.Asset.Kind || asset.ID != result.Asset.ID || asset.Version != result.Asset.Version {
				return nil, ErrSEOTaskInput
			}
			status, err := tx.finishSEOPageCheck(task.task, work, asset, result)
			if err != nil {
				return nil, err
			}
			checked[status]++
		}
		summary["checks"] = checked
		paths := make([]map[string]string, 0, len(checks))
		for _, result := range checks {
			paths = append(paths, map[string]string{"path": result.Asset.Path, "status": result.Status, "reason": result.Reason})
		}
		summary["checked_pages"] = paths
	case "template":
		if err := tx.finishSEOTemplateCatalog(task.task, work, observations); err != nil {
			return nil, err
		}
		summary["count"] = len(observations)
		summary["templates"] = observations
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return nil, err
	}
	if _, err := tx.q.ExecContext(ctx, `UPDATE seo.page_catalog_runs SET result=$3 WHERE (site_id,task_id)=($1,$2)`,
		task.site, task.task, raw); err != nil {
		return nil, err
	}
	return raw, tx.Commit()
}

func (x *SEOBridgeTx) finishSEOPageInventory(work SEOPageCatalogWork, page wordpress.InventoryPage, failure string) error {
	c, plan := work.Connection, work.Plan
	if failure != "" {
		_, err := x.q.ExecContext(x.ctx, `UPDATE seo.page_catalog_cycles SET failure=$3,next_at=clock_timestamp()+interval '15 minutes'
WHERE (site_id,connection_id)=($1,$2)`, c.Site, c.ID, failure)
		return err
	}
	for _, item := range page.Items {
		modified, err := time.Parse(time.RFC3339, item.Modified)
		if err != nil {
			return err
		}
		capability := item.Capability
		if item.Author == 0 {
			capability = "wordpress_author_unassigned"
		}
		managed := ""
		if capability == "managed_update" && plan.Settings.Allows(item.Kind, item.Path) {
			var created bool
			err = x.q.QueryRowContext(x.ctx, `SELECT EXISTS (
 SELECT 1 FROM seo.cms_object_versions v WHERE (v.site_id,v.connection_id,v.object_type,v.remote_object_id)=($1,$2,$3,$4)
 AND v.record ? 'topic_admission_id'
 UNION ALL
 SELECT 1 FROM seo.release_operations o JOIN seo.release_execution_events e
 ON (e.site_id,e.operation_id)=(o.site_id,o.id) AND e.event='verified'
 WHERE o.site_id=$1 AND o.connection_id=$2 AND $3='post' AND o.action='publish_owned_draft'
 AND o.target_path=$5 AND e.record#>>'{receipt,remote_object_id}'=$4::bigint::text
)`, c.Site, c.ID, item.Kind, item.ID, item.Path).Scan(&created)
			if err != nil {
				return err
			}
			if created && plan.Settings.IncludeSystem {
				managed = "system"
			} else if !created && plan.Settings.IncludeExisting {
				managed = "existing"
			}
		}
		if err := x.closeSEOPageSearchObservations("object_identity_changed",
			`o.connection_id=$3 AND ((o.object_type,o.object_id)=($4,$5) AND o.path<>$6
			 OR o.path=$6 AND (o.object_type,o.object_id)<>($4,$5))`, c.ID, item.Kind, item.ID, item.Path); err != nil {
			return err
		}
		_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.page_assets AS old
(site_id,connection_id,object_type,object_id,path,url,title,author_id,remote_modified_at,remote_version,
 content_format,capability,catalog_cycle,managed_source)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
ON CONFLICT(site_id,connection_id,object_type,object_id) DO UPDATE SET
path=EXCLUDED.path,url=EXCLUDED.url,title=EXCLUDED.title,author_id=EXCLUDED.author_id,
remote_modified_at=EXCLUDED.remote_modified_at,remote_version=EXCLUDED.remote_version,
content_format=EXCLUDED.content_format,capability=EXCLUDED.capability,catalog_cycle=EXCLUDED.catalog_cycle,
managed_source=EXCLUDED.managed_source,asset_state='published',
next_due_at=CASE WHEN (old.remote_version,old.path,old.managed_source,old.capability,old.asset_state) IS DISTINCT FROM
(EXCLUDED.remote_version,EXCLUDED.path,EXCLUDED.managed_source,EXCLUDED.capability,'published') THEN clock_timestamp() ELSE old.next_due_at END,
result=CASE WHEN (old.remote_version,old.path,old.managed_source,old.capability,old.asset_state) IS DISTINCT FROM
(EXCLUDED.remote_version,EXCLUDED.path,EXCLUDED.managed_source,EXCLUDED.capability,'published') THEN 'pending' ELSE old.result END`,
			c.Site, c.ID, item.Kind, item.ID, item.Path, item.URL, item.Title, item.Author, modified, item.Version,
			item.Format, capability, plan.Cycle, managed)
		if err != nil {
			return err
		}
	}
	if !page.Complete {
		cursor, err := json.Marshal(page.Next)
		if err != nil {
			return err
		}
		_, err = x.q.ExecContext(x.ctx, `UPDATE seo.page_catalog_cycles SET cursor=$3,next_at=clock_timestamp(),scanned=scanned+$4,failure=''
WHERE (site_id,connection_id)=($1,$2)`, c.Site, c.ID, cursor, len(page.Items))
		return err
	}
	if plan.Cursor.ModifiedSince == "" {
		// A result absent at the frozen watermark may have changed mid-scan.
		// Schedule a targeted check before marking it missing or redirected.
		_, err := x.q.ExecContext(x.ctx, `UPDATE seo.page_assets
SET next_due_at=clock_timestamp(),result='inventory_absent'
WHERE (site_id,connection_id)=($1,$2) AND catalog_cycle<$3 AND asset_state='published'`, c.Site, c.ID, plan.Cycle)
		if err != nil {
			return err
		}
	}
	_, err := x.q.ExecContext(x.ctx, `UPDATE seo.page_catalog_cycles SET cursor=NULL,cycle=cycle+1,
scanned=CASE WHEN $7 THEN scanned+$3 ELSE $3 END,last_completed_at=clock_timestamp(),
last_full_at=CASE WHEN $6 THEN clock_timestamp() ELSE last_full_at END,watermark=$4,
next_at=clock_timestamp()+make_interval(hours=>$5),failure=''
WHERE (site_id,connection_id)=($1,$2)`, c.Site, c.ID, len(page.Items), page.SnapshotAt, plan.Settings.InventoryHours,
		plan.Cursor.ModifiedSince == "", plan.Cursor.AfterID != 0)
	return err
}

func (x *SEOBridgeTx) finishSEOPageCheck(task string, work SEOPageCatalogWork, asset SEOPageAsset, result SEOPageCheckResult) (string, error) {
	c, settings := work.Connection, work.Plan.Settings
	now, err := x.Clock()
	if err != nil {
		return "", err
	}
	next := now.Add(time.Duration(settings.CheckHours) * time.Hour)
	if result.Status == "waiting_evidence" {
		next = now.Add(time.Hour)
	}
	status, state, reason := result.Status, asset.State, result.Reason
	if status == "missing" || status == "redirected" {
		state = status
		if err := x.closeSEOPageSearchObservations("object_identity_changed",
			`(o.connection_id,o.object_type,o.object_id)=($3,$4,$5)`, c.ID, asset.Kind, asset.ID); err != nil {
			return "", err
		}
	}
	if reason == "wordpress_object_version_changed" || reason == "wordpress_object_identity_changed" {
		_, err := x.q.ExecContext(x.ctx, `UPDATE seo.page_catalog_cycles
SET next_at=LEAST(next_at,clock_timestamp()+interval '10 seconds')
WHERE (site_id,connection_id)=($1,$2)`, c.Site, c.ID)
		if err != nil {
			return "", err
		}
	}
	evidence := map[string]any{"public_page": result.Public}
	var evidenceVersion string
	if result.Original != nil {
		var pageID string
		pageID, evidenceVersion, err = x.archiveWordPressPage(asset.Path, now, map[string]any{
			"final_url": asset.URL, "response_status": 200, "content": wordpressPageContent(result.Original),
			"signals":         map[string]any{"title": result.Original.Title, "description": seoPageTopicContext(result.Original)},
			"wordpress_asset": map[string]any{"id": asset.ID, "type": asset.Kind, "version": asset.Version, "author_id": asset.Author},
		})
		if err != nil {
			return "", err
		}
		evidence["page_id"] = pageID
	}
	if status == "checked" {
		status = "unchanged"
		reasons := slices.Clone(result.Reasons)
		topics, err := x.currentSEOPageTopicEvidence(asset, settings.EvidenceMaxHours)
		if err != nil {
			return "", err
		}
		if len(topics) > 0 {
			reasons = append(reasons, "topic_update_existing")
			evidence["topics"] = topics
		}
		gsc, err := x.currentSEOPageSearchEvidence(asset, settings.EvidenceMaxHours)
		if err != nil {
			return "", err
		}
		if len(gsc) > 0 {
			evidence["search_archives"] = gsc
		}
		declined, searchObservation, err := x.assessSEOPageSearch(work, asset, gsc)
		if err != nil {
			return "", err
		}
		if searchObservation != nil {
			evidence["search_observation"] = searchObservation
		}
		if declined {
			reasons = append(reasons, seoPageSearchDecline)
		}
		var missing []string
		if len(result.BodyLinks) > 0 {
			var missingJSON []byte
			err := x.q.QueryRowContext(x.ctx, `SELECT COALESCE(jsonb_agg(target.path ORDER BY target.path),'[]') FROM (SELECT DISTINCT p.path FROM seo.page_assets p
WHERE (p.site_id,p.connection_id)=($1,$2) AND p.path=ANY($3::text[]) AND p.asset_state='missing'
AND NOT EXISTS(SELECT 1 FROM seo.page_assets replacement
WHERE (replacement.site_id,replacement.connection_id,replacement.path)=(p.site_id,p.connection_id,p.path)
AND replacement.asset_state='published') ORDER BY p.path LIMIT 128) target`, c.Site, c.ID, result.BodyLinks).Scan(&missingJSON)
			if err != nil {
				return "", err
			}
			if err := json.Unmarshal(missingJSON, &missing); err != nil {
				return "", err
			}
			if len(missing) > 0 {
				reasons = append(reasons, wordpress.PageIssueLinkTarget)
				evidence["missing_internal_targets"] = missing
			}
		}
		slices.Sort(reasons)
		reasons = slices.Compact(reasons)
		opportunityID := "page-" + seoDigest([]byte(c.ID+":"+asset.Kind+":"+strconv.FormatInt(asset.ID, 10)))
		if len(reasons) > 0 {
			basis, err := x.pageAutomationBasis(work, asset, result.CapabilityVersion, reasons, missing, topics, gsc)
			if err != nil {
				return "", err
			}
			evidence["automation_basis"] = basis
			var attempted string
			err = x.q.QueryRowContext(x.ctx, `SELECT wait.reason FROM seo.optimization_opportunities i
JOIN seo.page_update_deferrals wait ON (wait.site_id,wait.connection_id,wait.object_type,wait.object_id,wait.opportunity_revision)=
(i.site_id,$3,$4,$5,i.revision)
WHERE (i.site_id,i.id)=($1,$2) AND i.record->>'automation_basis'=$6
 AND wait.reason IN ('page_issues_unresolved','no_optimization_needed','optimization_outcome_pending')`,
				c.Site, opportunityID, c.ID, asset.Kind, asset.ID, basis).Scan(&attempted)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", err
			}
			if attempted != "" {
				status, reason = "unchanged", attempted
				if attempted != "no_optimization_needed" {
					status = "issues_unresolved"
				}
			} else {
				status, reason = "opportunity", reasons[0]
				raw, err := json.Marshal(map[string]any{"path": asset.Path, "author_id": asset.Author, "title": asset.Title,
					"object_type": asset.Kind, "object_id": asset.ID, "connection_id": c.ID,
					"remote_version": asset.Version, "evidence_version": evidenceVersion, "reasons": reasons, "automation_basis": basis})
				if err != nil {
					return "", err
				}
				var revision int
				err = x.q.QueryRowContext(x.ctx, `INSERT INTO seo.optimization_opportunities AS current
(site_id,id,rule,state,revision,first_seen_at,record) VALUES($1,$2,'page','new',1,clock_timestamp(),$3)
ON CONFLICT(site_id,id) DO UPDATE SET state='new',revision=current.revision+1,record=EXCLUDED.record
RETURNING revision`, c.Site, opportunityID, raw).Scan(&revision)
				if err != nil {
					return "", err
				}
				_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.page_optimization_opportunities
(site_id,connection_id,object_type,object_id,revision,opportunity_id,remote_version,evidence_version,reasons)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
					c.Site, c.ID, asset.Kind, asset.ID, revision, opportunityID, asset.Version, evidenceVersion, reasons)
				if err != nil {
					return "", err
				}
			}
		} else {
			if searchObservation != nil && searchObservation.Status == "pending" {
				status, reason = "optimization_outcome_pending", "search_observation_waiting_window"
			}
			if _, err := x.q.ExecContext(x.ctx, `UPDATE seo.optimization_opportunities
SET state='dismissed' WHERE (site_id,id)=($1,$2) AND state='new'`, c.Site, opportunityID); err != nil {
				return "", err
			}
		}
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return "", err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.page_check_observations
(site_id,connection_id,object_type,object_id,task_id,remote_version,evidence_version,result,reason,evidence)
VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9,$10)`,
		c.Site, c.ID, asset.Kind, asset.ID, task, asset.Version, evidenceVersion, status, reason, raw)
	if err != nil {
		return "", err
	}
	_, err = x.q.ExecContext(x.ctx, `UPDATE seo.page_assets SET last_checked_at=$5,next_due_at=$6,evidence_version=COALESCE(NULLIF($7,''),evidence_version),
last_page_version=$10,result=$8,failure=$9,asset_state=$11
WHERE (site_id,connection_id,object_type,object_id)=($1,$2,$3,$4) AND remote_version=$10`,
		c.Site, c.ID, asset.Kind, asset.ID, now, next, evidenceVersion, status, reason, asset.Version, state)
	return status, err
}

func (x *SEOBridgeTx) pageAutomationBasis(work SEOPageCatalogWork, asset SEOPageAsset, capability string, reasons, missing []string,
	topics []SEOPageTopicEvidence, search []SEOPageSearchEvidence) (string, error) {
	var linkVersions []string
	if slices.Contains(reasons, wordpress.PageIssueLinkTarget) || slices.Contains(reasons, wordpress.PageIssueLinkDestination) {
		targets, err := selectSEOPageLinks(x.ctx, x.q, work.Connection.Site, work.Connection.ID, asset.Path, asset.Title, work.Plan.Settings.EvidenceMaxHours)
		if err != nil {
			return "", err
		}
		for _, target := range targets {
			linkVersions = append(linkVersions, target.Canonical+":"+target.Version)
		}
	}
	var searchBasis *string
	if slices.Contains(reasons, seoPageSearchDecline) {
		if comparison, comparable := seoPageSearchComparable(search); comparable {
			digest := comparison.basis()
			searchBasis = &digest
		}
	}
	data, err := json.Marshal(struct {
		Version, Capability            string
		ConnectionRevision             int
		Reasons, Missing, LinkVersions []string
		Topics                         []SEOPageTopicEvidence
		Search                         *string
		Fields                         []string
	}{asset.Version, capability, work.Connection.Revision, reasons, missing, linkVersions, topics, searchBasis, work.Plan.Settings.Fields})
	if err != nil {
		return "", err
	}
	return seoDigest(data), nil
}

func seoPageTopicContext(content *SEOOriginalContent) string {
	parts := make([]string, 0, 8)
	for _, block := range content.Blocks {
		text := strings.TrimSpace(block.Text)
		if text != "" {
			parts = append(parts, text)
		}
		if len(parts) >= 8 {
			break
		}
	}
	value := []rune(strings.Join(parts, " "))
	return string(value[:min(len(value), 360)])
}

type SEOPageTopicEvidence struct {
	ID       string `json:"topic_id"`
	Revision int    `json:"revision"`
	Keyword  string `json:"keyword"`
	Intent   string `json:"intent"`
}

func (x *SEOBridgeTx) currentSEOPageTopicEvidence(asset SEOPageAsset, freshness int) ([]SEOPageTopicEvidence, error) {
	policy, err := readSEOTopicGrowthPolicy(x.ctx, x.q, x.Site.ID)
	if err != nil || policy == nil || !policy.Settings.AutoDiscover {
		return nil, err
	}
	if err := requireTopicOwner(x.ctx, x.q, policy); err != nil {
		if errors.Is(err, ErrSEOTopicScope) {
			return nil, nil
		}
		return nil, err
	}
	rows, err := x.q.QueryContext(x.ctx, `SELECT v.topic_id,v.revision,v.record#>>'{candidate,keyword}',v.record#>>'{candidate,intent}'
FROM seo.topic_versions v JOIN seo.optimization_opportunities o ON (o.site_id,o.id,o.revision)=(v.site_id,v.topic_id,v.revision)
WHERE v.site_id=$1 AND o.state='new' AND v.policy_revision=$2 AND v.qa_outcome='approved'
AND v.recommendation='update_existing' AND v.record#>'{qa,coverage_paths}' ? $3
AND v.created_at>clock_timestamp()-make_interval(hours=>$4)
AND NOT EXISTS (
 SELECT 1 FROM seo.page_update_admissions d
 JOIN seo.release_operations op ON (op.site_id,op.task_id)=(d.site_id,d.task_id) AND op.action='update_published_post'
 JOIN seo.release_execution_events e ON (e.site_id,e.operation_id)=(op.site_id,op.id) AND e.event='verified'
 WHERE (d.site_id,d.connection_id,d.object_type,d.object_id)=(v.site_id,$5,$6,$7)
 AND d.record#>'{evidence,topics}' @> jsonb_build_array(jsonb_build_object('topic_id',v.topic_id,'revision',v.revision))
 AND NOT EXISTS (SELECT 1 FROM seo.release_execution_events restored
    WHERE (restored.site_id,restored.operation_id,restored.event)=(op.site_id,op.id,'restored'))
)
ORDER BY v.created_at DESC LIMIT 8`, x.Site.ID, policy.Revision, asset.Path, freshness, asset.Connection, asset.Kind, asset.ID)
	if err != nil {
		return nil, err
	}
	var candidates []SEOPageTopicEvidence
	for rows.Next() {
		var t SEOPageTopicEvidence
		if err := rows.Scan(&t.ID, &t.Revision, &t.Keyword, &t.Intent); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, t)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]SEOPageTopicEvidence, 0, len(candidates))
	for _, t := range candidates {
		if err := requireTopicEvidenceFresh(x.ctx, x.q, x.Site.ID, t.ID, t.Revision); err == nil {
			out = append(out, t)
		} else if !errors.Is(err, ErrSEOTopicEvidence) && !errors.Is(err, ErrSEOTopicScope) {
			return nil, err
		}
	}
	return out, nil
}

type SEOPageSearchEvidence struct {
	ID          string `json:"archive_id"`
	From        string `json:"start_date"`
	Through     string `json:"end_date"`
	Property    string `json:"property"`
	Clicks      int64  `json:"clicks"`
	Impressions int64  `json:"impressions"`
	Days        int    `json:"reported_url_days"`
}

func (x *SEOBridgeTx) currentSEOPageSearchEvidence(asset SEOPageAsset, freshness int) ([]SEOPageSearchEvidence, error) {
	source, err := readSearchSource(x.ctx, x.q, x.Site.ID, "gsc")
	if err != nil || source == nil || !source.Enabled {
		return nil, err
	}
	if err := searchSourceOwner(x.ctx, x.q, x.Site.ID, source); err != nil {
		if errors.Is(err, ErrSEOSearchAuthority) {
			return nil, nil
		}
		return nil, err
	}
	rows, err := x.q.QueryContext(x.ctx, `SELECT DISTINCT ON(window_end,window_start) id,window_start,window_end,version
FROM (
 SELECT a.id,a.captured_at,a.requested->>'start_date' window_start,a.requested->>'end_date' window_end,
  jsonb_build_object('complete',a.version->'complete','property',a.version->'property',
   'url_aggregation',a.version->'url_aggregation','coverage',a.version->'coverage',
   'url_rows',(SELECT jsonb_agg(r) FROM jsonb_array_elements(COALESCE(a.version->'url_rows','[]')) r WHERE r->>'page'=$5)) version
 FROM seo.search_archive_versions a
 WHERE a.site_id=$1 AND a.source='gsc' AND a.kind='search_analytics' AND a.status='ready' AND a.revision=$4
  AND a.captured_at>clock_timestamp()-make_interval(hours=>$2)
  AND (a.requested->'paths' ? $3 OR a.requested->>'site_research'='true')
  AND (a.requested->>'end_date')::date-(a.requested->>'start_date')::date=6
  AND a.version->>'complete'='true' AND COALESCE(a.version->>'first_incomplete_date','')=''
  AND a.version->>'property'=$6 AND a.version->>'url_aggregation'='byPage'
  AND EXISTS(SELECT 1 FROM jsonb_array_elements(COALESCE(a.version->'url_rows','[]')) r WHERE r->>'page'=$5)
) reports ORDER BY window_end DESC,window_start DESC,captured_at DESC LIMIT 12`,
		x.Site.ID, freshness, asset.Path, source.Revision, asset.URL, source.Settings.Property)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOPageSearchEvidence
	for rows.Next() {
		var e SEOPageSearchEvidence
		var raw []byte
		if err := rows.Scan(&e.ID, &e.From, &e.Through, &raw); err != nil {
			return nil, err
		}
		var data struct {
			searchsync.GSCResult
			Property string `json:"property"`
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, err
		}
		e.Property = data.Property
		days := make(map[string]bool)
		for _, row := range data.URLRows {
			if row.Page == asset.URL && row.Day >= e.From && row.Day <= e.Through {
				e.Clicks += row.Clicks
				e.Impressions += row.Impressions
				days[row.Day] = true
			}
		}
		e.Days = len(days)
		out = append(out, e)
	}
	return out, rows.Err()
}

func seoPageSearchDeclined(windows []SEOPageSearchEvidence) bool {
	p, ok := seoPageSearchComparable(windows)
	return ok && p.declined()
}
