package wordpress

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestTemplateRenderProjectionDetectsSpecificPublicChanges(t *testing.T) {
	const origin = "https://editor.example"
	const live = `<html><head><title>站点</title><link rel="canonical" href="/example/"><meta name="robots" content="index,follow">
<script>someDynamicScript()</script></head><body><header><a href="/support/">联系方式</a></header>
<main><h2>页面标题</h2><p>正文</p><img src="/img.png" alt="原说明"></main>
<footer>公司资料</footer></body></html>`
	digest, body := TemplateRenderDigests(live, origin, "/example/")
	if !ValidHash(digest) || !ValidHash(body) {
		t.Fatal("fixture projection failed")
	}
	for name, edit := range map[string][2]string{
		"heading level": {"h2", "h3"},
		"changed href":  {"/support/", "/about/"},
		"photo source":  {"/img.png", "/new.png"},
		"photo alt":     {"原说明", "新说明"},
		"footer":        {"公司资料", "新版公司资料"},
		"indexing":      {"index,follow", "noindex,follow"},
		"canonical":     {"/example/", "/another/"},
	} {
		t.Run(name, func(t *testing.T) {
			raw := strings.ReplaceAll(live, edit[0], edit[1])
			mutated, unchangedBody := TemplateRenderDigests(raw, origin, "/example/")
			if mutated == digest || unchangedBody != body {
				t.Fatalf("specific change was invisible to public projection or changed main text: digest=%s main=%s", mutated, unchangedBody)
			}
		})
	}
	dynamic := strings.ReplaceAll(live, "someDynamicScript()", "randomContent()")
	same, _ := TemplateRenderDigests(dynamic, origin, "/example/")
	if same != digest {
		t.Fatal("script bytes should not control public render verification")
	}
}

func TestTemplatePublicStylesRequireFreshActualBytes(t *testing.T) {
	const origin, style, imported = "https://editor.example", "/wp-content/themes/project/style.css", "/wp-content/themes/project/colors.css"
	const target = "body{color:#123456}"
	var calls []string
	var stale = true
	transport := templateRenderTransport(func(req *http.Request) (*http.Response, error) {
		calls = append(calls, req.URL.String())
		media, data := "text/html", `<html><head><link rel="stylesheet" href="`+style+`?ver=1"></head><body><main>真实正文</main></body></html>`
		switch req.URL.Path {
		case style:
			media, data = "text/css", `@import "colors.css";`
		case imported:
			media, data = "text/css", target
			if stale {
				data = "body{color:#999999}"
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {media}},
			Body: io.NopCloser(strings.NewReader(data)), Request: req}, nil
	})
	render, err := ProbeTemplateRender(t.Context(), origin, "/", transport)
	if err != nil || !ValidHash(render.Digest) || render.Page.Status != http.StatusOK {
		t.Fatalf("public HTML did not parse: %v", err)
	}
	proof := []TemplateStylesheetProof{{Path: "colors.css", Hash: Hash([]byte(target))}}
	if render.HasStylesheets(t.Context(), "project", proof) {
		t.Fatal("older CSS returned HTTP 200 and was incorrectly verified")
	}
	stale = false
	if !render.HasStylesheets(t.Context(), "project", proof) || len(calls) != 5 || calls[1] != origin+style+"?ver=1" || calls[2] != origin+imported {
		t.Fatalf("expected the same-origin published stylesheet and import to be read back: %v", calls)
	}
}

type templateRenderTransport func(*http.Request) (*http.Response, error)

func (f templateRenderTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
