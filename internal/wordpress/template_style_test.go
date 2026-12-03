package wordpress

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestTemplateCandidateDerivesPublicStyleProbes(t *testing.T) {
	block := `<!-- wp:group {"layout":{"type":"flex","orientation":"vertical"},"className":"original"} -->
<div class="wp-block-group original"><p>正文与链接不变</p></div><!-- /wp:group -->`
	changedClass := strings.ReplaceAll(block, "original", "approved")
	changedLayout := strings.ReplaceAll(block, "vertical", "horizontal")
	for _, scenario := range []struct {
		name, before, after, selector, property string
		css                                     bool
	}{
		{"区块容器类名", block, changedClass, "div.approved", "attribute-class", false},
		{"区块原生布局", block, changedLayout, "div.original", "flex-direction", false},
		{"PHP内联样式", `<?php get_header(); ?><main><div id="feature" style="gap: 1px">正文</div></main>`,
			`<?php get_header(); ?><main><div id="feature" style="gap: 2px">正文</div></main>`, "div#feature", "gap", false},
		{"PHP生成的样式段", `<?php get_header(); ?><style>.feature{background-color:green}</style>`,
			`<?php get_header(); ?><style>.feature{background-color:blue}</style>`, ".feature", "background-color", false},
		{"媒体条件", `@media(max-width: 400px){main{width: 100px}}`,
			`@media(max-width: 500px){main{width: 100px}}`, "main", "width", true},
		{"CSS字符串中的分号", `div.feature{font-family:"Label; Old"}`,
			`div.feature{font-family:"Label; New"}`, "div.feature", "font-family", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			probes, err := TemplateStyleProbes(scenario.before, scenario.after, scenario.css)
			expected := TemplateComputedStyle{Selector: scenario.selector, Property: scenario.property}
			if scenario.property == "flex-direction" {
				expected.Value = "row"
			}
			if err != nil || !slices.Contains(probes, expected) {
				t.Fatalf("candidate %s has no required browser observation: %+v %v", scenario.name, probes, err)
			}
		})
	}
	for _, pair := range [][2]string{
		{`<?php wp_add_inline_style('theme', 'div{color:red}'); ?>`, `<?php wp_add_inline_style('theme', 'div{color:green}'); ?>`},
		{`<style>.feature{--accent:green}</style>`, `<style>.feature{--accent:blue}</style>`},
	} {
		if probes, err := TemplateStyleProbes(pair[0], pair[1], false); err == nil {
			t.Errorf("unbound dynamic styling was allowed: %+v", probes)
		}
	}
	if probes, err := TemplateStyleProbes(block, strings.ReplaceAll(block, "正文", "新正文"), false); err != nil || len(probes) != 0 {
		t.Fatalf("text-only candidate froze unrelated styles: %+v %v", probes, err)
	}
}

func TestTemplatePublicClassProofDetectsStaleContainerWithoutChangingBody(t *testing.T) {
	const origin = "https://editor.example"
	before := `<main><div class="before wp-container-generated-999"><p>正文不变</p></div></main>`
	after := `<main><div class="after wp-container-generated-123"><p>正文不变</p></div></main>`
	beforeFull, beforeBody := TemplateRenderDigests(before, origin, "/")
	afterFull, afterBody := TemplateRenderDigests(after, origin, "/")
	want := []TemplateComputedStyle{{Selector: "div.after", Property: "attribute-class", Value: "after"}}
	if beforeFull != afterFull || beforeBody != afterBody || MatchTemplateStyleClasses(before, want) || !MatchTemplateStyleClasses(after, want) {
		t.Fatal("a class-only candidate must have its own projection and ignore unrelated generated classes")
	}
}

func TestElementorStyleProbeChecksActualComputedDirection(t *testing.T) {
	probes, err := ElementorStyleProbes(8, ElementorEdits{Changes: []ElementorEdit{
		{Node: "abc1234", Field: "flex_direction", Value: json.RawMessage(`"row"`)},
	}})
	want := []TemplateComputedStyle{{Selector: ".elementor-8 .elementor-element-abc1234", Property: "flex-direction", Value: "row"}}
	if err != nil || !slices.Equal(probes, want) {
		t.Fatalf("Elementor direction evidence=%+v %v", probes, err)
	}
}

func TestTemplateRouteStyleProbesPreferNativeClassToSharedWrapper(t *testing.T) {
	before := `<!-- wp:group {"className":"old"} -->
<div class="wp-block-group old"><p>Original</p></div>
<!-- /wp:group -->
<!-- wp:group {"className":"removed"} -->
<div class="wp-block-group removed"><p>Removed</p></div>
<!-- /wp:group -->`
	kept, _, _ := strings.Cut(before, `<!-- wp:group {"className":"removed"} -->`)
	after := strings.ReplaceAll(kept, "old", "new")
	probes, err := TemplateRouteStyleProbes(before, after, false)
	if err != nil {
		t.Fatal(err)
	}
	var rename, removal bool
	for _, probe := range probes {
		if probe.Selector == "div.wp-block-group" || probe.OriginalSelector == "div.wp-block-group" {
			t.Fatalf("shared wrapper cannot identify the changed container: %+v", probe)
		}
		rename = rename || (probe.Selector == "div.new" && probe.OriginalSelector == "div.old" &&
			probe.Property == "attribute-class" && !probe.Missing)
		removal = removal || (probe.Selector == "div.removed" && probe.OriginalSelector == "div.removed" &&
			probe.Property == "display" && probe.Missing)
	}
	if !rename || !removal {
		t.Fatalf("missing changed or removed native container: %+v", probes)
	}
}
