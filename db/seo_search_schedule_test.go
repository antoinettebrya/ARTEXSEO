package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/searchsync"
	"github.com/google/uuid"
)

func TestSEOSearchBackfillUsesProviderWindowLimit(t *testing.T) {
	start := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	if !ValidSEOSearchWindow(start.Format(time.DateOnly), start.AddDate(0, 0, searchsync.GSCMaxWindowDays-1).Format(time.DateOnly)) {
		t.Fatal("rejected an inclusive window at the GSC limit")
	}
	if ValidSEOSearchWindow(start.Format(time.DateOnly), start.AddDate(0, 0, searchsync.GSCMaxWindowDays).Format(time.DateOnly)) {
		t.Fatal("admitted a window the GSC client cannot collect")
	}
}

func TestSEOSearchScheduleKeepsSourcesDueAndRotatesAttemptedPaths(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "search_schedule_sources")
	ctx := t.Context()
	site := SEOSite{ID: f.site, Name: "Schedule", Origin: "https://workflow.example"}
	for i := range 26 {
		site.Pages = append(site.Pages, fmt.Sprintf("/catalog-%d/", i+1))
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.d.ExecContext(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	member := func(login string) SEOBridgeMember {
		t.Helper()
		owner := SEOBridgeMember{ID: uuid.NewString(), Role: "site_owner", Revision: 1}
		exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at)
VALUES($1,$2,'$argon2id$v=19$fixture',now())`, owner.ID, login)
		exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES($1,$2,'site_owner',now(),now())`, site.ID, owner.ID)
		return owner
	}
	save := func(owner SEOBridgeMember, source string, settings SEOSearchSettings, credentials *SEOSearchCredentials, revision int) {
		t.Helper()
		tx, err := f.d.BeginSEOBridge(ctx, site.ID, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		if err := tx.SaveSearchSource(owner, source, SEOSearchSourceChange{
			Enabled: true, IntervalHours: 24, Settings: settings, Credentials: credentials, ExpectedRevision: revision,
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	gscOwner, siblingOwner := member("search-gsc-owner"), member("search-sibling-owner")
	save(gscOwner, "gsc", SEOSearchSettings{Property: "https://workflow.example/", Automatic: true},
		&SEOSearchCredentials{ClientID: "fixture-client", ClientSecret: "fixture-secret", RefreshToken: "fixture-refresh"}, 0)
	attempt := func(source, kind, age string, paths []string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"paths": paths})
		if err != nil {
			t.Fatal(err)
		}
		id := uuid.NewString()
		exec(`INSERT INTO seo.search_sync_attempts
(id,site_id,task_id,source,revision,kind,fingerprint,claim_hash,requested,state,reason,started_at,finished_at)
VALUES ($1,$2,$3,$4,1,$5,$6,'claim',$7,'failed','fixture_failure',
 clock_timestamp()-$8::interval,clock_timestamp()-$8::interval)`,
			id, site.ID, f.seoID, source, kind, id, body, age)
	}
	scheduledPaths := func() []string {
		t.Helper()
		tx, err := f.d.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		paths, err := scheduledSEOSearchPaths(ctx, tx, site)
		if err != nil {
			t.Fatal(err)
		}
		return paths
	}
	build := func(trigger *SEOSearchTrigger) ([]SEOSearchItem, error) {
		t.Helper()
		tx, err := f.d.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		return buildSEOSearchItems(ctx, tx, site, site.Pages[:12], trigger, nil)
	}
	if first := scheduledPaths(); !slices.Equal(first, site.Pages[:12]) {
		t.Fatalf("unexpected initial path selection: %v", first)
	}
	attempt("gsc", "search_analytics", "72 hours", site.Pages[:12])
	if second := scheduledPaths(); !slices.Equal(second, site.Pages[12:24]) {
		t.Fatalf("GSC-only catalog did not rotate after a failed capture: %v", second)
	}
	attempt("gsc", "search_analytics", "48 hours", site.Pages[12:24])
	if last := scheduledPaths(); len(last) < 2 || !slices.Equal(last[:2], site.Pages[24:]) {
		t.Fatalf("unattempted tail paths did not come first: %v", last)
	}
	save(siblingOwner, "market", SEOSearchSettings{LocationCode: 2840, LanguageCode: "en", Device: "desktop",
		Automatic: true, Keywords: []string{"search signals"}},
		&SEOSearchCredentials{Login: "schedule@example.test", Password: "fixture-password"}, 0)
	attempt("market", "serp", "1 hour", nil)
	if plan, err := build(&SEOSearchTrigger{Automatic: true}); err != nil || len(plan) != 1 || plan[0].Source != "gsc" {
		t.Fatalf("the scheduler admitted a source before its own due time: %+v %v", plan, err)
	}
	if plan, err := build(&SEOSearchTrigger{Source: "market"}); err != nil || len(plan) != 2 {
		t.Fatalf("a source's schedule incorrectly blocked an explicit sync: %+v %v", plan, err)
	}
	if plan, err := build(nil); err != nil || len(plan) != 3 {
		t.Fatalf("a source's schedule incorrectly blocked workflow evidence: %+v %v", plan, err)
	}
	if plan, err := build(&SEOSearchTrigger{Automatic: true, TopicDiscovery: true}); err != nil || len(plan) != 3 {
		t.Fatalf("a source's schedule incorrectly blocked topic research: %+v %v", plan, err)
	}

	save(gscOwner, "gsc", SEOSearchSettings{Property: "https://workflow.example/docs/", Automatic: true}, nil, 1)
	site.Pages = append(site.Pages, "/docs", "/docs-private/hidden", "/docs/article")
	if paths := scheduledPaths(); !slices.Equal(paths, []string{"/docs/article"}) {
		t.Fatalf("the automatic GSC batch did not advance to eligible tail paths: %v", paths)
	}
	if plan, err := build(&SEOSearchTrigger{Automatic: true}); err != nil || len(plan) != 0 {
		t.Fatalf("a batch outside the property incorrectly consumed the site's eligible GSC window: %+v %v", plan, err)
	}
	if plan, err := build(&SEOSearchTrigger{Source: "gsc"}); err != nil || len(plan) != 1 ||
		plan[0].ScopeReason != searchsync.GSCNoPathCoverage || len(plan[0].Paths) != 0 {
		t.Fatalf("the plan did not distinguish a disjoint request from empty metrics: %+v %v", plan, err)
	}

	exec(`UPDATE seo.accounts SET status='disabled',disabled_at=clock_timestamp(),auth_version=auth_version+1
WHERE id=$1`, gscOwner.ID)
	exec(`UPDATE seo.tasks SET state='completed' WHERE (site_id,id)=($1,$2)`, site.ID, f.seoID)
	if due, err := f.d.DueSEOSearchSites(ctx); err != nil || len(due) != 0 {
		t.Fatalf("revoked sources are still selected by the scheduler: %+v %v", due, err)
	}
	save(siblingOwner, "pages", SEOSearchSettings{}, nil, 0)
	if due, err := f.d.DueSEOSearchSites(ctx); err != nil || len(due) != 1 || due[0].Site != site.ID {
		t.Fatalf("the authorized sibling lost its first synchronization: %+v %v", due, err)
	}
	if plan, err := build(&SEOSearchTrigger{Automatic: true}); err != nil || len(plan) != 12 || plan[0].Source != "pages" {
		t.Fatalf("a revoked source blocked the authorized sibling: %+v %v", plan, err)
	}
	if _, err := build(&SEOSearchTrigger{Source: "gsc"}); !errors.Is(err, ErrSEOSearchAuthority) {
		t.Fatalf("manual search bypassed revoked source authority: %v", err)
	}
}
