package wordpress

import (
	"slices"
	"strings"

	"golang.org/x/net/html"
)

const (
	PageIssueImageAlt        = "image_alt_missing"
	PageIssueHeading         = "heading_level_gap"
	PageIssueLinkDestination = "link_destination_missing"
	PageIssueLinkTarget      = "link_target_missing"
)

func IsManagedBodyIssue(reason string) bool {
	return reason == PageIssueImageAlt || reason == PageIssueHeading || reason == PageIssueLinkDestination || reason == PageIssueLinkTarget
}

// ManagedBodyIssues inspects the editable document's native rendered markup.
// Missing targets require independent catalog evidence. Empty Alt is valid
// for decorative images and is distinct from an omitted attribute.
func ManagedBodyIssues(body string, missingTargets []string) []string {
	var issues []string
	add := func(reason string) {
		if !slices.Contains(issues, reason) {
			issues = append(issues, reason)
		}
	}
	reader := html.NewTokenizer(strings.NewReader(body))
	lastHeading := 1
	for token := reader.Next(); token != html.ErrorToken; token = reader.Next() {
		if token != html.StartTagToken && token != html.SelfClosingTagToken {
			continue
		}
		node := reader.Token()
		if len(node.Data) == 2 && node.Data[0] == 'h' && node.Data[1] >= '1' && node.Data[1] <= '6' {
			level := int(node.Data[1] - '0')
			if level > lastHeading+1 {
				add(PageIssueHeading)
			}
			lastHeading = level
		}
		switch node.Data {
		case "img":
			if !slices.ContainsFunc(node.Attr, func(attr html.Attribute) bool { return attr.Key == "alt" }) {
				add(PageIssueImageAlt)
			}
		case "a":
			if index := slices.IndexFunc(node.Attr, func(attr html.Attribute) bool { return attr.Key == "href" }); index < 0 || strings.TrimSpace(node.Attr[index].Val) == "" {
				add(PageIssueLinkDestination)
			} else if slices.Contains(missingTargets, node.Attr[index].Val) {
				add(PageIssueLinkTarget)
			}
		}
	}
	slices.Sort(issues)
	return issues
}
