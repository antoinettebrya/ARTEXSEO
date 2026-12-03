package db

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestSEOTemplatePreviewBatchMatchesFrozenRun(t *testing.T) {
	now := time.Date(2026, time.December, 3, 8, 0, 0, 0, time.UTC)
	candidate := wordpress.Hash([]byte("candidate"))
	target := wordpress.Hash([]byte("target"))
	var routes []string
	for i := 1; i <= 25; i++ {
		routes = append(routes, fmt.Sprintf("/affected-%02d/", i))
	}
	run := SEOTemplateImplementationRun{
		SEOTemplateImplementationRequest: SEOTemplateImplementationRequest{
			Connection: "connection", ConnectionRevision: 3, PolicyRevision: 2, BatchContract: seoTemplateBatchContract,
			Impact: &SEOTemplateImpactManifest{Installation: "installation", Digest: wordpress.Hash([]byte("full-impact"))},
		},
		Policy: SEOTemplateImplementationSettings{Routes: routes}, SourceHash: wordpress.Hash([]byte("source")),
	}
	batches := run.RouteBatches()
	if len(batches) != 3 || len(batches[0]) != 12 || len(batches[1]) != 12 || len(batches[2]) != 1 {
		t.Fatalf("25 routes must form 12, 12 and 1: %v", batches)
	}
	batch := seoTemplatePreviewBatch{
		Number: 2, Routes: slices.Clone(batches[1]), Policy: run.PolicyRevision,
		Connection: run.Connection, ConnectionRevision: run.ConnectionRevision, Installation: run.Impact.Installation,
		Source: run.SourceHash, ValidUntilMS: now.Add(time.Minute).UnixMilli(),
		Proof: SEOTemplatePreviewProof{Candidate: candidate, Target: target, ImpactManifest: run.ImpactDigest()},
	}
	if !batch.matches(&run, 2, candidate, target, now) {
		t.Fatal("exact unexpired second batch was rejected")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*seoTemplatePreviewBatch)
	}{
		{"borrowed candidate", func(b *seoTemplatePreviewBatch) { b.Proof.Candidate = wordpress.Hash([]byte("another candidate")) }},
		{"changed target", func(b *seoTemplatePreviewBatch) { b.Proof.Target = wordpress.Hash([]byte("another target")) }},
		{"changed source", func(b *seoTemplatePreviewBatch) { b.Source = wordpress.Hash([]byte("new source")) }},
		{"changed manifest", func(b *seoTemplatePreviewBatch) { b.Proof.ImpactManifest = wordpress.Hash([]byte("new impact")) }},
		{"changed installation", func(b *seoTemplatePreviewBatch) { b.Installation = "new installation" }},
		{"changed policy", func(b *seoTemplatePreviewBatch) { b.Policy++ }},
		{"changed connection", func(b *seoTemplatePreviewBatch) { b.Connection = "new connection" }},
		{"changed connection revision", func(b *seoTemplatePreviewBatch) { b.ConnectionRevision++ }},
		{"duplicate batch", func(b *seoTemplatePreviewBatch) { b.Number++ }},
		{"substituted route", func(b *seoTemplatePreviewBatch) { b.Routes[0] = routes[0] }},
		{"missing route", func(b *seoTemplatePreviewBatch) { b.Routes = b.Routes[1:] }},
		{"expired at exact boundary", func(b *seoTemplatePreviewBatch) { b.ValidUntilMS = now.UnixMilli() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := batch
			changed.Routes = slices.Clone(batch.Routes)
			tc.mutate(&changed)
			if changed.matches(&run, 2, candidate, target, now) || changed.digest() == batch.digest() {
				t.Fatal("changed evidence still matches the frozen batch")
			}
		})
	}
}
