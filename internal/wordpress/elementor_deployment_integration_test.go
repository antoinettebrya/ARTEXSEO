package wordpress

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type elementorFixtureDropResponse struct {
	http.RoundTripper
	dropped bool
}

func (f *elementorFixtureDropResponse) RoundTrip(req *http.Request) (*http.Response, error) {
	result, err := f.RoundTripper.RoundTrip(req)
	if err == nil && !f.dropped && req.Method == http.MethodPost && req.URL.Path == "/wp-json/artexseo/v3/template-deployments" &&
		result.StatusCode == http.StatusCreated {
		f.dropped = true
		result.Body.Close()
		return nil, errors.New("isolated Elementor response discarded after WordPress commit")
	}
	return result, err
}

func TestWordPressR604ElementorDeployment(t *testing.T) {
	phase := os.Getenv("ARTEX_WP_ELEMENTOR_PHASE")
	if phase == "" {
		t.Skip("requires the isolated native Elementor deployment fixture")
	}
	if phase != "publish" && phase != "reconcile" && phase != "restore" {
		t.Fatalf("unexpected fixture phase %q", phase)
	}
	const origin, site = "https://wp.r4.test", "wp-fixture"
	ctx := t.Context()
	fixture := struct {
		Theme         string                   `json:"theme"`
		ThemeVersion  string                   `json:"theme_version"`
		Document      ElementorDocument        `json:"document"`
		Patch         ElementorDeploymentPatch `json:"patch"`
		TargetVersion string                   `json:"target_version"`
	}{}
	if err := json.Unmarshal(managedFixtureFile(t, "ARTEX_WP_ELEMENTOR_PLAN"), &fixture); err != nil {
		t.Fatal(err)
	}
	if !fixture.Patch.ValidFor(fixture.Document, origin) || !ValidHash(fixture.TargetVersion) {
		t.Fatalf("native fixture patch is invalid: %+v", fixture)
	}
	transport := &elementorFixtureDropResponse{RoundTripper: newManagedFixtureTransport(t), dropped: phase == "restore"}
	client, err := New(origin, site, Credential{Login: "fixture-pilot", Signing: os.Getenv("ARTEX_WP_FIXTURE_KEY"),
		Password: strings.TrimSpace(string(managedFixtureFile(t, "ARTEX_WP_FIXTURE_PASSWORD")))}, transport)
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := client.GetSiteIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := client.GetReleaseIdentity(ctx, enrolled)
	if err != nil || !slices.Contains(identity.TemplateAdapters, TemplateElementorAdapter) {
		t.Fatalf("native adapter was not discovered for the least-privileged authenticated account: %+v %v", identity, err)
	}
	rejectCoreWrite := func() {
		t.Helper()
		var denied Object
		_, err := client.request(ctx, http.MethodPost, "/wp/v2/pages/"+strconv.FormatInt(fixture.Document.ObjectID, 10),
			nil, []byte(`{"title":"Unauthorised ambient core write"}`), &denied)
		if !errors.Is(err, ErrAuth) {
			t.Fatalf("the Bridge user's direct core WordPress edit was not denied: %v", err)
		}
	}
	rejectCoreWrite()
	if phase == "reconcile" {
		var original TemplateDeployment
		if err := json.Unmarshal(managedFixtureFile(t, "ARTEX_WP_ELEMENTOR_ORIGINAL"), &original); err != nil {
			t.Fatal(err)
		}
		receipt, err := client.LookupTemplateDeployment(ctx, original.OperationID)
		if err != nil || !receipt.Matches(original) || receipt.ResourceState != "complete" || receipt.ResourceAttempts < 2 {
			t.Fatalf("original receipt did not finish native resources: %+v %v", receipt, err)
		}
		return
	}
	path := fixture.Patch.Path
	preview := []TemplatePreviewProof{
		{Path: path, Width: 1440, Hash: Hash([]byte("isolated desktop approval proof"))},
		{Path: path, Width: 412, Hash: Hash([]byte("isolated mobile approval proof"))},
	}
	issued := time.Now()
	cmd := TemplateDeployment{Contract: TemplateDeploymentContract, Adapter: TemplateElementorAdapter, OperationID: uuid.NewString(),
		Site: site, Remote: identity.Remote, Capability: identity.Revision, Task: uuid.NewString(), PolicyRevision: 1,
		Theme: fixture.Theme, ThemeVersion: fixture.ThemeVersion, BaseVersion: fixture.Document.SourceHash, TargetVersion: fixture.TargetVersion,
		Deadline: issued.Add(time.Minute), Evidence: TemplateDeploymentEvidence{CodeQA: uuid.NewString(),
			VisualQA: uuid.NewString(), Checks: []string{"elementor_native_schema"}, AffectedRoutes: []string{path}, Preview: preview}}
	if phase == "restore" {
		var original TemplateDeployment
		if err := json.Unmarshal(managedFixtureFile(t, "ARTEX_WP_ELEMENTOR_ORIGINAL"), &original); err != nil {
			t.Fatal(err)
		}
		cmd.Parent, cmd.Task = original.OperationID, original.Task
		cmd.BaseVersion, cmd.TargetVersion = original.TargetVersion, original.BaseVersion
		payload, err := json.Marshal(fixture.Patch.ElementorDeploymentTarget)
		if err != nil {
			t.Fatal(err)
		}
		cmd.Patch = string(payload)
	} else {
		payload, err := json.Marshal(fixture.Patch)
		if err != nil {
			t.Fatal(err)
		}
		cmd.Patch = string(payload)
	}
	cmd.PatchHash = Hash([]byte(cmd.Patch))
	claim := uuid.NewString()
	send := func(command TemplateDeployment) error {
		now := time.Now()
		return client.SendTemplateDeployment(ctx, command, claim, now, now.Add(7*time.Second))
	}
	err = send(cmd)
	if phase == "restore" && err != nil || phase == "publish" && (err == nil || !transport.dropped) {
		t.Fatalf("%s deployment returned unexpected result: %v", phase, err)
	}
	receipt, err := client.LookupTemplateDeployment(ctx, cmd.OperationID)
	if err != nil || !receipt.Matches(cmd) {
		t.Fatalf("original operation receipt was unavailable: %+v %v", receipt, err)
	}
	if phase == "publish" && (receipt.ResourceState != "pending" || receipt.ResourceReason == "" || receipt.ResourceAttempts < 1) {
		t.Fatalf("a failed native resource generation was treated as complete: %+v", receipt)
	}
	if phase == "restore" && receipt.ResourceState != "complete" {
		t.Fatalf("native recovery did not finish the restored CSS: %+v", receipt)
	}
	if err := send(cmd); err != nil {
		t.Fatalf("same operation did not replay its receipt: %v", err)
	}
	rejectCoreWrite()
	if phase == "publish" {
		stale := cmd
		stale.OperationID = uuid.NewString()
		if err := send(stale); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale source accepted as a new operation: %v", err)
		}
		encoded, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("ARTEX_WP_ELEMENTOR_ORIGINAL"), encoded, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("signed native Elementor %s receipt %s for document %d", phase, cmd.OperationID, fixture.Document.ObjectID)
}
