package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

type SEOBridgeApproval struct {
	ID            string           `json:"id"`
	Status        string           `json:"status"`
	Version       int              `json:"version"`
	Task          string           `json:"task_id"`
	Proposal      string           `json:"proposal_id"`
	Type          string           `json:"proposal_type"`
	Revision      int              `json:"proposal_revision"`
	Expires       time.Time        `json:"expires_at"`
	Actions       []SEOBridgeScope `json:"actions"`
	Approver      string           `json:"approver_id,omitempty"`
	Decided       *time.Time       `json:"decided_at,omitempty"`
	requester     string
	requesterKind string
	count         int
	dependencies  int
	QAValid       bool            `json:"-"`
	Source        json.RawMessage `json:"-"`
	ProposalData  json.RawMessage `json:"-"`
}

type SEOBridgeScope struct {
	ID                 string `json:"action_id"`
	Type               string `json:"action_type"`
	Locator            string `json:"locator"`
	PageID             string `json:"target_page_id"`
	PageVersion        string `json:"target_page_version_id"`
	PlannedPath        string `json:"planned_path"`
	DestinationID      string `json:"link_destination_page_id"`
	DestinationVersion string `json:"link_destination_page_version_id"`
	BeforeHash         string `json:"expected_before_hash"`
	AfterHash          string `json:"approved_after_hash"`
	PayloadHash        string `json:"operation_payload_hash"`
}

// The decision, its personal receipt, and the current site membership must
// represent the same approved revision. Authorization also locks the member.
const seoBridgeCurrentApprovalDecision = `SELECT d.actor_id,d.created_at
FROM seo.approval_decisions d
JOIN seo.approval_decision_receipts r
ON (r.site_id,r.approval_id,r.approval_version,r.decision_id,r.actor_ref)=(d.site_id,d.approval_id,d.version,d.id,d.actor_id)
JOIN seo.site_memberships m ON (m.site_id,m.account_id)=(r.site_id,r.actor_id)
JOIN seo.accounts u ON u.id=m.account_id
WHERE d.site_id=a.site_id AND d.approval_id=a.id AND d.version=a.version
AND a.status='approved' AND d.decision='approved' AND d.actor_kind='account'
AND a.record->'requester'->>'kind'='account' AND d.actor_id<>a.record->'requester'->>'id'
AND m.revoked_at IS NULL AND u.status='active' AND m.role IN ('site_owner','seo_approver')
AND (m.revision,m.role)=(r.membership_revision,r.membership_role)`

func (x *SEOBridgeTx) Approval(id string) (SEOBridgeApproval, error) {
	var a SEOBridgeApproval
	var raw []byte
	err := x.q.QueryRowContext(x.ctx, `SELECT a.id,a.status,a.version,a.qa_task_id,a.proposal_id,a.proposal_type,
a.proposal_revision,a.expires_at,COALESCE(a.record->'requester'->>'id',''),COALESCE(a.record->'requester'->>'kind',''),
a.action_count,a.dependency_count,
COALESCE(d.actor_id,''),d.created_at,
COALESCE((SELECT jsonb_agg(record ORDER BY ordinal) FROM seo.approval_actions WHERE site_id=a.site_id AND approval_id=a.id),'[]')
FROM seo.approvals a LEFT JOIN LATERAL (`+seoBridgeCurrentApprovalDecision+`) d ON true
WHERE a.site_id=$1 AND a.id=$2 FOR UPDATE OF a`, x.Site.ID, id).
		Scan(&a.ID, &a.Status, &a.Version, &a.Task, &a.Proposal, &a.Type, &a.Revision, &a.Expires,
			&a.requester, &a.requesterKind, &a.count, &a.dependencies, &a.Approver, &a.Decided, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSEOTaskNotFound
	}
	if err == nil {
		err = json.Unmarshal(raw, &a.Actions)
	}
	return a, err
}

type seoProposalTables struct{ root, revisions, qa string }

var seoBridgeProposals = map[string]seoProposalTables{
	"page_proposal":    {"change_proposals", "change_proposal_revisions", "change_proposal_qa"},
	"body_proposal":    {"body_proposals", "body_proposal_revisions", "body_proposal_qa"},
	"page_enhancement": {"page_enhancements", "page_enhancement_revisions", "page_enhancement_qa"},
}

// AuthorizeApproval rechecks the original approval, independent QA, current
// task state, and the authority of the two people on the existing ledger.
func (x *SEOBridgeTx) AuthorizeApproval(a *SEOBridgeApproval, version int, approved bool) error {
	now, err := x.Clock()
	if err != nil {
		return err
	}
	status := "pending"
	if approved {
		status = "approved"
	}
	if a.Version != version || a.Status != status || !a.Expires.After(now) || x.Site.Status != "active" ||
		a.requesterKind != "account" || !wordpress.ValidID(a.requester) || len(a.Actions) != a.count {
		return ErrSEOBridgeState
	}
	var requesterRole string
	var requesterRevision int
	err = x.q.QueryRowContext(x.ctx, `SELECT m.role,m.revision FROM seo.accounts u
JOIN seo.site_memberships m ON m.account_id=u.id WHERE m.site_id=$1 AND m.account_id=$2
AND m.revoked_at IS NULL AND u.status='active' FOR SHARE OF m,u`, x.Site.ID, a.requester).
		Scan(&requesterRole, &requesterRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOBridgeDenied
	}
	if err != nil {
		return err
	}
	if requesterRole != "site_owner" && requesterRole != "seo_requester" {
		return ErrSEOBridgeDenied
	}
	var fixedRequester int
	err = x.q.QueryRowContext(x.ctx, `SELECT COALESCE(requester_membership_revision,0) FROM seo.approval_lifecycle_policies
WHERE site_id=$1 AND approval_id=$2 FOR SHARE`, x.Site.ID, a.ID).Scan(&fixedRequester)
	if errors.Is(err, sql.ErrNoRows) || err == nil && fixedRequester != requesterRevision {
		return ErrSEOBridgeDenied
	}
	if err != nil {
		return err
	}
	if approved {
		var currentApprover string
		err = x.q.QueryRowContext(x.ctx, `SELECT d.actor_id FROM seo.approvals a
JOIN LATERAL (`+seoBridgeCurrentApprovalDecision+` FOR SHARE OF m,u) d ON true
WHERE a.site_id=$1 AND a.id=$2 AND a.version=$3 FOR UPDATE OF a`,
			x.Site.ID, a.ID, version).Scan(&currentApprover)
		if errors.Is(err, sql.ErrNoRows) || err == nil && currentApprover != a.Approver {
			return ErrSEOBridgeDenied
		}
		if err != nil {
			return err
		}
	}
	tables, ok := seoBridgeProposals[a.Type]
	if !ok {
		return ErrSEOBridgeState
	}
	var taskState string
	var shared sql.NullInt64
	err = x.q.QueryRowContext(x.ctx, `SELECT state,shared_task_id FROM seo.tasks WHERE site_id=$1 AND id=$2`,
		x.Site.ID, a.Task).Scan(&taskState, &shared)
	if err != nil {
		return err
	}
	if taskState != "completed" {
		return ErrSEOBridgeState
	}
	if shared.Valid {
		var state string
		err = x.q.QueryRowContext(x.ctx, `SELECT status FROM public.tasks
WHERE id=$1 AND task_domain='seo' AND deleted_at IS NULL AND NOT paused AND NOT queued FOR SHARE`, shared.Int64).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) || err == nil && state != "done" {
			return ErrSEOBridgeState
		}
		if err != nil {
			return err
		}
	}
	err = x.q.QueryRowContext(x.ctx, `SELECT state FROM seo.tasks WHERE site_id=$1 AND id=$2 FOR SHARE`,
		x.Site.ID, a.Task).Scan(&taskState)
	if err != nil {
		return err
	}
	if taskState != "completed" {
		return ErrSEOBridgeState
	}
	// QA outputs and proposal revisions are the existing versioned artifacts.
	// Require a live QA result for exactly this subject and stage.
	err = x.q.QueryRowContext(x.ctx, `SELECT p.record,v.record,COALESCE(
 q.record->>'status'='passed' AND q.record->>'mode'='live' AND q.record->>'role'='seo_qa' AND
 q.task_id=a.qa_task_id AND p.latest_task_id=a.qa_task_id AND
 q.record->>'revision'=a.proposal_revision::text AND
 t.record->'stages'->-1->>'id'=a.qa_stage_id AND
 t.record->'stages'->-1->>'role'='seo_qa' AND
 t.record->'stages'->-1->>'task_id'=a.qa_task_id AND
 t.record->'stages'->-1->>'state'='completed' AND
 COALESCE(q.record->>'stage_id',q.record->'read'->>'stage_id')=a.qa_stage_id AND
 q.record->>'site_id'=a.site_id AND q.record->>'content_hash'=a.proposal_content_hash
 AND a.record->'qa_binding'->>'qa_mode'='live',false)
FROM seo.approvals a JOIN seo.`+tables.root+` p ON (p.site_id,p.id)=(a.site_id,a.proposal_id)
JOIN seo.`+tables.revisions+` v ON (v.site_id,v.proposal_id,v.revision)=(p.site_id,p.id,p.latest_revision)
JOIN seo.`+tables.qa+` q ON (q.site_id,q.proposal_id,q.revision,q.content_hash)=(v.site_id,v.proposal_id,v.revision,v.content_hash)
JOIN seo.tasks t ON (t.site_id,t.id)=(a.site_id,a.qa_task_id)
WHERE a.site_id=$1 AND a.id=$2 AND v.revision=a.proposal_revision AND v.content_hash=a.proposal_content_hash
FOR SHARE OF p,v,q`, x.Site.ID, a.ID).Scan(&a.Source, &a.ProposalData, &a.QAValid)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !a.QAValid {
		return ErrSEOBridgeState
	}
	if err != nil {
		return err
	}
	return x.approvalDependencies(a)
}

func (x *SEOBridgeTx) approvalDependencies(a *SEOBridgeApproval) error {
	var count int
	var current bool
	err := x.q.QueryRowContext(x.ctx, `SELECT count(*),COALESCE(bool_and(CASE
 WHEN d.kind IN ('source_page','target_page','material_page') THEN EXISTS (
   SELECT 1 FROM seo.pages p WHERE (p.site_id,p.id,p.latest_version_id)=(d.site_id,d.object_id,d.version_id) FOR SHARE)
 WHEN d.kind='body_revision' THEN EXISTS (
   SELECT 1 FROM seo.body_proposals p WHERE (p.site_id,p.id,p.latest_revision)=(d.site_id,d.object_id,d.revision) FOR SHARE)
 WHEN d.kind='metadata_revision' THEN EXISTS (
   SELECT 1 FROM seo.change_proposals p WHERE (p.site_id,p.id,p.latest_revision)=(d.site_id,d.object_id,d.revision) FOR SHARE)
 WHEN d.kind='parent_report' THEN EXISTS (
   SELECT 1 FROM seo.reports p WHERE (p.site_id,p.id,p.latest_version)=(d.site_id,d.object_id,d.revision) FOR SHARE)
 WHEN d.kind IN ('material_collection','material_analysis','material_qa') THEN EXISTS (
   SELECT 1 FROM seo.material_sets p WHERE (p.site_id,p.id)=(d.site_id,d.object_id) AND p.qa->>'status'='passed'
   AND NOT EXISTS (SELECT 1 FROM seo.material_sets newer WHERE newer.site_id=p.site_id AND newer.previous_id=p.id
       AND newer.qa->>'status'='passed' AND
       (newer.collection->>'content_hash',newer.analysis->>'content_hash') IS DISTINCT FROM
       (p.collection->>'content_hash',p.analysis->>'content_hash')) FOR SHARE)
 WHEN d.kind='qa' THEN d.object_id=$3
 ELSE true END),false)
FROM seo.approval_dependencies d WHERE d.site_id=$1 AND d.approval_id=$2`, x.Site.ID, a.ID, a.Task).Scan(&count, &current)
	if err == nil && (count != a.dependencies || !current) {
		err = ErrSEOBridgeState
	}
	return err
}

func (x *SEOBridgeTx) PageVersion(pageID, version string) (string, json.RawMessage, error) {
	var path string
	var record json.RawMessage
	err := x.q.QueryRowContext(x.ctx, `SELECT p.url_key,v.record FROM seo.pages p JOIN seo.page_versions v
ON (v.site_id,v.page_id,v.id)=(p.site_id,p.id,p.latest_version_id)
WHERE p.site_id=$1 AND p.id=$2 AND v.id=$3 FOR SHARE OF p,v`, x.Site.ID, pageID, version).Scan(&path, &record)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSEOBridgeState
	}
	return path, record, err
}

type SEOBridgeDecision struct {
	Status  string `json:"decision"`
	Version int    `json:"expected_version"`
	Note    string `json:"review_note"`
}

func (x *SEOBridgeTx) Decide(a SEOBridgeApproval, m SEOBridgeMember, decision SEOBridgeDecision, key string) error {
	if !m.Reviewer() || a.requesterKind != "account" || m.ID == a.requester {
		return ErrSEOBridgeDenied
	}
	hash := wordpress.Digest([]any{"ApprovalDecision@1", x.Site.ID, a.ID, m.ID, decision})
	var prior string
	err := x.q.QueryRowContext(x.ctx, `SELECT request_hash FROM seo.approval_decision_receipts WHERE site_id=$1 AND idempotency_key=$2
UNION ALL SELECT request_hash FROM seo.approval_lifecycle_receipts WHERE site_id=$1 AND idempotency_key=$2`, x.Site.ID, key).Scan(&prior)
	if err == nil {
		if prior == hash {
			return nil
		}
		return ErrSEOBridgeState
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	status := decision.Status
	if status == "revoked" {
		if a.Status != "approved" || decision.Version != a.Version {
			return ErrSEOBridgeState
		}
	} else if status == "approved" || status == "rejected" {
		if err := x.AuthorizeApproval(&a, decision.Version, false); err != nil {
			return err
		}
	} else {
		return ErrSEOBridgeState
	}
	now, err := x.Clock()
	if err != nil {
		return err
	}
	event := uuid.NewString()
	_, err = x.q.ExecContext(x.ctx, `UPDATE seo.approvals SET status=$3,version=version+1 WHERE site_id=$1 AND id=$2`,
		x.Site.ID, a.ID, status)
	if err != nil {
		return err
	}
	reason := map[string]string{"approved": "scope_confirmed", "rejected": "scope_mismatch", "revoked": "reviewer_revoked"}[status]
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.approval_events(id,site_id,approval_id,version,event_type,status,actor_kind,actor_id,reason_code,created_at)
VALUES($1,$2,$3,$4,$5,$5,'account',$6,$7,$8)`, event, x.Site.ID, a.ID, a.Version+1, status, m.ID, reason, now)
	if err != nil {
		return err
	}
	const policy = "seo-site-roles-v1"
	if status == "revoked" {
		_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.approval_lifecycle_receipts
(site_id,approval_id,approval_version,event_id,action,actor_id,membership_role,membership_revision,permission_policy,idempotency_key,request_hash,review_note)
VALUES($1,$2,$3,$4,'revoked',$5,$6,$7,$8,$9,$10,$11)`, x.Site.ID, a.ID, a.Version+1, event, m.ID, m.Role, m.Revision, policy, key, hash, decision.Note)
		return err
	}
	id := uuid.NewString()
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.approval_decisions(id,site_id,approval_id,version,decision,actor_kind,actor_id,created_at)
VALUES($1,$2,$3,$4,$5,'account',$6,$7)`, id, x.Site.ID, a.ID, a.Version+1, status, m.ID, now)
	if err == nil {
		_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.approval_decision_receipts
(site_id,approval_id,approval_version,decision_id,actor_id,membership_role,membership_revision,permission_policy,idempotency_key,request_hash,review_note)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, x.Site.ID, a.ID, a.Version+1, id, m.ID, m.Role, m.Revision, policy, key, hash, decision.Note)
	}
	return err
}

func (x *SEOBridgeTx) ApprovalDraftDependency(approval string) (json.RawMessage, error) {
	var raws []json.RawMessage
	rows, err := x.q.QueryContext(x.ctx, `SELECT r.record
FROM seo.approval_dependencies d JOIN seo.body_proposal_revisions r
ON (r.site_id,r.proposal_id,r.revision,r.content_hash,r.context_hash)=(d.site_id,d.object_id,d.revision,d.content_hash,d.version_id)
WHERE d.site_id=$1 AND d.approval_id=$2 AND d.kind='body_revision' LIMIT 2 FOR SHARE OF r`, x.Site.ID, approval)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw json.RawMessage
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		raws = append(raws, raw)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(raws) != 1 {
		return nil, ErrSEOBridgeState
	}
	return raws[0], nil
}
