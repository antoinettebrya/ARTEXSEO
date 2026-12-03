package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
)

const seoTemplateBatchContract = templateproof.Contract
const SEOTemplateBatchPending = "template_batch_pending"

var ErrSEOTemplateBatchExpired = errors.New("template_batch_evidence_expired")

const seoTemplateBatchLifetime = 20 * time.Minute

type SEOTemplateModelImpact struct {
	Digest           string `json:"impact_manifest_sha256"`
	RouteCount       int    `json:"route_count"`
	DirectoryVersion string `json:"directory_version"`
}

func (r *SEOTemplateImplementationRequest) EnableBatchedEvidence() {
	r.BatchContract = r.expectedBatchContract()
}

func (r SEOTemplateImplementationRequest) expectedBatchContract() string {
	if r.Impact == nil || len(r.Impact.Routes) <= templateproof.BatchSize {
		return ""
	}
	if len(r.Impact.Routes) > templateproof.MaxRoutes {
		return templateproof.LargeContract
	}
	return seoTemplateBatchContract
}

func (run SEOTemplateImplementationRun) UsesBatchedEvidence() bool {
	return run.BatchContract == seoTemplateBatchContract || run.BatchContract == templateproof.LargeContract
}

func (run SEOTemplateImplementationRun) batchEvidenceWindow() time.Duration {
	if run.Policy.BatchWindowMinutes > 0 {
		return time.Duration(run.Policy.BatchWindowMinutes) * time.Minute
	}
	return seoTemplateBatchLifetime
}

func (run SEOTemplateImplementationRun) workflowPaths() []string {
	return run.Policy.Routes[:min(len(run.Policy.Routes), seoMaxTaskPaths)]
}

func (run SEOTemplateImplementationRun) RouteBatches() [][]string {
	if !run.UsesBatchedEvidence() {
		return [][]string{run.Policy.Routes}
	}
	return slices.Collect(slices.Chunk(run.Policy.Routes, templateproof.BatchSize))
}

type seoTemplatePreviewBatch struct {
	Number             int                     `json:"batch_number"`
	Routes             []string                `json:"routes"`
	Proof              SEOTemplatePreviewProof `json:"proof"`
	Policy             int                     `json:"policy_revision"`
	Connection         string                  `json:"connection_id"`
	ConnectionRevision int                     `json:"connection_revision"`
	Installation       string                  `json:"installation_id"`
	Source             string                  `json:"source_sha256"`
	ValidUntilMS       int64                   `json:"valid_until_ms"`
}

func (b seoTemplatePreviewBatch) digest() string {
	return wordpress.Digest(b)
}

func (b seoTemplatePreviewBatch) matches(run *SEOTemplateImplementationRun, number int, candidate, target string, now time.Time) bool {
	routes := run.RouteBatches()
	return number > 0 && number <= len(routes) && b.Number == number && slices.Equal(b.Routes, routes[number-1]) &&
		b.Policy == run.PolicyRevision && b.Connection == run.Connection && b.ConnectionRevision == run.ConnectionRevision &&
		b.Source == run.SourceHash && b.Installation == run.Impact.Installation && b.Proof.ImpactManifest == run.ImpactDigest() &&
		b.Proof.Candidate == candidate && b.Proof.Target == target && b.ValidUntilMS > now.UnixMilli()
}

func seoTemplateWorkflowRouteCount(ctx context.Context, q seoReadRow, task lockedSEOWorkflow) (int, error) {
	var count int
	err := q.QueryRowContext(ctx, `SELECT COALESCE((SELECT jsonb_array_length(record#>'{impact,routes}')
FROM seo.template_implementation_runs WHERE (site_id,task_id)=($1,$2) AND record->>'batch_contract'=$3),0)`,
		task.site, task.task, templateproof.LargeContract).Scan(&count)
	return count, err
}

// SEOTemplateLargeScope identifies opted-in work through the frozen run.
func (d *DB) SEOTemplateLargeScope(ctx context.Context, site, task string) (bool, error) {
	count, err := seoTemplateWorkflowRouteCount(ctx, d, lockedSEOWorkflow{site: site, task: task})
	return count > templateproof.MaxRoutes, err
}

func decodeSEOTemplatePreviewBatch(raw []byte) (seoTemplatePreviewBatch, error) {
	var b seoTemplatePreviewBatch
	err := json.Unmarshal(raw, &b)
	return b, err
}
