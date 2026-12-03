package wordpress

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestManagedRepairBodyClosesOriginalIssuesAndVerifiesPublicProjection(t *testing.T) {
	const source = `<!-- wp:heading {"level":4} -->
<h4 class="wp-block-heading">已有标题</h4>
<!-- /wp:heading -->

<!-- wp:paragraph -->
<p><a href="/gone/">失效资料</a>和<a href="">补充资料</a></p>
<!-- /wp:paragraph -->

<!-- wp:image {"id":7,"sizeSlug":"full"} -->
<figure class="wp-block-image size-full"><img src="https://site.example/sample.png" class="wp-image-7"/></figure>
<!-- /wp:image -->`
	missing := []string{"/gone/"}
	if got := ManagedBodyIssues(source, missing); !slices.Equal(got, []string{PageIssueHeading, PageIssueImageAlt, PageIssueLinkDestination, PageIssueLinkTarget}) {
		t.Fatalf("source issues %v", got)
	}
	captured, err := InspectManagedRepairBody(source)
	if err != nil || !captured.Repair || len(captured.Slots) != 3 || captured.Slots[0].Level != 4 || captured.Slots[2].Alt != nil ||
		captured.Slots[2].ImageSource != "https://site.example/sample.png" {
		t.Fatalf("captured %+v %v", captured, err)
	}
	alt := "图示原有内容"
	edits := []ManagedBodyEdit{{ID: "slot-1", Level: 2}, {ID: "slot-2", HTML: `失效资料和<a href="/related/">补充资料</a>`},
		{ID: "slot-3", Alt: &alt}}
	got, err := ApplyManagedRepairBody(source, edits)
	if err != nil || !strings.Contains(got, "<!-- wp:heading -->\n<h2 class=\"wp-block-heading\">已有标题</h2>") ||
		!strings.Contains(got, `src="https://site.example/sample.png" alt="图示原有内容" class="wp-image-7"`) || len(ManagedBodyIssues(got, missing)) != 0 {
		t.Fatalf("compiled %s %v", got, err)
	}
	if _, err := ApplyManagedBody(source, edits); err == nil {
		t.Fatal("legacy contract accepted new repair operations")
	}
	base, err := url.Parse("https://site.example/article/")
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct{ name, body, status string }{
		{"old cache", source, "stale"}, {"correct", got, "matched"},
		{"changed link only", strings.Replace(got, `href="/related/"`, `href="/other/"`, 1), "stale"},
		{"changed Alt only", strings.Replace(got, `alt="图示原有内容"`, `alt=""`, 1), "stale"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			doc, err := html.Parse(strings.NewReader(`<main><div class="entry-content">` + sample.body + `</div></main>`))
			if err != nil {
				t.Fatal(err)
			}
			var page PublicPage
			(Connector{origin: "https://site.example"}).releaseHTML(doc, base, &page)
			page.VerifyManagedRepairBody(got)
			if page.BodyStatus != sample.status {
				t.Fatalf("got %s want %s", page.BodyStatus, sample.status)
			}
		})
	}
}
