package db

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestStableSEOPublicMismatchUsesConsecutiveOriginalObservations(t *testing.T) {
	at := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	proof := func(elapsed time.Duration) SEOReleaseSummary {
		return SEOReleaseSummary{
			ID: "same-operation", Task: "same-task", Path: "/post/", Status: "readback_pending", Reason: "public_seo_mismatch",
			Receipt: &wordpress.ReleaseReceipt{ID: "same-operation", Action: wordpress.UpdateReleased, Contract: wordpress.SEOPublishContract,
				PayloadHash: "same-payload", Version: "same-version", After: "same-fields"},
			Observed: &SEOReleaseObservation{Version: "same-version", Hash: "same-fields"},
			Public: &wordpress.PublicPage{Status: 200, BodyStatus: "matched", URL: "https://isolated.example/post/",
				SEOHead: &wordpress.SEOHead{TitleCount: 1, Title: "未更新的标题"}, ObservedAt: at.Add(elapsed)},
		}
	}
	attempt := func(record SEOReleaseSummary) SEOWorkflowOutput {
		t.Helper()
		body, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		return SEOWorkflowOutput{Result: body, Error: "wordpress_readback_pending", Retry: true}
	}
	for _, test := range []struct {
		name string
		edit func([]SEOWorkflowOutput) []SEOWorkflowOutput
		pass bool
	}{
		{name: "stable same operation over scheduled retry window", pass: true},
		{name: "only one actual preceding read", edit: func(old []SEOWorkflowOutput) []SEOWorkflowOutput { return old[:1] }},
		{name: "intervening network failure", edit: func(old []SEOWorkflowOutput) []SEOWorkflowOutput {
			old[0].Error = "wordpress_preflight_unavailable"
			return old
		}},
		{name: "short window", edit: func(old []SEOWorkflowOutput) []SEOWorkflowOutput {
			old[1] = attempt(proof(19 * time.Second))
			return old
		}},
		{name: "newly changing cached head", edit: func(old []SEOWorkflowOutput) []SEOWorkflowOutput {
			one := proof(22 * time.Second)
			one.Public.SEOHead.Title = "不同的缓存标题"
			old[0] = attempt(one)
			return old
		}},
		{name: "different operation", edit: func(old []SEOWorkflowOutput) []SEOWorkflowOutput {
			one := proof(22 * time.Second)
			one.ID, one.Receipt.ID = "different-operation", "different-operation"
			old[0] = attempt(one)
			return old
		}},
		{name: "different native readback", edit: func(old []SEOWorkflowOutput) []SEOWorkflowOutput {
			one := proof(22 * time.Second)
			one.Observed.Version, one.Receipt.Version = "different-version", "different-version"
			old[0] = attempt(one)
			return old
		}},
		{name: "previous wrong body", edit: func(old []SEOWorkflowOutput) []SEOWorkflowOutput {
			one := proof(22 * time.Second)
			one.Public.BodyStatus = "stale"
			old[0] = attempt(one)
			return old
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			previous := []SEOWorkflowOutput{attempt(proof(22 * time.Second)), attempt(proof(5 * time.Second))}
			if test.edit != nil {
				previous = test.edit(previous)
			}
			if got := stableSEOPublicMismatch(proof(25*time.Second), previous); got != test.pass {
				t.Fatalf("stable public SEO mismatch = %v, want %v", got, test.pass)
			}
		})
	}
}
