package server

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

type seoMountedTheme struct {
	Site    string `json:"site_id"`
	Root    string `json:"store_root"`
	Preview string `json:"preview_executable,omitempty"`
	Socket  string `json:"worker_socket,omitempty"`
	KeyFile string `json:"worker_key_file,omitempty"`
}

func seoMountedThemes() map[string]seoMountedTheme {
	config := os.Getenv("ARTEX_SEO_THEME_SOURCE_CONFIG")
	if config == "" {
		return nil
	}
	f, err := os.Open(config)
	if err != nil {
		return nil
	}
	defer f.Close()
	var configured []seoMountedTheme
	decoder := json.NewDecoder(io.LimitReader(f, 64<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&configured) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return nil
	}
	out := make(map[string]seoMountedTheme, len(configured))
	for _, item := range configured {
		if item.Site == "" || !filepath.IsAbs(item.Root) || item.Preview != "" && !filepath.IsAbs(item.Preview) || (item.Socket != "" || item.KeyFile != "") && (!filepath.IsAbs(item.Socket) || !filepath.IsAbs(item.KeyFile)) || out[item.Site].Root != "" {
			return nil
		}
		out[item.Site] = item
	}
	return out
}

func (s *Server) dueSEOTemplateImplementations(ctx context.Context) []seoRoutineCandidate {
	configured := seoMountedThemes()
	if len(configured) == 0 {
		return nil
	}
	sites := make([]string, 0, len(configured))
	for site := range configured {
		sites = append(sites, site)
	}
	due, err := s.m.pg.DueSEOTemplateImplementation(ctx, sites)
	if err != nil {
		return nil
	}
	var candidates []seoRoutineCandidate
	for _, req := range due {
		candidates = append(candidates, seoRoutineCandidate{req.Policy.Site, "template_implementation", func(ctx context.Context) bool {
			return s.startSEOTemplateImplementation(ctx, req, configured[req.Policy.Site])
		}})
	}
	return candidates
}

func (s *Server) startSEOTemplateImplementation(ctx context.Context, due db.SEOTemplateImplementationDue, config seoMountedTheme) bool {
	p := due.Policy
	implementation := p.Settings.Implementation
	if implementation == nil || implementation.AutoPublish && (config.Preview == "" || config.KeyFile == "" || config.Socket == "") {
		return false
	}
	paths := due.Paths()
	slices.Sort(paths)
	store := themeartifact.Store{Root: config.Root, Policy: themeartifact.Policy{Site: p.Site, Theme: implementation.Theme, Revision: p.Revision, Files: paths}}
	source, err := store.Source(paths)
	if err != nil {
		return false
	}
	task := db.SEOTemplateImplementationRequest{Site: p.Site, Connection: due.Connection, ConnectionRevision: due.ConnectionRevision,
		Goal: "检查已授权模板的页面展示与 SEO 信息，提出可以通过隔离验证的必要改动。", PolicyRevision: p.Revision,
		Evidence: due.Evidence, SourceManifest: source.Manifest, Preview: config.Preview != ""}
	for _, path := range paths {
		body := source.Sources[path]
		if strings.TrimSpace(body) == "" {
			return false
		}
		task.Files = append(task.Files, db.SEOTemplateSourceFile{Path: path, Hash: themeartifact.Digest([]byte(body)), Text: body})
	}
	s.concMu.Lock()
	defer s.concMu.Unlock()
	_, shared, err := s.m.pg.CreateSEOTemplateImplementation(ctx, task, due.IdempotencyKey(source.Version))
	if err != nil || shared == nil {
		return false
	}
	s.m.registerTask(shared)
	return true
}
