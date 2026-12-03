package wordpress

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"os"

	"github.com/google/uuid"
)

func testFileBackedBlockTemplate(t *testing.T, client Connector, identity ReleaseIdentity, initial TemplateEvidence) {
	t.Helper()
	ctx := t.Context()
	targets := []TemplateSource{initial.Source}
	for _, part := range initial.Parts {
		if part.RelativePath == "parts/header.html" && part.Origin == "theme_file" {
			targets = append(targets, part)
		}
	}
	if len(targets) != 2 {
		t.Fatalf("native file-backed template and shared header required: %+v", initial)
	}
	for _, source := range targets {
		t.Run(source.Kind, func(t *testing.T) {
			file := base64.StdEncoding.EncodeToString([]byte(source.RelativePath))
			readFile := `get_stylesheet_directory() . '/' . base64_decode('` + file + `', true)`
			encoded := managedFixtureCLI(t, "eval", `echo base64_encode(file_get_contents(`+readFile+`));`)
			data, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil || Hash(data) != source.Hash {
				t.Fatalf("file bytes did not match observed source %s: %v", source.RelativePath, err)
			}
			original := string(data)
			candidate := original + "\n<!-- wp:heading -->\n<h2 class=\"wp-block-heading\">结构更新验收</h2>\n<!-- /wp:heading -->"
			paths := []string{"/"}
			if source.Kind == "wp_template_part" {
				paths = append(paths, "/filtered-route/")
			}
			evidence := TemplateDeploymentEvidence{CodeQA: uuid.NewString(), VisualQA: uuid.NewString(), Checks: []string{"block_schema"}, AffectedRoutes: paths}
			for _, route := range paths {
				for _, width := range []int{1440, 412} {
					evidence.Preview = append(evidence.Preview, TemplatePreviewProof{Path: route, Width: width,
						Hash: Hash([]byte(route + strconv.Itoa(width) + " file template protocol fixture"))})
				}
			}
			browser := os.Getenv("ARTEX_WP_FIXTURE_REQUIRE_BROWSER") == "1"
			if browser {
				seedBlockTemplatePreview(t, source.BlockID, candidate)
				evidence.Preview = runBlockTemplateBrowser(t, "preview", paths)
			}
			task := uuid.NewString()
			command := func(post int64, base, before, after, markup, parent string) TemplateDeployment {
				raw, err := json.Marshal(BlockTemplatePatch{Kind: source.Kind, BlockID: source.BlockID, PostID: post, SourceHash: before, Content: markup})
				if err != nil {
					t.Fatal(err)
				}
				return TemplateDeployment{Contract: TemplateDeploymentContract, Adapter: TemplateBlockAdapter, OperationID: uuid.NewString(),
					Site: identity.Site, Remote: identity.Remote, Capability: identity.Revision, Task: task, PolicyRevision: 1,
					Theme: initial.Theme, ThemeVersion: initial.ThemeVersion, BaseVersion: base, TargetVersion: after,
					Patch: string(raw), PatchHash: Hash(raw), Evidence: evidence, Deadline: time.Now().Add(3 * time.Minute), Parent: parent}
			}
			send := func(c TemplateDeployment) error {
				now := time.Now()
				return client.SendTemplateDeployment(ctx, c, "isolated-file-override-fence", now, now.Add(7*time.Second))
			}
			hash := Hash([]byte(candidate))
			cmd := command(0, source.Revision, source.Hash, hash, candidate, "")
			if err := send(cmd); err != nil {
				t.Fatalf("native file override: %v", err)
			}
			receipt, err := client.LookupTemplateDeployment(ctx, cmd.OperationID)
			var target BlockTemplatePatch
			if err != nil || !receipt.Matches(cmd) || json.Unmarshal(receipt.Target, &target) != nil || target.PostID < 1 || target.BlockID != source.BlockID {
				t.Fatalf("override native ID not allocated: %+v %+v %v", receipt, target, err)
			}
			readActive := func() TemplateSource {
				out, err := client.DiscoverActiveTemplate(ctx, identity, "/")
				if err != nil || out.Status != "resolved" {
					t.Fatalf("native active template: %+v, %v", out, err)
				}
				for _, part := range append([]TemplateSource{out.Source}, out.Parts...) {
					if part.BlockID == source.BlockID {
						return part
					}
				}
				t.Fatalf("native source %s missing from public render: %+v", source.BlockID, out)
				return TemplateSource{}
			}
			active := readActive()
			if active.Origin != "database" || active.PostID != target.PostID || active.Revision != receipt.AfterVersion || active.Hash != hash || active.NativeRevisionID < 1 {
				t.Fatalf("native database file override did not win precedence: %+v", active)
			}
			if err := send(cmd); err != nil {
				t.Fatalf("file override replay: %v", err)
			}
			if err := send(command(0, source.Revision, source.Hash, hash, candidate, "")); !errors.Is(err, ErrConflict) {
				t.Fatalf("second database override admitted: %v", err)
			}
			if browser {
				runBlockTemplateBrowser(t, "active", paths)
			}
			restore := command(target.PostID, active.Revision, active.Hash, source.Hash, "", cmd.OperationID)
			if browser {
				seedBlockTemplatePreview(t, source.BlockID, original)
				restore.Evidence.Preview = runBlockTemplateBrowser(t, "restore-preview", paths)
			}
			managedFixtureCLI(t, "eval", `file_put_contents(`+readFile+`, "\n<!-- 修改中的主题文件 -->", FILE_APPEND);`)
			if err := send(restore); !errors.Is(err, ErrConflict) {
				t.Fatalf("restoration took effect despite changed original file: %v", err)
			}
			if still := readActive(); still.PostID != target.PostID || still.Hash != active.Hash {
				t.Fatalf("failed rollback changed the current override: %+v", still)
			}
			managedFixtureCLI(t, "eval", `file_put_contents(`+readFile+`, base64_decode('`+encoded+`', true));`)
			if err := send(restore); err != nil {
				t.Fatalf("archive and restore exact file precedence: %v", err)
			}
			back, err := client.LookupTemplateDeployment(ctx, restore.OperationID)
			fileSource := readActive()
			if err != nil || !back.Matches(restore) || fileSource.Origin != "theme_file" || fileSource.PostID != 0 || fileSource.Revision != source.Revision {
				t.Fatalf("original file was not restored: %+v, %+v, %v", back, fileSource, err)
			}
			retained := managedFixtureCLI(t, "eval", `$p = get_post(`+strconv.FormatInt(target.PostID, 10)+`); $r = get_post(`+
				strconv.FormatInt(active.NativeRevisionID, 10)+`); echo $p->post_status . ':' . $p->post_name . ':' . $r->post_parent;`)
			if expect := "draft:artex-archived-" + strconv.FormatInt(target.PostID, 10) + ":" + strconv.FormatInt(target.PostID, 10); retained != expect {
				t.Fatalf("database object or revision history lost during restoration: %s", retained)
			}
			if browser {
				runBlockTemplateBrowser(t, "restored", paths)
			}
		})
	}
}
