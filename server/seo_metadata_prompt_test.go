package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/llm"
)

func TestSEOProviderReceivesFrozenMetadataLanguage(t *testing.T) {
	for _, language := range []struct {
		code string
		goal string
	}{
		{"zh-cn", "Improve the article metadata"},
		{"en", "改进文章的搜索标题和描述"},
	} {
		for _, phase := range []struct {
			kind    string
			role    string
			version int
		}{
			{"write", db.SEOContentRole, 31},
			{"repair", db.SEORepairerRole, 32},
			{"review", db.SEOReviewerRole, 33},
			{"final_qa", db.SEOFinalQARole, 33},
		} {
			t.Run(language.code+"/"+phase.kind, func(t *testing.T) {
				definition := db.SEOWorkflowStageSpec{Key: phase.kind, Role: phase.role, ContractVersion: phase.version}
				stage := db.SEOClaimedWorkflowStage{SEOWorkflowStage: db.SEOWorkflowStage{Type: phase.kind, Definition: definition}}
				input := db.SEOWorkflowInput{
					SEOTaskDetails: db.SEOTaskDetails{Goal: language.goal},
					Definition:     definition,
					Editorial:      &db.SEOEditorialInput{Language: language.code},
				}
				payload, err := json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				calls := 0
				provider := seoWorkflowFixtureProvider{complete: func(_ context.Context, request llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
					calls++
					prompt := strings.Join(request.System, "\n")
					if !strings.Contains(prompt, "Use the frozen editorial.language for editorial prose, including seo_title and meta_description.") ||
						strings.Contains(prompt, "Respond in the goal's language") || strings.Contains(prompt, "简体中文") {
						t.Error("the metadata instruction must use the frozen language instead of a goal or locale default")
					}
					if len(request.Messages) == 0 {
						t.Fatal("the model received no frozen editorial request")
					}
					var received db.SEOWorkflowInput
					err := json.Unmarshal([]byte(request.Messages[len(request.Messages)-1].Text()), &received)
					if err != nil || received.Editorial == nil || received.Editorial.Language != language.code || received.Goal != language.goal {
						t.Fatal("the provider request did not preserve the editorial language and the distinct task goal")
					}
					return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("{}")}},
						"end_turn", llm.Usage{}, nil
				}}
				_, _, err = runWorkflowAgent(t.Context(), t.TempDir(), phase.role, "fixture", provider, agent.ScopedStage{
					SessionID: "metadata-language", System: workflowSystemPrompt(stage), Input: string(payload), MaxTokens: 600,
				})
				if err != nil || calls != 1 {
					t.Fatalf("scoped editorial dispatch calls=%d: %v", calls, err)
				}
			})
		}
	}
}
