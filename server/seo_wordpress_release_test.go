package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

const wpReleaseFixturePath = "/r504-release/"

type wpReleaseFixtureTransport struct {
	base                 http.RoundTripper
	drop                 atomic.Bool
	tamper               atomic.Bool
	timeoutAfterCommit   atomic.Bool
	interruptAfterCommit atomic.Pointer[func()]
	hideReceipts         atomic.Bool
	hideReadbacks        atomic.Bool
	holdPublicResponse   atomic.Pointer[string]
	failPublicOnce       atomic.Bool
	emptyAfterCommit     atomic.Bool
	clearAfterCommit     atomic.Bool
	posts                atomic.Int32
}

func (transport *wpReleaseFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	post := req.Method == http.MethodPost && req.URL.Path == "/wp-json/artexseo/v3/releases"
	if post {
		transport.posts.Add(1)
	}
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/wp-json/artexseo/v3/releases/") && transport.hideReceipts.Load() {
		return nil, context.DeadlineExceeded
	}
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/wp-json/artexseo/v3/objects/") && transport.hideReadbacks.Load() {
		return nil, context.DeadlineExceeded
	}
	if req.Method == http.MethodGet && req.URL.Path == "/r504-workflow/" {
		if transport.failPublicOnce.Swap(false) {
			return nil, context.DeadlineExceeded
		}
		if body := transport.holdPublicResponse.Load(); body != nil {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}},
				Request: req, Body: io.NopCloser(strings.NewReader(*body))}, nil
		}
	}
	if post && transport.tamper.Swap(false) {
		body, err := io.ReadAll(req.Body)
		req.Body.Close()
		var envelope map[string]json.RawMessage
		if err != nil || json.Unmarshal(body, &envelope) != nil {
			return nil, errors.New("invalid fixture envelope")
		}
		var payload string
		if err := json.Unmarshal(envelope["payload"], &payload); err != nil {
			return nil, err
		}
		envelope["payload"], _ = json.Marshal(payload + " ")
		body, _ = json.Marshal(envelope)
		req = req.Clone(req.Context())
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
	}
	res, err := transport.base.RoundTrip(req)
	if post && err == nil && res.StatusCode == http.StatusCreated {
		if transport.emptyAfterCommit.Swap(false) {
			body := `<html><head><title>Fixture publication</title></head><body><main><div class="entry-content"></div></main></body></html>`
			transport.holdPublicResponse.Store(&body)
			transport.clearAfterCommit.Store(true)
		} else if transport.clearAfterCommit.Swap(false) {
			transport.holdPublicResponse.Store(nil)
		}
		if interrupt := transport.interruptAfterCommit.Swap(nil); interrupt != nil {
			res.Body.Close()
			(*interrupt)()
			return nil, context.Canceled
		}
		if transport.timeoutAfterCommit.Swap(false) {
			transport.hideReceipts.Store(true)
			res.Body.Close()
			return nil, context.DeadlineExceeded
		}
	}
	if post && err == nil && transport.drop.Swap(false) {
		res.Body.Close()
		return nil, errors.New("isolated transport dropped a committed response")
	}
	return res, err
}

func TestWordPressR504(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_RELEASE_PASSWORD") == "" {
		if os.Getenv("ARTEX_WP_FIXTURE_RELEASE_REQUIRED") == "1" {
			t.Fatal("dedicated release user was not configured")
		}
		t.Skip("run the release phase of integrations/wordpress/test/isolated.sh")
	}
	f := newWPFixture(t)
	credential := wordpress.Credential{Login: "fixture-release",
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD"))),
		Signing:  f.credential.Signing}
	remote := os.Getenv("ARTEX_WP_FIXTURE_ID")
	conn := f.connect(credential, remote, 0, 200)
	transport := &wpReleaseFixtureTransport{base: f.transport.base}
	client, err := wordpress.New(wpFixtureOrigin, wpFixtureSite, credential, transport)
	if err != nil {
		t.Fatal(err)
	}
	id, err := client.GetReleaseIdentity(t.Context(), conn.Profile.Identity)
	if err != nil || id.Remote != remote || id.User != conn.Profile.Identity.UserID || len(id.Actions) != 4 {
		t.Fatalf("unverified V3 identity: %+v, %v", id, err)
	}
	t.Run("SharedWorkflowAndMonitoring", func(t *testing.T) {
		testSEOAutonomousWorkflow(t, true, &seoReleaseWorkflowFixture{transport: transport, credential: credential})
	})
	if !t.Failed() {
		t.Run("LocalizedPublicTypography", func(t *testing.T) {
			verifyLocalizedPublicTypography(t, client, id, transport)
		})
	}
	t.Run("SourceLineageWorkflow", func(t *testing.T) {
		testSEOAutonomousWorkflow(t, true, &seoReleaseWorkflowFixture{
			transport: &wpReleaseFixtureTransport{base: f.transport.base}, credential: credential, sourceUpdates: true,
		})
	})
	const paragraph = "<!-- wp:paragraph -->\n<p>%s</p>\n<!-- /wp:paragraph -->"
	fields := func(status, text string) wordpress.ReleaseFields {
		return wordpress.ReleaseFields{Title: "R5-04 isolated release", Content: strings.Replace(paragraph, "%s", text, 1), Status: status}
	}
	approval, proposal, policy, task := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	command := func(action string, before wordpress.ReleaseObject, after wordpress.ReleaseFields, parent string) wordpress.ReleaseCommand {
		now := time.Now().UTC().Truncate(time.Second)
		g := wordpress.Grant{ID: uuid.NewString(), Contract: wordpress.ReleaseGrant, Approval: approval, ApprovalVersion: 1,
			Task: task, Proposal: proposal, ProposalRevision: 1, Policy: policy, PolicyRevision: 1,
			ContentHash: wordpress.Hash([]byte("approved content")), SourceHash: wordpress.Hash([]byte("captured evidence")),
			QAHash: wordpress.Hash([]byte("reviewed")), Site: id.Site, Remote: id.Remote,
			Connection: conn.ID, ConnectionRevision: conn.Revision, Capability: id.Revision, ObjectType: "post",
			ObjectID: before.ID, ObjectVersion: before.Version, Before: before.Fields.Hash(), After: after.Hash(),
			Action: action, Issued: now, Expires: now.Add(2 * time.Minute)}
		g.Key = wordpress.Hash([]byte(g.ID))
		contract := wordpress.PublishContract
		if action == wordpress.StageDraft {
			contract, g.Contract, g.Before = wordpress.DraftContract, wordpress.DraftPermit, wordpress.FieldsHash(nil)
		}
		return wordpress.ReleaseCommand{Contract: contract, Grant: g, Path: wpReleaseFixturePath, Fields: after, Parent: parent}
	}
	send := func(ctx context.Context, cmd wordpress.ReleaseCommand) error {
		payload, err := json.Marshal(cmd)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		return client.SendRelease(ctx, cmd, payload, "dedicated-fixture-claim", now, now.Add(7*time.Second))
	}
	read := func(t *testing.T, cmd wordpress.ReleaseCommand) (wordpress.ReleaseObject, wordpress.ReleaseReceipt) {
		t.Helper()
		receipt, err := client.LookupRelease(t.Context(), cmd.Grant.ID)
		raw, _ := json.Marshal(cmd)
		if err != nil || !receipt.Matches(cmd, raw) || receipt.PostProcessing != "complete" {
			t.Fatalf("invalid remote receipt: %+v, %v", receipt, err)
		}
		post, err := client.ReadReleaseObject(t.Context(), id, receipt.ObjectID, cmd.Path)
		if err != nil || post.Fields != cmd.Fields || post.Version != receipt.Version || post.RevisionID != receipt.RevisionID {
			t.Fatalf("remote state failed independent readback: %+v, %v", post, err)
		}
		return post, receipt
	}
	assertRejected := func(t *testing.T, cmd wordpress.ReleaseCommand, want error) {
		t.Helper()
		if err := send(t.Context(), cmd); !errors.Is(err, want) {
			t.Fatalf("expected rejection %v, got %v", want, err)
		}
		if _, err := client.LookupRelease(t.Context(), cmd.Grant.ID); !errors.Is(err, wordpress.ErrAbsent) {
			t.Fatalf("rejected grant produced a receipt: %v", err)
		}
	}

	var draft, published wordpress.ReleaseObject
	var publish wordpress.ReleaseCommand
	t.Run("DraftAndResponseRecovery", func(t *testing.T) {
		cmd := command(wordpress.StageDraft, wordpress.ReleaseObject{}, fields("draft", "Original content."), "")
		wrong := cmd
		wrong.Grant.ID = uuid.NewString()
		wrong.Grant.Key = wordpress.Hash([]byte(wrong.Grant.ID))
		wrong.Grant.Remote = uuid.NewString()
		assertRejected(t, wrong, wordpress.ErrAuth)
		expired := cmd
		expired.Grant.ID = uuid.NewString()
		expired.Grant.Key = wordpress.Hash([]byte(expired.Grant.ID))
		expired.Grant.Issued = time.Now().UTC().Add(-2 * time.Minute)
		expired.Grant.Expires = expired.Grant.Issued.Add(time.Minute)
		assertRejected(t, expired, wordpress.ErrConflict)
		transport.tamper.Store(true)
		assertRejected(t, cmd, wordpress.ErrAuth)
		transport.drop.Store(true)
		if err := send(t.Context(), cmd); !errors.Is(err, wordpress.ErrRemote) {
			t.Fatalf("fixture did not lose the response: %v", err)
		}
		draft, _ = read(t, cmd)
		publish = command(wordpress.PublishDraft, draft, fields("publish", "Original content."), cmd.Grant.ID)
	})
	if draft.ID == 0 {
		return
	}
	t.Run("PermissionsPublishAndReplay", func(t *testing.T) {
		if status := wpReleaseFixtureREST(t, f.transport.base, credential.Login, credential.Password, draft.ID,
			map[string]string{"status": "publish"}); status != http.StatusForbidden {
			t.Fatalf("standard REST allowed direct publish or returned an unexpected error: %d", status)
		}
		t.Run("LifecycleAndPersistentCacheRecovery", func(t *testing.T) {
			verifyWPReleaseEffects(t, client, publish, draft.ID, send)
		})
		var receipt wordpress.ReleaseReceipt
		published, receipt = read(t, publish)
		if receipt.RevisionID == 0 || published.URL != wpFixtureOrigin+wpReleaseFixturePath {
			t.Fatal("publication revision or URL does not match the authorized object")
		}
		if err := send(t.Context(), publish); err != nil {
			t.Fatal(err)
		}
		if _, replay := read(t, publish); replay != receipt {
			t.Fatal("replay changed the remote receipt")
		}
		reworked := publish
		reworked.Fields = fields("publish", "Different content")
		reworked.Grant.After = reworked.Fields.Hash()
		if err := send(t.Context(), reworked); !errors.Is(err, wordpress.ErrConflict) {
			t.Fatalf("same ID with a different payload was not rejected: %v", err)
		}
		if status := wpReleaseFixtureREST(t, f.transport.base, credential.Login, credential.Password, published.ID,
			map[string]string{"title": "Unauthorized edit"}); status != http.StatusForbidden {
			t.Fatalf("standard REST allowed direct edit or returned an unexpected error: %d", status)
		}
		other, err := strconv.ParseInt(os.Getenv("ARTEX_WP_FIXTURE_OTHER"), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		for _, denied := range []struct {
			method string
			path   string
			body   any
		}{
			{http.MethodPost, "/wp/v2/posts/" + strconv.FormatInt(other, 10), map[string]string{"title": "Other author's draft"}},
			{http.MethodDelete, "/wp/v2/posts/" + strconv.FormatInt(draft.ID, 10) + "?force=true", nil},
			{http.MethodGet, "/wp/v2/plugins?context=edit", nil},
			{http.MethodGet, "/wp/v2/themes?context=edit", nil},
		} {
			if status := wpReleaseFixtureRequest(t, f.transport.base, credential.Login, credential.Password, denied.method, denied.path, denied.body); status != http.StatusForbidden {
				t.Fatalf("dedicated credential was not denied by %s %s: %d", denied.method, denied.path, status)
			}
		}
		if path := os.Getenv("ARTEX_WP_FIXTURE_RELEASE_COMMAND"); path != "" {
			raw, _ := json.Marshal(publish)
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
	})
	if published.ID == 0 {
		return
	}
	t.Run("ConcurrentCASAndConditionalRestoration", func(t *testing.T) {
		one := command(wordpress.UpdateReleased, published, fields("publish", "First update."), "")
		two := command(wordpress.UpdateReleased, published, fields("publish", "Second update."), "")
		type outcome struct {
			cmd wordpress.ReleaseCommand
			err error
		}
		out := make(chan outcome, 2)
		for _, cmd := range []wordpress.ReleaseCommand{one, two} {
			go func() { out <- outcome{cmd, send(t.Context(), cmd)} }()
		}
		a, b := <-out, <-out
		if a.err != nil {
			a, b = b, a
		}
		if a.err != nil || !errors.Is(b.err, wordpress.ErrConflict) {
			t.Fatalf("expected a single CAS winner: %v, %v", a.err, b.err)
		}
		after, _ := read(t, a.cmd)
		restore := command(wordpress.RestoreRelease, after, published.Fields, a.cmd.Grant.ID)
		if err := send(t.Context(), restore); err != nil {
			t.Fatal(err)
		}
		restored, _ := read(t, restore)
		if restored.RevisionID == published.RevisionID || restored.Fields != published.Fields {
			t.Fatal("conditional restoration did not preserve the known baseline with a fresh revision")
		}
		published = restored
	})
	t.Run("ManualEditBlocksStaleGrant", func(t *testing.T) {
		update := command(wordpress.UpdateReleased, published, fields("publish", "Stale proposal."), "")
		adminPass := strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_ADMIN")))
		if status := wpReleaseFixtureREST(t, f.transport.base, "fixture-admin", adminPass, published.ID,
			map[string]string{"content": fields("publish", "Manual editorial change.").Content}); status != http.StatusOK {
			t.Fatalf("fixture admin could not edit published object: %d", status)
		}
		assertRejected(t, update, wordpress.ErrConflict)
		current, err := client.ReadReleaseObject(t.Context(), id, published.ID, wpReleaseFixturePath)
		if err != nil || !strings.Contains(current.Fields.Content, "Manual editorial change.") {
			t.Fatal("stale grant overwrote the independent edit")
		}
		t.Log("isolated manual WordPress edit committed once")
	})
	t.Run("StructuredBodyAndDirectory", func(t *testing.T) {
		wpFixtureCLI(t, "rewrite", "structure", "/guides/how-to/%postname%/")
		defer wpFixtureCLI(t, "rewrite", "structure", "/%postname%/")
		id, err = client.GetReleaseIdentity(t.Context(), conn.Profile.Identity)
		if err != nil || len(id.Actions) != 4 || id.Body != wordpress.BodyContract {
			t.Fatalf("directory contract discovery: %+v %v", id, err)
		}
		exerciseWPStructuredBody(t, client, id, command, send, read, assertRejected)
	})
}

func verifyLocalizedPublicTypography(t *testing.T, client wordpress.Connector, identity wordpress.ReleaseIdentity, transport http.RoundTripper) {
	t.Helper()
	const path = "/r504-workflow/"
	post, err := strconv.ParseInt(wpFixtureCLI(t, "post", "list", "--name=r504-workflow", "--post_type=post", "--format=ids"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	object, err := client.ReadReleaseObject(t.Context(), identity, post, path)
	if err != nil || !strings.Contains(object.Fields.Content, "Wait... 12x34 --") {
		t.Fatalf("fixture lost its approved plain source: %v", err)
	}
	wpFixtureCLI(t, "option", "update", "WPLANG", "de_DE")
	defer wpFixtureCLI(t, "option", "update", "WPLANG", "en_US")
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, wpFixtureOrigin+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer reply.Body.Close()
	raw, err := io.ReadAll(reply.Body)
	rendered := html.UnescapeString(string(raw))
	if err != nil || reply.StatusCode != 200 || !strings.Contains(rendered, `lang="de"`) ||
		!strings.Contains(rendered, "Wait… 12×34 — A & B. 1990–1999 — Straße.") {
		t.Fatalf("expected German WordPress to run its normal typography filters: HTTP %d, %v", reply.StatusCode, err)
	}
	page, err := client.ProbeReleasedPage(t.Context(), path, false)
	page.VerifyBody(object.Fields.Content)
	if err != nil || page.BodyStatus != "matched" || page.BodyComparison != "wordpress-texturize-v1" {
		t.Fatalf("localized WordPress body verification: %+v, %v", page, err)
	}
}

func wpFixtureCLI(t *testing.T, args ...string) string {
	t.Helper()
	path := os.Getenv("ARTEX_WP_FIXTURE_RELEASE_CLI")
	if path == "" {
		t.Fatal("missing isolated WordPress CLI fixture")
	}
	out, err := exec.CommandContext(t.Context(), path, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("WordPress CLI %s: %s: %v", args[0], out, err)
	}
	return strings.TrimSpace(string(out))
}

func verifyWPReleaseEffects(t *testing.T, client wordpress.Connector, publish wordpress.ReleaseCommand, post int64,
	send func(context.Context, wordpress.ReleaseCommand) error) {
	t.Helper()
	count := wpFixtureCLI(t, "eval", fmt.Sprintf(`
$id = %d;
if (!wp_using_ext_object_cache() || get_post_status($id) !== 'draft' ||
    wp_get_post_categories($id) !== array((int)get_option('default_category'))) { WP_CLI::error('Draft or default category missing'); }
if (!touch(WP_CONTENT_DIR . '/artex-effects-hold')) { WP_CLI::error('Could not pause fixture post-processing'); }
echo get_category(get_option('default_category'))->count;
`, post))
	defer wpFixtureCLI(t, "eval", `$marker=WP_CONTENT_DIR . '/artex-effects-hold'; if (is_file($marker)) { unlink($marker); }`)
	if err := send(t.Context(), publish); err != nil {
		t.Fatal(err)
	}
	receipt, err := client.LookupRelease(t.Context(), publish.Grant.ID)
	if err != nil || receipt.PostProcessing != "pending" || receipt.ObjectID != post {
		t.Fatalf("expected committed receipt with pending post-processing: %+v %v", receipt, err)
	}
	wpFixtureCLI(t, "eval", fmt.Sprintf(`
global $wpdb;
$id = %d;
if ($wpdb->get_var($wpdb->prepare("SELECT post_status FROM $wpdb->posts WHERE ID=%%d",$id)) !== 'publish' ||
    get_post_status($id) !== 'draft') { WP_CLI::error('Committed SQL and persistent cache did not differ'); }
if (get_post_meta($id, '_artex_fixture_transition', false) !== array('new:draft')) {
    WP_CLI::error('Publish hooks ran before post-processing');
}
unlink(WP_CONTENT_DIR . '/artex-effects-hold');
`, post))
	wpFixtureCLI(t, "cron", "event", "run", "artexseo_release_effects_tick")
	wpFixtureCLI(t, "cron", "event", "run", "artexseo_release_effects_tick")
	base, err := strconv.Atoi(count)
	if err != nil {
		t.Fatalf("invalid baseline category count %q", count)
	}
	wpFixtureCLI(t, "eval", fmt.Sprintf(`
global $wpdb;
$id = %d;
if (get_post_status($id) !== 'publish' || (int)get_category(get_option('default_category'))->count !== %d ||
    get_post_meta($id, '_artex_fixture_transition', false) !== array('new:draft','draft:publish') ||
    get_post_meta($id, '_artex_fixture_save', false) !== array('insert','update') ||
    get_post_meta($id, '_artex_fixture_after', false) !== array('draft','publish') ||
    array_map('intval',array_keys(wp_get_post_revisions($id))) !== array(%d)) {
    WP_CLI::error('Recovered caches, category count, lifecycle or revision did not match');
}
$indexable = $wpdb->get_row($wpdb->prepare("SELECT permalink,post_status FROM {$wpdb->prefix}yoast_indexable
 WHERE object_type='post' AND object_id=%%d", $id));
if (!$indexable || $indexable->post_status !== 'publish' || $indexable->permalink !== get_permalink($id)) {
    WP_CLI::error('Yoast indexable did not observe the publish lifecycle');
}
`, post, base+1, receipt.RevisionID))
}

func wpReleaseFixtureREST(t *testing.T, transport http.RoundTripper, login, pass string, object int64, data any) int {
	t.Helper()
	return wpReleaseFixtureRequest(t, transport, login, pass, http.MethodPost, "/wp/v2/posts/"+strconv.FormatInt(object, 10), data)
}

func wpReleaseFixtureRequest(t *testing.T, transport http.RoundTripper, login, pass, method, path string, data any) int {
	t.Helper()
	body, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, wpFixtureOrigin+"/wp-json"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(login, pass)
	req.Header.Set("Content-Type", "application/json")
	res, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	io.Copy(io.Discard, res.Body)
	return res.StatusCode
}
