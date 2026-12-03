package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/google/uuid"
)

func TestThemeWorkerRemoteProcessRestartsWithBoundIdentity(t *testing.T) {
	const childConfig = "ARTEX_TEST_REMOTE_WORKER_CHILD_CONFIG"
	if path := os.Getenv(childConfig); path != "" {
		cfg, key, err := loadConfig(path)
		if err == nil {
			err = serve(t.Context(), cfg, key)
		}
		if err != nil {
			t.Fatal(err)
		}
		return
	}

	work := t.TempDir()
	certificate := workerProcessTLSFiles(t, work)
	key := bytes.Repeat([]byte{8}, 32)
	keyFile := filepath.Join(work, "signing.hex")
	if err := os.WriteFile(keyFile, []byte(hex.EncodeToString(key)), 0600); err != nil {
		t.Fatal(err)
	}
	allocated, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := allocated.Addr().String()
	if err := allocated.Close(); err != nil {
		t.Fatal(err)
	}
	scope := themeartifact.RemoteScope{Installation: uuid.NewString(), Worker: "separate-worker"}
	cfg := configuration{Root: t.TempDir(), Key: keyFile, Policy: themeartifact.Policy{Site: "test-site",
		Theme: "test-theme", Revision: 7, Files: []string{"index.php"}, Routes: []string{"/"}},
		Remote: &remoteConfiguration{Listen: address, RemoteScope: scope, TLS: certificate}}
	source := t.TempDir()
	const content = "<?php echo 'isolated theme fixture';"
	if err := os.WriteFile(filepath.Join(source, "index.php"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	store := themeartifact.Store{Root: cfg.Root, Policy: cfg.Policy, Key: key}
	if err := store.Initialize(source); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Source([]string{"index.php"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(work, "worker.json")
	if err := os.WriteFile(configPath, raw, 0600); err != nil {
		t.Fatal(err)
	}

	clientTLS, err := themeartifact.LoadClientTLS(certificate)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestThemeWorkerRemoteProcessRestartsWithBoundIdentity$")
		child.Env = append(os.Environ(), childConfig+"="+configPath)
		var childOutput bytes.Buffer
		child.Stdout, child.Stderr = &childOutput, &childOutput
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		client, err := themeartifact.NewRemoteControlClient("https://"+address, cfg.Policy, key, scope, clientTLS)
		if err != nil {
			_ = child.Process.Kill()
			_ = child.Wait()
			t.Fatal(err)
		}
		var info themeartifact.WorkerInfo
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			info, err = client.Info(ctx)
			cancel()
			if err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if killErr := child.Process.Kill(); killErr != nil {
			_ = child.Wait()
			t.Fatalf("worker did not remain active: %v: %s", killErr, childOutput.String())
		}
		_ = child.Wait()
		if err != nil || info.Scope != scope || info.CurrentVersion != snapshot.Version || info.Revision != cfg.Policy.Revision {
			t.Fatalf("separate mTLS worker returned an unexpected version or identity: %+v %v: %s", info, err, childOutput.String())
		}
	}
}

func workerProcessTLSFiles(t *testing.T, dir string) themeartifact.TLSFiles {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(11), Subject: pkix.Name{CommonName: "isolated worker smoke"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		BasicConstraintsValid: true, IsCA: true, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, privateFile := filepath.Join(dir, "fixture-cert.pem"), filepath.Join(dir, "fixture-key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privateFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}), 0600); err != nil {
		t.Fatal(err)
	}
	return themeartifact.TLSFiles{Certificate: certFile, Key: privateFile, CA: certFile,
		PeerSHA256: []string{themeartifact.Digest(der)}}
}
