package server

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

type seoRemoteThemeWorker struct {
	Scope    themeartifact.RemoteScope `json:"scope"`
	Endpoint string                    `json:"endpoint"`
	KeyFile  string                    `json:"key_file"`
	TLS      themeartifact.TLSFiles    `json:"tls"`
}

func (worker seoRemoteThemeWorker) valid() bool {
	endpoint, err := url.Parse(worker.Endpoint)
	return err == nil && endpoint.Scheme == "https" && endpoint.Hostname() != "" &&
		(endpoint.Path == "" || endpoint.Path == "/") && endpoint.User == nil &&
		endpoint.RawQuery == "" && endpoint.Fragment == "" && !endpoint.ForceQuery &&
		worker.Scope.Valid() &&
		filepath.IsAbs(worker.KeyFile)
}

func (config seoMountedTheme) remoteScopes() []themeartifact.RemoteScope {
	if len(config.RemoteWorkers) == 0 {
		return nil
	}
	scopes := make([]themeartifact.RemoteScope, 0, len(config.RemoteWorkers))
	for _, worker := range config.RemoteWorkers {
		scopes = append(scopes, worker.Scope)
	}
	slices.SortFunc(scopes, func(a, b themeartifact.RemoteScope) int { return strings.Compare(a.Worker, b.Worker) })
	return scopes
}

func newSEOThemeWorker(config seoMountedTheme, policy themeartifact.Policy,
	scope themeartifact.RemoteScope) (themeartifact.ControlClient, []byte, error) {
	var empty themeartifact.ControlClient
	if scope == (themeartifact.RemoteScope{}) {
		key, err := seoThemeWorkerKey(config.KeyFile)
		if err != nil {
			return empty, nil, err
		}
		client, err := themeartifact.NewControlClient(config.Socket, policy, key)
		return client, key, err
	}
	for _, worker := range config.RemoteWorkers {
		if worker.Scope != scope {
			continue
		}
		key, err := seoThemeWorkerKey(worker.KeyFile)
		if err != nil {
			return empty, nil, err
		}
		tls, err := themeartifact.LoadClientTLS(worker.TLS)
		if err != nil {
			return empty, nil, err
		}
		client, err := themeartifact.NewRemoteControlClient(worker.Endpoint, policy, key, scope, tls)
		return client, key, err
	}
	return empty, nil, themeartifact.ErrIdentity
}

func (s *Server) collectSEOClassicThemeSource(ctx context.Context, config seoMountedTheme, due db.SEOTemplateImplementationDue,
	policy themeartifact.Policy, paths []string) (themeartifact.SourceSnapshot, []themeartifact.RemoteScope, error) {
	store := themeartifact.Store{Root: config.Root, Policy: policy}
	if len(config.RemoteWorkers) == 0 {
		snapshot, err := store.Source(paths)
		return snapshot, nil, err
	}
	var source themeartifact.SourceSnapshot
	scopes := config.remoteScopes()
	tx, err := s.m.pg.BeginSEOBridge(ctx, policy.Site, "")
	if err != nil {
		return source, nil, err
	}
	connection, err := tx.Connection(due.Connection)
	tx.Close()
	if err != nil {
		return source, nil, err
	}
	if connection.ID != due.Connection || connection.Revision != due.ConnectionRevision ||
		connection.Status != "verified" || connection.Remote != scopes[0].Installation {
		return source, nil, db.ErrSEOReleaseAuthority
	}
	client, _, err := newSEOThemeWorker(config, policy, scopes[0])
	if err != nil {
		return source, nil, err
	}
	source, err = client.Source(ctx, paths)
	if err != nil {
		return source, nil, err
	}
	for _, scope := range scopes[1:] {
		peer, _, err := newSEOThemeWorker(config, policy, scope)
		if err != nil {
			return source, nil, err
		}
		info, err := peer.Info(ctx)
		if err != nil {
			return source, nil, err
		}
		if info.CurrentVersion != source.Version {
			return source, nil, themeartifact.ErrConflict
		}
	}
	if err := store.CheckPreviewSource(source.Version); err != nil {
		return source, nil, errors.Join(errSEOThemePreviewMirror, err)
	}
	return source, scopes, nil
}

var errSEOThemePreviewMirror = errors.New("remote_theme_preview_source_missing")

type seoThemeWorkerView struct {
	Installation string `json:"installation_id"`
	Worker       string `json:"worker_id"`
	State        string `json:"state"`
	Contract     string `json:"contract_version,omitempty"`
	Version      string `json:"current_version,omitempty"`
}

func seoThemeWorkerViews(ctx context.Context, policy *db.SEOTemplateDiscoveryPolicy, connection db.SEOBridgeConnection) []seoThemeWorkerView {
	if policy == nil {
		return nil
	}
	config := seoMountedThemes()[policy.Site]
	views := make([]seoThemeWorkerView, 0, len(config.RemoteWorkers))
	var theme string
	if fixed := policy.Settings.Implementation; fixed != nil && fixed.BlockID == "" && fixed.ElementorID == 0 {
		theme = fixed.Theme
	} else if directory := policy.Settings.Directory; directory != nil && len(directory.Themes) == 1 &&
		slices.Contains(directory.Adapters, "classic_theme") {
		theme = directory.Themes[0]
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, scope := range config.remoteScopes() {
		item := seoThemeWorkerView{Installation: scope.Installation, Worker: scope.Worker, State: "configured"}
		if theme != "" {
			item.State = "offline"
			if connection.Status != "verified" || scope.Installation != connection.Remote {
				item.State = "identity_mismatch"
			} else if worker, _, err := newSEOThemeWorker(config, themeartifact.Policy{
				Site: policy.Site, Theme: theme, Revision: policy.Revision,
			}, scope); err == nil {
				if info, err := worker.Info(ctx); err == nil {
					item.State, item.Contract, item.Version = "online", info.Contract, info.CurrentVersion
				}
			}
		}
		views = append(views, item)
	}
	return views
}
