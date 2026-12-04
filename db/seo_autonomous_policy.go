package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
	"golang.org/x/text/language"
)

const (
	SEOReviewerRole         = "seo_qa"
	SEORepairerRole         = "seo_repairer"
	SEOFinalQARole          = "seo_final_qa"
	SEOContentStageContract = 3
	seoCreateDraft          = "create_body_draft"
	seoUpdateBody           = "update_body_blocks"
)

var (
	ErrSEOAutonomousPolicy   = errors.New("autonomous_policy_unavailable")
	ErrSEOAutonomousQuota    = errors.New("autonomous_daily_limit")
	ErrSEOModelIndependence  = errors.New("model_independence_unavailable")
	ErrSEOAutonomousConflict = errors.New("autonomous_authority_changed")
	ErrSEOContentSource      = errors.New("content_source_unavailable")
	seoContentRoles          = []string{SEOContentRole, SEOReviewerRole, SEORepairerRole, SEOFinalQARole}
)

type SEOAutonomousSettings struct {
	AllowedContentTypes []string `json:"allowed_content_types"`
	AllowedPaths        []string `json:"allowed_paths"`
	AllowedActions      []string `json:"allowed_actions"`
	AllowedLanguages    []string `json:"allowed_languages"`
	MaxDailyProposals   int      `json:"max_daily_proposals"`
	MaxDailyRepairs     int      `json:"max_daily_repairs"`
	MaxDailyOperations  int      `json:"max_daily_operations"`
	MaxTaskTokens       int32    `json:"max_task_tokens"`
	MaxDailyTokens      int64    `json:"max_daily_tokens"`
	MaxRepairRounds     int      `json:"max_auto_repair_rounds"`
	ReviewerProfiles    []int64  `json:"required_reviewer_profiles,omitempty"`
	FinalProfiles       []int64  `json:"required_final_qa_profiles,omitempty"`
}

type SEOAutonomousPolicy struct {
	ID        string                `json:"policy_id"`
	SiteID    string                `json:"site_id"`
	Revision  int                   `json:"revision"`
	Enabled   bool                  `json:"enabled"`
	Settings  SEOAutonomousSettings `json:"settings"`
	CreatedAt time.Time             `json:"created_at"`
}

type SEOAutonomousPolicyChange struct {
	Revision int                   `json:"revision"`
	Enabled  bool                  `json:"enabled"`
	Settings SEOAutonomousSettings `json:"settings"`
}

type seoReadRow interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readAutonomousPolicy(ctx context.Context, q seoReadRow, site string) (*SEOAutonomousPolicy, error) {
	p := SEOAutonomousPolicy{SiteID: site}
	var settings []byte
	err := q.QueryRowContext(ctx, `SELECT id,revision,enabled,created_at,settings
FROM seo.autonomous_policy_versions WHERE site_id=$1 ORDER BY revision DESC LIMIT 1`, site).
		Scan(&p.ID, &p.Revision, &p.Enabled, &p.CreatedAt, &settings)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, json.Unmarshal(settings, &p.Settings)
}

func (x *SEOBridgeTx) AutonomousPolicy() (*SEOAutonomousPolicy, error) {
	return readAutonomousPolicy(x.ctx, x.q, x.Site.ID)
}

func validAutonomousSettings(s SEOAutonomousSettings, scope []string) bool {
	if len(s.AllowedContentTypes) != 1 || s.AllowedContentTypes[0] != "article" ||
		len(s.AllowedPaths) == 0 || !validSEOSitePaths(s.AllowedPaths) ||
		len(s.AllowedActions) < 1 || len(s.AllowedActions) > 2 ||
		len(s.AllowedLanguages) < 1 || len(s.AllowedLanguages) > 12 ||
		s.MaxDailyProposals < 1 || s.MaxDailyRepairs < 0 || s.MaxDailyOperations < 1 ||
		s.MaxTaskTokens < 16000 || s.MaxTaskTokens > 500000 || s.MaxDailyTokens < int64(s.MaxTaskTokens) ||
		s.MaxRepairRounds < 0 || s.MaxRepairRounds > 3 {
		return false
	}
	for _, path := range s.AllowedPaths {
		if !slices.Contains(scope, path) {
			return false
		}
	}
	for i, action := range s.AllowedActions {
		if action != seoCreateDraft && action != seoUpdateBody || slices.Contains(s.AllowedActions[:i], action) {
			return false
		}
	}
	for i, language := range s.AllowedLanguages {
		if !validSEOContentLanguage(language) || slices.Contains(s.AllowedLanguages[:i], language) {
			return false
		}
	}
	for _, list := range [][]int64{s.ReviewerProfiles, s.FinalProfiles} {
		if len(list) > 12 {
			return false
		}
		for i, id := range list {
			if id <= 0 || slices.Contains(list[:i], id) {
				return false
			}
		}
	}
	return true
}

func validSEOContentLanguage(s string) bool {
	if len(s) < 2 || len(s) > 35 {
		return false
	}
	_, err := language.Parse(s)
	return err == nil && s != "und"
}

func (x *SEOBridgeTx) SaveAutonomousPolicy(owner SEOBridgeMember, change SEOAutonomousPolicyChange) (*SEOAutonomousPolicy, error) {
	if !owner.Operator() || owner.ID == "" {
		return nil, ErrSEOBridgeDenied
	}
	p, err := x.AutonomousPolicy()
	if err != nil {
		return nil, err
	}
	if p == nil {
		p = &SEOAutonomousPolicy{ID: uuid.NewString(), SiteID: x.Site.ID}
	}
	if p.Revision != change.Revision {
		return nil, ErrSEOAutonomousConflict
	}
	for i, language := range change.Settings.AllowedLanguages {
		change.Settings.AllowedLanguages[i] = strings.ToLower(strings.TrimSpace(language))
	}
	paths := x.Site.Paths
	if !change.Enabled && p.Revision > 0 {
		paths = append(slices.Clone(paths), p.Settings.AllowedPaths...)
	}
	if !validAutonomousSettings(change.Settings, paths) {
		return nil, ErrSEOTaskInput
	}
	body, err := json.Marshal(change.Settings)
	if err != nil {
		return nil, err
	}
	p.Revision++
	p.Enabled, p.Settings = change.Enabled, change.Settings
	err = x.q.QueryRowContext(x.ctx, `INSERT INTO seo.autonomous_policy_versions(site_id,id,revision,enabled,actor_id,settings)
VALUES($1,$2,$3,$4,$5,$6) RETURNING created_at`, p.SiteID, p.ID, p.Revision, p.Enabled, owner.ID, body).Scan(&p.CreatedAt)
	return p, err
}

type SEOContentRequest struct {
	Mode       string `json:"mode"`
	TargetPath string `json:"target_path"`
	Language   string `json:"language,omitempty"`
	ImageCount *int   `json:"image_count,omitempty"`
}

type SEOOriginalBlock struct {
	Kind         string `json:"kind"`
	HeadingLevel int    `json:"heading_level,omitempty"`
	Text         string `json:"text"`
}

type SEOOriginalContent struct {
	Title             string                    `json:"title"`
	Description       string                    `json:"description"`
	Blocks            []SEOOriginalBlock        `json:"blocks"`
	WordPressBodyHash string                    `json:"wordpress_body_sha256,omitempty"`
	WordPressSEOHash  string                    `json:"wordpress_seo_sha256,omitempty"`
	WordPressEditMode string                    `json:"wordpress_edit_mode,omitempty"`
	ProtectedBlocks   []seoimage.ProtectedBlock `json:"protected_blocks,omitempty"`
	ManagedBody       *wordpress.ManagedBody    `json:"managed_body,omitempty"`
}

const (
	SEOBodyPlain         = "plain"
	SEOBodyPreserveSlots = "preserve_slots"
)

func (o *SEOOriginalContent) KeepsWordPressSlots() bool {
	// R6-02 wrote a hash only for its fixed-slot body captures.
	return o != nil && (o.WordPressEditMode == SEOBodyPreserveSlots ||
		o.WordPressEditMode == "" && wordpress.ValidHash(o.WordPressBodyHash))
}

func sameSEOOriginalContent(a, b *SEOOriginalContent) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Title == b.Title && a.Description == b.Description && slices.Equal(a.Blocks, b.Blocks) &&
		a.WordPressBodyHash == b.WordPressBodyHash && a.WordPressSEOHash == b.WordPressSEOHash && a.WordPressEditMode == b.WordPressEditMode &&
		slices.Equal(a.ProtectedBlocks, b.ProtectedBlocks) && reflect.DeepEqual(a.ManagedBody, b.ManagedBody)
}

type SEOContentRun struct {
	ProposalID string `json:"proposal_id"`
	TaskID     string `json:"task_id"`
	SiteID     string `json:"site_id"`
	SEOContentRequest
	TargetURL      string                  `json:"target_url"`
	PageID         string                  `json:"target_page_id,omitempty"`
	PageVersion    string                  `json:"source_page_version,omitempty"`
	Original       *SEOOriginalContent     `json:"original,omitempty"`
	RefreshedFrom  string                  `json:"source_recaptured_from_task_id,omitempty"`
	Market         string                  `json:"market,omitempty"`
	ContentType    string                  `json:"content_type"`
	Action         string                  `json:"action"`
	Policy         SEOAutonomousPolicy     `json:"policy"`
	ReleasePolicy  *SEOReleasePolicy       `json:"release_policy,omitempty"`
	TopicAdmission string                  `json:"topic_admission_id,omitempty"`
	PageUpdate     *SEOPageUpdateAdmission `json:"page_update,omitempty"`
}

const seoUTCDay = "date_trunc('day',statement_timestamp(),'UTC')"

// SEOProposalQuotaError carries the reset for the UTC day actually checked.
// Recording the wait after midnight still refers to the exhausted day.
type SEOProposalQuotaError struct{ ResetAt time.Time }

func (e *SEOProposalQuotaError) Error() string { return ErrSEOAutonomousQuota.Error() }

func (e *SEOProposalQuotaError) Unwrap() error { return ErrSEOAutonomousQuota }

func admitSEOContent(ctx context.Context, tx *sql.Tx, profile SEOSiteProfile, paths []string, request SEOContentRequest, topic ...*seoTopicAdmission) (*SEOContentRun, error) {
	var admission *seoTopicAdmission
	if len(topic) == 1 {
		admission = topic[0]
	}
	return admitSEOContentBound(ctx, tx, profile, paths, request, admission, nil)
}

func admitSEOContentBound(ctx context.Context, tx *sql.Tx, profile SEOSiteProfile, paths []string, request SEOContentRequest,
	topic *seoTopicAdmission, pageUpdate *SEOPageUpdateAdmission) (*SEOContentRun, error) {
	p, err := readAutonomousPolicy(ctx, tx, profile.ID)
	if err != nil {
		return nil, err
	}
	topicCreate := topic != nil && topic.Path == request.TargetPath && request.Mode == "create"
	managedUpdate := pageUpdate != nil && pageUpdate.Site == profile.ID && pageUpdate.Path == request.TargetPath && request.Mode == "update"
	if p == nil || !p.Enabled ||
		!topicCreate && !managedUpdate && !slices.Contains(p.Settings.AllowedPaths, request.TargetPath) || !slices.Contains(paths, request.TargetPath) {
		return nil, ErrSEOAutonomousPolicy
	}
	request.Language = strings.ToLower(strings.TrimSpace(request.Language))
	if request.Language == "" {
		request.Language = strings.ToLower(profile.Language)
	}
	if !slices.Contains(p.Settings.AllowedLanguages, request.Language) {
		return nil, ErrSEOAutonomousPolicy
	}
	action := seoCreateDraft
	if request.Mode == "update" {
		action = seoUpdateBody
	} else if request.Mode != "create" {
		return nil, ErrSEOTaskInput
	}
	if !slices.Contains(p.Settings.AllowedActions, action) || !slices.Contains(p.Settings.AllowedContentTypes, "article") {
		return nil, ErrSEOAutonomousPolicy
	}
	var proposals int
	var reset time.Time
	if err := tx.QueryRowContext(ctx, `SELECT count(*), `+seoUTCDay+`+INTERVAL '24 hours'
FROM seo.autonomous_content_runs WHERE site_id=$1 AND created_at>=`+seoUTCDay, profile.ID).Scan(&proposals, &reset); err != nil {
		return nil, err
	}
	if proposals >= p.Settings.MaxDailyProposals {
		return nil, &SEOProposalQuotaError{ResetAt: reset}
	}
	run := &SEOContentRun{ProposalID: uuid.NewString(), SiteID: profile.ID, SEOContentRequest: request,
		TargetURL: profile.Origin + request.TargetPath, Market: profile.Market, ContentType: "article", Action: action, Policy: *p}
	releasePolicy, err := readSEOReleasePolicy(ctx, tx, profile.ID)
	if err != nil {
		return nil, err
	}
	releaseAction := wordpress.PublishDraft
	if request.Mode == "update" {
		releaseAction = wordpress.UpdateReleased
	}
	if releasePolicy.allows(request.TargetPath, releaseAction) || managedUpdate && releasePolicy.allowsManagedUpdate(releaseAction) {
		if err := releasePolicy.currentOwner(ctx, tx); err != nil {
			return nil, err
		}
		run.ReleasePolicy = releasePolicy
	}
	if topicCreate {
		if !run.ReleasePolicy.allowsTopicPath(request.TargetPath) {
			return nil, ErrSEOTopicScope
		}
		run.TopicAdmission = topic.ID
	}
	if managedUpdate {
		if !run.ReleasePolicy.allowsManagedUpdate(releaseAction) {
			return nil, ErrSEOReleaseAuthority
		}
		run.PageUpdate = pageUpdate
	}
	if run.ReleasePolicy != nil && run.ReleasePolicy.Images != nil {
		images := run.ReleasePolicy.Images
		count := images.DefaultCount
		if request.ImageCount != nil {
			count = *request.ImageCount
		}
		maxUses := images.MaxBodyUses
		if images.AllowFeatured {
			maxUses++
		}
		if !images.valid(run.ReleasePolicy.BlocksAICost()) || count < 0 || count > min(images.MaxAssets, maxUses) {
			return nil, ErrSEOTaskInput
		}
		run.ImageCount = &count
	} else if request.ImageCount != nil && *request.ImageCount != 0 {
		return nil, ErrSEOAutonomousPolicy
	}
	record, page, version, err := currentContentPage(ctx, tx, profile.ID, run.TargetPath, run.TargetURL)
	if err != nil {
		return nil, err
	}
	if action == seoCreateDraft {
		mapped, err := hasRecordedSEOContentObject(ctx, tx, run)
		if err != nil {
			return nil, err
		}
		if version != "" || mapped {
			return nil, ErrSEOAutonomousConflict
		}
	} else {
		original, err := originalSEOContent(record, run.TargetURL)
		if err != nil {
			return nil, err
		}
		if managedUpdate && (version != pageUpdate.EvidenceVersion || !original.UsesManagedWordPressBody()) {
			return nil, ErrSEOPageUpdateStale
		}
		run.PageID, run.PageVersion, run.Original = page, version, original
	}
	return run, nil
}

func hasRecordedSEOContentObject(ctx context.Context, q seoReadRow, run *SEOContentRun) (bool, error) {
	var mapped bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(
  SELECT 1 FROM seo.cms_objects object JOIN seo.cms_connections connection
  ON (connection.site_id,connection.id,connection.remote_identity)=(object.site_id,object.connection_id,object.remote_identity)
  WHERE object.site_id=$1 AND object.source_path=$2 AND object.object_type IN ('post','page')
    AND connection.is_current AND connection.canonical_origin || object.source_path=$3
)`, run.SiteID, run.TargetPath, run.TargetURL).Scan(&mapped)
	return mapped, err
}

func currentContentPage(ctx context.Context, q seoReadRow, site, path, target string) ([]byte, string, string, error) {
	var raw []byte
	var page, version string
	err := q.QueryRowContext(ctx, `SELECT p.id,v.id,v.record FROM seo.pages p JOIN seo.page_versions v ON (v.site_id,v.page_id)=(p.site_id,p.id)
WHERE p.site_id=$1 AND p.url_key IN ($2,$3) ORDER BY v.created_at DESC,v.id DESC LIMIT 1`, site, path, target).
		Scan(&page, &version, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return raw, page, version, err
}

func originalSEOContent(raw []byte, target string) (*SEOOriginalContent, error) {
	var capture struct {
		Response int    `json:"response_status"`
		URL      string `json:"final_url"`
		Content  struct {
			Status            string                    `json:"status"`
			Truncated         bool                      `json:"truncated"`
			Blocks            []SEOOriginalBlock        `json:"blocks"`
			WordPressBodyHash string                    `json:"wordpress_body_sha256"`
			WordPressSEOHash  string                    `json:"wordpress_seo_sha256"`
			WordPressEditMode string                    `json:"wordpress_edit_mode"`
			ProtectedBlocks   []seoimage.ProtectedBlock `json:"protected_blocks"`
			ManagedBody       *wordpress.ManagedBody    `json:"managed_body"`
			Metadata          struct {
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"metadata"`
		} `json:"content"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &capture) != nil || capture.Response != 200 || capture.URL != target ||
		capture.Content.Status != "complete" || capture.Content.Truncated || len(capture.Content.Blocks) == 0 {
		return nil, ErrSEOContentSource
	}
	if capture.Content.WordPressBodyHash != "" && !wordpress.ValidHash(capture.Content.WordPressBodyHash) ||
		capture.Content.WordPressSEOHash != "" && !wordpress.ValidHash(capture.Content.WordPressSEOHash) {
		return nil, ErrSEOContentSource
	}
	content := &SEOOriginalContent{Title: capture.Content.Metadata.Title, Description: capture.Content.Metadata.Description,
		Blocks: capture.Content.Blocks, WordPressBodyHash: capture.Content.WordPressBodyHash, WordPressEditMode: capture.Content.WordPressEditMode,
		ProtectedBlocks: capture.Content.ProtectedBlocks, ManagedBody: capture.Content.ManagedBody,
		WordPressSEOHash: capture.Content.WordPressSEOHash}
	switch content.WordPressEditMode {
	case "", SEOBodyPlain, SEOBodyPreserveSlots:
		if content.ManagedBody != nil {
			return nil, ErrSEOContentSource
		}
	case SEOBodyManagedBlocks:
		if !content.UsesManagedWordPressBody() {
			return nil, ErrSEOContentSource
		}
	default:
		return nil, ErrSEOContentSource
	}
	snapshot, err := json.Marshal(content)
	if err != nil || len(snapshot) > 20000 {
		return nil, ErrSEOContentSource
	}
	return content, nil
}

func saveSEOContentRun(ctx context.Context, tx *sql.Tx, task string, run *SEOContentRun) error {
	run.TaskID = task
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.autonomous_content_runs(site_id,task_id,proposal_id,policy_id,policy_revision,
target_path,page_id,page_version_id,record) VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),$9)`,
		run.SiteID, task, run.ProposalID, run.Policy.ID, run.Policy.Revision, run.TargetPath, run.PageID, run.PageVersion, raw)
	return err
}

func freezeSEOContentModels(ctx context.Context, tx *sql.Tx, models map[string]SEOModelSnapshot, policy SEOAutonomousPolicy, retry LLMRetryPolicy) error {
	stage := min(int32(48000), policy.Settings.MaxTaskTokens)
	budget := SEOModelBudget{TaskTokens: policy.Settings.MaxTaskTokens, StageTokens: stage, MaxOutputTokens: 7000, TimeoutSeconds: 120}
	for _, role := range seoContentRoles {
		if err := lockSEOWorkflowRole(ctx, tx, role); errors.Is(err, sql.ErrNoRows) {
			return ErrSEOModelIndependence
		} else if err != nil {
			return err
		}
		snapshot, err := freezeSEOModelBinding(ctx, tx, role, budget, retry)
		if errors.Is(err, ErrSEOModelBindingMissing) || errors.Is(err, ErrSEOModelUnavailable) {
			return fmt.Errorf("%w: %s", ErrSEOModelIndependence, role)
		}
		if err != nil {
			return err
		}
		models[role] = snapshot
	}
	if !independentSEOModels(models, policy.Settings) {
		return ErrSEOModelIndependence
	}
	for role, snapshot := range models {
		snapshot.Budget.TaskTokens = policy.Settings.MaxTaskTokens
		models[role] = snapshot
	}
	return nil
}

func independentSEOModels(models map[string]SEOModelSnapshot, settings SEOAutonomousSettings) bool {
	profiles := map[int64]string{}
	names := map[string]string{}
	for _, role := range seoContentRoles {
		model := models[role]
		if model.Role != role || len(model.Candidates) == 0 {
			return false
		}
		var allowed []int64
		switch role {
		case SEOReviewerRole:
			allowed = settings.ReviewerProfiles
		case SEOFinalQARole:
			allowed = settings.FinalProfiles
		}
		for _, candidate := range model.Candidates {
			name := strings.ToLower(strings.TrimSpace(candidate.Model))
			if i := strings.LastIndexByte(name, '/'); i >= 0 {
				name = name[i+1:]
			}
			if name == "" || candidate.ProfileID <= 0 || candidate.ProfileRevision <= 0 ||
				len(allowed) > 0 && !slices.Contains(allowed, candidate.ProfileID) {
				return false
			}
			if other := profiles[candidate.ProfileID]; other != "" && other != role {
				return false
			}
			if other := names[name]; other != "" && other != role {
				return false
			}
			profiles[candidate.ProfileID], names[name] = role, role
		}
	}
	return true
}
