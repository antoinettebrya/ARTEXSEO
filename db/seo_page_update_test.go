package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func TestSEOPageUpdateAdmissionFreezesTargetAndCurrentAuthority(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_page_update")
	ctx := t.Context()
	const path, origin = "/guides/managed/", "https://workflow.example"
	owner, conn, remote := uuid.NewString(), uuid.NewString(), uuid.NewString()
	version := wordpress.Hash([]byte("remote-revision"))
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.d.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES($1,'page-owner','$argon2id$v=19$fixture',now())`, owner)
	exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at) VALUES($1,$2,'site_owner',now(),now())`, f.site, owner)
	policy := SEOPageOperationSettings{Enabled: true, AutoUpdate: true, IncludeExisting: true, Types: []string{"page"},
		Prefixes: []string{"/guides/"}, Fields: []string{"body"}, DailyUpdates: 1, EvidenceMaxHours: 12, Timezone: "Asia/Shanghai"}
	raw, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO seo.page_operation_policies(site_id,revision,actor_id,membership_revision,settings) VALUES($1,1,$2,1,$3)`, f.site, owner, raw)
	tx, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO seo.cms_connections(site_id,id,canonical_origin,remote_identity,revision,status,bridge_v2,enrolled_at,credential)
VALUES($1,$2,$3,$4,1,'verified',true,now(),decode(repeat('ab',32),'hex'))`, f.site, conn, origin, remote); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO seo.cms_capabilities(site_id,connection_id,remote_identity,revision,profile_hash,verified_at,profile)
VALUES($1,$2,$3,1,$4,now(),'{}')`, f.site, conn, remote, version); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO seo.page_catalog_cycles(site_id,connection_id,connection_revision) VALUES($1,$2,1)`, f.site, conn)
	exec(`INSERT INTO seo.page_catalog_runs(site_id,task_id,connection_id,connection_revision,policy_revision,kind,plan)
VALUES($1,$2,$3,1,1,'check','{}')`, f.site, f.seoID, conn)
	exec(`INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record)
VALUES('managed-page',$1,$2,now(),now(),'{}')`, f.site, origin+path)
	exec(`INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record)
VALUES('managed-version',$1,'managed-page',now(),jsonb_build_object('wordpress_asset',
 jsonb_build_object('id',91,'type','page','version',$2::text,'author_id',18)))`, f.site, version)
	exec(`INSERT INTO seo.page_assets(site_id,connection_id,object_type,object_id,path,url,title,author_id,remote_modified_at,
 remote_version,content_format,capability,managed_source,catalog_cycle,evidence_version,result)
VALUES($1,$2,'page',91,$3,$4,'受管原文',18,now(),$5,'gutenberg','managed_update','existing',1,'managed-version','opportunity')`,
		f.site, conn, path, origin+path, version)
	exec(`INSERT INTO seo.page_check_observations(site_id,connection_id,object_type,object_id,task_id,remote_version,
 evidence_version,result,reason,evidence) VALUES($1,$2,'page',91,$3,$4,'managed-version','opportunity','missing_alt','{}')`,
		f.site, conn, f.seoID, version)
	exec(`INSERT INTO seo.page_optimization_opportunities(site_id,connection_id,object_type,object_id,revision,remote_version,evidence_version,reasons)
VALUES($1,$2,'page',91,1,$3,'managed-version',ARRAY['missing_alt'])`, f.site, conn, version)
	exec(`UPDATE seo.tasks SET state='completed' WHERE site_id=$1 AND id=$2`, f.site, f.seoID)

	due, err := f.d.DueSEOPageUpdates(ctx)
	if err != nil || len(due) != 1 || due[0].Path != path || due[0].Kind != "page" {
		t.Fatalf("scheduled candidates: %+v %v", due, err)
	}
	r := due[0]
	if err := f.d.DeferSEOPageUpdate(ctx, r, "fixture_backoff", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if due, err := f.d.DueSEOPageUpdates(ctx); err != nil || len(due) != 0 {
		t.Fatalf("deferred page remained runnable: %+v %v", due, err)
	}
	check, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Rollback()
	profile := SEOSiteProfile{SEOSite: SEOSite{ID: f.site, Origin: origin, Pages: []string{"/"}}}
	stale := r
	stale.Version = wordpress.Hash([]byte("stale"))
	if _, err := prepareSEOPageUpdate(ctx, check, profile, stale); !errors.Is(err, ErrSEOPageUpdateStale) {
		t.Fatalf("stale version reached admission: %v", err)
	}
	admission, err := prepareSEOPageUpdate(ctx, check, profile, r)
	if err != nil || admission.AuthorID != 18 || admission.EvidenceVersion != "managed-version" || admission.QuotaDay == "" {
		t.Fatalf("admission omitted frozen bindings: %+v %v", admission, err)
	}
	if err := saveSEOPageUpdate(ctx, check, f.seoID, admission); err != nil {
		t.Fatal(err)
	}
	run := &SEOContentRun{TaskID: f.seoID, SiteID: f.site, TargetURL: origin + path, PageVersion: "managed-version",
		PageUpdate: admission, SEOContentRequest: SEOContentRequest{Mode: "update", TargetPath: path}}
	if err := requireSEOPageUpdateAuthority(ctx, check, run); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareSEOPageUpdate(ctx, check, profile, r); !errors.Is(err, ErrSEOAutonomousQuota) {
		t.Fatalf("approved admission did not reserve the daily quota: %v", err)
	}
	if err := check.Commit(); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO seo.page_operation_policies(site_id,revision,actor_id,membership_revision,settings)
VALUES($1,2,$2,1,'{"enabled":false,"auto_update":false}')`, f.site, owner)
	check, err = f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Rollback()
	if err := requireSEOPageUpdateAuthority(ctx, check, run); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("revoked managed policy retained write authority: %v", err)
	}
}

func TestSEOPageUpdateSearchProofRejectsSupersededSource(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_page_update_search")
	ctx := t.Context()
	owner := uuid.NewString()
	const path, url, property = "/news", "https://workflow.example/news", "https://workflow.example/"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.d.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES($1,'page-source-owner','$argon2id$v=19$fixture',now())`, owner)
	exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at) VALUES($1,$2,'site_owner',now(),now())`, f.site, owner)
	source := func(revision int) {
		t.Helper()
		exec(`INSERT INTO seo.search_source_versions(site_id,source,revision,owner_id,membership_revision,enabled,interval_hours,settings,credential)
VALUES($1,'gsc',$2,$3,1,true,24,jsonb_build_object('property',$4::text),'fixture')`, f.site, revision, owner, property)
	}
	source(1)
	windows := []SEOPageSearchEvidence{
		{ID: uuid.NewString(), From: "2026-11-16", Through: "2026-11-22", Property: property, Clicks: 20, Impressions: 350, Days: 7},
		{ID: uuid.NewString(), From: "2026-11-09", Through: "2026-11-15", Property: property, Clicks: 55, Impressions: 390, Days: 7},
	}
	for _, window := range windows {
		exec(`INSERT INTO seo.search_sync_attempts(id,site_id,task_id,source,revision,kind,fingerprint,claim_hash,requested,state)
VALUES($1,$2,$3,'gsc',1,'search_analytics',$4,'fixture','{}','ready')`, window.ID, f.site, f.seoID, window.From)
		exec(`INSERT INTO seo.search_archive_versions(id,site_id,source,revision,kind,fingerprint,status,requested,version)
VALUES($1,$2,'gsc',1,'search_analytics',$3,'ready',
 jsonb_build_object('paths',jsonb_build_array($4::text),'start_date',$3::text,'end_date',$5::text),
 jsonb_build_object('complete',true,'property',$6::text,'url_aggregation','byPage',
   'url_rows',jsonb_build_array(jsonb_build_object('page',$7::text))))`,
			window.ID, f.site, window.From, path, window.Through, property, url)
	}
	evidence, err := json.Marshal(map[string]any{"search_archives": windows})
	if err != nil {
		t.Fatal(err)
	}
	r := &SEOPageUpdateAdmission{Site: f.site, Connection: uuid.NewString(), Remote: uuid.NewString(), Kind: "page", ObjectID: 1, Path: path,
		Reasons: []string{seoPageSearchDecline}, Evidence: evidence}
	p := &SEOPageOperationPolicy{Settings: SEOPageOperationSettings{EvidenceMaxHours: 24}}
	check := func() error {
		t.Helper()
		tx, err := f.d.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		return requireSEOPageUpdateEvidence(ctx, tx, r, p)
	}
	if err := check(); err != nil {
		t.Fatalf("current GSC proof rejected: %v", err)
	}
	source(2)
	if err := check(); !errors.Is(err, ErrSEOPageUpdateStale) {
		t.Fatalf("superseded GSC archives retained page write authority: %v", err)
	}
}
