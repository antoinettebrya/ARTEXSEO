package server

import (
	"errors"
	"net/http"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func (f *wpFixture) verifyApprovalVersion(c db.SEOBridgeConnection, client wordpress.Connector, draft int64) {
	f.t.Helper()
	post, err := client.ReadPost(f.t.Context(), draft)
	if err != nil {
		f.t.Fatal(err)
	}
	// Use a requester who otherwise holds reviewer permissions.
	fixture := *f
	fixture.requester = f.owner
	id := fixture.seedTitle(c, post, "Current approval version", "update_title")
	route := wpFixtureRoute + "/approvals/" + id
	f.request("POST", route+"/decision", f.owner,
		db.SEOBridgeDecision{Status: "approved", Version: 1}, uuid.NewString(), 403, nil)
	f.approve(id)
	var original db.SEOBridgeApproval
	f.request("GET", route, f.viewer, nil, "", 200, &original)
	if original.Status != "approved" || original.Version != 2 || original.Approver != f.reviewer || original.Decided == nil {
		f.t.Fatalf("version 2 must expose its reviewer: %+v", original)
	}
	v2Plan := f.preflight(id, 200)
	f.request("POST", route+"/decision", f.reviewer,
		db.SEOBridgeDecision{Status: "revoked", Version: 2}, uuid.NewString(), 200, nil)
	var revoked db.SEOBridgeApproval
	f.request("GET", route, f.viewer, nil, "", 200, &revoked)
	if revoked.Status != "revoked" || revoked.Version != 3 || revoked.Approver != "" || revoked.Decided != nil {
		f.t.Fatalf("revocation still exposes a previous reviewer: %+v", revoked)
	}

	reviewer := f.member("fixture-reviewer-b", "seo_approver", wpFixtureSite)
	// The existing lifecycle only allows reapproval through a new Approval@1.
	f.request("POST", route+"/decision", reviewer,
		db.SEOBridgeDecision{Status: "approved", Version: 3}, uuid.NewString(), 409, nil)
	decision := f.seedVersionFour(id, reviewer)
	var unreceipted db.SEOBridgeApproval
	f.request("GET", route, f.viewer, nil, "", 200, &unreceipted)
	if unreceipted.Approver != "" || unreceipted.Decided != nil {
		f.t.Fatal("a current decision without its personal receipt became authoritative")
	}
	f.request("POST", route+"/preflight", f.owner, wpExecuteRequest{Version: 4}, "", 403, nil)
	f.exec(`INSERT INTO seo.approval_decision_receipts
(site_id,approval_id,approval_version,decision_id,actor_id,membership_role,membership_revision,permission_policy,idempotency_key,request_hash,review_note)
VALUES($1,$2,4,$3,$4,'seo_approver',1,'seo-site-roles-v1',$5,$6,'')`, wpFixtureSite, id, decision, reviewer,
		uuid.NewString(), wordpress.Digest(decision))
	var current db.SEOBridgeApproval
	f.request("GET", route, f.viewer, nil, "", 200, &current)
	if current.Status != "approved" || current.Version != 4 || current.Approver != reviewer || current.Decided == nil {
		f.t.Fatalf("version 4 returned the wrong reviewer: %+v", current)
	}

	var historicalReviewer string
	err = f.pg.QueryRow(`SELECT r.actor_id::text FROM seo.approval_decision_receipts r
JOIN seo.approval_events e ON (e.site_id,e.approval_id,e.version)=(r.site_id,r.approval_id,r.approval_version)
WHERE r.site_id=$1 AND r.approval_id=$2 AND e.status='approved' AND e.version=2`,
		wpFixtureSite, id).Scan(&historicalReviewer)
	if err != nil || historicalReviewer != f.reviewer {
		f.t.Fatalf("lost the version 2 historical decision: %q %v", historicalReviewer, err)
	}
	if _, err := f.pg.Exec(`UPDATE seo.approval_decision_receipts SET review_note='changed'
WHERE site_id=$1 AND approval_id=$2 AND approval_version=2`, wpFixtureSite, id); err == nil {
		f.t.Fatal("historical decision receipt was mutable")
	}
	before := f.transport.sends.Load()
	f.run(id, uuid.NewString(), v2Plan, 409)

	var v4Plan wpFixturePreflight
	f.request("POST", route+"/preflight", f.owner, wpExecuteRequest{Version: 4}, "", 200, &v4Plan)
	if !v4Plan.CanExecute || v4Plan.Hash == v2Plan.Hash {
		f.t.Fatal("version 4 did not get an independent plan")
	}
	request := wpExecuteRequest{Version: 4, Hash: v4Plan.Hash}
	for _, actor := range []string{reviewer, f.owner} {
		f.exec("UPDATE seo.site_memberships SET revision=2 WHERE site_id=$1 AND account_id=$2", wpFixtureSite, actor)
		f.request("POST", route+"/execute", f.owner, request, uuid.NewString(), 403, nil)
		f.exec("UPDATE seo.site_memberships SET revision=1 WHERE site_id=$1 AND account_id=$2", wpFixtureSite, actor)
	}
	f.exec("UPDATE seo.accounts SET status='disabled',disabled_at=clock_timestamp() WHERE id=$1", reviewer)
	f.request("POST", route+"/execute", f.owner, request, uuid.NewString(), 403, nil)
	f.exec("UPDATE seo.accounts SET status='active',disabled_at=NULL WHERE id=$1", reviewer)
	if f.transport.sends.Load() != before {
		f.t.Fatal("execution sent before the current reviewer and requester were authorized")
	}
	var result db.SEOBridgeExecution
	f.request("POST", route+"/execute", f.owner, request, uuid.NewString(), 202, &result)
	proof := f.proof(result.ID)
	if result.Status != "verified" || result.ApprovalVersion != 4 || proof.Remote == nil || proof.Remote.ApprovalVersion != 4 ||
		f.transport.sends.Load() != before+1 {
		f.t.Fatalf("version 4 did not execute under the current approval: %+v", result)
	}
}

// Load a version-4 history snapshot into this test's isolated database. The
// normal state guard is restored in the same transaction. The event and
// decision still pass the ledger constraints.
func (f *wpFixture) seedVersionFour(approval, reviewer string) string {
	f.t.Helper()
	tx, err := f.pg.BeginTx(f.t.Context(), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string, args ...any) {
		f.t.Helper()
		if _, err := tx.ExecContext(f.t.Context(), query, args...); err != nil {
			f.t.Fatal(err)
		}
	}
	exec("ALTER TABLE seo.approvals DISABLE TRIGGER approval_state_guard")
	exec("UPDATE seo.approvals SET version=4,status='approved' WHERE site_id=$1 AND id=$2 AND version=3 AND status='revoked'",
		wpFixtureSite, approval)
	exec(`INSERT INTO seo.approval_events(id,site_id,approval_id,version,event_type,status,actor_kind,actor_id,reason_code,created_at)
VALUES($1,$2,$3,4,'approved','approved','account',$4,'scope_confirmed',clock_timestamp())`,
		uuid.NewString(), wpFixtureSite, approval, reviewer)
	decision := uuid.NewString()
	exec(`INSERT INTO seo.approval_decisions(id,site_id,approval_id,version,decision,actor_kind,actor_id,created_at)
VALUES($1,$2,$3,4,'approved','account',$4,clock_timestamp())`, decision, wpFixtureSite, approval, reviewer)
	exec("SET CONSTRAINTS ALL IMMEDIATE")
	exec("ALTER TABLE seo.approvals ENABLE TRIGGER approval_state_guard")
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	return decision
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
