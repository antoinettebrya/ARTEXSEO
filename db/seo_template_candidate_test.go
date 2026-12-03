package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/google/uuid"
)

func TestSEOTemplateImplementationFreezesCandidateAndCodeReview(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_template_candidate")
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
	for _, role := range []string{SEOContentRole, SEOReviewerRole} {
		if err := f.d.SeedSEOAgent(ctx, SEOAgentSeed{Key: role, Name: role, Role: "worker", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		id, err := f.d.SaveProfile(&LLMProfile{Name: role, Model: "fixture-" + role, Format: "ollama"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: role, PrimaryProfileID: id}); err != nil {
			t.Fatal(err)
		}
	}
	owner := SEOBridgeMember{ID: uuid.NewString(), Role: "site_owner", Revision: 1}
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES($1,'template-owner','$argon2id$v=19$fixture',now())`, owner.ID)
	exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at) VALUES($1,$2,'site_owner',now(),now())`, f.site, owner.ID)
	tx, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	policy := SEOTemplateDiscoveryChange{Settings: SEOTemplateDiscoverySettings{Enabled: true, Paths: []string{"/"},
		Batch: 1, IntervalHours: 24, Implementation: &SEOTemplateImplementationSettings{
			Theme: "fixture", Routes: []string{"/"}, Files: []string{"index.php"}, MaxRepairs: 1,
		}}}
	if _, err := tx.SaveSEOTemplatePolicy(owner, policy); err != nil {
		t.Fatal(err)
	}
	const origin = "https://workflow.example"
	conn, err := tx.SaveConnection(wordpress.Profile{Identity: wordpress.Identity{
		Site: f.site, Origin: origin, RemoteID: uuid.NewString(), UserID: 2, Protocol: wordpress.Protocol,
	}}, wordpress.Credential{Login: "fixture", Password: "local-only-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	task, err := f.d.CreateSEOPageCatalogTask(ctx, SEOPageCatalogRequest{Site: f.site, Kind: "template"})
	if err != nil {
		t.Fatal(err)
	}
	f.task = task
	if err := f.d.Dequeue(task.ID, false); err != nil {
		t.Fatal(err)
	}
	claim := f.claim("page_catalog-1")
	const sourceText = "<?php echo esc_html('Original fixture');"
	sourceHash := themeartifact.Digest([]byte(sourceText))
	evidence := wordpress.TemplateEvidence{Contract: wordpress.TemplateDiscoveryContract, Path: "/", URL: origin + "/",
		Status: "resolved", Context: "home", Theme: "fixture", ParentTheme: "fixture", ObservedAt: time.Now(),
		Digest: wordpress.Hash([]byte("local source fixture")), Source: wordpress.TemplateSource{
			ID: "fixture-file", Kind: "classic_php", Adapter: "classic_theme", Theme: "fixture", Origin: "theme_file",
			Role: "root", RelativePath: "index.php", Hash: sourceHash, Revision: sourceHash,
		}}
	raw, err := f.d.FinishSEOTemplateCatalog(ctx, task.ID, claim.stage.Intent, claim.token,
		[]SEOTemplateObservation{{Route: "/", Status: "resolved", Evidence: &evidence}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.FinishSEOWorkflowStage(ctx, task.ID, claim.stage.Intent, claim.token, SEOWorkflowOutput{Result: raw}); err != nil {
		t.Fatal(err)
	}
	var evidenceID string
	if err := f.d.QueryRowContext(ctx, `SELECT id FROM seo.template_source_versions WHERE site_id=$1`, f.site).Scan(&evidenceID); err != nil {
		t.Fatal(err)
	}
	req := SEOTemplateImplementationRequest{Site: f.site, Goal: "保持主题链接与图像并补齐首页文字", Connection: conn.ID,
		ConnectionRevision: conn.Revision, PolicyRevision: 1, Evidence: map[string]string{"/": evidenceID},
		SourceManifest: []themeartifact.File{{Path: "index.php", Hash: sourceHash}},
		Files:          []SEOTemplateSourceFile{{Path: "index.php", Hash: sourceHash, Text: sourceText}}}
	tampered := req
	tampered.Files = []SEOTemplateSourceFile{{Path: "index.php", Hash: sourceHash, Text: "changed outside the archived source"}}
	if _, _, err := f.d.CreateSEOTemplateImplementation(ctx, tampered, "template-invalid-source"); !errors.Is(err, ErrSEOTaskInput) {
		t.Fatalf("admission accepted a different source body: %v", err)
	}
	id, task, err := f.d.CreateSEOTemplateImplementation(ctx, req, "template-candidate-fixture")
	if err != nil || task == nil {
		t.Fatalf("admit shared template workflow: %q %v", id, err)
	}
	if replay, again, err := f.d.CreateSEOTemplateImplementation(ctx, req, "template-candidate-fixture"); err != nil || replay != id || again != nil {
		t.Fatalf("template admission replay is not idempotent: %q %v", replay, err)
	}
	f.task = task
	if err := f.d.Dequeue(task.ID, false); err != nil {
		t.Fatal(err)
	}
	dispatch := func(claim workflowClaim) *SEOTemplateCandidateInput {
		t.Helper()
		input, err := f.d.BuildSEOTemplateCandidateInput(ctx, claim.stage)
		if err != nil || len(input.Run.Files) != 1 || input.Run.Files[0].Text != sourceText ||
			len(input.Run.Native) != 1 || input.Run.Native[0].Evidence != evidenceID {
			t.Fatalf("candidate lost source context: %+v %v", input, err)
		}
		stage := claim.stage
		if err := f.d.SaveSEOWorkflowInput(ctx, task.ID, stage.Intent, claim.token,
			SEOWorkflowInput{SEOTaskDetails: stage.SEOTaskDetails, Definition: stage.Definition, Template: input}); err != nil {
			t.Fatal(err)
		}
		if err := f.d.BeginSEOWorkflowDispatch(ctx, task.ID, stage.Intent, claim.token, stage.Model.Candidates[0], 500); err != nil {
			t.Fatal(err)
		}
		return input
	}
	write := func(key, updated string) {
		t.Helper()
		implementation := f.claim(key)
		input := dispatch(implementation)
		if key == "template_implementation-2" && (input.Review == nil || input.Review.Verdict != "repair" || input.Candidate == nil) {
			t.Fatal("repair did not receive the original candidate and independent findings")
		}
		result, err := json.Marshal(map[string][]SEOTemplateProposedChange{"changes": {
			{Path: "index.php", Before: sourceHash, Text: updated},
		}})
		if err != nil {
			t.Fatal(err)
		}
		f.finish(implementation, string(result), "", false)
	}
	review := func(key, verdict string, findings []string) string {
		t.Helper()
		independent := f.claim(key)
		input := dispatch(independent)
		if input.Candidate == nil || input.Candidate.Writer.ProfileID == independent.stage.Model.Candidates[0].ProfileID {
			t.Fatal("code reviewer shared the implementation identity")
		}
		result, err := json.Marshal(SEOTemplateCodeReview{Candidate: input.Candidate.Hash, Verdict: verdict, Findings: findings})
		if err != nil {
			t.Fatal(err)
		}
		f.finish(independent, string(result), "", false)
		return input.Candidate.Hash
	}
	write("template_implementation-1", "<?php echo esc_html('First replacement');")
	first := review("template_code_review-1", "repair", []string{"保留源主题的含义"})
	if _, err := f.d.ReviewedSEOTemplateCandidate(ctx, f.site, id); err == nil {
		t.Fatal("candidate with code blockers was available for preview")
	}
	write("template_implementation-2", "<?php echo esc_html('Revised replacement');")
	second := review("template_code_review-2", "passed", []string{})
	got, err := f.d.ReviewedSEOTemplateCandidate(ctx, f.site, id)
	if err != nil || first == second || got.Candidate.Hash != second || got.Candidate.Revision != 2 ||
		got.Candidate.TargetHash == got.Run.SourceHash || got.Reviewer.ProfileID == got.Candidate.Writer.ProfileID {
		t.Fatalf("reviewed candidate binding: %+v %v", got, err)
	}
	exec(`UPDATE seo.accounts SET status='disabled',disabled_at=clock_timestamp(),auth_version=auth_version+1 WHERE id=$1`, owner.ID)
	if _, err := f.d.ReviewedSEOTemplateCandidate(ctx, f.site, id); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("a revoked owner could still hand off an implementation: %v", err)
	}
}
