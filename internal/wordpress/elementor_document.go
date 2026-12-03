package wordpress

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

const (
	ElementorDocumentContract = "ElementorDocument@1"
	ElementorEditContract     = "ElementorEdits@1"
	ElementorPlanContract     = "ElementorDeploymentPlan@1"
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

// ElementorRestorePatch selects the original object. The Bridge derives the
// inverse edits from the authenticated parent receipt kept on that installation.
type ElementorRestorePatch struct {
	ElementorDeploymentTarget
}

func BuildElementorRestoreCommand(apply TemplateDeployment, receipt TemplateDeploymentReceipt,
	target ElementorDeploymentTarget, id string, deadline time.Time) (TemplateDeployment, error) {
	var original ElementorDeploymentPatch
	var observed ElementorDeploymentTarget
	if apply.Adapter != TemplateElementorAdapter || apply.Parent != "" || !receipt.Matches(apply) ||
		receipt.BeforeState != apply.BaseVersion || receipt.AfterVersion != apply.TargetVersion ||
		!ValidID(id) || id == apply.OperationID || deadline.IsZero() ||
		target.ObjectID < 1 || (target.ObjectType != "post" && target.ObjectType != "page") ||
		target.DocumentType != "wp-"+target.ObjectType || !elementorPath.MatchString(target.Path) ||
		len(apply.Evidence.AffectedRoutes) != 1 || apply.Evidence.AffectedRoutes[0] != target.Path ||
		json.Unmarshal([]byte(apply.Patch), &original) != nil || original.ElementorDeploymentTarget != target ||
		json.Unmarshal(receipt.Target, &observed) != nil || observed != target {
		return TemplateDeployment{}, ErrIdentity
	}
	patch, err := json.Marshal(ElementorRestorePatch{ElementorDeploymentTarget: target})
	if err != nil {
		return TemplateDeployment{}, err
	}
	restore := apply
	restore.OperationID, restore.Parent, restore.Deadline = id, apply.OperationID, deadline
	restore.BaseVersion, restore.TargetVersion = receipt.AfterVersion, receipt.BeforeState
	restore.Patch, restore.PatchHash = string(patch), Hash(patch)
	return restore, nil
}

type ElementorDeploymentPlan struct {
	ElementorDeploymentTarget
	Contract   string `json:"contract_version"`
	SourceHash string `json:"source_hash"`
	TargetHash string `json:"target_hash"`
	PatchHash  string `json:"patch_sha256"`
	Patch      string `json:"-"`
}

type signedElementorDocument struct {
	Payload string `json:"payload"`
	Proof   string `json:"proof"`
}

func (c Connector) allowsElementorTarget(id ReleaseIdentity, target ElementorDeploymentTarget) bool {
	return id.Site == c.site && id.Origin == c.origin && ValidID(id.Remote) && ValidHash(id.Revision) &&
		slices.Contains(id.TemplateAdapters, TemplateElementorAdapter) && target.ObjectID > 0 &&
		target.DocumentType == "wp-"+target.ObjectType && elementorPath.MatchString(target.Path) &&
		id.AllowsManagedUpdate(target.ObjectType, target.Path, false, true)
}

// ReadElementorDocument projects the native, scoped source for a published
// document. Public library dependencies remain in the discovery evidence.
func (c Connector) ReadElementorDocument(ctx context.Context, id ReleaseIdentity, target ElementorDeploymentTarget) (ElementorDocument, error) {
	var doc ElementorDocument
	if !c.allowsElementorTarget(id, target) {
		return doc, ErrInvalid
	}
	object := strconv.FormatInt(target.ObjectID, 10)
	nonce := uuid.NewString()
	until := strconv.FormatInt(time.Now().Add(8*time.Second).UnixMilli(), 10)
	query := url.Values{"challenge": {nonce}, "expires_ms": {until}, "kind": {target.ObjectType}, "path": {target.Path},
		"proof": {signature(c.key, TemplateDeploymentContract, "elementor-read", nonce, until, id.Site, id.Remote, id.Revision,
			target.ObjectType, object, target.Path)}}
	var response signedElementorDocument
	if _, err := c.request(ctx, http.MethodGet, "/artexseo/v3/template-deployments/elementor/"+object, query, nil, &response); err != nil {
		return doc, err
	}
	expected := signature(c.key, TemplateDeploymentContract, "elementor-document", nonce, id.Site, id.Remote, id.Revision, Hash([]byte(response.Payload)))
	if !hmac.Equal([]byte(expected), []byte(response.Proof)) || json.Unmarshal([]byte(response.Payload), &doc) != nil ||
		!doc.Valid(c.origin) || doc.ObjectID != target.ObjectID || doc.ObjectType != target.ObjectType ||
		doc.DocumentType != target.DocumentType || !c.MatchesPath(doc.URL, target.Path) {
		return ElementorDocument{}, ErrIdentity
	}
	return doc, nil
}

// PlanElementorDeployment derives the native after digest without saving the
// document. Patch carries the exact bytes bound to the returned PatchHash.
func (c Connector) PlanElementorDeployment(ctx context.Context, id ReleaseIdentity, source ElementorDocument,
	patch ElementorDeploymentPatch) (ElementorDeploymentPlan, error) {
	var plan ElementorDeploymentPlan
	if !c.allowsElementorTarget(id, patch.ElementorDeploymentTarget) || !patch.ValidFor(source, c.origin) {
		return plan, ErrInvalid
	}
	raw, err := json.Marshal(patch)
	if err != nil || len(raw) > 512<<10 {
		return plan, ErrInvalid
	}
	nonce := uuid.NewString()
	until := strconv.FormatInt(time.Now().Add(8*time.Second).UnixMilli(), 10)
	object := strconv.FormatInt(patch.ObjectID, 10)
	digest := Hash(raw)
	packet, err := json.Marshal(struct {
		Nonce string `json:"challenge"`
		Until string `json:"expires_ms"`
		Proof string `json:"proof"`
		Patch string `json:"patch"`
	}{nonce, until, signature(c.key, TemplateDeploymentContract, "elementor-preflight", nonce, until,
		id.Site, id.Remote, id.Revision, object, digest), string(raw)})
	if err != nil {
		return plan, ErrInvalid
	}
	var response signedElementorDocument
	if _, err := c.request(ctx, http.MethodPost, "/artexseo/v3/template-deployments/elementor/"+object+"/preflight",
		nil, packet, &response); err != nil {
		return plan, err
	}
	expected := signature(c.key, TemplateDeploymentContract, "elementor-plan", nonce, id.Site, id.Remote, id.Revision, Hash([]byte(response.Payload)))
	if !hmac.Equal([]byte(expected), []byte(response.Proof)) || json.Unmarshal([]byte(response.Payload), &plan) != nil ||
		plan.Contract != ElementorPlanContract || plan.ElementorDeploymentTarget != patch.ElementorDeploymentTarget ||
		plan.SourceHash != source.SourceHash || plan.PatchHash != digest || !ValidHash(plan.TargetHash) || plan.TargetHash == plan.SourceHash {
		return ElementorDeploymentPlan{}, ErrIdentity
	}
	plan.Patch = string(raw)
	return plan, nil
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

// MatchesSourceSnapshot compares the archived projection after a JSONB round
// trip without changing its original file bytes or the signed native hash.
func (d ElementorDocument) MatchesSourceSnapshot(origin string, raw []byte) bool {
	var archived ElementorDocument
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&archived) != nil || dec.Decode(new(json.RawMessage)) != io.EOF ||
		!d.Valid(origin) || !archived.Valid(origin) || len(d.Slots) != len(archived.Slots) {
		return false
	}
	for i, slot := range d.Slots {
		previous := archived.Slots[i]
		if slot.Node != previous.Node || slot.Kind != previous.Kind || slot.Field != previous.Field || slot.Format != previous.Format {
			return false
		}
		if slot.Format == "media" {
			var current, before *int64
			if json.Unmarshal(slot.Value, &current) != nil || json.Unmarshal(previous.Value, &before) != nil ||
				current == nil || before == nil || *current != *before {
				return false
			}
			continue
		}
		var current, before *string
		if json.Unmarshal(slot.Value, &current) != nil || json.Unmarshal(previous.Value, &before) != nil ||
			current == nil || before == nil || *current != *before {
			return false
		}
	}
	return d.Contract == archived.Contract && d.Engine == archived.Engine && d.DocumentType == archived.DocumentType &&
		d.ObjectID == archived.ObjectID && d.ObjectType == archived.ObjectType && d.AuthorID == archived.AuthorID &&
		d.URL == archived.URL && d.SourceHash == archived.SourceHash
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
