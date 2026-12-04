package wordpress

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
)

type PublicPage struct {
	SEOHead           *SEOHead `json:"seo_head,omitempty"`
	SchemaCount       int      `json:"schema_count,omitempty"`
	head              SEOHead
	schemaCount       int
	URL               string    `json:"final_url"`
	Status            int       `json:"http_status"`
	Title             string    `json:"title"`
	Canonical         string    `json:"canonical"`
	Robots            string    `json:"robots"`
	RobotsHeader      string    `json:"x_robots_tag"`
	NoIndex           bool      `json:"noindex"`
	MainFound         bool      `json:"main_content_found"`
	BodyHash          string    `json:"body_hash,omitempty"`
	ContentHash       string    `json:"content_blocks_hash,omitempty"`
	BodyStatus        string    `json:"body_status,omitempty"`
	BodyComparison    string    `json:"body_comparison,omitempty"`
	BodyTemplate      string    `json:"body_template,omitempty"`
	BodyEmpty         bool      `json:"body_empty"`
	Sitemap           string    `json:"sitemap"`
	InternalPaths     []string  `json:"internal_paths,omitempty"`
	ObservedAt        time.Time `json:"observed_at"`
	contentFound      bool
	contentEmpty      bool
	contentStructured bool
	locale            string
	mediaBodyHash     string
	mediaBodyFound    bool
	mediaBodyEmpty    bool
	managedBodyHash   string
	managedBodyFound  bool
	managedBodyEmpty  bool
}

func (c Connector) releasePublicURL(u *url.URL) bool {
	return u != nil && u.Scheme+"://"+u.Host == c.origin && u.User == nil && u.Fragment == "" &&
		!u.ForceQuery && u.RawQuery == "" && strings.HasPrefix(u.Path, "/")
}

func (c Connector) publicGet(ctx context.Context, target string) (*http.Response, []byte, error) {
	u, err := url.Parse(target)
	if err != nil || !c.releasePublicURL(u) {
		return nil, nil, ErrInvalid
	}
	client := *c.client
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 3 || !c.releasePublicURL(req.URL) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, nil, ErrInvalid
	}
	req.Header.Set("Cache-Control", "no-cache, no-store")
	res, err := client.Do(req)
	if err != nil {
		return nil, nil, ErrRemote
	}
	defer res.Body.Close()
	if res.Request == nil || !c.releasePublicURL(res.Request.URL) {
		return nil, nil, ErrRemote
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		return res, nil, ErrRemote
	}
	return res, body, nil
}

func (c Connector) ProbeReleasedPage(ctx context.Context, path string, sitemap bool) (PublicPage, error) {
	p := PublicPage{ObservedAt: time.Now().UTC(), Sitemap: "unknown"}
	res, body, err := c.publicGet(ctx, c.origin+path)
	if res != nil {
		p.Status, p.URL = res.StatusCode, res.Request.URL.String()
		p.RobotsHeader = limitedReleaseText(strings.Join(res.Header.Values("X-Robots-Tag"), ", "), 240)
		p.NoIndex = releaseNoIndex(p.RobotsHeader)
	}
	if err != nil || res.StatusCode != http.StatusOK {
		return p, err
	}
	if !strings.Contains(strings.ToLower(res.Header.Get("Content-Type")), "text/html") {
		return p, ErrUnsupported
	}
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return p, ErrRemote
	}
	c.releaseHTML(doc, res.Request.URL, &p)
	if sitemap {
		p.Sitemap = c.releasedSitemap(ctx, p.URL)
	}
	return p, nil
}

func limitedReleaseText(raw string, limit int) string {
	text := []rune(strings.Join(strings.Fields(raw), " "))
	return string(text[:min(len(text), limit)])
}

func releaseNoIndex(s string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return r == ',' || r == ':' || r == ' ' || r == '\t'
	}), func(value string) bool { return value == "noindex" || value == "none" })
}

func (c Connector) releaseHTML(doc *html.Node, base *url.URL, p *PublicPage) {
	var main, body *html.Node
	var content []*html.Node
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode {
			if node.Data == "script" && strings.EqualFold(strings.TrimSpace(releaseAttr(node, "type")), "application/ld+json") {
				p.schemaCount++
			}
			if releaseHidden(node) {
				return
			}
			if releasePostBodyTemplate(node) != "" {
				content = append(content, node)
			}
			if node.Parent != nil && node.Parent.Data == "head" {
				switch node.Data {
				case "title":
					p.head.TitleCount++
					p.head.Title = normalizedSEOHeadValue(releaseNodeText(node))
				case "meta":
					if strings.EqualFold(releaseAttr(node, "name"), "description") {
						p.head.DescriptionCount++
						p.head.Description = normalizedSEOHeadValue(releaseAttr(node, "content"))
					}
				}
			}
			switch node.Data {
			case "html":
				p.locale = releaseAttr(node, "lang")
			case "main":
				if main == nil {
					main = node
				}
			case "body":
				body = node
			case "title":
				p.Title = limitedReleaseText(releaseNodeText(node), 240)
			case "link":
				if strings.EqualFold(releaseAttr(node, "rel"), "canonical") {
					raw := releaseAttr(node, "href")
					if u, err := base.Parse(raw); err == nil && raw != "" &&
						(u.Scheme == "https" || u.Scheme == "http") && u.User == nil {
						p.Canonical = limitedReleaseText(u.String(), 1000)
					}
				}
			case "meta":
				name := strings.ToLower(releaseAttr(node, "name"))
				if name == "robots" || name == "googlebot" {
					directive := releaseAttr(node, "content")
					p.Robots = limitedReleaseText(strings.TrimSpace(p.Robots+" "+directive), 240)
					p.NoIndex = p.NoIndex || releaseNoIndex(directive)
				}
			case "a":
				if raw := releaseAttr(node, "href"); raw != "" && len(p.InternalPaths) < 128 {
					if u, err := base.Parse(raw); err == nil && c.releasePublicURL(u) && len(u.Path) <= 256 &&
						!slices.Contains(p.InternalPaths, u.Path) {
						p.InternalPaths = append(p.InternalPaths, u.Path)
					}
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	if body := releasePostBodyRoot(content); body != nil {
		p.BodyTemplate = releasePostBodyTemplate(body)
		if blocks, ok := releaseBodyBlocks(body); ok {
			p.contentFound, p.contentEmpty = true, len(blocks) == 0
			p.contentStructured = slices.ContainsFunc(blocks, func(block string) bool { return strings.HasPrefix(block, "static:") })
			p.ContentHash = Hash([]byte(strings.Join(blocks, "\x00")))
		}
		if blocks, ok := releaseBodyBlocksVersion(body, true); ok {
			p.mediaBodyHash = Hash([]byte(strings.Join(blocks, "\x00")))
			p.mediaBodyFound, p.mediaBodyEmpty = true, len(blocks) == 0
		}
		if blocks, ok := releaseBodyBlocksWithMode(body, true, true); ok {
			p.managedBodyHash = Hash([]byte(strings.Join(blocks, "\x00")))
			p.managedBodyFound, p.managedBodyEmpty = true, len(blocks) == 0
		}
	}
	p.MainFound = main != nil
	if main == nil {
		main = body
	}
	if main != nil {
		text := strings.Join(strings.Fields(releaseNodeText(main)), " ")
		p.BodyEmpty, p.BodyHash = text == "", Hash([]byte(text))
	}
	slices.Sort(p.InternalPaths)
}

func releasePostBodyTemplate(node *html.Node) string {
	classes := strings.Fields(releaseAttr(node, "class"))
	switch {
	case slices.Contains(strings.Fields(releaseAttr(node, "itemprop")), "articleBody"):
		return "articleBody"
	case slices.Contains(classes, "wp-block-post-content"):
		return "wp-block-post-content"
	case slices.Contains(classes, "entry-content"):
		return "entry-content"
	}
	if slices.Contains(classes, "post-content") {
		for parent := node.Parent; parent != nil; parent = parent.Parent {
			if parent.Data == "article" {
				return "article/post-content"
			}
		}
	}
	return ""
}

// Nested markers can describe one body. Independent candidates are ambiguous.
func releasePostBodyRoot(markers []*html.Node) *html.Node {
	if len(markers) == 0 {
		return nil
	}
	inner := markers[len(markers)-1]
	for i, parent := len(markers)-2, inner.Parent; i >= 0; i-- {
		for parent != nil && parent != markers[i] {
			parent = parent.Parent
		}
		if parent == nil {
			return nil
		}
		parent = parent.Parent
	}
	return inner
}

// VerifyBody compares the ordered paragraph and heading text inside one
// recognized WordPress post-content container with the approved Gutenberg
// blocks. A theme without that container has no independently verifiable body.
func (p *PublicPage) VerifyBody(expected string) {
	p.BodyStatus = "unknown"
	p.BodyComparison = "wordpress-texturize-v1"
	if p.contentStructured {
		p.BodyComparison = "wordpress-structured-v1"
	}
	if !p.contentFound {
		return
	}
	exact := releaseBodyDigest(expected)
	if exact == "" {
		return
	}
	quoteLocale := releaseQuoteLocale(p.locale)
	switch {
	case p.contentEmpty:
		p.BodyStatus = "empty"
	case p.ContentHash == exact || p.ContentHash == releaseTexturizedBodyDigest(expected):
		p.BodyStatus = "matched"
	case p.contentStructured && quoteLocale != "" && p.ContentHash == releaseBodyTypography(expected, quoteLocale):
		p.BodyStatus, p.BodyComparison = "matched", "wordpress-structured-v2"
	default:
		p.BodyStatus = "stale"
	}
}

// VerifyMediaBody also freezes inline link targets and emphasis in article
// text. Older projections remain valid for historical release observations.
func (p *PublicPage) VerifyMediaBody(expected string) {
	p.BodyStatus, p.BodyComparison = "unknown", "wordpress-media-v1"
	if !p.mediaBodyFound {
		return
	}
	expectedHash := releaseBodyDigestVersion(expected, true)
	if expectedHash == "" {
		return
	}
	p.ContentHash = p.mediaBodyHash
	switch {
	case p.mediaBodyEmpty:
		p.BodyStatus = "empty"
	case p.mediaBodyHash == expectedHash || p.mediaBodyHash == releaseBodyTypographyVersion(expected, "", true):
		p.BodyStatus = "matched"
	case releaseQuoteLocale(p.locale) != "" && p.mediaBodyHash == releaseBodyTypographyVersion(expected, releaseQuoteLocale(p.locale), true):
		p.BodyStatus = "matched"
	default:
		p.BodyStatus = "stale"
	}
}

// VerifyManagedBody checks typed rich-body changes, including link targets,
// list items, captions and in-article Alt. Classic plain text uses the native
// paragraph and line-break projection. Unknown templates remain unverifiable.
func (p *PublicPage) VerifyManagedBody(expected string) {
	p.verifyManagedBody(expected, false)
}

func (p *PublicPage) VerifyManagedRepairBody(expected string) {
	p.verifyManagedBody(expected, true)
}

func (p *PublicPage) verifyManagedBody(expected string, repair bool) {
	if managedPlain(expected) {
		expected = strings.ReplaceAll(strings.ReplaceAll(expected, "\r\n", "\n"), "\r", "\n")
		var blocks []string
		for _, value := range strings.Split(strings.TrimSpace(expected), "\n\n") {
			if text := strings.TrimSpace(value); text != "" {
				blocks = append(blocks, "<p>"+strings.ReplaceAll(text, "\n", "<br />\n")+"</p>")
			}
		}
		expected = strings.Join(blocks, "\n\n")
	}
	if !repair {
		p.VerifyMediaBody(expected)
		p.BodyComparison = "wordpress-managed-v1"
		return
	}
	p.BodyStatus, p.BodyComparison = "unknown", "wordpress-managed-v2"
	exact := releaseBodyDigestWithMode(expected, true, true)
	if !p.managedBodyFound || exact == "" {
		return
	}
	p.ContentHash = p.managedBodyHash
	switch {
	case p.managedBodyEmpty:
		p.BodyStatus = "empty"
	case p.managedBodyHash == exact || p.managedBodyHash == releaseBodyTypographyWithMode(expected, "", true, true):
		p.BodyStatus = "matched"
	case releaseQuoteLocale(p.locale) != "" && p.managedBodyHash == releaseBodyTypographyWithMode(expected, releaseQuoteLocale(p.locale), true, true):
		p.BodyStatus = "matched"
	default:
		p.BodyStatus = "stale"
	}
}

func releaseHidden(node *html.Node) bool {
	for _, attr := range node.Attr {
		if attr.Key == "hidden" || attr.Key == "aria-hidden" && attr.Val == "true" {
			return true
		}
	}
	return slices.Contains([]string{"script", "style", "noscript", "template"}, node.Data)
}

func releaseBodyBlocks(root *html.Node) ([]string, bool) {
	return releaseBodyBlocksVersion(root, false)
}

func releaseBodyBlocksVersion(root *html.Node, media bool) ([]string, bool) {
	return releaseBodyBlocksWithMode(root, media, false)
}

func releaseBodyBlocksWithMode(root *html.Node, media, repair bool) ([]string, bool) {
	var blocks []string
	var walk func(*html.Node) bool
	walk = func(node *html.Node) bool {
		switch node.Type {
		case html.TextNode:
			return strings.TrimSpace(node.Data) == ""
		case html.ElementNode:
			if releaseHidden(node) {
				return true
			}
			switch node.Data {
			case "p", "h1", "h2", "h3", "h4", "h5", "h6":
				if !repair && node.Data != "p" && node.Data != "h2" && node.Data != "h3" {
					return false
				}
				text := strings.Join(strings.Fields(releaseNodeText(node)), " ")
				if text != "" {
					if media {
						block, ok := releaseStaticBodyBlockVersion(node, repair)
						if ok {
							blocks = append(blocks, block)
						}
						return ok
					}
					blocks = append(blocks, node.Data+":"+text)
				}
				return true
			case "ul", "ol", "figure", "hr":
				block, ok := releaseStaticBodyBlockVersion(node, repair)
				if ok {
					blocks = append(blocks, block)
				}
				return ok
			case "html", "head", "body", "div", "article", "section", "main":
			default:
				return false
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if !walk(child) {
				return false
			}
		}
		return true
	}
	ok := walk(root)
	return blocks, ok
}

func releaseNodeText(root *html.Node) string {
	var out strings.Builder
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		if node.Type == html.TextNode {
			out.WriteString(node.Data)
			out.WriteByte(' ')
		}
		if node.Type == html.ElementNode && releaseHidden(node) {
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(root)
	return out.String()
}

func releaseAttr(node *html.Node, key string) string {
	for _, attr := range node.Attr {
		if attr.Key == key && attr.Namespace == "" {
			return attr.Val
		}
	}
	return ""
}

func (c Connector) releasedSitemap(ctx context.Context, expected string) string {
	type index struct {
		XMLName  xml.Name
		Pages    []string `xml:"url>loc"`
		Children []string `xml:"sitemap>loc"`
	}
	read := func(target string) (index, bool) {
		res, raw, err := c.publicGet(ctx, target)
		var data index
		if err != nil || res.StatusCode != http.StatusOK || xml.Unmarshal(raw, &data) != nil {
			return data, false
		}
		return data, data.XMLName.Local == "urlset" || data.XMLName.Local == "sitemapindex"
	}
	complete := false
	for _, path := range []string{"/wp-sitemap.xml", "/sitemap_index.xml"} {
		data, ok := read(c.origin + path)
		if !ok {
			continue
		}
		if slices.Contains(data.Pages, expected) {
			return "present"
		}
		if data.XMLName.Local == "urlset" {
			complete = true
			continue
		}
		all := len(data.Children) > 0 && len(data.Children) <= 4
		for _, child := range data.Children[:min(len(data.Children), 4)] {
			nested, ok := read(strings.TrimSpace(child))
			all = all && ok && nested.XMLName.Local == "urlset"
			if ok && slices.Contains(nested.Pages, expected) {
				return "present"
			}
		}
		complete = complete || all
	}
	if complete {
		return "absent"
	}
	return "unknown"
}
