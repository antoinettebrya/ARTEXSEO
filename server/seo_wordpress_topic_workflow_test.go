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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/searchsync"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/norma/llm"
)

func TestWordPressR604TopicWorkflow(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_MEDIA_REQUIRED") != "1" {
		t.Skip("requires isolated WordPress topic publication fixture")
	}
	const existing = "/catalog-context/"
	const target = "/guides/r604-topic-full-workflow/"
	const permalink = "/guides/%postname%/"
	const seed, keyword = "网站收录", "新网站收录指南"
	ctx := t.Context()
	wp := newWPFixture(t)
	original := wpFixtureCLI(t, "option", "get", "permalink_structure")
	wpFixtureCLI(t, "rewrite", "structure", permalink)
	defer wpFixtureCLI(t, "rewrite", "structure", original)
	credential := wordpress.Credential{Login: "fixture-release",
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD"))), Signing: wp.credential.Signing}
	site := db.SEOSite{ID: wpFixtureSite, Origin: wpFixtureOrigin, Name: "无搜索历史的新站", Language: "zh-cn", Market: "cn",
		Pages: []string{"/", existing}}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{count: 1}, site, existing)
	f.bind(db.SEOResearchRole, db.LLMProfile{Name: db.SEOResearchRole, Format: "ollama", Model: "model-" + db.SEOResearchRole,
		PriceInputPerM: 0.1, PriceOutputPerM: 0.2})
	f.exec(`INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record)
VALUES('topic-existing-context',$1,$2,now(),now(),'{}')`, site.ID, site.Origin+existing)

	transport := &wpImageWorkflowTransport{base: wp.transport.base, dropFirst: true}
	scope := &wpReleaseFixtureTransport{base: transport}
	f.s.seoWordPressTransport = scope
	armSEOReleaseFixture(t, f.s, site, f.owner, seoReleaseWorkflowFixture{transport: scope, credential: credential})
	client, err := wordpress.New(site.Origin, site.ID, credential, transport)
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := client.DiscoverCapabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := client.GetReleaseIdentity(ctx, enrolled.Identity)
	if err != nil || !identity.AllowsCreate(target) || identity.Media != wordpress.MediaContract {
		t.Fatalf("fixture lacks verified create and media capabilities: %+v %v", identity, err)
	}
	rules := []wordpress.CreateRule{{Prefix: "/guides/", SlugPrefix: "r604-topic"}}
	settings := db.SEOReleaseSettings{Enabled: true, Types: []string{"post"}, Statuses: []string{"publish"},
		Actions: []string{wordpress.PublishDraft}, CreateRules: rules, CreatePermalink: permalink,
		DailyPublishes: 1, DailyOperations: 3, TaskTokens: 220000, DailyTokens: 450000,
		AICostMode: db.SEOAIQualityCompletion,
		FinalQA:    true, Readback: true, IndependentModels: true, MonitorHours: []int{168},
		Images: &db.SEOImagePolicy{DefaultCount: 1, MaxAssets: 3, MaxBodyUses: 3, AllowFeatured: true, MaxAttempts: 2}}
	f.call(http.MethodPut, f.autonomous()+"/release-policy", db.SEOReleasePolicyChange{Revision: 1, Settings: settings}, "", http.StatusOK)

	var providerCalls atomic.Int32
	market := localTopicMarketFixture(t, seed, keyword, &providerCalls)
	f.s.seoSearchClients.Market = searchsync.HTTPOptions{BaseURL: market.URL, Client: market.Client()}
	f.call(http.MethodPut, f.autonomous()+"/search-sources/market", db.SEOSearchSourceChange{Enabled: true, IntervalHours: 24,
		Settings: db.SEOSearchSettings{LocationCode: 2156, LanguageCode: "zh-cn", Device: "desktop", Seeds: []string{seed},
			Keywords: []string{keyword}, Required: true, Automatic: true},
		Credentials: &db.SEOSearchCredentials{Login: "market-fixture@example.test", Password: "only-fixture-password"}}, "", http.StatusOK)

	var searchedVersion atomic.Value
	var writerReceivedVersion atomic.Bool
	installTopicStageFixture(f, keyword, target, existing, &searchedVersion, &writerReceivedVersion)
	tx, err := f.pg.BeginSEOBridge(ctx, site.ID, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	_, err = tx.SaveSEOTopicGrowth(db.SEOBridgeMember{ID: f.owner, Role: "site_owner", Revision: 1},
		db.SEOTopicGrowthChange{Settings: db.SEOTopicGrowthSettings{AutoDiscover: true, AutoAdmit: true,
			Business: "网站收录与维护指南", Seeds: []string{seed}, Language: "zh-cn", Market: "cn", ContentType: "article",
			CreateRules: rules, DailyNewTopics: 1, Backlog: 2, IntervalHours: 24,
			EvidenceMaxAgeHours: 24, RequiredEvidence: []string{"keyword_suggestions", "keyword_metrics", "serp"}, Timezone: "Asia/Shanghai"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Configuration is complete. No user session enters discovery, admission,
	// content dispatch, machine authorization or release.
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
			if err := f.pg.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(t.state,s.stage_type,s.state,s.output_snapshot->>'error')),'[]'::jsonb)
FROM seo.tasks t LEFT JOIN seo.task_stages s ON (s.site_id,s.seo_task_id)=(t.site_id,t.id) WHERE t.site_id=$1`, site.ID).Scan(&stages); err == nil {
				t.Logf("fixture task and stage states: %s", stages)
			}
		}
	}()
	var taskID, admission string
	waitSEOAcceptanceFor(t, 25*time.Second, "topic discovered and automatically admitted", func() bool {
		err := f.pg.QueryRowContext(ctx, `SELECT task_id,id FROM seo.topic_admissions WHERE (site_id,path)=($1,$2)`,
			site.ID, target).Scan(&taskID, &admission)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return err == nil
	})
	task := f.terminal(taskID)
	if task.State != "completed" || task.AutonomousApproval == nil || len(task.Releases) != 2 {
		t.Fatalf("admitted topic did not reach verified release: state=%s reason=%s releases=%+v", task.State, task.EndReason, task.Releases)
	}
	var published *db.SEOReleaseSummary
	for i := range task.Releases {
		release := &task.Releases[i]
		if release.Status != "verified" || release.Grant == nil || release.Grant.Admission != admission ||
			release.Receipt == nil || release.Receipt.Admission != admission || release.Receipt.Path != target {
			t.Fatalf("WordPress did not verify the exact topic grant: %+v", release)
		}
		if release.Action == wordpress.PublishDraft {
			published = release
		}
	}
	if published == nil || published.Public == nil || published.Public.BodyStatus != "matched" {
		t.Fatal("missing independent public readback of the admitted article")
	}
	assertImageWorkflowPublication(t, f, client, identity, task, *published, target, 1)
	if !writerReceivedVersion.Load() || providerCalls.Load() != 3 || f.generated.Load() != 1 || f.visual.Load() != 1 ||
		transport.media.Load() != 1 || transport.releases.Load() != 2 {
		t.Fatalf("unexpected topic stage calls: frozen evidence=%t providers=%d gen=%d visual=%d media=%d releases=%d",
			writerReceivedVersion.Load(), providerCalls.Load(), f.generated.Load(), f.visual.Load(), transport.media.Load(), transport.releases.Load())
	}
	var admissions, updates, managed, gsc int
	if err := f.pg.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM seo.topic_admissions WHERE site_id=$1),
(SELECT count(*) FROM seo.topic_versions WHERE site_id=$1 AND recommendation='update_existing'),
(SELECT count(*) FROM seo.cms_object_versions WHERE site_id=$1 AND record->>'topic_admission_id'=$2),
(SELECT count(*) FROM seo.search_archive_versions WHERE site_id=$1 AND source='gsc')`, site.ID, admission).
		Scan(&admissions, &updates, &managed, &gsc); err != nil || admissions != 1 || updates != 1 || managed != 1 || gsc != 0 {
		t.Fatalf("unexpected topic persistence: admissions=%d update advice=%d managed=%d GSC=%d %v", admissions, updates, managed, gsc, err)
	}
	cancel()
	<-done
	assertSEOReleaseFinalizedSearchBackfill(t, f, *published)
}

func localTopicMarketFixture(t *testing.T, seed, keyword string, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, password, ok := r.BasicAuth()
		if !ok || login != "market-fixture@example.test" || password != "only-fixture-password" {
			http.Error(w, "fixture scope", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v3/appendix/user_data" {
			fmt.Fprint(w, `{"status_code":20000,"tasks":[{"id":"topic-verify","status_code":20000,"result":[{"login":"market-fixture@example.test"}]}]}`)
			return
		}
		var requests []struct {
			Keyword  string   `json:"keyword"`
			Keywords []string `json:"keywords"`
			Location int      `json:"location_code"`
			Language string   `json:"language_code"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&requests) != nil || len(requests) != 1 ||
			requests[0].Location != 2156 || requests[0].Language != "zh-cn" {
			http.Error(w, "fixture request", http.StatusBadRequest)
			return
		}
		request := requests[0]
		calls.Add(1)
		switch r.URL.Path {
		case "/v3/dataforseo_labs/google/keyword_suggestions/live":
			if request.Keyword != seed {
				t.Errorf("unexpected topic seed %q", request.Keyword)
			}
			fmt.Fprintf(w, `{"status_code":20000,"tasks":[{"id":"topic-suggestions","status_code":20000,"cost":0.001,"result":[{"seed_keyword":%q,"location_code":2156,"language_code":"zh-cn","items":[{"keyword":%q,"location_code":2156,"language_code":"zh-cn","keyword_info":{"search_volume":200}}]}]}]}`, seed, keyword)
		case "/v3/keywords_data/google_ads/search_volume/live":
			if len(request.Keywords) != 1 || request.Keywords[0] != keyword {
				t.Errorf("unexpected metrics keys %v", request.Keywords)
			}
			fmt.Fprintf(w, `{"status_code":20000,"tasks":[{"id":"topic-metrics","status_code":20000,"cost":0.001,"result":[{"keyword":%q,"location_code":2156,"language_code":"zh-cn","search_volume":200,"competition_index":30}]}]}`, keyword)
		case "/v3/serp/google/organic/live/regular":
			if request.Keyword != keyword {
				t.Errorf("unexpected SERP keyword %q", request.Keyword)
			}
			fmt.Fprintf(w, `{"status_code":20000,"tasks":[{"id":"topic-serp","status_code":20000,"result":[{"keyword":%q,"location_code":2156,"language_code":"zh-cn","items":[{"type":"organic","rank_absolute":1,"domain":"fixture.example","title":"收录指南","url":"https://fixture.example/guide/"}]}]}]}`, keyword)
		default:
			http.Error(w, "fixture endpoint", http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func installTopicStageFixture(f *seoImageWorkflowTest, keyword, target, covered string, version *atomic.Value, writerRead *atomic.Bool) {
	f.s.engine.seoPlanProvider = func(ref db.SEOProfileRef, profile *db.LLMProfile) (llm.Provider, error) {
		base, err := f.textProvider(ref, profile)
		if err != nil {
			return nil, err
		}
		return seoWorkflowFixtureProvider{complete: func(ctx context.Context, request llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			var input db.SEOWorkflowInput
			for _, message := range request.Messages {
				if message.Role == llm.RoleUser && json.Unmarshal([]byte(message.Text()), &input) == nil && input.Definition.Key != "" {
					break
				}
			}
			if input.Topic == nil {
				if input.Editorial != nil && input.Definition.Role == db.SEOContentRole && input.Editorial.TargetPath == target &&
					strings.Contains(input.Goal, keyword) {
					for _, source := range input.Editorial.Sources {
						if id, _ := version.Load().(string); id != "" && source.ID == "search-"+id &&
							source.Kind == "keyword_suggestions" && strings.Contains(string(source.Data), keyword) {
							writerRead.Store(true)
						}
					}
				}
				return base.Complete(ctx, request)
			}
			if f.profiles[input.Definition.Role] != ref.ProfileID {
				return llm.Message{}, "", llm.Usage{}, errors.New("topic stage did not use the frozen role Profile")
			}
			var output any
			switch input.Definition.Key {
			case db.SEOTopicResearchStage + "-1":
				var ids []string
				for _, evidence := range input.Topic.Evidence {
					if evidence.Status != "ready" || evidence.Source != "market" {
						continue
					}
					ids = append(ids, evidence.VersionID)
					if evidence.Kind == "keyword_suggestions" && strings.Contains(string(evidence.Version), keyword) {
						version.Store(evidence.VersionID)
					}
				}
				if len(ids) != 3 || version.Load() == nil {
					return llm.Message{}, "", llm.Usage{}, errors.New("topic research did not receive market data from the frozen provider archives")
				}
				candidate := db.SEOTopicCandidate{Keyword: keyword, Title: "新网站收录指南", LongTails: []string{"新站收录准备"},
					Intent: "informational", Relevance: "站点主营网站收录说明", Recommendation: "create_new", Path: target,
					EvidenceIDs: ids, CoveragePaths: []string{}, ScoreBasis: "扩词与自然结果显示新站意图", Assumptions: []string{}}
				existing := candidate
				existing.Keyword, existing.Title = "已有内容维护", "更新已有收录指南"
				existing.LongTails, existing.Path, existing.CoveragePaths, existing.Recommendation = []string{}, covered, []string{covered}, "update_existing"
				output = db.SEOTopicResearchResult{Candidates: []db.SEOTopicCandidate{candidate, existing}}
			case db.SEOTopicQAStage + "-1":
				if len(input.Topic.Candidates) != 2 || input.Topic.Candidates[0].Path != target || input.Topic.Candidates[1].Path != covered {
					return llm.Message{}, "", llm.Usage{}, errors.New("independent topic QA lost the original candidates")
				}
				output = db.SEOTopicQAResult{Reviews: []db.SEOTopicQA{
					{Candidate: 0, Outcome: "approved", Recommendation: "create_new", CoveragePaths: []string{}, Reason: "新站说明仍有内容缺口"},
					{Candidate: 1, Outcome: "approved", Recommendation: "update_existing", CoveragePaths: []string{covered}, Reason: "已有页面覆盖该意图"},
				}}
			default:
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("unexpected topic stage %q", input.Definition.Key)
			}
			raw, err := json.Marshal(output)
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(raw))}},
				"end_turn", llm.Usage{InputTokens: 70, OutputTokens: 30}, err
		}}, nil
	}
}
