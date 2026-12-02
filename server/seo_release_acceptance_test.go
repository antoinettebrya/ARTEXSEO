package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

type seoAcceptanceCall func(method, path, body, key string, want int) []byte

func waitSEOAcceptance(t *testing.T, description string, ready func() bool) {
	t.Helper()
	waitSEOAcceptanceFor(t, 35*time.Second, description, ready)
}

func waitSEOAcceptanceFor(t *testing.T, timeout time.Duration, description string, ready func() bool) {
	t.Helper()
	for until := time.Now().Add(timeout); time.Now().Before(until); {
		if ready() {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func runSEOReleaseAcceptance(t *testing.T, s *Server, site db.SEOSite, owner, session string,
	wp *seoReleaseWorkflowFixture, release db.SEOReleaseSummary, initialTask string, call seoAcceptanceCall) {
	t.Helper()
	pg, ctx := s.m.pg, t.Context()
	base := "/api/seo/v1/sites/" + site.ID
	operator, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	taskDetail := func(id string) db.SEOSharedTask {
		var detail db.SEOSharedTask
		if err := json.Unmarshal(call("GET", base+"/tasks/"+id, "", "", 200), &detail); err != nil {
			t.Fatal(err)
		}
		return detail
	}
	monitorAt := func(hours int) db.SEOReleaseDue {
		for _, monitor := range taskDetail(initialTask).Monitoring {
			if monitor.Hours == hours {
				return monitor
			}
		}
		return db.SEOReleaseDue{}
	}
	t.Run("LedgerIntegrity", func(t *testing.T) {
		for _, query := range []string{
			`UPDATE seo.release_operations SET payload='different' WHERE id=$1`,
			`UPDATE seo.release_execution_events SET record='{}' WHERE operation_id=$1`,
			`DELETE FROM seo.release_execution_events WHERE operation_id=$1`,
			`UPDATE seo.release_send_evidence SET started_at=clock_timestamp() WHERE operation_id=$1`,
			`UPDATE seo.release_monitor_schedules SET due_at=clock_timestamp() WHERE operation_id=$1`,
			`INSERT INTO seo.release_monitor_schedules(site_id,operation_id,hours_after,due_at) VALUES('beta',$1,24,clock_timestamp())`,
		} {
			if _, err := pg.Exec(query, release.ID); err == nil {
				t.Fatal("published evidence or its site boundary was mutable")
			}
		}
	})

	// Advance the fixture by inserting due schedules for an already verified
	// release. Application clocks and existing immutable evidence stay intact.
	dueSchedule := func(hours int) db.SEOReleaseMonitorSchedule {
		t.Helper()
		if _, err := pg.Exec(`INSERT INTO seo.release_monitor_schedules(site_id,operation_id,hours_after,due_at)
VALUES($1,$2,$3,clock_timestamp()-INTERVAL '1 minute')`, site.ID, release.ID, hours); err != nil {
			t.Fatal(err)
		}
		return db.SEOReleaseMonitorSchedule{Site: site.ID, Operation: release.ID, Hours: hours, Path: release.Path}
	}
	t.Run("PeriodicPauseResumeAndCancel", func(t *testing.T) {
		waitSEOAcceptance(t, "the immediate monitor to complete", func() bool { return monitorAt(0).Status == "completed" })
		for _, check := range []struct {
			hours int
			end   string
		}{{24, "completed"}, {168, "failed"}} {
			due := dueSchedule(check.hours)
			pt, err := pg.CreateReleaseMonitorTask(ctx, due)
			if err != nil || pt == nil {
				t.Fatalf("could not admit a due monitor: %v", err)
			}
			s.m.registerTask(pt)
			item := monitorAt(check.hours)
			if item.Task == "" {
				t.Fatal("scheduled task was not recorded")
			}
			if duplicate, err := pg.CreateReleaseMonitorTask(ctx, due); duplicate != nil || err != nil {
				t.Fatalf("repeated admission did not reuse the monitor: %v", err)
			}
			control := func(action, want string) {
				t.Helper()
				req := httptest.NewRequest(http.MethodPost, "https://workspace.example"+base+"/tasks/"+item.Task+"/control",
					strings.NewReader(`{"action":"`+action+`"}`))
				req.Header.Set("Authorization", "Bearer "+operator)
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, req)
				var result db.SEOSharedTask
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
					want != "" && result.RuntimeState != want {
					t.Fatalf("%s monitor: %d %s", action, w.Code, w.Body.String())
				}
			}
			control("pause", "paused")
			if check.hours == 24 {
				control("resume", "")
			} else {
				control("cancel", "failed")
			}
			waitSEOAcceptance(t, "periodic monitor terminal state", func() bool { return monitorAt(check.hours).Status == check.end })
			item = monitorAt(check.hours)
			if check.hours == 24 {
				if item.Observation == nil || item.Observation.Status != "observed" || item.Observation.IndexStatus != "unknown" ||
					item.NextTask != "" || item.Observation.ReplanReady {
					t.Fatal("monitor treated missing search data as observed ranking")
				}
			} else if item.Observation != nil || item.NextTask != "" {
				t.Fatal("cancelled monitor produced an observation or follow-up")
			}
		}
	})

	var followup db.SEOSharedTask
	var update db.SEOReleaseSummary
	var writeCount int32
	ok := t.Run("FollowUpUpdateAndRecovery", func(t *testing.T) {
		page, err := http.NewRequestWithContext(t.Context(), http.MethodGet, site.Origin+release.Path, nil)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := wp.transport.base.RoundTrip(page)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(reply.Body)
		reply.Body.Close()
		if err != nil || reply.StatusCode != 200 {
			t.Fatalf("cannot capture the published fixture page: %v", err)
		}
		cachedBody := string(body)
		// Simulate the 28-day observation with two complete archived GSC
		// windows. WordPress observations and the follow-up task are live.
		schedule := dueSchedule(672)
		seedSEOAcceptanceSearch(t, pg, site, release.Path)
		tx, err := pg.BeginSEOBridge(ctx, site.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		op, err := tx.ReleaseOperation(release.ID)
		if err != nil || op == nil {
			t.Fatalf("read durable release: %v", err)
		}
		op.Summary.Observed.At = time.Now().UTC().AddDate(0, 0, -30)
		now := time.Now().UTC()
		scope := db.SEOTaskScope{Origin: site.Origin, Paths: []string{release.Path}}
		stage := db.SEOClaimedWorkflowStage{SEOTaskStage: db.SEOTaskStage{SiteID: site.ID, SiteProfileVersion: tx.Site.ProfileVersion,
			CreatedAt: now, SEOTaskDetails: db.SEOTaskDetails{Scope: scope}}}
		observation := db.SEOReleaseMonitor{SEOReleaseMonitorSchedule: schedule, At: now, IndexStatus: "unknown"}
		source, err := s.collectSEOReleaseMonitor(ctx, tx, stage, op, &observation)
		var windows []db.SEOReleaseSearchWindow
		if err != nil || source == nil || !observation.ReplanReady ||
			json.Unmarshal(observation.Sources["search_console_windows"], &windows) != nil ||
			len(windows) != 2 || windows[0].ID != "fixture-gsc-recent" || windows[1].ID != "fixture-gsc-prior" {
			t.Fatalf("monitor did not require complete, comparable past evidence: %+v, %v", observation, err)
		}
		if err := tx.RecordSEOReleaseMonitor(observation, source); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if !t.Run("DailyQuotaResumesAfterUTCReset", func(t *testing.T) {
			exerciseSEOReleaseDailyQuota(t, s, wp, base, schedule, call, monitorAt)
		}) {
			return
		}

		writeCount = wp.transport.posts.Load()
		wp.transport.timeoutAfterCommit.Store(true)
		defer wp.transport.hideReadbacks.Store(false)
		defer wp.transport.holdPublicResponse.Store(nil)
		scheduleCtx, stopScheduler := context.WithCancel(t.Context())
		defer stopScheduler()
		scheduler := newScheduler(s)
		scheduler.tick = 300 * time.Millisecond
		go scheduler.Run(scheduleCtx)
		awaitRecovery := func(status, reason string, attempts int) {
			t.Helper()
			waitSEOAcceptance(t, status+" / "+reason, func() bool {
				next := monitorAt(672).NextTask
				if next == "" {
					return false
				}
				followup = taskDetail(next)
				if len(followup.Releases) != 1 {
					return false
				}
				op := followup.Releases[0]
				return op.Status == status && op.Recovery != nil && op.Recovery.NextAt != nil &&
					op.Recovery.Attempts == attempts && op.Recovery.LastError == reason
			})
		}
		awaitRecovery("delivery_unknown", "receipt_unavailable", 1)
		if followup.AutonomousApproval == nil || followup.Workflow == nil || followup.State != "running" {
			t.Fatalf("transient delivery closed the original workflow: %+v", followup)
		}
		update = followup.Releases[0]
		if update.Action != wordpress.UpdateReleased || update.Grant == nil ||
			update.Grant.ObjectID != release.Receipt.ObjectID || update.Grant.ObjectVersion != release.Receipt.Version ||
			update.Grant.After == release.Receipt.After || wp.transport.posts.Load() != writeCount+1 {
			t.Fatal("follow-up update lost the original binding or dispatched more than once")
		}
		var held bool
		if err := pg.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM seo.release_restore_holds h WHERE h.site_id=$1
AND h.operation_id=$2 AND h.expires_at>clock_timestamp() AND NOT EXISTS (SELECT 1 FROM seo.release_restore_settlements s
  WHERE (s.site_id,s.operation_id)=(h.site_id,h.operation_id)))`, site.ID, update.ID).Scan(&held); err != nil || !held {
			t.Fatalf("the recovery slot was not held while update delivery was uncertain: %v", err)
		}
		controlSEOAcceptance(t, s, operator, base, followup.ID, "pause")
		if os.Getenv("ARTEX_WP_FIXTURE_WEB") != "" {
			testSEOReleaseBrowser(t, s, site, session, operator, initialTask, followup.ID, update.ID, "delivery_unknown", taskDetail)
		}
		wp.transport.hideReadbacks.Store(true)
		wp.transport.hideReceipts.Store(false)
		time.Sleep(time.Until(*update.Recovery.NextAt) + 500*time.Millisecond)
		paused := taskDetail(followup.ID)
		if paused.RuntimeState != "paused" || paused.Releases[0].Status != "delivery_unknown" ||
			wp.transport.posts.Load() != writeCount+1 {
			t.Fatal("paused workflow proceeded after a recovery became due")
		}
		stopScheduler()
		reloadCtx, stopReloaded := context.WithCancel(t.Context())
		reloaded := reloadSEOAcceptanceRuntime(t, reloadCtx, s)
		defer func() {
			stopReloaded()
			waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := reloaded.engine.Wait(waitCtx); err != nil {
				t.Error(err)
			}
		}()
		reloaded.restoreTaskRuntimes()
		retryScheduler := newScheduler(reloaded)
		retryScheduler.tick = 300 * time.Millisecond
		go retryScheduler.Run(reloadCtx)
		controlSEOAcceptance(t, reloaded, operator, base, followup.ID, "resume")
		awaitRecovery("readback_pending", "readback_unavailable", 2)
		if followup.Releases[0].Receipt == nil || followup.Releases[0].Observed != nil {
			t.Fatal("a durable receipt was mistaken for independent object readback")
		}
		wp.transport.holdPublicResponse.Store(&cachedBody)
		wp.transport.hideReadbacks.Store(false)
		awaitRecovery("readback_pending", "public_body_stale", 3)
		// The task view and release list are read separately. Check the
		// immutable attempt itself once its successor is visible.
		var stale []byte
		if err := pg.QueryRowContext(ctx, `SELECT output_snapshot->'result' FROM seo.task_stages
WHERE site_id=$1 AND seo_task_id=$2 AND stage_type='release' AND revision=3 AND NOT current_attempt`,
			site.ID, followup.ID).Scan(&stale); err != nil {
			t.Fatal(err)
		}
		var staleEvidence db.SEOReleaseSummary
		if json.Unmarshal(stale, &staleEvidence) != nil || staleEvidence.Observed == nil ||
			staleEvidence.Public == nil || staleEvidence.Public.BodyStatus != "stale" {
			t.Fatal("an updated REST object with a cached old public body was incorrectly verified")
		}
		wp.transport.holdPublicResponse.Store(nil)
		waitSEOAcceptanceFor(t, 80*time.Second, "automatic revision and public-body verification", func() bool {
			followup = taskDetail(followup.ID)
			return followup.State == "completed" && len(followup.Releases) == 1 &&
				followup.Releases[0].Status == "verified" && followup.Releases[0].ID == update.ID
		})
		if wp.transport.posts.Load() != writeCount+1 {
			t.Fatal("read-only automatic recovery repeated the committed POST")
		}
		schedule.Replan = true
		if duplicate, err := pg.CreateReleaseMonitorTask(ctx, schedule); duplicate != nil || err != nil {
			t.Fatalf("a scheduler replay recreated the completed replan: %v", err)
		}
		var replans int
		if err := pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.release_monitor_replans
WHERE (site_id,operation_id)=($1,$2) AND task_id=$3`, site.ID, release.ID, followup.ID).Scan(&replans); err != nil || replans != 1 {
			t.Fatalf("expected exactly one persisted replan for the verified update: %d %v", replans, err)
		}
		// Let the restored runtime finish the monitoring task it can admit
		// immediately after the original release closes.
		waitSEOAcceptance(t, "the restarted runtime to finish immediate monitoring", func() bool {
			for _, item := range taskDetail(followup.ID).Monitoring {
				if item.Operation == update.ID && item.Hours == 0 && item.Status == "completed" &&
					item.Observation != nil && item.Observation.Status == "observed" {
					return true
				}
			}
			return false
		})
		// Member task responses intentionally redact model snapshots. Inspect
		// the durable record when asserting the selected test Profile.
		ledger, err := pg.GetSEOSharedTask(ctx, site.ID, followup.ID)
		if err != nil || ledger.Workflow == nil {
			t.Fatalf("read follow-up model ledger: %v", err)
		}
		var research, repairs int
		for _, row := range ledger.Workflow.Stages {
			if row.Role == db.SEOResearchRole && row.Dispatch != nil && row.State == "succeeded" {
				research++
			}
			if row.Type == "repair" && row.State == "succeeded" && row.Dispatch != nil {
				repairs++
			}
		}
		if research != 1 || repairs != 2 {
			t.Fatalf("follow-up missed research or independent repair: %d, %d", research, repairs)
		}
	})
	wp.transport.timeoutAfterCommit.Store(false)
	wp.transport.hideReceipts.Store(false)
	if !ok {
		return
	}
	if !t.Run("LastMonitorRetryAndFairAdmission", func(t *testing.T) {
		exerciseSEORecoveryMonitoring(t, s, wp, site, taskDetail(initialTask), followup, taskDetail)
	}) {
		return
	}
	if !t.Run("QuotaWaitRechecksExpiredEvidence", func(t *testing.T) {
		exerciseSEOExpiredQuotaWait(t, s, wp, site, owner, release, followup.Releases[0], taskDetail)
	}) {
		return
	}
	if !t.Run("ReservedConditionalRestore", func(t *testing.T) {
		exerciseSEOReservedRestore(t, s, wp, site, base, release.Path, call, taskDetail)
	}) {
		return
	}
	var workspace db.SEOReleaseWorkspace
	if err := json.Unmarshal(call("GET", base+"/autonomous/releases", "", "", 200), &workspace); err != nil ||
		len(workspace.Releases) < 3 || !workspace.CanManage {
		t.Fatalf("the workspace could not read the completed releases: %v", err)
	}
	if os.Getenv("ARTEX_WP_FIXTURE_WEB") != "" {
		testSEOReleaseBrowser(t, s, site, session, operator, initialTask, followup.ID, update.ID, "verified", taskDetail)
	} else if os.Getenv("ARTEX_WP_FIXTURE_REQUIRE_BROWSER") == "1" {
		t.Fatal("missing web export required for Chromium acceptance")
	}
	final := taskDetail(followup.ID)
	if len(final.Releases) != 1 || final.Releases[0].Status != "verified" || final.Releases[0].Receipt == nil ||
		final.Releases[0].Receipt.ObjectID != release.Receipt.ObjectID ||
		final.Releases[0].Receipt.RevisionID == release.Receipt.RevisionID ||
		final.Releases[0].Observed == nil || final.Releases[0].Observed.Status != "publish" {
		t.Fatal("reconciliation should verify the original published update without a second WordPress POST")
	}
	t.Run("ManualDiagnosticRemainsReadOnly", func(t *testing.T) {
		writes := wp.transport.posts.Load()
		raw := call("POST", base+"/autonomous/releases/"+update.ID+"/reconcile", "{}", "", 200)
		var reconciled db.SEOReleaseSummary
		if json.Unmarshal(raw, &reconciled) != nil || reconciled.Status != "verified" || wp.transport.posts.Load() != writes {
			t.Fatal("the manual diagnostic route did not return the automatically verified receipt")
		}
	})
	if workspace.Policy != nil {
		t.Run("RevocationBlocksDraftContinuation", func(t *testing.T) {
			exerciseSEORevokedDraft(t, s, wp, site, base, workspace.Policy.SEOReleaseSettings, call, taskDetail)
		})
	}
}

func reloadSEOAcceptanceRuntime(t *testing.T, ctx context.Context, old *Server) *Server {
	t.Helper()
	m := &Manager{pg: old.m.pg, legacyHistoryOnly: true, tasks: map[string]*Task{}, dir: t.TempDir()}
	s := &Server{m: m, engine: NewEngine(m), ctx: ctx, jwtKey: old.jwtKey,
		skillDir: old.skillDir, seoWordPressTransport: old.seoWordPressTransport}
	s.llmHealth, _ = newLLMHealthRegistry(ctx, nil)
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	if err := s.enableSEOSharedTasks(old.engine.seoPlanProvider); err != nil {
		t.Fatal(err)
	}
	return s
}

func controlSEOAcceptance(t *testing.T, s *Server, operator, base, task, action string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "https://workspace.example"+base+"/tasks/"+task+"/control",
		strings.NewReader(`{"action":"`+action+`"}`))
	req.Header.Set("Authorization", "Bearer "+operator)
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("%s task: %d %s", action, response.Code, response.Body.String())
	}
}

func seedSEOAcceptanceSearch(t *testing.T, pg *db.DB, site db.SEOSite, path string) {
	t.Helper()
	if _, err := pg.Exec(`INSERT INTO seo.gsc_connections(site_id,revision,property,status,credential,checked_at)
VALUES($1,1,$2,'connected',decode('00','hex'),clock_timestamp())`, site.ID, site.Origin+"/"); err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct {
		id          string
		offset      int
		impressions int
		clicks      int
	}{{"fixture-gsc-duplicate", -25, 120, 12}, {"fixture-gsc-prior", -16, 100, 10}, {"fixture-gsc-recent", -9, 60, 5}, {"fixture-gsc-future", 1, 30, 2}} {
		start := time.Now().UTC().AddDate(0, 0, sample.offset).Format(time.DateOnly)
		if _, err := pg.Exec(`INSERT INTO seo.gsc_versions(id,site_id,query_key,property,start_date,end_date,created_at,record)
VALUES($1,$2,'fixture-page-daily',$3,$4::text,(($4::text)::date+6)::text,clock_timestamp(),'{}')`,
			sample.id, site.ID, site.Origin+"/", start); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.Exec(`INSERT INTO seo.gsc_rows(site_id,version_id,row_key,day,page,query,country,device,clicks,impressions,position)
SELECT $1,$2,day::text,day::text,$3,'','','',$4,$5,5
FROM generate_series($6::date, $6::date+6, interval '1 day') sample(at) CROSS JOIN LATERAL (SELECT at::date AS day) d`,
			site.ID, sample.id, site.Origin+path, sample.clicks, sample.impressions, start); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pg.Exec(`INSERT INTO seo.gsc_rows(site_id,version_id,row_key,day,page,query,country,device,clicks,impressions,position)
SELECT site_id,version_id,'duplicated-day',day,page,query,country,device,clicks,impressions,position
FROM seo.gsc_rows WHERE site_id=$1 AND version_id='fixture-gsc-duplicate' ORDER BY day LIMIT 1`, site.ID); err != nil {
		t.Fatal(err)
	}
}

func testSEOReleaseBrowser(t *testing.T, s *Server, site db.SEOSite, session, operator, task, followup, operation, expected string,
	taskDetail func(string) db.SEOSharedTask) {
	t.Helper()
	files := http.FileServer(http.Dir(os.Getenv("ARTEX_WP_FIXTURE_WEB")))
	handler := s.Handler()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			handler.ServeHTTP(w, r)
			return
		}
		files.ServeHTTP(w, r)
	}))
	defer srv.Close()
	prefix := "SEOChromium_"
	if expected == "delivery_unknown" {
		prefix = "RecoveryChromium_"
	}
	for _, width := range []string{"1440", "412"} {
		t.Run(prefix+width, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "node", "../integrations/wordpress/test/seo-browser.cjs", width)
			cmd.Env = append(os.Environ(), "ARTEX_R505_UI_BASE="+srv.URL, "ARTEX_R505_UI_SESSION="+session, "ARTEX_R505_UI_ADMIN="+operator,
				"ARTEX_R505_UI_SITE="+site.ID, "ARTEX_R505_UI_INITIAL="+task, "ARTEX_R505_UI_FOLLOWUP="+followup,
				"ARTEX_R505_UI_OPERATION="+operation, "ARTEX_R505_UI_EXPECT="+expected)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("SEO Chromium: %s: %v", out, err)
			}
			t.Log(strings.TrimSpace(string(out)))
			detail := taskDetail(followup)
			if len(detail.Releases) != 1 || detail.Releases[0].Status != expected {
				t.Fatalf("Chromium observed an unexpected WordPress update state, want %s", expected)
			}
		})
	}
}
