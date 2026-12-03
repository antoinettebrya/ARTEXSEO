package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

type SEOReleaseTx struct {
	*SEOBridgeTx
	run   *SEOContentRun
	claim string
}

func (d *DB) BeginSEORelease(ctx context.Context, shared, intent int64, claim string) (*SEOReleaseTx, error) {
	tx, w, err := d.beginSEOHost(ctx, shared, intent, claim, SEOReleaseStage)
	if err != nil {
		return nil, err
	}
	if w.content == nil || w.content.ReleasePolicy == nil {
		tx.Close()
		return nil, ErrSEOTaskInactive
	}
	return &SEOReleaseTx{tx, w.content, claim}, nil
}

func (d *DB) beginSEOHost(ctx context.Context, shared, intent int64, claim, kind string) (*SEOBridgeTx, lockedSEOWorkflow, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, lockedSEOWorkflow{}, err
	}
	w, err := lockSEOWorkflow(ctx, tx, shared)
	if err == nil {
		var stage SEOWorkflowStage
		stage, err = lockWorkflowIntent(ctx, tx, w, intent, claim)
		if err == nil && (stage.Type != kind) {
			err = ErrSEOTaskInactive
		}
	}
	if err == nil {
		var id string
		err = tx.QueryRowContext(ctx, `SELECT id FROM seo.sites WHERE id=$1 FOR UPDATE`, w.site).Scan(&id)
	}
	if err == nil {
		var site SEOConsoleSite
		site, err = readSEOConsoleSite(ctx, tx, w.site, "")
		if err == nil {
			return &SEOBridgeTx{tx, ctx, site}, w, nil
		}
	}
	tx.Rollback()
	return nil, w, err
}

func (x *SEOReleaseTx) Run() SEOContentRun { return *x.run }

func (x *SEOReleaseTx) releaseTargetAuthority(action string) error {
	run, policy := x.run, x.run.ReleasePolicy
	if x.Site.Status != "active" || !policy.allows(run.TargetPath, action) {
		return ErrSEOReleaseAuthority
	}
	if run.TopicAdmission == "" {
		if !slices.Contains(x.Site.Paths, run.TargetPath) || !slices.Contains(policy.Paths, run.TargetPath) {
			return ErrSEOReleaseAuthority
		}
		return nil
	}
	if !wordpress.ValidID(run.TopicAdmission) || action != wordpress.StageDraft && action != wordpress.PublishDraft ||
		!policy.allowsTopicPath(run.TargetPath) {
		return ErrSEOReleaseAuthority
	}
	return requireSEOTopicAdmission(x.ctx, x.q, run)
}

// ReleaseCapability intersects the frozen site create authorization with the
// authenticated bridge's local routing capability for this exact target.
func (x *SEOReleaseTx) ReleaseCapability(action string, identity wordpress.ReleaseIdentity) bool {
	if !slices.Contains(identity.Actions, action) || action == wordpress.StageDraft && !slices.Contains(identity.Actions, wordpress.PublishDraft) {
		return false
	}
	run := x.run
	return run.TopicAdmission == "" || (action == wordpress.StageDraft || action == wordpress.PublishDraft) &&
		identity.Permalink == run.ReleasePolicy.CreatePermalink && identity.AllowsCreate(run.TargetPath)
}

func (x *SEOReleaseTx) ReleaseAuthority(action string) (*SEOAutonomousApproval, *SEOArticleVersion, error) {
	run := x.run
	p := run.ReleasePolicy
	if err := x.releaseTargetAuthority(action); err != nil {
		return nil, nil, err
	}
	current, err := x.ReleasePolicy()
	if err != nil {
		return nil, nil, err
	}
	if !current.Authorizes(p) {
		return nil, nil, ErrSEOReleaseAuthority
	}
	if err := p.currentOwner(x.ctx, x.q); err != nil {
		return nil, nil, err
	}
	a, err := x.autonomousApproval(run)
	if err != nil {
		return nil, nil, err
	}
	if a == nil {
		return nil, nil, ErrSEOAutonomousConflict
	}
	proof := SEOAutonomousProof{ApprovalID: a.ID, ApprovalVersion: a.Version, SiteID: a.SiteID,
		ProposalRevision: a.ProposalRevision, PolicyRevision: a.PolicyRevision, TargetRevision: a.TargetRevision,
		QAHash: a.QAHash, ContentHash: a.ContentHash, SourceHash: a.SourceHash, Action: run.Action}
	ev, err := x.validateAutonomousApproval(run, a, proof)
	if err != nil {
		return nil, nil, err
	}
	if a.ImageManifest != nil {
		selected, err := ApprovedSEOImages(x.ctx, x.q, run, a.ProposalRevision, ev.article.Draft)
		if err != nil {
			return nil, nil, err
		}
		if !slices.Equal(selected, a.ImageManifest.Images) {
			return nil, nil, ErrSEOAutonomousConflict
		}
	}
	if err := validateSEOReleaseCost(x.ctx, x.q, run, 0, SEOModelPrice{}); err != nil {
		return nil, nil, err
	}
	return a, ev.article, nil
}

type SEOReleaseExecution struct {
	Command      wordpress.ReleaseCommand
	Payload      []byte
	FenceHash    string
	BeforeFields *wordpress.ReleaseFields
	SendUntil    *time.Time
	Summary      SEOReleaseSummary
}

type SEOReleaseSummary struct {
	ID       string                    `json:"operation_id"`
	Task     string                    `json:"task_id"`
	Path     string                    `json:"path"`
	Action   string                    `json:"action"`
	Status   string                    `json:"status"`
	Reason   string                    `json:"reason,omitempty"`
	Grant    *wordpress.Grant          `json:"grant,omitempty"`
	Receipt  *wordpress.ReleaseReceipt `json:"receipt,omitempty"`
	Observed *SEOReleaseObservation    `json:"readback,omitempty"`
	SentAt   *time.Time                `json:"send_started_at,omitempty"`
	Public   *wordpress.PublicPage     `json:"public_page,omitempty"`
	Recovery *SEORecovery              `json:"recovery,omitempty"`
}

type SEOReleaseObservation struct {
	URL           string    `json:"url"`
	Version       string    `json:"remote_version"`
	Hash          string    `json:"fields_hash"`
	Status        string    `json:"post_status"`
	Modified      string    `json:"modified_gmt,omitempty"`
	At            time.Time `json:"observed_at"`
	FeaturedMedia *int64    `json:"featured_media,omitempty"`
}

// Applies to queries which join an operation or run's exact immutable policy
// as bound. Every subsequent authority change ends that authorization.
const seoLaterReleaseAuthority = `later.site_id=bound.site_id AND later.revision>bound.revision
 AND (later.id,COALESCE(later.authority_revision,later.revision)) <>
     (bound.id,COALESCE(bound.authority_revision,bound.revision))`

const seoReleaseSelect = `SELECT op.payload,op.fence_hash,op.before_fields,
COALESCE(event.record,'{}'::jsonb),LEAST(revoked.revoked_at,policy.revoked_at),send.started_at,send.window_end,recovery.record
FROM seo.release_operations op
JOIN seo.release_policy_versions bound ON (bound.site_id,bound.id,bound.revision)=(op.site_id,op.policy_id,op.policy_revision)
LEFT JOIN seo.release_revocations revoked
ON (revoked.site_id,revoked.operation_id)=(op.site_id,op.id)
LEFT JOIN seo.release_send_evidence send ON (send.site_id,send.operation_id)=(op.site_id,op.id)
LEFT JOIN LATERAL (` + seoHostRecoverySelect + `
 WHERE stage.site_id=op.site_id AND stage.seo_task_id=op.task_id AND stage.stage_type='release' AND stage.current_attempt
) recovery ON true
LEFT JOIN LATERAL (
    SELECT min(later.created_at) AS revoked_at FROM seo.release_policy_versions later
    WHERE ` + seoLaterReleaseAuthority + `
) policy ON true
LEFT JOIN LATERAL (
    SELECT record FROM seo.release_execution_events WHERE (site_id,operation_id)=(op.site_id,op.id)
    ORDER BY CASE event WHEN 'restored' THEN 9 WHEN 'verified' THEN 8 WHEN 'conflict' THEN 7 WHEN 'revoked' THEN 6
        WHEN 'denied' THEN 5 WHEN 'not_executed' THEN 4 WHEN 'readback_pending' THEN 3
        WHEN 'delivery_unknown' THEN 2 WHEN 'dispatch' THEN 1 ELSE 0 END DESC
    LIMIT 1
) event ON true WHERE op.site_id=$1`

func (x *SEOBridgeTx) readRelease(where string, args ...any) (*SEOReleaseExecution, error) {
	row := x.q.QueryRowContext(x.ctx, seoReleaseSelect+" AND "+where, append([]any{x.Site.ID}, args...)...)
	return scanSEORelease(row)
}

func scanSEORelease(row seoRowScanner) (*SEOReleaseExecution, error) {
	var out SEOReleaseExecution
	var before, record, recovery []byte
	var revoked *time.Time
	var sentAt *time.Time
	err := row.Scan(&out.Payload, &out.FenceHash, &before, &record, &revoked, &sentAt, &out.SendUntil, &recovery)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(out.Payload, &out.Command); err != nil {
		return nil, err
	}
	if len(before) != 0 {
		if err := json.Unmarshal(before, &out.BeforeFields); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal(record, &out.Summary); err != nil {
		return nil, err
	}
	if len(recovery) > 0 {
		if err := json.Unmarshal(recovery, &out.Summary.Recovery); err != nil {
			return nil, err
		}
	}
	g := out.Command.Grant
	g.Revoked = revoked
	out.Summary.Grant = &g
	out.Summary.ID, out.Summary.Task, out.Summary.Action, out.Summary.Path = g.ID, g.Task, g.Action, out.Command.Path
	out.Summary.SentAt = sentAt
	if out.Summary.Status == "" || out.Summary.Status == "reserved" && sentAt != nil {
		out.Summary.Status = "dispatch"
	}
	return &out, nil
}

func (x *SEOBridgeTx) ReleaseOperation(id string) (*SEOReleaseExecution, error) {
	if !wordpress.ValidID(id) {
		return nil, ErrSEOTaskNotFound
	}
	return x.readRelease("op.id=$2", id)
}

func (x *SEOReleaseTx) TaskRelease(action string) (*SEOReleaseExecution, error) {
	return x.readRelease("op.task_id=$2 AND op.action=$3", x.run.TaskID, action)
}

func (x *SEOReleaseTx) validUpdateSource(proof *wordpress.ReleaseBody) bool {
	original := x.run.Original
	if original == nil {
		return false
	}
	if proof == nil {
		return !original.KeepsWordPressSlots()
	}
	if proof.Contract == wordpress.MediaBodyContract && x.run.HasImagePlan() {
		if original.WordPressBodyHash == "" {
			return !original.KeepsWordPressSlots() && wordpress.ValidHash(proof.Source)
		}
		return wordpress.ValidHash(original.WordPressBodyHash) && proof.Source == original.WordPressBodyHash
	}
	return original.KeepsWordPressSlots() && wordpress.ValidHash(original.WordPressBodyHash) &&
		proof.Contract == wordpress.BodyContract && proof.Source == original.WordPressBodyHash
}

func (x *SEOReleaseTx) ReserveRelease(c SEOBridgeConnection, identity wordpress.ReleaseIdentity, a *SEOAutonomousApproval,
	action string, before wordpress.ReleaseObject, after wordpress.ReleaseFields, parent string, proof *wordpress.ReleaseBody, media *wordpress.ReleaseMedia) (*SEOReleaseExecution, error) {
	run, policy := x.run, x.run.ReleasePolicy
	if err := x.releaseTargetAuthority(action); err != nil {
		return nil, err
	}
	if a.SiteID != run.SiteID || a.TaskID != run.TaskID || c.Site != run.SiteID ||
		c.Remote != identity.Remote || c.Status != "verified" || !x.ReleaseCapability(action, identity) {
		return nil, ErrSEOReleaseAuthority
	}
	if media != nil {
		if err := x.checkMediaRelease(c, identity, a, before, after, proof, media); err != nil {
			return nil, err
		}
	} else if a.ImageManifest != nil || proof != nil && (identity.Body != wordpress.BodyContract || proof.Contract != wordpress.BodyContract ||
		proof.Source != wordpress.Hash([]byte(before.Fields.Content)) || action != wordpress.UpdateReleased && action != wordpress.RestoreRelease) {
		return nil, ErrSEOReleaseAuthority
	}
	if action == wordpress.UpdateReleased && !x.validUpdateSource(proof) {
		return nil, ErrSEOReleaseAuthority
	}
	if err := x.CheckReleaseReservation(action, parent); err != nil {
		return nil, err
	}
	now, err := x.Clock()
	if err != nil {
		return nil, err
	}
	now = now.Truncate(time.Second)
	holdForRestore := action == wordpress.UpdateReleased && policy.Rollback
	contract, grantContract := wordpress.PublishContract, wordpress.ReleaseGrant
	if media != nil {
		contract = wordpress.MediaPublishContract
	}
	beforeHash := before.Fields.Hash()
	if action == wordpress.StageDraft {
		contract, grantContract = wordpress.DraftContract, wordpress.DraftPermit
		if media != nil {
			contract = wordpress.MediaDraftContract
		}
		beforeHash = wordpress.FieldsHash(nil)
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("artexseo-release/"+run.SiteID+"/"+run.TaskID+"/"+a.ID+"/"+action)).String()
	grant := wordpress.Grant{ID: id, Contract: grantContract, Approval: a.ID, ApprovalVersion: a.Version,
		Site: run.SiteID, Task: run.TaskID, Admission: run.TopicAdmission, Proposal: a.ProposalID, ProposalRevision: a.ProposalRevision,
		Policy: policy.ID, PolicyRevision: policy.Revision, ContentHash: a.ContentHash, SourceHash: a.SourceHash, QAHash: a.QAHash,
		Remote: c.Remote, Connection: c.ID, ConnectionRevision: c.Revision, Capability: identity.Revision, ObjectType: "post",
		ObjectID: before.ID, ObjectVersion: before.Version, Before: beforeHash, After: after.Hash(), Action: action,
		Key: wordpress.Hash([]byte(id)), Issued: now, Expires: minSEOReleaseTime(now.Add(2*time.Minute), a.ExpiresAt.Truncate(time.Second))}
	if !grant.Expires.After(now.Add(8 * time.Second)) {
		return nil, ErrSEOReleaseAuthority
	}
	command := wordpress.ReleaseCommand{Contract: contract, Grant: grant, Path: run.TargetPath, Fields: after, Parent: parent, Body: proof, Media: media}
	body, err := json.Marshal(command)
	if err != nil {
		return nil, err
	}
	var beforeRaw []byte
	if action == wordpress.UpdateReleased {
		beforeRaw, err = json.Marshal(before.Fields)
		if err != nil {
			return nil, err
		}
	}
	fence := wordpress.Hash([]byte(x.claim))
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.release_operations
(site_id,id,task_id,approval_id,policy_id,policy_revision,connection_id,connection_revision,action,parent_id,issued_at,expires_at,
fence_hash,payload,before_fields,target_path) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,'')::uuid,$11,$12,$13,$14,$15,$16)`,
		grant.Site, id, grant.Task, grant.Approval, grant.Policy, grant.PolicyRevision, grant.Connection, grant.ConnectionRevision,
		action, parent, grant.Issued, grant.Expires, fence, body, beforeRaw, run.TargetPath)
	if err != nil {
		return nil, err
	}
	op, err := x.ReleaseOperation(id)
	if err != nil {
		return nil, err
	}
	err = x.RecordRelease(op, "reserved", "", nil, nil)
	if err == nil && holdForRestore {
		day := now.UTC().Truncate(24 * time.Hour)
		_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.release_restore_holds(site_id,operation_id,budget_day,expires_at)
VALUES($1,$2,$3,$4)`, run.SiteID, id, day.Format(time.DateOnly),
			minSEOReleaseTime(now.Add(15*time.Minute), day.Add(24*time.Hour)))
	}
	if err == nil && action == wordpress.RestoreRelease {
		_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.release_restore_settlements(site_id,operation_id,outcome)
VALUES($1,$2,'consumed')`, run.SiteID, parent)
	}
	return op, err
}

func (x *SEOReleaseTx) CheckReleaseReservation(action, parent string) error {
	run, policy := x.run, x.run.ReleasePolicy
	var unresolved bool
	err := x.q.QueryRowContext(x.ctx, `SELECT EXISTS (
 SELECT 1 FROM seo.release_operations prior WHERE prior.site_id=$1 AND prior.task_id<>$2
 AND prior.target_path=$3
 AND NOT EXISTS (SELECT 1 FROM seo.release_execution_events done
    WHERE (done.site_id,done.operation_id)=(prior.site_id,prior.id)
    AND done.event IN ('verified','restored','conflict','denied','revoked','not_executed'))
)`, run.SiteID, run.TaskID, run.TargetPath).Scan(&unresolved)
	if err != nil {
		return err
	}
	if unresolved {
		return ErrSEOReleaseAuthority
	}
	var operations, publishes, updates int
	var holds int
	err = x.q.QueryRowContext(x.ctx, `SELECT count(*),count(*) FILTER (WHERE action='publish_owned_draft'),
 count(*) FILTER (WHERE action IN ('update_published_post','restore_release_update')),
 (SELECT count(*) FROM seo.release_restore_holds h WHERE h.site_id=$1 AND h.expires_at>clock_timestamp()
  AND NOT EXISTS(SELECT 1 FROM seo.release_restore_settlements s WHERE (s.site_id,s.operation_id)=(h.site_id,h.operation_id)))
 FROM seo.release_operations op WHERE site_id=$1 AND issued_at >= `+seoUTCDay+`
 AND NOT EXISTS (SELECT 1 FROM seo.release_execution_events e WHERE (e.site_id,e.operation_id)=(op.site_id,op.id)
    AND e.event IN ('not_executed','revoked'))
 AND NOT EXISTS (SELECT 1 FROM seo.release_execution_events e JOIN seo.release_execution_events r
    USING (site_id,operation_id) WHERE (e.site_id,e.operation_id)=(op.site_id,op.id) AND e.event='denied' AND r.event='reserved')`,
		run.SiteID).Scan(&operations, &publishes, &updates, &holds)
	if err != nil {
		return err
	}
	holdsForCheck := holds
	holdForRestore := action == wordpress.UpdateReleased && policy.Rollback
	if holdForRestore {
		holdsForCheck++
	}
	if action == wordpress.RestoreRelease {
		held, err := x.restoreHold(parent)
		if err != nil {
			return err
		}
		if !held {
			return ErrSEOAutonomousQuota
		}
		holdsForCheck--
	}
	if !hasSEOReleaseQuota(*policy, action, operations+holdsForCheck, publishes, updates+holdsForCheck) {
		return ErrSEOAutonomousQuota
	}
	return nil
}

func hasSEOReleaseQuota(policy SEOReleasePolicy, action string, operations, publishes, updates int) bool {
	switch action {
	case wordpress.StageDraft:
		return operations+2 <= policy.DailyOperations && publishes+1 <= policy.DailyPublishes
	case wordpress.PublishDraft:
		return operations+1 <= policy.DailyOperations && publishes+1 <= policy.DailyPublishes
	case wordpress.UpdateReleased, wordpress.RestoreRelease:
		return operations+1 <= policy.DailyOperations && updates+1 <= policy.DailyUpdates
	default:
		return false
	}
}

func minSEOReleaseTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (x *SEOReleaseTx) AuthorizeReleaseDispatch(op *SEOReleaseExecution) (SEOBridgeConnection, error) {
	var c SEOBridgeConnection
	g := op.Command.Grant
	if g.Site != x.Site.ID || g.Task != x.run.TaskID || g.Admission != x.run.TopicAdmission || op.Command.Path != x.run.TargetPath ||
		op.Summary.Grant.Revoked != nil ||
		op.Summary.Status != "reserved" || op.Summary.SentAt != nil {
		return c, ErrSEOReleaseAuthority
	}
	if g.Action == wordpress.UpdateReleased && !x.validUpdateSource(op.Command.Body) {
		return c, ErrSEOReleaseAuthority
	}
	a, _, err := x.ReleaseAuthority(g.Action)
	if err != nil {
		return c, err
	}
	if g.Approval != a.ID || g.ApprovalVersion != a.Version || g.Proposal != a.ProposalID ||
		g.ProposalRevision != a.ProposalRevision || g.ContentHash != a.ContentHash || g.SourceHash != a.SourceHash ||
		g.QAHash != a.QAHash || g.Policy != x.run.ReleasePolicy.ID || g.PolicyRevision != x.run.ReleasePolicy.Revision {
		return c, ErrSEOReleaseAuthority
	}
	if (a.ImageManifest == nil) != (op.Command.Media == nil) ||
		op.Command.Media != nil && (op.Command.Media.Manifest != a.ImageManifestHash || op.Command.Body == nil ||
			op.Command.Body.Contract != wordpress.MediaBodyContract || op.Command.Fields.FeaturedMedia == nil) {
		return c, ErrSEOReleaseAuthority
	}
	c, err = x.Connection("")
	if err == nil && (c.ID != g.Connection || c.Remote != g.Remote || c.Revision != g.ConnectionRevision ||
		!c.Version2 || c.Status != "verified" || c.Origin != x.Site.Origin) {
		err = ErrSEOReleaseAuthority
	}
	return c, err
}

func (x *SEOBridgeTx) RecordRelease(op *SEOReleaseExecution, event, reason string,
	receipt *wordpress.ReleaseReceipt, observed *SEOReleaseObservation) error {
	summary := op.Summary
	summary.Status, summary.Reason, summary.Receipt, summary.Observed, summary.Grant = event, reason, receipt, observed, nil
	summary.Recovery = nil
	body, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.release_execution_events(site_id,operation_id,event,record)
VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, x.Site.ID, op.Command.Grant.ID, event, body)
	return err
}

func (x *SEOBridgeTx) RevokeRelease(owner SEOBridgeMember, id string) error {
	if !owner.Operator() || owner.ID == "" {
		return ErrSEOBridgeDenied
	}
	op, err := x.ReleaseOperation(id)
	if err != nil {
		return err
	}
	if op == nil || op.Summary.Status == "verified" || op.Summary.Receipt != nil {
		return ErrSEOReleaseAuthority
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.release_revocations(site_id,operation_id,actor_id)
VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, x.Site.ID, id, owner.ID)
	if err == nil && op.Summary.Status == "reserved" {
		err = x.RecordRelease(op, "revoked", "authority_revoked", nil, nil)
	}
	return err
}

func (x *SEOBridgeTx) RememberReleaseObject(c SEOBridgeConnection, path string, object wordpress.ReleaseObject) error {
	return x.rememberReleaseObject(c, path, object, nil)
}

func (x *SEOBridgeTx) RememberPublishedReleaseObject(c SEOBridgeConnection, op *SEOReleaseExecution, object wordpress.ReleaseObject) error {
	grant := op.Command.Grant
	if grant.Admission == "" {
		return x.RememberReleaseObject(c, op.Command.Path, object)
	}
	if grant.Action != wordpress.PublishDraft || grant.ObjectID != object.ID || grant.Site != c.Site || grant.Connection != c.ID ||
		grant.Remote != c.Remote || !wordpress.ValidID(grant.Admission) || object.URL != c.Origin+op.Command.Path {
		return ErrSEOBridgeState
	}
	return x.rememberReleaseObject(c, op.Command.Path, object, &grant)
}

func (x *SEOBridgeTx) rememberReleaseObject(c SEOBridgeConnection, path string, object wordpress.ReleaseObject, topic *wordpress.Grant) error {
	if object.Fields.Status != "publish" || object.Kind != "post" || !wordpress.ValidHash(object.Version) {
		return ErrSEOBridgeState
	}
	if err := x.rememberObjectMapping(c, SEOBridgeObject{Kind: object.Kind, ID: object.ID, Path: path}); err != nil {
		return err
	}
	observation := struct {
		SEOReleaseObservation
		Admission string `json:"topic_admission_id,omitempty"`
		Task      string `json:"task_id,omitempty"`
		Release   string `json:"release_id,omitempty"`
	}{
		SEOReleaseObservation: SEOReleaseObservation{Version: object.Version, Hash: object.Fields.Hash(), Status: object.Fields.Status, Modified: object.Modified, URL: object.URL},
	}
	if topic != nil {
		observation.Admission, observation.Task, observation.Release = topic.Admission, topic.Task, topic.ID
	}
	record, err := json.Marshal(observation)
	if err != nil {
		return err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_object_versions
(site_id,connection_id,object_type,remote_object_id,remote_version,remote_modified_gmt,remote_revision_id,observed_at,record)
VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,0),clock_timestamp(),$8) ON CONFLICT DO NOTHING`,
		c.Site, c.ID, object.Kind, object.ID, object.Version, object.Modified, object.RevisionID, record)
	return err
}
