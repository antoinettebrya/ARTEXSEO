package wordpress

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	PublishContract      = "WordPressPublish@1"
	DraftContract        = "WordPressDraft@1"
	ReleaseGrant         = "AutonomousRelease@1"
	DraftPermit          = "AutonomousDraftPermit@1"
	StageDraft           = "create_reviewed_draft"
	PublishDraft         = "publish_owned_draft"
	UpdateReleased       = "update_published_post"
	RestoreRelease       = "restore_release_update"
	BodyContract         = "WordPressBody@1"
	MediaBodyContract    = "WordPressBody@2"
	MediaPublishContract = "WordPressPublish@2"
	MediaDraftContract   = "WordPressDraft@2"
)

var releasePathPattern = regexp.MustCompile(`^/[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?(?:/[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?)*/?$`)

func ValidReleasePath(path string) bool {
	return len(path) <= 161 && releasePathPattern.MatchString(path)
}

type ReleaseIdentity struct {
	SEOContract             string              `json:"seo_metadata_contract,omitempty"`
	SEOState                string              `json:"seo_metadata_state,omitempty"`
	SEOAdapter              string              `json:"seo_metadata_adapter,omitempty"`
	SEOVersion              string              `json:"seo_metadata_capability_version,omitempty"`
	SEOFields               []string            `json:"seo_metadata_fields,omitempty"`
	SEOReason               string              `json:"seo_metadata_reason,omitempty"`
	SEOOutputOwner          string              `json:"seo_metadata_output_owner,omitempty"`
	Site                    string              `json:"site_id"`
	Origin                  string              `json:"origin"`
	Remote                  string              `json:"remote_site_identity"`
	User                    int64               `json:"user_id"`
	Revision                string              `json:"capability_version"`
	Actions                 []string            `json:"actions"`
	Body                    string              `json:"body_contract,omitempty"`
	Media                   string              `json:"media_contract,omitempty"`
	Permalink               string              `json:"create_permalink,omitempty"`
	CreateRules             []CreateRule        `json:"create_rules,omitempty"`
	Inventory               string              `json:"inventory_contract,omitempty"`
	ManagedUpdate           string              `json:"managed_update_contract,omitempty"`
	ManagedBodyRepair       string              `json:"managed_body_repair_contract,omitempty"`
	ManagedRules            []ManagedUpdateRule `json:"managed_update_rules,omitempty"`
	TemplateDiscovery       string              `json:"template_discovery_contract,omitempty"`
	TemplateRevision        string              `json:"template_capability_version,omitempty"`
	TemplateAdapters        []string            `json:"template_deployment_adapters,omitempty"`
	TemplateDeployRevision  string              `json:"template_deployment_capability_version,omitempty"`
	TemplateBatchEvidence   string              `json:"template_batch_evidence_contract,omitempty"`
	TemplateBatchRouteLimit int                 `json:"template_batch_route_limit,omitempty"`
}

func (c Connector) GetReleaseIdentity(ctx context.Context, enrolled Identity) (ReleaseIdentity, error) {
	challenge := uuid.NewString()
	var proof struct {
		ReleaseIdentity
		Proof string `json:"proof"`
	}
	_, err := c.request(ctx, http.MethodGet, "/artexseo/v3/identity",
		url.Values{"challenge": {challenge}, "template_batch_evidence": {"1"}, "template_batch_capacity": {"2"}, "seo_metadata": {"1"}}, nil, &proof)
	if err != nil {
		return ReleaseIdentity{}, err
	}
	id := proof.ReleaseIdentity
	fields := []string{PublishContract, challenge, id.Site, id.Origin, id.Remote,
		strconv.FormatInt(id.User, 10), id.Revision, strings.Join(id.Actions, ",")}
	if id.Media != "" {
		fields = append(fields, id.Media)
	}
	createProof, ok := id.createRouteProof()
	if !ok {
		return ReleaseIdentity{}, ErrIdentity
	}
	fields = append(fields, createProof...)
	managedProof, ok := id.managedProof()
	if !ok {
		return ReleaseIdentity{}, ErrIdentity
	}
	fields = append(fields, managedProof...)
	templateProof, ok := id.templateProof()
	if !ok {
		return ReleaseIdentity{}, ErrIdentity
	}
	fields = append(fields, templateProof...)
	seoProof, ok := id.seoMetadataProof()
	if !ok {
		return ReleaseIdentity{}, ErrIdentity
	}
	fields = append(fields, seoProof...)
	expected := signature(c.key, fields...)
	if id.Site != c.site || id.Origin != c.origin || id.Remote != enrolled.RemoteID || id.User != enrolled.UserID ||
		!ValidHash(id.Revision) || !hmac.Equal([]byte(expected), []byte(proof.Proof)) {
		return ReleaseIdentity{}, ErrIdentity
	}
	return id, nil
}

type Grant struct {
	ID                 string     `json:"release_id"`
	Contract           string     `json:"contract_version"`
	Approval           string     `json:"approval_id"`
	ApprovalVersion    int        `json:"approval_version"`
	Site               string     `json:"site_id"`
	Task               string     `json:"task_id"`
	Admission          string     `json:"topic_admission_id,omitempty"`
	PageAdmission      string     `json:"page_update_admission_id,omitempty"`
	Proposal           string     `json:"proposal_id"`
	ProposalRevision   int        `json:"proposal_revision"`
	Policy             string     `json:"policy_id"`
	PolicyRevision     int        `json:"policy_revision"`
	ContentHash        string     `json:"content_hash"`
	SourceHash         string     `json:"source_hash"`
	QAHash             string     `json:"qa_hash"`
	Remote             string     `json:"remote_site_identity"`
	Connection         string     `json:"connection_id"`
	ConnectionRevision int        `json:"connection_revision"`
	Capability         string     `json:"capability_version"`
	ObjectType         string     `json:"remote_object_type"`
	ObjectID           int64      `json:"remote_object_id"`
	ObjectVersion      string     `json:"remote_object_revision"`
	Before             string     `json:"expected_before_hash"`
	After              string     `json:"expected_after_hash"`
	Action             string     `json:"allowed_action"`
	Key                string     `json:"idempotency_key"`
	Issued             time.Time  `json:"issued_at"`
	Expires            time.Time  `json:"expires_at"`
	Revoked            *time.Time `json:"revoked_at"`
}

type ReleaseFields struct {
	SEOAdapter        string  `json:"seo_adapter,omitempty"`
	SEOAdapterVersion string  `json:"seo_adapter_version,omitempty"`
	SEOTitle          *string `json:"seo_title,omitempty"`
	MetaDescription   *string `json:"meta_description,omitempty"`
	Title             string  `json:"title"`
	Content           string  `json:"content"`
	Status            string  `json:"status"`
	FeaturedMedia     *int64  `json:"featured_media,omitempty"`
}

func (f ReleaseFields) Hash() string {
	fields := map[string]string{"content": f.Content, "status": f.Status, "title": f.Title}
	if f.FeaturedMedia != nil {
		fields["featured_media"] = strconv.FormatInt(*f.FeaturedMedia, 10)
	}
	if f.HasSEO() {
		fields["seo_adapter"], fields["seo_adapter_version"] = f.SEOAdapter, f.SEOAdapterVersion
		if f.SEOTitle != nil {
			fields["seo_title"] = *f.SEOTitle
		}
		if f.MetaDescription != nil {
			fields["meta_description"] = *f.MetaDescription
		}
	}
	return FieldsHash(fields)
}

func (f ReleaseFields) Equal(other ReleaseFields) bool {
	return f.SEOAdapter == other.SEOAdapter && f.SEOAdapterVersion == other.SEOAdapterVersion &&
		sameSEOValue(f.SEOTitle, other.SEOTitle) && sameSEOValue(f.MetaDescription, other.MetaDescription) &&
		f.Title == other.Title && f.Content == other.Content && f.Status == other.Status &&
		(f.FeaturedMedia == nil && other.FeaturedMedia == nil ||
			f.FeaturedMedia != nil && other.FeaturedMedia != nil && *f.FeaturedMedia == *other.FeaturedMedia)
}

type ReleaseCommand struct {
	SEOOriginalHead *SEOHead      `json:"seo_original_head,omitempty"`
	Contract        string        `json:"contract_version"`
	Grant           Grant         `json:"grant"`
	Path            string        `json:"path"`
	Fields          ReleaseFields `json:"fields"`
	Parent          string        `json:"parent_operation_id,omitempty"`
	Body            *ReleaseBody  `json:"body,omitempty"`
	Media           *ReleaseMedia `json:"media,omitempty"`
}

func (c ReleaseCommand) Managed() bool {
	return c.Contract == ManagedPublishContract || c.Contract == SEOPublishContract && c.Grant.PageAdmission != ""
}

type ReleaseBody struct {
	Contract string `json:"contract_version"`
	Source   string `json:"source_content_sha256"`
}

type ReleaseMedia struct {
	Manifest   string   `json:"manifest_sha256"`
	Operations []string `json:"media_operation_ids"`
}

type ReleaseReceipt struct {
	SEOOriginalHead   *SEOHead `json:"seo_original_head,omitempty"`
	SEOAdapter        string   `json:"seo_metadata_adapter,omitempty"`
	SEOAdapterVersion string   `json:"seo_metadata_capability_version,omitempty"`
	Contract          string   `json:"contract_version"`
	ID                string   `json:"release_id"`
	PayloadHash       string   `json:"payload_hash"`
	Site              string   `json:"site_id"`
	Remote            string   `json:"remote_site_identity"`
	Action            string   `json:"allowed_action"`
	ObjectID          int64    `json:"remote_object_id"`
	RevisionID        int64    `json:"remote_revision_id"`
	Before            string   `json:"before_hash"`
	After             string   `json:"after_hash"`
	Version           string   `json:"remote_version"`
	Parent            string   `json:"parent_operation_id,omitempty"`
	PostProcessing    string   `json:"post_processing,omitempty"`
	Manifest          string   `json:"manifest_sha256,omitempty"`
	Admission         string   `json:"topic_admission_id,omitempty"`
	PageAdmission     string   `json:"page_update_admission_id,omitempty"`
	ObjectType        string   `json:"remote_object_type,omitempty"`
	Path              string   `json:"path,omitempty"`
}

func (r ReleaseReceipt) Matches(command ReleaseCommand, payload []byte) bool {
	g := command.Grant
	return r.ID == g.ID && r.Contract == command.Contract && r.PayloadHash == Hash(payload) &&
		r.Site == g.Site && r.Remote == g.Remote && r.Action == g.Action && r.Parent == command.Parent &&
		r.Admission == g.Admission && r.PageAdmission == g.PageAdmission &&
		(g.Admission == "" && g.PageAdmission == "" && r.Path == "" || (g.Admission != "" || g.PageAdmission != "") && r.Path == command.Path) &&
		(g.PageAdmission == "" && r.ObjectType == "" || g.PageAdmission != "" && r.ObjectType == g.ObjectType) &&
		r.Before == g.Before && r.After == g.After && ValidHash(r.Version) && r.ObjectID > 0 &&
		(g.Action == StageDraft && r.RevisionID == 0 || g.Action != StageDraft && r.ObjectID == g.ObjectID && r.RevisionID > 0) &&
		(command.Media == nil && r.Manifest == "" || command.Media != nil && r.Manifest == command.Media.Manifest) &&
		r.SEOAdapter == command.Fields.SEOAdapter && r.SEOAdapterVersion == command.Fields.SEOAdapterVersion &&
		sameSEOHead(r.SEOOriginalHead, command.SEOOriginalHead) &&
		(r.PostProcessing == "" || r.PostProcessing == "complete" || r.PostProcessing == "pending" || r.PostProcessing == "hooks_uncertain")
}

type ReleaseObject struct {
	ID             int64         `json:"remote_object_id"`
	Kind           string        `json:"remote_object_type"`
	Modified       string        `json:"modified_gmt"`
	Author         int64         `json:"user_id"`
	Version        string        `json:"remote_version"`
	RevisionID     int64         `json:"remote_revision_id"`
	RevisionFields string        `json:"revision_fields_hash"`
	URL            string        `json:"url"`
	Fields         ReleaseFields `json:"fields"`
}

func (c Connector) SendRelease(ctx context.Context, command ReleaseCommand, raw []byte, claim string, issued, expires time.Time) error {
	g := command.Grant
	start, end := issued.UnixMilli(), expires.UnixMilli()
	digest := Hash(raw)
	fence := Hash([]byte(claim))
	envelope, err := json.Marshal(struct {
		ID      string `json:"release_id"`
		Fence   string `json:"fence"`
		Issued  int64  `json:"issued_ms"`
		Expires int64  `json:"expires_ms"`
		Hash    string `json:"payload_sha256"`
		Payload string `json:"payload"`
		MAC     string `json:"signature"`
	}{g.ID, fence, start, end, digest, string(raw), signature(c.key, PublishContract, g.ID, g.Site, g.Remote, fence,
		strconv.FormatInt(start, 10), strconv.FormatInt(end, 10), digest)})
	managed := command.Managed()
	pathAllowed := !managed && ValidReleasePath(command.Path) || managed && ValidManagedReleasePath(g.ObjectType, command.Path)
	if err != nil || g.Site != c.site || g.Revoked != nil || !pathAllowed || command.Fields.Hash() != g.After ||
		(command.Contract == SEOPublishContract) != command.Fields.HasSEO() ||
		command.Contract == SEOPublishContract && (!command.Fields.ValidSEO() ||
			(g.Action == UpdateReleased || g.Action == RestoreRelease) != (command.SEOOriginalHead != nil)) ||
		command.SEOOriginalHead != nil && (command.Contract != SEOPublishContract || !command.SEOOriginalHead.Valid()) ||
		g.Admission != "" && (!ValidID(g.Admission) || g.Action != StageDraft && g.Action != PublishDraft) ||
		managed != (g.PageAdmission != "") || managed && (!ValidID(g.PageAdmission) || !validManagedKind(g.ObjectType) ||
		g.Admission != "" || g.Action != UpdateReleased && g.Action != RestoreRelease || command.Fields.FeaturedMedia == nil ||
		command.Body == nil || !IsManagedBodyContract(command.Body.Contract) || !ValidHash(command.Body.Source) || command.Media != nil) {
		return ErrInvalid
	}
	var ignored ReleaseReceipt
	_, err = c.request(ctx, http.MethodPost, "/artexseo/v3/releases", nil, envelope, &ignored)
	return err
}

func (c Connector) LookupRelease(ctx context.Context, id string) (ReleaseReceipt, error) {
	var out ReleaseReceipt
	if !ValidID(id) {
		return out, ErrInvalid
	}
	_, err := c.request(ctx, http.MethodGet, "/artexseo/v3/releases/"+id, url.Values{"_artex_readback": {uuid.NewString()}}, nil, &out)
	return out, err
}

func (c Connector) ReadReleaseObject(ctx context.Context, identity ReleaseIdentity, id int64, path string) (ReleaseObject, error) {
	return c.readReleaseObject(ctx, identity, id, path, false, false)
}

func (c Connector) ReadMediaReleaseObject(ctx context.Context, identity ReleaseIdentity, id int64, path string) (ReleaseObject, error) {
	return c.readReleaseObject(ctx, identity, id, path, true, false)
}

func (c Connector) ReadSEOReleaseObject(ctx context.Context, identity ReleaseIdentity, id int64, path string, media bool) (ReleaseObject, error) {
	return c.readReleaseObject(ctx, identity, id, path, media, true)
}

func (c Connector) readReleaseObject(ctx context.Context, identity ReleaseIdentity, id int64, path string, media, seo bool) (ReleaseObject, error) {
	var out ReleaseObject
	if id <= 0 || !ValidReleasePath(path) {
		return out, ErrInvalid
	}
	object := strconv.FormatInt(id, 10)
	nonce := uuid.NewString()
	until := strconv.FormatInt(time.Now().Add(8*time.Second).UnixMilli(), 10)
	mode := "read"
	query := url.Values{"challenge": {nonce}, "expires_ms": {until}, "path": {path}}
	if media {
		mode = "read-media"
		query.Set("media", "1")
	}
	contract := PublishContract
	if seo {
		contract = SEOPublishContract
		query.Set("seo_metadata", "1")
	}
	query.Set("proof", signature(c.key, contract, mode, nonce, until, identity.Site, identity.Remote, object, path))
	_, err := c.request(ctx, http.MethodGet, "/artexseo/v3/objects/"+object, query, nil, &out)
	if err != nil {
		return out, err
	}
	if out.ID != id || out.Author != identity.User || out.Kind != "post" || !ValidHash(out.Version) ||
		seo != out.Fields.HasSEO() || seo && (!out.Fields.ValidSEO() || !identity.SupportsSEO(out.Fields.SEOAdapter, out.Fields.SEOAdapterVersion)) ||
		media != (out.Fields.FeaturedMedia != nil) || media && *out.Fields.FeaturedMedia < 0 {
		return out, ErrIdentity
	}
	if out.Fields.Status == "draft" {
		var core Object
		if media {
			q := url.Values{"context": {"edit"}, "_fields": {fields("post") + ",featured_media"}, "_artex_readback": {uuid.NewString()}}
			_, err = c.request(ctx, http.MethodGet, "/wp/v2/posts/"+object, q, nil, &core)
		} else {
			core, err = c.ReadPost(ctx, id)
		}
		if err != nil {
			return out, err
		}
		if core.Author != out.Author || core.Type != out.Kind || core.Status != "draft" ||
			core.Title.Raw == nil || *core.Title.Raw != out.Fields.Title ||
			core.Content.Raw == nil || *core.Content.Raw != out.Fields.Content ||
			media && (core.FeaturedMedia == nil || *core.FeaturedMedia != *out.Fields.FeaturedMedia) {
			return out, ErrConflict
		}
		return out, nil
	}
	var core Object
	fieldList := "id,type,status,author,link"
	if media {
		fieldList += ",featured_media"
	}
	_, err = c.request(ctx, http.MethodGet, "/wp/v2/posts/"+object,
		url.Values{"_fields": {fieldList}, "_artex_readback": {uuid.NewString()}}, nil, &core)
	if err == nil && (core.ID != id || core.Author != out.Author || core.Type != out.Kind || core.Status != "publish" ||
		out.Fields.Status != "publish" || !c.MatchesPath(core.Link, path) || core.Link != out.URL ||
		media && (core.FeaturedMedia == nil || *core.FeaturedMedia != *out.Fields.FeaturedMedia)) {
		err = ErrConflict
	}
	return out, err
}
