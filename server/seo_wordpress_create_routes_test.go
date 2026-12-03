package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func TestWordPressR604CreateRoutes(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_MEDIA_REQUIRED") != "1" {
		t.Skip("requires the isolated WordPress media and create-route fixture")
	}
	ctx := t.Context()
	f := newWPFixture(t)
	credential := wordpress.Credential{Login: "fixture-release",
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD"))), Signing: f.credential.Signing}
	conn := f.connect(credential, os.Getenv("ARTEX_WP_FIXTURE_ID"), 0, 200)
	transport := &wpReleaseFixtureTransport{base: f.transport.base}
	client, err := wordpress.New(wpFixtureOrigin, wpFixtureSite, credential, transport)
	if err != nil {
		t.Fatal(err)
	}
	original := wpFixtureCLI(t, "option", "get", "permalink_structure")
	wpFixtureCLI(t, "rewrite", "structure", "/guides/%postname%/")
	defer wpFixtureCLI(t, "rewrite", "structure", original)
	const slug = "r604-topic-bridge-article"
	const path = "/guides/" + slug + "/"
	id, err := client.GetReleaseIdentity(ctx, conn.Profile.Identity)
	if err != nil || id.Permalink != "/guides/%postname%/" || len(id.CreateRules) != 1 ||
		!id.AllowsCreate(path) || id.AllowsCreate("/"+slug+"/") || id.AllowsCreate("/guides/unapproved-topic/") ||
		id.AllowsCreate("/guides/another/"+slug+"/") || id.AllowsCreate(strings.TrimSuffix(path, "/")) {
		t.Fatalf("create rules did not match the current WordPress permalink: %+v %v", id, err)
	}
	if occupied, err := client.CreateTargetOccupied(ctx, id, path); err != nil || occupied {
		t.Fatalf("available topic path was misclassified: %t %v", occupied, err)
	}
	const existingSlug = "r604-topic-existing-draft"
	wpFixtureCLI(t, "post", "create", "--post_name="+existingSlug, "--post_type=post", "--post_status=draft", "--post_title=Existing draft")
	if occupied, err := client.CreateTargetOccupied(ctx, id, "/guides/"+existingSlug+"/"); err != nil || !occupied {
		t.Fatalf("an existing assigned draft path was not blocked: %t %v", occupied, err)
	}
	approval, task, proposal, policy, admission := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	manifest := wordpress.Hash([]byte("approved topic image manifest"))
	data, err := base64.StdEncoding.DecodeString(wpFixtureCLI(t, "eval", `
$fixture_image=imagecreatetruecolor(320,240);
imagefill($fixture_image,0,0,imagecolorallocate($fixture_image,92,151,185));
ob_start(); imagewebp($fixture_image); echo base64_encode(ob_get_clean());
`))
	if err != nil {
		t.Fatal(err)
	}
	media := wordpress.MediaCommand{Contract: wordpress.MediaContract, ID: uuid.NewString(), Site: id.Site, Remote: id.Remote,
		Connection: conn.ID, ConnectionRevision: conn.Revision, Capability: id.Revision,
		Task: task, Approval: approval, ApprovalVersion: 1, Admission: admission, Path: path, Manifest: manifest,
		Asset: "topic-image", SHA256: wordpress.Hash(data), Width: 320, Height: 240, Alt: "隔离文章配图", Data: data}
	sendMedia := func(command wordpress.MediaCommand) ([]byte, error) {
		t.Helper()
		raw, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		return raw, client.SendMedia(ctx, command, raw, "isolated-topic-media", now, now.Add(7*time.Second))
	}
	unbound := media
	unbound.ID, unbound.Admission = uuid.NewString(), ""
	if _, err := sendMedia(unbound); !errors.Is(err, wordpress.ErrConflict) {
		t.Fatalf("dynamic path accepted media without a topic admission: %v", err)
	}
	rawMedia, err := sendMedia(media)
	if err != nil {
		t.Fatal(err)
	}
	asset, err := client.LookupMedia(ctx, media.ID)
	if err != nil || !asset.Matches(media, rawMedia) || client.VerifyImportedMedia(ctx, asset) != nil {
		t.Fatalf("topic media failed independent readback: %+v %v", asset, err)
	}
	image := fmt.Sprintf("<!-- wp:image {\"id\":%d,\"sizeSlug\":\"full\"} -->\n"+
		"<figure class=\"wp-block-image size-full\"><img src=\"%s\" alt=\"%s\" class=\"wp-image-%d\"/></figure>\n<!-- /wp:image -->",
		asset.AttachmentID, asset.URL, asset.Alt, asset.AttachmentID)
	fields := wordpress.ReleaseFields{Title: "隔离主题文章", Content: "<!-- wp:paragraph -->\n<p>已审核的主题正文。</p>\n<!-- /wp:paragraph -->\n\n" + image,
		Status: "draft", FeaturedMedia: &asset.AttachmentID}
	cmd := func(action string, before wordpress.ReleaseObject, after wordpress.ReleaseFields, parent string) wordpress.ReleaseCommand {
		now := time.Now().UTC().Truncate(time.Second)
		contract, grant, beforeHash := wordpress.MediaPublishContract, wordpress.ReleaseGrant, before.Fields.Hash()
		if action == wordpress.StageDraft {
			contract, grant, beforeHash = wordpress.MediaDraftContract, wordpress.DraftPermit, wordpress.FieldsHash(nil)
		}
		g := wordpress.Grant{ID: uuid.NewString(), Contract: grant, Approval: approval, ApprovalVersion: 1,
			Task: task, Admission: admission, Proposal: proposal, ProposalRevision: 1, Policy: policy, PolicyRevision: 1,
			ContentHash: wordpress.Hash([]byte("topic approved content")), SourceHash: wordpress.Hash([]byte("topic source evidence")),
			QAHash: wordpress.Hash([]byte("topic content QA")), Site: id.Site, Remote: id.Remote,
			Connection: conn.ID, ConnectionRevision: conn.Revision, Capability: id.Revision, ObjectType: "post",
			ObjectID: before.ID, ObjectVersion: before.Version, Before: beforeHash, After: after.Hash(),
			Action: action, Issued: now, Expires: now.Add(2 * time.Minute)}
		g.Key = wordpress.Hash([]byte(g.ID))
		return wordpress.ReleaseCommand{Contract: contract, Grant: g, Path: path, Parent: parent, Fields: after,
			Body:  &wordpress.ReleaseBody{Contract: wordpress.MediaBodyContract, Source: wordpress.Hash([]byte(before.Fields.Content))},
			Media: &wordpress.ReleaseMedia{Manifest: manifest, Operations: []string{media.ID}}}
	}
	send := func(command wordpress.ReleaseCommand) ([]byte, error) {
		t.Helper()
		raw, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		return raw, client.SendRelease(ctx, command, raw, "isolated-topic-release", now, now.Add(7*time.Second))
	}
	reject := func(command wordpress.ReleaseCommand) {
		t.Helper()
		if _, err := send(command); !errors.Is(err, wordpress.ErrConflict) {
			t.Fatalf("WordPress accepted a grant outside the creation scope: %v", err)
		}
		if _, err := client.LookupRelease(ctx, command.Grant.ID); !errors.Is(err, wordpress.ErrAbsent) {
			t.Fatalf("rejected grant unexpectedly left a remote receipt: %v", err)
		}
	}
	read := func(command wordpress.ReleaseCommand, raw []byte) wordpress.ReleaseObject {
		t.Helper()
		r, err := client.LookupRelease(ctx, command.Grant.ID)
		if err != nil || !r.Matches(command, raw) || r.PostProcessing != "complete" {
			t.Fatalf("incorrect topic receipt: %+v %v", r, err)
		}
		object, err := client.ReadMediaReleaseObject(ctx, id, r.ObjectID, path)
		if err != nil || !object.Fields.Equal(command.Fields) || object.Version != r.Version || object.RevisionID != r.RevisionID {
			t.Fatalf("topic object readback did not match receipt: %+v %v", object, err)
		}
		return object
	}
	withoutAdmission := cmd(wordpress.StageDraft, wordpress.ReleaseObject{}, fields, "")
	withoutAdmission.Grant.Admission = ""
	reject(withoutAdmission)
	outsideSlugRule := cmd(wordpress.StageDraft, wordpress.ReleaseObject{}, fields, "")
	outsideSlugRule.Path = "/guides/outside-topic-rule/"
	reject(outsideSlugRule)
	draft := cmd(wordpress.StageDraft, wordpress.ReleaseObject{}, fields, "")
	raw, err := send(draft)
	if err != nil {
		t.Fatal(err)
	}
	object := read(draft, raw)
	if occupied, err := client.CreateTargetOccupied(ctx, id, path); err != nil || !occupied {
		t.Fatalf("staging the draft did not reserve its remote path: %t %v", occupied, err)
	}
	fields.Status = "publish"
	wrongAdmission := cmd(wordpress.PublishDraft, object, fields, draft.Grant.ID)
	wrongAdmission.Grant.Admission = uuid.NewString()
	reject(wrongAdmission)
	publish := cmd(wordpress.PublishDraft, object, fields, draft.Grant.ID)
	transport.drop.Store(true)
	raw, err = send(publish)
	if !errors.Is(err, wordpress.ErrRemote) {
		t.Fatalf("fixture did not interrupt the response after publication: %v", err)
	}
	published := read(publish, raw)
	if _, err := send(publish); err != nil {
		t.Fatal(err)
	}
	if replay := read(publish, raw); replay.ID != published.ID || replay.RevisionID != published.RevisionID {
		t.Fatal("same release operation replay created another article or revision")
	}
	page, err := client.ProbeReleasedPage(ctx, path, false)
	page.VerifyMediaBody(fields.Content)
	if err != nil || page.BodyStatus != "matched" {
		t.Fatalf("public fixed directory page did not match the approved article: %+v %v", page, err)
	}
	triesToUpdate := cmd(wordpress.UpdateReleased, published, fields, "")
	triesToUpdate.Grant.Admission = ""
	triesToUpdate.Fields.Content = strings.Replace(fields.Content, "主题正文", "未授权更新", 1)
	triesToUpdate.Grant.After = triesToUpdate.Fields.Hash()
	reject(triesToUpdate)
	read(publish, raw)
	if posts := wpFixtureCLI(t, "post", "list", "--name="+slug, "--post_type=post", "--post_status=any", "--format=ids"); posts != strconv.FormatInt(published.ID, 10) {
		t.Fatal("topic route wrote more than one post")
	}
	if current, err := client.GetReleaseIdentity(ctx, conn.Profile.Identity); err != nil || current.Revision != id.Revision {
		t.Fatalf("registering a topic path changed the capability revision: %+v %v", current, err)
	}
}
