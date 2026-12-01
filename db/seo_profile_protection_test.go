package db

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestFrozenSEOProfileVersionsAreAppendOnly(t *testing.T) {
	d := seoModelTestDB(t, scratchDSN(t, "immutable_profile"))
	ctx := t.Context()
	id, err := d.SaveProfile(&LLMProfile{Name: "versioned", Format: "openai", Model: "old-model", APIKey: "fixture-old-key"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: SEOPlanningRole, PrimaryProfileID: id}); err != nil {
		t.Fatal(err)
	}
	budget := SEOModelBudget{TaskTokens: 200, StageTokens: 100, MaxOutputTokens: 20, TimeoutSeconds: 3}
	frozen, err := d.FreezeSEOModelBinding(ctx, SEOPlanningRole, budget)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`UPDATE public.llm_profile_versions SET sealed_profile=sealed_profile`,
		`DELETE FROM public.llm_profile_versions`,
		`TRUNCATE public.llm_profile_versions`,
	} {
		_, err := d.ExecContext(ctx, query)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
			t.Fatalf("expected append-only error, got %v", err)
		}
	}
	if _, err := d.SaveProfile(&LLMProfile{ID: id, Name: "versioned", Format: "openai", Model: "new-model"}); err != nil {
		t.Fatal(err)
	}
	newer, err := d.FreezeSEOModelBinding(ctx, SEOPlanningRole, budget)
	if err != nil || newer.Candidates[0].ProfileRevision <= frozen.Candidates[0].ProfileRevision {
		t.Fatalf("legitimate append after edit: %v", err)
	}
	original, err := d.ResolveSEOProfile(ctx, frozen.Candidates[0].SEOProfileRef)
	if err != nil || original.Model != "old-model" || original.APIKey != "fixture-old-key" {
		t.Fatalf("previous revision changed: %v", err)
	}
	if err := d.RevokeSEOProfile(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ResolveSEOProfile(ctx, frozen.Candidates[0].SEOProfileRef); !errors.Is(err, ErrSEOModelUnavailable) {
		t.Fatalf("revoked revision could still be resolved: %v", err)
	}
	if err := d.DeleteProfile(id); err != nil {
		t.Fatal(err)
	}
	var preserved int
	if err := d.QueryRow(`SELECT count(*) FROM public.llm_profile_versions WHERE profile_id=$1`, id).Scan(&preserved); err != nil || preserved != 2 {
		t.Fatalf("Profile deletion removed immutable revisions: %d, %v", preserved, err)
	}
}

func TestSaveProfileCredentialRouteUsesLockedCurrentRow(t *testing.T) {
	d := seoModelTestDB(t, scratchDSN(t, "profile_route"))
	base := LLMProfile{Name: "configured", Format: "openai", BaseURL: "https://initial.example/v1", Model: "a", APIKey: "fixture-initial", Proxy: "http://proxy.example:443"}
	id, err := d.SaveProfile(&base)
	if err != nil {
		t.Fatal(err)
	}
	base.ID = id
	stale := base
	stale.APIKey = ""
	stale.BaseURL += "/chat/completions"
	if _, err := d.SaveProfile(&stale); err != nil {
		t.Fatalf("same effective route must keep its key: %v", err)
	}
	change := base
	change.BaseURL = "https://replacement.example/v1"
	change.APIKey = "fixture-rotated"
	if _, err := d.SaveProfile(&change); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SaveProfile(&stale); !errors.Is(err, ErrLLMCredentialRouteChanged) {
		t.Fatalf("stale blank-key edit crossed the current route: %v", err)
	}
	noProxy := change
	noProxy.Proxy, noProxy.APIKey = "", ""
	if _, err := d.SaveProfile(&noProxy); !errors.Is(err, ErrLLMCredentialRouteChanged) {
		t.Fatalf("blank-key edit changed egress route: %v", err)
	}
	got, err := d.ProfileByID(id)
	if err != nil || got == nil || got.BaseURL != change.BaseURL || got.Proxy != change.Proxy || got.APIKey != change.APIKey {
		t.Fatalf("refused edit changed the configuration: %v", err)
	}
}
