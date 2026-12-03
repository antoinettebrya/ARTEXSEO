package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Autumn-27/artex/internal/wordpress"
	"golang.org/x/text/unicode/norm"
)

const (
	SEOTopicResearchStage   = "topic_research"
	SEOTopicQAStage         = "topic_qa"
	SEOTopicContractVersion = 6
	seoTopicStageTokens     = 18000
)

var (
	ErrSEOTopicEvidence = errors.New("topic_evidence_not_ready")
	seoTopicLocale      = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
)

func IsSEOTopicStage(kind string) bool {
	return kind == SEOTopicResearchStage || kind == SEOTopicQAStage
}

type SEOTopicGrowthSettings struct {
	AutoDiscover        bool                   `json:"auto_discover_topics"`
	AutoAdmit           bool                   `json:"auto_admit_topics"`
	Business            string                 `json:"business_scope"`
	Seeds               []string               `json:"seeds"`
	Language            string                 `json:"language"`
	Market              string                 `json:"market"`
	ContentType         string                 `json:"content_type"`
	CreateRules         []wordpress.CreateRule `json:"create_rules"`
	DailyNewTopics      int                    `json:"max_daily_new_topics"`
	Backlog             int                    `json:"backlog_limit"`
	IntervalHours       int                    `json:"interval_hours"`
	EvidenceMaxAgeHours int                    `json:"evidence_max_age_hours"`
	RequiredEvidence    []string               `json:"required_evidence"`
	Timezone            string                 `json:"timezone"`
}

type SEOTopicGrowthPolicy struct {
	Site               string                 `json:"site_id"`
	Revision           int                    `json:"revision"`
	Owner              string                 `json:"actor_id"`
	MembershipRevision int                    `json:"membership_revision"`
	CreatedAt          time.Time              `json:"created_at"`
	Settings           SEOTopicGrowthSettings `json:"settings"`
}

type SEOTopicGrowthChange struct {
	Revision int                    `json:"expected_revision"`
	Settings SEOTopicGrowthSettings `json:"settings"`
}

func topicEvidenceKind(kind string) bool {
	switch kind {
	case "search_analytics", "keyword_metrics", "keyword_suggestions", "serp", "public_page":
		return true
	}
	return false
}

func topicText(text string, maxBytes int) bool {
	return strings.TrimSpace(text) == text && text != "" && len(text) <= maxBytes &&
		!strings.ContainsFunc(text, unicode.IsControl)
}

func validSEOTopicGrowth(settings SEOTopicGrowthSettings) bool {
	if !settings.AutoDiscover {
		return !settings.AutoAdmit
	}
	if !topicText(settings.Business, 900) || !seoTopicLocale.MatchString(settings.Language) ||
		!seoTopicLocale.MatchString(settings.Market) || settings.ContentType != "article" ||
		len(settings.Seeds) < 1 || len(settings.Seeds) > 8 || len(settings.CreateRules) > 16 ||
		settings.IntervalHours < 1 || settings.IntervalHours > 720 ||
		settings.EvidenceMaxAgeHours < 1 || settings.EvidenceMaxAgeHours > 720 ||
		len(settings.RequiredEvidence) < 1 || len(settings.RequiredEvidence) > 5 ||
		settings.Timezone == "" || settings.Timezone == "Local" || len(settings.Timezone) > 64 {
		return false
	}
	if settings.AutoAdmit && (settings.DailyNewTopics < 1 || settings.DailyNewTopics > 30 ||
		settings.Backlog < 1 || settings.Backlog > 100 || len(settings.CreateRules) == 0) {
		return false
	}
	if _, err := time.LoadLocation(settings.Timezone); err != nil {
		return false
	}
	seedKeys := make(map[string]bool, len(settings.Seeds))
	for _, seed := range settings.Seeds {
		key := seoTopicKeywordKey(seed)
		if !topicText(seed, 160) || key == "" || seedKeys[key] {
			return false
		}
		seedKeys[key] = true
	}
	for i, rule := range settings.CreateRules {
		if !rule.Valid() || slices.Contains(settings.CreateRules[:i], rule) {
			return false
		}
	}
	for i, kind := range settings.RequiredEvidence {
		if !topicEvidenceKind(kind) || slices.Contains(settings.RequiredEvidence[:i], kind) {
			return false
		}
	}
	return true
}

const seoTopicGrowthColumns = `p.site_id,p.revision,p.owner_id,p.membership_revision,p.created_at,p.settings`

func scanSEOTopicGrowth(row seoRowScanner) (*SEOTopicGrowthPolicy, error) {
	var out SEOTopicGrowthPolicy
	var settings []byte
	err := row.Scan(&out.Site, &out.Revision, &out.Owner, &out.MembershipRevision, &out.CreatedAt, &settings)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, json.Unmarshal(settings, &out.Settings)
}

func readSEOTopicGrowthPolicy(ctx context.Context, q seoReadRow, site string) (*SEOTopicGrowthPolicy, error) {
	return scanSEOTopicGrowth(q.QueryRowContext(ctx, `SELECT `+seoTopicGrowthColumns+`
FROM seo.topic_growth_versions p WHERE p.site_id=$1 ORDER BY p.revision DESC LIMIT 1`, site))
}

func (x *SEOBridgeTx) SEOTopicGrowthPolicy() (*SEOTopicGrowthPolicy, error) {
	return readSEOTopicGrowthPolicy(x.ctx, x.q, x.Site.ID)
}

func (x *SEOBridgeTx) SaveSEOTopicGrowth(owner SEOBridgeMember, change SEOTopicGrowthChange) (*SEOTopicGrowthPolicy, error) {
	if !owner.Operator() || owner.ID == "" || owner.Revision < 1 {
		return nil, ErrSEOBridgeDenied
	}
	current, err := x.SEOTopicGrowthPolicy()
	if err != nil {
		return nil, err
	}
	if current == nil && change.Revision != 0 || current != nil && current.Revision != change.Revision {
		return nil, ErrSEOAutonomousConflict
	}
	settings := change.Settings
	if settings.AutoDiscover {
		settings.Business = strings.TrimSpace(settings.Business)
		settings.Language, settings.Market = strings.ToLower(strings.TrimSpace(settings.Language)), strings.ToLower(strings.TrimSpace(settings.Market))
		if settings.Timezone == "" {
			settings.Timezone = "UTC"
		}
	}
	if !validSEOTopicGrowth(settings) || settings.AutoDiscover && x.Site.Status != "active" {
		return nil, ErrSEOTaskInput
	}
	body, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	return scanSEOTopicGrowth(x.q.QueryRowContext(x.ctx, `INSERT INTO seo.topic_growth_versions AS p
(site_id,revision,owner_id,membership_revision,auto_discover,auto_admit,settings)
VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING `+seoTopicGrowthColumns,
		x.Site.ID, change.Revision+1, owner.ID, owner.Revision, settings.AutoDiscover, settings.AutoAdmit, body))
}

func (p *SEOTopicGrowthPolicy) currentOwner(ctx context.Context, q seoReadRow) error {
	var account string
	err := q.QueryRowContext(ctx, `SELECT m.account_id FROM seo.site_memberships m
JOIN seo.accounts a ON a.id=m.account_id AND a.status='active'
WHERE m.site_id=$1 AND m.account_id=$2 AND m.revision=$3 AND m.role='site_owner' AND m.revoked_at IS NULL
FOR SHARE OF m,a`, p.Site, p.Owner, p.MembershipRevision).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOAutonomousPolicy
	}
	return err
}

type SEOTopicPage struct {
	Path    string `json:"path"`
	Title   string `json:"title,omitempty"`
	Context string `json:"context,omitempty"`
	State   string `json:"state"`
}

type SEOTopicNeighbor struct {
	ID        string   `json:"topic_id"`
	Keyword   string   `json:"keyword"`
	LongTails []string `json:"long_tail_cluster"`
	Path      string   `json:"path,omitempty"`
	State     string   `json:"state"`
	Intent    string   `json:"intent,omitempty"`
}

type SEOTopicRecheck struct {
	ID      string `json:"topic_id"`
	Keyword string `json:"keyword"`
	Path    string `json:"previous_path"`
	Reason  string `json:"reason"`
}

type SEOTopicCandidate struct {
	Keyword        string   `json:"keyword"`
	LongTails      []string `json:"long_tail_cluster"`
	Title          string   `json:"title"`
	Intent         string   `json:"intent"`
	Relevance      string   `json:"relevance"`
	Recommendation string   `json:"recommendation"`
	Path           string   `json:"suggested_path"`
	EvidenceIDs    []string `json:"evidence_ids"`
	CoveragePaths  []string `json:"coverage_paths"`
	ScoreBasis     string   `json:"score_basis"`
	Assumptions    []string `json:"assumptions"`
}

type SEOTopicQA struct {
	Candidate        int      `json:"candidate"`
	Outcome          string   `json:"outcome"`
	Recommendation   string   `json:"recommendation"`
	CoveragePaths    []string `json:"coverage_paths"`
	DuplicateTopicID string   `json:"duplicate_topic_id"`
	Reason           string   `json:"reason"`
}

type SEOTopicInput struct {
	Growth     SEOTopicGrowthSettings `json:"growth"`
	KnownPages []SEOTopicPage         `json:"known_pages"`
	Neighbors  []SEOTopicNeighbor     `json:"existing_topics"`
	Evidence   []SEOSearchArchive     `json:"evidence"`
	Candidates []SEOTopicCandidate    `json:"candidates,omitempty"`
	Recheck    []SEOTopicRecheck      `json:"recheck_topics,omitempty"`
}

type SEOTopicVersion struct {
	ID                string            `json:"topic_id"`
	Revision          int               `json:"revision"`
	PolicyRevision    int               `json:"policy_revision"`
	TaskID            string            `json:"research_task_id"`
	CreatedAt         time.Time         `json:"created_at"`
	Language          string            `json:"language"`
	Market            string            `json:"market"`
	State             string            `json:"state,omitempty"`
	Candidate         SEOTopicCandidate `json:"candidate"`
	QA                SEOTopicQA        `json:"qa"`
	AdmissionDecision *SEOTopicQA       `json:"admission_decision,omitempty"`
	AdmittedTaskID    string            `json:"admitted_task_id,omitempty"`
	AdmissionReason   string            `json:"admission_reason,omitempty"`
	AdmissionNextAt   *time.Time        `json:"admission_next_attempt_at,omitempty"`
}

func (v SEOTopicVersion) admissionDecision() SEOTopicQA {
	if v.AdmissionDecision != nil {
		return *v.AdmissionDecision
	}
	return v.QA
}

func freezeSEOTopicModels(ctx context.Context, tx *sql.Tx, retry LLMRetryPolicy) (map[string]SEOModelSnapshot, error) {
	budget := SEOModelBudget{TaskTokens: SEOWorkflowTaskCap, StageTokens: seoTopicStageTokens,
		MaxOutputTokens: 2500, TimeoutSeconds: 60}
	models := make(map[string]SEOModelSnapshot, 2)
	for _, role := range []string{SEOResearchRole, SEOReviewerRole} {
		model, err := freezeSEOModelBinding(ctx, tx, role, budget, retry)
		if err != nil {
			return nil, err
		}
		if role == SEOReviewerRole {
			model.Candidates = slices.DeleteFunc(model.Candidates, func(candidate SEOModelCandidate) bool {
				return slices.ContainsFunc(models[SEOResearchRole].Candidates, func(research SEOModelCandidate) bool {
					return candidate.ProfileID == research.ProfileID || strings.EqualFold(candidate.Model, research.Model)
				})
			})
			if len(model.Candidates) == 0 {
				return nil, ErrSEOModelIndependence
			}
		}
		models[role] = model
	}
	return models, nil
}

func seedSEOTopicStages(ctx context.Context, tx *sql.Tx, site, task string, shared *Task, paths []string,
	dependsOn []string, models map[string]SEOModelSnapshot) error {
	research := workflowSystemStage(SEOTopicResearchStage, SEOResearchRole, "根据站点归档研究主题机会", paths, 1, dependsOn)
	review := workflowSystemStage(SEOTopicQAStage, SEOReviewerRole, "独立审核主题的覆盖、证据与重复风险", paths, 1, []string{research.Key})
	for _, spec := range []*SEOWorkflowStageSpec{&research, &review} {
		spec.ContractVersion = SEOTopicContractVersion
		spec.TokenBudget = seoTopicStageTokens
	}
	if err := insertSEOWorkflowStage(ctx, tx, site, task, shared.ID, shared.ExplorationID, 0,
		SEOTopicResearchStage, 1, 1, research, models[research.Role]); err != nil {
		return err
	}
	return insertSEOWorkflowStage(ctx, tx, site, task, shared.ID, shared.ExplorationID, 0,
		SEOTopicQAStage, 1, 1, review, models[review.Role])
}

func saveSEOTopicResearchRun(ctx context.Context, tx *sql.Tx, site, task string, policy *SEOTopicGrowthPolicy) error {
	if policy == nil || policy.Site != site || !policy.Settings.AutoDiscover {
		return ErrSEOAutonomousPolicy
	}
	if err := policy.currentOwner(ctx, tx); err != nil {
		return err
	}
	catalog, err := buildSEOTopicCatalog(ctx, tx, site, policy.Settings.Language, policy.Settings.Market)
	if err != nil {
		return err
	}
	catalog.Recheck, err = buildSEOTopicRechecks(ctx, tx, site, policy.Revision)
	if err != nil {
		return err
	}
	catalog.Growth = policy.Settings
	body, err := json.Marshal(catalog)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.topic_research_runs(site_id,task_id,policy_revision,context)
VALUES($1,$2,$3,$4)`, site, task, policy.Revision, body)
	return err
}

func seoTopicNeedsRecheck(reason string) bool {
	switch reason {
	case "topic_evidence_expired", "topic_evidence_source_changed", "topic_evidence_not_ready", "topic_target_already_exists":
		return true
	}
	return false
}

func buildSEOTopicRechecks(ctx context.Context, tx *sql.Tx, site string, revision int) ([]SEOTopicRecheck, error) {
	rows, err := tx.QueryContext(ctx, `SELECT v.topic_id,v.record#>>'{candidate,keyword}',v.record#>>'{candidate,suggested_path}',
 COALESCE(CASE WHEN d.next_at IS NULL THEN d.reason END,v.record#>>'{admission_decision,reason}',evidence.reason)
FROM seo.optimization_opportunities o
JOIN seo.topic_versions v ON (v.site_id,v.topic_id,v.revision)=(o.site_id,o.id,o.revision)
JOIN seo.topic_growth_versions p ON (p.site_id,p.revision)=(v.site_id,v.policy_revision)
LEFT JOIN seo.topic_admission_deferrals d ON (d.site_id,d.topic_id,d.topic_revision)=(v.site_id,v.topic_id,v.revision)
`+seoTopicEvidenceStatusSQL+`
WHERE v.site_id=$1 AND v.policy_revision=$2 AND o.rule='topic' AND o.state='new'
 AND NOT EXISTS (SELECT 1 FROM seo.topic_admissions a WHERE (a.site_id,a.topic_id)=(v.site_id,v.topic_id))
 AND (d.site_id IS NOT NULL AND d.next_at IS NULL OR v.record#>>'{admission_decision,reason}' IN
   ('topic_evidence_not_ready','topic_target_already_exists')
  OR v.recommendation='create_new' AND evidence.reason<>'')
ORDER BY v.created_at,v.topic_id LIMIT 4`, site, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOTopicRecheck
	for rows.Next() {
		var topic SEOTopicRecheck
		if err := rows.Scan(&topic.ID, &topic.Keyword, &topic.Path, &topic.Reason); err != nil {
			return nil, err
		}
		if seoTopicNeedsRecheck(topic.Reason) {
			out = append(out, topic)
		}
	}
	return out, rows.Err()
}

func buildSEOTopicCatalog(ctx context.Context, tx *sql.Tx, site, language, market string) (SEOTopicInput, error) {
	out := SEOTopicInput{KnownPages: []SEOTopicPage{}, Neighbors: []SEOTopicNeighbor{}}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ON (path) path,title,state FROM (
 SELECT CASE WHEN left(p.url_key,length(s.origin)+1)=s.origin||'/' THEN substr(p.url_key,length(s.origin)+1) ELSE p.url_key END AS path,
        COALESCE(left(v.record#>>'{signals,title}',120),'') AS title,'captured'::text AS state
 FROM seo.pages p JOIN seo.sites s ON s.id=p.site_id
 LEFT JOIN seo.page_versions v ON (v.site_id,v.id)=(p.site_id,p.latest_version_id) WHERE p.site_id=$1
 UNION ALL SELECT o.source_path,'','managed' FROM seo.cms_objects o
 JOIN seo.cms_connections c ON (c.site_id,c.id,c.remote_identity)=(o.site_id,o.connection_id,o.remote_identity)
 WHERE o.site_id=$1 AND o.object_type IN ('post','page') AND c.is_current
 UNION ALL SELECT r.target_path,'','in_production' FROM seo.autonomous_content_runs r
 JOIN seo.tasks t ON (t.site_id,t.id)=(r.site_id,r.task_id)
 WHERE r.site_id=$1 AND t.state IN ('queued','running','completed')
) catalog WHERE left(path,1)='/' ORDER BY path,state LIMIT 48`, site)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var page SEOTopicPage
		if err := rows.Scan(&page.Path, &page.Title, &page.State); err != nil {
			rows.Close()
			return out, err
		}
		out.KnownPages = append(out.KnownPages, page)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()
	rows, err = tx.QueryContext(ctx, `SELECT id,state,record FROM seo.optimization_opportunities
WHERE site_id=$1 AND rule='topic' AND record->>'language'=$2 AND record->>'market'=$3
ORDER BY first_seen_at DESC,id LIMIT 24`, site, language, market)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item SEOTopicNeighbor
		var body []byte
		if err := rows.Scan(&item.ID, &item.State, &body); err != nil {
			return out, err
		}
		var version SEOTopicVersion
		if err := json.Unmarshal(body, &version); err != nil {
			return out, err
		}
		item.Keyword, item.LongTails, item.Path = version.Candidate.Keyword, version.Candidate.LongTails, version.Candidate.Path
		out.Neighbors = append(out.Neighbors, item)
	}
	return out, rows.Err()
}

func requireSEOTopicAuthority(ctx context.Context, tx *sql.Tx, site, task string) error {
	var frozen int
	if err := tx.QueryRowContext(ctx, `SELECT policy_revision FROM seo.topic_research_runs WHERE (site_id,task_id)=($1,$2)`, site, task).Scan(&frozen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSEOAutonomousPolicy
		}
		return err
	}
	policy, err := readSEOTopicGrowthPolicy(ctx, tx, site)
	if err != nil {
		return err
	}
	if policy == nil || policy.Revision != frozen || !policy.Settings.AutoDiscover {
		return ErrSEOAutonomousPolicy
	}
	return policy.currentOwner(ctx, tx)
}

func (d *DB) BuildSEOTopicInput(ctx context.Context, site, task string) (*SEOTopicInput, error) {
	var raw []byte
	if err := d.QueryRowContext(ctx, `SELECT context FROM seo.topic_research_runs WHERE (site_id,task_id)=($1,$2)`, site, task).Scan(&raw); err != nil {
		return nil, err
	}
	var out SEOTopicInput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	evidence, err := d.FrozenSEOSearchEvidence(ctx, site, task)
	if err != nil {
		return nil, err
	}
	out.Evidence = evidence
	return &out, nil
}

func (d *DB) DueSEOTopicDiscoverySites(ctx context.Context) ([]SEOSearchDueSite, error) {
	rows, err := d.QueryContext(ctx, `WITH policy AS (
 SELECT DISTINCT ON (site_id) * FROM seo.topic_growth_versions ORDER BY site_id,revision DESC
)
SELECT p.site_id,'topic-discovery-'||p.revision||'-'||COALESCE(recovery.key,floor(extract(epoch FROM clock_timestamp())/3600)::bigint::text)
FROM policy p JOIN seo.sites s ON s.id=p.site_id AND s.status='active'
JOIN seo.accounts a ON a.id=p.owner_id AND a.status='active'
JOIN seo.site_memberships m ON m.account_id=a.id AND m.site_id=s.id AND m.role='site_owner'
  AND m.revision=p.membership_revision AND m.revoked_at IS NULL
LEFT JOIN LATERAL (SELECT created_at FROM seo.topic_research_runs r
 WHERE (r.site_id,r.policy_revision)=(p.site_id,p.revision) ORDER BY created_at DESC LIMIT 1) last ON true
LEFT JOIN LATERAL (
 SELECT 'recheck-'||v.topic_id||'-'||v.revision AS key
 FROM seo.topic_admission_deferrals d
 JOIN seo.optimization_opportunities o ON (o.site_id,o.id,o.revision)=(d.site_id,d.topic_id,d.topic_revision)
 JOIN seo.topic_versions v ON (v.site_id,v.topic_id,v.revision)=(d.site_id,d.topic_id,d.topic_revision)
 WHERE (v.site_id,v.policy_revision)=(p.site_id,p.revision) AND o.state='new'
   AND d.next_at IS NULL AND d.checked_at>COALESCE(last.created_at,p.created_at)
 ORDER BY d.checked_at DESC,v.topic_id LIMIT 1
) recovery ON true
WHERE p.auto_discover AND NOT EXISTS(SELECT 1 FROM seo.tasks t WHERE t.site_id=p.site_id AND t.state IN ('queued','running'))
 AND (recovery.key IS NOT NULL OR COALESCE(last.created_at+make_interval(hours=>(p.settings->>'interval_hours')::int),p.created_at)<=clock_timestamp())
 AND (NOT p.auto_admit OR (SELECT count(*) `+seoTopicBacklogSQL+`)
   < (p.settings->>'backlog_limit')::int)
ORDER BY COALESCE(last.created_at,p.created_at),p.site_id LIMIT 12`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOSearchDueSite
	for rows.Next() {
		var entry SEOSearchDueSite
		if err := rows.Scan(&entry.Site, &entry.Key); err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func seoTopicKeywordKey(keyword string) string {
	keyword = strings.ToLower(norm.NFKD.String(keyword))
	keyword = strings.NewReplacer(
		"search engine optimization", "seo", "搜索引擎优化", "seo",
		"artificial intelligence", "ai", "人工智能", "ai",
		"colour", "color", "优化指南", "优化手册",
	).Replace(keyword)
	var clean strings.Builder
	for _, ch := range keyword {
		switch {
		case unicode.IsMark(ch):
		case unicode.IsLetter(ch) || unicode.IsDigit(ch):
			clean.WriteRune(ch)
		default:
			clean.WriteByte(' ')
		}
	}
	words := strings.Fields(clean.String())
	clean.Reset()
	var prior rune
	for _, word := range words {
		letters := []rune(word)
		if clean.Len() != 0 && !unicode.In(prior, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) &&
			!unicode.In(letters[0], unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			clean.WriteByte(' ')
		}
		clean.WriteString(word)
		prior = letters[len(letters)-1]
	}
	return clean.String()
}

func topicKeywordKeys(candidate SEOTopicCandidate) []string {
	var keys []string
	for _, term := range append([]string{candidate.Keyword}, candidate.LongTails...) {
		key := seoTopicKeywordKey(term)
		if key != "" && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

type SEOTopicResearchResult struct {
	Candidates []SEOTopicCandidate `json:"candidates"`
}

type SEOTopicQAResult struct {
	Reviews []SEOTopicQA `json:"reviews"`
}

func ValidSEOTopicRecommendation(value string) bool {
	switch value {
	case "create_new", "update_existing", "defer", "dismiss":
		return true
	}
	return false
}

func validTopicList(values []string, limit, maxBytes int) bool {
	if values == nil || len(values) > limit {
		return false
	}
	for i, value := range values {
		if !topicText(value, maxBytes) || slices.Contains(values[:i], value) {
			return false
		}
	}
	return true
}

func topicContainsPage(input *SEOTopicInput, path string) bool {
	return slices.ContainsFunc(input.KnownPages, func(page SEOTopicPage) bool {
		return strings.TrimRight(page.Path, "/") == strings.TrimRight(path, "/")
	})
}

func ValidSEOTopicResearch(result SEOTopicResearchResult, input *SEOTopicInput) bool {
	if input == nil || result.Candidates == nil || len(result.Candidates) > 4 {
		return false
	}
	known := make(map[string]bool, len(input.Evidence))
	for _, evidence := range input.Evidence {
		if evidence.VersionID != "" {
			known[evidence.VersionID] = true
		}
	}
	for _, candidate := range result.Candidates {
		if !topicText(candidate.Keyword, 140) || seoTopicKeywordKey(candidate.Keyword) == "" ||
			!topicText(candidate.Title, 180) || !topicText(candidate.Relevance, 280) || !topicText(candidate.ScoreBasis, 280) ||
			!slices.Contains([]string{"informational", "commercial", "transactional", "navigational"}, candidate.Intent) ||
			!validTopicList(candidate.LongTails, 8, 140) || !validTopicList(candidate.Assumptions, 4, 160) ||
			!validTopicList(candidate.EvidenceIDs, 12, 60) || !validTopicList(candidate.CoveragePaths, 8, 256) ||
			!ValidSEOTopicRecommendation(candidate.Recommendation) ||
			candidate.Path != "" && !wordpress.ValidReleasePath(candidate.Path) ||
			(candidate.Recommendation == "create_new" || candidate.Recommendation == "update_existing") &&
				(candidate.Path == "" || len(candidate.EvidenceIDs) == 0) {
			return false
		}
		if slices.ContainsFunc(candidate.EvidenceIDs, func(id string) bool { return !known[id] }) ||
			slices.ContainsFunc(candidate.CoveragePaths, func(path string) bool { return !topicContainsPage(input, path) }) {
			return false
		}
	}
	return true
}

func ValidSEOTopicQA(result SEOTopicQAResult, input *SEOTopicInput) bool {
	if input == nil || result.Reviews == nil || len(result.Reviews) != len(input.Candidates) {
		return false
	}
	for n, review := range result.Reviews {
		if review.Candidate != n || !topicText(review.Reason, 320) || !ValidSEOTopicRecommendation(review.Recommendation) ||
			!slices.Contains([]string{"approved", "deferred", "rejected"}, review.Outcome) ||
			!validTopicList(review.CoveragePaths, 8, 256) ||
			slices.ContainsFunc(review.CoveragePaths, func(path string) bool { return !topicContainsPage(input, path) }) ||
			review.Recommendation == "update_existing" && len(review.CoveragePaths) == 0 ||
			review.DuplicateTopicID != "" && !slices.ContainsFunc(input.Neighbors, func(item SEOTopicNeighbor) bool {
				return item.ID == review.DuplicateTopicID
			}) {
			return false
		}
	}
	return true
}

func advanceSEOTopicWorkflow(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stage SEOWorkflowStage, out SEOWorkflowOutput) (*SEOTerminalState, error) {
	if out.Error != "" {
		return closeSEOWorkflow(ctx, tx, w, "failed", out.Error)
	}
	if stage.Type == SEOTopicResearchStage {
		return nil, nil
	}
	if err := requireSEOTopicAuthority(ctx, tx, w.site, w.task); err != nil {
		if errors.Is(err, ErrSEOAutonomousPolicy) {
			return closeSEOWorkflow(ctx, tx, w, "failed", "topic_growth_authority_changed")
		}
		return nil, err
	}
	if err := persistSEOTopicReviews(ctx, tx, w, stage, out.Result); err != nil {
		if errors.Is(err, ErrSEOTopicEvidence) {
			return closeSEOWorkflow(ctx, tx, w, "failed", err.Error())
		}
		return nil, err
	}
	return closeSEOWorkflow(ctx, tx, w, "done", "")
}

func persistSEOTopicReviews(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stage SEOWorkflowStage, raw json.RawMessage) error {
	if len(stage.Dependencies) != 1 || stage.Dispatch == nil {
		return ErrSEOTopicEvidence
	}
	researchStages, err := readWorkflowDependencies(ctx, tx, w.shared, stage.Dependencies)
	if err != nil {
		return err
	}
	research := researchStages[0]
	if research.Type != SEOTopicResearchStage || research.Output == nil || research.Dispatch == nil ||
		research.Dispatch.ProfileID == stage.Dispatch.ProfileID || strings.EqualFold(research.Dispatch.Model, stage.Dispatch.Model) {
		return ErrSEOTopicEvidence
	}
	var policyRevision int
	var frozenResearch, frozenQA []byte
	err = tx.QueryRowContext(ctx, `SELECT r.policy_revision,a.input_snapshot,b.input_snapshot FROM seo.topic_research_runs r
JOIN seo.search_evidence_sets e ON (e.site_id,e.task_id)=(r.site_id,r.task_id)
JOIN seo.task_stages a ON (a.site_id,a.seo_task_id,a.id)=(r.site_id,r.task_id,$3)
JOIN seo.task_stages b ON (b.site_id,b.seo_task_id,b.id)=(r.site_id,r.task_id,$4)
WHERE (r.site_id,r.task_id)=($1,$2)`, w.site, w.task, research.ID, stage.ID).Scan(&policyRevision, &frozenResearch, &frozenQA)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOTopicEvidence
	}
	if err != nil {
		return err
	}
	var researchInput, qaInput SEOWorkflowInput
	if json.Unmarshal(frozenResearch, &researchInput) != nil || json.Unmarshal(frozenQA, &qaInput) != nil || qaInput.Topic == nil {
		return ErrSEOTopicEvidence
	}
	topic := qaInput.Topic
	var candidates SEOTopicResearchResult
	var reviews SEOTopicQAResult
	if json.Unmarshal(research.Output.Result, &candidates) != nil || !ValidSEOTopicResearch(candidates, researchInput.Topic) {
		return ErrSEOTopicEvidence
	}
	topic.Candidates = candidates.Candidates
	if json.Unmarshal(raw, &reviews) != nil || !ValidSEOTopicQA(reviews, topic) {
		return ErrSEOTopicEvidence
	}
	var backlog []string
	if topic.Growth.AutoAdmit {
		var rawBacklog []byte
		err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT jsonb_agg(o.id) `+seoTopicBacklogSQL+`),'[]'::jsonb)
FROM seo.topic_growth_versions p WHERE (p.site_id,p.revision)=($1,$2)`, w.site, policyRevision).Scan(&rawBacklog)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(rawBacklog, &backlog); err != nil {
			return err
		}
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	seen := map[string]bool{}
	for n, candidate := range candidates.Candidates {
		keys := topicKeywordKeys(candidate)
		qa := reviews.Reviews[n]
		id, err := findSEOTopicIdentity(ctx, tx, w.site, topic.Growth.Language, topic.Growth.Market, keys, qa.DuplicateTopicID)
		if err != nil {
			return err
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		decision := validateSEOTopicAdmissionEvidence(candidate, qa, topic, now)
		if decision.Recommendation == "create_new" && slices.ContainsFunc(topic.Recheck, func(old SEOTopicRecheck) bool {
			return old.ID == id && old.Reason == ErrSEOTopicPath.Error() && old.Path == candidate.Path
		}) {
			decision.Outcome, decision.Recommendation, decision.Reason = "deferred", "defer", ErrSEOTopicPath.Error()
		}
		if topic.Growth.AutoAdmit {
			eligible := decision.Outcome == "approved" && decision.Recommendation == "create_new"
			switch {
			case !eligible:
				backlog = slices.DeleteFunc(backlog, func(waiting string) bool { return waiting == id })
			case !slices.Contains(backlog, id):
				var state string
				err := tx.QueryRowContext(ctx, `SELECT state FROM seo.optimization_opportunities
WHERE (site_id,id)=($1,$2) AND rule='topic'`, w.site, id).Scan(&state)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if state == "" || state == "new" {
					if len(backlog) >= topic.Growth.Backlog {
						decision.Outcome, decision.Recommendation, decision.Reason = "deferred", "defer", "topic_backlog_full"
					} else {
						backlog = append(backlog, id)
					}
				}
			}
		}
		version := SEOTopicVersion{ID: id, PolicyRevision: policyRevision, TaskID: w.task, CreatedAt: now,
			Language: topic.Growth.Language, Market: topic.Growth.Market, Candidate: candidate, QA: qa}
		if decision.Outcome != qa.Outcome || decision.Recommendation != qa.Recommendation || decision.Reason != qa.Reason {
			version.AdmissionDecision = &decision
		}
		if err := insertSEOTopicVersion(ctx, tx, w.site, version, research.ID, stage.ID, keys); err != nil {
			return err
		}
		if decision.Outcome == "approved" && decision.Recommendation == "update_existing" {
			if err := wakeSEOPageTopicChecks(ctx, tx, w.site, version.ID, decision.CoveragePaths); err != nil {
				return err
			}
		}
	}
	return nil
}

func wakeSEOPageTopicChecks(ctx context.Context, tx *sql.Tx, site, topic string, paths []string) error {
	var revision int
	err := tx.QueryRowContext(ctx, `SELECT revision FROM seo.optimization_opportunities
WHERE (site_id,id)=($1,$2) AND rule='topic' AND state='new'`, site, topic).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := requireTopicEvidenceFresh(ctx, tx, site, topic, revision); err != nil {
		if errors.Is(err, ErrSEOTopicEvidence) {
			return nil
		}
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE seo.page_assets a SET next_due_at=LEAST(a.next_due_at,clock_timestamp())
FROM seo.cms_connections c
WHERE (a.site_id,a.connection_id)=(c.site_id,c.id) AND c.is_current AND c.status='verified'
 AND a.site_id=$1 AND a.path=ANY($2::text[]) AND a.asset_state='published' AND a.managed_source<>''`, site, paths)
	return err
}

func validateSEOTopicAdmissionEvidence(candidate SEOTopicCandidate, qa SEOTopicQA, topic *SEOTopicInput, now time.Time) SEOTopicQA {
	if qa.Outcome != "approved" || qa.Recommendation != "create_new" {
		return qa
	}
	var reason string
	switch {
	case qa.DuplicateTopicID != "":
		reason = "topic_already_exists"
	case candidate.Recommendation != "create_new" || len(qa.CoveragePaths) != 0 || len(candidate.CoveragePaths) != 0 ||
		topicContainsPage(topic, candidate.Path):
		reason = "topic_has_existing_coverage"
	case !slices.ContainsFunc(topic.Growth.CreateRules, func(rule wordpress.CreateRule) bool {
		return rule.Allows(candidate.Path, rule.Prefix+"%postname%/") || rule.Allows(candidate.Path, rule.Prefix+"%postname%")
	}):
		reason = "topic_create_path_outside_policy"
	}
	fresh := make(map[string]bool, len(topic.Evidence))
	for _, evidence := range topic.Evidence {
		if evidence.Status == "ready" && slices.Contains(candidate.EvidenceIDs, evidence.VersionID) && evidence.CapturedAt != nil &&
			!evidence.CapturedAt.After(now) && now.Sub(*evidence.CapturedAt) <= time.Duration(topic.Growth.EvidenceMaxAgeHours)*time.Hour {
			fresh[evidence.Kind] = true
		}
	}
	if reason == "" && slices.ContainsFunc(topic.Growth.RequiredEvidence, func(kind string) bool { return !fresh[kind] }) {
		reason = "topic_evidence_not_ready"
	}
	if reason != "" {
		qa.Outcome, qa.Recommendation, qa.Reason = "deferred", "defer", reason
	}
	return qa
}

func findSEOTopicIdentity(ctx context.Context, tx *sql.Tx, site, language, market string, keys []string, duplicate string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT topic_id FROM seo.topic_keyword_aliases
WHERE (site_id,language,market)=($1,$2,$3) AND keyword_key=ANY($4::text[])
ORDER BY (keyword_key=$5) DESC,topic_id LIMIT 1`, site, language, market, keys, keys[0]).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if duplicate != "" {
		return duplicate, nil
	}
	return "topic-" + seoDigest([]byte(strings.Join([]string{site, language, market, keys[0]}, "\x00"))), nil
}

func insertSEOTopicVersion(ctx context.Context, tx *sql.Tx, site string, version SEOTopicVersion, research, qa string, keys []string) error {
	state := "new"
	decision := version.admissionDecision()
	if decision.Recommendation == "dismiss" {
		state = "dismissed"
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO seo.optimization_opportunities AS o
(site_id,id,rule,state,revision,first_seen_at,record) VALUES($1,$2,'topic',$3,1,$4,'{}'::jsonb)
ON CONFLICT(site_id,id) DO UPDATE SET revision=o.revision+1,state=CASE WHEN o.state='new' THEN excluded.state ELSE o.state END
WHERE o.rule='topic' RETURNING revision,state`, site, version.ID, state, version.CreatedAt).Scan(&version.Revision, &version.State); err != nil {
		return err
	}
	record, err := json.Marshal(version)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO seo.topic_versions
(site_id,topic_id,revision,task_id,policy_revision,research_stage_id,qa_stage_id,recommendation,qa_outcome,record,created_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, site, version.ID, version.Revision, version.TaskID, version.PolicyRevision,
		research, qa, decision.Recommendation, decision.Outcome, record, version.CreatedAt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE seo.optimization_opportunities SET record=$3 WHERE (site_id,id)=($1,$2)`, site, version.ID, record); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO seo.topic_version_evidence(site_id,topic_id,topic_revision,archive_id)
SELECT $1,$2,$3,id::uuid FROM unnest($4::text[]) AS id`, site, version.ID, version.Revision, version.Candidate.EvidenceIDs); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.topic_keyword_aliases(site_id,language,market,keyword_key,topic_id)
SELECT $1,$2,$3,key,$4 FROM unnest($5::text[]) AS key ON CONFLICT DO NOTHING`, site, version.Language, version.Market, version.ID, keys)
	return err
}

func readSEOTopicVersion(ctx context.Context, q seoReadRow, site, id string, revision int) (*SEOTopicVersion, error) {
	var result SEOTopicVersion
	var raw []byte
	var state string
	err := q.QueryRowContext(ctx, `SELECT v.record,o.state FROM seo.topic_versions v
JOIN seo.optimization_opportunities o ON (o.site_id,o.id)=(v.site_id,v.topic_id) AND o.rule='topic'
WHERE (v.site_id,v.topic_id,v.revision)=($1,$2,$3)`, site, id, revision).Scan(&raw, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSEOTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	result.State = state
	return &result, nil
}

type SEOTopicPageResult struct {
	Topics    []SEOTopicVersion `json:"topics"`
	NextAfter string            `json:"next_after,omitempty"`
}

func (x *SEOBridgeTx) SEOTopics(after string, limit int) (SEOTopicPageResult, error) {
	out := SEOTopicPageResult{Topics: []SEOTopicVersion{}}
	if len(after) > 80 || limit < 1 || limit > 100 {
		return out, ErrSEOTaskInput
	}
	rows, err := x.q.QueryContext(x.ctx, `SELECT o.record,o.state,COALESCE(a.task_id,''),COALESCE(d.reason,''),d.next_at
FROM seo.optimization_opportunities o
LEFT JOIN seo.topic_admissions a ON (a.site_id,a.topic_id)=(o.site_id,o.id)
LEFT JOIN seo.topic_admission_deferrals d ON (d.site_id,d.topic_id,d.topic_revision)=(o.site_id,o.id,o.revision)
WHERE o.site_id=$1 AND o.rule='topic' AND o.id>$2 ORDER BY o.id LIMIT $3`, x.Site.ID, after, limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Topics) == limit {
			out.NextAfter = out.Topics[limit-1].ID
			break
		}
		var result SEOTopicVersion
		var raw []byte
		var state, admitted, reason string
		var next *time.Time
		if err := rows.Scan(&raw, &state, &admitted, &reason, &next); err != nil {
			return out, err
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			return out, err
		}
		result.State, result.AdmittedTaskID, result.AdmissionReason, result.AdmissionNextAt = state, admitted, reason, next
		out.Topics = append(out.Topics, result)
	}
	return out, rows.Err()
}
