package wordpress

import (
	"context"
	"net/http"
)

// ProbePublicPage shares the Bridge's restricted HTTPS reader without needing
// an enrolled WordPress credential. It only reads the approved public origin.
func ProbePublicPage(ctx context.Context, origin, path string, transport http.RoundTripper) (PublicPage, error) {
	if !validOrigin(origin) || !ValidReleasePath(path) {
		return PublicPage{}, ErrInvalid
	}
	c := Connector{origin: origin, client: connectorHTTPClient(transport)}
	return c.ProbeReleasedPage(ctx, path, false)
}
