package wordpress

import (
	"context"
	"net/http"
	"net/url"
	pathpkg "path"
	"strings"
	"unicode"
)

// ProbePublicPage shares the Bridge's restricted HTTPS reader without needing
// an enrolled WordPress credential. It only reads the approved public origin.
func ProbePublicPage(ctx context.Context, origin, path string, transport http.RoundTripper) (PublicPage, error) {
	if !validOrigin(origin) || !strings.HasPrefix(path, "/") || len(path) > 256 ||
		strings.ContainsAny(path, "?#%\\") || strings.ContainsFunc(path, unicode.IsControl) ||
		(path != "/" && pathpkg.Clean(path) != strings.TrimSuffix(path, "/")) {
		return PublicPage{}, ErrInvalid
	}
	c := Connector{origin: origin, client: connectorHTTPClient(transport)}
	return c.ProbeReleasedPage(ctx, (&url.URL{Path: path}).EscapedPath(), false)
}
