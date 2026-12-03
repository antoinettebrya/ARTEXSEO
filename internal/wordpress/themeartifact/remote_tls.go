package themeartifact

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// TLSFiles names operator-managed mTLS material. Trust can overlap across
// rotation by loading a CA bundle and, when configured, both leaf digests.
type TLSFiles struct {
	Certificate string   `json:"certificate_file"`
	Key         string   `json:"key_file"`
	CA          string   `json:"ca_file"`
	PeerSHA256  []string `json:"peer_sha256,omitempty"`
}

func LoadClientTLS(files TLSFiles) (*tls.Config, error) {
	return loadRemoteTLS(files, false)
}

func LoadServerTLS(files TLSFiles) (*tls.Config, error) {
	return loadRemoteTLS(files, true)
}

func loadRemoteTLS(files TLSFiles, server bool) (*tls.Config, error) {
	if len(files.PeerSHA256) > 8 || slices.ContainsFunc(files.PeerSHA256, func(value string) bool { return !validDigest(value) }) {
		return nil, ErrIdentity
	}
	certRaw, err := readRemoteCredential(files.Certificate, false)
	if err != nil {
		return nil, err
	}
	keyRaw, err := readRemoteCredential(files.Key, true)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(certRaw, keyRaw)
	if err != nil {
		return nil, ErrIdentity
	}
	ca, err := readRemoteCredential(files.CA, false)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, ErrIdentity
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}
	if server {
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
		cfg.ClientCAs = pool
	} else {
		cfg.RootCAs = pool
	}
	if len(files.PeerSHA256) > 0 {
		allowed := slices.Clone(files.PeerSHA256)
		cfg.VerifyConnection = func(connection tls.ConnectionState) error {
			if len(connection.VerifiedChains) == 0 || len(connection.PeerCertificates) == 0 ||
				!slices.Contains(allowed, Digest(connection.PeerCertificates[0].Raw)) {
				return ErrIdentity
			}
			return nil
		}
	}
	return cfg, nil
}

func readRemoteCredential(path string, private bool) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, ErrIdentity
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	const limit = 256 << 10
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit || private && info.Mode().Perm()&0077 != 0 {
		return nil, ErrIdentity
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) > limit {
		return nil, ErrIdentity
	}
	return raw, nil
}
