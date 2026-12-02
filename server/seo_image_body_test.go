package server

import (
	"errors"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestWPCompileImageBodyUsesVerifiedSiteAttachments(t *testing.T) {
	const origin = "https://sample.example"
	body := seoimage.Body{Contract: seoimage.BodyVersion, Nodes: []seoimage.Node{
		{ID: "s1", Kind: "heading", Level: 2, Inlines: []seoimage.Inline{{Text: "介绍"}}},
		{ID: "s1-p1", Kind: "paragraph", Inlines: []seoimage.Inline{{Text: "参见 "}, {Text: "指南", Href: "/guide/", Emphasis: "strong"}}},
		{ID: "items", Kind: "list", Ordered: true, Items: [][]seoimage.Inline{{{Text: "<脚本> 与 [方括号]", Emphasis: "em"}}}},
	}}
	images := []seoimage.PlanItem{
		{ID: "main", Purpose: "流程图", After: "s1-p1", AspectRatio: "16:9", Usage: "informative", Alt: `节点 "A" → "B"`, Featured: true, Required: true},
		{ID: "second", Purpose: "装饰插画", After: "items", AspectRatio: "1:1", Usage: "decorative", Required: true},
		{ID: "optional", Purpose: "可选插画", After: "items", AspectRatio: "1:1", Usage: "decorative"},
	}
	attachments := map[string]seoimage.Attachment{
		"main":   {ID: 20, URL: origin + "/wp-content/uploads/first.webp"},
		"second": {ID: 21, URL: origin + "/wp-content/uploads/second.webp"},
	}
	got, feature, err := wpCompileImageBody(body, images, attachments, origin, []string{"/guide/"})
	if err != nil || feature != 20 {
		t.Fatalf("failed to use same asset for both body and featured image: %v %d", err, feature)
	}
	if !strings.Contains(got, `<a href="/guide/"><strong>指南</strong></a>`) ||
		!strings.Contains(got, `<em>&lt;脚本&gt; 与 &#91;方括号&#93;</em>`) ||
		!strings.Contains(got, `alt="节点 &#34;A&#34; → &#34;B&#34;" class="wp-image-20"`) ||
		!strings.Contains(got, `alt="" class="wp-image-21"`) ||
		strings.Index(got, "first.webp") >= strings.Index(got, "<ol") ||
		strings.Index(got, "second.webp") <= strings.Index(got, "</ol>") {
		t.Fatalf("unsupported HTML or incorrect slots:\n%s", got)
	}
	attachments["main"] = seoimage.Attachment{ID: 20, URL: "https://unapproved.example/first.webp"}
	if _, _, err := wpCompileImageBody(body, images, attachments, origin, []string{"/guide/"}); !errors.Is(err, wordpress.ErrConflict) {
		t.Fatalf("an external attachment was accepted: %v", err)
	}
	delete(attachments, "main")
	if _, _, err := wpCompileImageBody(body, images, attachments, origin, []string{"/guide/"}); !errors.Is(err, wordpress.ErrConflict) {
		t.Fatalf("required media mapping was not enforced: %v", err)
	}
}

func TestWPCompileFixedImageBodyPreservesOriginalProtectedBytes(t *testing.T) {
	const origin = "https://sample.example"
	fields, proposal := releaseFixtureBodies(t)
	orig := wpReleaseCapturedSource(fields)
	if orig == nil || len(orig.ProtectedBlocks) != 3 ||
		orig.ProtectedBlocks[0].Text != "Keep item 30." || orig.ProtectedBlocks[2].Alt != "Protected alternative" ||
		orig.ProtectedBlocks[2].Caption != "Protected caption." {
		t.Fatalf("protected editorial excerpt was lost: %+v", orig)
	}
	draft := db.SEOArticleDraft{
		Sections: []db.SEOArticleSection{
			{Level: 2, Heading: "Keep the layout", Paragraphs: []string{"Wait... The revised text has 12x34 examples."}},
			{Level: 2, Heading: "Summary", Paragraphs: []string{"Keep the ending."}},
		},
		Body: &seoimage.Body{Contract: seoimage.BodyVersion, Nodes: []seoimage.Node{
			{ID: "h1", Kind: "heading", Level: 2, Inlines: []seoimage.Inline{{Text: "Keep the layout"}}},
			{ID: "p1", Kind: "paragraph", Inlines: []seoimage.Inline{{Text: "Wait... The revised text has 12x34 examples."}}},
			{ID: "h2", Kind: "heading", Level: 2, Inlines: []seoimage.Inline{{Text: "Summary"}}},
			{ID: "p2", Kind: "paragraph", Inlines: []seoimage.Inline{{Text: "Keep the ending."}}},
		}},
	}
	if !wpValidateBodySpine(draft) {
		t.Fatal("equivalent text spine did not validate")
	}
	images := []seoimage.PlanItem{
		{ID: "main", Purpose: "流程图", After: "p1", AspectRatio: "3:2", Usage: "informative", Alt: "流程", Required: true},
	}
	attachments := map[string]seoimage.Attachment{"main": {ID: 50, URL: origin + "/illustration.webp"}}
	got, feature, err := wpCompileFixedImageBody(orig, fields, *draft.Body, images, attachments, origin, nil)
	if err != nil || feature != 0 {
		t.Fatalf("fixed image body did not compile: %v %d", err, feature)
	}
	spans, err := wpBlockSpans(got)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := wpPreserveReleaseBody(orig, fields, proposal)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, span := range spans {
		if span.kind != "image" || !strings.Contains(span.inner, "illustration.webp") {
			continue
		}
		found = true
		if strings.TrimRight(got[:span.start], "\n")+got[span.end:] != legacy ||
			!strings.HasSuffix(strings.TrimRight(got[:span.start], "\n"), "12x34 examples.</p>\n<!-- /wp:paragraph -->") {
			t.Fatal("the compiler changed protected bytes or inserted the image in the wrong slot")
		}
	}
	if !found {
		t.Fatal("the planned image was omitted")
	}
	draft.Body.Nodes[1].Inlines[0].Text = "内容与批准的文本不符"
	if wpValidateBodySpine(draft) {
		t.Fatal("an inconsistent duplicate text field was accepted")
	}
}
