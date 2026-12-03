package db

import (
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
