package server

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

func exerciseSEOReleaseDailyQuota(t *testing.T, s *Server, wp *seoReleaseWorkflowFixture, base string,
	schedule db.SEOReleaseMonitorSchedule, call seoAcceptanceCall, monitorAt func(int) db.SEOReleaseDue) {
	t.Helper()
	ctx, pg := t.Context(), s.m.pg
	var workspace db.SEOAutonomousWorkspace
	if err := json.Unmarshal(call("GET", base+"/autonomous", "", "", 200), &workspace); err != nil || workspace.Policy == nil {
		t.Fatalf("read original editorial policy: %v", err)
	}
	change := db.SEOAutonomousPolicyChange{Revision: workspace.Policy.Revision, Enabled: true, Settings: workspace.Policy.Settings}
	save := func() {
		t.Helper()
		body, err := json.Marshal(change)
		if err != nil {
			t.Fatal(err)
		}
		call("PUT", base+"/autonomous/policy", string(body), "", 200)
	}
	change.Settings.MaxDailyProposals = 1 // The verified publication used today's proposal.
	save()
	schedule.Replan = true
	// Historical waits already reached the R6-01 general admission limit.
	if _, err := pg.ExecContext(ctx, `INSERT INTO seo.release_monitor_admission_attempts
(site_id,operation_id,hours_after,replan,attempt,recorded_at,next_attempt_at,reason)
SELECT $1,$2,$3,true,attempt,clock_timestamp()-INTERVAL '1 hour',clock_timestamp()-INTERVAL '1 minute','daily_quota'
FROM generate_series(1,10) attempt`, schedule.Site, schedule.Operation, schedule.Hours); err != nil {
		t.Fatal(err)
	}
	writes := wp.transport.posts.Load()
	before := time.Now().UTC()
	s.scheduleSEOReleaseMonitoring(ctx)
	item := monitorAt(schedule.Hours)
	midnight := before.Truncate(24 * time.Hour).Add(24 * time.Hour)
	if item.NextTask != "" || item.Recovery == nil || item.Recovery.LastError != "daily_quota" || item.Recovery.Attempts != 11 ||
		item.Recovery.NextAt == nil || !item.Recovery.NextAt.Equal(midnight) || wp.transport.posts.Load() != writes {
		t.Fatalf("quota wait did not use the actual UTC reset after more than ten waits: %+v", item.Recovery)
	}
	if task, err := pg.CreateReleaseMonitorTask(ctx, schedule); task != nil || !errors.Is(err, db.ErrSEOReleaseMonitorNotDue) {
		t.Fatalf("a competing admission bypassed the UTC wait: %v", err)
	}
	s.scheduleSEOReleaseMonitoring(ctx)
	if latest := monitorAt(schedule.Hours); latest.Recovery == nil || latest.Recovery.Attempts != 11 || latest.NextTask != "" {
		t.Fatalf("a scheduler tick consumed quota retry attempts before the reset: %+v", latest)
	}
	t.Logf("proposal quota rescheduled attempt 11 for %s without a new task or WordPress POST", midnight.Format(time.RFC3339))
	// Give the fixture a new day's available budget and append an already
	// due reset. The real Scheduler below must admit the original candidate.
	change.Revision++
	change.Enabled = false
	save()
	due := before.Truncate(24 * time.Hour)
	if _, err := pg.ExecContext(ctx, `INSERT INTO seo.release_monitor_admission_attempts
(site_id,operation_id,hours_after,replan,attempt,reason,next_attempt_at) VALUES($1,$2,$3,true,12,'daily_quota',$4)`,
		schedule.Site, schedule.Operation, schedule.Hours, due); err != nil {
		t.Fatal(err)
	}
	if task, err := pg.CreateReleaseMonitorTask(ctx, schedule); task != nil || !errors.Is(err, db.ErrSEOReleaseAuthority) ||
		wp.transport.posts.Load() != writes {
		t.Fatalf("revoked editorial authority survived the quota reset: %v", err)
	}
	change.Revision++
	change.Enabled = true
	change.Settings.MaxDailyProposals = workspace.Policy.Settings.MaxDailyProposals
	save()
}

func exerciseSEOExpiredQuotaWait(t *testing.T, s *Server, wp *seoReleaseWorkflowFixture, site db.SEOSite,
	owner string, release, update db.SEOReleaseSummary, detail func(string) db.SEOSharedTask) {
	t.Helper()
	ctx, pg := t.Context(), s.m.pg
	writeCount := wp.transport.posts.Load()
	due := time.Now().UTC().Truncate(24 * time.Hour)
	seed := func(hours int) db.SEOReleaseMonitorSchedule {
		t.Helper()
		if _, err := pg.ExecContext(ctx, `INSERT INTO seo.release_monitor_schedules(site_id,operation_id,hours_after,due_at)
VALUES($1,$2,$3,clock_timestamp()-INTERVAL '1 minute')`, site.ID, update.ID, hours); err != nil {
			t.Fatal(err)
		}
		return db.SEOReleaseMonitorSchedule{Site: site.ID, Operation: update.ID, Hours: hours, Path: update.Path}
	}
	record := func(schedule db.SEOReleaseMonitorSchedule, proof db.SEOReleaseSummary, at time.Time) {
		t.Helper()
		tx, err := pg.BeginSEOBridge(ctx, site.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		op, err := tx.ReleaseOperation(proof.ID)
		if err != nil || op == nil {
			t.Fatalf("read verified fixture update: %v", err)
		}
		observation := db.SEOReleaseMonitor{SEOReleaseMonitorSchedule: schedule, At: at, Status: "observed",
			IndexStatus: "unknown", ReplanReady: true, Public: proof.Public, WordPress: proof.Observed}
		if err := tx.RecordSEOReleaseMonitor(observation, wpReleaseCapturedSource(op.Command.Fields)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	armWait := func(schedule db.SEOReleaseMonitorSchedule) {
		t.Helper()
		schedule.Replan = true
		if err := pg.RecordReleaseMonitorAdmission(ctx, schedule, "daily_quota", 0, &due); err != nil {
			t.Fatal(err)
		}
	}
	stale := seed(168)
	at := time.Now().UTC().Add(-49 * time.Hour)
	record(stale, update, at)
	armWait(stale)
	stale.Replan = true
	if task, err := pg.CreateReleaseMonitorTask(ctx, stale); task != nil || !errors.Is(err, db.ErrSEOReleaseMonitorNotDue) {
		t.Fatalf("expired evidence admitted an editorial run: %v", err)
	}
	scheduler := newScheduler(s)
	waitSEOAcceptance(t, "read-only re-observation at quota reset", func() bool {
		scheduler.scheduleTasks(ctx)
		for _, item := range detail(update.Task).Monitoring {
			if item.Operation == update.ID && item.Hours == stale.Hours && item.Revision == 2 && item.Observation != nil && item.Status == "completed" {
				return item.Observation.Status == "observed" && item.Observation.At.After(at) && !item.Observation.ReplanReady && item.NextTask == ""
			}
		}
		return false
	})
	var original, refreshed, replans int
	if err := pg.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE revision=1 AND replan_ready),
count(*) FILTER (WHERE revision=2 AND NOT replan_ready),
(SELECT count(*) FROM seo.release_monitor_replans WHERE (site_id,operation_id)=($1,$2))
FROM seo.release_monitor_observations WHERE (site_id,operation_id,hours_after)=($1,$2,$3)`, site.ID, update.ID, stale.Hours).
		Scan(&original, &refreshed, &replans); err != nil || original != 1 || refreshed != 1 || replans != 0 {
		t.Fatalf("observation refresh replaced history or started a rewrite: %d %d %d %v", original, refreshed, replans, err)
	}

	// A cancellation may occur after observations are durable and before the
	// monitor task becomes terminal. The old evidence cannot admit a replan.
	cancelled := db.SEOReleaseMonitorSchedule{Site: site.ID, Operation: release.ID, Hours: 168, Path: release.Path}
	record(cancelled, release, release.Observed.At)
	armWait(cancelled)
	candidates, err := pg.PendingReleaseMonitoring(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range candidates {
		if item.Operation == cancelled.Operation && item.Hours == cancelled.Hours {
			t.Fatal("a cancelled monitor was still a due candidate despite its persisted observation")
		}
	}
	if wp.transport.posts.Load() != writeCount {
		t.Fatal("quota wait, read-only refresh or cancellation sent a WordPress POST")
	}
}
