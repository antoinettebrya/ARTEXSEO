package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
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
		directoryBefore
		directoryAfter
		directoryArticleMissing
		directoryHomeUnexpected
		blockRestoreStyleChanged
	)
	const (
		oldBlockMarkup = `<main><div class="old-layout"><p>相同正文</p></div></main>`
		newBlockMarkup = `<main><div class="approved-layout"><p>相同正文</p></div></main>`
		oldBlockStyle  = `<style>.old-layout {color: rgb(230, 10, 20)}</style>`
		classicBefore  = `<style>div.feature {background-color: red;} @media(max-width:500px){div.feature{background-color: orange}}</style><main><div class="feature"><p>相同正文</p></div></main>`
		classicAfter   = `<style>div.feature {background-color: green;} @media(max-width:500px){div.feature{background-color: blue}}</style><main><div class="feature"><p>相同正文</p></div></main>`
		elementorCSS   = "/wp-content/uploads/elementor/css/post-8.css"
		elementorPage  = `<link rel="stylesheet" id="elementor-post-8-css" href="` + elementorCSS + `?ver=approved"><main><div class="elementor-8" data-elementor-id="8"><div class="elementor-element elementor-element-abc1234" data-id="abc1234"><p>相同正文</p></div></div></main>`
		articleRoute   = "/impact-article/"
		beforeCSS      = ".directory-feature {color: red;}"
		afterCSS       = ".directory-feature {color: blue;}"
	)
	directoryMarkup := func(route string, state int32) string {
		class := ""
		if route == articleRoute && state != directoryArticleMissing || route == "/" && state == directoryHomeUnexpected {
			class = ` class="directory-feature"`
		}
		style := afterCSS
		if state == directoryBefore {
			style = beforeCSS
		}
		return "<style>" + style + "</style><main><div" + class + ">相同正文</div></main>"
	}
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
			markup = oldBlockStyle + oldBlockMarkup
		case blockNew:
			markup = newBlockMarkup
		case blockRestoreStyleChanged:
			markup = strings.Replace(oldBlockStyle, "230, 10, 20", "20, 10, 230", 1) + oldBlockMarkup
		case classicOld:
			markup = classicBefore
		case classicDesktop:
			markup = strings.Replace(classicAfter, "color: blue", "color: orange", 1)
		case classicNew:
			markup = classicAfter
		case elementorOld, elementorNew:
			markup = elementorPage
		case directoryBefore, directoryAfter, directoryArticleMissing, directoryHomeUnexpected:
			markup = directoryMarkup(r.URL.Path, phase.Load())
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
	t.Run("OriginalAndCandidateSelectorsDuringRestore", func(t *testing.T) {
		probe := wordpress.TemplateComputedStyle{Selector: "div.approved-layout", OriginalSelector: "div.old-layout", Property: "color"}
		approved := db.SEOTemplatePreviewProof{StyleProbes: []wordpress.TemplateComputedStyle{probe}}
		for _, width := range []int{1440, 412} {
			approved.Frames = append(approved.Frames, db.SEOTemplateFrameDigest{Route: "/", Width: width,
				ComputedStyles: []wordpress.TemplateComputedStyle{{Selector: probe.Selector, Property: probe.Property, Value: "rgb(20, 10, 230)"}}})
		}
		phase.Store(blockOld)
		frames, ok := s.captureSEOTemplateOriginalStyles(t.Context(), wpFixtureOrigin, "/", approved, wpFixtureSite)
		if !ok || len(frames) != 2 {
			t.Fatalf("missing absolute restoration baseline: %+v", frames)
		}
		for _, frame := range frames {
			if len(frame.ComputedStyles) != 2 || !frame.ComputedStyles[0].Missing || frame.ComputedStyles[0].Selector != probe.Selector ||
				frame.ComputedStyles[1].Selector != probe.OriginalSelector || frame.ComputedStyles[1].Value != "rgb(230, 10, 20)" {
				t.Fatalf("unexpected original style at %dpx: %+v", frame.Width, frame.ComputedStyles)
			}
		}
		phase.Store(blockRestoreStyleChanged)
		if result := s.checkSEOTemplateComputedStyles(t.Context(), wpFixtureOrigin, "/", frames, wpFixtureSite); result != seoTemplatePublicMismatch {
			t.Fatalf("wrong original selector color passed restoration: %v", result)
		}
		phase.Store(blockOld)
		if result := s.checkSEOTemplateComputedStyles(t.Context(), wpFixtureOrigin, "/", frames, wpFixtureSite); result != seoTemplatePublicMatched {
			t.Fatalf("actual original style did not verify: %v", result)
		}
	})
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

	t.Run("DirectoryRouteStyleApplicability", func(t *testing.T) {
		probes, err := wordpress.TemplateRouteStyleProbes(beforeCSS, afterCSS, true)
		if err != nil || len(probes) != 1 {
			t.Fatalf("directory stylesheet probes = %+v, %v", probes, err)
		}
		collect := func(state int32) []db.SEOTemplateFrameDigest {
			t.Helper()
			phase.Store(state)
			frames := []db.SEOTemplateFrameDigest{}
			for _, route := range []string{"/", articleRoute} {
				query := db.SEOTemplatePreviewProof{Frames: []db.SEOTemplateFrameDigest{
					{Route: route, Width: 1440, ComputedStyles: probes},
					{Route: route, Width: 412, ComputedStyles: probes},
				}}
				got, ok := s.captureSEOTemplateComputedStyles(t.Context(), wpFixtureOrigin, route, query, wpFixtureSite)
				if !ok {
					t.Fatalf("cannot capture Chromium route %s in state %d", route, state)
				}
				frames = append(frames, got...)
			}
			return frames
		}
		approved := db.SEOTemplatePreviewProof{ImpactManifest: wordpress.Hash([]byte("route-style-manifest")), StyleProbes: probes}
		packet := db.SEOTemplateRenderedPreview{ImpactManifest: approved.ImpactManifest, StyleBaseline: collect(directoryBefore)}
		proposal := func(state int32) []db.SEOTemplateRenderCapture {
			var captures []db.SEOTemplateRenderCapture
			for _, frame := range collect(state) {
				captures = append(captures, db.SEOTemplateRenderCapture{Route: frame.Route, Width: frame.Width,
					ComputedStyles: frame.ComputedStyles})
			}
			return captures
		}
		packet.Captures = proposal(directoryArticleMissing)
		if err := packet.ResolveRouteStyles(probes); !errors.Is(err, db.ErrSEOTemplateStyleRelationship) {
			t.Fatalf("approved an absent article selector: %v", err)
		}
		packet.Captures = proposal(directoryAfter)
		if err := packet.ResolveRouteStyles(probes); err != nil {
			t.Fatal(err)
		}
		for _, capture := range packet.Captures {
			expected := "required_present"
			if capture.Route == "/" {
				expected = "not_applicable"
			}
			if len(capture.StyleRequirements) != 1 || capture.StyleRequirements[0].Status != expected {
				t.Fatalf("unexpected %s %dpx applicability: %+v", capture.Route, capture.Width, capture.StyleRequirements)
			}
			render, body := wordpress.TemplateRenderDigests(directoryMarkup(capture.Route, directoryAfter), wpFixtureOrigin, capture.Route)
			approved.Frames = append(approved.Frames, db.SEOTemplateFrameDigest{Route: capture.Route, Width: capture.Width,
				PublicRenderHash: render, PublicBodyHash: body, ComputedStyles: capture.ComputedStyles, StyleRequirements: capture.StyleRequirements})
		}
		checkRoute := func(state int32, route string, want seoTemplatePublicResult) {
			t.Helper()
			phase.Store(state)
			if got := s.checkSEOTemplateRender(t.Context(), wpFixtureOrigin, "fixture", route, approved, wpFixtureSite); got != want {
				t.Fatalf("route %s in state %d = %v, expected %v", route, state, got, want)
			}
		}
		checkRoute(directoryAfter, "/", seoTemplatePublicMatched)
		checkRoute(directoryAfter, articleRoute, seoTemplatePublicMatched)
		checkRoute(directoryArticleMissing, articleRoute, seoTemplatePublicMismatch)
		checkRoute(directoryHomeUnexpected, "/", seoTemplatePublicMismatch)
	})
}
