package db

import (
	"fmt"
	"testing"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func TestSEOTemplateImpactManifestSealsFullRouteScope(t *testing.T) {
	hash := wordpress.Hash([]byte("source fixture"))
	m := SEOTemplateImpactManifest{Site: "fixture-site", Connection: uuid.NewString(), Installation: uuid.NewString(),
		ConnectionRevision: 1, PolicyRevision: 2, Theme: "fixture-theme", ThemeVersion: "1.2.3",
		Adapter: "classic_theme", Kind: "classic_css", ObjectKey: hash, NativeID: "style.css", SourceVersion: hash,
		Coverage: "complete", DirectoryVersion: hash}
	for i := 0; i < seoMaxTaskPaths+1; i++ {
		m.Routes = append(m.Routes, SEOTemplateImpactRoute{Path: fmt.Sprintf("/article-%02d/", i),
			Context: "single", Observation: uuid.NewString(), Relationship: "shared",
			Dependencies: []SEOTemplateImpactDependency{{ID: "style.css", Kind: "classic_css", Version: hash}}})
	}
	m.Seal()
	if !m.Valid() {
		t.Fatal("a waiting manifest must be able to retain the complete oversized route set")
	}
	previous := m.Digest
	m.Routes = m.Routes[:seoMaxTaskPaths]
	if m.Valid() {
		t.Fatal("an edited route set retained its original approval digest")
	}
	m.Seal()
	if !m.Valid() || previous == m.Digest {
		t.Fatal("a different set of routes needs an independent digest")
	}
}

func TestSEOTemplateStyleRemovalDiffersFromInapplicability(t *testing.T) {
	probe := wordpress.TemplateComputedStyle{Selector: ".old", Property: "display", OriginalSelector: ".old", Missing: true}
	missing := wordpress.TemplateComputedStyle{Selector: ".old", Property: "display", Missing: true}
	old := wordpress.TemplateComputedStyle{Selector: ".old", Property: "display", Value: "block"}
	packet := SEOTemplateRenderedPreview{
		StyleBaseline: []SEOTemplateFrameDigest{{Route: "/", Width: 1440, ComputedStyles: []wordpress.TemplateComputedStyle{missing}},
			{Route: "/article/", Width: 1440, ComputedStyles: []wordpress.TemplateComputedStyle{old}}},
		Captures: []SEOTemplateRenderCapture{{Route: "/", Width: 1440, ComputedStyles: []wordpress.TemplateComputedStyle{missing}},
			{Route: "/article/", Width: 1440, ComputedStyles: []wordpress.TemplateComputedStyle{missing}}},
	}
	if err := packet.ResolveRouteStyles([]wordpress.TemplateComputedStyle{probe}); err != nil {
		t.Fatal(err)
	}
	if packet.Captures[0].StyleRequirements[0].Status != templateStyleNotApplicable ||
		packet.Captures[1].StyleRequirements[0].Status != templateStyleAbsent {
		t.Fatal("verified removal was confused with a node that never applied to another route")
	}
}
