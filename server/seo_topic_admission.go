package server

import (
	"context"
	"errors"
	"time"

	"github.com/Autumn-27/artex/db"
)

func (s *Server) scheduleSEOTopicDiscovery(ctx context.Context) {
	if s.engine.seoPlanProvider == nil {
		return
	}
	query, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	due, err := s.m.pg.DueSEOTopicDiscoverySites(query)
	if err != nil {
		return
	}
	for _, site := range due {
		if _, task, err := s.admitSEOSearchTask(query, site.Site, site.Key, "", "",
			db.SEOSearchTrigger{Automatic: true, TopicDiscovery: true}); err == nil && task != nil {
			go s.reconcileConcurrency()
		}
	}
}

func (s *Server) scheduleSEOTopicAdmissions(ctx context.Context) {
	if s.engine.seoPlanProvider == nil {
		return
	}
	query, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	due, err := s.m.pg.DueSEOTopicAdmissions(query)
	if err != nil {
		return
	}
	for _, candidate := range due {
		_, err := s.admitSEOTopic(query, candidate)
		if err == nil {
			continue
		}
		now := time.Now().UTC()
		reason, delay := "bridge_create_scope_unavailable", 15*time.Minute
		switch {
		case errors.Is(err, db.ErrSEOTaskBusy):
			reason, delay = "site_busy", time.Minute
		case errors.Is(err, db.ErrSEOAutonomousQuota):
			reason, delay = "topic_quota", time.Hour
		case errors.Is(err, db.ErrSEOTopicPath):
			reason = err.Error()
			_ = s.m.pg.DeferSEOTopic(query, candidate, reason, nil)
			continue
		case errors.Is(err, db.ErrSEOTopicEvidence):
			_ = s.m.pg.DeferSEOTopic(query, candidate, err.Error(), nil)
			continue
		case errors.Is(err, db.ErrSEOTopicScope) || errors.Is(err, db.ErrSEOAutonomousPolicy):
			reason, delay = "topic_creation_scope_changed", time.Hour
		}
		next := now.Add(delay)
		_ = s.m.pg.DeferSEOTopic(query, candidate, reason, &next)
	}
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
