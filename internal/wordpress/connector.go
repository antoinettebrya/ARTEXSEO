package wordpress

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const requestTimeout = 5 * time.Second

var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var globalIPv6 = netip.MustParsePrefix("2000::/3")

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || (!ip.Is4() && !globalIPv6.Contains(ip)) {
		return false
	}
	for _, prefix := range reserved {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func pinnedDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" {
		return nil, ErrInvalid
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addresses) == 0 {
		return nil, ErrRemote
	}
	for _, address := range addresses {
		if !publicIP(address) {
			return nil, ErrInvalid
		}
	}
	dial := net.Dialer{Timeout: 2 * time.Second}
	for _, address := range addresses {
		conn, err := dial.DialContext(ctx, network, net.JoinHostPort(address.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, ErrRemote
}

func validOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != u.Hostname() || u.Host != strings.ToLower(u.Host) ||
		origin != "https://"+u.Host || len(u.Host) > 253 || !strings.Contains(u.Host, ".") ||
		strings.HasSuffix(u.Host, ".local") || strings.HasSuffix(u.Host, ".localhost") || net.ParseIP(u.Host) != nil {
		return false
	}
	for _, label := range strings.Split(u.Host, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") ||
			strings.ContainsFunc(label, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' }) {
			return false
		}
	}
	return true
}

type Connector struct {
	origin, site string
	credential   Credential
	key          []byte
	client       *http.Client
}

func New(origin, site string, credential Credential, transport http.RoundTripper) (Connector, error) {
	key, err := credential.signingKey()
	if !validOrigin(origin) || site == "" || err != nil {
		return Connector{}, ErrInvalid
	}
	return Connector{origin, site, credential, key, connectorHTTPClient(transport)}, nil
}

func connectorHTTPClient(transport http.RoundTripper) *http.Client {
	if transport == nil {
		transport = &http.Transport{
			DialContext: pinnedDial, TLSHandshakeTimeout: 2 * time.Second,
			ResponseHeaderTimeout: 3 * time.Second, MaxResponseHeaderBytes: 32 << 10,
			DisableKeepAlives: true,
		}
	}
	return &http.Client{
		Transport: transport, Timeout: requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (c Connector) request(ctx context.Context, method, route string, query url.Values, payload []byte, dst any) (int, error) {
	return c.requestWithRejection(ctx, method, route, query, payload, dst, nil)
}

func (c Connector) requestWithRejection(ctx context.Context, method, route string, query url.Values, payload []byte, dst any, rejection *string) (int, error) {
	if len(payload) > maxBody {
		return 0, ErrInvalid
	}
	u, _ := url.Parse(c.origin)
	u.Path, u.RawQuery = "/wp-json"+route, query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(payload))
	if err != nil {
		return 0, ErrInvalid
	}
	req.SetBasicAuth(c.credential.Login, c.credential.Password)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store, no-cache, max-age=0")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		// Only a fenced dispatch may write. The HTTP client has no rewind path.
		req.GetBody = nil
	}
	res, err := c.client.Do(req)
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			return 0, ErrInvalid
		}
		return 0, ErrRemote
	}
	defer res.Body.Close()
	status := res.StatusCode
	if rejection != nil && (status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusConflict) {
		var remote struct {
			Code string `json:"code"`
			Data struct {
				Status int `json:"status"`
			} `json:"data"`
		}
		body, readErr := io.ReadAll(io.LimitReader(res.Body, 4097))
		content, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if readErr == nil && len(body) <= 4096 && content == "application/json" && json.Unmarshal(body, &remote) == nil &&
			remote.Data.Status == status && (strings.HasPrefix(remote.Code, "artexseo_") || remote.Code == "rest_forbidden") && len(remote.Code) < 96 &&
			!strings.ContainsFunc(remote.Code, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' }) {
			*rejection = remote.Code
		}
	}
	switch {
	case status >= 300 && status < 400:
		return status, ErrRedirect
	case status == 401 || status == 403:
		return status, ErrAuth
	case status == 404:
		return status, ErrAbsent
	case status == 409:
		return status, ErrConflict
	case status < 200 || status >= 300:
		return status, ErrRemote
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	content, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || len(body) > maxBody || content != "application/json" || json.Unmarshal(body, dst) != nil {
		return status, ErrRemote
	}
	return status, nil
}

func (c Connector) GetSiteIdentity(ctx context.Context) (Identity, error) {
	challenge := uuid.NewString()
	var proof struct {
		Identity
		Proof string `json:"proof"`
	}
	_, err := c.request(ctx, http.MethodGet, "/artexseo/v2/identity", url.Values{"challenge": {challenge}}, nil, &proof)
	if err != nil {
		return Identity{}, err
	}
	id := proof.Identity
	expected := signature(c.key, Protocol, challenge, id.Site, id.Origin, id.RemoteID, strconv.FormatInt(id.UserID, 10), id.Revision)
	if id.Site != c.site || id.Origin != c.origin || !ValidID(id.RemoteID) || id.UserID < 1 || id.Protocol != Protocol ||
		id.WPVersion == "" || id.BridgeVersion == "" || !id.Authenticated || !ValidHash(id.Revision) ||
		!hmac.Equal([]byte(expected), []byte(proof.Proof)) {
		return Identity{}, ErrIdentity
	}
	return id, nil
}

func (c Connector) HealthCheck(ctx context.Context, expected Identity) error {
	current, err := c.GetSiteIdentity(ctx)
	if err == nil && current != expected {
		err = ErrIdentity
	}
	return err
}

var kinds = map[string]string{"post": "posts", "page": "pages", "media": "media"}

type Field struct {
	Raw      *string `json:"raw,omitempty"`
	Rendered string  `json:"rendered,omitempty"`
}

type Object struct {
	ID            int64   `json:"id"`
	Parent        int64   `json:"parent,omitempty"`
	Post          int64   `json:"post,omitempty"`
	Author        int64   `json:"author,omitempty"`
	Type          string  `json:"type"`
	Status        string  `json:"status"`
	Modified      string  `json:"modified_gmt"`
	Title         Field   `json:"title"`
	Content       Field   `json:"content"`
	Description   Field   `json:"description"`
	Alt           *string `json:"alt_text,omitempty"`
	Link          string  `json:"link,omitempty"`
	Source        string  `json:"source_url,omitempty"`
	FeaturedMedia *int64  `json:"featured_media,omitempty"`
}

func (o Object) Version() string {
	if o.Title.Raw == nil || o.Content.Raw == nil || len(o.Modified) != 19 {
		return ""
	}
	return Hash([]byte(strings.Join([]string{strings.Replace(o.Modified, "T", " ", 1), o.Status,
		strconv.FormatInt(o.Author, 10), Hash([]byte(*o.Title.Raw)), Hash([]byte(*o.Content.Raw))}, "\n")))
}

func (o Object) Values() map[string]string {
	values := map[string]string{}
	for key, value := range map[string]*string{"title": o.Title.Raw, "content": o.Content.Raw, "alt": o.Alt} {
		if value != nil {
			values[key] = *value
		}
	}
	return values
}

func fields(kind string) string {
	if kind == "media" {
		return "id,post,author,type,status,modified_gmt,title,description,alt_text,link,source_url"
	}
	return "id,parent,author,type,status,modified_gmt,title,content,link"
}

func (c Connector) List(ctx context.Context, kind string) ([]Object, error) {
	if kinds[kind] == "" {
		return nil, ErrInvalid
	}
	query := url.Values{"context": {"view"}, "per_page": {"20"}, "_fields": {"id,type,status,title,modified_gmt"}}
	if kind == "post" {
		query.Set("context", "edit")
		query.Set("status", "draft")
	}
	var out []Object
	_, err := c.request(ctx, http.MethodGet, "/wp/v2/"+kinds[kind], query, nil, &out)
	return out, err
}

func (c Connector) ReadBack(ctx context.Context, kind string, id int64) (Object, error) {
	var out Object
	if kinds[kind] == "" || id <= 0 {
		return out, ErrInvalid
	}
	route := "/wp/v2/" + kinds[kind] + "/" + strconv.FormatInt(id, 10)
	q := url.Values{"context": {"edit"}, "_fields": {fields(kind)}, "_artex_readback": {uuid.NewString()}}
	_, err := c.request(ctx, http.MethodGet, route, q, nil, &out)
	if err == nil && out.ID != id {
		err = ErrIdentity
	}
	if kind == "media" {
		out.Parent = out.Post
		out.Content.Raw = out.Description.Raw
	}
	return out, err
}

func (c Connector) ReadPost(ctx context.Context, id int64) (Object, error) {
	return c.ReadBack(ctx, "post", id)
}

func (c Connector) ReadPage(ctx context.Context, id int64) (Object, error) {
	return c.ReadBack(ctx, "page", id)
}

func (c Connector) ReadMedia(ctx context.Context, id int64) (Object, error) {
	return c.ReadBack(ctx, "media", id)
}

func (c Connector) ReadRevisions(ctx context.Context, kind string, id, revision int64) ([]Object, error) {
	if (kind != "post" && kind != "page") || id <= 0 || revision < 0 {
		return nil, ErrInvalid
	}
	q := url.Values{"context": {"edit"}, "_artex_readback": {uuid.NewString()}, "_fields": {"id,parent,title,content,modified_gmt"}}
	route := "/wp/v2/" + kinds[kind] + "/" + strconv.FormatInt(id, 10) + "/revisions"
	if revision > 0 {
		var result Object
		_, err := c.request(ctx, http.MethodGet, route+"/"+strconv.FormatInt(revision, 10), q, nil, &result)
		if err == nil && (result.ID != revision || result.Parent != id) {
			err = ErrIdentity
		}
		return []Object{result}, err
	}
	q.Set("per_page", "20")
	var out []Object
	_, err := c.request(ctx, http.MethodGet, route, q, nil, &out)
	return out, err
}

func (c Connector) PublishedTarget(ctx context.Context, kind string, id int64, path string) (LinkTarget, error) {
	var out LinkTarget
	if (kind != "post" && kind != "page") || id <= 0 {
		return out, ErrInvalid
	}
	// The plugin signs the version of public targets for which edit context
	// is intentionally unavailable to the dedicated user.
	var result struct {
		LinkTarget
		URL string `json:"url"`
	}
	_, err := c.request(ctx, http.MethodGet, "/artexseo/v2/targets/"+strconv.FormatInt(id, 10), nil, nil, &result)
	if err != nil {
		return out, err
	}
	if result.ID != id || result.Kind != kind || !ValidHash(result.Version) || !c.MatchesPath(result.URL, path) {
		return out, ErrConflict
	}
	return result.LinkTarget, nil
}

func (c Connector) MatchesPath(raw, path string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.User == nil && u.RawQuery == "" && u.Fragment == "" && !u.ForceQuery &&
		u.Scheme+"://"+u.Host == c.origin && strings.TrimRight(u.Path, "/") == strings.TrimRight(path, "/")
}

func (c Connector) DiscoverCapabilities(ctx context.Context) (Profile, error) {
	p := Profile{Capabilities: map[string]bool{}}
	id, err := c.GetSiteIdentity(ctx)
	if err != nil {
		return p, err
	}
	p.Identity = id
	drafts, err := c.List(ctx, "post")
	p.Capabilities["posts"] = err == nil
	_, err = c.List(ctx, "page")
	p.Capabilities["pages"] = err == nil
	_, err = c.List(ctx, "media")
	p.Capabilities["media"] = err == nil

	// These capabilities require actual edit-context reads in addition to
	// the plugin's check of the installed transactional tables and permissions.
	raw, revision, media, pageUpdate := false, false, false, false
	for _, draft := range drafts {
		if draft.Status != "draft" {
			continue
		}
		object, err := c.ReadPost(ctx, draft.ID)
		if err != nil || object.Author != id.UserID || object.Version() == "" {
			continue
		}
		raw = true
		_, err = c.ReadRevisions(ctx, "post", draft.ID, 0)
		revision = id.Revisions && err == nil
		break
	}
	if p.Capabilities["media"] && id.MediaAlt {
		var attachments []Object
		_, err := c.request(ctx, http.MethodGet, "/wp/v2/media", url.Values{
			"context": {"edit"}, "author": {strconv.FormatInt(id.UserID, 10)}, "per_page": {"10"}, "_fields": {"id"},
		}, nil, &attachments)
		if err == nil {
			for _, a := range attachments {
				o, readErr := c.ReadMedia(ctx, a.ID)
				if readErr == nil && o.Alt != nil && o.Author == id.UserID && o.Parent > 0 {
					parent, parentErr := c.ReadPost(ctx, o.Parent)
					if parentErr == nil && parent.Status == "draft" && parent.Author == id.UserID {
						media = true
						break
					}
				}
			}
		}
	}
	if id.PageDrafts {
		var pages []Object
		_, err := c.request(ctx, http.MethodGet, "/wp/v2/pages", url.Values{"context": {"edit"}, "status": {"draft"},
			"author": {strconv.FormatInt(id.UserID, 10)}, "per_page": {"1"}, "_fields": {"id"}}, nil, &pages)
		if err == nil && len(pages) > 0 {
			o, err := c.ReadPage(ctx, pages[0].ID)
			pageUpdate = err == nil && o.Status == "draft" && o.Author == id.UserID && o.Version() != ""
		}
	}
	p.Capabilities["revisions"] = revision
	p.Capabilities["draft_creation"] = id.Ready && raw
	p.Capabilities["title_update"] = id.Ready && raw
	p.Capabilities["content_update"] = id.Ready && raw
	p.Capabilities["media_alt"] = id.Ready && media
	p.Capabilities["internal_links"] = id.Ready && raw && p.Capabilities["pages"]
	p.Capabilities["conditional_update"] = id.Ready && raw
	p.Capabilities["independent_readback"] = raw
	p.Capabilities["page_draft_updates"] = id.Ready && pageUpdate
	return p, nil
}
