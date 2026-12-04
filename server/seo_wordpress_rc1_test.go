package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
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
		wp := newWPFixture(t)
		const path = "/rc1-seo-new/"
		site := db.SEOSite{ID: wpFixtureSite, Origin: wpFixtureOrigin, Name: "隔离首发站", Language: "zh-cn", Pages: []string{"/", path}}
		f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{count: 1}, site, path)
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
		// Load the queued release attempt and immutable commands into a fresh
		// shared manager and engine. Only the original receipt becomes reachable.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		manager := &Manager{pg: f.pg, legacyHistoryOnly: true, tasks: map[string]*Task{}, dir: f.s.m.dir}
		reloaded := &Server{m: manager, engine: NewEngine(manager), ctx: ctx,
			jwtKey: f.s.jwtKey, skillDir: f.s.skillDir, seoWordPressTransport: scope}
		reloaded.llmHealth, reloaded.llmHealthSync = newLLMHealthRegistry(ctx, f.pg)
		defer reloaded.FlushLLMHealth()
		if err := reloaded.prepareSEORegistry(); err != nil {
			t.Fatal(err)
		}
		if err := reloaded.enableSEOSharedTasks(f.textProvider); err != nil {
			t.Fatal(err)
		}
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
