package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

type SEOTemplateDiscoverySettings struct {
	Enabled        bool                               `json:"enabled"`
	IncludeAssets  bool                               `json:"include_assets"`
	Paths          []string                           `json:"routes"`
	Prefixes       []string                           `json:"asset_prefixes"`
	Batch          int                                `json:"batch_size"`
	IntervalHours  int                                `json:"interval_hours"`
	Implementation *SEOTemplateImplementationSettings `json:"implementation,omitempty"`
	Directory      *SEOTemplateDirectorySettings      `json:"directory_operations,omitempty"`
}

type SEOTemplateDiscoveryPolicy struct {
	Site               string                       `json:"site_id"`
	Revision           int                          `json:"revision"`
	Owner              string                       `json:"actor_id"`
	MembershipRevision int                          `json:"membership_revision"`
	Settings           SEOTemplateDiscoverySettings `json:"settings"`
}

type SEOTemplateDiscoveryChange struct {
	Revision int                          `json:"expected_revision"`
	Settings SEOTemplateDiscoverySettings `json:"settings"`
}

func (s SEOTemplateDiscoverySettings) valid() bool {
	if !s.Enabled {
		return s.Implementation == nil && s.Directory == nil
	}
	seedLimit := 100
	if s.Directory != nil {
		seedLimit = max(seedLimit, s.Directory.impactRouteLimit())
	}
	if len(s.Paths) > seedLimit || len(s.Prefixes) > 32 || !s.IncludeAssets && len(s.Paths) == 0 ||
		s.IncludeAssets && len(s.Prefixes) == 0 || s.IntervalHours < 1 || s.IntervalHours > 720 ||
		s.Batch < 1 || s.Batch > seoMaxTaskPaths {
		return false
	}
	for i, route := range s.Paths {
		if !wordpress.ValidTemplateProbePath(route) || slices.Contains(s.Paths[:i], route) {
			return false
		}
	}
	for i, prefix := range s.Prefixes {
		if !wordpress.ValidTemplateProbePath(prefix) || !strings.HasSuffix(prefix, "/") || slices.Contains(s.Prefixes[:i], prefix) {
			return false
		}
	}
	if s.Directory != nil {
		return s.Implementation == nil && s.Directory.valid()
	}
	return s.Implementation == nil || s.Implementation.valid(s.Paths)
}

func readSEOTemplatePolicy(ctx context.Context, q seoReadRow, site string) (*SEOTemplateDiscoveryPolicy, error) {
	p := SEOTemplateDiscoveryPolicy{Site: site}
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT revision,actor_id,membership_revision,settings
FROM seo.template_discovery_policies WHERE site_id=$1 ORDER BY revision DESC LIMIT 1`, site).
		Scan(&p.Revision, &p.Owner, &p.MembershipRevision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, json.Unmarshal(raw, &p.Settings)
}

func requireSEOTemplatePolicyOwner(ctx context.Context, q seoReadRow, p *SEOTemplateDiscoveryPolicy) error {
	if p == nil || !p.Settings.Enabled {
		return ErrSEOReleaseAuthority
	}
	var owner string
	err := q.QueryRowContext(ctx, `SELECT a.id FROM seo.site_memberships m JOIN seo.accounts a ON a.id=m.account_id
WHERE (m.site_id,m.account_id,m.revision)=($1,$2,$3) AND m.role='site_owner'
AND m.revoked_at IS NULL AND a.status='active' FOR SHARE OF m,a`, p.Site, p.Owner, p.MembershipRevision).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOReleaseAuthority
	}
	return err
}

func (x *SEOBridgeTx) SaveSEOTemplatePolicy(owner SEOBridgeMember, change SEOTemplateDiscoveryChange) (*SEOTemplateDiscoveryPolicy, error) {
	if !owner.Operator() {
		return nil, ErrSEOBridgeDenied
	}
	if !change.Settings.valid() {
		return nil, ErrSEOTaskInput
	}
	current, err := readSEOTemplatePolicy(x.ctx, x.q, x.Site.ID)
	if err != nil {
		return nil, err
	}
	if current == nil && change.Revision != 0 || current != nil && current.Revision != change.Revision {
		return nil, ErrSEOBridgeState
	}
	p := &SEOTemplateDiscoveryPolicy{Site: x.Site.ID, Revision: change.Revision + 1, Owner: owner.ID,
		MembershipRevision: owner.Revision, Settings: change.Settings}
	raw, err := json.Marshal(p.Settings)
	if err != nil {
		return nil, err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.template_discovery_policies(site_id,revision,actor_id,membership_revision,settings)
VALUES($1,$2,$3,$4,$5)`, p.Site, p.Revision, p.Owner, p.MembershipRevision, raw)
	return p, err
}

// The relation is discovered from the actual public request. Here we only
// select authorized URLs to probe, including seed archives that are not posts.
const seoTemplateRoutes = `SELECT seeds.route FROM jsonb_array_elements_text(COALESCE(NULLIF(p.settings->'routes','null'),'[]')) seeds(route)
 UNION
 SELECT a.path FROM seo.page_assets a WHERE (a.site_id,a.connection_id)=(c.site_id,c.id)
 AND a.asset_state='published' AND left(a.path,1)='/' AND p.settings->>'include_assets'='true'
 AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(COALESCE(NULLIF(p.settings->'asset_prefixes','null'),'[]')) scope(prefix)
             WHERE left(a.path,length(scope.prefix))=scope.prefix OR a.path=trim(trailing '/' from scope.prefix))`

func (d *DB) DueSEOTemplateCatalog(ctx context.Context) ([]SEOPageCatalogRequest, error) {
	if err := d.scheduleSEOTemplateDirectoryRetryCaptures(ctx); err != nil {
		return nil, err
	}
	rows, err := d.QueryContext(ctx, `SELECT c.site_id
FROM seo.cms_connections c JOIN seo.sites site ON site.id=c.site_id AND site.status='active'
JOIN LATERAL(SELECT * FROM seo.template_discovery_policies WHERE site_id=c.site_id ORDER BY revision DESC LIMIT 1) p ON true
JOIN seo.site_memberships m ON (m.site_id,m.account_id,m.revision)=(p.site_id,p.actor_id,p.membership_revision)
 AND m.role='site_owner' AND m.revoked_at IS NULL
JOIN seo.accounts owner ON (owner.id,owner.status)=(m.account_id,'active')
JOIN LATERAL (
 SELECT min(COALESCE(s.next_at,'-infinity'::timestamptz)) AS next
 FROM (`+seoTemplateRoutes+`) routes
 LEFT JOIN seo.template_route_states s
   ON (s.site_id,s.connection_id,s.connection_revision,s.policy_revision,s.route)=(c.site_id,c.id,c.revision,p.revision,routes.route)
) due ON true
WHERE c.is_current AND c.status='verified' AND c.bridge_v2 AND p.settings->>'enabled'='true' AND due.next<=clock_timestamp()
AND NOT EXISTS(SELECT 1 FROM seo.tasks t WHERE t.site_id=c.site_id AND t.state IN ('queued','running'))
ORDER BY due.next,c.site_id LIMIT 12`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOPageCatalogRequest
	for rows.Next() {
		req := SEOPageCatalogRequest{Kind: "template"}
		if err := rows.Scan(&req.Site); err != nil {
			return nil, err
		}
		out = append(out, req)
	}
	return out, rows.Err()
}

func (x *SEOBridgeTx) prepareSEOTemplateCatalog() (SEOPageCatalogWork, int, error) {
	var work SEOPageCatalogWork
	p, err := readSEOTemplatePolicy(x.ctx, x.q, x.Site.ID)
	if err != nil {
		return work, 0, err
	}
	if err := requireSEOTemplatePolicyOwner(x.ctx, x.q, p); err != nil {
		return work, 0, err
	}
	c, err := x.Connection("")
	if err != nil {
		return work, 0, err
	}
	if c.Status != "verified" || !c.Version2 || c.Origin != x.Site.Origin {
		return work, 0, ErrSEOBridgeState
	}
	routes, err := x.prepareSEOTemplateRoutes(c, p)
	if err != nil {
		return work, 0, err
	}
	if len(routes) == 0 {
		return work, 0, ErrSEOTaskInactive
	}
	work.Connection = c
	work.Plan = SEOPageCatalogPlan{Kind: "template", TemplatePolicy: p, TemplateRoutes: routes}
	return work, p.Revision, nil
}

func (x *SEOBridgeTx) prepareSEOTemplateRoutes(c SEOBridgeConnection, p *SEOTemplateDiscoveryPolicy) ([]string, error) {
	rows, err := x.q.QueryContext(x.ctx, `SELECT routes.route
FROM seo.cms_connections c JOIN seo.template_discovery_policies p ON (p.site_id,p.revision)=(c.site_id,$3)
CROSS JOIN LATERAL (`+seoTemplateRoutes+`) routes
LEFT JOIN seo.template_route_states s ON (s.site_id,s.connection_id,s.connection_revision,s.policy_revision,s.route)
  =(c.site_id,c.id,c.revision,p.revision,routes.route)
WHERE (c.site_id,c.id)=($1,$2) AND (s.next_at IS NULL OR s.next_at<=clock_timestamp())
ORDER BY s.next_at NULLS FIRST,routes.route LIMIT $4`, c.Site, c.ID, p.Revision, p.Settings.Batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		out = append(out, path)
	}
	return out, rows.Err()
}

type SEOTemplateObservation struct {
	Route    string                      `json:"route"`
	Status   string                      `json:"status"`
	Reason   string                      `json:"reason,omitempty"`
	Evidence *wordpress.TemplateEvidence `json:"evidence,omitempty"`
}

func (x *SEOBridgeTx) finishSEOTemplateCatalog(task string, work SEOPageCatalogWork, observed []SEOTemplateObservation) error {
	if len(observed) != len(work.Plan.TemplateRoutes) {
		return ErrSEOTaskInput
	}
	for i, observation := range observed {
		route := work.Plan.TemplateRoutes[i]
		if observation.Route != route || observation.Evidence != nil && observation.Evidence.Path != route {
			return ErrSEOTaskInput
		}
		if err := x.archiveSEOTemplateObservation(task, work, observation); err != nil {
			return err
		}
	}
	if work.Plan.TemplatePolicy.Settings.Directory != nil {
		return x.refreshSEOTemplateDirectory(work.Connection, work.Plan.TemplatePolicy)
	}
	return nil
}

func (x *SEOBridgeTx) archiveSEOTemplateObservation(task string, work SEOPageCatalogWork, observation SEOTemplateObservation) error {
	c, policy := work.Connection, work.Plan.TemplatePolicy
	raw, err := json.Marshal(observation)
	if err != nil {
		return err
	}
	var digest string
	verified := observation.Status == "resolved" && observation.Evidence != nil && wordpress.ValidHash(observation.Evidence.Digest) && observation.Evidence.Source.ID != ""
	if observation.Evidence != nil {
		digest = observation.Evidence.Digest
	}
	id := uuid.NewString()
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.template_source_versions
(site_id,id,task_id,connection_id,connection_revision,policy_revision,route,status,reason,digest,record)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''),$11)`,
		c.Site, id, task, c.ID, c.Revision, policy.Revision, observation.Route, observation.Status, observation.Reason, digest, raw)
	if err != nil {
		return err
	}
	hours := policy.Settings.IntervalHours
	if directory := policy.Settings.Directory; directory != nil && directory.AutoImplement {
		hours = min(hours, directory.ReviewHours)
	}
	delay := time.Duration(hours) * time.Hour
	if observation.Evidence == nil {
		delay = time.Hour
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.template_route_states AS old
(site_id,connection_id,connection_revision,policy_revision,route,latest_version,latest_confirmed_version,next_at)
VALUES($1,$2,$3,$4,$5,$6,CASE WHEN $7 THEN $6::uuid ELSE NULL END,clock_timestamp()+make_interval(secs=>$8))
ON CONFLICT(site_id,connection_id,route) DO UPDATE SET connection_revision=EXCLUDED.connection_revision,
policy_revision=EXCLUDED.policy_revision,latest_version=EXCLUDED.latest_version,
latest_confirmed_version=CASE WHEN $7 THEN EXCLUDED.latest_confirmed_version
 WHEN (old.connection_revision,old.policy_revision)=(EXCLUDED.connection_revision,EXCLUDED.policy_revision)
 THEN old.latest_confirmed_version END,next_at=EXCLUDED.next_at`,
		c.Site, c.ID, c.Revision, policy.Revision, observation.Route, id, verified, delay.Seconds())
	if err != nil || !verified {
		return err
	}
	for _, source := range append([]wordpress.TemplateSource{observation.Evidence.Source}, observation.Evidence.Parts...) {
		if _, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.template_source_impacts
(site_id,version_id,route,source_id,source_kind,source_revision) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
			c.Site, id, observation.Route, source.ID, source.Kind, source.Revision); err != nil {
			return err
		}
	}
	return nil
}

type SEOTemplateCatalogView struct {
	CanManage       bool                            `json:"can_manage"`
	Policy          *SEOTemplateDiscoveryPolicy     `json:"policy,omitempty"`
	Routes          []SEOTemplateCatalogRoute       `json:"routes"`
	After           string                          `json:"after,omitempty"`
	Operations      []SEOTemplateDirectoryOperation `json:"operations,omitempty"`
	OperationsAfter string                          `json:"operations_after,omitempty"`
}

type SEOTemplateCatalogRoute struct {
	Observation      SEOTemplateObservation `json:"observation"`
	Version          string                 `json:"version_id"`
	ConfirmedVersion string                 `json:"last_confirmed_version_id,omitempty"`
	NextAt           time.Time              `json:"next_at"`
	Observed         time.Time              `json:"observed_at"`
	ImpactCount      int                    `json:"observed_impact_count"`
	EditVerified     bool                   `json:"edit_verified"`
	PublishVerified  bool                   `json:"publish_verified"`
	RestoreVerified  bool                   `json:"restore_verified"`
}

func (x *SEOBridgeTx) SEOTemplateCatalog(after string, management bool) (SEOTemplateCatalogView, error) {
	out := SEOTemplateCatalogView{CanManage: management, Routes: []SEOTemplateCatalogRoute{}}
	if after != "" && !wordpress.ValidTemplateProbePath(after) {
		return out, ErrSEOTaskInput
	}
	p, err := readSEOTemplatePolicy(x.ctx, x.q, x.Site.ID)
	if err != nil || p == nil {
		return out, err
	}
	out.Policy = p
	rows, err := x.q.QueryContext(x.ctx, `SELECT r.latest_version,COALESCE(r.latest_confirmed_version::text,''),r.next_at,
 v.observed_at,v.record,(SELECT count(*) FROM seo.template_source_impacts i
  JOIN seo.template_route_states active ON (active.site_id,active.latest_version)=(i.site_id,i.version_id)
  WHERE i.site_id=v.site_id AND (active.connection_id,active.connection_revision,active.policy_revision)=(c.id,c.revision,$2)
  AND i.source_id=v.record#>>'{evidence,source,id}'),
  COALESCE(proof.edited,false),COALESCE(proof.published,false),COALESCE(proof.restored,false)
FROM seo.template_route_states r
JOIN seo.cms_connections c ON (c.site_id,c.id,c.revision)=(r.site_id,r.connection_id,r.connection_revision) AND c.is_current
JOIN seo.template_source_versions v ON (v.site_id,v.id)=(r.site_id,r.latest_version)
LEFT JOIN LATERAL (
 SELECT bool_or(review.verdict='passed') AS edited,
 bool_or(dispatch.state IN ('verified','restored')) AS published,
 bool_or(dispatch.state='restored') AS restored
 FROM seo.template_implementation_runs run
 LEFT JOIN seo.template_code_reviews review ON (review.site_id,review.task_id)=(run.site_id,run.task_id)
 LEFT JOIN seo.template_dispatches dispatch ON (dispatch.site_id,dispatch.task_id)=(run.site_id,run.task_id)
 WHERE (run.site_id,run.policy_revision)=(r.site_id,r.policy_revision)
 AND run.record->'evidence_versions' ? r.route
 AND run.record->>'connection_id'=c.id::text AND run.record->>'connection_revision'=c.revision::text
) proof ON true
WHERE (r.site_id,r.policy_revision)=($1,$2) AND r.route>$3 ORDER BY r.route LIMIT 31`, x.Site.ID, p.Revision, after)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var route SEOTemplateCatalogRoute
		var raw []byte
		if err := rows.Scan(&route.Version, &route.ConfirmedVersion, &route.NextAt, &route.Observed, &raw, &route.ImpactCount,
			&route.EditVerified, &route.PublishVerified, &route.RestoreVerified); err != nil {
			return out, err
		}
		if err := json.Unmarshal(raw, &route.Observation); err != nil {
			return out, err
		}
		if len(out.Routes) == 30 {
			out.After = out.Routes[29].Observation.Route
			break
		}
		out.Routes = append(out.Routes, route)
	}
	return out, rows.Err()
}
