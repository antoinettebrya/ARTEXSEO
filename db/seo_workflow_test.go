package db

import (
	"encoding/json"
	"errors"
	"testing"
)

type workflowLedgerFixture struct {
	t     *testing.T
	d     *DB
	task  *Task
	seoID string
	site  string
}

type workflowClaim struct {
	stage SEOClaimedWorkflowStage
	token string
}

func newWorkflowLedgerFixture(t *testing.T, database string) workflowLedgerFixture {
	t.Helper()
	d := seoModelTestDB(t, scratchDSN(t, database))
	ctx := t.Context()
	for range 2 {
		if err := d.MigrateSEOSharedTasks(ctx); err != nil {
			t.Fatal(err)
		}
	}
	site := SEOSite{ID: "workflow-site", Name: "Workflow site", Origin: "https://workflow.example", Pages: []string{"/", "/news"}}
	if _, err := d.RegisterSEOSite(ctx, site); err != nil {
		t.Fatal(err)
	}
	profile, err := d.SaveProfile(&LLMProfile{Name: "workflow fixture", Format: "ollama", Model: "frozen-model"})
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{SEOMasterRole: "main", SEOPlanningRole: "planner", SEOResearchRole: "worker",
		SEOKeywordRole: "worker", SEOTechnicalRole: "worker"}
	for key, role := range roles {
		if err := d.SeedSEOAgent(ctx, SEOAgentSeed{Key: key, Name: key, Role: role, Enabled: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: key, PrimaryProfileID: profile}); err != nil {
			t.Fatal(err)
		}
	}
	req := SEOTaskRequest{SiteID: site.ID, Goal: "Find useful search signals", Kind: SEOWorkflowKind}
	id, task, err := d.CreateSEOSharedTask(ctx, req, "workflow-admission")
	if err != nil || task == nil || !task.Queued {
		t.Fatalf("atomic admission: %v", err)
	}
	if replay, second, err := d.CreateSEOSharedTask(ctx, req, "workflow-admission"); err != nil || replay != id || second != nil {
		t.Fatalf("idempotent admission: %q %v", replay, err)
	}
	if _, err := d.GetSEOSharedTask(ctx, "other-site", id); !errors.Is(err, ErrSEOTaskNotFound) {
		t.Fatalf("cross-site task read: %v", err)
	}
	f := workflowLedgerFixture{t: t, d: d, task: task, seoID: id, site: site.ID}
	f.noClaim()
	if err := d.Dequeue(task.ID, false); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f workflowLedgerFixture) claim(key string) workflowClaim {
	f.t.Helper()
	id, token, err := f.d.ClaimSEOWorkflowIntent(f.t.Context(), f.task.ID, "fixture-worker")
	if err != nil || id == 0 || token == "" {
		f.t.Fatalf("claim %s: %d %v", key, id, err)
	}
	stage, err := f.d.LoadSEOWorkflowStage(f.t.Context(), f.task.ID, id)
	if err != nil || stage.Key != key {
		f.t.Fatalf("wanted %s, got %s: %v", key, stage.Key, err)
	}
	return workflowClaim{stage, token}
}

func (f workflowLedgerFixture) noClaim() {
	f.t.Helper()
	id, token, err := f.d.ClaimSEOWorkflowIntent(f.t.Context(), f.task.ID, "blocked-worker")
	if err != nil || id != 0 || token != "" {
		f.t.Fatalf("claimed a stage outside the frontier: %d %v", id, err)
	}
}

func (f workflowLedgerFixture) dispatch(claim workflowClaim) {
	f.t.Helper()
	ctx := f.t.Context()
	stage := claim.stage
	input := SEOWorkflowInput{SEOTaskDetails: stage.SEOTaskDetails, Definition: stage.Definition}
	if err := f.d.SaveSEOWorkflowInput(ctx, f.task.ID, stage.Intent, claim.token, input); err != nil {
		f.t.Fatal(err)
	}
	candidate := stage.Model.Candidates[0]
	if err := f.d.BeginSEOWorkflowDispatch(ctx, f.task.ID, stage.Intent, "old-worker", candidate, 500); !errors.Is(err, ErrIntentClaimLost) {
		f.t.Fatalf("stale worker dispatched: %v", err)
	}
	if err := f.d.BeginSEOWorkflowDispatch(ctx, f.task.ID, stage.Intent, claim.token, candidate, int(stage.Budget.StageTokens)+1); !errors.Is(err, ErrSEOWorkflowBudget) {
		f.t.Fatalf("excessive stage budget booked: %v", err)
	}
	if err := f.d.BeginSEOWorkflowDispatch(ctx, f.task.ID, stage.Intent, claim.token, candidate, 500); err != nil {
		f.t.Fatal(err)
	}
}

func (f workflowLedgerFixture) finish(claim workflowClaim, result string, problem string, needsReplan bool) *SEOTerminalState {
	f.t.Helper()
	out := SEOWorkflowOutput{Result: json.RawMessage(result), Error: problem, NeedsReplan: needsReplan,
		Usage: SEOWorkflowUsage{InputTokens: 20, OutputTokens: 4}}
	state, err := f.d.FinishSEOWorkflowStage(f.t.Context(), f.task.ID, claim.stage.Intent, claim.token, out)
	if err != nil {
		f.t.Fatal(err)
	}
	return state
}

const ledgerMaster = `{"summary":"Scope","objectives":["Measure"],"roles":["seo_researcher","seo_keyword_research","seo_technical"],"gaps":[]}`
const ledgerResult = `{"summary":"Summary","observations":[],"recommendations":[],"gaps":["Await evidence"]}`

func TestSEOWorkflowDAGRetryAndReplan(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_workflow_dag")
	master := f.claim("master")
	f.noClaim()
	f.dispatch(master)
	f.finish(master, ledgerMaster, "", false)
	planner := f.claim("plan-1")
	f.dispatch(planner)
	f.finish(planner, `{"stages":[
{"key":"research","role":"seo_researcher","purpose":"Check evidence","acceptance":"Site sources","paths":["/"],"depends_on":[],"priority":8,"token_budget":4096},
{"key":"keyword","role":"seo_keyword_research","purpose":"Check queries","acceptance":"Measured queries","paths":["/"],"depends_on":[],"priority":7,"token_budget":4096},
{"key":"technical","role":"seo_technical","purpose":"Review page signals","acceptance":"Captured signal","paths":["/"],"depends_on":["research","keyword"],"priority":10,"token_budget":4096}]}`, "", false)
	research, keyword := f.claim("g1-research"), f.claim("g1-keyword")
	f.noClaim()
	f.dispatch(research)
	f.finish(research, "", "invalid_stage_output", false)
	if err := f.d.ReviseSEOWorkflow(t.Context(), f.site, f.seoID, f.task.ID, "retry_stage", research.stage.ID, 1); !errors.Is(err, ErrSEOTaskInactive) {
		t.Fatalf("recovery crossed a live claim: %v", err)
	}
	f.dispatch(keyword)
	f.finish(keyword, ledgerResult, "", false)
	f.noClaim()
	if err := f.d.ReviseSEOWorkflow(t.Context(), f.site, f.seoID, f.task.ID, "retry_stage", research.stage.ID, 1); err != nil {
		t.Fatal(err)
	}
	retry := f.claim("g1-research")
	if retry.stage.Revision != 2 || retry.stage.Intent == research.stage.Intent {
		t.Fatal("retry overwrote a stage version or reused its intent")
	}
	f.dispatch(retry)
	f.finish(retry, ledgerResult, "", false)
	technical := f.claim("g1-technical")
	f.dispatch(technical)
	f.finish(technical, ledgerResult, "", false)
	summary := f.claim("summary-1")
	f.dispatch(summary)
	if state := f.finish(summary, ledgerResult, "", true); state != nil {
		t.Fatal("stage that requested replanning completed the task")
	}
	if err := f.d.ReviseSEOWorkflow(t.Context(), f.site, f.seoID, f.task.ID, "replan", "", 1); err != nil {
		t.Fatal(err)
	}
	plan2 := f.claim("plan-2")
	if len(plan2.stage.Previous) != 4 {
		t.Fatal("completed specialist evidence was lost across revisions")
	}
	f.dispatch(plan2)
	f.finish(plan2, `{"stages":[{"key":"new-path","role":"seo_technical","purpose":"Inspect news","acceptance":"Current signal",
"paths":["/news"],"depends_on":[],"priority":5,"token_budget":4096}]}`, "", false)
	next := f.claim("g2-new-path")
	f.dispatch(next)
	f.finish(next, ledgerResult, "", false)
	report := f.claim("summary-2")
	f.dispatch(report)
	if state := f.finish(report, ledgerResult, "", false); state == nil || state.Status != "done" {
		t.Fatal("workflow did not settle through the shared task")
	}
	f.noClaim()
	view, err := f.d.GetSEOSharedTask(t.Context(), f.site, f.seoID)
	if err != nil || view.State != "completed" || view.Workflow.Revision != 2 || len(view.Workflow.Report) == 0 {
		t.Fatalf("stage results unavailable: %v", err)
	}
	var tasks int
	if err := f.d.QueryRow(`SELECT count(*) FROM public.tasks WHERE task_domain='seo'`).Scan(&tasks); err != nil || tasks != 1 {
		t.Fatalf("specialists created top-level tasks: %d %v", tasks, err)
	}
	if _, err := f.d.Exec(`UPDATE seo.task_stages SET output_snapshot='{}' WHERE id=$1`, research.stage.ID); err == nil {
		t.Fatal("historical stage output was mutable")
	}
}

func TestSEOWorkflowRecoveryDoesNotRepeatUncertainDispatch(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_workflow_unknown")
	first := f.claim("master")
	f.dispatch(first)
	store := f.d.Exploration(f.task.ExplorationID)
	if err := store.SettleIntentClaim(first.stage.Intent, first.token, "open"); err != nil {
		t.Fatal(err)
	}
	next := f.claim("master")
	if !next.stage.Dispatched || next.stage.Input == nil || next.token == first.token || next.stage.Intent != first.stage.Intent {
		t.Fatal("reclaimed stage lost its durable input or dispatch evidence")
	}
	if err := f.d.BeginSEOWorkflowDispatch(t.Context(), f.task.ID, next.stage.Intent, next.token, next.stage.Model.Candidates[0], 500); !errors.Is(err, ErrSEODispatchUnknown) {
		t.Fatalf("replayed an unconfirmed model request: %v", err)
	}
	if _, err := f.d.FinishSEOWorkflowStage(t.Context(), f.task.ID, first.stage.Intent, first.token, SEOWorkflowOutput{Error: "stale"}); !errors.Is(err, ErrIntentClaimLost) {
		t.Fatalf("old lease wrote back: %v", err)
	}
	if state := f.finish(next, "", "model_delivery_unknown", false); state == nil || state.Status != "failed" {
		t.Fatal("unknown delivery did not stop the workflow")
	}
	if err := f.d.ReviseSEOWorkflow(t.Context(), f.site, f.seoID, f.task.ID, "retry_stage", next.stage.ID, 1); !errors.Is(err, ErrSEOTaskInactive) {
		t.Fatalf("unknown work could be retried: %v", err)
	}
	f.noClaim()
}

func TestSEOWorkflowPlanRejectsRoleDisabledBeforeStageAdmission(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_workflow_disabled_role")
	master := f.claim("master")
	f.dispatch(master)
	f.finish(master, ledgerMaster, "", false)
	planner := f.claim("plan-1")
	f.dispatch(planner)
	if _, err := f.d.Exec(`UPDATE public.agents SET enabled=false WHERE key=$1`, SEOResearchRole); err != nil {
		t.Fatal(err)
	}
	f.finish(planner, `{"stages":[{"key":"research","role":"seo_researcher","purpose":"Check site signals",
"acceptance":"Cite the signal","paths":["/"],"depends_on":[],"priority":8,"token_budget":4096}]}`, "", false)
	f.noClaim()
	view, err := f.d.GetSEOSharedTask(t.Context(), f.site, f.seoID)
	if err != nil || view.Workflow == nil || len(view.Workflow.Stages) != 2 || view.Workflow.Recovery != "stage_failed" {
		t.Fatalf("disabled role materialized in the workflow: %v", err)
	}
	stage := view.Workflow.Stages[1]
	if stage.Key != "plan-1" || stage.State != "failed" || stage.Output == nil || stage.Output.Error != "invalid_plan" {
		t.Fatal("planner did not record the rejected graph")
	}
}

func TestSEOWorkflowPauseAndCancelFence(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_workflow_cancel")
	stage := f.claim("master")
	if _, err := f.d.Exec(`UPDATE public.tasks SET paused=true WHERE id=$1`, f.task.ID); err != nil {
		t.Fatal(err)
	}
	f.noClaim()
	if err := f.d.SaveSEOWorkflowInput(t.Context(), f.task.ID, stage.stage.Intent, stage.token, SEOWorkflowInput{}); !errors.Is(err, ErrSEOTaskInactive) {
		t.Fatalf("paused task accepted a stage write: %v", err)
	}
	if _, err := f.d.CancelSEOSharedTask(t.Context(), f.site, f.seoID); err != nil {
		t.Fatal(err)
	}
	f.noClaim()
	view, err := f.d.GetSEOSharedTask(t.Context(), f.site, f.seoID)
	if err != nil || view.EndReason != "cancelled" || len(view.Workflow.Stages) != 2 {
		t.Fatalf("cancelled task view: %v", err)
	}
	for _, stage := range view.Workflow.Stages {
		if stage.State != "cancelled" || stage.Dispatch != nil {
			t.Fatalf("cancel left a claimable stage: %s", stage.State)
		}
	}
}

func TestSEOWorkflowDeadlineArchivesActiveReservation(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_workflow_deadline")
	stage := f.claim("master")
	f.dispatch(stage)
	if _, err := f.d.Exec(`UPDATE public.tasks SET first_run_at=clock_timestamp()-interval '21 minutes',
deadline_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, f.task.ID); err != nil {
		t.Fatal(err)
	}
	expired, err := f.d.ExpireSEOWorkflow(t.Context(), f.task.ID)
	if err != nil || expired == nil || expired.Status != "timeout" {
		t.Fatalf("shared deadline: %+v %v", expired, err)
	}
	f.noClaim()
	view, err := f.d.GetSEOSharedTask(t.Context(), f.site, f.seoID)
	if err != nil || view.Workflow == nil || len(view.Workflow.Stages) != 2 ||
		view.Workflow.Stages[0].State != "unknown" || view.Workflow.Stages[1].State != "cancelled" {
		t.Fatalf("deadline did not preserve unresolved dispatch and cancel waiting work: %v", err)
	}
}

func TestSEOWorkflowRevokedProfileCannotDispatch(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_workflow_revoke_profile")
	claim := f.claim("master")
	candidate := claim.stage.Model.Candidates[0]
	if err := f.d.SaveSEOWorkflowInput(t.Context(), f.task.ID, claim.stage.Intent, claim.token,
		SEOWorkflowInput{SEOTaskDetails: claim.stage.SEOTaskDetails, Definition: claim.stage.Definition}); err != nil {
		t.Fatal(err)
	}
	if err := f.d.RevokeSEOProfile(t.Context(), candidate.ProfileID); err != nil {
		t.Fatal(err)
	}
	if err := f.d.BeginSEOWorkflowDispatch(t.Context(), f.task.ID, claim.stage.Intent, claim.token, candidate, 500); !errors.Is(err, ErrSEOModelUnavailable) {
		t.Fatalf("revoked frozen model was allowed to dispatch: %v", err)
	}
	stage, err := f.d.LoadSEOWorkflowStage(t.Context(), f.task.ID, claim.stage.Intent)
	if err != nil || stage.Dispatched {
		t.Fatalf("rejected profile left a dispatch marker: %v", err)
	}
}
