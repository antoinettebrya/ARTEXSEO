package wordpress

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestWordPressR604TemplateSources(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_TEMPLATE_REQUIRED") != "1" {
		t.Skip("requires the isolated WordPress template fixture")
	}
	const site, origin = "wp-fixture", "https://wp.r4.test"
	ctx := t.Context()
	client, err := New(origin, site, Credential{Login: "fixture-release", Signing: os.Getenv("ARTEX_WP_FIXTURE_KEY"),
		Password: strings.TrimSpace(string(managedFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))}, newManagedFixtureTransport(t))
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
file_put_contents($root . '/artex-source-parent/style.css', "/*\nTheme Name: ARTEX Source Parent\nVersion: 1.1\n*/\n");
file_put_contents($root . '/artex-source-child/style.css', "/*\nTheme Name: ARTEX Source Child\nTemplate: artex-source-parent\nVersion: 1.2\n*/\n");
$layout = '<?php get_header(); ?><main>活动模板</main><?php get_footer();';
file_put_contents($root . '/artex-source-parent/index.php', $layout);
file_put_contents($root . '/artex-source-parent/front-page.php', $layout . "\n// 真实首页\n");
file_put_contents($root . '/artex-source-parent/home.php', $layout . "\n// 博客索引\n");
file_put_contents($root . '/artex-source-parent/header.php', '<?php include __DIR__ . "/navigation.php"; ?><header>父主题页头</header>');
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
			!slices.ContainsFunc(out.Parts, func(p TemplateSource) bool { return p.Role == "footer" && p.Theme == out.Theme }) {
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
file_put_contents($root . '/parts/header.html', '<!-- wp:template-part {"slug":"nested"} /-->');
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
		ids := managedFixtureCLI(t, "eval", `
$theme = 'artex-source-block';
$navigation = wp_insert_post(array('post_type'=>'wp_navigation','post_status'=>'publish','post_title'=>'顶栏导航',
    'post_content'=>'<!-- wp:navigation-link {"label":"首页","url":"/"} /-->'));
$header = wp_insert_post(array('post_type'=>'wp_template_part','post_status'=>'publish','post_title'=>'数据库页头','post_name'=>'header',
    'post_content'=>'<!-- wp:navigation {"ref":'.$navigation.'} /--><!-- wp:template-part {"slug":"nested"} /-->'));
$front = wp_insert_post(array('post_type'=>'wp_template','post_status'=>'publish','post_title'=>'数据库首页','post_name'=>'front-page',
    'post_content'=>'<!-- wp:template-part {"slug":"header"} /--><!-- wp:paragraph --><p>数据库首页生效</p><!-- /wp:paragraph --><!-- wp:template-part {"slug":"footer"} /-->'));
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
	})
}
