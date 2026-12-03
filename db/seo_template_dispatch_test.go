package db

import (
	"errors"
	"testing"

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
