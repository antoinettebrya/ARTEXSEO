package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/searchsync"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/norma/llm"
	"github.com/google/uuid"
)

func TestWordPressR604ManagedWorkflow(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_MANAGED_REQUIRED") != "1" {
		t.Skip("requires the isolated managed WordPress fixture")
	}
	t.Run("NestedPageTwoUpdatesAndUnchanged", func(t *testing.T) {
		runWordPressManagedWorkflowFixture(t, "/services/managed-workflow/", "managed-workflow", true, 3, false, false)
	})
	t.Run("OrdinaryPage", func(t *testing.T) {
		runWordPressManagedWorkflowFixture(t, "/managed-ordinary-page/", "managed-ordinary-page", false, 1, false, false)
	})
	t.Run("StaticHomepage", func(t *testing.T) {
		runWordPressManagedWorkflowFixture(t, "/", "managed-static-home", false, 1, false, false)
	})
	t.Run("UnresolvedNoOpDoesNotReadmit", func(t *testing.T) {
		runWordPressManagedWorkflowFixture(t, "/managed-unresolved-page/", "managed-unresolved-page", false, 0, false, false)
	})
	t.Run("GSCObservationGatesSearchOnly", func(t *testing.T) {
		runWordPressManagedWorkflowFixture(t, "/managed-search-observation/", "managed-search-observation", false, 0, true, false)
	})
}

func runWordPressManagedWorkflowFixture(t *testing.T, target, slug string, nested bool, rounds int, searchObservation, seoMode bool) {
	t.Helper()
	ctx := t.Context()
	wp := newWPFixture(t)
	var guideID, guideBody string
	if nested {
		guideBody = "服务使用指南和相关说明。"
		guideID = wpFixtureCLI(t, "post", "create", "--post_type=page", "--post_status=publish", "--post_author=1",
			"--post_name=managed-link-guide", "--post_title=服务说明指南", "--post_content="+guideBody, "--porcelain")
		defer wpFixtureCLI(t, "post", "update", guideID, "--post_status=draft")
	}
	rawID := wpFixtureCLI(t, "eval", "$slug = "+strconv.Quote(slug)+"; $nested = "+strconv.FormatBool(nested)+
		"; $search_observation = "+strconv.FormatBool(searchObservation)+";"+`
$parent = get_page_by_path('services');
$parent_id = !$nested ? 0 : ($parent ? $parent->ID : wp_insert_post(array('post_type'=>'page','post_name'=>'services',
    'post_title'=>'Services','post_status'=>'publish','post_author'=>1)));
$image = wp_upload_bits('managed-workflow.png', null, base64_decode('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+X2eQAAAAASUVORK5CYII='));
if ($image['error']) { throw new RuntimeException($image['error']); }
$attachment = wp_insert_attachment(array('post_mime_type'=>'image/png','post_title'=>'Managed diagram','post_status'=>'inherit','post_author'=>1), $image['file']);
$body = <<<'BODY'
<!-- wp:heading {"level":3} -->
<h3 class="wp-block-heading">服务须知</h3>
<!-- /wp:heading -->

<!-- wp:paragraph -->
<p>阅读<a href="/services/"><strong>现有服务</strong></a>，了解原文。</p>
<!-- /wp:paragraph -->

<!-- wp:list -->
<ul class="wp-block-list">
<!-- wp:list-item -->
<li>核对固定路径</li>
<!-- /wp:list-item -->
<!-- wp:list-item -->
<li>保留现有正文</li>
<!-- /wp:list-item -->
</ul>
<!-- /wp:list -->
BODY;
if ($nested) {
    $body = str_replace('，了解原文。','，另见<a>查看指南</a>。', $body);
}
$body .= "\n\n<!-- wp:image {\"id\":" . $attachment . ",\"sizeSlug\":\"full\"} -->\n" .
    '<figure class="wp-block-image size-full"><img src="' . esc_url($image['url']) . '" class="wp-image-' .
    $attachment . '"/><figcaption class="wp-element-caption">原图注</figcaption></figure>' . "\n<!-- /wp:image -->";
if ($search_observation) {
    $body = str_replace(array('wp:heading {"level":3}', '<h3 ', '</h3>', '<img src='),
        array('wp:heading', '<h2 ', '</h2>', '<img alt="原说明" src='), $body);
}
echo wp_insert_post(array('post_type'=>'page','post_name'=>$slug,'post_title'=>'服务说明','post_content'=>$body,
    'post_status'=>'publish','post_author'=>1,'post_parent'=>$parent_id), true);
`)
	objectID, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || objectID <= 0 {
		t.Fatalf("could not create isolated page: %q", rawID)
	}
	defer wpFixtureCLI(t, "post", "update", rawID, "--post_status=draft")
	home := target == "/"
	if home {
		mode := wpFixtureCLI(t, "option", "get", "show_on_front")
		front := wpFixtureCLI(t, "option", "get", "page_on_front")
		defer func() {
			wpFixtureCLI(t, "option", "update", "show_on_front", mode)
			wpFixtureCLI(t, "option", "update", "page_on_front", front)
		}()
		wpFixtureCLI(t, "option", "update", "page_on_front", rawID)
		wpFixtureCLI(t, "option", "update", "show_on_front", "page")
		// Yoast created the object's indexable before WordPress made it the
		// homepage. Reindex the disposable site using the newly active route.
		if wpFixtureCLI(t, "eval", "echo defined('WPSEO_VERSION') ? 'yes' : 'no';") == "yes" {
			wpFixtureCLI(t, "yoast", "index", "--reindex", "--skip-confirmation")
		}
	}
	wpFixtureCLI(t, "eval", "sleep(1);")
	credential := wordpress.Credential{Login: "fixture-release", Signing: wp.credential.Signing,
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))}
	scope := &wpReleaseFixtureTransport{base: wp.transport.base}
	scope.drop.Store(true)
	const fixturePath = "/legacy-policy-target/"
	site := db.SEOSite{ID: wpFixtureSite, Origin: wpFixtureOrigin, Name: "WordPress 管理范围", Language: "zh-cn",
		Pages: []string{"/", fixturePath}}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{}, site, fixturePath)
	f.s.seoWordPressTransport = scope
	if home {
		public, err := wordpress.ProbePublicPage(ctx, site.Origin, "/", scope)
		if err != nil || !sameSEOAssetPath(public.URL, site.Origin, "/") ||
			public.Canonical != "" && !sameSEOAssetPath(public.Canonical, site.Origin, "/") {
			t.Fatalf("isolated homepage public routing did not settle: URL=%q canonical=%q %v", public.URL, public.Canonical, err)
		}
	}
	armSEOReleaseFixture(t, f.s, site, f.owner, seoReleaseWorkflowFixture{transport: scope, credential: credential})
	policy := db.SEOAutonomousPolicyChange{Revision: 1, Enabled: true, Settings: db.SEOAutonomousSettings{
		AllowedContentTypes: []string{"article"}, AllowedPaths: []string{fixturePath},
		AllowedActions: []string{"create_body_draft", "update_body_blocks"}, AllowedLanguages: []string{"zh-cn"},
		MaxDailyProposals: 3, MaxDailyOperations: 3, MaxTaskTokens: 220000, MaxDailyTokens: 450000,
	}}
	f.call(http.MethodPut, f.autonomous()+"/policy", policy, "", http.StatusOK)
	settings := db.SEOReleaseSettings{Enabled: true, Types: []string{"post"}, Statuses: []string{"publish"},
		Paths: []string{fixturePath}, Actions: []string{wordpress.UpdateReleased}, DailyUpdates: 3, DailyOperations: 3,
		TaskTokens: 220000, DailyTokens: 450000, AICostMode: db.SEOAIQualityCompletion,
		FinalQA: true, IndependentModels: true, Readback: true}
	if seoMode {
		settings.SEOAdapter = wordpress.BridgeNativeSEO
	}
	f.call(http.MethodPut, f.autonomous()+"/release-policy", db.SEOReleasePolicyChange{Revision: 1, Settings: settings}, "", http.StatusOK)
	prefix := "/"
	if nested {
		prefix = "/services/"
	}
	config := db.SEOPageOperationChange{Settings: db.SEOPageOperationSettings{
		Enabled: true, IncludeExisting: true, IncludeSystem: true, AutoUpdate: true, Types: []string{"page"},
		Prefixes: []string{prefix}, Fields: []string{"body"},
		InventoryHours: 1, InventoryBatch: 12, CheckHours: 1, CheckBatch: 12,
		DailyUpdates: 3, EvidenceMaxHours: 24, Timezone: "UTC",
	}}
	f.call(http.MethodPut, "/api/seo/v1/sites/"+site.ID+"/page-catalog/policy", config, "", http.StatusOK)

	var writerCalls, reviewerCalls, finalCalls atomic.Int32
	f.s.engine.seoPlanProvider = managedWorkflowFixtureModel(t, target, rounds == 0 && !searchObservation, searchObservation, &writerCalls, &reviewerCalls, &finalCalls)
	if searchObservation {
		gsc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/oauth":
				fmt.Fprint(w, `{"access_token":"isolated","token_type":"Bearer"}`)
			case r.Method == http.MethodGet:
				fmt.Fprintf(w, `{"siteUrl":%q,"permissionLevel":"siteFullUser"}`, site.Origin+"/")
			default:
				var query struct {
					StartDate  string   `json:"startDate"`
					EndDate    string   `json:"endDate"`
					Dimensions []string `json:"dimensions"`
				}
				if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
					http.Error(w, "invalid isolated GSC request", http.StatusBadRequest)
					return
				}
				if !slices.Equal(query.Dimensions, []string{"date"}) {
					fmt.Fprint(w, `{"responseAggregationType":"byPage","rows":[]}`)
					return
				}
				start, startErr := time.Parse(time.DateOnly, query.StartDate)
				end, endErr := time.Parse(time.DateOnly, query.EndDate)
				if startErr != nil || endErr != nil {
					http.Error(w, "invalid isolated GSC window", http.StatusBadRequest)
					return
				}
				var rows []map[string][]string
				for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
					rows = append(rows, map[string][]string{"keys": {day.Format(time.DateOnly)}})
				}
				json.NewEncoder(w).Encode(map[string]any{"responseAggregationType": "byProperty", "rows": rows})
			}
		}))
		t.Cleanup(gsc.Close)
		f.s.seoSearchClients.GSC = searchsync.HTTPOptions{BaseURL: gsc.URL, TokenURL: gsc.URL + "/oauth", Client: gsc.Client()}
	}
	scheduleCtx, cancel := context.WithCancel(ctx)
	scheduler := newScheduler(f.s)
	scheduler.tick = 150 * time.Millisecond
	done := make(chan struct{})
	go func() {
		defer close(done)
		scheduler.Run(scheduleCtx)
	}()
	defer func() { cancel(); <-done }()
	defer func() {
		if t.Failed() {
			var stages []byte
			if err := f.pg.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(task_state,stage_type,state,error)),'[]'::jsonb)
FROM (SELECT t.state AS task_state,s.stage_type,s.state,s.output_snapshot->>'error' AS error
 FROM seo.tasks t LEFT JOIN seo.task_stages s ON (s.site_id,s.seo_task_id)=(t.site_id,t.id)
 WHERE t.site_id=$1 ORDER BY t.created_at DESC,s.created_at DESC LIMIT 24) recent`, site.ID).Scan(&stages); err == nil {
				t.Logf("fixture task and stage states: %s", stages)
			}
			var assets []byte
			if err := f.pg.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(path,capability,result,failure)),'[]'::jsonb)
FROM seo.page_assets WHERE (site_id,object_type,object_id)=($1,'page',$2)`, site.ID, objectID).Scan(&assets); err == nil {
				t.Logf("catalog state for the fixture page: %s", assets)
			}
		}
	}()

	if searchObservation {
		verifyManagedWorkflowSearchObservation(t, f, scope, target, objectID, &writerCalls, &reviewerCalls, &finalCalls)
		return
	}
	var previousVersion string
	for round := 1; round <= max(rounds, 2); round++ {
		if (rounds == 1 && round > 1) || (rounds == 3 && round > 3) {
			break
		}
		if round > 1 {
			// Advance the disposable catalog's next check without waiting an hour.
			f.exec(`UPDATE seo.page_assets SET next_due_at=clock_timestamp()
WHERE site_id=$1 AND object_type='page' AND object_id=$2`, site.ID, objectID)
		}
		if round == 3 || rounds == 0 && round == 2 {
			want := "unchanged"
			writes := int32(2)
			if rounds == 0 {
				want, writes = "issues_unresolved", 0
			}
			var count int
			waitSEOAcceptanceFor(t, 25*time.Second, "page recheck after optimization", func() bool {
				var status string
				err := f.pg.QueryRowContext(ctx, `SELECT a.result,(SELECT count(*) FROM seo.page_check_observations c
WHERE (c.site_id,c.connection_id,c.object_type,c.object_id)=(a.site_id,a.connection_id,a.object_type,a.object_id))
FROM seo.page_assets a WHERE (a.site_id,a.object_type,a.object_id)=($1,'page',$2)`, site.ID, objectID).Scan(&status, &count)
				return err == nil && status == want && count >= round
			})
			var admissions, addressed int
			err := f.pg.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE i.state='addressed')
FROM seo.page_update_admissions a JOIN seo.page_optimization_opportunities o USING(site_id,connection_id,object_type,object_id)
JOIN seo.optimization_opportunities i ON (i.site_id,i.id)=(o.site_id,o.opportunity_id)
WHERE (a.site_id,a.object_type,a.object_id)=($1,'page',$2) AND a.opportunity_revision=o.revision`, site.ID, objectID).Scan(&admissions, &addressed)
			if err != nil || admissions != round-1 || rounds == 0 && addressed != 0 || scope.posts.Load() != writes {
				t.Fatalf("unexpected repeat admission or write: admissions=%d addressed=%d writes=%d %v", admissions, addressed, scope.posts.Load(), err)
			}
			continue
		}
		var taskID, admission, evidenceVersion string
		waitSEOAcceptanceFor(t, 35*time.Second, "shared page update admitted", func() bool {
			err := f.pg.QueryRowContext(ctx, `SELECT task_id,id,record->>'evidence_version' FROM seo.page_update_admissions
WHERE (site_id,object_type,object_id,opportunity_revision)=($1,'page',$2,$3)`, site.ID, objectID, round).
				Scan(&taskID, &admission, &evidenceVersion)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
			return err == nil
		})
		if evidenceVersion == previousVersion {
			t.Fatalf("round %d reused approval evidence after content changed", round)
		}
		previousVersion = evidenceVersion
		var task db.SEOSharedTask
		waitSEOAcceptanceFor(t, 45*time.Second, "terminal managed page workflow", func() bool {
			task = f.status(taskID)
			return task.State == "completed" || task.State == "failed"
		})
		if task.State != "completed" || task.AutonomousApproval == nil {
			t.Fatalf("round %d did not complete independent QA: state=%s reason=%s approval=%v",
				round, task.State, task.EndReason, task.AutonomousApproval != nil)
		}
		if rounds == 0 {
			var result string
			err := f.pg.QueryRowContext(ctx, `SELECT result FROM seo.page_assets WHERE (site_id,object_type,object_id)=($1,'page',$2)`,
				site.ID, objectID).Scan(&result)
			if err != nil || result != "issues_unresolved" || scope.posts.Load() != 0 || len(task.Releases) != 0 {
				t.Fatalf("the catalog did not record the no-op: result=%s err=%v", result, err)
			}
			continue
		}
		if len(task.Releases) != 1 {
			t.Fatalf("round %d did not produce a dedicated update: %+v", round, task.Releases)
		}
		op := task.Releases[0]
		if op.Status != "verified" || op.Grant == nil || op.Grant.PageAdmission != admission || op.Grant.ObjectType != "page" ||
			op.Receipt == nil || op.Receipt.ID != op.ID || op.Receipt.ObjectID != objectID || op.Receipt.RevisionID < 1 ||
			op.Observed == nil || op.Observed.URL != site.Origin+target || op.Public == nil || op.Public.BodyStatus != "matched" {
			t.Fatalf("round %d did not verify the typed update: %+v", round, op)
		}
		if seoMode && (op.Receipt.Contract != wordpress.SEOPublishContract || op.Receipt.SEOAdapter != wordpress.BridgeNativeSEO ||
			op.Public.SEOHead == nil || op.Public.SEOHead.Title != "已有页面搜索标题" || op.Public.SEOHead.Description != "服务说明的独立搜索摘要") {
			t.Fatalf("managed SEO metadata not verified: %+v", op.Public)
		}
		if scope.posts.Load() != int32(round) || scope.drop.Load() {
			t.Fatalf("round %d issued repeated writes or did not exercise the first lost response: posts=%d", round, scope.posts.Load())
		}
		want := "issues_resolved"
		if nested && round == 1 {
			want = "issues_partially_resolved"
		}
		if outcome := op.Observed.PageOptimization; outcome == nil || outcome.Status != want || !outcome.WriteSucceeded {
			t.Fatalf("round %d did not independently verify issue closure: %+v", round, outcome)
		}
	}
	expectedWrites := int32(min(rounds, 2))
	expectedReviews := max(1, expectedWrites)
	if writerCalls.Load() != expectedReviews || reviewerCalls.Load() != expectedReviews || finalCalls.Load() != expectedReviews ||
		scope.posts.Load() != expectedWrites {
		t.Fatalf("unexpected calls: writer=%d reviewer=%d final=%d WordPress POST=%d", writerCalls.Load(), reviewerCalls.Load(),
			finalCalls.Load(), scope.posts.Load())
	}
	id := strconv.FormatInt(objectID, 10)
	if author := wpFixtureCLI(t, "post", "get", id, "--field=post_author"); author != "1" {
		t.Fatalf("the original WordPress author changed to %s", author)
	}
	content := wpFixtureCLI(t, "post", "get", id, "--field=post_content")
	if rounds == 0 {
		return
	}
	if !strings.Contains(content, `<a href="/services/"><strong>现有服务</strong></a>`) ||
		!strings.Contains(content, "<li>保留现有正文</li>") ||
		!strings.Contains(content, `alt="服务范围示意图"`) || !strings.Contains(content, `<h2 class="wp-block-heading">服务须知</h2>`) ||
		len(wordpress.ManagedBodyIssues(content, nil)) != 0 || nested && !strings.Contains(content, `<a href="/managed-link-guide/">查看指南</a>`) {
		t.Fatalf("repeated updates did not preserve the real rich page: %s", content)
	}
	if nested && wpFixtureCLI(t, "post", "get", guideID, "--field=post_content") != guideBody {
		t.Fatal("read-only link destination was modified")
	}
	if home {
		client, err := wordpress.New(site.Origin, site.ID, credential, scope)
		if err != nil {
			t.Fatal(err)
		}
		enrolled, err := client.GetSiteIdentity(ctx)
		if err != nil {
			t.Fatal(err)
		}
		identity, err := client.GetReleaseIdentity(ctx, enrolled)
		if err != nil || !identity.AllowsManagedUpdate("page", "/", false, true) || identity.AllowsManagedUpdate("post", "/", false, true) {
			t.Fatalf("incorrect static homepage capability: %+v %v", identity, err)
		}
		wpFixtureCLI(t, "option", "update", "show_on_front", "posts")
		if _, err = client.ReadManagedReleaseObject(ctx, identity, "page", objectID, "/"); !errors.Is(err, wordpress.ErrAbsent) ||
			scope.posts.Load() != expectedWrites {
			t.Fatalf("blog index unexpectedly kept the static page identity: %v", err)
		}
	}
}

func verifyManagedWorkflowSearchObservation(t *testing.T, f *seoImageWorkflowTest, scope *wpReleaseFixtureTransport,
	target string, object int64, writers, reviewers, finals *atomic.Int32) {
	t.Helper()
	ctx, site := t.Context(), f.site
	var catalogTask string
	waitSEOAcceptanceFor(t, 35*time.Second, "clean target enters the page catalog", func() bool {
		err := f.pg.QueryRowContext(ctx, `SELECT task_id FROM seo.page_check_observations
WHERE site_id=$1 AND object_type='page' AND object_id=$2 AND result='unchanged' LIMIT 1`, site.ID, object).Scan(&catalogTask)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return err == nil
	})
	property := site.Origin + "/"
	f.call(http.MethodPut, f.autonomous()+"/search-sources/gsc", db.SEOSearchSourceChange{
		Enabled: true, IntervalHours: 24, Settings: db.SEOSearchSettings{Property: property},
		Credentials: &db.SEOSearchCredentials{ClientID: "isolated", ClientSecret: "isolated", RefreshToken: "isolated"},
	}, "", http.StatusOK)
	// Seed validated archives with the requested comparative windows. Any
	// provider request for another window stays with the loopback fixture.
	publishWindows := func(currentStart time.Time) (current string) {
		t.Helper()
		tx, err := f.pg.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := tx.ExecContext(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		}
		for _, window := range []struct {
			start  time.Time
			clicks int
		}{{currentStart.AddDate(0, 0, -7), 10}, {currentStart, 2}} {
			from, through := window.start.Format(time.DateOnly), window.start.AddDate(0, 0, 6).Format(time.DateOnly)
			id := uuid.NewString()
			exec(`INSERT INTO seo.search_sync_attempts(id,site_id,task_id,source,revision,kind,fingerprint,claim_hash,requested,state,finished_at)
VALUES($1,$2,$3,'gsc',1,'search_analytics',$4,'isolated','{}','ready',clock_timestamp())`, id, site.ID, catalogTask, from)
			exec(`INSERT INTO seo.search_archive_versions(id,site_id,source,revision,kind,fingerprint,status,requested,version)
VALUES($1,$2,'gsc',1,'search_analytics',$3,'ready',
 jsonb_build_object('paths',jsonb_build_array($4::text),'start_date',$3::text,'end_date',$5::text),
 jsonb_build_object('complete',true,'property',$6::text,'url_aggregation','byPage','url_rows',
  (SELECT jsonb_agg(jsonb_build_object('page',$7::text,'day',($3::date+d)::text,'clicks',$8::int,'impressions',30))
   FROM generate_series(0,6) d)))`, id, site.ID, from, target, through, property, site.Origin+target, window.clicks)
			current = id
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return current
	}

	check := func(status string, count, admissions int) {
		t.Helper()
		var previous int
		if err := f.pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.page_check_observations
WHERE (site_id,object_type,object_id)=($1,'page',$2)`, site.ID, object).Scan(&previous); err != nil {
			t.Fatal(err)
		}
		f.exec(`UPDATE seo.page_assets SET next_due_at=clock_timestamp()
WHERE (site_id,object_type,object_id)=($1,'page',$2)`, site.ID, object)
		waitSEOAcceptanceFor(t, 45*time.Second, status, func() bool {
			var latest string
			var checks, completed int
			err := f.pg.QueryRowContext(ctx, `SELECT a.result,
 (SELECT count(*) FROM seo.page_check_observations c
  WHERE (c.site_id,c.connection_id,c.object_type,c.object_id)=(a.site_id,a.connection_id,a.object_type,a.object_id)),
 (SELECT count(*) FROM seo.page_update_admissions d JOIN seo.tasks t ON (t.site_id,t.id)=(d.site_id,d.task_id)
  WHERE (d.site_id,d.connection_id,d.object_type,d.object_id)=(a.site_id,a.connection_id,a.object_type,a.object_id)
    AND t.state='completed')
FROM seo.page_assets a WHERE (a.site_id,a.object_type,a.object_id)=($1,'page',$2)`, site.ID, object).Scan(&latest, &checks, &completed)
			if err != nil {
				t.Fatal(err)
			}
			return latest == status && checks > previous && completed == admissions
		})
		var total int
		if err := f.pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.page_update_admissions
WHERE (site_id,object_type,object_id)=($1,'page',$2)`, site.ID, object).Scan(&total); err != nil {
			t.Fatal(err)
		}
		if total != admissions || writers.Load() != int32(count) || reviewers.Load() != int32(count) ||
			finals.Load() != int32(count) || scope.posts.Load() != int32(count) {
			t.Fatalf("admissions=%d writer=%d reviewer=%d final=%d WordPress POST=%d, want %d admissions and %d calls each",
				total, writers.Load(), reviewers.Load(), finals.Load(), scope.posts.Load(), admissions, count)
		}
	}

	oldStart := time.Now().UTC().AddDate(0, 0, -12)
	oldArchive := publishWindows(oldStart)
	check("optimization_outcome_pending", 1, 1)
	check("optimization_outcome_pending", 1, 1)
	check("optimization_outcome_pending", 1, 1)
	newArchive := publishWindows(oldStart)
	check("optimization_outcome_pending", 1, 1)
	var originalOperation, compareFrom, checkedArchive string
	err := f.pg.QueryRowContext(ctx, `SELECT o.operation_id, o.compare_from::text,
 (SELECT evidence#>>'{search_archives,0,archive_id}' FROM seo.page_check_observations c
  WHERE (c.site_id,c.connection_id,c.object_type,c.object_id)=(o.site_id,o.connection_id,o.object_type,o.object_id)
  ORDER BY c.observed_at DESC LIMIT 1)
FROM seo.page_search_observations o WHERE (site_id,object_type,object_id)=($1,'page',$2)
 AND property=$3 AND windows#>>'{current,archive_id}'=$4`, site.ID, object, property, oldArchive).
		Scan(&originalOperation, &compareFrom, &checkedArchive)
	if err != nil || checkedArchive != newArchive || checkedArchive == oldArchive {
		t.Fatalf("archive refresh did not preserve the release observation: archive=%q want %q %v", checkedArchive, newArchive, err)
	}

	wpFixtureCLI(t, "eval", "$id = "+strconv.FormatInt(object, 10)+";"+`
sleep(1);
$post = get_post($id);
$content = str_replace(array('<!-- wp:heading -->', '<h2 ', '</h2>'),
    array('<!-- wp:heading {"level":3} -->', '<h3 ', '</h3>'), $post->post_content);
wp_update_post(array('ID'=>$id,'post_content'=>$content));
`)
	f.exec(`UPDATE seo.page_catalog_cycles SET next_at=clock_timestamp() WHERE site_id=$1`, site.ID)
	check("issues_resolved", 2, 2)
	var reasons []byte
	if err := f.pg.QueryRowContext(ctx, `SELECT record->'reasons' FROM seo.page_update_admissions
WHERE (site_id,object_type,object_id)=($1,'page',$2) ORDER BY created_at DESC LIMIT 1`, site.ID, object).Scan(&reasons); err != nil ||
		string(reasons) != `["heading_level_gap"]` {
		t.Fatalf("independent heading repair included waiting search evidence: %s %v", reasons, err)
	}

	// Model elapsed report days without changing the verified WordPress release or the observation.
	next, err := time.Parse(time.DateOnly, compareFrom)
	if err != nil {
		t.Fatal(err)
	}
	publishWindows(next.AddDate(0, 0, 7))
	check("optimization_outcome_pending", 3, 3)
	var resolutions int
	if err := f.pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.page_search_observation_resolutions
WHERE (site_id,operation_id,status)=($1,$2,'reassessed_decline')`, site.ID, originalOperation).Scan(&resolutions); err != nil || resolutions != 1 {
		t.Fatalf("post-publication window did not resolve the original observation: %d %v", resolutions, err)
	}
}

func managedWorkflowFixtureModel(t *testing.T, target string, noOp, searchObservation bool, writers, reviewers, finals *atomic.Int32) seoPlanProvider {
	t.Helper()
	return func(_ db.SEOProfileRef, _ *db.LLMProfile) (llm.Provider, error) {
		return seoWorkflowFixtureProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			var input db.SEOWorkflowInput
			for _, msg := range req.Messages {
				if msg.Role == llm.RoleUser && json.Unmarshal([]byte(msg.Text()), &input) == nil && input.Definition.Key != "" {
					break
				}
			}
			var result any
			switch input.Definition.Key {
			case "master":
				result = workflowMasterResult{Summary: "检查当前页面", Objectives: []string{"保留现有内容"}, Roles: []string{db.SEOTechnicalRole}, Gaps: []string{}}
			case "plan-1":
				result = db.SEOWorkflowPlan{Stages: []db.SEOWorkflowStageSpec{{Key: "check", Role: db.SEOTechnicalRole,
					Purpose: "读取当前页证据", Acceptance: "保留页内内容", Paths: []string{target}, DependsOn: []string{}, Priority: 8, TokenBudget: 6500}}}
			case "g1-check":
				for _, source := range input.Tools {
					if source.Name == seoReadPages && source.Status == "observed" {
						body := specialistFixtureOutput(`{"check":"http_status","severity":"info","finding":"页面可访问","next_check":"验证正文"}`, source.ID)
						result = json.RawMessage(strings.Replace(body, `"path":"/"`, `"path":`+strconv.Quote(target), 1))
						break
					}
				}
			default:
				e := input.Editorial
				if e == nil || !e.Original.UsesManagedWordPressBody() || !slices.Equal(e.ManagedFields, []string{"body"}) ||
					db.SEOEditorialBase(input.Definition.ContractVersion) != db.SEOManagedEditorialContract {
					return llm.Message{}, "", llm.Usage{}, errors.New("missing managed page snapshot")
				}
				var source string
				for _, evidence := range e.Sources {
					if evidence.Kind == "page_check" &&
						strings.Contains(string(evidence.Data), e.SourcePageVersion) {
						source = evidence.ID
					}
				}
				if source == "" {
					return llm.Message{}, "", llm.Usage{}, errors.New("missing exact catalog evidence in the model request")
				}
				switch input.Definition.Role {
				case db.SEOContentRole:
					if !strings.Contains(input.Skills["content-writing"], db.SEOManagedBodyRepairContract) {
						return llm.Message{}, "", llm.Usage{}, errors.New("managed writing skill was not frozen into the writer input")
					}
					call := writers.Add(1)
					update := db.SEOManagedBodyUpdate{Contract: db.SEOManagedBodyRepairContract,
						SourceHash: e.Original.WordPressBodyHash, Edits: []wordpress.ManagedBodyEdit{}}
					for _, slot := range e.Original.ManagedBody.Slots {
						if noOp {
							break
						}
						switch {
						case searchObservation && call == 2 && slot.Kind == "heading" && slot.Level == 3:
							update.Edits = append(update.Edits, wordpress.ManagedBodyEdit{ID: slot.ID, Level: 2})
						case searchObservation && call != 2 && slot.Kind == "paragraph":
							update.Edits = append(update.Edits, wordpress.ManagedBodyEdit{ID: slot.ID,
								HTML: slot.HTML + fmt.Sprintf(" 可比较周期复核%d。", call)})
						case !searchObservation && call == 1 && slot.Kind == "heading":
							update.Edits = append(update.Edits, wordpress.ManagedBodyEdit{ID: slot.ID, Level: 2})
						case call == 1 && slot.Kind == "image" && slot.Alt == nil:
							alt := "服务范围示意图"
							update.Edits = append(update.Edits, wordpress.ManagedBodyEdit{ID: slot.ID, Alt: &alt})
						case call == 2 && strings.Contains(slot.HTML, "<a>查看指南</a>"):
							if !slices.ContainsFunc(e.ManagedLinkTargets, func(target db.SEOPageLinkTarget) bool {
								return target.Path == "/managed-link-guide/" && target.Canonical == wpFixtureOrigin+target.Path && target.Evidence != ""
							}) || !slices.Equal(input.Scope.Paths, []string{target}) {
								return llm.Message{}, "", llm.Usage{}, errors.New("missing frozen link reference or modified write scope")
							}
							update.Edits = append(update.Edits, wordpress.ManagedBodyEdit{ID: slot.ID, HTML: strings.Replace(slot.HTML,
								"<a>查看指南</a>", `<a href="/managed-link-guide/">查看指南</a>`, 1)})
						}
					}
					if !noOp && len(update.Edits) == 0 {
						return llm.Message{}, "", llm.Usage{}, errors.New("frozen media slot cannot be edited")
					}
					draft := map[string]any{
						"brief": "保留既有结构并复核页面", "title": e.Original.Title, "h1": e.Original.Title, "description": "服务说明",
						"citations":       []map[string]string{{"claim": "已检查当前页面", "evidence_id": source}},
						"keyword_cluster": []string{"服务说明"}, "search_intent": "informational", "schema_suggestions": []string{},
						"page_issues": []string{"已核对页面结构"}, "intent_gaps": []string{}, "preserved": []string{"作者及已有链接"},
						"repair_targets": []string{"核对图片说明"}, "expected_benefits": []string{}, "risks": []string{},
						"managed_body_update": update,
					}
					if db.SEOEditorialHasMetadata(input.Definition.ContractVersion) {
						draft["seo_title"], draft["meta_description"] = "已有页面搜索标题", "服务说明的独立搜索摘要"
					}
					result = draft
				case db.SEOReviewerRole, db.SEOFinalQARole:
					if e.Prior == nil || e.Prior.Draft.ManagedUpdate == nil || e.Prior.Draft.ManagedUpdate.SourceHash != e.Original.WordPressBodyHash ||
						!strings.Contains(input.Skills["seo-quality-assurance"], db.SEOManagedBodyRepairContract) {
						return llm.Message{}, "", llm.Usage{}, errors.New("independent QA received the wrong revision")
					}
					if input.Definition.Role == db.SEOReviewerRole {
						reviewers.Add(1)
					} else {
						finals.Add(1)
					}
					result = editorialTestReview(e.Prior.Draft, false)
				}
			}
			if result == nil {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("no expected fixture output for %q", input.Definition.Key)
			}
			body, err := json.Marshal(result)
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(body))}},
				"end_turn", llm.Usage{InputTokens: 200, OutputTokens: 100}, err
		}}, nil
	}
}
