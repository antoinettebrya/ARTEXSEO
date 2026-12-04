package db

import (
	"errors"
	"testing"

	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestSEOReleaseUpdateSourceModes(t *testing.T) {
	missing := SEOReleaseTx{run: &SEOContentRun{}}
	if missing.validUpdateSource(nil) {
		t.Fatal("an update requires frozen original content")
	}
	hash := wordpress.Hash([]byte("approved body"))
	proof := &wordpress.ReleaseBody{Contract: wordpress.BodyContract, Source: hash}
	other := &wordpress.ReleaseBody{Contract: wordpress.BodyContract, Source: wordpress.Hash([]byte("changed body"))}
	for _, tc := range []struct {
		name    string
		mode    string
		hash    string
		proof   *wordpress.ReleaseBody
		allowed bool
	}{
		{"legacy plain", "", "", nil, true},
		{"explicit plain with identity", SEOBodyPlain, hash, nil, true},
		{"plain with a preserve proof", SEOBodyPlain, hash, proof, false},
		{"legacy structured with no frozen identity", "", "", proof, false},
		{"legacy structured with frozen identity", "", hash, proof, true},
		{"structured with no proof", SEOBodyPreserveSlots, hash, nil, false},
		{"structured with no frozen identity", SEOBodyPreserveSlots, "", proof, false},
		{"structured with invalid frozen identity", SEOBodyPreserveSlots, "malformed", proof, false},
		{"structured with matching proof", SEOBodyPreserveSlots, hash, proof, true},
		{"structured with changed source", SEOBodyPreserveSlots, hash, other, false},
		{"structured with another contract", SEOBodyPreserveSlots, hash,
			&wordpress.ReleaseBody{Contract: "other", Source: hash}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := SEOReleaseTx{run: &SEOContentRun{Original: &SEOOriginalContent{WordPressEditMode: tc.mode, WordPressBodyHash: tc.hash}}}
			if tx.validUpdateSource(tc.proof) != tc.allowed {
				t.Fatalf("incorrect proof acceptance for source mode %q", tc.mode)
			}
		})
	}
}

func TestSEOReleaseDispatchRejectsPreviouslyReservedUnboundBody(t *testing.T) {
	tx := SEOReleaseTx{
		SEOBridgeTx: &SEOBridgeTx{Site: SEOConsoleSite{ID: "fixture-site"}},
		run:         &SEOContentRun{TaskID: "fixture-task", Original: &SEOOriginalContent{}},
	}
	grant := wordpress.Grant{Action: wordpress.UpdateReleased, Site: tx.Site.ID, Task: tx.run.TaskID}
	op := SEOReleaseExecution{
		Command: wordpress.ReleaseCommand{Grant: grant, Body: &wordpress.ReleaseBody{
			Contract: wordpress.BodyContract, Source: wordpress.Hash([]byte("live but never frozen")),
		}},
		Summary: SEOReleaseSummary{Grant: &grant, Status: "reserved"},
	}
	if _, err := tx.AuthorizeReleaseDispatch(&op); !errors.Is(err, ErrSEOReleaseAuthority) {
		t.Fatalf("old reservation bypassed frozen source authorization: %v", err)
	}
}

func TestPlainReleaseSourceRecaptureRequiresMissingAndCompleteMetadataEvidence(t *testing.T) {
	body := wordpress.Hash([]byte("frozen body"))
	seo := wordpress.Hash([]byte("captured SEO fields"))
	for _, test := range []struct {
		name   string
		change func(*SEOContentRun, *SEOOriginalContent)
		ok     bool
	}{
		{name: "missing SEO identity with unchanged known body", ok: true},
		{name: "legacy source without body fingerprint", ok: true, change: func(run *SEOContentRun, _ *SEOOriginalContent) {
			run.Original.WordPressBodyHash = ""
		}},
		{name: "plain old contract", change: func(run *SEOContentRun, captured *SEOOriginalContent) {
			run.ReleasePolicy = nil
			run.Original.WordPressBodyHash, captured.WordPressSEOHash = "", ""
		}},
		{name: "missing recaptured SEO identity", change: func(_ *SEOContentRun, captured *SEOOriginalContent) {
			captured.WordPressSEOHash = ""
		}},
		{name: "malformed recaptured body identity", change: func(_ *SEOContentRun, captured *SEOOriginalContent) {
			captured.WordPressBodyHash = "not-a-sha256"
		}},
		{name: "changed frozen body", change: func(_ *SEOContentRun, captured *SEOOriginalContent) {
			captured.WordPressBodyHash = wordpress.Hash([]byte("other body"))
		}},
		{name: "SEO identity was already frozen", change: func(run *SEOContentRun, _ *SEOOriginalContent) {
			run.Original.WordPressSEOHash = seo
		}},
		{name: "missing adapter binding", change: func(run *SEOContentRun, _ *SEOOriginalContent) {
			run.ReleasePolicy.SEOAdapterVersion = ""
		}},
		{name: "already recaptured", change: func(run *SEOContentRun, _ *SEOOriginalContent) {
			run.RefreshedFrom = "previous-task"
		}},
		{name: "preserve structured legacy path", ok: true, change: func(run *SEOContentRun, captured *SEOOriginalContent) {
			run.ReleasePolicy = nil
			run.Original.WordPressBodyHash = ""
			captured.WordPressEditMode, captured.WordPressSEOHash = SEOBodyPreserveSlots, ""
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := SEOContentRun{SEOContentRequest: SEOContentRequest{Mode: "update"},
				Original: &SEOOriginalContent{WordPressBodyHash: body},
				ReleasePolicy: &SEOReleasePolicy{SEOReleaseSettings: SEOReleaseSettings{
					SEOAdapter: wordpress.BridgeNativeSEO, SEOAdapterVersion: wordpress.Hash([]byte("frozen adapter")),
				}}}
			captured := SEOOriginalContent{WordPressEditMode: SEOBodyPlain, WordPressBodyHash: body, WordPressSEOHash: seo}
			if test.change != nil {
				test.change(&run, &captured)
			}
			if got := validSEOSourceRecapture(&run, &captured); got != test.ok {
				t.Fatalf("recapture eligibility = %v, want %v", got, test.ok)
			}
		})
	}
}
