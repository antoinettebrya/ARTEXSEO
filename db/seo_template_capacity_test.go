package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/google/uuid"
)

func TestSEOTemplateLargeCapacityLedgers(t *testing.T) {
	for _, count := range []int{257, 512} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			verifySEOTemplateCapacity(t, count)
		})
	}
}

func verifySEOTemplateCapacity(t *testing.T, count int) {
	ctx := t.Context()
	fixture := newSEOTemplateDirectoryFixture(t, fmt.Sprintf("seo_template_capacity_%d", count), func(policy *SEOTemplateDiscoverySettings) {
		policy.Paths = make([]string, count)
		for i := range policy.Paths {
			policy.Paths[i] = fmt.Sprintf("/catalog/topic-%03d/", i+1)
		}
		policy.Directory.MaxImpactRoutes = count
		policy.Directory.BatchWindowMinutes = 180
		policy.Directory.AutoPublish = true
	})
	f := fixture.workflowLedgerFixture
	// This test exercises the real database authorization and archival helpers.
	// The synthetic images are distinct from the isolated Chromium acceptance.
	if err := f.d.SeedSEOAgent(ctx, SEOAgentSeed{Key: SEOVisualQARole, Name: SEOVisualQARole, Role: "worker", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	visualID, err := f.d.SaveProfile(&LLMProfile{Name: "capacity vision", Format: "openai", Model: "fixture-vision", APIKey: "fixture-vision-only", VisionInput: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: SEOVisualQARole, PrimaryProfileID: visualID}); err != nil {
		t.Fatal(err)
	}
	total := (count + templateproof.BatchSize - 1) / templateproof.BatchSize
	for range total {
		fixture.scan()
	}
	due := fixture.due()
	index := slices.IndexFunc(due, func(row SEOTemplateImplementationDue) bool { return row.Directory.NativeID == "header.php" })
	if index < 0 {
		t.Fatalf("directory did not offer the approved %d-route template", count)
	}
	request := fixture.request(due[index])
	request.Preview = true
	id, task, err := f.d.CreateSEOTemplateImplementation(ctx, request, "large-template-capacity")
	if err != nil || task == nil {
		t.Fatalf("admit %d routes: %q %v", count, id, err)
	}
	f.task = task
	if err := f.d.Dequeue(task.ID, false); err != nil {
		t.Fatal(err)
	}
	beginModel := func(kind string) workflowClaim {
		t.Helper()
		claim := f.claim(kind)
		input, err := f.d.BuildSEOTemplateCandidateInput(ctx, claim.stage)
		if err != nil {
			t.Fatal(err)
		}
		if input.ImpactSummary == nil || input.ImpactSummary.RouteCount != count || len(input.Run.Policy.Routes) != templateproof.BatchSize {
			t.Fatalf("model projection lost its explicit bound: %d routes", len(input.Run.Policy.Routes))
		}
		stage := claim.stage
		if err := f.d.SaveSEOWorkflowInput(ctx, task.ID, stage.Intent, claim.token,
			SEOWorkflowInput{SEOTaskDetails: stage.SEOTaskDetails, Definition: stage.Definition, Template: input}); err != nil {
			t.Fatal(err)
		}
		if err := f.d.BeginSEOWorkflowDispatch(ctx, task.ID, stage.Intent, claim.token, stage.Model.Candidates[0], 500); err != nil {
			t.Fatal(err)
		}
		return claim
	}
	writer := beginModel("template_implementation-1")
	encode := func(v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	f.finish(writer, encode(map[string][]SEOTemplateProposedChange{"changes": {
		{Path: request.Files[0].Path, Before: request.Files[0].Hash, Text: "<header>已核验的页眉</header>"},
	}}), "", false)

	reviewer := beginModel("template_code_review-1")
	reviewInput, err := f.d.BuildSEOTemplateCandidateInput(ctx, reviewer.stage)
	if err != nil || reviewInput.Candidate == nil {
		t.Fatalf("missing candidate for code review: %v", err)
	}
	f.finish(reviewer, encode(SEOTemplateCodeReview{Candidate: reviewInput.Candidate.Hash, Verdict: "passed", Findings: []string{}}), "", false)
	prepared, err := f.d.ReviewedSEOTemplateCandidate(ctx, f.site, id)
	if err != nil {
		t.Fatal(err)
	}
	run, candidate := prepared.Run, prepared.Candidate
	if run.BatchContract != templateproof.LargeContract || run.Policy.MaxImpactRoutes != count ||
		len(run.RouteBatches()) != total || run.batchEvidenceWindow() != 3*time.Hour {
		t.Fatalf("large approval scope lost its frozen policy: %s %+v", run.BatchContract, run.Policy)
	}
	images := make(map[int][]byte)
	for _, width := range []int{412, 1440} {
		var raw bytes.Buffer
		if err := png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, width, 1))); err != nil {
			t.Fatal(err)
		}
		asset, err := seoimage.Sanitize(raw.Bytes())
		if err != nil || asset.Width != width {
			t.Fatalf("generate bounded WebP fixture: %v", err)
		}
		images[width] = asset.Data
	}
	finishHost := func(claim workflowClaim, pending bool) {
		t.Helper()
		out := SEOWorkflowOutput{Result: json.RawMessage(`{"status":"fixture_complete"}`)}
		if pending {
			out.Error, out.Retry = SEOTemplateBatchPending, true
		}
		if _, err := f.d.FinishSEOWorkflowStage(ctx, task.ID, claim.stage.Intent, claim.token, out); err != nil {
			t.Fatal(err)
		}
	}
	var aggregate SEOTemplatePreviewProof
	firstStarted := time.Now().Add(-time.Hour)
	for i, expected := range run.RouteBatches() {
		preview := f.claim("template_preview-1")
		number, routes, err := f.d.NextSEOTemplatePreviewBatch(ctx, preview.stage, prepared)
		if err != nil || number != i+1 || !slices.Equal(routes, expected) {
			t.Fatalf("preview cursor %d: got %d %v", i+1, number, err)
		}
		started := time.Now()
		if i == 0 {
			started = firstStarted
		}
		packet := SEOTemplateRenderedPreview{Contract: "WordPressThemePreview@1", Candidate: candidate.Hash,
			Target: candidate.TargetHash, ImpactManifest: run.ImpactDigest(), WordPressVersion: "7.1.5",
			StaticProof: wordpress.Digest(routes), Checks: []string{"native_template", "content", "navigation", "indexing", "php_syntax", "php_display_scope"},
			BatchNumber: i + 1, BatchStarted: started, OriginalPublic: make(map[string]SEONativeTemplatePublicProof)}
		for _, route := range routes {
			body := "<html><main><p>已核验的页眉</p></main></html>"
			render, bodyHash := wordpress.TemplateRenderDigests(body, "https://workflow.example", route)
			packet.OriginalPublic[route] = SEONativeTemplatePublicProof{RenderHash: render, BodyHash: bodyHash}
			for _, width := range []int{1440, 412} {
				packet.Captures = append(packet.Captures, SEOTemplateRenderCapture{Route: route, Width: width,
					TemplateHash: candidate.TargetHash, PublicHTML: body, Screenshot: images[width]})
			}
		}
		if i+1 == total {
			incomplete := packet
			incomplete.Captures = incomplete.Captures[:len(incomplete.Captures)-1]
			if _, err := f.d.RecordSEOTemplatePreview(ctx, task.ID, preview.stage.Intent, preview.token, incomplete); !errors.Is(err, ErrSEOTaskInput) {
				t.Fatalf("incomplete final viewport unexpectedly passed: %v", err)
			}
		}
		proof, err := f.d.RecordSEOTemplatePreview(ctx, task.ID, preview.stage.Intent, preview.token, packet)
		if err != nil || i+1 < total && proof.Candidate != "" || i+1 == total && len(proof.Frames) != count*2 {
			t.Fatalf("archive batch %d of %d: %v", i+1, total, err)
		}
		if i+1 == total {
			aggregate = proof
		}
		finishHost(preview, i+1 < total)
	}
	if _, err := f.d.SEOTemplateBatchEvidence(ctx, run, id, candidate.Hash); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("authorization accepted coverage without visual review: %v", err)
	}
	for i, routes := range run.RouteBatches() {
		visual := f.claim("template_visual_qa-1")
		model := visual.stage.Models[SEOVisualQARole].Candidates[0]
		work, err := f.d.BeginSEOTemplateVisual(ctx, task.ID, visual.stage.Intent, visual.token, model, candidate.Hash, run.ImpactDigest())
		if err != nil || work.Batch != i+1 || len(work.Frames) != len(routes)*2 || work.Total != total || work.Result != nil {
			t.Fatalf("bounded visual read for batch %d: %v", i+1, err)
		}
		for _, frame := range work.Frames {
			if !slices.Contains(routes, frame.Route) || !bytes.Equal(frame.Screenshot, images[frame.Width]) {
				t.Fatalf("visual batch %d mixed route or viewport evidence: %s %d", i+1, frame.Route, frame.Width)
			}
		}
		result := SEOTemplateVisualResult{Status: "passed", Candidate: candidate.Hash, ImpactManifest: run.ImpactDigest(),
			Batch: work.Batch, BatchHash: work.BatchHash, InputTokens: 21, OutputTokens: 9}
		if err := f.d.FinishSEOTemplateVisual(ctx, task.ID, visual.stage.Intent, visual.token, work.AttemptID, result); err != nil {
			t.Fatalf("archive visual batch %d: %v", i+1, err)
		}
		finishHost(visual, i+1 < total)
	}
	proof, err := f.d.SEOTemplateBatchEvidence(ctx, run, id, candidate.Hash)
	if err != nil || !proof.Valid(run.Policy.Routes, run.ImpactDigest()) || proof.Contract != templateproof.LargeContract ||
		proof.ValidUntilMS != firstStarted.Add(3*time.Hour).UnixMilli() || len(proof.Batches) != total {
		t.Fatalf("aggregate proof lost route scope or original expiry: %v", err)
	}
	var archived, copied, dispatched int
	if err := f.d.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM seo.template_preview_batch_frames WHERE site_id=$1 AND task_id=$2),
(SELECT count(*) FROM seo.template_preview_frames WHERE site_id=$1 AND task_id=$2),
(SELECT count(*) FROM seo.template_dispatches WHERE site_id=$1 AND task_id=$2)`, f.site, id).Scan(&archived, &copied, &dispatched); err != nil {
		t.Fatal(err)
	}
	if archived != count*2 || copied != 0 || dispatched != 0 {
		t.Fatalf("incorrect screenshot or deployment ledger: archived=%d duplicated=%d dispatched=%d", archived, copied, dispatched)
	}
	// The real machine gate and dispatch ledger accept a single aggregate operation.
	// Receipt and browser payloads here are synthetic. The isolated acceptance
	// sends through the actual worker and captures the screenshots in Chromium.
	claim := f.claim("template_publish-1")
	now := time.Now()
	artifact := themeartifact.Artifact{Version: themeartifact.Contract, ID: uuid.NewString(), Site: f.site, Task: id,
		Theme: run.Policy.Theme, Adapter: themeartifact.ClassicBatchedAdapter, PolicyRevision: run.PolicyRevision,
		TemplateEvidence: run.ImpactDigest(), Source: run.SourceHash, Target: candidate.TargetHash,
		Issued: now, Expires: now.Add(time.Minute), Changes: candidate.Changes,
		Evidence: themeartifact.Evidence{CodeRole: wordpress.Digest("fixture writer"),
			ReviewRole: wordpress.Digest("fixture reviewer"), VisualRole: wordpress.Digest("fixture visual QA"),
			CodeReview: wordpress.Digest("fixture code review"), VisualReview: wordpress.Digest("fixture visual result"),
			StaticCheck: aggregate.StaticProof, NativeVersion: aggregate.WordPressVersion, BatchEvidence: proof}}
	frameHashes := make(map[string]map[int]string, count)
	for _, frame := range aggregate.Frames {
		if frameHashes[frame.Route] == nil {
			frameHashes[frame.Route] = make(map[int]string, 2)
		}
		frameHashes[frame.Route][frame.Width] = frame.SHA
	}
	for _, route := range run.Policy.Routes {
		artifact.Evidence.Checks = append(artifact.Evidence.Checks, themeartifact.Check{Route: route, Source: candidate.TargetHash,
			At1440: frameHashes[route][1440], At412: frameHashes[route][412]})
	}
	policy := themeartifact.Policy{Site: f.site, Theme: run.Policy.Theme, Revision: run.PolicyRevision,
		Routes: run.Policy.Routes, Files: run.Policy.Files}
	signature, err := artifact.Sign(policy, bytes.Repeat([]byte{7}, 32), now)
	if err != nil {
		t.Fatal(err)
	}
	release := SEOTemplateFileRelease{Artifact: artifact, Signed: signature, Payload: wordpress.Digest(artifact),
		Connection: run.Connection, ConnectionRevision: run.ConnectionRevision}
	if err := release.BindClassicBatchBaseline(aggregate, run.Policy.Routes); err != nil {
		t.Fatalf("bind exact original public evidence: %v", err)
	}
	first := run.Policy.Routes[0]
	invalid := release
	invalid.OriginalObserved = maps.Clone(release.OriginalObserved)
	changed := invalid.OriginalObserved[first]
	changed.NoIndex = !changed.NoIndex
	invalid.OriginalObserved[first] = changed
	if err := f.d.AuthorizeSEOTemplateFileRelease(ctx, task.ID, claim.stage.Intent, claim.token, candidate.Hash, invalid); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("authorize altered original indexing evidence: %v", err)
	}
	invalid = release
	invalid.OriginalPublic = map[string]string{first: release.OriginalObserved[first].RenderHash}
	if err := f.d.AuthorizeSEOTemplateFileRelease(ctx, task.ID, claim.stage.Intent, claim.token, candidate.Hash, invalid); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("authorize ambiguous legacy original projection: %v", err)
	}
	if err := f.d.AuthorizeSEOTemplateFileRelease(ctx, task.ID, claim.stage.Intent, claim.token, candidate.Hash, release); err != nil {
		t.Fatalf("authorize complete large proof: %v", err)
	}
	send := func(action string) {
		t.Helper()
		permitted, err := f.d.BeginSEOTemplateDispatch(ctx, task.ID, claim.stage.Intent, claim.token, artifact.ID, action, false)
		if err != nil || !permitted {
			t.Fatalf("authorize %s send: %v", action, err)
		}
	}
	finishDispatch := func(action string) {
		t.Helper()
		if err := f.d.RecordSEOTemplateDispatch(ctx, task.ID, claim.stage.Intent, claim.token, artifact.ID, action, "verified", "isolated_fixture"); err != nil {
			t.Fatalf("verify %s after all approved routes: %v", action, err)
		}
	}
	read := func(action string, receipt themeartifact.Receipt) {
		t.Helper()
		for i, routes := range run.RouteBatches() {
			progress, err := f.d.RecordSEOTemplateReadbackBatch(ctx, task.ID, claim.stage.Intent, claim.token,
				artifact.ID, action, wordpress.Digest(receipt), routes, "verified", "isolated_fixture", "", wordpress.Digest(routes))
			if err != nil || progress.Completed != i+1 || progress.Complete() != (i+1 == total) {
				t.Fatalf("%s readback at batch %d: %+v %v", action, i+1, progress, err)
			}
			if i+1 < total {
				finishHost(claim, true)
				claim = f.claim("template_publish-1")
			}
		}
	}
	send("apply")
	if err := f.d.RecordSEOTemplateDispatch(ctx, task.ID, claim.stage.Intent, claim.token, artifact.ID, "apply", "verified", "isolated_fixture"); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("verified apply before all required readbacks: %v", err)
	}
	receipt := themeartifact.Receipt{Operation: artifact.ID, Source: artifact.Source, Target: artifact.Target, Payload: release.Payload, State: "applied"}
	read("apply", receipt)
	if count == 257 {
		finishDispatch("apply")
	} else {
		// Also exercise the larger shared publication-stage attempt allowance
		// and the independent restore readback cursor on the original operation.
		if err := f.d.RestoreSEOTemplateFileRelease(ctx, task.ID, claim.stage.Intent, claim.token, artifact.ID, receipt); err != nil {
			t.Fatal(err)
		}
		send("restore")
		receipt.State = "restored"
		read("restore", receipt)
		if err := f.d.CompleteSEOTemplateFileRestore(ctx, task.ID, claim.stage.Intent, claim.token, receipt); err != nil {
			t.Fatal(err)
		}
	}
	finishHost(claim, false)
	operations, err := f.d.templateDispatchView(ctx, f.site, id)
	if err != nil || count == 257 && len(operations) != 1 || count == 512 && len(operations) != 2 {
		t.Fatalf("incorrect operation count: %+v %v", operations, err)
	}
	for _, operation := range operations {
		if operation.Attempts != 1 || operation.Operation != artifact.ID ||
			count == 257 && operation.State != "verified" || count == 512 && operation.State != "restored" {
			t.Fatalf("incorrect final dispatch: %+v", operation)
		}
	}
}

func TestSEOTemplateCapacityPreservesLegacySiteAndTaskScope(t *testing.T) {
	directory := SEOTemplateDirectorySettings{AutoImplement: true, Adapters: []string{seoTemplateClassicAdapter},
		ObjectTypes: []string{"classic_php"}, Themes: []string{"fixture"}, Capabilities: []string{"php"},
		ReviewHours: 24, MaxPerHour: 4, FailureBackoffMinutes: 15}
	if !directory.valid() || directory.impactRouteLimit() != 100 {
		t.Fatal("legacy directory policy lost its default")
	}
	directory.MaxImpactRoutes = 12
	if !directory.valid() || directory.impactRouteLimit() != 12 {
		t.Fatal("explicit smaller directory scope was not enforced")
	}
	directory.MaxImpactRoutes = 512
	if directory.valid() {
		t.Fatal("large policy unexpectedly used the legacy evidence window")
	}
	directory.BatchWindowMinutes = 60
	if !directory.valid() || directory.impactRouteLimit() != 512 {
		t.Fatal("valid large policy not recognized")
	}
	paths := make([]string, seoMaxTaskPaths)
	for i := range paths {
		paths[i] = fmt.Sprintf("/page-%02d/", i)
	}
	fixed := SEOTemplateImplementationSettings{Theme: "fixture", Files: []string{"header.php"}, Routes: paths}
	if !fixed.valid(paths) {
		t.Fatal("legacy fixed target lost its 12-route scope")
	}
	fixed.MaxImpactRoutes = 512
	if fixed.valid(paths) {
		t.Fatal("fixed implementation accepted an unfrozen directory capacity")
	}
	impact := SEOTemplateImpactManifest{Routes: make([]SEOTemplateImpactRoute, len(paths))}
	request := SEOTemplateImplementationRequest{Impact: &impact}
	request.EnableBatchedEvidence()
	if request.BatchContract != "" {
		t.Fatal("unbatched workflow switched contract")
	}
}
