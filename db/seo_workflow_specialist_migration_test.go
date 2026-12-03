package db

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestSEOWorkflowSpecialistUpgradePreservesLegacyStage(t *testing.T) {
	d := seoModelTestDB(t, scratchDSN(t, "seo_workflow_specialist_upgrade"))
	ctx := t.Context()
	files, err := fs.Sub(embeddedSEOMigrations, "seo_migrations")
	if err != nil {
		t.Fatal(err)
	}
	migrations, err := loadMigrations(files)
	if err != nil {
		t.Fatal(err)
	}
	run := func(statement string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`CREATE TABLE seo.schema_migrations(version TEXT PRIMARY KEY,checksum TEXT NOT NULL,applied_at TIMESTAMPTZ DEFAULT now())`)
	for _, m := range migrations {
		if m.version > 31 {
			break
		}
		run(m.sql)
		run(`INSERT INTO seo.schema_migrations(version,checksum) VALUES($1,$2)`, "migrations/"+m.name, m.checksum)
	}
	site := SEOSite{ID: "prior-workflow", Origin: "https://workflow.example", Name: "Prior workflow"}
	if _, err := d.RegisterSEOSite(ctx, site); err != nil {
		t.Fatal(err)
	}
	profile, err := d.SaveProfile(&LLMProfile{Name: "prior workflow profile", Format: "ollama", Model: "prior"})
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []struct{ key, kind string }{
		{SEOMasterRole, "main"}, {SEOPlanningRole, "planner"}, {SEOResearchRole, "worker"},
	} {
		if err := d.SeedSEOAgent(ctx, SEOAgentSeed{Key: role.key, Name: role.key, Role: role.kind, Enabled: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: role.key, PrimaryProfileID: profile}); err != nil {
			t.Fatal(err)
		}
	}
	// R5-01 registered Content without granting execution.
	if err := d.SeedSEOAgent(ctx, SEOAgentSeed{Key: SEOContentRole, Name: SEOContentRole, Role: "worker"}); err != nil {
		t.Fatal(err)
	}
	if err := d.SeedTool("seo_read_workflow_gsc", "Read GSC", json.RawMessage("{}"), json.RawMessage(`["seo_researcher"]`)); err != nil {
		t.Fatal(err)
	}
	run(`UPDATE public.tools SET enabled=false WHERE key='seo_read_workflow_gsc'`)
	legacyModel, err := d.FreezeSEOModelBinding(ctx, SEOResearchRole, SEOModelBudget{
		TaskTokens: 120000, StageTokens: 4096, MaxOutputTokens: 768, TimeoutSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	models, err := freezeSEOWorkflow(ctx, tx, d.LLMRetryPolicy(), []string{"/"})
	if err != nil {
		t.Fatal(err)
	}
	// Seed the historical admission directly. A current workflow would query
	// the evidence preparation schema this upgrade fixture deliberately lacks.
	const goal = "Inspect the prior workflow"
	shared, err := createTaskTx(tx, "SEO workflow", goal, TaskDomainSEO, TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	var intent int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO public.exploration_nodes
(exploration_id,kind,payload,priority,state,origin) VALUES($1,'intent','{"summary":"Inspect"}',0,'open','system') RETURNING id`,
		shared.ExplorationID).Scan(&intent); err != nil {
		t.Fatal(err)
	}
	frozen, err := json.Marshal(models)
	if err != nil {
		t.Fatal(err)
	}
	master, err := json.Marshal(models[SEOMasterRole])
	if err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(SEOTaskDetails{Goal: goal, Scope: SEOTaskScope{Origin: site.Origin, Paths: []string{"/"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO seo.tasks(id,site_id,site_profile_version,kind,state,revision,created_at,updated_at,
 record,shared_task_id,shared_intent_id,idempotency_key,request_hash,model_snapshot,workflow_models,workflow_revision)
VALUES($1,$2,1,'workflow','queued',1,now(),now(),$3,$4,$5,'workflow-upgrade',$6,$7,$8,1)`,
		id, site.ID, record, shared.ID, intent, seoDigest(record), master, frozen); err != nil {
		t.Fatal(err)
	}
	if err := seedSEOWorkflow(ctx, tx, site.ID, id, shared, intent, []string{"/"}, models, nil); err != nil {
		t.Fatal(err)
	}
	legacy := SEOWorkflowStageSpec{Key: "g1-legacy", Role: SEOResearchRole, Purpose: "Read evidence",
		Acceptance: "Cite evidence", Paths: []string{"/"}, DependsOn: []string{"plan-1"}, Priority: 5, TokenBudget: 4096}
	if err := insertSEOWorkflowStage(ctx, tx, site.ID, id, shared.ID, shared.ExplorationID, 0, "specialist", 1, 1, legacy, legacyModel); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	const stageQuery = `SELECT row_to_json(stage)::text FROM seo.task_stages stage WHERE shared_task_id=$1 AND stage_key='g1-legacy'`
	var before string
	if err := d.QueryRowContext(ctx, stageQuery, shared.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}

	// A failure after the DDL must roll back the new checks and ledger entry.
	run(`CREATE FUNCTION seo.reject_specialist_migration() RETURNS trigger LANGUAGE plpgsql AS
$$ BEGIN RAISE EXCEPTION 'workflow specialist injected failure'; END; $$;
CREATE TRIGGER reject_specialist_migration BEFORE UPDATE ON public.agents
FOR EACH STATEMENT EXECUTE FUNCTION seo.reject_specialist_migration();`)
	if err := d.MigrateSEOSharedTasks(ctx); err == nil || !strings.Contains(err.Error(), "workflow specialist injected failure") {
		t.Fatalf("expected migration to reach the injected failure: %v", err)
	}
	var rolledBack bool
	if err := d.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='seo.task_stages'::regclass
AND conname='seo_workflow_stage_role') AND NOT EXISTS (SELECT 1 FROM seo.schema_migrations WHERE version LIKE 'migrations/0032%')`).Scan(&rolledBack); err != nil || !rolledBack {
		t.Fatalf("failed migration left schema changes or a checkpoint: %v", err)
	}
	run(`DROP TRIGGER reject_specialist_migration ON public.agents;
DROP FUNCTION seo.reject_specialist_migration();`)
	for range 2 {
		if err := d.MigrateSEOSharedTasks(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var after string
	if err := d.QueryRowContext(ctx, stageQuery, shared.ID).Scan(&after); err != nil || after != before {
		t.Fatalf("legacy stage changed during upgrade: %v", err)
	}
	view, err := d.GetSEOSharedTask(ctx, site.ID, id)
	if err != nil || view.Workflow == nil || len(view.Workflow.Stages) != 3 {
		t.Fatalf("legacy workflow does not load: %v", err)
	}
	content, err := d.SEOAgent(ctx, SEOContentRole)
	if err != nil || content == nil || !content.Enabled {
		t.Fatalf("managed specialist did not become available: %v", err)
	}
	tool, err := d.GetTool("seo_read_workflow_gsc")
	if err != nil || tool == nil || tool.Enabled || strings.Join(tool.Agents, ",") != "seo_researcher,seo_content" {
		t.Fatalf("migration changed the saved tool switch or lost the new role: %v", err)
	}
}
