package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

func TestSEORemoteThemeConfigurationSeparatesSocketAndTLSAuthority(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "workers.json")
	t.Setenv("ARTEX_SEO_THEME_SOURCE_CONFIG", path)
	scope := themeartifact.RemoteScope{Installation: "323a8a7e-b088-4b6b-9bd9-474017a1128b", Worker: "worker-a"}
	config := seoMountedTheme{Site: "wp-fixture", Root: root, RemoteWorkers: []seoRemoteThemeWorker{
		{Scope: scope, Endpoint: "https://worker.example", KeyFile: filepath.Join(root, "artifact-key")},
	}}
	save := func(value seoMountedTheme) {
		t.Helper()
		raw, err := json.Marshal([]seoMountedTheme{value})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	save(config)
	if got := seoMountedThemes()[config.Site].remoteScopes(); len(got) != 1 || got[0] != scope {
		t.Fatalf("frozen TLS scope = %+v", got)
	}
	conflictingTransport := config
	conflictingTransport.Socket, conflictingTransport.KeyFile = filepath.Join(root, "worker.sock"), filepath.Join(root, "local-key")
	save(conflictingTransport)
	if seoMountedThemes() != nil {
		t.Fatal("a remote Worker must have a single configured transport")
	}
	for _, endpoint := range []string{"http://worker.example", "https://user@worker.example", "https://worker.example/other"} {
		wrong := config
		wrong.RemoteWorkers = append([]seoRemoteThemeWorker(nil), config.RemoteWorkers...)
		wrong.RemoteWorkers[0].Endpoint = endpoint
		save(wrong)
		if seoMountedThemes() != nil {
			t.Fatalf("invalid remote endpoint accepted: %s", endpoint)
		}
	}
}
