package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/google/uuid"
)

func TestSEOTemplateDispatchWaitSurvivesHostRetryLimitAndTaskDeadline(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_template_dispatch")
	ctx := t.Context()
	tx, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	w, err := lockSEOWorkflow(ctx, tx, f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE seo.task_stages SET current_attempt=false WHERE shared_task_id=$1`, w.shared); err != nil {
		t.Fatal(err)
	}
	spec := workflowSystemStage(SEOTemplatePublishStage, SEOWordPressRole, "隔离主题回执核对", []string{"/"}, 1, nil)
	spec.ContractVersion, spec.TokenBudget, spec.DependsOn = seoHostStageContract, 0, []string{}
	if err := insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0, SEOTemplatePublishStage,
		w.generation, SEOHostMaxAttempts, spec, SEOModelSnapshot{}); err != nil {
		t.Fatal(err)
	}
	op := uuid.NewString()
	if err := reserveSEOTemplateDispatch(&SEOBridgeTx{q: tx, ctx: ctx}, w, op, "native", "apply"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.d.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE public.tasks SET first_run_at=clock_timestamp()-interval '31 minutes',
deadline_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, f.task.ID)
	if terminal, err := f.d.ExpireSEOWorkflow(ctx, f.task.ID); err != nil || terminal != nil {
		t.Fatalf("existing operation expired with the original task deadline: %+v %v", terminal, err)
	}
	claim := f.claim(spec.Key)
	if _, err := f.d.SEOTemplateDispatch(ctx, f.task.ID, claim.stage.Intent, "stale-token", op, "apply"); !errors.Is(err, ErrIntentClaimLost) {
		t.Fatalf("stale worker accessed dispatch: %v", err)
	}
	if err := f.d.RecordSEOTemplateDispatch(ctx, f.task.ID, claim.stage.Intent, claim.token, op, "apply", "delivery_unknown", "receipt_temporarily_unavailable"); err != nil {
		t.Fatal(err)
	}
	out := SEOWorkflowOutput{Error: "template_delivery_unknown", Retry: true}
	if terminal, err := f.d.FinishSEOWorkflowStage(ctx, f.task.ID, claim.stage.Intent, claim.token, out); err != nil || terminal != nil {
		t.Fatalf("host retry limit closed unsettled operation: %+v %v", terminal, err)
	}
	var sends, events, revision int
	var next bool
	if err := f.d.QueryRowContext(ctx, `SELECT d.attempts,(SELECT count(*) FROM seo.template_dispatch_events e WHERE e.operation_id=d.operation_id),
s.revision,d.next_at>clock_timestamp() AND retry.ready_at>clock_timestamp()
FROM seo.template_dispatches d JOIN seo.task_stages s ON (s.site_id,s.seo_task_id)=(d.site_id,d.task_id) AND s.current_attempt
JOIN seo.host_stage_retries retry ON retry.stage_id=s.id WHERE d.operation_id=$1 AND d.state='delivery_unknown'`, op).
		Scan(&sends, &events, &revision, &next); err != nil || sends != 0 || events != 2 || revision != SEOHostMaxAttempts+1 || !next {
		t.Fatalf("dispatch did not preserve the original no-send retry: sends=%d events=%d revision=%d waiting=%t err=%v", sends, events, revision, next, err)
	}
	f.noClaim()
}

func TestSEOTemplateReviewCycleUsesImmutableEvidenceIDs(t *testing.T) {
	due := SEOTemplateImplementationDue{Policy: SEOTemplateDiscoveryPolicy{Revision: 1}, SourceDigest: "unchanged",
		Evidence: map[string]string{"/": "first", "/archive/": "archive"}}
	key := due.IdempotencyKey("same bytes")
	due.Evidence = map[string]string{"/archive/": "archive", "/": "first"}
	if due.IdempotencyKey("same bytes") != key {
		t.Fatal("reordered evidence changed the operation key")
	}
	due.Evidence["/"] = "new-confirmed-observation"
	if due.IdempotencyKey("same bytes") == key {
		t.Fatal("a newer review cycle was blocked by an old task")
	}
}

func TestSEOTemplateFileRestoreSettlesBothDispatches(t *testing.T) {
	for _, previous := range []bool{false, true} {
		name := "atomic"
		if previous {
			name = "legacy_interrupted"
		}
		t.Run(name, func(t *testing.T) {
			testSEOTemplateFileRestoreSettlement(t, name, previous)
		})
	}
}

func testSEOTemplateFileRestoreSettlement(t *testing.T, name string, previous bool) {
	f := newWorkflowLedgerFixture(t, "seo_restore_"+name)
	ctx := t.Context()
	sqlTx, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlTx.Rollback()
	w, err := lockSEOWorkflow(ctx, sqlTx, f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := sqlTx.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE seo.task_stages SET current_attempt=false WHERE shared_task_id=$1`, w.shared)
	spec := workflowSystemStage(SEOTemplatePublishStage, SEOWordPressRole, "主题恢复终态核对", []string{"/"}, 1, nil)
	spec.ContractVersion, spec.TokenBudget, spec.DependsOn = seoHostStageContract, 0, []string{}
	if err := insertSEOWorkflowStage(ctx, sqlTx, w.site, w.task, w.shared, w.exploration, 0,
		SEOTemplatePublishStage, w.generation, 1, spec, SEOModelSnapshot{}); err != nil {
		t.Fatal(err)
	}
	actor := uuid.NewString()
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES($1,'restore-fixture','$argon2id$v=19$fixture',now())`, actor)
	exec(`INSERT INTO seo.template_discovery_policies(site_id,revision,actor_id,membership_revision,settings)
VALUES($1,1,$2,1,'{}')`, w.site, actor)
	exec(`INSERT INTO seo.template_implementation_runs(site_id,task_id,policy_revision,record) VALUES($1,$2,1,'{}')`, w.site, w.task)
	exec(`INSERT INTO seo.template_candidates(site_id,task_id,revision,candidate_sha256,record) VALUES($1,$2,1,$3,'{}')`,
		w.site, w.task, strings.Repeat("a", 64))
	receipt := themeartifact.Receipt{Operation: uuid.NewString(), Source: strings.Repeat("b", 64),
		Target: strings.Repeat("c", 64), Payload: strings.Repeat("d", 64), State: "restored"}
	release, err := json.Marshal(SEOTemplateFileRelease{
		Artifact: themeartifact.Artifact{ID: receipt.Operation, Source: receipt.Source, Target: receipt.Target},
		Payload:  receipt.Payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO seo.template_file_releases(site_id,task_id,revision,operation_id,record) VALUES($1,$2,1,$3,$4)`,
		w.site, w.task, receipt.Operation, release)
	for _, action := range []string{"apply", "restore"} {
		if err := reserveSEOTemplateDispatch(&SEOBridgeTx{q: sqlTx, ctx: ctx}, w, receipt.Operation, "file", action); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE seo.template_dispatches SET state='readback_pending',attempts=1 WHERE operation_id=$1`, receipt.Operation)
	if previous {
		raw, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO seo.template_file_release_events(site_id,task_id,event,record) VALUES($1,$2,'restored',$3)`, w.site, w.task, raw)
		exec(`WITH interrupted AS (
UPDATE seo.template_dispatches SET state='restored' WHERE operation_id=$1 AND action='apply' RETURNING *)
INSERT INTO seo.template_dispatch_events(site_id,operation_id,action,state,attempt,reason)
SELECT site_id,operation_id,action,state,attempts,reason FROM interrupted`, receipt.Operation)
	}
	if err := sqlTx.Commit(); err != nil {
		t.Fatal(err)
	}
	interrupted := f.claim(spec.Key)
	ageClaimHeartbeat(t, f.d, interrupted.stage.Intent, IntentClaimTTL+time.Second)
	mustResetRunning(t, f.d.Exploration(w.exploration), 1)
	restarted := f.claim(spec.Key)
	if interrupted.token == restarted.token {
		t.Fatal("restarted host reused the initial claim")
	}
	if previous {
		if settled, err := f.d.ReconcileSEOTemplateFileRestore(ctx, w.shared, restarted.stage.Intent, restarted.token, receipt.Operation); err != nil || !settled {
			t.Fatalf("restarting the reserved host stage did not reconcile recorded restore: %t %v", settled, err)
		}
	} else {
		invalid := receipt
		invalid.Target = receipt.Source
		if err := f.d.CompleteSEOTemplateFileRestore(ctx, w.shared, restarted.stage.Intent, restarted.token, invalid); !errors.Is(err, ErrSEOReleaseAuthority) {
			t.Fatalf("unbound restore receipt was accepted: %v", err)
		}
		if err := f.d.CompleteSEOTemplateFileRestore(ctx, w.shared, restarted.stage.Intent, restarted.token, receipt); err != nil {
			t.Fatal(err)
		}
	}
	if settled, err := f.d.ReconcileSEOTemplateFileRestore(ctx, w.shared, restarted.stage.Intent, restarted.token, receipt.Operation); err != nil || !settled {
		t.Fatalf("restore settlement could not be replayed: %t %v", settled, err)
	}
	out := SEOWorkflowOutput{Result: json.RawMessage(`{"status":"template_release_restored"}`)}
	if closed, err := f.d.FinishSEOWorkflowStage(ctx, w.shared, restarted.stage.Intent, restarted.token, out); err != nil || closed == nil {
		t.Fatalf("restored host stage could not close: %+v %v", closed, err)
	}
	var restored, exhausted, writes, events int
	err = f.d.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE state='restored'),
count(*) FILTER (WHERE state='exhausted'),sum(attempts),
(SELECT count(*) FROM seo.template_dispatch_events WHERE operation_id=$1 AND state='restored')
FROM seo.template_dispatches WHERE operation_id=$1`, receipt.Operation).Scan(&restored, &exhausted, &writes, &events)
	if err != nil || restored != 2 || exhausted != 0 || writes != 2 || events != 2 {
		t.Fatalf("restore settlement changed sends or produced inconsistent events: restored=%d exhausted=%d sends=%d events=%d err=%v",
			restored, exhausted, writes, events, err)
	}
}
