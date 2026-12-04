package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestWordPressPairingAcrossRuntime(t *testing.T) {
	const site = "wp-pairing-fixture"
	addr := os.Getenv("ARTEX_WP_PAIRING_ADDR")
	if addr == "" {
		t.Skip("requires an isolated WordPress installation with a generated connection code")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("pairing fixture must use loopback")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(wpFixtureFile(t, "ARTEX_WP_PAIRING_CERT")) {
		t.Fatal("invalid fixture certificate")
	}
	code := strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_PAIRING_CODE")))
	pairing, err := wordpress.ParsePairingCode(code)
	if err != nil {
		t.Fatal(err)
	}
	transport := &wpFixtureTransport{base: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, destination string) (net.Conn, error) {
			if destination != strings.TrimPrefix(pairing.Origin, "https://")+":443" {
				return nil, errors.New("pairing fixture refused a different site")
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}}}
	t.Cleanup(transport.base.(*http.Transport).CloseIdleConnections)
	pg := seoRuntimeTestDB(t)
	m := &Manager{pg: pg, legacyHistoryOnly: true, tasks: map[string]*Task{}}
	s := &Server{m: m, engine: NewEngine(m), ctx: t.Context(), jwtKey: []byte("wp-isolated-pairing-test"),
		skillDir: "../skills", seoWordPressTransport: transport}
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	for _, item := range []db.SEOSite{
		{ID: site, Name: "Pairing fixture", Origin: pairing.Origin},
		{ID: "wrong-site", Name: "Wrong site", Origin: "https://other-pairing.example"},
	} {
		if _, err := pg.RegisterSEOSite(t.Context(), item); err != nil {
			t.Fatal(err)
		}
	}
	admin, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	f := &wpFixture{t: t, pg: pg, router: s.Handler(), transport: transport, credential: pairing.Credential,
		admin: admin, session: map[string]string{}}
	viewer := f.member("pairing-viewer", "read_only", site)
	route := "/api/seo/v1/sites/" + site + "/wordpress"
	input := map[string]any{"pairing_code": code, "expected_revision": 0}
	f.request("PUT", route, viewer, input, "", http.StatusForbidden, nil)
	f.request("PUT", "/api/seo/v1/sites/wrong-site/wordpress", "admin", input, "", http.StatusConflict, nil)
	if transport.posts.Load() != 0 {
		t.Fatal("unauthorized or mismatched site caused a WordPress request")
	}
	var connection db.SEOBridgeConnection
	f.request("PUT", route, "admin", input, "", http.StatusOK, &connection)
	if connection.Site != site || connection.Remote != pairing.Identity || connection.Revision != 1 || connection.Status != "verified" {
		t.Fatal("verified connection did not bind the selected site and installation")
	}
	f.request("PUT", route, "admin", input, "", http.StatusConflict, nil)
	f.request("POST", route+"/health", "admin", nil, "", http.StatusOK, nil)
	if transport.posts.Load() != 1 {
		t.Fatal("stale connection revision or health check sent another pairing POST")
	}
}
