package server

import (
	"fmt"
	"html"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/Autumn-27/artex/internal/wordpress"
	webhtml "golang.org/x/net/html"
)

const wpReleaseBodyMaxBytes = 120000

var wpEscapeShortcode = strings.NewReplacer("[", "&#91;", "]", "&#93;")

func wpImageBodyText(text string) string {
	return wpEscapeShortcode.Replace(html.EscapeString(text))
}

// The old fields continue to feed the editorial history and summary. They
// must agree with the new body text when both are present in a draft.
func wpValidateBodySpine(d db.SEOArticleDraft) bool {
	if d.Body == nil {
		return false
	}
	spine := make([]wpDraftBlock, 0, len(d.Body.Nodes))
	for _, node := range d.Body.Nodes {
		if node.Kind == "list" {
			continue
		}
		var text strings.Builder
		for _, part := range node.Inlines {
			text.WriteString(part.Text)
		}
		spine = append(spine, wpDraftBlock{Kind: node.Kind, Level: node.Level, Text: text.String()})
	}
	return slices.EqualFunc(wpReleaseDraftBlocks(d), spine, func(a, b wpDraftBlock) bool {
		return a.Kind == b.Kind && a.Level == b.Level && a.Text == b.Text
	})
}

func wpImageBodyInline(run []seoimage.Inline) string {
	var out strings.Builder
	for _, part := range run {
		text := wpImageBodyText(part.Text)
		if part.Emphasis != "" {
			text = "<" + part.Emphasis + ">" + text + "</" + part.Emphasis + ">"
		}
		if part.Href != "" {
			text = `<a href="` + wpImageBodyText(part.Href) + `">` + text + "</a>"
		}
		out.WriteString(text)
	}
	return out.String()
}

func wpImageBodyNode(node seoimage.Node) string {
	switch node.Kind {
	case "paragraph":
		return "<!-- wp:paragraph -->\n<p>" + wpImageBodyInline(node.Inlines) + "</p>\n<!-- /wp:paragraph -->"
	case "heading":
		level := strconv.Itoa(node.Level)
		options := ""
		if node.Level == 3 {
			options = ` {"level":3}`
		}
		return "<!-- wp:heading" + options + " -->\n<h" + level + ` class="wp-block-heading">` +
			wpImageBodyInline(node.Inlines) + "</h" + level + ">\n<!-- /wp:heading -->"
	default: // ValidateBody has admitted a simple list.
		tag, options := "ul", ""
		if node.Ordered {
			tag, options = "ol", ` {"ordered":true}`
		}
		items := make([]string, 0, len(node.Items))
		for _, item := range node.Items {
			items = append(items, "<!-- wp:list-item -->\n<li>"+wpImageBodyInline(item)+"</li>\n<!-- /wp:list-item -->")
		}
		return "<!-- wp:list" + options + " -->\n<" + tag + ` class="wp-block-list">` + "\n" +
			strings.Join(items, "\n") + "\n</" + tag + ">\n<!-- /wp:list -->"
	}
}

func wpSameOriginAsset(value, origin string) bool {
	if len(value) > 2048 || strings.ContainsAny(value, "%\\") || strings.ContainsFunc(value, unicode.IsSpace) {
		return false
	}
	u, err := url.Parse(value)
	if err != nil || u.User != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.Opaque != "" || !strings.HasPrefix(u.Path, "/") ||
		path.Clean(u.Path) != u.Path || path.Ext(u.Path) != ".webp" {
		return false
	}
	return u.Scheme+"://"+u.Host == origin && u.String() == value
}

func wpImageBodyAttachments(plan []seoimage.PlanItem, attachments map[string]seoimage.Attachment,
	origin string) (map[string][]string, int64, error) {
	slots := make(map[string][]string, len(plan))
	seen := make(map[int64]bool, len(attachments))
	var featured int64
	for _, item := range plan {
		ref, ok := attachments[item.ID]
		if !ok && !item.Required {
			continue
		}
		if !ok || ref.ID < 1 || seen[ref.ID] || !wpSameOriginAsset(ref.URL, origin) {
			return nil, 0, wordpress.ErrConflict
		}
		seen[ref.ID] = true
		if item.After != "" {
			id := strconv.FormatInt(ref.ID, 10)
			markup := fmt.Sprintf("<!-- wp:image {\"id\":%s,\"sizeSlug\":\"full\"} -->\n", id) +
				`<figure class="wp-block-image size-full"><img src="` + wpImageBodyText(ref.URL) +
				`" alt="` + wpImageBodyText(item.Alt) + `" class="wp-image-` + id + `"/></figure>` + "\n<!-- /wp:image -->"
			slots[item.After] = append(slots[item.After], markup)
		}
		if item.Featured {
			featured = ref.ID
		}
	}
	if len(seen) != len(attachments) {
		return nil, 0, wordpress.ErrConflict
	}
	return slots, featured, nil
}

func wpCompileImageBody(body seoimage.Body, plan []seoimage.PlanItem, attachments map[string]seoimage.Attachment,
	origin string, paths []string) (string, int64, error) {
	if seoimage.ValidateBody(body, paths) != nil || seoimage.ValidatePlan(plan, body, len(plan), 1) != nil {
		return "", 0, wordpress.ErrUnsupported
	}
	slots, featured, err := wpImageBodyAttachments(plan, attachments, origin)
	if err != nil {
		return "", 0, err
	}
	blocks := make([]string, 0, len(body.Nodes)+len(plan))
	for _, node := range body.Nodes {
		blocks = append(blocks, wpImageBodyNode(node))
		blocks = append(blocks, slots[node.ID]...)
	}
	result := strings.Join(blocks, "\n\n")
	if len(result) > wpReleaseBodyMaxBytes {
		return "", 0, wordpress.ErrUnsupported
	}
	return result, featured, nil
}

func wpCompileFixedImageBody(original *db.SEOOriginalContent, fields wordpress.ReleaseFields,
	body seoimage.Body, plan []seoimage.PlanItem, attachments map[string]seoimage.Attachment,
	origin string, paths []string) (string, int64, error) {
	if !seoimage.FixedSpine(body) || seoimage.ValidatePlan(plan, body, len(plan), 1) != nil {
		return "", 0, wordpress.ErrUnsupported
	}
	plain, _, err := wpCompileImageBody(body, nil, nil, origin, paths)
	if err != nil {
		return "", 0, err
	}
	updated, err := wpPreserveReleaseBody(original, fields, plain)
	if err != nil {
		return "", 0, err
	}
	slots, featured, err := wpImageBodyAttachments(plan, attachments, origin)
	if err != nil {
		return "", 0, err
	}
	layout, err := wpReleaseBodySlots(updated)
	if err != nil || len(layout.slots) != len(body.Nodes) {
		return "", 0, wordpress.ErrConflict
	}
	var out strings.Builder
	end := 0
	for i, slot := range layout.slots {
		out.WriteString(updated[end:slot.end])
		for _, image := range slots[body.Nodes[i].ID] {
			out.WriteString("\n\n")
			out.WriteString(image)
		}
		end = slot.end
	}
	out.WriteString(updated[end:])
	if out.Len() > wpReleaseBodyMaxBytes {
		return "", 0, wordpress.ErrUnsupported
	}
	return out.String(), featured, nil
}

// Protected context is a bounded plain-text excerpt for a reviewer. The
// publisher still authorizes retained ranges by original source bytes.
func wpProtectedImageContext(raw string) []seoimage.ProtectedBlock {
	const maxExcerpts = 16
	spans, err := wpBlockSpans(raw)
	if err != nil {
		return nil
	}
	var blocks []seoimage.ProtectedBlock
	for _, span := range spans {
		if span.kind != "list" && span.kind != "image" {
			continue
		}
		doc, err := webhtml.Parse(strings.NewReader(span.inner))
		if err != nil {
			continue
		}
		if span.kind == "image" {
			item := seoimage.ProtectedBlock{Kind: "image"}
			for node := range doc.Descendants() {
				if node.Type != webhtml.ElementNode {
					continue
				}
				if node.Data == "img" {
					for _, attr := range node.Attr {
						if attr.Key == "alt" {
							item.Alt = wpProtectedImageExcerpt(attr.Val, 125)
						}
					}
				}
				if node.Data == "figcaption" {
					item.Caption = wpProtectedNodeExcerpt(node, false)
				}
			}
			blocks = append(blocks, item)
		} else {
			for node := range doc.Descendants() {
				if node.Type == webhtml.ElementNode && node.Data == "li" {
					blocks = append(blocks, seoimage.ProtectedBlock{Kind: "list_item", Text: wpProtectedNodeExcerpt(node, true)})
					if len(blocks) >= maxExcerpts {
						break
					}
				}
			}
		}
		if len(blocks) >= maxExcerpts {
			break
		}
	}
	return blocks
}

func wpProtectedNodeExcerpt(root *webhtml.Node, excludeLists bool) string {
	var text strings.Builder
	var walk func(*webhtml.Node)
	walk = func(node *webhtml.Node) {
		if node.Type == webhtml.ElementNode && (node.Data == "script" || node.Data == "style" ||
			excludeLists && (node.Data == "ol" || node.Data == "ul")) {
			return
		}
		if node.Type == webhtml.TextNode {
			text.WriteString(node.Data)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
	return wpProtectedImageExcerpt(text.String(), 200)
}

func wpProtectedImageExcerpt(raw string, limit int) string {
	text := strings.Join(strings.FieldsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	runes := []rune(text)
	return string(runes[:min(len(runes), limit)])
}
