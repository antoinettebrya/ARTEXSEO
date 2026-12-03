package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
)

type seoTemplateDirectoryHistory struct {
	task, status, reason, basis, manifest, disposition string
	completed, retryAfter                              sql.NullTime
}

// Recapture and admission derive the decision from the same terminal ledger.
// Count failures on the same object basis within the review window. An
// uncertain send still belongs to its original operation after task closure.
const seoTemplateDirectoryPrior = `LEFT JOIN LATERAL (
 SELECT latest.*,disposition.kind,CASE WHEN disposition.kind='retryable' THEN GREATEST(
  latest.completed_at+make_interval(mins=>cfg.backoff),
  CASE WHEN attempts.recent>=3 THEN attempts.oldest+make_interval(hours=>cfg.review) END) END AS retry_after
 FROM (
  SELECT t.id,t.shared_task_id,CASE WHEN t.state IN ('queued','running') THEN t.state ELSE task.status END AS status,
   COALESCE((SELECT 'template_release_'||d.state FROM seo.template_dispatches d
    WHERE (d.site_id,d.task_id)=(t.site_id,t.id) AND d.state IN ('restored','verified')
    ORDER BY (d.state='restored') DESC LIMIT 1),task.end_reason) AS end_reason,
   v.record->>'directory_basis_hash' AS basis,v.record#>>'{impact,digest}' AS manifest,t.created_at,task.completed_at
  FROM seo.template_implementation_runs v JOIN seo.tasks t ON (t.site_id,t.id)=(v.site_id,v.task_id)
  JOIN public.tasks task ON task.id=t.shared_task_id
  WHERE (v.site_id,v.policy_revision)=(cfg.site,cfg.policy) AND v.record ? 'impact'
  AND v.record#>>'{impact,object_key}'=h.object_key AND v.record->>'connection_id'=cfg.connection::text
  AND v.record->>'connection_revision'=cfg.revision::text
  ORDER BY t.created_at DESC,t.id DESC LIMIT 1
 ) latest
 CROSS JOIN LATERAL (SELECT CASE
  WHEN latest.status IN ('running','queued','done') OR latest.end_reason IN ('template_release_verified','template_release_restored') THEN ''
  WHEN latest.end_reason IN ('model_delivery_unknown','template_visual_unknown','template_delivery_unknown',
   'template_restore_delivery_unknown','wordpress_delivery_unknown') OR EXISTS (
   SELECT 1 FROM seo.template_dispatches d WHERE (d.site_id,d.task_id)=(cfg.site,latest.id)
   AND d.state IN ('sending','delivery_unknown','readback_pending','exhausted','cancelled') AND d.attempts>0
  ) OR EXISTS (
   SELECT 1 FROM seo.task_stages stage WHERE stage.shared_task_id=latest.shared_task_id AND stage.state='unknown'
  ) OR EXISTS (
   SELECT 1 FROM seo.template_visual_attempts a LEFT JOIN seo.template_visual_results result ON (result.site_id,result.attempt_id)=(a.site_id,a.id)
   WHERE (a.site_id,a.task_id)=(cfg.site,latest.id) AND (result.attempt_id IS NULL OR result.record->>'status'='unknown')
  ) THEN 'unknown'
  WHEN latest.end_reason IN ('template_code_review_blocked','template_visual_rejected','template_preview_evidence_unverified',
   'template_preview_frame_unverified','template_preview_failed','invalid_stage_output') THEN 'blocked'
  WHEN latest.status='failed' AND latest.end_reason IN ('host_stage_unavailable','registry_unavailable',
   'model_unavailable','stage_preparation_timeout','stage_runtime_unavailable','isolated_template_renderer_unavailable',
   'template_preview_generation_failed','template_batch_evidence_expired','template_visual_model_unavailable','template_visual_provider_unavailable',
   'template_deployment_worker_unavailable','template_deployment_connection_unavailable','template_source_changed',
   'template_source_unavailable','template_original_public_unverified',
   'template_source_recheck_pending','template_capability_unavailable') THEN 'retryable'
  ELSE '' END AS kind) disposition
 LEFT JOIN LATERAL (
  SELECT count(*) AS recent,min(task.completed_at) AS oldest
  FROM seo.template_implementation_runs v JOIN seo.tasks t ON (t.site_id,t.id)=(v.site_id,v.task_id)
  JOIN public.tasks task ON task.id=t.shared_task_id
  WHERE disposition.kind='retryable' AND (v.site_id,v.policy_revision)=(cfg.site,cfg.policy) AND v.record ? 'impact'
  AND v.record#>>'{impact,object_key}'=h.object_key AND v.record->>'directory_basis_hash'=latest.basis
  AND v.record->>'connection_id'=cfg.connection::text AND v.record->>'connection_revision'=cfg.revision::text
  AND task.status='failed' AND task.completed_at>cfg.now-make_interval(hours=>cfg.review)
 ) attempts ON true
) prior ON true`

func (op *seoTemplateDirectoryCandidate) describe(settings *SEOTemplateDirectorySettings, last seoTemplateDirectoryHistory,
	now time.Time, stale, needsRetryProof bool, retry sql.NullTime, retryReason string, hourCount int, oldest sql.NullTime) {
	op.LastTaskID = last.task
	switch {
	case last.task == "":
	case last.status == "queued" || last.status == "running":
		op.LastResult = "running"
	case last.disposition == "unknown":
		op.LastResult = "delivery_unknown"
	case last.disposition == "blocked":
		op.LastResult = "qa_blocked"
	case last.reason == "template_unchanged":
		op.LastResult = "unchanged"
	case last.reason == "template_release_verified" || last.reason == "template_release_restored":
		op.LastResult = strings.TrimPrefix(last.reason, "template_release_")
	case last.status == "done":
		op.LastResult = "reviewed"
	default:
		op.LastResult = "failed"
		if strings.Contains(last.reason, "conflict") || strings.Contains(last.reason, "source_changed") {
			op.LastResult = "conflict"
		}
	}
	if last.task != "" {
		op.Basis = "directory_periodic_review"
		if last.basis != op.BasisHash {
			op.Basis = "directory_source_changed"
		}
	}
	if op.State != "ready" {
		return
	}
	if !op.ValidUntil.After(now) {
		op.State, op.Reason = "waiting_evidence", "template_route_evidence_stale"
		return
	}
	if !settings.AutoImplement {
		op.State, op.Reason = "awaiting_policy", "template_directory_automatic_disabled"
		return
	}
	if op.LastResult == "running" {
		op.State = "running"
		return
	}
	if last.disposition == "unknown" || last.disposition == "blocked" && last.basis == op.BasisHash {
		op.State, op.Reason = op.LastResult, last.reason
		if last.disposition == "unknown" {
			op.NextAction = "inspect_original"
		} else {
			op.NextAction = "await_new_basis"
		}
		return
	}
	if retry.Valid && retry.Time.After(now) {
		op.State, op.Reason, op.NextAt = "backoff", retryReason, &retry.Time
		return
	}
	if last.basis == op.BasisHash && last.retryAfter.Valid {
		switch {
		case last.retryAfter.Time.After(now):
			op.State, op.Reason, op.NextAt = "backoff", last.reason, &last.retryAfter.Time
			op.NextAction = "recapture"
			return
		case last.manifest == op.Impact.Digest || needsRetryProof:
			op.State, op.Reason, op.NextAt = "waiting_evidence", "template_directory_retry_needs_recapture", &last.retryAfter.Time
			op.NextAction = "recapture"
			return
		}
	}
	if stale {
		op.State, op.Reason = "waiting_evidence", "template_affected_route_needs_recapture"
		return
	}
	if last.completed.Valid {
		end := last.completed.Time
		cooling := last.basis == op.BasisHash
		var next time.Time
		switch op.LastResult {
		case "unchanged", "verified", "restored", "reviewed":
			// Give other targets their turn after a completed review. A changed
			// object becomes urgent once a fresh catalog cycle confirms it.
			if cooling {
				next = end.Add(time.Duration(settings.ReviewHours) * time.Hour)
			}
		default:
			if cooling {
				next = end.Add(time.Duration(settings.FailureBackoffMinutes) * time.Minute)
			}
		}
		if next.After(now) || last.manifest == op.Impact.Digest {
			op.State, op.Reason = op.LastResult, last.reason
			if op.State == "failed" || op.State == "conflict" {
				op.State = "backoff"
			}
			if next.After(now) {
				op.NextAt = &next
			}
			return
		}
	}
	if hourCount >= settings.MaxPerHour && oldest.Valid {
		next := oldest.Time.Add(time.Hour)
		op.State, op.Reason, op.NextAt = "waiting_throughput", "template_site_hourly_capacity", &next
	}
}

func readSEOTemplateDirectoryOperations(ctx context.Context, q seoTemplateDirectoryQuery, c SEOBridgeConnection,
	p *SEOTemplateDiscoveryPolicy, after, filter string, dueOnly bool) ([]seoTemplateDirectoryCandidate, error) {
	settings := p.Settings.Directory
	limit := 31
	if dueOnly {
		limit = 12
	}
	rows, err := q.QueryContext(ctx, `WITH configuration AS (
 SELECT $1::text AS site,$2::uuid AS connection,$3::integer AS revision,$4::integer AS policy,
 statement_timestamp() AS now,$10::integer AS review,$11::integer AS backoff
), usage AS (
 SELECT count(*) AS recent,min(t.created_at) AS oldest
 FROM configuration cfg JOIN seo.template_implementation_runs v ON (v.site_id,v.policy_revision)=(cfg.site,cfg.policy)
 JOIN seo.tasks t ON (t.site_id,t.id)=(v.site_id,v.task_id)
 WHERE v.record ? 'impact' AND v.record->>'connection_id'=cfg.connection::text
 AND v.record->>'connection_revision'=cfg.revision::text AND t.created_at>cfg.now-interval '1 hour'
)
SELECT h.record,h.basis_hash,h.valid_until,h.state,h.retry_at,h.retry_reason,cfg.now,freshness.stale,freshness.retry_proof,
COALESCE(prior.id,''),COALESCE(prior.status,''),COALESCE(prior.end_reason,''),COALESCE(prior.basis,''),
COALESCE(prior.manifest,''),COALESCE(prior.kind,''),prior.completed_at,prior.retry_after,usage.recent,usage.oldest
FROM configuration cfg
JOIN seo.template_directory_objects h
 ON (h.site_id,h.connection_id,h.connection_revision,h.policy_revision)=(cfg.site,cfg.connection,cfg.revision,cfg.policy)
CROSS JOIN usage
`+seoTemplateDirectoryPrior+`
CROSS JOIN LATERAL (
 SELECT COALESCE(bool_or(st.latest_version IS NULL OR st.next_at<=cfg.now OR st.latest_version IS DISTINCT FROM st.latest_confirmed_version
  OR st.latest_version::text<>relation->>'observation_id'),false) AS stale,
  COALESCE(bool_or(v.observed_at IS NULL OR v.observed_at<prior.retry_after),false) AS retry_proof
 FROM jsonb_array_elements(h.record#>'{impact,routes}') relation
 LEFT JOIN seo.template_route_states st ON (st.site_id,st.connection_id,st.connection_revision,st.policy_revision,st.route)
  =(cfg.site,cfg.connection,cfg.revision,cfg.policy,relation->>'path')
 LEFT JOIN seo.template_source_versions v ON (v.site_id,v.id)=(st.site_id,st.latest_confirmed_version)
) freshness
WHERE h.object_key>$5 AND ($6='' OR h.object_key=$6) AND h.state<>'out_of_scope'
AND (NOT $7 OR h.state='ready' AND h.valid_until>cfg.now AND (h.retry_at IS NULL OR h.retry_at<=cfg.now)
 AND NOT freshness.stale AND usage.recent<$8 AND COALESCE(prior.manifest,'')<>COALESCE(h.record#>>'{impact,digest}','')
 AND prior.kind IS DISTINCT FROM 'unknown'
 AND (prior.basis IS DISTINCT FROM h.basis_hash OR (prior.kind IS DISTINCT FROM 'blocked'
  AND (prior.retry_after IS NULL OR prior.retry_after<=cfg.now AND NOT freshness.retry_proof)))
 AND (NOT $12 OR EXISTS (SELECT 1 FROM seo.page_catalog_cycles inventory
  WHERE (inventory.site_id,inventory.connection_id,inventory.connection_revision)=(cfg.site,cfg.connection,cfg.revision)
  AND inventory.last_completed_at IS NOT NULL AND inventory.last_full_at IS NOT NULL AND inventory.cursor IS NULL
  AND inventory.failure='' AND inventory.watermark<>''))
 AND (prior.completed_at IS NULL OR prior.basis IS DISTINCT FROM h.basis_hash OR prior.completed_at+
  CASE WHEN prior.status='done' OR prior.end_reason IN ('template_release_verified','template_release_restored')
   THEN make_interval(hours=>cfg.review) ELSE make_interval(mins=>cfg.backoff) END<=cfg.now))
ORDER BY CASE WHEN $7 THEN prior.created_at END NULLS FIRST,
 CASE WHEN $7 THEN jsonb_array_length(h.record#>'{impact,routes}') END DESC,h.object_key LIMIT $9`,
		c.Site, c.ID, c.Revision, p.Revision, after, filter, dueOnly, settings.MaxPerHour, limit,
		settings.ReviewHours, settings.FailureBackoffMinutes, p.Settings.IncludeAssets)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []seoTemplateDirectoryCandidate
	for rows.Next() {
		var op seoTemplateDirectoryCandidate
		var raw []byte
		var state, retryReason string
		var now time.Time
		var retry, oldest sql.NullTime
		var prior seoTemplateDirectoryHistory
		var recent int
		var stale, retryProof bool
		err := rows.Scan(&raw, &op.BasisHash, &op.ValidUntil, &state, &retry, &retryReason, &now, &stale, &retryProof, &prior.task,
			&prior.status, &prior.reason, &prior.basis, &prior.manifest, &prior.disposition, &prior.completed, &prior.retryAfter, &recent, &oldest)
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &op.SEOTemplateDirectoryOperation); err != nil {
			return nil, err
		}
		op.State = state
		op.describe(settings, prior, now, stale, retryProof, retry, retryReason, recent, oldest)
		if !dueOnly || op.State == "ready" {
			out = append(out, op)
		}
	}
	return out, rows.Err()
}

func (d *DB) scheduleSEOTemplateDirectoryRetryCaptures(ctx context.Context) error {
	// Bring the existing signed-source catalog forward only for unrefreshed
	// routes. A new failed acquisition keeps its own catalog backoff.
	_, err := d.ExecContext(ctx, `WITH configuration AS (
 SELECT c.site_id AS site,c.id AS connection,c.revision,p.revision AS policy,statement_timestamp() AS now,
  (p.settings#>>'{directory_operations,review_hours}')::integer AS review,
  (p.settings#>>'{directory_operations,failure_backoff_minutes}')::integer AS backoff
 FROM seo.cms_connections c JOIN seo.sites site ON site.id=c.site_id AND site.status='active'
 JOIN LATERAL(SELECT * FROM seo.template_discovery_policies WHERE site_id=c.site_id ORDER BY revision DESC LIMIT 1) p ON true
 JOIN seo.site_memberships m ON (m.site_id,m.account_id,m.revision)=(p.site_id,p.actor_id,p.membership_revision)
  AND m.role='site_owner' AND m.revoked_at IS NULL
 JOIN seo.accounts owner ON (owner.id,owner.status)=(m.account_id,'active')
 WHERE c.is_current AND c.status='verified' AND c.bridge_v2 AND p.settings->>'enabled'='true'
  AND p.settings#>>'{directory_operations,auto_implement}'='true'
  AND NOT EXISTS(SELECT 1 FROM seo.tasks t WHERE t.site_id=c.site_id AND t.state IN ('queued','running'))
), due_routes AS (
 SELECT DISTINCT r.site_id,r.connection_id,r.connection_revision,r.policy_revision,r.route,r.latest_version,cfg.now
 FROM configuration cfg JOIN seo.template_directory_objects h
  ON (h.site_id,h.connection_id,h.connection_revision,h.policy_revision)=(cfg.site,cfg.connection,cfg.revision,cfg.policy)
 `+seoTemplateDirectoryPrior+`
 CROSS JOIN LATERAL jsonb_array_elements(h.record#>'{impact,routes}') relationship
 JOIN seo.template_route_states r ON (r.site_id,r.connection_id,r.connection_revision,r.policy_revision,r.route)
  =(cfg.site,cfg.connection,cfg.revision,cfg.policy,relationship->>'path')
 JOIN seo.template_source_versions observed ON (observed.site_id,observed.id)=(r.site_id,r.latest_version)
 WHERE h.state='ready' AND prior.basis=h.basis_hash AND prior.retry_after<=cfg.now
  AND observed.observed_at<prior.retry_after AND r.next_at>cfg.now
)
UPDATE seo.template_route_states r SET next_at=due.now FROM due_routes due
WHERE (r.site_id,r.connection_id,r.connection_revision,r.policy_revision,r.route,r.latest_version)
 =(due.site_id,due.connection_id,due.connection_revision,due.policy_revision,due.route,due.latest_version)
 AND r.next_at>due.now`)
	return err
}

func (x *SEOBridgeTx) SEOTemplateDirectoryOperations(after string) ([]SEOTemplateDirectoryOperation, string, error) {
	if after != "" && !wordpress.ValidHash(after) {
		return nil, "", ErrSEOTaskInput
	}
	p, err := readSEOTemplatePolicy(x.ctx, x.q, x.Site.ID)
	if err != nil || p == nil || p.Settings.Directory == nil {
		return nil, "", err
	}
	c, err := seoTemplateDirectoryConnection(x.ctx, x.q, p.Site)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	results, err := readSEOTemplateDirectoryOperations(x.ctx, x.q, c, p, after, "", false)
	if err != nil {
		return nil, "", err
	}
	authority := requireSEOTemplatePolicyOwner(x.ctx, x.q, p)
	if authority != nil && !errors.Is(authority, ErrSEOReleaseAuthority) {
		return nil, "", authority
	}
	cursor := ""
	if len(results) > 30 {
		results = results[:30]
		cursor = results[29].ObjectKey
	}
	out := make([]SEOTemplateDirectoryOperation, 0, len(results))
	for _, op := range results {
		if op.State == "ready" && authority != nil {
			op.State, op.Reason = "awaiting_policy", "template_policy_owner_inactive"
		}
		out = append(out, op.SEOTemplateDirectoryOperation)
	}
	return out, cursor, nil
}

func (d *DB) dueSEOTemplateDirectory(ctx context.Context, mounted []string) ([]SEOTemplateImplementationDue, error) {
	rows, err := d.QueryContext(ctx, `SELECT s.id FROM seo.sites s
JOIN LATERAL (SELECT * FROM seo.template_discovery_policies WHERE site_id=s.id ORDER BY revision DESC LIMIT 1) p ON true
JOIN seo.site_memberships m ON (m.site_id,m.account_id,m.revision)=(p.site_id,p.actor_id,p.membership_revision)
 AND m.role='site_owner' AND m.revoked_at IS NULL
JOIN seo.accounts owner ON (owner.id,owner.status)=(m.account_id,'active')
WHERE s.id=ANY($1::text[]) AND s.status='active'
AND p.settings->>'enabled'='true' AND p.settings#>>'{directory_operations,auto_implement}'='true'
AND NOT EXISTS(SELECT 1 FROM seo.tasks t WHERE t.site_id=s.id AND t.state IN ('queued','running'))
AND EXISTS(SELECT 1 FROM seo.template_directory_objects h JOIN seo.cms_connections c
 ON (c.id,c.revision)=(h.connection_id,h.connection_revision) AND c.is_current AND c.status='verified'
 WHERE h.site_id=s.id AND h.policy_revision=p.revision AND h.state='ready' AND h.valid_until>clock_timestamp())
ORDER BY s.id`, mounted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sites []string
	for rows.Next() {
		var site string
		if err := rows.Scan(&site); err != nil {
			return nil, err
		}
		sites = append(sites, site)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	perSite := make([][]SEOTemplateImplementationDue, 0, len(sites))
	for _, site := range sites {
		p, err := readSEOTemplatePolicy(ctx, d, site)
		if err != nil {
			return nil, err
		}
		if p == nil || p.Settings.Directory == nil || !p.Settings.Enabled || !p.Settings.Directory.AutoImplement {
			continue
		}
		c, err := seoTemplateDirectoryConnection(ctx, d, site)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		results, err := readSEOTemplateDirectoryOperations(ctx, d, c, p, "", "", true)
		if err != nil {
			return nil, err
		}
		var due []SEOTemplateImplementationDue
		for _, op := range results {
			implementation, err := op.SEOTemplateDirectoryOperation.implementation(p.Settings.Directory)
			if err != nil {
				continue
			}
			evidence := make(map[string]string, len(op.Impact.Routes))
			for _, route := range op.Impact.Routes {
				evidence[route.Path] = route.Observation
			}
			projection := *p
			projection.Settings.Implementation = &implementation
			due = append(due, SEOTemplateImplementationDue{Policy: projection, Connection: c.ID, ConnectionRevision: c.Revision, Evidence: evidence,
				SourceDigest: op.Impact.Digest, Directory: &op.SEOTemplateDirectoryOperation, DirectoryBasis: op.BasisHash})
		}
		perSite = append(perSite, due)
	}
	var out []SEOTemplateImplementationDue
	for rank := 0; len(out) < 12; rank++ {
		before := len(out)
		for _, due := range perSite {
			if rank < len(due) {
				out = append(out, due[rank])
			}
			if len(out) == 12 {
				break
			}
		}
		if len(out) == before {
			break
		}
	}
	return out, nil
}

func (d *DB) DeferSEOTemplateDirectory(ctx context.Context, due SEOTemplateImplementationDue, reason string) error {
	if due.Directory == nil || due.Policy.Settings.Directory == nil {
		return nil
	}
	_, err := d.ExecContext(ctx, `UPDATE seo.template_directory_objects
SET retry_at=clock_timestamp()+make_interval(mins=>$7),retry_reason=$8
WHERE (site_id,connection_id,connection_revision,policy_revision,object_key,basis_hash)=($1,$2,$3,$4,$5,$6)
AND state='ready'`, due.Policy.Site, due.Connection, due.ConnectionRevision, due.Policy.Revision, due.Directory.ObjectKey,
		due.DirectoryBasis, due.Policy.Settings.Directory.FailureBackoffMinutes, reason)
	return err
}

func scopedSEOTemplateDirectoryImplementation(ctx context.Context, tx *sql.Tx, p *SEOTemplateDiscoveryPolicy,
	req SEOTemplateImplementationRequest) (SEOTemplateImplementationSettings, error) {
	var empty SEOTemplateImplementationSettings
	if p.Settings.Directory == nil || !p.Settings.Directory.AutoImplement || req.Impact == nil || !req.Impact.Valid() {
		return empty, ErrSEOReleaseAuthority
	}
	c, err := seoTemplateDirectoryConnection(ctx, tx, req.Site)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, ErrSEOReleaseAuthority
	}
	if err != nil {
		return empty, err
	}
	if c.ID != req.Connection || c.Revision != req.ConnectionRevision {
		return empty, ErrSEOReleaseAuthority
	}
	current, err := currentSEOTemplateDirectory(ctx, tx, c, p, req.Impact.ObjectKey)
	if err != nil {
		return empty, err
	}
	if len(current) != 1 || current[0].State != "ready" || current[0].Impact.Digest != req.Impact.Digest ||
		current[0].BasisHash != req.DirectoryBasis {
		return empty, ErrSEOReleaseAuthority
	}
	for _, route := range req.Impact.Routes {
		if req.Evidence[route.Path] != route.Observation {
			return empty, ErrSEOReleaseAuthority
		}
	}
	return current[0].SEOTemplateDirectoryOperation.implementation(p.Settings.Directory)
}

func requireSEOTemplateDirectoryAdmission(ctx context.Context, tx *sql.Tx, run *SEOTemplateImplementationRun) error {
	if run.Impact == nil {
		return nil
	}
	p, err := readSEOTemplatePolicy(ctx, tx, run.Site)
	if err != nil {
		return err
	}
	if p == nil || p.Settings.Directory == nil || p.Revision != run.PolicyRevision {
		return ErrSEOReleaseAuthority
	}
	c := SEOBridgeConnection{Site: run.Site, ID: run.Connection, Revision: run.ConnectionRevision}
	due, err := readSEOTemplateDirectoryOperations(ctx, tx, c, p, "", run.Impact.ObjectKey, true)
	if err != nil {
		return err
	}
	if len(due) != 1 || due[0].Impact.Digest != run.Impact.Digest || due[0].BasisHash != run.DirectoryBasis {
		return ErrSEOReleaseAuthority
	}
	return nil
}
