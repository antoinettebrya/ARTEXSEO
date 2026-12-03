package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
)

const workflowStageColumns = `stage.id::text, stage.stage_key, stage.shared_intent_id, stage.role_key, stage.stage_type, stage.state,
stage.graph_revision, stage.revision, stage.current_attempt, stage.definition, to_jsonb(stage.depends_on),
stage.model_snapshot, stage.dispatch, stage.input_snapshot, stage.output_snapshot,
COALESCE(stage.input_hash,''), COALESCE(stage.output_hash,''), stage.created_at, stage.started_at, stage.completed_at, stage.budget_snapshot`

func scanSEOWorkflowStage(row interface{ Scan(...any) error }, extra ...any) (SEOWorkflowStage, *SEOWorkflowInput, error) {
	var stage SEOWorkflowStage
	var model, definition, dependencies, dispatch, input, output, budget []byte
	fields := []any{&stage.ID, &stage.Key, &stage.Intent, &stage.Role, &stage.Type, &stage.State,
		&stage.Generation, &stage.Revision, &stage.Current, &definition, &dependencies,
		&model, &dispatch, &input, &output, &stage.InputHash, &stage.OutputHash, &stage.CreatedAt, &stage.StartedAt, &stage.CompletedAt, &budget}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return stage, nil, err
	}
	var executionInput *SEOWorkflowInput
	for _, field := range []struct {
		raw []byte
		dst any
	}{{definition, &stage.Definition}, {dependencies, &stage.Dependencies}, {model, &stage.Model}, {dispatch, &stage.Dispatch},
		{input, &executionInput}, {output, &stage.Output}, {budget, &stage.Budget}} {
		if len(field.raw) > 0 {
			if err := json.Unmarshal(field.raw, field.dst); err != nil {
				return stage, nil, err
			}
		}
	}
	return stage, executionInput, nil
}

type lockedSEOWorkflow struct {
	site, task, status  string
	shared, exploration int64
	generation          int
	paused, queued, due bool
	content             *SEOContentRun
}

func lockSEOWorkflow(ctx context.Context, tx *sql.Tx, shared int64) (lockedSEOWorkflow, error) {
	w := lockedSEOWorkflow{shared: shared}
	var content []byte
	err := tx.QueryRowContext(ctx, `SELECT seo.site_id,seo.id,seo.workflow_revision,task.exploration_id,
task.status,task.paused,task.queued,
COALESCE(task.deadline_at <= clock_timestamp(),false) AND NOT EXISTS(
 SELECT 1 FROM seo.template_dispatches recover WHERE (recover.site_id,recover.task_id)=(seo.site_id,seo.id)
 AND recover.recover_until>clock_timestamp() AND EXISTS (SELECT 1 FROM seo.task_stages stage
 WHERE stage.shared_task_id=task.id AND stage.stage_type='template_publish' AND stage.current_attempt
 AND stage.state IN ('running','waiting'))),content.record
FROM public.tasks task JOIN seo.tasks seo ON seo.shared_task_id=task.id
LEFT JOIN seo.autonomous_content_runs content ON (content.site_id,content.task_id)=(seo.site_id,seo.id)
WHERE task.id=$1 AND task.task_domain='seo' AND seo.kind='workflow' AND task.archived_at IS NULL AND task.deleted_at IS NULL
FOR UPDATE OF task`, shared).Scan(&w.site, &w.task, &w.generation, &w.exploration, &w.status, &w.paused, &w.queued, &w.due, &content)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSEOTaskInactive
	}
	if err == nil && len(content) > 0 {
		err = json.Unmarshal(content, &w.content)
	}
	return w, err
}

func (w lockedSEOWorkflow) running() bool {
	return w.status == "running" && !w.paused && !w.queued && !w.due
}

// Dependencies name a current attempt within this same shared task. The row
// lock on the top-level task serializes graph updates with every claim.
const workflowDependenciesReady = `NOT EXISTS (
    SELECT 1 FROM unnest(stage.depends_on) AS dependency(name)
    WHERE NOT EXISTS (SELECT 1 FROM seo.task_stages prior
        WHERE prior.shared_task_id=stage.shared_task_id AND prior.stage_key=dependency.name
          AND prior.current_attempt AND prior.state='succeeded')
)`

func (d *DB) ClaimSEOWorkflowIntent(ctx context.Context, shared int64, owner string) (int64, string, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback()
	w, err := lockSEOWorkflow(ctx, tx, shared)
	if errors.Is(err, ErrSEOTaskInactive) || err == nil && !w.running() {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	var intent int64
	err = tx.QueryRowContext(ctx, `SELECT stage.shared_intent_id FROM seo.task_stages stage
JOIN public.exploration_nodes node ON node.id=stage.shared_intent_id AND node.exploration_id=$2
LEFT JOIN seo.host_stage_retries retry ON retry.stage_id=stage.id
WHERE stage.shared_task_id=$1 AND stage.current_attempt AND stage.state IN ('waiting','running') AND node.state='open'
AND node.kind='intent' AND (retry.stage_id IS NULL OR retry.ready_at<=clock_timestamp()) AND `+workflowDependenciesReady+`
ORDER BY stage.priority DESC,stage.created_at,stage.stage_key LIMIT 1`, shared, w.exploration).Scan(&intent)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	token, err := claimOpenIntent(ctx, tx, w.exploration, intent, owner)
	if err != nil || token == "" {
		return 0, "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE seo.task_stages SET state='running',started_at=COALESCE(started_at,clock_timestamp())
WHERE shared_task_id=$1 AND shared_intent_id=$2`, shared, intent); err != nil {
		return 0, "", err
	}
	return intent, token, tx.Commit()
}

func (d *DB) LoadSEOWorkflowStage(ctx context.Context, shared, intent int64) (SEOClaimedWorkflowStage, error) {
	run := SEOClaimedWorkflowStage{SharedTaskID: shared}
	var record, models, content []byte
	row := d.QueryRowContext(ctx, `SELECT `+workflowStageColumns+`,
seo.id,seo.site_id,seo.site_profile_version,seo.created_at,seo.record,seo.workflow_models,site.status='active',task.exploration_id,content.record
FROM seo.task_stages stage JOIN seo.tasks seo ON seo.shared_task_id=stage.shared_task_id
JOIN seo.sites site ON site.id=stage.site_id JOIN public.tasks task ON task.id=stage.shared_task_id
LEFT JOIN seo.autonomous_content_runs content ON (content.site_id,content.task_id)=(seo.site_id,seo.id)
WHERE stage.shared_task_id=$1 AND stage.shared_intent_id=$2 AND stage.current_attempt AND stage.state='running'`, shared, intent)
	stage, input, err := scanSEOWorkflowStage(row, &run.TaskID, &run.SiteID, &run.SiteProfileVersion, &run.SEOTaskStage.CreatedAt,
		&record, &models, &run.SiteActive, &run.Exploration, &content)
	if err != nil {
		return run, err
	}
	run.SEOWorkflowStage, run.Input = stage, input
	run.Dispatched = stage.Dispatch != nil
	if err := json.Unmarshal(record, &run.SEOTaskDetails); err != nil {
		return run, err
	}
	if err := json.Unmarshal(models, &run.Models); err != nil {
		return run, err
	}
	if len(content) > 0 {
		if err := json.Unmarshal(content, &run.Content); err != nil {
			return run, err
		}
	}
	run.Previous, err = readWorkflowDependencies(ctx, d, shared, stage.Dependencies)
	return run, err
}

type workflowQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readWorkflowDependencies(ctx context.Context, queryer workflowQueryer, shared int64, dependencies []string) ([]SEOWorkflowStage, error) {
	if len(dependencies) == 0 {
		return nil, nil
	}
	rows, err := queryer.QueryContext(ctx, `SELECT `+workflowStageColumns+` FROM seo.task_stages stage
WHERE stage.shared_task_id=$1 AND stage.current_attempt AND stage.state='succeeded' AND stage.stage_key=ANY($2::text[])
ORDER BY stage.created_at,stage.stage_key`, shared, dependencies)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stored []SEOWorkflowStage
	for rows.Next() {
		stage, _, err := scanSEOWorkflowStage(rows)
		if err != nil {
			return nil, err
		}
		stored = append(stored, stage)
	}
	if len(stored) != len(dependencies) && rows.Err() == nil {
		return nil, ErrSEOTaskInactive
	}
	return stored, rows.Err()
}

func lockWorkflowIntent(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, intent int64, token string) (SEOWorkflowStage, error) {
	if !w.running() {
		return SEOWorkflowStage{}, ErrSEOTaskInactive
	}
	stage, _, err := scanSEOWorkflowStage(tx.QueryRowContext(ctx, `SELECT `+workflowStageColumns+`
FROM seo.task_stages stage JOIN public.exploration_nodes node ON node.id=stage.shared_intent_id
WHERE stage.shared_task_id=$1 AND stage.current_attempt AND stage.state='running' AND node.id=$2
AND node.exploration_id=$3 AND node.state='running' AND node.unclaim_token=$4
AND node.last_heartbeat_at >= clock_timestamp() - $5 * INTERVAL '1 second' AND `+workflowDependenciesReady+`
FOR UPDATE OF stage,node`, w.shared, intent, w.exploration, token, IntentClaimTTL.Seconds()))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrIntentClaimLost
	}
	return stage, err
}

func lockSEOWorkflowRole(ctx context.Context, tx *sql.Tx, key string) error {
	role := "worker"
	switch key {
	case SEOMasterRole:
		role = "main"
	case SEOPlanningRole:
		role = "planner"
	}
	var id int64
	return tx.QueryRowContext(ctx, `SELECT id FROM public.agents WHERE key=$1 AND role=$2 AND agent_domain='seo'
AND builtin AND enabled AND NOT interactive_shell AND NOT web_search FOR SHARE`, key, role).Scan(&id)
}

func (d *DB) SaveSEOWorkflowInput(ctx context.Context, shared, intent int64, token string, input SEOWorkflowInput) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	w, err := lockSEOWorkflow(ctx, tx, shared)
	if err != nil {
		return err
	}
	stage, err := lockWorkflowIntent(ctx, tx, w, intent, token)
	if err != nil {
		return err
	}
	if stage.InputHash != "" {
		return ErrSEOTaskInactive
	}
	if _, err := tx.ExecContext(ctx, `UPDATE seo.task_stages SET input_snapshot=$2,
input_hash=encode(sha256(convert_to(($2::jsonb)::text,'UTF8')),'hex') WHERE id=$1`, stage.ID, body); err != nil {
		return err
	}
	for _, source := range input.Tools {
		if source.ID == "" {
			continue
		}
		record, err := json.Marshal(struct {
			SEOWorkflowTool
			Stage string `json:"stage_id"`
		}{source, stage.ID})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO seo.evidence(id,site_id,task_id,record) VALUES($1,$2,$3,$4)`,
			source.ID, w.site, w.task, record); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) BeginSEOWorkflowDispatch(ctx context.Context, shared, intent int64, token string, candidate SEOModelCandidate, reserve int) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	w, err := lockSEOWorkflow(ctx, tx, shared)
	if err != nil {
		return err
	}
	stage, err := lockWorkflowIntent(ctx, tx, w, intent, token)
	if err != nil {
		return err
	}
	if stage.Dispatch != nil {
		return ErrSEODispatchUnknown
	}
	if stage.InputHash == "" || reserve <= 0 || reserve > int(stage.Budget.StageTokens) {
		return ErrSEOWorkflowBudget
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT status='active' FROM seo.sites WHERE id=$1 FOR SHARE`, w.site).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrSEOSitePaused
	}
	if IsSEOTopicStage(stage.Type) {
		if err := requireSEOTopicAuthority(ctx, tx, w.site, w.task); err != nil {
			return err
		}
	}
	err = lockSEOWorkflowRole(ctx, tx, stage.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOTaskInactive
	}
	if err != nil {
		return err
	}
	var profile int64
	err = tx.QueryRowContext(ctx, `SELECT profile.id FROM public.llm_profiles profile
JOIN public.llm_profile_versions version ON version.profile_id=profile.id AND version.config_revision=$2
WHERE profile.id=$1 AND profile.seo_revoked_at IS NULL AND EXISTS (
    SELECT 1 FROM seo.task_stages stage, jsonb_array_elements(stage.model_snapshot->'candidates') c
    WHERE stage.id=$3 AND (c->>'profile_id',c->>'profile_revision')=($1::bigint::text,$2::bigint::text)
) FOR SHARE OF profile`, candidate.ProfileID, candidate.ProfileRevision, stage.ID).Scan(&profile)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOModelUnavailable
	}
	if err != nil {
		return err
	}
	var charged int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(COALESCE(actual_tokens,reserved_tokens)),0)
FROM seo.task_stages WHERE shared_task_id=$1`, shared).Scan(&charged); err != nil {
		return err
	}
	if charged+int64(reserve) > int64(stage.Budget.TaskTokens) {
		return ErrSEOWorkflowBudget
	}
	body, err := json.Marshal(candidate)
	if w.content != nil {
		if err := validateSEOReleaseCost(ctx, tx, w.content, reserve, candidate.Price); err != nil {
			return err
		}
		var now time.Time
		now, err = reserveSEOContentDispatch(ctx, tx, w, stage, reserve)
		if errors.Is(err, ErrSEOPageUpdateStale) {
			if recordErr := recordSEOPageUpdateRecheck(ctx, tx, w.site, w.content.PageUpdate.ID, "managed_evidence_changed"); recordErr != nil {
				return recordErr
			}
			if commitErr := tx.Commit(); commitErr != nil {
				return commitErr
			}
			return err
		}
		if err != nil {
			return err
		}
		body, err = json.Marshal(struct {
			SEOModelCandidate
			DispatchedAt time.Time `json:"dispatched_at"`
		}{candidate, now})
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE seo.task_stages SET dispatch=$2,reserved_tokens=$3 WHERE id=$1`, stage.ID, body, reserve); err != nil {
		return err
	}
	return tx.Commit()
}

// FinishSEOWorkflowStage archives one result, releases its shared intent and
// admits a validated next graph in the same fenced transaction.
func (d *DB) FinishSEOWorkflowStage(ctx context.Context, shared, intent int64, token string, out SEOWorkflowOutput) (*SEOTerminalState, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	w, err := lockSEOWorkflow(ctx, tx, shared)
	if err != nil {
		return nil, err
	}
	stage, err := lockWorkflowIntent(ctx, tx, w, intent, token)
	if err != nil {
		return nil, err
	}
	if out.Error == "" && (!isSEOHostStage(stage.Type) && stage.Dispatch == nil || len(out.Result) == 0 || !json.Valid(out.Result)) {
		return nil, ErrSEOTaskInactive
	}
	if stage.Type == "plan" && out.Error == "" {
		if err := materializeSEOWorkflow(ctx, tx, w, stage, out.Result); errors.Is(err, ErrSEOWorkflowPlan) {
			out.Error, out.Result = "invalid_plan", nil
		} else if err != nil {
			return nil, err
		}
	}
	if w.content != nil && stage.Definition.ProposalRevision > 0 && out.Error == "" {
		sealed, err := sealSEOEditorialOutput(ctx, tx, w, stage, out.Result)
		if errors.Is(err, ErrSEOAutonomousConflict) {
			out.Error, out.Result = "invalid_stage_output", nil
		} else if err != nil {
			return nil, err
		} else {
			out.Result = sealed
		}
	}
	if IsSEOTemplateCandidateStage(stage.Type) && out.Error == "" {
		sealed, err := sealSEOTemplateCandidate(ctx, tx, w, stage, out.Result)
		if errors.Is(err, ErrSEOTaskInput) || errors.Is(err, ErrSEOReleaseAuthority) || errors.Is(err, ErrSEOModelIndependence) {
			out.Error, out.Result = err.Error(), nil
		} else if err != nil {
			return nil, err
		} else {
			out.Result = sealed
		}
	}

	state, node := "succeeded", "done"
	if out.Error != "" {
		state, node = "failed", "exhausted"
	}
	if out.Error == "model_delivery_unknown" || out.Error == "wordpress_delivery_unknown" ||
		out.Error == "wordpress_readback_pending" || out.Error == ErrSEOImageDeliveryUnknown.Error() {
		state = "unknown"
	}
	body, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	var actual *int64
	if total := out.Usage.Total(); total > 0 && state != "unknown" {
		actual = &total
	}
	if _, err := tx.ExecContext(ctx, `UPDATE seo.task_stages SET state=$2,output_snapshot=$3,actual_tokens=$4,
output_hash=encode(sha256(convert_to(($3::jsonb)::text,'UTF8')),'hex'),completed_at=clock_timestamp() WHERE id=$1`,
		stage.ID, state, body, actual); err != nil {
		return nil, err
	}
	settled, err := tx.ExecContext(ctx, settleIntentClaimSQL+
		` AND last_heartbeat_at >= clock_timestamp() - $6 * INTERVAL '1 second'`,
		node, intent, w.exploration, token, true, IntentClaimTTL.Seconds())
	if err != nil {
		return nil, err
	}
	if count, err := settled.RowsAffected(); err != nil || count != 1 {
		return nil, ErrIntentClaimLost
	}
	var terminal *SEOTerminalState
	if isSEOHostStage(stage.Type) {
		if out.Error != "" && (stage.Type == SEOTemplatePreviewStage || stage.Type == SEOTemplateVisualStage) {
			repaired, err := continueSEOTemplateRenderRepair(ctx, tx, w, stage, out.Error)
			if err != nil {
				return nil, err
			}
			if repaired {
				return nil, tx.Commit()
			}
		}

		if stage.Type == SEOTemplateVisualStage && out.Error == "" {
			run, err := readSEOTemplateImplementationRun(ctx, tx, w.site, w.task)
			if err != nil {
				return nil, err
			}
			if run.Policy.AutoPublish {
				spec := workflowSystemStage(SEOTemplatePublishStage, SEOWordPressRole, "发布确切已核验主题版本并独立回读",
					stage.Definition.Paths, 1, []string{stage.Key})
				spec.ContractVersion, spec.TokenBudget = seoHostStageContract, 0
				if err := insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0,
					SEOTemplatePublishStage, w.generation, 1, spec, SEOModelSnapshot{}); err != nil {
					return nil, err
				}
				return nil, tx.Commit()
			}
		}
		if stage.Type == SEOTemplatePreviewStage && out.Error == "" {
			revision, err := seoTemplateLatestCandidateRevision(ctx, tx, w.site, w.task)
			if err != nil {
				return nil, err
			}
			spec := workflowSystemStage(SEOTemplateVisualStage, SEOVisualQARole, "用实际截图独立审核页面展示", stage.Definition.Paths, revision, []string{stage.Key})
			spec.ContractVersion, spec.TokenBudget = seoHostStageContract, 0
			if err := insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0,
				SEOTemplateVisualStage, w.generation, 1, spec, SEOModelSnapshot{}); err != nil {
				return nil, err
			}
			return nil, tx.Commit()
		}
		retryLimit, capacity := SEOHostMaxAttempts, 0
		if (stage.Type == SEOTemplatePreviewStage || stage.Type == SEOTemplateVisualStage) && out.Error == SEOTemplateBatchPending {
			retryLimit = 12
		}
		if stage.Type == SEOTemplatePublishStage && out.Retry {
			pending, err := templateRecoveryPending(ctx, tx, w)
			if err != nil {
				return nil, err
			}
			if pending {
				retryLimit = 48
			}
		}
		if out.Retry && (stage.Type == SEOTemplatePreviewStage || stage.Type == SEOTemplateVisualStage || stage.Type == SEOTemplatePublishStage) {
			capacity, err = seoTemplateWorkflowRouteCount(ctx, tx, w)
			if err != nil {
				return nil, err
			}
			if capacity > 0 {
				batches := (capacity + templateproof.BatchSize - 1) / templateproof.BatchSize
				if stage.Type == SEOTemplatePublishStage {
					retryLimit = max(retryLimit, 2*batches+24)
				} else {
					retryLimit = max(retryLimit, batches+9)
				}
			}
		}
		if out.Retry && out.Error != "" && stage.Revision < retryLimit {
			if err := retrySEOHostStage(ctx, tx, w, stage, out, capacity > 0); err != nil {
				return nil, err
			}
			return nil, tx.Commit()
		}
		if stage.Type == SEOImageStage && out.Error == "" {
			terminal, err = finalizeSEOImageStage(ctx, tx, w, stage)
			if err != nil {
				return nil, err
			}
			return terminal, tx.Commit()
		}
		if stage.Type == SEOSearchStage && out.Error == "" {
			var downstream bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.task_stages
WHERE shared_task_id=$1 AND current_attempt AND $2=ANY(depends_on))`, shared, stage.Key).Scan(&downstream); err != nil {
				return nil, err
			}
			if downstream {
				return nil, tx.Commit()
			}
		}
		status := "done"
		if out.Error != "" {
			status = "failed"
		}
		terminal, err = closeSEOWorkflow(ctx, tx, w, status, out.Error)
	} else if IsSEOTopicStage(stage.Type) {
		terminal, err = advanceSEOTopicWorkflow(ctx, tx, w, stage, out)
	} else if IsSEOTemplateCandidateStage(stage.Type) {
		terminal, err = advanceSEOTemplateCandidate(ctx, tx, w, stage, out)
	} else if w.content != nil && (out.Error != "" || stage.Definition.ProposalRevision > 0) {
		terminal, err = advanceSEOContent(ctx, tx, w, stage, out)
	} else if stage.Type == "summary" && state == "succeeded" && !out.NeedsReplan {
		terminal, err = closeSEOWorkflow(ctx, tx, w, "done", "")
	} else {
		var active, unknown bool
		err = tx.QueryRowContext(ctx, `SELECT
EXISTS(SELECT 1 FROM seo.task_stages stage WHERE stage.shared_task_id=$1 AND stage.current_attempt
       AND stage.state IN ('waiting','running') AND `+workflowDependenciesReady+`),
EXISTS(SELECT 1 FROM seo.task_stages WHERE shared_task_id=$1 AND current_attempt AND state='unknown')`, shared).Scan(&active, &unknown)
		if err == nil && !active && unknown {
			terminal, err = closeSEOWorkflow(ctx, tx, w, "failed", "model_delivery_unknown")
		}
	}
	if err != nil {
		return nil, err
	}
	return terminal, tx.Commit()
}

func materializeSEOWorkflow(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, planner SEOWorkflowStage, result json.RawMessage) error {
	var plan SEOWorkflowPlan
	if planner.Generation != w.generation || json.Unmarshal(result, &plan) != nil {
		return ErrSEOWorkflowPlan
	}
	var modelsJSON, record []byte
	if err := tx.QueryRowContext(ctx, `SELECT workflow_models,record FROM seo.tasks WHERE shared_task_id=$1`, w.shared).Scan(&modelsJSON, &record); err != nil {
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
	prior, err := readWorkflowDependencies(ctx, tx, w.shared, planner.Dependencies)
	if err != nil {
		return err
	}
	dependencies := []string{planner.Key}
	var completed []SEOWorkflowStageSpec
	for _, stage := range prior {
		if w.generation == 1 && stage.Type == "master" && stage.Output != nil {
			var master struct {
				Roles []string `json:"roles"`
			}
			if err := json.Unmarshal(stage.Output.Result, &master); err != nil {
				return ErrSEOWorkflowPlan
			}
			for _, spec := range plan.Stages {
				if !slices.Contains(master.Roles, spec.Role) {
					return ErrSEOWorkflowPlan
				}
			}
		}
		if stage.Type == "specialist" {
			completed = append(completed, stage.Definition)
			dependencies = append(dependencies, stage.Key)
		}
	}
	if err := ValidateSEOWorkflowPlan(plan, task.Scope, models, completed); err != nil {
		return err
	}
	for _, role := range seoSpecialistRoles {
		if !slices.ContainsFunc(plan.Stages, func(spec SEOWorkflowStageSpec) bool { return spec.Role == role }) {
			continue
		}
		if err := lockSEOWorkflowRole(ctx, tx, role); errors.Is(err, sql.ErrNoRows) {
			return ErrSEOWorkflowPlan
		} else if err != nil {
			return err
		}
	}
	prefix := fmt.Sprintf("g%d-", w.generation)
	for _, spec := range plan.Stages {
		spec.Key = prefix + spec.Key
		spec.ContractVersion = SEOSpecialistContractVersion
		needs := []string{planner.Key}
		for _, dep := range spec.DependsOn {
			needs = append(needs, prefix+dep)
		}
		spec.DependsOn = needs
		if err := insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0,
			"specialist", w.generation, 1, spec, models[spec.Role]); err != nil {
			return err
		}
		dependencies = append(dependencies, spec.Key)
	}
	if w.content != nil {
		return insertSEOContentStage(ctx, tx, w, "write", 1, dependencies, models[SEOContentRole])
	}
	summary := workflowSystemStage("summary", SEOMasterRole, "Summarize supported results and identify missing evidence",
		task.Scope.Paths, w.generation, dependencies)
	return insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0,
		"summary", w.generation, 1, summary, models[summary.Role])
}

func stopSEOWorkflowStages(ctx context.Context, tx *sql.Tx, shared, exploration int64, reason string) error {
	_, err := tx.ExecContext(ctx, `WITH stopped AS (
    SELECT id,CASE WHEN dispatch IS NULL THEN 'cancelled' ELSE 'unknown' END AS state,
           jsonb_build_object('error',CASE WHEN dispatch IS NULL THEN $2::text ELSE 'model_delivery_unknown' END,
                              'usage','{}'::jsonb) AS output
    FROM seo.task_stages WHERE shared_task_id=$1 AND current_attempt AND state IN ('waiting','running')
), archived AS (
    UPDATE seo.task_stages AS stage SET state=stopped.state,output_snapshot=stopped.output,
      output_hash=encode(sha256(convert_to(stopped.output::text,'UTF8')),'hex'),completed_at=clock_timestamp()
    FROM stopped WHERE stage.id=stopped.id RETURNING stage.shared_intent_id
)
UPDATE public.exploration_nodes SET state='stopped',owner=NULL,unclaim_token=NULL,last_heartbeat_at=NULL,
completed_at=clock_timestamp(),content_version=content_version+1
WHERE exploration_id=$3 AND kind='intent' AND state IN ('open','running') AND id IN (SELECT shared_intent_id FROM archived)`,
		shared, reason, exploration)
	if err != nil {
		return err
	}
	if err := stopSEOTemplateDispatches(ctx, tx, shared, reason); err != nil {
		return err
	}
	return settleSEOReleaseRecovery(ctx, tx, shared, reason)
}

func closeSEOWorkflow(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, status, reason string) (*SEOTerminalState, error) {
	if err := stopSEOWorkflowStages(ctx, tx, w.shared, w.exploration, reason); err != nil {
		return nil, err
	}
	terminal := &SEOTerminalState{Status: status}
	err := tx.QueryRowContext(ctx, `UPDATE public.tasks SET status=$2,end_reason=$3,completed_at=clock_timestamp(),
paused=false,paused_at=NULL,queued=false,queued_at=NULL,queue_mode='' WHERE id=$1 RETURNING completed_at`,
		w.shared, status, reason).Scan(&terminal.CompletedAt)
	return terminal, err
}

func (d *DB) ExpireSEOWorkflow(ctx context.Context, shared int64) (*SEOTerminalState, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	w, err := lockSEOWorkflow(ctx, tx, shared)
	if errors.Is(err, ErrSEOTaskInactive) || err == nil && (!w.due || w.status != "running") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	terminal, err := closeSEOWorkflow(ctx, tx, w, "timeout", "workflow_timeout")
	if err != nil {
		return nil, err
	}
	return terminal, tx.Commit()
}
