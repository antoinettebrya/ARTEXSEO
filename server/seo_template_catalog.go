package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

const seoTemplateCatalogRoute = "/api/seo/v1/sites/{site}/template-sources"

func (s *Server) getSEOTemplateCatalog(w http.ResponseWriter, r *http.Request) {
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
	out, err := tx.SEOTemplateCatalog(r.URL.Query().Get("after"), owner.Operator())
	if err == nil {
		out.Operations, out.OperationsAfter, err = tx.SEOTemplateDirectoryOperations(r.URL.Query().Get("after_object"))
	}
	var connection db.SEOBridgeConnection
	if err == nil && owner.Operator() {
		connection, _ = tx.Connection("")
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	response := struct {
		db.SEOTemplateCatalogView
		Workers []seoThemeWorkerView `json:"workers,omitempty"`
	}{SEOTemplateCatalogView: out}
	if owner.Operator() {
		response.Workers = seoThemeWorkerViews(r.Context(), out.Policy, connection)
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) saveSEOTemplatePolicy(w http.ResponseWriter, r *http.Request) {
	var change db.SEOTemplateDiscoveryChange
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
	out, err := tx.SaveSEOTemplatePolicy(owner, change)
	respondAutonomous(w, tx, http.StatusOK, out, err)
}

func (s *Server) runSEOTemplateCatalog(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string,
	work db.SEOPageCatalogWork) (db.SEOWorkflowOutput, error) {
	client, identity, connectionErr := s.releaseClient(ctx, work.Connection)
	observed := make([]db.SEOTemplateObservation, 0, len(work.Plan.TemplateRoutes))
	for _, route := range work.Plan.TemplateRoutes {
		observation := db.SEOTemplateObservation{Route: route, Status: "waiting_evidence"}
		switch {
		case connectionErr != nil:
			observation.Reason = seoPageCatalogFailure(connectionErr)
		case identity.TemplateDiscovery != wordpress.TemplateDiscoveryContract:
			observation.Status, observation.Reason = "awaiting_adapter", "wordpress_template_discovery_disabled"
		default:
			probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			evidence, err := client.DiscoverActiveTemplate(probeCtx, identity, route)
			cancel()
			if ctx.Err() != nil {
				return db.SEOWorkflowOutput{}, ctx.Err()
			}
			switch {
			case err == nil:
				observation.Status, observation.Reason, observation.Evidence = evidence.Status, evidence.Reason, &evidence
			case errors.Is(err, wordpress.ErrInvalid):
				observation.Status, observation.Reason = "not_editable", "wordpress_template_path_unsupported"
			case errors.Is(err, wordpress.ErrUnsupported):
				observation.Reason = "wordpress_template_proof_missing"
			default:
				observation.Reason = seoPageCatalogFailure(err)
			}
		}
		observed = append(observed, observation)
	}
	raw, err := s.m.pg.FinishSEOTemplateCatalog(ctx, stage.SharedTaskID, stage.Intent, token, observed)
	if errors.Is(err, db.ErrSEOReleaseAuthority) || errors.Is(err, db.ErrSEOBridgeState) {
		return db.SEOWorkflowOutput{Error: "template_source_authority_changed"}, nil
	}
	return db.SEOWorkflowOutput{Result: raw}, err
}
