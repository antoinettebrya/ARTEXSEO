package server

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

// The first Worker and WordPress share the Linux fixture's native mounted
// filesystem. The second Worker starts from the same reviewed source in a
// separate store. Both are enrolled through the regular mTLS configuration.
func sharedThemeRemoteWorkers(t *testing.T, staging, source, driver string, policy themeartifact.Policy, port int, replica bool) ([]seoRemoteThemeWorker, *isolatedClusterPeer) {
	t.Helper()
	installation := currentWPReleasePilot().Remote
	scope := themeartifact.RemoteScope{Installation: installation, Worker: "wordpress-node"}
	if !scope.Valid() {
		t.Fatal("the real WordPress fixture did not advertise a usable installation ID")
	}
	now := time.Now()
	issue := func(usage x509.ExtKeyUsage, subject int64) ([]byte, []byte) {
		t.Helper()
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(subject), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
			IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
			ExtKeyUsage: []x509.ExtKeyUsage{usage}}
		if usage == x509.ExtKeyUsageServerAuth {
			cert.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1)}
		}
		der, err := x509.CreateCertificate(rand.Reader, cert, cert, public, private)
		if err != nil {
			t.Fatal(err)
		}
		key, err := x509.MarshalPKCS8PrivateKey(private)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	}
	serverCert, serverKey := issue(x509.ExtKeyUsageServerAuth, 101)
	clientCert, clientKey := issue(x509.ExtKeyUsageClientAuth, 102)
	remoteName := "remote-" + strconv.Itoa(port)
	remoteDir := filepath.Join(staging, remoteName)
	if err := os.Mkdir(remoteDir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(root, name string, data []byte) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	keyFile := write(remoteDir, "signing-key", []byte(hex.EncodeToString(key)))
	write(remoteDir, "server-cert.pem", serverCert)
	write(remoteDir, "server-key.pem", serverKey)
	write(remoteDir, "client-ca.pem", clientCert)
	workerDirectory := "/run/artex-fixture/" + remoteName
	config, err := json.Marshal(map[string]any{
		"root": "/artex-theme-store/active", "key_file": workerDirectory + "/signing-key", "policy": policy,
		"remote": map[string]any{"listen": "0.0.0.0:" + strconv.Itoa(port), "installation_id": scope.Installation, "worker_id": scope.Worker,
			"tls": themeartifact.TLSFiles{Certificate: workerDirectory + "/server-cert.pem", Key: workerDirectory + "/server-key.pem",
				CA: workerDirectory + "/client-ca.pem"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	write(remoteDir, "worker.json", config)
	endpoint, err := exec.CommandContext(t.Context(), driver, "remote", strconv.Itoa(port)).CombinedOutput()
	address := strings.TrimSpace(string(endpoint))
	host, _, addressErr := net.SplitHostPort(address)
	if err != nil || addressErr != nil || host != "127.0.0.1" {
		t.Fatalf("isolated HTTPS Theme Worker: %s %v", endpoint, err)
	}
	clientRoot := t.TempDir()
	first := seoRemoteThemeWorker{Scope: scope, Endpoint: "https://" + address, KeyFile: keyFile,
		TLS: themeartifact.TLSFiles{Certificate: write(clientRoot, "client.pem", clientCert), Key: write(clientRoot, "client-key.pem", clientKey),
			CA: write(clientRoot, "server-ca.pem", serverCert)}}
	client, _, err := newSEOThemeWorker(seoMountedTheme{RemoteWorkers: []seoRemoteThemeWorker{first}}, policy, scope)
	if err != nil {
		t.Fatal(err)
	}
	waitSEOAcceptanceFor(t, 10*time.Second, "isolated WordPress HTTPS Theme Worker", func() bool {
		info, err := client.Info(t.Context())
		return err == nil && info.Scope == scope && info.Site == policy.Site
	})
	if !replica {
		return []seoRemoteThemeWorker{first}, nil
	}
	second := startIsolatedClusterPeer(t, policy, themeartifact.RemoteScope{Installation: installation, Worker: "replica-worker"}, source,
		bytes.Repeat([]byte{17}, 32))
	second.failNextApply.Store(true)
	return []seoRemoteThemeWorker{first, second.config}, second
}
