package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestRestoredNativeBlockPublicRejectsStaleSuccessfulPage(t *testing.T) {
	const origin = "https://word.example"
	const route = "/articles/"
	const original = `<html><body><main><h1>站点正文</h1></main><footer><a href="/about/">关于本站</a></footer></body></html>`
	served := original
	s := &Server{seoWordPressTransport: blockRenderTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != origin+route {
			t.Fatalf("unexpected public route: %s", req.URL)
		}
		return &http.Response{Request: req, StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}},
			Body: io.NopCloser(strings.NewReader(served))}, nil
	})}
	frozen, ok := s.captureSEONativeBlockPublic(t.Context(), origin, route)
	if !ok || !frozen.Valid() || !wordpress.ValidHash(frozen.BodyHash) {
		t.Fatalf("original public proof did not freeze: %+v", frozen)
	}

	// For example, WordPress has restored the native object while a CDN still
	// serves the deployed footer. HTTP, main text, and route are all unchanged.
	served = strings.Replace(original, "/about/", "/changed/", 1)
	stale, ok := s.captureSEONativeBlockPublic(t.Context(), origin, route)
	if !ok || stale.BodyHash != frozen.BodyHash || s.verifyRestoredSEONativeBlockPublic(t.Context(), origin, route, frozen) {
		t.Fatal("stale published footer would be reported as restored")
	}
	served = original
	if !s.verifyRestoredSEONativeBlockPublic(t.Context(), origin, route, frozen) {
		t.Fatal("fresh restored rendering still did not verify")
	}
	if s.verifyRestoredSEONativeBlockPublic(t.Context(), origin, route, db.SEONativeTemplatePublicProof{}) {
		t.Fatal("legacy release without frozen public proof would be reported as restored")
	}
}

type blockRenderTransport func(*http.Request) (*http.Response, error)

func (f blockRenderTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
