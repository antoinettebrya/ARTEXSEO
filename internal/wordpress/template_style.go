package wordpress

import (
	"encoding/json"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

const MaxTemplateStyleProbes = 64

// TemplateStyleProbes selects the browser observations required by changes in a
// stylesheet or static markup. The resulting values come from isolated preview.
func TemplateStyleProbes(before, after string, stylesheet bool) ([]TemplateComputedStyle, error) {
	return templateStyleProbes(before, after, stylesheet, false)
}

// TemplateRouteStyleProbes additionally identifies the corresponding selector
// in the unmodified source when its location can be derived from the change.
func TemplateRouteStyleProbes(before, after string, stylesheet bool) ([]TemplateComputedStyle, error) {
	return templateStyleProbes(before, after, stylesheet, true)
}

func templateStyleProbes(before, after string, stylesheet, trackOriginal bool) ([]TemplateComputedStyle, error) {
	if before == after {
		return nil, nil
	}
	if stylesheet {
		probes, err := stylesheetProbes(before, after)
		if trackOriginal {
			for i := range probes {
				probes[i].OriginalSelector = probes[i].Selector
			}
		}
		return probes, err
	}
	if !slices.Equal(phpStyleExpressions(before), phpStyleExpressions(after)) {
		return nil, ErrUnsupported
	}
	oldMarkup, oldCSS, err := templateStyledMarkup(before)
	if err != nil {
		return nil, err
	}
	newMarkup, newCSS, err := templateStyledMarkup(after)
	if err != nil {
		return nil, err
	}
	probes, err := stylesheetProbes(oldCSS, newCSS)
	if err != nil {
		return nil, err
	}
	if trackOriginal {
		for i := range probes {
			probes[i].OriginalSelector = probes[i].Selector
		}
	}
	for key, old := range oldMarkup {
		if _, ok := newMarkup[key]; !ok && old.hasStyle() {
			// The existing render projection covers supported semantic nodes.
			// A removed styled container also needs a public DOM absence check.
			selector := old.selector(templateMarkupStyle{})
			probe := TemplateComputedStyle{Selector: selector, Property: "display", Missing: true}
			if trackOriginal {
				probe.OriginalSelector = selector
			}
			probes = append(probes, probe)
		}
	}
	for key, desired := range newMarkup {
		old, exists := oldMarkup[key]
		if old.class == desired.class && old.style == desired.style && maps.Equal(old.block, desired.block) {
			continue
		}
		selector := desired.selector(old)
		properties := map[string]string{}
		if old.class != desired.class || !maps.Equal(old.block, desired.block) {
			for _, property := range templateLayoutProperties {
				properties[property] = ""
			}
			properties["attribute-class"] = ""
			if old.block["layout"] != desired.block["layout"] {
				for property, expected := range blockLayoutExpectations(desired.block["layout"]) {
					properties[property] = expected
				}
			}
			if old.block["align"] != desired.block["align"] {
				var align string
				if json.Unmarshal([]byte(desired.block["align"]), &align) == nil &&
					slices.Contains([]string{"wide", "full", "left", "center", "right"}, align) &&
					!strings.HasSuffix(selector, ".align"+align) {
					selector += ".align" + align
				}
			}
		}
		if old.style != desired.style {
			oldDeclarations, newDeclarations := cssDeclarations(old.style), cssDeclarations(desired.style)
			for property, value := range oldDeclarations {
				if newDeclarations[property] != value {
					properties[property] = ""
				}
			}
			for property, value := range newDeclarations {
				if oldDeclarations[property] != value {
					properties[property] = ""
				}
			}
			properties["attribute-style"] = ""
		}
		for property, expected := range properties {
			probe := TemplateComputedStyle{Selector: selector, Property: property, Value: expected}
			if trackOriginal && exists {
				probe.OriginalSelector = old.selector(templateMarkupStyle{})
			}
			probes = append(probes, probe)
		}
	}
	return MergeTemplateStyleProbes(probes)
}

func blockLayoutExpectations(raw string) map[string]string {
	var layout struct {
		Type, Orientation, JustifyContent, FlexWrap string
	}
	if json.Unmarshal([]byte(raw), &layout) != nil || layout.Type != "flex" {
		return nil
	}
	expected := map[string]string{"display": "flex"}
	if direction := map[string]string{"horizontal": "row", "vertical": "column"}[layout.Orientation]; direction != "" {
		expected["flex-direction"] = direction
	}
	if justification := map[string]string{"left": "flex-start", "center": "center", "right": "flex-end",
		"space-between": "space-between"}[layout.JustifyContent]; justification != "" {
		expected["justify-content"] = justification
	}
	if layout.FlexWrap == "wrap" || layout.FlexWrap == "nowrap" {
		expected["flex-wrap"] = layout.FlexWrap
	}
	return expected
}

// ElementorStyleProbes specifies the browser-computed outcome of native layout
// changes. Its input was independently checked against the frozen document.
func ElementorStyleProbes(object int64, edits ElementorEdits) ([]TemplateComputedStyle, error) {
	var probes []TemplateComputedStyle
	for _, edit := range edits.Changes {
		if edit.Field != "flex_direction" {
			continue
		}
		var value string
		if !elementorNode.MatchString(edit.Node) || json.Unmarshal(edit.Value, &value) != nil ||
			!slices.Contains([]string{"row", "column", "row-reverse", "column-reverse"}, value) {
			return nil, ErrInvalid
		}
		probes = append(probes, TemplateComputedStyle{
			Selector: ".elementor-" + strconv.FormatInt(object, 10) + " .elementor-element-" + edit.Node,
			Property: "flex-direction", Value: value,
		})
	}
	return MergeTemplateStyleProbes(probes)
}

func MergeTemplateStyleProbes(probes []TemplateComputedStyle) ([]TemplateComputedStyle, error) {
	type key struct{ selector, property string }
	seen := make(map[key]TemplateComputedStyle, len(probes))
	for _, probe := range probes {
		if !probe.ValidProbe() {
			return nil, ErrUnsupported
		}
		if probe.OriginalSelector != "" && !templateStyleSelector.MatchString(probe.OriginalSelector) {
			return nil, ErrUnsupported
		}
		k := key{probe.Selector, probe.Property}
		existing, found := seen[k]
		if found && existing.OriginalSelector != probe.OriginalSelector {
			// Ambiguous provenance still requires the candidate selector to be
			// present. It cannot establish a route where the probe is inapplicable.
			existing.OriginalSelector, probe.OriginalSelector = "", ""
			seen[k] = existing
		}
		if !found || existing.Value == "" && !existing.Missing {
			seen[k] = probe
		} else if (probe.Value != "" || probe.Missing) && existing != probe {
			return nil, ErrUnsupported
		}
	}
	if len(seen) > MaxTemplateStyleProbes {
		return nil, ErrUnsupported
	}
	return slices.SortedFunc(maps.Values(seen), func(a, b TemplateComputedStyle) int {
		if a.Selector != b.Selector {
			return strings.Compare(a.Selector, b.Selector)
		}
		return strings.Compare(a.Property, b.Property)
	}), nil
}

var templateLayoutProperties = []string{
	"display", "flex-direction", "flex-wrap", "flex-grow", "flex-basis", "justify-content", "align-items",
	"grid-template-columns", "grid-template-rows", "gap", "width", "height", "margin", "padding",
	"position", "overflow", "transform", "visibility", "opacity", "background-color", "color",
	"font-size", "font-weight", "line-height", "text-align",
}

type templateMarkupStyle struct {
	tag, id, class, style string
	block                 map[string]string
}

func (s templateMarkupStyle) hasStyle() bool {
	return s.class != "" || s.style != "" || len(s.block) != 0
}

var templateIdentifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_-]*$`)
var templatePHPFragment = regexp.MustCompile(`(?s)<\?(?:php\b|=).*?(?:\?>|$)`)
var templatePHPStyleSignal = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:style|styles|stylesheet|css|class|classes|layout)(?:$|[^a-z])|wp_(?:enqueue|add_inline|dequeue|register|deregister)_style`)

func phpStyleExpressions(raw string) []string {
	var result []string
	for _, fragment := range templatePHPFragment.FindAllString(raw, -1) {
		for line := range strings.SplitSeq(fragment, "\n") {
			if templatePHPStyleSignal.MatchString(line) {
				result = append(result, strings.TrimSpace(line))
			}
		}
	}
	return result
}

func (s templateMarkupStyle) selector(previous templateMarkupStyle) string {
	if templateIdentifier.MatchString(s.id) {
		return s.tag + "#" + s.id
	}
	// Prefer the class declared by the candidate or the native Block attribute,
	// over generic WordPress wrapper classes shared with unrelated containers.
	classes := strings.Fields(s.class + " " + s.block["className"])
	oldClasses := strings.Fields(previous.class + " " + previous.block["className"])
	for _, class := range slices.Backward(classes) {
		if !slices.Contains(oldClasses, class) && templateIdentifier.MatchString(class) {
			return s.tag + "." + class
		}
	}
	for _, class := range slices.Backward(classes) {
		if templateIdentifier.MatchString(class) {
			return s.tag + "." + class
		}
	}
	return s.tag
}

// WordPress block attributes can change the final browser layout even when the
// HTML between block comments is byte-for-byte unchanged.
func templateStyledMarkup(raw string) (map[string]templateMarkupStyle, string, error) {
	z := html.NewTokenizer(strings.NewReader(raw))
	result, tags := map[string]templateMarkupStyle{}, map[string]int{}
	var pending map[string]string
	var css strings.Builder
	var inStyle bool
	for {
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() != io.EOF {
				return nil, "", z.Err()
			}
			return result, css.String(), nil
		case html.CommentToken:
			token := strings.TrimSpace(z.Token().Data)
			pending = nil
			if strings.HasPrefix(token, "wp:") && !strings.HasSuffix(token, "/") {
				_, data, ok := strings.Cut(token, " ")
				if !ok {
					continue
				}
				var attributes map[string]json.RawMessage
				if json.Unmarshal([]byte(data), &attributes) != nil {
					continue
				}
				pending = map[string]string{}
				for _, field := range []string{"layout", "style", "align"} {
					if value := attributes[field]; len(value) > 0 {
						var normalized any
						if json.Unmarshal(value, &normalized) == nil {
							stable, _ := json.Marshal(normalized)
							pending[field] = string(stable)
						}
					}
				}
				var class string
				if json.Unmarshal(attributes["className"], &class) == nil {
					pending["className"] = strings.Join(strings.Fields(class), " ")
				}
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			token := z.Token()
			if token.Data == "style" {
				inStyle = true
			}
			node := templateMarkupStyle{tag: token.Data, block: pending}
			pending = nil
			for _, attr := range token.Attr {
				switch attr.Key {
				case "id":
					node.id = attr.Val
				case "class":
					node.class = strings.Join(strings.Fields(attr.Val), " ")
				case "style":
					node.style = strings.TrimSpace(attr.Val)
				}
			}
			key := token.Data + "#" + strconv.Itoa(tags[token.Data])
			tags[token.Data]++
			if templateIdentifier.MatchString(node.id) {
				key = "#" + node.id
			}
			result[key] = node
		case html.TextToken:
			if inStyle {
				css.Write(z.Text())
			}
		case html.EndTagToken:
			if z.Token().Data == "style" {
				inStyle = false
				css.WriteByte('\n')
			}
		}
	}
}

type templateCSSDeclaration struct{ scope, selector, property string }

func stylesheetProbes(before, after string) ([]TemplateComputedStyle, error) {
	beforeImports := templateStyleImport.FindAllString(templateStyleComment.ReplaceAllString(before, ""), -1)
	afterImports := templateStyleImport.FindAllString(templateStyleComment.ReplaceAllString(after, ""), -1)
	if !slices.Equal(beforeImports, afterImports) {
		return nil, ErrUnsupported
	}
	previous, target := indexedStyleRules(before), indexedStyleRules(after)
	var probes []TemplateComputedStyle
	for declaration, value := range previous {
		if target[declaration] != value {
			probes = append(probes, TemplateComputedStyle{Selector: declaration.selector, Property: declaration.property})
		}
	}
	for declaration, value := range target {
		if previous[declaration] != value {
			probes = append(probes, TemplateComputedStyle{Selector: declaration.selector, Property: declaration.property})
		}
	}
	return MergeTemplateStyleProbes(probes)
}

func indexedStyleRules(raw string) map[templateCSSDeclaration]string {
	// Only leaf declarations contribute browser probes. Keep enclosing
	// conditions in the key so changing a breakpoint also demands proof.
	rules := make(map[templateCSSDeclaration]string)
	raw = templateStyleComment.ReplaceAllString(raw, "")
	var scope []string
	for len(raw) != 0 {
		boundary := cssDelimiter(raw, "{}")
		if boundary < 0 {
			break
		}
		if raw[boundary] == '}' {
			if len(scope) > 0 {
				scope = scope[:len(scope)-1]
			}
			raw = raw[boundary+1:]
			continue
		}
		prelude := strings.TrimSpace(raw[:boundary])
		for marker := cssDelimiter(prelude, ";"); marker >= 0; marker = cssDelimiter(prelude, ";") {
			prelude = strings.TrimSpace(prelude[marker+1:])
		}
		tail := raw[boundary+1:]
		next := cssDelimiter(tail, "{}")
		if next < 0 {
			break
		}
		if tail[next] == '{' {
			scope = append(scope, strings.Join(strings.Fields(prelude), " "))
			raw = tail
			continue
		}
		for _, selector := range strings.Split(prelude, ",") {
			selector = strings.Join(strings.Fields(strings.ReplaceAll(selector, ">", " > ")), " ")
			for property, value := range cssDeclarations(tail[:next]) {
				key := templateCSSDeclaration{strings.Join(scope, " "), selector, property}
				rules[key] += "\x00" + value
			}
		}
		raw = tail[next+1:]
	}
	return rules
}

func cssDeclarations(raw string) map[string]string {
	result := map[string]string{}
	for raw != "" {
		declaration := raw
		if end := cssDelimiter(raw, ";"); end >= 0 {
			declaration, raw = raw[:end], raw[end+1:]
		} else {
			raw = ""
		}
		property, value, ok := strings.Cut(declaration, ":")
		property = strings.TrimSpace(strings.ToLower(property))
		if ok && property != "" {
			result[property] += "\x00" + strings.TrimSpace(value)
		}
	}
	return result
}

func cssDelimiter(raw, delimiters string) int {
	var quote byte
	var depth int
	for i := 0; i < len(raw); i++ {
		char := raw[i]
		switch {
		case char == '\\':
			i++
		case quote != 0:
			if char == quote {
				quote = 0
			}
		case char == '"' || char == '\'':
			quote = char
		case char == '(' || char == '[':
			depth++
		case char == ')' || char == ']':
			depth--
		case depth == 0 && strings.IndexByte(delimiters, char) >= 0:
			return i
		}
	}
	return -1
}
