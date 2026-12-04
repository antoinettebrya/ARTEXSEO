package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

const seoPageCatalogRoute = "/api/seo/v1/sites/{site}/page-catalog"

const seoTemplatePreviewRoute = "/api/seo/v1/sites/{site}/template-previews/{task}/{width}"

func (s *Server) registerSEOPageCatalog(mux *http.ServeMux) {
	mux.HandleFunc("GET "+seoTemplatePreviewRoute, s.getSEOTemplatePreviewImage)
	mux.HandleFunc("GET "+seoPageCatalogRoute, s.getSEOPageCatalog)
	mux.HandleFunc("GET "+seoTemplateCatalogRoute, s.getSEOTemplateCatalog)
	mux.HandleFunc("PUT "+seoTemplateCatalogRoute+"/policy", s.saveSEOTemplatePolicy)
	mux.HandleFunc("PUT "+seoPageCatalogRoute+"/policy", s.saveSEOPagePolicy)
}

func (s *Server) getSEOPageCatalog(w http.ResponseWriter, r *http.Request) {
	var after int64
	if raw := r.URL.Query().Get("after"); raw != "" {
		var err error
		after, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || after < 0 {
			writeSEOTaskError(w, db.ErrSEOTaskInput)
			return
		}
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	owner, err := s.wpConfigurationOperator(r, tx)
	if err != nil && !errors.Is(err, db.ErrSEOBridgeDenied) {
		writeSEOTaskError(w, err)
		return
	}
	view, err := tx.SEOPageCatalog(after, 30, r.URL.Query().Get("filter"), owner.Operator())
	respondAutonomous(w, tx, http.StatusOK, view, err)
}

func (s *Server) saveSEOPagePolicy(w http.ResponseWriter, r *http.Request) {
	var change db.SEOPageOperationChange
	if !decodeSEOJSON(w, r, &change, seoSiteRequestLimit) {
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	owner, err := s.wpConfigurationOperator(r, tx)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	p, err := tx.SaveSEOPagePolicy(owner, change)
	respondAutonomous(w, tx, http.StatusOK, p, err)
}

func (s *Server) runSEOPageCatalog(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string) (db.SEOWorkflowOutput, error) {
	output := db.SEOWorkflowOutput{}
	work, err := s.m.pg.BeginSEOPageCatalog(ctx, stage.SharedTaskID, stage.Intent, token)
	if errors.Is(err, db.ErrSEOReleaseAuthority) || errors.Is(err, db.ErrSEOBridgeState) {
		return db.SEOWorkflowOutput{Error: "page_catalog_authority_changed"}, nil
	}
	if err != nil {
		return output, err
	}
	if len(work.Result) > 0 {
		output.Result = work.Result
		return output, nil
	}
	if work.Plan.Kind == "template" {
		return s.runSEOTemplateCatalog(ctx, stage, token, work)
	}
	var page wordpress.InventoryPage
	var checks []db.SEOPageCheckResult
	var failure string
	client, identity, err := s.releaseClient(ctx, work.Connection)
	switch {
	case err != nil:
		failure = seoPageCatalogFailure(err)
	case identity.Inventory != wordpress.InventoryContract:
		failure = "wordpress_inventory_capability_missing"
	case work.Plan.Kind == "inventory":
		page, err = client.ReadInventory(ctx, identity, work.Plan.Cursor, work.Plan.Limit)
		if err != nil {
			failure = seoPageCatalogFailure(err)
		}
	case work.Plan.Kind == "check":
		for _, asset := range work.Plan.Assets {
			checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			result := checkSEOPage(checkCtx, client, identity, work.Plan.Settings, asset)
			cancel()
			if ctx.Err() != nil {
				return output, ctx.Err()
			}
			checks = append(checks, result)
		}
	}
	output.Result, err = s.m.pg.FinishSEOPageCatalog(ctx, stage.SharedTaskID, stage.Intent, token, page, checks, failure)
	if errors.Is(err, db.ErrSEOReleaseAuthority) || errors.Is(err, db.ErrSEOBridgeState) {
		return db.SEOWorkflowOutput{Error: "page_catalog_authority_changed"}, nil
	}
	return output, err
}

func seoPageCatalogFailure(err error) string {
	switch {
	case errors.Is(err, wordpress.ErrAuth):
		return "wordpress_authorization_rejected"
	case errors.Is(err, wordpress.ErrIdentity), errors.Is(err, wordpress.ErrConflict), errors.Is(err, wordpress.ErrRedirect):
		return "wordpress_identity_or_version_changed"
	case errors.Is(err, wordpress.ErrInvalid), errors.Is(err, wordpress.ErrUnsupported):
		return "wordpress_inventory_protocol_unsupported"
	default:
		return "wordpress_temporarily_unavailable"
	}
}

func checkSEOPage(ctx context.Context, client wordpress.Connector, identity wordpress.ReleaseIdentity,
	settings db.SEOPageOperationSettings, asset db.SEOPageAsset) db.SEOPageCheckResult {
	out := db.SEOPageCheckResult{Asset: asset, CapabilityVersion: identity.Revision}
	if asset.Path == "" || asset.Capability == "unsupported_permalink" {
		out.Status, out.Reason = "unsupported", "wordpress_permalink_unsupported"
		return out
	}
	public, err := client.ProbeReleasedPage(ctx, (&url.URL{Path: asset.Path}).EscapedPath(), true)
	out.Public = public
	if err != nil || public.Status == http.StatusTooManyRequests || public.Status >= 500 {
		out.Status, out.Reason = "waiting_evidence", "public_page_unavailable"
		return out
	}
	if public.Status == http.StatusNotFound || public.Status == http.StatusGone {
		out.Status, out.Reason = "missing", "public_page_missing"
		return out
	}
	if public.Status != http.StatusOK {
		out.Status, out.Reason = "waiting_evidence", "public_page_status_unavailable"
		return out
	}
	if !sameSEOAssetPath(public.URL, identity.Origin, asset.Path) ||
		public.Canonical != "" && !sameSEOAssetPath(public.Canonical, identity.Origin, asset.Path) {
		out.Status, out.Reason = "redirected", "public_page_canonical_changed"
		return out
	}
	if !settings.Allows(asset.Kind, asset.Path) || asset.Capability == "scope_excluded" {
		out.Status, out.Reason = "out_of_scope", "page_outside_operation_scope"
		return out
	}
	if asset.Capability != "managed_update" {
		out.Status, out.Reason = "unsupported", asset.Capability
		return out
	}
	var object wordpress.ReleaseObject
	if identity.SupportsSEO(wordpress.BridgeNativeSEO, identity.SEOVersion) {
		object, err = client.ReadSEOManagedReleaseObject(ctx, identity, asset.Kind, asset.ID, asset.Path)
	} else {
		object, err = client.ReadManagedReleaseObject(ctx, identity, asset.Kind, asset.ID, asset.Path)
	}
	if errors.Is(err, wordpress.ErrAbsent) {
		out.Status, out.Reason = "waiting_evidence", "wordpress_object_identity_changed"
		return out
	}
	if err != nil {
		out.Status, out.Reason = "waiting_evidence", seoPageCatalogFailure(err)
		return out
	}
	if object.Version != asset.Version || object.Author != asset.Author {
		out.Status, out.Reason = "waiting_evidence", "wordpress_object_version_changed"
		return out
	}
	repair := identity.ManagedBodyRepair == wordpress.ManagedBodyRepairContract
	original := wpManagedCapturedSourceVersion(object.Fields, repair)
	if original == nil {
		out.Status, out.Reason = "unsupported", "wordpress_body_contract_unsupported"
		return out
	}
	if repair {
		public.VerifyManagedRepairBody(object.Fields.Content)
	} else {
		public.VerifyManagedBody(object.Fields.Content)
	}
	out.Public = public
	if public.BodyStatus != "matched" {
		out.Status, out.Reason = "waiting_evidence", "public_body_"+public.BodyStatus
		return out
	}
	out.Status, out.Original = "checked", original
	out.Reasons = wordpress.ManagedBodyIssues(object.Fields.Content, nil)
	out.BodyLinks = managedLinkTargets(object.Fields.Content)
	return out
}

func sameSEOAssetPath(raw, origin, path string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" &&
		u.Scheme+"://"+u.Host == origin && (u.Path == path || path == "/" && u.Path == "")
}
