package db

import (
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
	if r.Impact != nil && len(r.Impact.Routes) > templateproof.BatchSize {
		r.BatchContract = seoTemplateBatchContract
	}
}

func (run SEOTemplateImplementationRun) UsesBatchedEvidence() bool {
	return run.BatchContract == seoTemplateBatchContract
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

func decodeSEOTemplatePreviewBatch(raw []byte) (seoTemplatePreviewBatch, error) {
	var b seoTemplatePreviewBatch
	err := json.Unmarshal(raw, &b)
	return b, err
}
