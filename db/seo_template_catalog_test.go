package db

import (
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func TestSEOTemplateCatalogFreezesRoutesAndArchivesSharedSources(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_template_catalog")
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
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES($1,'template-owner','$argon2id$v=19$fixture',now())`, owner.ID)
	exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at) VALUES($1,$2,'site_owner',now(),now())`, f.site, owner.ID)
	tx, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	policy := SEOTemplateDiscoveryChange{Settings: SEOTemplateDiscoverySettings{Enabled: true, Paths: []string{"/", "/category/news/"},
		Batch: 2, IntervalHours: 48}}
	if _, err := tx.SaveSEOTemplatePolicy(owner, policy); err != nil {
		t.Fatal(err)
	}
	const origin = "https://workflow.example"
	c, err := tx.SaveConnection(wordpress.Profile{Identity: wordpress.Identity{
		Site: f.site, Origin: origin, RemoteID: uuid.NewString(), UserID: 2, Protocol: wordpress.Protocol,
	}}, wordpress.Credential{Login: "fixture", Password: "local-only-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	due, err := f.d.DueSEOTemplateCatalog(ctx)
	if err != nil || len(due) != 1 || due[0].Kind != "template" {
		t.Fatalf("missing template work after configuration: %+v %v", due, err)
	}
	task, err := f.d.CreateSEOPageCatalogTask(ctx, due[0])
	if err != nil || task == nil {
		t.Fatalf("could not enqueue template scan: %v", err)
	}
	f.task = task
	if err := f.d.Dequeue(task.ID, false); err != nil {
		t.Fatal(err)
	}
	claim := f.claim("page_catalog-1")
	work, err := f.d.BeginSEOPageCatalog(ctx, task.ID, claim.stage.Intent, claim.token)
	if err != nil || work.Plan.TemplatePolicy == nil || work.Plan.TemplatePolicy.Revision != 1 ||
		len(work.Plan.TemplateRoutes) != 2 || work.Plan.TemplateRoutes[0] != "/" ||
		work.Plan.TemplateRoutes[1] != "/category/news/" {
		t.Fatalf("incorrect frozen site routes: %+v %v", work.Plan, err)
	}
	template := wordpress.TemplateSource{Kind: "php_template", ID: "fixture-source", Role: "template", Origin: "theme_file",
		Theme: "fixture", RelativePath: "index.php", Hash: wordpress.Hash([]byte("body")), Revision: wordpress.Hash([]byte("source"))}
	var observations []SEOTemplateObservation
	for _, route := range work.Plan.TemplateRoutes {
		evidence := wordpress.TemplateEvidence{Contract: wordpress.TemplateDiscoveryContract, Path: route,
			URL: origin + route, Status: "resolved", Context: "other", Theme: "fixture", ThemeVersion: "1.0.0",
			Source: template, ObservedAt: time.Now(), Digest: wordpress.Hash([]byte(route))}
		observations = append(observations, SEOTemplateObservation{Route: route, Status: "resolved", Evidence: &evidence})
	}
	raw, err := f.d.FinishSEOTemplateCatalog(ctx, task.ID, claim.stage.Intent, claim.token, observations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.FinishSEOWorkflowStage(ctx, task.ID, claim.stage.Intent, claim.token, SEOWorkflowOutput{Result: raw}); err != nil {
		t.Fatal(err)
	}
	tx, err = f.d.BeginSEOBridge(ctx, f.site, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	view, err := tx.SEOTemplateCatalog("", true)
	tx.Close()
	if err != nil || len(view.Routes) != 2 || view.Routes[0].ImpactCount != 2 || view.Routes[1].ImpactCount != 2 {
		t.Fatalf("could not connect routes to shared source: %+v %v", view, err)
	}
	var historical int
	if err := f.d.QueryRowContext(ctx, `SELECT count(*) FROM seo.template_source_versions WHERE (site_id,connection_id)=($1,$2)`,
		f.site, c.ID).Scan(&historical); err != nil || historical != 2 {
		t.Fatalf("source history: count=%d %v", historical, err)
	}
}
