package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func exerciseSEORecoveryMonitoring(t *testing.T, s *Server, wp *seoReleaseWorkflowFixture,
	site db.SEOSite, initial, updated db.SEOSharedTask, detail func(string) db.SEOSharedTask) {
	t.Helper()
	ctx, pg := t.Context(), s.m.pg
	scheduler := newScheduler(s)
	operation := updated.Releases[0]
	monitorAt := func(hours int) db.SEOReleaseDue {
		for _, row := range detail(updated.ID).Monitoring {
			if row.Operation == operation.ID && row.Hours == hours {
				return row
			}
		}
		return db.SEOReleaseDue{}
	}
	scheduler.scheduleTasks(ctx)
	waitSEOAcceptance(t, "the recovered update's immediate monitor", func() bool {
		item := monitorAt(0)
		return item.Observation != nil && item.Observation.Status == "observed"
	})

	// Use old, non-admissible operations to fill one batch. The WordPress
	// operation used by the monitor below was genuinely executed and verified.
	var draft string
	for _, row := range initial.Releases {
		if row.Action == wordpress.StageDraft {
			draft = row.ID
		}
	}
	bad := []string{draft}
	for _, action := range []string{wordpress.UpdateReleased, wordpress.RestoreRelease} {
		id := uuid.NewString()
		_, err := pg.ExecContext(ctx, `INSERT INTO seo.release_operations
(site_id,id,task_id,target_path,approval_id,policy_id,policy_revision,connection_id,connection_revision,
 action,parent_id,issued_at,expires_at,fence_hash,payload,before_fields)
SELECT site_id,$3::uuid,task_id,'/never-admit/',approval_id,policy_id,policy_revision,connection_id,connection_revision,$4,
 CASE WHEN $4='restore_release_update' THEN op.id END,clock_timestamp()-INTERVAL '2 days',
 clock_timestamp()-INTERVAL '1 day',fence_hash,
 convert_to(jsonb_set(jsonb_set(jsonb_set(convert_from(payload,'UTF8')::jsonb,'{grant,release_id}',to_jsonb($3::uuid::text)),
   '{grant,allowed_action}',to_jsonb($4::text)),'{path}','"/never-admit/"')::text,'UTF8'),
 CASE WHEN $4='update_published_post' THEN '{}'::jsonb END
FROM seo.release_operations op WHERE (site_id,op.id)=($1,$2)`, site.ID, draft, id, action)
		if err != nil {
			t.Fatal(err)
		}
		bad = append(bad, id)
	}
	for _, id := range bad {
		if _, err := pg.ExecContext(ctx, `INSERT INTO seo.release_monitor_schedules(site_id,operation_id,hours_after,due_at)
SELECT $1,$2,hours,clock_timestamp()-INTERVAL '1 hour' FROM unnest(ARRAY[0,24,168,672]) AS hours`, site.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pg.ExecContext(ctx, `INSERT INTO seo.release_monitor_schedules(site_id,operation_id,hours_after,due_at)
VALUES($1,$2,672,clock_timestamp()-INTERVAL '1 minute')`, site.ID, operation.ID); err != nil {
		t.Fatal(err)
	}
	candidates, err := pg.PendingReleaseMonitoring(ctx)
	if err != nil || len(candidates) != 12 {
		t.Fatalf("expected a full batch ahead of the healthy site candidate: %d, %v", len(candidates), err)
	}
	for _, row := range candidates {
		if row.Operation == operation.ID {
			t.Fatal("healthy candidate appeared ahead of all invalid candidates")
		}
	}
	scheduler.scheduleTasks(ctx)
	candidates, err = pg.PendingReleaseMonitoring(ctx)
	if err != nil || len(candidates) != 1 || candidates[0].Operation != operation.ID || candidates[0].Hours != 672 {
		t.Fatalf("invalid candidates still occupied the next batch: %+v, %v", candidates, err)
	}
	var stopped int
	if err := pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.release_monitor_admission_attempts
WHERE site_id=$1 AND next_attempt_at IS NULL AND reason='authority_changed'`, site.ID).Scan(&stopped); err != nil || stopped != 12 {
		t.Fatalf("invalid admissions did not retain their terminal reasons: %d, %v", stopped, err)
	}

	writes := wp.transport.posts.Load()
	wp.transport.failPublicOnce.Store(true)
	recoveryCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	scheduler.tick = 300 * time.Millisecond
	go scheduler.Run(recoveryCtx)
	waitSEOAcceptance(t, "the final monitoring interval to wait for a retry", func() bool {
		item := monitorAt(672)
		return item.Recovery != nil && item.Recovery.Attempts == 1 && item.Recovery.NextAt != nil
	})
	waitSEOAcceptance(t, "the final monitoring interval to collect after a transient failure", func() bool {
		item := monitorAt(672)
		return item.Status == "completed" && item.Observation != nil && item.Observation.Status == "observed"
	})
	monitor := detail(monitorAt(672).Task)
	if monitor.Workflow == nil || len(monitor.Workflow.Stages) != 2 ||
		monitor.Workflow.Stages[0].Output == nil || monitor.Workflow.Stages[0].Output.Error != "public_page_unavailable" ||
		monitor.Workflow.Stages[1].State != "succeeded" || wp.transport.posts.Load() != writes {
		t.Fatal("monitoring retry did not preserve the original attempt or stayed writable")
	}
}

func exerciseSEOReservedRestore(t *testing.T, s *Server, wp *seoReleaseWorkflowFixture, site db.SEOSite,
	base, path string, call seoAcceptanceCall, detail func(string) db.SEOSharedTask) {
	t.Helper()
	writes := wp.transport.posts.Load()
	wp.transport.emptyAfterCommit.Store(true)
	defer wp.transport.holdPublicResponse.Store(nil)
	request, err := json.Marshal(db.SEOTaskRequest{
		Goal: "Refine the captured article with the additional evidence", Content: &db.SEOContentRequest{Mode: "update", TargetPath: path, Language: "en"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var submitted db.SEOSharedTask
	if err := json.Unmarshal(call("POST", base+"/autonomous/tasks", string(request), "r601-reserved-restore", 202), &submitted); err != nil || submitted.ID == "" {
		t.Fatalf("could not start the update with a reserved recovery slot: %v", err)
	}
	recoveryCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	scheduler := newScheduler(s)
	scheduler.tick = 300 * time.Millisecond
	go scheduler.Run(recoveryCtx)
	var result db.SEOSharedTask
	waitSEOAcceptance(t, "the update and its conditional recovery under the daily limit", func() bool {
		result = detail(submitted.ID)
		return result.State == "completed" || result.State == "failed"
	})
	var update, restored db.SEOReleaseSummary
	for _, row := range result.Releases {
		switch row.Action {
		case wordpress.UpdateReleased:
			update = row
		case wordpress.RestoreRelease:
			restored = row
		}
	}
	if result.State != "completed" || update.Status != "restored" || restored.Status != "verified" ||
		restored.Receipt == nil || restored.Receipt.Parent != update.ID || restored.Receipt.After != update.Grant.Before ||
		wp.transport.posts.Load() != writes+2 {
		t.Fatalf("the reserved update and exact conditional restore did not both commit: %s / %s / %s", result.EndReason, update.Status, restored.Status)
	}
	var settlement string
	if err := s.m.pg.QueryRowContext(t.Context(), `SELECT outcome FROM seo.release_restore_settlements
WHERE (site_id,operation_id)=($1,$2)`, site.ID, update.ID).Scan(&settlement); err != nil || settlement != "consumed" {
		t.Fatalf("restore did not consume the atomically reserved slot: %s, %v", settlement, err)
	}
	waitSEOAcceptance(t, "monitoring for the verified restoration", func() bool {
		for _, row := range detail(submitted.ID).Monitoring {
			if row.Operation == restored.ID && row.Hours == 0 && row.Status == "completed" && row.Observation != nil {
				return true
			}
		}
		return false
	})
}

func exerciseSEORevokedDraft(t *testing.T, s *Server, wp *seoReleaseWorkflowFixture, site db.SEOSite,
	base string, previous db.SEOReleaseSettings, call seoAcceptanceCall, detail func(string) db.SEOSharedTask) {
	t.Helper()
	var workspace db.SEOReleaseWorkspace
	if err := json.Unmarshal(call("GET", base+"/autonomous/releases", "", "", 200), &workspace); err != nil || workspace.Policy == nil {
		t.Fatalf("read release policy before revocation test: %v", err)
	}
	previous.DailyPublishes, previous.DailyOperations = 2, 8
	change, err := json.Marshal(db.SEOReleasePolicyChange{Revision: workspace.Policy.Revision, Settings: previous})
	if err != nil {
		t.Fatal(err)
	}
	call("PUT", base+"/autonomous/release-policy", string(change), "", 200)
	waitSEOAcceptance(t, "the original site task slot to become free", func() bool {
		var busy bool
		err := s.m.pg.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM seo.tasks
WHERE site_id=$1 AND state IN ('queued','running'))`, site.ID).Scan(&busy)
		return err == nil && !busy
	})
	writes := wp.transport.posts.Load()
	wp.transport.timeoutAfterCommit.Store(true)
	defer wp.transport.timeoutAfterCommit.Store(false)
	defer wp.transport.hideReceipts.Store(false)
	var submitted db.SEOSharedTask
	if err := json.Unmarshal(call("POST", base+"/autonomous/tasks",
		`{"goal":"Prepare a separately scoped draft","content":{"mode":"create","target_path":"/r601-revoked/","language":"en"}}`,
		"r601-revocation", 202), &submitted); err != nil || submitted.ID == "" {
		t.Fatalf("admit the draft under its site policy: %v", err)
	}
	retryCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	scheduler := newScheduler(s)
	scheduler.tick = 300 * time.Millisecond
	go scheduler.Run(retryCtx)
	var result db.SEOSharedTask
	waitSEOAcceptance(t, "a committed draft whose receipt is temporarily unavailable", func() bool {
		result = detail(submitted.ID)
		if result.State == "completed" || result.State == "failed" {
			if result.Workflow != nil {
				for _, attempt := range result.Workflow.Stages {
					if attempt.Output != nil && (attempt.Output.Error != "" || attempt.Type == db.SEOReleaseStage) {
						t.Logf("%s %s %s %s", attempt.Key, attempt.State, attempt.Output.Error, attempt.Output.Result)
					}
				}
			}
			t.Fatalf("draft closed before receipt recovery: %s", result.EndReason)
		}
		return result.AutonomousApproval != nil && len(result.Releases) == 1 &&
			result.Releases[0].Status == "delivery_unknown" && result.Releases[0].Recovery != nil
	})
	call("POST", base+"/autonomous/approvals/"+result.AutonomousApproval.ID+"/revoke",
		`{"reason":"fixture revoked during recovery"}`, "", 200)
	wp.transport.hideReceipts.Store(false)
	waitSEOAcceptance(t, "read-only draft verification after revocation", func() bool {
		result = detail(submitted.ID)
		return result.State == "completed" || result.State == "failed"
	})
	if len(result.Releases) != 1 || result.Releases[0].Status != "verified" || result.Releases[0].Action != wordpress.StageDraft ||
		result.Releases[0].Observed == nil || result.Releases[0].Observed.Status != "draft" ||
		result.Workflow == nil || result.Workflow.Recovery != "wordpress_release_blocked" ||
		wp.transport.posts.Load() != writes+1 {
		t.Fatal("revocation did not permit read-only verification while blocking publication")
	}
}
