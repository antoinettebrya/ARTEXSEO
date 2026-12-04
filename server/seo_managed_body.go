package server

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"golang.org/x/net/html"
)

var managedEditorialDraftSchema = func() map[string]any {
	fields := maps.Clone(editorialDraftSchema["properties"].(map[string]any))
	for _, key := range []string{"sections", "faq", "links", "image_brief"} {
		delete(fields, key)
	}
	edit := specialistObject(map[string]any{
		"id": specialistText(64), "html": specialistText(8000),
		"items":   editorialArray(60, specialistText(8000)),
		"alt":     map[string]any{"type": "string", "maxLength": 125},
		"caption": map[string]any{"type": "string", "maxLength": 8000},
		"level":   map[string]any{"type": "integer", "minimum": 1, "maximum": 6},
	})
	edit["required"] = []any{"id"}
	fields["managed_body_update"] = specialistObject(map[string]any{
		"contract":              specialistChoice(db.SEOManagedBodyUpdateContract, db.SEOManagedBodyRepairContract),
		"source_content_sha256": specialistText(64),
		"edits":                 editorialArray(128, edit),
	})
	return specialistObject(fields)
}()

func validManagedEditorialDraft(d db.SEOArticleDraft, input db.SEOWorkflowInput) bool {
	original := input.Editorial.Original
	if input.Editorial.Mode != "update" || !original.UsesManagedWordPressBody() ||
		d.ManagedUpdate == nil || !db.ValidSEOManagedBodyContract(original.ManagedBody, d.ManagedUpdate.Contract) ||
		d.ManagedUpdate.SourceHash != original.WordPressBodyHash || d.H1 != d.Title ||
		d.Title != original.Title && !slices.Contains(input.Editorial.ManagedFields, "title") ||
		len(d.ManagedUpdate.Edits) != 0 && !slices.Contains(input.Editorial.ManagedFields, "body") ||
		!validManagedWordPressTitle(d.Title) ||
		wordpress.ValidateManagedBodyEdits(*original.ManagedBody, d.ManagedUpdate.Edits) != nil {
		return false
	}
	// A saved link stays available within its own slot. New links may only
	// target paths frozen in this workflow.
	paths := input.Scope.Paths
	if original.ManagedBody.Repair {
		paths = managedLinkScope(input.Editorial.ManagedLinkTargets)
	}
	return managedEditsUseLinkScope(*original.ManagedBody, d.ManagedUpdate.Edits, paths)
}

func managedLinkScope(targets []db.SEOPageLinkTarget) []string {
	paths := make([]string, 0, len(targets))
	for _, target := range targets {
		paths = append(paths, target.Path)
	}
	return paths
}

func managedEditsUseLinkScope(body wordpress.ManagedBody, edits []wordpress.ManagedBodyEdit, paths []string) bool {
	for _, edit := range edits {
		slot := slices.IndexFunc(body.Slots, func(slot wordpress.ManagedBodySlot) bool { return slot.ID == edit.ID })
		if slot < 0 {
			return false
		}
		before := body.Slots[slot]
		if !managedMarkupLinks(edit.HTML, before.HTML, paths) {
			return false
		}
		for i, item := range edit.Items {
			if !managedMarkupLinks(item, before.Items[i], paths) {
				return false
			}
		}
		if edit.Caption != nil {
			prior := ""
			if before.Caption != nil {
				prior = *before.Caption
			}
			if !managedMarkupLinks(*edit.Caption, prior, paths) {
				return false
			}
		}
	}
	return true
}

func validManagedWordPressTitle(title string) bool {
	return editorialText(title, 140) && !strings.ContainsAny(title, "<>[]\r\n\x00")
}

func managedMarkupLinks(fragment, prior string, scope []string) bool {
	existing := managedLinkTargets(prior)
	for _, href := range managedLinkTargets(fragment) {
		if !slices.Contains(scope, href) && !slices.Contains(existing, href) {
			return false
		}
	}
	return true
}

func managedLinkTargets(fragment string) []string {
	lexer := html.NewTokenizer(strings.NewReader(fragment))
	var links []string
	for token := lexer.Next(); token != html.ErrorToken; token = lexer.Next() {
		if token != html.StartTagToken {
			continue
		}
		node := lexer.Token()
		if node.Data == "a" {
			for _, attr := range node.Attr {
				if attr.Key == "href" {
					links = append(links, attr.Val)
				}
			}
		}
	}
	return links
}

func managedFragmentText(fragment string) string {
	lexer := html.NewTokenizer(strings.NewReader(fragment))
	var plain strings.Builder
	for token := lexer.Next(); token != html.ErrorToken; token = lexer.Next() {
		if token == html.TextToken {
			plain.Write(lexer.Text())
		}
	}
	return strings.Join(strings.Fields(plain.String()), " ")
}

// The mutable source is re-read from the signed typed endpoint before
// release. Only the bounded editable projection enters an editorial input.
func wpManagedCapturedSource(fields wordpress.ReleaseFields) *db.SEOOriginalContent {
	return wpManagedCapturedSourceVersion(fields, false)
}

func wpManagedCapturedSourceVersion(fields wordpress.ReleaseFields, repair bool) *db.SEOOriginalContent {
	if fields.Status != "publish" || !validManagedWordPressTitle(fields.Title) {
		return nil
	}
	inspect := wordpress.InspectManagedBody
	if repair {
		inspect = wordpress.InspectManagedRepairBody
	}
	body, err := inspect(fields.Content)
	if err != nil {
		return nil
	}
	content := &db.SEOOriginalContent{Title: fields.Title, WordPressSEOHash: fields.SEOSourceHash(), WordPressEditMode: db.SEOBodyManagedBlocks,
		WordPressBodyHash: body.SourceHash, ManagedBody: &body}
	for _, slot := range body.Slots {
		switch slot.Kind {
		case "paragraph", "heading", "plain":
			text := managedFragmentText(slot.HTML)
			if text != "" {
				content.Blocks = append(content.Blocks, db.SEOOriginalBlock{Kind: slot.Kind, Text: text})
			}
		case "list":
			for _, item := range slot.Items {
				content.Blocks = append(content.Blocks, db.SEOOriginalBlock{Kind: "list_item", Text: managedFragmentText(item)})
			}
		case "image":
			if slot.Alt != nil && *slot.Alt != "" {
				content.Blocks = append(content.Blocks, db.SEOOriginalBlock{Kind: "image", Text: *slot.Alt})
			}
			if slot.Caption != nil {
				content.Blocks = append(content.Blocks, db.SEOOriginalBlock{Kind: "figcaption", Text: managedFragmentText(*slot.Caption)})
			}
		}
	}
	raw, err := json.Marshal(content)
	if err != nil || len(raw) > 20000 || len(content.Blocks) == 0 && !repair {
		return nil
	}
	return content
}

func wpManagedReleaseFields(ctx context.Context, run db.SEOContentRun, before wordpress.ReleaseObject,
	draft db.SEOArticleDraft, client wordpress.Connector) (wordpress.ReleaseFields, error) {
	fields := before.Fields
	original, update := run.Original, draft.ManagedUpdate
	if !original.UsesManagedWordPressBody() || fields.Status != "publish" || original.Title != fields.Title ||
		update == nil || !db.ValidSEOManagedBodyContract(original.ManagedBody, update.Contract) ||
		update.SourceHash != original.WordPressBodyHash || update.SourceHash != wordpress.Hash([]byte(fields.Content)) {
		return fields, wordpress.ErrConflict
	}
	compile := wordpress.ApplyManagedBody
	verify := (*wordpress.PublicPage).VerifyManagedBody
	if original.ManagedBody.Repair {
		compile = wordpress.ApplyManagedRepairBody
		verify = (*wordpress.PublicPage).VerifyManagedRepairBody
	}
	content, err := compile(fields.Content, update.Edits)
	if err != nil {
		return fields, err
	}
	if !validManagedWordPressTitle(draft.Title) {
		return fields, wordpress.ErrUnsupported
	}
	if draft.Title == fields.Title && content == fields.Content && fields.Equal(draft.ApplySEOMetadata(fields)) {
		return fields, errWPReleaseUnchanged
	}
	page, err := client.ProbeReleasedPage(ctx, run.TargetPath, false)
	if err != nil {
		return fields, err
	}
	if page.Status == http.StatusTooManyRequests || page.Status >= 500 {
		return fields, wordpress.ErrRemote
	}
	verify(&page, fields.Content)
	if page.Status != http.StatusOK || page.URL != run.TargetURL || page.BodyStatus != "matched" {
		return fields, wordpress.ErrConflict
	}
	fields.Title, fields.Content = draft.Title, content
	return fields, nil
}

func validatePageOptimization(update *db.SEOPageUpdateAdmission, before, candidate string) error {
	priorIssues := wordpress.ManagedBodyIssues(before, update.MissingTargets)
	nextIssues := wordpress.ManagedBodyIssues(candidate, update.MissingTargets)
	for _, issue := range nextIssues {
		if !slices.Contains(priorIssues, issue) {
			return errWPManagedIssuesUnresolved
		}
	}
	requiresRepair := slices.ContainsFunc(update.Reasons, wordpress.IsManagedBodyIssue)
	if requiresRepair && len(update.OptimizationOutcome(candidate, true).Resolved) == 0 {
		return errWPManagedIssuesUnresolved
	}
	return nil
}

func verifyManagedLinkTargets(ctx context.Context, tx *db.SEOReleaseTx, client wordpress.Connector, before, candidate string) error {
	previous := managedLinkTargets(before)
	var added []string
	for _, path := range managedLinkTargets(candidate) {
		if !slices.Contains(previous, path) && !slices.Contains(added, path) {
			added = append(added, path)
		}
	}
	targets, err := tx.CheckManagedLinkTargets(added)
	if err != nil {
		return err
	}
	for _, target := range targets {
		page, err := client.ProbeReleasedPage(ctx, target.Path, false)
		if err != nil {
			return err
		}
		if page.Status == http.StatusTooManyRequests || page.Status >= 500 {
			return wordpress.ErrRemote
		}
		if page.Status != http.StatusOK || page.URL != target.Canonical || page.NoIndex || page.Canonical != "" && page.Canonical != target.Canonical {
			return db.ErrSEOPageUpdateStale
		}
	}
	return nil
}

func wpReadReleaseCommandObject(ctx context.Context, client wordpress.Connector, identity wordpress.ReleaseIdentity,
	objectID int64, command wordpress.ReleaseCommand) (wordpress.ReleaseObject, error) {
	if command.Contract == wordpress.SEOPublishContract {
		if command.Managed() {
			return client.ReadSEOManagedReleaseObject(ctx, identity, command.Grant.ObjectType, objectID, command.Path)
		}
		return client.ReadSEOReleaseObject(ctx, identity, objectID, command.Path, command.Media != nil)
	}
	if command.Managed() {
		return client.ReadManagedReleaseObject(ctx, identity, command.Grant.ObjectType, objectID, command.Path)
	}
	return wpReadPublishedContract(ctx, client, identity, objectID, command.Path, command.Media != nil)
}

func refreshManagedReleaseSource(tx *db.SEOReleaseTx, reason string) error {
	if err := tx.QueueManagedPageRecheck(reason); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return db.ErrSEOPageUpdateStale
}

func verifyReleasedCommandBody(page *wordpress.PublicPage, command wordpress.ReleaseCommand, content string) {
	if command.Managed() {
		if command.Body != nil && command.Body.Contract == wordpress.ManagedBodyRepairContract {
			page.VerifyManagedRepairBody(content)
		} else {
			page.VerifyManagedBody(content)
		}
		return
	}
	if command.Media != nil {
		page.VerifyMediaBody(content)
		return
	}
	page.VerifyBody(content)
}
