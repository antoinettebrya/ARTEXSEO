package server

import (
	"encoding/json"
	"testing"

	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestSEOTemplateReadbackReceiptIdentity(t *testing.T) {
	first := wordpress.TemplateDeploymentReceipt{OperationID: "fixture-op", AfterVersion: wordpress.Digest("approved-version"),
		Target: json.RawMessage(`{"post_id":9007199254740997,"kind":"wp_template_part"}`), ResourceState: "pending"}
	replayed := first
	replayed.Target = json.RawMessage(`{"kind": "wp_template_part", "post_id": 9007199254740997}`)
	replayed.ResourceState, replayed.ResourceAttempts = "complete", 2
	digest := templateNativeReadbackReceiptDigest(first)
	if digest == "" || templateNativeReadbackReceiptDigest(replayed) != digest {
		t.Fatal("the same receipt changed identity during reconciliation")
	}
	replayed.Target = json.RawMessage(`{"kind":"wp_template_part","post_id":9007199254740996}`)
	if templateNativeReadbackReceiptDigest(replayed) == digest {
		t.Fatal("different object IDs reused the same receipt identity")
	}
	replayed = first
	replayed.AfterVersion = wordpress.Digest("independent-version")
	if templateNativeReadbackReceiptDigest(replayed) == digest {
		t.Fatal("an independently modified generation reused the same receipt identity")
	}
}
