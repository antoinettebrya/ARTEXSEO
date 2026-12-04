package server

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

var errThemeWorkersPending = errors.New("theme worker deployment is waiting for required nodes")

type seoThemeClusterClient interface {
	Info(context.Context) (themeartifact.WorkerInfo, error)
	ObserveOperation(context.Context, string, string) (themeartifact.OperationObservation, error)
	Apply(context.Context, themeartifact.Artifact, string) (themeartifact.Receipt, error)
	Status(context.Context, string, string) (themeartifact.Receipt, error)
	Restore(context.Context, string, string) (themeartifact.Receipt, error)
}

type seoThemeClusterPeer struct {
	scope  themeartifact.RemoteScope
	client seoThemeClusterClient
	key    []byte
}

type seoThemeWorkerCluster struct {
	ledger *db.DB
	stage  db.SEOClaimedWorkflowStage
	token  string
	policy themeartifact.Policy
	op     *db.SEOTemplateFileRelease
	peers  map[themeartifact.RemoteScope]seoThemeClusterPeer
}

func newSEOThemeWorkerCluster(s *Server, stage db.SEOClaimedWorkflowStage, token string, config seoMountedTheme,
	policy themeartifact.Policy, op *db.SEOTemplateFileRelease) (*seoThemeWorkerCluster, error) {
	if op == nil || len(op.Workers) == 0 || len(op.Workers) > 8 {
		return nil, themeartifact.ErrIdentity
	}
	peers := make(map[themeartifact.RemoteScope]seoThemeClusterPeer, len(op.Workers))
	for _, scope := range op.Workers {
		if !scope.Valid() {
			return nil, themeartifact.ErrIdentity
		}
		client, key, err := newSEOThemeWorker(config, policy, scope)
		if err != nil {
			// Missing or rotated enrollment cannot substitute for the frozen
			// peer. Keep it visible and continue checking the other peers.
			peers[scope] = seoThemeClusterPeer{scope: scope}
			continue
		}
		for _, other := range peers {
			if bytes.Equal(other.key, key) {
				return nil, themeartifact.ErrIdentity
			}
		}
		peers[scope] = seoThemeClusterPeer{scope: scope, client: client, key: key}
	}
	return &seoThemeWorkerCluster{ledger: s.m.pg, stage: stage, token: token, policy: policy, op: op, peers: peers}, nil
}

type seoThemeWorkerObservation struct {
	record db.SEOTemplateWorkerState
	fresh  bool
}

func (c *seoThemeWorkerCluster) record(ctx context.Context, state db.SEOTemplateWorkerState) error {
	return c.ledger.ObserveSEOTemplateWorker(ctx, c.stage.SharedTaskID, c.stage.Intent, c.token, c.op.Artifact.ID, state)
}

func (c *seoThemeWorkerCluster) receipt(state string) themeartifact.Receipt {
	a := c.op.Artifact
	return themeartifact.Receipt{Operation: a.ID, Source: a.Source, Target: a.Target, Payload: c.op.Payload, State: state}
}

func (c *seoThemeWorkerCluster) validPeerInfo(info themeartifact.WorkerInfo, scope themeartifact.RemoteScope) bool {
	a := c.op.Artifact
	return info.Scope == scope && info.Site == a.Site && info.Theme == a.Theme && info.Revision == a.PolicyRevision &&
		info.Contract == themeartifact.RemoteControlContract && wordpress.ValidHash(info.CurrentVersion)
}

func (c *seoThemeWorkerCluster) validPeerReceipt(r themeartifact.Receipt) bool {
	a := c.op.Artifact
	return r.Operation == a.ID && r.Source == a.Source && r.Target == a.Target && r.Payload == c.op.Payload
}

func (c *seoThemeWorkerCluster) inspectPeer(ctx context.Context, previous db.SEOTemplateWorkerState) (seoThemeWorkerObservation, error) {
	pending := func(reason string) (seoThemeWorkerObservation, error) {
		record := previous
		record.Reason, record.CurrentVersion, record.Receipt = reason, "", nil
		return seoThemeWorkerObservation{record: previous}, c.record(ctx, record)
	}
	peer := c.peers[previous.Scope]
	if peer.client == nil {
		return pending("template_worker_enrollment_unavailable")
	}
	a := c.op.Artifact
	observation, err := peer.client.ObserveOperation(ctx, a.ID, c.op.Payload)
	var receipt *themeartifact.Receipt
	var info themeartifact.WorkerInfo
	var atomic *themeartifact.OperationObservation
	legacyConflict := false
	switch {
	case err == nil:
		if observation.Contract != themeartifact.OperationObservationContract || observation.Operation != a.ID ||
			observation.Payload != c.op.Payload || observation.Worker.ObservedAt.IsZero() {
			return pending("template_worker_receipt_unavailable")
		}
		atomic, receipt, info = &observation, observation.Receipt, observation.Worker
	case errors.Is(err, themeartifact.ErrObservationUnsupported):
		legacy, statusErr := peer.client.Status(ctx, a.ID, c.op.Payload)
		switch {
		case statusErr == nil:
			receipt = &legacy
		case errors.Is(statusErr, themeartifact.ErrConflict):
			// Old status errors do not identify which current generation
			// was present. A separate read can only prove a third version.
			legacyConflict = true
		case !errors.Is(statusErr, themeartifact.ErrAbsent):
			return pending("template_worker_receipt_unavailable")
		}
		info, err = peer.client.Info(ctx)
		if err != nil {
			return pending("template_worker_version_unavailable")
		}
	default:
		return pending("template_worker_receipt_unavailable")
	}
	if !c.validPeerInfo(info, previous.Scope) {
		return pending("template_worker_version_unavailable")
	}
	if receipt != nil && !c.validPeerReceipt(*receipt) {
		return pending("template_worker_receipt_unavailable")
	}
	next, settled := c.classifyWorkerObservation(previous, info, receipt, atomic, legacyConflict)
	if !settled {
		return pending("template_worker_observation_pending")
	}
	return seoThemeWorkerObservation{record: next, fresh: true}, c.record(ctx, next)
}

func (c *seoThemeWorkerCluster) classifyWorkerObservation(previous db.SEOTemplateWorkerState, info themeartifact.WorkerInfo,
	receipt *themeartifact.Receipt, atomic *themeartifact.OperationObservation, legacyConflict bool) (db.SEOTemplateWorkerState, bool) {
	a := c.op.Artifact
	next := previous
	next.CurrentVersion, next.Reason, next.Receipt = info.CurrentVersion, "", receipt
	current := next.CurrentVersion
	status := ""
	if receipt != nil {
		status = receipt.State
	} else if legacyConflict {
		status = "conflict"
	}
	if current != a.Source && current != a.Target {
		next.State, next.Reason = "conflict", "template_worker_version_conflict"
		return next, true
	}
	if previous.State == "conflict" {
		if previous.IndependentConflict {
			next.Reason = "template_worker_version_conflict"
			return next, true
		}
		if atomic == nil {
			return next, false
		}
		if (previous.CurrentVersion == "" || previous.CurrentVersion == a.Source || previous.CurrentVersion == a.Target) &&
			(status == "applied" && current == a.Target || status == "restored" && current == a.Source) {
			next.State, next.Reason, next.ConflictCorrection = status, "template_worker_conflict_corrected", atomic
			return next, true
		}
		next.Reason = "template_worker_version_conflict"
		return next, true
	}
	if atomic == nil && (status == "conflict" || (status == "" || status == "prepared") && current == a.Target ||
		(status == "applied" || status == "restoring") && current == a.Source) {
		// Status can be sampled before the original request settles, with
		// Info sampled after. Do not settle or send from mixed evidence.
		return next, false
	}
	switch {
	case (status == "" || status == "prepared") && current == a.Source:
		switch previous.State {
		case "applied", "restored", "restoring", "restore_unknown", "restore_rejected":
			if atomic == nil {
				return next, false
			}
			next.State, next.Reason = "conflict", "template_worker_atomic_conflict"
		case "rejected":
			next.Reason = previous.Reason
			if previous.ApplyAttempts > 1 && info.ObservedAt.Before(a.Expires) {
				// A rejected retry does not settle an earlier uncertain send.
				return next, false
			}
		default:
			if remoteWorkerApplyPermitExpired(previous.ApplyAttempts, a.Expires, info.ObservedAt, time.Now()) {
				next.State, next.Reason = "expired", "template_worker_apply_permit_expired"
			} else {
				next.State = "unapplied"
				if previous.ApplyAttempts > 0 {
					next.Reason = "template_worker_waiting_retry"
				}
			}
		}
	case status == "applied" && current == a.Target && previous.State != "restored":
		if previous.State == "restore_rejected" {
			next.Reason = previous.Reason
		} else {
			next.State = "applied"
		}
	case status == "restoring" && current == a.Target:
		next.State = "restoring"
	case status == "restored" && current == a.Source:
		next.State = "restored"
	default:
		next.State, next.Reason = "conflict", "template_worker_receipt_conflict"
		if atomic != nil {
			next.Reason = "template_worker_atomic_conflict"
		}
	}
	return next, true
}

func remoteWorkerApplyPermitExpired(attempts int, expires, workerObserved, now time.Time) bool {
	return !workerObserved.Before(expires) || attempts == 0 && !now.Before(expires)
}

func (c *seoThemeWorkerCluster) inspect(ctx context.Context) ([]seoThemeWorkerObservation, error) {
	states, err := c.ledger.SEOTemplateWorkers(ctx, c.stage.SharedTaskID, c.stage.Intent, c.token, c.op.Artifact.ID)
	if err != nil {
		return nil, err
	}
	if len(states) == 0 || len(states) != len(c.peers) {
		return nil, themeartifact.ErrIdentity
	}
	out := make([]seoThemeWorkerObservation, len(states))
	for _, state := range states {
		if _, ok := c.peers[state.Scope]; !ok {
			return nil, themeartifact.ErrIdentity
		}
	}
	err = forEachTemplateWorker(len(states), func(i int) error {
		observation, err := c.inspectPeer(ctx, states[i])
		out[i] = observation
		return err
	})
	return out, err
}

// The roster is limited to eight and each operation has its own durable
// fence. Wait for every in-flight response before deciding the parent result.
func forEachTemplateWorker(count int, fn func(int) error) error {
	var group sync.WaitGroup
	errs := make([]error, count)
	for i := range errs {
		group.Go(func() { errs[i] = fn(i) })
	}
	group.Wait()
	return errors.Join(errs...)
}

func (c *seoThemeWorkerCluster) aggregate(observations []seoThemeWorkerObservation, restoring bool) (themeartifact.Receipt, error) {
	var current, applied, restored, outstanding, conflicted, blocked, rejected, ready, restoreRejected int
	uncertainApply := false
	for _, observed := range observations {
		node := observed.record
		if !observed.fresh {
			outstanding++
			uncertainApply = true
			continue
		}
		switch node.State {
		case "applied":
			applied++
		case "restoring":
			outstanding++
		case "restored":
			restored++
			current++
		case "conflict":
			blocked++
			conflicted++
		case "restore_rejected":
			restoreRejected++
		case "rejected":
			rejected++
			blocked++
			current++
		case "expired":
			blocked++
			current++
		case "unapplied":
			ready++
			if node.ApplyAttempts == 0 {
				current++
			} else {
				// Absence before the original permit expires can be followed
				// by a delayed send. Check again before authorizing rollback.
				uncertainApply = true
			}
		default:
			outstanding++
			uncertainApply = true
		}
	}
	if restoring {
		if current == len(observations) && restored > 0 {
			return c.receipt("restored"), nil
		}
		if applied == 0 && outstanding == 0 && !uncertainApply {
			if blocked > 0 {
				return themeartifact.Receipt{}, themeartifact.ErrConflict
			}
			if restoreRejected > 0 {
				return themeartifact.Receipt{}, themeartifact.ErrScope
			}
		}
		return c.receipt("restoring"), nil
	}
	switch {
	case applied == len(observations):
		return c.receipt("applied"), nil
	case blocked > 0 && (outstanding > 0 || uncertainApply):
		return themeartifact.Receipt{}, errThemeWorkersPending
	case blocked > 0 && applied > 0:
		return c.receipt("partial"), nil
	case conflicted > 0:
		return themeartifact.Receipt{}, themeartifact.ErrConflict
	case rejected > 0:
		return c.receipt("rejected"), nil
	case blocked > 0:
		return c.receipt("not_executed"), nil
	case ready > 0 && time.Now().Before(c.op.Artifact.Expires):
		return themeartifact.Receipt{}, themeartifact.ErrAbsent
	default:
		return themeartifact.Receipt{}, errThemeWorkersPending
	}
}

func (c *seoThemeWorkerCluster) Status(ctx context.Context, operation, payload string) (themeartifact.Receipt, error) {
	if operation != c.op.Artifact.ID || payload != c.op.Payload {
		return themeartifact.Receipt{}, themeartifact.ErrIdentity
	}
	observations, err := c.inspect(ctx)
	if err != nil {
		return themeartifact.Receipt{}, err
	}
	_, err = c.ledger.SEOTemplateDispatch(ctx, c.stage.SharedTaskID, c.stage.Intent, c.token, operation, "restore")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return themeartifact.Receipt{}, err
	}
	return c.aggregate(observations, err == nil)
}

func (c *seoThemeWorkerCluster) Apply(ctx context.Context, artifact themeartifact.Artifact, _ string) (themeartifact.Receipt, error) {
	if artifact.ID != c.op.Artifact.ID || wordpress.Digest(artifact) != c.op.Payload {
		return themeartifact.Receipt{}, themeartifact.ErrIdentity
	}
	observations, err := c.inspect(ctx)
	if err != nil {
		return themeartifact.Receipt{}, err
	}
	if receipt, err := c.aggregate(observations, false); !errors.Is(err, themeartifact.ErrAbsent) {
		return receipt, err
	}
	err = forEachTemplateWorker(len(observations), func(i int) error {
		observed := observations[i]
		node := observed.record
		if !observed.fresh || node.State != "unapplied" {
			return nil
		}
		peer := c.peers[node.Scope]
		now := time.Now()
		if !now.Before(artifact.Expires) {
			return nil // The exact original permit cannot be refreshed or replaced.
		}
		proof, err := artifact.Sign(c.policy, peer.key, now)
		if err != nil {
			return err
		}
		started, err := c.ledger.BeginSEOTemplateWorker(ctx, c.stage.SharedTaskID, c.stage.Intent, c.token, artifact.ID, "apply", node.Scope)
		if err != nil || !started {
			return err
		}
		_, err = peer.client.Apply(ctx, artifact, proof)
		switch {
		case errors.Is(err, themeartifact.ErrScope):
			node.State, node.Reason, node.Receipt = "rejected", "template_worker_scope_rejected", nil
		case err != nil:
			node.State, node.Reason, node.CurrentVersion, node.Receipt = "apply_unknown", "template_worker_apply_response_unknown", "", nil
		default:
			return nil
		}
		return c.record(ctx, node)
	})
	if err != nil {
		return themeartifact.Receipt{}, err
	}
	return c.Status(ctx, artifact.ID, c.op.Payload)
}

func (c *seoThemeWorkerCluster) Restore(ctx context.Context, operation, payload string) (themeartifact.Receipt, error) {
	if operation != c.op.Artifact.ID || payload != c.op.Payload {
		return themeartifact.Receipt{}, themeartifact.ErrIdentity
	}
	observations, err := c.inspect(ctx)
	if err != nil {
		return themeartifact.Receipt{}, err
	}
	err = forEachTemplateWorker(len(observations), func(i int) error {
		observed := observations[i]
		node := observed.record
		if !observed.fresh || node.State != "applied" && node.State != "restoring" {
			return nil
		}
		started, err := c.ledger.BeginSEOTemplateWorker(ctx, c.stage.SharedTaskID, c.stage.Intent, c.token, operation, "restore", node.Scope)
		if err != nil || !started {
			return err
		}
		_, err = c.peers[node.Scope].client.Restore(ctx, operation, payload)
		if err == nil {
			return nil
		}
		switch {
		case errors.Is(err, themeartifact.ErrScope) && node.Receipt != nil && node.Receipt.State == "applied":
			node.State, node.Reason = "restore_rejected", "template_restore_rejected"
		default:
			node.State, node.Reason, node.CurrentVersion, node.Receipt = "restore_unknown", "template_worker_restore_response_unknown", "", nil
		}
		return c.record(ctx, node)
	})
	if err != nil {
		return themeartifact.Receipt{}, err
	}
	return c.Status(ctx, operation, payload)
}
