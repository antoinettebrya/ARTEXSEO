package server

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
)

func readSEOImageContext(t *testing.T, draft db.SEOArticleDraft, plan seoimage.PlanItem) (seoImageEditorialContext, string) {
	t.Helper()
	raw, err := seoImageContext(draft, plan, "zh-cn")
	if err != nil {
		t.Fatal(err)
	}
	var data seoImageEditorialContext
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatal(err)
	}
	return data, raw
}

func TestSEOImageContextUsesApprovedAnchorAndItsSection(t *testing.T) {
	paragraph := func(id, text string) seoimage.Node {
		return seoimage.Node{ID: id, Kind: "paragraph", Inlines: []seoimage.Inline{{Text: text}}}
	}
	heading := func(id, text string, level int) seoimage.Node {
		return seoimage.Node{ID: id, Kind: "heading", Level: level, Inlines: []seoimage.Inline{{Text: text}}}
	}
	draft := db.SEOArticleDraft{Title: "跨站维护入门", H1: "日常检查流程", Description: "按阶段检查状态",
		Body: &seoimage.Body{Contract: seoimage.BodyVersion, Nodes: []seoimage.Node{
			heading("early", "准备阶段", 2),
			paragraph("early-one", strings.Repeat("首", 1400)),
			paragraph("early-two", strings.Repeat("段", 1400)),
			paragraph("early-three", strings.Repeat("不", 1400)),
			heading("late", "检查主题", 2),
			heading("late-sub", "检查入口", 3),
			paragraph("prior", "先保存快照"),
			{ID: "target-list", Kind: "list", Items: [][]seoimage.Inline{
				{{Text: "打开"}, {Text: "检查表", Href: "/checklist/", Emphasis: "strong"}},
				{{Text: "记录结果"}},
			}},
			paragraph("after", "接着比对列表"),
			heading("new", "后续流程", 2),
			paragraph("last", "关闭任务"),
		}},
	}
	got, raw := readSEOImageContext(t, draft, seoimage.PlanItem{After: "target-list", Featured: true})
	want := seoImageEditorialContext{Language: "zh-cn", Title: "跨站维护入门", H1: "日常检查流程",
		Heading: "检查主题", Subheading: "检查入口", Anchor: "target-list", AnchorKind: "list",
		Target: "打开检查表；记录结果", Previous: "先保存快照", Next: "接着比对列表"}
	if got != want || strings.Contains(raw, "/checklist/") || strings.Contains(raw, "首") {
		t.Fatalf("wrong context for late anchor: %+v", got)
	}
	got, _ = readSEOImageContext(t, draft, seoimage.PlanItem{After: "new"})
	if got.Heading != "后续流程" || got.Subheading != "" || got.Target != "后续流程" ||
		got.Previous != "" || got.Next != "关闭任务" {
		t.Fatalf("heading anchor included context from the previous section: %+v", got)
	}
	got, _ = readSEOImageContext(t, draft, seoimage.PlanItem{After: "after"})
	if got.Next != "" {
		t.Fatalf("paragraph anchor crossed the next section: %+v", got)
	}
	got, _ = readSEOImageContext(t, draft, seoimage.PlanItem{Featured: true})
	if got.Anchor != "" || got.Target != "" || got.Summary != draft.Description ||
		got.Lead != strings.Repeat("首", 400) || got.Language != "zh-cn" {
		t.Fatalf("featured-only context did not use the opening summary: %+v", got)
	}
}

func TestSEOImageContextRejectsMissingAnchorAndBoundsUnicode(t *testing.T) {
	const long = "工程调试"
	draft := db.SEOArticleDraft{Title: strings.Repeat(long, 80),
		Body: &seoimage.Body{Contract: seoimage.BodyVersion, Nodes: []seoimage.Node{
			{ID: "prior", Kind: "paragraph", Inlines: []seoimage.Inline{{Text: strings.Repeat(long, 350)}}},
			{ID: "target", Kind: "paragraph", Inlines: []seoimage.Inline{{Text: strings.Repeat(long, 350)}}},
			{ID: "after", Kind: "paragraph", Inlines: []seoimage.Inline{{Text: strings.Repeat(long, 350)}}},
		}},
	}
	got, raw := readSEOImageContext(t, draft, seoimage.PlanItem{After: "target"})
	if !utf8.ValidString(raw) || utf8.RuneCountInString(got.Title) != 120 ||
		utf8.RuneCountInString(got.Target) != 1400 || utf8.RuneCountInString(got.Previous) != 220 ||
		utf8.RuneCountInString(got.Next) != 220 {
		t.Fatalf("incorrect character bounds in image context: %+v", got)
	}
	for _, plan := range []seoimage.PlanItem{{After: "missing", Featured: true}, {}} {
		if _, err := seoImageContext(draft, plan, "zh-cn"); !errors.Is(err, seoimage.ErrContract) {
			t.Fatalf("invalid plan %+v was accepted: %v", plan, err)
		}
	}
	if _, err := seoImageContext(draft, seoimage.PlanItem{After: "target"}, ""); !errors.Is(err, seoimage.ErrContract) {
		t.Fatalf("missing frozen language was accepted: %v", err)
	}
}
