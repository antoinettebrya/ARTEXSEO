package wordpress

import (
	"context"
	"io"
	"mime"
	"net/http"
	"net/url"
	pathpkg "path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

type TemplateStylesheetProof struct {
	Path string `json:"path"`
	Hash string `json:"sha256"`
}

type TemplateComputedStyle struct {
	Selector         string `json:"selector"`
	Property         string `json:"property"`
	Value            string `json:"value"`
	Missing          bool   `json:"missing,omitempty"`
	OriginalSelector string `json:"-"`
}

type TemplatePublicRender struct {
	Page   PublicPage
	Digest string
	Styles []*url.URL
	origin string
	client *http.Client
	doc    *html.Node
}

const templateStyleSelectorAtom = `(?:[a-z][a-z0-9-]*(?:[.#][a-zA-Z_][a-zA-Z0-9_-]*){0,2}|(?:[.#][a-zA-Z_][a-zA-Z0-9_-]*){1,2})`

var templateStyleSelector = regexp.MustCompile(`^` + templateStyleSelectorAtom + `(?:(?: | > )` + templateStyleSelectorAtom + `){0,3}$`)
var templateStyleProperty = regexp.MustCompile(`^[a-z][a-z-]{0,47}$`)
var templateStylePath = regexp.MustCompile(`^(?:[a-zA-Z0-9_-][a-zA-Z0-9_.-]*/)*[a-zA-Z0-9_-][a-zA-Z0-9_.-]*\.css$`)
var templateStyleComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
var templateStyleImport = regexp.MustCompile(`(?i)@import\s+(?:url\(\s*)?["']?([a-zA-Z0-9_./-]+\.css)(?:["']|[);\s])`)

func (p TemplateStylesheetProof) Valid() bool {
	return len(p.Path) <= 160 && templateStylePath.MatchString(p.Path) && ValidHash(p.Hash)
}

func (s TemplateComputedStyle) Valid() bool {
	return s.ValidProbe() && ((s.Value == "" && s.Missing) || !s.Missing &&
		(s.Value != "" || s.Property == "attribute-class" || s.Property == "attribute-style")) && len(s.Value) <= 240 &&
		!strings.ContainsFunc(s.Value, unicode.IsControl)
}

func (s TemplateComputedStyle) ValidProbe() bool {
	return len(s.Selector) <= 120 && templateStyleSelector.MatchString(s.Selector) && templateStyleProperty.MatchString(s.Property)
}

// ProbeTemplateRender reads the final public HTML from the approved origin.
// It projects only content/signals relevant to template publication.
func ProbeTemplateRender(ctx context.Context, origin, route string, transport http.RoundTripper) (TemplatePublicRender, error) {
	var render TemplatePublicRender
	if !validOrigin(origin) || !ValidTemplateProbePath(route) {
		return render, ErrInvalid
	}
	c := Connector{origin: origin, client: connectorHTTPClient(transport)}
	response, raw, err := c.publicGet(ctx, origin+(&url.URL{Path: route}).EscapedPath())
	if response != nil {
		render.Page.Status, render.Page.URL = response.StatusCode, response.Request.URL.String()
		render.Page.RobotsHeader = limitedReleaseText(strings.Join(response.Header.Values("X-Robots-Tag"), ", "), 240)
		render.Page.NoIndex = releaseNoIndex(render.Page.RobotsHeader)
	}
	if err != nil || response.StatusCode != http.StatusOK {
		return render, err
	}
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if mediaType != "text/html" {
		return render, ErrUnsupported
	}
	doc, err := html.Parse(strings.NewReader(string(raw)))
	if err != nil {
		return render, ErrRemote
	}
	c.releaseHTML(doc, response.Request.URL, &render.Page)
	render.Digest, render.Styles = projectTemplateRender(doc, response.Request.URL)
	render.origin, render.client = origin, c.client
	render.doc = doc
	return render, nil
}

// MatchesStyleClasses verifies the targeted server-rendered class attributes
// independently of the computed values collected by the browser.
func (r TemplatePublicRender) MatchesStyleClasses(styles []TemplateComputedStyle) bool {
	return matchesTemplateStyleClasses(r.doc, styles)
}

func MatchTemplateStyleClasses(raw string, styles []TemplateComputedStyle) bool {
	if !slices.ContainsFunc(styles, func(style TemplateComputedStyle) bool { return style.Property == "attribute-class" }) {
		return true
	}
	var doc *html.Node
	if len(raw) != 0 && len(raw) <= 384<<10 {
		doc, _ = html.Parse(strings.NewReader(raw))
	}
	return matchesTemplateStyleClasses(doc, styles)
}

var templateStyleClassSelector = regexp.MustCompile(`^([a-z][a-z0-9-]*)((?:[.#][a-zA-Z_][a-zA-Z0-9_-]*){0,2})$`)
var templateStyleClassQualifier = regexp.MustCompile(`[.#][a-zA-Z_][a-zA-Z0-9_-]*`)

func matchesTemplateStyleClasses(doc *html.Node, styles []TemplateComputedStyle) bool {
	for _, style := range styles {
		if style.Property != "attribute-class" {
			continue
		}
		selector := templateStyleClassSelector.FindStringSubmatch(style.Selector)
		if doc == nil || len(selector) == 0 {
			return false
		}
		qualifiers := templateStyleClassQualifier.FindAllString(selector[2], 2)
		node := uniqueElementorElement(doc, func(node *html.Node) bool {
			if node.Data != selector[1] {
				return false
			}
			for _, qualifier := range qualifiers {
				if qualifier[0] == '#' && releaseAttr(node, "id") != qualifier[1:] ||
					qualifier[0] == '.' && !slices.Contains(strings.Fields(releaseAttr(node, "class")), qualifier[1:]) {
					return false
				}
			}
			return true
		})
		if node == nil {
			if !style.Missing {
				return false
			}
			continue
		}
		if style.Missing {
			return false
		}
		classes := slices.DeleteFunc(strings.Fields(releaseAttr(node, "class")), func(token string) bool {
			return strings.HasPrefix(token, "wp-container-")
		})
		slices.Sort(classes)
		if strings.Join(slices.Compact(classes), " ") != style.Value {
			return false
		}
	}
	return true
}

// TemplateRenderDigest generates a public projection from the isolated
// renderer's actual HTTP document without storing the original HTML.
func TemplateRenderDigests(raw, origin, route string) (string, string) {
	if len(raw) == 0 || len(raw) > 384<<10 || !validOrigin(origin) || !ValidTemplateProbePath(route) {
		return "", ""
	}
	base, err := url.Parse(origin + (&url.URL{Path: route}).EscapedPath())
	if err != nil {
		return "", ""
	}
	doc, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return "", ""
	}
	digest, _ := projectTemplateRender(doc, base)
	var page PublicPage
	(Connector{origin: origin}).releaseHTML(doc, base, &page)
	if !page.MainFound || page.BodyEmpty {
		return "", ""
	}
	return digest, page.BodyHash
}

func projectTemplateRender(doc *html.Node, base *url.URL) (string, []*url.URL) {
	fields := []string{"WordPressTemplateRender@1"}
	var styles []*url.URL
	resolve := func(raw string) string {
		if raw == "" {
			return ""
		}
		resolved, err := base.Parse(raw)
		if err != nil || resolved.User != nil || resolved.Scheme != "https" && resolved.Scheme != "http" {
			return raw
		}
		return resolved.String()
	}
	appendFields := func(values ...string) {
		fields = append(fields, values...)
	}
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		landmark := false
		if node.Type == html.ElementNode {
			if releaseHidden(node) {
				return
			}
			text := func() string { return strings.Join(strings.Fields(releaseNodeText(node)), " ") }
			attr := func(name string) string { return releaseAttr(node, name) }
			switch node.Data {
			case "title":
				appendFields("title", text())
			case "h1", "h2", "h3", "h4", "h5", "h6":
				appendFields(node.Data, text(), attr("id"), attr("class"), attr("style"))
			case "header", "footer", "nav", "aside", "main":
				landmark = true
				appendFields(node.Data, text(), attr("id"), attr("class"), attr("style"))
			case "a":
				appendFields("a", text(), resolve(attr("href")), attr("rel"), attr("class"), attr("style"))
			case "img":
				appendFields("img", resolve(attr("src")), attr("srcset"), attr("alt"), attr("width"), attr("height"), attr("class"), attr("style"))
			case "base":
				appendFields("base", resolve(attr("href")), attr("target"))
			case "link":
				rel := strings.Fields(strings.ToLower(attr("rel")))
				if slices.Contains(rel, "canonical") {
					appendFields("canonical", resolve(attr("href")))
				}
				if slices.Contains(rel, "stylesheet") {
					raw := resolve(attr("href"))
					if u, err := url.Parse(raw); err == nil && len(styles) < 32 && u.Scheme == base.Scheme && u.Host == base.Host {
						styles = append(styles, u)
					}
				}
			case "meta":
				name := strings.ToLower(attr("name"))
				if name == "robots" || name == "googlebot" || name == "bingbot" || name == "description" {
					appendFields("meta", name, strings.Join(strings.Fields(attr("content")), " "))
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
		if landmark {
			appendFields("/" + node.Data)
		}
	}
	walk(doc)
	if len(fields) == 1 || len(fields) > 8192 {
		return "", nil
	}
	return Hash([]byte(strings.Join(fields, "\x00"))), styles
}

// HasStylesheets independently fetches the stylesheet URLs present in the
// public HTML and scoped same-theme imports. Inspect bytes even when HTML and
// the underlying WordPress source are current, as an asset cache may be stale.
func (r TemplatePublicRender) HasStylesheets(ctx context.Context, theme string, proofs []TemplateStylesheetProof) bool {
	if len(proofs) == 0 {
		return true
	}
	expected := make(map[string]string, len(proofs))
	for _, proof := range proofs {
		if !proof.Valid() {
			return false
		}
		expected[proof.Path] = proof.Hash
	}
	if theme == "" || !validOrigin(r.origin) || r.client == nil {
		return false
	}
	seen, matched := map[string]bool{}, map[string]bool{}
	var inspect func(*url.URL, int)
	inspect = func(u *url.URL, depth int) {
		if u == nil || depth > 4 || len(seen) >= 32 || seen[u.String()] ||
			u.Scheme+"://"+u.Host != r.origin || u.User != nil || u.Fragment != "" ||
			len(u.RawQuery) > 256 || len(u.Path) > 768 || strings.Contains(u.Path, "\\") || pathpkg.Clean(u.Path) != u.Path {
			return
		}
		_, relative, ok := strings.Cut(u.Path, "/"+theme+"/")
		if !ok || !templateStylePath.MatchString(relative) {
			return
		}
		seen[u.String()] = true
		client := *r.client
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return
		}
		req.Header.Set("Cache-Control", "no-cache, no-store")
		response, err := client.Do(req)
		if err != nil {
			return
		}
		defer response.Body.Close()
		mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if response.StatusCode != http.StatusOK || mediaType != "text/css" {
			return
		}
		raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
		if err != nil || len(raw) > 1<<20 {
			return
		}
		if want, needed := expected[relative]; needed {
			if want != Hash(raw) {
				return
			}
			matched[relative] = true
		}
		imports := templateStyleImport.FindAllSubmatch(templateStyleComment.ReplaceAll(raw, nil), 32)
		for _, match := range imports {
			if resolved, err := u.Parse(string(match[1])); err == nil {
				inspect(resolved, depth+1)
			}
		}
	}
	for _, u := range r.Styles {
		inspect(u, 0)
	}
	return len(matched) == len(expected)
}
