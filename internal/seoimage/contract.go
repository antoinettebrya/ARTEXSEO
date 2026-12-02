package seoimage

import (
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	PlanVersion  = "SEOImages@1"
	BodyVersion  = "SEOArticleBody@2"
	MaxPlanItems = 8
)

var (
	ErrContract = errors.New("invalid image or article body contract")
	stableID    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
)

type PlanItem struct {
	ID          string `json:"id"`
	Purpose     string `json:"purpose"`
	AspectRatio string `json:"aspect_ratio"`
	Usage       string `json:"usage"`
	Alt         string `json:"alt"`
	After       string `json:"after"`
	Featured    bool   `json:"featured"`
	Required    bool   `json:"required"`
}

// Attachment reuses the site's own WordPress object and the public URL
// verified by media readback. One object can fill both a body slot and the
// single featured image position.
type Attachment struct {
	ID  int64  `json:"id"`
	URL string `json:"url"`
}

type Body struct {
	Contract string `json:"contract"`
	Nodes    []Node `json:"nodes"`
}

type Node struct {
	ID      string     `json:"id"`
	Kind    string     `json:"kind"`
	Level   int        `json:"level,omitempty"`
	Inlines []Inline   `json:"inlines,omitempty"`
	Ordered bool       `json:"ordered,omitempty"`
	Items   [][]Inline `json:"items,omitempty"`
}

type Inline struct {
	Text     string `json:"text"`
	Href     string `json:"href,omitempty"`
	Emphasis string `json:"emphasis,omitempty"`
}

// ProtectedBlock is an editorial excerpt. It carries no location or mutation
// authority and is never passed to the body renderer.
type ProtectedBlock struct {
	Kind    string `json:"kind"`
	Text    string `json:"text,omitempty"`
	Alt     string `json:"alt,omitempty"`
	Caption string `json:"caption,omitempty"`
}

func editorialText(value string, limit int) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit && !strings.ContainsFunc(value, unicode.IsControl)
}

func approvedLink(href string, paths []string) bool {
	return strings.HasPrefix(href, "/") && !strings.HasPrefix(href, "//") && len(href) <= 256 &&
		(href == "/" || path.Clean(href) == strings.TrimSuffix(href, "/")) &&
		!strings.ContainsAny(href, "?#%\\") && !strings.ContainsFunc(href, unicode.IsSpace) &&
		editorialText(href, 256) && slices.Contains(paths, href)
}

func validRun(parts []Inline, paths []string) bool {
	if len(parts) == 0 || len(parts) > 24 {
		return false
	}
	var text strings.Builder
	for _, part := range parts {
		if part.Text == "" || !editorialText(part.Text, 1400) ||
			part.Emphasis != "" && part.Emphasis != "strong" && part.Emphasis != "em" ||
			part.Href != "" && (!approvedLink(part.Href, paths) || strings.TrimSpace(part.Text) == "") {
			return false
		}
		text.WriteString(part.Text)
	}
	return strings.TrimSpace(text.String()) != "" && utf8.RuneCountInString(text.String()) <= 1400
}

func ValidateBody(body Body, allowedPaths []string) error {
	if body.Contract != BodyVersion || len(body.Nodes) == 0 || len(body.Nodes) > 128 {
		return ErrContract
	}
	seen := make(map[string]bool, len(body.Nodes))
	for _, node := range body.Nodes {
		if !stableID.MatchString(node.ID) || seen[node.ID] {
			return ErrContract
		}
		seen[node.ID] = true
		switch node.Kind {
		case "paragraph", "heading":
			if len(node.Items) != 0 || node.Ordered || !validRun(node.Inlines, allowedPaths) {
				return ErrContract
			}
			if (node.Kind == "paragraph" && node.Level != 0) || (node.Kind == "heading" && node.Level != 2 && node.Level != 3) {
				return ErrContract
			}
		case "list":
			if node.Level != 0 || len(node.Inlines) != 0 || len(node.Items) == 0 || len(node.Items) > 12 {
				return ErrContract
			}
			for _, item := range node.Items {
				if !validRun(item, allowedPaths) {
					return ErrContract
				}
			}
		default:
			return ErrContract
		}
	}
	return nil
}

// FixedSpine allows image placement on old editable slots while preserving
// their paragraph/heading grammar and retaining all original protected blocks.
func FixedSpine(body Body) bool {
	if ValidateBody(body, nil) != nil {
		return false
	}
	for _, node := range body.Nodes {
		if node.Kind == "list" {
			return false
		}
		for _, part := range node.Inlines {
			if part.Emphasis != "" {
				return false
			}
		}
	}
	return true
}

func ValidatePlan(items []PlanItem, body Body, count, maxFeatured int) error {
	if count < 0 || count > MaxPlanItems || len(items) != count || maxFeatured < 0 || maxFeatured > 1 {
		return ErrContract
	}
	slots := make(map[string]bool, len(body.Nodes))
	for _, node := range body.Nodes {
		slots[node.ID] = true
	}
	seen := make(map[string]bool, len(items))
	featured := 0
	for _, item := range items {
		_, _, validRatio := aspectRatio(item.AspectRatio)
		if !stableID.MatchString(item.ID) || seen[item.ID] || strings.TrimSpace(item.Purpose) == "" ||
			!editorialText(item.Purpose, 280) || !editorialText(item.Alt, 125) ||
			!validRatio {
			return ErrContract
		}
		if (item.Usage == "informative" && strings.TrimSpace(item.Alt) == "") ||
			(item.Usage == "decorative" && item.Alt != "") ||
			(item.Usage != "informative" && item.Usage != "decorative") {
			return ErrContract
		}
		if item.After == "" && !item.Featured || item.After != "" && !slots[item.After] {
			return ErrContract
		}
		seen[item.ID] = true
		if item.Featured {
			featured++
		}
	}
	if featured > maxFeatured {
		return ErrContract
	}
	return nil
}

func aspectRatio(ratio string) (int, int, bool) {
	switch ratio {
	case "flexible":
		return 0, 0, true
	case "1:1":
		return 1, 1, true
	case "4:3":
		return 4, 3, true
	case "3:2":
		return 3, 2, true
	case "16:9":
		return 16, 9, true
	case "9:16":
		return 9, 16, true
	default:
		return 0, 0, false
	}
}
