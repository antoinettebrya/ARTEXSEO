package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Autumn-27/artex/internal/wordpress"
)

type SEOSourceRecapture struct {
	Site string
	Task string
}

func (x *SEOReleaseTx) SourceRecaptured() (bool, error) {
	var found bool
	err := x.q.QueryRowContext(x.ctx, `SELECT EXISTS(SELECT 1 FROM seo.release_source_recaptures WHERE site_id=$1 AND task_id=$2)`,
		x.run.SiteID, x.run.TaskID).Scan(&found)
	return found, err
}

// ArchiveSourceRecapture only records a read. The originating approval still
// points at its immutable old page version and cannot authorize the new source.
func (x *SEOReleaseTx) ArchiveSourceRecapture(a *SEOAutonomousApproval, c SEOBridgeConnection, object wordpress.ReleaseObject,
	public wordpress.PublicPage, original *SEOOriginalContent, existing *SEOReleaseExecution) error {
	run := x.run
	adapter, revision := run.SEOFieldsCapability()
	if !validSEOSourceRecapture(run, original) || a.SiteID != run.SiteID || a.TaskID != run.TaskID || c.Site != run.SiteID ||
		original.WordPressBodyHash != wordpress.Hash([]byte(object.Fields.Content)) ||
		adapter != "" && (!object.Fields.ValidSEO() || object.Fields.SEOAdapter != adapter ||
			object.Fields.SEOAdapterVersion != revision || original.WordPressSEOHash != object.Fields.SEOSourceHash()) ||
		object.Fields.Status != "publish" || object.URL != run.TargetURL || public.URL != run.TargetURL ||
		public.Status != 200 || public.BodyStatus != "matched" {
		return ErrSEOAutonomousConflict
	}
	at, err := x.Clock()
	if err != nil {
		return err
	}
	page, version, err := x.archiveWordPressPage(run.TargetPath, at, map[string]any{
		"source_type": "wordpress_source_recapture", "response_status": public.Status, "final_url": public.URL,
		"captured_at": at, "source_task_id": run.TaskID, "public_page": public,
		"observed_wordpress": SEOReleaseObservation{URL: object.URL, Version: object.Version, Hash: object.Fields.Hash(),
			Status: object.Fields.Status, Modified: object.Modified, At: at},
		"signals": map[string]string{"canonical": public.Canonical, "robots": public.Robots, "title": public.Title},
		"content": wordpressPageContent(original),
	})
	if err != nil {
		return err
	}
	if page != run.PageID {
		return ErrSEOAutonomousConflict
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.release_source_recaptures
(site_id,task_id,approval_id,page_id,page_version_id,connection_id,connection_revision,captured_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, run.SiteID, run.TaskID, a.ID, page, version, c.ID, c.Revision, at)
	if err != nil || existing == nil {
		return err
	}
	g := existing.Command.Grant
	if g.Site != run.SiteID || g.Task != run.TaskID || g.Action != wordpress.UpdateReleased || g.Approval != a.ID ||
		existing.Summary.Status != "reserved" || existing.Summary.SentAt != nil {
		return ErrSEOReleaseAuthority
	}
	if err := x.RecordRelease(existing, "not_executed", "source_recaptured", nil, nil); err != nil {
		return err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.release_restore_settlements(site_id,operation_id,outcome)
SELECT site_id,operation_id,'released' FROM seo.release_restore_holds WHERE (site_id,operation_id)=($1,$2)
ON CONFLICT DO NOTHING`, run.SiteID, g.ID)
	return err
}

// A plain article is eligible only to backfill missing V4 metadata evidence.
// Older structured captures can still recover a missing raw-body identity.
func validSEOSourceRecapture(prior *SEOContentRun, captured *SEOOriginalContent) bool {
	if prior.Mode != "update" || prior.PageUpdate != nil || prior.RefreshedFrom != "" || prior.Original == nil ||
		captured == nil || !wordpress.ValidHash(captured.WordPressBodyHash) {
		return false
	}
	source := prior.Original
	adapter, revision := prior.SEOFieldsCapability()
	if adapter == "" {
		return source.WordPressBodyHash == "" && captured.WordPressSEOHash == "" &&
			captured.WordPressEditMode == SEOBodyPreserveSlots
	}
	if adapter != wordpress.BridgeNativeSEO || !wordpress.ValidHash(revision) || !wordpress.ValidHash(captured.WordPressSEOHash) ||
		source.WordPressSEOHash != "" && source.WordPressSEOHash != captured.WordPressSEOHash ||
		source.WordPressBodyHash != "" && source.WordPressBodyHash != captured.WordPressBodyHash {
		return false
	}
	metadataRefresh := source.WordPressSEOHash == ""
	return metadataRefresh && captured.WordPressEditMode == SEOBodyPlain ||
		(source.WordPressBodyHash == "" || metadataRefresh) && captured.WordPressEditMode == SEOBodyPreserveSlots
}

const seoSourceRecaptureAdmission = `FROM seo.release_source_recaptures r
JOIN seo.sites site ON site.id=r.site_id AND site.status='active'
JOIN seo.tasks prior ON (prior.site_id,prior.id)=(r.site_id,r.task_id)
JOIN public.tasks task ON task.id=prior.shared_task_id AND task.status='done' AND NOT task.paused
 AND task.deleted_at IS NULL AND task.archived_at IS NULL
JOIN seo.autonomous_content_runs source ON (source.site_id,source.task_id)=(r.site_id,r.task_id)
JOIN seo.autonomous_approvals a ON (a.site_id,a.task_id,a.id)=(r.site_id,r.task_id,r.approval_id)
JOIN seo.pages p ON (p.site_id,p.id,p.latest_version_id)=(r.site_id,r.page_id,r.page_version_id)
JOIN seo.page_versions captured ON (captured.site_id,captured.page_id,captured.id)=(r.site_id,r.page_id,r.page_version_id)
JOIN seo.cms_connections c ON (c.site_id,c.id,c.revision)=(r.site_id,r.connection_id,r.connection_revision)
 AND c.status='verified' AND c.is_current AND c.bridge_v2 AND c.canonical_origin=site.origin
JOIN seo.cms_capabilities cap ON (cap.site_id,cap.connection_id,cap.revision)=(r.site_id,r.connection_id,r.connection_revision)
JOIN seo.autonomous_policy_versions aut ON (aut.site_id,aut.id,aut.revision)=(source.site_id,source.policy_id,source.policy_revision)
JOIN seo.release_policy_versions bound ON bound.site_id=r.site_id AND bound.id::text=source.record#>>'{release_policy,policy_id}'
 AND bound.revision=(source.record#>>'{release_policy,revision}')::integer
JOIN seo.site_memberships member ON (member.site_id,member.account_id,member.revision)=(bound.site_id,bound.actor_id,bound.membership_revision)
 AND member.role='site_owner' AND member.revoked_at IS NULL
JOIN seo.accounts acct ON acct.id=member.account_id AND acct.status='active'
WHERE a.expires_at>statement_timestamp() AND aut.enabled
 AND NOT EXISTS (SELECT 1 FROM seo.autonomous_approval_revocations v WHERE (v.site_id,v.approval_id)=(r.site_id,r.approval_id))
 AND NOT EXISTS (SELECT 1 FROM seo.autonomous_policy_versions n WHERE n.site_id=aut.site_id AND n.revision>aut.revision)
 AND NOT EXISTS (SELECT 1 FROM seo.release_policy_versions later WHERE ` + seoLaterReleaseAuthority + `)
 AND NOT EXISTS (SELECT 1 FROM seo.tasks next WHERE next.site_id=r.site_id AND next.idempotency_key='wordpress-source-'||r.task_id)
 AND (SELECT count(*) FROM seo.autonomous_approvals used WHERE used.site_id=r.site_id AND used.issued_at>=` + seoUTCDay + `)
      < (aut.settings->>'max_daily_operations')::integer`

func (d *DB) PendingSEOSourceRecaptures(ctx context.Context, site, connection string, revision int, remote, profile string) ([]SEOSourceRecapture, error) {
	rows, err := d.QueryContext(ctx, `SELECT r.site_id,r.task_id `+seoSourceRecaptureAdmission+`
 AND (r.site_id,r.connection_id,r.connection_revision,c.remote_identity,cap.profile_hash)=($1,$2,$3,$4,$5)
 AND NOT EXISTS (SELECT 1 FROM seo.tasks active WHERE active.site_id=r.site_id AND active.state IN ('queued','running'))
 AND (SELECT count(*) FROM seo.autonomous_content_runs used WHERE used.site_id=r.site_id AND used.created_at>=`+seoUTCDay+`)
      < (aut.settings->>'max_daily_proposals')::integer
ORDER BY r.captured_at,r.task_id LIMIT 12`, site, connection, revision, remote, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []SEOSourceRecapture
	for rows.Next() {
		var item SEOSourceRecapture
		if err := rows.Scan(&item.Site, &item.Task); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (d *DB) CreateSEOSourceRecaptureTask(ctx context.Context, r SEOSourceRecapture) (*Task, error) {
	var raw, source []byte
	err := d.QueryRowContext(ctx, `SELECT prior.record,source.record `+seoSourceRecaptureAdmission+` AND (r.site_id,r.task_id)=($1,$2)`, r.Site, r.Task).
		Scan(&raw, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var detail SEOTaskDetails
	var prior SEOContentRun
	if err := json.Unmarshal(raw, &detail); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(source, &prior); err != nil {
		return nil, err
	}
	req := SEOTaskRequest{SiteID: r.Site, Goal: detail.Goal, Kind: SEOWorkflowKind, Paths: detail.Scope.Paths, Content: &prior.SEOContentRequest}
	_, task, err := d.createSEOSharedTask(ctx, req, "wordpress-source-"+r.Task, "", "", nil, &r, nil, nil, nil, nil)
	return task, err
}

func bindSEOSourceRecapture(ctx context.Context, tx *sql.Tx, r *SEOSourceRecapture, run *SEOContentRun) error {
	if run.SiteID != r.Site || run.Mode != "update" || run.ReleasePolicy == nil || run.Original == nil {
		return ErrSEOAutonomousConflict
	}
	var previous, capture []byte
	err := tx.QueryRowContext(ctx, `SELECT source.record,captured.record `+seoSourceRecaptureAdmission+`
 AND (r.site_id,r.task_id,r.page_id,r.page_version_id)=($1,$2,$3,$4) AND source.target_path=$5`,
		r.Site, r.Task, run.PageID, run.PageVersion, run.TargetPath).Scan(&previous, &capture)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOAutonomousConflict
	}
	if err != nil {
		return err
	}
	var prior SEOContentRun
	var evidence struct {
		SourceType string                `json:"source_type"`
		SourceTask string                `json:"source_task_id"`
		Observed   SEOReleaseObservation `json:"observed_wordpress"`
		Public     wordpress.PublicPage  `json:"public_page"`
	}
	captured, err := originalSEOContent(capture, run.TargetURL)
	if err != nil || json.Unmarshal(previous, &prior) != nil || json.Unmarshal(capture, &evidence) != nil ||
		prior.SiteID != r.Site || prior.TaskID != r.Task || prior.PageID != run.PageID ||
		prior.PageVersion == "" || prior.PageVersion == run.PageVersion || prior.TargetURL != run.TargetURL ||
		prior.Policy.ID != run.Policy.ID || prior.Policy.Revision != run.Policy.Revision ||
		!run.ReleasePolicy.Authorizes(prior.ReleasePolicy) ||
		evidence.SourceType != "wordpress_source_recapture" || evidence.SourceTask != r.Task ||
		evidence.Observed.URL != run.TargetURL || evidence.Observed.Status != "publish" || evidence.Observed.At.IsZero() ||
		!wordpress.ValidHash(evidence.Observed.Hash) || !wordpress.ValidHash(evidence.Observed.Version) ||
		evidence.Public.URL != run.TargetURL || evidence.Public.Status != 200 || evidence.Public.BodyStatus != "matched" ||
		!sameSEOOriginalContent(captured, run.Original) || !validSEOSourceRecapture(&prior, captured) {
		return ErrSEOAutonomousConflict
	}
	run.RefreshedFrom = r.Task
	return nil
}
