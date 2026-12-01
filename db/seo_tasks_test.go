package db

import (
	"encoding/json"
	"errors"
	"io/fs"
	"reflect"
	"testing"
)

func TestSEOSharedTaskAdmissionAndLeaseFencing(t *testing.T) {
	d := seoModelTestDB(t, scratchDSN(t, "seo_task_r2"))
	ctx := t.Context()
	if err := d.MigrateSEOSharedTasks(ctx); err != nil {
		t.Fatal(err)
	}
	site := SEOSite{ID: "east", Name: "East", Origin: "https://east.example", Pages: []string{"/", "/news"}}
	if _, err := d.RegisterSEOSite(ctx, site); err != nil {
		t.Fatal(err)
	}
	request := SEOTaskRequest{SiteID: site.ID, Goal: "Plan improvements", Paths: []string{"/news"}}
	if _, _, err := d.CreateSEOSharedTask(ctx, request, "missing-model"); !errors.Is(err, ErrSEOModelBindingMissing) {
		t.Fatalf("admission without a role binding: %v", err)
	}
	var count int
	if err := d.QueryRow(`SELECT count(*) FROM public.tasks`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed admission left %d task rows: %v", count, err)
	}
	profileID, err := d.SaveProfile(&LLMProfile{Name: "R2 planner", Format: "ollama", Model: "original"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: SEOPlanningRole, PrimaryProfileID: profileID}); err != nil {
		t.Fatal(err)
	}
	type admission struct {
		id     string
		shared *Task
		key    string
		err    error
	}
	results := make(chan admission, 2)
	start := make(chan struct{})
	for _, key := range []string{"first", "second"} {
		go func() {
			<-start
			id, shared, err := d.CreateSEOSharedTask(ctx, request, key)
			results <- admission{id, shared, key, err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || first.shared == nil || !errors.Is(second.err, ErrSEOTaskBusy) {
		t.Fatalf("parallel admission: %+v / %+v", first, second)
	}
	task := first.shared
	if task.Domain != TaskDomainSEO || !task.Queued || task.QueuedAt == nil || task.QueueMode != "bootstrap" {
		t.Fatalf("mapping was not queued atomically: %+v", task)
	}
	if id, shared, err := d.CreateSEOSharedTask(ctx, request, first.key); err != nil || id != first.id || shared != nil {
		t.Fatalf("idempotent replay produced %q, %+v, %v", id, shared, err)
	}
	changed := request
	changed.Goal = "Changed goal"
	if _, _, err := d.CreateSEOSharedTask(ctx, changed, first.key); !errors.Is(err, ErrSEOTaskReplay) {
		t.Fatalf("same key with a changed goal: %v", err)
	}
	if _, err := d.GetSEOSharedTask(ctx, "other", first.id); !errors.Is(err, ErrSEOTaskNotFound) {
		t.Fatalf("cross-site read: %v", err)
	}
	view, err := d.GetSEOSharedTask(ctx, site.ID, first.id)
	if err != nil || view.State != "queued" || view.ModelSnapshot == nil || view.SharedTaskID == nil || *view.SharedTaskID != task.ID {
		t.Fatalf("initial SEO view: %+v, %v", view, err)
	}
	if _, err := d.Exec(`UPDATE seo.tasks SET model_snapshot='{}' WHERE id=$1`, first.id); err == nil {
		t.Fatal("persisted model snapshot was mutable")
	}
	if id, err := d.SEOClaimableIntent(ctx, task.ID); err != nil || id != 0 {
		t.Fatalf("worker could claim queued task: %d, %v", id, err)
	}
	if err := d.Dequeue(task.ID, false); err != nil {
		t.Fatal(err)
	}
	intent, err := d.SEOClaimableIntent(ctx, task.ID)
	if err != nil || intent == 0 {
		t.Fatalf("shared intent: %d, %v", intent, err)
	}
	store := d.Exploration(task.ExplorationID)
	token, err := store.ClaimIntentToken(intent, "first-worker")
	if err != nil || token == "" {
		t.Fatalf("claim: %q, %v", token, err)
	}
	ref := view.ModelSnapshot.Candidates[0].SEOProfileRef
	unfrozen := ref
	unfrozen.ProfileRevision++
	if err := d.BeginSEOTaskDispatch(ctx, task.ID, intent, token, unfrozen); !errors.Is(err, ErrSEOModelUnavailable) {
		t.Fatalf("unexpected dispatch against an unfrozen revision: %v", err)
	}
	if err := d.BeginSEOTaskDispatch(ctx, task.ID, intent, token, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE public.exploration_nodes SET last_heartbeat_at=now()-interval '2 minutes'
WHERE id=$1`, intent); err != nil {
		t.Fatal(err)
	}
	late := SEOPlanResult{Steps: []SEOPlanStep{{Path: "/news", Action: "A late result"}}}
	if _, err := d.FinishSEOTaskStage(ctx, task.ID, intent, token, late); !errors.Is(err, ErrIntentClaimLost) {
		t.Fatalf("expired claimant could settle before recovery: %v", err)
	}
	if n, err := store.ResetRunningIntents(); n != 1 || err != nil {
		t.Fatalf("restart sweep reopened %d intents: %v", n, err)
	}
	replacementToken, err := store.ClaimIntentToken(intent, "replacement-worker")
	if err != nil || replacementToken == "" || replacementToken == token {
		t.Fatalf("replacement claim: %q, %v", replacementToken, err)
	}
	if err := d.BeginSEOTaskDispatch(ctx, task.ID, intent, replacementToken, ref); !errors.Is(err, ErrSEODispatchUnknown) {
		t.Fatalf("replacement worker could repeat an unknown dispatch: %v", err)
	}
	if _, err := d.FinishSEOTaskStage(ctx, task.ID, intent, token, late); !errors.Is(err, ErrIntentClaimLost) {
		t.Fatalf("stale claimant could settle after recovery: %v", err)
	}
	reconciled := SEOPlanResult{Error: "model_delivery_unknown"}
	if _, err := d.FinishSEOTaskStage(ctx, task.ID, intent, replacementToken, reconciled); err != nil {
		t.Fatal(err)
	}
	finished, err := d.GetSEOSharedTask(ctx, site.ID, first.id)
	if err != nil || finished.State != "failed" || finished.EndReason != reconciled.Error ||
		!reflect.DeepEqual(finished.ModelSnapshot, view.ModelSnapshot) || !reflect.DeepEqual(finished.DispatchedProfile, &ref) {
		t.Fatalf("reconciled task: %+v, %v", finished, err)
	}
	if _, err := d.QueueTaskArchive(task.ID); !errors.Is(err, ErrTaskArchiveNotFound) {
		t.Fatalf("legacy archive accepted a shared SEO task: %v", err)
	}
	if _, err := d.Exec(`DELETE FROM public.tasks WHERE id=$1`, task.ID); err == nil {
		t.Fatal("hard delete broke the SEO task association")
	}
	if _, err := d.Exec(`UPDATE public.tasks SET deleted_at=now(),archived_at=now() WHERE id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}
	if archived, err := d.GetSEOSharedTask(ctx, site.ID, first.id); err != nil || !archived.ReadOnly || archived.SharedTaskID == nil {
		t.Fatalf("archive removed the association: %+v, %v", archived, err)
	}
	if _, shared, err := d.CreateSEOSharedTask(ctx, request, "after-recovery"); err != nil || shared == nil {
		t.Fatalf("terminal task held the site slot: %+v, %v", shared, err)
	}
}

func TestSEOSharedMigrationPreservesHistoricalRecords(t *testing.T) {
	d, err := Open(scratchDSN(t, "seo_legacy_r2"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	files, err := fs.Sub(embeddedSEOMigrations, "seo_migrations")
	if err != nil {
		t.Fatal(err)
	}
	migrations, err := loadMigrations(files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE seo.schema_migrations (
version TEXT PRIMARY KEY, checksum TEXT NOT NULL, applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
)`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		if migration.version >= 28 {
			break
		}
		if _, err := d.Exec(migration.sql); err != nil {
			t.Fatalf("apply historical %s: %v", migration.name, err)
		}
		if _, err := d.Exec(`INSERT INTO seo.schema_migrations(version, checksum) VALUES($1,$2)`, "migrations/"+migration.name, migration.checksum); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	if _, err := d.RegisterSEOSite(ctx, SEOSite{ID: "old", Name: "Old", Origin: "https://old.example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO seo.tasks(id,site_id,site_profile_version,kind,state,revision,created_at,updated_at,record)
VALUES('old-sync','old',1,'page_sync','completed',5,now(),now(),'{"id":"old-sync","legacy_data":true}');
INSERT INTO seo.sync_runs(id,site_id,profile_version,created_at,record)
VALUES('old-sync','old',1,now(),'{"source":"legacy"}')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := d.MigrateSEOSharedTasks(ctx); err != nil {
			t.Fatal(err)
		}
	}
	history, err := d.GetSEOSharedTask(ctx, "old", "old-sync")
	var details map[string]any
	if err != nil || !history.ReadOnly || history.Revision != 5 || history.SharedTaskID != nil ||
		json.Unmarshal(history.Record, &details) != nil || details["legacy_data"] != true {
		t.Fatalf("historical view was rewritten: %+v, %v", history, err)
	}
	var source string
	if err := d.QueryRow(`SELECT record->>'source' FROM seo.sync_runs WHERE id='old-sync'`).Scan(&source); err != nil || source != "legacy" {
		t.Fatalf("historical child record: %q, %v", source, err)
	}
	if _, err := d.CancelSEOSharedTask(ctx, "old", "old-sync"); !errors.Is(err, ErrSEOTaskInactive) {
		t.Fatalf("historical row entered shared control: %v", err)
	}
	if _, err := d.Exec(`DELETE FROM seo.tasks WHERE id='old-sync'`); err == nil {
		t.Fatal("historical task relation lost its foreign key")
	}
}
