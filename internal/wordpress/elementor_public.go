package wordpress

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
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
	var patch ElementorDeploymentPatch
	if json.Unmarshal([]byte(apply.Patch), &patch) != nil || patch.ObjectID != original.ObjectID || patch.Path != path ||
		!patch.ValidFor(original, c.origin) {
		return false
	}
	resp, body, err := c.publicGet(ctx, c.origin+path)
	if err != nil || resp.StatusCode != http.StatusOK || resp.Request.URL.String() != original.URL ||
		!strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return false
	}
	page, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return false
	}
	id := strconv.FormatInt(original.ObjectID, 10)
	document := uniqueElementorElement(page, func(node *html.Node) bool { return releaseAttr(node, "data-elementor-id") == id })
	if document == nil {
		return false
	}
	var css string
	for _, edit := range patch.Edits.Changes {
		index := slices.IndexFunc(original.Slots, func(slot ElementorSlot) bool { return slot.Node == edit.Node && slot.Field == edit.Field })
		if index < 0 {
			return false
		}
		slot := original.Slots[index]
		value := edit.Value
		if restoring {
			value = slot.Value
		}
		widget := uniqueElementorElement(document, func(node *html.Node) bool { return releaseAttr(node, "data-id") == edit.Node })
		if widget == nil {
			return false
		}
		if slot.Format == "direction" {
			if css == "" {
				css = c.elementorPublicCSS(ctx, page, resp.Request.URL, id)
			}
			var direction string
			if json.Unmarshal(value, &direction) != nil || !elementorPublicDirection(css, id, slot.Node, direction) {
				return false
			}
		} else if !elementorPublicValue(resp.Request.URL, widget, slot, value) {
			return false
		}
	}
	return true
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

func (c Connector) elementorPublicCSS(ctx context.Context, page *html.Node, base *url.URL, id string) string {
	// Only the exact native document stylesheet can certify its CSS direction.
	node := uniqueElementorElement(page, func(node *html.Node) bool {
		return node.Data == "link" && releaseAttr(node, "id") == "elementor-post-"+id+"-css" && releaseAttr(node, "rel") == "stylesheet"
	})
	if node == nil {
		return ""
	}
	asset, err := base.Parse(releaseAttr(node, "href"))
	if err != nil || !strings.HasSuffix(asset.Path, "/elementor/css/post-"+id+".css") {
		return ""
	}
	asset.RawQuery, asset.ForceQuery = "", false
	res, css, err := c.publicGet(ctx, asset.String())
	if err != nil || res.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(res.Header.Get("Content-Type")), "text/css") {
		return ""
	}
	return string(css)
}

func elementorPublicDirection(css, id, node, direction string) bool {
	selector := regexp.QuoteMeta(".elementor-" + id + " .elementor-element.elementor-element-" + node)
	property := regexp.QuoteMeta(direction)
	style := regexp.MustCompile(selector + `\s*\{[^{}]*--flex-direction\s*:\s*` + property + `\s*[;}]`)
	return style.MatchString(css)
}
