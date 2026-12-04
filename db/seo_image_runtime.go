package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/google/uuid"
)

const (
	SEOImageStage   = "image_gen"
	SEOImageGenRole = "seo_image_gen"
	SEOVisualQARole = "seo_visual_qa"
)

var (
	ErrSEOImageDeliveryUnknown = errors.New("image_delivery_unknown")
	ErrSEOImageRequired        = errors.New("required_image_unavailable")
	ErrSEOImageProgressChanged = errors.New("image_attempt_progress_changed")
)

func FreezeSEOImageModels(ctx context.Context, tx *sql.Tx, models map[string]SEOModelSnapshot, run *SEOContentRun, retry LLMRetryPolicy) error {
	if run == nil || run.ImageCount == nil || *run.ImageCount == 0 {
		return nil
	}
	if run.ReleasePolicy == nil || run.ReleasePolicy.Images == nil {
		return ErrSEOAutonomousPolicy
	}
	stageTokens := min(int32(12000), run.Policy.Settings.MaxTaskTokens)
	budget := SEOModelBudget{TaskTokens: run.Policy.Settings.MaxTaskTokens, StageTokens: stageTokens, MaxOutputTokens: 512, TimeoutSeconds: 90}
	for _, role := range []string{SEOImageGenRole, SEOVisualQARole} {
		if err := lockSEOWorkflowRole(ctx, tx, role); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSEOModelUnavailable
			}
			return err
		}
		snapshot, err := freezeSEOModelBinding(ctx, tx, role, budget, retry)
		if err != nil {
			return err
		}
		costBlocks := run.ReleasePolicy.BlocksAICost()
		snapshot.Candidates = selectSEOImageModelCandidates(snapshot.Candidates, role, costBlocks, int(stageTokens), models)
		if len(snapshot.Candidates) == 0 {
			return ErrSEOModelIndependence
		}
		models[role] = snapshot
	}
	return nil
}

func selectSEOImageModelCandidates(candidates []SEOModelCandidate, role string, costBlocks bool, stageTokens int, models map[string]SEOModelSnapshot) []SEOModelCandidate {
	return slices.DeleteFunc(candidates, func(c SEOModelCandidate) bool {
		if c.Provider != "openai" || c.Price.Currency != "EUR" {
			return true
		}
		if role == SEOImageGenRole {
			return !c.ImageGeneration || costBlocks && c.Price.ImageMicros <= 0
		}
		if !c.VisionInput || costBlocks && seoVisionReserveCost(c, stageTokens) <= 0 {
			return true
		}
		// The visual reviewer cannot be any of the generation or text-writing
		// candidates. This also applies if a fallback becomes active.
		for _, independent := range []string{SEOImageGenRole, SEOContentRole, SEORepairerRole} {
			for _, other := range models[independent].Candidates {
				if c.ProfileID == other.ProfileID || strings.EqualFold(c.Model, other.Model) {
					return true
				}
			}
		}
		return false
	})
}

type SEOApprovedImage struct {
	Plan         seoimage.PlanItem `json:"plan"`
	AssetID      string            `json:"asset_id"`
	SHA256       string            `json:"sha256"`
	VisualQAID   string            `json:"visual_qa_id"`
	VisualQAHash string            `json:"visual_qa_hash"`
	Width        int               `json:"width"`
	Height       int               `json:"height"`
	Size         int               `json:"size_bytes"`
}

type SEOImageAsset struct {
	SiteID, TaskID, ID, PlanID, SHA256, Format string
	Revision, Generation, Width, Height, Size  int
	Data                                       []byte
}

func ReadSEOImageAsset(ctx context.Context, q seoReadRow, site, task, assetID string) (SEOImageAsset, error) {
	out := SEOImageAsset{SiteID: site, TaskID: task, ID: assetID}
	if _, err := uuid.Parse(assetID); err != nil {
		return out, ErrSEOTaskNotFound
	}
	err := q.QueryRowContext(ctx, `SELECT proposal_revision,plan_id,attempt,sha256,format,width,height,size_bytes,data
FROM seo.image_assets WHERE (site_id,task_id,id)=($1,$2,$3)`, site, task, assetID).
		Scan(&out.Revision, &out.PlanID, &out.Generation, &out.SHA256, &out.Format, &out.Width, &out.Height, &out.Size, &out.Data)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrSEOTaskNotFound
	}
	return out, err
}

type SEOImageAttempt struct {
	ID, SiteID, TaskID, ContentHash, PlanID, Kind, AssetID string
	Revision, Generation, Attempt, ReservedTokens          int
	ReservedMicros                                         int64
	Model                                                  SEOModelCandidate
}

type SEOImageOutcome struct {
	Status             string `json:"-"`
	Reason             string `json:"reason,omitempty"`
	RemoteID           string `json:"provider_request_id,omitempty"`
	ProviderHTTPStatus int    `json:"provider_http_status,omitempty"`
	AlternateOnly      bool   `json:"alternate_only,omitempty"`
	Alt                string `json:"alt,omitempty"`
	AssetID            string `json:"asset_id,omitempty"`
	AssetSHA256        string `json:"asset_sha256,omitempty"`
	InputTokens        int    `json:"input_tokens,omitempty"`
	OutputTokens       int    `json:"output_tokens,omitempty"`
	ChargedMicros      int64  `json:"charged_micros"`
}

type seoImageHistory struct {
	SEOImageAttempt
	SEOImageOutcome
	Hash, ClaimHash     string
	Width, Height, Size int
}

func (h seoImageHistory) disablesCandidate() bool {
	return h.Status == "retry" && (h.AlternateOnly || h.Reason == "image_provider_unavailable")
}

type SEOImageWork struct {
	Article SEOArticleVersion
	Policy  SEOImagePolicy
	history []seoImageHistory
	models  map[string]SEOModelSnapshot
}

type SEOImageStep struct {
	Kind, AssetID, Feedback string
	Generation, Attempt     int
	PreviousProfileID       int64
	previousID              string
	afterUnknown            bool
	preferAlternate         bool
}

type seoImageQuery interface {
	seoReadRow
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func loadSEOImageModels(ctx context.Context, q seoReadRow, site, task string) (map[string]SEOModelSnapshot, error) {
	var snapshots []byte
	if err := q.QueryRowContext(ctx, "SELECT workflow_models FROM seo.tasks WHERE (site_id,id)=($1,$2)", site, task).Scan(&snapshots); err != nil {
		return nil, err
	}
	var models map[string]SEOModelSnapshot
	err := json.Unmarshal(snapshots, &models)
	return models, err
}

func loadSEOImageHistory(ctx context.Context, q seoImageQuery, run *SEOContentRun, revision int, hash string) ([]seoImageHistory, error) {
	rows, err := q.QueryContext(ctx, `SELECT a.id::text,a.plan_id,a.generation,a.kind,a.attempt,COALESCE(r.status,'unknown'),
 COALESCE(r.detail,'{}'::jsonb),COALESCE(r.detail_hash,''),a.model,a.claim_hash,
 COALESCE(asset.width,0),COALESCE(asset.height,0),COALESCE(asset.size_bytes,0)
FROM seo.image_attempts a LEFT JOIN seo.image_attempt_results r ON r.attempt_id=a.id
LEFT JOIN seo.image_assets asset ON (asset.site_id,asset.task_id,asset.proposal_revision,asset.plan_id,asset.attempt)=
 (a.site_id,a.task_id,a.proposal_revision,a.plan_id,a.generation)
WHERE (a.site_id,a.task_id,a.proposal_revision,a.content_hash)=($1,$2,$3,$4)
ORDER BY a.generation,a.kind,a.attempt`, run.SiteID, run.TaskID, revision, hash)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history []seoImageHistory
	for rows.Next() {
		var row seoImageHistory
		var detail, model []byte
		if err := rows.Scan(&row.ID, &row.PlanID, &row.Generation, &row.Kind, &row.Attempt, &row.Status,
			&detail, &row.Hash, &model, &row.ClaimHash, &row.Width, &row.Height, &row.Size); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(detail, &row.SEOImageOutcome); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(model, &row.Model); err != nil {
			return nil, err
		}
		history = append(history, row)
	}
	return history, rows.Err()
}

func (w SEOImageWork) latest(planID string) (generation, review seoImageHistory) {
	for _, row := range w.history {
		if row.PlanID == planID {
			if row.Kind == "generate" {
				generation = row
			} else {
				review = row
			}
		}
	}
	return generation, review
}

func exhaustedSEOImage(plan seoimage.PlanItem, previous seoImageHistory) (SEOImageStep, error) {
	if previous.Status == "unknown" {
		return SEOImageStep{}, ErrSEOImageDeliveryUnknown
	}
	if plan.Required {
		if (previous.Status == "denied" || previous.Status == "retry") && previous.Reason != "" {
			return SEOImageStep{}, errors.New(previous.Reason)
		}
		return SEOImageStep{}, ErrSEOImageRequired
	}
	return SEOImageStep{}, nil
}

func (w SEOImageWork) retry(plan seoimage.PlanItem, step SEOImageStep, ordinal int, previous seoImageHistory) (SEOImageStep, error) {
	if previous.Status == "denied" || ordinal > w.Policy.MaxAttempts || previous.Status == "unknown" && !w.Policy.RetryUnknown {
		return exhaustedSEOImage(plan, previous)
	}
	switch previous.Status {
	case "retry", "unknown":
		step.PreviousProfileID = previous.Model.ProfileID
		step.previousID = previous.ID
		step.afterUnknown = previous.Status == "unknown"
		step.preferAlternate = true
	}
	if previous.disablesCandidate() && len(w.Candidates(plan, step, w.models[step.role()])) == 0 {
		return exhaustedSEOImage(plan, previous)
	}
	return step, nil
}

func (w SEOImageWork) Next(plan seoimage.PlanItem) (SEOImageStep, error) {
	generation, review := w.latest(plan.ID)
	nextGeneration := SEOImageStep{Kind: "generate", Generation: generation.Generation + 1, Attempt: 1}
	if generation.Status != "generated" {
		if generation.Status == "rejected" {
			nextGeneration.Feedback = generation.Reason
		}
		return w.retry(plan, nextGeneration, nextGeneration.Generation, generation)
	}
	nextReview := SEOImageStep{Kind: "visual", Generation: generation.Generation, Attempt: 1, AssetID: generation.SEOImageOutcome.AssetID}
	if review.Generation != generation.Generation {
		return nextReview, nil
	}
	switch review.Status {
	case "passed":
		return SEOImageStep{}, nil
	case "rejected":
		nextGeneration.Feedback = review.Reason
		return w.retry(plan, nextGeneration, nextGeneration.Generation, review)
	case "retry", "denied", "unknown":
		nextReview.Attempt = review.Attempt + 1
		return w.retry(plan, nextReview, nextReview.Attempt, review)
	default:
		return SEOImageStep{}, ErrSEOAutonomousConflict
	}
}

func (s SEOImageStep) role() string {
	if s.Kind == "visual" {
		return SEOVisualQARole
	}
	return SEOImageGenRole
}

// Candidates preserves the frozen ordering inside each group. After a provider
// failure or uncertain call, unused alternatives precede previously tried ones.
// A model-specific provider failure excludes that candidate from the remaining
// attempts for the current generation role or visual check.
func (w SEOImageWork) Candidates(plan seoimage.PlanItem, step SEOImageStep, snapshot SEOModelSnapshot) []SEOModelCandidate {
	tried := make(map[int64]bool)
	denied := make(map[int64]bool)
	for _, row := range w.history {
		if row.PlanID != plan.ID || row.Kind != step.Kind || row.Kind == "visual" && row.Generation != step.Generation {
			continue
		}
		tried[row.Model.ProfileID] = true
		denied[row.Model.ProfileID] = denied[row.Model.ProfileID] || row.disablesCandidate()
	}
	var candidates, used []SEOModelCandidate
	var previous *SEOModelCandidate
	for _, candidate := range snapshot.Candidates {
		if denied[candidate.ProfileID] {
			continue
		}
		switch {
		case !step.preferAlternate || !tried[candidate.ProfileID]:
			candidates = append(candidates, candidate)
		case candidate.ProfileID == step.PreviousProfileID:
			previous = &candidate
		default:
			used = append(used, candidate)
		}
	}
	candidates = append(candidates, used...)
	if previous != nil {
		candidates = append(candidates, *previous)
	}
	return candidates
}

func ApprovedSEOImages(ctx context.Context, q seoImageQuery, run *SEOContentRun, revision int, draft SEOArticleDraft) ([]SEOApprovedImage, error) {
	if run.ImageCount == nil || *run.ImageCount == 0 {
		return nil, nil
	}
	if run.ReleasePolicy == nil || run.ReleasePolicy.Images == nil || len(draft.Images) != *run.ImageCount {
		return nil, ErrSEOAutonomousConflict
	}
	raw, err := json.Marshal(draft)
	if err != nil {
		return nil, err
	}
	history, err := loadSEOImageHistory(ctx, q, run, revision, seoDigest(raw))
	if err != nil {
		return nil, err
	}
	models, err := loadSEOImageModels(ctx, q, run.SiteID, run.TaskID)
	if err != nil {
		return nil, err
	}
	work := SEOImageWork{Policy: *run.ReleasePolicy.Images, history: history, models: models}
	out := make([]SEOApprovedImage, 0, len(draft.Images))
	for _, plan := range draft.Images {
		step, err := work.Next(plan)
		if err != nil {
			return nil, err
		}
		if step.Kind != "" {
			return nil, ErrSEOAutonomousConflict
		}
		generation, row := work.latest(plan.ID)
		if row.Status != "passed" || generation.Generation != row.Generation {
			continue
		}
		if row.SEOImageOutcome.AssetID == "" || row.AssetSHA256 == "" || row.Hash == "" || row.Width == 0 || row.Height == 0 ||
			generation.Status != "generated" || generation.SEOImageOutcome.AssetID != row.SEOImageOutcome.AssetID || generation.AssetSHA256 != row.AssetSHA256 {
			return nil, ErrSEOAutonomousConflict
		}
		for _, ref := range []SEOProfileRef{row.Model.SEOProfileRef, generation.Model.SEOProfileRef} {
			if err := requireSEOImageProfile(ctx, q, ref); err != nil {
				return nil, err
			}
		}
		plan.Alt = row.Alt
		out = append(out, SEOApprovedImage{Plan: plan, AssetID: row.SEOImageOutcome.AssetID, SHA256: row.AssetSHA256, VisualQAID: row.ID,
			VisualQAHash: row.Hash, Width: row.Width, Height: row.Height, Size: row.Size})
	}
	return out, nil
}

func requireSEOImageProfile(ctx context.Context, q seoReadRow, ref SEOProfileRef) error {
	var profile int64
	err := q.QueryRowContext(ctx, `SELECT profile.id FROM public.llm_profiles profile
JOIN public.llm_profile_versions version ON version.profile_id=profile.id AND version.config_revision=$2
WHERE profile.id=$1 AND profile.seo_revoked_at IS NULL FOR SHARE OF profile`, ref.ProfileID, ref.ProfileRevision).Scan(&profile)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOModelUnavailable
	}
	return err
}

func loadSEOImageWork(ctx context.Context, tx *sql.Tx, shared, intent int64, token string) (lockedSEOWorkflow, SEOWorkflowStage, SEOImageWork, error) {
	w, err := lockSEOWorkflow(ctx, tx, shared)
	if err != nil {
		return w, SEOWorkflowStage{}, SEOImageWork{}, err
	}
	stage, err := lockWorkflowIntent(ctx, tx, w, intent, token)
	if err != nil {
		return w, stage, SEOImageWork{}, err
	}
	run := w.content
	if stage.Type != SEOImageStage || run == nil || run.ImageCount == nil || *run.ImageCount < 1 || run.ReleasePolicy == nil || run.ReleasePolicy.Images == nil ||
		len(stage.Dependencies) != 1 {
		return w, stage, SEOImageWork{}, ErrSEOAutonomousConflict
	}
	if err := requireSEOContentPolicy(ctx, tx, run); err != nil {
		return w, stage, SEOImageWork{}, err
	}
	rel, err := readSEOReleasePolicy(ctx, tx, w.site)
	if err != nil {
		return w, stage, SEOImageWork{}, err
	}
	if !rel.Authorizes(run.ReleasePolicy) || rel.Images == nil {
		return w, stage, SEOImageWork{}, ErrSEOAutonomousPolicy
	}
	if err := rel.currentOwner(ctx, tx); err != nil {
		return w, stage, SEOImageWork{}, err
	}
	final, _, err := readEditorialStage(ctx, tx, w.site, w.task, stage.Dependencies[0])
	if err != nil {
		return w, stage, SEOImageWork{}, err
	}
	if final.Type != "final_qa" {
		return w, stage, SEOImageWork{}, ErrSEOAutonomousConflict
	}
	ev, err := loadSEOApprovalEvidence(ctx, tx, run, final.Definition.ProposalRevision)
	if err != nil {
		return w, stage, SEOImageWork{}, err
	}
	if ev.final.ID != final.ID || ev.article == nil || len(ev.article.Draft.Images) != *run.ImageCount {
		return w, stage, SEOImageWork{}, ErrSEOAutonomousConflict
	}
	if err := verifySEOApprovalModels(ctx, tx, run, ev); err != nil {
		return w, stage, SEOImageWork{}, err
	}
	if err := checkSEOApprovalTarget(ctx, tx, run); err != nil {
		return w, stage, SEOImageWork{}, err
	}
	history, err := loadSEOImageHistory(ctx, tx, run, ev.article.Revision, ev.article.ContentHash)
	if err != nil {
		return w, stage, SEOImageWork{}, err
	}
	claimHash := seoDigest([]byte(token))
	refresh := false
	for _, previous := range history {
		if previous.Status == "unknown" && previous.Hash == "" && previous.ClaimHash != claimHash {
			if err := sealSEOImageUnknown(ctx, tx, previous); err != nil && !errors.Is(err, ErrSEOImageProgressChanged) {
				return w, stage, SEOImageWork{}, err
			}
			refresh = true
		}
	}
	if refresh {
		history, err = loadSEOImageHistory(ctx, tx, run, ev.article.Revision, ev.article.ContentHash)
		if err != nil {
			return w, stage, SEOImageWork{}, err
		}
	}
	models, err := loadSEOImageModels(ctx, tx, w.site, w.task)
	return w, stage, SEOImageWork{Article: *ev.article, Policy: *run.ReleasePolicy.Images, history: history, models: models}, err
}

func (d *DB) LoadSEOImageWork(ctx context.Context, shared, intent int64, token string) (SEOImageWork, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return SEOImageWork{}, err
	}
	defer tx.Rollback()
	_, _, work, err := loadSEOImageWork(ctx, tx, shared, intent, token)
	if err != nil {
		return SEOImageWork{}, err
	}
	return work, tx.Commit()
}

func seoVisionReserveCost(candidate SEOModelCandidate, tokens int) int64 {
	maxPrice := max(candidate.Price.InputPerM, candidate.Price.OutputPerM)
	cost := math.Ceil(float64(tokens) * maxPrice)
	if candidate.Price.InputPerM <= 0 || candidate.Price.OutputPerM <= 0 || math.IsNaN(cost) || math.IsInf(cost, 0) || cost > 1e9 {
		return 0
	}
	return int64(cost)
}

func (d *DB) ReserveSEOImageAttempt(ctx context.Context, shared, intent int64, token, planID, contentHash string, step SEOImageStep, candidate SEOModelCandidate) (SEOImageAttempt, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return SEOImageAttempt{}, err
	}
	defer tx.Rollback()
	w, stage, work, err := loadSEOImageWork(ctx, tx, shared, intent, token)
	if err != nil {
		return SEOImageAttempt{}, err
	}
	index := slices.IndexFunc(work.Article.Draft.Images, func(item seoimage.PlanItem) bool { return item.ID == planID })
	if index < 0 || contentHash != work.Article.ContentHash {
		return SEOImageAttempt{}, ErrSEOAutonomousConflict
	}
	want, err := work.Next(work.Article.Draft.Images[index])
	if err != nil || want.Kind == "" || want != step {
		return SEOImageAttempt{}, ErrSEOImageProgressChanged
	}
	role := step.role()
	if err := lockSEOWorkflowRole(ctx, tx, role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SEOImageAttempt{}, ErrSEOModelUnavailable
		}
		return SEOImageAttempt{}, err
	}
	snapshot := work.models[role]
	candidates := work.Candidates(work.Article.Draft.Images[index], step, snapshot)
	selected := slices.IndexFunc(candidates, func(c SEOModelCandidate) bool { return c.SEOProfileRef == candidate.SEOProfileRef })
	if selected < 0 || snapshot.Role != role || snapshot.Version != 1 {
		return SEOImageAttempt{}, ErrSEOModelUnavailable
	}
	candidate = candidates[selected]
	if err := requireSEOImageProfile(ctx, tx, candidate.SEOProfileRef); err != nil {
		return SEOImageAttempt{}, err
	}
	if step.Kind == "visual" {
		generation := slices.IndexFunc(work.history, func(g seoImageHistory) bool {
			return g.PlanID == planID && g.Generation == step.Generation && g.Kind == "generate" &&
				g.Status == "generated" && g.SEOImageOutcome.AssetID == step.AssetID
		})
		if generation < 0 {
			return SEOImageAttempt{}, ErrSEOAutonomousConflict
		}
		if err := requireSEOImageProfile(ctx, tx, work.history[generation].Model.SEOProfileRef); err != nil {
			return SEOImageAttempt{}, err
		}
	}
	attempt := SEOImageAttempt{ID: uuid.NewString(), SiteID: w.site, TaskID: w.task, ContentHash: contentHash, Revision: work.Article.Revision, PlanID: planID,
		Generation: step.Generation, Kind: step.Kind, Attempt: step.Attempt, AssetID: step.AssetID, Model: candidate}
	if step.Kind == "generate" && candidate.ImageGeneration {
		attempt.ReservedMicros = candidate.Price.ImageMicros
	} else if step.Kind == "visual" && candidate.VisionInput {
		attempt.ReservedTokens = int(snapshot.Budget.StageTokens)
		if candidate.ContextWindowK > 0 {
			attempt.ReservedTokens = min(attempt.ReservedTokens, 1024*candidate.ContextWindowK)
		}
		attempt.ReservedMicros = seoVisionReserveCost(candidate, attempt.ReservedTokens)
	}
	costBlocks := w.content.ReleasePolicy.BlocksAICost()
	if costBlocks && attempt.ReservedMicros <= 0 {
		return SEOImageAttempt{}, ErrSEOAutonomousQuota
	}
	if candidate.Price.Currency != "EUR" || step.Kind == "generate" && !candidate.ImageGeneration || step.Kind == "visual" && attempt.ReservedTokens <= 0 {
		return SEOImageAttempt{}, ErrSEOModelUnavailable
	}
	if step.afterUnknown {
		i := slices.IndexFunc(work.history, func(row seoImageHistory) bool { return row.ID == step.previousID })
		if i < 0 {
			return SEOImageAttempt{}, ErrSEOAutonomousConflict
		}
		if err := sealSEOImageUnknown(ctx, tx, work.history[i]); err != nil {
			return SEOImageAttempt{}, err
		}
	}
	model, err := json.Marshal(candidate)
	if err != nil {
		return SEOImageAttempt{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.image_attempts(id,site_id,task_id,stage_id,proposal_revision,content_hash,
 plan_id,generation,kind,attempt,asset_id,claim_hash,model,reserved_micros,reserved_tokens)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NULLIF($11,'')::uuid,$12,$13,$14,$15)`,
		attempt.ID, w.site, w.task, stage.ID, attempt.Revision, contentHash, planID, step.Generation, step.Kind, step.Attempt, step.AssetID,
		seoDigest([]byte(token)), model, attempt.ReservedMicros, attempt.ReservedTokens)
	if err != nil {
		return SEOImageAttempt{}, err
	}
	if costBlocks {
		spend, err := seoImageSpend(ctx, tx, w.site, w.task)
		if err != nil {
			return SEOImageAttempt{}, err
		}
		if spend.TaskMicros > work.Policy.TaskCost || spend.DayMicros > work.Policy.DailyCost {
			return SEOImageAttempt{}, ErrSEOAutonomousQuota
		}
	}
	if err := validateSEOReleaseCost(ctx, tx, w.content, 0, SEOModelPrice{}); err != nil {
		return SEOImageAttempt{}, err
	}
	return attempt, tx.Commit()
}

type seoImageCost struct {
	TaskMicros, DayMicros, TaskTokens, DayTokens int64
	UnpricedDay                                  int
}

func seoImageSpend(ctx context.Context, q seoReadRow, site, task string) (seoImageCost, error) {
	var totals seoImageCost
	err := q.QueryRowContext(ctx, `WITH costs AS (
 SELECT a.task_id, a.started_at>=`+seoUTCDay+` AS today,
 COALESCE(r.charged_micros,a.reserved_micros) AS micros,
 a.reserved_micros=0 AS unpriced,
 CASE WHEN r.status IS NULL OR r.status='unknown'
           OR (r.charged_micros>0 OR a.reserved_micros=0 AND r.status<>'denied') AND r.input_tokens+r.output_tokens=0
      THEN a.reserved_tokens ELSE r.input_tokens::bigint+r.output_tokens END AS tokens
 FROM seo.image_attempts a LEFT JOIN seo.image_attempt_results r ON r.attempt_id=a.id WHERE site_id=$1)
 SELECT COALESCE(sum(micros) FILTER (WHERE task_id=$2),0),COALESCE(sum(micros) FILTER (WHERE today),0),
 COALESCE(sum(tokens) FILTER (WHERE task_id=$2),0),COALESCE(sum(tokens) FILTER (WHERE today),0),
 COUNT(*) FILTER (WHERE today AND unpriced) FROM costs`, site, task).
		Scan(&totals.TaskMicros, &totals.DayMicros, &totals.TaskTokens, &totals.DayTokens, &totals.UnpricedDay)
	return totals, err
}

func insertSEOImageOutcome(ctx context.Context, tx *sql.Tx, id string, out SEOImageOutcome) error {
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.image_attempt_results(attempt_id,status,detail,detail_hash,charged_micros,input_tokens,output_tokens)
VALUES($1,$2,$3,$4,$5,$6,$7)`, id, out.Status, body, seoDigest(body), out.ChargedMicros, out.InputTokens, out.OutputTokens)
	return err
}

// A previous worker may still report a reply while a new claim schedules a
// retry. Serialize with settlement on the original attempt. Either its known
// result wins, or this immutable unknown receipt and its successor commit
// together. Late replies cannot turn the sealed attempt into a second asset.
func sealSEOImageUnknown(ctx context.Context, tx *sql.Tx, previous seoImageHistory) error {
	if previous.Status != "unknown" {
		return ErrSEOAutonomousConflict
	}
	if previous.Hash != "" {
		return nil
	}
	var reserved int64
	if err := tx.QueryRowContext(ctx, `SELECT reserved_micros FROM seo.image_attempts WHERE id=$1 FOR UPDATE`, previous.ID).Scan(&reserved); err != nil {
		return err
	}
	var settled bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM seo.image_attempt_results WHERE attempt_id=$1)`, previous.ID).Scan(&settled); err != nil {
		return err
	}
	if settled {
		return ErrSEOImageProgressChanged
	}
	return insertSEOImageOutcome(ctx, tx, previous.ID, SEOImageOutcome{Status: "unknown", Reason: "image_worker_interrupted", ChargedMicros: reserved})
}

// SettleSEOImageAttempt archives a known reply even if its claim has since
// been cancelled. The original claim hash and attempt ID limit the append to
// that request, unless a newer claim has already sealed it as unknown. A new
// dispatch still requires a live claim and current policy.
func (d *DB) SettleSEOImageAttempt(ctx context.Context, attempt SEOImageAttempt, token string, out SEOImageOutcome, raw []byte, asset *seoimage.Asset) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var hash string
	err = tx.QueryRowContext(ctx, `SELECT claim_hash FROM seo.image_attempts WHERE
 (id,site_id,task_id,proposal_revision,content_hash,plan_id,generation,kind,attempt,reserved_micros,reserved_tokens)=
 ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) FOR UPDATE`, attempt.ID, attempt.SiteID, attempt.TaskID,
		attempt.Revision, attempt.ContentHash, attempt.PlanID, attempt.Generation, attempt.Kind,
		attempt.Attempt, attempt.ReservedMicros, attempt.ReservedTokens).Scan(&hash)
	if err != nil {
		return err
	}
	if hash != seoDigest([]byte(token)) {
		return ErrIntentClaimLost
	}
	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM seo.image_attempt_results WHERE attempt_id=$1`, attempt.ID).Scan(&status)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case status == "unknown":
		return ErrSEOImageProgressChanged
	default:
		return ErrSEOAutonomousConflict
	}
	if out.Status == "generated" {
		if attempt.Kind != "generate" || asset == nil || len(raw) == 0 || asset.InputSHA256 != seoDigest(raw) {
			return ErrSEOAutonomousConflict
		}
		assetID := uuid.NewString()
		_, err = tx.ExecContext(ctx, `INSERT INTO seo.image_assets(site_id,task_id,proposal_revision,plan_id,attempt,id,raw_sha256,
 source_bytes,sha256,format,width,height,size_bytes,data) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
			attempt.SiteID, attempt.TaskID, attempt.Revision, attempt.PlanID, attempt.Generation, assetID, seoDigest(raw), len(raw),
			asset.SHA256, asset.Format, asset.Width, asset.Height, asset.Size, asset.Data)
		if err != nil {
			return err
		}
		out.AssetID, out.AssetSHA256 = assetID, asset.SHA256
	} else if out.Status == "passed" {
		if attempt.Kind != "visual" || out.AssetID != attempt.AssetID || out.AssetSHA256 == "" {
			return ErrSEOAutonomousConflict
		}
		var known bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.image_assets
WHERE (site_id,task_id,proposal_revision,plan_id,attempt,id,sha256)=($1,$2,$3,$4,$5,$6,$7))`,
			attempt.SiteID, attempt.TaskID, attempt.Revision, attempt.PlanID, attempt.Generation, out.AssetID, out.AssetSHA256).Scan(&known); err != nil {
			return err
		}
		if !known {
			return ErrSEOAutonomousConflict
		}
	}
	if err := insertSEOImageOutcome(ctx, tx, attempt.ID, out); err != nil {
		return err
	}
	return tx.Commit()
}
