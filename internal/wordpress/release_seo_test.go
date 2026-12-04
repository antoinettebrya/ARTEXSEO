package wordpress

import (
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestSEOReleaseHashAndHeadKeepOriginalStates(t *testing.T) {
	base := ReleaseFields{Title: "WordPress 标题", Content: "<p>中文正文</p>", Status: "publish"}
	full := base
	full.SEOAdapter, full.SEOAdapterVersion = BridgeNativeSEO, strings.Repeat("a", 64)
	absent := full.Hash()
	full.SEOTitle = new(string)
	if full.Hash() == absent || full.BaseHash() != base.Hash() || full.Equal(base) || !full.ValidSEO() {
		t.Fatal("empty metadata must be distinct and leave native revision hashes intact")
	}

	title, description := "独立搜索标题", "符合正文的说明 & 附注"
	full.SEOTitle, full.MetaDescription = &title, &description
	cmd := ReleaseCommand{Contract: SEOPublishContract, Fields: full}
	probe := func(head string) PublicPage {
		t.Helper()
		doc, err := html.Parse(strings.NewReader("<html><head>" + head + "</head><body><main>实际正文</main></body></html>"))
		if err != nil {
			t.Fatal(err)
		}
		var p PublicPage
		(Connector{}).releaseHTML(doc, nil, &p)
		return p
	}
	valid := `<title>独立搜索标题</title><meta name="description" content="符合正文的说明 &amp; 附注">`
	current := probe(valid)
	if !current.VerifyReleaseSEO(cmd) {
		t.Fatal("exact HTML head did not verify")
	}
	for _, invalid := range []string{valid + `<meta name="description" content="过时">`, valid + "<title>重复标题</title>", strings.Replace(valid, title, "WordPress 标题", 1)} {
		current := probe(invalid)
		if current.VerifyReleaseSEO(cmd) {
			t.Fatal("stale or duplicate head verified")
		}
	}
	original := probe("<title>网站原始标题</title>")
	head := original.ObserveSEOHead()
	cmd.Grant.Action, cmd.SEOOriginalHead = RestoreRelease, &head
	if !original.VerifyReleaseSEO(cmd) || current.VerifyReleaseSEO(cmd) {
		t.Fatal("restore requires original rendered title and description absence")
	}
}

func TestSEOReleaseCountsJSONLDWithoutChangingBody(t *testing.T) {
	probe := func(head, body string) PublicPage {
		t.Helper()
		doc, err := html.Parse(strings.NewReader(
			"<html><head><title>SEO title</title>" + head + "</head><body><main class=\"entry-content\">" + body + "</main></body></html>"))
		if err != nil {
			t.Fatal(err)
		}
		var page PublicPage
		(Connector{}).releaseHTML(doc, nil, &page)
		page.ObserveSEOHead()
		return page
	}

	plain := probe("", "<p>Visible text.</p>")
	withScripts := probe(
		`<script type="application/ld+json">{"@type":"Article"}</script>`,
		`<p>Visible text.</p>
		<script type="Application/LD+JSON">{"@type":"Organization"}</script>
		<script type="application/ld+json">{"@type":"BreadcrumbList"}</script>
		<script type="application/json">{"details":"Not schema metadata"}</script>
		<script>var word = "Not page text";</script>
		<template><script type="application/ld+json">{"@type":"FAQPage"}</script></template>`)

	if plain.SchemaCount != 0 || withScripts.SchemaCount != 3 {
		t.Fatalf("unexpected JSON-LD counts: plain=%d with scripts=%d", plain.SchemaCount, withScripts.SchemaCount)
	}
	if plain.BodyHash != Hash([]byte("Visible text.")) || withScripts.BodyHash != plain.BodyHash ||
		withScripts.ContentHash != plain.ContentHash || withScripts.mediaBodyHash != plain.mediaBodyHash ||
		withScripts.managedBodyHash != plain.managedBodyHash || withScripts.BodyEmpty {
		t.Fatal("scripts changed the visible text or one of the WordPress body digests")
	}
}
