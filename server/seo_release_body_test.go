package server

import (
	"errors"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

const releaseFixtureList = `<!-- wp:list {"ordered":true,"start":3} -->
<ol start="3" class="wp-block-list"><!-- wp:list-item -->
<li>Keep item 30.</li>
<!-- /wp:list-item -->

<!-- wp:list-item -->
<li><strong>Keep item 31.</strong></li>
<!-- /wp:list-item --></ol>
<!-- /wp:list -->`

const releaseFixtureImage = `<!-- wp:image -->
<figure class="wp-block-image"><img src="https://wp.r4.test/wp-content/uploads/artex-example.png" alt="Protected alternative"/><figcaption class="wp-element-caption">Protected caption.</figcaption></figure>
<!-- /wp:image -->`

const releaseFixtureSeparator = `<!-- wp:separator -->
<hr class="wp-block-separator has-alpha-channel-opacity"/>
<!-- /wp:separator -->`

func releaseFixtureBodies(t *testing.T) (wordpress.ReleaseFields, string) {
	t.Helper()
	heading, err := wpRenderReleaseBlocks([]wpDraftBlock{{Kind: "heading", Level: 2, Text: "Keep the layout"}})
	if err != nil {
		t.Fatal(err)
	}
	intro, err := wpRenderReleaseBlocks([]wpDraftBlock{{Kind: "paragraph", Text: "Wait... The original text has 12x34 examples."}})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := wpRenderReleaseBlocks([]wpDraftBlock{{Kind: "paragraph", Text: "Wait... The revised text has 12x34 examples."}})
	if err != nil {
		t.Fatal(err)
	}
	end, err := wpRenderReleaseBlocks([]wpDraftBlock{{Kind: "heading", Level: 2, Text: "Summary"}, {Kind: "paragraph", Text: "Keep the ending."}})
	if err != nil {
		t.Fatal(err)
	}
	return wordpress.ReleaseFields{Title: "Isolated structured article", Status: "publish",
			Content: strings.Join([]string{heading, releaseFixtureList, releaseFixtureImage, intro, releaseFixtureSeparator, end}, "\n\n")},
		strings.Join([]string{heading, updated, end}, "\n\n")
}

func TestSEOReleasePreservesExistingBodyBlocks(t *testing.T) {
	fields, proposal := releaseFixtureBodies(t)
	original := wpReleaseCapturedSource(fields)
	if original == nil || original.WordPressBodyHash != wordpress.Hash([]byte(fields.Content)) || len(original.Blocks) != 4 {
		t.Fatalf("missing captured editable slots or exact source binding: %+v", original)
	}
	got, err := wpPreserveReleaseBody(original, fields, proposal)
	if err != nil || got != strings.Replace(fields.Content, "original text", "revised text", 1) {
		t.Fatalf("body compiler rewrote a preserved range: %v", err)
	}
	mutated := fields
	mutated.Content = strings.Replace(mutated.Content, "Protected alternative", "Edited manually", 1)
	if _, err := wpPreserveReleaseBody(original, mutated, proposal); !errors.Is(err, wordpress.ErrConflict) {
		t.Fatalf("stale source binding accepted a preserved block change: %v", err)
	}
	for _, bad := range []string{
		strings.ReplaceAll(proposal, "<!-- wp:heading -->", `<!-- wp:heading {"level":3} -->`),
		proposal + "\n\n" + releaseFixtureSeparator,
		strings.Split(proposal, "\n\n")[0],
	} {
		if _, err := wpPreserveReleaseBody(original, fields, bad); !errors.Is(err, wordpress.ErrUnsupported) {
			t.Fatalf("unapproved block edit shape was accepted: %v", err)
		}
	}
}

func TestSEOEditorialUsesFrozenWordPressSlots(t *testing.T) {
	fields, _ := releaseFixtureBodies(t)
	const path = "/guides/how-to/article/"
	input := db.SEOWorkflowInput{Editorial: &db.SEOEditorialInput{Mode: "update", TargetPath: path,
		Original: wpReleaseCapturedSource(fields), Sources: []db.SEOEditorialSource{{ID: "source"}}}}
	draft := editorialTestDraft(*input.Editorial, false)
	draft.Sections[0].Paragraphs = draft.Sections[0].Paragraphs[:1]
	if !validEditorialDraft(draft, input) {
		t.Fatal("editorial validation rejected an update to the same slots")
	}
	draft.Sections[1].Level = 3
	if validEditorialDraft(draft, input) {
		t.Fatal("editorial validation accepted a change to an existing H2 slot")
	}
}
