package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

const SEOPageCatalogStage = "page_catalog"

type SEOPageOperationSettings struct {
	Enabled          bool     `json:"enabled"`
	IncludeExisting  bool     `json:"include_existing"`
	IncludeSystem    bool     `json:"include_system"`
	AutoUpdate       bool     `json:"auto_update"`
	Types            []string `json:"object_types"`
	Prefixes         []string `json:"directory_prefixes"`
	Fields           []string `json:"fields"`
	InventoryHours   int      `json:"inventory_hours"`
	InventoryBatch   int      `json:"inventory_batch"`
	CheckHours       int      `json:"check_hours"`
	CheckBatch       int      `json:"check_batch"`
	DailyUpdates     int      `json:"daily_updates"`
	EvidenceMaxHours int      `json:"evidence_max_age_hours"`
	Timezone         string   `json:"timezone"`
}

type SEOPageOperationPolicy struct {
	Site               string                   `json:"site_id"`
	Revision           int                      `json:"revision"`
	Owner              string                   `json:"actor_id"`
	MembershipRevision int                      `json:"membership_revision"`
	Settings           SEOPageOperationSettings `json:"settings"`
}

type SEOPageOperationChange struct {
	Revision int                      `json:"expected_revision"`
	Settings SEOPageOperationSettings `json:"settings"`
}

func (s SEOPageOperationSettings) Allows(kind, path string) bool {
	if !s.Enabled || !slices.Contains(s.Types, kind) || !validSEOPaths([]string{path}) {
		return false
	}
	for _, prefix := range s.Prefixes {
		if prefix == "/" || path == strings.TrimSuffix(prefix, "/") || strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func (s SEOPageOperationSettings) valid() bool {
	if !s.Enabled {
		return !s.AutoUpdate
	}
	if !validSEOPathList(s.Prefixes, 32) || len(s.Prefixes) == 0 || len(s.Types) == 0 || len(s.Types) > 2 ||
		len(s.Fields) > 2 || s.InventoryHours < 1 || s.InventoryHours > 168 || s.InventoryBatch < 1 || s.InventoryBatch > 50 ||
		s.CheckHours < 1 || s.CheckHours > 720 || s.CheckBatch < 1 || s.CheckBatch > seoMaxTaskPaths ||
		s.EvidenceMaxHours < 1 || s.EvidenceMaxHours > 720 || s.DailyUpdates < 0 || s.DailyUpdates > 60 ||
		s.AutoUpdate && (!s.IncludeExisting && !s.IncludeSystem || s.DailyUpdates == 0 || len(s.Fields) == 0) ||
		s.Timezone == "" || s.Timezone == "Local" || len(s.Timezone) > 64 {
		return false
	}
	for i, kind := range s.Types {
		if kind != "post" && kind != "page" || slices.Contains(s.Types[:i], kind) {
			return false
		}
	}
	for i, field := range s.Fields {
		if field != "body" && field != "title" || slices.Contains(s.Fields[:i], field) {
			return false
		}
	}
	for _, prefix := range s.Prefixes {
		if !strings.HasSuffix(prefix, "/") {
			return false
		}
	}
	_, err := time.LoadLocation(s.Timezone)
	return err == nil
}

func readSEOPagePolicy(ctx context.Context, q seoReadRow, site string) (*SEOPageOperationPolicy, error) {
	p := SEOPageOperationPolicy{Site: site}
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT revision,actor_id,membership_revision,settings
FROM seo.page_operation_policies WHERE site_id=$1 ORDER BY revision DESC LIMIT 1`, site).
		Scan(&p.Revision, &p.Owner, &p.MembershipRevision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, json.Unmarshal(raw, &p.Settings)
}

func requireSEOPagePolicyOwner(ctx context.Context, q seoReadRow, p *SEOPageOperationPolicy) error {
	if p == nil || !p.Settings.Enabled {
		return ErrSEOReleaseAuthority
	}
	var id string
	err := q.QueryRowContext(ctx, `SELECT a.id FROM seo.site_memberships m JOIN seo.accounts a ON a.id=m.account_id
WHERE (m.site_id,m.account_id,m.revision)=($1,$2,$3) AND m.role='site_owner'
AND m.revoked_at IS NULL AND a.status='active' FOR SHARE OF m,a`, p.Site, p.Owner, p.MembershipRevision).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOReleaseAuthority
	}
	return err
}

func (x *SEOBridgeTx) SaveSEOPagePolicy(owner SEOBridgeMember, change SEOPageOperationChange) (*SEOPageOperationPolicy, error) {
	if !owner.Operator() {
		return nil, ErrSEOBridgeDenied
	}
	if !change.Settings.valid() {
		return nil, ErrSEOTaskInput
	}
	current, err := readSEOPagePolicy(x.ctx, x.q, x.Site.ID)
	if err != nil {
		return nil, err
	}
	if current == nil && change.Revision != 0 || current != nil && current.Revision != change.Revision {
		return nil, ErrSEOBridgeState
	}
	p := &SEOPageOperationPolicy{Site: x.Site.ID, Revision: change.Revision + 1, Owner: owner.ID,
		MembershipRevision: owner.Revision, Settings: change.Settings}
	raw, err := json.Marshal(p.Settings)
	if err != nil {
		return nil, err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.page_operation_policies(site_id,revision,actor_id,membership_revision,settings)
VALUES($1,$2,$3,$4,$5)`, p.Site, p.Revision, p.Owner, p.MembershipRevision, raw)
	if err != nil {
		return nil, err
	}
	if err := x.closeSEOPageSearchObservations("page_policy_changed", "o.policy_revision<>$3", p.Revision); err != nil {
		return nil, err
	}
	// A new inclusion policy re-evaluates current assets and restarts the
	// inventory from its original full scan boundary.
	_, err = x.q.ExecContext(x.ctx, `UPDATE seo.page_catalog_cycles SET cursor=NULL,next_at=clock_timestamp(),watermark='',scanned=0,cycle=cycle+1
WHERE site_id=$1`, p.Site)
	if err == nil && p.Settings.Enabled {
		_, err = x.q.ExecContext(x.ctx, `UPDATE seo.page_assets SET next_due_at=clock_timestamp(),managed_source='' WHERE site_id=$1`, p.Site)
	}
	return p, err
}

type SEOPageAsset struct {
	Connection   string     `json:"connection_id"`
	Kind         string     `json:"object_type"`
	ID           int64      `json:"object_id"`
	Path         string     `json:"path"`
	URL          string     `json:"url"`
	Title        string     `json:"title"`
	Author       int64      `json:"author_id"`
	Modified     time.Time  `json:"modified_at"`
	Version      string     `json:"remote_version"`
	Format       string     `json:"body_format"`
	Capability   string     `json:"capability"`
	State        string     `json:"asset_state"`
	Managed      string     `json:"managed_source,omitempty"`
	LastChecked  *time.Time `json:"last_checked_at,omitempty"`
	NextDue      time.Time  `json:"next_due_at"`
	Evidence     string     `json:"evidence_version,omitempty"`
	LastVersion  string     `json:"last_page_version,omitempty"`
	Result       string     `json:"result"`
	Failure      string     `json:"failure,omitempty"`
	Opportunity  int        `json:"opportunity_revision,omitempty"`
	Reasons      []string   `json:"reasons,omitempty"`
	UpdateTaskID string     `json:"update_task_id,omitempty"`
}

const seoPageAssetColumns = `p.connection_id,p.object_type,p.object_id,p.path,p.url,p.title,p.author_id,
p.remote_modified_at,p.remote_version,p.content_format,p.capability,p.asset_state,p.managed_source,
p.last_checked_at,p.next_due_at,COALESCE(p.evidence_version,''),p.last_page_version,p.result,p.failure`

func (p *SEOPageAsset) scanTargets() []any {
	return []any{&p.Connection, &p.Kind, &p.ID, &p.Path, &p.URL, &p.Title, &p.Author,
		&p.Modified, &p.Version, &p.Format, &p.Capability, &p.State, &p.Managed,
		&p.LastChecked, &p.NextDue, &p.Evidence, &p.LastVersion, &p.Result, &p.Failure}
}

type SEOPageCatalogView struct {
	Policy      *SEOPageOperationPolicy `json:"policy,omitempty"`
	Assets      []SEOPageAsset          `json:"assets"`
	Counts      map[string]int          `json:"counts"`
	AfterID     int64                   `json:"after_id,omitempty"`
	ScanObjects int64                   `json:"scan_objects"`
	Scanning    bool                    `json:"scanning"`
	FullAt      *time.Time              `json:"last_full_at,omitempty"`
	CompletedAt *time.Time              `json:"last_completed_at,omitempty"`
	NextScan    *time.Time              `json:"next_scan_at,omitempty"`
	NextCheck   *time.Time              `json:"next_check_at,omitempty"`
	Failure     string                  `json:"scan_failure,omitempty"`
	ActiveTask  string                  `json:"active_task,omitempty"`
	CanManage   bool                    `json:"can_manage"`
}

func (x *SEOBridgeTx) SEOPageCatalog(after int64, size int, filter string, canManage bool) (SEOPageCatalogView, error) {
	v := SEOPageCatalogView{CanManage: canManage, Assets: []SEOPageAsset{}, Counts: map[string]int{}}
	if after < 0 || size < 1 || size > 50 || filter != "" && filter != "opportunities" {
		return v, ErrSEOTaskInput
	}
	var err error
	v.Policy, err = readSEOPagePolicy(x.ctx, x.q, x.Site.ID)
	if err != nil {
		return v, err
	}
	var connection string
	err = x.q.QueryRowContext(x.ctx, `SELECT id FROM seo.cms_connections WHERE site_id=$1 AND is_current`, x.Site.ID).Scan(&connection)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	err = x.q.QueryRowContext(x.ctx, `SELECT scanned,cursor IS NOT NULL,last_completed_at,last_full_at,next_at,failure
FROM seo.page_catalog_cycles WHERE (site_id,connection_id)=($1,$2)`, x.Site.ID, connection).
		Scan(&v.ScanObjects, &v.Scanning, &v.CompletedAt, &v.FullAt, &v.NextScan, &v.Failure)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	err = x.q.QueryRowContext(x.ctx, `SELECT min(next_due_at) FROM seo.page_assets
WHERE (site_id,connection_id)=($1,$2) AND asset_state='published'`, x.Site.ID, connection).Scan(&v.NextCheck)
	if err != nil {
		return v, err
	}
	err = x.q.QueryRowContext(x.ctx, `SELECT COALESCE((SELECT r.task_id FROM seo.page_catalog_runs r JOIN seo.tasks t
ON (t.site_id,t.id)=(r.site_id,r.task_id) WHERE r.site_id=$1 AND t.state IN ('queued','running') LIMIT 1),'')`, x.Site.ID).
		Scan(&v.ActiveTask)
	if err != nil {
		return v, err
	}
	rows, err := x.q.QueryContext(x.ctx, `SELECT CASE WHEN asset_state<>'published' THEN asset_state WHEN result IN ('verified_update','issues_resolved') THEN 'verified' ELSE result END AS bucket,
count(*) FROM seo.page_assets WHERE (site_id,connection_id)=($1,$2) GROUP BY bucket`, x.Site.ID, connection)
	if err != nil {
		return v, err
	}
	for rows.Next() {
		var key string
		var count int
		if err := rows.Scan(&key, &count); err != nil {
			rows.Close()
			return v, err
		}
		v.Counts[key] = count
		v.Counts["total"] += count
		if key != "pending" && key != "missing" && key != "redirected" {
			v.Counts["checked"] += count
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return v, err
	}
	rows, err = x.q.QueryContext(x.ctx, `SELECT `+seoPageAssetColumns+`,COALESCE(o.revision,0),COALESCE(to_jsonb(o.reasons),'[]'::jsonb),COALESCE(update_run.task_id,'')
FROM seo.page_assets p LEFT JOIN LATERAL (
 SELECT revision,reasons FROM seo.page_optimization_opportunities o
 WHERE (o.site_id,o.connection_id,o.object_type,o.object_id)=(p.site_id,p.connection_id,p.object_type,p.object_id)
 AND (o.remote_version,o.evidence_version)=(p.remote_version,p.evidence_version) ORDER BY revision DESC LIMIT 1
) o ON true LEFT JOIN LATERAL (
 SELECT d.task_id FROM seo.page_update_admissions d
 WHERE (d.site_id,d.connection_id,d.object_type,d.object_id)=(p.site_id,p.connection_id,p.object_type,p.object_id)
 ORDER BY created_at DESC LIMIT 1
) update_run ON true WHERE (p.site_id,p.connection_id)=($1,$2) AND p.object_id>$3
AND ($5='' OR p.result IN ('issues_unresolved','issues_partially_resolved','optimization_outcome_pending') OR o.revision IS NOT NULL AND p.result IN ('opportunity','executing'))
ORDER BY p.object_id LIMIT $4`, x.Site.ID, connection, after, size+1, filter)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	for rows.Next() {
		var p SEOPageAsset
		var reasons []byte
		if err := rows.Scan(append(p.scanTargets(), &p.Opportunity, &reasons, &p.UpdateTaskID)...); err != nil {
			return v, err
		}
		if len(v.Assets) == size {
			v.AfterID = v.Assets[size-1].ID
			break
		}
		if err := json.Unmarshal(reasons, &p.Reasons); err != nil {
			return v, err
		}
		v.Assets = append(v.Assets, p)
	}
	return v, rows.Err()
}
