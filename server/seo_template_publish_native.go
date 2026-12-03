package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func (s *Server) runSEONativeTemplatePublish(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string) (db.SEOWorkflowOutput, error) {
	ledger := s.m.pg
	out := func(status string, retry bool, detail any) (db.SEOWorkflowOutput, error) {
		raw, err := json.Marshal(map[string]any{"status": status, "template_release": detail})
		result := db.SEOWorkflowOutput{Result: raw, Retry: retry}
		if status != "template_release_verified" && status != "template_release_restored" {
			result.Error = status
		}
		return result, err
	}
	apply, err := ledger.SEONativeTemplateRelease(ctx, stage.SharedTaskID, stage.Intent, token, "apply")
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	var prepared db.SEOReviewedTemplateCandidate
	if apply == nil {
		prepared, err = ledger.ReviewedSEOTemplateCandidate(ctx, stage.SiteID, stage.TaskID)
		if errors.Is(err, db.ErrSEOReleaseAuthority) {
			return out("template_scope_changed", false, nil)
		}
	} else {
		prepared.Run, err = ledger.SEONativeTemplateReleaseRun(ctx, stage.SiteID, stage.TaskID)
	}
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	run := prepared.Run
	block, elementor := run.Block, run.Elementor
	if block == nil && elementor == nil || apply == nil && len(prepared.Candidate.Changes) != 1 {
		return out("template_native_patch_unverified", false, nil)
	}
	proof, exists, err := ledger.SEOTemplatePreview(ctx, stage.SiteID, stage.TaskID)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	if !exists || apply == nil && proof.Candidate != prepared.Candidate.Hash {
		return out("template_preview_evidence_missing", false, nil)
	}
	tx, err := ledger.BeginSEOBridge(ctx, stage.SiteID, "")
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	connection, err := tx.Connection(run.Connection)
	active := tx.Site.Status == "active"
	tx.Close()
	if err != nil || connection.Revision != run.ConnectionRevision || connection.Status != "verified" {
		return out("template_deployment_connection_unavailable", true, nil)
	}
	restore, err := ledger.SEONativeTemplateRelease(ctx, stage.SharedTaskID, stage.Intent, token, "restore")
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	// Reconciliation requires the existing credential, not successful new
	// capability admission. A transient identity failure must not resend an op.
	client, err := s.wpConnector(connection)
	if err != nil {
		return out("template_deployment_connection_unavailable", apply != nil, nil)
	}
	pilot := currentWPReleasePilot()
	newDispatch := func(op wordpress.TemplateDeployment) error {
		if err := ledger.PrepareSEONativeTemplateRelease(ctx, stage.SharedTaskID, stage.Intent, token, proof.Candidate, op); err != nil {
			return err
		}
		now := time.Now().UTC()
		until := minTime(now.Add(7*time.Second), op.Deadline.Truncate(time.Second))
		// The committed op is the only one permitted to dispatch. A later
		// worker only looks up its receipt, including when Send returns 0.
		_ = client.SendTemplateDeployment(ctx, op, token, now, until)
		return nil
	}
	if apply == nil {
		if !active || !pilot.matches(connection) {
			return out("template_pilot_authority_unavailable", false, nil)
		}
		_, identity, err := s.releaseClient(ctx, connection)
		if err != nil || identity.Revision != pilot.Capability ||
			!wordpress.ValidHash(identity.TemplateDeployRevision) {
			return out("template_capability_unavailable", false, nil)
		}
		// The permit binds the complete Bridge capability revision, which already includes the template adapter revision.
		var command wordpress.TemplateDeployment
		if block != nil {
			for _, route := range run.Policy.Routes {
				evidence, err := client.DiscoverActiveTemplate(ctx, identity, route)
				source, found := db.FindSEOTemplateBlock(evidence, block.BlockID)
				if err != nil || !found || evidence.Status != "resolved" || !nativeBlockSourceMatches(source, *block) {
					return out("template_source_changed", false, map[string]string{"route": route})
				}
			}
			command, err = s.seoBlockReleaseCommand(ctx, stage, prepared, proof, identity, connection)
		} else {
			command, err = s.seoElementorReleaseCommand(ctx, stage, prepared, proof, client, identity, connection)
		}
		if err != nil {
			return out("template_artifact_unverified", false, nil)
		}
		if err := newDispatch(command); err != nil {
			if errors.Is(err, db.ErrSEOReleaseAuthority) {
				return out("template_scope_changed", false, nil)
			}
			return db.SEOWorkflowOutput{}, err
		}
		apply = &command
	}
	record := func(operation, status string, detail any) error {
		return ledger.RecordSEONativeTemplateRelease(ctx, stage.SharedTaskID, stage.Intent, token, operation, status, detail)
	}
	operation := *apply
	if restore != nil {
		operation = *restore
	}
	receipt, err := client.LookupTemplateDeployment(ctx, operation.OperationID)
	if err != nil || !receipt.Matches(operation) {
		detail := map[string]string{"operation_id": operation.OperationID}
		if err := record(operation.OperationID, "delivery_unknown", detail); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return out("template_delivery_unknown", true, detail)
	}
	if elementor != nil {
		switch receipt.ResourceState {
		case "superseded":
			if err := record(operation.OperationID, "conflict", receipt); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_release_conflict", false, receipt)
		case "complete":
		default:
			if err := record(operation.OperationID, "readback_pending", receipt); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_readback_pending", true, receipt)
		}
	}
	verify := func(restoring bool) bool {
		if block != nil {
			return s.verifySEONativeBlockReadback(ctx, client, connection, *block, operation.TargetVersion, operation, proof, restoring)
		}
		return s.verifySEONativeElementorReadback(ctx, client, connection, *elementor, operation, proof, restoring)
	}
	if restore != nil {
		if !verify(true) {
			return out("template_restore_readback_pending", true, receipt)
		}
		if err := record(operation.OperationID, "restored", receipt); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return out("template_release_restored", false, receipt)
	}
	if verify(false) {
		if err := record(operation.OperationID, "verified", receipt); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return out("template_release_verified", false, receipt)
	}
	if active && pilot.matches(connection) && s.nativeBlockPublicFailure(ctx, connection.Origin, operation.Evidence.AffectedRoutes) {
		_, identity, err := s.releaseClient(ctx, connection)
		if err != nil || identity.Revision != pilot.Capability || identity.Revision != apply.Capability ||
			!wordpress.ValidHash(identity.TemplateDeployRevision) {
			return out("template_restore_readback_pending", true, receipt)
		}
		var target struct {
			PostID   int64 `json:"post_id"`
			ObjectID int64 `json:"object_id"`
		}
		if json.Unmarshal(receipt.Target, &target) != nil || block != nil && target.PostID <= 0 || elementor != nil && target.ObjectID != elementor.ObjectID {
			return out("template_release_conflict", false, receipt)
		}
		rollback := *apply
		rollback.OperationID, rollback.Parent, rollback.Deadline = uuid.NewString(), apply.OperationID, time.Now().UTC().Add(90*time.Second)
		rollback.BaseVersion, rollback.TargetVersion = receipt.AfterVersion, receipt.BeforeState
		var patch any
		if block != nil {
			patch = wordpress.BlockTemplatePatch{Kind: block.Kind, BlockID: block.BlockID, PostID: target.PostID, SourceHash: receipt.AfterState}
		} else {
			patch = wordpress.ElementorDeploymentPatch{ElementorDeploymentTarget: elementorTarget(*elementor, run.Policy.Routes[0]),
				Edits:                 wordpress.ElementorEdits{Contract: wordpress.ElementorEditContract, SourceHash: receipt.AfterState, Changes: []wordpress.ElementorEdit{}},
				ApprovedAttachmentIDs: []int64{}}
		}
		body, err := json.Marshal(patch)
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		rollback.Patch, rollback.PatchHash = string(body), wordpress.Hash(body)
		if err := newDispatch(rollback); err != nil {
			if errors.Is(err, db.ErrSEOReleaseAuthority) {
				return out("template_restore_authority_changed", false, receipt)
			}
			return db.SEOWorkflowOutput{}, err
		}
		return out("template_restore_pending", true, map[string]string{"operation_id": rollback.OperationID})
	}
	if err := record(operation.OperationID, "readback_pending", receipt); err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	return out("template_readback_pending", true, receipt)
}

func nativeBlockSourceMatches(source wordpress.TemplateSource, block wordpress.BlockTemplateSource) bool {
	return source.Kind == block.Kind && source.BlockID == block.BlockID && source.PostID == block.PostID &&
		source.Hash == block.RawHash && source.EffectiveHash == block.EffectiveHash && source.Revision == block.Version
}

func (s *Server) seoBlockReleaseCommand(ctx context.Context, stage db.SEOClaimedWorkflowStage,
	prepared db.SEOReviewedTemplateCandidate, proof db.SEOTemplatePreviewProof, identity wordpress.ReleaseIdentity,
	connection db.SEOBridgeConnection) (wordpress.TemplateDeployment, error) {
	evidence, err := s.seoNativeTemplateQA(ctx, stage, prepared, proof)
	if err != nil {
		return wordpress.TemplateDeployment{}, err
	}

	block, proposed := prepared.Run.Block, prepared.Candidate.Changes[0]
	patch := wordpress.BlockTemplatePatch{Kind: block.Kind, BlockID: block.BlockID, PostID: block.PostID,
		SourceHash: block.RawHash, Content: string(proposed.Data)}
	body, err := json.Marshal(patch)
	if err != nil {
		return wordpress.TemplateDeployment{}, err
	}
	for _, frame := range proof.Frames {
		if frame.TemplateHash != proposed.After {
			return wordpress.TemplateDeployment{}, db.ErrSEOTaskInput
		}
	}
	return wordpress.TemplateDeployment{Contract: wordpress.TemplateDeploymentContract, Adapter: wordpress.TemplateBlockAdapter,
		OperationID: uuid.NewString(), Site: stage.SiteID, Remote: connection.Remote, Capability: identity.Revision, Task: stage.TaskID,
		PolicyRevision: prepared.Run.PolicyRevision, Theme: block.Theme, ThemeVersion: block.ThemeVersion, BaseVersion: block.Version,
		TargetVersion: proposed.After, Patch: string(body), PatchHash: wordpress.Hash(body), Evidence: evidence,
		Deadline: time.Now().UTC().Add(90 * time.Second)}, nil
}

func (s *Server) seoNativeTemplateQA(ctx context.Context, stage db.SEOClaimedWorkflowStage,
	prepared db.SEOReviewedTemplateCandidate, proof db.SEOTemplatePreviewProof) (wordpress.TemplateDeploymentEvidence, error) {
	var codeQA, visualQA string
	err := s.m.pg.QueryRowContext(ctx, `SELECT code.id,visual.id FROM seo.task_stages code
JOIN seo.task_stages visual ON (visual.site_id,visual.seo_task_id)=(code.site_id,code.seo_task_id)
WHERE (code.site_id,code.seo_task_id)=($1,$2) AND code.stage_key='template_code_review-'||$3::integer::text
AND visual.stage_key='template_visual_qa-'||$3::integer::text AND code.state='succeeded' AND visual.state='succeeded'
AND code.output_snapshot#>>'{result,review,candidate_sha256}'=$4 AND visual.output_snapshot#>>'{result,candidate_sha256}'=$4`,
		stage.SiteID, stage.TaskID, prepared.Candidate.Revision, proof.Candidate).Scan(&codeQA, &visualQA)
	if err != nil {
		return wordpress.TemplateDeploymentEvidence{}, err
	}
	evidence := wordpress.TemplateDeploymentEvidence{CodeQA: codeQA, VisualQA: visualQA,
		Checks: proof.Checks, AffectedRoutes: prepared.Run.Policy.Routes}
	for _, frame := range proof.Frames {
		evidence.Preview = append(evidence.Preview, wordpress.TemplatePreviewProof{Path: frame.Route, Width: frame.Width, Hash: frame.SHA})
	}
	return evidence, nil
}

func elementorTarget(doc wordpress.ElementorDocument, route string) wordpress.ElementorDeploymentTarget {
	return wordpress.ElementorDeploymentTarget{ObjectID: doc.ObjectID, ObjectType: doc.ObjectType, DocumentType: doc.DocumentType, Path: route}
}

func (s *Server) seoElementorReleaseCommand(ctx context.Context, stage db.SEOClaimedWorkflowStage,
	prepared db.SEOReviewedTemplateCandidate, proof db.SEOTemplatePreviewProof, client wordpress.Connector,
	identity wordpress.ReleaseIdentity, connection db.SEOBridgeConnection) (wordpress.TemplateDeployment, error) {
	doc, run := *prepared.Run.Elementor, prepared.Run
	route := run.Policy.Routes[0]
	observed, err := client.DiscoverActiveTemplate(ctx, identity, route)
	if err != nil || observed.Status != "resolved" || observed.Theme != run.Policy.Theme || observed.Builder == nil ||
		observed.Builder.Type != "elementor" || observed.ObjectID != doc.ObjectID {
		return wordpress.TemplateDeployment{}, db.ErrSEOReleaseAuthority
	}
	target := elementorTarget(doc, route)
	live, err := client.ReadElementorDocument(ctx, identity, target)
	if err != nil || live.SourceHash != doc.SourceHash || live.AuthorID != doc.AuthorID {
		return wordpress.TemplateDeployment{}, db.ErrSEOReleaseAuthority
	}
	var edits wordpress.ElementorEdits
	if json.Unmarshal(prepared.Candidate.Changes[0].Data, &edits) != nil || !live.AllowsEdits(edits, run.Policy.ElementorAttachments) {
		return wordpress.TemplateDeployment{}, db.ErrSEOTaskInput
	}
	patch := wordpress.ElementorDeploymentPatch{ElementorDeploymentTarget: target, Edits: edits,
		ApprovedAttachmentIDs: append([]int64{}, run.Policy.ElementorAttachments...)}
	plan, err := client.PlanElementorDeployment(ctx, identity, doc, patch)
	if err != nil || plan.TargetHash != proof.NativeTarget {
		return wordpress.TemplateDeployment{}, db.ErrSEOTaskInput
	}
	for _, frame := range proof.Frames {
		if frame.TemplateHash != plan.TargetHash {
			return wordpress.TemplateDeployment{}, db.ErrSEOTaskInput
		}
	}
	evidence, err := s.seoNativeTemplateQA(ctx, stage, prepared, proof)
	if err != nil {
		return wordpress.TemplateDeployment{}, err
	}
	return wordpress.TemplateDeployment{Contract: wordpress.TemplateDeploymentContract, Adapter: wordpress.TemplateElementorAdapter,
		OperationID: uuid.NewString(), Site: stage.SiteID, Remote: connection.Remote, Capability: identity.Revision, Task: stage.TaskID,
		PolicyRevision: run.PolicyRevision, Theme: observed.Theme, ThemeVersion: observed.ThemeVersion,
		BaseVersion: plan.SourceHash, TargetVersion: plan.TargetHash, Patch: plan.Patch, PatchHash: plan.PatchHash,
		Evidence: evidence, Deadline: time.Now().UTC().Add(90 * time.Second)}, nil
}

func (s *Server) verifySEONativeElementorReadback(ctx context.Context, client wordpress.Connector, connection db.SEOBridgeConnection,
	doc wordpress.ElementorDocument, op wordpress.TemplateDeployment, proof db.SEOTemplatePreviewProof, restoring bool) bool {
	id, err := client.GetReleaseIdentity(ctx, connection.Profile.Identity)
	if err != nil || id.Revision != op.Capability || !wordpress.ValidHash(id.TemplateDeployRevision) || len(op.Evidence.AffectedRoutes) != 1 {
		return false
	}
	path := op.Evidence.AffectedRoutes[0]
	live, err := client.ReadElementorDocument(ctx, id, elementorTarget(doc, path))
	if err != nil || live.SourceHash != op.TargetVersion || live.AuthorID != doc.AuthorID || live.URL != doc.URL {
		return false
	}
	page, err := wordpress.ProbePublicPage(ctx, connection.Origin, path, s.seoWordPressTransport)
	if err != nil || page.Status != http.StatusOK || !sameSEOAssetPath(page.URL, connection.Origin, path) || !page.MainFound {
		return false
	}
	if restoring {
		return live.SourceHash == doc.SourceHash
	}
	for _, frame := range proof.Frames {
		if frame.Route == path && frame.Width == 1440 && wordpress.ValidHash(frame.PublicBodyHash) && page.BodyHash == frame.PublicBodyHash {
			return true
		}
	}
	return false
}

func (s *Server) verifySEONativeBlockReadback(ctx context.Context, client wordpress.Connector, connection db.SEOBridgeConnection,
	block wordpress.BlockTemplateSource, expected string, op wordpress.TemplateDeployment, proof db.SEOTemplatePreviewProof, restoring bool) bool {
	identity, err := client.GetReleaseIdentity(ctx, connection.Profile.Identity)
	if err != nil || identity.Revision != op.Capability || !wordpress.ValidHash(identity.TemplateDeployRevision) {
		return false
	}
	for _, route := range op.Evidence.AffectedRoutes {
		page, err := wordpress.ProbePublicPage(ctx, connection.Origin, route, s.seoWordPressTransport)
		if err != nil || page.Status != http.StatusOK || !sameSEOAssetPath(page.URL, connection.Origin, route) {
			return false
		}
		native, err := client.DiscoverActiveTemplate(ctx, identity, route)
		source, found := db.FindSEOTemplateBlock(native, block.BlockID)
		if err != nil || !found || native.Status != "resolved" || native.Theme != block.Theme || source.Hash != expected {
			return false
		}
		if restoring {
			if source.Origin != block.Origin || !page.MainFound {
				return false
			}
			continue
		}
		bodyMatches := false
		for _, frame := range proof.Frames {
			if frame.Route == route && frame.Width == 1440 && wordpress.ValidHash(frame.PublicBodyHash) &&
				strings.EqualFold(page.BodyHash, frame.PublicBodyHash) {
				bodyMatches = true
			}
		}
		if !bodyMatches {
			return false
		}
	}
	return true
}

func (s *Server) nativeBlockPublicFailure(ctx context.Context, origin string, routes []string) bool {
	for _, route := range routes {
		page, _ := wordpress.ProbePublicPage(ctx, origin, route, s.seoWordPressTransport)
		if page.Status == http.StatusInternalServerError && sameSEOAssetPath(page.URL, origin, route) {
			return true
		}
	}
	return false
}
