package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestWordPressRC1SEO(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_RC1_REQUIRED") != "1" {
		t.Skip("requires the isolated RC WordPress artifact fixture")
	}
	t.Run("CreateWithImageAndIndependentQA", func(t *testing.T) {
		t.Setenv("ARTEX_SECRET_KEY", "")
		wp := newWPFixture(t)
		const path = "/rc1-seo-new/"
		site := db.SEOSite{ID: wpFixtureSite, Origin: wpFixtureOrigin, Name: "隔离首发站", Language: "zh-cn", Pages: []string{"/", path}}
		sourceDSN, keyDir := seoRuntimeTestDSN(t), t.TempDir()
		source := openRC1SEOTestDatabase(t, sourceDSN, keyDir)
		f := newSEOImageWorkflowTestOnDB(t, seoImageWorkflowCase{count: 1}, site, path, source)
		credential := wordpress.Credential{Login: "fixture-release", Signing: wp.credential.Signing,
			Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))}
		media := &wpImageWorkflowTransport{base: wp.transport.base}
		scope := &wpReleaseFixtureTransport{base: media}
		scope.drop.Store(true)
		scope.hideReceipts.Store(true)
		f.s.seoWordPressTransport = scope
		armSEOReleaseFixture(t, f.s, site, f.owner, seoReleaseWorkflowFixture{transport: scope, credential: credential})
		settings := db.SEOReleaseSettings{Enabled: true, SEOAdapter: wordpress.BridgeNativeSEO,
			Types: []string{"post"}, Paths: []string{path}, Statuses: []string{"publish"},
			Actions: []string{wordpress.PublishDraft}, DailyPublishes: 1, DailyOperations: 4, TaskTokens: 220000,
			DailyTokens: 450000, DailyCost: 1000000, FinalQA: true, IndependentModels: true, Readback: true,
			Images: &db.SEOImagePolicy{DefaultCount: 1, MaxAssets: 3, MaxBodyUses: 3,
				AllowFeatured: true, MaxAttempts: 2, TaskCost: 20000, DailyCost: 20000}}
		var policy db.SEOReleasePolicy
		raw := f.call(http.MethodPut, f.autonomous()+"/release-policy", db.SEOReleasePolicyChange{Revision: 1, Settings: settings}, "", http.StatusOK)
		if json.Unmarshal(raw, &policy) != nil || !wordpress.ValidHash(policy.SEOAdapterVersion) {
			t.Fatal("site policy did not freeze a signed Bridge adapter")
		}
		stop := runRC1SEOFixtureScheduler(t, f.s)
		defer stop()
		id := f.submit(1)
		var task db.SEOSharedTask
		waitSEOAcceptanceFor(t, 60*time.Second, "committed draft with missing response and receipt", func() bool {
			task = f.status(id)
			return len(task.Releases) == 1 && task.Releases[0].Status == "delivery_unknown"
		})
		draftOperation := task.Releases[0].ID
		stop()
		doneCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancelWait()
		if err := f.s.engine.Wait(doneCtx); err != nil {
			t.Fatal(err)
		}
		resumeDB := source
		if os.Getenv("ARTEX_WP_FIXTURE_RC1_BACKUP") == "1" {
			resumeDB = restoreRC1SEOTestDatabase(t, sourceDSN, keyDir)
			before, err := resumeDB.GetSEOSharedTask(t.Context(), site.ID, id)
			if err != nil || before.AutonomousApproval == nil || len(before.Releases) != 1 ||
				before.Releases[0].ID != draftOperation || before.Releases[0].Status != "delivery_unknown" {
				t.Fatalf("restored center did not preserve the signed grant and pending draft operation: %v", err)
			}
			t.Log("PostgreSQL archive and the original private encryption key restored before WordPress reconciliation")
		}
		// Load the queued release attempt and immutable commands into a fresh
		// shared manager and engine. Only the original receipt becomes reachable.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		manager := &Manager{pg: resumeDB, legacyHistoryOnly: true, tasks: map[string]*Task{}, dir: f.s.m.dir}
		reloaded := &Server{m: manager, engine: NewEngine(manager), ctx: ctx,
			jwtKey: f.s.jwtKey, skillDir: f.s.skillDir, seoWordPressTransport: scope}
		reloaded.llmHealth, reloaded.llmHealthSync = newLLMHealthRegistry(ctx, resumeDB)
		defer func() {
			cancel()
			reloaded.FlushLLMHealth()
		}()
		if err := reloaded.prepareSEORegistry(); err != nil {
			t.Fatal(err)
		}
		if err := reloaded.enableSEOSharedTasks(f.textProvider); err != nil {
			t.Fatal(err)
		}
		f.pg = resumeDB
		f.handler = reloaded.Handler()
		scope.hideReceipts.Store(false)
		reloaded.restoreTaskRuntimes()
		defer runRC1SEOFixtureScheduler(t, reloaded)()
		waitSEOAcceptanceFor(t, 90*time.Second, "RC1 create verified", func() bool {
			task = f.status(id)
			return task.State == "completed" || task.State == "failed"
		})
		if task.State != "completed" || task.AutonomousApproval == nil || len(task.Releases) != 2 ||
			scope.posts.Load() != 2 || scope.drop.Load() || media.media.Load() != 1 || f.generated.Load() != 1 || f.visual.Load() != 1 {
			t.Fatalf("incomplete RC workflow %s/%s approvals=%v releases=%+v sends=%d",
				task.State, task.EndReason, task.AutonomousApproval != nil, task.Releases, scope.posts.Load())
		}
		f.call(http.MethodGet, "/api/seo/v1/sites/"+site.ID+"/tasks/"+id, nil, "", http.StatusOK)
		t.Log("original draft reconciled, one media import, one draft write and one publish write")
		for _, release := range task.Releases {
			if release.Status != "verified" || release.Receipt == nil || release.Receipt.Contract != wordpress.SEOPublishContract ||
				release.Receipt.SEOAdapterVersion != policy.SEOAdapterVersion || release.Grant.Approval != task.AutonomousApproval.ID || release.Grant.ApprovalVersion != task.AutonomousApproval.Version ||
				!wordpress.ValidHash(release.Grant.ContentHash) {
				t.Fatalf("RC metadata proof did not survive the release: %+v", release)
			}
			if release.Grant.Action == wordpress.StageDraft && release.ID != draftOperation {
				t.Fatal("restart did not reconcile the original remote draft operation")
			}
			if release.Grant.Action == wordpress.PublishDraft &&
				(release.Public == nil || release.Public.SEOHead == nil || release.Public.SEOHead.Title != "独立搜索标题" ||
					release.Public.SEOHead.Description != "按已核验资料编写的搜索说明") {
				t.Fatalf("metadata never reached the real public article: %+v", release.Public)
			}
		}
	})
	t.Run("ExistingPlainMetadataRecapture", testRC1PlainMetadataRecapture)
	t.Run("ExistingManagedPage", func(t *testing.T) {
		runWordPressManagedWorkflowFixture(t, "/rc1-seo-existing/", "rc1-seo-existing", false, 1, false, true)
	})
}

func runRC1SEOFixtureScheduler(t *testing.T, server *Server) func() {
	t.Helper()
	scheduler := newScheduler(server)
	scheduler.tick = 150 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		scheduler.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func openRC1SEOTestDatabase(t *testing.T, dsn, keyDir string) *db.DB {
	t.Helper()
	database, err := db.Open(dsn)
	if err != nil {
		t.Fatal("open disposable RC1 PostgreSQL database")
	}
	t.Cleanup(func() { database.Close() })
	if err := database.InitSecrets(keyDir); err != nil {
		t.Fatal("load RC1 PostgreSQL encryption key")
	}
	return database
}

func restoreRC1SEOTestDatabase(t *testing.T, sourceDSN, keyDir string) *db.DB {
	t.Helper()
	source, err := url.Parse(sourceDSN)
	if err != nil || source.Hostname() != "127.0.0.1" || !strings.HasPrefix(source.Path, "/artex_seo_test_") {
		t.Fatal("RC1 backup rehearsal requires a loopback disposable PostgreSQL database")
	}
	archive := filepath.Join(t.TempDir(), "center.pg")
	key, err := os.ReadFile(filepath.Join(keyDir, "secret.key"))
	if err != nil {
		t.Fatal("read disposable encryption key")
	}
	restoredKeys := t.TempDir()
	if err := os.WriteFile(filepath.Join(restoredKeys, "secret.key"), key, 0600); err != nil {
		t.Fatal("restore disposable encryption key")
	}
	file, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal("create protected RC1 PostgreSQL archive")
	}
	dump := exec.CommandContext(t.Context(), "pg_dump", "--format=custom", "--no-owner", "--no-privileges", "--dbname", sourceDSN)
	dump.Stdout = file
	dumpErr := dump.Run()
	if closeErr := file.Close(); dumpErr != nil || closeErr != nil {
		t.Fatal("pg_dump failed in disposable RC1 backup rehearsal")
	}
	targetDSN := seoRuntimeTestDSN(t)
	admin, err := url.Parse(targetDSN)
	if err != nil || admin.Hostname() != "127.0.0.1" {
		t.Fatal("RC1 backup rehearsal requires a loopback disposable PostgreSQL server")
	}
	name := strings.TrimPrefix(admin.Path, "/")
	admin.Path = "/postgres"
	control, err := sql.Open("pgx", admin.String())
	if err != nil {
		t.Fatal("open disposable RC1 database administrator")
	}
	defer control.Close()
	if _, err := control.ExecContext(t.Context(), fmt.Sprintf(`CREATE DATABASE "%s"`, name)); err != nil {
		t.Fatal("create disposable RC1 restore database")
	}
	if err := exec.CommandContext(t.Context(), "pg_restore", "--exit-on-error", "--no-owner", "--no-privileges",
		"--dbname", targetDSN, archive).Run(); err != nil {
		t.Fatal("pg_restore failed in disposable RC1 backup rehearsal")
	}
	return openRC1SEOTestDatabase(t, targetDSN, restoredKeys)
}
