package wordpress

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
)

const TemplateDeploymentContract = "WordPressTemplateDeployment@1"

const (
	TemplateBlockAdapter     = "block_theme"
	TemplateElementorAdapter = "elementor_document"
)

type TemplateDeployment struct {
	Contract       string                     `json:"contract_version"`
	Adapter        string                     `json:"adapter"`
	OperationID    string                     `json:"operation_id"`
	Site           string                     `json:"site_id"`
	Remote         string                     `json:"remote_site_identity"`
	Capability     string                     `json:"capability_version"`
	Task           string                     `json:"task_id"`
	PolicyRevision int                        `json:"policy_revision"`
	Theme          string                     `json:"theme"`
	ThemeVersion   string                     `json:"theme_version"`
	BaseVersion    string                     `json:"base_version"`
	TargetVersion  string                     `json:"target_version"`
	Patch          string                     `json:"patch"`
	PatchHash      string                     `json:"patch_sha256"`
	Evidence       TemplateDeploymentEvidence `json:"evidence"`
	Deadline       time.Time                  `json:"deadline"`
	Parent         string                     `json:"parent_operation_id,omitempty"`
}

type TemplateDeploymentEvidence struct {
	CodeQA         string                 `json:"code_qa_id"`
	VisualQA       string                 `json:"visual_qa_id"`
	Checks         []string               `json:"checks"`
	AffectedRoutes []string               `json:"affected_routes"`
	Preview        []TemplatePreviewProof `json:"preview"`
}

type TemplatePreviewProof struct {
	Path  string `json:"path"`
	Width int    `json:"width"`
	Hash  string `json:"sha256"`
}

type BlockTemplatePatch struct {
	Kind    string `json:"kind"`
	BlockID string `json:"block_id"`
	// Zero selects an explicitly allowed file-backed source for override creation.
	PostID     int64  `json:"post_id"`
	SourceHash string `json:"source_sha256"`
	Content    string `json:"content,omitempty"`
}

type TemplateDeploymentReceipt struct {
	Contract         string          `json:"contract_version"`
	Adapter          string          `json:"adapter"`
	OperationID      string          `json:"operation_id"`
	Site             string          `json:"site_id"`
	Remote           string          `json:"remote_site_identity"`
	Task             string          `json:"task_id"`
	Parent           string          `json:"parent_operation_id,omitempty"`
	PayloadHash      string          `json:"payload_sha256"`
	PatchHash        string          `json:"patch_sha256"`
	BeforeVersion    string          `json:"before_version"`
	AfterVersion     string          `json:"after_version"`
	BeforeState      string          `json:"before_state_sha256"`
	AfterState       string          `json:"after_state_sha256"`
	Target           json.RawMessage `json:"target"`
	ResourceState    string          `json:"resource_state,omitempty"`
	ResourceReason   string          `json:"resource_reason,omitempty"`
	ResourceAttempts int             `json:"resource_attempts,omitempty"`
}

func validTemplateDeploymentAdapter(adapter string) bool {
	return adapter == TemplateBlockAdapter || adapter == TemplateElementorAdapter
}

func (e TemplateDeploymentEvidence) valid() bool {
	if !ValidID(e.CodeQA) || !ValidID(e.VisualQA) || e.CodeQA == e.VisualQA || len(e.Checks) < 1 || len(e.Checks) > 16 ||
		len(e.AffectedRoutes) < 1 || len(e.AffectedRoutes) > 12 || len(e.Preview) != 2*len(e.AffectedRoutes) {
		return false
	}
	for i, path := range e.AffectedRoutes {
		if !ValidTemplateProbePath(path) || slices.Contains(e.AffectedRoutes[:i], path) {
			return false
		}
	}
	for i, preview := range e.Preview {
		if !slices.Contains(e.AffectedRoutes, preview.Path) || (preview.Width != 1440 && preview.Width != 412) || !ValidHash(preview.Hash) ||
			slices.ContainsFunc(e.Preview[:i], func(previous TemplatePreviewProof) bool {
				return previous.Path == preview.Path && previous.Width == preview.Width
			}) {
			return false
		}
	}
	return true
}

func (r TemplateDeploymentReceipt) Matches(command TemplateDeployment) bool {
	return r.Contract == command.Contract && r.Adapter == command.Adapter && r.OperationID == command.OperationID &&
		r.Site == command.Site && r.Remote == command.Remote && r.Task == command.Task && r.Parent == command.Parent &&
		r.PayloadHash == Digest(command) && r.PatchHash == command.PatchHash && r.BeforeVersion == command.BaseVersion &&
		r.AfterState == command.TargetVersion && ValidHash(r.AfterVersion) && ValidHash(r.BeforeState) && len(r.Target) > 0
}

func (c Connector) SendTemplateDeployment(ctx context.Context, command TemplateDeployment, claim string, issued, expires time.Time) error {
	if command.Contract != TemplateDeploymentContract || !validTemplateDeploymentAdapter(command.Adapter) || command.Site != c.site ||
		!ValidID(command.OperationID) || !ValidID(command.Remote) || !ValidID(command.Task) || command.PolicyRevision < 1 ||
		!ValidHash(command.Capability) || !ValidHash(command.BaseVersion) || !ValidHash(command.TargetVersion) ||
		command.PatchHash != Hash([]byte(command.Patch)) || !json.Valid([]byte(command.Patch)) || !command.Evidence.valid() ||
		(command.Parent != "" && (!ValidID(command.Parent) || command.Parent == command.OperationID)) ||
		command.Theme == "" || command.ThemeVersion == "" || claim == "" || !expires.After(issued) || expires.After(command.Deadline) {
		return ErrInvalid
	}
	raw, err := json.Marshal(command)
	if err != nil {
		return ErrInvalid
	}
	start, end := issued.UnixMilli(), expires.UnixMilli()
	payloadHash, fence := Hash(raw), Hash([]byte(claim))
	mac := signature(c.key, TemplateDeploymentContract, command.OperationID, command.Site, command.Remote, fence,
		strconv.FormatInt(start, 10), strconv.FormatInt(end, 10), payloadHash)
	packet, err := json.Marshal(struct {
		ID      string `json:"operation_id"`
		Fence   string `json:"fence"`
		Issued  int64  `json:"issued_ms"`
		Expires int64  `json:"expires_ms"`
		Hash    string `json:"payload_sha256"`
		Payload string `json:"payload"`
		MAC     string `json:"signature"`
	}{command.OperationID, fence, start, end, payloadHash, string(raw), mac})
	if err != nil {
		return ErrInvalid
	}
	var receipt TemplateDeploymentReceipt
	_, err = c.request(ctx, http.MethodPost, "/artexseo/v3/template-deployments", nil, packet, &receipt)
	if err == nil && !receipt.Matches(command) {
		return ErrIdentity
	}
	return err
}

func (c Connector) LookupTemplateDeployment(ctx context.Context, operation string) (TemplateDeploymentReceipt, error) {
	var result TemplateDeploymentReceipt
	if !ValidID(operation) {
		return result, ErrInvalid
	}
	_, err := c.request(ctx, http.MethodGet, "/artexseo/v3/template-deployments/"+operation,
		url.Values{"_artex_readback": {uuid.NewString()}}, nil, &result)
	if err == nil && (result.OperationID != operation || result.Contract != TemplateDeploymentContract || result.Site != c.site) {
		return TemplateDeploymentReceipt{}, ErrIdentity
	}
	return result, err
}
