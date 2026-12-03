package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

func (d *DB) getSEOWorkflowView(ctx context.Context, task *SEOSharedTask) (*SEOWorkflowView, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+workflowStageColumns+`,seo.workflow_revision,
retry.ready_at,COALESCE(retry.reason,''),COALESCE(retry.category,'')
FROM seo.task_stages stage JOIN seo.tasks seo ON seo.shared_task_id=stage.shared_task_id
LEFT JOIN seo.host_stage_retries retry ON retry.stage_id=stage.id
WHERE stage.site_id=$1 AND stage.seo_task_id=$2 ORDER BY stage.created_at,stage.stage_key,stage.revision`, task.SiteID, task.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	view := &SEOWorkflowView{Stages: []SEOWorkflowStage{}}
	var hasUnknown, hasReleaseUnknown, hasFailure, needsReplan bool
	var hostStatus string
	var templatePublish, templateImplementation bool
	for rows.Next() {
		var retry SEOWorkflowStage
		stage, input, err := scanSEOWorkflowStage(rows, &view.Revision, &retry.NextAttemptAt, &retry.LastRetryReason, &retry.retryCategory)
		if err != nil {
			return nil, err
		}
		stage.NextAttemptAt, stage.LastRetryReason, stage.retryCategory = retry.NextAttemptAt, retry.LastRetryReason, retry.retryCategory
		templatePublish = templatePublish || stage.Type == SEOTemplatePublishStage
		templateImplementation = templateImplementation || stage.Type == SEOTemplateImplementationStage
		if input != nil {
			stage.Tools = input.Tools
			for i := range stage.Tools {
				stage.Tools[i].Data = nil
			}
			for name := range input.Skills {
				stage.Skills = append(stage.Skills, name)
			}
			slices.Sort(stage.Skills)
		}
		if stage.Output != nil {
			usage := stage.Output.Usage
			view.Usage.InputTokens += usage.InputTokens
			view.Usage.OutputTokens += usage.OutputTokens
			view.Usage.CacheReadTokens += usage.CacheReadTokens
			view.Usage.CacheWriteTokens += usage.CacheWriteTokens
			if usage.CostEUR != nil {
				if view.Usage.CostEUR == nil {
					view.Usage.CostEUR = new(float64)
				}
				*view.Usage.CostEUR += *usage.CostEUR
			}
		}
		if stage.Current {
			if isSEOHostStage(stage.Type) {
				hostStatus = seoHostWorkflowStatus(stage)
			}
			hasUnknown = hasUnknown || stage.State == "unknown"
			hasReleaseUnknown = hasReleaseUnknown || stage.Type == SEOReleaseStage && stage.State == "unknown"
			hasFailure = hasFailure || stage.State == "failed"
			if stage.Type == "summary" && stage.State == "succeeded" && stage.Output != nil {
				view.Report = stage.Output.Result
				needsReplan = stage.Output.NeedsReplan
			}
		}
		view.Stages = append(view.Stages, stage)
	}
	switch {
	case hostStatus != "":
		view.Recovery = hostStatus
	case hasReleaseUnknown:
		view.Recovery = "wordpress_delivery_unknown"
	case hasUnknown:
		view.Recovery = "model_delivery_unknown"
	case task.State == "failed" || task.State == "completed":
		// Terminal tasks have no recovery actions.
	case hasFailure:
		view.Recovery = "stage_failed"
	case needsReplan:
		view.Recovery = "replan_requested"
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if templatePublish {
		view.TemplateDispatch, err = d.templateDispatchView(ctx, task.SiteID, task.ID)
		if err == nil {
			view.TemplateWorkers, err = d.SEOTemplateWorkerViews(ctx, task.SiteID, task.ID)
		}
	}
	if err == nil && templateImplementation {
		view.TemplateBatches, err = d.seoTemplateBatchView(ctx, task, view)
	}
	return view, err
}

func seoHostWorkflowStatus(stage SEOWorkflowStage) string {
	if stage.NextAttemptAt != nil {
		switch stage.State {
		case "waiting":
			if stage.Type == SEOMonitorStage {
				return "monitor_retry_waiting"
			}
			return stage.retryCategory
		case "running":
			return "recovering"
		}
	}
	if stage.Output == nil {
		return ""
	}
	switch stage.Output.Error {
	case "wordpress_recovery_exhausted", "monitor_recovery_exhausted", "wordpress_recovery_stopped",
		"wordpress_readback_conflict":
		return stage.Output.Error
	}
	if stage.Type == SEOReleaseStage {
		var result SEOReleaseSummary
		if json.Unmarshal(stage.Output.Result, &result) == nil {
			switch result.Status {
			case "blocked", "denied", "revoked", "not_executed":
				return "wordpress_release_blocked"
			}
		}
	}
	return ""
}

// ReviseSEOWorkflow changes the graph only at a quiescent boundary. It never
// retries an uncertain dispatch, changes a completed stage, or creates a new
// top-level task. The shared scheduler retains ownership of pause and resume.
func (d *DB) ReviseSEOWorkflow(ctx context.Context, site, task string, shared int64, action, stageID string, expected int) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	w, err := lockSEOWorkflow(ctx, tx, shared)
	if err != nil {
		return err
	}
	if w.site != site || w.task != task {
		return ErrSEOTaskNotFound
	}
	if w.content != nil || w.generation != expected || w.status != "running" || w.queued || w.due {
		return ErrSEOTaskInactive
	}
	var active, unsettled, needsAction bool
	err = tx.QueryRowContext(ctx, `SELECT site.status='active',
EXISTS(SELECT 1 FROM seo.task_stages WHERE shared_task_id=$2 AND current_attempt AND state IN ('running','unknown')),
EXISTS(SELECT 1 FROM seo.task_stages WHERE shared_task_id=$2 AND current_attempt
       AND (state='failed' OR output_snapshot->>'needs_replan'='true'))
FROM seo.sites site WHERE id=$1 FOR SHARE`, site, shared).Scan(&active, &unsettled, &needsAction)
	if err != nil {
		return err
	}
	if !active {
		return ErrSEOSitePaused
	}
	if unsettled || !needsAction {
		return ErrSEOTaskInactive
	}
	switch action {
	case "retry_stage":
		err = retrySEOWorkflowStage(ctx, tx, w, stageID)
	case "replan":
		err = replanSEOWorkflow(ctx, tx, w)
	default:
		err = ErrSEOTaskInput
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func retrySEOWorkflowStage(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stageID string) error {
	if !seoWorkflowUUID.MatchString(stageID) {
		return ErrSEOTaskInput
	}
	old, _, err := scanSEOWorkflowStage(tx.QueryRowContext(ctx, `SELECT `+workflowStageColumns+` FROM seo.task_stages stage
WHERE stage.shared_task_id=$1 AND stage.id=$2 AND stage.current_attempt AND stage.state='failed' AND stage.revision<3
FOR UPDATE`, w.shared, stageID))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOTaskInactive
	}
	if err != nil {
		return err
	}
	if old.Model == nil || old.Output == nil || old.Output.Error == "task_budget_exhausted" {
		return ErrSEOTaskInactive
	}
	if _, err := tx.ExecContext(ctx, `UPDATE seo.task_stages SET current_attempt=false WHERE id=$1`, old.ID); err != nil {
		return err
	}
	return insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0,
		old.Type, old.Generation, old.Revision+1, old.Definition, *old.Model)
}

func replanSEOWorkflow(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow) error {
	if w.generation >= 3 {
		return ErrSEOTaskInactive
	}
	var modelsJSON, record []byte
	if err := tx.QueryRowContext(ctx, `SELECT workflow_models,record FROM seo.tasks WHERE shared_task_id=$1`,
		w.shared).Scan(&modelsJSON, &record); err != nil {
		return err
	}
	var models map[string]SEOModelSnapshot
	var task SEOTaskDetails
	if err := json.Unmarshal(modelsJSON, &models); err != nil {
		return err
	}
	if err := json.Unmarshal(record, &task); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT stage_key FROM seo.task_stages WHERE shared_task_id=$1 AND current_attempt
AND state='succeeded' AND stage_type IN ('master','specialist') ORDER BY stage_key`, w.shared)
	if err != nil {
		return err
	}
	var dependencies []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		dependencies = append(dependencies, key)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if !slices.Contains(dependencies, "master") {
		return ErrSEOTaskInactive
	}
	if err := stopSEOWorkflowStages(ctx, tx, w.shared, w.exploration, "superseded"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE seo.task_stages SET current_attempt=false
WHERE shared_task_id=$1 AND current_attempt AND (state<>'succeeded' OR stage_type IN ('plan','summary'))`, w.shared); err != nil {
		return err
	}
	generation := w.generation + 1
	if _, err := tx.ExecContext(ctx, `UPDATE seo.tasks SET workflow_revision=$2 WHERE shared_task_id=$1`, w.shared, generation); err != nil {
		return err
	}
	plan := workflowSystemStage("plan", SEOPlanningRole, "Replan work around completed stages and missing evidence",
		task.Scope.Paths, generation, dependencies)
	return insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0, "plan", generation, 1, plan, models[plan.Role])
}
