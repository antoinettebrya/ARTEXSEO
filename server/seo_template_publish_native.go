package server

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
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
	if err != nil && !errors.Is(err, db.ErrSEOTaskNotFound) {
		return db.SEOWorkflowOutput{}, err
	}
	if err != nil || connection.Revision != run.ConnectionRevision || connection.Status != "verified" {
		if apply != nil {
			operation, action := apply, "apply"
			if restore != nil {
				operation, action = restore, "restore"
			}
			if err := ledger.RecordSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, operation.OperationID, action, "authority_changed", "connection_authority_changed"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			if restore != nil {
				if err := ledger.RecordSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, apply.OperationID, "apply", "conflict", "restore_authority_changed"); err != nil {
					return db.SEOWorkflowOutput{}, err
				}
			}
		}
		return out("template_deployment_authority_changed", false, nil)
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
		if run.UsesBatchedEvidence() && !identity.SupportsTemplateBatchEvidence(run.BatchContract, run.Policy.MaxImpactRoutes) {
			return out("template_batch_bridge_upgrade_required", false, nil)
		}
		// The permit binds the complete Bridge capability revision, which already includes the template adapter revision.
		var command wordpress.TemplateDeployment
		if block != nil {
			for _, route := range run.Policy.Routes {
				evidence, err := client.DiscoverActiveTemplate(ctx, identity, route)
				source, found := db.FindSEOTemplateBlock(evidence, block.BlockID, block.Kind)
				if err != nil || !found || evidence.Status != "resolved" || !nativeBlockSourceMatches(source, *block) {
					return out("template_source_changed", false, map[string]string{"route": route})
				}
				matches, err := s.matchesSEOTemplateImpactRoute(ctx, run, route, evidence)
				if err != nil {
					return db.SEOWorkflowOutput{}, err
				}
				if !matches {
					return out("template_source_changed", false, map[string]string{"route": route})
				}
			}
			command, err = s.seoBlockReleaseCommand(ctx, stage, prepared, proof, identity, connection)
		} else {
			command, err = s.seoElementorReleaseCommand(ctx, stage, prepared, proof, client, identity, connection)
		}
		if errors.Is(err, db.ErrSEOTemplateBatchExpired) {
			return out(err.Error(), false, nil)
		}
		if err != nil {
			return out("template_artifact_unverified", false, nil)
		}
		var originalPublic map[string]db.SEONativeTemplatePublicProof
		if templateReadbackBatched(run.Policy.Routes) {
			originalPublic, err = frozenSEOTemplateOriginal(proof, run.Policy.Routes)
			if err != nil {
				return out("template_artifact_unverified", false, nil)
			}
		} else {
			originalPublic = make(map[string]db.SEONativeTemplatePublicProof, len(run.Policy.Routes))
			for _, route := range run.Policy.Routes {
				before, ok := s.captureSEONativeBlockPublic(ctx, connection.Origin, route)
				if !ok {
					return out("template_source_recheck_pending", true, map[string]string{"route": route})
				}
				before.ComputedStyles, ok = s.captureSEOTemplateOriginalStyles(ctx, connection.Origin, route, proof, connection.Site)
				if !ok {
					return out("template_source_recheck_pending", true, map[string]string{"route": route})
				}
				originalPublic[route] = before
			}
		}
		if err := ledger.PrepareSEONativeTemplateRelease(ctx, stage.SharedTaskID, stage.Intent, token, proof.Candidate, command, originalPublic); err != nil {
			if errors.Is(err, db.ErrSEOReleaseAuthority) {
				return out("template_scope_changed", false, nil)
			}
			if errors.Is(err, db.ErrSEOTemplateBatchExpired) {
				return out(err.Error(), false, nil)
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
		if identity.Revision != operation.Capability || !wordpress.ValidHash(identity.TemplateDeployRevision) ||
			operation.Evidence.BatchEvidence != nil && !identity.SupportsTemplateBatchEvidence(operation.Evidence.BatchEvidence.Contract, operation.Evidence.BatchEvidence.RouteLimit) {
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
						"artexseo_block_template_version_changed", "artexseo_block_template_file_version_changed",
						"artexseo_block_template_missing", "artexseo_block_template_override_missing",
						"artexseo_template_parent_changed", "artexseo_elementor_deployment_parent_changed":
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
		if errors.Is(err, wordpress.ErrAuth) {
			if err := state("authority_changed", "receipt_read_authority_changed"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_deployment_authority_changed", false, detail)
		}
		reason := detail["reason"]
		if reason == "" {
			reason = "receipt_unconfirmed"
		}
		if err := state("delivery_unknown", reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if restore != nil {
			return out("template_restore_delivery_unknown", true, detail)
		}
		return out("template_delivery_unknown", true, detail)
	}
	observe := func(result, reason string) (db.SEONativeTemplateReadback, error) {
		return ledger.RecordSEONativeTemplateReadback(ctx, stage.SharedTaskID, stage.Intent, token, operation.OperationID, result, reason)
	}
	batchedReadback := templateReadbackBatched(operation.Evidence.AffectedRoutes)
	stopRestoreParent := func(state, reason string) error {
		if restore != nil && batchedReadback {
			return ledger.RecordSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, apply.OperationID, "apply", state, reason)
		}
		return nil
	}
	conflict := func(reason string) (db.SEOWorkflowOutput, error) {
		if _, err := observe("conflict", reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if err := record(operation.OperationID, "conflict", receipt); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if err := stopRestoreParent("conflict", reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if err := state("conflict", reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return out("template_release_conflict", false, receipt)
	}
	var batches *db.SEOTemplateReadbackProgress
	pending := func(status, reason string, observation db.SEONativeTemplateReadback) (db.SEOWorkflowOutput, error) {
		if err := record(operation.OperationID, "readback_pending", receipt); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if err := state("readback_pending", reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		report := map[string]any{"receipt": receipt, "readback": observation}
		if batches != nil {
			report["readback_batches"] = batches
		}
		return out(status, true, report)
	}
	if elementor != nil {
		switch receipt.ResourceState {
		case "superseded":
			return conflict("resources_superseded")
		case "complete":
		default:
			observation, err := observe("unavailable", "elementor_resources_pending")
			if err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return pending("template_readback_pending", observation.Reason, observation)
		}
	}
	var originalPublic map[string]db.SEONativeTemplatePublicProof
	if restore != nil {
		originalPublic, err = ledger.SEONativeTemplateOriginalPublic(ctx, stage.SiteID, stage.TaskID, apply.OperationID)
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
	}
	check := func(routes []string) seoTemplateReadbackResult {
		return s.checkSEONativeTemplateReadback(ctx, client, connection, run, *apply, operation, receipt, proof, originalPublic, routes)
	}
	var result, reason string
	var observation db.SEONativeTemplateReadback
	if batchedReadback {
		progress, checked, err := s.readSEOTemplateBatch(ctx, stage, token, operation.OperationID, action,
			templateNativeReadbackReceiptDigest(receipt), proof, check)
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		batches, result, reason = &progress, checked.Result, checked.Reason
		if progress.Recent != nil {
			observation = *progress.Recent
		}
		if checked.Result == "verified" && !progress.Complete() {
			return pending(db.SEOTemplateBatchPending, checked.Reason, observation)
		}
	} else {
		checked := check(operation.Evidence.AffectedRoutes)
		result, reason = checked.Result, checked.Reason
		if result != "conflict" {
			observation, err = observe(result, reason)
			if err != nil {
				return db.SEOWorkflowOutput{}, err
			}
		}
	}
	if result == "conflict" {
		return conflict(reason)
	}
	if result == "authority_changed" || result == "expired" {
		if err := stopRestoreParent(result, reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if err := state(result, reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		status := "template_deployment_authority_changed"
		if result == "expired" {
			status = "template_readback_expired"
		}
		return out(status, false, receipt)
	}
	if result == "verified" {
		if restore != nil {
			if err := ledger.CompleteSEONativeTemplateRestore(ctx, stage.SharedTaskID, stage.Intent, token, apply.OperationID, receipt); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_release_restored", false, receipt)
		}
		if err := record(operation.OperationID, "verified", receipt); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if err := state("verified", "native_and_public_readback_verified"); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return out("template_release_verified", false, receipt)
	}
	if restore != nil {
		if result == "mismatch" && observation.PersistentMismatch() {
			if err := stopRestoreParent("conflict", "restored_native_public_mismatch"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			if err := state("conflict", "restored_native_public_mismatch"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_restore_public_mismatch", false, receipt)
		}
		return pending("template_restore_readback_pending", reason, observation)
	}
	if result == "mismatch" && observation.PersistentMismatch() {
		authorityChanged := func() (db.SEOWorkflowOutput, error) {
			if err := state("authority_changed", "conditional_restore_authority_changed"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return out("template_restore_authority_changed", false, receipt)
		}
		if !active || !pilot.matches(connection) || pilot.Capability != apply.Capability {
			return authorityChanged()
		}
		restoreID, deadline := uuid.NewString(), time.Now().UTC().Add(90*time.Second)
		var rollback wordpress.TemplateDeployment
		if block != nil {
			var target wordpress.BlockTemplatePatch
			if json.Unmarshal(receipt.Target, &target) != nil || target.PostID <= 0 || target.BlockID != block.BlockID || target.Kind != block.Kind {
				return conflict("receipt_target_changed")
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
				return conflict("receipt_target_changed")
			}
		}
		if err := ledger.PrepareSEONativeTemplateRelease(ctx, stage.SharedTaskID, stage.Intent, token, proof.Candidate, rollback, nil); err != nil {
			if errors.Is(err, db.ErrSEOReleaseAuthority) {
				return authorityChanged()
			}
			return db.SEOWorkflowOutput{}, err
		}
		return pending("template_restore_pending", "conditional_restore_prepared", observation)
	}
	return pending("template_readback_pending", reason, observation)
}

func (s *Server) nativeTemplateDispatchSource(ctx context.Context, client wordpress.Connector, identity wordpress.ReleaseIdentity,
	run *db.SEOTemplateImplementationRun, op wordpress.TemplateDeployment, action string) (bool, error) {
	if doc := run.Elementor; doc != nil {
		route := run.Policy.Routes[0]
		if run.Impact != nil && action == "apply" {
			evidence, err := client.DiscoverActiveTemplate(ctx, identity, route)
			if err != nil {
				return false, err
			}
			if matches, err := s.matchesSEOTemplateImpactRoute(ctx, run, route, evidence); err != nil || !matches {
				return false, err
			}
		}
		live, err := client.ReadElementorDocument(ctx, identity, elementorTarget(*doc, route))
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
		source, found := db.FindSEOTemplateBlock(evidence, run.Block.BlockID, run.Block.Kind)
		if !found || evidence.Status != "resolved" || !nativeBlockSourceMatches(source, *run.Block) {
			return false, nil
		}
		if matches, err := s.matchesSEOTemplateImpactRoute(ctx, run, route, evidence); err != nil || !matches {
			return false, err
		}
	}
	return true, nil
}

func (s *Server) matchesSEOTemplateImpactRoute(ctx context.Context, run *db.SEOTemplateImplementationRun,
	route string, observed wordpress.TemplateEvidence) (bool, error) {
	if run.Impact == nil {
		return true, nil
	}
	if observed.Status != "resolved" || observed.Path != route || observed.Theme != run.Impact.Theme ||
		observed.ThemeVersion != run.Impact.ThemeVersion {
		return false, nil
	}
	var digest string
	err := s.m.pg.QueryRowContext(ctx, `SELECT digest FROM seo.template_source_versions
WHERE (site_id,id,route,connection_id,connection_revision,policy_revision)=($1,$2,$3,$4,$5,$6) AND status='resolved'`,
		run.Site, run.Evidence[route], route, run.Connection, run.ConnectionRevision, run.PolicyRevision).Scan(&digest)
	return err == nil && digest == observed.Digest, err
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
	deadline := time.Now().UTC().Add(90 * time.Second)
	if run := prepared.Run; run.BatchContract == templateproof.LargeContract {
		// The command window bounds revalidation of all routes. The actual
		// request still uses the existing short-lived execution permit.
		deadline = time.Now().UTC().Add(10 * time.Minute)
	}
	if evidence.BatchEvidence != nil {
		deadline = minTime(deadline, time.UnixMilli(evidence.BatchEvidence.ValidUntilMS))
	}
	return wordpress.TemplateDeployment{Contract: wordpress.TemplateDeploymentContract, Adapter: wordpress.TemplateBlockAdapter,
		OperationID: uuid.NewString(), Site: stage.SiteID, Remote: connection.Remote, Capability: identity.Revision, Task: stage.TaskID,
		PolicyRevision: prepared.Run.PolicyRevision, Theme: block.Theme, ThemeVersion: block.ThemeVersion, BaseVersion: block.Version,
		TargetVersion: proposed.After, Patch: string(body), PatchHash: wordpress.Hash(body), Evidence: evidence,
		Deadline: deadline}, nil
}

func (s *Server) seoNativeTemplateQA(ctx context.Context, stage db.SEOClaimedWorkflowStage,
	prepared db.SEOReviewedTemplateCandidate, proof db.SEOTemplatePreviewProof) (wordpress.TemplateDeploymentEvidence, error) {
	if proof.ImpactManifest != prepared.Run.ImpactDigest() {
		return wordpress.TemplateDeploymentEvidence{}, db.ErrSEOReleaseAuthority
	}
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
	coverage, err := s.m.pg.SEOTemplateBatchEvidence(ctx, prepared.Run, stage.TaskID, proof.Candidate)
	if err != nil {
		return wordpress.TemplateDeploymentEvidence{}, err
	}
	evidence := wordpress.TemplateDeploymentEvidence{CodeQA: codeQA, VisualQA: visualQA,
		Checks: proof.Checks, AffectedRoutes: prepared.Run.Policy.Routes, ImpactManifest: proof.ImpactManifest,
		BatchEvidence: coverage}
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
	if matches, err := s.matchesSEOTemplateImpactRoute(ctx, run, route, observed); err != nil || !matches {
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

func (s *Server) checkSEONativeTemplateReadback(ctx context.Context, client wordpress.Connector, connection db.SEOBridgeConnection,
	run *db.SEOTemplateImplementationRun, apply, op wordpress.TemplateDeployment, receipt wordpress.TemplateDeploymentReceipt,
	proof db.SEOTemplatePreviewProof, original map[string]db.SEONativeTemplatePublicProof, routes []string) seoTemplateReadbackResult {
	id, err := client.GetReleaseIdentity(ctx, connection.Profile.Identity)
	if errors.Is(err, wordpress.ErrAuth) {
		return seoTemplateReadbackResult{Result: "authority_changed", Reason: "native_read_authority_changed"}
	}
	if err != nil {
		return seoTemplateReadbackResult{Result: "unavailable", Reason: "native_identity_unavailable"}
	}
	if id.Revision != op.Capability || !wordpress.ValidHash(id.TemplateDeployRevision) {
		return seoTemplateReadbackResult{Result: "authority_changed", Reason: "native_capability_changed"}
	}
	restoring := op.Parent != ""
	if doc := run.Elementor; doc != nil {
		route := op.Evidence.AffectedRoutes[0]
		live, err := client.ReadElementorDocument(ctx, id, elementorTarget(*doc, route))
		if errors.Is(err, wordpress.ErrConflict) ||
			err == nil && (live.SourceHash != receipt.AfterVersion || live.AuthorID != doc.AuthorID || live.URL != doc.URL) {
			return seoTemplateReadbackResult{Result: "conflict", Reason: "native_object_version_changed"}
		}
		if err != nil {
			return seoTemplateReadbackResult{Result: "unavailable", Reason: "native_object_unavailable"}
		}
		// This separates a readable stale page from any transport or resource
		// failure. During restoration use the original independent projection.
		public := s.nativeTemplatePublicReadback(ctx, connection, op, route, proof, original[route])
		if public == seoTemplatePublicMatched {
			match, readable := client.CheckElementorPublicSlots(ctx, route, *doc, apply, restoring)
			if !readable {
				return seoTemplateReadbackResult{Result: "unavailable", Reason: "public_elementor_slots_unavailable"}
			}
			if !match {
				return seoTemplateReadbackResult{Result: "mismatch", Reason: "public_elementor_slots_mismatch"}
			}
		}
		return seoTemplatePublicObservation(public, route)
	}
	block := run.Block
	current, nativeErr := client.ReadBlockTemplatePostcondition(ctx, id, op, receipt, *block)
	legacy := errors.Is(nativeErr, wordpress.ErrUnsupported)
	if errors.Is(nativeErr, wordpress.ErrConflict) {
		return seoTemplateReadbackResult{Result: "conflict", Reason: "native_object_version_changed"}
	}
	if nativeErr != nil && !legacy {
		return seoTemplateReadbackResult{Result: "unavailable", Reason: "native_object_unavailable"}
	}
	if legacy && len(routes) == 0 {
		return seoTemplateReadbackResult{Result: "unavailable", Reason: "native_object_unavailable"}
	}
	var target wordpress.BlockTemplatePatch
	if json.Unmarshal(receipt.Target, &target) != nil || target.PostID <= 0 || target.Kind != block.Kind || target.BlockID != block.BlockID {
		return seoTemplateReadbackResult{Result: "conflict", Reason: "receipt_target_changed"}
	}
	postID := target.PostID
	if restoring {
		postID = block.PostID
	}
	public := seoTemplatePublicObservation(seoTemplatePublicMatched, "")
	for _, route := range routes {
		// Keep signed route association for successful verification. The
		// separate native postcondition still identifies an applied version
		// when the front-end fails before the discovery hook runs.
		native, err := client.DiscoverActiveTemplate(ctx, id, route)
		if err != nil || native.Status != "resolved" {
			if !legacy && !restoring && errors.Is(err, wordpress.ErrRemote) &&
				s.nativeTemplatePublicReadback(ctx, connection, op, route, proof, original[route]) == seoTemplatePublicRenderFailure {
				if public.Reason != "public_render_failure" {
					public = seoTemplatePublicObservation(seoTemplatePublicRenderFailure, route)
				}
				continue
			}
			return seoTemplateReadbackResult{Result: "unavailable", Reason: "public_template_discovery_unavailable", Route: route}
		}
		source, found := db.FindSEOTemplateBlock(native, block.BlockID, block.Kind)
		if !found || native.Theme != block.Theme || source.Kind != block.Kind || source.Hash != op.TargetVersion ||
			source.Revision != receipt.AfterVersion || source.PostID != postID || restoring && source.Origin != block.Origin {
			return seoTemplateReadbackResult{Result: "conflict", Reason: "native_object_version_changed", Route: route}
		}
		if legacy {
			if _, err := client.ReadBlockTemplateSource(ctx, id, source); err != nil {
				if errors.Is(err, wordpress.ErrConflict) {
					return seoTemplateReadbackResult{Result: "conflict", Reason: "native_object_version_changed", Route: route}
				}
				return seoTemplateReadbackResult{Result: "unavailable", Reason: "native_object_unavailable", Route: route}
			}
		} else if source.EffectiveHash != current.EffectiveHash {
			return seoTemplateReadbackResult{Result: "conflict", Reason: "native_object_version_changed", Route: route}
		}
		switch observed := s.nativeTemplatePublicReadback(ctx, connection, op, route, proof, original[route]); observed {
		case seoTemplatePublicUnavailable:
			return seoTemplatePublicObservation(observed, route)
		case seoTemplatePublicRenderFailure:
			if public.Reason != "public_render_failure" {
				public = seoTemplatePublicObservation(observed, route)
			}
		case seoTemplatePublicMismatch:
			if public.Result == "verified" {
				public = seoTemplatePublicObservation(observed, route)
			}
		}
	}
	return public
}

func (s *Server) nativeTemplatePublicReadback(ctx context.Context, connection db.SEOBridgeConnection, op wordpress.TemplateDeployment,
	route string, proof db.SEOTemplatePreviewProof, original db.SEONativeTemplatePublicProof) seoTemplatePublicResult {
	if op.Parent == "" {
		return s.checkSEOTemplateRender(ctx, connection.Origin, op.Theme, route, proof, connection.Site)
	}
	if !original.Valid() {
		// Older Elementor operations reserved only the original native slots.
		// Their existing restoration can still verify those exact slots.
		if op.Adapter == wordpress.TemplateElementorAdapter {
			return seoTemplatePublicMatched
		}
		return seoTemplatePublicUnavailable
	}
	actual, ok := s.captureSEONativeBlockPublic(ctx, connection.Origin, route)
	if !ok {
		return seoTemplatePublicUnavailable
	}
	if original.RenderHash != actual.RenderHash || original.NoIndex != actual.NoIndex ||
		(templateReadbackBatched(op.Evidence.AffectedRoutes) || original.BodyHash != "") && original.BodyHash != actual.BodyHash {
		return seoTemplatePublicMismatch
	}
	return s.checkSEOTemplateComputedStyles(ctx, connection.Origin, route, original.ComputedStyles, connection.Site)
}

func seoTemplatePublicObservation(public seoTemplatePublicResult, route string) seoTemplateReadbackResult {
	switch public {
	case seoTemplatePublicMatched:
		return seoTemplateReadbackResult{Result: "verified", Reason: "native_and_public_readback_verified"}
	case seoTemplatePublicMismatch:
		return seoTemplateReadbackResult{Result: "mismatch", Reason: "public_render_mismatch", Route: route}
	case seoTemplatePublicRenderFailure:
		return seoTemplateReadbackResult{Result: "mismatch", Reason: "public_render_failure", Route: route}
	default:
		return seoTemplateReadbackResult{Result: "unavailable", Reason: "public_render_unavailable", Route: route}
	}
}
