package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type SEOReleaseWorkspace struct {
	Policy     *SEOReleasePolicy   `json:"policy"`
	CanManage  bool                `json:"can_manage"`
	PilotReady bool                `json:"pilot_configured"`
	Releases   []SEOReleaseSummary `json:"releases"`
	Monitoring []SEOReleaseDue     `json:"monitoring"`
}

type SEOReleaseDue struct {
	Operation   string             `json:"operation_id"`
	Hours       int                `json:"hours_after"`
	Revision    int                `json:"observation_revision"`
	Due         time.Time          `json:"due_at"`
	Task        string             `json:"task_id,omitempty"`
	NextTask    string             `json:"next_task_id,omitempty"`
	Status      string             `json:"task_state,omitempty"`
	Observation *SEOReleaseMonitor `json:"observation,omitempty"`
	Recovery    *SEORecovery       `json:"recovery,omitempty"`
}

type SEOApprovalStatus struct {
	ID      string     `json:"approval_id"`
	Version int        `json:"approval_version"`
	Expires time.Time  `json:"expires_at"`
	Revoked *time.Time `json:"revoked_at"`
}

func readReleaseSummaries(ctx context.Context, d workflowQueryer, site, task string) ([]SEOReleaseSummary, error) {
	rows, err := d.QueryContext(ctx, seoReleaseSelect+
		" AND ($2='' OR op.task_id=$2) ORDER BY op.issued_at DESC,op.id LIMIT 40", site, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]SEOReleaseSummary, 0)
	for rows.Next() {
		op, err := scanSEORelease(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, op.Summary)
	}
	return result, rows.Err()
}

func readReleaseDue(ctx context.Context, d workflowQueryer, site, task string) ([]SEOReleaseDue, error) {
	rows, err := d.QueryContext(ctx, `SELECT schedule.operation_id,schedule.hours_after,versions.revision,schedule.due_at,
  COALESCE(run.task_id,''),COALESCE(next.task_id,''),COALESCE(task.state,''),observed.record,
  COALESCE(recovery.record,admission.record)
FROM seo.release_monitor_schedules schedule
JOIN seo.release_operations op ON (op.site_id,op.id)=(schedule.site_id,schedule.operation_id)
CROSS JOIN LATERAL (
 SELECT 1 AS revision UNION
 SELECT r.revision FROM seo.release_monitor_runs r
 WHERE (r.site_id,r.operation_id,r.hours_after)=(schedule.site_id,schedule.operation_id,schedule.hours_after)
) versions
LEFT JOIN seo.release_monitor_runs run
   ON (run.site_id,run.operation_id,run.hours_after,run.revision)=(schedule.site_id,schedule.operation_id,schedule.hours_after,versions.revision)
LEFT JOIN seo.tasks task ON (task.site_id,task.id)=(run.site_id,run.task_id)
LEFT JOIN seo.release_monitor_observations observed
   ON (observed.site_id,observed.operation_id,observed.hours_after,observed.revision)=(schedule.site_id,schedule.operation_id,schedule.hours_after,versions.revision)
LEFT JOIN seo.release_monitor_replans next
   ON (next.site_id,next.operation_id,next.hours_after,next.observation_revision)=(schedule.site_id,schedule.operation_id,schedule.hours_after,versions.revision)
LEFT JOIN LATERAL (`+seoHostRecoverySelect+`
 WHERE stage.site_id=run.site_id AND stage.seo_task_id=run.task_id AND stage.stage_type='monitor' AND stage.current_attempt
) recovery ON true
LEFT JOIN LATERAL (
 SELECT jsonb_build_object('status',CASE WHEN a.next_attempt_at IS NULL THEN 'monitor_admission_stopped'
   ELSE 'retry_waiting' END,'attempts',a.attempt,'next_attempt_at',a.next_attempt_at,'last_error',a.reason) AS record
 FROM seo.release_monitor_admission_attempts a
 WHERE (a.site_id,a.operation_id,a.hours_after,a.revision)=(schedule.site_id,schedule.operation_id,schedule.hours_after,versions.revision)
   AND (NOT a.replan AND run.task_id IS NULL OR a.replan AND next.task_id IS NULL)
   AND NOT EXISTS (SELECT 1 FROM seo.release_monitor_runs newer
       WHERE (newer.site_id,newer.operation_id,newer.hours_after)=(schedule.site_id,schedule.operation_id,schedule.hours_after)
       AND newer.revision>versions.revision)
 ORDER BY a.recorded_at DESC,a.attempt DESC LIMIT 1
) admission ON true
WHERE schedule.site_id=$1 AND ($2='' OR op.task_id=$2 OR run.task_id=$2 OR next.task_id=$2)
ORDER BY schedule.due_at DESC,schedule.operation_id,versions.revision DESC LIMIT 48`, site, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]SEOReleaseDue, 0)
	for rows.Next() {
		var item SEOReleaseDue
		var raw, recovery []byte
		if err := rows.Scan(&item.Operation, &item.Hours, &item.Revision, &item.Due, &item.Task, &item.NextTask, &item.Status, &raw, &recovery); err != nil {
			return nil, err
		}
		if len(recovery) > 0 {
			if err := json.Unmarshal(recovery, &item.Recovery); err != nil {
				return nil, err
			}
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &item.Observation); err != nil {
				return nil, err
			}
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (x *SEOBridgeTx) ReleaseWorkspace(canManage bool) (SEOReleaseWorkspace, error) {
	out := SEOReleaseWorkspace{CanManage: canManage}
	var err error
	if canManage {
		out.Policy, err = x.ReleasePolicy()
		if err != nil {
			return out, err
		}
	}
	out.Releases, err = readReleaseSummaries(x.ctx, x.q, x.Site.ID, "")
	if err == nil {
		out.Monitoring, err = readReleaseDue(x.ctx, x.q, x.Site.ID, "")
	}
	return out, err
}

func (d *DB) addSEOReleaseDetails(ctx context.Context, task *SEOSharedTask) error {
	var a SEOApprovalStatus
	err := d.QueryRowContext(ctx, `SELECT a.id,a.version,a.expires_at,LEAST(r.revoked_at,next.revoked_at)
FROM seo.autonomous_approvals a
LEFT JOIN seo.autonomous_approval_revocations r ON (r.site_id,r.approval_id)=(a.site_id,a.id)
LEFT JOIN LATERAL (SELECT min(created_at) AS revoked_at FROM seo.autonomous_policy_versions
                   WHERE site_id=a.site_id AND revision>a.policy_revision) next ON true
WHERE (a.site_id,a.task_id)=($1,$2)`, task.SiteID, task.ID).Scan(&a.ID, &a.Version, &a.Expires, &a.Revoked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		task.AutonomousApproval = &a
	}
	task.Releases, err = readReleaseSummaries(ctx, d, task.SiteID, task.ID)
	if err != nil {
		return err
	}
	task.Monitoring, err = readReleaseDue(ctx, d, task.SiteID, task.ID)
	return err
}
