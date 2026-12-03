package wordpress

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestProbePublicPageUsesReadScopeWithoutReleaseCredentials(t *testing.T) {
	const origin = "https://public-fixture.test"
	calls := 0
	transport := testTransport(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodGet || request.URL.Host != "public-fixture.test" ||
			request.Header.Get("Authorization") != "" {
			t.Fatal("public collection changed origin or sent credentials")
		}
		return &http.Response{
			StatusCode: http.StatusOK, Request: request,
			Header: http.Header{"Content-Type": []string{"text/html"}},
			Body:   io.NopCloser(strings.NewReader("<html><head><title>已核验的页面</title></head><main>正文</main></html>")),
		}, nil
	})
	for _, path := range []string{"/", "/资料/"} {
		page, err := ProbePublicPage(t.Context(), origin, path, transport)
		if err != nil || page.Title != "已核验的页面" || page.URL != origin+(&url.URL{Path: path}).EscapedPath() {
			t.Fatalf("public page %q did not return canonical request evidence: %+v %v", path, page, err)
		}
	}
	for _, path := range []string{"//outside.test/", "/a/../b", "/%2e%2e", "/?outside=1"} {
		if _, err := ProbePublicPage(t.Context(), origin, path, transport); !errors.Is(err, ErrInvalid) {
			t.Fatalf("unapproved path %q was allowed: %v", path, err)
		}
	}
	if calls != 2 {
		t.Fatalf("unexpected outbound calls: %d", calls)
	}
}
