package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type SEONativeTemplateReadback struct {
	Result          string     `json:"result"`
	Reason          string     `json:"reason"`
	MismatchCount   int        `json:"mismatch_count,omitempty"`
	FirstMismatchAt *time.Time `json:"first_mismatch_at,omitempty"`
	ObservedAt      time.Time  `json:"observed_at"`
}

func (r SEONativeTemplateReadback) PersistentMismatch() bool {
	return r.Result == "mismatch" && r.MismatchCount >= 3 && r.FirstMismatchAt != nil &&
		r.ObservedAt.Sub(*r.FirstMismatchAt) >= 20*time.Second
}

// RecordSEONativeTemplateReadback observes a confirmed receipt at most once
// per host attempt. Only consecutive readable mismatches establish a stable
// discrepancy. The original task lease also fences any resumed observation.
func (d *DB) RecordSEONativeTemplateReadback(ctx context.Context, shared, intent int64, token, operation, result, reason string) (SEONativeTemplateReadback, error) {
	var out SEONativeTemplateReadback
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return out, err
	}
	defer tx.Close()
	_, err = tx.q.ExecContext(ctx, `INSERT INTO seo.template_native_readback_observations(site_id,operation_id,stage_id,result,reason)
SELECT release.site_id,release.operation_id,stage.id,$5,$6
FROM seo.template_native_releases release
JOIN seo.task_stages stage ON (stage.site_id,stage.seo_task_id)=(release.site_id,release.task_id)
WHERE (release.site_id,release.task_id,release.operation_id)=($1,$2,$3)
  AND stage.shared_intent_id=$4 AND stage.current_attempt
ON CONFLICT DO NOTHING`, task.site, task.task, operation, intent, result, reason)
	if err != nil {
		return out, err
	}
	err = tx.q.QueryRowContext(ctx, `SELECT observation.result,observation.reason,observation.observed_at,
       mismatch.total,mismatch.first_at
FROM seo.template_native_readback_observations observation
JOIN seo.task_stages stage ON stage.id=observation.stage_id
CROSS JOIN LATERAL (
    SELECT count(*) AS total,min(candidate.observed_at) AS first_at
    FROM seo.template_native_readback_observations candidate
    WHERE (candidate.site_id,candidate.operation_id)=(observation.site_id,observation.operation_id)
      AND candidate.result='mismatch' AND candidate.observed_at<=observation.observed_at
      AND candidate.observed_at>COALESCE((
          SELECT max(other.observed_at) FROM seo.template_native_readback_observations other
          WHERE (other.site_id,other.operation_id)=(candidate.site_id,candidate.operation_id)
            AND other.observed_at<=observation.observed_at AND other.result<>'mismatch'
      ),'-infinity'::timestamptz)
) mismatch
WHERE (observation.site_id,observation.operation_id)=($1,$2) AND stage.shared_intent_id=$3`,
		task.site, operation, intent).Scan(&out.Result, &out.Reason, &out.ObservedAt, &out.MismatchCount, &out.FirstMismatchAt)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrSEOTaskInactive
	}
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}
