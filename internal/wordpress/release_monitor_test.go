package wordpress

import (
	"encoding/base64"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestWordPressReleasePublicObservation(t *testing.T) {
	const origin = "https://site.example"
	credential := Credential{"fixture", strings.Repeat("p", 24), base64.StdEncoding.EncodeToString(make([]byte, 32))}
	type page struct {
		content string
		mime    string
	}
	pages := map[string]page{
		"/article/":       {content: `<html><head><title>Public article</title><link rel="canonical" href="/article/"></head><body><main>Verified body <a href="/related/">Related</a><script>outside main text</script></main></body></html>`, mime: "text/html"},
		"/wp-sitemap.xml": {content: `<sitemapindex><sitemap><loc>https://site.example/posts.xml</loc></sitemap></sitemapindex>`, mime: "application/xml"},
		"/posts.xml":      {content: `<urlset><url><loc>https://site.example/article/</loc></url></urlset>`, mime: "application/xml"},
	}
	client, err := New(origin, "fixture", credential, testTransport(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" || req.URL.Host != "site.example" || req.Method != http.MethodGet {
			t.Fatal("public observation leaked credentials or left its origin")
		}
		if req.URL.Path == "/redirect/" {
			return &http.Response{StatusCode: http.StatusTemporaryRedirect, Request: req, Header: http.Header{"Location": {"https://outside.example/"}},
				Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		content, found := pages[req.URL.Path]
		status := http.StatusNotFound
		if found {
			status = http.StatusOK
		}
		header := http.Header{"Content-Type": {content.mime}}
		if req.URL.Path == "/article/" {
			header.Set("X-Robots-Tag", "googlebot: noindex")
		}
		return &http.Response{StatusCode: status, Request: req, Header: header, Body: io.NopCloser(strings.NewReader(content.content))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	observed, err := client.ProbeReleasedPage(t.Context(), "/article/", true)
	if err != nil || observed.Status != 200 || observed.URL != origin+"/article/" || observed.Canonical != observed.URL ||
		observed.Title != "Public article" || !observed.NoIndex || !observed.MainFound || observed.BodyEmpty ||
		observed.BodyHash != Hash([]byte("Verified body Related")) || observed.Sitemap != "present" ||
		!slices.Equal(observed.InternalPaths, []string{"/related/"}) {
		t.Fatalf("incomplete public observations: %+v, %v", observed, err)
	}
	redirect, err := client.ProbeReleasedPage(t.Context(), "/redirect/", false)
	if err != nil || redirect.Status != http.StatusTemporaryRedirect || redirect.URL != origin+"/redirect/" {
		t.Fatalf("redirect observation escaped its origin: %+v, %v", redirect, err)
	}
}
