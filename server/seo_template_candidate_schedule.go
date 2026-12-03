package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

type seoMountedTheme struct {
	Site          string                 `json:"site_id"`
	Root          string                 `json:"store_root"`
	Preview       string                 `json:"preview_executable,omitempty"`
	Socket        string                 `json:"worker_socket,omitempty"`
	KeyFile       string                 `json:"worker_key_file,omitempty"`
	RemoteWorkers []seoRemoteThemeWorker `json:"remote_workers,omitempty"`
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
		if item.Site == "" || item.Root != "" && !filepath.IsAbs(item.Root) || item.Preview != "" && !filepath.IsAbs(item.Preview) || (item.Socket != "" || item.KeyFile != "") && (!filepath.IsAbs(item.Socket) || !filepath.IsAbs(item.KeyFile)) || out[item.Site].Site != "" {
			return nil
		}
		if len(item.RemoteWorkers) > 8 || len(item.RemoteWorkers) > 0 && (item.Socket != "" || item.KeyFile != "" || item.Root == "") {
			return nil
		}
		ids := make(map[string]bool, len(item.RemoteWorkers))
		for _, worker := range item.RemoteWorkers {
			if !worker.valid() || ids[worker.Scope.Worker] || worker.Scope.Installation != item.RemoteWorkers[0].Scope.Installation {
				return nil
			}
			ids[worker.Scope.Worker] = true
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

func (s *Server) startSEOTemplateImplementation(ctx context.Context, due db.SEOTemplateImplementationDue, config seoMountedTheme) (started bool) {
	p := due.Policy
	implementation := p.Settings.Implementation
	if implementation == nil {
		return false
	}
	waitReason := "template_source_preflight_unavailable"
	if due.Directory != nil {
		defer func() {
			if !started {
				_ = s.m.pg.DeferSEOTemplateDirectory(ctx, due, waitReason)
			}
		}()
	}
	classic := implementation.BlockID == "" && implementation.ElementorID == 0
	workerAvailable := len(config.RemoteWorkers) == 1 || config.KeyFile != "" && config.Socket != ""
	if classic && config.Root == "" || !classic && config.Preview == "" ||
		implementation.AutoPublish && (config.Preview == "" || classic && !workerAvailable) {
		waitReason = "template_directory_runner_unavailable"
		return false
	}
	task := db.SEOTemplateImplementationRequest{Site: p.Site, Connection: due.Connection, ConnectionRevision: due.ConnectionRevision,
		Goal: "检查已授权模板的页面展示与 SEO 信息，提出可以通过隔离验证的必要改动。", PolicyRevision: p.Revision,
		Evidence: due.Evidence, Preview: config.Preview != ""}
	if due.Directory != nil {
		task.Impact, task.DirectoryBasis = &due.Directory.Impact, due.DirectoryBasis
		task.EnableBatchedEvidence()
		switch due.Directory.Basis {
		case "directory_first_review":
			task.Goal = "按冻结目录首次检查该模板对象。如无必要改动，记录无需修改。"
		case "directory_source_changed":
			task.Goal = "根据冻结目录中已更新的来源或已确认的影响关系复核该对象，仅提出必要改动。"
		default:
			task.Goal = "按站点复查策略检查该模板对象。如无必要改动，记录无需修改。"
		}
	}
	var sourceVersion string
	if implementation.ElementorID > 0 {
		doc, err := s.collectSEONativeElementorSource(ctx, due, implementation.ElementorID)
		if err != nil {
			return false
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			return false
		}
		task.Elementor = &doc
		const path = "document.json"
		task.Files = []db.SEOTemplateSourceFile{{Path: path, Hash: wordpress.Hash(raw), Text: string(raw)}}
		task.SourceManifest = []themeartifact.File{{Path: path, Hash: wordpress.Hash(raw)}}
		sourceVersion = doc.SourceHash
	} else if implementation.BlockID != "" {
		source, err := s.collectSEONativeBlockSource(ctx, due, implementation.BlockID)
		if err != nil || strings.TrimSpace(source.Value) == "" {
			return false
		}
		task.Block = &source
		const path = "template.html"
		task.Files = []db.SEOTemplateSourceFile{{Path: path, Hash: source.RawHash, Text: source.Value}}
		task.SourceManifest = []themeartifact.File{{Path: path, Hash: source.RawHash}}
		sourceVersion = source.Version
	} else {
		paths := due.Paths()
		slices.Sort(paths)
		policy := themeartifact.Policy{Site: p.Site, Theme: implementation.Theme, Revision: p.Revision, Routes: implementation.Routes, Files: paths}
		source, workers, err := s.collectSEOClassicThemeSource(ctx, config, due, policy, paths)
		if err != nil {
			if errors.Is(err, errSEOThemePreviewMirror) {
				waitReason = errSEOThemePreviewMirror.Error()
			}
			return false
		}
		task.Workers = workers
		sourceVersion, task.SourceManifest = source.Version, source.Manifest
		for _, path := range paths {
			body := source.Sources[path]
			if strings.TrimSpace(body) == "" {
				return false
			}
			task.Files = append(task.Files, db.SEOTemplateSourceFile{Path: path, Hash: themeartifact.Digest([]byte(body)), Text: body})
		}
	}

	s.concMu.Lock()
	defer s.concMu.Unlock()
	_, shared, err := s.m.pg.CreateSEOTemplateImplementation(ctx, task, due.IdempotencyKey(sourceVersion))
	if err != nil || shared == nil {
		waitReason = "template_directory_admission_waiting"
		return false
	}
	s.m.registerTask(shared)
	return true
}

func (s *Server) readSEONativeTemplateSource(ctx context.Context, due db.SEOTemplateImplementationDue) (wordpress.Connector, wordpress.ReleaseIdentity, *wordpress.TemplateEvidence, error) {
	var empty wordpress.Connector
	var none wordpress.ReleaseIdentity
	p := due.Policy
	tx, err := s.m.pg.BeginSEOBridge(ctx, p.Site, "")
	if err != nil {
		return empty, none, nil, err
	}
	connection, err := tx.Connection("")
	tx.Close()
	if err != nil {
		return empty, none, nil, err
	}
	if connection.ID != due.Connection || connection.Revision != due.ConnectionRevision || connection.Status != "verified" {
		return empty, none, nil, db.ErrSEOReleaseAuthority
	}
	route := p.Settings.Implementation.Routes[0]
	var raw []byte
	err = s.m.pg.QueryRowContext(ctx, `SELECT record FROM seo.template_source_versions
WHERE (site_id,id,connection_id,route)=($1,$2,$3,$4) AND status='resolved'`,
		p.Site, due.Evidence[route], connection.ID, route).Scan(&raw)
	if err != nil {
		return empty, none, nil, err
	}
	var observation db.SEOTemplateObservation
	if json.Unmarshal(raw, &observation) != nil || observation.Evidence == nil {
		return empty, none, nil, db.ErrSEOTaskInput
	}
	client, identity, err := s.releaseClient(ctx, connection)
	return client, identity, observation.Evidence, err
}

func (s *Server) collectSEONativeBlockSource(ctx context.Context, due db.SEOTemplateImplementationDue, blockID string) (wordpress.BlockTemplateSource, error) {
	var empty wordpress.BlockTemplateSource
	client, identity, evidence, err := s.readSEONativeTemplateSource(ctx, due)
	if err != nil {
		return empty, err
	}
	var kind string
	if due.Directory != nil {
		kind = due.Directory.Kind
	}
	source, ok := db.FindSEOTemplateBlock(*evidence, blockID, kind)
	if !ok {
		return empty, db.ErrSEOReleaseAuthority
	}
	return client.ReadBlockTemplateSource(ctx, identity, source)
}

func (s *Server) collectSEONativeElementorSource(ctx context.Context, due db.SEOTemplateImplementationDue, objectID int64) (wordpress.ElementorDocument, error) {
	var empty wordpress.ElementorDocument
	client, identity, evidence, err := s.readSEONativeTemplateSource(ctx, due)
	if err != nil {
		return empty, err
	}
	if evidence.ObjectID != objectID || evidence.Builder == nil || evidence.Builder.Type != "elementor" ||
		evidence.ObjectType != "post" && evidence.ObjectType != "page" {
		return empty, db.ErrSEOReleaseAuthority
	}
	doc, err := client.ReadElementorDocument(ctx, identity, wordpress.ElementorDeploymentTarget{ObjectID: objectID,
		ObjectType: evidence.ObjectType, DocumentType: "wp-" + evidence.ObjectType, Path: evidence.Path})
	if err != nil || due.Directory == nil {
		return doc, err
	}
	current, err := client.DiscoverActiveTemplate(ctx, identity, evidence.Path)
	if err != nil || current.Digest != evidence.Digest {
		return empty, db.ErrSEOReleaseAuthority
	}
	return doc, nil
}
