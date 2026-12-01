package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func (s *Server) wpReconcile(w http.ResponseWriter, r *http.Request) {
	id, in, ok := wpOpenExecution(w, r)
	if !ok {
		return
	}
	job, err := s.wpRecheck(r, id, in.Version, false)
	if err != nil {
		wpError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) wpRecheck(r *http.Request, id string, version int, afterSend bool) (db.SEOBridgeExecution, error) {
	var zero db.SEOBridgeExecution
	tx, err := s.m.pg.BeginSEOBridge(r.Context(), r.PathValue("site"), seoMemberFrom(r).ID)
	if err != nil {
		return zero, err
	}
	defer tx.Close()
	if _, err := wpOperator(r, tx); err != nil {
		return zero, err
	}
	job, err := tx.Execution(id)
	if err != nil {
		return job, err
	}
	if job.Version != version || len(job.Plan.Command.Actions) == 0 {
		return job, db.ErrSEOBridgeState
	}
	now, err := tx.Clock()
	if err != nil {
		return job, err
	}
	if !afterSend && job.Status != "unknown" && job.Status != "partial" &&
		!(job.Status == "dispatching" && job.Lease != nil && !job.Lease.After(now)) {
		return job, db.ErrSEOBridgeState
	}
	if afterSend && job.Status != "dispatching" {
		return job, db.ErrSEOBridgeState
	}
	status, report, err := s.wpObserve(r.Context(), tx, job, now)
	if err == nil {
		err = tx.FinishExecution(&job, status, report)
	}
	if err == nil {
		err = tx.Commit()
	}
	return job, err
}

func wpExpected(command wordpress.Command) (before, after map[string]string, err error) {
	before, after = map[string]string{}, map[string]string{}
	for _, action := range command.Actions {
		change, err := action.Change()
		if err != nil {
			return nil, nil, err
		}
		for field, value := range change.Before {
			if _, exists := before[field]; !exists {
				before[field] = value
			}
		}
		for field, value := range change.After {
			after[field] = value
		}
	}
	return before, after, nil
}

func wpFieldsMatch(actual, expected map[string]string) bool {
	for field, value := range expected {
		observed, ok := actual[field]
		if !ok || value != observed {
			return false
		}
	}
	return true
}

func (s *Server) wpObserve(ctx context.Context, tx *db.SEOBridgeTx, job db.SEOBridgeExecution, now time.Time) (string, db.SEOBridgeResult, error) {
	report := db.SEOBridgeResult{Reason: "connection_unavailable"}
	c, err := tx.Connection(job.Connection)
	if errors.Is(err, db.ErrSEOTaskNotFound) {
		return "unknown", report, nil
	}
	if err != nil {
		return "", report, err
	}
	connector, err := s.wpConnector(c)
	if err != nil || c.Remote != job.Remote || connector.HealthCheck(ctx, c.Profile.Identity) != nil {
		return "unknown", report, nil
	}
	command := job.Plan.Command
	action := command.Actions[0]
	before, after, err := wpExpected(command)
	if err != nil {
		return "", report, err
	}
	receipt, err := connector.Lookup(ctx, job.ID)
	if errors.Is(err, wordpress.ErrAbsent) {
		report.Reason = "remote_effect_unconfirmed"
		observedBefore := false
		if action.ObjectID > 0 {
			if o, readErr := connector.ReadBack(ctx, action.Kind, action.ObjectID); readErr == nil {
				wpRecordObservation(&report, o, now)
				observedBefore = o.Version() == action.Version && wpFieldsMatch(o.Values(), before)
			}
		}
		code, dbErr := tx.DispatchStatus(job)
		if dbErr != nil {
			return "", report, dbErr
		}
		switch code {
		case http.StatusConflict:
			report.Reason = "remote_conflict"
			return "conflict", report, nil
		case http.StatusUnauthorized, http.StatusForbidden:
			report.Reason = "remote_permission"
			return "blocked", report, nil
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			report.Reason = "remote_rejected"
			return "failed", report, nil
		}
		// Absence plus a matching independent object after the permit has
		// elapsed is evidence of no change. A draft with no known ID remains
		// unknown unless the remote returned a definitive rejection.
		if observedBefore && (job.Lease == nil || !job.Lease.After(now)) {
			report.Reason = "remote_receipt_absent_before_version_confirmed"
			return "failed", report, nil
		}
		return "unknown", report, nil
	}
	if err != nil || !receipt.Matches(command, job.Fence) {
		report.Reason = "remote_receipt_unverified"
		return "unknown", report, nil
	}
	report.Remote = &receipt
	object, err := connector.ReadBack(ctx, receipt.Kind, receipt.ObjectID)
	if err != nil {
		report.Reason = "object_readback_unavailable"
		return "unknown", report, nil
	}
	wpRecordObservation(&report, object, now)
	if object.Author != c.Profile.Identity.UserID || (receipt.Kind == "media" &&
		(object.Status != "inherit" || object.Parent != command.ParentID)) || (receipt.Kind != "media" && object.Status != "draft") {
		report.Reason = "object_scope_changed"
		return "conflict", report, nil
	}
	if report.Version != receipt.AfterVersion || !wpFieldsMatch(object.Values(), after) {
		report.Reason = "independent_readback_mismatch"
		return "partial", report, nil
	}
	if receipt.Revision > 0 {
		revisions, err := connector.ReadRevisions(ctx, receipt.Kind, receipt.ObjectID, receipt.Revision)
		if err != nil || len(revisions) != 1 || revisions[0].Title.Raw == nil || revisions[0].Content.Raw == nil ||
			object.Title.Raw == nil || object.Content.Raw == nil || *revisions[0].Title.Raw != *object.Title.Raw ||
			*revisions[0].Content.Raw != *object.Content.Raw {
			report.Reason = "revision_readback_unverified"
			return "partial", report, nil
		}
	}
	path := job.Path
	if receipt.Kind == "media" {
		path += "/@media-" + strconv.FormatInt(receipt.ObjectID, 10)
	}
	if err := tx.RememberObject(c, db.SEOBridgeObject{Kind: receipt.Kind, ID: receipt.ObjectID, Path: path}, object, receipt.Revision); err != nil {
		if !errors.Is(err, db.ErrSEOBridgeState) {
			return "", report, err
		}
		report.Reason = "object_mapping_conflict"
		return "partial", report, nil
	}
	report.Reason = "independent_readback_verified"
	return "verified", report, nil
}

func wpRecordObservation(report *db.SEOBridgeResult, object wordpress.Object, now time.Time) {
	report.Version = object.Version()
	report.ObservedAt = &now
	report.Observed = map[string]string{}
	for field, value := range object.Values() {
		report.Observed[field] = wordpress.Hash([]byte(value))
	}
}

func (s *Server) wpRestore(w http.ResponseWriter, r *http.Request) {
	id, in, ok := wpOpenExecution(w, r)
	if !ok {
		return
	}
	key := wpKey(r)
	if key == "" {
		wpError(w, wordpress.ErrInvalid)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	operator, err := wpOperator(r, tx)
	if err != nil {
		wpError(w, err)
		return
	}
	hash := wordpress.Digest([]any{wordpress.Contract, "restore", id, operator.ID, in})
	job, err := tx.ReplayExecution(key, hash)
	if errors.Is(err, db.ErrSEOTaskNotFound) {
		job, err = s.wpClaimRestore(r.Context(), tx, operator, id, in.Version, key, hash)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		wpError(w, err)
		return
	}
	s.wpRunClaim(w, r, job)
}

func (s *Server) wpClaimRestore(ctx context.Context, tx *db.SEOBridgeTx, operator db.SEOBridgeMember, id string, version int, key, requestHash string) (db.SEOBridgeExecution, error) {
	var job db.SEOBridgeExecution
	parent, err := tx.Execution(id)
	if err != nil {
		return job, err
	}
	if parent.Status != "verified" || parent.Version != version || parent.Operation != "apply" ||
		len(parent.Plan.Command.Actions) == 0 || parent.Plan.Command.Actions[0].ObjectID == 0 {
		return job, db.ErrSEOBridgeState
	}
	approval, err := tx.Approval(parent.ApprovalID)
	if err == nil {
		err = tx.AuthorizeApproval(&approval, parent.ApprovalVersion, true)
	}
	if err != nil {
		return job, err
	}
	c, err := tx.Connection("")
	if err != nil {
		return job, err
	}
	policy := s.wpPilot()
	if c.ID != parent.Connection || c.Remote != parent.Remote || !policy.authorizes(c, parent.Plan) {
		return job, db.ErrSEOBridgeDenied
	}
	proof, err := tx.LatestExecutionReceipt(parent)
	if err != nil {
		return job, err
	}
	if proof.Remote == nil || !proof.Remote.Matches(parent.Plan.Command, parent.Fence) || proof.Version == "" {
		return job, db.ErrSEOBridgeState
	}
	client, err := s.wpConnector(c)
	if err == nil {
		err = client.HealthCheck(ctx, c.Profile.Identity)
	}
	if err != nil {
		return job, err
	}
	object, err := client.ReadBack(ctx, proof.Remote.Kind, proof.Remote.ObjectID)
	if err != nil {
		return job, err
	}
	_, applied, err := wpExpected(parent.Plan.Command)
	if err != nil {
		return job, err
	}
	if object.Version() != proof.Version || !wpFieldsMatch(object.Values(), applied) {
		return job, wordpress.ErrConflict
	}
	plan := parent.Plan
	plan.ProfileHash, plan.PolicyHash, plan.MemberRevision = c.ProfileHash, wordpress.Digest(policy.SEOBridgePilot), operator.Revision
	plan.Command.Parent, plan.Command.Actions = parent.ID, nil
	for i := len(parent.Plan.Command.Actions) - 1; i >= 0; i-- {
		action := parent.Plan.Command.Actions[i]
		change, err := action.Change()
		if err != nil {
			return job, err
		}
		action.Version = object.Version()
		action.SetChange(wordpress.Change{Before: change.After, After: change.Before})
		plan.Command.Actions = append(plan.Command.Actions, action)
	}
	if err := tx.Pilot(policy.SEOBridgePilot, len(plan.Command.Actions)); err != nil {
		return job, err
	}
	job = wpNewExecution(parent.ApprovalID, parent.ApprovalVersion, c, operator, plan, parent.ID)
	return job, tx.ClaimExecution(&job, key, requestHash)
}
