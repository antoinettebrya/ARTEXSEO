package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

var ErrSEOPageUpdateStale = errors.New("page_update_needs_new_evidence")

type SEOPageUpdateRequest struct {
	Site, Connection, Kind string
	ObjectID               int64
	Path, Version          string
	OpportunityRevision    int
}

type SEOPageUpdateAdmission struct {
	ID                  string              `json:"admission_id"`
	Site                string              `json:"site_id"`
	Path                string              `json:"path"`
	Connection          string              `json:"connection_id"`
	ConnectionRevision  int                 `json:"connection_revision"`
	Remote              string              `json:"remote_identity"`
	Kind                string              `json:"object_type"`
	ObjectID            int64               `json:"object_id"`
	AuthorID            int64               `json:"author_id"`
	Version             string              `json:"remote_version"`
	OpportunityRevision int                 `json:"opportunity_revision"`
	PolicyRevision      int                 `json:"policy_revision"`
	EvidenceVersion     string              `json:"evidence_version"`
	Fields              []string            `json:"fields"`
	Reasons             []string            `json:"reasons"`
	Evidence            json.RawMessage     `json:"evidence"`
	LinkTargets         []SEOPageLinkTarget `json:"link_targets,omitempty"`
	MissingTargets      []string            `json:"missing_link_targets,omitempty"`
	QuotaDay            string              `json:"quota_day"`
	Timezone            string              `json:"timezone"`
}

const latestSEOPageOpportunity = `
JOIN LATERAL (SELECT o.revision,o.remote_version,o.evidence_version,o.reasons,o.created_at
 FROM seo.page_optimization_opportunities o
 WHERE (o.site_id,o.connection_id,o.object_type,o.object_id)=(a.site_id,a.connection_id,a.object_type,a.object_id)
 ORDER BY o.revision DESC LIMIT 1) o ON true`

func (d *DB) DueSEOPageUpdates(ctx context.Context) ([]SEOPageUpdateRequest, error) {
	rows, err := d.QueryContext(ctx, `WITH policy AS (
 SELECT DISTINCT ON (site_id) site_id,settings,actor_id,membership_revision
 FROM seo.page_operation_policies ORDER BY site_id,revision DESC
)
SELECT a.site_id,a.connection_id,a.object_type,a.object_id,a.path,a.remote_version,o.revision
FROM seo.page_assets a JOIN policy p ON p.site_id=a.site_id
JOIN seo.sites s ON s.id=a.site_id AND s.status='active'
JOIN seo.cms_connections c ON (c.site_id,c.id)=(a.site_id,a.connection_id) AND c.is_current AND c.status='verified'
JOIN seo.accounts u ON u.id=p.actor_id AND u.status='active'
JOIN seo.site_memberships m ON (m.site_id,m.account_id,m.revision)=(a.site_id,p.actor_id,p.membership_revision)
 AND m.role='site_owner' AND m.revoked_at IS NULL
`+latestSEOPageOpportunity+`
LEFT JOIN seo.page_update_deferrals wait
 ON (wait.site_id,wait.connection_id,wait.object_type,wait.object_id,wait.opportunity_revision)
  =(a.site_id,a.connection_id,a.object_type,a.object_id,o.revision)
WHERE p.settings->>'auto_update'='true' AND a.asset_state='published' AND a.result='opportunity'
 AND a.capability='managed_update' AND a.managed_source <> '' AND a.remote_version=o.remote_version
 AND a.evidence_version=o.evidence_version
 AND o.created_at>=clock_timestamp()-make_interval(hours=>(p.settings->>'evidence_max_age_hours')::int)
 AND COALESCE(wait.next_at,o.created_at)<=clock_timestamp()
 AND NOT EXISTS (SELECT 1 FROM seo.tasks t WHERE t.site_id=a.site_id AND t.state IN ('queued','running'))
 AND NOT EXISTS (SELECT 1 FROM seo.page_update_admissions d
  WHERE (d.site_id,d.connection_id,d.object_type,d.object_id,d.opportunity_revision)
    =(a.site_id,a.connection_id,a.object_type,a.object_id,o.revision))
ORDER BY o.created_at,a.site_id,a.object_id LIMIT 12`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOPageUpdateRequest
	for rows.Next() {
		var r SEOPageUpdateRequest
		if err := rows.Scan(&r.Site, &r.Connection, &r.Kind, &r.ObjectID, &r.Path, &r.Version, &r.OpportunityRevision); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) DeferSEOPageUpdate(ctx context.Context, r SEOPageUpdateRequest, reason string, next time.Time) error {
	_, err := d.ExecContext(ctx, `INSERT INTO seo.page_update_deferrals
(site_id,connection_id,object_type,object_id,opportunity_revision,reason,next_at)
VALUES($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT(site_id,connection_id,object_type,object_id,opportunity_revision)
DO UPDATE SET reason=excluded.reason,next_at=excluded.next_at,checked_at=clock_timestamp()`,
		r.Site, r.Connection, r.Kind, r.ObjectID, r.OpportunityRevision, reason, next)
	return err
}

func (d *DB) RecheckSEOPageUpdate(ctx context.Context, r SEOPageUpdateRequest, reason string) error {
	_, err := d.ExecContext(ctx, `UPDATE seo.page_assets a
SET next_due_at=clock_timestamp(),result='waiting_evidence',failure=$7
WHERE (site_id,connection_id,object_type,object_id,path,remote_version)=($1,$2,$3,$4,$5,$6)`,
		r.Site, r.Connection, r.Kind, r.ObjectID, r.Path, r.Version, reason)
	return err
}

func (d *DB) CreateSEOPageUpdateTask(ctx context.Context, r SEOPageUpdateRequest) (string, *Task, error) {
	if !wordpress.ValidID(r.Connection) || !wordpress.ValidManagedReleasePath(r.Kind, r.Path) || !wordpress.ValidHash(r.Version) ||
		r.ObjectID <= 0 || r.OpportunityRevision < 1 {
		return "", nil, ErrSEOTaskInput
	}
	key := fmt.Sprintf("page-update-%s-%s-%d-r%d", r.Connection, r.Kind, r.ObjectID, r.OpportunityRevision)
	zero := 0
	request := SEOTaskRequest{SiteID: r.Site, Kind: SEOWorkflowKind, Paths: []string{r.Path},
		Goal:    "依据已归档的检查证据复核目标页面并提出有价值的最小改动。保持未批准字段、作者与固定链接，独立审核并验证结果。",
		Content: &SEOContentRequest{Mode: "update", TargetPath: r.Path, ImageCount: &zero}}
	return d.createSEOSharedTask(ctx, request, key, "", "", nil, nil, nil, nil, nil, &r)
}

func (s SEOPageOperationSettings) allowsManagedSource(source string) bool {
	return source == "existing" && s.IncludeExisting || source == "system" && s.IncludeSystem
}

func prepareSEOPageUpdate(ctx context.Context, tx *sql.Tx, profile SEOSiteProfile, req SEOPageUpdateRequest) (*SEOPageUpdateAdmission, error) {
	p, err := readSEOPagePolicy(ctx, tx, req.Site)
	if err != nil {
		return nil, err
	}
	if p == nil || !p.Settings.AutoUpdate || !p.Settings.Allows(req.Kind, req.Path) {
		return nil, ErrSEOReleaseAuthority
	}
	if err := requireSEOPagePolicyOwner(ctx, tx, p); err != nil {
		return nil, err
	}
	r := &SEOPageUpdateAdmission{ID: uuid.NewString(), Site: req.Site, Path: req.Path, Kind: req.Kind, ObjectID: req.ObjectID,
		Connection: req.Connection, Version: req.Version, PolicyRevision: p.Revision, OpportunityRevision: req.OpportunityRevision,
		Fields: slices.Clone(p.Settings.Fields), Timezone: p.Settings.Timezone}
	var managed, title string
	var reasons []byte
	err = tx.QueryRowContext(ctx, `SELECT a.author_id,a.managed_source,c.revision,c.remote_identity,o.evidence_version,to_jsonb(o.reasons),
CASE WHEN 'search_clicks_declined'=ANY(o.reasons) THEN obs.evidence ELSE obs.evidence - 'search_archives' END,a.title
FROM seo.page_assets a
JOIN seo.cms_connections c ON (c.site_id,c.id)=(a.site_id,a.connection_id) AND c.is_current AND c.status='verified' AND c.bridge_v2
`+latestSEOPageOpportunity+`
JOIN seo.page_versions v ON (v.site_id,v.id)=(a.site_id,o.evidence_version)
JOIN seo.page_check_observations obs ON (obs.site_id,obs.connection_id,obs.object_type,obs.object_id,obs.evidence_version)
  =(a.site_id,a.connection_id,a.object_type,a.object_id,v.id) AND obs.result='opportunity'
WHERE (a.site_id,a.connection_id,a.object_type,a.object_id)=($1,$2,$3,$4)
 AND a.path=$5 AND a.remote_version=$6 AND a.asset_state='published' AND a.result='opportunity'
 AND a.capability='managed_update' AND c.canonical_origin=$9 AND a.url=$9||$5
 AND o.revision=$7 AND o.evidence_version=a.evidence_version AND o.remote_version=a.remote_version
 AND v.created_at BETWEEN statement_timestamp()-make_interval(hours=>$8) AND statement_timestamp()
 AND o.created_at>=statement_timestamp()-make_interval(hours=>$8)
 AND v.record#>>'{wordpress_asset,id}'=a.object_id::text
 AND v.record#>>'{wordpress_asset,type}'=a.object_type AND v.record#>>'{wordpress_asset,version}'=a.remote_version
 AND v.record#>>'{wordpress_asset,author_id}'=a.author_id::text
ORDER BY obs.observed_at DESC LIMIT 1 FOR UPDATE OF a`,
		req.Site, req.Connection, req.Kind, req.ObjectID, req.Path, req.Version, req.OpportunityRevision,
		p.Settings.EvidenceMaxHours, profile.Origin).Scan(&r.AuthorID, &managed, &r.ConnectionRevision, &r.Remote, &r.EvidenceVersion, &reasons, &r.Evidence, &title)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !p.Settings.allowsManagedSource(managed) {
		return nil, ErrSEOPageUpdateStale
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(reasons, &r.Reasons); err != nil {
		return nil, err
	}
	if err := requireSEOPageUpdateEvidence(ctx, tx, r, p); err != nil {
		return nil, err
	}
	var observation struct {
		Missing       []string `json:"missing_internal_targets"`
		LegacyMissing string   `json:"missing_internal_target"`
	}
	if err := json.Unmarshal(r.Evidence, &observation); err != nil {
		return nil, err
	}
	r.MissingTargets = observation.Missing
	if len(r.MissingTargets) == 0 && observation.LegacyMissing != "" {
		r.MissingTargets = []string{observation.LegacyMissing}
	}
	r.LinkTargets, err = selectSEOPageLinks(ctx, tx, r.Site, r.Connection, r.Path, title, p.Settings.EvidenceMaxHours)
	if err != nil {
		return nil, err
	}
	var used int
	var reset time.Time
	err = tx.QueryRowContext(ctx, `SELECT (statement_timestamp() AT TIME ZONE $2)::date::text,
count(*) FILTER (WHERE created_at >= (date_trunc('day',statement_timestamp() AT TIME ZONE $2) AT TIME ZONE $2)),
((date_trunc('day',statement_timestamp() AT TIME ZONE $2)+interval '1 day') AT TIME ZONE $2)
FROM seo.page_update_admissions WHERE site_id=$1`, req.Site, r.Timezone).Scan(&r.QuotaDay, &used, &reset)
	if err != nil {
		return nil, err
	}
	if used >= p.Settings.DailyUpdates {
		return nil, &SEOProposalQuotaError{ResetAt: reset}
	}
	return r, nil
}

func saveSEOPageUpdate(ctx context.Context, tx *sql.Tx, task string, r *SEOPageUpdateAdmission) error {
	if r == nil {
		return nil
	}
	record, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.page_update_admissions
(site_id,id,task_id,policy_revision,connection_id,connection_revision,object_type,object_id,opportunity_revision,quota_day,timezone,record)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, r.Site, r.ID, task, r.PolicyRevision, r.Connection, r.ConnectionRevision,
		r.Kind, r.ObjectID, r.OpportunityRevision, r.QuotaDay, r.Timezone, record)
	if err != nil {
		return err
	}
	return setSEOPageOpportunityState(ctx, tx, r.Site, r.ID, "planned")
}

func setSEOPageOpportunityState(ctx context.Context, tx *sql.Tx, site, admission, state string) error {
	_, err := tx.ExecContext(ctx, `UPDATE seo.optimization_opportunities i SET state=$3
FROM seo.page_update_admissions d
JOIN seo.page_optimization_opportunities o
 ON (o.site_id,o.connection_id,o.object_type,o.object_id,o.revision)=
    (d.site_id,d.connection_id,d.object_type,d.object_id,d.opportunity_revision)
WHERE (d.site_id,d.id)=($1,$2) AND (i.site_id,i.id)=(o.site_id,o.opportunity_id)
 AND i.rule='page' AND i.revision=o.revision AND i.state<>'dismissed'`, site, admission, state)
	return err
}

func requireSEOPageUpdateAuthority(ctx context.Context, tx *sql.Tx, run *SEOContentRun) error {
	r := run.PageUpdate
	if r == nil || r.Site != run.SiteID || r.Path != run.TargetPath || run.Mode != "update" || r.EvidenceVersion != run.PageVersion {
		return ErrSEOReleaseAuthority
	}
	p, err := readSEOPagePolicy(ctx, tx, run.SiteID)
	if err != nil {
		return err
	}
	if p == nil || !p.Settings.AutoUpdate || p.Revision != r.PolicyRevision || !p.Settings.Allows(r.Kind, r.Path) ||
		!slices.Equal(p.Settings.Fields, r.Fields) {
		return ErrSEOReleaseAuthority
	}
	if err := requireSEOPagePolicyOwner(ctx, tx, p); err != nil {
		return err
	}
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var source string
	err = tx.QueryRowContext(ctx, `SELECT a.managed_source FROM seo.page_update_admissions d
JOIN seo.page_assets a ON (a.site_id,a.connection_id,a.object_type,a.object_id)=(d.site_id,d.connection_id,d.object_type,d.object_id)
JOIN seo.cms_connections c ON (c.site_id,c.id,c.revision)=(d.site_id,d.connection_id,d.connection_revision)
WHERE (d.site_id,d.id,d.task_id,d.policy_revision)=($1,$2,$3,$4)
 AND (a.connection_id,a.object_type,a.object_id,a.path,a.author_id,a.url)=($5,$6,$7,$8,$9,$10)
 AND c.remote_identity=$11 AND c.is_current AND c.status='verified' AND a.asset_state='published' AND a.capability='managed_update'
 AND d.record=$12::jsonb FOR SHARE OF a,c`,
		r.Site, r.ID, run.TaskID, r.PolicyRevision, r.Connection, r.Kind, r.ObjectID, r.Path, r.AuthorID, run.TargetURL,
		r.Remote, body).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !p.Settings.allowsManagedSource(source) {
		return ErrSEOReleaseAuthority
	}
	if err != nil {
		return err
	}
	return requireSEOPageUpdateEvidence(ctx, tx, r, p)
}
