package server

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

// The isolated publishing case supplies a verified release and stops its
// scheduler before calling this helper. Seed a prior waiting observation to
// exercise the time-based selector without calling a search provider.
func assertSEOReleaseFinalizedSearchBackfill(t *testing.T, f *seoImageWorkflowTest, release db.SEOReleaseSummary) {
	t.Helper()
	ctx := t.Context()
	// The final scheduler tick can enqueue the immediate publication check.
	// Let the normal shared task runner drain it without starting another tick.
	f.s.reconcileConcurrency()
	waitSEOAcceptanceFor(t, 20*time.Second, "site idle before monitor selector test", func() bool {
		var idle bool
		err := f.pg.QueryRowContext(ctx, `SELECT NOT EXISTS (
SELECT 1 FROM seo.tasks WHERE site_id=$1 AND state IN ('queued','running'))`, f.site.ID).Scan(&idle)
		if err != nil {
			t.Fatal(err)
		}
		return idle
	})
	tx, err := f.pg.BeginSEOBridge(ctx, f.site.ID, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	owner := db.SEOBridgeMember{ID: f.owner, Role: "site_owner", Revision: 1}
	source := db.SEOSearchSourceChange{Enabled: true, IntervalHours: 24,
		Settings:    db.SEOSearchSettings{Property: f.site.Origin + "/"},
		Credentials: &db.SEOSearchCredentials{ClientID: "fixture-client", ClientSecret: "fixture-secret", RefreshToken: "fixture-token"}}
	if err := tx.SaveSearchSource(owner, "gsc", source); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// This extra schedule is deliberately backdated by the fixture. Existing
	// release and monitoring history remains untouched.
	const hours = 672
	f.exec(`INSERT INTO seo.release_monitor_schedules(site_id,operation_id,hours_after,due_at)
VALUES($1,$2,$3,clock_timestamp()-INTERVAL '7 days')`, f.site.ID, release.ID, hours)
	initial := db.SEOReleaseMonitorSchedule{Site: f.site.ID, Operation: release.ID, Path: release.Path, Hours: hours, Revision: 1}
	task, err := f.pg.CreateReleaseMonitorTask(ctx, initial)
	if err != nil || task == nil {
		t.Fatalf("first read-only monitor not admitted for the published object: %+v %v", task, err)
	}
	f.exec(`UPDATE public.tasks SET status='done',queued=false WHERE id=$1`, task.ID)
	f.exec(`UPDATE seo.tasks SET state='completed' WHERE shared_task_id=$1`, task.ID)
	f.exec(`INSERT INTO seo.release_monitor_observations
(site_id,operation_id,hours_after,revision,observed_at,record,replan_ready)
VALUES($1,$2,$3,1,clock_timestamp()-INTERVAL '9 hours','{"status":"observed","search_data_status":"data_not_ready"}',false)`,
		f.site.ID, release.ID, hours)
	candidates, err := f.pg.PendingReleaseMonitoring(ctx)
	if err != nil {
		t.Fatal(err)
	}
	match := slices.IndexFunc(candidates, func(x db.SEOReleaseMonitorSchedule) bool {
		return x.Site == f.site.ID && x.Operation == release.ID && x.Hours == hours
	})
	if match < 0 || candidates[match].Revision != 2 || candidates[match].Replan {
		t.Fatalf("waiting search data did not select a new read-only monitor: %+v", candidates)
	}
	resumed, err := f.pg.CreateReleaseMonitorTask(ctx, candidates[match])
	if err != nil || resumed == nil || resumed.ID == task.ID {
		t.Fatalf("finalization backfill did not reuse shared task admission: %+v %v", resumed, err)
	}
	var raw []byte
	err = f.pg.QueryRowContext(ctx, `SELECT plan.plan FROM seo.search_sync_plans plan
JOIN seo.tasks t ON (t.site_id,t.id)=(plan.site_id,plan.task_id)
WHERE (t.site_id,t.shared_task_id)=($1,$2)`, f.site.ID, resumed.ID).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	var items []db.SEOSearchItem
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	var windows int
	for _, item := range items {
		if item.Source != "gsc" {
			continue
		}
		start, fromErr := time.Parse(time.DateOnly, item.StartDate)
		end, toErr := time.Parse(time.DateOnly, item.EndDate)
		if fromErr != nil || toErr != nil || end.Sub(start) != 6*24*time.Hour ||
			!slices.Equal(item.Paths, []string{release.Path}) || item.Revision != 1 {
			t.Fatalf("backfill did not preserve exact path, connection and weekly window: %+v", item)
		}
		windows++
	}
	if windows != 4 {
		t.Fatalf("expected four comparable 28-day component windows, got %d", windows)
	}
	var replans, sent int
	if err := f.pg.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM seo.release_monitor_replans WHERE (site_id,operation_id)=($1,$2)),
(SELECT count(*) FROM seo.release_operations o JOIN seo.tasks t ON (t.site_id,t.id)=(o.site_id,o.task_id)
  WHERE (t.site_id,t.shared_task_id)=($1,$3))`, f.site.ID, release.ID, resumed.ID).Scan(&replans, &sent); err != nil ||
		replans != 0 || sent != 0 {
		t.Fatalf("waiting search evidence admitted a write or replan: writes=%d replans=%d %v", sent, replans, err)
	}
}
