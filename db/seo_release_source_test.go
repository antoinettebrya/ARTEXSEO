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
