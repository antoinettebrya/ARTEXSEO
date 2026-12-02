package server

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
)

type seoImageEditorialContext struct {
	Language   string `json:"language"`
	Title      string `json:"title"`
	H1         string `json:"h1,omitempty"`
	Heading    string `json:"heading,omitempty"`
	Subheading string `json:"subheading,omitempty"`
	Anchor     string `json:"anchor,omitempty"`
	AnchorKind string `json:"anchor_kind,omitempty"`
	Target     string `json:"target,omitempty"`
	Previous   string `json:"previous,omitempty"`
	Next       string `json:"next,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Lead       string `json:"lead,omitempty"`
}

// seoImageContext projects one approved location from the frozen article.
// Picking the location before truncating keeps late sections as usable as the opening.
func seoImageContext(draft db.SEOArticleDraft, plan seoimage.PlanItem, language string) (string, error) {
	if draft.Body == nil || draft.Body.Contract != seoimage.BodyVersion || len(draft.Body.Nodes) == 0 || language == "" {
		return "", seoimage.ErrContract
	}
	nodes := draft.Body.Nodes
	data := seoImageEditorialContext{
		Language: language,
		Title:    seoImageContextExcerpt(draft.Title, 120),
		H1:       seoImageContextExcerpt(draft.H1, 120),
	}
	if data.H1 == data.Title {
		data.H1 = ""
	}
	if plan.After == "" {
		if !plan.Featured {
			return "", seoimage.ErrContract
		}
		data.Summary = seoImageContextExcerpt(draft.Description, 180)
		if lead := slices.IndexFunc(nodes, func(node seoimage.Node) bool { return node.Kind != "heading" }); lead >= 0 {
			data.Lead = seoImageNodeText(nodes[lead], 400)
		}
	} else {
		index := slices.IndexFunc(nodes, func(node seoimage.Node) bool { return node.ID == plan.After })
		if index < 0 {
			return "", seoimage.ErrContract
		}
		node := nodes[index]
		data.Anchor, data.AnchorKind = node.ID, node.Kind
		data.Target = seoImageNodeText(node, 1400)
		if data.Target == "" {
			return "", seoimage.ErrContract
		}
		for _, heading := range nodes[:index+1] {
			if heading.Kind != "heading" {
				continue
			}
			if heading.Level == 2 {
				data.Heading, data.Subheading = seoImageNodeText(heading, 120), ""
			} else {
				data.Subheading = seoImageNodeText(heading, 120)
			}
		}
		// An adjacent heading starts a different section. If the anchor is a
		// heading itself, only the content that follows it belongs to its section.
		if index > 0 && node.Kind != "heading" && nodes[index-1].Kind != "heading" {
			data.Previous = seoImageNodeText(nodes[index-1], 220)
		}
		if index+1 < len(nodes) && nodes[index+1].Kind != "heading" {
			data.Next = seoImageNodeText(nodes[index+1], 220)
		}
	}
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(data); err != nil {
		return "", err
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

func seoImageNodeText(node seoimage.Node, limit int) string {
	plain := func(parts []seoimage.Inline) string {
		var out strings.Builder
		for _, part := range parts {
			out.WriteString(part.Text)
		}
		return out.String()
	}
	if len(node.Items) == 0 {
		return seoImageContextExcerpt(plain(node.Inlines), limit)
	}
	const separator = "；"
	items := make([]string, 0, len(node.Items))
	perItem := (limit - len(node.Items) + 1) / len(node.Items)
	for _, item := range node.Items {
		items = append(items, seoImageContextExcerpt(plain(item), perItem))
	}
	return strings.Join(items, separator)
}

func seoImageContextExcerpt(value string, limit int) string {
	runes := []rune(strings.Join(strings.Fields(value), " "))
	return string(runes[:min(len(runes), limit)])
}
