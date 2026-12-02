package server

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
)

func imageEditorialFixture(d db.SEOArticleDraft, count int) db.SEOArticleDraft {
	d.Image = db.SEOArticleImage{}
	d.ImagePlanContract = seoimage.PlanVersion
	d.Body = &seoimage.Body{Contract: seoimage.BodyVersion}
	for i, block := range wpReleaseDraftBlocks(d) {
		d.Body.Nodes = append(d.Body.Nodes, seoimage.Node{
			ID: fmt.Sprintf("slot-%d", i+1), Kind: block.Kind, Level: block.Level,
			Inlines: []seoimage.Inline{{Text: block.Text}},
		})
	}
	for i := 0; i < count; i++ {
		d.Images = append(d.Images, seoimage.PlanItem{
			ID: fmt.Sprintf("figure-%d", i+1), Purpose: "Show the evidence in context", AspectRatio: "1:1",
			Usage: "informative", Alt: "Context for the archived evidence", After: "slot-2", Featured: i == 0, Required: true,
		})
	}
	return d
}

func imageEditorialWire(t *testing.T, draft db.SEOArticleDraft) []byte {
	t.Helper()
	raw, err := json.Marshal(draft)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	delete(payload, "image_brief")
	if payload["images"] == nil {
		payload["images"] = json.RawMessage("[]")
	}
	raw, err = json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSEOImageEditorialVersionAndFrozenPolicy(t *testing.T) {
	for _, count := range []int{0, 1, 3} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			input := db.SEOWorkflowInput{SEOTaskDetails: db.SEOTaskDetails{
				Scope: db.SEOTaskScope{Paths: []string{"/new", "/guide"}}},
				Editorial: &db.SEOEditorialInput{Mode: "create", TargetPath: "/new", ImageCount: &count,
					ImagePolicy: &db.SEOImagePolicy{MaxAssets: 3, MaxBodyUses: 3, AllowFeatured: true},
					Sources:     []db.SEOEditorialSource{{ID: "capture"}}},
			}
			input.Definition.ContractVersion = db.SEOImageEditorialContract
			stage := db.SEOClaimedWorkflowStage{SEOWorkflowStage: db.SEOWorkflowStage{Type: "write", Definition: input.Definition}}
			draft := imageEditorialFixture(editorialTestDraft(*input.Editorial, false), count)
			if _, _, err := parseEditorialOutput(string(imageEditorialWire(t, draft)), stage, input); err != nil {
				t.Fatal(err)
			}
			draft.Body.Nodes[1].Inlines[0].Href = "https://elsewhere.example/guide"
			if validEditorialDraft(draft, input) {
				t.Fatal("image editorial contract accepted a link outside its frozen paths")
			}
			draft.Body.Nodes[1].Inlines[0].Href = "/guide"
			if !validEditorialDraft(draft, input) {
				t.Fatal("approved same-site link was rejected")
			}
			if count > 0 {
				input.Editorial.ImagePolicy.Usage = "decorative"
				if validEditorialDraft(draft, input) {
					t.Fatal("an informative asset bypassed a decorative-only policy")
				}
				input.Editorial.ImagePolicy.Usage = "informative"
				if !validEditorialDraft(draft, input) {
					t.Fatal("an asset matching the frozen site usage was rejected")
				}
				draft.Images[0].After = "missing-slot"
				if validEditorialDraft(draft, input) {
					t.Fatal("image placement was accepted outside the approved body")
				}
			}
		})
	}
}
