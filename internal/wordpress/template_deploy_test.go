package wordpress

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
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

func TestTemplateDeploymentChecksCompleteBatchEvidenceBeforeSend(t *testing.T) {
	for _, size := range []int{25, 257, 512} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			verifyTemplateDeploymentBatchEvidence(t, size)
		})
	}
}

func verifyTemplateDeploymentBatchEvidence(t *testing.T, size int) {
	t.Helper()
	issued := time.Now().UTC()
	expires := issued.Add(time.Second)
	hash := Hash([]byte("{}"))
	evidence := TemplateDeploymentEvidence{CodeQA: uuid.NewString(), VisualQA: uuid.NewString(), Checks: []string{"block_schema"},
		ImpactManifest: Hash([]byte("impact"))}
	for index := 1; index <= size; index++ {
		path := fmt.Sprintf("/route-%03d/", index)
		evidence.AffectedRoutes = append(evidence.AffectedRoutes, path)
		evidence.Preview = append(evidence.Preview, TemplatePreviewProof{path, 1440, hash}, TemplatePreviewProof{path, 412, hash})
	}
	coverage := templateproof.Coverage{Contract: templateproof.Contract, Candidate: hash, ImpactManifest: evidence.ImpactManifest,
		ValidUntilMS: issued.Add(time.Minute).UnixMilli()}
	if size > templateproof.MaxRoutes {
		coverage.Contract, coverage.RouteLimit = templateproof.LargeContract, size
	}
	for start := 0; start < len(evidence.AffectedRoutes); start += templateproof.BatchSize {
		last := min(start+templateproof.BatchSize, len(evidence.AffectedRoutes))
		coverage.Batches = append(coverage.Batches, templateproof.Batch{Number: len(coverage.Batches) + 1,
			Routes: evidence.AffectedRoutes[start:last], Hash: Hash([]byte(fmt.Sprint(start))), VisualQA: uuid.NewString()})
	}
	sends := 0
	credential := Credential{"fixture", strings.Repeat("p", 24), base64.StdEncoding.EncodeToString(make([]byte, 32))}
	client, err := New("https://editor.example", "fixture", credential, testTransport(func(r *http.Request) (*http.Response, error) {
		sends++
		return nil, context.DeadlineExceeded
	}))
	if err != nil {
		t.Fatal(err)
	}
	command := TemplateDeployment{Contract: TemplateDeploymentContract, Adapter: TemplateBlockAdapter, Site: "fixture", Remote: uuid.NewString(),
		Task: uuid.NewString(), OperationID: uuid.NewString(), PolicyRevision: 1, Theme: "fixture", ThemeVersion: "1", Capability: hash,
		BaseVersion: hash, TargetVersion: hash, Patch: "{}", PatchHash: hash, Deadline: issued.Add(time.Minute), Evidence: evidence}
	check := func(wantSends int) {
		t.Helper()
		_ = client.SendTemplateDeployment(t.Context(), command, "test_claim", issued, expires)
		if sends != wantSends {
			t.Fatalf("WordPress sends = %d, want %d", sends, wantSends)
		}
	}
	check(0) // Large legacy evidence has no batch authorization.
	command.Evidence.BatchEvidence = &coverage
	command.Evidence.Preview = evidence.Preview[:len(evidence.Preview)-1]
	check(0)
	command.Evidence.Preview = evidence.Preview
	if size > templateproof.MaxRoutes {
		coverage.Contract, coverage.RouteLimit = templateproof.Contract, 0
		check(0)
		coverage.Contract, coverage.RouteLimit = templateproof.LargeContract, size-1
		check(0)
		coverage.RouteLimit = templateproof.MaxCapacityRoutes + 1
		check(0)
		coverage.RouteLimit = size
	}
	check(1)
	coverage.ValidUntilMS = issued.UnixMilli()
	check(1)
	command.Parent = uuid.NewString()
	check(2) // The Bridge verifies the original receipt before using historical evidence to restore.
}

func TestTemplateDeploymentCapacityHasSignedIndependentCeiling(t *testing.T) {
	hash := Hash([]byte("fixture"))
	identity := ReleaseIdentity{
		TemplateDiscovery: TemplateDiscoveryContract, TemplateRevision: hash,
		TemplateAdapters: []string{TemplateBlockAdapter}, TemplateDeployRevision: hash,
		TemplateBatchEvidence: templateproof.Contract,
	}
	if parts, ok := identity.templateProof(); !ok || len(parts) != 6 ||
		identity.SupportsTemplateBatchEvidence(templateproof.LargeContract, 257) {
		t.Fatalf("legacy identity incorrectly supports new capacity: %v", parts)
	}
	identity.TemplateBatchEvidence, identity.TemplateBatchRouteLimit = templateproof.LargeContract, 257
	if parts, ok := identity.templateProof(); !ok || len(parts) != 7 || parts[6] != "257" ||
		!identity.SupportsTemplateBatchEvidence(templateproof.Contract, 100) ||
		!identity.SupportsTemplateBatchEvidence(templateproof.LargeContract, 257) ||
		identity.SupportsTemplateBatchEvidence(templateproof.LargeContract, 258) {
		t.Fatalf("frozen remote capacity not present in signed proof: %v", parts)
	}
	identity.TemplateBatchRouteLimit = templateproof.MaxCapacityRoutes + 1
	if _, ok := identity.templateProof(); ok {
		t.Fatal("identity accepted out-of-range signed capacity")
	}
}
