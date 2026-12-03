package wordpress

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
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
	if phase != "plan" && phase != "publish" && phase != "reconcile" && phase != "restore" && phase != "shared" {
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
	if phase == "shared" {
		testElementorSharedLibraryObservation(t, client, identity, fixture.Theme, fixture.ThemeVersion)
		return
	}
	target := fixture.Patch.ElementorDeploymentTarget
	wantVersion := fixture.Document.SourceHash
	if phase == "reconcile" || phase == "restore" {
		wantVersion = fixture.TargetVersion
	}
	source, err := client.ReadElementorDocument(ctx, identity, target)
	if err != nil || source.SourceHash != wantVersion || source.AuthorID != fixture.Document.AuthorID || len(source.Slots) != 7 {
		t.Fatalf("signed native capture did not match the exact staged snapshot: %+v %v", source, err)
	}
	if phase == "plan" {
		plan, err := client.PlanElementorDeployment(ctx, identity, source, fixture.Patch)
		if err != nil || plan.TargetHash != fixture.TargetVersion || plan.PatchHash != Hash([]byte(plan.Patch)) {
			t.Fatalf("signed plan did not prove the exact native target and patch: %+v %v", plan, err)
		}
		stale := source
		stale.SourceHash = Hash([]byte("unknown native source"))
		wrong := fixture.Patch
		wrong.Edits.SourceHash = stale.SourceHash
		if _, err := client.PlanElementorDeployment(ctx, identity, stale, wrong); !errors.Is(err, ErrConflict) {
			t.Fatalf("preflight accepted a stale source: %v", err)
		}
		after, err := client.ReadElementorDocument(ctx, identity, target)
		if err != nil || after.SourceHash != source.SourceHash {
			t.Fatalf("signed preflight changed the native document: %+v %v", after, err)
		}
		if err := os.WriteFile(os.Getenv("ARTEX_WP_ELEMENTOR_WIRE_PLAN"), []byte(plan.Patch), 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if phase == "publish" {
		other := target
		other.Path = "/link-target/"
		if _, err := client.ReadElementorDocument(ctx, identity, other); !errors.Is(err, ErrConflict) {
			t.Fatalf("signed read accepted a different public path for this object: %v", err)
		}
		var unsigned ElementorDocument
		route := "/artexseo/v3/template-deployments/elementor/" + strconv.FormatInt(target.ObjectID, 10)
		if _, err := client.request(ctx, http.MethodGet, route, url.Values{"kind": {target.ObjectType}, "path": {target.Path}},
			nil, &unsigned); !errors.Is(err, ErrAuth) {
			t.Fatalf("an App Password alone obtained native editable slots: %v", err)
		}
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
		prior, err := client.LookupTemplateDeployment(ctx, original.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		cmd, err = BuildElementorRestoreCommand(original, prior, fixture.Patch.ElementorDeploymentTarget, cmd.OperationID, cmd.Deadline)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		cmd.Patch = string(managedFixtureFile(t, "ARTEX_WP_ELEMENTOR_WIRE_PLAN"))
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
		var refusal *TemplateDeploymentSendFailure
		if err := send(stale); !errors.Is(err, ErrConflict) || !errors.As(err, &refusal) || refusal.State != TemplateDeploymentRejected ||
			refusal.Code != "artexseo_elementor_deployment_source_changed" {
			t.Fatalf("stale source accepted as a new operation: %v", err)
		}
		stale.Deadline = time.Now().Add(-5 * time.Second)
		if err := client.ConfirmTemplateDeploymentNotExecuted(ctx, stale); err != nil {
			t.Fatalf("signed expired absence: %v", err)
		}
		stale.OperationID = cmd.OperationID
		if err := client.ConfirmTemplateDeploymentNotExecuted(ctx, stale); !errors.Is(err, ErrConflict) {
			t.Fatalf("signed absence ignored an existing operation: %v", err)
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

func testElementorSharedLibraryObservation(t *testing.T, client Connector, identity ReleaseIdentity, theme, version string) {
	t.Helper()
	library, err := strconv.ParseInt(os.Getenv("ARTEX_WP_ELEMENTOR_LIBRARY_ID"), 10, 64)
	if err != nil || library <= 0 {
		t.Fatalf("invalid fixture library: %v", err)
	}
	ctx := t.Context()
	lifecycle := os.Getenv("ARTEX_WP_ELEMENTOR_LIBRARY_PHASE")
	expected := "Shared Elementor baseline"
	if lifecycle == "updated" {
		expected = "Shared Elementor changed"
	}
	var hash string
	for _, consumer := range []string{"alpha", "beta", "copy", "discard"} {
		path := "/native-shared-" + consumer + "/"
		_, body, err := client.publicGet(ctx, identity.Origin+path)
		if err != nil {
			t.Fatalf("%s public render: %v", consumer, err)
		}
		evidence, err := client.DiscoverActiveTemplate(ctx, identity, path)
		if err != nil {
			t.Fatalf("%s signed observation: %v", consumer, err)
		}
		part := slices.IndexFunc(evidence.Parts, func(p TemplateSource) bool {
			return p.Kind == "elementor_library" && p.PostID == library && p.Role == "builder_dependency" && p.Adapter == "observe_only"
		})
		html := string(body)
		switch consumer {
		case "alpha", "beta":
			if part < 0 || !strings.Contains(html, expected) || hash != "" && evidence.Parts[part].Hash != hash {
				t.Fatalf("%s missed the real native library content or common source digest: %+v", consumer, evidence)
			}
			hash = evidence.Parts[part].Hash
		case "copy":
			if part >= 0 || evidence.Builder == nil || !strings.Contains(html, "Shared Elementor baseline") ||
				strings.Contains(html, "Shared Elementor changed") {
				t.Fatalf("Core's imported copy was mistaken for a live library dependency: %+v", evidence)
			}
		case "discard":
			if part >= 0 || strings.Contains(html, "Shared Elementor baseline") || strings.Contains(html, "Shared Elementor changed") {
				t.Fatalf("native renderer output was discarded but advertised as active: %+v", evidence)
			}
		}
	}
	if lifecycle == "baseline" {
		if err := os.WriteFile(os.Getenv("ARTEX_WP_ELEMENTOR_LIBRARY_BASE"), []byte(hash), 0600); err != nil {
			t.Fatal(err)
		}
		// A signed, path-scoped command still cannot mutate a library document.
		path := "/native-shared-alpha/"
		patch, err := json.Marshal(ElementorDeploymentPatch{
			ElementorDeploymentTarget: ElementorDeploymentTarget{ObjectID: library, ObjectType: "elementor_library", DocumentType: "container", Path: path},
			ApprovedAttachmentIDs:     []int64{},
			Edits: ElementorEdits{Contract: ElementorEditContract, SourceHash: hash,
				Changes: []ElementorEdit{{Node: "daaa002", Field: "title", Value: json.RawMessage(`"Unapproved shared update"`)}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		command := TemplateDeployment{Contract: TemplateDeploymentContract, Adapter: TemplateElementorAdapter, OperationID: uuid.NewString(),
			Site: identity.Site, Remote: identity.Remote, Capability: identity.Revision, Task: uuid.NewString(), PolicyRevision: 1,
			Theme: theme, ThemeVersion: version, BaseVersion: hash, TargetVersion: Hash([]byte("unsupported library change")),
			Deadline: now.Add(time.Minute), Patch: string(patch), PatchHash: Hash(patch),
			Evidence: TemplateDeploymentEvidence{CodeQA: uuid.NewString(), VisualQA: uuid.NewString(),
				Checks: []string{"elementor_native_schema"}, AffectedRoutes: []string{path}, Preview: []TemplatePreviewProof{
					{Path: path, Width: 1440, Hash: Hash([]byte("isolated desktop proof"))},
					{Path: path, Width: 412, Hash: Hash([]byte("isolated mobile proof"))},
				}}}
		if err := client.SendTemplateDeployment(ctx, command, uuid.NewString(), now, now.Add(7*time.Second)); !errors.Is(err, ErrConflict) {
			t.Fatalf("the signed endpoint allowed editing a shared library object: %v", err)
		}
	} else {
		prior := string(managedFixtureFile(t, "ARTEX_WP_ELEMENTOR_LIBRARY_BASE"))
		if (hash == prior) != (lifecycle == "restored") {
			t.Fatalf("shared library digest did not follow its native %s state: %s -> %s", lifecycle, prior, hash)
		}
	}
	t.Logf("observed shared Elementor %s source %d across two public paths, hash %s", lifecycle, library, hash)
}
