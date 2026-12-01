package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

const wpLeaseDuration = 14 * time.Second

type wpPilotPolicy struct{ db.SEOBridgePilot }

func (s *Server) wpPilot() wpPilotPolicy {
	var p wpPilotPolicy
	if os.Getenv("ARTEX_SEO_WORDPRESS_WRITE_PILOT") != "1" {
		return p
	}
	f, err := os.Open(os.Getenv("ARTEX_SEO_WORDPRESS_PILOT_FILE"))
	if err != nil {
		return p
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 8192))
	dec.DisallowUnknownFields()
	if dec.Decode(&p.SEOBridgePilot) != nil || dec.Decode(new(json.RawMessage)) != io.EOF ||
		p.Site == "" || !wordpress.ValidID(p.Connection) || !wordpress.ValidID(p.Remote) || !wordpress.ValidHash(p.ProfileHash) ||
		p.MaxActions < 1 || p.MaxActions > 6 || p.MaxDaily < p.MaxActions || p.MaxDaily > 30 ||
		len(p.Actions) == 0 || !slices.Equal(p.Statuses, []string{"draft"}) {
		return wpPilotPolicy{}
	}
	for i, action := range p.Actions {
		if !slices.Contains([]string{"create_body_draft", "update_title", "update_body_blocks", "update_image_alt", "add_internal_links"}, action) || slices.Contains(p.Actions[:i], action) {
			return wpPilotPolicy{}
		}
	}
	return p
}

func (p wpPilotPolicy) matches(c db.SEOBridgeConnection) bool {
	return p.Site == c.Site && p.Site != "" && p.Remote == c.Remote && p.Connection == c.ID &&
		p.ProfileHash == c.ProfileHash && c.Status == "verified" && c.Version2
}

func (p wpPilotPolicy) authorizes(c db.SEOBridgeConnection, plan db.SEOBridgePlan) bool {
	if !p.matches(c) || len(plan.Command.Actions) < 1 || len(plan.Command.Actions) > p.MaxActions {
		return false
	}
	for _, a := range plan.Command.Actions {
		if !slices.Contains(p.Actions, a.Type) {
			return false
		}
	}
	return true
}

type wpExecuteRequest struct {
	Version int    `json:"expected_version"`
	Hash    string `json:"plan_hash,omitempty"`
}

type wpPreflightAction struct {
	ID     string `json:"action_id"`
	Type   string `json:"action_type"`
	Kind   string `json:"remote_object_type"`
	Object int64  `json:"remote_object_id"`
	Before string `json:"expected_before_hash"`
	After  string `json:"approved_after_hash"`
}

func (s *Server) prepareWP(ctx context.Context, tx *db.SEOBridgeTx, member db.SEOBridgeMember, id string, version int) (db.SEOBridgeConnection, db.SEOBridgePlan, error) {
	var c db.SEOBridgeConnection
	var plan db.SEOBridgePlan
	a, err := tx.Approval(id)
	if err == nil {
		err = tx.AuthorizeApproval(&a, version, true)
	}
	if err == nil {
		c, err = tx.Connection("")
	}
	if err != nil {
		return c, plan, err
	}
	if !c.Version2 || c.Status != "verified" {
		return c, plan, db.ErrSEOBridgeState
	}
	wc, err := s.wpConnector(c)
	if err == nil {
		plan, err = wpBindPlan(ctx, tx, c, wc, a)
	}
	plan.MemberRevision = member.Revision
	plan.PolicyHash = wordpress.Digest(s.wpPilot().SEOBridgePilot)
	return c, plan, err
}

func (s *Server) wpPreflight(w http.ResponseWriter, r *http.Request) {
	var in wpExecuteRequest
	if !decodeSEORequest(w, r, &in) {
		return
	}
	id := r.PathValue("approval")
	if !wordpress.ValidID(id) || in.Version < 2 || in.Hash != "" {
		wpError(w, wordpress.ErrInvalid)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	member, err := wpOperator(r, tx)
	if err != nil {
		wpError(w, err)
		return
	}
	c, plan, err := s.prepareWP(r.Context(), tx, member, id, in.Version)
	if err != nil {
		wpError(w, err)
		return
	}
	actions := make([]wpPreflightAction, 0, len(plan.Command.Actions))
	for _, action := range plan.Command.Actions {
		actions = append(actions, wpPreflightAction{action.ActionID, action.Type, action.Kind, action.ObjectID, action.BeforeHash, action.AfterHash})
	}
	wpRespond(w, tx, http.StatusOK, map[string]any{"plan_hash": wordpress.Digest(plan), "task_id": plan.Task, "source_path": plan.Path,
		"actions": actions, "can_execute": s.wpPilot().authorizes(c, plan)}, nil)
}

func wpNewExecution(id string, version int, c db.SEOBridgeConnection, op db.SEOBridgeMember, plan db.SEOBridgePlan, parent string) db.SEOBridgeExecution {
	execution := uuid.NewString()
	operation := "apply"
	if parent != "" {
		operation = "restore"
	}
	for i := range plan.Command.Actions {
		a := &plan.Command.Actions[i]
		a.ExecutionID = execution
		a.Key = wordpress.Digest([]string{plan.Command.Contract, execution, a.ActionID})
	}
	return db.SEOBridgeExecution{ID: execution, ApprovalID: id, ApprovalVersion: version, Operator: op.ID,
		Connection: c.ID, Remote: c.Remote, ConnectionRevision: c.Revision, Path: plan.Path, Operation: operation, Parent: parent, Plan: plan}
}

func (s *Server) wpExecute(w http.ResponseWriter, r *http.Request) {
	var in wpExecuteRequest
	if !decodeSEORequest(w, r, &in) {
		return
	}
	id, key := r.PathValue("approval"), wpKey(r)
	if !wordpress.ValidID(id) || in.Version < 2 || !wordpress.ValidHash(in.Hash) || key == "" {
		wpError(w, wordpress.ErrInvalid)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	op, err := wpOperator(r, tx)
	if err != nil {
		wpError(w, err)
		return
	}
	hash := wordpress.Digest([]any{wordpress.Contract, "apply", id, op.ID, in})
	job, err := tx.ReplayExecution(key, hash)
	if errors.Is(err, db.ErrSEOTaskNotFound) {
		p := s.wpPilot()
		if p.Site != tx.Site.ID {
			wpError(w, db.ErrSEOBridgeDenied)
			return
		}
		c, plan, err := s.prepareWP(r.Context(), tx, op, id, in.Version)
		if err != nil {
			wpError(w, err)
			return
		}
		if in.Hash != wordpress.Digest(plan) {
			wpError(w, db.ErrSEOBridgeState)
			return
		}
		if !p.authorizes(c, plan) {
			wpError(w, db.ErrSEOBridgeDenied)
			return
		}
		if err := tx.Pilot(p.SEOBridgePilot, len(plan.Command.Actions)); err != nil {
			wpError(w, err)
			return
		}
		job = wpNewExecution(id, in.Version, c, op, plan, "")
		if err := tx.ClaimExecution(&job, key, hash); err != nil {
			wpError(w, err)
			return
		}
	} else if err != nil {
		wpError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		wpError(w, err)
		return
	}
	s.wpRunClaim(w, r, job)
}

func (s *Server) wpRunClaim(w http.ResponseWriter, r *http.Request, job db.SEOBridgeExecution) {
	if job.Status == "claimed" {
		job, err := s.wpRun(r, job.ID)
		if err != nil {
			wpError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, job)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func wpFinish(tx *db.SEOBridgeTx, e *db.SEOBridgeExecution, status, reason string) error {
	return tx.FinishExecution(e, status, db.SEOBridgeResult{Reason: reason})
}

func (s *Server) wpAuthority(r *http.Request, tx *db.SEOBridgeTx, job db.SEOBridgeExecution) (db.SEOBridgeConnection, db.SEOBridgeApproval, error) {
	var c db.SEOBridgeConnection
	var a db.SEOBridgeApproval
	op, err := wpOperator(r, tx)
	if err != nil {
		return c, a, err
	}
	if op.ID != job.Operator || op.Revision != job.Plan.MemberRevision || len(job.Plan.Command.Actions) == 0 {
		return c, a, db.ErrSEOBridgeDenied
	}
	a, err = tx.Approval(job.ApprovalID)
	if err == nil {
		err = tx.AuthorizeApproval(&a, job.ApprovalVersion, true)
	}
	if err == nil {
		c, err = tx.Connection("")
	}
	if err != nil {
		return c, a, err
	}
	p := s.wpPilot()
	if !p.authorizes(c, job.Plan) || wordpress.Digest(p.SEOBridgePilot) != job.Plan.PolicyHash || c.ProfileHash != job.Plan.ProfileHash ||
		c.ID != job.Connection || c.Revision != job.ConnectionRevision || c.Remote != job.Remote || a.Task != job.Plan.Task {
		return c, a, db.ErrSEOBridgeState
	}
	return c, a, tx.Pilot(p.SEOBridgePilot, 0)
}

func wpAuthorityBlocked(err error) bool {
	return errors.Is(err, db.ErrSEOBridgeState) || errors.Is(err, db.ErrSEOBridgeDenied) || errors.Is(err, db.ErrSEOTaskNotFound)
}

// wpRun takes the domain lease in the existing CMS ledger. A dispatching
// execution is never admitted again, including after process loss.
func (s *Server) wpRun(r *http.Request, id string) (db.SEOBridgeExecution, error) {
	tx, err := s.m.pg.BeginSEOBridge(r.Context(), r.PathValue("site"), seoMemberFrom(r).ID)
	if err != nil {
		return db.SEOBridgeExecution{}, err
	}
	defer tx.Close()
	job, err := tx.Execution(id)
	if err != nil || job.Status != "claimed" {
		return job, err
	}
	if _, _, err := s.wpAuthority(r, tx, job); err != nil {
		if !wpAuthorityBlocked(err) {
			return job, err
		}
		if err := wpFinish(tx, &job, "blocked", "authority_changed"); err != nil {
			return job, err
		}
		return job, tx.Commit()
	}
	now, err := tx.Clock()
	if err != nil {
		return job, err
	}
	lease := now.Add(wpLeaseDuration)
	if err := tx.AdvanceExecution(&job, "dispatching", "lease_claimed", job.Fence+1, &lease); err != nil {
		return job, err
	}
	if err := tx.Commit(); err != nil {
		return job, err
	}
	return s.wpDispatch(r, job)
}

func (s *Server) wpDispatch(r *http.Request, lease db.SEOBridgeExecution) (db.SEOBridgeExecution, error) {
	tx, err := s.m.pg.BeginSEOBridge(r.Context(), r.PathValue("site"), seoMemberFrom(r).ID)
	if err != nil {
		return lease, err
	}
	defer tx.Close()
	job, err := tx.Execution(lease.ID)
	if err != nil {
		return job, err
	}
	if job.Status != "dispatching" || job.Version != lease.Version || job.Fence != lease.Fence || job.Lease == nil {
		return job, db.ErrSEOBridgeState
	}
	// A second caller holding the same lease version cannot issue another POST.
	if recorded, err := tx.HasDispatch(job); err != nil || recorded {
		if err == nil {
			err = db.ErrSEOBridgeState
		}
		return job, err
	}
	now, err := tx.Clock()
	if err != nil {
		return job, err
	}
	if !job.Lease.After(now) {
		return job, db.ErrSEOBridgeState
	}
	c, a, err := s.wpAuthority(r, tx, job)
	if err != nil {
		if !wpAuthorityBlocked(err) {
			return job, err
		}
		if err := wpFinish(tx, &job, "blocked", "authority_changed"); err != nil {
			return job, err
		}
		return job, tx.Commit()
	}
	client, err := s.wpConnector(c)
	if err == nil {
		err = client.HealthCheck(r.Context(), c.Profile.Identity)
	}
	if err != nil {
		if err := wpFinish(tx, &job, "blocked", "connection_unavailable"); err != nil {
			return job, err
		}
		return job, tx.Commit()
	}
	now, err = tx.Clock()
	if err != nil {
		return job, err
	}
	deadline := minTime(now.Add(7*time.Second), *job.Lease, a.Expires)
	if !deadline.After(now.Add(time.Second)) {
		return job, db.ErrSEOBridgeState
	}
	sendContext, cancel := context.WithDeadline(r.Context(), deadline)
	status, _ := client.Send(sendContext, job.Plan.Command, job.Fence, now, deadline)
	cancel()
	if err := tx.RecordDispatch(job, now, status); err != nil {
		return job, err
	}
	if err := tx.Commit(); err != nil {
		return job, err
	}
	// Readback uses a new transaction and two fresh HTTPS GETs.
	return s.wpRecheck(r, job.ID, job.Version, true)
}

func minTime(a time.Time, others ...time.Time) time.Time {
	for _, v := range others {
		if v.Before(a) {
			a = v
		}
	}
	return a
}

func (s *Server) wpExecutionDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("execution")
	if !wordpress.ValidID(id) {
		wpError(w, wordpress.ErrInvalid)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	job, err := tx.Execution(id)
	if err != nil {
		wpError(w, err)
		return
	}
	out, err := tx.ExecutionDetail(job)
	wpRespond(w, tx, http.StatusOK, out, err)
}

func wpOpenExecution(w http.ResponseWriter, r *http.Request) (string, wpExecuteRequest, bool) {
	var in wpExecuteRequest
	if !decodeSEORequest(w, r, &in) {
		return "", in, false
	}
	id := r.PathValue("execution")
	if !wordpress.ValidID(id) || in.Version < 1 || in.Hash != "" {
		wpError(w, wordpress.ErrInvalid)
		return "", in, false
	}
	return id, in, true
}

func (s *Server) wpCancel(w http.ResponseWriter, r *http.Request) {
	id, in, ok := wpOpenExecution(w, r)
	if !ok {
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	if _, err := wpOperator(r, tx); err != nil {
		wpError(w, err)
		return
	}
	job, err := tx.Execution(id)
	if err == nil && (job.Status != "claimed" || job.Version != in.Version) {
		err = db.ErrSEOBridgeState
	}
	if err == nil {
		err = wpFinish(tx, &job, "blocked", "operator_cancelled")
	}
	wpRespond(w, tx, http.StatusOK, job, err)
}
