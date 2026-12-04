package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/seoimage"
)

type SEOEditorialSource struct {
	ID    string          `json:"id"`
	Kind  string          `json:"kind"`
	Paths []string        `json:"paths"`
	Data  json.RawMessage `json:"data"`
}

type SEOEditorialInput struct {
	SEOAdapter             string               `json:"seo_adapter,omitempty"`
	SEOAdapterVersion      string               `json:"seo_adapter_version,omitempty"`
	Mode                   string               `json:"mode"`
	TargetURL              string               `json:"target_url"`
	TargetPath             string               `json:"target_path"`
	Language               string               `json:"language"`
	Market                 string               `json:"market,omitempty"`
	ProposalRevision       int                  `json:"proposal_revision"`
	SourcePageVersion      string               `json:"source_page_version,omitempty"`
	Original               *SEOOriginalContent  `json:"original,omitempty"`
	PreserveWordPressSlots bool                 `json:"preserve_wordpress_slots,omitempty"`
	ManagedFields          []string             `json:"managed_fields,omitempty"`
	ManagedLinkTargets     []SEOPageLinkTarget  `json:"managed_link_targets,omitempty"`
	ManagedProblems        []string             `json:"managed_problems,omitempty"`
	ManagedMissingTargets  []string             `json:"managed_missing_link_targets,omitempty"`
	ImageCount             *int                 `json:"image_count,omitempty"`
	ImagePolicy            *SEOImagePolicy      `json:"image_policy,omitempty"`
	Sources                []SEOEditorialSource `json:"sources"`
	Prior                  *SEOArticleVersion   `json:"prior,omitempty"`
	Issues                 []SEOQAIssue         `json:"issues,omitempty"`
	UnsupportedClaims      []string             `json:"unsupported_claims,omitempty"`
	SourceGaps             []string             `json:"source_gaps,omitempty"`
	RepairInstructions     []string             `json:"repair_instructions,omitempty"`
}

type SEOArticleSection struct {
	Level      int      `json:"level"`
	Heading    string   `json:"heading"`
	Paragraphs []string `json:"paragraphs"`
}
type SEOArticleFAQ struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}
type SEOArticleCitation struct {
	Claim      string `json:"claim"`
	EvidenceID string `json:"evidence_id"`
}
type SEOArticleLink struct {
	Path   string `json:"path"`
	Anchor string `json:"anchor"`
}
type SEOArticleImage struct {
	Purpose string `json:"purpose"`
	Alt     string `json:"alt"`
}
type SEOArticleDraft struct {
	SEOAdapter        string                `json:"seo_adapter,omitempty"`
	SEOAdapterVersion string                `json:"seo_adapter_version,omitempty"`
	SEOTitle          string                `json:"seo_title,omitempty"`
	MetaDescription   string                `json:"meta_description,omitempty"`
	Brief             string                `json:"brief"`
	Title             string                `json:"title"`
	Description       string                `json:"description"`
	H1                string                `json:"h1"`
	Sections          []SEOArticleSection   `json:"sections"`
	FAQ               []SEOArticleFAQ       `json:"faq"`
	Citations         []SEOArticleCitation  `json:"citations"`
	Links             []SEOArticleLink      `json:"links"`
	Keywords          []string              `json:"keyword_cluster"`
	Intent            string                `json:"search_intent"`
	Schema            []string              `json:"schema_suggestions"`
	Image             SEOArticleImage       `json:"image_brief"`
	ImagePlanContract string                `json:"image_plan_contract,omitempty"`
	Images            []seoimage.PlanItem   `json:"images,omitempty"`
	Body              *seoimage.Body        `json:"body_v2,omitempty"`
	ManagedUpdate     *SEOManagedBodyUpdate `json:"managed_body_update,omitempty"`
	PageIssues        []string              `json:"page_issues"`
	IntentGaps        []string              `json:"intent_gaps"`
	Preserved         []string              `json:"preserved"`
	RepairTargets     []string              `json:"repair_targets"`
	ExpectedBenefits  []string              `json:"expected_benefits"`
	Risks             []string              `json:"risks"`
}

type SEOArticleDiff struct {
	TitleChanged       bool     `json:"title_changed"`
	DescriptionChanged bool     `json:"description_changed"`
	Removed            []string `json:"removed"`
	Added              []string `json:"added"`
}

type SEOArticleVersion struct {
	ProposalID  string          `json:"proposal_id"`
	Revision    int             `json:"proposal_revision"`
	StageID     string          `json:"stage_id"`
	ContentHash string          `json:"content_hash"`
	SourceHash  string          `json:"source_hash"`
	InputHash   string          `json:"input_hash"`
	Draft       SEOArticleDraft `json:"draft"`
	Diff        SEOArticleDiff  `json:"diff"`
	CreatedAt   time.Time       `json:"created_at"`
}

type SEOQAIssue struct {
	Dimension string `json:"dimension"`
	Location  string `json:"location"`
	Problem   string `json:"problem"`
}

type SEOArticleReview struct {
	Status             string               `json:"overall_status"`
	Dimensions         map[string]string    `json:"dimension_results"`
	Blocking           []SEOQAIssue         `json:"blocking_issues"`
	Warnings           []string             `json:"warnings"`
	Verified           []SEOArticleCitation `json:"verified_facts"`
	Unsupported        []string             `json:"unsupported_claims"`
	Gaps               []string             `json:"source_gaps"`
	RepairInstructions []string             `json:"repair_instructions"`
}

type SEOArticleQA struct {
	ID          string           `json:"qa_id"`
	ProposalID  string           `json:"proposal_id"`
	Revision    int              `json:"proposal_revision"`
	InputHash   string           `json:"input_hash"`
	ContentHash string           `json:"content_hash"`
	SourceHash  string           `json:"source_hash"`
	Report      SEOArticleReview `json:"report"`
	ReviewedAt  time.Time        `json:"reviewed_at"`
}

type SEOEditorialOutput struct {
	Article *SEOArticleVersion `json:"article,omitempty"`
	QA      *SEOArticleQA      `json:"qa,omitempty"`
}

var seoQADimensions = []string{"search_intent", "factual_accuracy", "source_coverage", "content_quality", "originality",
	"structure", "keyword_coverage", "cannibalization", "internal_links", "language_quality", "duplication", "compliance", "technical_consistency"}

func SEOQADimensions() []string { return slices.Clone(seoQADimensions) }

func (r SEOArticleReview) Passed(draft SEOArticleDraft) bool {
	if r.Status != "passed" || len(r.Dimensions) != len(seoQADimensions) ||
		len(r.Blocking)+len(r.Unsupported)+len(r.Gaps) != 0 || len(draft.Citations) == 0 ||
		len(r.Verified) != len(draft.Citations) {
		return false
	}
	for _, name := range seoQADimensions {
		if r.Dimensions[name] != "passed" {
			return false
		}
	}
	for _, claim := range draft.Citations {
		if !slices.Contains(r.Verified, claim) {
			return false
		}
	}
	return true
}

func seoEditorialStage(kind string) (role, purpose string) {
	switch kind {
	case "write":
		return SEOContentRole, "Write an evidence-based article or revise the captured page"
	case "review":
		return SEOReviewerRole, "Independently review the full content and captured sources"
	case "repair":
		return SEORepairerRole, "Resolve the recorded blocking issues in a new article version"
	case "final_qa":
		return SEOFinalQARole, "Independently verify the reviewed final content"
	}
	return "", ""
}

func editorialStageKey(kind string, version int) string {
	return fmt.Sprintf("%s-%d", kind, version)
}

func insertSEOContentStage(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, kind string, revision int, deps []string, model SEOModelSnapshot) error {
	role, purpose := seoEditorialStage(kind)
	if role == "" || revision < 1 || revision > 4 || w.content == nil {
		return ErrSEOWorkflowPlan
	}
	spec := SEOWorkflowStageSpec{Key: editorialStageKey(kind, revision), Role: role, Purpose: purpose,
		Paths: []string{w.content.TargetPath}, DependsOn: deps, Priority: 10, TokenBudget: int(model.Budget.StageTokens),
		ContractVersion: SEOContentStageContract, ProposalRevision: revision}
	if w.content.HasImagePlan() {
		spec.ContractVersion = SEOImageEditorialContract
	}
	if w.content.PageUpdate != nil {
		if !w.content.Original.UsesManagedWordPressBody() || w.content.HasImagePlan() {
			return ErrSEOContentSource
		}
		spec.ContractVersion = SEOManagedEditorialContract
	}
	if adapter, _ := w.content.SEOFieldsCapability(); adapter != "" {
		spec.ContractVersion = seoMetadataEditorialVersion(spec.ContractVersion)
	}
	return insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0, kind, w.generation, 1, spec, model)
}

func readEditorialStage(ctx context.Context, q seoReadRow, site, task, key string) (SEOWorkflowStage, *SEOWorkflowInput, error) {
	return scanSEOWorkflowStage(q.QueryRowContext(ctx, `SELECT `+workflowStageColumns+` FROM seo.task_stages stage
WHERE stage.site_id=$1 AND stage.seo_task_id=$2 AND stage.stage_key=$3 AND stage.current_attempt AND stage.state='succeeded'`, site, task, key))
}

func readEditorialOutput(stage SEOWorkflowStage) (SEOEditorialOutput, error) {
	var out SEOEditorialOutput
	if stage.Output == nil {
		return out, ErrSEOAutonomousConflict
	}
	err := json.Unmarshal(stage.Output.Result, &out)
	return out, err
}

func editorialArticleKey(revision int) string {
	if revision == 1 {
		return "write-1"
	}
	return editorialStageKey("repair", revision)
}

func (d *DB) BuildSEOEditorialInput(ctx context.Context, stage SEOClaimedWorkflowStage) (*SEOEditorialInput, error) {
	run := stage.Content
	rev := stage.Definition.ProposalRevision
	if run == nil || rev < 1 || rev > 4 {
		return nil, ErrSEOAutonomousConflict
	}
	input := &SEOEditorialInput{Mode: run.Mode, TargetURL: run.TargetURL, TargetPath: run.TargetPath, Language: run.Language,
		Market: run.Market, ProposalRevision: rev, SourcePageVersion: run.PageVersion, Original: run.Original,
		PreserveWordPressSlots: run.Original.KeepsWordPressSlots()}
	input.SEOAdapter, input.SEOAdapterVersion = run.SEOFieldsCapability()
	if SEOEditorialHasMetadata(stage.Definition.ContractVersion) != (input.SEOAdapter != "") {
		return nil, ErrSEOAutonomousConflict
	}
	if SEOEditorialBase(stage.Definition.ContractVersion) == SEOManagedEditorialContract {
		if run.PageUpdate == nil || !run.Original.UsesManagedWordPressBody() {
			return nil, ErrSEOContentSource
		}
		input.ManagedFields = run.PageUpdate.Fields
		if run.Original.ManagedBody.Repair {
			input.ManagedLinkTargets = modelSEOPageLinks(run.PageUpdate.LinkTargets)
			input.ManagedProblems = run.PageUpdate.Reasons
			input.ManagedMissingTargets = run.PageUpdate.MissingTargets
		}
	}
	if SEOEditorialBase(stage.Definition.ContractVersion) == SEOImageEditorialContract {
		if run.ImageCount == nil || run.ReleasePolicy == nil || run.ReleasePolicy.Images == nil {
			return nil, ErrSEOAutonomousConflict
		}
		input.ImageCount, input.ImagePolicy = run.ImageCount, run.ReleasePolicy.Images
	}
	if stage.Type == "write" {
		sources, err := d.editorialSources(ctx, stage)
		input.Sources = sources
		return input, err
	}
	writer, original, err := readEditorialStage(ctx, d, run.SiteID, run.TaskID, "write-1")
	if err != nil {
		return nil, err
	}
	if original == nil || original.Editorial == nil {
		return nil, ErrSEOAutonomousConflict
	}
	input.Sources = original.Editorial.Sources
	base := rev
	if stage.Type == "repair" {
		base--
	}
	prior := writer
	if base > 1 {
		prior, _, err = readEditorialStage(ctx, d, run.SiteID, run.TaskID, editorialArticleKey(base))
		if err != nil {
			return nil, err
		}
	}
	previous, err := readEditorialOutput(prior)
	if err != nil {
		return nil, err
	}
	if previous.Article == nil {
		return nil, ErrSEOAutonomousConflict
	}
	draft := *previous.Article
	// The full diff is persisted in the revision. Reviewers receive the
	// complete draft and only a bounded sample of the diff lines.
	draft.Diff.Removed = excerptArticleChanges(draft.Diff.Removed)
	draft.Diff.Added = excerptArticleChanges(draft.Diff.Added)
	input.Prior = &draft
	if stage.Type == "repair" || stage.Type == "final_qa" && rev > 1 {
		reviewed := base
		if stage.Type == "final_qa" {
			reviewed = rev - 1
		}
		reviewer, _, err := readEditorialStage(ctx, d, run.SiteID, run.TaskID, editorialStageKey("review", reviewed))
		if err != nil {
			return nil, err
		}
		review, err := readEditorialOutput(reviewer)
		if err != nil {
			return nil, err
		}
		if review.QA == nil {
			return nil, ErrSEOAutonomousConflict
		}
		input.Issues = review.QA.Report.Blocking
		input.UnsupportedClaims = review.QA.Report.Unsupported
		input.SourceGaps = review.QA.Report.Gaps
		if stage.Type == "repair" {
			input.RepairInstructions = review.QA.Report.RepairInstructions
		}
	}
	return input, nil
}

func (d *DB) editorialSources(ctx context.Context, stage SEOClaimedWorkflowStage) ([]SEOEditorialSource, error) {
	sources := make([]SEOEditorialSource, 0)
	if stage.Content.Original != nil {
		body, err := json.Marshal(map[string]string{"version_id": stage.Content.PageVersion})
		if err != nil {
			return nil, err
		}
		sources = append(sources, SEOEditorialSource{ID: "page-" + stage.Content.PageVersion, Kind: seoUpdateBody,
			Paths: []string{stage.Content.TargetPath}, Data: body})
	}
	if admission := stage.Content.PageUpdate; admission != nil {
		var observations json.RawMessage
		if len(admission.Evidence) <= 4500 {
			observations = admission.Evidence
		}
		body, err := json.Marshal(struct {
			Version      string          `json:"version_id"`
			Reasons      []string        `json:"reasons"`
			Observations json.RawMessage `json:"observations,omitempty"`
		}{admission.EvidenceVersion, admission.Reasons, observations})
		if err != nil {
			return nil, err
		}
		sources = append(sources, SEOEditorialSource{ID: "page-check-" + admission.EvidenceVersion, Kind: "page_check",
			Paths: []string{stage.Content.TargetPath}, Data: body})
	}
	comparison, err := d.editorialComparisonPages(ctx, stage)
	if err != nil {
		return nil, err
	}
	sources = append(sources, comparison...)
	search, err := d.FrozenSEOSearchEvidence(ctx, stage.SiteID, stage.TaskID)
	if err != nil {
		return nil, err
	}
	for _, version := range SummarizeSEOSearchEvidence(search, stage.Scope, 2400) {
		if version.ID != "" && version.Status == "ready" && len(version.Data) > 0 {
			sources = append(sources, SEOEditorialSource{ID: "search-" + version.ID, Kind: version.Kind, Data: version.Data})
		}
	}
	rows, err := d.QueryContext(ctx, `SELECT e.id,e.record FROM seo.evidence e JOIN seo.task_stages stage
ON stage.id::text=e.record->>'stage_id' AND (stage.site_id,stage.seo_task_id)=(e.site_id,e.task_id)
WHERE e.site_id=$1 AND e.task_id=$2 AND stage.stage_type='specialist' AND stage.state='succeeded'
  AND stage.current_attempt AND jsonb_typeof(e.record->'data') IN ('array','object')
ORDER BY stage.created_at,stage.stage_key,e.record->>'name',e.id LIMIT 32`, stage.SiteID, stage.TaskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	budget := 9500
	for rows.Next() {
		var id string
		var body []byte
		if err := rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		var tool SEOWorkflowTool
		if err := json.Unmarshal(body, &tool); err != nil {
			return nil, err
		}
		if tool.ID != id || tool.Status != "observed" || len(tool.Paths) == 0 || len(tool.Data) > budget {
			continue
		}
		if slices.ContainsFunc(tool.Paths, func(path string) bool { return !slices.Contains(stage.Scope.Paths, path) }) {
			return nil, ErrSEOAutonomousConflict
		}
		budget -= len(tool.Data)
		sources = append(sources, SEOEditorialSource{ID: id, Kind: tool.Name, Paths: tool.Paths, Data: tool.Data})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		return nil, ErrSEOContentSource
	}
	return sources, nil
}

func (d *DB) editorialComparisonPages(ctx context.Context, stage SEOClaimedWorkflowStage) ([]SEOEditorialSource, error) {
	rows, err := d.QueryContext(ctx, `SELECT scope.path,v.id,jsonb_build_object(
    'version_id',v.id,
    'title',left(COALESCE(v.record#>>'{signals,title}',v.record#>>'{content,metadata,title}'),120),
    'h1',left(v.record#>>'{signals,heading}',120),
    'excerpt',left(v.record#>>'{content,blocks,0,text}',280)
) `+workflowPagesAt+`
WHERE scope.path<>$5 AND v.record->>'response_status'='200' ORDER BY scope.position LIMIT 6`,
		stage.SiteID, stage.Scope.Origin, stage.Scope.Paths, stage.SEOTaskStage.CreatedAt, stage.Content.TargetPath)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []SEOEditorialSource
	for rows.Next() {
		var path, version string
		var body json.RawMessage
		if err := rows.Scan(&path, &version, &body); err != nil {
			return nil, err
		}
		results = append(results, SEOEditorialSource{ID: "page-" + version, Kind: "page_comparison", Paths: []string{path}, Data: body})
	}
	return results, rows.Err()
}

func requireSEOContentPolicy(ctx context.Context, tx *sql.Tx, run *SEOContentRun) error {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT s.status='active' AND s.origin||$2=$3 AND ($4 OR v.record->'pages' ? $2)
FROM seo.sites s JOIN seo.site_profile_versions v ON (v.site_id,v.version)=(s.id,s.current_profile_version)
WHERE s.id=$1 FOR SHARE OF s`, run.SiteID, run.TargetPath, run.TargetURL, run.TopicAdmission != "" || run.PageUpdate != nil).Scan(&active)
	if err != nil {
		return err
	}
	p, err := readAutonomousPolicy(ctx, tx, run.SiteID)
	if err != nil {
		return err
	}
	if !active || p == nil || !p.Enabled || p.ID != run.Policy.ID || p.Revision != run.Policy.Revision ||
		run.TopicAdmission == "" && run.PageUpdate == nil && !slices.Contains(p.Settings.AllowedPaths, run.TargetPath) ||
		!slices.Contains(p.Settings.AllowedActions, run.Action) ||
		!slices.Contains(p.Settings.AllowedLanguages, run.Language) || !slices.Contains(p.Settings.AllowedContentTypes, run.ContentType) {
		return ErrSEOAutonomousPolicy
	}
	if run.TopicAdmission != "" {
		if err := requireSEOTopicAdmission(ctx, tx, run); err != nil {
			if errors.Is(err, ErrSEOTopicScope) {
				return ErrSEOAutonomousPolicy
			}
			return err
		}
	}
	if run.PageUpdate != nil {
		if err := requireSEOPageUpdateAuthority(ctx, tx, run); err != nil {
			if errors.Is(err, ErrSEOReleaseAuthority) {
				return ErrSEOAutonomousPolicy
			}
			return err
		}
	}
	return nil
}

func reserveSEOContentDispatch(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stage SEOWorkflowStage, reserve int) (time.Time, error) {
	if err := requireSEOContentPolicy(ctx, tx, w.content); err != nil {
		return time.Time{}, err
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return now, err
	}
	var charged int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(COALESCE(actual_tokens,reserved_tokens)),0)
FROM seo.task_stages WHERE site_id=$1 AND (dispatch->>'dispatched_at')::timestamptz >= $2`,
		w.site, now.UTC().Truncate(24*time.Hour)).Scan(&charged)
	if err != nil {
		return now, err
	}
	if charged+int64(reserve) > w.content.Policy.Settings.MaxDailyTokens {
		return now, ErrSEOAutonomousQuota
	}
	if stage.Type == "repair" {
		var count int
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM seo.task_stages WHERE site_id=$1 AND stage_type='repair'
AND (dispatch->>'dispatched_at')::timestamptz >= $2`, w.site, now.UTC().Truncate(24*time.Hour)).Scan(&count)
		if err != nil {
			return now, err
		}
		if count >= w.content.Policy.Settings.MaxDailyRepairs {
			return now, ErrSEOAutonomousQuota
		}
	}
	return now.UTC(), nil
}

func sealSEOEditorialOutput(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stage SEOWorkflowStage, raw json.RawMessage) (json.RawMessage, error) {
	var body []byte
	if err := tx.QueryRowContext(ctx, "SELECT input_snapshot FROM seo.task_stages WHERE id=$1", stage.ID).Scan(&body); err != nil {
		return nil, err
	}
	var saved SEOWorkflowInput
	if err := json.Unmarshal(body, &saved); err != nil {
		return nil, err
	}
	input := saved.Editorial
	if input == nil || input.ProposalRevision != stage.Definition.ProposalRevision || len(input.Sources) == 0 ||
		input.TargetURL != w.content.TargetURL || input.TargetPath != w.content.TargetPath || input.SourcePageVersion != w.content.PageVersion ||
		!sameSEOOriginalContent(input.Original, w.content.Original) {
		return nil, ErrSEOAutonomousConflict
	}
	adapter, revision := w.content.SEOFieldsCapability()
	if input.SEOAdapter != adapter || input.SEOAdapterVersion != revision ||
		SEOEditorialHasMetadata(stage.Definition.ContractVersion) != (adapter != "") {
		return nil, ErrSEOAutonomousConflict
	}
	if SEOEditorialBase(stage.Definition.ContractVersion) == SEOImageEditorialContract &&
		(input.ImageCount == nil || w.content.ImageCount == nil || *input.ImageCount != *w.content.ImageCount ||
			input.ImagePolicy == nil || w.content.ReleasePolicy == nil || w.content.ReleasePolicy.Images == nil ||
			*input.ImagePolicy != *w.content.ReleasePolicy.Images) {
		return nil, ErrSEOAutonomousConflict
	}
	if SEOEditorialBase(stage.Definition.ContractVersion) == SEOManagedEditorialContract &&
		(w.content.PageUpdate == nil || !slices.Equal(input.ManagedFields, w.content.PageUpdate.Fields)) {
		return nil, ErrSEOAutonomousConflict
	}
	if SEOEditorialBase(stage.Definition.ContractVersion) == SEOManagedEditorialContract && w.content.Original.ManagedBody.Repair &&
		(!slices.Equal(input.ManagedLinkTargets, modelSEOPageLinks(w.content.PageUpdate.LinkTargets)) || !slices.Equal(input.ManagedProblems, w.content.PageUpdate.Reasons) ||
			!slices.Equal(input.ManagedMissingTargets, w.content.PageUpdate.MissingTargets)) {
		return nil, ErrSEOAutonomousConflict
	}
	sourceJSON, err := json.Marshal(struct {
		Original *SEOOriginalContent  `json:"original"`
		Sources  []SEOEditorialSource `json:"sources"`
	}{input.Original, input.Sources})
	if err != nil {
		return nil, err
	}
	sourceHash := seoDigest(sourceJSON)
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return nil, err
	}
	var out SEOEditorialOutput
	if stage.Type == "write" || stage.Type == "repair" {
		var draft SEOArticleDraft
		if err := json.Unmarshal(raw, &draft); err != nil {
			return nil, err
		}
		if !draft.validSEOMetadata(adapter, revision) {
			return nil, ErrSEOAutonomousConflict
		}
		if SEOEditorialBase(stage.Definition.ContractVersion) == SEOManagedEditorialContract &&
			!validManagedEditorialUpdate(draft, input.Original, input.ManagedFields) {
			return nil, ErrSEOAutonomousConflict
		}
		if stage.Type == "repair" && (input.Prior == nil || input.Prior.SourceHash != sourceHash ||
			input.Prior.Revision+1 != input.ProposalRevision) {
			return nil, ErrSEOAutonomousConflict
		}
		content, err := json.Marshal(draft)
		if err != nil {
			return nil, err
		}
		contentHash := seoDigest(content)
		if stage.Type == "repair" && contentHash == input.Prior.ContentHash {
			return nil, ErrSEOAutonomousConflict
		}
		diff := diffSEOArticle(draft, input.Prior, input.Original)
		out.Article = &SEOArticleVersion{ProposalID: w.content.ProposalID, Revision: input.ProposalRevision, StageID: stage.ID,
			ContentHash: contentHash, SourceHash: sourceHash, InputHash: stage.InputHash, Draft: draft, Diff: diff, CreatedAt: now}
	} else {
		var report SEOArticleReview
		if err := json.Unmarshal(raw, &report); err != nil {
			return nil, err
		}
		if input.Prior == nil || input.Prior.SourceHash != sourceHash || input.Prior.Revision != input.ProposalRevision {
			return nil, ErrSEOAutonomousConflict
		}
		if report.Status == "passed" && !report.Passed(input.Prior.Draft) {
			return nil, ErrSEOAutonomousConflict
		}
		out.QA = &SEOArticleQA{ID: stage.ID, ProposalID: w.content.ProposalID, Revision: input.ProposalRevision,
			InputHash: stage.InputHash, ContentHash: input.Prior.ContentHash, SourceHash: sourceHash, Report: report, ReviewedAt: now}
	}
	return json.Marshal(out)
}

func diffSEOArticle(draft SEOArticleDraft, prior *SEOArticleVersion, original *SEOOriginalContent) SEOArticleDiff {
	if draft.ManagedUpdate != nil && original.UsesManagedWordPressBody() {
		return managedArticleDiff(draft, prior, original)
	}
	var title, description string
	var before []string
	if prior != nil {
		title, description = prior.Draft.Title, prior.Draft.Description
		before = articleLines(prior.Draft)
	} else if original != nil {
		title, description = original.Title, original.Description
		for _, block := range original.Blocks {
			before = append(before, block.Text)
		}
	}
	after := articleLines(draft)
	return SEOArticleDiff{TitleChanged: title != draft.Title, DescriptionChanged: description != draft.Description,
		Removed: diffLines(before, after), Added: diffLines(after, before)}
}

func articleLines(draft SEOArticleDraft) []string {
	lines := []string{draft.H1}
	for _, section := range draft.Sections {
		lines = append(lines, section.Heading)
		lines = append(lines, section.Paragraphs...)
	}
	for _, question := range draft.FAQ {
		lines = append(lines, question.Question, question.Answer)
	}
	return lines
}

func excerptArticleChanges(lines []string) []string {
	var excerpts []string
	for _, line := range lines[:min(4, len(lines))] {
		part := []rune(line)
		excerpts = append(excerpts, string(part[:min(160, len(part))]))
	}
	return excerpts
}

func diffLines(from, to []string) []string {
	counts := map[string]int{}
	for _, line := range to {
		counts[strings.TrimSpace(line)]++
	}
	var difference []string
	for _, line := range from {
		key := strings.TrimSpace(line)
		if counts[key] > 0 {
			counts[key]--
			continue
		}
		difference = append(difference, line)
	}
	return difference
}

func advanceSEOContent(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stage SEOWorkflowStage, out SEOWorkflowOutput) (*SEOTerminalState, error) {
	if out.Error == "model_delivery_unknown" || out.Error == ErrSEOPageUpdateStale.Error() {
		return closeSEOWorkflow(ctx, tx, w, "failed", out.Error)
	}
	if out.Error != "" {
		return closeSEOWorkflow(ctx, tx, w, "failed", "auto_review_blocked")
	}
	if err := requireSEOContentPolicy(ctx, tx, w.content); errors.Is(err, ErrSEOPageUpdateStale) {
		return stopSEOContentOnStalePageEvidence(ctx, tx, w)
	} else if errors.Is(err, ErrSEOAutonomousPolicy) {
		return closeSEOWorkflow(ctx, tx, w, "failed", "auto_review_blocked")
	} else if err != nil {
		return nil, err
	}
	var result SEOEditorialOutput
	if err := json.Unmarshal(out.Result, &result); err != nil {
		return nil, err
	}
	revision := stage.Definition.ProposalRevision
	kind := stage.Type
	if kind == "final_qa" {
		if result.QA == nil || result.QA.Report.Status != "passed" {
			return closeSEOWorkflow(ctx, tx, w, "failed", "auto_review_blocked")
		}
		if w.content.HasImagePlan() {
			spec := workflowSystemStage(SEOImageStage, SEOImageGenRole, "Generate and independently review approved article images",
				[]string{w.content.TargetPath}, w.generation, []string{stage.Key})
			spec.ContractVersion, spec.TokenBudget = seoHostStageContract, 0
			return nil, insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0,
				SEOImageStage, w.generation, 1, spec, SEOModelSnapshot{})
		}
		return finalizeSEOContent(ctx, tx, w, stage, stage.Key)
	}
	next, deps := "review", []string{stage.Key}
	if kind == "review" {
		if result.QA == nil {
			return nil, ErrSEOAutonomousConflict
		}
		deps = append(deps, editorialArticleKey(revision))
		if result.QA.Report.Status == "passed" {
			next = "final_qa"
		} else {
			if revision-1 >= w.content.Policy.Settings.MaxRepairRounds || len(result.QA.Report.RepairInstructions) == 0 {
				return closeSEOWorkflow(ctx, tx, w, "failed", "auto_review_blocked")
			}
			next = "repair"
			revision++
		}
	}
	models, err := readSEOContentModels(ctx, tx, w.site, w.task)
	if err != nil {
		return nil, err
	}
	role, _ := seoEditorialStage(next)
	return nil, insertSEOContentStage(ctx, tx, w, next, revision, deps, models[role])
}

func finalizeSEOImageStage(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stage SEOWorkflowStage) (*SEOTerminalState, error) {
	if !w.content.HasImagePlan() || len(stage.Dependencies) != 1 {
		return nil, ErrSEOAutonomousConflict
	}
	final, _, err := readEditorialStage(ctx, tx, w.site, w.task, stage.Dependencies[0])
	if err != nil {
		return nil, err
	}
	return finalizeSEOContent(ctx, tx, w, final, stage.Key)
}

func finalizeSEOContent(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, final SEOWorkflowStage, after string) (*SEOTerminalState, error) {
	if err := requireSEOContentPolicy(ctx, tx, w.content); errors.Is(err, ErrSEOPageUpdateStale) {
		return stopSEOContentOnStalePageEvidence(ctx, tx, w)
	} else if errors.Is(err, ErrSEOAutonomousPolicy) {
		return closeSEOWorkflow(ctx, tx, w, "failed", "auto_review_blocked")
	} else if err != nil {
		return nil, err
	}
	if err := issueSEOAutonomousApproval(ctx, tx, w, final); errors.Is(err, ErrSEOAutonomousConflict) ||
		errors.Is(err, ErrSEOAutonomousQuota) || errors.Is(err, ErrSEOAutonomousPolicy) ||
		errors.Is(err, ErrSEOModelIndependence) || errors.Is(err, ErrSEOReleaseAuthority) ||
		errors.Is(err, ErrSEOImageRequired) || errors.Is(err, ErrSEOImageDeliveryUnknown) {
		return closeSEOWorkflow(ctx, tx, w, "failed", "auto_review_blocked")
	} else if err != nil {
		return nil, err
	}
	if w.content.ReleasePolicy != nil {
		spec := workflowSystemStage(SEOReleaseStage, SEOWordPressRole, "Verify approved content and execute the site release policy",
			[]string{w.content.TargetPath}, w.generation, []string{after})
		spec.ContractVersion, spec.TokenBudget = seoHostStageContract, 0
		return nil, insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0,
			SEOReleaseStage, w.generation, 1, spec, SEOModelSnapshot{})
	}
	return closeSEOWorkflow(ctx, tx, w, "done", "")
}

func stopSEOContentOnStalePageEvidence(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow) (*SEOTerminalState, error) {
	if err := recordSEOPageUpdateRecheck(ctx, tx, w.site, w.content.PageUpdate.ID, "managed_evidence_changed"); err != nil {
		return nil, err
	}
	return closeSEOWorkflow(ctx, tx, w, "failed", ErrSEOPageUpdateStale.Error())
}

func readSEOContentModels(ctx context.Context, q seoReadRow, site, task string) (map[string]SEOModelSnapshot, error) {
	var raw []byte
	err := q.QueryRowContext(ctx, "SELECT workflow_models FROM seo.tasks WHERE site_id=$1 AND id=$2", site, task).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var models map[string]SEOModelSnapshot
	err = json.Unmarshal(raw, &models)
	return models, err
}
