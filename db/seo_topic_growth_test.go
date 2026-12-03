package db

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func TestSEOTopicPolicyVersionsAndIdentity(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_topic_history")
	ctx := t.Context()
	owner := SEOBridgeMember{ID: uuid.NewString(), Role: "site_owner", Revision: 1}
	if _, err := f.d.ExecContext(ctx, `INSERT INTO seo.accounts(id,login,password_hash,created_at)
VALUES($1,'topic-fixture-owner','$argon2id$v=19$fixture',now())`, owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.ExecContext(ctx, `INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES($1,$2,'site_owner',now(),now())`, f.site, owner.ID); err != nil {
		t.Fatal(err)
	}
	settings := SEOTopicGrowthSettings{AutoDiscover: true, AutoAdmit: true, Business: "产业内容",
		Seeds: []string{"搜索优化"}, Language: "zh-cn", Market: "cn", ContentType: "article", Timezone: "Asia/Shanghai",
		CreateRules: []wordpress.CreateRule{{Prefix: "/guides/"}}, DailyNewTopics: 4, Backlog: 8, IntervalHours: 24,
		EvidenceMaxAgeHours: 72, RequiredEvidence: []string{"keyword_suggestions"}}
	save := func(expected int, input SEOTopicGrowthSettings) *SEOTopicGrowthPolicy {
		t.Helper()
		tx, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		policy, err := tx.SaveSEOTopicGrowth(owner, SEOTopicGrowthChange{Revision: expected, Settings: input})
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return policy
	}
	first := save(0, settings)
	if first.Revision != 1 || !first.Settings.AutoAdmit {
		t.Fatalf("wrong first growth policy: %+v", first)
	}
	due, err := f.d.DueSEOTopicDiscoverySites(ctx)
	if err != nil || len(due) != 0 {
		t.Fatalf("research was scheduled while site is busy: %+v %v", due, err)
	}
	tx, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := saveSEOTopicResearchRun(ctx, tx, f.site, f.seoID, first); err != nil {
		t.Fatal(err)
	}
	budget := SEOModelBudget{TaskTokens: SEOWorkflowTaskCap, StageTokens: seoTopicStageTokens, MaxOutputTokens: 512, TimeoutSeconds: 30}
	models := map[string]SEOModelSnapshot{
		SEOResearchRole: {Version: 1, Role: SEOResearchRole, Budget: budget},
		SEOReviewerRole: {Version: 1, Role: SEOReviewerRole, Budget: budget},
	}
	if err := seedSEOTopicStages(ctx, tx, f.site, f.seoID, f.task, []string{"/"}, nil, models); err != nil {
		t.Fatal(err)
	}
	var research, qa string
	if err := tx.QueryRowContext(ctx, `SELECT
MAX(id::text) FILTER(WHERE stage_type='topic_research'),MAX(id::text) FILTER(WHERE stage_type='topic_qa')
FROM seo.task_stages WHERE (site_id,seo_task_id)=($1,$2)`, f.site, f.seoID).Scan(&research, &qa); err != nil {
		t.Fatal(err)
	}
	candidate := SEOTopicCandidate{Keyword: "SEO 优化指南", LongTails: []string{"搜索引擎优化 教程"}, Title: "手册", Path: "/guides/first/"}
	keys := topicKeywordKeys(candidate)
	id, err := findSEOTopicIdentity(ctx, tx, f.site, "zh-cn", "cn", keys, "")
	if err != nil {
		t.Fatal(err)
	}
	version := SEOTopicVersion{ID: id, PolicyRevision: 1, TaskID: f.seoID, CreatedAt: time.Now(), Language: "zh-cn", Market: "cn",
		Candidate: candidate, QA: SEOTopicQA{Outcome: "approved", Recommendation: "create_new", Reason: "有独立选题价值"},
		AdmissionDecision: &SEOTopicQA{Outcome: "deferred", Recommendation: "defer", Reason: "topic_evidence_not_ready"}}
	if err := insertSEOTopicVersion(ctx, tx, f.site, version, research, qa, keys); err != nil {
		t.Fatal(err)
	}
	actual, err := readSEOTopicVersion(ctx, tx, f.site, id, 1)
	if err != nil || actual.QA.Outcome != "approved" || actual.admissionDecision().Outcome != "deferred" {
		t.Fatalf("model QA and deterministic decision conflated: %+v %v", actual, err)
	}
	changed := SEOTopicCandidate{Keyword: "搜索引擎优化优化手册", Title: "换标题", Path: "/guides/other/"}
	reused, err := findSEOTopicIdentity(ctx, tx, f.site, "zh-cn", "cn", topicKeywordKeys(changed), "")
	if err != nil || reused != id {
		t.Fatalf("same keyword with different title/slug escaped topic identity: %q %v", reused, err)
	}
	separate, err := findSEOTopicIdentity(ctx, tx, f.site, "zh-cn", "sg", topicKeywordKeys(changed), "")
	if err != nil || separate == id {
		t.Fatalf("topic alias crossed markets: %q %v", separate, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	list, err := f.d.BeginSEOBridge(ctx, f.site, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	page, err := list.SEOTopics("", 1)
	list.Close()
	if err != nil || len(page.Topics) != 1 || page.Topics[0].ID != id || page.Topics[0].AdmissionDecision == nil || page.NextAfter != "" {
		t.Fatalf("topic findings projection: %+v %v", page, err)
	}
	if _, err := f.d.ExecContext(ctx, `UPDATE seo.topic_versions SET recommendation='create_new' WHERE topic_id=$1`, id); err == nil {
		t.Fatal("reviewed topic history was mutable")
	}
	settings.AutoAdmit, settings.AutoDiscover = false, false
	save(1, settings)
	frozen, err := f.d.BuildSEOTopicInput(ctx, f.site, f.seoID)
	if err != nil || !frozen.Growth.AutoDiscover {
		t.Fatalf("old topic snapshot changed: %+v %v", frozen, err)
	}
	check, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Rollback()
	if err := requireSEOTopicAuthority(ctx, check, f.site, f.seoID); !errors.Is(err, ErrSEOAutonomousPolicy) {
		t.Fatalf("superseded topic work retained authorization: %v", err)
	}
}

func TestSEOTopicCoverageSearchesSiteBeyondSample(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_topic_full_coverage")
	ctx := t.Context()
	other := SEOSite{ID: "other", Name: "Other", Origin: "https://other.example", Pages: []string{"/"}}
	if _, err := f.d.RegisterSEOSite(ctx, other); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.d.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO seo.pages (id,site_id,url_key,created_at,captured_at,record)
SELECT 'coverage-filler-'||n,$1,'/archive-'||lpad(n::text,3,'0')||'/',now(),now(),'{}'::jsonb FROM generate_series(1,60) n`, f.site)
	exec(`INSERT INTO seo.pages (id,site_id,url_key,created_at,captured_at,record)
VALUES ('related',$1,'https://workflow.example/z-covered/',now(),now(),'{}'),
 ('foreign',$2,'/foreign/',now(),now(),'{}')`, f.site, other.ID)
	exec(`INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record) VALUES
 ('related-v',$1,'related',now(),'{"signals":{"title":"WordPress 迁移指南","heading":"备份及域名切换"}}'),
 ('foreign-v',$2,'foreign',now(),'{"signals":{"title":"WordPress 迁移指南","heading":"备份及域名切换"}}')`, f.site, other.ID)
	exec(`UPDATE seo.pages SET latest_version_id=id||'-v' WHERE id IN ('related','foreign')`)
	exec(`INSERT INTO seo.optimization_opportunities(site_id,id,rule,state,revision,first_seen_at,record)
SELECT $1,'filler-'||n,'topic','new',1,now(),
 '{"language":"zh-cn","market":"cn","candidate":{"keyword":"扫地机","suggested_path":"/appliance/"}}'
FROM generate_series(1,30) n`, f.site)
	exec(`INSERT INTO seo.optimization_opportunities(site_id,id,rule,state,revision,first_seen_at,record)
VALUES($1,'pending-overlap','topic','new',1,now()-interval '2 days',
 '{"language":"zh-cn","market":"cn","candidate":{"keyword":"WordPress 迁移","long_tail_cluster":["网站备份与迁移"],"intent":"informational","suggested_path":"/wp-move/"}}')`, f.site)
	input := SEOTopicInput{Growth: SEOTopicGrowthSettings{Language: "zh-cn", Market: "cn"}, Candidates: []SEOTopicCandidate{
		{Keyword: "WordPress 迁移", Intent: "informational", Title: "WordPress 网站换域名", LongTails: []string{"域名切换"}},
	}}
	if err := f.d.RankSEOTopicCoverage(ctx, f.site, &input); err != nil {
		t.Fatal(err)
	}
	if len(input.KnownPages) != 1 || input.KnownPages[0].Path != "/z-covered/" || input.KnownPages[0].Context == "" ||
		len(input.Neighbors) != 1 || input.Neighbors[0].ID != "pending-overlap" {
		t.Fatalf("ranked review did not retain the related page and pending topic: %+v", input)
	}
	result := SEOTopicQAResult{Reviews: []SEOTopicQA{{Outcome: "approved", Recommendation: "update_existing", CoveragePaths: []string{"/z-covered/"}, Reason: "已覆盖相同意图"}}}
	if !ValidSEOTopicQA(result, &input) {
		t.Fatal("independent reviewer could not cite a ranked page")
	}
}

func TestSEOTopicStaleAndConflictingBacklogReopens(t *testing.T) {
	f := newWorkflowLedgerFixture(t, "seo_topic_reopen")
	ctx := t.Context()
	owner := uuid.NewString()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.d.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES($1,'topic-reopen-owner','$argon2id$v=19$fixture',now())`, owner)
	exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at) VALUES($1,$2,'site_owner',now(),now())`, f.site, owner)
	settings := SEOTopicGrowthSettings{AutoDiscover: true, AutoAdmit: true, Backlog: 3, IntervalHours: 24, EvidenceMaxAgeHours: 4, RequiredEvidence: []string{"keyword_suggestions"}}
	policy, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO seo.topic_growth_versions(site_id,revision,owner_id,membership_revision,auto_discover,auto_admit,settings,created_at)
VALUES($1,1,$2,1,true,true,$3,now()-interval '1 day')`, f.site, owner, policy)
	exec(`INSERT INTO seo.search_source_versions(site_id,source,revision,owner_id,membership_revision,enabled,interval_hours,settings,credential)
VALUES($1,'market',1,$2,1,true,24,'{}','fixture'),($1,'pages',1,$2,1,true,24,'{}',NULL),($1,'pages',2,$2,1,true,24,'{}',NULL)`, f.site, owner)
	exec(`INSERT INTO seo.topic_research_runs (site_id,task_id,policy_revision,context) VALUES($1,$2,1,'{}')`, f.site, f.seoID)
	tx, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	budget := SEOModelBudget{TaskTokens: SEOWorkflowTaskCap, StageTokens: seoTopicStageTokens, MaxOutputTokens: 512, TimeoutSeconds: 30}
	models := map[string]SEOModelSnapshot{
		SEOResearchRole: {Version: 1, Role: SEOResearchRole, Budget: budget},
		SEOReviewerRole: {Version: 1, Role: SEOReviewerRole, Budget: budget},
	}
	if err := seedSEOTopicStages(ctx, tx, f.site, f.seoID, f.task, []string{"/"}, nil, models); err != nil {
		t.Fatal(err)
	}
	var research, qa string
	if err := tx.QueryRowContext(ctx, `SELECT MAX(id::text) FILTER(WHERE stage_type='topic_research'),
MAX(id::text) FILTER(WHERE stage_type='topic_qa') FROM seo.task_stages WHERE (site_id,seo_task_id)=($1,$2)`, f.site, f.seoID).Scan(&research, &qa); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ name, source, age, reason string }{
		{"contested", "market", "1 hour", "topic_target_already_exists"},
		{"expired", "market", "8 hours", "topic_evidence_expired"},
		{"stale-source", "pages", "1 hour", "topic_evidence_source_changed"},
		{"update-existing", "market", "1 hour", ""},
	} {
		archive := uuid.NewString()
		exec(`INSERT INTO seo.search_sync_attempts(id,site_id,task_id,source,revision,kind,fingerprint,claim_hash,requested,state)
VALUES($1,$2,$3,$4,1,'keyword_suggestions',$5,'fixture','{}','ready')`, archive, f.site, f.seoID, entry.source, entry.name)
		exec(`INSERT INTO seo.search_archive_versions(id,site_id,source,revision,kind,fingerprint,status,requested,captured_at,version)
VALUES($1,$2,$3,1,'keyword_suggestions',$4,'ready','{}',now()-$5::interval,'{}')`, archive, f.site, entry.source, entry.name, entry.age)
		tx, err := f.d.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		version := SEOTopicVersion{ID: entry.name, PolicyRevision: 1, TaskID: f.seoID, CreatedAt: time.Now(), Language: "zh-cn", Market: "cn",
			Candidate: SEOTopicCandidate{Keyword: entry.name, Path: "/guides/" + entry.name + "/", EvidenceIDs: []string{archive}},
			QA:        SEOTopicQA{Outcome: "approved", Recommendation: "create_new"}}
		if entry.name == "update-existing" {
			version.QA.Recommendation, version.QA.CoveragePaths = "update_existing", []string{"/news"}
		}
		if err := insertSEOTopicVersion(ctx, tx, f.site, version, research, qa, []string{entry.name}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if entry.name == "contested" {
			if err := f.d.DeferSEOTopic(ctx, SEOTopicAdmissionRequest{Site: f.site, Topic: entry.name, Version: 1}, entry.reason, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	exec(`UPDATE seo.tasks SET state='completed' WHERE (site_id,id)=($1,$2)`, f.site, f.seoID)
	if _, err := f.d.DueSEOTopicAdmissions(ctx); err != nil {
		t.Fatal(err)
	}
	if due, err := f.d.DueSEOTopicDiscoverySites(ctx); err != nil || len(due) != 1 || due[0].Site != f.site || !seoIdempotencyKey.MatchString(due[0].Key) {
		t.Fatalf("the stale backlog still blocks research: %+v %v", due, err)
	}
	read, err := f.d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Rollback()
	recheck, err := buildSEOTopicRechecks(ctx, read, f.site, 1)
	if err != nil || len(recheck) != 3 {
		t.Fatalf("missing recheck context: %+v %v", recheck, err)
	}
	for _, reason := range []string{"topic_target_already_exists", "topic_evidence_expired", "topic_evidence_source_changed"} {
		if !slices.ContainsFunc(recheck, func(item SEOTopicRecheck) bool { return item.Reason == reason }) {
			t.Fatalf("missing cause %s in %+v", reason, recheck)
		}
	}
	update := &SEOPageUpdateAdmission{Site: f.site, Path: "/news"}
	topic := []SEOPageTopicEvidence{{ID: "update-existing", Revision: 1}}
	if err := requireSEOPageTopicProof(ctx, read, update, 4, topic); err != nil {
		t.Fatalf("current independent topic approval rejected for the reviewed path: %v", err)
	}
	update.Path = "/other/"
	if err := requireSEOPageTopicProof(ctx, read, update, 4, topic); !errors.Is(err, ErrSEOPageUpdateStale) {
		t.Fatalf("topic evidence authorized an unreviewed path: %v", err)
	}
}

func TestSEOTopicAdmissionEvidenceRespectsCoverageAndFreshness(t *testing.T) {
	now := time.Now()
	fresh := now.Add(-time.Hour)
	input := &SEOTopicInput{Growth: SEOTopicGrowthSettings{EvidenceMaxAgeHours: 4, RequiredEvidence: []string{"keyword_suggestions"},
		CreateRules: []wordpress.CreateRule{{Prefix: "/guides/"}}}, KnownPages: []SEOTopicPage{{Path: "/guides/old/"}},
		Evidence: []SEOSearchArchive{{SEOSearchItem: SEOSearchItem{Kind: "keyword_suggestions"}, VersionID: "archive", Status: "ready", CapturedAt: &fresh}}}
	candidate := SEOTopicCandidate{Recommendation: "create_new", Path: "/guides/fresh/", EvidenceIDs: []string{"archive"}}
	qa := SEOTopicQA{Outcome: "approved", Recommendation: "create_new"}
	if result := validateSEOTopicAdmissionEvidence(candidate, qa, input, now); result.Outcome != "approved" {
		t.Fatalf("fresh market evidence required GSC: %+v", result)
	}
	if result := validateSEOTopicAdmissionEvidence(candidate, qa, input, now.Add(5*time.Hour)); result.Reason != "topic_evidence_not_ready" {
		t.Fatalf("stale evidence was not deferred: %+v", result)
	}
	input.Evidence[0].Status = "empty"
	if result := validateSEOTopicAdmissionEvidence(candidate, qa, input, now); result.Reason != "topic_evidence_not_ready" {
		t.Fatalf("empty provider report could authorize a new topic: %+v", result)
	}
	candidate.Path = "/guides/old"
	if result := validateSEOTopicAdmissionEvidence(candidate, qa, input, now); result.Reason != "topic_has_existing_coverage" {
		t.Fatalf("existing path was treated as a new topic: %+v", result)
	}
	qa.CoveragePaths, qa.Recommendation = []string{"/guides/old/"}, "update_existing"
	result := validateSEOTopicAdmissionEvidence(candidate, qa, input, now)
	if result.Recommendation != "update_existing" || !slices.Equal(result.CoveragePaths, qa.CoveragePaths) {
		t.Fatalf("existing coverage recommendation was lost: %+v", result)
	}
}
