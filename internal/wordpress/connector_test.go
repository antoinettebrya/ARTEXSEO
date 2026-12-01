package wordpress

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWordPressConnectorBoundary(t *testing.T) {
	credential := Credential{"fixture", strings.Repeat("p", 24), base64.StdEncoding.EncodeToString(make([]byte, 32))}
	for _, origin := range []string{"http://site.example", "https://127.0.0.1", "https://site.example:9443",
		"https://site.example/a", "https://site.example#x", "https://site.example.", "https://login@site.example"} {
		if _, err := New(origin, "fixture", credential, nil); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted origin %q: %v", origin, err)
		}
	}
	for _, ip := range []string{"0.0.0.1", "127.0.0.1", "169.254.1.1", "172.17.0.1", "100.64.1.9",
		"::ffff:127.0.0.1", "fe80::1", "fd00::1", "2002:7f00::1", "64:ff9b::a00:2", "192.0.2.1"} {
		if publicIP(netip.MustParseAddr(ip)) {
			t.Fatalf("nonpublic address accepted: %s", ip)
		}
	}
	if _, err := pinnedDial(context.Background(), "tcp", "localhost:443"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("loopback resolution: %v", err)
	}
	var hits atomic.Int32
	client, err := New("https://site.example", "fixture", credential, testTransport(func(r *http.Request) (*http.Response, error) {
		hits.Add(1)
		if r.URL.Host != "site.example" {
			t.Fatal("redirect was followed")
		}
		return &http.Response{StatusCode: http.StatusTemporaryRedirect,
			Header: http.Header{"Location": {"https://elsewhere.example/path"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetSiteIdentity(t.Context()); !errors.Is(err, ErrRedirect) || hits.Load() != 1 {
		t.Fatalf("redirect boundary: %d, %v", hits.Load(), err)
	}
	client, err = New("https://site.example", "fixture", credential, testTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(strings.Repeat("x", maxBody+1)))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetSiteIdentity(t.Context()); !errors.Is(err, ErrRemote) {
		t.Fatalf("oversized response: %v", err)
	}
	t.Log("WRT-03, WRT-04: origin, nonpublic DNS and addresses, redirects, and response limits")
}
