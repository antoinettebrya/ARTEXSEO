package db

import (
	"errors"
	"testing"

	"github.com/Autumn-27/artex/internal/seoimage"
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
