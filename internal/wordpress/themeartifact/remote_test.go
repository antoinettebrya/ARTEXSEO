package themeartifact

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

type remoteTLSFixture struct {
	server, client TLSFiles
}

func newRemoteTLSFixture(t *testing.T) remoteTLSFixture {
	t.Helper()
	dir := t.TempDir()
	newKey := func() *ecdsa.PrivateKey {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	save := func(name string, block *pem.Block) string {
		t.Helper()
		path := filepath.Join(dir, name+".pem")
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	now := time.Now()
	caKey := newKey()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "isolated theme tests"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caCert, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	authority := save("ca", &pem.Block{Type: "CERTIFICATE", Bytes: caCert})
	makeLeaf := func(name string, serial int64, usage x509.ExtKeyUsage) (TLSFiles, string) {
		t.Helper()
		key := newKey()
		leaf := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name},
			NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
			IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
			KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		private, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return TLSFiles{Certificate: save(name, &pem.Block{Type: "CERTIFICATE", Bytes: der}),
			Key: save(name+"-private", &pem.Block{Type: "EC PRIVATE KEY", Bytes: private}), CA: authority}, Digest(der)
	}
	server, serverPin := makeLeaf("worker", 2, x509.ExtKeyUsageServerAuth)
	client, clientPin := makeLeaf("centre", 3, x509.ExtKeyUsageClientAuth)
	server.PeerSHA256, client.PeerSHA256 = []string{clientPin}, []string{serverPin}
	return remoteTLSFixture{server: server, client: client}
}

func startRemoteWorkerFixture(t *testing.T, store Store, scope RemoteScope, files remoteTLSFixture, previous ...RemoteSigningKey) *httptest.Server {
	t.Helper()
	handler, err := store.RemoteHandler(scope, previous...)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS, err = LoadServerTLS(files.server)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func fixtureRemoteClient(t *testing.T, server *httptest.Server, store Store, scope RemoteScope, files remoteTLSFixture) ControlClient {
	t.Helper()
	tlsConfig, err := LoadClientTLS(files.client)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewRemoteControlClient(server.URL, store.Policy, store.Key, scope, tlsConfig)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func remoteStoreFixture(t *testing.T) (Store, RemoteScope) {
	t.Helper()
	source := t.TempDir()
	for name, content := range map[string]string{"index.php": "<?php echo 'original';", "archive.php": "<?php echo 'private archive';"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	store := Store{Root: t.TempDir(), Key: bytes.Repeat([]byte{9}, 32), Policy: Policy{Site: "fixture-site",
		Theme: "fixture-theme", Revision: 2, Routes: []string{"/"}, Files: []string{"index.php"}}}
	if err := store.Initialize(source); err != nil {
		t.Fatal(err)
	}
	return store, RemoteScope{Installation: uuid.NewString(), Worker: "fixture-worker"}
}

func fixtureRemoteArtifact(t *testing.T, store Store, path, body string) (Artifact, string, string) {
	t.Helper()
	snapshot, err := store.Source([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	old := Digest([]byte(snapshot.Sources[path]))
	next := Digest([]byte(body))
	for i, file := range snapshot.Manifest {
		if file.Path == path {
			snapshot.Manifest[i].Hash = next
		}
	}
	target, err := Manifest(snapshot.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := Artifact{Version: Contract, Adapter: ClassicAdapter, ID: uuid.NewString(), Site: store.Policy.Site,
		Task: uuid.NewString(), Theme: store.Policy.Theme, PolicyRevision: store.Policy.Revision,
		Source: snapshot.Version, Target: target, TemplateEvidence: Digest([]byte("source evidence")),
		Issued: now, Expires: now.Add(2 * time.Minute),
		Changes: []Change{{Path: path, Before: old, After: next, Data: []byte(body)}},
		Evidence: Evidence{CodeRole: Digest([]byte("writer")), ReviewRole: Digest([]byte("reviewer")),
			VisualRole: Digest([]byte("visual")), CodeReview: Digest([]byte("code review")),
			VisualReview: Digest([]byte("visual review")), StaticCheck: Digest([]byte("lint")),
			NativeVersion: "isolated fixture", Checks: []Check{{Route: "/", Source: old,
				At1440: Digest([]byte("desktop")), At412: Digest([]byte("mobile"))}}}}
	signature, err := artifact.Sign(store.Policy, store.Key, now)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	return artifact, signature, Digest(raw)
}

type remoteFixtureTransport func(*http.Request) (*http.Response, error)

func (f remoteFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRemoteThemeWorkerDeploymentLostReplyAndRestart(t *testing.T) {
	ctx := t.Context()
	store, scope := remoteStoreFixture(t)
	tlsFixture := newRemoteTLSFixture(t)
	server := startRemoteWorkerFixture(t, store, scope, tlsFixture)
	client := fixtureRemoteClient(t, server, store, scope, tlsFixture)
	artifact, signature, payload := fixtureRemoteArtifact(t, store, "index.php", "<?php echo 'approved change';")
	info, err := client.Info(ctx)
	if err != nil || info.CurrentVersion != artifact.Source || info.Scope != scope || info.Revision != store.Policy.Revision {
		t.Fatalf("worker identity or active version mismatch: %+v %v", info, err)
	}
	source, err := client.Source(ctx, []string{"index.php"})
	if err != nil || source.Version != artifact.Source || len(source.Manifest) != 2 || len(source.Sources) != 1 ||
		source.Sources["index.php"] != "<?php echo 'original';" {
		t.Fatalf("remote source exceeded its allowed scope or hash binding: %+v %v", source, err)
	}
	stale, staleSignature, _ := fixtureRemoteArtifact(t, store, "index.php", "<?php echo 'stale candidate';")

	transport := client.client.Transport
	lost := errors.New("isolated transport dropped the successful apply response")
	client.client.Transport = remoteFixtureTransport(func(req *http.Request) (*http.Response, error) {
		resp, err := transport.RoundTrip(req)
		if err == nil && resp.StatusCode == http.StatusOK {
			_ = resp.Body.Close()
			return nil, lost
		}
		return resp, err
	})
	if _, err := client.Apply(ctx, artifact, signature); !errors.Is(err, lost) {
		t.Fatalf("expected to lose the response after authenticated apply: %v", err)
	}
	server.Close()
	// Reproduce a process that died after atomically switching current but
	// before advancing the durable prepared receipt.
	if err := store.locked(func(root *os.Root) error {
		receipt, err := loadReceipt(root, artifact.ID)
		if err != nil {
			return err
		}
		receipt.State = "prepared"
		return saveReceipt(root, receipt)
	}); err != nil {
		t.Fatal(err)
	}
	server = startRemoteWorkerFixture(t, store, scope, tlsFixture)
	client = fixtureRemoteClient(t, server, store, scope, tlsFixture)
	receipt, err := client.Status(ctx, artifact.ID, payload)
	if err != nil || receipt.Operation != artifact.ID || receipt.State != "applied" || receipt.Target != artifact.Target {
		t.Fatalf("restart failed to reconcile the original operation: %+v %v", receipt, err)
	}
	if again, err := client.Apply(ctx, artifact, signature); err != nil || again != receipt {
		t.Fatalf("retry did not reuse the original receipt: %+v %v", again, err)
	}
	if _, err := client.Apply(ctx, stale, staleSignature); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale CAS overwrote active generation: %v", err)
	}
	for range 2 {
		restored, err := client.Restore(ctx, artifact.ID, payload)
		if err != nil || restored.Operation != artifact.ID || restored.State != "restored" {
			t.Fatalf("conditional restore lost the original operation: %+v %v", restored, err)
		}
	}
	info, err = client.Info(ctx)
	if err != nil || info.CurrentVersion != artifact.Source {
		t.Fatalf("independent active version did not return to source: %+v %v", info, err)
	}

	second, secondSig, secondPayload := fixtureRemoteArtifact(t, store, "index.php", "<?php echo 'approved replacement';")
	if _, err := client.Apply(ctx, second, secondSig); err != nil {
		t.Fatal(err)
	}
	other, otherSig, _ := fixtureRemoteArtifact(t, store, "index.php", "<?php echo 'independent revision';")
	if _, err := client.Apply(ctx, other, otherSig); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Restore(ctx, second.ID, secondPayload); !errors.Is(err, ErrConflict) {
		t.Fatalf("restore overwrote an independent active revision: %v", err)
	}
	info, err = client.Info(ctx)
	if err != nil || info.CurrentVersion != other.Target {
		t.Fatalf("independent generation was not preserved: %+v %v", info, err)
	}
}

func TestRemoteThemeWorkerRejectsCrossScopeAndReplayedPackets(t *testing.T) {
	ctx := t.Context()
	store, scope := remoteStoreFixture(t)
	tlsFixture := newRemoteTLSFixture(t)
	server := startRemoteWorkerFixture(t, store, scope, tlsFixture)
	client := fixtureRemoteClient(t, server, store, scope, tlsFixture)
	if _, err := client.Source(ctx, []string{"archive.php"}); !errors.Is(err, ErrScope) {
		t.Fatalf("client requested a file outside its policy: %v", err)
	}

	wider, wrongSite := store, store
	wider.Policy.Files = []string{"index.php", "archive.php"}
	wrongSite.Policy.Site = "other-site"
	artifact, signature, payload := fixtureRemoteArtifact(t, wider, "archive.php", "<?php echo 'scope fixture';")
	widerClient := fixtureRemoteClient(t, server, wider, scope, tlsFixture)
	if _, err := widerClient.Apply(ctx, artifact, signature); !errors.Is(err, ErrScope) {
		t.Fatalf("worker did not return a definite scope rejection: %v", err)
	}
	if _, err := widerClient.Status(ctx, artifact.ID, payload); !errors.Is(err, ErrAbsent) {
		t.Fatalf("rejected package left an operation receipt: %v", err)
	}
	observedAfter := time.Now()
	if info, err := widerClient.Info(ctx); err != nil || info.ObservedAt.Before(observedAfter) {
		t.Fatalf("worker did not attest when it read the active generation: %+v %v", info, err)
	}
	if _, err := widerClient.Source(ctx, []string{"archive.php"}); !errors.Is(err, ErrIdentity) {
		t.Fatalf("worker returned a file outside its own ACL: %v", err)
	}
	if _, err := fixtureRemoteClient(t, server, wrongSite, scope, tlsFixture).Info(ctx); !errors.Is(err, ErrIdentity) {
		t.Fatalf("worker accepted a cross-site request: %v", err)
	}
	wrongScope := scope
	wrongScope.Installation = uuid.NewString()
	if _, err := fixtureRemoteClient(t, server, store, wrongScope, tlsFixture).Info(ctx); !errors.Is(err, ErrIdentity) {
		t.Fatalf("worker accepted a cross-installation request: %v", err)
	}
	if _, err := store.RemoteHandler(wrongScope); !errors.Is(err, ErrIdentity) {
		t.Fatalf("worker started with the wrong durable site installation binding: %v", err)
	}
	wrongScope = scope
	wrongScope.Worker = "different-worker"
	if _, err := fixtureRemoteClient(t, server, store, wrongScope, tlsFixture).Info(ctx); !errors.Is(err, ErrIdentity) {
		t.Fatalf("worker accepted a mismatched worker audience: %v", err)
	}

	tlsConfig, err := LoadClientTLS(tlsFixture.client)
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig.Certificates = nil
	untrusted := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig}, Timeout: 3 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+remoteControlPath, bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	if response, err := untrusted.Do(req); err == nil {
		response.Body.Close()
		t.Fatal("worker accepted TLS without a client certificate")
	}

	now := time.Now()
	makeInfo := func(at time.Time) remoteRequest {
		request := client.makeRequest("info", "", "")
		request.Expires = at.Add(45 * time.Second)
		return remoteRequest{Contract: RemoteControlContract, Scope: scope, ID: uuid.NewString(), Issued: at,
			Revision: store.Policy.Revision, Control: request}
	}
	sendPacket := func(packet remoteRequest) int {
		t.Helper()
		signature, err := packet.signature(store.Key)
		if err != nil {
			t.Fatal(err)
		}
		packet.Signature = hex.EncodeToString(signature)
		raw, err := json.Marshal(packet)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.remoteURL, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode
	}
	packet := makeInfo(now)
	if status := sendPacket(packet); status != http.StatusOK {
		t.Fatalf("fresh signed request was refused: HTTP %d", status)
	}
	if status := sendPacket(packet); status != http.StatusConflict {
		t.Fatalf("identical request ID was replayed: HTTP %d", status)
	}
	if status := sendPacket(makeInfo(now.Add(-time.Minute))); status != http.StatusForbidden {
		t.Fatalf("expired request was accepted: HTTP %d", status)
	}
}

func TestRemoteThemeWorkerSigningAndTLSTrustRotation(t *testing.T) {
	store, scope := remoteStoreFixture(t)
	tlsFixture := newRemoteTLSFixture(t)
	initial := startRemoteWorkerFixture(t, store, scope, tlsFixture)
	oldClient := fixtureRemoteClient(t, initial, store, scope, tlsFixture)
	artifact, signature, payload := fixtureRemoteArtifact(t, store, "index.php", "<?php echo 'rotation fixture';")
	if _, err := oldClient.Apply(t.Context(), artifact, signature); err != nil {
		t.Fatal(err)
	}
	initial.Close()
	rotated := store
	rotated.Key = bytes.Repeat([]byte{17}, 32)
	overlapTLS := tlsFixture
	overlapTLS.server.PeerSHA256 = append(overlapTLS.server.PeerSHA256, Digest([]byte("next leaf pin")))
	overlap := startRemoteWorkerFixture(t, rotated, scope, overlapTLS,
		RemoteSigningKey{Key: store.Key, ValidUntil: time.Now().Add(time.Minute)})
	if _, err := fixtureRemoteClient(t, overlap, store, scope, tlsFixture).Info(t.Context()); err != nil {
		t.Fatalf("explicit previous key overlap was refused: %v", err)
	}
	overlap.Close()

	current := startRemoteWorkerFixture(t, rotated, scope, tlsFixture,
		RemoteSigningKey{Key: store.Key, ValidUntil: time.Now().Add(-time.Minute)})
	if _, err := fixtureRemoteClient(t, current, store, scope, tlsFixture).Info(t.Context()); !errors.Is(err, ErrIdentity) {
		t.Fatalf("expired previous key was accepted: %v", err)
	}
	newClient := fixtureRemoteClient(t, current, rotated, scope, tlsFixture)
	if _, err := newClient.Status(t.Context(), artifact.ID, payload); err != nil {
		t.Fatalf("old receipt could not be read with the rotated key: %v", err)
	}
	if _, err := newClient.Restore(t.Context(), artifact.ID, payload); err != nil {
		t.Fatalf("rotated key lost the original recovery pointer: %v", err)
	}

	badPin := tlsFixture
	badPin.client.PeerSHA256 = []string{Digest([]byte("incorrect server leaf digest"))}
	if _, err := fixtureRemoteClient(t, current, rotated, scope, badPin).Info(t.Context()); err == nil {
		t.Fatal("control accepted an unpinned server certificate")
	}
	insecure := &tls.Config{InsecureSkipVerify: true} // Deliberately rejected by the constructor.
	if _, err := NewRemoteControlClient(current.URL, rotated.Policy, rotated.Key, scope, insecure); !errors.Is(err, ErrIdentity) {
		t.Fatalf("insecure client configuration was accepted: %v", err)
	}
}

func TestRemoteThemeWorkerDistinguishesReplayRejectionFromVersionConflict(t *testing.T) {
	store, scope := remoteStoreFixture(t)
	files := newRemoteTLSFixture(t)
	server := startRemoteWorkerFixture(t, store, scope, files)
	client := fixtureRemoteClient(t, server, store, scope, files)
	for _, reason := range []string{"request_replay_or_window_full", "source_changed"} {
		client.client.Transport = remoteFixtureTransport(func(_ *http.Request) (*http.Response, error) {
			raw, _ := json.Marshal(map[string]string{"reason": reason})
			return &http.Response{StatusCode: http.StatusConflict, Body: io.NopCloser(bytes.NewReader(raw))}, nil
		})
		_, err := client.Status(t.Context(), uuid.NewString(), Digest([]byte("bound candidate")))
		if err == nil || errors.Is(err, ErrConflict) != (reason == "source_changed") {
			t.Fatalf("unexpected conflict classification for %s: %v", reason, err)
		}
	}
}

func TestRemoteThemeWorkerObservesReceiptAndGenerationTogether(t *testing.T) {
	ctx := t.Context()
	store, scope := remoteStoreFixture(t)
	keys := newRemoteTLSFixture(t)
	server := startRemoteWorkerFixture(t, store, scope, keys)
	client := fixtureRemoteClient(t, server, store, scope, keys)
	artifact, proof, payload := fixtureRemoteArtifact(t, store, "index.php", "<?php echo 'observed apply';")
	started := time.Now()
	absent, err := client.ObserveOperation(ctx, artifact.ID, payload)
	if err != nil || absent.Operation != artifact.ID || absent.Payload != payload || absent.Receipt != nil ||
		absent.Worker.Scope != scope || absent.Worker.CurrentVersion != artifact.Source || absent.Worker.ObservedAt.Before(started) {
		t.Fatalf("confirmed absence was not bound to the active verified source: %+v %v", absent, err)
	}
	if _, err := client.Apply(ctx, artifact, proof); err != nil {
		t.Fatal(err)
	}
	// Roll the durable status record back to prepared after the switch to
	// reproduce a Worker that stopped before recording its apply result.
	forceReceiptState := func(state string) {
		t.Helper()
		if err := store.locked(func(root *os.Root) error {
			receipt, err := loadReceipt(root, artifact.ID)
			if err != nil {
				return err
			}
			receipt.State = state
			return saveReceipt(root, receipt)
		}); err != nil {
			t.Fatal(err)
		}
	}
	forceReceiptState("prepared")
	server.Close()
	server = startRemoteWorkerFixture(t, store, scope, keys)
	client = fixtureRemoteClient(t, server, store, scope, keys)
	applied, err := client.ObserveOperation(ctx, artifact.ID, payload)
	if err != nil || applied.Receipt == nil || applied.Receipt.State != "applied" ||
		applied.Worker.CurrentVersion != artifact.Target || !applied.Worker.ObservedAt.After(absent.Worker.ObservedAt) {
		t.Fatalf("apply result was not recovered from a single observation: %+v %v", applied, err)
	}
	if _, err := client.ObserveOperation(ctx, artifact.ID, Digest([]byte("wrong payload"))); err == nil {
		t.Fatal("a mismatched payload received an operation observation")
	}
	if _, err := client.Restore(ctx, artifact.ID, payload); err != nil {
		t.Fatal(err)
	}
	forceReceiptState("restoring")
	restored, err := client.ObserveOperation(ctx, artifact.ID, payload)
	if err != nil || restored.Receipt == nil || restored.Receipt.State != "restored" || restored.Worker.CurrentVersion != artifact.Source {
		t.Fatalf("restore result was not recovered from a single observation: %+v %v", restored, err)
	}
	independent, proof, _ := fixtureRemoteArtifact(t, store, "index.php", "<?php echo 'independent change';")
	if _, err := client.Apply(ctx, independent, proof); err != nil {
		t.Fatal(err)
	}
	drifted, err := client.ObserveOperation(ctx, artifact.ID, payload)
	if err != nil || drifted.Receipt == nil || *drifted.Receipt != *restored.Receipt || drifted.Worker.CurrentVersion != independent.Target {
		t.Fatalf("independent generation was conflated with the original receipt: %+v %v", drifted, err)
	}
}
