package themeartifact

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/google/uuid"
)

func TestStorePinsAuthorizedBytesAndReconcilesAtomicPointer(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	old, update := []byte("<?php echo 'original';"), []byte("<?php echo 'reviewed';")
	if err := os.WriteFile(filepath.Join(source, "index.php"), old, 0644); err != nil {
		t.Fatal(err)
	}
	store := Store{Root: root, Key: bytes.Repeat([]byte{1}, 32),
		Policy: Policy{Site: "fixture-site", Theme: "fixture-theme", Revision: 1, Routes: []string{"/"}, Files: []string{"index.php"}}}
	if err := store.Initialize(source); err != nil {
		t.Fatal(err)
	}
	sum := func(data []byte) string {
		t.Helper()
		manifest, err := Manifest([]File{{Path: "index.php", Hash: Digest(data)}})
		if err != nil {
			t.Fatal(err)
		}
		return manifest
	}
	now := time.Now().UTC()
	artifact := Artifact{Version: Contract, Adapter: "classic_theme_files@1", ID: "fixture-operation-1", Site: store.Policy.Site,
		Task: "fixture-task-1", Theme: store.Policy.Theme, PolicyRevision: 1, Source: sum(old), Target: sum(update),
		TemplateEvidence: Digest([]byte("source fixture")), Issued: now, Expires: now.Add(time.Minute),
		Changes: []Change{{Path: "index.php", Before: Digest(old), After: Digest(update), Data: update}},
		Evidence: Evidence{CodeRole: Digest([]byte("writer")), ReviewRole: Digest([]byte("reviewer")), VisualRole: Digest([]byte("visual reviewer")),
			CodeReview: Digest([]byte("code review")), VisualReview: Digest([]byte("screen review")), StaticCheck: Digest([]byte("syntax output")),
			NativeVersion: "fixture WordPress", Checks: []Check{{Route: "/", Source: Digest(old), At1440: Digest([]byte("desktop")), At412: Digest([]byte("mobile"))}}}}
	signature, err := artifact.Sign(store.Policy, store.Key, now)
	if err != nil {
		t.Fatal(err)
	}
	siteACL := store.Policy
	siteACL.Routes = []string{"/", "/other/"}
	if _, err := artifact.Sign(siteACL, store.Key, now); !errors.Is(err, ErrScope) {
		t.Fatalf("legacy artifact accepted a subset of the worker ACL: %v", err)
	}
	directory := artifact
	directory.Adapter = ClassicDirectoryAdapter
	directory.TemplateEvidence = Digest([]byte("immutable route manifest"))
	directorySignature, err := directory.Sign(siteACL, store.Key, now)
	if err != nil {
		t.Fatalf("directory artifact rejected its signed subset: %v", err)
	}
	outside := directory
	outside.Evidence.Checks = append([]Check(nil), directory.Evidence.Checks...)
	outside.Evidence.Checks[0].Route = "/outside/"
	if _, err := outside.Sign(siteACL, store.Key, now); err == nil {
		t.Fatal("directory artifact expanded the worker route allowlist")
	}
	directory.TemplateEvidence = Digest([]byte("different route manifest"))
	if err := directory.Authorize(siteACL, store.Key, now, directorySignature); !errors.Is(err, ErrIdentity) {
		t.Fatalf("directory artifact accepted a replaced manifest: %v", err)
	}
	t.Run("shared artifact requires all route batches", func(t *testing.T) {
		batched := directory
		batched.Adapter = ClassicBatchedAdapter
		batched.Evidence.Checks = nil
		scope := siteACL
		scope.Routes = []string{}
		for index := 1; index <= 25; index++ {
			route := fmt.Sprintf("/route-%02d/", index)
			scope.Routes = append(scope.Routes, route)
			check := artifact.Evidence.Checks[0]
			check.Route = route
			batched.Evidence.Checks = append(batched.Evidence.Checks, check)
		}
		coverage := templateproof.Coverage{Contract: templateproof.Contract, Candidate: batched.Target, ImpactManifest: batched.TemplateEvidence,
			ValidUntilMS: batched.Expires.UnixMilli()}
		batched.Evidence.BatchEvidence = &coverage
		for first := 0; first < len(scope.Routes); first += templateproof.BatchSize {
			last := min(first+templateproof.BatchSize, len(scope.Routes))
			coverage.Batches = append(coverage.Batches, templateproof.Batch{Number: len(coverage.Batches) + 1,
				Routes: scope.Routes[first:last], Hash: Digest([]byte(fmt.Sprint(first))), VisualQA: uuid.NewString()})
		}
		proof, err := batched.Sign(scope, store.Key, now)
		if err != nil {
			t.Fatalf("cannot sign complete 25-route artifact: %v", err)
		}
		if err := batched.Authorize(scope, store.Key, now, proof); err != nil {
			t.Fatalf("worker rejected signed complete 25-route artifact: %v", err)
		}
		if err := batched.Authorize(siteACL, store.Key, now, proof); !errors.Is(err, ErrScope) {
			t.Fatalf("artifact widened local worker ACL: %v", err)
		}
		coverage.Candidate = Digest([]byte("different candidate"))
		if err := batched.Authorize(scope, store.Key, now, proof); !errors.Is(err, ErrIdentity) {
			t.Fatalf("changed candidate accepted after signing: %v", err)
		}
		coverage.Candidate = batched.Target
		coverage.Batches = coverage.Batches[:2]
		if _, err := batched.Sign(scope, store.Key, now); !errors.Is(err, ErrIdentity) {
			t.Fatalf("artifact missing last batch was signed: %v", err)
		}
	})
	if _, err := store.Apply(artifact, Digest([]byte("wrong signature")), now); !errors.Is(err, ErrIdentity) {
		t.Fatalf("unbound authorization was accepted: %v", err)
	}
	unauthorized := artifact
	unauthorized.Changes = []Change{{Path: "other.php", Before: Digest(old), After: Digest(update), Data: update}}
	if _, err := unauthorized.Sign(store.Policy, store.Key, now); !errors.Is(err, ErrScope) {
		t.Fatalf("unreviewed file was signed: %v", err)
	}

	if _, err := store.Status(artifact.ID); !errors.Is(err, ErrAbsent) {
		t.Fatalf("reserved operation without an actual send: %v", err)
	}
	if _, err := store.PreparePreview(artifact.Source, artifact.Target, artifact.Changes); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	prepared := Receipt{Operation: artifact.ID, Source: artifact.Source, Target: artifact.Target, Payload: Digest(raw), State: "prepared"}
	if err := store.locked(func(open *os.Root) error { return saveReceipt(open, prepared) }); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Status(artifact.ID); err != nil || got != prepared {
		t.Fatalf("restart before switch was not recognized: %+v %v", got, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "current", "index.php")); err != nil || !bytes.Equal(data, old) {
		t.Fatalf("prepared operation changed the source: %q %v", data, err)
	}
	executed, err := store.Apply(artifact, signature, now)
	if err != nil || executed.State != "applied" {
		t.Fatalf("apply valid artifact: %+v %v", executed, err)
	}
	if err := store.locked(func(open *os.Root) error {
		record := executed
		record.State = "prepared"
		return saveReceipt(open, record)
	}); err != nil {
		t.Fatal(err)
	}
	receipt, err := store.Status(artifact.ID)
	if err != nil || receipt != executed {
		t.Fatalf("receipt did not recover after the pointer switch: %+v %v", receipt, err)
	}
	if replay, err := store.Apply(artifact, signature, now); err != nil || replay != receipt {
		t.Fatalf("operation retry changed its receipt: %+v %v", replay, err)
	}
	if err := os.WriteFile(filepath.Join(root, "current", "index.php"), []byte("independent change"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Restore(artifact.ID, receipt.Payload); !errors.Is(err, ErrConflict) {
		t.Fatalf("rollback ignored a newer theme file change: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "current", "index.php")); err != nil || string(data) != "independent change" {
		t.Fatalf("independent change was lost: %q %v", data, err)
	}
	if err := os.WriteFile(filepath.Join(root, "current", "index.php"), update, 0644); err != nil {
		t.Fatal(err)
	}
	restoring := receipt
	restoring.State = "restoring"
	if err := store.locked(func(open *os.Root) error { return saveReceipt(open, restoring) }); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Status(artifact.ID); err != nil || got != restoring {
		t.Fatalf("restart during restore was not recognized: %+v %v", got, err)
	}
	sourceIndex := filepath.Join(root, "versions", artifact.Source, "index.php")
	if err := os.Chmod(sourceIndex, 0600); err != nil {
		t.Fatal(err)
	}
	if restored, err := store.Restore(artifact.ID, receipt.Payload); err != nil || restored.State != "restored" {
		t.Fatalf("restore did not resume: %+v %v", restored, err)
	}
	assertThemeFileMode(t, sourceIndex, 0644)
	if err := store.locked(func(open *os.Root) error { return saveReceipt(open, restoring) }); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Status(artifact.ID); err != nil || got.State != "restored" {
		t.Fatalf("status did not settle after restore switch: %+v %v", got, err)
	}
}

func TestStoreRepairsOnlyVerifiedActiveGenerationPermissions(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(source, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "assets", "source.css"), []byte("body { margin: 0; }"), 0600); err != nil {
		t.Fatal(err)
	}
	store := Store{Root: root}
	if err := store.Initialize(source); err != nil {
		t.Fatal(err)
	}
	pointer, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil {
		t.Fatal(err)
	}
	public := []struct {
		path string
		mode os.FileMode
	}{
		{"versions", 0755}, {pointer, 0755}, {filepath.Join(pointer, "assets"), 0755},
		{filepath.Join(pointer, "assets", "source.css"), 0644},
	}
	for _, path := range public {
		if err := os.Chmod(filepath.Join(root, path.path), path.mode&0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.EnsureActiveReadable(); err != nil {
		t.Fatal(err)
	}
	for _, path := range public {
		assertThemeFileMode(t, filepath.Join(root, path.path), path.mode)
	}
	assertThemeFileMode(t, root, 0700)
	assertThemeFileMode(t, filepath.Join(root, ".deploy-lock"), 0600)

	changed := filepath.Join(root, public[len(public)-1].path)
	if err := os.WriteFile(changed, []byte("unverified content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureActiveReadable(); !errors.Is(err, ErrConflict) {
		t.Fatalf("unverified bytes were accepted: %v", err)
	}
	assertThemeFileMode(t, changed, 0600)
	if err := os.Rename(filepath.Join(root, "versions"), filepath.Join(root, "untrusted")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("untrusted", filepath.Join(root, "versions")); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureActiveReadable(); !errors.Is(err, ErrScope) {
		t.Fatalf("a symlink was accepted as the verified versions directory: %v", err)
	}
}

func assertThemeFileMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != mode {
		t.Fatalf("%s mode: %o, want %o", path, info.Mode().Perm(), mode)
	}
}
