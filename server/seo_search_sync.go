package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/searchsync"
	"github.com/Autumn-27/artex/internal/wordpress"
)

type seoSearchClients struct {
	GSC, Market searchsync.HTTPOptions
}

func (s *Server) getSEOSearchSources(w http.ResponseWriter, r *http.Request) {
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	rows, err := tx.SearchSources()
	respondAutonomous(w, tx, http.StatusOK, rows, err)
}

func (s *Server) saveSEOSearchSource(w http.ResponseWriter, r *http.Request) {
	var input db.SEOSearchSourceChange
	if !decodeSEORequest(w, r, &input) {
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	source := r.PathValue("source")
	owner, err := s.wpConfigurationOperator(r, tx)
	if err == nil && source == "gsc" && input.Enabled {
		if searchsync.ValidateGSCProperty(input.Settings.Property, tx.Site.Origin) != nil {
			err = db.ErrSEOTaskInput
		}
	}
	if err == nil {
		err = tx.SaveSearchSource(owner, source, input)
	}
	if err != nil {
		respondAutonomous(w, tx, http.StatusOK, nil, err)
		return
	}
	rows, err := tx.SearchSources()
	respondAutonomous(w, tx, http.StatusOK, rows, err)
}

func (s *Server) createSEOSearchTask(w http.ResponseWriter, r *http.Request) {
	if s.requireSEORegistry(w) == nil {
		return
	}
	if s.engine.seoHostStage == nil {
		writeErr(w, http.StatusServiceUnavailable, "SEO 数据同步调度尚未启用。")
		return
	}
	var trigger db.SEOSearchTrigger
	if !decodeSEORequest(w, r, &trigger) {
		return
	}
	member := seoMemberFrom(r)
	workspace := s.seoWorkspaceAdministrator(r)
	var session string
	if cookie, err := r.Cookie(seoMemberCookie); err == nil {
		session = cookie.Value
	}
	if !seoMemberSameOrigin(r) || !workspace && (member.ID == "" || session == "") {
		writeSEOTaskError(w, db.ErrSEOBridgeDenied)
		return
	}
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 || strings.TrimSpace(keys[0]) != keys[0] {
		writeSEOTaskError(w, db.ErrSEOTaskInput)
		return
	}
	id, task, err := s.admitSEOSearchTask(r.Context(), r.PathValue("site"), keys[0], member.ID, session, trigger, workspace)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	if task != nil {
		go s.reconcileConcurrency()
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
}

func (s *Server) admitSEOSearchTask(ctx context.Context, site, key, account, session string, trigger db.SEOSearchTrigger, workspace bool) (string, *db.Task, error) {
	s.concMu.Lock()
	defer s.concMu.Unlock()
	var id string
	var task *db.Task
	var err error
	if workspace {
		id, task, err = s.m.pg.CreateSEOWorkspaceSearchTask(ctx, site, key, trigger)
	} else {
		id, task, err = s.m.pg.CreateSEOSearchTask(ctx, site, key, account, session, trigger)
	}
	if task != nil {
		s.m.registerTask(task)
	}
	return id, task, err
}

func (s *Server) startSEOScheduledSearch(ctx context.Context, site db.SEOSearchDueSite, topics bool) bool {
	_, task, err := s.admitSEOSearchTask(ctx, site.Site, site.Key, "", "", db.SEOSearchTrigger{Automatic: true, TopicDiscovery: topics}, false)
	return err == nil && task != nil
}

func (s *Server) runSEOSearchStage(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string) (db.SEOWorkflowOutput, error) {
	for {
		progress, err := s.m.pg.PrepareSEOSearchStep(ctx, stage.SharedTaskID, stage.Intent, token, stage.Revision >= db.SEOHostMaxAttempts)
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if progress.Call == nil {
			raw, err := json.Marshal(progress.Evidence)
			return db.SEOWorkflowOutput{Result: raw, Error: progress.Reason, Retry: progress.Waiting}, err
		}
		work := *progress.Call
		callCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		result := s.collectSEOSearch(callCtx, work)
		cancel()
		if err := s.m.pg.FinishSEOSearchCall(ctx, stage.SharedTaskID, stage.Intent, token, work, result); err != nil {
			return db.SEOWorkflowOutput{}, err
		}
	}
}

func searchFailure(err error, details any) db.SEOSearchResult {
	out := db.SEOSearchResult{Status: "failed", Reason: "search_provider_unavailable"}
	var failure *searchsync.ProviderError
	if errors.As(err, &failure) {
		out.Reason, out.Cost = failure.Code, failure.CostMicros
		out.RequestID = failure.TaskID
		if failure.Unknown {
			out.Status = "unknown"
		} else if failure.Retryable {
			out.Status = "waiting"
		}
		details = map[string]any{"status": failure, "partial": details}
	}
	// Partial coverage and protocol status are useful; upstream bodies and
	// credential-bearing transport errors never enter this record.
	out.Version, _ = json.Marshal(details)
	return out
}

func searchResult(status string, data any) db.SEOSearchResult {
	raw, err := json.Marshal(data)
	if err != nil {
		return db.SEOSearchResult{Status: "failed", Reason: "search_archive_invalid"}
	}
	return db.SEOSearchResult{Status: status, Version: raw}
}

func (s *Server) collectSEOSearch(ctx context.Context, work db.SEOSearchCall) db.SEOSearchResult {
	input, c := work.Item, work.Credentials
	switch input.Source {
	case "gsc":
		if input.ScopeReason != "" {
			return db.SEOSearchResult{Status: "failed", Reason: input.ScopeReason}
		}
		if !input.SiteResearch {
			paths, err := searchsync.ScopeGSCPaths(work.Settings.Property, input.Origin, input.Paths)
			if err != nil {
				return searchFailure(err, nil)
			}
			if !slices.Equal(paths, input.Paths) {
				return db.SEOSearchResult{Status: "failed", Reason: "gsc_path_out_of_scope"}
			}
		}
		client, err := searchsync.NewGSC(searchsync.GSCCredentials{
			ClientID: c.ClientID, ClientSecret: c.ClientSecret, RefreshToken: c.RefreshToken,
		}, s.seoSearchClients.GSC)
		if err != nil {
			return searchFailure(err, nil)
		}
		if err := client.VerifyProperty(ctx, work.Settings.Property, input.Origin); err != nil {
			return searchFailure(err, nil)
		}
		result, err := client.Search(ctx, searchsync.GSCRequest{Property: work.Settings.Property,
			Origin: input.Origin, Paths: input.Paths, SiteResearch: input.SiteResearch, StartDate: input.StartDate, EndDate: input.EndDate})
		if err != nil {
			return searchFailure(err, map[string]any{"coverage": result.Coverage})
		}
		if !result.Complete {
			out := searchResult("waiting", result)
			out.Reason = "gsc_window_not_final_or_missing"
			return out
		}
		state := "ready"
		if len(result.URLRows) == 0 && len(result.QueryRows) == 0 {
			state = "empty"
		}
		return searchResult(state, struct {
			searchsync.GSCResult
			Property string `json:"property"`
		}{result, work.Settings.Property})
	case "market":
		client, err := searchsync.NewDataForSEO(searchsync.DataForSEOCredentials{Login: c.Login, Password: c.Password}, s.seoSearchClients.Market)
		if err != nil {
			return searchFailure(err, nil)
		}
		if work.Verify {
			if err := client.Verify(ctx); err != nil {
				return searchFailure(err, nil)
			}
		}
		scope := searchsync.MarketScope{LocationCode: work.Settings.LocationCode,
			LanguageCode: work.Settings.LanguageCode, Device: work.Settings.Device, SearchEngine: "google"}
		var data searchsync.MarketResult
		switch input.Kind {
		case "keyword_metrics":
			data, err = client.KeywordMetrics(ctx, scope, input.Terms)
		case "serp":
			data, err = client.OrganicSERP(ctx, scope, input.Terms[0])
		case "keyword_suggestions":
			data, err = client.KeywordSuggestions(ctx, scope, input.Terms[0])
		default:
			return db.SEOSearchResult{Status: "failed", Reason: "search_archive_invalid"}
		}
		if err != nil {
			return searchFailure(err, data)
		}
		out := searchResult(data.State, data)
		out.RequestID, out.Cost = data.TaskID, data.CostMicros
		return out
	case "pages":
		page, err := wordpress.ProbePublicPage(ctx, input.Origin, input.Paths[0], s.seoWordPressTransport)
		if wpReleaseTemporary(err) || page.Status == http.StatusTooManyRequests || page.Status >= 500 {
			return db.SEOSearchResult{Status: "waiting", Reason: "public_page_unavailable"}
		}
		if err != nil || page.URL != input.Origin+(&url.URL{Path: input.Paths[0]}).EscapedPath() {
			return db.SEOSearchResult{Status: "failed", Reason: "public_page_scope_or_format"}
		}
		if page.Status == http.StatusNotFound || page.Status == http.StatusGone {
			return searchResult("empty", page)
		}
		if page.Status != http.StatusOK {
			return db.SEOSearchResult{Status: "failed", Reason: "public_page_http_rejected"}
		}
		return searchResult("ready", page)
	}
	return db.SEOSearchResult{Status: "failed", Reason: "search_source_not_supported"}
}
