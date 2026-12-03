// Package templateproof describes the signed coverage of a shared template deployment.
package templateproof

import (
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
)

const (
	Contract          = "WordPressTemplateBatchEvidence@1"
	LargeContract     = "WordPressTemplateBatchEvidence@2"
	BatchSize         = 12
	MaxRoutes         = 100
	MaxCapacityRoutes = 512
	MaxBatches        = (MaxCapacityRoutes + BatchSize - 1) / BatchSize
)

type Batch struct {
	Number   int      `json:"number"`
	Routes   []string `json:"routes"`
	Hash     string   `json:"evidence_sha256"`
	VisualQA string   `json:"visual_qa_id"`
}

type Coverage struct {
	Contract       string  `json:"contract_version"`
	Candidate      string  `json:"candidate_sha256"`
	ImpactManifest string  `json:"impact_manifest_sha256"`
	ValidUntilMS   int64   `json:"valid_until_ms"`
	RouteLimit     int     `json:"route_limit,omitempty"`
	Batches        []Batch `json:"batches"`
}

var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Valid checks that every affected route belongs to one canonical, complete
// batch and each batch has its own independently reviewed evidence.
// The caller checks route syntax and the actual evidence it commits to.
func (c *Coverage) Valid(routes []string, impact string) bool {
	if c == nil || !digest.MatchString(c.Candidate) || !digest.MatchString(impact) ||
		c.ImpactManifest != impact || c.ValidUntilMS <= 0 || len(routes) == 0 ||
		len(c.Batches) != (len(routes)+BatchSize-1)/BatchSize {
		return false
	}
	switch c.Contract {
	case Contract:
		if c.RouteLimit != 0 || len(routes) > MaxRoutes {
			return false
		}
	case LargeContract:
		if c.RouteLimit <= MaxRoutes || c.RouteLimit > MaxCapacityRoutes ||
			len(routes) <= MaxRoutes || len(routes) > c.RouteLimit {
			return false
		}
	default:
		return false
	}
	for index := 1; index < len(routes); index++ {
		if routes[index-1] >= routes[index] {
			return false
		}
	}
	hashes := make(map[string]bool, len(c.Batches))
	reviews := make(map[string]bool, len(c.Batches))
	for index, batch := range c.Batches {
		first := index * BatchSize
		last := min(first+BatchSize, len(routes))
		review, err := uuid.Parse(batch.VisualQA)
		if batch.Number != index+1 || !slices.Equal(batch.Routes, routes[first:last]) ||
			!digest.MatchString(batch.Hash) || hashes[batch.Hash] ||
			err != nil || review == uuid.Nil || review.String() != batch.VisualQA || reviews[batch.VisualQA] {
			return false
		}
		hashes[batch.Hash] = true
		reviews[batch.VisualQA] = true
	}
	return true
}

func (c *Coverage) ValidAt(now time.Time) bool {
	return c != nil && now.UnixMilli() < c.ValidUntilMS
}
