package wordpress

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	pathpkg "path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// VerifyElementorPublicSlots checks the visible Elementor widgets affected by
// the exact apply operation. A restore uses the original frozen slot values.
func (c Connector) VerifyElementorPublicSlots(ctx context.Context, path string, original ElementorDocument,
	apply TemplateDeployment, restoring bool) bool {
	matches, _ := c.CheckElementorPublicSlots(ctx, path, original, apply, restoring)
	return matches
}

// CheckElementorPublicSlots distinguishes a concrete difference in a successful
// public response from a page or stylesheet that could not be read.
func (c Connector) CheckElementorPublicSlots(ctx context.Context, path string, original ElementorDocument,
	apply TemplateDeployment, restoring bool) (matches, readable bool) {
	var patch ElementorDeploymentPatch
	if json.Unmarshal([]byte(apply.Patch), &patch) != nil || patch.ObjectID != original.ObjectID || patch.Path != path ||
		!patch.ValidFor(original, c.origin) {
		return false, false
	}
	resp, body, err := c.publicGet(ctx, c.origin+path)
	if err == nil && resp.StatusCode == http.StatusInternalServerError && resp.Request.URL.String() == original.URL {
		return false, true
	}
	if err != nil || resp.StatusCode != http.StatusOK || resp.Request.URL.String() != original.URL ||
		!strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return false, false
	}
	page, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return false, false
	}
	id := strconv.FormatInt(original.ObjectID, 10)
	document := uniqueElementorElement(page, func(node *html.Node) bool { return releaseAttr(node, "data-elementor-id") == id })
	if document == nil {
		return false, true
	}
	var css string
	var cssChecked bool
	for _, edit := range patch.Edits.Changes {
		index := slices.IndexFunc(original.Slots, func(slot ElementorSlot) bool { return slot.Node == edit.Node && slot.Field == edit.Field })
		if index < 0 {
			return false, false
		}
		slot := original.Slots[index]
		value := edit.Value
		if restoring {
			value = slot.Value
		}
		widget := uniqueElementorElement(document, func(node *html.Node) bool { return releaseAttr(node, "data-id") == edit.Node })
		if widget == nil {
			return false, true
		}
		if slot.Format == "direction" {
			if !cssChecked {
				var available bool
				css, available = c.elementorPublicCSS(ctx, page, resp.Request.URL, id)
				if !available {
					return false, false
				}
				cssChecked = true
			}
			var direction string
			if json.Unmarshal(value, &direction) != nil || !elementorPublicDirection(css, id, slot.Node, direction) {
				return false, true
			}
		} else if !elementorPublicValue(resp.Request.URL, widget, slot, value) {
			return false, true
		}
	}
	return true, true
}

func uniqueElementorElement(root *html.Node, match func(*html.Node) bool) *html.Node {
	var result *html.Node
	var walk func(*html.Node) bool
	walk = func(node *html.Node) bool {
		if node.Type == html.ElementNode && releaseHidden(node) {
			return true
		}
		if node.Type == html.ElementNode && match(node) {
			if result != nil {
				return false
			}
			result = node
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if !walk(child) {
				return false
			}
		}
		return true
	}
	if !walk(root) {
		return nil
	}
	return result
}

func elementorPublicValue(base *url.URL, widget *html.Node, slot ElementorSlot, value json.RawMessage) bool {
	if slot.Format == "media" {
		var id int64
		if json.Unmarshal(value, &id) != nil || id <= 0 {
			return false
		}
		node := uniqueElementorElement(widget, func(node *html.Node) bool {
			return node.Data == "img" && elementorHasClass(node, "wp-image-"+strconv.FormatInt(id, 10))
		})
		if node == nil {
			return false
		}
		raw := releaseAttr(node, "src")
		asset, err := base.Parse(raw)
		return raw != "" && err == nil && asset.Scheme == base.Scheme && asset.Host == base.Host && asset.User == nil
	}
	var text string
	if json.Unmarshal(value, &text) != nil || text == "" {
		return false
	}
	switch slot.Field {
	case "title", "text", "caption":
		classes := map[string]string{"title": "elementor-heading-title", "text": "elementor-button-text", "caption": "widget-image-caption"}
		node := uniqueElementorElement(widget, func(node *html.Node) bool { return elementorHasClass(node, classes[slot.Field]) })
		return node != nil && strings.Join(strings.Fields(releaseNodeText(node)), " ") == strings.Join(strings.Fields(text), " ")
	case "link":
		node := uniqueElementorElement(widget, func(node *html.Node) bool { return node.Data == "a" && elementorHasClass(node, "elementor-button") })
		if node == nil {
			return false
		}
		raw := releaseAttr(node, "href")
		target, err := base.Parse(raw)
		return raw != "" && err == nil && target.Scheme == base.Scheme && target.Host == base.Host && target.User == nil &&
			target.RawQuery == "" && target.Fragment == "" && target.Path == text
	case "editor":
		expected, err := html.Parse(strings.NewReader(text))
		if err != nil {
			return false
		}
		reference := uniqueElementorElement(expected, func(node *html.Node) bool { return node.Data == "body" })
		actual := uniqueElementorElement(widget, func(node *html.Node) bool { return elementorHasClass(node, "elementor-widget-container") })
		if actual == nil {
			actual = widget // Optimized DOM may omit the extra content wrapper.
		}
		return reference != nil && elementorRichPublicHash(actual, base) == elementorRichPublicHash(reference, base)
	}
	return false
}

func elementorRichPublicHash(root *html.Node, base *url.URL) string {
	var parts []string
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode {
			if releaseHidden(node) {
				return
			}
			switch node.Data {
			case "p", "br", "em", "strong", "ul", "ol", "li":
				parts = append(parts, "<"+node.Data+">")
			case "a":
				if target, err := base.Parse(releaseAttr(node, "href")); err == nil {
					parts = append(parts, "@"+target.String())
				}
			}
		} else if node.Type == html.TextNode && strings.TrimSpace(node.Data) != "" {
			parts = append(parts, strings.Join(strings.Fields(node.Data), " "))
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
		if node.Type == html.ElementNode {
			switch node.Data {
			case "p", "em", "strong", "ul", "ol", "li", "a":
				parts = append(parts, "</"+node.Data+">")
			}
		}
	}
	walk(root)
	return Digest(parts)
}

func elementorHasClass(node *html.Node, name string) bool {
	return slices.Contains(strings.Fields(releaseAttr(node, "class")), name)
}

var elementorStyleQueryPart = regexp.MustCompile(`^[a-zA-Z0-9._~-]{1,128}$`)

func (c Connector) elementorPublicCSS(ctx context.Context, page *html.Node, base *url.URL, id string) (string, bool) {
	// Only the exact native document stylesheet can certify its CSS direction.
	node := uniqueElementorElement(page, func(node *html.Node) bool {
		return node.Data == "link" && releaseAttr(node, "id") == "elementor-post-"+id+"-css" && releaseAttr(node, "rel") == "stylesheet"
	})
	if node == nil {
		return "", true
	}
	asset, err := base.Parse(releaseAttr(node, "href"))
	if err != nil || asset.Scheme+"://"+asset.Host != c.origin || asset.User != nil || asset.Fragment != "" ||
		asset.ForceQuery || len(asset.RawQuery) > 256 || len(asset.Path) > 768 ||
		strings.Contains(asset.Path, "\\") || pathpkg.Clean(asset.Path) != asset.Path ||
		!strings.HasSuffix(asset.Path, "/elementor/css/post-"+id+".css") {
		return "", true
	}
	query, err := url.ParseQuery(asset.RawQuery)
	if err != nil || len(query) > 8 {
		return "", true
	}
	for key, values := range query {
		if len(values) != 1 || !elementorStyleQueryPart.MatchString(key) || !elementorStyleQueryPart.MatchString(values[0]) {
			return "", true
		}
	}
	// publicGet intentionally allows only query-free page URLs. Read the exact
	// versioned stylesheet with its scoped origin and no redirect substitution.
	client := *c.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.String(), nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("Cache-Control", "no-cache, no-store")
	res, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer res.Body.Close()
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode != http.StatusOK || media != "text/css" {
		return "", false
	}
	const maxCSS = 1 << 20
	css, err := io.ReadAll(io.LimitReader(res.Body, maxCSS+1))
	if err != nil || len(css) > maxCSS {
		return "", false
	}
	return string(css), true
}

func elementorPublicDirection(css, id, node, direction string) bool {
	selector := regexp.QuoteMeta(".elementor-" + id + " .elementor-element.elementor-element-" + node)
	property := regexp.QuoteMeta(direction)
	style := regexp.MustCompile(selector + `\s*\{[^{}]*--flex-direction\s*:\s*` + property + `\s*[;}]`)
	return style.MatchString(css)
}
