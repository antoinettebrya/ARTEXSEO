package server

import (
	"context"
	"slices"
	"time"

	"github.com/Autumn-27/artex/db"
)

type seoRoutineCandidate struct {
	site, kind string
	start      func(context.Context) bool
}

func (s *Server) scheduleSEORoutines(ctx context.Context) {
	query, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	var candidates []seoRoutineCandidate
	pages, _ := s.m.pg.DueSEOPageCatalog(query)
	for _, req := range pages {
		candidates = append(candidates, seoRoutineCandidate{req.Site, "catalog", func(ctx context.Context) bool {
			return s.startSEOPageCatalog(ctx, req)
		}})
	}
	templates, _ := s.m.pg.DueSEOTemplateCatalog(query)
	for _, req := range templates {
		candidates = append(candidates, seoRoutineCandidate{req.Site, "template", func(ctx context.Context) bool {
			return s.startSEOPageCatalog(ctx, req)
		}})
	}
	sources, _ := s.m.pg.DueSEOSearchSites(query)
	for _, req := range sources {
		candidates = append(candidates, seoRoutineCandidate{req.Site, "search", func(ctx context.Context) bool {
			return s.startSEOScheduledSearch(ctx, req, false)
		}})
	}
	if s.engine.seoPlanProvider != nil {
		candidates = append(candidates, s.dueSEOTemplateImplementations(query)...)
		topics, _ := s.m.pg.DueSEOTopicAdmissions(query)
		for _, req := range topics {
			candidates = append(candidates, seoRoutineCandidate{req.Site, "topic", func(ctx context.Context) bool {
				return s.startSEOTopicCandidate(ctx, req)
			}})
		}
		research, _ := s.m.pg.DueSEOTopicDiscoverySites(query)
		for _, req := range research {
			candidates = append(candidates, seoRoutineCandidate{req.Site, "discover", func(ctx context.Context) bool {
				return s.startSEOScheduledSearch(ctx, req, true)
			}})
		}
		updates, _ := s.m.pg.DueSEOPageUpdates(query)
		for _, req := range updates {
			candidates = append(candidates, seoRoutineCandidate{req.Site, "update", func(ctx context.Context) bool {
				return s.startSEOPageUpdateCandidate(ctx, req)
			}})
		}
	}
	if len(candidates) == 0 {
		return
	}
	sites := make([]string, 0, len(candidates))
	seen := make(map[string]bool)
	for _, c := range candidates {
		if !seen[c.site] {
			seen[c.site] = true
			sites = append(sites, c.site)
		}
	}
	last, err := s.m.pg.SEORoutineLastRun(query, sites)
	if err != nil {
		return
	}
	slices.SortStableFunc(candidates, func(a, b seoRoutineCandidate) int {
		return last[a.site][a.kind].Compare(last[b.site][b.kind])
	})
	started := make(map[string]bool)
	for _, c := range candidates {
		if !started[c.site] && c.start(query) {
			started[c.site] = true
			go s.reconcileConcurrency()
		}
	}
}

func (s *Server) startSEOPageCatalog(ctx context.Context, req db.SEOPageCatalogRequest) bool {
	s.concMu.Lock()
	defer s.concMu.Unlock()
	task, err := s.m.pg.CreateSEOPageCatalogTask(ctx, req)
	if err != nil || task == nil {
		return false
	}
	s.m.registerTask(task)
	return true
}
