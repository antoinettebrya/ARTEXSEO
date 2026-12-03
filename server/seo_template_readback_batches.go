package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
)

type seoTemplateReadbackResult struct {
	Result string
	Reason string
	Route  string
}

func templateReadbackBatched(routes []string) bool {
	return len(routes) > templateproof.BatchSize
}

func templateNativeReadbackReceiptDigest(receipt wordpress.TemplateDeploymentReceipt) string {
	// Resource diagnostics belong to the Bridge's follow-up work. Coverage
	// follows the immutable receipt and exact target, even after a lost response.
	receipt.ResourceState, receipt.ResourceReason, receipt.ResourceAttempts = "", "", 0
	var target any
	decoder := json.NewDecoder(bytes.NewReader(receipt.Target))
	decoder.UseNumber()
	if decoder.Decode(&target) != nil {
		return ""
	}
	raw, err := json.Marshal(target)
	if err != nil {
		return ""
	}
	receipt.Target = raw
	return wordpress.Digest(receipt)
}

func templateReadbackBatchError(err error) (seoTemplateReadbackResult, error) {
	switch {
	case errors.Is(err, db.ErrSEOTemplateReadbackExpired):
		return seoTemplateReadbackResult{Result: "expired", Reason: "template_readback_expired"}, nil
	case errors.Is(err, db.ErrSEOTemplateReadbackReceiptChanged):
		return seoTemplateReadbackResult{Result: "conflict", Reason: "template_readback_receipt_changed"}, nil
	default:
		return seoTemplateReadbackResult{}, err
	}
}

func (s *Server) readSEOTemplateBatch(ctx context.Context, stage db.SEOClaimedWorkflowStage, token, operation, action, receipt string,
	proof db.SEOTemplatePreviewProof, check func([]string) seoTemplateReadbackResult) (db.SEOTemplateReadbackProgress, seoTemplateReadbackResult, error) {
	ledger := s.m.pg
	progress, err := ledger.SEOTemplateReadbackBatches(ctx, stage.SharedTaskID, stage.Intent, token, operation, action, receipt)
	if err != nil {
		classified, err := templateReadbackBatchError(err)
		return progress, classified, err
	}
	if proof.Candidate != progress.Candidate || proof.ImpactManifest != progress.Impact {
		return progress, seoTemplateReadbackResult{Result: "conflict", Reason: "template_readback_evidence_changed"}, nil
	}
	if progress.Complete() || progress.Recorded {
		// A process can stop after recording the observation and before marking
		// the operation. Recheck the native generation without repeating a batch.
		result := check(nil)
		if result.Result == "verified" && progress.Recent != nil {
			result.Result, result.Reason = progress.Recent.Result, progress.Recent.Reason
		}
		return progress, result, nil
	}
	result := check(progress.Routes)
	evidence := wordpress.Digest(struct {
		Candidate, Impact, Receipt string
		Routes                     []string
		Observation                seoTemplateReadbackResult
	}{proof.Candidate, proof.ImpactManifest, receipt, progress.Routes, result})
	progress, err = ledger.RecordSEOTemplateReadbackBatch(ctx, stage.SharedTaskID, stage.Intent, token, operation, action, receipt,
		progress.Routes, result.Result, result.Reason, result.Route, evidence)
	if err != nil {
		classified, err := templateReadbackBatchError(err)
		return progress, classified, err
	}
	return progress, result, nil
}
