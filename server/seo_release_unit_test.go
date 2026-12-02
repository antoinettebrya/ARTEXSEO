package server

import (
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestSEOReleaseRendersAuditedFields(t *testing.T) {
	fields, err := wpReleaseFields(db.SEOArticleDraft{Sections: []db.SEOArticleSection{
		{Level: 2, Heading: "Test <script>", Paragraphs: []string{"A & B [gallery]"}},
	}, FAQ: []db.SEOArticleFAQ{{Question: "Question?", Answer: "Answer."}}}, "publish", "Approved title")
	if err != nil || !strings.Contains(fields.Content, "Test &lt;script&gt;") ||
		!strings.Contains(fields.Content, "A &amp; B &#91;gallery&#93;") || !strings.Contains(fields.Content, "<h3") {
		t.Fatalf("unexpected controlled blocks: %+v, %v", fields, err)
	}
	original := wpReleaseCapturedSource(fields)
	if original == nil || !wpReleaseOriginal(original, fields) {
		t.Fatal("verified blocks did not round-trip")
	}
	fields.Content += "\n<!-- wp:shortcode -->[shortcode]<!-- /wp:shortcode -->"
	if wpReleaseCapturedSource(fields) != nil || wpReleaseOriginal(original, fields) {
		t.Fatal("out-of-contract content was accepted")
	}
}

func TestSEOReleaseReplansOnlyFromComparableSearchWindows(t *testing.T) {
	prior := db.SEOReleaseSearchWindow{Property: "https://example.test/", From: "2026-11-01", Through: "2026-11-07", Impressions: 500, Clicks: 50}
	recent := db.SEOReleaseSearchWindow{Property: prior.Property, From: "2026-11-08", Through: "2026-11-14", Impressions: 310, Clicks: 33}
	tests := []struct {
		name  string
		items []db.SEOReleaseSearchWindow
		want  bool
	}{
		{"sustained", []db.SEOReleaseSearchWindow{recent, prior}, true},
		{"no previous window", []db.SEOReleaseSearchWindow{recent}, false},
		{"overlapping", []db.SEOReleaseSearchWindow{recent, recent}, false},
		{"short fluctuation", []db.SEOReleaseSearchWindow{{Property: prior.Property, From: "2026-11-08", Through: "2026-11-08"}, prior}, false},
		{"different property", []db.SEOReleaseSearchWindow{recent, {Property: "https://second.test/", From: prior.From, Through: prior.Through, Impressions: 900, Clicks: 100}}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sustainedSEODecline(tc.items); got != tc.want {
				t.Fatalf("replan=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestSEOReleaseDisabledByDefault(t *testing.T) {
	t.Setenv("ARTEX_SEO_WORDPRESS_RELEASE_PILOT", "")
	c := db.SEOBridgeConnection{Site: "fixture", ID: "2c976f6b-8245-4a79-9ad7-858ac13e9529", Remote: "f16d69c3-b993-4b26-a149-e592874b87e6",
		Version2: true, ProfileHash: wordpress.Hash([]byte("fixture profile")), Status: "verified", Revision: 1}
	if currentWPReleasePilot().matches(c) {
		t.Fatal("site policy could arm WordPress writes without a reviewed pilot grant")
	}
}
