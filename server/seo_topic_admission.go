package server

import (
	"context"
	"errors"
	"time"

	"github.com/Autumn-27/artex/db"
)

func (s *Server) startSEOTopicCandidate(ctx context.Context, candidate db.SEOTopicAdmissionRequest) bool {
	_, err := s.admitSEOTopic(ctx, candidate)
	if err == nil {
		return true
	}
	now := time.Now().UTC()
	reason, delay := "bridge_create_scope_unavailable", 15*time.Minute
	switch {
	case errors.Is(err, db.ErrSEOTaskBusy):
		return false
	case errors.Is(err, db.ErrSEOAutonomousQuota):
		reason, delay = "topic_quota", time.Hour
	case errors.Is(err, db.ErrSEOTopicPath), errors.Is(err, db.ErrSEOTopicEvidence):
		_ = s.m.pg.DeferSEOTopic(ctx, candidate, err.Error(), nil)
		return false
	case errors.Is(err, db.ErrSEOTopicScope) || errors.Is(err, db.ErrSEOAutonomousPolicy):
		reason, delay = "topic_creation_scope_changed", time.Hour
	}
	next := now.Add(delay)
	_ = s.m.pg.DeferSEOTopic(ctx, candidate, reason, &next)
	return false
}

func (s *Server) admitSEOTopic(ctx context.Context, req db.SEOTopicAdmissionRequest) (string, error) {
	// The remote read is only advisory. The subsequent SQL transaction and
	// the Bridge's own create fence independently enforce vacancy.
	pilot := currentWPReleasePilot()
	tx, err := s.m.pg.BeginSEOBridge(ctx, req.Site, "")
	if err != nil {
		return "", err
	}
	connection, err := tx.Connection(pilot.Connection)
	tx.Close()
	if err != nil {
		return "", err
	}
	if !pilot.matches(connection) {
		return "", db.ErrSEOReleaseAuthority
	}
	client, identity, err := s.releaseClient(ctx, connection)
	if err != nil {
		return "", err
	}
	if identity.Revision != pilot.Capability || identity.Permalink != req.Permalink || !identity.AllowsCreate(req.Path) {
		return "", db.ErrSEOTopicScope
	}
	occupied, err := client.CreateTargetOccupied(ctx, identity, req.Path)
	if err != nil {
		return "", err
	}
	if occupied {
		return "", db.ErrSEOTopicPath
	}
	s.concMu.Lock()
	id, task, err := s.m.pg.CreateSEOTopicTask(ctx, req)
	if task != nil {
		s.m.registerTask(task)
	}
	s.concMu.Unlock()
	if task != nil {
		go s.reconcileConcurrency()
	}
	return id, err
}
