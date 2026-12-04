package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/norma/llm"
	"github.com/google/uuid"
)

const imageFixturePrice = 350

type seoImageWorkflowCase struct {
	count          int
	taskCost       int64
	rejectFirst    bool
	failRaster     bool
	timeout        bool
	cancelInFlight bool
	fallback       bool
	qualityMode    bool
	retryUnknown   bool
	unpriced       bool
	firstGenerate  int
	firstVisual    int
	anchorText     string
}

type seoImageWorkflowTest struct {
	t         *testing.T
	pg        *db.DB
	s         *Server
	site      db.SEOSite
	target    string
	owner     string
	token     string
	policyID  string
	handler   http.Handler
	generated atomic.Int32
	visual    atomic.Int32
	started   chan struct{}
	profiles  map[string]int64
	backups   map[string]int64
}

func newSEOImageWorkflowTest(t *testing.T, scenario seoImageWorkflowCase) *seoImageWorkflowTest {
	t.Helper()
	return newSEOImageWorkflowTestForSite(t, scenario, db.SEOSite{ID: "image-workflow-fixture", Name: "配图测试",
		Origin: "https://image.example", Language: "zh-cn", Pages: []string{"/", "/article"}}, "/article")
}

func newSEOImageWorkflowTestForSite(t *testing.T, scenario seoImageWorkflowCase, site db.SEOSite, target string) *seoImageWorkflowTest {
	t.Helper()
	return newSEOImageWorkflowTestOnDB(t, scenario, site, target, seoRuntimeTestDB(t))
}

func newSEOImageWorkflowTestOnDB(t *testing.T, scenario seoImageWorkflowCase, site db.SEOSite, target string, pg *db.DB) *seoImageWorkflowTest {
	t.Helper()
	f := &seoImageWorkflowTest{
		t: t, pg: pg, owner: uuid.NewString(), site: site, target: target,
		started:  make(chan struct{}),
		profiles: map[string]int64{},
		backups:  map[string]int64{},
		policyID: uuid.NewString(),
	}
	provider := httptest.NewServer(http.HandlerFunc(f.loopbackProvider(scenario)))
	t.Cleanup(provider.Close)
	ctx, cancel := context.WithCancel(t.Context())
	manager := &Manager{pg: f.pg, legacyHistoryOnly: true, tasks: map[string]*Task{}, dir: t.TempDir()}
	if err := manager.SetConcurrency(true, 1); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(manager)
	t.Cleanup(func() {
		cancel()
		wait, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := engine.Wait(wait); err != nil {
			t.Error(err)
		}
	})
	f.s = &Server{m: manager, engine: engine, ctx: ctx, jwtKey: []byte("fixture-image-key"), skillDir: "../skills"}
	f.s.llmHealth, f.s.llmHealthSync = newLLMHealthRegistry(ctx, f.pg)
	t.Cleanup(func() {
		cancel()
		f.s.FlushLLMHealth()
	})
	if err := f.s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pg.RegisterSEOSite(ctx, f.site); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pg.RegisterSEOSite(ctx, db.SEOSite{ID: "other-image-site", Name: "Other", Origin: "https://other.example"}); err != nil {
		t.Fatal(err)
	}
	rawToken := []byte(strings.Repeat("w", 32))
	f.token = base64.RawURLEncoding.EncodeToString(rawToken)
	hash := sha256.Sum256(rawToken)
	f.exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at)
VALUES($1,'image-fixture-owner','$argon2id$v=19$fixture',now())`, f.owner)
	f.exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES($1,$2,'site_owner',now(),now())`, f.site.ID, f.owner)
	f.exec(`INSERT INTO seo.account_sessions(token_hash,account_id,auth_version,created_at,expires_at)
VALUES($1,$2,1,now(),now()+interval '1 hour')`, hex.EncodeToString(hash[:]), f.owner)
	f.exec(`INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record)
VALUES('image-root',$1,$2||'/',now(),now(),'{}')`, f.site.ID, f.site.Origin)
	f.exec(`INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record)
VALUES('image-root-version',$1,'image-root',now()-interval '1 minute',
 '{"response_status":200,"signals":{"title":"Image source"}}'::jsonb || jsonb_build_object('final_url',$2::text||'/'))`, f.site.ID, f.site.Origin)
	for _, role := range []string{db.SEOMasterRole, db.SEOPlanningRole, db.SEOTechnicalRole, db.SEOContentRole, db.SEOReviewerRole, db.SEORepairerRole, db.SEOFinalQARole} {
		f.bind(role, db.LLMProfile{Name: role, Format: "ollama", Model: "model-" + role, PriceInputPerM: 0.1, PriceOutputPerM: 0.2})
	}
	if scenario.count > 0 {
		generator := db.LLMProfile{Name: "mock-image-generator", Format: "openai", Model: "fixture-image",
			BaseURL: provider.URL + "/v1", APIKey: "local-fixture", ImageGeneration: true, PriceImageMicros: imageFixturePrice}
		reviewer := db.LLMProfile{Name: "mock-independent-vision", Format: "openai", Model: "fixture-vision",
			BaseURL: provider.URL + "/v1", APIKey: "local-fixture", VisionInput: true, PriceInputPerM: 0.02, PriceOutputPerM: 0.05}
		if scenario.unpriced {
			generator.PriceImageMicros, reviewer.PriceInputPerM, reviewer.PriceOutputPerM = 0, 0, 0
		}
		f.bind(db.SEOImageGenRole, generator)
		f.bind(db.SEOVisualQARole, reviewer)
		if scenario.fallback {
			for _, binding := range []struct {
				role    string
				profile db.LLMProfile
			}{{db.SEOImageGenRole, generator}, {db.SEOVisualQARole, reviewer}} {
				backup := binding.profile
				backup.Name += "-backup"
				backup.Model += "-backup"
				id, err := f.pg.SaveProfile(&backup)
				if err != nil {
					t.Fatal(err)
				}
				f.backups[binding.role] = id
				if _, err := f.pg.SaveSEOModelBinding(ctx, db.SEOModelBinding{Role: binding.role, Revision: 1,
					PrimaryProfileID: f.profiles[binding.role], BackupProfileIDs: []int64{id}}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if err := f.s.enableSEOSharedTasks(f.textProvider); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SEO_PUBLIC_ORIGIN", "")
	t.Setenv("ARTEX_SEO_WORDPRESS_RELEASE_PILOT", "")
	f.handler = f.s.Handler()
	policy := db.SEOAutonomousPolicyChange{Enabled: true, Settings: db.SEOAutonomousSettings{
		AllowedContentTypes: []string{"article"}, AllowedPaths: []string{f.target}, AllowedActions: []string{"create_body_draft"},
		AllowedLanguages: []string{"zh-cn"}, MaxDailyProposals: 3, MaxDailyOperations: 3,
		MaxTaskTokens: 220000, MaxDailyTokens: 450000,
	}}
	f.call(http.MethodPut, f.autonomous()+"/policy", policy, "", http.StatusOK)
	budget := scenario.taskCost
	if budget == 0 {
		budget = 20000
	}
	settings := db.SEOReleaseSettings{Enabled: true, Types: []string{"post"}, Paths: []string{f.target},
		Actions: []string{wordpress.PublishDraft}, Statuses: []string{"publish"}, DailyPublishes: 1, DailyOperations: 3,
		TaskTokens: 220000, DailyTokens: 450000, DailyCost: 1000000, AICostMode: db.SEOAIEnforceBudget,
		FinalQA: true, IndependentModels: true, Readback: true,
		Images: &db.SEOImagePolicy{DefaultCount: 1, MaxAssets: 3, MaxBodyUses: 3, AllowFeatured: true,
			MaxAttempts: 2, TaskCost: budget, DailyCost: 20000, RetryUnknown: scenario.retryUnknown}}
	if scenario.qualityMode {
		settings.AICostMode, settings.DailyCost = db.SEOAIQualityCompletion, 1
	}
	rawSettings, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	// The image policy is sealed in a disposable PostgreSQL fixture so the
	// runtime commit can be tested independently of production media release.
	f.exec(`INSERT INTO seo.release_policy_versions(site_id,id,revision,actor_id,membership_revision,settings)
VALUES($1,$2,1,$3,1,$4)`, f.site.ID, f.policyID, f.owner, rawSettings)
	return f
}

func (f *seoImageWorkflowTest) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.pg.ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *seoImageWorkflowTest) bind(role string, profile db.LLMProfile) {
	f.t.Helper()
	id, err := f.pg.SaveProfile(&profile)
	if err != nil {
		f.t.Fatal(err)
	}
	f.profiles[role] = id
	if _, err := f.pg.SaveSEOModelBinding(f.t.Context(), db.SEOModelBinding{Role: role, PrimaryProfileID: id}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *seoImageWorkflowTest) autonomous() string {
	return "/api/seo/v1/sites/" + f.site.ID + "/autonomous"
}

func (f *seoImageWorkflowTest) call(method, path string, payload any, key string, expect int) []byte {
	f.t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	req := httptest.NewRequest(method, "https://workspace.example"+path, bytes.NewReader(raw))
	req.AddCookie(&http.Cookie{Name: seoMemberCookie, Value: f.token})
	req.Header.Set("Origin", "https://workspace.example")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	if w.Code != expect {
		f.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

func (f *seoImageWorkflowTest) submit(count int) string {
	f.t.Helper()
	request := db.SEOTaskRequest{Goal: "为已核验资料编写说明", Paths: []string{"/", f.target},
		Content: &db.SEOContentRequest{Mode: "create", TargetPath: f.target, Language: "zh-cn", ImageCount: &count}}
	f.call(http.MethodPost, f.autonomous()+"/tasks", request, "fixture-image", http.StatusAccepted)
	var view db.SEOAutonomousWorkspace
	if err := json.Unmarshal(f.call(http.MethodGet, f.autonomous(), nil, "", http.StatusOK), &view); err != nil || len(view.Proposals) != 1 {
		f.t.Fatalf("missing fixture proposal: %+v %v", view, err)
	}
	return view.Proposals[0].TaskID
}

func (f *seoImageWorkflowTest) control(id, action string) {
	f.t.Helper()
	operator, err := signJWT(f.s.jwtKey)
	if err != nil {
		f.t.Fatal(err)
	}
	controlSEOAcceptance(f.t, f.s, operator, "/api/seo/v1/sites/"+f.site.ID, id, action)
}

func (f *seoImageWorkflowTest) status(id string) db.SEOSharedTask {
	f.t.Helper()
	task, err := f.pg.GetSEOSharedTask(f.t.Context(), f.site.ID, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return task
}

func (f *seoImageWorkflowTest) terminal(id string) db.SEOSharedTask {
	f.t.Helper()
	var result db.SEOSharedTask
	waitSEOAcceptanceFor(f.t, 20*time.Second, "terminal image workflow", func() bool {
		result = f.status(id)
		return result.State == "completed" || result.State == "failed"
	})
	return result
}

func (f *seoImageWorkflowTest) textProvider(ref db.SEOProfileRef, profile *db.LLMProfile) (llm.Provider, error) {
	return seoWorkflowFixtureProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		var input db.SEOWorkflowInput
		for _, msg := range req.Messages {
			if msg.Role == llm.RoleUser && json.Unmarshal([]byte(msg.Text()), &input) == nil && input.Definition.Key != "" {
				break
			}
		}
		role := input.Definition.Role
		if f.profiles[role] != ref.ProfileID || profile.Model != "model-"+role || len(req.Tools) != 0 {
			return llm.Message{}, "", llm.Usage{}, fmt.Errorf("unexpected text role %q", role)
		}
		var output any
		switch input.Definition.Key {
		case "master":
			output = workflowMasterResult{Summary: "Review source", Objectives: []string{"Use captured evidence"}, Roles: []string{db.SEOTechnicalRole}, Gaps: []string{}}
		case "plan-1":
			output = db.SEOWorkflowPlan{Stages: []db.SEOWorkflowStageSpec{{Key: "check", Role: db.SEOTechnicalRole,
				Purpose: "Read captured root", Acceptance: "Cite captured evidence", Paths: []string{"/"}, DependsOn: []string{}, Priority: 8, TokenBudget: 6500}}}
		case "g1-check":
			for _, source := range input.Tools {
				if source.Name == seoReadPages && source.Status == "observed" {
					output = json.RawMessage(specialistFixtureOutput(`{"check":"http_status","severity":"info","finding":"The source returned HTTP 200","next_check":"Review the content"}`, source.ID))
					break
				}
			}
		default:
			editorial := input.Editorial
			if editorial == nil || len(editorial.Sources) == 0 {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("missing frozen editorial input for %q", role)
			}
			usesImages := db.SEOEditorialBase(input.Definition.ContractVersion) == db.SEOImageEditorialContract
			usesSEO := db.SEOEditorialHasMetadata(input.Definition.ContractVersion)
			if usesImages && (editorial.ImageCount == nil || *editorial.ImageCount < 1 ||
				editorial.ImagePolicy == nil || editorial.ImagePolicy.MaxAssets != 3) {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("missing frozen image policy for %q", role)
			}
			switch role {
			case db.SEOContentRole:
				if !strings.Contains(input.Skills["content-writing"], seoimage.PlanVersion) {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("content-writing skill did not reach the writer")
				}
				draft := editorialTestDraft(*editorial, false)
				if usesSEO {
					draft.SEOTitle, draft.MetaDescription = "独立搜索标题", "按已核验资料编写的搜索说明"
				}
				output = draft
				if usesImages {
					output = json.RawMessage(imageEditorialWire(f.t, imageEditorialFixture(draft, *editorial.ImageCount)))
				}
			case db.SEOReviewerRole, db.SEOFinalQARole:
				if editorial.Prior == nil || !strings.Contains(input.Skills["seo-quality-assurance"], seoimage.BodyVersion) {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("the independent reviewer input was incomplete")
				}
				if usesSEO && (editorial.Prior.Draft.SEOAdapter != editorial.SEOAdapter ||
					editorial.Prior.Draft.SEOAdapterVersion != editorial.SEOAdapterVersion ||
					editorial.Prior.Draft.SEOTitle != "独立搜索标题" || editorial.Prior.Draft.MetaDescription != "按已核验资料编写的搜索说明") {
					return llm.Message{}, "", llm.Usage{}, errors.New("SEO metadata and adapter did not reach independent QA")
				}
				output = editorialTestReview(editorial.Prior.Draft, false)
			}
		}
		if output == nil {
			return llm.Message{}, "", llm.Usage{}, fmt.Errorf("no mock output for %q", input.Definition.Key)
		}
		raw, err := json.Marshal(output)
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(raw))}},
			"end_turn", llm.Usage{InputTokens: 40, OutputTokens: 20}, err
	}}, nil
}

func (f *seoImageWorkflowTest) loopbackProvider(scenario seoImageWorkflowCase) http.HandlerFunc {
	anchorText := scenario.anchorText
	if anchorText == "" {
		anchorText = "The capture describes the topic. Wait... 12x34 -- A & B. 1990--1999 --- Straße."
	}
	return func(w http.ResponseWriter, r *http.Request) {
		reject := func(format string, args ...any) {
			f.t.Errorf(format, args...)
			http.Error(w, "invalid local provider request", http.StatusBadRequest)
		}
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer local-fixture" {
			reject("the image stage did not use the configured Profile transport")
			return
		}
		id := r.Header.Get("X-Client-Request-Id")
		var task, kind, model string
		var finalPassed, approvalIssued bool
		if _, err := uuid.Parse(id); err != nil {
			reject("request ID did not bind a durable attempt: %v", err)
			return
		}
		if err := f.pg.QueryRowContext(r.Context(), `SELECT a.task_id,a.kind,a.model->>'model',
EXISTS(SELECT 1 FROM seo.task_stages q WHERE (q.site_id,q.seo_task_id)=(a.site_id,a.task_id) AND q.stage_type='final_qa' AND q.state='succeeded'),
EXISTS(SELECT 1 FROM seo.autonomous_approvals p WHERE (p.site_id,p.task_id)=(a.site_id,a.task_id))
FROM seo.image_attempts a WHERE a.site_id=$1 AND a.id=$2`, f.site.ID, id).
			Scan(&task, &kind, &model, &finalPassed, &approvalIssued); err != nil || !finalPassed || approvalIssued {
			reject("paid image request exceeded its QA or approval boundary: %t %t %v", finalPassed, approvalIssued, err)
			return
		}
		w.Header().Set("X-Request-Id", "fixture-"+id)
		w.Header().Set("Content-Type", "application/json")
		hasAnchor := func(prompt string) bool {
			return strings.Contains(prompt, `"language":"zh-cn"`) && strings.Contains(prompt, `"heading":"Overview"`) &&
				strings.Contains(prompt, `"anchor":"slot-2"`) && strings.Contains(prompt, fmt.Sprintf(`"target":%q`, anchorText)) &&
				!strings.Contains(prompt, "Review the stored evidence before drawing conclusions.")
		}
		switch r.URL.Path {
		case "/v1/images/generations":
			var request struct {
				Model  string `json:"model"`
				Prompt string `json:"prompt"`
				Size   string `json:"size"`
				N      int    `json:"n"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || kind != "generate" ||
				request.Model != model || request.Size != "1024x1024" || request.N != 1 ||
				!strings.Contains(request.Prompt, "Show the evidence in context") || !hasAnchor(request.Prompt) {
				reject("the generator did not receive approved plan and profile: %v", err)
				return
			}
			n := f.generated.Add(1)
			if scenario.rejectFirst && n == 2 && !strings.Contains(request.Prompt, "字体不清晰") {
				reject("the new generation did not receive recorded visual feedback")
				return
			}
			if scenario.cancelInFlight {
				if n == 1 {
					close(f.started)
				}
				<-r.Context().Done()
				return
			}
			if scenario.timeout {
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			if n == 1 && scenario.firstGenerate != 0 {
				w.WriteHeader(scenario.firstGenerate)
				return
			}
			var providerAsset bytes.Buffer
			if scenario.failRaster {
				providerAsset.WriteString("invalid encoded image")
			} else {
				raster := image.NewNRGBA(image.Rect(0, 0, 32, 24))
				for y := range 24 {
					for x := range 32 {
						raster.SetNRGBA(x, y, color.NRGBA{R: uint8(n * 30), G: uint8(x * 4), B: uint8(y * 4), A: 255})
					}
				}
				if err := png.Encode(&providerAsset, raster); err != nil {
					reject("encode the local image fixture: %v", err)
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{{"b64_json": base64.StdEncoding.EncodeToString(providerAsset.Bytes())}},
			})
		case "/v1/chat/completions":
			var request struct {
				Model    string `json:"model"`
				Messages []struct {
					Content []struct {
						Type     string `json:"type"`
						Text     string `json:"text"`
						ImageURL struct {
							URL string `json:"url"`
						} `json:"image_url"`
					} `json:"content"`
				} `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || kind != "visual" ||
				request.Model != model || len(request.Messages) != 1 || len(request.Messages[0].Content) != 2 {
				reject("the independent profile did not receive a single multimodal input: %v", err)
				return
			}
			blocks := request.Messages[0].Content
			payload, mimeOK := strings.CutPrefix(blocks[1].ImageURL.URL, "data:image/webp;base64,")
			actual, err := base64.StdEncoding.DecodeString(payload)
			var stored []byte
			var width, height int
			if dbErr := f.pg.QueryRowContext(r.Context(), `SELECT x.data,x.width,x.height FROM seo.image_assets x
JOIN seo.image_attempts a ON (a.site_id,a.task_id,a.asset_id)=(x.site_id,x.task_id,x.id)
WHERE a.site_id=$1 AND a.task_id=$2 AND a.id=$3`, f.site.ID, task, id).Scan(&stored, &width, &height); dbErr != nil ||
				!mimeOK || err != nil || !bytes.Equal(actual, stored) || len(actual) < 20 || string(actual[8:16]) != "WEBPVP8L" ||
				width != 24 || height != 24 || blocks[1].Type != "image_url" ||
				!strings.Contains(blocks[0].Text, "Show the evidence in context") || !hasAnchor(blocks[0].Text) {
				reject("visual QA did not receive exactly the sanitized, cropped asset: %v %v", err, dbErr)
				return
			}
			n := f.visual.Add(1)
			if n == 1 && scenario.firstVisual != 0 {
				w.WriteHeader(scenario.firstVisual)
				return
			}
			verdict := `{"status":"passed","alt":"已审核的资料流程插图","reason":"图片与用途一致"}`
			if scenario.rejectFirst && n == 1 {
				verdict = `{"status":"rejected","alt":"","reason":"字体不清晰"}`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": verdict}}},
				"usage":   map[string]int{"prompt_tokens": 70, "completion_tokens": 12},
			})
		default:
			reject("unexpected image provider route %s", r.URL.Path)
		}
	}
}

func (f *seoImageWorkflowTest) assertApproval(task db.SEOSharedTask, count int) {
	f.t.Helper()
	ctx := f.t.Context()
	if task.State != "completed" || task.SharedTaskID == nil || task.Workflow == nil ||
		task.AutonomousApproval == nil || len(task.Releases) != 0 {
		f.t.Fatalf("unexpected shared approval state: %+v stages=%+v", task, task.Workflow)
	}
	var final, imageStage, write *db.SEOWorkflowStage
	for i := range task.Workflow.Stages {
		stage := &task.Workflow.Stages[i]
		switch stage.Type {
		case "write":
			write = stage
		case "final_qa":
			final = stage
		case db.SEOImageStage:
			imageStage = stage
		}
	}
	if final == nil || write == nil || final.Role != db.SEOFinalQARole || final.State != "succeeded" ||
		final.Dispatch == nil || write.Dispatch == nil || final.Dispatch.ProfileID == write.Dispatch.ProfileID {
		f.t.Fatal("approval did not bind independent textual QA")
	}
	var inputData []byte
	if err := f.pg.QueryRowContext(ctx, `SELECT input_snapshot FROM seo.task_stages WHERE id=$1`, write.ID).Scan(&inputData); err != nil {
		f.t.Fatal(err)
	}
	var input db.SEOWorkflowInput
	if err := json.Unmarshal(inputData, &input); err != nil || input.Editorial == nil || !wordpress.ValidHash(write.InputHash) {
		f.t.Fatalf("missing frozen editorial snapshot: %v", err)
	}
	if count == 0 {
		if imageStage != nil || write.Definition.ContractVersion != db.SEOContentStageContract ||
			f.generated.Load() != 0 || f.visual.Load() != 0 {
			f.t.Fatal("zero images did not use the original text-only contract")
		}
		return
	}
	if imageStage == nil || imageStage.Role != db.SEOImageGenRole || imageStage.State != "succeeded" ||
		!slices.Equal(imageStage.Dependencies, []string{final.Key}) ||
		write.Definition.ContractVersion != db.SEOImageEditorialContract || input.Editorial.ImageCount == nil || *input.Editorial.ImageCount != count {
		f.t.Fatal("the image stage did not reuse the ordered shared workflow and frozen inputs")
	}
	roles := map[string]string{"generate": db.SEOImageGenRole, "visual": db.SEOVisualQARole}
	rows, err := f.pg.QueryContext(ctx, `SELECT kind,model FROM seo.image_attempts WHERE (site_id,task_id,stage_id)=($1,$2,$3)`,
		f.site.ID, task.ID, imageStage.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var calls int
	for rows.Next() {
		var kind string
		var modelData []byte
		var model db.SEOModelCandidate
		if err := rows.Scan(&kind, &modelData); err != nil {
			f.t.Fatal(err)
		}
		role := roles[kind]
		if err := json.Unmarshal(modelData, &model); err != nil || role == "" ||
			(model.ProfileID != f.profiles[role] && model.ProfileID != f.backups[role]) {
			f.t.Fatalf("incorrect frozen provider profile for %s: %v", kind, err)
		}
		calls++
	}
	if err := rows.Err(); err != nil || calls != int(f.generated.Load()+f.visual.Load()) {
		f.t.Fatalf("non-durable billable call history: %d %v", calls, err)
	}
	var raw []byte
	var digest string
	if err := f.pg.QueryRowContext(ctx, `SELECT record,sha256 FROM seo.image_manifests
WHERE (site_id,task_id,approval_id)=($1,$2,$3)`, f.site.ID, task.ID, task.AutonomousApproval.ID).Scan(&raw, &digest); err != nil {
		f.t.Fatal(err)
	}
	var manifest db.SEOImageManifest
	if err := json.Unmarshal(raw, &manifest); err != nil || manifest.Contract != db.SEOImageManifestContract ||
		manifest.TextQAHash != final.OutputHash || manifest.Policy != f.policyID || manifest.PolicyRevision != 1 ||
		manifest.Path != f.target || !wordpress.ValidHash(digest) || len(manifest.Images) != count {
		f.t.Fatalf("approved manifest lost reviewed content, policy or assets: %+v %v", manifest, err)
	}
	for i, img := range manifest.Images {
		if img.Plan.ID != fmt.Sprintf("figure-%d", i+1) || img.Plan.After != "slot-2" ||
			img.Plan.Featured != (i == 0) || img.Plan.Alt != "已审核的资料流程插图" || img.Width != 24 || img.Height != 24 ||
			!wordpress.ValidHash(img.SHA256) || !wordpress.ValidHash(img.VisualQAHash) || img.VisualQAID == "" {
			f.t.Fatalf("manifest did not seal the exact visual verdict and placement: %+v", img)
		}
	}
	if _, err := f.pg.ExecContext(ctx, `UPDATE seo.image_manifests SET sha256=$3 WHERE (site_id,task_id)=($1,$2)`,
		f.site.ID, task.ID, strings.Repeat("0", 64)); err == nil {
		f.t.Fatal("the authorized image manifest was mutable")
	}
}

func TestSEOImageSharedWorkflow(t *testing.T) {
	for _, tc := range []struct {
		name string
		seoImageWorkflowCase
		wantCalls int32
	}{
		{"zero uses legacy text", seoImageWorkflowCase{count: 0}, 0},
		{"one asset", seoImageWorkflowCase{count: 1}, 1},
		{"three assets", seoImageWorkflowCase{count: 3}, 3},
		{"rejected asset regenerates once", seoImageWorkflowCase{count: 1, rejectFirst: true}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSEOImageWorkflowTest(t, tc.seoImageWorkflowCase)
			id := f.submit(tc.count)
			f.assertApproval(f.terminal(id), tc.count)
			if f.generated.Load() != tc.wantCalls || f.visual.Load() != tc.wantCalls {
				t.Fatalf("wrong number of generation and review operations: %d/%d", f.generated.Load(), f.visual.Load())
			}
		})
	}
}

func TestSEOImageWorkflowFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		seoImageWorkflowCase
		wantReason   string
		wantAttempts int
	}{
		{"invalid raster exhausts two generations", seoImageWorkflowCase{count: 1, failRaster: true}, db.ErrSEOImageRequired.Error(), 2},
		{"unknown timeout keeps one reservation", seoImageWorkflowCase{count: 1, timeout: true}, db.ErrSEOImageDeliveryUnknown.Error(), 1},
		{"authorized unknown retries stop at task attempt limit", seoImageWorkflowCase{count: 1, timeout: true, qualityMode: true, retryUnknown: true}, db.ErrSEOImageDeliveryUnknown.Error(), 2},
		{"budget rejects before provider", seoImageWorkflowCase{count: 1, taskCost: imageFixturePrice - 1}, db.ErrSEOAutonomousQuota.Error(), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSEOImageWorkflowTest(t, tc.seoImageWorkflowCase)
			id := f.submit(tc.count)
			task := f.terminal(id)
			if task.State != "failed" || task.EndReason != tc.wantReason || task.AutonomousApproval != nil ||
				len(task.Releases) != 0 || f.visual.Load() != 0 || int(f.generated.Load()) != tc.wantAttempts {
				t.Fatalf("required asset failure did not close safely: state=%s reason=%s approvals=%v attempts=%d %+v",
					task.State, task.EndReason, task.AutonomousApproval, f.generated.Load(), task.Workflow)
			}
			var amount int64
			var attempts int
			if err := f.pg.QueryRowContext(t.Context(), `SELECT COUNT(*), COALESCE(SUM(COALESCE(r.charged_micros,a.reserved_micros)),0)
FROM seo.image_attempts a LEFT JOIN seo.image_attempt_results r ON r.attempt_id=a.id WHERE (a.site_id,a.task_id)=($1,$2)`,
				f.site.ID, id).Scan(&attempts, &amount); err != nil || attempts != tc.wantAttempts || amount != int64(attempts*imageFixturePrice) {
				t.Fatalf("unexpected retained provider fees: %d %d %v", attempts, amount, err)
			}
			if again := f.submit(tc.count); again != id || f.generated.Load() != int32(tc.wantAttempts) {
				t.Fatal("idempotent submission replayed an uncertain provider request")
			}
		})
	}
}

func TestSEOImageWorkflowFrozenModelContinuation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input seoImageWorkflowCase
		first string
	}{
		{"known failure rotates and records model health", seoImageWorkflowCase{count: 1, fallback: true,
			firstGenerate: http.StatusTooManyRequests, firstVisual: http.StatusUnauthorized}, "retry"},
		{"authorized unknown rotates and leaves original evidence", seoImageWorkflowCase{count: 1, fallback: true,
			qualityMode: true, retryUnknown: true, taskCost: 1, firstGenerate: http.StatusGatewayTimeout, firstVisual: http.StatusGatewayTimeout}, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSEOImageWorkflowTest(t, tc.input)
			id := f.submit(1)
			f.assertApproval(f.terminal(id), 1)
			if f.generated.Load() != 2 || f.visual.Load() != 2 {
				t.Fatalf("expected exactly one fallback per role, got %d generation and %d review calls",
					f.generated.Load(), f.visual.Load())
			}
			rows, err := f.pg.QueryContext(t.Context(), `SELECT a.id,a.kind,a.model->>'profile_id',a.asset_id::text,
a.model->>'profile_revision',r.status,r.detail->>'provider_request_id',r.charged_micros
FROM seo.image_attempts a JOIN seo.image_attempt_results r ON r.attempt_id=a.id
WHERE (a.site_id,a.task_id)=($1,$2) ORDER BY a.kind,a.generation,a.attempt`, f.site.ID, id)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var reviewedAsset string
			var seen int
			for rows.Next() {
				var attemptID, kind, status, remote string
				var profile, revision, charged int64
				var asset *string
				if err := rows.Scan(&attemptID, &kind, &profile, &asset, &revision, &status, &remote, &charged); err != nil {
					t.Fatal(err)
				}
				role, successful := db.SEOImageGenRole, "generated"
				if kind == "visual" {
					role, successful = db.SEOVisualQARole, "passed"
					if asset == nil || reviewedAsset != "" && *asset != reviewedAsset {
						t.Fatal("visual continuation changed the sanitized asset")
					}
					reviewedAsset = *asset
				}
				wantStatus, wantProfile := tc.first, f.profiles[role]
				if seen%2 != 0 {
					wantStatus, wantProfile = successful, f.backups[role]
				}
				if status != wantStatus || profile != wantProfile || revision < 1 || remote != "fixture-"+attemptID ||
					tc.first == "unknown" && seen%2 == 0 && charged <= 0 {
					t.Fatalf("invalid durable attempt %d: %s profile=%d revision=%d charge=%d", seen, status, profile, revision, charged)
				}
				seen++
			}
			if err := rows.Err(); err != nil || seen != 4 {
				t.Fatalf("unexpected number of attempts: %d, %v", seen, err)
			}
			var manifests, assets int
			if err := f.pg.QueryRowContext(t.Context(), `SELECT
(SELECT count(*) FROM seo.image_manifests WHERE (site_id,task_id)=($1,$2)),
(SELECT count(*) FROM seo.image_assets WHERE (site_id,task_id)=($1,$2))`, f.site.ID, id).
				Scan(&manifests, &assets); err != nil || manifests != 1 || assets != 1 {
				t.Fatalf("the retry produced another approved output: manifests=%d assets=%d %v", manifests, assets, err)
			}
			genHealth := f.s.llmHealth.Get(f.profiles[db.SEOImageGenRole])
			visualHealth := f.s.llmHealth.Get(f.profiles[db.SEOVisualQARole])
			if genHealth.Fails != 1 || tc.first == "unknown" && visualHealth.Fails != 1 ||
				tc.first != "unknown" && !visualHealth.Open() {
				t.Fatalf("model health did not distinguish temporary and hard failures: %+v %+v", genHealth, visualHealth)
			}
			if tc.first != "unknown" {
				waitSEOAcceptanceFor(t, 5*time.Second, "shared persisted visual breaker", func() bool {
					health, err := f.pg.LoadLLMHealth()
					return err == nil && slices.ContainsFunc(health, func(row db.LLMHealth) bool {
						return row.ProfileID == f.profiles[db.SEOVisualQARole] && row.Trips == 1
					})
				})
			}
		})
	}
}

func TestSEOImageWorkflowRejectsInvalidRequestsWithoutFallback(t *testing.T) {
	const reason = "image_provider_invalid_request"
	for _, operation := range []struct {
		kind string
		role string
	}{
		{"generate", db.SEOImageGenRole},
		{"visual", db.SEOVisualQARole},
	} {
		for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
			t.Run(fmt.Sprintf("%s/%d", operation.kind, status), func(t *testing.T) {
				scenario := seoImageWorkflowCase{count: 1, fallback: true, qualityMode: true, retryUnknown: true}
				var wantVisual int32
				if operation.kind == "generate" {
					scenario.firstGenerate = status
				} else {
					scenario.firstVisual, wantVisual = status, 1
				}
				f := newSEOImageWorkflowTest(t, scenario)
				id := f.submit(1)
				task := f.terminal(id)
				if task.State != "failed" || task.EndReason != reason || task.AutonomousApproval != nil ||
					len(task.Releases) != 0 || f.generated.Load() != 1 || f.visual.Load() != wantVisual {
					t.Fatalf("invalid request was retried or lost: state=%s reason=%s generation=%d vision=%d",
						task.State, task.EndReason, f.generated.Load(), f.visual.Load())
				}
				var calls, matchingDenied, backups int
				err := f.pg.QueryRowContext(t.Context(), `SELECT count(*),
count(*) FILTER (WHERE a.kind=$3 AND a.model->>'profile_id'=$4 AND r.status='denied' AND r.detail->>'reason'=$5
  AND r.detail->>'provider_http_status'=$6 AND r.detail->>'provider_request_id'='fixture-'||a.id::text
  AND NOT (r.detail ? 'alternate_only') AND r.charged_micros=0),
count(*) FILTER (WHERE a.kind=$3 AND a.model->>'profile_id'=$7)
FROM seo.image_attempts a LEFT JOIN seo.image_attempt_results r ON r.attempt_id=a.id
WHERE (a.site_id,a.task_id)=($1,$2)`, f.site.ID, id, operation.kind, fmt.Sprint(f.profiles[operation.role]),
					reason, fmt.Sprint(status), fmt.Sprint(f.backups[operation.role])).Scan(&calls, &matchingDenied, &backups)
				if err != nil || calls != 1+int(wantVisual) || matchingDenied != 1 || backups != 0 {
					t.Fatalf("invalid request evidence changed: attempts=%d denied=%d backup attempts=%d error=%v", calls, matchingDenied, backups, err)
				}
			})
		}
	}
}

func TestSEOImageWorkflowQualityModeWithUnpricedProfiles(t *testing.T) {
	f := newSEOImageWorkflowTest(t, seoImageWorkflowCase{count: 1, qualityMode: true, unpriced: true})
	id := f.submit(1)
	f.assertApproval(f.terminal(id), 1)
	var attempts, unpriced int
	if err := f.pg.QueryRowContext(t.Context(), `SELECT count(*),count(*) FILTER (WHERE reserved_micros=0)
FROM seo.image_attempts WHERE (site_id,task_id)=($1,$2)`, f.site.ID, id).Scan(&attempts, &unpriced); err != nil ||
		attempts != 2 || unpriced != attempts {
		t.Fatalf("unpriced calls were skipped or priced incorrectly: %d/%d %v", unpriced, attempts, err)
	}
}

func TestSEOImageWorkflowRetainsFrozenPreferences(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprintf("provider unknown=%v", timeout), func(t *testing.T) {
			f := newSEOImageWorkflowTest(t, seoImageWorkflowCase{count: 1, timeout: timeout})
			ready, resume := make(chan struct{}), make(chan struct{})
			host := f.s.engine.seoHostStage
			var first atomic.Bool
			f.s.engine.seoHostStage = func(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string) (db.SEOWorkflowOutput, error) {
				if stage.Type == db.SEOImageStage && first.CompareAndSwap(false, true) {
					close(ready)
					select {
					case <-resume:
					case <-ctx.Done():
						return db.SEOWorkflowOutput{}, ctx.Err()
					}
				}
				return host(ctx, stage, token)
			}
			id := f.submit(1)
			select {
			case <-ready:
			case <-time.After(15 * time.Second):
				t.Fatal("the workflow did not reach the image stage")
			}
			var settings db.SEOReleaseSettings
			var raw []byte
			if err := f.pg.QueryRowContext(t.Context(), `SELECT settings FROM seo.release_policy_versions
WHERE site_id=$1 AND revision=1`, f.site.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &settings); err != nil {
				t.Fatal(err)
			}
			settings.AICostMode, settings.Images.RetryUnknown = db.SEOAIQualityCompletion, true
			f.call(http.MethodPut, f.autonomous()+"/release-policy",
				db.SEOReleasePolicyChange{Revision: 1, Settings: settings}, "", http.StatusOK)
			close(resume)
			task := f.terminal(id)
			if !timeout {
				f.assertApproval(task, 1)
			} else if task.State != "failed" || task.EndReason != db.ErrSEOImageDeliveryUnknown.Error() ||
				task.AutonomousApproval != nil || f.generated.Load() != 1 {
				t.Fatalf("live preferences changed the frozen retry decision: state=%s reason=%s calls=%d",
					task.State, task.EndReason, f.generated.Load())
			}
		})
	}
}

func TestSEOImageWorkflowPauseAndRevoke(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		t.Run(fmt.Sprintf("policy revoked=%v", revoke), func(t *testing.T) {
			f := newSEOImageWorkflowTest(t, seoImageWorkflowCase{count: 1})
			reached := make(chan struct{})
			host := f.s.engine.seoHostStage
			var first atomic.Bool
			f.s.engine.seoHostStage = func(ctx context.Context, stage db.SEOClaimedWorkflowStage, claim string) (db.SEOWorkflowOutput, error) {
				if stage.Type == db.SEOImageStage && first.CompareAndSwap(false, true) {
					close(reached)
					<-ctx.Done()
					return db.SEOWorkflowOutput{}, ctx.Err()
				}
				return host(ctx, stage, claim)
			}
			id := f.submit(1)
			select {
			case <-reached:
			case <-time.After(15 * time.Second):
				t.Fatal("the original engine did not claim the image stage")
			}
			f.control(id, "pause")
			if f.status(id).RuntimeState != "paused" || f.generated.Load() != 0 {
				t.Fatal("pause did not prevent outbound image generation")
			}
			if revoke {
				f.call(http.MethodPut, f.autonomous()+"/release-policy", db.SEOReleasePolicyChange{Revision: 1}, "", http.StatusOK)
			}
			f.control(id, "resume")
			task := f.terminal(id)
			if revoke {
				if task.EndReason != "image_authority_changed" || task.AutonomousApproval != nil || f.generated.Load() != 0 {
					t.Fatalf("release-policy revocation left paid work active: %+v", task)
				}
			} else {
				f.assertApproval(task, 1)
			}
		})
	}
}

func TestSEOImageWorkflowCancelDuringGeneration(t *testing.T) {
	f := newSEOImageWorkflowTest(t, seoImageWorkflowCase{count: 1, cancelInFlight: true})
	id := f.submit(1)
	select {
	case <-f.started:
	case <-time.After(15 * time.Second):
		t.Fatal("no sealed generation request before cancellation")
	}
	f.control(id, "cancel")
	task := f.terminal(id)
	if task.EndReason != "cancelled" || task.AutonomousApproval != nil || f.generated.Load() != 1 || f.visual.Load() != 0 {
		t.Fatalf("cancel did not prevent continuation: %+v", task)
	}
	waitSEOAcceptanceFor(t, 8*time.Second, "unknown receipt after cancel", func() bool {
		var status string
		var charge int
		err := f.pg.QueryRowContext(t.Context(), `SELECT r.status,r.charged_micros
FROM seo.image_attempt_results r JOIN seo.image_attempts a ON a.id=r.attempt_id
WHERE (a.site_id,a.task_id)=($1,$2)`, f.site.ID, id).Scan(&status, &charge)
		return err == nil && status == "unknown" && charge == imageFixturePrice
	})
}
