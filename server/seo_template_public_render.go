package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"slices"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

const templatePublicStyleContract = "WordPressThemePublicStyle@1"

type seoTemplatePublicStyleFrame struct {
	Width  int                               `json:"width"`
	Styles []wordpress.TemplateComputedStyle `json:"computed_styles"`
}

type seoTemplatePublicStyleRequest struct {
	Contract string                        `json:"contract_version"`
	Site     string                        `json:"site_id"`
	Origin   string                        `json:"origin"`
	Route    string                        `json:"route"`
	Frames   []seoTemplatePublicStyleFrame `json:"frames"`
}

func (s *Server) verifySEOTemplateRender(ctx context.Context, origin, theme, route string, proof db.SEOTemplatePreviewProof, site ...string) bool {
	render, err := wordpress.ProbeTemplateRender(ctx, origin, route, s.seoWordPressTransport)
	page := render.Page
	if err != nil || page.Status != http.StatusOK || !sameSEOAssetPath(page.URL, origin, route) || !page.MainFound || page.NoIndex {
		return false
	}
	var computed []seoTemplatePublicStyleFrame
	var desktop bool
	for _, frame := range proof.Frames {
		if frame.Route != route {
			continue
		}
		if frame.Width == 1440 {
			desktop = true
			if frame.PublicRenderHash != "" && frame.PublicRenderHash != render.Digest ||
				frame.PublicBodyHash != page.BodyHash || !render.HasStylesheets(ctx, theme, frame.Stylesheets) {
				return false
			}
		}
		if len(frame.ComputedStyles) != 0 {
			computed = append(computed, seoTemplatePublicStyleFrame{frame.Width, frame.ComputedStyles})
		}
	}
	if !desktop || len(computed) == 0 {
		return desktop
	}
	if len(site) != 1 || len(computed) != 2 {
		return false
	}
	return verifyPublishedStyles(ctx, seoMountedThemes()[site[0]].Preview, seoTemplatePublicStyleRequest{
		Contract: templatePublicStyleContract, Site: site[0], Origin: origin, Route: route, Frames: computed,
	})
}

func (s *Server) captureSEONativeBlockPublic(ctx context.Context, origin, route string) (db.SEONativeTemplatePublicProof, bool) {
	render, err := wordpress.ProbeTemplateRender(ctx, origin, route, s.seoWordPressTransport)
	proof := db.SEONativeTemplatePublicProof{RenderHash: render.Digest, NoIndex: render.Page.NoIndex}
	if !render.Page.BodyEmpty {
		proof.BodyHash = render.Page.BodyHash
	}
	return proof, err == nil && proof.Valid() && render.Page.Status == http.StatusOK &&
		render.Page.MainFound && sameSEOAssetPath(render.Page.URL, origin, route)
}

func (s *Server) verifyRestoredSEONativeBlockPublic(ctx context.Context, origin, route string, expected db.SEONativeTemplatePublicProof) bool {
	if !expected.Valid() {
		return false
	}
	actual, ok := s.captureSEONativeBlockPublic(ctx, origin, route)
	return ok && expected.RenderHash == actual.RenderHash && expected.NoIndex == actual.NoIndex &&
		(expected.BodyHash == "" || expected.BodyHash == actual.BodyHash)
}

func verifyPublishedStyles(ctx context.Context, executable string, request seoTemplatePublicStyleRequest) bool {
	if executable == "" {
		return false
	}
	var result seoTemplatePublicStyleRequest
	raw, err := json.Marshal(request)
	if err != nil {
		return false
	}
	// The same configured trusted preview executable can read the live public
	// route for viewport-dependent style checks. No model chooses the executable.
	cmd := exec.CommandContext(ctx, executable)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	cmd.Stdin = bytes.NewReader(raw)
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return false
	}
	response, readErr := io.ReadAll(io.LimitReader(out, 24<<10+1))
	if readErr != nil || len(response) > 24<<10 {
		_ = cmd.Process.Kill()
	}
	if cmd.Wait() != nil || readErr != nil || len(response) > 24<<10 || json.Unmarshal(response, &result) != nil ||
		result.Contract != request.Contract || result.Site != request.Site || result.Route != request.Route || result.Origin != request.Origin ||
		len(result.Frames) != len(request.Frames) {
		return false
	}
	for i, rendered := range result.Frames {
		frame := request.Frames[i]
		if rendered.Width != frame.Width || !slices.Equal(rendered.Styles, frame.Styles) {
			return false
		}
	}
	return true
}
