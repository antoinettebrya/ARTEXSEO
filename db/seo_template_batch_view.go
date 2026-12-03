package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type SEOTemplateBatchView struct {
	RouteCount       int                         `json:"route_count"`
	Unresolved       int                         `json:"unresolved_count"`
	DirectoryVersion string                      `json:"directory_version"`
	Coverage         string                      `json:"coverage"`
	Total            int                         `json:"total_batches"`
	Phases           []SEOTemplateBatchPhaseView `json:"phases"`
}

type SEOTemplateBatchPhaseView struct {
	Phase     string     `json:"phase"`
	Completed int        `json:"completed_batches"`
	State     string     `json:"state"`
	Reason    string     `json:"reason,omitempty"`
	NextAt    *time.Time `json:"next_attempt_at,omitempty"`
}

func (d *DB) seoTemplateBatchView(ctx context.Context, task *SEOSharedTask, view *SEOWorkflowView) (*SEOTemplateBatchView, error) {
	run, err := readSEOTemplateImplementationRun(ctx, d, task.SiteID, task.ID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !run.UsesBatchedEvidence() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := &SEOTemplateBatchView{RouteCount: len(run.Policy.Routes), Unresolved: len(run.Impact.Unresolved),
		DirectoryVersion: run.Impact.DirectoryVersion, Coverage: run.Impact.Coverage, Total: len(run.RouteBatches())}
	var preview, visual, apply, restore int
	err = d.QueryRowContext(ctx, `WITH candidate AS (
 SELECT revision,candidate_sha256 FROM seo.template_candidates WHERE (site_id,task_id)=($1,$2) ORDER BY revision DESC LIMIT 1
)
SELECT (SELECT count(*) FROM seo.template_preview_batches b JOIN candidate c USING(revision)
 WHERE (b.site_id,b.task_id,b.graph_revision)=($1,$2,$3)),
 (SELECT count(*) FROM seo.template_visual_attempts a JOIN candidate c USING(candidate_sha256)
 JOIN seo.template_visual_results r ON (r.site_id,r.attempt_id)=(a.site_id,a.id)
 WHERE (a.site_id,a.task_id)=($1,$2) AND a.batch_number>0 AND r.record->>'status'='passed'),
 (SELECT count(DISTINCT batch_number) FROM seo.template_readback_batches b
 WHERE (b.site_id,b.task_id,b.generation)=($1,$2,$3) AND b.action='apply' AND b.result='verified'),
 (SELECT count(DISTINCT batch_number) FROM seo.template_readback_batches b
 WHERE (b.site_id,b.task_id,b.generation)=($1,$2,$3) AND b.action='restore' AND b.result='verified')`,
		task.SiteID, task.ID, view.Revision).Scan(&preview, &visual, &apply, &restore)
	if err != nil {
		return nil, err
	}
	phase := func(name, kind string, completed int) SEOTemplateBatchPhaseView {
		p := SEOTemplateBatchPhaseView{Phase: name, Completed: completed, State: "waiting"}
		for _, stage := range view.Stages {
			if !stage.Current || stage.Type != kind {
				continue
			}
			p.State, p.NextAt, p.Reason = stage.State, stage.NextAttemptAt, stage.LastRetryReason
			if stage.Output != nil && stage.Output.Error != "" {
				p.Reason = stage.Output.Error
				var result struct{ Reason string }
				if json.Unmarshal(stage.Output.Result, &result) == nil && result.Reason != "" {
					p.Reason = result.Reason
				}
			}
		}
		if completed == out.Total {
			p.State, p.NextAt, p.Reason = "succeeded", nil, ""
		}
		return p
	}
	out.Phases = append(out.Phases, phase("preview", SEOTemplatePreviewStage, preview), phase("visual", SEOTemplateVisualStage, visual))
	if run.Policy.AutoPublish {
		published := phase("apply", SEOTemplatePublishStage, apply)
		var restored *SEOTemplateBatchPhaseView
		for _, dispatch := range view.TemplateDispatch {
			if dispatch.Action == "apply" {
				published = seoTemplateBatchDispatchView(published, dispatch)
			} else if dispatch.Action == "restore" {
				value := seoTemplateBatchDispatchView(phase("restore", SEOTemplatePublishStage, restore), dispatch)
				restored = &value
			}
		}
		out.Phases = append(out.Phases, published)
		if restored != nil {
			out.Phases = append(out.Phases, *restored)
		}
	}
	return out, nil
}

func seoTemplateBatchDispatchView(phase SEOTemplateBatchPhaseView, dispatch SEOTemplateDispatchView) SEOTemplateBatchPhaseView {
	phase.State = dispatch.State
	if dispatch.Reason != "" {
		phase.Reason = dispatch.Reason
	}
	switch dispatch.State {
	case "reserved", "sending", "not_sent", "delivery_unknown", "readback_pending":
		if dispatch.NextAt != nil {
			phase.NextAt = dispatch.NextAt
		}
	default:
		phase.NextAt = nil
	}
	return phase
}
