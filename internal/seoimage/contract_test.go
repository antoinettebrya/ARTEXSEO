package seoimage

import (
	"errors"
	"testing"
)

func TestBodyPlanUsesStableApprovedSlots(t *testing.T) {
	body := Body{Contract: BodyVersion, Nodes: []Node{
		{ID: "s1", Kind: "heading", Level: 2, Inlines: []Inline{{Text: "原理"}}},
		{ID: "s1-p1", Kind: "paragraph", Inlines: []Inline{{Text: "参见 "}, {Text: "指南", Href: "/guide/", Emphasis: "strong"}}},
		{ID: "list", Kind: "list", Ordered: true, Items: [][]Inline{{{Text: "第一项"}}, {{Text: "第二项", Emphasis: "em"}}}},
	}}
	if err := ValidateBody(body, []string{"/guide/"}); err != nil {
		t.Fatal(err)
	}
	if FixedSpine(body) {
		t.Fatal("fixed layout unexpectedly allows rich markup and added lists")
	}
	plan := []PlanItem{
		{ID: "overview", Purpose: "流程图", After: "s1-p1", AspectRatio: "16:9", Usage: "informative", Alt: "逐步流程", Featured: true, Required: true},
		{ID: "texture", Purpose: "装饰用", After: "list", AspectRatio: "1:1", Usage: "decorative"},
	}
	if err := ValidatePlan(plan, body, 2, 1); err != nil {
		t.Fatal(err)
	}
	if err := ValidatePlan(nil, body, 0, 0); err != nil {
		t.Fatal(err)
	}
	badPlan := append([]PlanItem(nil), plan...)
	badPlan[1].ID = badPlan[0].ID
	if err := ValidatePlan(badPlan, body, 2, 1); !errors.Is(err, ErrContract) {
		t.Fatal("duplicate plan asset was accepted")
	}
	badPlan = append([]PlanItem(nil), plan...)
	badPlan[0].After = "unapproved"
	if err := ValidatePlan(badPlan, body, 2, 1); !errors.Is(err, ErrContract) {
		t.Fatal("unknown body slot was accepted")
	}
	badPlan = append([]PlanItem(nil), plan...)
	badPlan[1].Alt = "Incorrect"
	if err := ValidatePlan(badPlan, body, 2, 1); !errors.Is(err, ErrContract) {
		t.Fatal("decorative image got nonempty Alt")
	}
	for _, href := range []string{"https://else.example/", "//else.example/", "/../guide/", "/guide/?foo=x", "/guide/#anchor", "/a%2fguide/", "/a\\b/"} {
		body.Nodes[1].Inlines[1].Href = href
		if err := ValidateBody(body, []string{href}); !errors.Is(err, ErrContract) {
			t.Fatalf("unsafe href passed: %q", href)
		}
	}
}
