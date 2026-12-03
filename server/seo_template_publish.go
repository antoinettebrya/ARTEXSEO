package server

import (
	"bytes"
	"context"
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
	proof, exists, err := ledger.SEOTemplatePreview(ctx, stage.SiteID, stage.TaskID)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	if !exists {
		return state("template_preview_evidence_missing", false, nil)
	}
	config := seoMountedThemes()[stage.SiteID]
	key, err := seoThemeWorkerKey(config.KeyFile)
	if err != nil || config.Socket == "" {
		return state("template_deployment_worker_unavailable", op != nil, nil)
	}
	var prepared db.SEOReviewedTemplateCandidate
	var policy themeartifact.Policy
	if op == nil {
		prepared, err = ledger.ReviewedSEOTemplateCandidate(ctx, stage.SiteID, stage.TaskID)
		if errors.Is(err, db.ErrSEOReleaseAuthority) {
			return state("template_scope_changed", false, nil)
		}
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		run := prepared.Run
		policy = themeartifact.Policy{Site: stage.SiteID, Theme: run.Policy.Theme, Revision: run.PolicyRevision,
			Routes: run.Policy.Routes, Files: run.Policy.Files}
	} else {
		a := op.Artifact
		policy = themeartifact.Policy{Site: a.Site, Theme: a.Theme, Revision: a.PolicyRevision}
	}
	worker, err := themeartifact.NewControlClient(config.Socket, policy, key)
	if err != nil {
		return state("template_deployment_worker_unavailable", op != nil, nil)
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
		if !active || !pilot.matches(connection) || connection.Revision != prepared.Run.ConnectionRevision {
			return state("template_pilot_authority_unavailable", false, nil)
		}
		client, identity, err := s.releaseClient(ctx, connection)
		if err != nil || identity.Revision != pilot.Capability || identity.TemplateDiscovery != wordpress.TemplateDiscoveryContract {
			return state("template_capability_unavailable", false, nil)
		}
		for _, route := range policy.Routes {
			current, err := client.DiscoverActiveTemplate(ctx, identity, route)
			var digest string
			queryErr := ledger.QueryRowContext(ctx, `SELECT digest FROM seo.template_source_versions
WHERE (site_id,id,route,connection_id)=($1,$2,$3,$4)`, stage.SiteID, prepared.Run.Evidence[route], route, connection.ID).Scan(&digest)
			if err != nil || queryErr != nil || current.Status != "resolved" || current.Digest != digest {
				return state("template_source_changed", false, map[string]string{"route": route})
			}
		}
		op, err = s.seoThemeFileArtifact(ctx, stage, prepared, proof, policy, key)
		if err != nil {
			return state("template_artifact_unverified", false, nil)
		}
		err = ledger.AuthorizeSEOTemplateFileRelease(ctx, stage.SharedTaskID, stage.Intent, token, proof.Candidate, *op)
		if errors.Is(err, db.ErrSEOReleaseAuthority) {
			return state("template_scope_changed", false, nil)
		}
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if _, err := worker.Apply(ctx, op.Artifact, op.Signed); err != nil {
			if recordErr := record("delivery_unknown", map[string]string{"operation_id": op.Artifact.ID}); recordErr != nil {
				return db.SEOWorkflowOutput{}, recordErr
			}
		}
	}
	receipt, err := worker.Status(ctx, op.Artifact.ID, op.Payload)
	if errors.Is(err, themeartifact.ErrConflict) || receipt.State == "conflict" {
		if err := record("conflict", map[string]string{"operation_id": op.Artifact.ID}); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return state("template_release_conflict", false, receipt)
	}
	if err != nil || receipt.State == "prepared" {
		return state("template_delivery_unknown", true, map[string]string{"operation_id": op.Artifact.ID})
	}
	if connection.ID != op.Connection || connection.Revision != op.ConnectionRevision {
		return state("template_readback_authority_changed", false, receipt)
	}
	verifyRestored := func(receipt themeartifact.Receipt) (db.SEOWorkflowOutput, error) {
		if !s.verifySEORestoredTheme(ctx, connection, stage.SiteID, stage.TaskID, op.Artifact) {
			return state("template_restore_readback_pending", true, receipt)
		}
		if err := record("restored", receipt); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		return state("template_release_restored", false, receipt)
	}
	if receipt.State == "restored" {
		return verifyRestored(receipt)
	}
	var public []wordpress.PublicPage
	var guard *wordpress.ReleaseIdentity
	var connector wordpress.Connector
	for _, route := range op.Artifact.Evidence.Checks {
		page, fetchErr := wordpress.ProbePublicPage(ctx, connection.Origin, route.Route, s.seoWordPressTransport)
		public = append(public, page)
		if page.Status == http.StatusInternalServerError && sameSEOAssetPath(page.URL, connection.Origin, route.Route) && active && pilot.matches(connection) {
			// Keep recovery independent of a successfully booted theme. It
			// may restore only while the worker still owns this target.
			if err := ledger.RestoreSEOTemplateFileRelease(ctx, stage.SharedTaskID, stage.Intent, token, op.Artifact.ID, receipt); err != nil {
				if errors.Is(err, db.ErrSEOReleaseAuthority) {
					return state("template_restore_authority_changed", false, receipt)
				}
				return db.SEOWorkflowOutput{}, err
			}
			restored, err := worker.Restore(ctx, op.Artifact.ID, op.Payload)
			if errors.Is(err, themeartifact.ErrConflict) {
				return state("template_release_conflict", false, receipt)
			}
			if err != nil || restored.State != "restored" {
				return state("template_restore_pending", true, receipt)
			}
			return verifyRestored(restored)
		}
		var expected string
		for _, frame := range proof.Frames {
			if frame.Route == route.Route && frame.Width == 1440 {
				expected = frame.PublicBodyHash
			}
		}
		if fetchErr != nil || page.Status != http.StatusOK || !sameSEOAssetPath(page.URL, connection.Origin, route.Route) ||
			!wordpress.ValidHash(expected) || page.BodyHash != expected {
			if err := record("readback_pending", map[string]any{"receipt": receipt, "public_pages": public}); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			return state("template_readback_pending", true, receipt)
		}
		if guard == nil {
			client, identity, err := s.releaseClient(ctx, connection)
			if err != nil {
				return state("template_readback_pending", true, receipt)
			}
			connector, guard = client, &identity
		}
		native, err := connector.DiscoverActiveTemplate(ctx, *guard, route.Route)
		if err != nil || native.Status != "resolved" || native.Source.Hash != route.Source || native.Theme != op.Artifact.Theme {
			return state("template_readback_pending", true, receipt)
		}
	}
	detail := map[string]any{"receipt": receipt, "public_pages": public}
	if err := record("verified", detail); err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	return state("template_release_verified", false, detail)
}

func (s *Server) seoThemeFileArtifact(ctx context.Context, stage db.SEOClaimedWorkflowStage,
	prepared db.SEOReviewedTemplateCandidate, proof db.SEOTemplatePreviewProof, policy themeartifact.Policy, key []byte) (*db.SEOTemplateFileRelease, error) {
	ref, visual, err := s.m.pg.SEOTemplateVisualEvidence(ctx, stage.SiteID, stage.TaskID, proof.Candidate)
	if err != nil || prepared.Candidate.Hash != proof.Candidate {
		return nil, db.ErrSEOReleaseAuthority
	}
	now := time.Now().UTC()
	expiration := now.Add(2 * time.Minute)
	a := themeartifact.Artifact{Version: themeartifact.Contract, ID: uuid.NewString(), Site: stage.SiteID, Theme: policy.Theme,
		Task: stage.TaskID, Adapter: "classic_theme_files@1", PolicyRevision: policy.Revision, TemplateEvidence: wordpress.Digest(prepared.Run.Evidence),
		Source: prepared.Run.SourceHash, Target: proof.Target, Issued: now, Expires: expiration, Changes: prepared.Candidate.Changes,
		Evidence: themeartifact.Evidence{CodeRole: wordpress.Digest(prepared.Candidate.Writer), ReviewRole: wordpress.Digest(prepared.Reviewer),
			VisualRole: wordpress.Digest(ref), CodeReview: wordpress.Digest(prepared.Review), VisualReview: wordpress.Digest(visual),
			StaticCheck: proof.StaticProof, NativeVersion: proof.WordPressVersion}}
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
		Connection: prepared.Run.Connection, ConnectionRevision: prepared.Run.ConnectionRevision}, nil
}

func (s *Server) verifySEORestoredTheme(ctx context.Context, connection db.SEOBridgeConnection, site, task string, artifact themeartifact.Artifact) bool {
	client, identity, err := s.releaseClient(ctx, connection)
	if err != nil {
		return false
	}
	for _, route := range artifact.Evidence.Checks {
		page, err := wordpress.ProbePublicPage(ctx, connection.Origin, route.Route, s.seoWordPressTransport)
		if err != nil || page.Status != http.StatusOK || !sameSEOAssetPath(page.URL, connection.Origin, route.Route) || !page.MainFound {
			return false
		}
		native, err := client.DiscoverActiveTemplate(ctx, identity, route.Route)
		if err != nil || native.Status != "resolved" || native.Theme != artifact.Theme {
			return false
		}
		var expected string
		err = s.m.pg.QueryRowContext(ctx, `SELECT v.digest FROM seo.template_implementation_runs run JOIN seo.template_source_versions v
ON v.site_id=run.site_id AND v.id::text=run.record->'evidence_versions'->>$3
WHERE (run.site_id,run.task_id)=($1,$2) AND v.route=$3`, site, task, route.Route).Scan(&expected)
		if err != nil || native.Digest != expected {
			return false
		}
	}
	return true
}
