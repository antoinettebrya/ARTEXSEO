package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
)

type SEOBridgePlan struct {
	Task           string            `json:"task_id"`
	Path           string            `json:"source_path"`
	ProfileHash    string            `json:"capability_profile_hash"`
	PolicyHash     string            `json:"write_policy_hash"`
	MemberRevision int               `json:"operator_membership_revision"`
	Command        wordpress.Command `json:"command"`
}

type SEOBridgeExecution struct {
	ID                 string        `json:"execution_id"`
	ApprovalID         string        `json:"approval_id"`
	ApprovalVersion    int           `json:"approval_version"`
	Operator           string        `json:"operator_id"`
	Connection         string        `json:"connection_id"`
	ConnectionRevision int           `json:"connection_revision"`
	Remote             string        `json:"remote_site_identity"`
	Status             string        `json:"status"`
	Version            int           `json:"version"`
	Fence              int           `json:"fencing_token"`
	Lease              *time.Time    `json:"lease_until,omitempty"`
	Operation          string        `json:"operation"`
	Parent             string        `json:"parent_id,omitempty"`
	Path               string        `json:"source_path"`
	Created            time.Time     `json:"created_at"`
	Plan               SEOBridgePlan `json:"-"`
}

type SEOBridgeResult struct {
	Contract   string             `json:"contract_version"`
	Reason     string             `json:"reason"`
	Remote     *wordpress.Receipt `json:"remote_receipt,omitempty"`
	Version    string             `json:"observed_version,omitempty"`
	Observed   map[string]string  `json:"observed_field_hashes,omitempty"`
	ObservedAt *time.Time         `json:"observed_at,omitempty"`
}

type SEOBridgeExecutionDetail struct {
	SEOBridgeExecution
	Events     []json.RawMessage `json:"events"`
	Receipts   []json.RawMessage `json:"receipts"`
	Dispatches []json.RawMessage `json:"dispatches"`
	Restorable bool              `json:"restorable"`
}

type SEOBridgePilot struct {
	Site        string   `json:"site_id"`
	Remote      string   `json:"remote_site_identity"`
	Connection  string   `json:"credential_reference"`
	ProfileHash string   `json:"verified_capability_profile"`
	Actions     []string `json:"allowed_actions"`
	Statuses    []string `json:"allowed_statuses"`
	MaxActions  int      `json:"max_actions_per_execution"`
	MaxDaily    int      `json:"max_daily_operations"`
}

func (x *SEOBridgeTx) Pilot(p SEOBridgePilot, reserveActions int) error {
	if p.Site != x.Site.ID {
		return ErrSEOBridgeDenied
	}
	record, _ := json.Marshal(p)
	digest := wordpress.Hash(record)
	if reserveActions > 0 {
		if _, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_write_pilot AS pinned
(singleton,site_id,connection_id,remote_identity,policy_hash,record) VALUES(true,$1,$2,$3,$4,$5)
ON CONFLICT(singleton) DO UPDATE SET policy_hash=EXCLUDED.policy_hash,record=EXCLUDED.record
WHERE (pinned.site_id,pinned.connection_id,pinned.remote_identity) =
      (EXCLUDED.site_id,EXCLUDED.connection_id,EXCLUDED.remote_identity)
AND (pinned.policy_hash,pinned.record) IS DISTINCT FROM (EXCLUDED.policy_hash,EXCLUDED.record)`,
			p.Site, p.Connection, p.Remote, digest, string(record)); err != nil {
			return err
		}
	}
	var pinned bool
	err := x.q.QueryRowContext(x.ctx, `SELECT (site_id,connection_id::text,remote_identity,policy_hash)=($1,$2,$3,$4)
FROM seo.cms_write_pilot WHERE singleton FOR SHARE`, p.Site, p.Connection, p.Remote, digest).Scan(&pinned)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOBridgeDenied
	}
	if err != nil {
		return err
	}
	if !pinned {
		return ErrSEOBridgeDenied
	}
	if reserveActions > 0 {
		var count int
		err := x.q.QueryRowContext(x.ctx, `SELECT COALESCE(sum(action_count),0) FROM seo.cms_executions WHERE site_id=$1
AND created_at >= date_trunc('day',clock_timestamp(),'UTC')`, p.Site).Scan(&count)
		if err != nil {
			return err
		}
		if count+reserveActions > p.MaxDaily {
			return ErrSEOBridgeDenied
		}
	}
	return nil
}

func (x *SEOBridgeTx) Execution(id string) (SEOBridgeExecution, error) {
	var out SEOBridgeExecution
	var record json.RawMessage
	err := x.q.QueryRowContext(x.ctx, `SELECT id,approval_id,approval_version,operator_id,connection_id,connection_revision,
remote_identity,status,version,fence,lease_expires_at,operation,COALESCE(parent_id::text,''),source_path,created_at,record
FROM seo.cms_executions WHERE site_id=$1 AND id=$2 FOR UPDATE`, x.Site.ID, id).
		Scan(&out.ID, &out.ApprovalID, &out.ApprovalVersion, &out.Operator, &out.Connection, &out.ConnectionRevision,
			&out.Remote, &out.Status, &out.Version, &out.Fence, &out.Lease, &out.Operation, &out.Parent, &out.Path, &out.Created, &record)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrSEOTaskNotFound
	}
	if err == nil {
		err = json.Unmarshal(record, &out.Plan)
	}
	return out, err
}

func (x *SEOBridgeTx) ReplayExecution(key, hash string) (SEOBridgeExecution, error) {
	var id, saved string
	err := x.q.QueryRowContext(x.ctx, `SELECT execution_id,request_hash FROM seo.cms_execution_requests
WHERE site_id=$1 AND idempotency_key=$2`, x.Site.ID, key).Scan(&id, &saved)
	if errors.Is(err, sql.ErrNoRows) {
		return SEOBridgeExecution{}, ErrSEOTaskNotFound
	}
	if err != nil {
		return SEOBridgeExecution{}, err
	}
	if hash != saved {
		return SEOBridgeExecution{}, ErrSEOBridgeState
	}
	return x.Execution(id)
}

func (x *SEOBridgeTx) ClaimExecution(e *SEOBridgeExecution, key, hash string) error {
	record, _ := json.Marshal(e.Plan)
	now, err := x.Clock()
	if err != nil {
		return err
	}
	e.Created, e.Status, e.Version = now, "claimed", 1
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_executions
(site_id,id,approval_id,approval_version,connection_id,connection_revision,remote_identity,operator_id,
operation,parent_id,source_path,action_count,created_at,record)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,'')::uuid,$11,$12,$13,$14)`,
		x.Site.ID, e.ID, e.ApprovalID, e.ApprovalVersion, e.Connection, e.ConnectionRevision, e.Remote, e.Operator,
		e.Operation, e.Parent, e.Path, len(e.Plan.Command.Actions), now, string(record))
	if err != nil {
		var sqlState interface{ SQLState() string }
		if errors.As(err, &sqlState) && sqlState.SQLState() == "23505" {
			err = ErrSEOBridgeState
		}
		return err
	}
	if err := x.executionEvent(*e, "operator_claimed", now); err != nil {
		return err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_execution_requests(site_id,idempotency_key,request_hash,execution_id,version)
VALUES($1,$2,$3,$4,$5)`, x.Site.ID, key, hash, e.ID, e.Version)
	return err
}

func (x *SEOBridgeTx) executionEvent(e SEOBridgeExecution, reason string, now time.Time) error {
	_, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_execution_events(site_id,execution_id,version,status,fence,reason,created_at,details)
VALUES($1,$2,$3,$4,$5,$6,$7,'{}')`, x.Site.ID, e.ID, e.Version, e.Status, e.Fence, reason, now)
	return err
}

func (x *SEOBridgeTx) AdvanceExecution(e *SEOBridgeExecution, status, reason string, fence int, lease *time.Time) error {
	result, err := x.q.ExecContext(x.ctx, `UPDATE seo.cms_executions SET version=version+1,status=$4,fence=$5,lease_expires_at=$6
WHERE site_id=$1 AND id=$2 AND version=$3`, x.Site.ID, e.ID, e.Version, status, fence, lease)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrSEOBridgeState
	}
	e.Version++
	e.Status, e.Fence, e.Lease = status, fence, lease
	now, err := x.Clock()
	if err != nil {
		return err
	}
	return x.executionEvent(*e, reason, now)
}

func (x *SEOBridgeTx) RecordDispatch(e SEOBridgeExecution, start time.Time, status int) error {
	var received *time.Time
	if status != 0 {
		now, err := x.Clock()
		if err != nil {
			return err
		}
		received = &now
	}
	_, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_execution_dispatches
(site_id,execution_id,version,fencing_token,request_started_at,response_received_at,response_status)
VALUES($1,$2,$3,$4,$5,$6,$7)`, x.Site.ID, e.ID, e.Version, e.Fence, start, received, status)
	return err
}

func (x *SEOBridgeTx) DispatchStatus(e SEOBridgeExecution) (int, error) {
	var result int
	err := x.q.QueryRowContext(x.ctx, `SELECT response_status FROM seo.cms_execution_dispatches
WHERE site_id=$1 AND execution_id=$2 AND fencing_token=$3`, x.Site.ID, e.ID, e.Fence).Scan(&result)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return result, err
}

func (x *SEOBridgeTx) FinishExecution(e *SEOBridgeExecution, status string, report SEOBridgeResult) error {
	if err := x.AdvanceExecution(e, status, report.Reason, e.Fence, nil); err != nil {
		return err
	}
	report.Contract = "WordPressExecutionReceipt@2"
	raw, _ := json.Marshal(report)
	_, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_execution_receipts(site_id,execution_id,version,status,record)
VALUES($1,$2,$3,$4,$5)`, x.Site.ID, e.ID, e.Version, status, string(raw))
	return err
}

func (x *SEOBridgeTx) ExecutionDetail(e SEOBridgeExecution) (SEOBridgeExecutionDetail, error) {
	out := SEOBridgeExecutionDetail{SEOBridgeExecution: e, Restorable: e.Status == "verified" && e.Operation == "apply" &&
		len(e.Plan.Command.Actions) > 0 && e.Plan.Command.Actions[0].ObjectID > 0}
	var events, receipts, dispatches json.RawMessage
	err := x.q.QueryRowContext(x.ctx, `SELECT
COALESCE((SELECT jsonb_agg((to_jsonb(t)-'site_id'-'execution_id') ORDER BY version) FROM seo.cms_execution_events t
           WHERE site_id=$1 AND execution_id=$2),'[]'),
COALESCE((SELECT jsonb_agg(record || jsonb_build_object('version',version,'status',status) ORDER BY version)
           FROM seo.cms_execution_receipts WHERE site_id=$1 AND execution_id=$2),'[]'),
COALESCE((SELECT jsonb_agg((to_jsonb(t)-'site_id'-'execution_id') ORDER BY version) FROM seo.cms_execution_dispatches t
           WHERE site_id=$1 AND execution_id=$2),'[]')`, x.Site.ID, e.ID).Scan(&events, &receipts, &dispatches)
	if err == nil {
		err = errors.Join(json.Unmarshal(events, &out.Events), json.Unmarshal(receipts, &out.Receipts), json.Unmarshal(dispatches, &out.Dispatches))
	}
	return out, err
}

func (x *SEOBridgeTx) LatestExecutionReceipt(e SEOBridgeExecution) (SEOBridgeResult, error) {
	var proof SEOBridgeResult
	var raw []byte
	err := x.q.QueryRowContext(x.ctx, `SELECT record FROM seo.cms_execution_receipts WHERE site_id=$1 AND execution_id=$2 AND version=$3`,
		x.Site.ID, e.ID, e.Version).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &proof)
	}
	return proof, err
}

func (x *SEOBridgeTx) HasDispatch(e SEOBridgeExecution) (bool, error) {
	var exists bool
	err := x.q.QueryRowContext(x.ctx, `SELECT EXISTS (SELECT 1 FROM seo.cms_execution_dispatches
WHERE site_id=$1 AND execution_id=$2 AND fencing_token=$3)`, x.Site.ID, e.ID, e.Fence).Scan(&exists)
	return exists, err
}
