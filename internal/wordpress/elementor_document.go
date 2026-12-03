package wordpress

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	ElementorDocumentContract = "ElementorDocument@1"
	ElementorEditContract     = "ElementorEdits@1"
	ElementorVerifiedVersion  = "4.4.2"
)

var (
	elementorNode = regexp.MustCompile("^[a-f0-9]{5,16}$")
	elementorPath = regexp.MustCompile("^/(?:[a-z0-9][a-z0-9_-]*/)*[a-z0-9_-]*$")
)

type ElementorDocument struct {
	Contract     string          `json:"contract_version"`
	Engine       string          `json:"engine_version"`
	DocumentType string          `json:"document_type"`
	ObjectID     int64           `json:"object_id"`
	ObjectType   string          `json:"object_type"`
	AuthorID     int64           `json:"author_id"`
	URL          string          `json:"url"`
	SourceHash   string          `json:"source_hash"`
	Slots        []ElementorSlot `json:"slots"`
}

type ElementorSlot struct {
	Node   string          `json:"node_id"`
	Kind   string          `json:"kind"`
	Field  string          `json:"field"`
	Format string          `json:"format"`
	Value  json.RawMessage `json:"value"`
}

type ElementorEdits struct {
	Contract   string          `json:"contract_version"`
	SourceHash string          `json:"source_hash"`
	Changes    []ElementorEdit `json:"changes"`
}

type ElementorEdit struct {
	Node  string          `json:"node_id"`
	Field string          `json:"field"`
	Value json.RawMessage `json:"value"`
}

type ElementorDeploymentTarget struct {
	ObjectID     int64  `json:"object_id"`
	ObjectType   string `json:"object_type"`
	DocumentType string `json:"document_type"`
	Path         string `json:"path"`
}

type ElementorDeploymentPatch struct {
	ElementorDeploymentTarget
	Edits                 ElementorEdits `json:"edits"`
	ApprovedAttachmentIDs []int64        `json:"approved_attachment_ids"`
}

func (p ElementorDeploymentPatch) ValidFor(d ElementorDocument, origin string) bool {
	return d.Valid(origin) && p.ObjectID == d.ObjectID && p.ObjectType == d.ObjectType &&
		p.DocumentType == d.DocumentType && d.URL == origin+p.Path && p.ApprovedAttachmentIDs != nil &&
		len(p.ApprovedAttachmentIDs) <= 24 && d.AllowsEdits(p.Edits, p.ApprovedAttachmentIDs)
}

func (d ElementorDocument) Valid(origin string) bool {
	u, err := url.Parse(d.URL)
	if err != nil || u.Scheme != "https" || u.Scheme+"://"+u.Host != origin ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		!elementorPath.MatchString(u.Path) || !ValidHash(d.SourceHash) || d.Contract != ElementorDocumentContract ||
		d.Engine != ElementorVerifiedVersion || d.ObjectID < 1 || d.AuthorID < 1 ||
		d.ObjectType != "post" && d.ObjectType != "page" || d.DocumentType != "wp-"+d.ObjectType ||
		d.Slots == nil || len(d.Slots) > 256 {
		return false
	}
	seen := make(map[string]bool, len(d.Slots))
	for _, slot := range d.Slots {
		key := slot.Node + ":" + slot.Field
		if !elementorNode.MatchString(slot.Node) || seen[key] || !slot.valid() {
			return false
		}
		seen[key] = true
	}
	return true
}

func (s ElementorSlot) valid() bool {
	switch {
	case s.Kind == "container" && s.Field == "flex_direction":
		return s.Format == "direction"
	case s.Kind == "heading" && s.Field == "title", s.Kind == "button" && s.Field == "text",
		s.Kind == "image" && s.Field == "caption":
		return s.Format == "plain"
	case s.Kind == "text-editor" && s.Field == "editor":
		return s.Format == "rich"
	case s.Kind == "button" && s.Field == "link":
		return s.Format == "link"
	case s.Kind == "image" && s.Field == "image":
		return s.Format == "media"
	default:
		return false
	}
}

// Validate the locally approved slot and attachment set. The signed Bridge
// preview further checks safe markup and hashes the full native document.
func (d ElementorDocument) AllowsEdits(p ElementorEdits, approvedAttachments []int64) bool {
	if p.Contract != ElementorEditContract || p.SourceHash != d.SourceHash || !ValidHash(p.SourceHash) ||
		len(p.Changes) < 1 || len(p.Changes) > 24 {
		return false
	}
	slots := make(map[string]ElementorSlot, len(d.Slots))
	for _, s := range d.Slots {
		slots[s.Node+":"+s.Field] = s
	}
	seen := make(map[string]bool, len(p.Changes))
	for _, change := range p.Changes {
		key := change.Node + ":" + change.Field
		s, ok := slots[key]
		if !ok || seen[key] || !s.valid() || bytes.Equal(s.Value, change.Value) {
			return false
		}
		seen[key] = true
		if s.Format == "media" {
			var asset int64
			if json.Unmarshal(change.Value, &asset) != nil || asset < 1 || !slices.Contains(approvedAttachments, asset) {
				return false
			}
			continue
		}
		var value string
		if json.Unmarshal(change.Value, &value) != nil || value == "" || value != strings.TrimSpace(value) || len(value) > 3000 ||
			strings.ContainsFunc(value, func(r rune) bool { return r != '\n' && r != '\t' && unicode.IsControl(r) }) ||
			strings.ContainsAny(value, "[]") {
			return false
		}
		switch s.Format {
		case "plain":
			if strings.ContainsAny(value, "<>") {
				return false
			}
		case "direction":
			if !slices.Contains([]string{"row", "column", "row-reverse", "column-reverse"}, value) {
				return false
			}
		case "link":
			if len(value) > 256 || !elementorPath.MatchString(value) {
				return false
			}
		}
	}
	return true
}
