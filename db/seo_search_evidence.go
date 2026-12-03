package db

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/searchsync"
	"github.com/Autumn-27/artex/internal/wordpress"
)

type SEOSearchSummary struct {
	Source   string          `json:"source"`
	Kind     string          `json:"kind"`
	Revision int             `json:"connection_revision"`
	ID       string          `json:"version_id,omitempty"`
	Status   string          `json:"status"`
	Reason   string          `json:"reason,omitempty"`
	Captured *time.Time      `json:"captured_at,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
}

func SummarizeSEOSearchEvidence(evidence []SEOSearchArchive, scope SEOTaskScope, budget int) []SEOSearchSummary {
	var out []SEOSearchSummary
	for _, item := range evidence {
		about := SEOSearchSummary{Source: item.Source, Kind: item.Kind, Revision: item.Revision, ID: item.VersionID,
			Status: item.Status, Reason: item.Reason, Captured: item.CapturedAt}
		if item.VersionID != "" {
			var data any
			switch item.Source {
			case "gsc":
				var g searchsync.GSCResult
				if json.Unmarshal(item.Version, &g) == nil {
					data = map[string]any{"requested_start": item.StartDate, "requested_end": item.EndDate,
						"url_aggregation": g.URLAggregation, "query_aggregation": g.QueryAggregation, "complete": g.Complete,
						"query_rows": scopedSearchQueries(g.QueryRows, scope, 5)}
				}
			case "market":
				var m searchsync.MarketResult
				if json.Unmarshal(item.Version, &m) == nil {
					type competitor struct {
						Domain string `json:"domain"`
						Title  string `json:"title"`
					}
					var serp []competitor
					for _, x := range m.SERP[:min(len(m.SERP), 3)] {
						serp = append(serp, competitor{x.Domain, searchExcerpt(x.Title, 100)})
					}
					data = map[string]any{"market": m.Scope, "aggregation_device": m.AggregationDevice,
						"terms": item.Terms, "result_types": m.SERPCounts, "organic": serp,
						"keywords": m.Keywords[:min(len(m.Keywords), 6)], "missing_keywords": m.MissingKeywords}
				}
			case "pages":
				var p wordpress.PublicPage
				if len(item.Paths) == 1 && slices.Contains(scope.Paths, item.Paths[0]) && json.Unmarshal(item.Version, &p) == nil {
					data = map[string]any{"path": item.Paths[0], "http_status": p.Status, "title": searchExcerpt(p.Title, 120),
						"canonical": p.Canonical, "noindex": p.NoIndex}
				}
			}
			if data != nil {
				about.Data, _ = json.Marshal(data)
			}
		}
		cost := 240 + len(about.Data)
		if cost <= budget {
			out = append(out, about)
			budget -= cost
		}
	}
	return out
}

func searchExcerpt(value string, maxRunes int) string {
	runes := []rune(value)
	return string(runes[:min(len(runes), maxRunes)])
}

func scopedSearchQueries(rows []searchsync.GSCRow, scope SEOTaskScope, limit int) []searchsync.GSCRow {
	out := make([]searchsync.GSCRow, 0, min(limit, len(rows)))
	for _, item := range rows {
		if len(out) >= limit {
			break
		}
		if slices.ContainsFunc(scope.Paths, func(path string) bool { return item.Page == scope.Origin+path }) && item.Query != "" {
			out = append(out, item)
		}
	}
	return out
}

// FrozenSearchWindows compares only finalized URL totals from the exact
// selected archives. A missing page/day never contributes a synthetic zero.
func FrozenSearchWindows(archives []SEOSearchArchive, target string) []SEOReleaseSearchWindow {
	var out []SEOReleaseSearchWindow
	for _, archive := range archives {
		if archive.Source != "gsc" || archive.Status != "ready" || archive.CapturedAt == nil || archive.VersionID == "" {
			continue
		}
		var data struct {
			searchsync.GSCResult
			Property string `json:"property"`
		}
		if json.Unmarshal(archive.Version, &data) != nil || data.Property == "" || !data.Complete ||
			data.URLAggregation != "byPage" || !closedSearchCoverage(data.GSCResult, archive.StartDate, archive.EndDate) {
			continue
		}
		w := SEOReleaseSearchWindow{ID: archive.VersionID, Property: data.Property, From: archive.StartDate, Through: archive.EndDate, Captured: *archive.CapturedAt}
		covered := map[string]bool{}
		for _, day := range data.Coverage {
			covered[day.Day] = true
		}
		days := map[string]bool{}
		invalid := false
		for _, row := range data.URLRows {
			if row.Page != target {
				continue
			}
			if !covered[row.Day] || days[row.Day] || row.Query != "" || row.Clicks < 0 ||
				row.Impressions < row.Clicks || row.Position < 1 {
				invalid = true
				break
			}
			days[row.Day] = true
			w.Impressions += row.Impressions
			w.Clicks += row.Clicks
			w.Position += row.Position * float64(row.Impressions)
		}
		if len(days) == 7 && w.Impressions > 0 && !invalid {
			w.Position /= float64(w.Impressions)
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b SEOReleaseSearchWindow) int { return strings.Compare(b.Through, a.Through) })
	return out
}

func closedSearchCoverage(data searchsync.GSCResult, from, through string) bool {
	day, err := time.Parse(time.DateOnly, from)
	if err != nil || day.AddDate(0, 0, 6).Format(time.DateOnly) != through || len(data.Coverage) != 7 ||
		data.FirstIncompleteDate != "" && data.FirstIncompleteDate <= through {
		return false
	}
	known := map[string]bool{}
	for _, row := range data.Coverage {
		if row.State != searchsync.GSCFinal || row.Day < from || row.Day > through || known[row.Day] {
			return false
		}
		known[row.Day] = true
	}
	for offset := 0; offset < 7; offset++ {
		if !known[day.AddDate(0, 0, offset).Format(time.DateOnly)] {
			return false
		}
	}
	return true
}

// SEOSearchToolReads projects the selected data for the existing specialist
// tools. Market records only acquire pages through an actual GSC association.
func SEOSearchToolReads(archives []SEOSearchArchive, scope SEOTaskScope) map[string][]map[string]any {
	out := map[string][]map[string]any{}
	relations := map[string][]string{}
	for _, archive := range archives {
		if archive.Source == "gsc" {
			if _, ok := out["gsc"]; !ok {
				out["gsc"] = []map[string]any{}
			}
			var g searchsync.GSCResult
			if archive.Status != "ready" || archive.VersionID == "" || json.Unmarshal(archive.Version, &g) != nil {
				continue
			}
			for _, row := range scopedSearchQueries(g.QueryRows, scope, 12) {
				key := strings.ToLower(strings.TrimSpace(row.Query))
				if !slices.Contains(relations[key], row.Page) {
					relations[key] = append(relations[key], row.Page)
				}
				out["gsc"] = append(out["gsc"], map[string]any{"page": row.Page, "query": row.Query, "day": row.Day,
					"start_date": archive.StartDate, "end_date": archive.EndDate, "clicks": row.Clicks, "impressions": row.Impressions,
					"position": row.Position, "version_id": archive.VersionID, "captured_at": archive.CapturedAt,
					"aggregation": g.QueryAggregation})
			}
		}
	}
	for _, archive := range archives {
		switch archive.Source {
		case "pages":
			if _, ok := out["pages"]; !ok {
				out["pages"] = []map[string]any{}
			}
			var p wordpress.PublicPage
			if len(archive.Paths) != 1 || !slices.Contains(scope.Paths, archive.Paths[0]) || archive.VersionID == "" ||
				json.Unmarshal(archive.Version, &p) != nil {
				continue
			}
			canonical := "absent"
			if p.Canonical == p.URL {
				canonical = "self"
			} else if p.Canonical != "" {
				canonical = "different"
			}
			out["pages"] = append(out["pages"], map[string]any{"path": archive.Paths[0], "http_status": p.Status,
				"version_id": archive.VersionID, "captured_at": archive.CapturedAt, "title": searchExcerpt(p.Title, 100),
				"canonical_state": canonical, "robots": searchExcerpt(p.Robots, 60)})
		case "market":
			if _, ok := out["market"]; !ok {
				out["market"], out["serp"] = []map[string]any{}, []map[string]any{}
			}
			var m searchsync.MarketResult
			if archive.Status != "ready" || archive.VersionID == "" || json.Unmarshal(archive.Version, &m) != nil {
				continue
			}
			for _, keyword := range m.Keywords {
				pages := relations[strings.ToLower(strings.TrimSpace(keyword.Keyword))]
				if len(pages) > 0 {
					out["market"] = append(out["market"], map[string]any{"keyword": keyword.Keyword, "pages": pages,
						"search_volume": keyword.SearchVolume, "version_id": archive.VersionID, "observed_at": archive.CapturedAt,
						"language": m.Scope.LanguageCode})
				}
			}
			if archive.Kind == "serp" && len(archive.Terms) == 1 {
				query := archive.Terms[0]
				pages := relations[strings.ToLower(strings.TrimSpace(query))]
				if len(pages) > 0 {
					out["serp"] = append(out["serp"], map[string]any{"query": query, "pages": pages,
						"result_types": m.SERPCounts, "version_id": archive.VersionID, "observed_at": archive.CapturedAt,
						"language": m.Scope.LanguageCode, "device": m.Scope.Device})
				}
			}
		}
	}
	return out
}
