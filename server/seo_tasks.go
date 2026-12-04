package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
)

func (s *Server) enableSEOSharedTasks(provider seoPlanProvider) error {
	if s.m.legacyHistoryOnly {
		if s.engine.seoRegistry == nil {
			return errSEOPlanningRegistry
		}
	} else {
		if err := s.m.pg.MigrateSEOSharedTasks(s.ctx); err != nil {
			return err
		}
	}
	s.engine.seoPlanProvider = provider
	s.engine.seoHealth = s.llmHealth
	s.engine.onSEOTerminal = s.reconcileConcurrency
	s.engine.seoHostStage = s.runSEOHostStage
	return nil
}

func (s *Server) registerSEOSharedTaskRoutes(mux *http.ServeMux, product bool) {
	if !product {
		mux.HandleFunc("POST /api/seo/v1/sites", s.registerSEOSite)
		mux.HandleFunc("GET /api/seo/v1/sites/{site}/tasks/{id}", s.getSEOSharedTask)
	}
	mux.HandleFunc("POST /api/seo/v1/tasks", s.createSEOSharedTask)
	mux.HandleFunc("POST /api/seo/v1/sites/{site}/tasks/{id}/control", s.controlSEOSharedTask)
}

func decodeSEORequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	return decodeSEOJSON(w, r, dst, 16<<10)
}

// A site or policy may contain 512 paths, each up to 256 UTF-8 bytes.
// Allow for JSON escaping while preserving the smaller limit on task inputs.
const seoSiteRequestLimit = 1 << 20

func decodeSEOJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		writeErr(w, http.StatusBadRequest, "invalid SEO request")
		return false
	}
	return true
}

func (s *Server) registerSEOSite(w http.ResponseWriter, r *http.Request) {
	var site db.SEOSite
	if !decodeSEOJSON(w, r, &site, seoSiteRequestLimit) {
		return
	}
	profile, err := s.m.pg.RegisterSEOSite(r.Context(), site)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, profile)
}

func (s *Server) createSEOSharedTask(w http.ResponseWriter, r *http.Request) {
	var request db.SEOTaskRequest
	if !decodeSEORequest(w, r, &request) {
		return
	}
	if request.Kind == db.SEOWorkflowKind && s.requireSEORegistry(w) == nil {
		return
	}
	s.admitSEOSharedTask(w, r, request, "", "", false)
}

func (s *Server) admitSEOSharedTask(w http.ResponseWriter, r *http.Request, request db.SEOTaskRequest, account, session string, workspace bool) {
	w.Header().Set("Cache-Control", "no-store")
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 {
		writeErr(w, http.StatusBadRequest, "provide one Idempotency-Key header")
		return
	}
	s.concMu.Lock()
	var id string
	var shared *db.Task
	var err error
	switch {
	case workspace:
		id, shared, err = s.m.pg.CreateSEOWorkspaceAutonomousTask(r.Context(), request, keys[0])
	case account != "":
		id, shared, err = s.m.pg.CreateSEOAutonomousTask(r.Context(), request, keys[0], account, session)
	default:
		id, shared, err = s.m.pg.CreateSEOSharedTask(r.Context(), request, keys[0])
	}
	if shared != nil {
		s.m.registerTask(shared)
	}
	s.concMu.Unlock()
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	if shared != nil {
		go s.reconcileConcurrency()
	}
	task, err := s.m.pg.GetSEOSharedTask(r.Context(), request.SiteID, id)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, task)
}

func (s *Server) getSEOSharedTask(w http.ResponseWriter, r *http.Request) {
	if s.m.legacyHistoryOnly && s.requireSEORegistry(w) == nil {
		return
	}
	member := seoMemberFrom(r)
	if member.ID != "" {
		if _, err := s.m.pg.SEOConsoleSite(r.Context(), r.PathValue("site"), member.ID); err != nil {
			writeSEOTaskError(w, err)
			return
		}
	}
	task, err := s.readSEOSharedTask(r)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	if s.engine.seoPlanProvider == nil {
		task.ReadOnly = true
	}
	if member.ID != "" {
		var public struct {
			db.SEOTaskDetails
			Plan db.SEOPlanResult `json:"plan_result"`
		}
		_ = json.Unmarshal(task.Record, &public)
		task.Record, _ = json.Marshal(public)
		task.ReadOnly = true
		task.ModelSnapshot, task.DispatchedProfile = nil, nil
		if task.Workflow != nil {
			for i := range task.Workflow.Stages {
				task.Workflow.Stages[i].Model, task.Workflow.Stages[i].Dispatch = nil, nil
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) readSEOSharedTask(r *http.Request) (db.SEOSharedTask, error) {
	return s.m.pg.GetSEOSharedTask(r.Context(), r.PathValue("site"), r.PathValue("id"))
}

func (s *Server) controlSEOSharedTask(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Action   string `json:"action"`
		StageID  string `json:"stage_id,omitempty"`
		Revision int    `json:"workflow_revision,omitempty"`
	}
	if !decodeSEORequest(w, r, &request) {
		return
	}
	review := request.Action == "retry_stage" || request.Action == "replan"
	if !review && request.Action != "pause" && request.Action != "resume" && request.Action != "cancel" {
		writeErr(w, http.StatusBadRequest, "invalid SEO task action")
		return
	}
	task, err := s.readSEOSharedTask(r)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	if task.ReadOnly || task.SharedTaskID == nil {
		writeSEOTaskError(w, db.ErrSEOTaskInactive)
		return
	}
	if review && (task.Kind != db.SEOWorkflowKind || request.Revision < 1 ||
		(request.Action == "retry_stage") != (request.StageID != "")) {
		writeSEOTaskError(w, db.ErrSEOTaskInput)
		return
	}
	shared, ok := s.m.runtimeTask(i64s(*task.SharedTaskID))
	if !ok || shared.Domain != db.TaskDomainSEO {
		writeSEOTaskError(w, db.ErrSEOTaskInactive)
		return
	}
	if review {
		err = s.m.pg.ReviseSEOWorkflow(r.Context(), task.SiteID, task.ID, *task.SharedTaskID, request.Action, request.StageID, request.Revision)
	} else if request.Action == "cancel" {
		err = s.cancelSEOSharedTask(r.Context(), shared, task)
	} else {
		_, err = s.applyTaskControl(shared, request.Action)
		if err != nil {
			log.Printf("[seo] task %s %s: %v", shared.ID, request.Action, err)
			err = db.ErrSEOTaskInactive
		}
	}
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	s.getSEOSharedTask(w, r)
}

func (s *Server) cancelSEOSharedTask(ctx context.Context, shared *Task, task db.SEOSharedTask) error {
	s.concMu.Lock()
	defer s.concMu.Unlock()
	state, err := s.m.pg.CancelSEOSharedTask(ctx, task.SiteID, task.ID)
	if err != nil {
		return err
	}
	s.engine.Pause(shared.ID, agent.Causef("seo_task_cancelled", "SEO task cancelled", "the operator cancelled this SEO task"))
	applySEOTerminalState(shared, state)
	go s.reconcileConcurrency()
	return nil
}

func applySEOTerminalState(t *Task, terminal db.SEOTerminalState) {
	t.updateLifecycle(func(state *taskLifecycleState) {
		state.Status = terminal.Status
		state.CompletedAt = terminal.CompletedAt.Unix()
		state.Paused, state.Queued, state.QueuedAt, state.QueueMode = false, false, 0, ""
	})
}

func writeSEOTaskError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrSEOBridgeDenied):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, db.ErrSEOTaskInput):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, db.ErrSEOTaskNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, db.ErrSEOSiteConflict), errors.Is(err, db.ErrSEOSitePaused),
		errors.Is(err, db.ErrSEOTaskBusy), errors.Is(err, db.ErrSEOTaskReplay), errors.Is(err, db.ErrSEOTaskInactive),
		errors.Is(err, db.ErrSEOAutonomousPolicy), errors.Is(err, db.ErrSEOAutonomousQuota),
		errors.Is(err, db.ErrSEOAutonomousConflict) || errors.Is(err, db.ErrSEOReleaseAuthority), errors.Is(err, db.ErrSEOContentSource):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, db.ErrSEOModelBindingMissing), errors.Is(err, db.ErrSEOModelUnavailable), errors.Is(err, db.ErrSEOModelIndependence):
		writeErr(w, http.StatusServiceUnavailable, err.Error())
	default:
		log.Printf("[seo] shared task database operation: %v", err)
		writeErr(w, http.StatusServiceUnavailable, "SEO task service temporarily unavailable")
	}
}
