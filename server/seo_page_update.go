package server

import (
	"context"
	"errors"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func (s *Server) startSEOPageUpdateCandidate(ctx context.Context, req db.SEOPageUpdateRequest) bool {
	id, err := s.admitSEOPageUpdate(ctx, req)
	return err == nil && id != ""
}

func (s *Server) admitSEOPageUpdate(ctx context.Context, req db.SEOPageUpdateRequest) (string, error) {
	id, err := s.checkAndCreateSEOPageUpdate(ctx, req)
	if err == nil {
		return id, nil
	}
	now := time.Now().UTC()
	var exhausted *db.SEOProposalQuotaError
	switch {
	case errors.Is(err, db.ErrSEOPageUpdateStale):
		_ = s.m.pg.RecheckSEOPageUpdate(ctx, req, "managed_evidence_changed")
	case errors.Is(err, wordpress.ErrConflict), errors.Is(err, wordpress.ErrAbsent):
		_ = s.m.pg.RecheckSEOPageUpdate(ctx, req, "managed_object_changed")
	case errors.As(err, &exhausted):
		_ = s.m.pg.DeferSEOPageUpdate(ctx, req, "page_update_daily_quota", exhausted.ResetAt)
	case errors.Is(err, db.ErrSEOTaskBusy):
		_ = s.m.pg.DeferSEOPageUpdate(ctx, req, "site_busy", now.Add(time.Minute))
	case errors.Is(err, db.ErrSEOReleaseAuthority), errors.Is(err, wordpress.ErrUnsupported):
		_ = s.m.pg.DeferSEOPageUpdate(ctx, req, "managed_update_authority_unavailable", now.Add(30*time.Minute))
	default:
		_ = s.m.pg.DeferSEOPageUpdate(ctx, req, "managed_object_check_failed", now.Add(5*time.Minute))
	}
	return "", err
}

func (s *Server) checkAndCreateSEOPageUpdate(ctx context.Context, req db.SEOPageUpdateRequest) (string, error) {
	pilot := currentWPReleasePilot()
	if pilot.Site != req.Site || pilot.Connection != req.Connection {
		return "", errWPReleasePilot
	}
	tx, err := s.m.pg.BeginSEOBridge(ctx, req.Site, "")
	if err != nil {
		return "", err
	}
	connection, err := tx.Connection("")
	tx.Close()
	if err != nil {
		return "", err
	}
	if !pilot.matches(connection) {
		return "", errWPReleasePilot
	}
	client, identity, err := s.releaseClient(ctx, connection)
	if err != nil {
		return "", err
	}
	if identity.Revision != pilot.Capability || !identity.AllowsManagedUpdate(req.Kind, req.Path, false, false) {
		return "", db.ErrSEOReleaseAuthority
	}
	object, err := client.ReadManagedReleaseObject(ctx, identity, req.Kind, req.ObjectID, req.Path)
	if err != nil {
		return "", err
	}
	if object.Version != req.Version {
		return "", wordpress.ErrConflict
	}
	s.concMu.Lock()
	id, task, err := s.m.pg.CreateSEOPageUpdateTask(ctx, req)
	if task != nil {
		s.m.registerTask(task)
	}
	s.concMu.Unlock()
	if task != nil {
		go s.reconcileConcurrency()
	}
	return id, err
}
