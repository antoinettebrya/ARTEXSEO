package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/google/uuid"
)

func seoThemeWorkerKey(path string) ([]byte, error) {
	stat, err := os.Stat(path)
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0077 != 0 || stat.Size() > 128 {
		return nil, themeartifact.ErrIdentity
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(string(bytes.TrimSpace(raw)))
	if err != nil || len(key) != 32 {
		return nil, themeartifact.ErrIdentity
	}
	return key, nil
}

func (s *Server) runSEOTemplatePublish(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string) (db.SEOWorkflowOutput, error) {
	ledger := s.m.pg
	native, err := ledger.SEOTemplateIsNative(ctx, stage.SiteID, stage.TaskID)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	if native {
		return s.runSEONativeTemplatePublish(ctx, stage, token)
	}
	state := func(status string, retry bool, details any) (db.SEOWorkflowOutput, error) {
		raw, err := json.Marshal(map[string]any{"status": status, "template_release": details})
		out := db.SEOWorkflowOutput{Result: raw, Retry: retry}
		if status != "template_release_verified" && status != "template_release_restored" {
			out.Error = status
		}
		return out, err
	}
	op, err := ledger.SEOTemplateFileRelease(ctx, stage.SharedTaskID, stage.Intent, token)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	if op != nil {
		operation := op.Artifact.ID
		restored, err := ledger.ReconcileSEOTemplateFileRestore(ctx, stage.SharedTaskID, stage.Intent, token, operation)
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if restored {
			return state("template_release_restored", false, map[string]string{"operation_id": operation})
		}
	}
	proof, exists, err := ledger.SEOTemplatePreview(ctx, stage.SiteID, stage.TaskID)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	if !exists {
		return state("template_preview_evidence_missing", false, nil)
	}
	config := seoMountedThemes()[stage.SiteID]
	var prepared db.SEOReviewedTemplateCandidate
	var policy themeartifact.Policy
	var scopes []themeartifact.RemoteScope
	if op == nil {
		prepared, err = ledger.ReviewedSEOTemplateCandidate(ctx, stage.SiteID, stage.TaskID)
		if errors.Is(err, db.ErrSEOReleaseAuthority) {
			return state("template_scope_changed", false, nil)
		}
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		run := prepared.Run
		scopes = run.Workers
		if !slices.Equal(scopes, config.remoteScopes()) {
			return state("template_worker_membership_changed", false, nil)
		}
		policy = themeartifact.Policy{Site: stage.SiteID, Theme: run.Policy.Theme, Revision: run.PolicyRevision,
			Routes: run.Policy.Routes, Files: run.Policy.Files}
	} else {
		scopes = op.Workers
		a := op.Artifact
		policy = themeartifact.Policy{Site: a.Site, Theme: a.Theme, Revision: a.PolicyRevision}
		for _, check := range a.Evidence.Checks {
			policy.Routes = append(policy.Routes, check.Route)
		}
		for _, change := range a.Changes {
			policy.Files = append(policy.Files, change.Path)
		}
	}
	multiple := len(scopes) > 1
	var scope themeartifact.RemoteScope
	var key []byte
	var single themeartifact.ControlClient
	var worker interface {
		Apply(context.Context, themeartifact.Artifact, string) (themeartifact.Receipt, error)
		Status(context.Context, string, string) (themeartifact.Receipt, error)
		Restore(context.Context, string, string) (themeartifact.Receipt, error)
	}
	if !multiple {
		if len(scopes) == 1 {
			scope = scopes[0]
		}
		single, key, err = newSEOThemeWorker(config, policy, scope)
		if err != nil {
			return state("template_deployment_worker_unavailable", op != nil, nil)
		}
		worker = single
	} else if op == nil {
		// The reservation stores one artifact digest. The cluster signs these
		// same immutable bytes separately for each enrolled node at send time.
		for _, candidate := range scopes {
			_, key, err = newSEOThemeWorker(config, policy, candidate)
			if err == nil {
				break
			}
		}
		if err != nil {
			return state("template_deployment_worker_unavailable", true, nil)
		}
	}
	tx, err := ledger.BeginSEOBridge(ctx, stage.SiteID, "")
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	connection, err := tx.Connection("")
	active := tx.Site.Status == "active"
	tx.Close()
	if err != nil {
		return state("template_deployment_connection_unavailable", op != nil, nil)
	}
	record := func(status string, detail any) error {
		return ledger.RecordSEOTemplateFileRelease(ctx, stage.SharedTaskID, stage.Intent, token, status, detail)
	}
	pilot := currentWPReleasePilot()
	if op == nil {
		if !active || !pilot.matches(connection) || connection.Revision != prepared.Run.ConnectionRevision ||
			len(scopes) > 0 && scopes[0].Installation != connection.Remote {
			return state("template_pilot_authority_unavailable", false, nil)
		}
		op, err = s.seoThemeFileArtifact(ctx, stage, prepared, proof, policy, key)
		if errors.Is(err, db.ErrSEOTemplateBatchExpired) {
			return state(err.Error(), false, nil)
		}
		if err != nil {
			return state("template_artifact_unverified", false, nil)
		}
		if templateReadbackBatched(prepared.Run.Policy.Routes) {
			if err := bindClassicTemplatePublicBaseline(proof, prepared.Run.Policy.Routes, op); err != nil {
				return state("template_artifact_unverified", false, nil)
			}
		} else if err := s.captureClassicTemplatePublicBaseline(ctx, connection, prepared.Run, proof, op); err != nil {
			return state("template_source_recheck_pending", true, nil)
		}
		if err := ledger.AuthorizeSEOTemplateFileRelease(ctx, stage.SharedTaskID, stage.Intent, token, proof.Candidate, *op); err != nil {
			if errors.Is(err, db.ErrSEOReleaseAuthority) {
				return state("template_scope_changed", false, nil)
			}
			if errors.Is(err, db.ErrSEOTemplateBatchExpired) {
				return state(err.Error(), false, nil)
			}
			return db.SEOWorkflowOutput{}, err
		}
	}
	if multiple {
		worker, err = newSEOThemeWorkerCluster(s, stage, token, config, policy, op)
		if err != nil {
			return state("template_deployment_worker_unavailable", true, nil)
		}
	}
	operation := op.Artifact.ID
	detail := map[string]string{"operation_id": operation}
	dispatch, err := ledger.SEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, operation, "apply")
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	switch dispatch.State {
	case "verified":
		return state("template_release_"+dispatch.State, false, detail)
	case "restored":
		return state("template_restore_evidence_missing", false, detail)
	case "rejected", "not_executed", "conflict", "authority_changed":
		return state(dispatch.Reason, false, detail)
	}
	observe := func(action, outcome, reason string) error {
		return ledger.RecordSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, operation, action, outcome, reason)
	}
	finish := func(action, outcome, reason string, report any) (db.SEOWorkflowOutput, error) {
		if multiple && outcome == "verified" {
			latest, checkErr := worker.Status(ctx, operation, op.Payload)
			if errors.Is(checkErr, themeartifact.ErrConflict) {
				outcome, reason = "conflict", "template_worker_version_conflict"
			} else if checkErr != nil || latest.State != "applied" {
				return state("template_readback_pending", true, report)
			}
		}
		if outcome == "verified" {
			if err := ledger.CompleteSEOTemplateFileApply(ctx, stage.SharedTaskID, stage.Intent, token, operation, report); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return state(reason, false, report)
		}
		if err := observe(action, outcome, reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return state(reason, false, report)
	}
	stopRestore := func(outcome, reason string, report any) (db.SEOWorkflowOutput, error) {
		if err := observe("restore", outcome, reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return finish("apply", "conflict", reason, report)
	}
	receipt, err := worker.Status(ctx, operation, op.Payload)
	if multiple && errors.Is(err, themeartifact.ErrScope) {
		return stopRestore("rejected", "template_restore_rejected", detail)
	}
	if errors.Is(err, themeartifact.ErrConflict) || receipt.State == "conflict" {
		if err := record("conflict", receipt); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if multiple {
			if _, restoreErr := ledger.SEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, operation, "restore"); restoreErr == nil {
				return stopRestore("conflict", "template_partial_restore_conflict", detail)
			} else if !errors.Is(restoreErr, sql.ErrNoRows) {
				return db.SEOWorkflowOutput{}, restoreErr
			}
		}
		return finish("apply", "conflict", "template_release_conflict", receipt)
	}
	if err != nil && !errors.Is(err, themeartifact.ErrAbsent) {
		if err := record("delivery_unknown", detail); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return state("template_delivery_unknown", true, detail)
	}
	if connection.ID != op.Connection || connection.Revision != op.ConnectionRevision ||
		len(scopes) > 0 && scopes[0].Installation != connection.Remote {
		return finish("apply", "authority_changed", "template_readback_authority_changed", receipt)
	}
	if errors.Is(err, themeartifact.ErrAbsent) || receipt.State == "prepared" {
		if !time.Now().Before(op.Artifact.Expires) {
			if multiple {
				return state("template_delivery_unknown", true, detail)
			}
			return finish("apply", "not_executed", "template_apply_permit_expired", detail)
		}
		if !active || !pilot.matches(connection) {
			return finish("apply", "authority_changed", "template_pilot_authority_unavailable", detail)
		}
		// Reserve the first send only after a signed source recheck. Once a
		// child send has started, the public origin may serve its new version.
		// Outstanding nodes still check the original source under their own CAS.
		recheckSource := true
		if multiple {
			nodes, err := ledger.SEOTemplateWorkers(ctx, stage.SharedTaskID, stage.Intent, token, operation)
			if err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			for _, node := range nodes {
				if node.ApplyAttempts > 0 {
					recheckSource = false
					break
				}
			}
		}
		if recheckSource {
			match, checkErr := s.checkSEOThemeReleaseSources(ctx, connection, stage.SiteID, stage.TaskID, op.Artifact)
			if checkErr != nil {
				return state("template_source_recheck_pending", true, detail)
			}
			if !match {
				return finish("apply", "conflict", "template_source_changed", detail)
			}
		}
		signed := op.Signed
		if scope != (themeartifact.RemoteScope{}) {
			// Re-sign the same reserved bytes after rotation. The operation ID,
			// artifact and receipt payload remain stable.
			signed, err = op.Artifact.Sign(policy, key, time.Now())
			if err != nil {
				return finish("apply", "expired", "template_apply_permit_expired", detail)
			}
		}
		started, err := ledger.BeginSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, operation, "apply", true)
		if errors.Is(err, db.ErrSEOReleaseAuthority) {
			return finish("apply", "authority_changed", "template_scope_changed", detail)
		}
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if !started {
			return state("template_delivery_unknown", true, detail)
		}
		receipt, err = worker.Apply(ctx, op.Artifact, signed)
		if !multiple && (errors.Is(err, themeartifact.ErrIdentity) || errors.Is(err, themeartifact.ErrScope)) {
			return finish("apply", "rejected", "template_release_rejected", detail)
		}
		if !multiple && errors.Is(err, themeartifact.ErrConflict) {
			return finish("apply", "conflict", "template_release_conflict", detail)
		}
		if err != nil {
			if err := observe("apply", "delivery_unknown", "worker_response_unavailable"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			if err := record("delivery_unknown", detail); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return state("template_delivery_unknown", true, detail)
		}
	}
	if receipt.Source != op.Artifact.Source || receipt.Target != op.Artifact.Target {
		return finish("apply", "conflict", "template_release_conflict", detail)
	}
	if multiple {
		switch receipt.State {
		case "not_executed":
			return finish("apply", "not_executed", "template_apply_permit_expired", receipt)
		case "rejected":
			return finish("apply", "rejected", "template_release_rejected", receipt)
		}
	}
	classicRoutes := make([]string, 0, len(op.Artifact.Evidence.Checks))
	for _, check := range op.Artifact.Evidence.Checks {
		classicRoutes = append(classicRoutes, check.Route)
	}
	readbackPending := func(action, status, reason string, receipt themeartifact.Receipt, progress *db.SEOTemplateReadbackProgress) (db.SEOWorkflowOutput, error) {
		if err := observe(action, "readback_pending", reason); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		report := map[string]any{"receipt": receipt}
		if progress != nil {
			report["readback_batches"] = progress
		}
		if err := record("readback_pending", report); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return state(status, true, report)
	}
	verifyRestored := func(receipt themeartifact.Receipt) (db.SEOWorkflowOutput, error) {
		if scope != (themeartifact.RemoteScope{}) {
			info, err := single.Info(ctx)
			if err != nil {
				return readbackPending("restore", "template_restore_readback_pending", "template_remote_worker_readback_unavailable", receipt, nil)
			}
			if info.CurrentVersion != op.Artifact.Source {
				if err := observe("apply", "conflict", "template_remote_worker_version_changed"); err != nil {
					return db.SEOWorkflowOutput{}, err
				}
				return finish("restore", "conflict", "template_remote_worker_version_changed", receipt)
			}
		}
		check := func(routes []string) seoTemplateReadbackResult {
			return s.checkSEORestoredTheme(ctx, connection, stage.SiteID, stage.TaskID, *op, routes)
		}
		if templateReadbackBatched(classicRoutes) {
			progress, result, err := s.readSEOTemplateBatch(ctx, stage, token, operation, "restore", wordpress.Digest(receipt), proof, check)
			if err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			if result.Result == "expired" {
				if err := observe("apply", "expired", result.Reason); err != nil {
					return db.SEOWorkflowOutput{}, err
				}
				return finish("restore", "expired", result.Reason, receipt)
			}
			if result.Result == "conflict" || result.Result == "mismatch" && progress.Recent != nil && progress.Recent.PersistentMismatch() {
				if err := observe("apply", "conflict", "template_restore_public_mismatch"); err != nil {
					return db.SEOWorkflowOutput{}, err
				}
				return finish("restore", "conflict", "template_restore_public_mismatch", receipt)
			}
			if !progress.Complete() || result.Result != "verified" {
				status := "template_restore_readback_pending"
				if result.Result == "verified" {
					status = db.SEOTemplateBatchPending
				}
				return readbackPending("restore", status, result.Reason, receipt, &progress)
			}
		} else if check(classicRoutes).Result != "verified" {
			if err := observe("restore", "readback_pending", "template_restore_readback_pending"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return state("template_restore_readback_pending", true, receipt)
		}
		if multiple {
			latest, err := worker.Status(ctx, operation, op.Payload)
			if errors.Is(err, themeartifact.ErrConflict) {
				return stopRestore("conflict", "template_partial_restore_conflict", receipt)
			}
			if err != nil || latest.State != "restored" {
				return readbackPending("restore", "template_restore_readback_pending", "template_remote_worker_readback_unavailable", receipt, nil)
			}
		}
		if err := ledger.CompleteSEOTemplateFileRestore(ctx, stage.SharedTaskID, stage.Intent, token, receipt); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return state("template_release_restored", false, receipt)
	}
	if receipt.State == "restored" {
		return verifyRestored(receipt)
	}
	if receipt.State == "applied" && scope != (themeartifact.RemoteScope{}) {
		info, err := single.Info(ctx)
		if err != nil {
			return readbackPending("apply", "template_readback_pending", "template_remote_worker_readback_unavailable", receipt, nil)
		}
		if info.CurrentVersion != op.Artifact.Target {
			return finish("apply", "conflict", "template_remote_worker_version_changed", receipt)
		}
	}
	doRestore := func(receipt themeartifact.Receipt) (db.SEOWorkflowOutput, error) {
		if !active || !pilot.matches(connection) {
			return stopRestore("authority_changed", "template_restore_authority_changed", receipt)
		}
		if err := ledger.RestoreSEOTemplateFileRelease(ctx, stage.SharedTaskID, stage.Intent, token, operation, receipt); err != nil {
			if errors.Is(err, db.ErrSEOReleaseAuthority) {
				return stopRestore("authority_changed", "template_restore_authority_changed", receipt)
			}
			return db.SEOWorkflowOutput{}, err
		}
		started, err := ledger.BeginSEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, operation, "restore", true)
		if errors.Is(err, db.ErrSEOReleaseAuthority) {
			return stopRestore("authority_changed", "template_restore_authority_changed", receipt)
		}
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if !started {
			return state("template_restore_pending", true, receipt)
		}
		restored, err := worker.Restore(ctx, operation, op.Payload)
		switch {
		case errors.Is(err, themeartifact.ErrConflict):
			reason := "template_release_conflict"
			if multiple {
				reason = "template_partial_restore_conflict"
			}
			return stopRestore("conflict", reason, receipt)
		case errors.Is(err, themeartifact.ErrScope) || errors.Is(err, themeartifact.ErrIdentity):
			return stopRestore("rejected", "template_restore_rejected", receipt)
		case err != nil || restored.State != "restored":
			if err := observe("restore", "delivery_unknown", "worker_response_unavailable"); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return state("template_restore_pending", true, receipt)
		default:
			return verifyRestored(restored)
		}
	}
	restore, err := ledger.SEOTemplateDispatch(ctx, stage.SharedTaskID, stage.Intent, token, operation, "restore")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return db.SEOWorkflowOutput{}, err
	}
	switch restore.State {
	case "rejected", "conflict", "authority_changed", "not_executed":
		return finish("apply", "conflict", restore.Reason, receipt)
	}
	if restore.State != "" || receipt.State == "restoring" || multiple && receipt.State == "partial" {
		return doRestore(receipt)
	}
	if receipt.State != "applied" {
		return state("template_delivery_unknown", true, detail)
	}
	if templateReadbackBatched(classicRoutes) {
		progress, result, err := s.readSEOTemplateBatch(ctx, stage, token, operation, "apply", wordpress.Digest(receipt), proof,
			func(routes []string) seoTemplateReadbackResult {
				return s.checkSEOClassicTemplateBatch(ctx, connection, *op, proof, routes)
			})
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		switch {
		case result.Result == "expired" || result.Result == "conflict":
			return finish("apply", result.Result, result.Reason, receipt)
		case result.Result == "mismatch" && progress.Recent != nil && progress.Recent.PersistentMismatch():
			return doRestore(receipt)
		case result.Result == "verified" && progress.Complete():
			report := map[string]any{"receipt": receipt, "readback_batches": progress}
			return finish("apply", "verified", "template_release_verified", report)
		case result.Result == "verified":
			return readbackPending("apply", db.SEOTemplateBatchPending, result.Reason, receipt, &progress)
		default:
			return readbackPending("apply", "template_readback_pending", result.Reason, receipt, &progress)
		}
	}
	var public []wordpress.PublicPage
	var guard *wordpress.ReleaseIdentity
	var connector wordpress.Connector
	legacyReadbackPending := func() (db.SEOWorkflowOutput, error) {
		if err := observe("apply", "readback_pending", "template_readback_pending"); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if err := record("readback_pending", map[string]any{"receipt": receipt, "public_pages": public}); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return state("template_readback_pending", true, receipt)
	}
	for _, route := range op.Artifact.Evidence.Checks {
		page, fetchErr := wordpress.ProbePublicPage(ctx, connection.Origin, route.Route, s.seoWordPressTransport)
		public = append(public, page)
		exact := sameSEOAssetPath(page.URL, connection.Origin, route.Route)
		if page.Status == http.StatusInternalServerError && exact {
			return doRestore(receipt)
		}
		if fetchErr != nil || !exact || page.Status != http.StatusOK {
			return legacyReadbackPending()
		}
		if !s.verifySEOTemplateRender(ctx, connection.Origin, op.Artifact.Theme, route.Route, proof, stage.SiteID) {
			if stage.Revision >= 4 {
				return doRestore(receipt)
			}
			return legacyReadbackPending()
		}
		if guard == nil {
			client, identity, err := s.releaseClient(ctx, connection)
			if err != nil {
				return legacyReadbackPending()
			}
			connector, guard = client, &identity
		}
		native, err := connector.DiscoverActiveTemplate(ctx, *guard, route.Route)
		if err != nil || native.Status != "resolved" || native.Source.Hash != route.Source || native.Theme != op.Artifact.Theme {
			return legacyReadbackPending()
		}
	}
	report := map[string]any{"receipt": receipt, "public_pages": public}
	return finish("apply", "verified", "template_release_verified", report)
}

func (s *Server) captureClassicTemplatePublicBaseline(ctx context.Context, connection db.SEOBridgeConnection,
	run *db.SEOTemplateImplementationRun, proof db.SEOTemplatePreviewProof, op *db.SEOTemplateFileRelease) error {
	op.OriginalPublic = make(map[string]string, len(run.Policy.Routes))
	op.OriginalStyles = make(map[string][]wordpress.TemplateStylesheetProof)
	op.OriginalComputed = make(map[string][]db.SEOTemplateFrameDigest)
	changedStyles := make(map[string]string)
	for _, change := range op.Artifact.Changes {
		if strings.HasSuffix(change.Path, ".css") {
			changedStyles[change.Path] = change.Before
		}
	}
	observed := make(map[string]bool)
	for _, route := range run.Policy.Routes {
		before, err := wordpress.ProbeTemplateRender(ctx, connection.Origin, route, s.seoWordPressTransport)
		if err != nil || before.Page.Status != http.StatusOK || !sameSEOAssetPath(before.Page.URL, connection.Origin, route) || !wordpress.ValidHash(before.Digest) {
			return wordpress.ErrRemote
		}
		op.OriginalPublic[route] = before.Digest
		styles, ok := s.captureSEOTemplateOriginalStyles(ctx, connection.Origin, route, proof, run.Site)
		if !ok {
			return wordpress.ErrRemote
		}
		if len(styles) != 0 {
			op.OriginalComputed[route] = styles
		}
		assets, err := s.seoTemplateOriginalStylesheets(ctx, run, route, changedStyles)
		if err != nil {
			return err
		}
		for _, asset := range assets {
			observed[asset.Path] = true
		}
		if !before.HasStylesheets(ctx, op.Artifact.Theme, assets) {
			return wordpress.ErrRemote
		}
		if len(assets) != 0 {
			op.OriginalStyles[route] = assets
		}
	}
	if len(observed) != len(changedStyles) {
		return wordpress.ErrIdentity
	}
	return nil
}

func bindClassicTemplatePublicBaseline(proof db.SEOTemplatePreviewProof, routes []string, op *db.SEOTemplateFileRelease) error {
	original, err := frozenSEOTemplateOriginal(proof, routes)
	if err != nil {
		return err
	}
	op.OriginalObserved = proof.OriginalPublic
	op.OriginalStyles = proof.OriginalStyles
	op.OriginalComputed = make(map[string][]db.SEOTemplateFrameDigest, len(routes))
	for route, before := range original {
		if len(before.ComputedStyles) != 0 {
			op.OriginalComputed[route] = before.ComputedStyles
		}
	}
	for _, change := range op.Artifact.Changes {
		if strings.HasSuffix(change.Path, ".css") && !slices.ContainsFunc(routes, func(route string) bool {
			return slices.Contains(proof.OriginalStyles[route], wordpress.TemplateStylesheetProof{Path: change.Path, Hash: change.Before})
		}) {
			return db.ErrSEOReleaseAuthority
		}
	}
	return nil
}

func (s *Server) checkSEOThemeReleaseSources(ctx context.Context, connection db.SEOBridgeConnection, site, task string, artifact themeartifact.Artifact) (bool, error) {
	client, identity, err := s.releaseClient(ctx, connection)
	if err != nil {
		return false, err
	}
	if identity.Revision != currentWPReleasePilot().Capability || identity.TemplateDiscovery != wordpress.TemplateDiscoveryContract {
		return false, nil
	}
	for _, route := range artifact.Evidence.Checks {
		var expected string
		err := s.m.pg.QueryRowContext(ctx, `SELECT v.digest FROM seo.template_implementation_runs run JOIN seo.template_source_versions v
ON v.site_id=run.site_id AND v.id::text=run.record->'evidence_versions'->>$3
WHERE (run.site_id,run.task_id)=($1,$2) AND v.route=$3`, site, task, route.Route).Scan(&expected)
		if err != nil {
			return false, err
		}
		current, err := client.DiscoverActiveTemplate(ctx, identity, route.Route)
		if err != nil {
			return false, err
		}
		if current.Status != "resolved" || current.Digest != expected || current.Theme != artifact.Theme {
			return false, nil
		}
	}
	return true, nil
}

func (s *Server) seoThemeFileArtifact(ctx context.Context, stage db.SEOClaimedWorkflowStage,
	prepared db.SEOReviewedTemplateCandidate, proof db.SEOTemplatePreviewProof, policy themeartifact.Policy, key []byte) (*db.SEOTemplateFileRelease, error) {
	ref, visual, err := s.m.pg.SEOTemplateVisualEvidence(ctx, stage.SiteID, stage.TaskID, proof.Candidate)
	impact := prepared.Run.ImpactDigest()
	if err != nil || prepared.Candidate.Hash != proof.Candidate || proof.ImpactManifest != impact || visual.ImpactManifest != impact {
		return nil, db.ErrSEOReleaseAuthority
	}
	coverage, err := s.m.pg.SEOTemplateBatchEvidence(ctx, prepared.Run, stage.TaskID, proof.Candidate)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	permitLifetime := 2 * time.Minute
	if coverage != nil && coverage.Contract == templateproof.LargeContract || len(prepared.Run.Workers) > 1 {
		permitLifetime = 10 * time.Minute
	}
	expiration := now.Add(permitLifetime)
	if coverage != nil {
		expiration = minTime(expiration, time.UnixMilli(coverage.ValidUntilMS))
	}
	a := themeartifact.Artifact{Version: themeartifact.Contract, ID: uuid.NewString(), Site: stage.SiteID, Theme: policy.Theme,
		Task: stage.TaskID, Adapter: themeartifact.ClassicAdapter, PolicyRevision: policy.Revision, TemplateEvidence: wordpress.Digest(prepared.Run.Evidence),
		Source: prepared.Run.SourceHash, Target: proof.Target, Issued: now, Expires: expiration, Changes: prepared.Candidate.Changes,
		Evidence: themeartifact.Evidence{CodeRole: wordpress.Digest(prepared.Candidate.Writer), ReviewRole: wordpress.Digest(prepared.Reviewer),
			VisualRole: wordpress.Digest(ref), CodeReview: wordpress.Digest(prepared.Review), VisualReview: wordpress.Digest(visual),
			StaticCheck: proof.StaticProof, NativeVersion: proof.WordPressVersion}}
	if impact != "" {
		a.Adapter, a.TemplateEvidence = themeartifact.ClassicDirectoryAdapter, impact
	}
	if coverage != nil {
		a.Adapter, a.Evidence.BatchEvidence = themeartifact.ClassicBatchedAdapter, coverage
	}
	for _, route := range policy.Routes {
		result := themeartifact.Check{Route: route}
		for _, frame := range proof.Frames {
			if frame.Route == route {
				if frame.Width == 1440 {
					result.At1440, result.Source = frame.SHA, frame.TemplateHash
				} else {
					result.At412 = frame.SHA
				}
			}
		}
		a.Evidence.Checks = append(a.Evidence.Checks, result)
	}
	slices.SortFunc(a.Evidence.Checks, func(a, b themeartifact.Check) int { return strings.Compare(a.Route, b.Route) })
	signed, err := a.Sign(policy, key, now)
	if err != nil {
		return nil, err
	}
	return &db.SEOTemplateFileRelease{Artifact: a, Payload: wordpress.Digest(a), Signed: signed,
		Connection: prepared.Run.Connection, ConnectionRevision: prepared.Run.ConnectionRevision, Workers: prepared.Run.Workers}, nil
}

func (s *Server) checkSEOClassicTemplateBatch(ctx context.Context, connection db.SEOBridgeConnection, op db.SEOTemplateFileRelease,
	proof db.SEOTemplatePreviewProof, routes []string) seoTemplateReadbackResult {
	client, identity, err := s.releaseClient(ctx, connection)
	if err != nil {
		return seoTemplateReadbackResult{Result: "unavailable", Reason: "native_identity_unavailable"}
	}
	for _, route := range routes {
		public := s.checkSEOTemplateRender(ctx, connection.Origin, op.Artifact.Theme, route, proof, connection.Site)
		if public != seoTemplatePublicMatched {
			return seoTemplatePublicObservation(public, route)
		}
		index := slices.IndexFunc(op.Artifact.Evidence.Checks, func(check themeartifact.Check) bool { return check.Route == route })
		if index < 0 {
			return seoTemplateReadbackResult{Result: "conflict", Reason: "route_evidence_unavailable", Route: route}
		}
		native, err := client.DiscoverActiveTemplate(ctx, identity, route)
		if err != nil || native.Status != "resolved" {
			return seoTemplateReadbackResult{Result: "unavailable", Reason: "public_template_discovery_unavailable", Route: route}
		}
		if native.Source.Hash != op.Artifact.Evidence.Checks[index].Source || native.Theme != op.Artifact.Theme {
			return seoTemplateReadbackResult{Result: "conflict", Reason: "native_object_version_changed", Route: route}
		}
	}
	return seoTemplatePublicObservation(seoTemplatePublicMatched, "")
}

func (s *Server) checkSEORestoredTheme(ctx context.Context, connection db.SEOBridgeConnection, site, task string, op db.SEOTemplateFileRelease,
	routes []string) seoTemplateReadbackResult {
	client, identity, err := s.releaseClient(ctx, connection)
	if err != nil {
		return seoTemplateReadbackResult{Result: "unavailable", Reason: "native_identity_unavailable"}
	}
	artifact := op.Artifact
	for _, route := range routes {
		render, err := wordpress.ProbeTemplateRender(ctx, connection.Origin, route, s.seoWordPressTransport)
		page := render.Page
		if err == nil && page.Status == http.StatusInternalServerError && sameSEOAssetPath(page.URL, connection.Origin, route) {
			return seoTemplatePublicObservation(seoTemplatePublicRenderFailure, route)
		}
		if err != nil || page.Status != http.StatusOK || !sameSEOAssetPath(page.URL, connection.Origin, route) || !page.MainFound {
			return seoTemplatePublicObservation(seoTemplatePublicUnavailable, route)
		}
		if expected := op.OriginalPublic[route]; expected != "" && expected != render.Digest {
			return seoTemplatePublicObservation(seoTemplatePublicMismatch, route)
		}
		expectedOriginal, ok := op.OriginalObserved[route]
		if op.Artifact.Evidence.BatchEvidence != nil && (!ok || !expectedOriginal.Valid()) {
			return seoTemplatePublicObservation(seoTemplatePublicUnavailable, route)
		}
		if ok {
			actual := seoTemplateOriginalPublic(render)
			if expectedOriginal.RenderHash != actual.RenderHash || expectedOriginal.BodyHash != actual.BodyHash || expectedOriginal.NoIndex != actual.NoIndex {
				return seoTemplatePublicObservation(seoTemplatePublicMismatch, route)
			}
		}
		if !render.HasStylesheets(ctx, artifact.Theme, op.OriginalStyles[route]) {
			return seoTemplatePublicObservation(seoTemplatePublicMismatch, route)
		}
		if computed := s.checkSEOTemplateComputedStyles(ctx, connection.Origin, route, op.OriginalComputed[route], site); computed != seoTemplatePublicMatched {
			return seoTemplatePublicObservation(computed, route)
		}
		native, err := client.DiscoverActiveTemplate(ctx, identity, route)
		if err != nil || native.Status != "resolved" || native.Theme != artifact.Theme {
			return seoTemplateReadbackResult{Result: "unavailable", Reason: "public_template_discovery_unavailable", Route: route}
		}
		var expected string
		err = s.m.pg.QueryRowContext(ctx, `SELECT v.digest FROM seo.template_implementation_runs run JOIN seo.template_source_versions v
ON v.site_id=run.site_id AND v.id::text=run.record->'evidence_versions'->>$3
WHERE (run.site_id,run.task_id)=($1,$2) AND v.route=$3`, site, task, route).Scan(&expected)
		if err != nil {
			return seoTemplateReadbackResult{Result: "unavailable", Reason: "original_source_unavailable", Route: route}
		}
		if native.Digest != expected {
			return seoTemplateReadbackResult{Result: "conflict", Reason: "native_object_version_changed", Route: route}
		}
	}
	return seoTemplatePublicObservation(seoTemplatePublicMatched, "")
}
