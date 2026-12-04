package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
)

const SEOAutonomousApprovalContract = "AutonomousApproval@1"

type SEOAutonomousApproval struct {
	ImageManifest     *SEOImageManifest          `json:"image_manifest,omitempty"`
	ImageManifestHash string                     `json:"image_manifest_sha256,omitempty"`
	Contract          string                     `json:"contract"`
	ID                string                     `json:"approval_id"`
	Version           int                        `json:"approval_version"`
	ActorType         string                     `json:"actor_type"`
	Decision          string                     `json:"decision"`
	SiteID            string                     `json:"site_id"`
	TaskID            string                     `json:"task_id"`
	StageID           string                     `json:"stage_id"`
	ProposalID        string                     `json:"proposal_id"`
	ProposalRevision  int                        `json:"proposal_revision"`
	QAID              string                     `json:"qa_id"`
	QARevision        int                        `json:"qa_revision"`
	PolicyID          string                     `json:"policy_id"`
	PolicyRevision    int                        `json:"policy_revision"`
	ContentHash       string                     `json:"content_hash"`
	SourceHash        string                     `json:"source_hash"`
	QAHash            string                     `json:"qa_hash"`
	TargetObject      string                     `json:"target_object"`
	TargetRevision    string                     `json:"target_revision,omitempty"`
	AllowedActions    []string                   `json:"allowed_actions"`
	WriterModel       SEOPerformedContentModel   `json:"writer_model_snapshot"`
	ReviewerModel     SEOPerformedContentModel   `json:"reviewer_model_snapshot"`
	RepairModels      []SEOPerformedContentModel `json:"repair_model_snapshots"`
	RepairModel       *SEOPerformedContentModel  `json:"repair_model_snapshot,omitempty"`
	FinalModel        SEOPerformedContentModel   `json:"final_qa_model_snapshot"`
	IssuedAt          time.Time                  `json:"issued_at"`
	ExpiresAt         time.Time                  `json:"expires_at"`
	RevokedAt         *time.Time                 `json:"revoked_at,omitempty"`
	RevocationReason  string                     `json:"revocation_reason,omitempty"`
}

type SEOPerformedContentModel struct {
	StageID  string             `json:"stage_id"`
	Snapshot *SEOModelSnapshot  `json:"snapshot"`
	Selected *SEOModelCandidate `json:"selected"`
	Usage    SEOWorkflowUsage   `json:"usage"`
}

type SEOAutonomousProof struct {
	ApprovalID       string `json:"approval_id"`
	ApprovalVersion  int    `json:"approval_version"`
	SiteID           string `json:"site_id"`
	ProposalRevision int    `json:"proposal_revision"`
	PolicyRevision   int    `json:"policy_revision"`
	TargetRevision   string `json:"target_revision"`
	QAHash           string `json:"qa_hash"`
	ContentHash      string `json:"content_hash"`
	SourceHash       string `json:"source_hash"`
	Action           string `json:"action"`
}

type seoApprovalEvidence struct {
	writer, reviewer, final, content SEOWorkflowStage
	repairs                          []SEOWorkflowStage
	previousReviews                  []SEOWorkflowStage
	article                          *SEOArticleVersion
}

func loadSEOApprovalEvidence(ctx context.Context, q seoReadRow, run *SEOContentRun, revision int) (seoApprovalEvidence, error) {
	var ev seoApprovalEvidence
	if revision < 1 || revision-1 > run.Policy.Settings.MaxRepairRounds {
		return ev, ErrSEOAutonomousConflict
	}
	stage := func(key string) (SEOWorkflowStage, error) {
		row, _, err := readEditorialStage(ctx, q, run.SiteID, run.TaskID, key)
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrSEOAutonomousConflict
		}
		return row, err
	}
	var err error
	if ev.writer, err = stage("write-1"); err != nil {
		return ev, err
	}
	ev.content = ev.writer
	for rev := 2; rev <= revision; rev++ {
		review, err := stage(editorialStageKey("review", rev-1))
		if err != nil {
			return ev, err
		}
		repair, err := stage(editorialStageKey("repair", rev))
		if err != nil {
			return ev, err
		}
		ev.repairs = append(ev.repairs, repair)
		ev.previousReviews = append(ev.previousReviews, review)
		ev.content = repair
	}
	if ev.reviewer, err = stage(editorialStageKey("review", revision)); err != nil {
		return ev, err
	}
	if ev.final, err = stage(editorialStageKey("final_qa", revision)); err != nil {
		return ev, err
	}
	out, err := readEditorialOutput(ev.content)
	if err != nil {
		return ev, err
	}
	ev.article = out.Article
	if ev.article == nil || ev.article.ProposalID != run.ProposalID || ev.article.Revision != revision ||
		ev.article.StageID != ev.content.ID || ev.article.InputHash != ev.content.InputHash {
		return ev, ErrSEOAutonomousConflict
	}
	adapter, adapterRevision := run.SEOFieldsCapability()
	if !ev.article.Draft.validSEOMetadata(adapter, adapterRevision) {
		return ev, ErrSEOAutonomousConflict
	}
	raw, err := json.Marshal(ev.article.Draft)
	if err != nil {
		return ev, err
	}
	if seoDigest(raw) != ev.article.ContentHash {
		return ev, ErrSEOAutonomousConflict
	}
	for _, qaStage := range []SEOWorkflowStage{ev.reviewer, ev.final} {
		result, err := readEditorialOutput(qaStage)
		if err != nil {
			return ev, err
		}
		qa := result.QA
		if qa == nil || qa.ID != qaStage.ID || qa.ProposalID != run.ProposalID || qa.Revision != revision ||
			qa.ContentHash != ev.article.ContentHash || qa.SourceHash != ev.article.SourceHash ||
			qa.InputHash != qaStage.InputHash || !qa.Report.Passed(ev.article.Draft) {
			return ev, ErrSEOAutonomousConflict
		}
	}
	return ev, nil
}

func verifySEOApprovalModels(ctx context.Context, tx *sql.Tx, run *SEOContentRun, ev seoApprovalEvidence) error {
	models, err := readSEOContentModels(ctx, tx, run.SiteID, run.TaskID)
	if err != nil {
		return err
	}
	if !independentSEOModels(models, run.Policy.Settings) {
		return ErrSEOModelIndependence
	}
	stages := append([]SEOWorkflowStage{ev.writer, ev.reviewer, ev.final}, ev.repairs...)
	stages = append(stages, ev.previousReviews...)
	for _, stage := range stages {
		candidate := stage.Dispatch
		if candidate == nil || stage.Model == nil || stage.Model.Role != stage.Role ||
			!slices.ContainsFunc(models[stage.Role].Candidates, func(c SEOModelCandidate) bool {
				return c.SEOProfileRef == candidate.SEOProfileRef && c.Model == candidate.Model && c.Provider == candidate.Provider
			}) {
			return ErrSEOModelIndependence
		}
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT seo_revoked_at IS NULL FROM public.llm_profiles WHERE id=$1 FOR SHARE`,
			candidate.ProfileID).Scan(&active)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !active {
			return ErrSEOModelIndependence
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func checkSEOApprovalTarget(ctx context.Context, tx *sql.Tx, run *SEOContentRun) error {
	raw, page, version, err := currentContentPage(ctx, tx, run.SiteID, run.TargetPath, run.TargetURL)
	if err != nil {
		return err
	}
	if run.PageVersion != version || run.PageID != page {
		return ErrSEOAutonomousConflict
	}
	if run.Mode == "update" {
		captured, err := originalSEOContent(raw, run.TargetURL)
		if err != nil || !sameSEOOriginalContent(captured, run.Original) {
			return ErrSEOAutonomousConflict
		}
	} else {
		mapped, err := hasRecordedSEOContentObject(ctx, tx, run)
		if err != nil {
			return err
		}
		if mapped {
			return ErrSEOAutonomousConflict
		}
	}
	return nil
}

func issueSEOAutonomousApproval(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stage SEOWorkflowStage) error {
	run := w.content
	revision := stage.Definition.ProposalRevision
	ev, err := loadSEOApprovalEvidence(ctx, tx, run, revision)
	if err != nil {
		return err
	}
	if ev.final.ID != stage.ID {
		return ErrSEOAutonomousConflict
	}
	if err := verifySEOApprovalModels(ctx, tx, run, ev); err != nil {
		return err
	}
	if err := checkSEOApprovalTarget(ctx, tx, run); err != nil {
		return err
	}
	var tokens, daily int64
	var count int
	err = tx.QueryRowContext(ctx, `SELECT
(SELECT COALESCE(sum(COALESCE(actual_tokens,reserved_tokens)),0) FROM seo.task_stages WHERE shared_task_id=$1),
(SELECT COALESCE(sum(COALESCE(actual_tokens,reserved_tokens)),0) FROM seo.task_stages
 WHERE site_id=$2 AND (dispatch->>'dispatched_at')::timestamptz >= `+seoUTCDay+`),
(SELECT count(*) FROM seo.autonomous_approvals WHERE site_id=$2 AND issued_at>=`+seoUTCDay+`)`, w.shared, w.site).Scan(&tokens, &daily, &count)
	if err != nil {
		return err
	}
	if tokens > int64(run.Policy.Settings.MaxTaskTokens) || daily > run.Policy.Settings.MaxDailyTokens || count >= run.Policy.Settings.MaxDailyOperations {
		return ErrSEOAutonomousQuota
	}
	approvalID := uuid.NewString()
	manifest, err := buildSEOImageManifest(ctx, tx, run, approvalID, ev)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.autonomous_approvals(site_id,task_id,id,proposal_id,proposal_revision,
policy_id,policy_revision,content_stage_id,reviewer_stage_id,final_stage_id,content_hash,source_hash,qa_hash,allowed_actions,issued_at,expires_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,ARRAY[$14::text],statement_timestamp(),statement_timestamp()+INTERVAL '24 hours')`,
		w.site, w.task, approvalID, run.ProposalID, revision, run.Policy.ID, run.Policy.Revision, ev.content.ID, ev.reviewer.ID, ev.final.ID,
		ev.article.ContentHash, ev.article.SourceHash, ev.final.OutputHash, run.Action)
	if err == nil && manifest != nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO seo.image_manifests(site_id,task_id,approval_id,sha256,record)
VALUES($1,$2,$3,$4,$5)`, run.SiteID, run.TaskID, approvalID, seoDigest(manifest), manifest)
	}
	return err
}

func readSEOContentRun(ctx context.Context, q seoReadRow, site, proposal string) (*SEOContentRun, error) {
	if !seoWorkflowUUID.MatchString(proposal) {
		return nil, ErrSEOTaskNotFound
	}
	var body []byte
	err := q.QueryRowContext(ctx, `SELECT record FROM seo.autonomous_content_runs WHERE site_id=$1 AND proposal_id=$2`, site, proposal).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSEOTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	var run SEOContentRun
	return &run, json.Unmarshal(body, &run)
}

func (x *SEOBridgeTx) autonomousApproval(run *SEOContentRun) (*SEOAutonomousApproval, error) {
	a := SEOAutonomousApproval{Contract: SEOAutonomousApprovalContract, Decision: "approved", SiteID: run.SiteID, TaskID: run.TaskID,
		ProposalID: run.ProposalID, TargetObject: run.TargetURL, TargetRevision: run.PageVersion}
	var actions []byte
	var contentStage, reviewerStage string
	err := x.q.QueryRowContext(x.ctx, `SELECT a.id,a.version,a.actor_type,a.proposal_revision,a.policy_id,a.policy_revision,
a.content_stage_id,a.reviewer_stage_id,a.final_stage_id,a.content_hash,a.source_hash,a.qa_hash,to_jsonb(a.allowed_actions),
a.issued_at,a.expires_at,LEAST(r.revoked_at,next.created_at),
CASE WHEN r.revoked_at IS NOT NULL AND (next.created_at IS NULL OR r.revoked_at<=next.created_at) THEN r.reason
     WHEN next.created_at IS NOT NULL THEN 'policy_revision_changed' ELSE '' END
FROM seo.autonomous_approvals a LEFT JOIN seo.autonomous_approval_revocations r
ON (r.site_id,r.approval_id)=(a.site_id,a.id)
LEFT JOIN LATERAL (SELECT created_at FROM seo.autonomous_policy_versions WHERE site_id=a.site_id AND revision>a.policy_revision
                   ORDER BY revision LIMIT 1) next ON true
WHERE a.site_id=$1 AND a.task_id=$2`, run.SiteID, run.TaskID).Scan(&a.ID, &a.Version, &a.ActorType, &a.ProposalRevision, &a.PolicyID,
		&a.PolicyRevision, &contentStage, &reviewerStage, &a.StageID, &a.ContentHash, &a.SourceHash, &a.QAHash, &actions, &a.IssuedAt, &a.ExpiresAt,
		&a.RevokedAt, &a.RevocationReason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(actions, &a.AllowedActions); err != nil {
		return nil, err
	}
	ev, err := loadSEOApprovalEvidence(x.ctx, x.q, run, a.ProposalRevision)
	if err != nil {
		return nil, err
	}
	if ev.content.ID != contentStage || ev.reviewer.ID != reviewerStage || ev.final.ID != a.StageID ||
		ev.final.OutputHash != a.QAHash || ev.article.ContentHash != a.ContentHash || ev.article.SourceHash != a.SourceHash ||
		a.PolicyID != run.Policy.ID || a.PolicyRevision != run.Policy.Revision || !slices.Equal(a.AllowedActions, []string{run.Action}) {
		return nil, ErrSEOAutonomousConflict
	}
	a.QAID, a.QARevision = ev.final.ID, a.ProposalRevision
	a.WriterModel, a.ReviewerModel, a.FinalModel = performedModel(ev.writer), performedModel(ev.reviewer), performedModel(ev.final)
	a.RepairModels = make([]SEOPerformedContentModel, 0, len(ev.repairs))
	for _, repair := range ev.repairs {
		a.RepairModels = append(a.RepairModels, performedModel(repair))
	}
	if len(a.RepairModels) > 0 {
		a.RepairModel = &a.RepairModels[len(a.RepairModels)-1]
	}
	a.ImageManifest, a.ImageManifestHash, err = readSEOImageManifest(x.ctx, x.q, run, &a)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func performedModel(stage SEOWorkflowStage) SEOPerformedContentModel {
	return SEOPerformedContentModel{StageID: stage.ID, Snapshot: stage.Model, Selected: stage.Dispatch, Usage: stage.Output.Usage}
}

// VerifyAutonomousApproval is the R5-04 authorization boundary. It holds the
// existing site's authority lock for the caller's transaction.
func (x *SEOBridgeTx) VerifyAutonomousApproval(proof SEOAutonomousProof) (*SEOAutonomousApproval, error) {
	if proof.SiteID != x.Site.ID || !seoWorkflowUUID.MatchString(proof.ApprovalID) {
		return nil, ErrSEOBridgeDenied
	}
	var proposal string
	err := x.q.QueryRowContext(x.ctx, `SELECT a.proposal_id FROM seo.autonomous_approvals a
JOIN seo.tasks seo ON (seo.site_id,seo.id)=(a.site_id,a.task_id)
JOIN public.tasks task ON task.id=seo.shared_task_id
WHERE a.site_id=$1 AND a.id=$2 AND task.status='done' AND task.deleted_at IS NULL AND task.archived_at IS NULL`,
		proof.SiteID, proof.ApprovalID).Scan(&proposal)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSEOAutonomousConflict
	}
	if err != nil {
		return nil, err
	}
	run, err := readSEOContentRun(x.ctx, x.q, proof.SiteID, proposal)
	if err != nil {
		return nil, err
	}
	a, err := x.autonomousApproval(run)
	if err != nil {
		return nil, err
	}
	if _, err := x.validateAutonomousApproval(run, a, proof); err != nil {
		return nil, err
	}
	return a, nil
}

func (x *SEOBridgeTx) validateAutonomousApproval(run *SEOContentRun, a *SEOAutonomousApproval, proof SEOAutonomousProof) (seoApprovalEvidence, error) {
	var ev seoApprovalEvidence
	now, err := x.Clock()
	if err != nil {
		return ev, err
	}
	if a == nil || a.ID != proof.ApprovalID || a.RevokedAt != nil || !now.Before(a.ExpiresAt) ||
		a.Version != proof.ApprovalVersion || a.ProposalRevision != proof.ProposalRevision || a.PolicyRevision != proof.PolicyRevision ||
		a.TargetRevision != proof.TargetRevision || a.QAHash != proof.QAHash || a.ContentHash != proof.ContentHash ||
		a.SourceHash != proof.SourceHash || !slices.Contains(a.AllowedActions, proof.Action) {
		return ev, ErrSEOAutonomousConflict
	}
	if err := requireSEOContentPolicy(x.ctx, x.q, run); err != nil {
		return ev, err
	}
	if err := checkSEOApprovalTarget(x.ctx, x.q, run); err != nil {
		return ev, err
	}
	ev, err = loadSEOApprovalEvidence(x.ctx, x.q, run, a.ProposalRevision)
	if err != nil {
		return ev, err
	}
	if err := verifySEOApprovalModels(x.ctx, x.q, run, ev); err != nil {
		return ev, err
	}
	return ev, nil
}

func (x *SEOBridgeTx) RevokeAutonomousApproval(owner SEOBridgeMember, id, reason string) error {
	if !owner.Operator() || owner.ID == "" {
		return ErrSEOBridgeDenied
	}
	if !seoWorkflowUUID.MatchString(id) || len(reason) < 1 || len(reason) > 240 {
		return ErrSEOTaskInput
	}
	var exists bool
	if err := x.q.QueryRowContext(x.ctx, `SELECT EXISTS(SELECT 1 FROM seo.autonomous_approvals WHERE site_id=$1 AND id=$2)`,
		x.Site.ID, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrSEOTaskNotFound
	}
	_, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.autonomous_approval_revocations(site_id,approval_id,actor_id,reason)
VALUES($1,$2,$3,$4) ON CONFLICT (site_id,approval_id) DO NOTHING`, x.Site.ID, id, owner.ID, reason)
	return err
}
