package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestWordPressTemplateResponsivePublicProof(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_REQUIRE_BROWSER") != "1" && os.Getenv("ARTEX_WP_FIXTURE_NATIVE_BLOCK_RUNTIME_REQUIRED") != "1" {
		t.Skip("requires isolated Chromium")
	}
	const (
		blockOld = iota
		blockNew
		classicOld
		classicDesktop
		classicNew
		elementorOld
		elementorNew
	)
	const (
		oldBlockMarkup = `<main><div class="old-layout"><p>相同正文</p></div></main>`
		newBlockMarkup = `<main><div class="approved-layout"><p>相同正文</p></div></main>`
		classicBefore  = `<style>div.feature {background-color: red;} @media(max-width:500px){div.feature{background-color: orange}}</style><main><div class="feature"><p>相同正文</p></div></main>`
		classicAfter   = `<style>div.feature {background-color: green;} @media(max-width:500px){div.feature{background-color: blue}}</style><main><div class="feature"><p>相同正文</p></div></main>`
		elementorCSS   = "/wp-content/uploads/elementor/css/post-8.css"
		elementorPage  = `<link rel="stylesheet" id="elementor-post-8-css" href="` + elementorCSS + `?ver=approved"><main><div class="elementor-8" data-elementor-id="8"><div class="elementor-element elementor-element-abc1234" data-id="abc1234"><p>相同正文</p></div></div></main>`
	)
	var phase, actualStylesheet, wrongStylesheet atomic.Int32
	endpoint := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == elementorCSS {
			w.Header().Set("Content-Type", "text/css")
			direction := "row"
			if r.URL.RawQuery == "ver=approved" {
				actualStylesheet.Add(1)
				if phase.Load() == elementorOld {
					direction = "column"
				}
			} else {
				wrongStylesheet.Add(1)
			}
			_, _ = w.Write([]byte(".elementor-8 .elementor-element.elementor-element-abc1234{display:flex;--flex-direction:" +
				direction + ";flex-direction:var(--flex-direction)}"))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		var markup string
		switch phase.Load() {
		case blockOld:
			markup = oldBlockMarkup
		case blockNew:
			markup = newBlockMarkup
		case classicOld:
			markup = classicBefore
		case classicDesktop:
			markup = strings.Replace(classicAfter, "color: blue", "color: orange", 1)
		case classicNew:
			markup = classicAfter
		case elementorOld, elementorNew:
			markup = elementorPage
		}
		_, _ = w.Write([]byte(markup))
	}))
	endpoint.Config.ErrorLog = log.New(io.Discard, "", 0)
	endpoint.StartTLS()
	defer endpoint.Close()

	address := endpoint.Listener.Addr().String()
	t.Setenv("ARTEX_WP_FIXTURE_ADDR", address)
	runner := writeNativeRuntimeRunner(t, t.TempDir())
	mount := filepath.Join(t.TempDir(), "mounted.json")
	mounted, err := json.Marshal([]seoMountedTheme{{Site: wpFixtureSite, Preview: runner}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mount, mounted, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SEO_THEME_SOURCE_CONFIG", mount)
	dialer := &net.Dialer{}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, address)
		},
		// The loopback fixture certificate includes example.com; Chromium maps
		// the logical WordPress origin independently to this exact loopback.
		TLSClientConfig: &tls.Config{ServerName: "example.com",
			RootCAs: endpoint.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
	}
	defer transport.CloseIdleConnections()
	s := Server{seoWordPressTransport: transport}

	proofFromPreview := func(raw string, probes []wordpress.TemplateComputedStyle, state int32) db.SEOTemplatePreviewProof {
		t.Helper()
		phase.Store(state)
		renderHash, bodyHash := wordpress.TemplateRenderDigests(raw, wpFixtureOrigin, "/")
		proof := db.SEOTemplatePreviewProof{StyleProbes: probes}
		for _, width := range []int{1440, 412} {
			proof.Frames = append(proof.Frames, db.SEOTemplateFrameDigest{Route: "/", Width: width,
				PublicRenderHash: renderHash, PublicBodyHash: bodyHash, ComputedStyles: probes})
		}
		frames, ok := s.captureSEOTemplateComputedStyles(t.Context(), wpFixtureOrigin, "/", proof, wpFixtureSite)
		if !ok {
			t.Fatalf("failed to collect exact preview Chromium evidence for scenario %d", state)
		}
		for i, frame := range frames {
			proof.Frames[i].ComputedStyles = frame.ComputedStyles
			if !proof.RequiredStylesObserved(frame.ComputedStyles) {
				t.Fatalf("approved candidate did not render in preview %d at %d: %+v", state, frame.Width, frame.ComputedStyles)
			}
		}
		return proof
	}
	check := func(phaseID int32, proof db.SEOTemplatePreviewProof, want seoTemplatePublicResult) {
		t.Helper()
		phase.Store(phaseID)
		if got := s.checkSEOTemplateRender(t.Context(), wpFixtureOrigin, "fixture", "/", proof, wpFixtureSite); got != want {
			t.Fatalf("public render scenario %d = %v, expected %v", phaseID, got, want)
		}
	}
	blockProbes, err := wordpress.TemplateStyleProbes(oldBlockMarkup, newBlockMarkup, false)
	if err != nil {
		t.Fatal(err)
	}
	block := proofFromPreview(newBlockMarkup, blockProbes, blockNew)
	check(blockOld, block, seoTemplatePublicMismatch)
	check(blockNew, block, seoTemplatePublicMatched)
	partial := block
	partial.Frames = append([]db.SEOTemplateFrameDigest(nil), block.Frames...)
	partial.Frames[1].ComputedStyles = nil
	check(blockNew, partial, seoTemplatePublicUnavailable)
	classicProbes, err := wordpress.TemplateStyleProbes(classicBefore, classicAfter, false)
	if err != nil {
		t.Fatal(err)
	}
	classic := proofFromPreview(classicAfter, classicProbes, classicNew)
	check(classicOld, classic, seoTemplatePublicMismatch)
	check(classicDesktop, classic, seoTemplatePublicMismatch)
	check(classicNew, classic, seoTemplatePublicMatched)
	elementorProbes, err := wordpress.ElementorStyleProbes(8, wordpress.ElementorEdits{Changes: []wordpress.ElementorEdit{
		{Node: "abc1234", Field: "flex_direction", Value: json.RawMessage(`"row"`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	elementor := proofFromPreview(elementorPage, elementorProbes, elementorNew)
	check(elementorOld, elementor, seoTemplatePublicMismatch)
	check(elementorNew, elementor, seoTemplatePublicMatched)
	if actualStylesheet.Load() < 6 || wrongStylesheet.Load() != 0 {
		t.Fatalf("Chromium used the wrong Elementor CSS resource: exact=%d unversioned=%d", actualStylesheet.Load(), wrongStylesheet.Load())
	}
	t.Logf("verified class-only HTTP 200, stale classic styles, desktop/mobile divergence and exact Elementor CSS (%d browser loads)", actualStylesheet.Load())
}
