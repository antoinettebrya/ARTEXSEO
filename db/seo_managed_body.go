package db

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/internal/wordpress"
)

const (
	SEOManagedEditorialContract  = 7
	SEOManagedBodyUpdateContract = "SEOManagedWordPressUpdate@1"
	SEOManagedBodyRepairContract = "SEOManagedWordPressUpdate@2"
	SEOBodyManagedBlocks         = "managed_blocks"
)

type SEOManagedBodyUpdate struct {
	Contract   string                      `json:"contract"`
	SourceHash string                      `json:"source_content_sha256"`
	Edits      []wordpress.ManagedBodyEdit `json:"edits"`
}

func ValidSEOManagedBodyContract(body *wordpress.ManagedBody, contract string) bool {
	return body != nil && ((!body.Repair && contract == SEOManagedBodyUpdateContract) ||
		(body.Repair && contract == SEOManagedBodyRepairContract))
}

func (o *SEOOriginalContent) UsesManagedWordPressBody() bool {
	return o != nil && o.WordPressEditMode == SEOBodyManagedBlocks && o.ManagedBody != nil &&
		wordpress.ValidHash(o.WordPressBodyHash) && o.ManagedBody.SourceHash == o.WordPressBodyHash &&
		len(o.ManagedBody.Slots) > 0
}

func validManagedEditorialUpdate(draft SEOArticleDraft, original *SEOOriginalContent, fields []string) bool {
	update := draft.ManagedUpdate
	return original.UsesManagedWordPressBody() && update != nil &&
		ValidSEOManagedBodyContract(original.ManagedBody, update.Contract) && update.SourceHash == original.WordPressBodyHash &&
		(draft.Title == original.Title || slices.Contains(fields, "title")) &&
		(len(update.Edits) == 0 || slices.Contains(fields, "body")) &&
		wordpress.ValidateManagedBodyEdits(*original.ManagedBody, update.Edits) == nil
}

func managedArticleDiff(draft SEOArticleDraft, prior *SEOArticleVersion, original *SEOOriginalContent) SEOArticleDiff {
	before := map[string]wordpress.ManagedBodyEdit{}
	after := map[string]wordpress.ManagedBodyEdit{}
	if prior != nil && prior.Draft.ManagedUpdate != nil {
		for _, edit := range prior.Draft.ManagedUpdate.Edits {
			before[edit.ID] = edit
		}
	}
	for _, edit := range draft.ManagedUpdate.Edits {
		after[edit.ID] = edit
	}
	title := original.Title
	if prior != nil {
		title = prior.Draft.Title
	}
	difference := SEOArticleDiff{TitleChanged: title != draft.Title}
	for _, slot := range original.ManagedBody.Slots {
		prev, next := managedSlotText(slot, before[slot.ID]), managedSlotText(slot, after[slot.ID])
		if prev != next {
			difference.Removed = append(difference.Removed, slot.ID+": "+prev)
			difference.Added = append(difference.Added, slot.ID+": "+next)
		}
	}
	return difference
}

func managedSlotText(slot wordpress.ManagedBodySlot, edit wordpress.ManagedBodyEdit) string {
	switch slot.Kind {
	case "heading":
		level := slot.Level
		if edit.Level != 0 {
			level = edit.Level
		}
		content := slot.HTML
		if edit.HTML != "" {
			content = edit.HTML
		}
		if level != 0 {
			return fmt.Sprintf("h%d: %s", level, content)
		}
		return content
	case "paragraph", "plain":
		if edit.HTML != "" {
			return edit.HTML
		}
		return slot.HTML
	case "list":
		if edit.Items != nil {
			return strings.Join(edit.Items, "\n")
		}
		return strings.Join(slot.Items, "\n")
	case "image":
		alt, caption := slot.Alt, slot.Caption
		if edit.Alt != nil {
			alt = edit.Alt
		}
		if edit.Caption != nil {
			caption = edit.Caption
		}
		var values []string
		for _, value := range []*string{alt, caption} {
			if value != nil {
				values = append(values, *value)
			}
		}
		return strings.Join(values, "\n")
	default:
		return ""
	}
}
