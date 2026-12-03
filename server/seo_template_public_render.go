package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

const templatePublicStyleContract = "WordPressThemePublicStyle@1"

type seoTemplatePublicResult uint8

const (
	seoTemplatePublicUnavailable seoTemplatePublicResult = iota
	seoTemplatePublicMismatch
	seoTemplatePublicMatched
	seoTemplatePublicRenderFailure
)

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
	return s.checkSEOTemplateRender(ctx, origin, theme, route, proof, site...) == seoTemplatePublicMatched
}

func (s *Server) checkSEOTemplateRender(ctx context.Context, origin, theme, route string, proof db.SEOTemplatePreviewProof, site ...string) seoTemplatePublicResult {
	render, err := wordpress.ProbeTemplateRender(ctx, origin, route, s.seoWordPressTransport)
	page := render.Page
	if err == nil && page.Status == http.StatusInternalServerError && sameSEOAssetPath(page.URL, origin, route) {
		return seoTemplatePublicRenderFailure
	}
	if err != nil || page.Status != http.StatusOK {
		return seoTemplatePublicUnavailable
	}
	if !sameSEOAssetPath(page.URL, origin, route) || !page.MainFound || page.NoIndex {
		return seoTemplatePublicMismatch
	}
	var desktop, mobile bool
	for _, frame := range proof.Frames {
		if frame.Route != route {
			continue
		}
		if !proof.RequiredFrameStylesObserved(frame) {
			return seoTemplatePublicUnavailable
		}
		if frame.Width == 1440 {
			desktop = true
			if frame.PublicRenderHash != "" && frame.PublicRenderHash != render.Digest ||
				frame.PublicBodyHash != page.BodyHash || !render.MatchesStyleClasses(frame.ComputedStyles) ||
				!render.HasStylesheets(ctx, theme, frame.Stylesheets) {
				return seoTemplatePublicMismatch
			}
		}
		if frame.Width == 412 {
			mobile = true
		}
	}
	if !desktop || proof.ImpactManifest != "" && !mobile {
		return seoTemplatePublicUnavailable
	}
	return s.checkSEOTemplateComputedStyles(ctx, origin, route, proof.Frames, site...)
}

func seoTemplateStyleRequest(origin, route, site string, frames []db.SEOTemplateFrameDigest) seoTemplatePublicStyleRequest {
	request := seoTemplatePublicStyleRequest{Contract: templatePublicStyleContract, Site: site, Origin: origin, Route: route}
	for _, frame := range frames {
		if frame.Route == route && len(frame.ComputedStyles) != 0 {
			request.Frames = append(request.Frames, seoTemplatePublicStyleFrame{frame.Width, frame.ComputedStyles})
		}
	}
	return request
}

func (s *Server) checkSEOTemplateComputedStyles(ctx context.Context, origin, route string, frames []db.SEOTemplateFrameDigest,
	site ...string) seoTemplatePublicResult {
	request := seoTemplateStyleRequest(origin, route, "", frames)
	if len(request.Frames) == 0 {
		return seoTemplatePublicMatched
	}
	if len(site) != 1 {
		return seoTemplatePublicUnavailable
	}
	request.Site = site[0]
	return checkPublishedStyles(ctx, seoMountedThemes()[site[0]].Preview, request)
}

// Capture the original public browser values before dispatch. For changed
// classes the candidate selector may legitimately be absent in the original.
func (s *Server) captureSEOTemplateComputedStyles(ctx context.Context, origin, route string, proof db.SEOTemplatePreviewProof,
	site ...string) ([]db.SEOTemplateFrameDigest, bool) {
	request := seoTemplateStyleRequest(origin, route, "", proof.Frames)
	if len(request.Frames) == 0 {
		return nil, true
	}
	if len(site) != 1 {
		return nil, false
	}
	request.Site = site[0]
	result, ok := readPublishedStyles(ctx, seoMountedThemes()[site[0]].Preview, request)
	if !ok {
		return nil, false
	}
	frames := make([]db.SEOTemplateFrameDigest, 0, len(result))
	for _, frame := range result {
		frames = append(frames, db.SEOTemplateFrameDigest{Route: route, Width: frame.Width, ComputedStyles: frame.Styles})
	}
	return frames, true
}

// A renamed or removed selector must be checked against its actual old value
// during restoration. The new selector may already exist elsewhere on the
// original page, so measure it as well.
func seoTemplateOriginalStyleProof(proof db.SEOTemplatePreviewProof, route string) db.SEOTemplatePreviewProof {
	var original db.SEOTemplatePreviewProof
	for _, frame := range proof.Frames {
		if frame.Route != route {
			continue
		}
		observed := db.SEOTemplateFrameDigest{Route: frame.Route, Width: frame.Width}
		add := func(probe wordpress.TemplateComputedStyle) {
			if !slices.ContainsFunc(observed.ComputedStyles, func(existing wordpress.TemplateComputedStyle) bool {
				return existing.Selector == probe.Selector && existing.Property == probe.Property
			}) {
				observed.ComputedStyles = append(observed.ComputedStyles, wordpress.TemplateComputedStyle{
					Selector: probe.Selector, Property: probe.Property,
				})
			}
		}
		for i, style := range frame.ComputedStyles {
			add(style)
			if i < len(frame.StyleRequirements) {
				add(frame.StyleRequirements[i].Before)
			} else if i < len(proof.StyleProbes) && proof.StyleProbes[i].OriginalSelector != "" {
				style.Selector = proof.StyleProbes[i].OriginalSelector
				add(style)
			}
		}
		original.Frames = append(original.Frames, observed)
	}
	return original
}

func (s *Server) captureSEOTemplateOriginalStyles(ctx context.Context, origin, route string, proof db.SEOTemplatePreviewProof,
	site string) ([]db.SEOTemplateFrameDigest, bool) {
	frames, ok := s.captureSEOTemplateComputedStyles(ctx, origin, route, seoTemplateOriginalStyleProof(proof, route), site)
	if !ok {
		return nil, false
	}
	for _, frame := range proof.Frames {
		if frame.Route != route {
			continue
		}
		for _, requirement := range frame.StyleRequirements {
			if !slices.ContainsFunc(frames, func(actual db.SEOTemplateFrameDigest) bool {
				return actual.Width == frame.Width && slices.Contains(actual.ComputedStyles, requirement.Before)
			}) {
				return nil, false
			}
		}
	}
	return frames, true
}

// The renderer, live page and stylesheet reads all run outside the database
// transaction. The caller commits these originals with its exact preview batch.
func (s *Server) captureSEOTemplateBatchOriginal(ctx context.Context, run *db.SEOTemplateImplementationRun,
	probes []wordpress.TemplateComputedStyle, routes []string, changes []themeartifact.Change) (db.SEOTemplateRenderedPreview, error) {
	var original db.SEOTemplateRenderedPreview
	tx, err := s.m.pg.BeginSEOBridge(ctx, run.Site, "")
	if err != nil {
		return original, err
	}
	connection, err := tx.Connection(run.Connection)
	tx.Close()
	if err != nil || run.Impact == nil || connection.Revision != run.ConnectionRevision || connection.Remote != run.Impact.Installation ||
		connection.Status != "verified" {
		return original, db.ErrSEOReleaseAuthority
	}
	changedStyles := make(map[string]string)
	for _, change := range changes {
		if strings.HasSuffix(change.Path, ".css") {
			changedStyles[change.Path] = change.Before
		}
	}
	original.OriginalPublic = make(map[string]db.SEONativeTemplatePublicProof, len(routes))
	original.OriginalStyles = make(map[string][]wordpress.TemplateStylesheetProof)
	for _, route := range routes {
		before, err := wordpress.ProbeTemplateRender(ctx, connection.Origin, route, s.seoWordPressTransport)
		if err != nil || !validSEOTemplateOriginalPublic(before, connection.Origin, route) {
			return original, wordpress.ErrRemote
		}
		original.OriginalPublic[route] = seoTemplateOriginalPublic(before)
		proof := db.SEOTemplatePreviewProof{StyleProbes: probes, Frames: []db.SEOTemplateFrameDigest{
			{Route: route, Width: 1440, ComputedStyles: probes},
			{Route: route, Width: 412, ComputedStyles: probes},
		}}
		frames, ok := s.captureSEOTemplateOriginalStyles(ctx, connection.Origin, route, proof, run.Site)
		if !ok {
			return original, wordpress.ErrRemote
		}
		for _, frame := range frames {
			baseline := db.SEOTemplateFrameDigest{Route: route, Width: frame.Width}
			for _, probe := range probes {
				selector := probe.Selector
				if probe.OriginalSelector != "" {
					selector = probe.OriginalSelector
				}
				i := slices.IndexFunc(frame.ComputedStyles, func(actual wordpress.TemplateComputedStyle) bool {
					return actual.Selector == selector && actual.Property == probe.Property
				})
				if i < 0 {
					return original, db.ErrSEOTemplateStyleRelationship
				}
				baseline.ComputedStyles = append(baseline.ComputedStyles, frame.ComputedStyles[i])
			}
			original.StyleBaseline = append(original.StyleBaseline, baseline)
		}
		original.OriginalComputed = append(original.OriginalComputed, frames...)
		assets, err := s.seoTemplateOriginalStylesheets(ctx, run, route, changedStyles)
		if err != nil || !before.HasStylesheets(ctx, run.Policy.Theme, assets) {
			return original, wordpress.ErrRemote
		}
		if len(assets) != 0 {
			original.OriginalStyles[route] = assets
		}
	}
	return original, nil
}

func frozenSEOTemplateOriginal(proof db.SEOTemplatePreviewProof, routes []string) (map[string]db.SEONativeTemplatePublicProof, error) {
	if len(proof.OriginalPublic) != len(routes) {
		return nil, db.ErrSEOReleaseAuthority
	}
	out := make(map[string]db.SEONativeTemplatePublicProof, len(routes))
	observed := 0
	for _, route := range routes {
		before := proof.OriginalPublic[route]
		if !before.Valid() || len(before.ComputedStyles) != 0 {
			return nil, db.ErrSEOReleaseAuthority
		}
		for _, frame := range proof.OriginalComputed {
			if frame.Route == route {
				before.ComputedStyles = append(before.ComputedStyles, frame)
			}
		}
		expected := seoTemplateOriginalStyleProof(proof, route)
		if len(expected.Frames) != 2 {
			return nil, db.ErrSEOReleaseAuthority
		}
		expectedFrames := 0
		for _, frame := range expected.Frames {
			if len(frame.ComputedStyles) == 0 {
				continue
			}
			expectedFrames++
			actual := slices.IndexFunc(before.ComputedStyles, func(seen db.SEOTemplateFrameDigest) bool {
				return seen.Width == frame.Width
			})
			if actual < 0 || !slices.EqualFunc(frame.ComputedStyles, before.ComputedStyles[actual].ComputedStyles,
				func(want, got wordpress.TemplateComputedStyle) bool {
					return want.Selector == got.Selector && want.Property == got.Property && got.Valid()
				}) {
				return nil, db.ErrSEOReleaseAuthority
			}
		}
		if len(before.ComputedStyles) != expectedFrames {
			return nil, db.ErrSEOReleaseAuthority
		}
		observed += expectedFrames
		out[route] = before
	}
	if observed != len(proof.OriginalComputed) {
		return nil, db.ErrSEOReleaseAuthority
	}
	return out, nil
}

func (s *Server) seoTemplateOriginalStylesheets(ctx context.Context, run *db.SEOTemplateImplementationRun,
	route string, changed map[string]string) ([]wordpress.TemplateStylesheetProof, error) {
	if len(changed) == 0 {
		return nil, nil
	}
	var raw []byte
	if err := s.m.pg.QueryRowContext(ctx, `SELECT record#>'{evidence,parts}' FROM seo.template_source_versions
WHERE (site_id,id,route,connection_id)=($1,$2,$3,$4)`, run.Site, run.Evidence[route], route, run.Connection).Scan(&raw); err != nil {
		return nil, err
	}
	var parts []wordpress.TemplateSource
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, err
	}
	var assets []wordpress.TemplateStylesheetProof
	for _, part := range parts {
		if original := changed[part.RelativePath]; original != "" && original == part.Hash && part.Kind == "classic_css" {
			assets = append(assets, wordpress.TemplateStylesheetProof{Path: part.RelativePath, Hash: original})
		}
	}
	return assets, nil
}

// Directory applicability is based on the current public document before
// rendering a candidate. The isolated renderer supplies only proposed values.
func (s *Server) captureSEOTemplateStyleBaseline(ctx context.Context, run *db.SEOTemplateImplementationRun,
	probes []wordpress.TemplateComputedStyle) ([]db.SEOTemplateFrameDigest, error) {
	if run.Impact == nil || len(probes) == 0 {
		return nil, nil
	}
	tx, err := s.m.pg.BeginSEOBridge(ctx, run.Site, "")
	if err != nil {
		return nil, err
	}
	connection, err := tx.Connection(run.Connection)
	tx.Close()
	if err != nil || connection.Revision != run.ConnectionRevision || connection.Remote != run.Impact.Installation ||
		connection.Status != "verified" {
		return nil, db.ErrSEOTemplateStyleRelationship
	}
	originalProbes := make([]wordpress.TemplateComputedStyle, 0, len(probes))
	for _, probe := range probes {
		selector := probe.Selector
		if probe.OriginalSelector != "" {
			selector = probe.OriginalSelector
		}
		originalProbes = append(originalProbes, wordpress.TemplateComputedStyle{Selector: selector, Property: probe.Property})
	}
	var baseline []db.SEOTemplateFrameDigest
	for _, route := range run.Policy.Routes {
		proof := db.SEOTemplatePreviewProof{Frames: []db.SEOTemplateFrameDigest{
			{Route: route, Width: 1440, ComputedStyles: originalProbes},
			{Route: route, Width: 412, ComputedStyles: originalProbes},
		}}
		frames, ok := s.captureSEOTemplateComputedStyles(ctx, connection.Origin, route, proof, run.Site)
		if !ok {
			return nil, db.ErrSEOTemplateStyleRelationship
		}
		baseline = append(baseline, frames...)
	}
	return baseline, nil
}

func (s *Server) captureSEONativeBlockPublic(ctx context.Context, origin, route string) (db.SEONativeTemplatePublicProof, bool) {
	render, err := wordpress.ProbeTemplateRender(ctx, origin, route, s.seoWordPressTransport)
	return seoTemplateOriginalPublic(render), err == nil && validSEOTemplateOriginalPublic(render, origin, route)
}

func seoTemplateOriginalPublic(render wordpress.TemplatePublicRender) db.SEONativeTemplatePublicProof {
	proof := db.SEONativeTemplatePublicProof{RenderHash: render.Digest, NoIndex: render.Page.NoIndex}
	if !render.Page.BodyEmpty {
		proof.BodyHash = render.Page.BodyHash
	}
	return proof
}

func validSEOTemplateOriginalPublic(render wordpress.TemplatePublicRender, origin, route string) bool {
	return seoTemplateOriginalPublic(render).Valid() && render.Page.Status == http.StatusOK &&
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
	return checkPublishedStyles(ctx, executable, request) == seoTemplatePublicMatched
}

func checkPublishedStyles(ctx context.Context, executable string, request seoTemplatePublicStyleRequest) seoTemplatePublicResult {
	result, ok := readPublishedStyles(ctx, executable, request)
	if !ok {
		return seoTemplatePublicUnavailable
	}
	for i, frame := range result {
		for j, actual := range frame.Styles {
			if actual != request.Frames[i].Styles[j] {
				return seoTemplatePublicMismatch
			}
		}
	}
	return seoTemplatePublicMatched
}

func readPublishedStyles(ctx context.Context, executable string, request seoTemplatePublicStyleRequest) ([]seoTemplatePublicStyleFrame, bool) {
	if len(request.Frames) == 2 && (len(request.Frames[0].Styles) > wordpress.MaxTemplateStyleProbes ||
		len(request.Frames[1].Styles) > wordpress.MaxTemplateStyleProbes) {
		count := len(request.Frames[0].Styles)
		if count != len(request.Frames[1].Styles) || count > 2*wordpress.MaxTemplateStyleProbes {
			return nil, false
		}
		var combined []seoTemplatePublicStyleFrame
		for offset := 0; offset < count; offset += wordpress.MaxTemplateStyleProbes {
			end := min(count, offset+wordpress.MaxTemplateStyleProbes)
			partial := request
			partial.Frames = []seoTemplatePublicStyleFrame{
				{request.Frames[0].Width, request.Frames[0].Styles[offset:end]},
				{request.Frames[1].Width, request.Frames[1].Styles[offset:end]},
			}
			frames, ok := readPublishedStyleBatch(ctx, executable, partial)
			if !ok {
				return nil, false
			}
			if combined == nil {
				combined = frames
			} else {
				for i := range frames {
					combined[i].Styles = append(combined[i].Styles, frames[i].Styles...)
				}
			}
		}
		return combined, true
	}
	return readPublishedStyleBatch(ctx, executable, request)
}

func readPublishedStyleBatch(ctx context.Context, executable string, request seoTemplatePublicStyleRequest) ([]seoTemplatePublicStyleFrame, bool) {
	if executable == "" || len(request.Frames) != 2 ||
		request.Frames[0].Width+request.Frames[1].Width != 1440+412 ||
		request.Frames[0].Width != 1440 && request.Frames[0].Width != 412 {
		return nil, false
	}
	probe := request
	probe.Frames = make([]seoTemplatePublicStyleFrame, len(request.Frames))
	for i, frame := range request.Frames {
		if len(frame.Styles) == 0 || len(frame.Styles) > wordpress.MaxTemplateStyleProbes {
			return nil, false
		}
		probe.Frames[i].Width = frame.Width
		for _, style := range frame.Styles {
			if !style.ValidProbe() {
				return nil, false
			}
			probe.Frames[i].Styles = append(probe.Frames[i].Styles, wordpress.TemplateComputedStyle{
				Selector: style.Selector, Property: style.Property,
			})
		}
	}
	var result seoTemplatePublicStyleRequest
	raw, err := json.Marshal(probe)
	if err != nil {
		return nil, false
	}
	// The same configured trusted preview executable can read the live public
	// route for viewport-dependent style checks. No model chooses the executable.
	cmd := exec.CommandContext(ctx, executable)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	cmd.Stdin = bytes.NewReader(raw)
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, false
	}
	const limit = 64 << 10
	response, readErr := io.ReadAll(io.LimitReader(out, limit+1))
	if readErr != nil || len(response) > limit {
		_ = cmd.Process.Kill()
	}
	if cmd.Wait() != nil || readErr != nil || len(response) > limit || json.Unmarshal(response, &result) != nil ||
		result.Contract != request.Contract || result.Site != request.Site || result.Route != request.Route || result.Origin != request.Origin ||
		len(result.Frames) != len(request.Frames) {
		return nil, false
	}
	for i, rendered := range result.Frames {
		frame := request.Frames[i]
		if rendered.Width != frame.Width || len(rendered.Styles) != len(frame.Styles) {
			return nil, false
		}
		for j, actual := range rendered.Styles {
			style := frame.Styles[j]
			if actual.Selector != style.Selector || actual.Property != style.Property || !actual.Valid() {
				return nil, false
			}
		}
	}
	return result.Frames, true
}
