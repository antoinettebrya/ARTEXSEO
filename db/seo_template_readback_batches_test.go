package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/google/uuid"
)

func TestSEOTemplateReadbackBatchGatesTerminalAndResumes(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_template_readback_batch")
	ctx := t.Context()
	tx, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	task, err := lockSEOWorkflow(ctx, tx, f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE seo.task_stages SET current_attempt=false WHERE shared_task_id=$1`, task.shared)
	spec := workflowSystemStage(SEOTemplatePublishStage, SEOWordPressRole, "批次回读核对", []string{"/"}, 1, nil)
	spec.ContractVersion, spec.TokenBudget, spec.DependsOn = seoHostStageContract, 0, []string{}
	if err := insertSEOWorkflowStage(ctx, tx, task.site, task.task, task.shared, task.exploration, 0,
		SEOTemplatePublishStage, task.generation, 1, spec, SEOModelSnapshot{}); err != nil {
		t.Fatal(err)
	}
	operation, actor := uuid.NewString(), uuid.NewString()
	source := wordpress.Digest("source")
	manifest := SEOTemplateImpactManifest{Site: task.site, Connection: uuid.NewString(), Installation: uuid.NewString(),
		ConnectionRevision: 1, PolicyRevision: 1, Theme: "fixture-theme", ThemeVersion: "1", Adapter: "classic_theme",
		Kind: "classic_css", ObjectKey: source, NativeID: "style.css", SourceVersion: source, Coverage: "complete", DirectoryVersion: source}
	var routes []string
	for i := range 13 {
		route := fmt.Sprintf("/page-%02d/", i)
		routes = append(routes, route)
		manifest.Routes = append(manifest.Routes, SEOTemplateImpactRoute{Path: route, Context: "page", Observation: uuid.NewString(), Relationship: "shared"})
	}
	manifest.Seal()
	encode := func(v any) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	run := SEOTemplateImplementationRun{SEOTemplateImplementationRequest: SEOTemplateImplementationRequest{Impact: &manifest},
		Policy: SEOTemplateImplementationSettings{Routes: routes}}
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES($1,'batch-fixture','$argon2id$v=19$fixture',clock_timestamp())`, actor)
	exec(`INSERT INTO seo.template_discovery_policies(site_id,revision,actor_id,membership_revision,settings)
VALUES($1,1,$2,1,'{}')`, task.site, actor)
	exec(`INSERT INTO seo.template_implementation_runs(site_id,task_id,policy_revision,record) VALUES($1,$2,1,$3)`, task.site, task.task, encode(run))
	exec(`INSERT INTO seo.template_candidates(site_id,task_id,revision,candidate_sha256,record) VALUES($1,$2,1,$3,'{}')`,
		task.site, task.task, wordpress.Digest("candidate"))
	file := SEOTemplateFileRelease{Artifact: themeartifact.Artifact{ID: operation, TemplateEvidence: manifest.Digest}}
	exec(`INSERT INTO seo.template_file_releases(site_id,task_id,revision,operation_id,record) VALUES($1,$2,1,$3,$4)`,
		task.site, task.task, operation, encode(file))
	if err := reserveSEOTemplateDispatch(&SEOBridgeTx{q: tx, ctx: ctx}, task, operation, "file", "apply"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	claim := f.claim(spec.Key)
	receipt := wordpress.Digest("confirmed receipt")
	progress := func(claim workflowClaim, receipt string) (SEOTemplateReadbackProgress, error) {
		return f.d.SEOTemplateReadbackBatches(ctx, task.shared, claim.stage.Intent, claim.token, operation, "apply", receipt)
	}
	verifyBatch := func(claim workflowClaim, paths []string) (SEOTemplateReadbackProgress, error) {
		return f.d.RecordSEOTemplateReadbackBatch(ctx, task.shared, claim.stage.Intent, claim.token,
			operation, "apply", receipt, paths, "verified", "test_batch_complete", "", wordpress.Digest(paths))
	}
	verifyOperation := func(claim workflowClaim) error {
		return f.d.RecordSEOTemplateDispatch(ctx, task.shared, claim.stage.Intent, claim.token, operation, "apply", "verified", "test_readback_complete")
	}
	if _, err := progress(claim, receipt); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("unsent operation admitted for verification: %v", err)
	}
	if _, err := f.d.ExecContext(ctx, `UPDATE seo.template_dispatches SET state='sending',attempts=1 WHERE operation_id=$1`, operation); err != nil {
		t.Fatal(err)
	}
	if p, err := verifyBatch(claim, routes[12:]); !errors.Is(err, ErrSEOReleaseAuthority) || p.Completed != 0 {
		t.Fatalf("out of order batch was accepted: %+v %v", p, err)
	}
	if p, err := verifyBatch(claim, routes[:12]); err != nil || p.Completed != 1 || p.Complete() {
		t.Fatalf("the first batch did not persist independently: %+v %v", p, err)
	}
	if err := verifyOperation(claim); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("missing route verified the whole release: %v", err)
	}
	ageClaimHeartbeat(t, f.d, claim.stage.Intent, IntentClaimTTL+time.Second)
	mustResetRunning(t, f.d.Exploration(task.exploration), 1)
	resumed := f.claim(spec.Key)
	if _, err := progress(claim, receipt); !errors.Is(err, ErrIntentClaimLost) {
		t.Fatalf("old lease read or modified batch state: %v", err)
	}
	if p, err := progress(resumed, receipt); err != nil || !p.Recorded || !slices.Equal(p.Routes, routes[12:]) {
		t.Fatalf("restarted process did not use the same attempt and next route: %+v %v", p, err)
	}
	out := SEOWorkflowOutput{Error: SEOTemplateBatchPending, Retry: true}
	if _, err := f.d.FinishSEOWorkflowStage(ctx, task.shared, resumed.stage.Intent, resumed.token, out); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.ExecContext(ctx, `SELECT pg_sleep(GREATEST(EXTRACT(EPOCH FROM retry.ready_at-clock_timestamp()),0)::double precision)
FROM seo.host_stage_retries retry JOIN seo.task_stages stage ON stage.id=retry.stage_id
WHERE stage.shared_task_id=$1 AND stage.current_attempt`, task.shared); err != nil {
		t.Fatal(err)
	}
	next := f.claim(spec.Key)
	if _, err := progress(next, wordpress.Digest("different receipt")); !errors.Is(err, ErrSEOTemplateReadbackReceiptChanged) {
		t.Fatalf("different receipt inherited prior coverage: %v", err)
	}
	if p, err := verifyBatch(next, routes[12:]); err != nil || p.Completed != 2 || !p.Complete() {
		t.Fatalf("last batch did not close coverage: %+v %v", p, err)
	}
	if err := verifyOperation(next); err != nil {
		t.Fatalf("complete batch evidence could not close the operation: %v", err)
	}
	if _, err := f.d.ExecContext(ctx, `UPDATE seo.template_dispatches SET recover_until=clock_timestamp()-interval '1 second'
WHERE operation_id=$1`, operation); err != nil {
		t.Fatal(err)
	}
	if _, err := progress(next, receipt); !errors.Is(err, ErrSEOTemplateReadbackExpired) {
		t.Fatalf("expired readback lost its distinct terminal reason: %v", err)
	}
}
