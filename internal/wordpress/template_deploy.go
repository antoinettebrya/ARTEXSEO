package wordpress

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/google/uuid"
)

const TemplateDeploymentContract = "WordPressTemplateDeployment@1"

const (
	TemplateBlockAdapter     = "block_theme"
	TemplateElementorAdapter = "elementor_document"
)

type TemplateDeploymentSendState string

const (
	TemplateDeploymentNotSent      TemplateDeploymentSendState = "not_sent"
	TemplateDeploymentRejected     TemplateDeploymentSendState = "rejected"
	TemplateDeploymentResponseLost TemplateDeploymentSendState = "response_lost"
	TemplateDeploymentUnknown      TemplateDeploymentSendState = "delivery_unknown"
)

type TemplateDeploymentSendFailure struct {
	State TemplateDeploymentSendState
	Code  string
	Cause error
}

func (e *TemplateDeploymentSendFailure) Error() string {
	return string(e.State) + ": " + e.Code
}

func (e *TemplateDeploymentSendFailure) Unwrap() error { return e.Cause }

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
	CodeQA         string                  `json:"code_qa_id"`
	VisualQA       string                  `json:"visual_qa_id"`
	Checks         []string                `json:"checks"`
	AffectedRoutes []string                `json:"affected_routes"`
	Preview        []TemplatePreviewProof  `json:"preview"`
	ImpactManifest string                  `json:"impact_manifest_sha256,omitempty"`
	BatchEvidence  *templateproof.Coverage `json:"batch_evidence,omitempty"`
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
		len(e.AffectedRoutes) < 1 || len(e.AffectedRoutes) > templateproof.MaxCapacityRoutes || len(e.Preview) != 2*len(e.AffectedRoutes) ||
		(e.ImpactManifest != "" && !ValidHash(e.ImpactManifest)) {
		return false
	}
	if e.BatchEvidence == nil {
		if len(e.AffectedRoutes) > templateproof.BatchSize {
			return false
		}
	} else if !e.BatchEvidence.Valid(e.AffectedRoutes, e.ImpactManifest) ||
		slices.ContainsFunc(e.BatchEvidence.Batches, func(batch templateproof.Batch) bool { return e.CodeQA == batch.VisualQA }) {
		return false
	}
	routes := make(map[string]uint8, len(e.AffectedRoutes))
	for _, path := range e.AffectedRoutes {
		if _, exists := routes[path]; exists || !ValidTemplateProbePath(path) {
			return false
		}
		routes[path] = 0
	}
	for _, preview := range e.Preview {
		seen, exists := routes[preview.Path]
		bit := uint8(1)
		switch preview.Width {
		case 412:
		case 1440:
			bit = 2
		default:
			return false
		}
		if !exists || seen&bit != 0 || !ValidHash(preview.Hash) {
			return false
		}
		routes[preview.Path] = seen | bit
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
	notSent := &TemplateDeploymentSendFailure{State: TemplateDeploymentNotSent, Code: "invalid_dispatch", Cause: ErrInvalid}
	if command.Contract != TemplateDeploymentContract || !validTemplateDeploymentAdapter(command.Adapter) || command.Site != c.site ||
		!ValidID(command.OperationID) || !ValidID(command.Remote) || !ValidID(command.Task) || command.PolicyRevision < 1 ||
		!ValidHash(command.Capability) || !ValidHash(command.BaseVersion) || !ValidHash(command.TargetVersion) ||
		command.PatchHash != Hash([]byte(command.Patch)) || !json.Valid([]byte(command.Patch)) || !command.Evidence.valid() ||
		(command.Parent != "" && (!ValidID(command.Parent) || command.Parent == command.OperationID)) ||
		command.Theme == "" || command.ThemeVersion == "" || claim == "" || !expires.After(issued) || expires.After(command.Deadline) ||
		(command.Parent == "" && command.Evidence.BatchEvidence != nil && command.Evidence.BatchEvidence.ValidUntilMS < expires.UnixMilli()) {
		return notSent
	}
	raw, err := json.Marshal(command)
	if err != nil {
		return notSent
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
		return notSent
	}
	var sent atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			sent.Store(true)
		}
	}})
	var receipt TemplateDeploymentReceipt
	var rejection string
	status, err := c.requestWithRejection(ctx, http.MethodPost, "/artexseo/v3/template-deployments", nil, packet, &receipt, &rejection)
	if err == nil && !receipt.Matches(command) {
		return &TemplateDeploymentSendFailure{State: TemplateDeploymentUnknown, Code: "receipt_mismatched", Cause: ErrIdentity}
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrInvalid) && !sent.Load() {
		return notSent
	}
	// A Bridge validation failure rolls back its transaction. A key conflict
	// is reconciled with the original operation because a receipt may exist.
	if rejection == "artexseo_template_deployment_permit" || (status == http.StatusUnauthorized || status == http.StatusForbidden) && rejection == "rest_forbidden" ||
		status == http.StatusConflict && (strings.HasPrefix(rejection, "artexseo_template_") ||
			strings.HasPrefix(rejection, "artexseo_block_template_") || strings.HasPrefix(rejection, "artexseo_elementor_")) {
		return &TemplateDeploymentSendFailure{State: TemplateDeploymentRejected, Code: rejection, Cause: err}
	}
	if (status == 0 && sent.Load()) || status >= 200 && status < 300 {
		return &TemplateDeploymentSendFailure{State: TemplateDeploymentResponseLost, Code: "receipt_unavailable", Cause: err}
	}
	return &TemplateDeploymentSendFailure{State: TemplateDeploymentUnknown, Code: "dispatch_unconfirmed", Cause: err}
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

// ConfirmTemplateDeploymentNotExecuted takes an operation past its original
// deadline. The Bridge answers only after checking its journal under the same
// operation lock used by dispatch. A missing receipt alone is inconclusive.
func (c Connector) ConfirmTemplateDeploymentNotExecuted(ctx context.Context, op TemplateDeployment) error {
	now := time.Now().UTC()
	if op.Contract != TemplateDeploymentContract || op.Site != c.site || !ValidID(op.Remote) || !ValidID(op.OperationID) ||
		now.Before(op.Deadline.Add(2*time.Second)) || op.Deadline.IsZero() {
		return ErrInvalid
	}
	payloadHash := Digest(op)
	nonce, expires := uuid.NewString(), strconv.FormatInt(now.Add(7*time.Second).UnixMilli(), 10)
	deadline := strconv.FormatInt(op.Deadline.UnixMilli(), 10)
	fields := []string{TemplateDeploymentContract, "absence", op.OperationID, op.Site, op.Remote, nonce, expires, deadline, payloadHash}
	query := url.Values{"challenge": {nonce}, "expires_ms": {expires}, "deadline_ms": {deadline},
		"payload_sha256": {payloadHash}, "proof": {signature(c.key, fields...)}}
	var reply struct {
		Payload string `json:"payload"`
		Proof   string `json:"proof"`
	}
	if _, err := c.request(ctx, http.MethodGet, "/artexseo/v3/template-deployments/"+op.OperationID+"/absence", query, nil, &reply); err != nil {
		return err
	}
	var proof struct {
		Operation string `json:"operation_id"`
		Site      string `json:"site_id"`
		Remote    string `json:"remote_site_identity"`
		Hash      string `json:"payload_sha256"`
		Deadline  int64  `json:"deadline_ms"`
		Checked   int64  `json:"checked_ms"`
		State     string `json:"state"`
	}
	expected := signature(c.key, append(fields, Hash([]byte(reply.Payload)))...)
	if !hmac.Equal([]byte(expected), []byte(reply.Proof)) || json.Unmarshal([]byte(reply.Payload), &proof) != nil ||
		proof.Operation != op.OperationID || proof.Site != c.site || proof.Remote != op.Remote || proof.Hash != payloadHash ||
		proof.Deadline != op.Deadline.UnixMilli() || proof.Checked < proof.Deadline+2000 ||
		proof.Checked < now.Add(-2*time.Second).UnixMilli() || proof.Checked > time.Now().Add(2*time.Second).UnixMilli() || proof.State != "not_executed" {
		return ErrIdentity
	}
	return nil
}
