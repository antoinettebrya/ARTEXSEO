package themeartifact

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestIsolatedMirrorPreviewsPreviouslyStagedRemoteVersion(t *testing.T) {
	source := t.TempDir()
	original, published, next := []byte("<p>original</p>"), []byte("<p>published</p>"), []byte("<p>next</p>")
	if err := os.WriteFile(filepath.Join(source, "index.html"), original, 0600); err != nil {
		t.Fatal(err)
	}
	store := Store{Root: t.TempDir(), Policy: Policy{Files: []string{"index.html"}}}
	if err := store.Initialize(source); err != nil {
		t.Fatal(err)
	}
	version := func(content []byte) string {
		t.Helper()
		value, err := Manifest([]File{{Path: "index.html", Hash: Digest(content)}})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	change := func(before, after []byte) []Change {
		return []Change{{Path: "index.html", Before: Digest(before), After: Digest(after), Data: after}}
	}
	if _, err := store.PreparePreview(version(original), version(published), change(original, published)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PreparePreview(version(published), version(next), change(published, next)); !errors.Is(err, ErrConflict) {
		t.Fatalf("the local-current preview must reject a different version: %v", err)
	}
	result, err := store.PreparePreviewFromVersion(version(published), version(next), change(published, next))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(result.Directory, "index.html"))
	if err != nil || string(got) != string(next) {
		t.Fatalf("isolated generation = %q, error %v", got, err)
	}
	active, err := store.Source([]string{"index.html"})
	if err != nil || active.Version != version(original) {
		t.Fatalf("preview moved the active pointer: %q, error %v", active.Version, err)
	}
	if err := store.CheckPreviewSource(version([]byte("missing"))); err == nil {
		t.Fatal("missing source generation was accepted")
	}
}
