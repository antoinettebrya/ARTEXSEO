package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func (s *Server) scheduleSEOReleaseMonitoring(ctx context.Context) {
	if s.engine.seoHostStage == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	pending, err := s.m.pg.PendingReleaseMonitoring(ctx)
	if err != nil {
		return
	}
	for _, item := range pending {
		if (item.Replan || item.Revision > 1) && currentWPReleasePilot().Site != item.Site {
			_ = s.m.pg.RecordReleaseMonitorAdmission(ctx, item, "wrt30_blocked", 0, nil)
			continue
		}
		s.concMu.Lock()
		task, err := s.m.pg.CreateReleaseMonitorTask(ctx, item)
		if task != nil {
			s.m.registerTask(task)
		}
		s.concMu.Unlock()
		if err != nil && !errors.Is(err, db.ErrSEOReleaseMonitorNotDue) && ctx.Err() == nil {
			reason, delay, reset := monitorAdmissionRetry(err)
			if err := s.m.pg.RecordReleaseMonitorAdmission(ctx, item, reason, delay, reset); err != nil && ctx.Err() == nil {
				log.Printf("[seo] could not record release monitoring admission for site %s: %v", item.Site, err)
			}
		}
	}
}

func monitorAdmissionRetry(err error) (string, time.Duration, *time.Time) {
	var quota *db.SEOProposalQuotaError
	switch {
	case errors.As(err, &quota):
		return "daily_quota", 0, &quota.ResetAt
	case errors.Is(err, db.ErrSEOTaskBusy), errors.Is(err, db.ErrSEOSitePaused):
		return "site_unavailable", 30 * time.Second, nil
	case errors.Is(err, db.ErrSEOReleaseAuthority), errors.Is(err, db.ErrSEOTaskInput), errors.Is(err, db.ErrSEOTaskNotFound),
		errors.Is(err, db.ErrSEOAutonomousPolicy):
		return "authority_changed", 0, nil
	case errors.Is(err, db.ErrSEOModelUnavailable), errors.Is(err, db.ErrSEOModelIndependence):
		return "monitor_followup_unavailable", 5 * time.Minute, nil
	default:
		return "monitor_admission_unavailable", time.Minute, nil
	}
}

func (s *Server) runSEOReleaseMonitor(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string) (db.SEOWorkflowOutput, error) {
	schedule, err := s.m.pg.LoadSEOReleaseMonitor(ctx, stage.SiteID, stage.TaskID)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	tx, err := s.m.pg.BeginSEOMonitor(ctx, stage.SharedTaskID, stage.Intent, token)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	defer tx.Close()
	prior, err := tx.ReleaseMonitorObservation(schedule)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	if prior != nil {
		raw, err := json.Marshal(prior)
		return db.SEOWorkflowOutput{Result: raw}, err
	}
	record := db.SEOReleaseMonitor{SEOReleaseMonitorSchedule: schedule, Status: "authority_changed", IndexStatus: "unknown", At: time.Now().UTC()}
	op, err := tx.ReleaseOperation(schedule.Operation)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	var original *db.SEOOriginalContent
	if op != nil && op.Summary.Status == "verified" && op.Summary.Receipt != nil && op.Summary.Observed != nil &&
		tx.Site.Status == "active" && (slices.Contains(tx.Site.Paths, schedule.Path) ||
		op.Command.Grant.Admission != "" && op.Command.Path == schedule.Path) {
		original, err = s.collectSEOReleaseMonitor(ctx, tx, stage, op, &record)
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
	}
	retry := monitorNeedsRetry(record.Status)
	if retry && stage.Revision < db.SEOHostMaxAttempts {
		raw, err := json.Marshal(record)
		return db.SEOWorkflowOutput{Result: raw, Error: record.Status, Retry: true}, err
	}
	if err := tx.RecordSEOReleaseMonitor(record, original); err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	if err := tx.Commit(); err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	raw, err := json.Marshal(record)
	if retry {
		return db.SEOWorkflowOutput{Result: raw, Error: "monitor_recovery_exhausted"}, err
	}
	return db.SEOWorkflowOutput{Result: raw}, err
}

func monitorNeedsRetry(status string) bool {
	switch status {
	case "connection_unavailable", "readback_unavailable", "public_page_unavailable", "public_body_stale", "public_body_unknown":
		return true
	}
	return false
}

func (s *Server) collectSEOReleaseMonitor(ctx context.Context, tx *db.SEOBridgeTx, stage db.SEOClaimedWorkflowStage,
	op *db.SEOReleaseExecution, record *db.SEOReleaseMonitor) (*db.SEOOriginalContent, error) {
	latest, err := tx.LatestReleaseOperation(op)
	if err != nil {
		return nil, err
	}
	if !latest {
		record.Status = "superseded"
		return nil, nil
	}
	g := op.Command.Grant
	connection, err := tx.Connection("")
	if err != nil && !errors.Is(err, db.ErrSEOTaskNotFound) {
		return nil, err
	}
	if err != nil || connection.ID != g.Connection || connection.Remote != g.Remote ||
		connection.Origin != tx.Site.Origin || connection.Status != "verified" {
		record.Status = "connection_changed"
		return nil, nil
	}
	client, id, err := s.releaseClient(ctx, connection)
	if err != nil {
		record.Status = "connection_changed"
		if wpReleaseTemporary(err) {
			record.Status = "connection_unavailable"
		}
		return nil, nil
	}
	object, wpErr := wpReadReleaseCommandObject(ctx, client, id, op.Summary.Receipt.ObjectID, op.Command)
	if wpErr != nil {
		record.Status = "drift"
		if wpReleaseTemporary(wpErr) {
			record.Status = "readback_unavailable"
		}
		return nil, nil
	}
	// Public sampling uses the same restricted HTTPS transport without WordPress credentials.
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	public, pageErr := client.ProbeReleasedPage(probeCtx, record.Path, true)
	cancel()
	verifyReleasedCommandBody(&public, op.Command, object.Fields.Content)
	record.Public = &public
	record.At = time.Now().UTC()
	record.WordPress = &db.SEOReleaseObservation{URL: object.URL, Version: object.Version, Status: object.Fields.Status,
		Hash: object.Fields.Hash(), Modified: object.Modified, At: record.At}
	if object.Version != op.Summary.Receipt.Version || object.Fields.Hash() != op.Summary.Receipt.After ||
		object.RevisionID != op.Summary.Receipt.RevisionID {
		record.Status = "drift"
		return nil, nil
	}
	target := tx.Site.Origin + record.Path
	if wpReleaseTemporary(pageErr) || public.Status >= 500 || public.Status == 429 {
		record.Status = "public_page_unavailable"
		return nil, nil
	}
	if pageErr != nil || public.Status != 200 || public.URL != target || public.NoIndex || public.BodyStatus == "empty" ||
		public.Title == "" || public.Canonical != "" && public.Canonical != target {
		record.Status = "page_issue"
		return nil, nil
	}
	if public.BodyStatus != "matched" {
		record.Status = "public_body_" + public.BodyStatus
		return nil, nil
	}
	if op.Command.Contract == wordpress.SEOPublishContract && !public.VerifyReleaseSEO(op.Command) {
		record.Status = "public_seo_mismatch"
		return nil, nil
	}
	record.Status = "observed"
	record.DataStatus = "data_not_ready"
	scope := db.SEOTaskScope{Origin: tx.Site.Origin, Paths: []string{record.Path}}
	pg := s.m.pg
	record.Sources = map[string]json.RawMessage{}
	frozen, err := pg.FrozenSEOSearchEvidence(ctx, stage.SiteID, stage.TaskID)
	if err != nil {
		return nil, err
	}
	windows := db.FrozenSearchWindows(frozen, target)
	expected := 0
	for _, item := range frozen {
		if item.Source == "gsc" {
			expected++
		}
	}
	if expected == 0 {
		windows, _ = pg.ReleaseSearchWindows(ctx, tx.Site.ID, target, op.Summary.Observed.At, record.At)
	}
	if evidence := windows; len(evidence) > 0 {
		record.Sources["search_console_windows"], _ = json.Marshal(evidence)
		fresh := expected == 0 || len(evidence) == expected
		if record.Revision > 1 {
			previous := record.SEOReleaseMonitorSchedule
			previous.Revision--
			prior, err := tx.ReleaseMonitorObservation(previous)
			if err != nil {
				return nil, err
			}
			fresh = fresh && prior != nil && (prior.DataStatus == "data_not_ready" ||
				slices.ContainsFunc(evidence, func(w db.SEOReleaseSearchWindow) bool { return w.Captured.After(prior.At) }))
		}
		if fresh {
			record.DataStatus = "available"
			record.ReplanReady = record.Hours >= 168 && public.Canonical == target && sustainedSEODecline(evidence)
		}
	}
	if len(frozen) > 0 {
		record.Sources["frozen_search_evidence"], _ = json.Marshal(db.SummarizeSEOSearchEvidence(frozen, scope, 7000))
	} else {
		if evidence, err := pg.SEOWorkflowSearchConsole(ctx, tx.Site.ID, scope, record.At); err == nil {
			record.Sources["search_console_queries"] = evidence
		}
		if evidence, err := pg.SEOWorkflowSERP(ctx, tx.Site.ID, stage.SiteProfileVersion, scope, record.At); err == nil {
			record.Sources["dataforseo_serp"] = evidence
		}
		if evidence, err := pg.SEOWorkflowKeywordMetrics(ctx, tx.Site.ID, stage.SiteProfileVersion, scope, record.At); err == nil {
			record.Sources["dataforseo_keywords"] = evidence
		}
	}
	if evidence, err := pg.SEOWorkflowLinks(ctx, tx.Site.ID, scope, record.At); err == nil {
		record.Sources["captured_internal_links"] = evidence
	}
	// Use the existing registration and permission checks for bounded read-only MCP evidence.
	if s.engine.seoRegistry != nil {
		if agent, _, err := s.engine.seoRegistry.workflowAgent(ctx, db.SEOTechnicalRole); err == nil {
			if m, err := pg.SEOMCP(ctx, tx.Site.ID, seoMCPSummaryTool, false); err == nil && m != nil && m.Enabled && m.Approved {
				if visible, err := pg.SEOMCPVisible(ctx, agent.ID, m.ID, seoMCPToolName(m.Name)); err == nil && visible {
					mcpCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
					if data, err := s.engine.seoRegistry.readMCPSummary(mcpCtx, m, stage.SEOTaskStage); err == nil {
						record.Sources["mcp_page_summary"], _ = json.Marshal(map[string]any{"observed_at": time.Now().UTC(),
							"connection_revision": m.Revision, "data": data})
					}
					cancel()
				}
			}
		}
	}
	original := wpReleaseCapturedSource(object.Fields)
	if op.Command.Managed() {
		original = wpManagedCapturedSource(object.Fields)
	}
	policy, err := tx.ReleasePolicy()
	if err != nil {
		return nil, err
	}
	record.ReplanReady = record.ReplanReady && original != nil && policy != nil && policy.Enabled && policy.Replan &&
		policy.ID == g.Policy && op.Summary.Grant.Revoked == nil && g.Action != wordpress.RestoreRelease
	return original, nil
}

func sustainedSEODecline(windows []db.SEOReleaseSearchWindow) bool {
	if len(windows) < 2 {
		return false
	}
	recent := windows[0]
	recentStart, err := time.Parse(time.DateOnly, recent.From)
	if err != nil {
		return false
	}
	recentEnd, err := time.Parse(time.DateOnly, recent.Through)
	if err != nil || recentEnd.Sub(recentStart) < 6*24*time.Hour {
		return false
	}
	for _, prior := range windows[1:] {
		start, firstErr := time.Parse(time.DateOnly, prior.From)
		end, lastErr := time.Parse(time.DateOnly, prior.Through)
		if firstErr != nil || lastErr != nil || prior.Property != recent.Property ||
			end.Sub(start) != recentEnd.Sub(recentStart) || !end.Before(recentStart) ||
			recentStart.Sub(end) > 7*24*time.Hour {
			continue
		}
		return prior.Impressions >= 200 && prior.Clicks >= 20 &&
			float64(recent.Impressions) <= float64(prior.Impressions)*0.7 &&
			float64(recent.Clicks) <= float64(prior.Clicks)*0.7
	}
	return false
}

func (s *Server) checkSEOReleaseRollback(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string,
	op *db.SEOReleaseExecution) (bool, error) {
	tx, err := s.m.pg.BeginSEORelease(ctx, stage.SharedTaskID, stage.Intent, token)
	if err != nil {
		return false, err
	}
	defer tx.Close()
	restore, err := tx.TaskRelease(wordpress.RestoreRelease)
	if err != nil || restore != nil {
		return restore != nil, err
	}
	c, err := tx.Connection("")
	if errors.Is(err, db.ErrSEOTaskNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if op.Summary.Observed == nil || time.Since(op.Summary.Observed.At) > time.Minute {
		return false, nil
	}
	if !currentWPReleasePilot().matches(c) || c.ID != op.Command.Grant.Connection || c.Revision != op.Command.Grant.ConnectionRevision {
		return false, nil
	}
	client, err := s.wpConnector(c)
	if err != nil {
		return false, nil
	}
	var mismatchedHead *wordpress.SEOHead
	if op.Command.Contract == wordpress.SEOPublishContract {
		persistent, err := tx.StableSEOPublicMismatch(stage, op.Summary)
		if err != nil {
			return false, err
		}
		if persistent {
			mismatchedHead = op.Summary.Public.SEOHead
		}
	}
	for range 2 {
		page, err := client.ProbeReleasedPage(ctx, op.Command.Path, false)
		verifyReleasedCommandBody(&page, op.Command, op.Command.Fields.Content)
		if err != nil || page.Status != 200 || page.URL != c.Origin+op.Command.Path {
			return false, nil
		}
		if mismatchedHead != nil {
			if page.BodyStatus != "matched" || page.VerifyReleaseSEO(op.Command) || page.ObserveSEOHead() != *mismatchedHead {
				return false, nil
			}
		} else if page.BodyStatus != "empty" {
			return false, nil
		}
	}
	return true, nil
}
