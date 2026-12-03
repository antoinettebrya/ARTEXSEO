package db

import (
	"encoding/json"
	"slices"

	"github.com/Autumn-27/artex/internal/wordpress"
)

type SEOPageOptimizationOutcome struct {
	Status         string   `json:"status"`
	WriteSucceeded bool     `json:"write_succeeded"`
	Resolved       []string `json:"resolved,omitempty"`
	Remaining      []string `json:"remaining,omitempty"`
}

func (r SEOPageUpdateAdmission) OptimizationOutcome(content string, wrote bool) SEOPageOptimizationOutcome {
	result := SEOPageOptimizationOutcome{WriteSucceeded: wrote, Status: "unchanged"}
	remaining := wordpress.ManagedBodyIssues(content, r.MissingTargets)
	for _, reason := range r.Reasons {
		if wordpress.IsManagedBodyIssue(reason) && !slices.Contains(remaining, reason) &&
			(reason != wordpress.PageIssueLinkTarget || len(r.MissingTargets) != 0) {
			result.Resolved = append(result.Resolved, reason)
		} else {
			result.Remaining = append(result.Remaining, reason)
		}
	}
	switch {
	case !wrote && len(result.Remaining) != 0:
		result.Status = "issues_unresolved"
	case wrote && len(result.Remaining) == 0:
		result.Status = "issues_resolved"
	case wrote && len(result.Resolved) != 0:
		result.Status = "issues_partially_resolved"
	case wrote:
		result.Status = "optimization_outcome_pending"
	}
	return result
}

func (x *SEOBridgeTx) ManagedPageOutcome(op *SEOReleaseExecution, content string) (*SEOPageOptimizationOutcome, error) {
	if op.Command.Grant.PageAdmission == "" || op.Command.Grant.Action == wordpress.RestoreRelease {
		return nil, nil
	}
	g := op.Command.Grant
	var raw []byte
	err := x.q.QueryRowContext(x.ctx, `SELECT record FROM seo.page_update_admissions
WHERE (site_id,id,task_id) = ($1,$2,$3)`, g.Site, g.PageAdmission, g.Task).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var admission SEOPageUpdateAdmission
	if err := json.Unmarshal(raw, &admission); err != nil {
		return nil, err
	}
	result := admission.OptimizationOutcome(content, true)
	return &result, nil
}
