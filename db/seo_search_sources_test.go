package db

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSEOSearchSourceReportsIndependentKindProgressAndSharedRetry(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "search_source_progress")
	ctx := t.Context()
	owner := SEOBridgeMember{ID: uuid.NewString(), Role: "site_owner", Revision: 1}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := f.d.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at)
VALUES($1,'search-source-owner','$argon2id$v=19$fixture',now())`, owner.ID)
	exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES($1,$2,'site_owner',now(),now())`, f.site, owner.ID)
	change := SEOSearchSourceChange{Enabled: true, IntervalHours: 24,
		Settings: SEOSearchSettings{LocationCode: 2840, LanguageCode: "en", Device: "desktop",
			Keywords: []string{"indexed topic"}, Seeds: []string{"indexing"}},
		Credentials: &SEOSearchCredentials{Login: "fixture@example.test", Password: "fixture-only"},
	}
	save := func(input SEOSearchSourceChange) error {
		t.Helper()
		tx, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
		if err != nil {
			return err
		}
		defer tx.Close()
		if err := tx.SaveSearchSource(owner, "market", input); err != nil {
			return err
		}
		return tx.Commit()
	}
	for _, invalidKeyword := range []string{strings.Repeat("搜", 81), "one two three four five six seven eight nine ten eleven"} {
		bad := change
		bad.Settings.Keywords = []string{invalidKeyword}
		if err := save(bad); !errors.Is(err, ErrSEOTaskInput) {
			t.Fatalf("unsupported Ads keyword accepted: %v", err)
		}
	}
	if err := save(change); err != nil {
		t.Fatal(err)
	}
	read := func() SEOSearchSource {
		t.Helper()
		tx, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		sources, err := tx.SearchSources()
		if err != nil {
			t.Fatal(err)
		}
		for _, source := range sources {
			if source.Source == "market" {
				return source
			}
		}
		t.Fatal("configured market source missing")
		return SEOSearchSource{}
	}
	first := read()
	if first.Status != "unverified" || first.NextAt != nil || first.LastSuccess != nil || len(first.Items) != 3 {
		t.Fatalf("saved unverified configuration appeared active: %+v", first)
	}

	tx, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	items := []SEOSearchItem{
		{Source: "market", Revision: 1, Kind: "keyword_metrics", Fingerprint: "metrics"},
		{Source: "market", Revision: 1, Kind: "serp", Fingerprint: "serp"},
		{Source: "market", Revision: 1, Kind: "keyword_suggestions", Fingerprint: "suggestions"},
	}
	if err := saveSEOSearchPlan(ctx, tx, f.site, f.seoID, true, items); err != nil {
		t.Fatal(err)
	}
	stage := workflowSystemStage(SEOSearchStage, SEOResearchRole, "Prepare search evidence", []string{"/"}, 1, nil)
	stage.ContractVersion, stage.TokenBudget = seoHostStageContract, 0
	if err := insertSEOWorkflowStage(ctx, tx, f.site, f.seoID, f.task.ID, f.task.ExplorationID, 0,
		SEOSearchStage, 1, 1, stage, SEOModelSnapshot{}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	pending := read()
	if pending.TaskID != f.seoID || pending.Status != "queued" || !pending.ActiveTask || pending.LastSuccess != nil {
		t.Fatalf("queued source was reported fresh or lost its shared task: %+v", pending)
	}
	retryAt := time.Date(2040, time.January, 2, 3, 4, 5, 0, time.UTC)
	exec(`INSERT INTO seo.host_stage_retries(stage_id,ready_at,category,reason)
SELECT id,$2,'search_evidence_waiting','market_account_busy' FROM seo.task_stages
WHERE (site_id,seo_task_id,stage_type)=($1,$3,'search_sync')`, f.site, retryAt, f.seoID)
	metrics, serp, suggestions := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO seo.search_sync_attempts
(id,site_id,task_id,source,revision,kind,fingerprint,claim_hash,requested,state,reason,started_at,finished_at)
VALUES ($3,$1,$2,'market',1,'keyword_metrics','metrics','claim','{}','ready','',clock_timestamp()-INTERVAL '30 hours',clock_timestamp()-INTERVAL '30 hours'),
 ($4,$1,$2,'market',1,'serp','serp','claim','{}','failed','dataforseo_task_rejected',clock_timestamp()-INTERVAL '2 hours',clock_timestamp()-INTERVAL '2 hours'),
 ($5,$1,$2,'market',1,'keyword_suggestions','suggestions','claim','{}','waiting','market_account_busy',clock_timestamp(),clock_timestamp())`,
		f.site, f.seoID, metrics, serp, suggestions)
	exec(`INSERT INTO seo.search_archive_versions(id,site_id,source,revision,kind,fingerprint,status,requested,version,captured_at)
SELECT id,site_id,source,revision,kind,fingerprint,'ready',requested,'{}',finished_at
FROM seo.search_sync_attempts WHERE id=$1`, metrics)
	current := read()
	if current.Status != "waiting" || current.Reason != "market_account_busy" || current.NextAt == nil ||
		!current.NextAt.Equal(retryAt) || current.LastSuccess == nil || len(current.Items) != 3 {
		t.Fatalf("source suppressed scheduler or historical archive timing: %+v", current)
	}
	if metric, organic, expansion := current.Items[0], current.Items[1], current.Items[2]; metric.Kind != "keyword_metrics" ||
		metric.Status != "stale" || metric.LastSuccess == nil || metric.NextAt != nil ||
		organic.Kind != "serp" || organic.Status != "failed" || organic.Reason != "dataforseo_task_rejected" || organic.LastSuccess != nil ||
		expansion.Kind != "keyword_suggestions" || expansion.Status != "waiting" || expansion.NextAt == nil || !expansion.NextAt.Equal(retryAt) {
		t.Fatalf("the new search kind attempt obscured independent data states: %+v", current.Items)
	}
	exec(`UPDATE seo.sites SET status='paused' WHERE id=$1`, f.site)
	paused := read()
	if paused.Status != "paused" || paused.NextAt != nil || paused.LastSuccess == nil {
		t.Fatalf("paused source exposed an executable retry or lost evidence: %+v", paused)
	}
	change.ExpectedRevision, change.Credentials = 1, nil
	if err := save(change); !errors.Is(err, ErrSEOBridgeDenied) {
		t.Fatalf("paused site enabled a new search configuration: %v", err)
	}
	change.Enabled = false
	if err := save(change); err != nil {
		t.Fatalf("paused site denied source revocation: %v", err)
	}
	if disabled := read(); disabled.Status != "disabled" || disabled.Revision != 2 || disabled.NextAt != nil {
		t.Fatalf("source not disabled on its new revision: %+v", disabled)
	}
}
