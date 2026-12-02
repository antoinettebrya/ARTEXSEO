package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/internal/wordpress"
)

func exerciseWPStructuredBody(t *testing.T, client wordpress.Connector, id wordpress.ReleaseIdentity,
	command func(string, wordpress.ReleaseObject, wordpress.ReleaseFields, string) wordpress.ReleaseCommand,
	send func(context.Context, wordpress.ReleaseCommand) error,
	read func(*testing.T, wordpress.ReleaseCommand) (wordpress.ReleaseObject, wordpress.ReleaseReceipt),
	assertRejected func(*testing.T, wordpress.ReleaseCommand, error)) {
	t.Helper()
	const nested = "/guides/how-to/r602-release/"
	const draftPath = "/guides/how-to/r602-draft/"
	before, proposal := releaseFixtureBodies(t)
	draft := wordpress.ReleaseFields{Title: before.Title, Content: proposal, Status: "draft"}
	open := command(wordpress.StageDraft, wordpress.ReleaseObject{}, draft, "")
	open.Path = "/guides/other/r602-draft/"
	assertRejected(t, open, wordpress.ErrConflict)
	open = command(wordpress.StageDraft, wordpress.ReleaseObject{}, draft, "")
	open.Path = draftPath
	if err := send(t.Context(), open); err != nil {
		t.Fatal(err)
	}
	created, _ := read(t, open)
	draft.Status = "publish"
	publish := command(wordpress.PublishDraft, created, draft, open.Grant.ID)
	publish.Path = draftPath
	if err := send(t.Context(), publish); err != nil {
		t.Fatal(err)
	}
	published, _ := read(t, publish)
	if published.URL != wpFixtureOrigin+draftPath {
		t.Fatalf("published outside the approved directory: %s", published.URL)
	}

	ctx := t.Context()
	objectID, err := strconv.ParseInt(wpFixtureCLI(t, "post", "create", "--post_status=publish", "--post_name=r602-release",
		fmt.Sprintf("--post_author=%d", id.User), "--post_title="+before.Title, "--post_content="+before.Content, "--porcelain"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	object, err := client.ReadReleaseObject(ctx, id, objectID, nested)
	if err != nil || object.Fields != before {
		t.Fatalf("read old native blocks: %+v %v", object, err)
	}
	verify := func(source string) {
		t.Helper()
		page, err := client.ProbeReleasedPage(ctx, nested, false)
		page.VerifyBody(source)
		if err != nil || page.Status != 200 || page.URL != wpFixtureOrigin+nested || page.BodyStatus != "matched" ||
			page.BodyComparison != "wordpress-structured-v1" || page.BodyTemplate != "articleBody" {
			t.Fatalf("semantic theme template readback: %+v, %v", page, err)
		}
	}
	verify(before.Content)
	after := before
	after.Content, err = wpPreserveReleaseBody(wpReleaseCapturedSource(before), before, proposal)
	if err != nil {
		t.Fatal(err)
	}
	proof := &wordpress.ReleaseBody{Contract: wordpress.BodyContract, Source: wordpress.Hash([]byte(before.Content))}
	for _, changed := range []string{
		proposal, strings.Replace(after.Content, "Keep item 30.", "Changed item.", 1),
		strings.Replace(after.Content, "Protected alternative", "Changed Alt", 1),
	} {
		fields := after
		fields.Content = changed
		unsafe := command(wordpress.UpdateReleased, object, fields, "")
		unsafe.Path, unsafe.Body = nested, proof
		assertRejected(t, unsafe, wordpress.ErrConflict)
	}
	flatten := after
	flatten.Content = proposal
	unsafe := command(wordpress.UpdateReleased, object, flatten, "")
	unsafe.Path = nested
	assertRejected(t, unsafe, wordpress.ErrConflict)
	update := command(wordpress.UpdateReleased, object, after, "")
	update.Path, update.Body = nested, proof
	if err := send(ctx, update); err != nil {
		t.Fatal(err)
	}
	revised, _ := read(t, update)
	verify(after.Content)
	if file := os.Getenv("ARTEX_WP_FIXTURE_BODY_COMMAND"); file != "" {
		raw, err := json.Marshal(update)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	restore := command(wordpress.RestoreRelease, revised, before, update.Grant.ID)
	restore.Path, restore.Body = nested, &wordpress.ReleaseBody{Contract: wordpress.BodyContract, Source: wordpress.Hash([]byte(after.Content))}
	if err := send(ctx, restore); err != nil {
		t.Fatal(err)
	}
	read(t, restore)
	verify(before.Content)
}
