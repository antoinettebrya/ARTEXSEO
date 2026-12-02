package agent

import (
	"context"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

// ScopedStage carries a stage whose host has already acquired and frozen its
// permitted evidence. Stage output is interpreted by that domain's contract.
type ScopedStage struct {
	SessionID string
	System    []string
	Input     string
	MaxTokens int
}

func (m *MainAgent) RunScopedStage(ctx context.Context, input ScopedStage) (string, harness.TerminalReason, error) {
	return runScopedStage(ctx, m.prov, m.tx, input)
}

func (p *Planner) RunScopedStage(ctx context.Context, input ScopedStage) (string, harness.TerminalReason, error) {
	return runScopedStage(ctx, p.prov, p.tx, input)
}

func (w *Worker) RunScopedStage(ctx context.Context, input ScopedStage) (string, harness.TerminalReason, error) {
	return runScopedStage(ctx, w.prov, w.tx, input)
}

func runScopedStage(ctx context.Context, provider llm.Provider, store *transcript.Store, input ScopedStage) (string, harness.TerminalReason, error) {
	ctx = transcript.WithSessionID(ctx, input.SessionID)
	return captureRun(ctx, agentcore.Options{
		Provider: provider, SystemPrompt: input.System, SessionID: input.SessionID, Transcript: store,
		Tools: []actool.CoreTool{}, DisableBackgroundTasks: true, UntrustedOutputBoundary: true,
		NonStreaming: true, MaxTurns: 1, MaxTokens: input.MaxTokens,
	}, input.Input, nil)
}
