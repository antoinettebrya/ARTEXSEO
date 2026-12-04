package server

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

func TestWordPressThemeArtifactLifecycle(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_ARTIFACT_REQUIRED") != "1" {
		t.Skip("requires the isolated classic WordPress theme fixture and Chromium")
	}
	root := os.Getenv("ARTEX_WP_FIXTURE_ARTIFACT_ROOT")
	driver := os.Getenv("ARTEX_WP_FIXTURE_ARTIFACT_DRIVER")
	if root == "" || !filepath.IsAbs(root) || !filepath.IsAbs(driver) {
		t.Fatal("missing disposable WordPress theme mount")
	}
	if os.Getenv("ARTEX_WP_FIXTURE_MODE") == "classic-batches" {
		runClassicBatchRuntimeArtifactFixture(t, root, driver)
		return
	}
	fixture := newWPFixture(t)
	const originalLabel, deployedLabel = "原版主题模板", "已审核主题模板"
	original := writeThemeArtifactFixture(t, filepath.Join(root, "original"), originalLabel, false, false)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	store := themeartifact.Store{Key: key, Policy: themeartifact.Policy{
		Site: wpFixtureSite, Theme: "artex-managed", Revision: 1, Routes: []string{"/", "/artex-theme-article/"},
		Files: []string{"index.php", "style.css"},
	}}
	config, err := json.Marshal(map[string]any{
		"root": "/artex-theme-store/active", "socket": "/run/artex-fixture/worker.sock",
		"key_file": "/run/artex-fixture/key", "policy": store.Policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "worker.json"), config, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "key"), []byte(hex.EncodeToString(key)), 0600); err != nil {
		t.Fatal(err)
	}
	themeArtifactDriver(t, driver, "initialize")
	socket := filepath.Join(root, "theme-worker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	fault := &themeFixtureDispatchFault{}
	worker := &http.Server{Handler: themeArtifactFixtureRelay(t, driver, fault), ReadHeaderTimeout: 5 * time.Second}
	go worker.Serve(listener)
	defer worker.Close()
	control, err := themeartifact.NewControlClient(socket, store.Policy, key)
	if err != nil {
		t.Fatal(err)
	}
	priorTheme := wpFixtureCLI(t, "option", "get", "stylesheet")
	defer wpFixtureCLI(t, "theme", "activate", priorTheme)
	wpFixtureCLI(t, "theme", "activate", "artex-managed")
	wpFixtureCLI(t, "post", "create", "--post_type=page", "--post_name=artex-theme-article",
		"--post_title=原站专题文章", "--post_status=publish", "--porcelain")
	if status, source := themeArtifactPublic(t, fixture, "/"); status != http.StatusOK || source != themeartifact.Digest(original["index.php"]) {
		t.Fatalf("PHP could not read the initialized generation: status=%d source=%s", status, source)
	}
	baseline := themeArtifactScreens(t, "active", originalLabel)
	assertThemeTemplate(t, baseline, original["index.php"])

	previewRoot := filepath.Join(root, "preview")
	candidate := writeThemeArtifactFixture(t, previewRoot, deployedLabel, true, false)
	themeArtifactDriver(t, driver, "preview")
	lint := lintThemeArtifactFixture(t)
	previews := themeArtifactScreens(t, "preview", deployedLabel)
	assertThemeTemplate(t, previews, candidate["index.php"])
	if watch := themeArtifactScreens(t, "active", originalLabel); !slices.Equal(watch, baseline) {
		t.Fatal("preview changed the live WordPress render")
	}
	if slices.Equal(previews, baseline) || wpFixtureCLI(t, "option", "get", "stylesheet") != "artex-managed" {
		t.Fatal("candidate is not a distinct preview of the original active theme")
	}
	artifact := prepareThemeArtifactFixture(t, original, candidate, previews, baseline, lint, "fixture-classic-apply")
	first := applyThemeArtifactFixture(t, store, control, artifact)
	themeArtifactDriver(t, driver, "permissions")
	if status, source := themeArtifactPublic(t, fixture, "/"); status != http.StatusOK || source != themeartifact.Digest(candidate["index.php"]) {
		t.Fatalf("PHP could not read the newly applied generation: status=%d source=%s", status, source)
	}
	recovered, err := control.Status(t.Context(), artifact.ID, first.Payload)
	if err != nil || recovered != first || recovered.State != "applied" {
		t.Fatalf("unable to read the original apply receipt: %+v %v", recovered, err)
	}
	if readback := themeArtifactScreens(t, "active", deployedLabel); !slices.Equal(readback, previews) {
		t.Fatal("the deployed native WordPress render diverged from the reviewed preview")
	}

	broken := writeThemeArtifactFixture(t, previewRoot, deployedLabel, true, true)
	themeArtifactDriver(t, driver, "preview")
	lint = lintThemeArtifactFixture(t)
	failingPreviews := themeArtifactScreens(t, "preview", deployedLabel)
	assertThemeTemplate(t, failingPreviews, broken["index.php"])
	fatalArtifact := prepareThemeArtifactFixture(t, candidate, broken, failingPreviews, previews, lint, "fixture-classic-fatal")
	fatalReceipt := applyThemeArtifactFixture(t, store, control, fatalArtifact)
	if themeArtifactStatus(t, fixture, "/") != http.StatusInternalServerError {
		t.Fatal("expected a native PHP fatal on the deployed fixture theme")
	}
	if _, err := control.Restore(t.Context(), fatalArtifact.ID, strings.Repeat("0", 64)); !errors.Is(err, themeartifact.ErrIdentity) {
		t.Fatalf("rollback accepted an unrelated payload digest: %v", err)
	}
	receipt, err := control.Restore(t.Context(), fatalArtifact.ID, fatalReceipt.Payload)
	if err != nil || receipt.State != "restored" || receipt.Source != first.Target {
		t.Fatalf("out-of-process recovery while WordPress is down: %+v %v", receipt, err)
	}
	if restored, err := control.Status(t.Context(), fatalArtifact.ID, fatalReceipt.Payload); err != nil || restored != receipt {
		t.Fatalf("rollback receipt was not stable: %+v %v", restored, err)
	}
	waitSEOAcceptanceFor(t, 6*time.Second, "native WordPress recovery", func() bool {
		status, source := themeArtifactPublic(t, fixture, "/")
		return status == http.StatusOK && source == themeartifact.Digest(candidate["index.php"])
	})
	if readback := themeArtifactScreens(t, "active", deployedLabel); !slices.Equal(readback, previews) {
		t.Fatal("out-of-process restore did not restore the exact verified render")
	}
	themeArtifactDriver(t, driver, "permissions")
	t.Run("SharedRuntimePreviewVisualAndPublish", func(t *testing.T) {
		fault.armed.Store(true)
		operation, payload := assertSharedWordPressTemplateRuntime(t, root, driver, socket, store.Policy, candidate, fault, 0)
		// Restore the isolated WordPress baseline so the independent remote
		// scenario starts with the exact same source, through the original ID.
		if receipt, err := control.Restore(t.Context(), operation, payload); err != nil || receipt.State != "restored" {
			t.Fatalf("reset disposable Classic theme baseline: %+v %v", receipt, err)
		}
	})
	t.Run("SharedRuntimeRemoteWorkers", func(t *testing.T) {
		assertSharedWordPressTemplateRuntime(t, root, driver, "", store.Policy, candidate, nil, 2)
	})
}

func themeArtifactDriver(t *testing.T, driver, action string) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), driver, action).CombinedOutput()
	if err != nil {
		t.Fatalf("isolated Linux theme worker %s: %s: %v", action, out, err)
	}
	if action == "permissions" {
		t.Log(strings.TrimSpace(string(out)))
	}
}

type themeFixtureDispatchFault struct {
	armed          atomic.Bool
	interruption   atomic.Pointer[string]
	applies        atomic.Int32
	restores       atomic.Int32
	statusRequests atomic.Int32
	dropRestore    atomic.Bool
}

func themeArtifactFixtureRelay(t *testing.T, driver string, fault *themeFixtureDispatchFault) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		command := exec.CommandContext(r.Context(), driver, "request")
		restoring := false
		if fault.armed.Load() {
			payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
			var packet themeartifact.ControlRequest
			if err != nil || json.Unmarshal(payload, &packet) != nil {
				http.Error(w, "invalid isolated worker packet", http.StatusBadRequest)
				return
			}
			switch packet.Action {
			case "apply":
				fault.applies.Add(1)
			case "restore":
				fault.restores.Add(1)
				restoring = true
			case "status":
				fault.statusRequests.Add(1)
				operation := packet.Operation
				if fault.interruption.CompareAndSwap(nil, &operation) {
					http.Error(w, "isolated status interruption before apply", http.StatusServiceUnavailable)
					return
				}
			}
			command.Stdin = bytes.NewReader(payload)
		} else {
			command.Stdin = r.Body
		}
		raw, err := command.Output()
		if err != nil {
			t.Logf("isolated theme worker relay: %v", err)
			http.Error(w, "fixture relay", http.StatusBadGateway)
			return
		}
		response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), r)
		if err != nil {
			t.Logf("isolated theme worker response: %v", err)
			http.Error(w, "fixture relay", http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		if restoring && response.StatusCode == http.StatusOK && fault.dropRestore.CompareAndSwap(true, false) {
			http.Error(w, "isolated lost response after committed Classic restore", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	})
}

func writeThemeArtifactFixture(t *testing.T, root, label string, candidate, fatal bool) map[string][]byte {
	t.Helper()
	lead := ""
	if fatal {
		lead = `<?php if (wp_get_environment_type() === 'local' && get_stylesheet() === 'artex-managed') {
    throw new RuntimeException('Isolated theme recovery fixture');
} ?>`
	}
	template := lead + `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>ARTEXSEO 隔离主题</title><link rel="stylesheet" href="<?= esc_url(get_stylesheet_uri()) ?>">
</head><body><main><div><h1>` + label + `</h1>
<?php if (have_posts()) { the_post(); echo '<h2>' . esc_html(get_the_title()) . '</h2>'; } ?>
<p><a href="<?= esc_url(home_url('/artex-theme-article/')) ?>">查看本站专题</a></p></div>
<img src="<?= esc_url(get_stylesheet_directory_uri() . '/assets/site-image.png') ?>" width="120" height="100" alt="站点本地示意图">
</main></body></html>`
	background := "#f8f9fb"
	if candidate {
		background = "#d9ebef"
	}
	style := `/*
Theme Name: ARTEXSEO Classic Artifact Fixture
Version: 1.0
*/
body { margin: 0; color: #142133; background: ` + background + `; font: 18px sans-serif; }
main { margin: 0 auto; padding: 24px; display: flex; gap: 22px; max-width: 800px; }
h1 { margin: 0; font-size: 26px; }
img { object-fit: cover; border-radius: 8px; }
@media (max-width: 600px) { main { flex-direction: column; } }`
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+X2eQAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"index.php": []byte(template), "style.css": []byte(style), "assets/site-image.png": png}
	for name, data := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func themeArtifactScreens(t *testing.T, mode, label string, argsForChecks ...string) []themeartifact.Check {
	t.Helper()
	args := append([]string{"../integrations/wordpress/test/theme-artifact-browser.cjs", mode, label}, argsForChecks...)
	output, err := exec.CommandContext(t.Context(), "node", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("isolated Chromium at 1440px and 412px: %s: %v", output, err)
	}
	var checks []themeartifact.Check
	if err := json.Unmarshal(output, &checks); err != nil || len(checks) != 2 {
		t.Fatalf("invalid native render evidence: %q: %v", output, err)
	}
	return checks
}

func lintThemeArtifactFixture(t *testing.T) []byte {
	t.Helper()
	command := os.Getenv("ARTEX_WP_FIXTURE_ARTIFACT_LINT")
	if command == "" {
		t.Fatal("isolated PHP syntax validation fixture is unavailable")
	}
	output, err := exec.CommandContext(t.Context(), command).CombinedOutput()
	if err != nil {
		t.Fatalf("PHP syntax validation: %s: %v", output, err)
	}
	return output
}

func assertThemeTemplate(t *testing.T, checks []themeartifact.Check, data []byte) {
	t.Helper()
	for _, check := range checks {
		if check.Source != themeartifact.Digest(data) || check.At1440 == check.At412 {
			t.Fatalf("incorrect template or viewport evidence for %s", check.Route)
		}
	}
}

func prepareThemeArtifactFixture(t *testing.T, before, after map[string][]byte, previews, baseline []themeartifact.Check, lint []byte, operation string) themeartifact.Artifact {
	t.Helper()
	sum := func(files map[string][]byte) string {
		manifest := make([]themeartifact.File, 0, len(files))
		for name, data := range files {
			manifest = append(manifest, themeartifact.File{Path: name, Hash: themeartifact.Digest(data)})
		}
		digest, err := themeartifact.Manifest(manifest)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	var changes []themeartifact.Change
	for _, name := range []string{"index.php", "style.css"} {
		if !bytes.Equal(before[name], after[name]) {
			changes = append(changes, themeartifact.Change{Path: name, Before: themeartifact.Digest(before[name]),
				After: themeartifact.Digest(after[name]), Data: after[name]})
		}
	}
	verified, err := json.Marshal(previews)
	if err != nil {
		t.Fatal(err)
	}
	source, err := json.Marshal(baseline)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	return themeartifact.Artifact{Version: themeartifact.Contract, Adapter: "classic_theme_files@1", ID: operation,
		Site: wpFixtureSite, Task: "fixture-classic-work", Theme: "artex-managed", PolicyRevision: 1,
		Source: sum(before), Target: sum(after), TemplateEvidence: themeartifact.Digest(source), Changes: changes,
		Issued: now, Expires: now.Add(5 * time.Minute), Evidence: themeartifact.Evidence{
			CodeRole: themeartifact.Digest([]byte("isolated implementation role")), ReviewRole: themeartifact.Digest([]byte("isolated review role")),
			VisualRole: themeartifact.Digest([]byte("isolated visual role")), CodeReview: themeartifact.Digest(append(slices.Clone(source), lint...)),
			VisualReview: themeartifact.Digest(verified), StaticCheck: themeartifact.Digest(lint),
			NativeVersion: wpFixtureCLI(t, "core", "version"), Checks: previews,
		}}
}

func applyThemeArtifactFixture(t *testing.T, store themeartifact.Store, client themeartifact.ControlClient, artifact themeartifact.Artifact) themeartifact.Receipt {
	t.Helper()
	now := time.Now().UTC()
	signature, err := artifact.Sign(store.Policy, store.Key, now)
	if err != nil {
		t.Fatal(err)
	}
	first, err := client.Apply(t.Context(), artifact, signature)
	if err != nil || first.State != "applied" || first.Target != artifact.Target {
		t.Fatalf("atomic signed deployment failed: %+v %v", first, err)
	}
	replay, err := client.Apply(t.Context(), artifact, signature)
	if err != nil || replay != first {
		t.Fatalf("the same operation was not idempotent: %+v %v", replay, err)
	}
	return first
}

func themeArtifactStatus(t *testing.T, fixture *wpFixture, path string) int {
	status, _ := themeArtifactPublic(t, fixture, path)
	return status
}

func themeArtifactPublic(t *testing.T, fixture *wpFixture, path string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, wpFixtureOrigin+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Cache-Control", "no-store")
	res, err := fixture.transport.base.RoundTrip(request)
	if err != nil {
		t.Fatal(fmt.Errorf("read real WordPress response: %w", err))
	}
	defer res.Body.Close()
	if uid := res.Header.Get("X-Artex-Fixture-PHP-UID"); uid != "33" {
		t.Fatalf("native WordPress response did not run with PHP reader UID 33: status=%d uid=%q", res.StatusCode, uid)
	}
	return res.StatusCode, res.Header.Get("X-Artex-Fixture-Template-SHA256")
}
