package themeartifact

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestThemeControlAuthorizesReceiptAndConditionalRestore(t *testing.T) {
	base := t.TempDir()
	store := Store{Root: t.TempDir(), Policy: Policy{Site: "fixture", Theme: "fixture-theme"}, Key: bytes.Repeat([]byte("k"), 32)}
	if err := os.WriteFile(filepath.Join(base, "index.php"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.Initialize(base); err != nil {
		t.Fatal(err)
	}
	old, err := Manifest([]File{{Path: "index.php", Hash: Digest([]byte("original"))}})
	if err != nil {
		t.Fatal(err)
	}
	intended := map[string][]byte{"index.php": []byte("changed")}
	target, err := digestThemeFiles(intended)
	if err != nil {
		t.Fatal(err)
	}
	const operation = "00000000-1234-4abc-8abc-000000000001"
	payload := Digest([]byte("test manifest"))
	if err := store.locked(func(root *os.Root) error {
		if err := materialize(root, target, intended); err != nil {
			return err
		}
		// Persist the same evidence left by a worker that exited just after
		// switching WordPress to the candidate generation.
		if err := saveReceipt(root, Receipt{Operation: operation, Source: old, Target: target, Payload: payload, State: "prepared"}); err != nil {
			return err
		}
		return setCurrent(root, target)
	}); err != nil {
		t.Fatal(err)
	}
	call := func(mode, site, digest string, sign bool) (*httptest.ResponseRecorder, Receipt) {
		t.Helper()
		request := ControlRequest{Contract: ControlContract, Action: mode, Site: site, Theme: store.Policy.Theme,
			Operation: operation, Payload: digest, Expires: time.Now().UTC().Add(25 * time.Second)}
		if sign {
			request.Proof = hex.EncodeToString(request.digest(store.Key))
		}
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		result := httptest.NewRecorder()
		store.Handler().ServeHTTP(result, httptest.NewRequest(http.MethodPost, "/theme-control", bytes.NewReader(body)))
		var receipt Receipt
		if err := json.Unmarshal(result.Body.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		return result, receipt
	}
	if res, _ := call("restore", store.Policy.Site, payload, false); res.Code != http.StatusForbidden {
		t.Fatal("unauthorized restore changed active bytes")
	}
	if res, _ := call("status", "elsewhere", payload, true); res.Code != http.StatusForbidden {
		t.Fatal("cross-site signed request read private evidence")
	}
	res, receipt := call("status", store.Policy.Site, payload, true)
	if res.Code != http.StatusOK || receipt.State != "applied" {
		t.Fatalf("did not reconcile the original operation: %d %+v", res.Code, receipt)
	}
	if res, _ := call("restore", store.Policy.Site, Digest([]byte("other operation")), true); res.Code != http.StatusForbidden {
		t.Fatal("restore accepted a proof bound to a different payload")
	}
	for range 2 {
		res, receipt = call("restore", store.Policy.Site, payload, true)
		if res.Code != http.StatusOK || receipt.State != "restored" || receipt.Operation != operation {
			t.Fatalf("conditional restore lost its original receipt: %d %+v", res.Code, receipt)
		}
	}
	active, err := os.ReadFile(filepath.Join(store.Root, "current", "index.php"))
	if err != nil || string(active) != "original" {
		t.Fatalf("native loader does not see prior content: %s %v", active, err)
	}
}
