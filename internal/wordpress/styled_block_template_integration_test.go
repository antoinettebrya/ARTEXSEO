package wordpress

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func testStyledBlockTemplateLifecycle(t *testing.T, client Connector, identity ReleaseIdentity, theme TemplateEvidence) {
	t.Helper()
	ctx := t.Context()
	original, err := client.ReadBlockTemplateSource(ctx, identity, theme.Source)
	if err != nil || !strings.Contains(original.Value, "样式保留原文") {
		t.Fatalf("isolated styled block source: %v", err)
	}
	first := strings.Replace(original.Value, "样式保留原文", "样式保留第一轮", 1)
	second := strings.Replace(first, "样式保留第一轮", "样式保留第二轮", 1)
	read := func() TemplateSource {
		t.Helper()
		evidence, err := client.DiscoverActiveTemplate(ctx, identity, "/")
		if err != nil || evidence.Status != "resolved" {
			t.Fatalf("styled template public native proof: %v, %+v", err, evidence)
		}
		return evidence.Source
	}
	command := func(current TemplateSource, body string) TemplateDeployment {
		t.Helper()
		patch := BlockTemplatePatch{Kind: current.Kind, BlockID: current.BlockID, SourceHash: current.Hash, PostID: current.PostID, Content: body}
		raw, err := json.Marshal(patch)
		if err != nil {
			t.Fatal(err)
		}
		return TemplateDeployment{Contract: TemplateDeploymentContract, Adapter: TemplateBlockAdapter, OperationID: uuid.NewString(),
			Site: identity.Site, Remote: identity.Remote, Capability: identity.Revision, Task: uuid.NewString(), PolicyRevision: 1,
			Theme: theme.Theme, ThemeVersion: theme.ThemeVersion, BaseVersion: current.Revision, TargetVersion: Hash([]byte(body)),
			Patch: string(raw), PatchHash: Hash(raw), Deadline: time.Now().Add(45 * time.Second),
			Evidence: TemplateDeploymentEvidence{CodeQA: uuid.NewString(), VisualQA: uuid.NewString(), Checks: []string{"block_schema"},
				AffectedRoutes: []string{"/"}, Preview: []TemplatePreviewProof{
					{Path: "/", Width: 1440, Hash: Hash([]byte(body + " 1440"))},
					{Path: "/", Width: 412, Hash: Hash([]byte(body + " 412"))},
				}}}
	}
	send := func(cmd TemplateDeployment) error {
		now := time.Now()
		return client.SendTemplateDeployment(ctx, cmd, "isolated-styled-template-fence", now, now.Add(7*time.Second))
	}
	check := func(markup, text string) TemplateSource {
		t.Helper()
		current := read()
		packet, err := client.ReadBlockTemplateSource(ctx, identity, current)
		if err != nil || current.PostID != theme.Source.PostID || packet.Value != markup || packet.RawHash != Hash([]byte(markup)) || current.NativeRevisionID < 1 {
			t.Fatalf("styled native bytes or revision changed unexpectedly: %v, %+v", err, current)
		}
		_, html, err := client.publicGet(ctx, "https://wp.r4.test/")
		if err != nil || !strings.Contains(string(html), text) || !strings.Contains(string(html), "has-text-color") {
			t.Fatalf("styled block not visible in public HTML: %v", err)
		}
		if os.Getenv("ARTEX_WP_FIXTURE_REQUIRE_BROWSER") == "1" {
			out, err := exec.CommandContext(ctx, "node", "../../integrations/wordpress/test/block-template-browser.cjs", "styled", `["/"]`, text).CombinedOutput()
			if err != nil {
				t.Fatalf("native styled block Chromium render: %s %v", out, err)
			}
		}
		return current
	}
	current := read()
	for _, bad := range []string{
		strings.Replace(first, "#123456", "#9a0000", 1),
		strings.Replace(first, ` style="color:#123456;padding-top:12px;font-size:22px"`, "", 1),
	} {
		if bad == first {
			t.Fatal("tampered fixture has not changed")
		}
		if err := send(command(current, bad)); !errors.Is(err, ErrConflict) {
			t.Fatalf("modified protected block or markup style admitted: %v", err)
		}
	}
	one := command(current, first)
	if err := send(one); err != nil {
		t.Fatalf("first text-only styled block edit: %v", err)
	}
	current = check(first, "样式保留第一轮")
	two := command(current, second)
	if err := send(two); err != nil {
		t.Fatalf("second text-only styled block edit: %v", err)
	}
	current = check(second, "样式保留第二轮")
	receipt, err := client.LookupTemplateDeployment(ctx, two.OperationID)
	if err != nil || !receipt.Matches(two) || receipt.AfterVersion != current.Revision {
		t.Fatalf("second styled edit receipt: %+v %v", receipt, err)
	}
	restore := command(current, "")
	restore.Task, restore.Parent = two.Task, two.OperationID
	restore.BaseVersion, restore.TargetVersion = receipt.AfterVersion, receipt.BeforeState
	if err := send(restore); err != nil {
		t.Fatalf("conditional styled restore: %v", err)
	}
	back, err := client.LookupTemplateDeployment(ctx, restore.OperationID)
	if err != nil || !back.Matches(restore) {
		t.Fatalf("styled restore receipt: %+v %v", back, err)
	}
	after := check(first, "样式保留第一轮")
	author := managedFixtureCLI(t, "post", "get", strconv.FormatInt(after.PostID, 10), "--field=post_author")
	if author == "" {
		t.Fatal("native object author missing after restore")
	}
}
