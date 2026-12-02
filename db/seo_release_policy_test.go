package db

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func TestSEOReleasePolicyAndQuota(t *testing.T) {
	settings := SEOReleaseSettings{Enabled: true, Types: []string{"post"}, Statuses: []string{"publish"}, Paths: []string{"/pilot/"},
		Actions: []string{wordpress.PublishDraft, wordpress.UpdateReleased}, FinalQA: true, IndependentModels: true, Readback: true,
		DailyPublishes: 1, DailyUpdates: 1, DailyOperations: 3, TaskTokens: 20000, DailyTokens: 30000, DailyCost: 1000000}
	paths := []string{"/", "/pilot/"}
	if !validSEOReleaseSettings(settings, paths) || validSEOReleaseSettings(settings, []string{"/other/"}) {
		t.Fatal("release policy did not enforce the site path scope")
	}
	p := SEOReleasePolicy{SEOReleaseSettings: settings}
	if !p.allows("/pilot/", wordpress.StageDraft) || p.allows("/other/", wordpress.UpdateReleased) || p.allows("/pilot/", wordpress.RestoreRelease) {
		t.Fatal("release policy granted an unapproved operation")
	}
	nested := settings
	nested.Paths = []string{"/guides/how-to/pilot/"}
	if !validSEOReleaseSettings(nested, append(paths, nested.Paths[0])) || validSEOReleaseSettings(nested, paths) {
		t.Fatal("directory syntax changed the exact site-path authorization")
	}
	tests := []struct {
		action                   string
		operations, parts, edits int
		want                     bool
	}{
		{wordpress.StageDraft, 1, 0, 1, true},
		{wordpress.StageDraft, 2, 0, 0, false},
		{wordpress.StageDraft, 0, 1, 0, false},
		{wordpress.PublishDraft, 2, 0, 0, true},
		{wordpress.PublishDraft, 3, 0, 0, false},
		{wordpress.UpdateReleased, 1, 0, 1, false},
		{wordpress.RestoreRelease, 2, 0, 1, false},
	}
	for _, tc := range tests {
		if got := hasSEOReleaseQuota(p, tc.action, tc.operations, tc.parts, tc.edits); got != tc.want {
			t.Errorf("%+v produced quota decision %v", tc, got)
		}
	}
	settings.IndependentModels = false
	if validSEOReleaseSettings(settings, paths) {
		t.Fatal("independent models can be disabled in an active release policy")
	}
}

func TestSEOAIReleaseModeAndLegacyBudget(t *testing.T) {
	d := seoModelTestDB(t, scratchDSN(t, "seo_ai_release_mode"))
	ctx := t.Context()
	if err := d.MigrateSEOSharedTasks(ctx); err != nil {
		t.Fatal(err)
	}
	owner := SEOBridgeMember{ID: uuid.NewString(), Role: "site_owner", Revision: 1}
	if _, err := d.ExecContext(ctx, `INSERT INTO seo.accounts(id,login,password_hash,created_at)
VALUES($1,'ai-policy-fixture','$argon2id$v=19$fixture',now())`, owner.ID); err != nil {
		t.Fatal(err)
	}
	newSite := func(id string) SEOSiteProfile {
		t.Helper()
		profile, err := d.RegisterSEOSite(ctx, SEOSite{ID: id, Name: id, Origin: "https://" + id + ".example", Pages: []string{"/", "/pilot/"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.ExecContext(ctx, `INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES($1,$2,'site_owner',now(),now())`, id, owner.ID); err != nil {
			t.Fatal(err)
		}
		return profile
	}
	const newSiteID, legacySiteID = "new-ai-policy", "legacy-ai-policy"
	newSite(newSiteID)
	legacySite := newSite(legacySiteID)
	save := func(site string, change SEOReleasePolicyChange) *SEOReleasePolicy {
		t.Helper()
		tx, err := d.BeginSEOBridge(ctx, site, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		p, err := tx.SaveReleasePolicy(owner, change)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return p
	}
	settings := SEOReleaseSettings{
		Enabled: true, Types: []string{"post"}, Statuses: []string{"publish"}, Paths: []string{"/pilot/"},
		Actions: []string{wordpress.PublishDraft}, DailyPublishes: 1, DailyOperations: 2,
		TaskTokens: 3000, DailyTokens: 5000, FinalQA: true, IndependentModels: true, Readback: true,
		Images: &SEOImagePolicy{DefaultCount: 1, MaxAssets: 2, MaxBodyUses: 2, MaxAttempts: 2, RetryUnknown: true},
	}
	quality := save(newSiteID, SEOReleasePolicyChange{Settings: settings})
	if quality.AICostMode != SEOAIQualityCompletion || quality.BlocksAICost() || !quality.Images.RetryUnknown {
		t.Fatalf("new policy did not store default quality/completion mode and explicit retry opt-in: %+v", quality)
	}
	invalid := settings
	invalid.AICostMode = "unexpected"
	if validSEOReleaseSettings(invalid, settings.Paths) {
		t.Fatal("unknown AI running mode accepted")
	}
	legacySettings := settings
	legacySettings.DailyCost = 100
	legacyImages := *settings.Images
	legacyImages.TaskCost, legacyImages.DailyCost, legacyImages.RetryUnknown = 10, 20, false
	legacySettings.Images = &legacyImages
	raw, err := json.Marshal(legacySettings)
	if err != nil {
		t.Fatal(err)
	}
	legacyPolicyID := uuid.NewString()
	if _, err := d.ExecContext(ctx, `INSERT INTO seo.release_policy_versions(site_id,id,revision,actor_id,membership_revision,settings)
VALUES($1,$2,1,$3,1,$4)`, legacySiteID, legacyPolicyID, owner.ID, raw); err != nil {
		t.Fatal(err)
	}
	oldRecord, err := json.Marshal(SEOContentRun{SiteID: legacySiteID, TaskID: uuid.NewString(),
		ReleasePolicy: &SEOReleasePolicy{Site: legacySiteID, ID: legacyPolicyID, Revision: 1, Owner: owner.ID,
			MembershipRevision: owner.Revision, SEOReleaseSettings: legacySettings}})
	if err != nil {
		t.Fatal(err)
	}
	var oldRun SEOContentRun
	if err := json.Unmarshal(oldRecord, &oldRun); err != nil {
		t.Fatal(err)
	}
	frozen := oldRun.ReleasePolicy
	if frozen.AICostMode != "" || !frozen.BlocksAICost() || frozen.Images.RetryUnknown {
		t.Fatalf("legacy task snapshot changed: %+v", frozen)
	}
	tx, err := d.BeginSEOBridge(ctx, legacySiteID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	if _, err := tx.SaveAutonomousPolicy(owner, SEOAutonomousPolicyChange{Enabled: true, Settings: SEOAutonomousSettings{
		AllowedContentTypes: []string{"article"}, AllowedPaths: settings.Paths, AllowedActions: []string{seoCreateDraft},
		AllowedLanguages: []string{"zh-cn"}, MaxDailyProposals: 1, MaxDailyOperations: 1,
		MaxTaskTokens: 16000, MaxDailyTokens: 16000,
	}}); err != nil {
		t.Fatal(err)
	}
	newRun, err := admitSEOContent(ctx, tx.q, legacySite, legacySite.Pages,
		SEOContentRequest{Mode: "create", TargetPath: "/pilot/", Language: "zh-cn"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if newRun.ReleasePolicy == nil || newRun.ReleasePolicy.AICostMode != SEOAIQualityCompletion ||
		newRun.ReleasePolicy.BlocksAICost() || newRun.ReleasePolicy.Images.RetryUnknown || !newRun.ReleasePolicy.Authorizes(frozen) {
		t.Fatalf("a new admission from an old site policy did not freeze the current defaults: %+v", newRun.ReleasePolicy)
	}
	legacyEdit := save(legacySiteID, SEOReleasePolicyChange{Revision: 1, Settings: legacySettings})
	if legacyEdit.AICostMode != SEOAIQualityCompletion || legacyEdit.BlocksAICost() || !legacyEdit.Authorizes(frozen) {
		t.Fatalf("legacy policy edit without mode did not preserve authority or use the current default: %+v", legacyEdit)
	}
	settings.AICostMode = SEOAIQualityCompletion
	explicit := save(legacySiteID, SEOReleasePolicyChange{Revision: 2, Settings: settings})
	if explicit.BlocksAICost() || !frozen.BlocksAICost() || frozen.Images.RetryUnknown || !explicit.Authorizes(frozen) {
		t.Fatal("selecting quality mode altered the previous snapshot")
	}
	run := &SEOContentRun{SiteID: legacySiteID, TaskID: uuid.NewString(), ReleasePolicy: explicit}
	if err := validateSEOReleaseCost(ctx, d, run, 2048, SEOModelPrice{}); err != nil {
		t.Fatalf("quality mode blocked an unpriced model: %v", err)
	}
	if err := validateSEOReleaseCost(ctx, d, run, 3001, SEOModelPrice{}); !errors.Is(err, ErrSEOAutonomousQuota) {
		t.Fatalf("quality mode bypassed the hard token limit: %v", err)
	}
	if err := validateSEOReleaseCost(ctx, d, &oldRun, 2048, SEOModelPrice{}); !errors.Is(err, ErrSEOAutonomousQuota) {
		t.Fatalf("legacy snapshot allowed an unpriced model: %v", err)
	}
	scopeChange := settings
	scopeChange.DailyOperations++
	changed := save(legacySiteID, SEOReleasePolicyChange{Revision: 3, Settings: scopeChange})
	if changed.Authorizes(frozen) || changed.Authorizes(explicit) {
		t.Fatal("changing WordPress operation scope did not invalidate earlier grants")
	}
	restored := save(legacySiteID, SEOReleasePolicyChange{Revision: 4, Settings: settings})
	if restored.Authorizes(frozen) || restored.Authorizes(explicit) {
		t.Fatal("restoring settings reactivated an earlier release grant")
	}
	budgetSettings := legacySettings
	budgetSettings.AICostMode = SEOAIEnforceBudget
	budget := save(legacySiteID, SEOReleasePolicyChange{Revision: 5, Settings: budgetSettings})
	budgetEdit := save(legacySiteID, SEOReleasePolicyChange{Revision: 6, Settings: legacySettings})
	if !budget.BlocksAICost() || !budgetEdit.BlocksAICost() {
		t.Fatal("an explicitly selected budget mode was replaced by the default")
	}
	disabled := save(legacySiteID, SEOReleasePolicyChange{Revision: 7})
	if disabled.Authorizes(restored) {
		t.Fatal("disabled release policy still authorizes publishing")
	}
}

func TestSEOUnpricedImageProfile(t *testing.T) {
	d := seoModelTestDB(t, scratchDSN(t, "seo_unpriced_image"))
	p := LLMProfile{Name: "Unpriced image model", Format: "openai", Model: "fixture-unpriced", APIKey: "local-fixture",
		ImageGeneration: true}
	id, err := d.SaveProfile(&p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.ProfileByID(id)
	if err != nil || got == nil || !got.ImageGeneration || !got.PoolExclude || got.PriceImageMicros != 0 {
		t.Fatalf("optional pricing changed image profile capability or pool exclusion: %v", err)
	}
	p.PriceImageMicros = -1
	if _, err := d.SaveProfile(&p); !errors.Is(err, ErrLLMProfileImageCapability) {
		t.Fatalf("negative image price accepted: %v", err)
	}
}
