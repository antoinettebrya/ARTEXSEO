package server

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func checkPublicWPReleaseSource(ctx context.Context, client wordpress.Connector, run db.SEOContentRun,
	fields wordpress.ReleaseFields) (wordpress.PublicPage, error) {
	page, err := client.ProbeReleasedPage(ctx, run.TargetPath, false)
	if err != nil {
		return page, err
	}
	if page.Status == http.StatusTooManyRequests || page.Status >= 500 {
		return page, wordpress.ErrRemote
	}
	page.VerifyBody(fields.Content)
	if page.Status != http.StatusOK || page.URL != run.TargetURL || page.BodyStatus != "matched" {
		return page, wordpress.ErrConflict
	}
	return page, nil
}

func wpStructuredReleaseFields(ctx context.Context, run db.SEOContentRun, before wordpress.ReleaseObject,
	article db.SEOArticleDraft, client wordpress.Connector) (wordpress.ReleaseFields, error) {
	fields, err := wpReleaseFields(article, "publish", before.Fields.Title)
	if err != nil {
		return fields, err
	}
	fields.Content, err = wpPreserveReleaseBody(run.Original, before.Fields, fields.Content)
	if err != nil {
		return fields, err
	}
	_, err = checkPublicWPReleaseSource(ctx, client, run, before.Fields)
	return fields, err
}

func recaptureWPReleaseSource(ctx context.Context, tx *db.SEOReleaseTx, approval *db.SEOAutonomousApproval,
	connection db.SEOBridgeConnection, object wordpress.ReleaseObject, client wordpress.Connector, existing *db.SEOReleaseExecution) error {
	original := wpReleaseCapturedSource(object.Fields)
	if original == nil || original.WordPressEditMode != db.SEOBodyPreserveSlots && original.WordPressSEOHash == "" {
		return wordpress.ErrConflict
	}
	public, err := checkPublicWPReleaseSource(ctx, client, tx.Run(), object.Fields)
	if err != nil {
		return err
	}
	if err := tx.ArchiveSourceRecapture(approval, connection, object, public, original, existing); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return errWPSourceRecaptured
}

type wpReleaseSlot struct {
	wpBlockSpan
	block wpDraftBlock
}

type wpReleaseBodyLayout struct {
	slots     []wpReleaseSlot
	preserved bool
}

// Existing static list, image and separator blocks are protected by their
// exact byte ranges. Only ordinary paragraphs and H2/H3 blocks supply slots.
func wpReleaseBodySlots(raw string) (wpReleaseBodyLayout, error) {
	var layout wpReleaseBodyLayout
	spans, err := wpBlockSpans(raw)
	if err != nil || len(spans) == 0 || len(raw) > 120000 {
		return layout, wordpress.ErrUnsupported
	}
	end := 0
	for _, span := range spans {
		if strings.TrimSpace(raw[end:span.start]) != "" {
			return wpReleaseBodyLayout{}, wordpress.ErrUnsupported
		}
		end = span.end
		switch span.kind {
		case "paragraph", "heading":
			parts := wpPlainMarkup.FindStringSubmatch(span.inner)
			if len(parts) != 4 || parts[1] != parts[3] || parts[2] == "" || strings.ContainsAny(parts[2], ">[]\x00") {
				return wpReleaseBodyLayout{}, wordpress.ErrUnsupported
			}
			opening := "<!-- wp:paragraph -->"
			level := 0
			switch {
			case span.kind == "paragraph" && parts[1] == "p":
			case span.kind == "heading" && parts[1] == "h2":
				opening, level = "<!-- wp:heading -->", 2
			case span.kind == "heading" && parts[1] == "h3":
				opening, level = `<!-- wp:heading {"level":3} -->`, 3
			default:
				return wpReleaseBodyLayout{}, wordpress.ErrUnsupported
			}
			want := opening + "\n" + span.inner + "\n<!-- /wp:" + span.kind + " -->"
			if raw[span.start:span.end] != want || level == 0 && !strings.HasPrefix(span.inner, "<p>") ||
				level > 0 && !strings.HasPrefix(span.inner, "<"+parts[1]+` class="wp-block-heading">`) {
				return wpReleaseBodyLayout{}, wordpress.ErrUnsupported
			}
			layout.slots = append(layout.slots, wpReleaseSlot{span, wpDraftBlock{Kind: span.kind, Level: level, Text: html.UnescapeString(parts[2])}})
		case "list", "image", "separator":
			layout.preserved = true
		default:
			return wpReleaseBodyLayout{}, wordpress.ErrUnsupported
		}
	}
	if len(layout.slots) == 0 || strings.TrimSpace(raw[end:]) != "" {
		return wpReleaseBodyLayout{}, wordpress.ErrUnsupported
	}
	return layout, nil
}

func wpPreserveReleaseBody(original *db.SEOOriginalContent, fields wordpress.ReleaseFields, proposal string) (string, error) {
	if original == nil || fields.Status != "publish" || original.Title != fields.Title ||
		!original.KeepsWordPressSlots() || !wordpress.ValidHash(original.WordPressBodyHash) ||
		original.WordPressBodyHash != wordpress.Hash([]byte(fields.Content)) {
		return "", wordpress.ErrConflict
	}
	before, err := wpReleaseBodySlots(fields.Content)
	if err != nil {
		return "", err
	}
	if !before.preserved {
		return "", wordpress.ErrConflict
	}
	after, err := wpReleaseBodySlots(proposal)
	if err != nil || after.preserved || len(before.slots) != len(after.slots) {
		return "", wordpress.ErrUnsupported
	}
	var source, intended []wpDraftBlock
	for _, slot := range before.slots {
		source = append(source, slot.block)
	}
	for i, block := range original.Blocks {
		if i == 0 && block.Kind == "heading" && block.HeadingLevel == 1 && block.Text == fields.Title {
			continue
		}
		switch block.Kind {
		case "paragraph", "heading":
			intended = append(intended, wpDraftBlock{Kind: block.Kind, Level: block.HeadingLevel, Text: block.Text})
		case "list", "list_item", "image", "separator":
		default:
			return "", wordpress.ErrUnsupported
		}
	}
	sourceHTML, sourceErr := wpRenderReleaseBlocks(source)
	intendedHTML, intendedErr := wpRenderReleaseBlocks(intended)
	if sourceErr != nil || intendedErr != nil || !wordpress.EquivalentReleaseBody(sourceHTML, intendedHTML) {
		return "", wordpress.ErrConflict
	}
	var updated strings.Builder
	end := 0
	for i, slot := range before.slots {
		proposed := after.slots[i]
		if slot.block.Kind != proposed.block.Kind || slot.block.Level != proposed.block.Level {
			return "", wordpress.ErrUnsupported
		}
		updated.WriteString(fields.Content[end:slot.start])
		if proposed.block.Text == slot.block.Text {
			updated.WriteString(fields.Content[slot.start:slot.end])
		} else {
			updated.WriteString(proposal[proposed.start:proposed.end])
		}
		end = slot.end
	}
	updated.WriteString(fields.Content[end:])
	if updated.Len() > 120000 {
		return "", wordpress.ErrUnsupported
	}
	return updated.String(), nil
}

func wpReleaseCapturedSource(fields wordpress.ReleaseFields) *db.SEOOriginalContent {
	layout, err := wpReleaseBodySlots(fields.Content)
	if err != nil || fields.Status != "publish" {
		return nil
	}
	content := &db.SEOOriginalContent{Title: fields.Title, Blocks: make([]db.SEOOriginalBlock, 0, len(layout.slots))}
	for _, slot := range layout.slots {
		content.Blocks = append(content.Blocks, db.SEOOriginalBlock{Kind: slot.block.Kind, Text: slot.block.Text, HeadingLevel: slot.block.Level})
	}
	if !layout.preserved && !wpReleaseOriginal(content, fields) {
		return nil
	}
	content.WordPressBodyHash = wordpress.Hash([]byte(fields.Content))
	content.WordPressSEOHash = fields.SEOSourceHash()
	content.WordPressEditMode = db.SEOBodyPlain
	if layout.preserved {
		content.WordPressEditMode = db.SEOBodyPreserveSlots
		content.ProtectedBlocks = wpProtectedImageContext(fields.Content)
	}
	raw, err := json.Marshal(content)
	if err != nil || len(raw) > 20000 {
		return nil
	}
	return content
}
