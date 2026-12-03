package wordpress

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestWordPressR604TemplateSources(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_TEMPLATE_REQUIRED") != "1" {
		t.Skip("requires the isolated WordPress template fixture")
	}
	const site, origin = "wp-fixture", "https://wp.r4.test"
	ctx := t.Context()
	client, err := New(origin, site, Credential{Login: "fixture-release", Signing: os.Getenv("ARTEX_WP_FIXTURE_KEY"),
		Password: strings.TrimSpace(string(managedFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))},
		templateFixtureTransport{inner: newManagedFixtureTransport(t), t: t})
	if err != nil {
		t.Fatal(err)
	}
	identity := func(t *testing.T) ReleaseIdentity {
		t.Helper()
		enrolled, err := client.GetSiteIdentity(ctx)
		if err != nil {
			t.Fatal(err)
		}
		id, err := client.GetReleaseIdentity(ctx, enrolled)
		if err != nil || id.TemplateDiscovery != TemplateDiscoveryContract || !ValidHash(id.TemplateRevision) {
			t.Fatalf("template capability identity: %+v, %v", id, err)
		}
		return id
	}
	read := func(t *testing.T, id ReleaseIdentity, path string) TemplateEvidence {
		t.Helper()
		out, err := client.DiscoverActiveTemplate(ctx, id, path)
		if err != nil || out.Status != "resolved" {
			t.Fatalf("active template %s: %+v, %v", path, out, err)
		}
		return out
	}
	managedFixtureCLI(t, "eval", `
$root = get_theme_root();
mkdir($root . '/artex-source-parent');
mkdir($root . '/artex-source-child');
mkdir($root . '/artex-source-child/assets');
file_put_contents($root . '/artex-source-parent/style.css', "/*\nTheme Name: ARTEX Source Parent\nVersion: 1.1\n*/\n");
file_put_contents($root . '/artex-source-child/style.css', "/*\nTheme Name: ARTEX Source Child\nTemplate: artex-source-parent\nVersion: 1.2\n*/\n@import url('assets/imported.css');\n");
file_put_contents($root . '/artex-source-child/assets/imported.css', 'body{margin:0}');
$layout = '<?php get_header(); ?><main>活动模板</main><?php get_footer();';
file_put_contents($root . '/artex-source-parent/index.php', $layout);
file_put_contents($root . '/artex-source-parent/front-page.php', $layout . "\n// 真实首页\n");
file_put_contents($root . '/artex-source-parent/home.php', $layout . "\n// 博客索引\n");
file_put_contents($root . '/artex-source-parent/header.php', '<?php include __DIR__ . "/navigation.php"; ?><header>父主题页头</header><link rel="stylesheet" href="<?= esc_url(get_stylesheet_uri()) ?>">');
$menu = wp_create_nav_menu('Observed classic navigation');
if (is_wp_error($menu)) { WP_CLI::error($menu); }
wp_update_nav_menu_item($menu, 0, array('menu-item-title'=>'首页','menu-item-url'=>home_url('/'),'menu-item-status'=>'publish'));
file_put_contents($root . '/artex-source-parent/navigation.php', '<?php wp_nav_menu(array("menu" => "Observed classic navigation"));');
file_put_contents($root . '/artex-source-child/footer.php', '<footer>子主题页尾</footer>');
file_put_contents($root . '/artex-source-child/alternate.php', $layout . "\n// 过滤选择\n");
file_put_contents($root . '/artex-source-child/functions.php', '<?php add_filter("template_include", static function($file) {return is_page("filtered-route") ? __DIR__ . "/alternate.php" : $file;}, PHP_INT_MAX);');
wp_clean_themes_cache();
$home = wp_insert_post(array('post_type'=>'page','post_status'=>'publish','post_title'=>'静态首页','post_name'=>'real-home'));
$blog = wp_insert_post(array('post_type'=>'page','post_status'=>'publish','post_title'=>'博客','post_name'=>'blog-index'));
wp_insert_post(array('post_type'=>'page','post_status'=>'publish','post_title'=>'过滤模板','post_name'=>'filtered-route'));
update_option('show_on_front', 'page');
update_option('page_on_front', $home);
update_option('page_for_posts', $blog);
`)
	managedFixtureCLI(t, "theme", "activate", "artex-source-child")
	var classic ReleaseIdentity
	if !t.Run("RealClassicThemeResolution", func(t *testing.T) {
		classic = identity(t)
		out := read(t, classic, "/")
		if out.Context != "static_front_page" || out.ObjectType != "page" || out.ObjectID < 1 || out.Theme != "artex-source-child" ||
			out.ThemeVersion != "1.2" || out.ParentTheme != "artex-source-parent" || out.ParentVersion != "1.1" ||
			out.Source.Theme != out.ParentTheme || out.Source.RelativePath != "front-page.php" ||
			!slices.ContainsFunc(out.Parts, func(p TemplateSource) bool { return p.Role == "header" && p.Theme == out.ParentTheme }) ||
			!slices.ContainsFunc(out.Parts, func(p TemplateSource) bool { return p.Role == "navigation" && p.RelativePath == "navigation.php" }) ||
			!slices.ContainsFunc(out.Parts, func(p TemplateSource) bool { return p.Kind == "classic_menu" && p.TermID > 0 }) ||
			!slices.ContainsFunc(out.Parts, func(p TemplateSource) bool { return p.Role == "footer" && p.Theme == out.Theme }) ||
			!slices.ContainsFunc(out.Parts, func(p TemplateSource) bool {
				return p.Kind == "classic_css" && p.Adapter == "classic_theme" && p.Theme == out.Theme && p.RelativePath == "style.css"
			}) ||
			!slices.ContainsFunc(out.Parts, func(p TemplateSource) bool {
				return p.Kind == "classic_css" && p.RelativePath == "assets/imported.css" && p.Hash == Hash([]byte("body{margin:0}"))
			}) ||
			!slices.ContainsFunc(out.Parts, func(p TemplateSource) bool {
				return p.Kind == "classic_php" && p.Role == "include" && p.RelativePath == "functions.php"
			}) {
			t.Fatalf("classic native source and dependencies: %+v", out)
		}
		blog := read(t, classic, "/blog-index/")
		if blog.Context != "posts_index" || blog.Source.RelativePath != "home.php" || blog.ObjectID == out.ObjectID {
			t.Fatalf("blog index source: %+v", blog)
		}
		filtered := read(t, classic, "/filtered-route/")
		if filtered.Source.RelativePath != "alternate.php" || filtered.Source.Theme != out.Theme {
			t.Fatalf("real template_include selection: %+v", filtered)
		}
		regular, _, err := client.publicGet(ctx, origin+"/")
		if err != nil || regular.Header.Get("X-ArtexSEO-Template-Proof") != "" || !strings.Contains(regular.Header.Get("Content-Type"), "text/html") {
			t.Fatalf("normal anonymous request was changed: %v, %v", regular, err)
		}
	}) {
		return
	}
	managedFixtureCLI(t, "eval", `
$root = get_theme_root() . '/artex-source-block';
mkdir($root);
mkdir($root . '/templates');
mkdir($root . '/parts');
file_put_contents($root . '/style.css', "/*\nTheme Name: ARTEX Source Block\nVersion: 2.0\n*/\n");
file_put_contents($root . '/theme.json', '{"version":3}');
$root_template = '<!-- wp:template-part {"slug":"header"} /--><!-- wp:paragraph --><p>主题文件首页</p><!-- /wp:paragraph --><!-- wp:template-part {"slug":"footer"} /-->';
file_put_contents($root . '/templates/index.html', $root_template);
file_put_contents($root . '/templates/front-page.html', $root_template);
file_put_contents($root . '/parts/header.html', '<!-- wp:navigation {"overlayMenu":"never"} --><!-- wp:navigation-link {"label":"首页","url":"/"} /--><!-- /wp:navigation --><!-- wp:template-part {"slug":"nested"} /-->');
file_put_contents($root . '/parts/nested.html', '<!-- wp:paragraph --><p>嵌套页头</p><!-- /wp:paragraph -->');
file_put_contents($root . '/parts/footer.html', '<!-- wp:paragraph --><p>站点页尾</p><!-- /wp:paragraph -->');
wp_clean_themes_cache();
`)
	managedFixtureCLI(t, "theme", "activate", "artex-source-block")
	t.Run("BlockDatabasePrecedenceAndNavigation", func(t *testing.T) {
		id := identity(t)
		if _, err := client.DiscoverActiveTemplate(ctx, classic, "/"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("retired classic capability accepted after activation: %v", err)
		}
		file := read(t, id, "/")
		if file.Source.Origin != "theme_file" || file.Source.RelativePath != "templates/front-page.html" || file.Source.Kind != "wp_template" ||
			!slices.ContainsFunc(file.Parts, func(p TemplateSource) bool { return p.RelativePath == "parts/nested.html" }) {
			t.Fatalf("active block source files: %+v", file)
		}
		t.Run("SignedFileSourceRead", func(t *testing.T) {
			testSignedBlockTemplateSource(t, client, id, file)
		})
		if os.Getenv("ARTEX_WP_FIXTURE_FILE_TEMPLATE_DEPLOY_REQUIRED") == "1" && !t.Run("FileBackedOverrideLifecycle", func(t *testing.T) {
			testFileBackedBlockTemplate(t, client, id, file)
		}) {
			return
		}
		ids := managedFixtureCLI(t, "eval", `
$theme = 'artex-source-block';
$navigation = wp_insert_post(array('post_type'=>'wp_navigation','post_status'=>'publish','post_title'=>'顶栏导航',
    'post_content'=>'<!-- wp:navigation-link {"label":"首页","url":"/"} /-->'));
$header = wp_insert_post(array('post_type'=>'wp_template_part','post_status'=>'publish','post_title'=>'数据库页头','post_name'=>'header',
    'post_content'=>'<!-- wp:navigation {"ref":'.$navigation.'} /--><!-- wp:template-part {"slug":"nested"} /-->'));
$styled = '<!-- wp:paragraph {"style":{"color":{"text":"#123456"},"spacing":{"padding":{"top":"12px"}},"typography":{"fontSize":"22px"}}} -->' .
    '<p class="has-text-color" style="color:#123456;padding-top:12px;font-size:22px">样式保留原文</p><!-- /wp:paragraph -->';
$front = wp_insert_post(array('post_type'=>'wp_template','post_status'=>'publish','post_title'=>'数据库首页','post_name'=>'front-page',
    'post_content'=>'<!-- wp:template-part {"slug":"header"} /--><!-- wp:paragraph --><p>数据库首页生效</p><!-- /wp:paragraph -->' . $styled . '<!-- wp:template-part {"slug":"footer"} /-->'));
foreach (array($header,$front) as $id) { wp_set_object_terms($id, $theme, 'wp_theme'); }
wp_set_object_terms($header, 'header', 'wp_template_part_area');
echo $front . ' ' . $header . ' ' . $navigation;
`)
		var objects []int64
		for _, raw := range strings.Fields(ids) {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			objects = append(objects, value)
		}
		if len(objects) != 3 {
			t.Fatalf("native template fixture IDs: %s", ids)
		}
		active := read(t, id, "/")
		if active.Source.Origin != "database" || active.Source.PostID != objects[0] || active.Source.Hash == file.Source.Hash ||
			active.Digest == file.Digest || !ValidHash(active.Source.EffectiveHash) ||
			!slices.ContainsFunc(active.Parts, func(p TemplateSource) bool { return p.Role == "header" && p.PostID == objects[1] }) ||
			!slices.ContainsFunc(active.Parts, func(p TemplateSource) bool { return p.Kind == "wp_navigation" && p.PostID == objects[2] }) ||
			!slices.ContainsFunc(active.Parts, func(p TemplateSource) bool { return p.RelativePath == "parts/nested.html" }) ||
			!slices.ContainsFunc(active.Parts, func(p TemplateSource) bool { return p.Role == "footer" && p.RelativePath == "parts/footer.html" }) {
			t.Fatalf("actual DB template and recursive dependencies: %+v", active)
		}
		t.Run("SignedDatabaseSourceRead", func(t *testing.T) {
			testSignedBlockTemplateSource(t, client, id, active)
		})
		if os.Getenv("ARTEX_WP_FIXTURE_TEMPLATE_DEPLOY_REQUIRED") == "1" {
			t.Run("NativeBlockTemplateApplyAndRestore", func(t *testing.T) {
				testNativeBlockTemplateDeployment(t, client, id, active)
			})
			t.Run("StyledAttributesLifecycle", func(t *testing.T) {
				testStyledBlockTemplateLifecycle(t, client, id, read(t, id, "/"))
			})
		}
	})
}

func testSignedBlockTemplateSource(t *testing.T, client Connector, identity ReleaseIdentity, evidence TemplateEvidence) {
	t.Helper()
	ctx := t.Context()
	checked, ruledOut := 0, false
	for _, part := range append([]TemplateSource{evidence.Source}, evidence.Parts...) {
		if part.RelativePath == "parts/nested.html" {
			_, err := client.ReadBlockTemplateSource(ctx, identity, part)
			if !errors.Is(err, ErrAuth) {
				t.Fatalf("unsigned approval scope returned private nested markup: %v", err)
			}
			ruledOut = true
		}
		if part.Role != "root" && part.Role != "header" {
			continue
		}
		packet, err := client.ReadBlockTemplateSource(ctx, identity, part)
		if err != nil || packet.Value == "" || packet.ThemeVersion != evidence.ThemeVersion || packet.Version != part.Revision ||
			Hash([]byte(packet.Value)) != part.Hash || packet.EffectiveHash != part.EffectiveHash || packet.Origin != part.Origin {
			t.Fatalf("scoped block source does not match active route evidence: kind=%s id=%s err=%v", part.Kind, part.BlockID, err)
		}
		wrong := part
		wrong.Revision = Hash([]byte("wrong active revision"))
		if _, err := client.ReadBlockTemplateSource(ctx, identity, wrong); !errors.Is(err, ErrConflict) {
			t.Fatalf("signed request returned a source outside the exact revision: %v", err)
		}
		checked++
	}
	foreign := identity
	foreign.Remote = uuid.NewString()
	if _, err := client.ReadBlockTemplateSource(ctx, foreign, evidence.Source); !errors.Is(err, ErrAuth) {
		t.Fatalf("source proof accepted for another WordPress installation: %v", err)
	}
	if checked != 2 || !ruledOut {
		t.Fatalf("source read coverage missing scoped root, header or unapproved dependency: checked=%d ruledOut=%v", checked, ruledOut)
	}
}

type templateFixtureTransport struct {
	inner http.RoundTripper
	t     *testing.T
}

func (transport templateFixtureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := transport.inner.RoundTrip(request)
	if err != nil || response.StatusCode < 400 || !strings.Contains(request.URL.Path, "/template-deployments") {
		return response, err
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		return nil, err
	}
	var failure struct{ Code string }
	if json.Unmarshal(body, &failure) == nil {
		transport.t.Logf("isolated template deployment WordPress status %d code %s", response.StatusCode, failure.Code)
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	return response, nil
}

func testNativeBlockTemplateDeployment(t *testing.T, client Connector, identity ReleaseIdentity, initial TemplateEvidence) {
	t.Helper()
	const origin = "https://wp.r4.test"
	ctx := t.Context()
	if !slices.Contains(identity.TemplateAdapters, TemplateBlockAdapter) {
		t.Fatalf("native block authorization absent: %+v", identity)
	}
	var targets []TemplateSource
	targets = append(targets, initial.Source)
	for _, source := range initial.Parts {
		if source.Kind == "wp_template_part" && source.Role == "header" && source.Origin == "database" {
			targets = append(targets, source)
		}
	}
	if len(targets) != 2 {
		t.Fatalf("active native root and header required: %+v", initial)
	}
	for _, target := range targets {
		t.Run(target.Kind, func(t *testing.T) {
			original := managedFixtureCLI(t, "post", "get", strconv.FormatInt(target.PostID, 10), "--field=post_content")
			if Hash([]byte(original)) != target.Hash {
				t.Fatalf("native block source changed for targeting: %+v", target)
			}
			addition := "\n\n<!-- wp:group -->\n<div class=\"wp-block-group\"><!-- wp:heading -->\n<h2 class=\"wp-block-heading\">结构更新验收</h2>\n<!-- /wp:heading --></div>\n<!-- /wp:group -->"
			after := original + addition
			patch := BlockTemplatePatch{Kind: target.Kind, BlockID: target.BlockID, PostID: target.PostID, SourceHash: target.Hash, Content: after}
			paths := []string{"/"}
			if target.Kind == "wp_template_part" {
				paths = append(paths, "/filtered-route/")
			}
			evidence := TemplateDeploymentEvidence{CodeQA: uuid.NewString(), VisualQA: uuid.NewString(), Checks: []string{"block_schema"},
				AffectedRoutes: paths}
			for _, path := range paths {
				for _, width := range []int{1440, 412} {
					evidence.Preview = append(evidence.Preview, TemplatePreviewProof{Path: path, Width: width,
						Hash: Hash([]byte(path + strconv.Itoa(width) + " isolated command proof"))})
				}
			}
			browser := os.Getenv("ARTEX_WP_FIXTURE_REQUIRE_BROWSER") == "1"
			if browser {
				seedBlockTemplatePreview(t, target.BlockID, after)
				evidence.Preview = runBlockTemplateBrowser(t, "preview", paths)
			}
			makeCommand := func(patch BlockTemplatePatch) TemplateDeployment {
				raw, err := json.Marshal(patch)
				if err != nil {
					t.Fatal(err)
				}
				return TemplateDeployment{Contract: TemplateDeploymentContract, Adapter: TemplateBlockAdapter, OperationID: uuid.NewString(),
					Site: identity.Site, Remote: identity.Remote, Capability: identity.Revision, Task: uuid.NewString(), PolicyRevision: 1,
					Theme: initial.Theme, ThemeVersion: initial.ThemeVersion, BaseVersion: target.Revision, TargetVersion: Hash([]byte(patch.Content)),
					Patch: string(raw), PatchHash: Hash(raw), Evidence: evidence, Deadline: time.Now().Add(2 * time.Minute)}
			}
			dispatch := func(command TemplateDeployment) error {
				now := time.Now()
				return client.SendTemplateDeployment(ctx, command, "isolated-native-template-fence", now, now.Add(7*time.Second))
			}
			wrong := patch
			wrong.Content = `<p>不可越过块模板合同</p>` + after
			if err := dispatch(makeCommand(wrong)); !errors.Is(err, ErrConflict) {
				t.Fatalf("unstructured candidate accepted: %v", err)
			}
			cmd := makeCommand(patch)
			if err := dispatch(cmd); err != nil {
				t.Fatalf("native %s deployment: %v", target.Kind, err)
			}
			receipt, err := client.LookupTemplateDeployment(ctx, cmd.OperationID)
			if err != nil || !receipt.Matches(cmd) || receipt.BeforeState != target.Hash || receipt.AfterVersion == receipt.BeforeVersion ||
				strings.Contains(string(receipt.Target), "private_restore") {
				t.Fatalf("native deployment receipt: %+v %v", receipt, err)
			}
			_, html, err := client.publicGet(ctx, origin+"/")
			if err != nil || !strings.Contains(string(html), "结构更新验收") {
				t.Fatalf("actual public template remained stale: %v", err)
			}
			if browser {
				runBlockTemplateBrowser(t, "active", paths)
			}
			if err := dispatch(cmd); err != nil {
				t.Fatalf("native template idempotent replay: %v", err)
			}
			unchanged, err := client.LookupTemplateDeployment(ctx, cmd.OperationID)
			if err != nil || unchanged.AfterVersion != receipt.AfterVersion {
				t.Fatalf("idempotent replay changed native version: %+v %v", unchanged, err)
			}
			stale := makeCommand(patch)
			if err := dispatch(stale); !errors.Is(err, ErrConflict) {
				t.Fatalf("stale base accepted after write: %v", err)
			}
			restore := makeCommand(BlockTemplatePatch{Kind: target.Kind, BlockID: target.BlockID, PostID: target.PostID, SourceHash: receipt.AfterState})
			restore.Task, restore.Parent = cmd.Task, cmd.OperationID
			restore.BaseVersion, restore.TargetVersion = receipt.AfterVersion, receipt.BeforeState
			if browser {
				seedBlockTemplatePreview(t, target.BlockID, original)
				restore.Evidence.Preview = runBlockTemplateBrowser(t, "restore-preview", paths)
			}
			if err := dispatch(restore); err != nil {
				t.Fatalf("conditional native template restore: %v", err)
			}
			back, err := client.LookupTemplateDeployment(ctx, restore.OperationID)
			_, html, publicErr := client.publicGet(ctx, origin+"/")
			if err != nil || !back.Matches(restore) || back.AfterState != target.Hash || publicErr != nil || strings.Contains(string(html), "结构更新验收") {
				t.Fatalf("conditional restore not independently visible: %+v, %v, %v", back, err, publicErr)
			}
			if browser {
				runBlockTemplateBrowser(t, "restored", paths)
			}
		})
	}
}

func runBlockTemplateBrowser(t *testing.T, mode string, paths []string) []TemplatePreviewProof {
	t.Helper()
	routes, err := json.Marshal(paths)
	if err != nil {
		t.Fatal(err)
	}
	output, err := exec.CommandContext(t.Context(), "node", "../../integrations/wordpress/test/block-template-browser.cjs", mode, string(routes)).CombinedOutput()
	var previews []TemplatePreviewProof
	if err != nil || json.Unmarshal(output, &previews) != nil || len(previews) != 2*len(paths) {
		t.Fatalf("native block Chromium %s failed: %s %v", mode, output, err)
	}
	return previews
}

func seedBlockTemplatePreview(t *testing.T, target, candidate string) {
	t.Helper()
	managedFixtureCLI(t, "eval", `
$target = base64_decode('`+base64.StdEncoding.EncodeToString([]byte(target))+`', true);
$candidate = base64_decode('`+base64.StdEncoding.EncodeToString([]byte(candidate))+`', true);
$base = get_theme_root() . '/artex-source-block';
$theme = 'artex-block-preview';
$preview = get_theme_root() . '/' . $theme;
if (!is_readable(WP_CONTENT_DIR . '/mu-plugins/artex-block-preview.php')) {
    WP_CLI::error('Isolated block preview plugin is missing or unreadable');
}
foreach (array($preview, $preview . '/templates', $preview . '/parts') as $directory) {
    if (!is_dir($directory) && !mkdir($directory)) { WP_CLI::error('Could not create isolated preview directory'); }
}
foreach (array('style.css','theme.json','templates/index.html','templates/front-page.html',
    'parts/header.html','parts/footer.html','parts/nested.html') as $file) {
    if (!copy($base . '/' . $file, $preview . '/' . $file)) { WP_CLI::error('Could not copy isolated preview template'); }
}
foreach (array('wp_template'=>'front-page','wp_template_part'=>'header') as $kind=>$slug) {
    $live = get_block_template('artex-source-block//' . $slug, $kind);
    $raw = $live->wp_id ? get_post_field('post_content', $live->wp_id, 'raw') : file_get_contents($base . '/' .
        ($kind === 'wp_template' ? 'templates/' : 'parts/') . $slug . '.html');
    if ($live->id === $target) { $raw = $candidate; }
    $existing = get_block_template($theme . '//' . $slug, $kind);
    $args = array('post_type'=>$kind,'post_status'=>'publish','post_title'=>'Isolated block preview','post_content'=>wp_slash($raw));
    $args = $existing && $existing->wp_id ? $args + array('ID'=>$existing->wp_id) : $args + array('post_name'=>'fixture-preview-' . $slug);
    $id = wp_insert_post($args, true);
    if (is_wp_error($id) || !$id) { WP_CLI::error('Could not seed isolated preview'); }
    wp_set_object_terms($id, $theme, 'wp_theme');
    global $wpdb;
    $wpdb->update($wpdb->posts, array('post_name'=>$slug), array('ID'=>$id));
    clean_post_cache($id);
}
wp_clean_themes_cache();
`)
}
