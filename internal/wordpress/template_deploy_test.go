package wordpress

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTemplateDeploymentTransportSeparatesRejectionAndUncertainSend(t *testing.T) {
	const origin = "https://editor.example"
	issued := time.Now().UTC()
	patch := `{}`
	hash := Hash([]byte(patch))
	command := TemplateDeployment{Contract: TemplateDeploymentContract, Adapter: TemplateElementorAdapter, Site: "fixture", Remote: uuid.NewString(),
		Task: uuid.NewString(), OperationID: uuid.NewString(), PolicyRevision: 1, Theme: "fixture", ThemeVersion: "1", Capability: hash,
		BaseVersion: hash, TargetVersion: hash, Patch: patch, PatchHash: hash, Deadline: issued.Add(time.Minute),
		Evidence: TemplateDeploymentEvidence{CodeQA: uuid.NewString(), VisualQA: uuid.NewString(), Checks: []string{"elementor_native_schema"},
			AffectedRoutes: []string{"/"}, Preview: []TemplatePreviewProof{{Path: "/", Width: 1440, Hash: hash}, {Path: "/", Width: 412, Hash: hash}}},
	}
	for _, test := range []struct {
		name   string
		status int
		body   string
		wrote  bool
		cause  error
		state  TemplateDeploymentSendState
	}{
		{"native rejection", 409, `{"code":"artexseo_elementor_deployment_source_changed","data":{"status":409}}`, true, ErrConflict, TemplateDeploymentRejected},
		{"possibly existing earlier receipt", 409, `{"code":"artexseo_key_conflict","data":{"status":409}}`, true, ErrConflict, TemplateDeploymentUnknown},
		{"unrecognized proxy conflict", 409, `{"code":"artexseo_other_conflict","data":{"status":409}}`, true, ErrConflict, TemplateDeploymentUnknown},
		{"status missing before full send", 0, "", false, ErrRemote, TemplateDeploymentUnknown},
		{"response lost after full send", 0, "", true, ErrRemote, TemplateDeploymentResponseLost},
		{"successful status with truncated receipt", 201, `{`, true, ErrRemote, TemplateDeploymentResponseLost},
		{"local rejection before send", -1, "", false, ErrInvalid, TemplateDeploymentNotSent},
	} {
		t.Run(test.name, func(t *testing.T) {
			credential := Credential{"fixture", strings.Repeat("p", 24), base64.StdEncoding.EncodeToString(make([]byte, 32))}
			client, err := New(origin, "fixture", credential, testTransport(func(r *http.Request) (*http.Response, error) {
				if test.status == -1 {
					return nil, ErrInvalid
				}
				if test.wrote {
					httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
				}
				if test.status == 0 {
					return nil, context.DeadlineExceeded
				}
				return &http.Response{Request: r, StatusCode: test.status, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(test.body))}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			var failure *TemplateDeploymentSendFailure
			err = client.SendTemplateDeployment(t.Context(), command, "test_claim", issued, issued.Add(time.Second))
			if !errors.As(err, &failure) || failure.State != test.state || !errors.Is(err, test.cause) {
				t.Fatalf("send outcome=%v, want %s (%v)", err, test.state, test.cause)
			}
		})
	}
}
