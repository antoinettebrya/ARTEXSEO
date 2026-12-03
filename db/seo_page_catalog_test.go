package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func TestSEOPageCatalogPersistsPaginationAndBoundedChecks(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "page_catalog_cycle")
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.d.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE seo.tasks SET state='completed' WHERE (site_id,id)=($1,$2)`, f.site, f.seoID)
	if err := f.d.InitSecrets(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	owner := SEOBridgeMember{ID: uuid.NewString(), Role: "site_owner", Revision: 1}
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES($1,'catalog-owner','$argon2id$v=19$fixture',now())`, owner.ID)
	exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at) VALUES($1,$2,'site_owner',now(),now())`, f.site, owner.ID)
	tx, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	settings := SEOPageOperationSettings{Enabled: true, IncludeExisting: true,
		Types: []string{"post", "page"}, Prefixes: []string{"/guides/"}, Fields: []string{"body"}, InventoryHours: 24,
		InventoryBatch: 13, CheckHours: 24, CheckBatch: 4, EvidenceMaxHours: 48, Timezone: "UTC"}
	if _, err := tx.SaveSEOPagePolicy(owner, SEOPageOperationChange{Settings: settings}); err != nil {
		t.Fatal(err)
	}
	c, err := tx.SaveConnection(wordpress.Profile{Identity: wordpress.Identity{Site: f.site, Origin: "https://workflow.example",
		RemoteID: uuid.NewString(), UserID: 2, Protocol: wordpress.Protocol}},
		wordpress.Credential{Login: "fixture", Password: "test-only-application-password"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	if settings.Allows("post", "/guides-private/evidence") {
		t.Fatal("directory rule authorized its sibling")
	}
	start := func(kind string) workflowClaim {
		t.Helper()
		task, err := f.d.CreateSEOPageCatalogTask(ctx, SEOPageCatalogRequest{Site: f.site, Kind: kind})
		if err != nil || task == nil {
			t.Fatalf("catalog admission %s: %v", kind, err)
		}
		f.task = task
		if err := f.d.Dequeue(task.ID, false); err != nil {
			t.Fatal(err)
		}
		return f.claim("page_catalog-1")
	}
	work := func(claim workflowClaim) SEOPageCatalogWork {
		t.Helper()
		w, err := f.d.BeginSEOPageCatalog(ctx, f.task.ID, claim.stage.Intent, claim.token)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	finish := func(claim workflowClaim, page wordpress.InventoryPage, checks []SEOPageCheckResult) {
		t.Helper()
		raw, err := f.d.FinishSEOPageCatalog(ctx, f.task.ID, claim.stage.Intent, claim.token, page, checks, "")
		if err != nil {
			t.Fatal(err)
		}
		var stored, current map[string]any
		if replay := work(claim); json.Unmarshal(replay.Result, &stored) != nil ||
			json.Unmarshal(raw, &current) != nil || !reflect.DeepEqual(stored, current) {
			t.Fatalf("receipt unavailable on same claim after committing inventory: %s", replay.Result)
		}
		terminal, err := f.d.FinishSEOWorkflowStage(ctx, f.task.ID, claim.stage.Intent, claim.token, SEOWorkflowOutput{Result: raw})
		if err != nil || terminal == nil {
			t.Fatalf("catalog host did not settle: %+v %v", terminal, err)
		}
	}
	items := func(lo, hi int) []wordpress.InventoryItem {
		t.Helper()
		var rows []wordpress.InventoryItem
		for i := lo; i <= hi; i++ {
			path := fmt.Sprintf("/guides/page-%d/", i)
			rows = append(rows, wordpress.InventoryItem{ID: int64(i), Kind: "page", Author: 7, Status: "publish", Path: path,
				URL: c.Origin + path, Title: "页面", Modified: "2025-01-01T00:00:00Z", Version: wordpress.Hash([]byte(path)), Capability: "managed_update", Format: "gutenberg"})
		}
		return rows
	}
	const stamp = "2025-01-02T00:00:00Z"
	first := start("inventory")
	if p := work(first).Plan; p.Cursor.AfterID != 0 || p.Limit != 13 {
		t.Fatalf("initial scan plan: %+v", p)
	}
	cursor := wordpress.InventoryCursor{AfterID: 13, ThroughID: 21, SnapshotAt: stamp}
	finish(first, wordpress.InventoryPage{Items: items(1, 13), Next: &cursor, SnapshotAt: stamp}, nil)
	view := func(after int64) SEOPageCatalogView {
		t.Helper()
		tx, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		v, err := tx.SEOPageCatalog(after, 10, "", true)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := view(0); !v.Scanning || v.FullAt != nil || v.Counts["total"] != 13 || v.AfterID != 10 {
		t.Fatalf("partial scan claimed full coverage: %+v", v)
	}
	check := start("check")
	job := work(check)
	if len(job.Plan.Assets) != 4 {
		t.Fatalf("check scope: %+v", job.Plan.Assets)
	}
	checks := make([]SEOPageCheckResult, 0, len(job.Plan.Assets))
	for _, asset := range job.Plan.Assets {
		checks = append(checks, SEOPageCheckResult{Asset: asset, Status: "checked", Reason: "content_current"})
	}
	finish(check, wordpress.InventoryPage{}, checks)
	second := start("inventory")
	if p := work(second).Plan; p.Cursor != cursor {
		t.Fatalf("persisted pagination was lost: %+v", p.Cursor)
	}
	finish(second, wordpress.InventoryPage{Items: items(14, 21), Complete: true, SnapshotAt: stamp}, nil)
	if v := view(10); v.Scanning || v.FullAt == nil || v.Counts["total"] != 21 || v.Counts["unchanged"] != 4 ||
		v.AfterID != 20 || len(v.Assets) != 10 || v.Assets[0].ID != 11 {
		t.Fatalf("completed scan missing durable page coverage: %+v", v)
	}
	if due, err := f.d.DueSEOPageCatalog(ctx); err != nil || len(due) != 1 || due[0].Kind != "check" {
		t.Fatalf("next page batch must be eligible without waiting for the daily scan: %+v %v", due, err)
	}
	third := start("check")
	tx, err = f.d.BeginSEOBridge(ctx, f.site, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.DisableConnection(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.FinishSEOPageCatalog(ctx, f.task.ID, third.stage.Intent, third.token, wordpress.InventoryPage{}, nil, "failure"); !errors.Is(err, ErrSEOBridgeState) {
		t.Fatalf("revoked connection accepted an in-flight result: %v", err)
	}
}

func TestSEOPageSearchDeclineNeedsComparableURLTotals(t *testing.T) {
	current := SEOPageSearchEvidence{From: "2025-02-08", Through: "2025-02-14", Property: "sc-domain:example.org", Days: 7, Impressions: 430, Clicks: 14}
	previous := SEOPageSearchEvidence{From: "2025-02-01", Through: "2025-02-07", Property: current.Property, Days: 7, Impressions: 500, Clicks: 22}
	if !seoPageSearchDeclined([]SEOPageSearchEvidence{current, previous}) {
		t.Fatal("missing decline across consecutive complete URL-total windows")
	}
	current.Days = 6
	if seoPageSearchDeclined([]SEOPageSearchEvidence{current, previous}) {
		t.Fatal("missing URL-day was misinterpreted as lower traffic")
	}
	previous.Days, current.Days, previous.Property = 7, 7, "sc-domain:elsewhere.example"
	if seoPageSearchDeclined([]SEOPageSearchEvidence{current, previous}) {
		t.Fatal("compared different properties")
	}
}

func TestSEOPageSearchObservationWaitsForPostPublicationComparison(t *testing.T) {
	const property = "sc-domain:example.org"
	before := []SEOPageSearchEvidence{
		{ID: "first-current", From: "2025-02-08", Through: "2025-02-14", Property: property, Days: 7, Impressions: 430, Clicks: 14},
		{ID: "first-previous", From: "2025-02-01", Through: "2025-02-07", Property: property, Days: 7, Impressions: 500, Clicks: 22},
	}
	basis, ok := seoPageSearchComparable(before)
	if !ok {
		t.Fatal("comparison rejected")
	}
	observing := seoPageSearchObservation{Basis: basis.basis(), From: "2025-02-17"}
	before[0].ID, before[1].ID = "second-current", "second-previous"
	refreshed, ok := seoPageSearchComparable(before)
	if !ok || refreshed.basis() != observing.Basis || observing.allows(refreshed) {
		t.Fatal("archive reissuance altered the statistical basis")
	}

	before[0].From, before[0].Through = "2025-02-17", "2025-02-23"
	before[1].From, before[1].Through = "2025-02-10", "2025-02-16"
	straddles, ok := seoPageSearchComparable(before)
	if !ok || observing.allows(straddles) {
		t.Fatal("a pair including prepublication statistics bypassed the observation")
	}

	before[0].From, before[0].Through = "2025-02-24", "2025-03-02"
	before[1].From, before[1].Through = "2025-02-17", "2025-02-23"
	before[0].Clicks = before[1].Clicks
	postPublication, ok := seoPageSearchComparable(before)
	if !ok || !observing.allows(postPublication) || postPublication.declined() {
		t.Fatal("a full post-publication pair with steady performance cannot close observation")
	}
	before[1].Days--
	if _, ok := seoPageSearchComparable(before); ok {
		t.Fatal("a missing report day was treated as completed evidence")
	}
}
