package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/norma/llm"
)

type wpImageWorkflowTransport struct {
	base      http.RoundTripper
	dropFirst bool
	media     atomic.Int32
	releases  atomic.Int32
}

func (transport *wpImageWorkflowTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && req.URL.Path == "/wp-json/artexseo/v3/releases" {
		transport.releases.Add(1)
	}
	n := int32(0)
	if req.Method == http.MethodPost && req.URL.Path == "/wp-json/artexseo/v3/media" {
		n = transport.media.Add(1)
	}
	res, err := transport.base.RoundTrip(req)
	if err == nil && n == 1 && transport.dropFirst {
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return nil, errors.New("fixture: media import committed but response lost")
	}
	return res, err
}

func TestWordPressR603ImageWorkflow(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_MEDIA_REQUIRED") != "1" {
		t.Skip("requires isolated WordPress media fixture")
	}
	wp := newWPFixture(t)
	credential := wordpress.Credential{Login: "fixture-release",
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD"))),
		Signing:  wp.credential.Signing}
	for _, tc := range []struct {
		name, target string
		count        int
	}{
		{"ZeroImages", "/r603-shared-zero/", 0},
		{"OneImage", "/r603-shared-one/", 1},
		{"MultipleImagesLostMediaResponse", "/r603-shared-multi/", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := db.SEOSite{ID: wpFixtureSite, Origin: wpFixtureOrigin, Name: "隔离配图", Language: "zh-cn", Pages: []string{"/", tc.target}}
			f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{count: tc.count}, site, tc.target)
			transport := &wpImageWorkflowTransport{base: wp.transport.base, dropFirst: tc.count > 1}
			wpScope := &wpReleaseFixtureTransport{base: transport}
			f.s.seoWordPressTransport = wpScope
			armSEOReleaseFixture(t, f.s, f.site, f.owner, seoReleaseWorkflowFixture{transport: wpScope, credential: credential})
			client, err := wordpress.New(f.site.Origin, f.site.ID, credential, transport)
			if err != nil {
				t.Fatal(err)
			}
			enrolled, err := client.DiscoverCapabilities(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			identity, err := client.GetReleaseIdentity(t.Context(), enrolled.Identity)
			if err != nil || identity.Media != wordpress.MediaContract {
				t.Fatalf("no enrolled image release capability: %v", err)
			}
			settings := db.SEOReleaseSettings{
				Enabled: true, Types: []string{"post"}, Paths: []string{tc.target}, Statuses: []string{"publish"},
				Actions: []string{wordpress.PublishDraft}, DailyPublishes: 1, DailyOperations: 3,
				TaskTokens: 220000, DailyTokens: 450000, DailyCost: 1_000_000, FinalQA: true, IndependentModels: true,
				Readback: true, Images: &db.SEOImagePolicy{
					DefaultCount: tc.count, MaxAssets: 3, MaxBodyUses: 3, AllowFeatured: true, MaxAttempts: 2,
					TaskCost: 20000, DailyCost: 20000,
				},
			}
			savePolicy := func(revision int) db.SEOReleasePolicy {
				t.Helper()
				var policy db.SEOReleasePolicy
				if err := json.Unmarshal(f.call(http.MethodPut, f.autonomous()+"/release-policy",
					db.SEOReleasePolicyChange{Revision: revision, Settings: settings}, "", http.StatusOK), &policy); err != nil {
					t.Fatal(err)
				}
				return policy
			}
			settings.AICostMode = db.SEOAIEnforceBudget
			frozen := savePolicy(1)
			var ready <-chan struct{}
			var unblock func()
			if tc.count > 1 {
				ready, unblock = gateFixtureImageFinalQA(f)
				defer unblock()
			}

			// Use the same Scheduler for graph dispatch, queued activities
			// and pending host release retries as an ordinary site task.
			scheduleCtx, cancel := context.WithCancel(t.Context())
			scheduler := newScheduler(f.s)
			scheduler.tick = 150 * time.Millisecond
			done := make(chan struct{})
			go func() {
				defer close(done)
				scheduler.Run(scheduleCtx)
			}()
			defer func() {
				cancel()
				<-done
			}()
			taskID := f.submit(tc.count)
			var preferred db.SEOReleasePolicy
			if ready != nil {
				select {
				case <-ready:
				case <-time.After(12 * time.Second):
					t.Fatal("final QA never reached the frozen-policy gate")
				}
				settings.AICostMode, settings.Images.RetryUnknown = db.SEOAIQualityCompletion, true
				preferred = savePolicy(frozen.Revision)
				if preferred.Revision == frozen.Revision || !preferred.Authorizes(&frozen) ||
					preferred.BlocksAICost() || !preferred.Images.RetryUnknown {
					t.Fatalf("AI preferences did not advance independently of release authority: %+v", preferred)
				}
				unblock()
			}
			task := f.terminal(taskID)
			if task.State != "completed" || task.Workflow == nil || task.AutonomousApproval == nil || len(task.Releases) != 2 {
				t.Fatalf("shared publish chain not completed: state=%s approval=%v operations=%+v workflow=%+v",
					task.State, task.AutonomousApproval != nil, task.Releases, task.Workflow)
			}
			if transport.media.Load() != int32(tc.count) || transport.releases.Load() != 2 ||
				f.generated.Load() != int32(tc.count) || f.visual.Load() != int32(tc.count) {
				t.Fatalf("unexpected generation/visual/media/release counts: %d/%d/%d/%d",
					f.generated.Load(), f.visual.Load(), transport.media.Load(), transport.releases.Load())
			}
			var publish *db.SEOReleaseSummary
			for i := range task.Releases {
				release := &task.Releases[i]
				if release.Status != "verified" || release.Grant == nil || release.Grant.Approval != task.AutonomousApproval.ID ||
					release.Grant.Policy != frozen.ID || release.Grant.PolicyRevision != frozen.Revision ||
					release.Grant.Revoked != nil || release.Receipt == nil || release.Observed == nil {
					t.Fatalf("release did not reuse the approved shared task and independent bridge verification: %+v", release)
				}
				if release.Action == wordpress.PublishDraft {
					publish = release
				}
			}
			if publish == nil || publish.Public == nil || publish.Public.BodyStatus != "matched" {
				t.Fatal("missing verified public article body")
			}
			if tc.count == 0 {
				if publish.Receipt.Contract != wordpress.PublishContract || publish.Receipt.Manifest != "" {
					t.Fatalf("zero assets did not use the legacy text-only publication: %+v", publish.Receipt)
				}
				return
			}
			assertImageWorkflowPublication(t, f, client, identity, task, *publish, tc.target, tc.count)
			if ready != nil {
				settings.DailyOperations--
				changed := savePolicy(preferred.Revision)
				settings.DailyOperations++
				restored := savePolicy(changed.Revision)
				if changed.Authorizes(&frozen) || restored.Authorizes(&frozen) {
					t.Fatal("an intervening authority change allowed the frozen release again")
				}
				history := f.status(taskID).Releases
				if len(history) != len(task.Releases) {
					t.Fatalf("authority change hid historical release receipts: %+v", history)
				}
				for _, release := range history {
					if release.Grant == nil || release.Grant.Revoked == nil || !release.Grant.Revoked.Equal(changed.Created) {
						t.Fatalf("grant did not retain the first authority cutoff after policy restoration: %+v", release)
					}
				}
			}
		})
	}
	t.Run("StructuredUpdateRetainsProtectedBodyAndThumbnail", func(t *testing.T) {
		testStructuredImageWorkflowUpdate(t, wp.transport.base, credential)
	})
}

func gateFixtureImageFinalQA(f *seoImageWorkflowTest) (<-chan struct{}, func()) {
	started, resume := make(chan struct{}), make(chan struct{})
	markStarted := sync.OnceFunc(func() { close(started) })
	provider := f.s.engine.seoPlanProvider
	f.s.engine.seoPlanProvider = func(ref db.SEOProfileRef, profile *db.LLMProfile) (llm.Provider, error) {
		base, err := provider(ref, profile)
		if err != nil || ref.ProfileID != f.profiles[db.SEOFinalQARole] {
			return base, err
		}
		return seoWorkflowFixtureProvider{complete: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			markStarted()
			select {
			case <-resume:
				return base.Complete(ctx, req)
			case <-ctx.Done():
				return llm.Message{}, "", llm.Usage{}, ctx.Err()
			}
		}}, nil
	}
	return started, sync.OnceFunc(func() { close(resume) })
}

func assertImageWorkflowPublication(t *testing.T, f *seoImageWorkflowTest, client wordpress.Connector,
	identity wordpress.ReleaseIdentity, task db.SEOSharedTask, publish db.SEOReleaseSummary, target string, count int) {
	t.Helper()
	ctx := t.Context()
	var raw []byte
	var hash string
	if err := f.pg.QueryRowContext(ctx, `SELECT record,sha256 FROM seo.image_manifests
WHERE (site_id,task_id,approval_id)=($1,$2,$3)`,
		f.site.ID, task.ID, task.AutonomousApproval.ID).Scan(&raw, &hash); err != nil {
		t.Fatal(err)
	}
	var manifest db.SEOImageManifest
	if err := json.Unmarshal(raw, &manifest); err != nil || len(manifest.Images) != count || manifest.Path != target ||
		manifest.TextQAHash != publish.Grant.QAHash || publish.Receipt.Contract != wordpress.MediaPublishContract ||
		manifest.Policy != publish.Grant.Policy || manifest.PolicyRevision != publish.Grant.PolicyRevision ||
		publish.Receipt.Manifest != hash || !wordpress.ValidHash(hash) {
		t.Fatalf("publish did not preserve its authorized graph manifest: %+v %v", manifest, err)
	}
	var article *db.SEOArticleVersion
	for _, stage := range task.Workflow.Stages {
		if stage.Type == "write" && stage.Output != nil {
			var result db.SEOEditorialOutput
			if err := json.Unmarshal(stage.Output.Result, &result); err != nil {
				t.Fatal(err)
			}
			article = result.Article
		}
	}
	if article == nil || article.Draft.Body == nil {
		t.Fatal("missing frozen typed article body")
	}
	mapping := make(map[string]seoimage.Attachment, count)
	plans := make([]seoimage.PlanItem, 0, count)
	var thumbnail int64
	for i, approved := range manifest.Images {
		if i == 0 {
			preview := f.call(http.MethodGet, f.autonomous()+"/proposals/"+article.ProposalID+"/images/"+approved.AssetID,
				nil, "", http.StatusOK)
			if len(preview) != approved.Size || wordpress.Hash(preview) != approved.SHA256 {
				t.Fatal("authenticated workspace preview did not return the approved sanitized bytes")
			}
		}
		var data []byte
		if err := f.pg.QueryRowContext(ctx, `SELECT record FROM seo.image_media_receipts
WHERE (site_id,task_id,approval_id,asset_id)=($1,$2,$3,$4)`,
			f.site.ID, task.ID, manifest.Approval, approved.AssetID).Scan(&data); err != nil {
			t.Fatal(err)
		}
		var receipt wordpress.MediaReceipt
		if err := json.Unmarshal(data, &receipt); err != nil || receipt.SHA256 != approved.SHA256 ||
			receipt.Alt != approved.Plan.Alt || receipt.Manifest != hash || receipt.AttachmentID <= 0 {
			t.Fatalf("approved asset and WordPress mapping disagree: %+v %v", receipt, err)
		}
		if err := client.VerifyImportedMedia(ctx, receipt); err != nil {
			t.Fatalf("independent media readback of %q: %v", approved.Plan.ID, err)
		}
		mapping[approved.Plan.ID] = seoimage.Attachment{ID: receipt.AttachmentID, URL: receipt.URL}
		plans = append(plans, approved.Plan)
		if approved.Plan.Featured {
			thumbnail = receipt.AttachmentID
		}
	}
	want, featured, err := wpCompileImageBody(*article.Draft.Body, plans, mapping, f.site.Origin, f.site.Pages)
	if err != nil || featured != thumbnail || featured == 0 {
		t.Fatalf("missing approved featured and inline compilation: %v", err)
	}
	object, err := client.ReadMediaReleaseObject(ctx, identity, publish.Receipt.ObjectID, target)
	if err != nil || object.Fields.Content != want || object.Fields.FeaturedMedia == nil ||
		*object.Fields.FeaturedMedia != thumbnail || object.Fields.Hash() != publish.Receipt.After ||
		object.RevisionFields != publish.Receipt.After || object.Author != identity.User {
		t.Fatalf("WordPress object and final compiled image placement differ: %+v %v", object, err)
	}
}

func testStructuredImageWorkflowUpdate(t *testing.T, transport http.RoundTripper, credential wordpress.Credential) {
	t.Helper()
	ctx := t.Context()
	const target = "/r603-shared-zero/"
	const frozenVersion = "r603-legacy-body-v1"
	site := db.SEOSite{ID: wpFixtureSite, Origin: wpFixtureOrigin, Name: "隔离结构化配图", Language: "zh-cn", Pages: []string{"/", target}}
	const updatedParagraph = "The new explanation retains the original structure."
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{count: 1, anchorText: updatedParagraph}, site, target)
	counted := &wpImageWorkflowTransport{base: transport}
	gateway := &wpReleaseFixtureTransport{base: counted}
	f.s.seoWordPressTransport = gateway
	armSEOReleaseFixture(t, f.s, f.site, f.owner, seoReleaseWorkflowFixture{transport: gateway, credential: credential})
	client, err := wordpress.New(site.Origin, site.ID, credential, transport)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := client.DiscoverCapabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := client.GetReleaseIdentity(ctx, profile.Identity)
	if err != nil {
		t.Fatal(err)
	}

	var old struct {
		ID  int64  `json:"id"`
		URL string `json:"url"`
	}
	rawAsset := wpFixtureCLI(t, "eval", fmt.Sprintf(`
$image = imagecreatetruecolor(32, 32); ob_start(); imagewebp($image); $bytes = ob_get_clean();
$upload = wp_upload_bits('r603-protected-original.webp', null, $bytes);
if ($upload['error']) { WP_CLI::error($upload['error']); }
$id = wp_insert_attachment(array('post_author' => %d, 'post_title' => '原有特色图',
    'post_mime_type' => 'image/webp', 'post_status' => 'inherit'), $upload['file'], 0, true);
if (is_wp_error($id)) { WP_CLI::error($id->get_error_message()); }
echo wp_json_encode(array('id' => $id, 'url' => wp_get_attachment_url($id)));
`, identity.User))
	if err := json.Unmarshal([]byte(rawAsset), &old); err != nil || old.ID < 1 || old.URL == "" {
		t.Fatalf("could not seed native prior attachment: %q %v", rawAsset, err)
	}
	fields, _ := releaseFixtureBodies(t)
	protectedImage := strings.Replace(releaseFixtureImage, "https://wp.r4.test/wp-content/uploads/artex-example.png", old.URL, 1)
	fields.Content = strings.Replace(fields.Content, releaseFixtureImage, protectedImage, 1)
	// The earlier zero-image case already verified this path through the
	// old publication contract. Simulate a later editor's protected blocks.
	post := wpFixtureCLI(t, "post", "list", "--name=r603-shared-zero", "--post_status=publish", "--format=ids")
	if post == "" {
		post = wpFixtureCLI(t, "post", "create", "--post_name=r603-shared-zero", "--post_status=publish",
			"--post_author="+strconv.FormatInt(identity.User, 10), "--post_title="+fields.Title,
			"--post_content="+fields.Content, "--porcelain")
	} else {
		wpFixtureCLI(t, "post", "update", post, "--post_content="+fields.Content, "--post_title="+fields.Title)
	}
	objectID, err := strconv.ParseInt(post, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	wpFixtureCLI(t, "post", "meta", "update", post, "_thumbnail_id", strconv.FormatInt(old.ID, 10))
	before, err := client.ReadMediaReleaseObject(ctx, identity, objectID, target)
	if err != nil || before.Fields.Content != fields.Content || before.Fields.FeaturedMedia == nil ||
		*before.Fields.FeaturedMedia != old.ID {
		t.Fatalf("native prior source did not match stored article and thumbnail: %+v %v", before, err)
	}
	page, err := client.ProbeReleasedPage(ctx, target, false)
	page.VerifyBody(fields.Content)
	if err != nil || page.BodyStatus != "matched" {
		t.Fatalf("could not verify old structured body: %+v %v", page, err)
	}
	archive := wpReleaseCapturedSource(before.Fields)
	if archive == nil || !archive.KeepsWordPressSlots() || archive.WordPressBodyHash != wordpress.Hash([]byte(fields.Content)) {
		t.Fatal("failed to freeze original WordPressBody@1 content")
	}
	record, err := json.Marshal(map[string]any{
		"response_status": page.Status, "final_url": before.URL, "content": map[string]any{
			"status": "complete", "truncated": false, "blocks": archive.Blocks, "protected_blocks": archive.ProtectedBlocks,
			"wordpress_body_sha256": archive.WordPressBodyHash,
			"metadata":              map[string]string{"title": archive.Title, "description": archive.Description},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record)
VALUES('r603-nested-source',$1,$2,now(),now(),$3)`, site.ID, before.URL, record)
	f.exec(`INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record)
VALUES($1,$2,'r603-nested-source',now()-interval '1 minute',$3)`, frozenVersion, site.ID, record)
	f.exec(`UPDATE seo.pages SET latest_version_id=$1 WHERE site_id=$2 AND id='r603-nested-source'`, frozenVersion, site.ID)
	tx, err := f.pg.BeginSEOBridge(ctx, site.ID, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	connection, err := tx.Connection(currentWPReleasePilot().Connection)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.RememberReleaseObject(connection, target, before); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	f.call(http.MethodPut, f.autonomous()+"/policy", db.SEOAutonomousPolicyChange{
		Revision: 1, Enabled: true, Settings: db.SEOAutonomousSettings{
			AllowedContentTypes: []string{"article"}, AllowedPaths: []string{target}, AllowedActions: []string{"update_body_blocks"},
			AllowedLanguages: []string{"zh-cn"}, MaxDailyProposals: 3, MaxDailyOperations: 3,
			MaxTaskTokens: 220000, MaxDailyTokens: 450000,
		}}, "", http.StatusOK)
	f.call(http.MethodPut, f.autonomous()+"/release-policy", db.SEOReleasePolicyChange{
		Revision: 1, Settings: db.SEOReleaseSettings{
			Enabled: true, Types: []string{"post"}, Paths: []string{target}, Statuses: []string{"publish"},
			Actions: []string{wordpress.UpdateReleased}, DailyUpdates: 1, DailyOperations: 3,
			TaskTokens: 220000, DailyTokens: 450000, DailyCost: 1000000, FinalQA: true, IndependentModels: true, Readback: true,
			Images: &db.SEOImagePolicy{DefaultCount: 1, MaxAssets: 3, MaxBodyUses: 3, MaxAttempts: 2, TaskCost: 20000, DailyCost: 20000},
		}}, "", http.StatusOK)
	f.s.engine.seoPlanProvider = func(ref db.SEOProfileRef, profile *db.LLMProfile) (llm.Provider, error) {
		if ref.ProfileID != f.profiles[db.SEOContentRole] {
			return f.textProvider(ref, profile)
		}
		return seoWorkflowFixtureProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			for _, msg := range req.Messages {
				var input db.SEOWorkflowInput
				if msg.Role != llm.RoleUser || json.Unmarshal([]byte(msg.Text()), &input) != nil || input.Editorial == nil {
					continue
				}
				if !input.Editorial.PreserveWordPressSlots || input.Editorial.Original == nil ||
					input.Editorial.Original.WordPressBodyHash != archive.WordPressBodyHash ||
					!strings.Contains(msg.Text(), "Protected caption.") ||
					!strings.Contains(msg.Text(), "Protected alternative") || !strings.Contains(msg.Text(), "Keep item 30.") {
					return llm.Message{}, "", llm.Usage{}, errors.New("writer did not receive original protected list, Alt and caption")
				}
				draft := editorialTestDraft(*input.Editorial, false)
				draft.Title = archive.Title
				draft.Sections[0].Paragraphs = []string{updatedParagraph}
				draft = imageEditorialFixture(draft, 1)
				draft.Images[0].Featured = false
				raw := imageEditorialWire(t, draft)
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(raw))}},
					"end_turn", llm.Usage{InputTokens: 40, OutputTokens: 20}, nil
			}
			return llm.Message{}, "", llm.Usage{}, errors.New("missing update editorial input")
		}}, nil
	}
	count := 1
	request := db.SEOTaskRequest{Goal: "补充原有文章的配图说明", Paths: site.Pages,
		Content: &db.SEOContentRequest{Mode: "update", TargetPath: target, Language: "zh-cn", ImageCount: &count}}
	f.call(http.MethodPost, f.autonomous()+"/tasks", request, "fixture-image-update", http.StatusAccepted)
	var workspace db.SEOAutonomousWorkspace
	if err := json.Unmarshal(f.call(http.MethodGet, f.autonomous(), nil, "", http.StatusOK), &workspace); err != nil || len(workspace.Proposals) != 1 {
		t.Fatalf("missing staged shared update: %v", err)
	}
	task := f.terminal(workspace.Proposals[0].TaskID)
	if task.State != "completed" || task.AutonomousApproval == nil || len(task.Releases) != 1 {
		t.Fatalf("protected update did not complete: %s %+v %+v", task.State, task.Releases, task.Workflow)
	}
	release := task.Releases[0]
	if release.Action != wordpress.UpdateReleased || release.Status != "verified" || release.Receipt == nil ||
		release.Receipt.Contract != wordpress.MediaPublishContract || release.Grant == nil ||
		release.Grant.ObjectVersion != before.Version || release.Grant.Before != before.Fields.Hash() ||
		release.Public == nil || release.Public.BodyStatus != "matched" ||
		counted.media.Load() != 1 || counted.releases.Load() != 1 {
		t.Fatalf("structured update lacked approved source CAS, image mapping, or exact write count: %+v", release)
	}
	after, err := client.ReadMediaReleaseObject(ctx, identity, objectID, target)
	if err != nil || after.Fields.FeaturedMedia == nil || *after.Fields.FeaturedMedia != old.ID ||
		after.Fields.Hash() != release.Receipt.After || after.RevisionFields != release.Receipt.After ||
		!strings.Contains(after.Fields.Content, releaseFixtureList) || !strings.Contains(after.Fields.Content, protectedImage) ||
		!strings.Contains(after.Fields.Content, releaseFixtureSeparator) || !strings.Contains(after.Fields.Content, "The new explanation retains the original structure.") ||
		strings.Count(after.Fields.Content, "<!-- wp:image") != 2 ||
		!strings.Contains(after.Fields.Content, "已审核的资料流程插图") {
		t.Fatalf("protected original bytes, approved image or prior thumbnail changed: %+v %v", after, err)
	}
}
