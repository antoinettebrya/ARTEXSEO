package db

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func seoModelTestDB(t *testing.T, dsn string) *DB {
	t.Helper()
	d, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	before, beforeTrace := activeSecretBox.Load(), trafficTraceKey.Load()
	t.Cleanup(func() {
		activeSecretBox.Store(before)
		trafficTraceKey.Store(beforeTrace)
	})
	t.Setenv(secretKeyEnv, hex.EncodeToString(testSecretKey))
	if err := d.InitSecrets(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSEOModelSnapshotPinsProfileAndBudgets(t *testing.T) {
	d := seoModelTestDB(t, scratchDSN(t, "seo_snapshot"))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	primary := LLMProfile{
		Name: "primary", Format: "openai", Model: "model-at-admission", APIKey: "fixture-secret-original",
		Proxy: "https://test:fixture-proxy-secret@proxy.example", MaxTokens: 64, PriceInputPerM: 2.5,
		RatePerSecond: 3, RatePerMinute: 42, ContextWindowK: 16, Retry: RetryOverride{Connect: RetryRule{Attempts: 2}},
	}
	id, err := d.SaveProfile(&primary)
	if err != nil {
		t.Fatal(err)
	}
	primary.ID = id
	backup, err := d.SaveProfile(&LLMProfile{Name: "backup", Format: "ollama", Model: "backup-model"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetLLMRetryPolicy(LLMRetryPolicy{Connect: RetryRule{Attempts: 4, IntervalMS: 120}}); err != nil {
		t.Fatal(err)
	}
	binding, err := d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: "seo_qa", PrimaryProfileID: id, BackupProfileIDs: []int64{backup}})
	if err != nil || binding.Revision != 1 {
		t.Fatalf("binding = %+v, %v", binding, err)
	}
	_, err = d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: "seo_reverse", PrimaryProfileID: backup, BackupProfileIDs: []int64{id}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.SaveSEOModelBinding(ctx, SEOModelBinding{Role: "seo_duplicate", PrimaryProfileID: id, BackupProfileIDs: []int64{id}})
	if !errors.Is(err, ErrSEOModelBindingInvalid) {
		t.Fatalf("duplicate binding: %v", err)
	}
	budget := SEOModelBudget{TaskTokens: 1200, StageTokens: 300, MaxOutputTokens: 80, TimeoutSeconds: 20}
	if _, err := d.FreezeSEOModelBinding(ctx, binding.Role, SEOModelBudget{}); !errors.Is(err, ErrSEOModelBudget) {
		t.Fatalf("empty budget: %v", err)
	}
	// Both roles freeze the same versions at once with reversed preferences.
	type admission struct {
		snapshot SEOModelSnapshot
		err      error
	}
	reverse := make(chan admission, 1)
	go func() {
		snapshot, err := d.FreezeSEOModelBinding(ctx, "seo_reverse", budget)
		reverse <- admission{snapshot, err}
	}()
	snapshot, err := d.FreezeSEOModelBinding(ctx, binding.Role, budget)
	other := <-reverse
	if err != nil || other.err != nil || len(snapshot.Candidates) != 2 || len(other.snapshot.Candidates) != 2 {
		t.Fatalf("admission: %v, %v", err, other.err)
	}
	pinned := snapshot.Candidates[0]
	if snapshot.Budget != budget || pinned.ProfileID != id || snapshot.Candidates[1].ProfileID != backup ||
		other.snapshot.Candidates[0].ProfileID != backup || pinned.MaxOutputTokens != 64 ||
		pinned.Price.Currency != "EUR" || pinned.Price.InputPerM != 2.5 || pinned.RatePerMinute != 42 ||
		pinned.Retry.Connect != (RetryRule{Attempts: 2, IntervalMS: 120}) {
		t.Fatalf("wrong immutable selection: %+v", snapshot)
	}
	safeJSON, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{primary.APIKey, primary.Proxy, "fixture-proxy-secret"} {
		if strings.Contains(string(safeJSON), secret) {
			t.Fatal("task snapshot contains a credential")
		}
	}
	var versionCount int
	var sealed string
	if err := d.QueryRow(`SELECT count(*),min(sealed_profile) FROM llm_profile_versions WHERE profile_id=$1`, id).Scan(&versionCount, &sealed); err != nil {
		t.Fatal(err)
	}
	if versionCount != 1 || !isEncrypted(sealed) || strings.Contains(sealed, primary.APIKey) {
		t.Fatal("shared profile revision was not stored once as ciphertext")
	}

	primary.Model, primary.APIKey, primary.PriceInputPerM = "model-after-edit", "", 9
	if _, err := d.SaveProfile(&primary); err != nil {
		t.Fatal(err)
	}
	resolved, err := d.ResolveSEOProfile(ctx, pinned.SEOProfileRef)
	if err != nil || resolved.Model != "model-at-admission" || resolved.PriceInputPerM != 2.5 ||
		resolved.APIKey != "fixture-secret-original" || resolved.Proxy != primary.Proxy {
		t.Fatalf("saved revision did not survive an ordinary edit: %v", err)
	}
	next, err := d.FreezeSEOModelBinding(ctx, binding.Role, budget)
	if err != nil || len(next.Candidates) != 2 || next.Candidates[0].ProfileRevision <= pinned.ProfileRevision ||
		next.Candidates[0].Model != "model-after-edit" || next.Candidates[0].Price.InputPerM != 9 {
		t.Fatalf("new admission did not use the new edition: %+v, %v", next, err)
	}

	if _, err := d.Exec(`ALTER TABLE llm_profiles ADD CHECK (price_input_per_m <= 50)`); err != nil {
		t.Fatal(err)
	}
	primary.Model, primary.PriceInputPerM = "must-not-publish", 51
	if _, err := d.SaveProfile(&primary); err == nil {
		t.Fatal("invalid price unexpectedly committed")
	}
	unchanged, err := d.FreezeSEOModelBinding(ctx, binding.Role, budget)
	if err != nil || len(unchanged.Candidates) != 2 ||
		unchanged.Candidates[0].SEOProfileRef != next.Candidates[0].SEOProfileRef ||
		unchanged.Candidates[0].Model != "model-after-edit" || unchanged.Candidates[0].Price.InputPerM != 9 {
		t.Fatalf("failed save published a partial revision: %+v, %v", unchanged, err)
	}

	if err := d.RevokeSEOProfile(ctx, id); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []SEOModelCandidate{pinned, next.Candidates[0]} {
		if _, err := d.ResolveSEOProfile(ctx, candidate.SEOProfileRef); !errors.Is(err, ErrSEOModelUnavailable) {
			t.Fatalf("revoked revision should be inaccessible: %v", err)
		}
	}
	after, err := d.FreezeSEOModelBinding(ctx, binding.Role, budget)
	if err != nil || len(after.Candidates) != 1 || after.Candidates[0].ProfileID != backup {
		t.Fatalf("revocation did not limit admission to the allowed backup: %+v, %v", after, err)
	}
	if current, err := d.ProfileByID(id); err != nil || current.APIKey != "fixture-secret-original" {
		t.Fatalf("SEO revocation changed the original Profile path: %v", err)
	}
}

func TestSEOModelBindingMigratesLegacyRoleWithoutRewritingHistory(t *testing.T) {
	dsn := scratchDSN(t, "seo_legacy")
	ctx := context.Background()
	migrations, err := loadMigrations(migrationsFS())
	if err != nil {
		t.Fatal(err)
	}
	previousSchema := fstest.MapFS{}
	for _, m := range migrations {
		if m.version < 16 {
			previousSchema[m.name] = &fstest.MapFile{Data: []byte(m.sql)}
		}
	}
	previous, err := openWithMigrations(dsn, previousSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	if _, err := previous.Exec(`
CREATE SCHEMA seo;
CREATE TABLE seo.agents (key TEXT PRIMARY KEY, revision INT NOT NULL, config JSONB NOT NULL);
CREATE TABLE seo.tasks (id TEXT PRIMARY KEY, record JSONB NOT NULL);
CREATE TABLE seo.platform_connections (kind TEXT PRIMARY KEY, settings JSONB NOT NULL);
INSERT INTO seo.agents VALUES ('seo_researcher',4,'{"model_connection_id":"2a7d0766-c834-4726-9995-2b337513c5f0","model_provider":"openai","model":"legacy-model"}');
INSERT INTO seo.tasks VALUES ('legacy-task','{"role_configs":{"seo_researcher":{"model_connection_revision":3,"token_budget":900}}}');
INSERT INTO seo.platform_connections VALUES ('model','{"revision":3}'), ('gsc','{"revision":7}'), ('dataforseo','{"revision":9}');
`); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := previous.QueryRow(`INSERT INTO llm_profiles(name,format,model,api_key)
VALUES ('original registry profile','openai','legacy-model','fixture-key') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := previous.Close(); err != nil {
		t.Fatal(err)
	}
	d := seoModelTestDB(t, dsn)
	readHistory := func() (string, string) {
		t.Helper()
		var task, sources string
		if err := d.QueryRow(`SELECT record::text FROM seo.tasks WHERE id='legacy-task'`).Scan(&task); err != nil {
			t.Fatal(err)
		}
		if err := d.QueryRow(`SELECT jsonb_object_agg(kind, settings)::text FROM seo.platform_connections`).Scan(&sources); err != nil {
			t.Fatal(err)
		}
		return task, sources
	}
	oldTask, oldSources := readHistory()
	legacy, err := d.SEOLegacyModelRoles(ctx)
	if err != nil || len(legacy) != 1 || legacy[0].Revision != 4 || legacy[0].Model != "legacy-model" {
		t.Fatalf("legacy preview: %+v, %v", legacy, err)
	}
	original, err := d.ProfileByID(id)
	if err != nil || original == nil || original.APIKey != "fixture-key" {
		t.Fatalf("original Profile did not survive the upgrade: %v", err)
	}
	request := SEOModelBinding{Role: "seo_researcher", PrimaryProfileID: id, LegacyRoleRevision: 3}
	if _, err := d.SaveSEOModelBinding(ctx, request); !errors.Is(err, ErrSEOModelBindingConflict) {
		t.Fatalf("stale legacy preview: %v", err)
	}
	request.LegacyRoleRevision = 4
	binding, err := d.SaveSEOModelBinding(ctx, request)
	if err != nil || binding.Revision != 1 || binding.LegacyRoleRevision != 4 {
		t.Fatalf("legacy binding: %+v, %v", binding, err)
	}
	if _, err := d.SaveSEOModelBinding(ctx, request); !errors.Is(err, ErrSEOModelBindingConflict) {
		t.Fatalf("stale edit: %v", err)
	}
	legacyAfter, err := d.SEOLegacyModelRoles(ctx)
	taskAfter, sourcesAfter := readHistory()
	if err != nil || len(legacyAfter) != 1 || legacyAfter[0] != legacy[0] || taskAfter != oldTask || sourcesAfter != oldSources {
		t.Fatalf("legacy roles, task history or data-source records changed: %v", err)
	}
}
