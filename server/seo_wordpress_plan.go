package server

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	webhtml "golang.org/x/net/html"
)

type wpDraftBlock struct {
	ID      string   `json:"id"`
	Locator string   `json:"locator,omitempty"`
	Kind    string   `json:"kind"`
	Level   int      `json:"level,omitempty"`
	Text    string   `json:"text,omitempty"`
	Items   []string `json:"items,omitempty"`
}

func wpRenderBlocks(blocks []wpDraftBlock) (string, error) {
	var content []string
	for _, block := range blocks {
		text := html.EscapeString(block.Text)
		switch block.Kind {
		case "heading":
			if block.Level < 1 || block.Level > 6 || text == "" {
				return "", wordpress.ErrUnsupported
			}
			level := strconv.Itoa(block.Level)
			options := ""
			if block.Level != 2 {
				options = ` {"level":` + level + `}`
			}
			content = append(content, "<!-- wp:heading"+options+" -->\n<h"+level+" class=\"wp-block-heading\">"+text+"</h"+level+">\n<!-- /wp:heading -->")
		case "paragraph":
			if text == "" {
				return "", wordpress.ErrUnsupported
			}
			content = append(content, "<!-- wp:paragraph -->\n<p>"+text+"</p>\n<!-- /wp:paragraph -->")
		case "list":
			if len(block.Items) == 0 {
				return "", wordpress.ErrUnsupported
			}
			var items []string
			for _, item := range block.Items {
				items = append(items, "<!-- wp:list-item -->\n<li>"+html.EscapeString(item)+"</li>\n<!-- /wp:list-item -->")
			}
			content = append(content, "<!-- wp:list -->\n<ul class=\"wp-block-list\">\n"+strings.Join(items, "\n")+"\n</ul>\n<!-- /wp:list -->")
		default:
			return "", wordpress.ErrUnsupported
		}
	}
	return strings.Join(content, "\n\n"), nil
}

type wpPageBlock struct {
	Index   int    `json:"index"`
	Kind    string `json:"kind"`
	Level   int    `json:"heading_level,omitempty"`
	Locator string `json:"locator"`
	Text    string `json:"text"`
}

type wpFrozenPage struct {
	Source  string            `json:"source_type"`
	Signals map[string]string `json:"signals"`
	Content struct {
		Blocks   []wpPageBlock `json:"blocks"`
		Elements struct {
			Images []struct {
				Alt struct {
					Locator string `json:"locator"`
				} `json:"alt"`
				Src struct {
					Value string `json:"value"`
				} `json:"src"`
			} `json:"images"`
		} `json:"elements"`
	} `json:"content"`
}

type wpLegacyDiff struct {
	Operation string         `json:"operation"`
	Anchor    string         `json:"anchor,omitempty"`
	Before    *wpDraftBlock  `json:"before,omitempty"`
	After     []wpDraftBlock `json:"after"`
}

type wpSegment struct {
	Text     string `json:"text"`
	Href     string `json:"href,omitempty"`
	Existing string `json:"existing_link_id,omitempty"`
}

type wpLegacyOperation struct {
	Kind     string `json:"kind"`
	Locator  string `json:"locator"`
	Expected string `json:"expected_hash"`
	Before   struct {
		Value *string `json:"value"`
	} `json:"before"`
	After string `json:"after"`
	Link  *struct {
		Start  int         `json:"start"`
		End    int         `json:"end"`
		Unit   string      `json:"unit"`
		Text   string      `json:"before_text"`
		Anchor string      `json:"anchor"`
		Before []wpSegment `json:"before_segments"`
		After  []wpSegment `json:"after_segments"`
		Target struct {
			URL  string `json:"url"`
			Page struct {
				ID      string `json:"page_id"`
				Version string `json:"version_id"`
				Path    string `json:"path"`
			} `json:"page"`
		} `json:"target"`
	} `json:"link"`
}

type wpLegacyProposal struct {
	Before struct {
		Title *string `json:"title"`
	} `json:"before"`
	Diff       []wpLegacyDiff      `json:"diff"`
	Operations []wpLegacyOperation `json:"operations"`
}

func wpFieldChange(field, before, after string) wordpress.Change {
	return wordpress.Change{Before: map[string]string{field: before}, After: map[string]string{field: after}}
}

func wpBindPlan(ctx context.Context, tx *db.SEOBridgeTx, c db.SEOBridgeConnection, wc wordpress.Connector, a db.SEOBridgeApproval) (db.SEOBridgePlan, error) {
	p := db.SEOBridgePlan{Task: a.Task, ProfileHash: c.ProfileHash, Command: wordpress.Command{Contract: wordpress.Contract}}
	if a.Decided == nil || a.Decided.Before(c.Enrolled) || len(a.Actions) == 0 {
		return p, db.ErrSEOBridgeState
	}
	if err := wc.HealthCheck(ctx, c.Profile.Identity); err != nil {
		return p, err
	}
	first := a.Actions[0]
	kind, obj := "post", wordpress.Object{}
	var page wpFrozenPage
	if first.PageVersion != "" {
		path, raw, err := tx.PageVersion(first.PageID, first.PageVersion)
		if err != nil {
			return p, err
		}
		p.Path = path
		if !slices.Contains(tx.Site.Paths, p.Path) {
			return p, wordpress.ErrConflict
		}
		if json.Unmarshal(raw, &page) != nil || page.Source != "wordpress_edit_draft" ||
			page.Signals["wp_connection"] != c.ID {
			return p, wordpress.ErrConflict
		}
	} else {
		p.Path = first.PlannedPath
		if !wpValidPlannedPath(p.Path) {
			return p, wordpress.ErrConflict
		}
	}
	if first.Type != "create_body_draft" {
		mapping, err := tx.Object(c, p.Path)
		if err != nil {
			return p, err
		}
		kind = mapping.Kind
		obj, err = wc.ReadBack(ctx, kind, mapping.ID)
		if err != nil {
			return p, err
		}
		if obj.Status != "draft" || obj.Author != c.Profile.Identity.UserID || obj.Version() == "" ||
			(kind == "page" && !c.Profile.Capabilities["page_draft_updates"]) {
			return p, wordpress.ErrUnsupported
		}
		if first.PageVersion != "" {
			if strconv.FormatInt(obj.ID, 10) != page.Signals["wp_id"] || obj.Version() != page.Signals["wp_version"] ||
				wordpress.Digest(obj.Values()) != page.Signals["wp_fields_hash"] {
				return p, wordpress.ErrConflict
			}
		} else if err := wpMatchPlannedDraft(tx, a, obj); err != nil {
			return p, err
		}
	}
	var legacy wpLegacyProposal
	if json.Unmarshal(a.ProposalData, &legacy) != nil {
		return p, wordpress.ErrUnsupported
	}
	values := obj.Values()
	for _, scope := range a.Actions {
		if !wordpress.ValidID(scope.ID) || scope.PageID != first.PageID || scope.PageVersion != first.PageVersion ||
			scope.PlannedPath != first.PlannedPath {
			return p, wordpress.ErrUnsupported
		}
		capability := map[string]string{"create_body_draft": "draft_creation", "update_title": "title_update",
			"update_body_blocks": "content_update", "update_image_alt": "media_alt", "add_internal_links": "internal_links"}[scope.Type]
		if capability == "" || !c.Profile.Capabilities[capability] || !c.Profile.Capabilities["conditional_update"] ||
			!c.Profile.Capabilities["independent_readback"] {
			return p, wordpress.ErrUnsupported
		}
		action := wordpress.Action{ApprovalID: a.ID, ApprovalVersion: a.Version, ActionID: scope.ID,
			Site: c.Site, Remote: c.Remote, Kind: kind, ObjectID: obj.ID, Version: obj.Version(), Type: scope.Type}
		var change wordpress.Change
		var err error
		switch scope.Type {
		case "create_body_draft":
			if len(a.Actions) != 1 || a.Type != "body_proposal" {
				return p, wordpress.ErrUnsupported
			}
			// P3 proposals for new drafts name a planned path outside the
			// site's existing pages. Bind that path only after readback.
			if err := tx.CheckNewDraftPath(p.Path); err != nil {
				return p, err
			}
			if _, err := tx.Object(c, p.Path); !errors.Is(err, db.ErrSEOTaskNotFound) {
				if err == nil {
					err = wordpress.ErrConflict
				}
				return p, err
			}
			change, err = wpDraftChange(a, scope, p.Path)
		case "update_title":
			change, err = wpTitleChange(a, legacy, scope, values["title"])
		case "update_body_blocks":
			change, err = wpBodyChange(legacy, page, scope, values["content"])
		case "add_internal_links":
			change, err = wpLinkChange(ctx, tx, c, wc, legacy, scope, values["content"])
		case "update_image_alt":
			if len(a.Actions) != 1 || kind != "post" {
				return p, wordpress.ErrUnsupported
			}
			var media wordpress.Object
			media, change, err = wpAltChange(ctx, wc, legacy, page, scope, obj)
			if err == nil {
				p.Command.ParentID, p.Command.ParentVersion = obj.ID, obj.Version()
				action.Kind, action.ObjectID, action.Version = "media", media.ID, media.Version()
			}
		}
		if err != nil {
			return p, err
		}
		for field, value := range change.After {
			if len(value) > wordpress.MaxField || len(change.Before[field]) > wordpress.MaxField ||
				strings.ContainsRune(value, 0) || strings.ContainsRune(change.Before[field], 0) ||
				(scope.Type != "create_body_draft" && value == change.Before[field]) {
				return p, wordpress.ErrUnsupported
			}
			values[field] = value
		}
		action.SetChange(change)
		p.Command.Actions = append(p.Command.Actions, action)
	}
	if raw, err := json.Marshal(p.Command); err != nil || len(raw) > 750<<10 {
		return p, wordpress.ErrUnsupported
	}
	return p, nil
}

func wpDraftChange(a db.SEOBridgeApproval, scope db.SEOBridgeScope, path string) (wordpress.Change, error) {
	var rev struct {
		After []wpDraftBlock `json:"after"`
	}
	var root struct {
		Inputs struct {
			Path     string          `json:"path"`
			Baseline json.RawMessage `json:"baseline"`
		} `json:"inputs"`
	}
	if json.Unmarshal(a.Source, &root) != nil || json.Unmarshal(a.ProposalData, &rev) != nil ||
		root.Inputs.Path != path || (len(root.Inputs.Baseline) > 0 && string(root.Inputs.Baseline) != "null") ||
		len(rev.After) < 2 || rev.After[0].Kind != "heading" || rev.After[0].Level != 1 ||
		scope.BeforeHash != wordpress.Digest(nil) || scope.AfterHash != wordpress.Digest(rev.After) ||
		scope.PayloadHash != wordpress.Digest([]any{path, rev.After}) {
		return wordpress.Change{}, wordpress.ErrConflict
	}
	raw, err := wpRenderBlocks(rev.After)
	return wordpress.Change{Before: map[string]string{}, After: map[string]string{"title": rev.After[0].Text, "content": raw}}, err
}

func wpMatchPlannedDraft(tx *db.SEOBridgeTx, a db.SEOBridgeApproval, obj wordpress.Object) error {
	raw, err := tx.ApprovalDraftDependency(a.ID)
	if err != nil {
		return err
	}
	var r struct {
		After []wpDraftBlock `json:"after"`
	}
	if json.Unmarshal(raw, &r) != nil || len(r.After) == 0 {
		return wordpress.ErrUnsupported
	}
	body, err := wpRenderBlocks(r.After)
	if err != nil {
		return err
	}
	fields := obj.Values()
	if fields["title"] != r.After[0].Text || fields["content"] != body {
		return wordpress.ErrConflict
	}
	return nil
}

func (p wpLegacyProposal) operation(scope db.SEOBridgeScope, kind string) (*wpLegacyOperation, error) {
	var match *wpLegacyOperation
	for i := range p.Operations {
		op := &p.Operations[i]
		if op.Kind == kind && op.Locator == scope.Locator && op.Expected == scope.BeforeHash {
			if match != nil {
				return nil, wordpress.ErrConflict
			}
			match = op
		}
	}
	if match == nil {
		return nil, wordpress.ErrUnsupported
	}
	return match, nil
}

func wpTitleChange(a db.SEOBridgeApproval, legacy wpLegacyProposal, scope db.SEOBridgeScope, actual string) (wordpress.Change, error) {
	var before *string
	var after string
	switch a.Type {
	case "page_proposal":
		var rev struct {
			After struct {
				Title string `json:"title"`
			} `json:"after"`
		}
		if json.Unmarshal(a.ProposalData, &rev) != nil || scope.Locator != "head/title" ||
			wordpress.Digest(legacy.Before.Title) != scope.BeforeHash {
			return wordpress.Change{}, wordpress.ErrConflict
		}
		before, after = legacy.Before.Title, rev.After.Title
	case "page_enhancement":
		op, err := legacy.operation(scope, "title")
		if err != nil {
			return wordpress.Change{}, err
		}
		before, after = op.Before.Value, op.After
	}
	if before == nil || *before != actual || wordpress.Digest(after) != scope.AfterHash {
		return wordpress.Change{}, wordpress.ErrConflict
	}
	return wpFieldChange("title", actual, after), nil
}

func wpBodyChange(legacy wpLegacyProposal, page wpFrozenPage, scope db.SEOBridgeScope, actual string) (wordpress.Change, error) {
	index := slices.IndexFunc(page.Content.Blocks, func(block wpPageBlock) bool {
		return block.Locator == scope.Locator && wordpress.Digest(block) == scope.BeforeHash
	})
	if index < 0 {
		return wordpress.Change{}, wordpress.ErrConflict
	}
	block := page.Content.Blocks[index]
	var before []wpDraftBlock
	var after []wpDraftBlock
	var anchor string
	for _, d := range legacy.Diff {
		if d.Before == nil || d.Before.Text != block.Text || d.Before.Locator != scope.Locator {
			continue
		}
		if anchor == "" {
			anchor = d.Anchor
			before = []wpDraftBlock{*d.Before}
			after = []wpDraftBlock{}
			if d.Operation == "insert_after" {
				after = append(after, *d.Before)
			}
		} else if anchor != d.Anchor || wordpress.Digest(d.Before) != wordpress.Digest(before[0]) {
			return wordpress.Change{}, wordpress.ErrConflict
		}
		after = append(after, d.After...)
	}
	if len(before) != 1 || wordpress.Digest(after) != scope.AfterHash {
		return wordpress.Change{}, wordpress.ErrConflict
	}
	old, err := wpRenderBlocks(before)
	if err != nil {
		return wordpress.Change{}, err
	}
	next, err := wpRenderBlocks(after)
	if err != nil {
		return wordpress.Change{}, err
	}
	spans, err := wpBlockSpans(actual)
	if err != nil {
		return wordpress.Change{}, err
	}
	span, err := wpUniqueBlock(actual, spans, "", "", old)
	if err != nil {
		return wordpress.Change{}, err
	}
	return wpFieldChange("content", actual, actual[:span.start]+next+actual[span.end:]), nil
}

func wpLinkChange(ctx context.Context, tx *db.SEOBridgeTx, c db.SEOBridgeConnection, wc wordpress.Connector,
	legacy wpLegacyProposal, scope db.SEOBridgeScope, actual string) (wordpress.Change, error) {
	op, err := legacy.operation(scope, "link")
	if err != nil {
		return wordpress.Change{}, err
	}
	l := op.Link
	if l == nil || l.Unit != "unicode_codepoint" || l.Target.Page.ID != scope.DestinationID ||
		l.Target.Page.Version != scope.DestinationVersion || wordpress.Hash([]byte(l.Text)) != scope.BeforeHash ||
		wordpress.Digest(l.After) != scope.AfterHash {
		return wordpress.Change{}, wordpress.ErrConflict
	}
	path, _, err := tx.PageVersion(scope.DestinationID, scope.DestinationVersion)
	if err != nil {
		return wordpress.Change{}, err
	}
	if path != l.Target.Page.Path || !slices.Contains(tx.Site.Paths, path) || !wc.MatchesPath(l.Target.URL, path) {
		return wordpress.Change{}, wordpress.ErrConflict
	}
	object, err := tx.Object(c, path)
	if err != nil {
		return wordpress.Change{}, err
	}
	target, err := wc.PublishedTarget(ctx, object.Kind, object.ID, path)
	if err != nil {
		return wordpress.Change{}, err
	}
	change, err := wpInsertLink(l.Text, l.Anchor, l.Target.URL, l.Start, l.End, l.Before, l.After, actual)
	if err == nil {
		change.Targets = []wordpress.LinkTarget{target}
	}
	return change, err
}

func wpInsertLink(text, anchor, href string, start, end int, original, approved []wpSegment, actual string) (wordpress.Change, error) {
	runes := []rune(text)
	if start < 0 || start >= end || end > len(runes) || string(runes[start:end]) != anchor ||
		slices.ContainsFunc(original, func(x wpSegment) bool { return x.Href != "" || x.Existing != "" }) {
		return wordpress.Change{}, wordpress.ErrUnsupported
	}
	before, after := string(runes[:start]), string(runes[end:])
	var expected []wpSegment
	if before != "" {
		expected = append(expected, wpSegment{Text: before})
	}
	expected = append(expected, wpSegment{Text: anchor, Href: href})
	if after != "" {
		expected = append(expected, wpSegment{Text: after})
	}
	if !slices.Equal(expected, approved) {
		return wordpress.Change{}, wordpress.ErrConflict
	}
	spans, err := wpBlockSpans(actual)
	if err != nil {
		return wordpress.Change{}, err
	}
	span, err := wpUniqueBlock(actual, spans, "p", text, "")
	if err != nil {
		return wordpress.Change{}, err
	}
	parts := wpPlainMarkup.FindStringSubmatch(span.inner)
	if len(parts) != 4 || parts[2] != html.EscapeString(text) {
		return wordpress.Change{}, wordpress.ErrUnsupported
	}
	link := html.EscapeString(before) + `<a href="` + html.EscapeString(href) + `">` + html.EscapeString(anchor) + "</a>" + html.EscapeString(after)
	updated := wpReplacePlain(actual, span, link)
	return wpFieldChange("content", actual, actual[:span.start]+updated+actual[span.end:]), nil
}

func wpAltChange(ctx context.Context, wc wordpress.Connector, legacy wpLegacyProposal, page wpFrozenPage,
	scope db.SEOBridgeScope, parent wordpress.Object) (wordpress.Object, wordpress.Change, error) {
	var media wordpress.Object
	op, err := legacy.operation(scope, "alt")
	if err != nil {
		return media, wordpress.Change{}, err
	}
	if op.Before.Value == nil || wordpress.Digest(op.After) != scope.AfterHash {
		return media, wordpress.Change{}, wordpress.ErrConflict
	}
	var source string
	for _, image := range page.Content.Elements.Images {
		if image.Alt.Locator == scope.Locator && source == "" {
			source = image.Src.Value
		} else if image.Alt.Locator == scope.Locator {
			return media, wordpress.Change{}, wordpress.ErrConflict
		}
	}
	if source == "" || parent.Content.Raw == nil {
		return media, wordpress.Change{}, wordpress.ErrUnsupported
	}
	id, err := wpImageObject(*parent.Content.Raw, source)
	if err != nil {
		return media, wordpress.Change{}, err
	}
	media, err = wc.ReadMedia(ctx, id)
	if err != nil {
		return media, wordpress.Change{}, err
	}
	if media.Parent != parent.ID || media.Author != parent.Author || media.Status != "inherit" || media.Alt == nil ||
		*media.Alt != *op.Before.Value || media.Version() == "" || !wpMatchesMedia(wc, media.Source, source) {
		return media, wordpress.Change{}, wordpress.ErrConflict
	}
	return media, wpFieldChange("alt", *media.Alt, op.After), nil
}

type wpBlockSpan struct {
	start int
	end   int
	inner string
	kind  string
}

var wpBlockComment = regexp.MustCompile(`(?s)<!--\s*(/?)wp:([a-z0-9_-]+(?:/[a-z0-9_-]+)?)(?:\s.*?)?\s*-->`)
var wpPlainMarkup = regexp.MustCompile(`(?s)^<(p|h[1-6])(?: class="wp-block-heading")?>([^<]*)</(p|h[1-6])>$`)

func wpBlockSpans(raw string) ([]wpBlockSpan, error) {
	tokens := wpBlockComment.FindAllStringSubmatchIndex(raw, 4097)
	if len(tokens) == 4097 {
		return nil, wordpress.ErrUnsupported
	}
	type open struct {
		start, end int
		kind       string
	}
	var stack []open
	var blocks []wpBlockSpan
	for _, pos := range tokens {
		name := raw[pos[4]:pos[5]]
		self := strings.HasSuffix(strings.TrimSpace(raw[pos[0]:pos[1]-3]), "/")
		if pos[2] == pos[3] {
			if !self {
				stack = append(stack, open{pos[0], pos[1], name})
			}
			continue
		}
		i := len(stack) - 1
		if i < 0 || stack[i].kind != name {
			return nil, wordpress.ErrUnsupported
		}
		item := stack[i]
		stack = stack[:i]
		if i == 0 {
			blocks = append(blocks, wpBlockSpan{item.start, pos[1], strings.TrimSpace(raw[item.end:pos[0]]), name})
		}
	}
	if len(stack) != 0 {
		return nil, wordpress.ErrUnsupported
	}
	return blocks, nil
}

func wpUniqueBlock(raw string, blocks []wpBlockSpan, tag, text, exact string) (wpBlockSpan, error) {
	var found *wpBlockSpan
	for _, block := range blocks {
		match := exact != "" && raw[block.start:block.end] == exact
		if tag != "" {
			parts := wpPlainMarkup.FindStringSubmatch(block.inner)
			kind := "heading"
			if tag == "p" {
				kind = "paragraph"
			}
			match = block.kind == kind && len(parts) == 4 && parts[1] == tag && parts[3] == tag && html.UnescapeString(parts[2]) == text
		}
		if match {
			if found != nil {
				return wpBlockSpan{}, wordpress.ErrConflict
			}
			found = &block
		}
	}
	if found == nil {
		return wpBlockSpan{}, wordpress.ErrUnsupported
	}
	return *found, nil
}

func wpReplacePlain(raw string, block wpBlockSpan, htmlText string) string {
	content := wpPlainMarkup.FindStringSubmatchIndex(block.inner)
	if len(content) != 8 {
		return raw[block.start:block.end]
	}
	start, end := content[4], content[5]
	return strings.Replace(raw[block.start:block.end], block.inner, block.inner[:start]+htmlText+block.inner[end:], 1)
}

var wpImageID = regexp.MustCompile(`\bwp-image-([1-9][0-9]*)\b`)

func wpImageObject(raw, source string) (int64, error) {
	tokens := webhtml.NewTokenizer(strings.NewReader(raw))
	var id int64
	for kind := tokens.Next(); kind != webhtml.ErrorToken; kind = tokens.Next() {
		if kind != webhtml.StartTagToken && kind != webhtml.SelfClosingTagToken {
			continue
		}
		node := tokens.Token()
		if node.Data != "img" {
			continue
		}
		var src, class string
		for _, attr := range node.Attr {
			if attr.Key == "src" {
				src = attr.Val
			} else if attr.Key == "class" {
				class = attr.Val
			}
		}
		if src != source {
			continue
		}
		match := wpImageID.FindAllStringSubmatch(class, 2)
		if id != 0 || len(match) != 1 {
			return 0, wordpress.ErrConflict
		}
		var err error
		id, err = strconv.ParseInt(match[0][1], 10, 64)
		if err != nil {
			return 0, wordpress.ErrUnsupported
		}
	}
	if id == 0 {
		return 0, wordpress.ErrUnsupported
	}
	return id, nil
}

func wpMatchesMedia(c wordpress.Connector, link, source string) bool {
	u, err := url.Parse(source)
	if err != nil {
		return false
	}
	if u.IsAbs() && !c.MatchesPath(source, u.Path) {
		return false
	}
	return u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Host == "" && !u.IsAbs() && strings.HasPrefix(u.Path, "/") &&
		c.MatchesPath(link, u.Path) || u.IsAbs() && c.MatchesPath(source, u.Path) && c.MatchesPath(link, u.Path)
}

// Sites may approve the creation of a draft at a planned path that is absent
// from the current page inventory, as required by the Approval@1 contract.
func wpValidPlannedPath(value string) bool {
	return len(value) > 1 && len(value) <= 255 && strings.HasPrefix(value, "/") && path.Clean(value) == value &&
		!strings.ContainsFunc(value, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune("/-_.", r)
		})
}
