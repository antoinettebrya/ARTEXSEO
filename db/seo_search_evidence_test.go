package db

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/searchsync"
)

func TestFrozenSearchWindowsUsesExactFinalizedURLTotals(t *testing.T) {
	const target = "https://monitor.example/guides/active/"
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	type version struct {
		searchsync.GSCResult
		Property string `json:"property"`
	}
	newArchive := func() (SEOSearchArchive, version) {
		v := version{GSCResult: searchsync.GSCResult{Complete: true, URLAggregation: "byPage", QueryAggregation: "byPage_reported_queries"},
			Property: "sc-domain:monitor.example"}
		for i := range 7 {
			day := start.AddDate(0, 0, i).Format(time.DateOnly)
			v.Coverage = append(v.Coverage, searchsync.GSCDay{Day: day, State: searchsync.GSCFinal})
			v.URLRows = append(v.URLRows, searchsync.GSCRow{Day: day, Page: target,
				Impressions: 10 * int64(i+1), Clicks: int64(i + 1), Position: float64(i + 2)})
			v.QueryRows = append(v.QueryRows, searchsync.GSCRow{Day: day, Page: target, Query: "reported query",
				Impressions: 1, Clicks: 0, Position: 30})
		}
		v.URLRows = append(v.URLRows, searchsync.GSCRow{Day: v.Coverage[1].Day,
			Page: "https://monitor.example/guides/another/", Impressions: 999, Clicks: 99, Position: 1})
		archive := SEOSearchArchive{SEOSearchItem: SEOSearchItem{Source: "gsc", Kind: "search_analytics", Revision: 2,
			Origin: "https://monitor.example", Paths: []string{"/guides/active/"},
			StartDate: start.Format(time.DateOnly), EndDate: start.AddDate(0, 0, 6).Format(time.DateOnly)},
			VersionID: "exact-finalized-archive", Status: "ready", CapturedAt: &now}
		return archive, v
	}
	check := func(t *testing.T, a SEOSearchArchive, v version, want bool) {
		t.Helper()
		var err error
		a.Version, err = json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		windows := FrozenSearchWindows([]SEOSearchArchive{a}, target)
		if !want {
			if len(windows) != 0 {
				t.Fatalf("ineligible evidence yielded a comparison window: %+v", windows)
			}
			return
		}
		if len(windows) != 1 {
			t.Fatalf("missing finalized window: %+v", windows)
		}
		w := windows[0]
		if w.ID != a.VersionID || w.Property != v.Property || w.From != a.StartDate || w.Through != a.EndDate ||
			w.Impressions != 280 || w.Clicks != 28 || w.Position != 6 || !w.Captured.Equal(now) {
			t.Fatalf("comparison did not use exact URL totals and evidence identity: %+v", w)
		}
	}
	t.Run("provider URL totals and impression-weighted position", func(t *testing.T) {
		a, v := newArchive()
		check(t, a, v, true)
	})
	for _, tc := range []struct {
		name   string
		change func(*SEOSearchArchive, *version)
	}{
		{"missing target day", func(_ *SEOSearchArchive, v *version) { v.URLRows = slices.Delete(v.URLRows, 3, 4) }},
		{"queries cannot substitute for page totals", func(_ *SEOSearchArchive, v *version) { v.URLRows = nil }},
		{"additional target row on the same day", func(_ *SEOSearchArchive, v *version) { v.URLRows = append(v.URLRows, v.URLRows[3]) }},
		{"property aggregation", func(_ *SEOSearchArchive, v *version) { v.URLAggregation = "byProperty" }},
		{"unfinished archive", func(_ *SEOSearchArchive, v *version) { v.Complete = false }},
		{"incomplete coverage marker", func(_ *SEOSearchArchive, v *version) { v.Coverage[6].State = searchsync.GSCIncomplete }},
		{"empty coverage cannot supply a target total", func(_ *SEOSearchArchive, v *version) { v.Coverage[6].State = searchsync.GSCEmpty }},
		{"duplicate coverage day", func(_ *SEOSearchArchive, v *version) { v.Coverage[3].Day = v.Coverage[0].Day }},
		{"incomplete provider cutoff", func(_ *SEOSearchArchive, v *version) { v.FirstIncompleteDate = v.Coverage[6].Day }},
		{"no selected archive version", func(a *SEOSearchArchive, _ *version) { a.VersionID = "" }},
		{"missing property", func(_ *SEOSearchArchive, v *version) { v.Property = "" }},
		{"window not an exact seven days", func(a *SEOSearchArchive, _ *version) { a.EndDate = start.AddDate(0, 0, 7).Format(time.DateOnly) }},
		{"provider returned a valid empty archive", func(a *SEOSearchArchive, _ *version) { a.Status = "empty" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, v := newArchive()
			tc.change(&a, &v)
			check(t, a, v, false)
		})
	}
}

func TestSEOSearchToolsKeepMarketEvidenceSeparateFromNewURL(t *testing.T) {
	const origin = "https://monitor.example"
	const query = "电子设备指南"
	market := SEOSearchArchive{SEOSearchItem: SEOSearchItem{Source: "market", Kind: "keyword_metrics"},
		VersionID: "market-1", Status: "ready", Version: json.RawMessage(`{"keywords":[{"keyword":"电子设备指南","search_volume":120}]}`)}
	olderPage := SEOSearchArchive{SEOSearchItem: SEOSearchItem{Source: "gsc", Kind: "search_analytics"},
		VersionID: "gsc-1", Status: "ready", Version: json.RawMessage(`{"query_rows":[{"page":"https://monitor.example/old/","query":"电子设备指南"}]}`)}
	scope := SEOTaskScope{Origin: origin, Paths: []string{"/new/"}}
	reads := SEOSearchToolReads([]SEOSearchArchive{market, olderPage}, scope)
	if len(reads["gsc"]) != 0 || len(reads["market"]) != 0 {
		t.Fatalf("an existing page's GSC relationship was attributed to a new URL: %+v", reads)
	}
	scope.Paths = append(scope.Paths, "/old/")
	reads = SEOSearchToolReads([]SEOSearchArchive{market, olderPage}, scope)
	if len(reads["gsc"]) != 1 || len(reads["market"]) != 1 {
		t.Fatalf("the real keyword and page relationship was not preserved: %+v", reads)
	}
	pages, _ := reads["market"][0]["pages"].([]string)
	if reads["market"][0]["keyword"] != query || !slices.Equal(pages, []string{origin + "/old/"}) {
		t.Fatalf("projected market evidence lost the exact existing page: %+v", reads)
	}
}
