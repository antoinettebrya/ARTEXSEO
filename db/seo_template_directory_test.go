package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/google/uuid"
)

type seoTemplateDirectoryFixture struct {
	workflowLedgerFixture
	exec           func(string, ...any)
	scan           func()
	find           func(string) SEOTemplateDirectoryOperation
	due            func() []SEOTemplateImplementationDue
	request        func(SEOTemplateImplementationDue) SEOTemplateImplementationRequest
	body           map[string]string
	builderOverlap *bool
	policy         SEOTemplateDiscoverySettings
	connection     SEOBridgeConnection
	owner          SEOBridgeMember
}

func newSEOTemplateDirectoryFixture(t *testing.T, database string, configure ...func(*SEOTemplateDiscoverySettings)) seoTemplateDirectoryFixture {
	f := newWorkflowLedgerFixture(t, database)
	ctx := t.Context()
	const origin = "https://workflow.example"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.d.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE seo.tasks SET state='completed' WHERE (site_id,id)=($1,$2)`, f.site, f.seoID)
	if err := f.d.InitSecrets(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{SEOContentRole, SEOReviewerRole} {
		if err := f.d.SeedSEOAgent(ctx, SEOAgentSeed{Key: role, Name: role, Role: "worker", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		id, err := f.d.SaveProfile(&LLMProfile{Name: role, Model: "directory-" + role, Format: "ollama"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: role, PrimaryProfileID: id}); err != nil {
			t.Fatal(err)
		}
	}
	owner := SEOBridgeMember{ID: uuid.NewString(), Role: "site_owner", Revision: 1}
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES($1,'directory-owner','$argon2id$v=19$fixture',now())`, owner.ID)
	exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at) VALUES($1,$2,'site_owner',now(),now())`, f.site, owner.ID)
	policy := SEOTemplateDiscoverySettings{Enabled: true, Batch: 12, IntervalHours: 48,
		Paths: []string{"/exclusive/", "/other/"},
		Directory: &SEOTemplateDirectorySettings{AutoImplement: true, Adapters: []string{seoTemplateClassicAdapter},
			ObjectTypes: []string{"classic_php"}, Themes: []string{"fixture"}, Capabilities: []string{"php"},
			ReviewHours: 24, MaxPerHour: 4, FailureBackoffMinutes: 15, MaxRepairs: 1}}
	for i := 1; i <= 13; i++ {
		policy.Paths = append(policy.Paths, fmt.Sprintf("/affected-%02d/", i))
	}
	if len(configure) > 0 {
		configure[0](&policy)
	}
	tx, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	if _, err := tx.SaveSEOTemplatePolicy(owner, SEOTemplateDiscoveryChange{Settings: policy}); err != nil {
		t.Fatal(err)
	}
	conn, err := tx.SaveConnection(wordpress.Profile{Identity: wordpress.Identity{
		Site: f.site, Origin: origin, RemoteID: uuid.NewString(), UserID: 2, Protocol: wordpress.Protocol,
	}}, wordpress.Credential{Login: "fixture", Password: "directory-test-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	body := map[string]string{"header.php": "<header>目录</header>", "index.php": "<main>目录</main>",
		"exclusive.php": "<main>独立</main>", "other.php": "<main>后续</main>"}
	builderOverlap := false
	source := func(name, role string) wordpress.TemplateSource {
		digest := wordpress.Hash([]byte(body[name]))
		return wordpress.TemplateSource{ID: "fixture/" + name, Kind: "classic_php", Adapter: seoTemplateClassicAdapter,
			Role: role, Origin: "theme_file", Theme: "fixture", RelativePath: name, Hash: digest, Revision: digest}
	}
	scan := func() {
		t.Helper()
		task, err := f.d.CreateSEOPageCatalogTask(ctx, SEOPageCatalogRequest{Site: f.site, Kind: "template"})
		if err != nil || task == nil {
			t.Fatalf("could not start catalog scan: %v", err)
		}
		f.task = task
		if err = f.d.Dequeue(task.ID, false); err != nil {
			t.Fatal(err)
		}
		claim := f.claim("page_catalog-1")
		work, err := f.d.BeginSEOPageCatalog(ctx, task.ID, claim.stage.Intent, claim.token)
		if err != nil {
			t.Fatal(err)
		}
		var observed []SEOTemplateObservation
		for _, route := range work.Plan.TemplateRoutes {
			e := wordpress.TemplateEvidence{Contract: wordpress.TemplateDiscoveryContract, Path: route, URL: origin + route, Status: "resolved",
				Theme: "fixture", ParentTheme: "fixture", ThemeVersion: "1.0.0", Context: "page", ObservedAt: time.Now(),
				Digest: wordpress.Hash([]byte(route)), Source: source("index.php", "root"),
				Parts: []wordpress.TemplateSource{source("header.php", "header")}}
			if route == "/exclusive/" || route == "/other/" {
				e.Source = source(route[1:len(route)-1]+".php", "root")
				e.Parts = nil
			}
			if builderOverlap && route == "/other/" {
				e.Builder = &wordpress.TemplateBuilder{Type: "elementor", Status: "discovered"}
				e.Parts = []wordpress.TemplateSource{source("exclusive.php", "include")}
			}
			observed = append(observed, SEOTemplateObservation{Route: route, Status: "resolved", Evidence: &e})
		}
		raw, err := f.d.FinishSEOTemplateCatalog(ctx, task.ID, claim.stage.Intent, claim.token, observed)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.d.FinishSEOWorkflowStage(ctx, task.ID, claim.stage.Intent, claim.token, SEOWorkflowOutput{Result: raw}); err != nil {
			t.Fatal(err)
		}
	}
	list := func() []SEOTemplateDirectoryOperation {
		t.Helper()
		tx, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		operations, after, err := tx.SEOTemplateDirectoryOperations("")
		if err != nil || after != "" {
			t.Fatalf("could not load directory: %s %v", after, err)
		}
		return operations
	}
	find := func(name string) SEOTemplateDirectoryOperation {
		t.Helper()
		for _, op := range list() {
			if op.NativeID == name {
				return op
			}
		}
		t.Fatalf("missing directory object %s", name)
		return SEOTemplateDirectoryOperation{}
	}
	due := func() []SEOTemplateImplementationDue {
		t.Helper()
		got, err := f.d.DueSEOTemplateImplementation(ctx, []string{f.site})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	request := func(selection SEOTemplateImplementationDue) SEOTemplateImplementationRequest {
		op := selection.Directory
		digest := wordpress.Hash([]byte(body[op.NativeID]))
		req := SEOTemplateImplementationRequest{Site: f.site, Connection: conn.ID, ConnectionRevision: conn.Revision,
			PolicyRevision: 1, Goal: "检查共享任务的冻结目录依据", Evidence: selection.Evidence,
			Impact: &op.Impact, DirectoryBasis: selection.DirectoryBasis,
			Files:          []SEOTemplateSourceFile{{Path: op.NativeID, Hash: digest, Text: body[op.NativeID]}},
			SourceManifest: []themeartifact.File{{Path: op.NativeID, Hash: digest}}}
		req.EnableBatchedEvidence()
		return req
	}
	return seoTemplateDirectoryFixture{workflowLedgerFixture: f, exec: exec, scan: scan, find: find, due: due,
		request: request, body: body, builderOverlap: &builderOverlap, policy: policy, connection: conn, owner: owner}
}

func TestSEOTemplateDirectoryCoverageFairnessAndNoOp(t *testing.T) {
	setup := newSEOTemplateDirectoryFixture(t, "seo_template_directory")
	f, ctx := setup.workflowLedgerFixture, t.Context()
	exec, scan, find, due, request := setup.exec, setup.scan, setup.find, setup.due, setup.request
	body, policy, conn, owner := setup.body, setup.policy, setup.connection, setup.owner
	scan()
	if got := find("header.php"); got.State != "waiting_evidence" || len(got.Impact.Unresolved) == 0 || len(due()) != 0 {
		t.Fatalf("partial cycle became executable: %s %d", got.State, len(got.Impact.Unresolved))
	}
	scan()
	large := find("header.php")
	const sharedRoutes = 13
	if large.State != "ready" || len(large.Impact.Routes) != sharedRoutes || large.Impact.Coverage != "complete" || !large.Impact.Valid() {
		t.Fatalf("shared object lost its full influence: %s %s %d", large.State, large.Impact.Coverage, len(large.Impact.Routes))
	}
	var reviewCadence bool
	if err := f.d.QueryRowContext(ctx, `SELECT bool_and(r.next_at-v.observed_at BETWEEN interval '24 hours' AND interval '24 hours 1 minute')
FROM seo.template_route_states r JOIN seo.template_source_versions v ON (r.site_id,r.latest_version)=(v.site_id,v.id)
WHERE r.site_id=$1`, f.site).Scan(&reviewCadence); err != nil || !reviewCadence {
		t.Fatalf("catalog recapture was not scheduled for the shorter review interval: %t %v", reviewCadence, err)
	}
	choices := due()
	if len(choices) != 4 {
		t.Fatalf("shared targets blocked the independent objects: %d choices", len(choices))
	}
	for _, selected := range choices {
		name := selected.Directory.NativeID
		if name != "index.php" && name != "header.php" {
			continue
		}
		id, task, err := f.d.CreateSEOTemplateImplementation(ctx, request(selected), selected.IdempotencyKey(selected.Directory.Version))
		if err != nil || task == nil {
			t.Fatalf("admit shared target across batches: %s %v", id, err)
		}
		f.task = task
		if err := f.d.Dequeue(task.ID, false); err != nil {
			t.Fatal(err)
		}
		claim := f.claim("template_implementation-1")
		frozen, err := readSEOTemplateImplementationRun(ctx, f.d, f.site, id)
		digest := selected.Directory.Impact.Digest
		if err != nil || !frozen.UsesBatchedEvidence() || frozen.Impact.Digest != digest ||
			len(frozen.Evidence) != sharedRoutes || len(frozen.RouteBatches()) != 2 ||
			len(frozen.RouteBatches()[0]) != 12 || len(frozen.RouteBatches()[1]) != 1 {
			t.Fatalf("admission did not freeze all 13 routes and two batches: %v", err)
		}
		input, err := f.d.BuildSEOTemplateCandidateInput(ctx, claim.stage)
		if err != nil || input.ImpactSummary == nil || input.ImpactSummary.Digest != digest ||
			input.ImpactSummary.RouteCount != sharedRoutes || input.Run.Impact != nil || len(input.Run.Evidence) != 12 ||
			len(claim.stage.Definition.Paths) != 12 {
			t.Fatalf("model input projected the full run incorrectly: %v", err)
		}
		f.dispatch(claim)
		if terminal := f.finish(claim, `{"changes":[]}`, "", false); terminal == nil || terminal.Status != "done" {
			t.Fatalf("shared no-op target did not finish: %+v", terminal)
		}
	}
	// A completed deployment invalidates its affected relationship before the
	// next scheduler tick. The unrelated object in this scope can still run.
	exec(`UPDATE seo.template_route_states SET next_at=clock_timestamp() WHERE site_id=$1 AND route='/exclusive/'`, f.site)
	stale := find("exclusive.php")
	if got := due(); stale.State != "waiting_evidence" || stale.Reason != "template_affected_route_needs_recapture" ||
		len(got) != 1 || got[0].Directory.NativeID != "other.php" {
		t.Fatalf("recapture did not gate only the affected candidate: %s %s, %d due", stale.State, stale.Reason, len(got))
	}
	scan()
	choices = due()
	i := slices.IndexFunc(choices, func(v SEOTemplateImplementationDue) bool { return v.Directory.NativeID == "exclusive.php" })
	if i < 0 {
		t.Fatal("exclusive candidate was not ready")
	}
	chosen := choices[i]
	tampered := request(chosen)
	tampered.Impact = &large.Impact
	if _, _, err := f.d.CreateSEOTemplateImplementation(ctx, tampered, "tampered-directory-test"); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("oversize manifest could replace an approved target: %v", err)
	}
	id, task, err := f.d.CreateSEOTemplateImplementation(ctx, request(chosen), chosen.IdempotencyKey(chosen.Directory.Version))
	if err != nil || task == nil {
		t.Fatalf("admit exact directory object: %q %v", id, err)
	}
	f.task = task
	if err = f.d.Dequeue(task.ID, false); err != nil {
		t.Fatal(err)
	}
	claim := f.claim("template_implementation-1")
	input, err := f.d.BuildSEOTemplateCandidateInput(ctx, claim.stage)
	if err != nil || input.Run.Impact == nil || input.Run.Impact.Digest != chosen.Directory.Impact.Digest {
		t.Fatalf("impact was not frozen into writer input: %v", err)
	}
	stage := claim.stage
	if err := f.d.SaveSEOWorkflowInput(ctx, task.ID, stage.Intent, claim.token,
		SEOWorkflowInput{SEOTaskDetails: stage.SEOTaskDetails, Definition: stage.Definition, Template: input}); err != nil {
		t.Fatal(err)
	}
	if err := f.d.BeginSEOWorkflowDispatch(ctx, task.ID, stage.Intent, claim.token, stage.Model.Candidates[0], 500); err != nil {
		t.Fatal(err)
	}
	f.finish(claim, `{"changes":[]}`, "", false)
	if got := find("exclusive.php"); got.State != "unchanged" || got.LastTaskID != id || got.NextAt == nil {
		t.Fatalf("no-op cooldown missing: %+v", got)
	}
	if got := due(); len(got) != 1 || got[0].Directory.NativeID != "other.php" {
		t.Fatalf("remaining object did not get a turn: %+v", got)
	}

	exec(`UPDATE seo.template_route_states SET next_at=clock_timestamp() WHERE site_id=$1`, f.site)
	scan()
	scan()
	unchanged := find("exclusive.php")
	if next := due(); unchanged.State != "unchanged" || unchanged.Impact.Digest == chosen.Directory.Impact.Digest || len(next) != 1 {
		var pending []string
		for _, choice := range next {
			pending = append(pending, choice.Directory.NativeID)
		}
		t.Fatalf("equivalent recapture repeated the no-op: %s %s, due %v", unchanged.State, unchanged.Impact.Digest, pending)
	}
	if _, _, err = f.d.CreateSEOTemplateImplementation(ctx, request(chosen), "stale-directory-test"); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("replayed old influence snapshot with a different key: %v", err)
	}
	retrying := due()[0]
	if err = f.d.DeferSEOTemplateDirectory(ctx, retrying, "isolated_preflight_unavailable"); err != nil {
		t.Fatal(err)
	}
	if got := find("other.php"); got.State != "backoff" || got.Reason != "isolated_preflight_unavailable" || len(due()) != 0 {
		t.Fatalf("bounded preflight deferral missing: %s %s", got.State, got.Reason)
	}

	body["exclusive.php"] = "<main>外部新版本</main>"
	exec(`UPDATE seo.template_route_states SET next_at=clock_timestamp() WHERE site_id=$1 AND route='/exclusive/'`, f.site)
	scan()
	revised := due()
	if len(revised) != 1 || revised[0].Directory.NativeID != "exclusive.php" || revised[0].Directory.Basis != "directory_source_changed" {
		t.Fatalf("new exact source not eligible independently of deferred objects: %+v", revised)
	}
	var stored int
	err = f.d.QueryRowContext(ctx, `SELECT jsonb_array_length(record#>'{impact,routes}') FROM seo.template_directory_objects
WHERE (site_id,connection_id,policy_revision,object_key)=($1,$2,1,$3)`, f.site, conn.ID, large.ObjectKey).Scan(&stored)
	if err != nil || stored != sharedRoutes || len(find("header.php").Impact.Routes) != sharedRoutes {
		t.Fatalf("shared scope disappeared across review cycles: %v", err)
	}
	*setup.builderOverlap = true
	exec(`UPDATE seo.template_route_states SET next_at=clock_timestamp() WHERE site_id=$1 AND route='/other/'`, f.site)
	scan()
	if mixed := find("exclusive.php"); mixed.State != "waiting_evidence" ||
		mixed.Reason != "template_builder_overlap_requires_adapter" ||
		len(mixed.Impact.Routes) != 2 || len(due()) != 0 {
		t.Fatalf("shared object was admitted after losing an unhandled builder relationship: %+v", mixed)
	}

	policy.IncludeAssets, policy.Prefixes = true, []string{"/"}
	tx, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	if _, err := tx.SaveSEOTemplatePolicy(owner, SEOTemplateDiscoveryChange{Revision: 1, Settings: policy}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	*setup.builderOverlap = false
	scan()
	scan()
	if missing := find("exclusive.php"); missing.State != "waiting_evidence" || missing.Reason != "template_inventory_incomplete" || len(due()) != 0 {
		t.Fatalf("asset-based scope was admitted without current inventory: %+v", missing)
	}
	exec(`INSERT INTO seo.page_catalog_cycles(site_id,connection_id,connection_revision,last_completed_at,last_full_at,watermark)
VALUES($1,$2,$3,clock_timestamp(),clock_timestamp(),'current-fixture-snapshot')`, f.site, conn.ID, conn.Revision)
	const assets = templateproof.MaxRoutes - sharedRoutes + 1
	exec(`INSERT INTO seo.page_assets(site_id,connection_id,object_type,object_id,path,url,title,author_id,remote_modified_at,
 remote_version,content_format,capability,catalog_cycle)
SELECT $1,$2,'page',i,'/new-affected-'||i||'/',$3||'/new-affected-'||i||'/', '页面',2,clock_timestamp(),
 'fixture','block','observed',1 FROM generate_series(1,$4) i`, f.site, conn.ID, "https://workflow.example", assets)
	exec(`UPDATE seo.template_route_states SET next_at=clock_timestamp() WHERE site_id=$1`, f.site)
	for i := 0; i < sharedRoutes+2+assets; i += policy.Batch {
		scan()
	}
	if over := find("header.php"); over.State != "waiting_impact_limit" || over.Impact.Coverage != "complete" ||
		len(over.Impact.Routes) != templateproof.MaxRoutes+1 || !over.Impact.Valid() {
		t.Fatalf("oversize manifest failed to preserve its full scope: %s %s %d", over.State, over.Impact.Coverage, len(over.Impact.Routes))
	}
	if len(due()) != 2 {
		t.Fatal("completed inventory did not unlock otherwise ready candidates")
	}
	exec(`UPDATE seo.page_catalog_cycles SET watermark='' WHERE site_id=$1`, f.site)
	if len(due()) != 0 {
		t.Fatal("the previous inventory was used after the current cycle was reset")
	}
}

func TestSEOTemplateDirectoryReadmitsFailedTaskWithFreshEvidence(t *testing.T) {
	setup := newSEOTemplateDirectoryFixture(t, "seo_template_directory_retry")
	f, ctx := setup.workflowLedgerFixture, t.Context()
	setup.scan()
	setup.scan()

	choice := func(name string) *SEOTemplateImplementationDue {
		t.Helper()
		for _, selected := range setup.due() {
			if selected.Directory.NativeID == name {
				return &selected
			}
		}
		return nil
	}
	catalogDue := func() bool {
		t.Helper()
		requests, err := f.d.DueSEOTemplateCatalog(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(requests, func(req SEOPageCatalogRequest) bool { return req.Site == f.site })
	}
	create := func(selected SEOTemplateImplementationDue) (string, *Task, workflowClaim) {
		t.Helper()
		id, task, err := f.d.CreateSEOTemplateImplementation(ctx, setup.request(selected), selected.IdempotencyKey(selected.Directory.Version))
		if err != nil || task == nil {
			t.Fatalf("admit directory operation: %s %v", id, err)
		}
		f.task = task
		if err := f.d.Dequeue(task.ID, false); err != nil {
			t.Fatal(err)
		}
		return id, task, f.claim("template_implementation-1")
	}
	initial := choice("exclusive.php")
	if initial == nil {
		t.Fatal("missing initial operation")
	}
	initialID, task, claim := create(*initial)
	if terminal := f.finish(claim, "", "model_unavailable", false); terminal == nil || terminal.Status != "failed" {
		t.Fatalf("model outage did not terminate the actual shared task: %+v", terminal)
	}
	if got := setup.find("exclusive.php"); got.State != "backoff" || got.Reason != "model_unavailable" ||
		got.NextAt == nil || !got.NextAt.After(time.Now()) || got.LastTaskID != initialID || catalogDue() || choice("exclusive.php") != nil {
		t.Fatalf("terminal failure did not enter the configured backoff: %+v", got)
	}
	if choice("other.php") == nil {
		t.Fatal("the failing object blocked another candidate")
	}

	// Move only the shared terminal timestamp. Signed observations retain
	// their actual archive times and the normal catalog is still a day away.
	setup.exec(`UPDATE public.tasks SET completed_at=clock_timestamp()-interval '15 minutes 1 millisecond' WHERE id=$1`, task.ID)
	if got := setup.find("exclusive.php"); got.State != "waiting_evidence" ||
		got.Reason != "template_directory_retry_needs_recapture" || got.LastTaskID != initialID || choice("exclusive.php") != nil {
		t.Fatalf("the old manifest was admitted after failure backoff: %+v", got)
	}
	if !catalogDue() {
		t.Fatal("terminal failure did not bring the original catalog Scheduler forward")
	}
	var recaptureDue int
	if err := f.d.QueryRowContext(ctx, `SELECT count(*) FROM seo.template_route_states WHERE site_id=$1 AND next_at<=clock_timestamp()`, f.site).Scan(&recaptureDue); err != nil || recaptureDue != 1 {
		t.Fatalf("expected one affected route to be recaptured, got %d: %v", recaptureDue, err)
	}
	setup.scan()
	refreshed := choice("exclusive.php")
	if refreshed == nil || refreshed.Directory.Impact.Digest == initial.Directory.Impact.Digest ||
		refreshed.DirectoryBasis != initial.DirectoryBasis {
		t.Fatalf("signed recapture did not re-admit the existing basis as a fresh attempt: %+v", refreshed)
	}
	if _, _, err := f.d.CreateSEOTemplateImplementation(ctx, setup.request(*initial), "old-retry-proof"); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("failed task's stale evidence could be readmitted: %v", err)
	}
	retriedID, retryTask, retryClaim := create(*refreshed)
	if retriedID == initialID {
		t.Fatal("retry reused the failed shared task")
	}
	f.dispatch(retryClaim)
	setup.exec(`UPDATE public.tasks SET deadline_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, retryTask.ID)
	if terminal, err := f.d.ExpireSEOWorkflow(ctx, retryTask.ID); err != nil || terminal == nil || terminal.Status != "timeout" {
		t.Fatalf("worker loss after dispatch did not expire the task: %+v %v", terminal, err)
	}
	setup.exec(`UPDATE public.tasks SET completed_at=clock_timestamp()-interval '1 hour' WHERE id=$1`, retryTask.ID)
	if got := setup.find("exclusive.php"); got.State != "delivery_unknown" || got.LastTaskID != retriedID ||
		got.Reason != "workflow_timeout" || catalogDue() {
		t.Fatalf("unknown response opened a new action: %+v", got)
	}
	setup.exec(`UPDATE seo.template_route_states SET next_at=clock_timestamp() WHERE site_id=$1 AND route='/exclusive/'`, f.site)
	setup.scan()
	if choice("exclusive.php") != nil {
		t.Fatal("a regular recapture reopened an unknown operation")
	}

	other := choice("other.php")
	if other == nil {
		t.Fatal("unknown operation suppressed an independent candidate")
	}
	blockedID, blockedTask, writer := create(*other)
	f.dispatch(writer)
	proposed, err := json.Marshal(map[string][]SEOTemplateProposedChange{"changes": {{
		Path: "other.php", Before: wordpress.Hash([]byte(setup.body["other.php"])), Text: "<main>候选</main>",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	f.finish(writer, string(proposed), "", false)
	reviewer := f.claim("template_code_review-1")
	input, err := f.d.BuildSEOTemplateCandidateInput(ctx, reviewer.stage)
	if err != nil || input.Candidate == nil {
		t.Fatalf("missing written candidate for independent review: %v", err)
	}
	verdict, err := json.Marshal(SEOTemplateCodeReview{Candidate: input.Candidate.Hash, Verdict: "blocked", Findings: []string{"不符合优化依据"}})
	if err != nil {
		t.Fatal(err)
	}
	f.dispatch(reviewer)
	if terminal := f.finish(reviewer, string(verdict), "", false); terminal == nil || terminal.Status != "failed" {
		t.Fatalf("explicit QA block did not terminate the task: %+v", terminal)
	}
	setup.exec(`UPDATE public.tasks SET completed_at=clock_timestamp()-interval '1 hour' WHERE id=$1`, blockedTask.ID)
	if got := setup.find("other.php"); got.State != "qa_blocked" || got.LastTaskID != blockedID || catalogDue() {
		t.Fatalf("deterministic QA block entered service retry: %+v", got)
	}
	setup.exec(`UPDATE seo.template_route_states SET next_at=clock_timestamp() WHERE site_id=$1 AND route='/other/'`, f.site)
	setup.scan()
	if choice("other.php") != nil {
		t.Fatal("fresh evidence with unchanged basis reopened deterministic QA block")
	}
}

func TestSEOTemplateDirectorySelectsExactBlockKind(t *testing.T) {
	const slug = "fixture//shared"
	main := wordpress.TemplateSource{BlockID: slug, Kind: "wp_template", Adapter: wordpress.TemplateBlockAdapter}
	part := wordpress.TemplateSource{BlockID: slug, Kind: "wp_template_part", Adapter: wordpress.TemplateBlockAdapter}
	evidence := wordpress.TemplateEvidence{Source: main, Parts: []wordpress.TemplateSource{part}}
	if got, found := FindSEOTemplateBlock(evidence, slug, "wp_template_part"); !found || got != part {
		t.Fatal("directory target switched to a different kind sharing its slug")
	}
	if got, found := FindSEOTemplateBlock(evidence, slug); !found || got != main {
		t.Fatal("old unscoped selection behavior changed")
	}
}
