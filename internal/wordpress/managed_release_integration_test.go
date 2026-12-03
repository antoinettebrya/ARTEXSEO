package wordpress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestWordPressR604ManagedBridge(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_MANAGED_REQUIRED") != "1" {
		t.Skip("requires the managed post/page phase of integrations/wordpress/test/isolated.sh")
	}
	const origin, site = "https://wp.r4.test", "wp-fixture"
	ctx := t.Context()
	credential := Credential{Login: "fixture-release", Signing: os.Getenv("ARTEX_WP_FIXTURE_KEY"),
		Password: strings.TrimSpace(string(managedFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))}
	transport := newManagedFixtureTransport(t)
	client, err := New(origin, site, credential, transport)
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := client.GetSiteIdentity(ctx)
	if err != nil || enrolled.RemoteID != os.Getenv("ARTEX_WP_FIXTURE_ID") {
		t.Fatalf("isolated identity: %+v %v", enrolled, err)
	}
	connectionID := uuid.NewString()
	id, err := client.GetReleaseIdentity(ctx, enrolled)
	if err != nil || id.Inventory != InventoryContract || id.ManagedUpdate != ManagedPublishContract ||
		!id.AllowsManagedUpdate("post", "/articles/managed-post/", false, true) ||
		!id.AllowsManagedUpdate("page", "/services/managed-page/", true, true) ||
		id.AllowsManagedUpdate("page", "/services-old/managed-page/", false, false) {
		t.Fatalf("managed identity: %+v %v", id, err)
	}
	var seed map[string]int64
	if err := json.Unmarshal([]byte(managedFixtureCLI(t, "eval", `
$fixture_body = <<<'BODY'
<!-- wp:heading -->
<h2 class="wp-block-heading">改善服务</h2>
<!-- /wp:heading -->

<!-- wp:paragraph -->
<p>了解<a href="/link-target/"><strong>现有服务</strong></a>，阅读原文。</p>
<!-- /wp:paragraph -->

<!-- wp:separator -->
<hr class="wp-block-separator has-alpha-channel-opacity"/>
<!-- /wp:separator -->

<!-- wp:list -->
<ul class="wp-block-list">
<!-- wp:list-item -->
<li>服务一</li>
<!-- /wp:list-item -->
<!-- wp:list-item -->
<li>服务二</li>
<!-- /wp:list-item -->
</ul>
<!-- /wp:list -->

<!-- wp:image {"id":97,"sizeSlug":"full"} -->
<figure class="wp-block-image size-full"><img src="https://wp.r4.test/wp-content/uploads/managed-fixture.png" alt="现有说明" class="wp-image-97"/><figcaption class="wp-element-caption">旧图注</figcaption></figure>
<!-- /wp:image -->
BODY;
$image = imagecreatetruecolor(8, 8);
imagefill($image, 0, 0, imagecolorallocate($image, 70, 140, 200));
ob_start(); imagepng($image); $upload = wp_upload_bits('managed-fixture.png', null, ob_get_clean());
if ($upload['error']) { WP_CLI::error($upload['error']); }
$media = wp_insert_attachment(array('post_title'=>'Managed fixture', 'post_mime_type'=>'image/png', 'post_status'=>'inherit', 'post_author'=>1), $upload['file']);
$fixture_body = str_replace(array('"id":97', 'wp-image-97', 'https://wp.r4.test/wp-content/uploads/managed-fixture.png'),
    array('"id":'.$media, 'wp-image-'.$media, esc_attr($upload['url'])), $fixture_body);
$new = static function (string $kind, string $slug, int $parent = 0, string $status = 'publish', string $password = '') use ($fixture_body): int {
    return wp_insert_post(array('post_type'=>$kind, 'post_name'=>$slug, 'post_title'=>$slug, 'post_content'=>$fixture_body,
        'post_status'=>$status, 'post_password'=>$password, 'post_author'=>1, 'post_parent'=>$parent));
};
$parent = $new('page', 'services');
$page = $new('page', 'managed-page', $parent);
$post = $new('post', 'managed-post');
wp_update_post(array('ID'=>$post, 'post_title'=>'[原始] managed-post'));
update_post_meta($page, '_thumbnail_id', $media);
update_post_meta($post, '_thumbnail_id', $media);
$protected = $new('page', 'managed-password', $parent, 'publish', 'private-fixture-only');
$draft = $new('post', 'managed-draft', 0, 'draft');
for ($n = 0; $n < 15; $n++) { $new('page', 'catalog-fixture-' . $n, $parent); }
echo wp_json_encode(compact('page', 'post', 'protected', 'draft', 'media'));
`)), &seed); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"page", "post", "protected", "draft", "media"} {
		if seed[key] < 1 {
			t.Fatalf("missing fixture object %s", key)
		}
	}
	// The WordPress inventory watermark excludes the in-progress second.
	managedFixtureCLI(t, "eval", "sleep(1);")
	var inventory InventoryPage
	t.Run("SignedKeysetInventory", func(t *testing.T) {
		var cursor InventoryCursor
		seen := map[int64]InventoryItem{}
		pages := 0
		for {
			inventory, err = client.ReadInventory(ctx, id, cursor, 7)
			if err != nil {
				t.Fatal(err)
			}
			pages++
			for _, item := range inventory.Items {
				if _, ok := seen[item.ID]; ok {
					t.Fatalf("duplicate inventory ID %d", item.ID)
				}
				seen[item.ID] = item
			}
			if inventory.Complete {
				break
			}
			cursor = *inventory.Next
		}
		if pages < 3 || seen[seed["page"]].Path != "/services/managed-page/" || seen[seed["post"]].Path != "/articles/managed-post/" ||
			seen[seed["page"]].Capability != "managed_update" || seen[seed["post"]].Capability != "managed_update" ||
			seen[seed["protected"]].ID != 0 || seen[seed["draft"]].ID != 0 {
			t.Fatalf("inventory scope and pagination: pages=%d, page=%+v, post=%+v", pages, seen[seed["page"]], seen[seed["post"]])
		}
	})
	if t.Failed() {
		return
	}
	for _, target := range []struct{ kind, path string }{{"post", "/articles/managed-post/"}, {"page", "/services/managed-page/"}} {
		t.Run(target.kind, func(t *testing.T) {
			author, err := client.ReadManagedReleaseObject(ctx, id, target.kind, seed[target.kind], target.path)
			if err != nil || author.Author != 1 || author.Author == id.User || author.Fields.FeaturedMedia == nil ||
				*author.Fields.FeaturedMedia != seed["media"] || target.kind == "post" && author.Fields.Title != "[原始] managed-post" {
				t.Fatalf("managed author and native read: %+v, %v", author, err)
			}
			body, err := InspectManagedBody(author.Fields.Content)
			if err != nil || len(body.Slots) != 5 || body.Slots[2].Kind != "protected" || body.Slots[3].Kind != "list" || body.Slots[4].Kind != "image" {
				t.Fatalf("managed source: %+v, %v", body, err)
			}
			command := func(current ReleaseObject, next ReleaseFields, action string) ReleaseCommand {
				now := time.Now().UTC().Truncate(time.Second)
				g := Grant{ID: uuid.NewString(), Contract: ReleaseGrant, Approval: uuid.NewString(), ApprovalVersion: 1,
					Task: uuid.NewString(), PageAdmission: uuid.NewString(), Proposal: uuid.NewString(), ProposalRevision: 1,
					Policy: uuid.NewString(), PolicyRevision: 1, ContentHash: next.Hash(), SourceHash: current.Fields.Hash(),
					QAHash: Hash([]byte("独立审核")), Site: id.Site, Remote: id.Remote, Connection: connectionID,
					ConnectionRevision: 1, Capability: id.Revision, ObjectType: target.kind, ObjectID: current.ID,
					ObjectVersion: current.Version, Before: current.Fields.Hash(), After: next.Hash(), Action: action,
					Issued: now, Expires: now.Add(2 * time.Minute)}
				g.Key = Hash([]byte(g.ID))
				return ReleaseCommand{Contract: ManagedPublishContract, Grant: g, Path: target.path, Fields: next,
					Body: &ReleaseBody{Contract: ManagedBodyContract, Source: Hash([]byte(current.Fields.Content))}}
			}
			send := func(cmd ReleaseCommand) ([]byte, error) {
				raw, marshalErr := json.Marshal(cmd)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				now := time.Now()
				return raw, client.SendRelease(ctx, cmd, raw, "isolated-managed-fence", now, now.Add(7*time.Second))
			}
			current := author
			var lastUpdate ReleaseCommand
			var priorFields ReleaseFields
			for round := 1; round <= 2; round++ {
				line, alt, caption := fmt.Sprintf("第 %d 轮补充", round), fmt.Sprintf("图片说明 %d", round), fmt.Sprintf("图注 %d", round)
				next := current.Fields
				next.Content, err = ApplyManagedBody(current.Fields.Content, []ManagedBodyEdit{
					{ID: "slot-2", HTML: `<strong>` + line + `</strong>，见<a href="/link-target/">服务资料</a>。`},
					{ID: "slot-4", Items: []string{"保留服务", line}}, {ID: "slot-5", Alt: &alt, Caption: &caption},
				})
				if err != nil || !strings.Contains(next.Content, `<hr class="wp-block-separator has-alpha-channel-opacity"/>`) {
					t.Fatalf("compile with retained separator: %v", err)
				}
				if target.kind == "page" {
					next.Title = "服务页面 " + line
				}
				cmd := command(current, next, UpdateReleased)
				if round == 1 {
					wrong := cmd
					badHash := *cmd.Body
					badHash.Source = Hash([]byte("outdated source"))
					wrong.Body = &badHash
					if _, err := send(wrong); !errors.Is(err, ErrConflict) {
						t.Fatalf("stale body hash accepted: %v", err)
					}
					wrong = cmd
					wrong.Fields.Content = strings.Replace(wrong.Fields.Content, "managed-fixture.png", "other.png", 1)
					wrong.Grant.After = wrong.Fields.Hash()
					if _, err := send(wrong); !errors.Is(err, ErrConflict) {
						t.Fatalf("replacement of unapproved image URL accepted: %v", err)
					}
					if target.kind == "post" {
						wrong = cmd
						wrong.Fields.Title = "title outside Bridge field scope"
						wrong.Grant.After = wrong.Fields.Hash()
						if _, err := send(wrong); !errors.Is(err, ErrConflict) {
							t.Fatalf("title outside rule accepted: %v", err)
						}
					}
					transport.drop.Store(true)
				}
				raw, err := send(cmd)
				if round == 1 && !errors.Is(err, ErrRemote) || round == 2 && err != nil {
					t.Fatalf("managed dispatch round %d: %v", round, err)
				}
				receipt, err := client.LookupRelease(ctx, cmd.Grant.ID)
				if err != nil || !receipt.Matches(cmd, raw) || receipt.PostProcessing != "complete" {
					t.Fatalf("typed receipt: %+v, %v", receipt, err)
				}
				priorFields, lastUpdate = current.Fields, cmd
				current, err = client.ReadManagedReleaseObject(ctx, id, target.kind, current.ID, target.path)
				if err != nil || current.Author != author.Author || !current.Fields.Equal(next) || current.Version != receipt.Version ||
					current.RevisionFields != next.Hash() || current.RevisionID != receipt.RevisionID {
					t.Fatalf("current typed revision or immutable author mismatch: %+v %v", current, err)
				}
				public, err := client.ProbeReleasedPage(ctx, target.path, false)
				public.VerifyManagedBody(current.Fields.Content)
				if err != nil || public.BodyStatus != "matched" {
					t.Fatalf("public managed comparison: %+v %v", public, err)
				}
				if round == 1 {
					if _, err := send(cmd); err != nil {
						t.Fatalf("idempotent operation replay: %v", err)
					}
					after, err := client.LookupRelease(ctx, cmd.Grant.ID)
					if err != nil || after.RevisionID != receipt.RevisionID {
						t.Fatalf("operation replay created a new revision: %+v %v", after, err)
					}
				}
				if output := os.Getenv("ARTEX_WP_FIXTURE_MANAGED_COMMAND"); output != "" && target.kind == "page" && round == 2 {
					if err := os.WriteFile(output, raw, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if target.kind == "page" {
				restore := command(current, priorFields, RestoreRelease)
				restore.Grant = lastUpdate.Grant
				restore.Grant.ID = uuid.NewString()
				restore.Grant.Action = RestoreRelease
				restore.Grant.Key = Hash([]byte(restore.Grant.ID))
				restore.Grant.ObjectVersion = current.Version
				restore.Grant.Before, restore.Grant.After = current.Fields.Hash(), priorFields.Hash()
				restore.Parent = lastUpdate.Grant.ID
				if _, err := send(restore); err != nil {
					t.Fatalf("managed conditional restore: %v", err)
				}
				back, err := client.ReadManagedReleaseObject(ctx, id, target.kind, current.ID, target.path)
				if err != nil || !back.Fields.Equal(priorFields) || back.RevisionID <= current.RevisionID || back.Author != author.Author {
					t.Fatalf("restored typed object mismatch: %+v %v", back, err)
				}
			}
		})
	}
	t.Run("IncrementalInventory", func(t *testing.T) {
		managedFixtureCLI(t, "eval", "sleep(1);")
		page, err := client.ReadInventory(ctx, id, InventoryCursor{ModifiedSince: inventory.SnapshotAt}, 50)
		if err != nil || !page.Complete || len(page.Items) != 2 || page.Items[0].ID != seed["page"] || page.Items[1].ID != seed["post"] {
			t.Fatalf("incremental managed changes: %+v, %v", page, err)
		}
	})
}

type managedFixtureTransport struct {
	base *http.Transport
	drop atomic.Bool
}

func (t *managedFixtureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err == nil && request.Method == http.MethodPost && request.URL.Path == "/wp-json/artexseo/v3/releases" &&
		response.StatusCode == http.StatusCreated && t.drop.Swap(false) {
		response.Body.Close()
		return nil, errors.New("isolated response dropped after commit")
	}
	return response, err
}

func newManagedFixtureTransport(t *testing.T) *managedFixtureTransport {
	t.Helper()
	address := os.Getenv("ARTEX_WP_FIXTURE_ADDR")
	host, _, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("managed fixture requires a loopback address")
	}
	ca := x509.NewCertPool()
	if !ca.AppendCertsFromPEM(managedFixtureFile(t, "ARTEX_WP_FIXTURE_CERT")) {
		t.Fatal("invalid managed fixture TLS CA")
	}
	base := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, destination string) (net.Conn, error) {
			if destination != "wp.r4.test:443" {
				return nil, ErrInvalid
			}
			return (&net.Dialer{}).DialContext(ctx, network, address)
		}}
	t.Cleanup(base.CloseIdleConnections)
	return &managedFixtureTransport{base: base}
}

func managedFixtureFile(t *testing.T, key string) []byte {
	t.Helper()
	content, err := os.ReadFile(os.Getenv(key))
	if err != nil {
		t.Fatal(key, "fixture unavailable")
	}
	return content
}

func managedFixtureCLI(t *testing.T, args ...string) string {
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
