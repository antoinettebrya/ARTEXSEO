package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

type wpMediaLostResponse struct {
	base http.RoundTripper
	lost atomic.Bool
}

func (transport *wpMediaLostResponse) RoundTrip(req *http.Request) (*http.Response, error) {
	result, err := transport.base.RoundTrip(req)
	if err != nil {
		return result, err
	}
	if req.Method == http.MethodPost && req.URL.Path == "/wp-json/artexseo/v3/media" && transport.lost.CompareAndSwap(false, true) {
		io.Copy(io.Discard, result.Body)
		result.Body.Close()
		return nil, errors.New("fixture: media response interrupted after commit")
	}
	return result, nil
}

func TestWordPressR603Media(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_MEDIA_REQUIRED") != "1" {
		t.Skip("requires opt-in WordPress media fixture")
	}
	const path = "/r603-media/"
	ctx := t.Context()
	f := newWPFixture(t)
	credential := wordpress.Credential{Login: "fixture-release",
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD"))),
		Signing:  f.credential.Signing}
	conn := f.connect(credential, os.Getenv("ARTEX_WP_FIXTURE_ID"), 0, 200)
	transport := &wpMediaLostResponse{base: f.transport.base}
	client, err := wordpress.New(wpFixtureOrigin, wpFixtureSite, credential, transport)
	if err != nil {
		t.Fatal(err)
	}
	id, err := client.GetReleaseIdentity(ctx, conn.Profile.Identity)
	if err != nil || id.Media != wordpress.MediaContract {
		t.Fatalf("opt-in media capability discovery: %v, %+v", err, id)
	}
	data, err := base64.StdEncoding.DecodeString(wpFixtureCLI(t, "eval", `
$fixture_image=imagecreatetruecolor(600,400);
imagefill($fixture_image,0,0,imagecolorallocate($fixture_image,110,160,210));
ob_start(); imagewebp($fixture_image); echo base64_encode(ob_get_clean());
`))
	if err != nil {
		t.Fatal(err)
	}
	type approval struct {
		id, task, proposal, manifest string
	}
	newApproval := func() approval {
		return approval{uuid.NewString(), uuid.NewString(), uuid.NewString(), wordpress.Hash([]byte(uuid.NewString()))}
	}
	first, second := newApproval(), newApproval()
	policy := uuid.NewString()
	media := func(a approval, name, alt string) wordpress.MediaCommand {
		return wordpress.MediaCommand{Contract: wordpress.MediaContract, ID: uuid.NewString(), Site: id.Site, Remote: id.Remote,
			Connection: conn.ID, ConnectionRevision: conn.Revision, Capability: id.Revision, Task: a.task, Approval: a.id,
			ApprovalVersion: 1, Path: path, Manifest: a.manifest, Asset: name, SHA256: wordpress.Hash(data), Width: 600, Height: 400,
			Alt: alt, Data: data}
	}
	sendMedia := func(m wordpress.MediaCommand) ([]byte, error) {
		raw, _ := json.Marshal(m)
		now := time.Now()
		return raw, client.SendMedia(ctx, m, raw, "isolated-media-claim", now, now.Add(7*time.Second))
	}
	ready := func(t *testing.T, m wordpress.MediaCommand, raw []byte) wordpress.MediaReceipt {
		t.Helper()
		r, err := client.LookupMedia(ctx, m.ID)
		if err != nil || !r.Matches(m, raw) || len(r.Sizes) == 0 {
			t.Fatalf("ready receipt with native derivative sizes: %+v, %v", r, err)
		}
		if err := client.VerifyImportedMedia(ctx, r); err != nil {
			t.Fatalf("media did not match independent native REST and public bytes: %v", err)
		}
		return r
	}
	var hero, supporting, replacement wordpress.MediaReceipt
	if !t.Run("ImportRecoveryAndReplay", func(t *testing.T) {
		cmd := media(first, "hero", "蓝色背景")
		wpFixtureCLI(t, "eval", `if (!touch(WP_CONTENT_DIR . '/artex-media-hold')) { WP_CLI::error('Cannot hold media fixture'); }`)
		defer wpFixtureCLI(t, "eval", `$marker=WP_CONTENT_DIR . '/artex-media-hold'; if (is_file($marker)) unlink($marker);`)
		raw, err := sendMedia(cmd)
		if !errors.Is(err, wordpress.ErrRemote) {
			t.Fatalf("the response interruption was not observed: %v", err)
		}
		pending, err := client.LookupMedia(ctx, cmd.ID)
		if err != nil || pending.State != "pending" || !pending.BoundTo(cmd, raw) {
			t.Fatalf("no durable attachment after the lost response: %+v %v", pending, err)
		}
		wpFixtureCLI(t, "eval", `unlink(WP_CONTENT_DIR . '/artex-media-hold');`)
		wpFixtureCLI(t, "cron", "event", "run", "artexseo_release_effects_tick")
		hero = ready(t, cmd, raw)
		if _, err := sendMedia(cmd); err != nil {
			t.Fatal(err)
		}
		replay := ready(t, cmd, raw)
		if pending.AttachmentID != hero.AttachmentID || hero.AttachmentID != replay.AttachmentID {
			t.Fatal("retry created a second attachment")
		}
		changed := cmd
		changed.Alt = "其他文字"
		if _, err := sendMedia(changed); !errors.Is(err, wordpress.ErrConflict) {
			t.Fatalf("operation ID accepted a different command: %v", err)
		}
		if _, err := client.LookupMedia(ctx, uuid.NewString()); !errors.Is(err, wordpress.ErrAbsent) {
			t.Fatalf("unknown operation was exposed: %v", err)
		}
		if filename := os.Getenv("ARTEX_WP_FIXTURE_MEDIA_COMMAND"); filename != "" {
			if err := os.WriteFile(filename, raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}) {
		return
	}
	if !t.Run("SecondAndReplacementAssets", func(t *testing.T) {
		for _, item := range []struct {
			command wordpress.MediaCommand
			save    *wordpress.MediaReceipt
		}{{media(first, "second", ""), &supporting}, {media(second, "replacement", "核验后的背景"), &replacement}} {
			raw, err := sendMedia(item.command)
			if err != nil {
				t.Fatal(err)
			}
			*item.save = ready(t, item.command, raw)
		}
		if hero.AttachmentID == supporting.AttachmentID || hero.AttachmentID == replacement.AttachmentID ||
			supporting.AttachmentID == replacement.AttachmentID {
			t.Fatal("distinct approved assets shared an attachment ID")
		}
	}) {
		return
	}

	banner := `<!-- wp:heading -->
<h2 class="wp-block-heading">正文标题</h2>
<!-- /wp:heading -->`
	copy := `<!-- wp:paragraph -->
<p>阅读<a href="/r504-workflow/">已有指南</a>与<strong>补充说明</strong>。</p>
<!-- /wp:paragraph -->`
	list := `<!-- wp:list -->
<ul class="wp-block-list">
<!-- wp:list-item -->
<li>第一条</li>
<!-- /wp:list-item -->
<!-- wp:list-item -->
<li><em>第二条</em></li>
<!-- /wp:list-item -->
</ul>
<!-- /wp:list -->`
	image := func(r wordpress.MediaReceipt) string {
		return fmt.Sprintf("<!-- wp:image {\"id\":%d,\"sizeSlug\":\"full\"} -->\n"+
			"<figure class=\"wp-block-image size-full\"><img src=\"%s\" alt=\"%s\" class=\"wp-image-%d\"/></figure>\n<!-- /wp:image -->",
			r.AttachmentID, r.URL, r.Alt, r.AttachmentID)
	}
	body := strings.Join([]string{banner, image(hero), copy, list, image(supporting)}, "\n\n")
	publishedBody := wordpress.ReleaseFields{Title: "隔离图片发布", Content: body, Status: "publish", FeaturedMedia: &hero.AttachmentID}
	command := func(a approval, action string, before wordpress.ReleaseObject,
		after wordpress.ReleaseFields, parent string, ops []string) wordpress.ReleaseCommand {
		now := time.Now().UTC().Truncate(time.Second)
		contract, grant := wordpress.MediaPublishContract, wordpress.ReleaseGrant
		beforeHash := before.Fields.Hash()
		if action == wordpress.StageDraft {
			contract, grant, beforeHash = wordpress.MediaDraftContract, wordpress.DraftPermit, wordpress.FieldsHash(nil)
		}
		g := wordpress.Grant{ID: uuid.NewString(), Contract: grant, Approval: a.id, ApprovalVersion: 1,
			Task: a.task, Proposal: a.proposal, ProposalRevision: 1, Policy: policy, PolicyRevision: 1,
			ContentHash: wordpress.Hash([]byte("content")), SourceHash: wordpress.Hash([]byte("source")),
			QAHash: wordpress.Hash([]byte("qa")), Site: id.Site, Remote: id.Remote,
			Connection: conn.ID, ConnectionRevision: conn.Revision, Capability: id.Revision, ObjectType: "post",
			ObjectID: before.ID, ObjectVersion: before.Version, Before: beforeHash, After: after.Hash(),
			Action: action, Issued: now, Expires: now.Add(time.Minute)}
		g.Key = wordpress.Hash([]byte(g.ID))
		return wordpress.ReleaseCommand{Contract: contract, Grant: g, Path: path, Fields: after, Parent: parent,
			Body:  &wordpress.ReleaseBody{Contract: wordpress.MediaBodyContract, Source: wordpress.Hash([]byte(before.Fields.Content))},
			Media: &wordpress.ReleaseMedia{Manifest: a.manifest, Operations: ops}}
	}
	send := func(cmd wordpress.ReleaseCommand) error {
		raw, _ := json.Marshal(cmd)
		now := time.Now()
		return client.SendRelease(ctx, cmd, raw, "isolated-rich-post", now, now.Add(7*time.Second))
	}
	read := func(t *testing.T, cmd wordpress.ReleaseCommand) wordpress.ReleaseObject {
		t.Helper()
		raw, _ := json.Marshal(cmd)
		receipt, err := client.LookupRelease(ctx, cmd.Grant.ID)
		if err != nil || !receipt.Matches(cmd, raw) || receipt.PostProcessing != "complete" {
			t.Fatalf("no completed release receipt: %+v %v", receipt, err)
		}
		object, err := client.ReadMediaReleaseObject(ctx, id, receipt.ObjectID, path)
		if err != nil || !object.Fields.Equal(cmd.Fields) || object.Version != receipt.Version ||
			object.RevisionID != receipt.RevisionID || receipt.RevisionID > 0 && object.RevisionFields != receipt.After {
			t.Fatalf("independent media-aware object readback: %+v %v", object, err)
		}
		if cmd.Grant.Action != wordpress.StageDraft {
			page, err := client.ProbeReleasedPage(ctx, path, false)
			page.VerifyMediaBody(cmd.Fields.Content)
			if err != nil || page.BodyStatus != "matched" {
				t.Fatalf("independent published body readback: %+v %v", page, err)
			}
		}
		return object
	}
	firstOps := []string{hero.ID, supporting.ID}
	var published wordpress.ReleaseObject
	if !t.Run("DraftPublishAndFeaturedCAS", func(t *testing.T) {
		fields := publishedBody
		fields.Status = "draft"
		foreign := command(newApproval(), wordpress.StageDraft, wordpress.ReleaseObject{}, fields, "", firstOps)
		if err := send(foreign); !errors.Is(err, wordpress.ErrConflict) {
			t.Fatalf("foreign manifest accepted another approval's attachments: %v", err)
		}
		draft := command(first, wordpress.StageDraft, wordpress.ReleaseObject{}, fields, "", firstOps)
		if err := send(draft); err != nil {
			t.Fatal(err)
		}
		object := read(t, draft)
		publish := command(first, wordpress.PublishDraft, object, publishedBody, draft.Grant.ID, firstOps)
		wpFixtureCLI(t, "post", "meta", "update", strconv.FormatInt(object.ID, 10), "_thumbnail_id", strconv.FormatInt(supporting.AttachmentID, 10))
		if err := send(publish); !errors.Is(err, wordpress.ErrConflict) {
			t.Fatalf("stale featured image CAS was accepted: %v", err)
		}
		wpFixtureCLI(t, "post", "meta", "update", strconv.FormatInt(object.ID, 10), "_thumbnail_id", strconv.FormatInt(hero.AttachmentID, 10))
		if err := send(publish); err != nil {
			t.Fatal(err)
		}
		published = read(t, publish)
		if err := send(publish); err != nil {
			t.Fatal(err)
		}
		if replay := read(t, publish); replay.ID != published.ID || replay.RevisionID != published.RevisionID {
			t.Fatal("publish replay created a second revision")
		}
		if filename := os.Getenv("ARTEX_WP_FIXTURE_RICH_COMMAND"); filename != "" {
			raw, _ := json.Marshal(publish)
			if err := os.WriteFile(filename, raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}) {
		return
	}
	t.Run("UpdateAndConditionalRestore", func(t *testing.T) {
		changed := publishedBody
		changed.FeaturedMedia = &replacement.AttachmentID
		changed.Content = banner + "\n\n" + image(replacement) + strings.TrimPrefix(body, banner)
		operations := []string{replacement.ID}
		update := command(second, wordpress.UpdateReleased, published, changed, "", operations)
		if err := send(update); err != nil {
			t.Fatal(err)
		}
		current := read(t, update)
		restore := command(second, wordpress.RestoreRelease, current, publishedBody, update.Grant.ID, operations)
		if err := send(restore); err != nil {
			t.Fatal(err)
		}
		result := read(t, restore)
		if !result.Fields.Equal(published.Fields) || result.Author != id.User {
			t.Fatal("conditional restore failed to preserve body, featured image, or author")
		}
	})
}
