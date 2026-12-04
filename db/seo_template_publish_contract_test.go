package db

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/google/uuid"
)

func classicBatchBaselineFixture() (SEOTemplateFileRelease, SEOTemplatePreviewProof, []string) {
	change := themeartifact.Change{Path: "style.css", Before: wordpress.Digest("previous.css")}
	coverage := &templateproof.Coverage{
		Contract: templateproof.Contract, Candidate: wordpress.Digest("reviewed candidate"),
		ImpactManifest: wordpress.Digest("complete manifest"), ValidUntilMS: time.Now().Add(time.Minute).UnixMilli(),
	}
	before := wordpress.TemplateComputedStyle{Selector: ".before", Property: "color", Value: "rgb(0, 0, 0)"}
	after := wordpress.TemplateComputedStyle{Selector: ".after", Property: "color", Value: "rgb(255, 0, 0)"}
	proof := SEOTemplatePreviewProof{Candidate: coverage.Candidate, ImpactManifest: coverage.ImpactManifest,
		Target: wordpress.Digest("target theme"), WordPressVersion: "7.1.5", StaticProof: wordpress.Digest("static"),
		OriginalPublic: make(map[string]SEONativeTemplatePublicProof), StyleProbes: []wordpress.TemplateComputedStyle{after},
		OriginalStyles: make(map[string][]wordpress.TemplateStylesheetProof)}
	artifact := themeartifact.Artifact{Adapter: themeartifact.ClassicBatchedAdapter, Target: proof.Target,
		TemplateEvidence: proof.ImpactManifest, Changes: []themeartifact.Change{change},
		Evidence: themeartifact.Evidence{StaticCheck: proof.StaticProof, NativeVersion: proof.WordPressVersion, BatchEvidence: coverage}}
	var routes []string
	for i := range 13 {
		route := fmt.Sprintf("/classic-page-%02d/", i)
		routes = append(routes, route)
		proof.OriginalPublic[route] = SEONativeTemplatePublicProof{
			RenderHash: wordpress.Digest(route), BodyHash: wordpress.Digest(i), NoIndex: i == 0}
		proof.OriginalStyles[route] = []wordpress.TemplateStylesheetProof{{Path: change.Path, Hash: change.Before}}
		source := wordpress.Digest("route source")
		check := themeartifact.Check{Route: route, Source: source}
		for _, width := range []int{1440, 412} {
			frame := SEOTemplateFrameDigest{Route: route, Width: width, TemplateHash: source, SHA: wordpress.Digest(fmt.Sprintf("%s%d", route, width)),
				ComputedStyles: []wordpress.TemplateComputedStyle{after}, StyleRequirements: []SEOTemplateStyleRequirement{{
					Selector: after.Selector, Property: after.Property, Status: templateStylePresent, Before: before,
				}}}
			proof.Frames = append(proof.Frames, frame)
			proof.OriginalComputed = append(proof.OriginalComputed, SEOTemplateFrameDigest{Route: route, Width: width,
				ComputedStyles: []wordpress.TemplateComputedStyle{{Selector: after.Selector, Property: after.Property, Missing: true}, before}})
			if width == 1440 {
				check.At1440 = frame.SHA
			} else {
				check.At412 = frame.SHA
			}
		}
		artifact.Evidence.Checks = append(artifact.Evidence.Checks, check)
	}
	for batch := range slices.Chunk(routes, templateproof.BatchSize) {
		coverage.Batches = append(coverage.Batches, templateproof.Batch{Number: len(coverage.Batches) + 1, Routes: batch,
			Hash: wordpress.Digest(batch), VisualQA: uuid.NewString()})
	}
	return SEOTemplateFileRelease{Artifact: artifact}, proof, routes
}

func TestClassicBatchBaselineBindsExactCandidateAndOriginalEvidence(t *testing.T) {
	expected, proof, routes := classicBatchBaselineFixture()
	if err := expected.BindClassicBatchBaseline(proof, routes); err != nil {
		t.Fatalf("bind exact original evidence: %v", err)
	}
	if expected.OriginalPublic != nil || len(expected.OriginalObserved) != len(routes) ||
		len(expected.OriginalComputed[routes[0]]) != 2 {
		t.Fatal("typed baseline did not contain complete route and viewport coverage")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*SEOTemplateFileRelease, *SEOTemplatePreviewProof)
	}{
		{"different candidate", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) {
			p.Candidate = wordpress.Digest("other candidate")
		}},
		{"different impact", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) {
			p.ImpactManifest = wordpress.Digest("other impact")
		}},
		{"different target", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) {
			p.Target = wordpress.Digest("other target")
		}},
		{"missing original route", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) { delete(p.OriginalPublic, routes[0]) }},
		{"different original route", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) {
			p.OriginalPublic["/out-of-scope/"] = p.OriginalPublic[routes[0]]
			delete(p.OriginalPublic, routes[0])
		}},
		{"missing original mobile capture", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) {
			p.OriginalComputed = p.OriginalComputed[:len(p.OriginalComputed)-1]
		}},
		{"duplicate original viewport", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) {
			p.OriginalComputed[1].Width = p.OriginalComputed[0].Width
		}},
		{"different original style value", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) {
			p.OriginalComputed[0].ComputedStyles[1].Value = "rgb(120, 0, 0)"
		}},
		{"different original stylesheet", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) {
			p.OriginalStyles[routes[0]][0].Hash = wordpress.Digest("changed CSS")
		}},
		{"missing candidate mobile capture", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) {
			p.Frames = p.Frames[:len(p.Frames)-1]
		}},
		{"missing candidate computed evidence", func(_ *SEOTemplateFileRelease, p *SEOTemplatePreviewProof) {
			p.Frames[0].ComputedStyles, p.Frames[0].StyleRequirements = nil, nil
		}},
		{"different signed route source", func(o *SEOTemplateFileRelease, _ *SEOTemplatePreviewProof) {
			o.Artifact.Evidence.Checks[0].Source = wordpress.Digest("other template file")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op, proof, _ := classicBatchBaselineFixture()
			tc.mutate(&op, &proof)
			if err := op.BindClassicBatchBaseline(proof, routes); !errors.Is(err, ErrSEOReleaseAuthority) {
				t.Fatalf("incomplete or unbound evidence was accepted: %v", err)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		mutate func(*SEONativeTemplatePublicProof)
	}{
		{"render", func(p *SEONativeTemplatePublicProof) { p.RenderHash = wordpress.Digest("foreign render") }},
		{"body", func(p *SEONativeTemplatePublicProof) { p.BodyHash = wordpress.Digest("foreign body") }},
		{"indexing", func(p *SEONativeTemplatePublicProof) { p.NoIndex = !p.NoIndex }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := expected
			op.OriginalObserved = maps.Clone(expected.OriginalObserved)
			observed := op.OriginalObserved[routes[0]]
			tc.mutate(&observed)
			op.OriginalObserved[routes[0]] = observed
			if op.sameClassicBatchBaseline(expected) {
				t.Fatal("submitted original differed from frozen public proof")
			}
		})
	}
}

func TestClassicBatchBaselineReadsHistoricalReservation(t *testing.T) {
	op, proof, routes := classicBatchBaselineFixture()
	if err := op.BindClassicBatchBaseline(proof, routes); err != nil {
		t.Fatal(err)
	}
	newRecord := op
	op.OriginalPublic = make(map[string]string, len(routes))
	for route, original := range op.OriginalObserved {
		op.OriginalPublic[route] = original.RenderHash
	}
	op.OriginalObserved = nil
	historical := op
	if err := op.RestoreClassicBatchBaseline(proof, routes); err != nil || !op.sameClassicBatchBaseline(newRecord) {
		t.Fatalf("historical release could not reuse the original typed archive: %v", err)
	}
	mixed := historical
	mixed.OriginalObserved = maps.Clone(newRecord.OriginalObserved)
	original := mixed.OriginalObserved[routes[0]]
	original.BodyHash = ""
	mixed.OriginalObserved[routes[0]] = original
	if err := mixed.RestoreClassicBatchBaseline(proof, routes); err != nil || !mixed.sameClassicBatchBaseline(newRecord) {
		t.Fatalf("historical render digests did not bind to the full original archive: %v", err)
	}
	historical.OriginalPublic[routes[0]] = wordpress.Digest("wrong render")
	if err := historical.RestoreClassicBatchBaseline(proof, routes); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("mismatched historical evidence was accepted: %v", err)
	}
	legacySingle := SEOTemplateFileRelease{OriginalPublic: maps.Clone(historical.OriginalPublic)}
	if err := legacySingle.RestoreClassicBatchBaseline(SEOTemplatePreviewProof{}, routes[:1]); err != nil || legacySingle.OriginalObserved != nil {
		t.Fatalf("unbatched release no longer uses its original contract: %v", err)
	}
}
