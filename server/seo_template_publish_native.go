package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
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
	restore, err := ledger.SEONativeTemplateRelease(ctx, stage.SharedTaskID, stage.Intent, token, "restore")
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	if apply != nil {
		prior, action := apply, "apply"
		if restore != nil {
			prior, action = restore, "restore"
		}
		dispatch, err := ledger.SEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, prior.OperationID, action)
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if dispatch.State == "verified" || dispatch.State == "restored" {
			var raw []byte
			var receipt wordpress.TemplateDeploymentReceipt
			err := ledger.QueryRowContext(ctx, `SELECT record FROM seo.template_native_release_events
WHERE (site_id,operation_id,event)=($1,$2,$3)`, stage.SiteID, prior.OperationID, dispatch.State).Scan(&raw)
			if err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			if json.Unmarshal(raw, &receipt) != nil || !receipt.Matches(*prior) {
				return out("template_terminal_receipt_unverified", false, map[string]string{"operation_id": prior.OperationID})
			}
			if restore != nil && dispatch.State == "restored" {
				if err := ledger.RecordSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, apply.OperationID, "apply", "restored", restore.OperationID); err != nil {
					return db.SEOWorkflowOutput{}, err
				}
			}
			return out("template_release_"+dispatch.State, false, receipt)
		}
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
	// Reconciliation requires the existing credential, not successful new
	// capability admission. A transient identity failure must not resend an op.
	client, err := s.wpConnector(connection)
	if err != nil {
		return out("template_deployment_connection_unavailable", apply != nil, nil)
	}
	pilot := currentWPReleasePilot()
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
		var originalPublic map[string]db.SEONativeTemplatePublicProof
		if block != nil {
			originalPublic = make(map[string]db.SEONativeTemplatePublicProof, len(run.Policy.Routes))
			for _, route := range run.Policy.Routes {
				evidence, err := client.DiscoverActiveTemplate(ctx, identity, route)
				source, found := db.FindSEOTemplateBlock(evidence, block.BlockID)
				if err != nil || !found || evidence.Status != "resolved" || !nativeBlockSourceMatches(source, *block) {
					return out("template_source_changed", false, map[string]string{"route": route})
				}
				before, ok := s.captureSEONativeBlockPublic(ctx, connection.Origin, route)
				if !ok {
					return out("template_source_recheck_pending", true, map[string]string{"route": route})
				}
				originalPublic[route] = before
			}
			command, err = s.seoBlockReleaseCommand(ctx, stage, prepared, proof, identity, connection)
		} else {
			command, err = s.seoElementorReleaseCommand(ctx, stage, prepared, proof, client, identity, connection)
		}
		if err != nil {
			return out("template_artifact_unverified", false, nil)
		}
		if err := ledger.PrepareSEONativeTemplateRelease(ctx, stage.SharedTaskID, stage.Intent, token, proof.Candidate, command, originalPublic); err != nil {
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
	action := "apply"
	if restore != nil {
		operation, action = *restore, "restore"
	}
	dispatch, err := ledger.SEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, operation.OperationID, action)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	state := func(value, reason string) error {
		if err := ledger.RecordSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, operation.OperationID, action, value, reason); err != nil {
			return err
		}
		if action == "restore" {
			switch value {
			case "restored":
				return ledger.RecordSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, apply.OperationID, "apply", "restored", operation.OperationID)
			case "rejected", "expired", "authority_changed", "conflict", "not_executed":
				return ledger.RecordSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, apply.OperationID, "apply", "conflict", "restore_"+value)
			}
		}
		return nil
	}
	detail := map[string]string{"operation_id": operation.OperationID}
	if dispatch.State == "rejected" || dispatch.State == "expired" || dispatch.State == "authority_changed" || dispatch.State == "conflict" || dispatch.State == "not_executed" {
		detail["reason"] = dispatch.Reason
		if err := state(dispatch.State, dispatch.Reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return out("template_deployment_"+dispatch.State, false, detail)
	}
	if dispatch.State == "reserved" || dispatch.State == "not_sent" {
		now := time.Now().UTC()
		if !operation.Deadline.Truncate(time.Second).After(now.Add(time.Second)) {
			if err := state("expired", "permit_expired_before_send"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_deployment_expired", false, detail)
		}
		if !active || !pilot.matches(connection) {
			if err := state("authority_changed", "pilot_authority_changed"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_deployment_authority_changed", false, detail)
		}
		identity, err := client.GetReleaseIdentity(ctx, connection.Profile.Identity)
		if err != nil {
			return out("template_capability_unavailable", true, detail)
		}
		if identity.Revision != operation.Capability || !wordpress.ValidHash(identity.TemplateDeployRevision) {
			if err := state("authority_changed", "native_capability_changed"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_deployment_authority_changed", false, detail)
		}
		sourceMatches, err := s.nativeTemplateDispatchSource(ctx, client, identity, run, operation, action)
		if err != nil && !errors.Is(err, wordpress.ErrConflict) && !errors.Is(err, wordpress.ErrInvalid) {
			return out("template_source_unavailable", true, detail)
		}
		if !sourceMatches {
			if err := state("conflict", "template_source_changed"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_source_changed", false, detail)
		}
		ready, err := ledger.BeginSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, operation.OperationID, action, false)
		if errors.Is(err, db.ErrSEOReleaseAuthority) {
			if err := state("authority_changed", "policy_authority_changed"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_deployment_authority_changed", false, detail)
		}
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if ready {
			now = time.Now().UTC()
			until := minTime(now.Add(7*time.Second), operation.Deadline.Truncate(time.Second))
			if err := client.SendTemplateDeployment(ctx, operation, token, now, until); err != nil {
				var failure *wordpress.TemplateDeploymentSendFailure
				if !errors.As(err, &failure) {
					return db.SEOWorkflowOutput{}, err
				}
				detail["reason"] = failure.Code
				switch failure.State {
				case wordpress.TemplateDeploymentRejected:
					switch failure.Code {
					case "artexseo_elementor_deployment_source_changed", "artexseo_elementor_deployment_target_changed",
						"artexseo_block_template_version_changed", "artexseo_block_template_file_version_changed":
						if err := state("conflict", "template_source_changed"); err != nil {
							return db.SEOWorkflowOutput{}, err
						}
						return out("template_source_changed", false, detail)
					}
					if err := state("rejected", failure.Code); err != nil {
						return db.SEOWorkflowOutput{}, err
					}
					return out("template_deployment_rejected", false, detail)
				case wordpress.TemplateDeploymentNotSent:
					if err := state("not_sent", failure.Code); err != nil {
						return db.SEOWorkflowOutput{}, err
					}
					return out("template_deployment_not_sent", true, detail)
				default:
					detail["reason"] = string(failure.State) + ":" + failure.Code
					if err := state("delivery_unknown", detail["reason"]); err != nil {
						return db.SEOWorkflowOutput{}, err
					}
				}
			}
		}
	}
	receipt, err := client.LookupTemplateDeployment(ctx, operation.OperationID)
	if err != nil || !receipt.Matches(operation) {
		if errors.Is(err, wordpress.ErrAbsent) && time.Now().After(operation.Deadline.Add(2*time.Second)) &&
			client.ConfirmTemplateDeploymentNotExecuted(ctx, operation) == nil {
			if err := state("not_executed", "signed_bridge_absence_after_permit_expiry"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_deployment_not_executed", false, detail)
		}
		if err := record(operation.OperationID, "delivery_unknown", detail); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		reason := detail["reason"]
		if reason == "" {
			reason = "receipt_unconfirmed"
		}
		if err := state("delivery_unknown", reason); err != nil {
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
			if err := state("conflict", "resources_superseded"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_release_conflict", false, receipt)
		case "complete":
		default:
			if err := record(operation.OperationID, "readback_pending", receipt); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			if err := state("readback_pending", "elementor_resources_pending"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_readback_pending", true, receipt)
		}
	}
	var originalBlockPublic map[string]db.SEONativeTemplatePublicProof
	if restore != nil && block != nil {
		originalBlockPublic, err = ledger.SEONativeTemplateOriginalPublic(ctx, stage.SiteID, stage.TaskID, apply.OperationID)
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
	}
	verify := func(restoring bool) bool {
		if block != nil {
			return s.verifySEONativeBlockReadback(ctx, client, connection, *block, operation, proof, restoring, originalBlockPublic)
		}
		return s.verifySEONativeElementorReadback(ctx, client, connection, *elementor, *apply, operation, proof, restoring)
	}
	if restore != nil {
		if !verify(true) {
			if err := state("readback_pending", "restore_public_unconfirmed"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_restore_readback_pending", true, receipt)
		}
		if err := record(operation.OperationID, "restored", receipt); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if err := state("restored", "native_and_public_readback_verified"); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return out("template_release_restored", false, receipt)
	}
	if verify(false) {
		if err := record(operation.OperationID, "verified", receipt); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if err := state("verified", "native_and_public_readback_verified"); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return out("template_release_verified", false, receipt)
	}
	if active && pilot.matches(connection) && s.nativeTemplatePublicFailure(ctx, connection.Origin, operation.Evidence.AffectedRoutes) {
		_, identity, err := s.releaseClient(ctx, connection)
		if err != nil || identity.Revision != pilot.Capability || identity.Revision != apply.Capability ||
			!wordpress.ValidHash(identity.TemplateDeployRevision) {
			return out("template_restore_readback_pending", true, receipt)
		}
		restoreID, deadline := uuid.NewString(), time.Now().UTC().Add(90*time.Second)
		var rollback wordpress.TemplateDeployment
		if block != nil {
			var target wordpress.BlockTemplatePatch
			if json.Unmarshal(receipt.Target, &target) != nil || target.PostID <= 0 || target.BlockID != block.BlockID || target.Kind != block.Kind {
				return out("template_release_conflict", false, receipt)
			}
			patch, err := json.Marshal(wordpress.BlockTemplatePatch{Kind: block.Kind, BlockID: block.BlockID, PostID: target.PostID, SourceHash: receipt.AfterState})
			if err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			rollback = *apply
			rollback.OperationID, rollback.Parent, rollback.Deadline = restoreID, apply.OperationID, deadline
			rollback.BaseVersion, rollback.TargetVersion = receipt.AfterVersion, receipt.BeforeState
			rollback.Patch, rollback.PatchHash = string(patch), wordpress.Hash(patch)
		} else {
			rollback, err = wordpress.BuildElementorRestoreCommand(*apply, receipt, elementorTarget(*elementor, run.Policy.Routes[0]), restoreID, deadline)
			if err != nil {
				return out("template_release_conflict", false, receipt)
			}
		}
		if err := ledger.PrepareSEONativeTemplateRelease(ctx, stage.SharedTaskID, stage.Intent, token, proof.Candidate, rollback, nil); err != nil {
			if errors.Is(err, db.ErrSEOReleaseAuthority) {
				return out("template_restore_authority_changed", false, receipt)
			}
			return db.SEOWorkflowOutput{}, err
		}
		if err := state("readback_pending", "conditional_restore_prepared"); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return out("template_restore_pending", true, map[string]string{"operation_id": rollback.OperationID})
	}
	if err := record(operation.OperationID, "readback_pending", receipt); err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	if err := state("readback_pending", "public_render_unconfirmed"); err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	return out("template_readback_pending", true, receipt)
}

func (s *Server) nativeTemplateDispatchSource(ctx context.Context, client wordpress.Connector, identity wordpress.ReleaseIdentity,
	run *db.SEOTemplateImplementationRun, op wordpress.TemplateDeployment, action string) (bool, error) {
	if doc := run.Elementor; doc != nil {
		live, err := client.ReadElementorDocument(ctx, identity, elementorTarget(*doc, run.Policy.Routes[0]))
		return err == nil && live.SourceHash == op.BaseVersion && live.AuthorID == doc.AuthorID && live.URL == doc.URL, err
	}
	if action == "restore" {
		// A broken public template can be unable to render a signed discovery
		// probe. The Bridge still locks the exact parent object and applies CAS.
		return true, nil
	}
	for _, route := range run.Policy.Routes {
		evidence, err := client.DiscoverActiveTemplate(ctx, identity, route)
		if err != nil {
			return false, err
		}
		source, found := db.FindSEOTemplateBlock(evidence, run.Block.BlockID)
		if !found || evidence.Status != "resolved" || !nativeBlockSourceMatches(source, *run.Block) {
			return false, nil
		}
	}
	return true, nil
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
	doc wordpress.ElementorDocument, apply, op wordpress.TemplateDeployment, proof db.SEOTemplatePreviewProof, restoring bool) bool {
	id, err := client.GetReleaseIdentity(ctx, connection.Profile.Identity)
	if err != nil || id.Revision != op.Capability || !wordpress.ValidHash(id.TemplateDeployRevision) || len(op.Evidence.AffectedRoutes) != 1 {
		return false
	}
	path := op.Evidence.AffectedRoutes[0]
	live, err := client.ReadElementorDocument(ctx, id, elementorTarget(doc, path))
	if err != nil || live.SourceHash != op.TargetVersion || live.AuthorID != doc.AuthorID || live.URL != doc.URL {
		return false
	}
	if !client.VerifyElementorPublicSlots(ctx, path, doc, apply, restoring) {
		return false
	}
	if restoring {
		return live.SourceHash == doc.SourceHash
	}
	return s.verifySEOTemplateRender(ctx, connection.Origin, op.Theme, path, proof, connection.Site)
}

func (s *Server) verifySEONativeBlockReadback(ctx context.Context, client wordpress.Connector, connection db.SEOBridgeConnection,
	block wordpress.BlockTemplateSource, op wordpress.TemplateDeployment, proof db.SEOTemplatePreviewProof, restoring bool,
	original map[string]db.SEONativeTemplatePublicProof) bool {
	identity, err := client.GetReleaseIdentity(ctx, connection.Profile.Identity)
	if err != nil || identity.Revision != op.Capability || !wordpress.ValidHash(identity.TemplateDeployRevision) {
		return false
	}
	for _, route := range op.Evidence.AffectedRoutes {
		native, err := client.DiscoverActiveTemplate(ctx, identity, route)
		source, found := db.FindSEOTemplateBlock(native, block.BlockID)
		if err != nil || !found || native.Status != "resolved" || native.Theme != block.Theme || source.Hash != op.TargetVersion {
			return false
		}
		if restoring {
			if source.Origin != block.Origin || !s.verifyRestoredSEONativeBlockPublic(ctx, connection.Origin, route, original[route]) {
				return false
			}
			continue
		}
		if !s.verifySEOTemplateRender(ctx, connection.Origin, op.Theme, route, proof, connection.Site) {
			return false
		}
	}
	return true
}

func (s *Server) nativeTemplatePublicFailure(ctx context.Context, origin string, routes []string) bool {
	for _, route := range routes {
		page, _ := wordpress.ProbePublicPage(ctx, origin, route, s.seoWordPressTransport)
		if page.Status == http.StatusInternalServerError && sameSEOAssetPath(page.URL, origin, route) {
			return true
		}
	}
	return false
}
