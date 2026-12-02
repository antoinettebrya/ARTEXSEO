package server

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func (f *wpFixture) verifyApprovalVersion(c db.SEOBridgeConnection, client wordpress.Connector, draft int64) {
	f.t.Helper()
	post, err := client.ReadPost(f.t.Context(), draft)
	if err != nil || post.Title.Raw == nil {
		f.t.Fatal("cannot read the approval fixture draft", err)
	}
	fixture := *f
	// The requester has review permission, and the operator is a different account.
	fixture.requester = f.member("fixture-reapproval-requester", "site_owner", wpFixtureSite)
	reviewerB := f.member("fixture-reapproval-reviewer", "seo_approver", wpFixtureSite)
	before := f.transport.posts.Load()

	parentSubject, scope := fixture.seedTitleProposal(c, post, "Parent approval title", "update_title")
	parent := fixture.insertApproval(parentSubject, scope, "")
	parentRoute := wpFixtureRoute + "/approvals/" + parent
	f.assertCurrentApproval(parent, "pending", 1, "")
	f.request("POST", parentRoute+"/decision", fixture.requester,
		db.SEOBridgeDecision{Status: "approved", Version: 1}, uuid.NewString(), 403, nil)
	f.approve(parent)
	f.assertCurrentApproval(parent, "approved", 2, f.reviewer)
	parentPlan := f.preflight(parent, 200)
	if !parentPlan.CanExecute {
		f.t.Fatal("the parent plan was already ineligible before revocation")
	}
	f.request("POST", parentRoute+"/decision", f.reviewer,
		db.SEOBridgeDecision{Status: "revoked", Version: 2}, uuid.NewString(), 200, nil)
	f.assertCurrentApproval(parent, "revoked", 3, "")
	history := f.approvalHistory(parent)
	f.request("POST", parentRoute+"/decision", reviewerB,
		db.SEOBridgeDecision{Status: "approved", Version: 3}, uuid.NewString(), 409, nil)

	const title = "Child approval title"
	child := fixture.seedTitleReapproval(parent, parentSubject, scope, *post.Title.Raw, title)
	childRoute := wpFixtureRoute + "/approvals/" + child
	f.assertCurrentApproval(child, "pending", 1, "")
	var linked bool
	err = f.pg.QueryRow(`SELECT EXISTS(
SELECT 1 FROM seo.approval_reapprovals r
JOIN seo.approvals parent ON (parent.site_id,parent.id)=(r.site_id,r.supersedes_approval_id)
JOIN seo.approvals child ON (child.site_id,child.id)=(r.site_id,r.approval_id)
JOIN seo.change_proposal_qa qa ON (qa.site_id,qa.proposal_id,qa.revision)=(child.site_id,child.proposal_id,child.proposal_revision)
WHERE r.site_id=$1 AND parent.id=$2 AND child.id=$3 AND r.parent_status='revoked' AND r.parent_version=3
AND r.parent_content_hash=parent.proposal_content_hash AND child.proposal_id=parent.proposal_id
AND child.proposal_revision=parent.proposal_revision+1 AND child.qa_task_id<>parent.qa_task_id
AND child.qa_stage_id<>parent.qa_stage_id AND qa.task_id=child.qa_task_id
AND qa.record->>'stage_id'=child.qa_stage_id
AND child.record->'requester'->>'id'=$4)`, wpFixtureSite, parent, child, fixture.requester).Scan(&linked)
	if err != nil || !linked {
		f.t.Fatal("reapproval is missing its revoked parent or independent QA", err)
	}
	f.request("POST", childRoute+"/decision", fixture.requester,
		db.SEOBridgeDecision{Status: "approved", Version: 1}, uuid.NewString(), 403, nil)
	f.request("POST", childRoute+"/decision", reviewerB,
		db.SEOBridgeDecision{Status: "approved", Version: 1}, uuid.NewString(), 200, nil)
	f.assertCurrentApproval(child, "approved", 2, reviewerB)
	f.assertCurrentApproval(parent, "revoked", 3, "")
	if f.approvalHistory(parent) != history {
		f.t.Fatal("the child changed the parent's events or personal receipts")
	}
	if _, err := f.pg.Exec(`UPDATE seo.approval_decision_receipts SET review_note='changed'
WHERE site_id=$1 AND approval_id=$2 AND approval_version=2`, wpFixtureSite, parent); err == nil {
		f.t.Fatal("the parent's decision receipt was mutable")
	}

	childPlan := f.preflight(child, 200)
	if !childPlan.CanExecute || childPlan.Hash == parentPlan.Hash {
		f.t.Fatal("reapproval did not bind a distinct current plan")
	}
	f.run(parent, uuid.NewString(), parentPlan, 409)
	f.run(parent, uuid.NewString(), childPlan, 409)
	f.run(child, uuid.NewString(), parentPlan, 409)
	f.request("POST", childRoute+"/execute", f.owner, wpExecuteRequest{Version: 1, Hash: childPlan.Hash}, uuid.NewString(), 400, nil)
	f.request("POST", childRoute+"/execute", f.owner, wpExecuteRequest{Version: 3, Hash: childPlan.Hash}, uuid.NewString(), 409, nil)
	if f.transport.posts.Load() != before {
		f.t.Fatal("an invalid approval request sent a WordPress POST")
	}

	result := f.run(child, uuid.NewString(), childPlan, 202)
	proof := f.proof(result.ID)
	updated, err := client.ReadPost(f.t.Context(), draft)
	if err != nil || updated.Title.Raw == nil || *updated.Title.Raw != title ||
		result.Status != "verified" || result.ApprovalID != child || result.ApprovalVersion != 2 ||
		proof.Remote == nil || proof.Remote.ApprovalID != child || proof.Remote.ApprovalVersion != 2 ||
		f.transport.posts.Load() != before+1 {
		f.t.Fatalf("child approval did not execute exactly once under its own version: %+v %v", result, err)
	}
}

func (f *wpFixture) seedTitleReapproval(parent string, subject wpFixtureApprovalSubject, scope db.SEOBridgeScope, before, after string) string {
	f.t.Helper()
	// A new proposal revision carries its own completed QA task and stage.
	subject.revision++
	subject.task = uuid.NewString()
	subject.stage = uuid.NewString()
	subject.content = wordpress.Digest([]string{before, after})
	subject.inputs = wordpress.Digest([]string{subject.inputs, subject.task})
	f.seedTask(subject.task, "page_proposal", subject.stage)
	f.seedTitleRevision(subject, before, after)
	f.exec(`UPDATE seo.change_proposals SET latest_revision=$3,latest_task_id=$4
WHERE site_id=$1 AND id=$2`, wpFixtureSite, subject.proposal, subject.revision, subject.task)
	scope.ID, scope.AfterHash, scope.PayloadHash = uuid.NewString(), wordpress.Digest(after), subject.content
	return f.insertApproval(subject, scope, parent)
}

func (f *wpFixture) assertCurrentApproval(id, status string, version int, reviewer string) {
	f.t.Helper()
	var approval db.SEOBridgeApproval
	f.request("GET", wpFixtureRoute+"/approvals/"+id, f.viewer, nil, "", 200, &approval)
	if approval.ID != id || approval.Status != status || approval.Version != version || approval.Approver != reviewer ||
		(approval.Decided != nil) != (reviewer != "") {
		f.t.Fatalf("incorrect current approval identity: %+v", approval)
	}
}

func (f *wpFixture) approvalHistory(id string) string {
	f.t.Helper()
	var history string
	err := f.pg.QueryRow(`SELECT jsonb_build_object('approval_receipt',d,'revocation_receipt',r,'events',
(SELECT jsonb_agg(e ORDER BY e.version) FROM seo.approval_events e WHERE (e.site_id,e.approval_id)=(d.site_id,d.approval_id)))::text
FROM seo.approval_decision_receipts d JOIN seo.approval_lifecycle_receipts r USING (site_id,approval_id)
WHERE d.site_id=$1 AND d.approval_id=$2 AND d.approval_version=2 AND r.approval_version=3
AND r.action='revoked' AND d.actor_id=$3 AND r.actor_id=$3`, wpFixtureSite, id, f.reviewer).Scan(&history)
	if err != nil {
		f.t.Fatal("missing parent approval or revocation receipt", err)
	}
	return history
}

func (f *wpFixture) verifyApprovalMembership(c db.SEOBridgeConnection, client wordpress.Connector, draft int64) {
	f.t.Helper()
	post, err := client.ReadPost(f.t.Context(), draft)
	if err != nil || post.Title.Raw == nil {
		f.t.Fatal("cannot read the membership fixture draft", err)
	}
	changes := []struct{ name, statement string }{
		{"role_changed", `UPDATE seo.site_memberships SET role='read_only',revision=revision+1,updated_at=now()
WHERE site_id=$1 AND account_id=$2`},
		{"revision_changed", `UPDATE seo.site_memberships SET revision=revision+1,updated_at=now()
WHERE site_id=$1 AND account_id=$2`},
		{"membership_revoked", `UPDATE seo.site_memberships SET revoked_at=now(),revision=revision+1,updated_at=now()
WHERE site_id=$1 AND account_id=$2`},
		{"account_disabled", `UPDATE seo.accounts SET status='disabled',disabled_at=now(),auth_version=auth_version+1
WHERE id=(SELECT account_id FROM seo.site_memberships WHERE site_id=$1 AND account_id=$2)`},
	}
	for _, member := range []string{"requester", "reviewer"} {
		for _, change := range changes {
			name := member + "_" + change.name
			f.t.Run(name, func(t *testing.T) {
				fixture := *f
				fixture.t = t
				// Use a linked child and separate accounts so changes are permanent within the case.
				fixture.requester = fixture.member("fixture-requester-"+name, "seo_requester", wpFixtureSite)
				fixture.reviewer = fixture.member("fixture-reviewer-"+name, "seo_approver", wpFixtureSite)
				subject, scope := fixture.seedTitleProposal(c, post, "Parent "+name, "update_title")
				parent := fixture.insertApproval(subject, scope, "")
				f.approve(parent)
				fixture.request("POST", wpFixtureRoute+"/approvals/"+parent+"/decision", f.reviewer,
					db.SEOBridgeDecision{Status: "revoked", Version: 2}, uuid.NewString(), 200, nil)
				id := fixture.seedTitleReapproval(parent, subject, scope, *post.Title.Raw, "Membership change "+name)
				fixture.approve(id)
				plan := fixture.preflight(id, 200)
				if !plan.CanExecute {
					t.Fatal("membership regression requires a valid initial approval")
				}

				actor := fixture.requester
				if member == "reviewer" {
					actor = fixture.reviewer
				}
				before := f.transport.posts.Load()
				fixture.exec(change.statement, wpFixtureSite, actor)
				fixture.preflight(id, 403)
				fixture.run(id, uuid.NewString(), plan, 403)
				if f.transport.posts.Load() != before {
					t.Fatal("an invalid personal approval sent a WordPress POST")
				}
			})
		}
	}
}

func (f *wpFixture) verifyDailyActionBudget() {
	f.t.Helper()
	tx, err := f.pg.BeginSEOBridge(f.t.Context(), wpFixtureSite, "")
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Close()
	policy := f.s.wpPilot().SEOBridgePilot
	var used int
	err = f.pg.QueryRow(`SELECT COALESCE(sum(action_count),0) FROM seo.cms_executions
WHERE site_id=$1 AND created_at>=date_trunc('day',clock_timestamp(),'UTC')`, wpFixtureSite).Scan(&used)
	if err != nil || used <= 0 || used >= policy.MaxDaily {
		f.t.Fatalf("standalone budget fixture is outside the daily quota: %d %v", used, err)
	}
	remaining := policy.MaxDaily - used
	if err := tx.Pilot(policy, remaining); err != nil {
		f.t.Fatal("the final actions should fit the budget", err)
	}
	if err := tx.Pilot(policy, remaining+1); !errors.Is(err, db.ErrSEOBridgeDenied) {
		f.t.Fatal("accepted execution above the daily budget", err)
	}
}

func (f *wpFixture) verifyConcurrentEdits(c db.SEOBridgeConnection, client wordpress.Connector, draft int64) {
	f.t.Helper()
	ctx := f.t.Context()
	post, err := client.ReadPost(ctx, draft)
	if err != nil || post.Title.Raw == nil {
		f.t.Fatal("missing the common remote version", err)
	}
	type result struct {
		title string
		code  int
		err   error
	}
	start := make(chan struct{})
	out := make(chan result, 2)
	for _, title := range []string{"Concurrent isolated title A", "Concurrent isolated title B"} {
		cmd := wpTestCommand(c, post, "post", "update_title", wpFieldChange("title", *post.Title.Raw, title))
		go func() {
			<-start
			now := time.Now()
			code, err := client.Send(ctx, cmd, 1, now, now.Add(7*time.Second))
			out <- result{title, code, err}
		}()
	}
	close(start)
	var winner string
	conflicts := 0
	for range 2 {
		r := <-out
		switch {
		case r.code == http.StatusCreated && r.err == nil && winner == "":
			winner = r.title
		case r.code == http.StatusConflict && errors.Is(r.err, wordpress.ErrConflict):
			conflicts++
		default:
			f.t.Fatalf("unexpected concurrent dispatch outcome: %d %v", r.code, r.err)
		}
	}
	after, err := client.ReadPost(ctx, draft)
	if err != nil || conflicts != 1 || winner == "" || after.Title.Raw == nil || *after.Title.Raw != winner {
		f.t.Fatal("compare-and-swap did not preserve the winning WordPress edit", err)
	}
}
