package db

import (
	"errors"
	"slices"
	"testing"

	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/google/uuid"
)

func TestSEOImageContinuationUsesDurableGenerationAndReviewHistory(t *testing.T) {
	plan := seoimage.PlanItem{ID: "first", Required: true}
	work := SEOImageWork{Policy: SEOImagePolicy{MaxAttempts: 2}}
	gen := seoImageHistory{SEOImageAttempt: SEOImageAttempt{PlanID: plan.ID, Generation: 1, Attempt: 1, Kind: "generate"}}
	visual := seoImageHistory{SEOImageAttempt: SEOImageAttempt{PlanID: plan.ID, Generation: 1, Attempt: 1, Kind: "visual"}}
	assertNext := func(kind string, gen, attempt int, id string, wantErr error) {
		t.Helper()
		next, err := work.Next(plan)
		if !errors.Is(err, wantErr) || next.Kind != kind || next.Generation != gen || next.Attempt != attempt || next.AssetID != id {
			t.Fatalf("unexpected next image step %+v, %v", next, err)
		}
	}
	assertNext("generate", 1, 1, "", nil)
	// A recorded request without an outcome is loaded as unknown after a crash.
	// A resumed stage must keep its reservation and never invoke a second call.
	gen.Status = "unknown"
	work.history = append(work.history, gen)
	assertNext("", 0, 0, "", ErrSEOImageDeliveryUnknown)
	plan.Required = false
	assertNext("", 0, 0, "", ErrSEOImageDeliveryUnknown)
	plan.Required = true
	gen.Status, gen.SEOImageOutcome.AssetID = "generated", "asset-1"
	work.history[0] = gen
	assertNext("visual", 1, 1, "asset-1", nil)
	visual.Status = "retry"
	work.history = append(work.history, visual)
	assertNext("visual", 1, 2, "asset-1", nil)
	visual.Status = "rejected"
	work.history[1] = visual
	assertNext("generate", 2, 1, "", nil)
	gen.Generation, gen.Status = 2, "rejected"
	work.history = append(work.history, gen)
	assertNext("", 0, 0, "", ErrSEOImageRequired)
	plan.Required = false
	assertNext("", 0, 0, "", nil)
}

func TestSEOImageUnknownAndModelFailureUseFrozenAlternatives(t *testing.T) {
	plan := seoimage.PlanItem{ID: "first", Required: true}
	candidates := []SEOModelCandidate{
		{SEOProfileRef: SEOProfileRef{ProfileID: 1}, Model: "primary"},
		{SEOProfileRef: SEOProfileRef{ProfileID: 2}, Model: "backup"},
		{SEOProfileRef: SEOProfileRef{ProfileID: 3}, Model: "second backup"},
	}
	snapshot := SEOModelSnapshot{Candidates: candidates}
	work := SEOImageWork{Policy: SEOImagePolicy{MaxAttempts: 3, RetryUnknown: true},
		models: map[string]SEOModelSnapshot{SEOImageGenRole: snapshot, SEOVisualQARole: snapshot}}
	generation := seoImageHistory{SEOImageAttempt: SEOImageAttempt{ID: "one", PlanID: plan.ID, Kind: "generate", Generation: 1, Attempt: 1, Model: candidates[0]},
		SEOImageOutcome: SEOImageOutcome{Status: "unknown"}}
	work.history = append(work.history, generation)
	assertNext := func(kind string, gen, attempt int, uncertain bool, refs ...int64) {
		t.Helper()
		step, err := work.Next(plan)
		if err != nil || step.Kind != kind || step.Generation != gen || step.Attempt != attempt || step.afterUnknown != uncertain {
			t.Fatalf("wrong continuation for %+v: %+v, %v", work.history, step, err)
		}
		var ordered []int64
		for _, c := range work.Candidates(plan, step, snapshot) {
			ordered = append(ordered, c.ProfileID)
		}
		if !slices.Equal(ordered, refs) {
			t.Fatalf("frozen model order %v, want %v", ordered, refs)
		}
	}
	assertNext("generate", 2, 1, true, 2, 3, 1)
	gen2 := generation
	gen2.ID, gen2.Generation, gen2.Model, gen2.Status = "two", 2, candidates[1], "retry"
	gen2.Reason, gen2.AlternateOnly = "image_provider_capability_unsupported", true
	work.history = append(work.history, gen2)
	assertNext("generate", 3, 1, false, 3, 1)
	gen3 := gen2
	gen3.ID, gen3.Generation, gen3.Model, gen3.Status = "three", 3, candidates[2], "unknown"
	work.history = append(work.history, gen3)
	if _, err := work.Next(plan); !errors.Is(err, ErrSEOImageDeliveryUnknown) {
		t.Fatalf("uncertain attempts escaped generation limit: %v", err)
	}
	gen3.Status, gen3.SEOImageOutcome.AssetID = "generated", "asset-3"
	work.history[2] = gen3
	review1 := seoImageHistory{SEOImageAttempt: SEOImageAttempt{ID: "review-one", PlanID: plan.ID, Kind: "visual", Generation: 3, Attempt: 1, Model: candidates[0]},
		SEOImageOutcome: SEOImageOutcome{Status: "unknown"}}
	work.history = append(work.history, review1)
	assertNext("visual", 3, 2, true, 2, 3, 1)
}

func TestSEOImageDenialRetainsReasonAndStopsPlan(t *testing.T) {
	plan := seoimage.PlanItem{ID: "locked", Required: true}
	work := SEOImageWork{Policy: SEOImagePolicy{MaxAttempts: 3, RetryUnknown: true}}
	for _, reason := range []string{"image_provider_rejected", "image_provider_invalid_request", "image_visual_budget_exceeded"} {
		work.history = []seoImageHistory{{
			SEOImageAttempt: SEOImageAttempt{PlanID: plan.ID, Kind: "generate", Generation: 1, Attempt: 1},
			SEOImageOutcome: SEOImageOutcome{Status: "denied", Reason: reason},
		}}
		next, err := work.Next(plan)
		if err == nil || err.Error() != reason || next.Kind != "" {
			t.Fatalf("denial %s was retried or lost: %+v %v", reason, next, err)
		}
	}
	plan.Required = false
	next, err := work.Next(plan)
	if err != nil || next.Kind != "" {
		t.Fatalf("optional denial blocked the rest of the article: %+v %v", next, err)
	}
}

func TestSEOImageUnknownReceiptSurvivesLateSettlement(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_image_unknown_receipts")
	claim := f.claim("master")
	ctx := t.Context()
	seed := func(plan string, reserve int64) SEOImageAttempt {
		t.Helper()
		attempt := SEOImageAttempt{ID: uuid.NewString(), SiteID: f.site, TaskID: f.seoID, Revision: 1, PlanID: plan, Kind: "generate", Generation: 1,
			Attempt: 1, ContentHash: seoDigest([]byte("content")), ReservedMicros: reserve}
		if _, err := f.d.ExecContext(ctx, `INSERT INTO seo.image_attempts(id,site_id,task_id,stage_id,proposal_revision,content_hash,
 plan_id,generation,kind,attempt,claim_hash,model,reserved_micros,reserved_tokens)
VALUES($1,$2,$3,$4,1,$5,$6,1,'generate',1,$7,'{}'::jsonb,$8,0)`, attempt.ID, attempt.SiteID, attempt.TaskID, claim.stage.ID,
			attempt.ContentHash, attempt.PlanID, seoDigest([]byte(claim.token)), reserve); err != nil {
			t.Fatal(err)
		}
		return attempt
	}
	seal := func(attempt SEOImageAttempt) error {
		t.Helper()
		tx, err := f.d.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		previous := seoImageHistory{SEOImageAttempt: attempt, SEOImageOutcome: SEOImageOutcome{Status: "unknown"}}
		if err := sealSEOImageUnknown(ctx, tx, previous); err != nil {
			return err
		}
		return tx.Commit()
	}
	crashed := seed("crashed", 4000)
	if err := seal(crashed); err != nil {
		t.Fatal(err)
	}
	if err := f.d.SettleSEOImageAttempt(ctx, crashed, claim.token, SEOImageOutcome{Status: "generated"}, nil, nil); !errors.Is(err, ErrSEOImageProgressChanged) {
		t.Fatalf("a late reply could replace an immutable unknown: %v", err)
	}
	var status string
	var cost int64
	if err := f.d.QueryRowContext(ctx, "SELECT status,charged_micros FROM seo.image_attempt_results WHERE attempt_id=$1", crashed.ID).
		Scan(&status, &cost); err != nil || status != "unknown" || cost != crashed.ReservedMicros {
		t.Fatalf("wrong retained request proof: %s %d %v", status, cost, err)
	}
	settled := seed("settled", 0)
	if err := f.d.SettleSEOImageAttempt(ctx, settled, claim.token, SEOImageOutcome{Status: "denied"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := seal(settled); !errors.Is(err, ErrSEOImageProgressChanged) {
		t.Fatalf("a settled reply could be replaced by a later worker: %v", err)
	}
	spend, err := seoImageSpend(ctx, f.d, f.site, f.seoID)
	if err != nil || spend.UnpricedDay != 1 || spend.TaskMicros != 4000 {
		t.Fatalf("attempt fee and unpriced marker were lost: %+v %v", spend, err)
	}
}

func TestSEOImageProfileCapabilitiesAreFrozenAndBoundByRole(t *testing.T) {
	d := seoModelTestDB(t, scratchDSN(t, "seo_image_profile"))
	ctx := t.Context()
	generator := LLMProfile{Name: "image config", Format: "openai", Model: "fixture-image", APIKey: "fixture-image-secret",
		ImageGeneration: true, PriceImageMicros: 4000}
	imageID, err := d.SaveProfile(&generator)
	if err != nil {
		t.Fatal(err)
	}
	generator.ID = imageID
	if err := d.SetActiveProfile(imageID); !errors.Is(err, ErrLLMProfileImageCapability) {
		t.Fatalf("generation-only profile entered active text pool: %v", err)
	}
	visionID, err := d.SaveProfile(&LLMProfile{Name: "vision config", Format: "openai", Model: "fixture-vision", APIKey: "fixture-vision-secret", VisionInput: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: SEOPlanningRole, PrimaryProfileID: imageID}); !errors.Is(err, ErrSEOModelBindingInvalid) {
		t.Fatalf("generation-only profile bound to planner: %v", err)
	}
	if _, err := d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: SEOVisualQARole, PrimaryProfileID: imageID}); !errors.Is(err, ErrSEOModelBindingInvalid) {
		t.Fatalf("generation-only profile bound to vision: %v", err)
	}
	if _, err := d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: SEOImageGenRole, PrimaryProfileID: imageID}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: SEOVisualQARole, PrimaryProfileID: visionID}); err != nil {
		t.Fatal(err)
	}
	budget := SEOModelBudget{TaskTokens: 16000, StageTokens: 12000, MaxOutputTokens: 512, TimeoutSeconds: 90}
	frozen, err := d.FreezeSEOModelBinding(ctx, SEOImageGenRole, budget)
	if err != nil || len(frozen.Candidates) != 1 || !frozen.Candidates[0].ImageGeneration || frozen.Candidates[0].Price.ImageMicros != 4000 {
		t.Fatalf("image capabilities were not frozen: %+v %v", frozen, err)
	}
	generator.APIKey = ""
	generator.PriceImageMicros = 9000
	if _, err := d.SaveProfile(&generator); err != nil {
		t.Fatal(err)
	}
	old, err := d.ResolveSEOProfile(ctx, frozen.Candidates[0].SEOProfileRef)
	if err != nil || old.PriceImageMicros != 4000 || old.APIKey != "fixture-image-secret" || !old.PoolExclude {
		t.Fatalf("the old priced image profile revision changed: %v", err)
	}
	if err := d.RevokeSEOProfile(ctx, imageID); err != nil {
		t.Fatal(err)
	}
	if err := requireSEOImageProfile(ctx, d, frozen.Candidates[0].SEOProfileRef); !errors.Is(err, ErrSEOModelUnavailable) {
		t.Fatalf("revoked generated asset Profile retained publish authority: %v", err)
	}
}
