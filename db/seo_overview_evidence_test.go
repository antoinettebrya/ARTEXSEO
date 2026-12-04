package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/searchsync"
	"github.com/google/uuid"
)

func TestSEOOverviewEvidenceKeepsReportsScopedAndDistinct(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_overview_evidence")
	ctx := t.Context()
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -4)
	first, second, empty, incomplete := day.Format(time.DateOnly), day.AddDate(0, 0, 1).Format(time.DateOnly),
		day.AddDate(0, 0, 2).Format(time.DateOnly), day.AddDate(0, 0, 3).Format(time.DateOnly)
	const origin, property = "https://workflow.example", "sc-domain:workflow.example"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.d.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	encode := func(value any) []byte {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	owner := uuid.NewString()
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES($1,'overview-owner','$argon2id$v=19$fixture',now())`, owner)
	exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at) VALUES($1,$2,'site_owner',now(),now())`, f.site, owner)
	exec(`INSERT INTO seo.search_source_versions(site_id,source,revision,owner_id,membership_revision,enabled,interval_hours,settings,credential)
VALUES($1,'gsc',1,$2,1,true,24,$3,'fixture'),($1,'market',1,$2,1,true,24,'{}','fixture')`, f.site, owner, encode(map[string]string{"property": property}))
	exec(`INSERT INTO seo.search_sync_plans(site_id,task_id,standalone,plan) VALUES($1,$2,true,'[]')`, f.site, f.seoID)
	const sibling, siblingOrigin, siblingProperty = "overview-sibling", "https://sibling.example", "sc-domain:sibling.example"
	if _, err := f.d.RegisterSEOSite(ctx, SEOSite{ID: sibling, Name: "Sibling", Origin: siblingOrigin, Pages: []string{"/"}}); err != nil {
		t.Fatal(err)
	}
	siblingSEO, siblingTask, err := f.d.CreateSEOSharedTask(ctx, SEOTaskRequest{SiteID: sibling, Goal: "Sibling fixture", Kind: SEOWorkflowKind}, "overview-sibling")
	if err != nil || siblingTask == nil {
		t.Fatalf("admit sibling task: %v", err)
	}
	exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at) VALUES($1,$2,'site_owner',now(),now())`, sibling, owner)
	exec(`INSERT INTO seo.search_source_versions(site_id,source,revision,owner_id,membership_revision,enabled,interval_hours,settings,credential)
VALUES($1,'gsc',1,$2,1,true,24,$3,'fixture')`, sibling, owner, encode(map[string]string{"property": siblingProperty}))
	var sequence int
	archive := func(site, task, source, kind, status string, request, data any) {
		t.Helper()
		sequence++
		capture := time.Now().UTC().Add(time.Duration(sequence) * time.Millisecond)
		id := uuid.NewString()
		exec(`INSERT INTO seo.search_sync_attempts(id,site_id,task_id,source,revision,kind,fingerprint,claim_hash,requested,state,started_at)
VALUES($1::uuid,$2,$3,$4,1,$5,$1::uuid::text,'fixture',$6,$7,$8)`, id, site, task, source, kind, encode(request), status, capture)
		exec(`INSERT INTO seo.search_archive_versions(id,site_id,source,revision,kind,fingerprint,status,requested,version,captured_at)
VALUES($1::uuid,$2,$3,1,$4,$1::uuid::text,$5,$6,$7,$8)`, id, site, source, kind, status, encode(request), encode(data), capture)
	}
	gsc := func(date, state string, paths []string, rows ...searchsync.GSCRow) {
		t.Helper()
		status := "ready"
		if state == searchsync.GSCEmpty {
			status = "empty"
		}
		archive(f.site, f.seoID, "gsc", "search_analytics", status, SEOSearchItem{Origin: origin, StartDate: date, EndDate: date, Paths: paths}, struct {
			searchsync.GSCResult
			Property string `json:"property"`
		}{searchsync.GSCResult{
			URLAggregation: "byPage", Complete: state != searchsync.GSCIncomplete,
			Coverage: []searchsync.GSCDay{{Day: date, State: state}}, URLRows: rows,
			QueryRows: []searchsync.GSCRow{{Day: date, Page: origin + "/", Query: "never sum", Clicks: 500, Impressions: 800}},
		}, property})
	}
	row := func(date, path string, clicks, impressions int64) searchsync.GSCRow {
		return searchsync.GSCRow{Day: date, Page: origin + path, Clicks: clicks, Impressions: impressions}
	}
	gsc(first, searchsync.GSCFinal, []string{"/", "/news"}, row(first, "/", 4, 40), row(first, "/news", 7, 70))
	gsc(first, searchsync.GSCFinal, []string{"/news"}, row(first, "/news", 9, 90))
	gsc(first, searchsync.GSCEmpty, []string{"/"})
	gsc(second, searchsync.GSCFinal, nil, row(second, "/", 1, 10))
	gsc(second, searchsync.GSCFinal, nil, row(second, "/", 3, 30))
	gsc(second, searchsync.GSCFinal, []string{"/"}, row(second, "/", 22, 220))
	gsc(empty, searchsync.GSCEmpty, nil)
	gsc(incomplete, searchsync.GSCIncomplete, nil, row(incomplete, "/", 18, 180))
	archive(sibling, siblingSEO, "gsc", "search_analytics", "ready", SEOSearchItem{Origin: siblingOrigin, StartDate: first, EndDate: first}, struct {
		searchsync.GSCResult
		Property string `json:"property"`
	}{searchsync.GSCResult{URLAggregation: "byPage", Complete: true,
		Coverage: []searchsync.GSCDay{{Day: first, State: searchsync.GSCFinal}},
		URLRows:  []searchsync.GSCRow{{Day: first, Page: siblingOrigin + "/", Clicks: 42, Impressions: 420}},
	}, siblingProperty})
	for _, kind := range []string{"keyword_metrics", "serp", "keyword_suggestions"} {
		archive(f.site, f.seoID, "market", kind, "ready", SEOSearchItem{Origin: origin}, struct{}{})
	}
	exec(`INSERT INTO public.llm_usage(task_id,ts,worker,input_tokens,output_tokens,cache_read,cache_write) VALUES
($1,$2,'seo_content',110,25,12,3),($1,$2,'seo_qa',10,8,1,0),
($1,$3,'seo_content',444,0,0,0),('unrelated',$2,'seo_content',999,0,0,0),($4,$2,'seo_content',42,2,1,0)`,
		fmt.Sprint(f.task.ID), day.Add(time.Hour), day.Add(-time.Hour), fmt.Sprint(siblingTask.ID))
	read := func() (map[string]map[string]int64, []SEOOverviewDay) {
		t.Helper()
		tx, err := f.d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		counts, trend, err := loadSEOOverviewEvidence(ctx, tx, []string{f.site, sibling}, []string{f.site}, day, day.AddDate(0, 0, 4))
		if err != nil {
			t.Fatal(err)
		}
		return counts, trend
	}
	counts, trend := read()
	if len(trend) != 3 || trend[0].Date != first || trend[0].Clicks != 9 || trend[0].Impressions != 90 || trend[0].GSCCompleteSites != 0 ||
		trend[1].Date != second || trend[1].Clicks != 3 || trend[1].Impressions != 30 || trend[1].GSCCompleteSites != 1 ||
		trend[2].Date != empty || trend[2].Clicks != 0 || trend[2].GSCCoveredSites != 1 || trend[2].GSCReportedSites != 0 {
		t.Fatalf("GSC overlaps, coverage or explicit empty date were mishandled: %+v", trend)
	}
	for key, want := range map[string]int64{"gsc_clicks": 12, "gsc_impressions": 120, "gsc_covered_days": 3, "gsc_reported_days": 2,
		"sync_tasks": 1, "search_sources_ready": 2, "search_archives": 11, "gsc_archives": 8, "market_archives": 3,
		"market_keyword_archives": 1, "market_serp_archives": 1, "market_suggestion_archives": 1,
		"llm_calls": 2, "llm_input_tokens": 120, "llm_output_tokens": 33, "llm_cache_read_tokens": 13, "llm_cache_write_tokens": 3} {
		if got := counts[f.site][key]; got != want {
			t.Errorf("%s = %d, want %d", key, got, want)
		}
	}
	if trend[0].InputTokens != 120 || trend[0].OutputTokens != 33 || trend[0].CacheReadTokens != 13 || trend[0].CacheWriteTokens != 3 {
		t.Fatalf("time-bounded shared-task usage mismatch: %+v", trend[0])
	}
	if counts[sibling]["gsc_clicks"] != 42 || counts[sibling]["llm_input_tokens"] != 42 {
		t.Fatalf("site selection omitted sibling counts or mixed selected trend: %+v", counts[sibling])
	}
	exec(`INSERT INTO seo.search_source_versions(site_id,source,revision,owner_id,membership_revision,enabled,interval_hours,settings,credential)
VALUES($1,'gsc',2,$2,1,true,24,$3,'fixture')`, f.site, owner, encode(map[string]string{"property": property}))
	counts, trend = read()
	if counts[f.site]["gsc_archives"] != 8 || counts[f.site]["gsc_covered_days"] != 0 || len(trend) != 1 || trend[0].GSCCoveredSites != 0 {
		t.Fatalf("old source revision still counted as current GSC or existing history disappeared: counts=%v trend=%+v", counts, trend)
	}
}
