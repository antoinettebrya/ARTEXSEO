package wordpress

import (
	"html"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxManagedBody = 120000

type ManagedBody struct {
	SourceHash string            `json:"source_content_sha256"`
	Slots      []ManagedBodySlot `json:"slots"`
	Repair     bool              `json:"repair_fields,omitempty"`
}

type ManagedBodySlot struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	HTML        string   `json:"html,omitempty"`
	Items       []string `json:"items,omitempty"`
	Alt         *string  `json:"alt,omitempty"`
	Caption     *string  `json:"caption,omitempty"`
	Level       int      `json:"level,omitempty"`
	ImageSource string   `json:"image_source,omitempty"`
}

type ManagedBodyEdit struct {
	ID      string   `json:"id"`
	HTML    string   `json:"html,omitempty"`
	Items   []string `json:"items,omitempty"`
	Alt     *string  `json:"alt,omitempty"`
	Caption *string  `json:"caption,omitempty"`
	Level   int      `json:"level,omitempty"`
}

type managedSlot struct {
	ManagedBodySlot
	start, end int
	parts      []string
}

var (
	managedDelimiter     = regexp.MustCompile(`(?s)<!--[\t\n\r ]+(/?)wp:([a-z][a-z0-9_-]*(?:/[a-z][a-z0-9_-]*)?)(?:[\t\n\r ]+\{.*?\})?[\t\n\r ]*(/?)-->`)
	managedParagraph     = regexp.MustCompile(`^<!-- wp:paragraph -->\n<p>([^\n]+)</p>\n<!-- /wp:paragraph -->$`)
	managedHeading2      = regexp.MustCompile(`^<!-- wp:heading -->\n<h2 class="wp-block-heading">([^\n]+)</h2>\n<!-- /wp:heading -->$`)
	managedHeading3      = regexp.MustCompile(`^<!-- wp:heading \{"level":3\} -->\n<h3 class="wp-block-heading">([^\n]+)</h3>\n<!-- /wp:heading -->$`)
	managedRepairHeading = regexp.MustCompile(`^<!-- wp:heading(?: \{"level":([1-6])\})? -->\n<h([1-6]) class="wp-block-heading">([^\n]+)</h([1-6])>\n<!-- /wp:heading -->$`)
	managedUL            = regexp.MustCompile(`(?s)^<!-- wp:list -->\n<ul class="wp-block-list">\n(.+)\n</ul>\n<!-- /wp:list -->$`)
	managedOL            = regexp.MustCompile(`(?s)^<!-- wp:list \{"ordered":true\} -->\n<ol class="wp-block-list">\n(.+)\n</ol>\n<!-- /wp:list -->$`)
	managedItem          = regexp.MustCompile(`^<!-- wp:list-item -->\n<li>([^\n]+)</li>\n<!-- /wp:list-item -->`)
	managedImage         = regexp.MustCompile(`(?s)^(<!-- wp:image \{"id":([1-9][0-9]*),"sizeSlug":"([a-z0-9-]+)"\} -->\n<figure class="wp-block-image size-([a-z0-9-]+)"><img src="[^"<>\x00-\x20]+" alt=")([^"<>\x00-\x1f]*)(" class="wp-image-([1-9][0-9]*)"/>)(?:<figcaption class="wp-element-caption">(.*?)</figcaption>)?(</figure>\n<!-- /wp:image -->)$`)
	managedRepairImage   = regexp.MustCompile(`(?s)^(<!-- wp:image \{"id":([1-9][0-9]*),"sizeSlug":"([a-z0-9-]+)"\} -->\n<figure class="wp-block-image size-([a-z0-9-]+)"><img src="([^"<>\x00-\x20]+)")( alt="([^"<>\x00-\x1f]*)")?( class="wp-image-([1-9][0-9]*)"/>)(?:<figcaption class="wp-element-caption">(.*?)</figcaption>)?(</figure>\n<!-- /wp:image -->)$`)
	managedText          = `[^<>\[\]\x00-\x1f]+`
	managedEmphasis      = `(?:<strong>` + managedText + `</strong>|<em>` + managedText + `</em>)`
	managedInline        = regexp.MustCompile(`^(?:` + managedText + `|` + managedEmphasis + `|<a href="/[^"<>\x00-\x20]*">(?:` + managedText + `|` + managedEmphasis + `)+</a>)+$`)
	managedRepairInline  = regexp.MustCompile(`^(?:` + managedText + `|` + managedEmphasis + `|<a(?: href="(?:/[^"<>\x00-\x20]*)?")?>(?:` + managedText + `|` + managedEmphasis + `)+</a>)+$`)
	managedLink          = regexp.MustCompile(`<a href="([^"]+)">`)
)

func managedPlain(raw string) bool {
	return strings.TrimSpace(raw) != "" && !strings.ContainsAny(raw, "<>[]") && !strings.ContainsFunc(raw, func(r rune) bool {
		return r < ' ' && r != '\t' && r != '\n' && r != '\r'
	})
}

func validManagedInline(raw string) bool {
	return validManagedInlineSource(raw, false)
}

func validManagedInlineSource(raw string, repair bool) bool {
	pattern := managedInline
	if repair {
		pattern = managedRepairInline
	}
	if strings.TrimSpace(raw) == "" || len(raw) > 20000 || !pattern.MatchString(raw) {
		return false
	}
	for _, match := range managedLink.FindAllStringSubmatch(raw, -1) {
		path := html.UnescapeString(match[1])
		if len(path) > 256 || !strings.HasPrefix(path, "/") || strings.Contains(path, "//") || strings.ContainsAny(path, "?#%\\") ||
			strings.ContainsFunc(path, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) ||
			slices.Contains(strings.Split(path, "/"), ".") || slices.Contains(strings.Split(path, "/"), "..") {
			return false
		}
	}
	return true
}

func managedTextSlot(slot *managedSlot, raw, kind string, pattern *regexp.Regexp, repair bool) bool {
	parts := pattern.FindStringSubmatchIndex(raw)
	if parts == nil || !validManagedInlineSource(raw[parts[2]:parts[3]], repair) || len(raw) > 20100 {
		return false
	}
	slot.Kind, slot.HTML = kind, raw[parts[2]:parts[3]]
	slot.parts = []string{raw[:parts[2]], raw[parts[3]:]}
	return true
}

func managedListSlot(slot *managedSlot, raw string, pattern *regexp.Regexp, repair bool) bool {
	parts := pattern.FindStringSubmatchIndex(raw)
	if parts == nil {
		return false
	}
	var items []string
	remaining := raw[parts[2]:parts[3]]
	for remaining != "" {
		item := managedItem.FindStringSubmatchIndex(remaining)
		if item == nil || !validManagedInlineSource(remaining[item[2]:item[3]], repair) || len(items) >= 64 {
			return false
		}
		items = append(items, remaining[item[2]:item[3]])
		remaining = remaining[item[1]:]
		if remaining != "" {
			var ok bool
			remaining, ok = strings.CutPrefix(remaining, "\n")
			if !ok || remaining == "" {
				return false
			}
		}
	}
	slot.Kind, slot.Items = "list", items
	slot.parts = []string{raw[:parts[2]], raw[parts[3]:]}
	return true
}

func managedImageSlot(slot *managedSlot, raw string) {
	parts := managedImage.FindStringSubmatch(raw)
	if parts == nil || parts[2] != parts[7] || parts[3] != parts[4] || len(parts[5]) > 2048 ||
		parts[8] != "" && !validManagedInline(parts[8]) || parts[8] == "" && strings.Contains(raw, "<figcaption") {
		return
	}
	alt, caption := html.UnescapeString(parts[5]), parts[8]
	slot.Kind, slot.Alt, slot.Caption = "image", &alt, &caption
	slot.parts = []string{parts[1], parts[5], parts[6], parts[8], parts[9]}
}

func managedHeadingRepairSlot(slot *managedSlot, raw string) {
	parts := managedRepairHeading.FindStringSubmatchIndex(raw)
	if parts == nil || len(raw) > 20100 {
		return
	}
	level := raw[parts[4]]
	if level != raw[parts[8]] || parts[2] < 0 && level != '2' || parts[2] >= 0 && level != raw[parts[2]] {
		return
	}
	content := raw[parts[6]:parts[7]]
	if !validManagedInlineSource(content, true) {
		return
	}
	slot.Kind, slot.Level, slot.HTML = "heading", int(level-'0'), content
	slot.parts = []string{raw[:parts[6]], raw[parts[7]:]}
}

func managedImageRepairSlot(slot *managedSlot, raw string) {
	parts := managedRepairImage.FindStringSubmatch(raw)
	if parts == nil || parts[2] != parts[9] || parts[3] != parts[4] || len(parts[7]) > 2048 ||
		parts[10] != "" && !validManagedInlineSource(parts[10], true) || parts[10] == "" && strings.Contains(raw, "<figcaption") {
		return
	}
	caption := parts[10]
	slot.Kind, slot.Caption, slot.ImageSource = "image", &caption, html.UnescapeString(parts[5])
	if parts[6] != "" {
		alt := html.UnescapeString(parts[7])
		slot.Alt = &alt
	}
	slot.parts = []string{parts[1], parts[6], parts[8], parts[10], parts[11]}
}

func managedHeadingMarkup(level int, content string) string {
	value := strconv.Itoa(level)
	attrs := ` {"level":` + value + `}`
	if level == 2 {
		attrs = ""
	}
	return "<!-- wp:heading" + attrs + " -->\n<h" + value + ` class="wp-block-heading">` + content + "</h" + value + ">\n<!-- /wp:heading -->"
}

func firstManagedText(primary, previous string) string {
	if primary == "" {
		return previous
	}
	return primary
}

func projectManagedSlot(raw, block string, start, end, index int, repair bool) managedSlot {
	slot := managedSlot{ManagedBodySlot: ManagedBodySlot{ID: "slot-" + strconv.Itoa(index+1), Kind: "protected"}, start: start, end: end}
	block = strings.TrimPrefix(block, "core/")
	switch block {
	case "paragraph":
		managedTextSlot(&slot, raw, "paragraph", managedParagraph, repair)
	case "heading":
		if repair {
			managedHeadingRepairSlot(&slot, raw)
		} else if !managedTextSlot(&slot, raw, "heading", managedHeading2, false) {
			managedTextSlot(&slot, raw, "heading", managedHeading3, false)
		}
	case "list":
		if !managedListSlot(&slot, raw, managedUL, repair) {
			managedListSlot(&slot, raw, managedOL, repair)
		}
	case "image":
		if repair {
			managedImageRepairSlot(&slot, raw)
		} else {
			managedImageSlot(&slot, raw)
		}
	}
	return slot
}

func scanManagedBody(raw string, repair bool) ([]managedSlot, error) {
	if !utf8.ValidString(raw) || len(raw) > maxManagedBody || strings.ContainsRune(raw, 0) {
		return nil, ErrUnsupported
	}
	if managedPlain(raw) {
		return []managedSlot{{ManagedBodySlot: ManagedBodySlot{ID: "slot-1", Kind: "plain", HTML: raw}, end: len(raw)}}, nil
	}
	var stack []string
	var slots []managedSlot
	last, start, edits := 0, 0, 0
	tokens := managedDelimiter.FindAllStringSubmatchIndex(raw, 4096)
	if len(tokens) >= 4096 {
		return nil, ErrUnsupported
	}
	for _, token := range tokens {
		block := raw[token[4]:token[5]]
		if !strings.Contains(block, "/") {
			block = "core/" + block
		}
		if block == "core/shortcode" || block == "core/template-part" || block == "core/block" || block == "core/query" ||
			slices.Contains([]string{"elementor", "divi", "fl-builder", "bricks", "oxygen"}, strings.SplitN(block, "/", 2)[0]) {
			return nil, ErrUnsupported
		}
		switch {
		case token[3] > token[2]:
			if len(stack) == 0 || stack[len(stack)-1] != block {
				return nil, ErrUnsupported
			}
			stack = stack[:len(stack)-1]
		case token[7] > token[6]:
			if len(stack) == 0 {
				start = token[0]
			}
		default:
			if len(stack) == 0 {
				start = token[0]
			}
			stack = append(stack, block)
			continue
		}
		if len(stack) != 0 {
			continue
		}
		if strings.TrimSpace(raw[last:start]) != "" || len(slots) >= 256 {
			return nil, ErrUnsupported
		}
		last = token[1]
		slot := projectManagedSlot(raw[start:last], block, start, last, len(slots), repair)
		if slot.Kind != "protected" {
			edits++
		}
		slots = append(slots, slot)
	}
	if len(stack) != 0 || edits == 0 || strings.TrimSpace(raw[last:]) != "" {
		return nil, ErrUnsupported
	}
	return slots, nil
}

func InspectManagedBody(raw string) (ManagedBody, error) {
	return inspectManagedBody(raw, false)
}

func InspectManagedRepairBody(raw string) (ManagedBody, error) {
	return inspectManagedBody(raw, true)
}

func inspectManagedBody(raw string, repair bool) (ManagedBody, error) {
	slots, err := scanManagedBody(raw, repair)
	if err != nil {
		return ManagedBody{}, err
	}
	body := ManagedBody{SourceHash: Hash([]byte(raw)), Slots: make([]ManagedBodySlot, 0, len(slots)), Repair: repair}
	for _, slot := range slots {
		body.Slots = append(body.Slots, slot.ManagedBodySlot)
	}
	return body, nil
}

func validateManagedEdit(slot ManagedBodySlot, edit ManagedBodyEdit, repair bool) bool {
	if edit.Level != 0 && (!repair || slot.Kind != "heading" || edit.Level < 1 || edit.Level > 6) {
		return false
	}
	if slot.Kind == "image" {
		return edit.HTML == "" && edit.Items == nil && (edit.Alt != nil || edit.Caption != nil) &&
			(edit.Alt == nil || len(*edit.Alt) <= 400 && !strings.ContainsAny(*edit.Alt, "<>[]") && !strings.ContainsFunc(*edit.Alt, unicode.IsControl)) &&
			(edit.Caption == nil || *edit.Caption == "" || validManagedInline(*edit.Caption))
	}
	if edit.Alt != nil || edit.Caption != nil {
		return false
	}
	switch slot.Kind {
	case "plain":
		return edit.Items == nil && len(edit.HTML) <= maxManagedBody && managedPlain(edit.HTML)
	case "heading":
		return edit.Items == nil && (validManagedInline(edit.HTML) || edit.HTML == "" && edit.Level != 0)
	case "paragraph":
		return edit.Items == nil && validManagedInline(edit.HTML)
	case "list":
		return edit.HTML == "" && len(edit.Items) == len(slot.Items) && !slices.ContainsFunc(edit.Items, func(item string) bool {
			return !validManagedInline(item)
		})
	default:
		return false
	}
}

func ValidateManagedBodyEdits(body ManagedBody, edits []ManagedBodyEdit) error {
	if !ValidHash(body.SourceHash) || len(edits) > len(body.Slots) {
		return ErrInvalid
	}
	seen := make(map[string]bool, len(edits))
	for _, edit := range edits {
		index := slices.IndexFunc(body.Slots, func(slot ManagedBodySlot) bool { return slot.ID == edit.ID })
		if index < 0 || seen[edit.ID] || !validateManagedEdit(body.Slots[index], edit, body.Repair) {
			return ErrInvalid
		}
		seen[edit.ID] = true
	}
	return nil
}

func renderManagedEdit(slot managedSlot, edit ManagedBodyEdit, repair bool) string {
	switch slot.Kind {
	case "plain":
		return edit.HTML
	case "heading":
		if repair && edit.Level != 0 && edit.Level != slot.Level {
			return managedHeadingMarkup(edit.Level, firstManagedText(edit.HTML, slot.HTML))
		}
		return slot.parts[0] + firstManagedText(edit.HTML, slot.HTML) + slot.parts[1]
	case "paragraph":
		return slot.parts[0] + edit.HTML + slot.parts[1]
	case "list":
		var out strings.Builder
		out.WriteString(slot.parts[0])
		for index, item := range edit.Items {
			if index > 0 {
				out.WriteByte('\n')
			}
			out.WriteString("<!-- wp:list-item -->\n<li>" + item + "</li>\n<!-- /wp:list-item -->")
		}
		out.WriteString(slot.parts[1])
		return out.String()
	}
	alt, caption := slot.parts[1], slot.parts[3]
	if edit.Alt != nil {
		alt = html.EscapeString(*edit.Alt)
		if repair {
			alt = ` alt="` + alt + `"`
		}
	}
	if edit.Caption != nil {
		caption = *edit.Caption
	}
	if caption != "" {
		caption = `<figcaption class="wp-element-caption">` + caption + "</figcaption>"
	}
	return slot.parts[0] + alt + slot.parts[2] + caption + slot.parts[4]
}

// ApplyManagedBody recompiles only explicitly edited fields in known slots.
// The source hash is independently checked against the immutable QA evidence
// before this method is used to prepare a signed release.
func ApplyManagedBody(raw string, edits []ManagedBodyEdit) (string, error) {
	return applyManagedBody(raw, edits, false)
}

func ApplyManagedRepairBody(raw string, edits []ManagedBodyEdit) (string, error) {
	return applyManagedBody(raw, edits, true)
}

func applyManagedBody(raw string, edits []ManagedBodyEdit, repair bool) (string, error) {
	slots, err := scanManagedBody(raw, repair)
	if err != nil {
		return "", err
	}
	projected := ManagedBody{SourceHash: Hash([]byte(raw)), Repair: repair}
	for _, slot := range slots {
		projected.Slots = append(projected.Slots, slot.ManagedBodySlot)
	}
	if err := ValidateManagedBodyEdits(projected, edits); err != nil {
		return "", err
	}
	bySlot := make(map[string]ManagedBodyEdit, len(edits))
	for _, edit := range edits {
		bySlot[edit.ID] = edit
	}
	var result strings.Builder
	last := 0
	for _, slot := range slots {
		edit, changed := bySlot[slot.ID]
		if !changed {
			continue
		}
		result.WriteString(raw[last:slot.start])
		result.WriteString(renderManagedEdit(slot, edit, repair))
		last = slot.end
	}
	result.WriteString(raw[last:])
	if result.Len() > maxManagedBody {
		return "", ErrUnsupported
	}
	return result.String(), nil
}
