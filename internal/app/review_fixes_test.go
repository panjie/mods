package app

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/panjie/mods/internal/copilot"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/stream"
	"github.com/stretchr/testify/require"
)

func TestMultiRoundThinkingFlushesEveryRound(t *testing.T) {
	cfg := &Config{}
	cfg.Raw = true
	m := &Mods{
		Config:              cfg,
		Styles:              makeStyles(true),
		state:               requestState,
		contentMutex:        &sync.Mutex{},
		thinkActive:         true,
		showOperationStatus: true,
		reviewer:            &toolReviewer{},
		userInput:           &userInputManager{},
		transcript:          &stream.Transcript{},
	}
	runner := newStreamRunner(staticStream{}, nil, nil, func(err error) tea.Msg { return nil })

	// Round 1: model thinks and invokes a tool.
	_, _ = m.Update(streamEventMsg{kind: streamEventChunk, chunk: proto.Chunk{Thought: "round one reasoning"}, runner: runner})
	_ = m.startToolCalls(runner)
	require.Contains(t, m.Output, "round one reasoning")
	require.True(t, m.thoughtFlushed)

	// Tool finishes -> starts round 2.
	_ = m.handleToolCallsDone(streamEventMsg{
		kind:    streamEventToolCalls,
		runner:  runner,
		results: []proto.ToolCallStatus{{ID: "c1", Name: "fs_read_file", Output: "ok"}},
	})
	require.False(t, m.thoughtFlushed, "round 2 must reset thoughtFlushed")
	require.Empty(t, m.Thought, "round 2 must start with empty Thought buffer")

	// Round 2: model thinks again before answering.
	_, _ = m.Update(streamEventMsg{kind: streamEventChunk, chunk: proto.Chunk{Thought: "round two reasoning"}, runner: runner})
	_, _ = m.Update(streamEventMsg{kind: streamEventChunk, chunk: proto.Chunk{Content: "final answer"}, runner: runner})

	require.Contains(t, m.Output, "round one reasoning")
	require.Contains(t, m.Output, "round two reasoning")
	require.Contains(t, m.Output, "final answer")
}

func TestToolLoopCompactionIgnoresRawMediaBytes(t *testing.T) {
	cfg := defaultConfig()
	cfg.ContextMaxBytes = 4096
	largeImg := make([]byte, 200*1024)
	msgs := []proto.Message{
		{Role: proto.RoleUser, Content: "describe", Media: []proto.MediaAttachment{{Kind: "image", Source: "pic.png", Data: largeImg}}},
		{Role: proto.RoleAssistant, ToolCalls: []proto.ToolCall{{ID: "1", Function: proto.Function{Name: "a"}}}},
		{Role: proto.RoleTool, Content: "short", ToolCalls: []proto.ToolCall{{ID: "1"}}},
		{Role: proto.RoleAssistant, ToolCalls: []proto.ToolCall{{ID: "2", Function: proto.Function{Name: "b"}}}},
		{Role: proto.RoleTool, Content: "short2", ToolCalls: []proto.ToolCall{{ID: "2"}}},
	}
	m := &Mods{Config: &cfg, messages: msgs, transcript: &stream.Transcript{}}
	m.transcript.Replace(msgs)
	runner := &streamRunner{ctx: context.Background(), client: summaryFixtureClient{}}
	// Text bytes are tiny (<4096); raw 200 KiB image must NOT trigger repeated LLM compaction.
	require.False(t, m.shouldCompactContext())
	require.Nil(t, m.compactToolLoopCmd(runner))
}

func TestCopilotTokenCacheReusesValidToken(t *testing.T) {
	oldHook := exchangeCopilotToken
	oldClientHook := exchangeCopilotTokenWithClient
	t.Cleanup(func() {
		exchangeCopilotToken = oldHook
		exchangeCopilotTokenWithClient = oldClientHook
		copilotTokenCache.mu.Lock()
		clear(copilotTokenCache.entries)
		copilotTokenCache.mu.Unlock()
	})
	exchangeCopilotToken = nil
	calls := 0
	exchangeCopilotTokenWithClient = func(_ context.Context, _ *http.Client, _ string) (copilot.CopilotToken, error) {
		calls++
		return copilot.CopilotToken{Token: "tok-1", ExpiresAt: time.Now().Add(20 * time.Minute)}, nil
	}

	tok1, err := getCopilotToken(context.Background(), nil, "gh-cache-test-key")
	require.NoError(t, err)
	tok2, err := getCopilotToken(context.Background(), nil, "gh-cache-test-key")
	require.NoError(t, err)
	require.Equal(t, "tok-1", tok1)
	require.Equal(t, "tok-1", tok2)
	require.Equal(t, 1, calls, "valid Copilot token should be reused from cache")
}
