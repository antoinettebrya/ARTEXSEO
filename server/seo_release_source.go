package server

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/Autumn-27/artex/db"
)

func (s *Server) scheduleSEOSourceRecaptures(ctx context.Context) {
	if s.engine.seoHostStage == nil {
		return
	}
	pilot := currentWPReleasePilot()
	if pilot.Site == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	pending, err := s.m.pg.PendingSEOSourceRecaptures(ctx, pilot.Site, pilot.Connection, pilot.ConnectionRevision, pilot.Remote, pilot.Profile)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[seo] could not read WordPress source recaptures: %v", err)
		}
		return
	}
	for _, item := range pending {
		s.concMu.Lock()
		task, err := s.m.pg.CreateSEOSourceRecaptureTask(ctx, item)
		if task != nil {
			s.m.registerTask(task)
		}
		s.concMu.Unlock()
		if task != nil || ctx.Err() != nil || errors.Is(err, db.ErrSEOTaskBusy) || errors.Is(err, db.ErrSEOAutonomousQuota) {
			return
		}
		if err != nil {
			log.Printf("[seo] could not admit WordPress source recapture %s: %v", item.Task, err)
		}
	}
}
