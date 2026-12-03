package templateproof

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCoverageRequiresEveryFrozenRouteAndIndependentBatchEvidence(t *testing.T) {
	now := time.Now()
	impact := fmt.Sprintf("%064x", 1)
	routes := make([]string, 25)
	for index := range routes {
		routes[index] = fmt.Sprintf("/route-%02d/", index+1)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Coverage)
	}{
		{name: "12 + 12 + 1"},
		{name: "missing last batch", mutate: func(c *Coverage) { c.Batches = c.Batches[:2] }},
		{name: "replayed batch number", mutate: func(c *Coverage) { c.Batches[2].Number = 2 }},
		{name: "duplicated route", mutate: func(c *Coverage) { c.Batches[2].Routes = routes[:1] }},
		{name: "duplicated evidence", mutate: func(c *Coverage) { c.Batches[2].Hash = c.Batches[0].Hash }},
		{name: "duplicated review", mutate: func(c *Coverage) { c.Batches[2].VisualQA = c.Batches[0].VisualQA }},
		{name: "wrong impact manifest", mutate: func(c *Coverage) { c.ImpactManifest = c.Candidate }},
		{name: "invalid candidate", mutate: func(c *Coverage) { c.Candidate = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Coverage{Contract: Contract, Candidate: fmt.Sprintf("%064x", 2), ImpactManifest: impact,
				ValidUntilMS: now.Add(time.Minute).UnixMilli()}
			for index := 0; index < len(routes); index += BatchSize {
				c.Batches = append(c.Batches, Batch{Number: len(c.Batches) + 1, Routes: routes[index:min(len(routes), index+BatchSize)],
					Hash: fmt.Sprintf("%064x", index+3), VisualQA: uuid.NewString()})
			}
			if tc.mutate != nil {
				tc.mutate(&c)
			}
			if c.Valid(routes, impact) != (tc.mutate == nil) {
				t.Fatalf("unexpected coverage validation for %+v", c)
			}
			if !c.ValidAt(now) || c.ValidAt(time.UnixMilli(c.ValidUntilMS)) {
				t.Fatal("expiry was interpreted incorrectly")
			}
		})
	}
}
