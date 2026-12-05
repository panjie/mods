package app

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/panjie/mods/internal/approval"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/stream"
	"github.com/stretchr/testify/require"
)

// headlessReviewConfig mirrors the ACP runtime: raw output, no terminal.
func headlessReviewConfig(mode ReviewMode) *Config {
	cfg := &Config{}
	cfg.Raw = true
	cfg.InteractiveTTYAvailable = false
	cfg.ReviewMode = mode
	return cfg
}

func writeIntent() AccessIntent {
	return AccessIntent{Class: AccessWrite, WriteCoverage: approval.CoverageIncomplete}
}

func TestExternalReviewDecisions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		decision ReviewDecision
		err      error
		wantErr  string
	}{
		{"approve", ReviewApprove, nil, ""},
		{"deny", ReviewDeny, nil, "execution denied by user"},
		{"cancel", ReviewDeny, context.Canceled, "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := headlessReviewConfig(ReviewAuto)
			r := newToolReviewer(cfg)
			var got ReviewRequest
			r.externalReview = func(_ context.Context, req ReviewRequest) (ReviewDecision, error) {
				got = req
				return tc.decision, tc.err
			}
			deps := reviewerDeps{ctx: context.Background(), callID: "call_9", accessIntent: writeIntent()}
			err := r.requestApproval(deps, "fs_write_file", []byte(`{"path":"x.txt"}`))
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			require.Equal(t, "call_9", got.ID)
			require.Equal(t, "fs_write_file", got.Tool)
			require.False(t, r.fullControlState().Load())
		})
	}
}

func TestExternalReviewFullControlIsInMemoryOnly(t *testing.T) {
	cfg := headlessReviewConfig(ReviewAlways)
	flag := &atomic.Bool{}
	ctx := WithReviewFullControl(context.Background(), flag)
	r := newSessionToolReviewer(ctx, cfg)
	r.externalReview = func(_ context.Context, _ ReviewRequest) (ReviewDecision, error) {
		return ReviewFullControl, nil
	}
	deps := reviewerDeps{ctx: ctx, accessIntent: writeIntent()}
	require.NoError(t, r.requestApproval(deps, "fs_write_file", nil))
	require.True(t, flag.Load())
	require.Equal(t, ReviewNever, r.effectiveReviewMode())
	require.Equal(t, ReviewAlways, cfg.ReviewMode, "configuration must not change")

	// A later turn sharing the flag bypasses review without a new prompt.
	next := newSessionToolReviewer(ctx, cfg)
	called := false
	next.externalReview = func(_ context.Context, _ ReviewRequest) (ReviewDecision, error) {
		called = true
		return ReviewDeny, nil
	}
	require.NoError(t, next.requestApproval(reviewerDeps{ctx: ctx, accessIntent: writeIntent()}, "mcp_write", nil))
	require.False(t, called)

	// A fresh invocation does not inherit the choice.
	fresh := newSessionToolReviewer(WithReviewFullControl(context.Background(), &atomic.Bool{}), cfg)
	require.Equal(t, ReviewAlways, fresh.effectiveReviewMode())
}

func TestExternalReviewKeepsDeclarationGate(t *testing.T) {
	cfg := headlessReviewConfig(ReviewAuto)
	r := newToolReviewer(cfg)
	calls := 0
	r.externalReview = func(_ context.Context, _ ReviewRequest) (ReviewDecision, error) {
		calls++
		return ReviewApprove, nil
	}

	// read_only commands run without asking the external transport.
	require.NoError(t, r.requestApproval(reviewerDeps{ctx: context.Background(), commandEffect: "read_only"}, "shell_run", []byte(`{"command":"ls","purpose":"list"}`)))
	require.Equal(t, 0, calls)

	// may_write commands ask exactly once.
	require.NoError(t, r.requestApproval(reviewerDeps{ctx: context.Background(), commandEffect: "may_write"}, "shell_run", []byte(`{"command":"touch x","purpose":"create"}`)))
	require.Equal(t, 1, calls)

	// Invalid declarations fail before the transport is consulted.
	err := r.requestApproval(reviewerDeps{ctx: context.Background(), commandEffect: "sometimes"}, "shell_run", nil)
	require.ErrorContains(t, err, "invalid command effect")
	require.Equal(t, 1, calls)
}

func TestExternalReviewNeverModeBypasses(t *testing.T) {
	cfg := headlessReviewConfig(ReviewNever)
	r := newToolReviewer(cfg)
	r.externalReview = func(_ context.Context, _ ReviewRequest) (ReviewDecision, error) {
		t.Fatal("external review must not be consulted in never mode")
		return ReviewDeny, nil
	}
	require.NoError(t, r.requestApproval(reviewerDeps{ctx: context.Background(), accessIntent: writeIntent()}, "fs_write_file", nil))
	require.NoError(t, r.requestApproval(reviewerDeps{ctx: context.Background(), commandEffect: "may_write"}, "shell_run", nil))
}

func TestHeadlessWithoutExternalReviewStillFailsClosed(t *testing.T) {
	cfg := headlessReviewConfig(ReviewAuto)
	r := newToolReviewer(cfg)
	err := r.requestApproval(reviewerDeps{ctx: context.Background(), accessIntent: writeIntent()}, "fs_write_file", nil)
	require.ErrorIs(t, err, errReviewUnavailable)
}

func TestExternalReviewCancellationWinsOverDecision(t *testing.T) {
	cfg := headlessReviewConfig(ReviewAuto)
	r := newToolReviewer(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	r.externalReview = func(_ context.Context, _ ReviewRequest) (ReviewDecision, error) {
		cancel()
		return ReviewApprove, nil
	}
	err := r.requestApproval(reviewerDeps{ctx: ctx, accessIntent: writeIntent()}, "fs_write_file", nil)
	require.ErrorIs(t, err, context.Canceled)
}

func TestWithoutStdinSkipsPipeRead(t *testing.T) {
	m := &Mods{skipStdin: true}
	msg := m.readStdinCmd()
	input, ok := msg.(completionInput)
	require.True(t, ok)
	require.Empty(t, input.content)
}

func TestHeadlessOutputNeverWritesStdout(t *testing.T) {
	oldTTY := IsOutputTTY
	IsOutputTTY = func() bool { return false }
	t.Cleanup(func() { IsOutputTTY = oldTTY })
	cfg := &Config{}
	cfg.Raw = true
	m := &Mods{Config: cfg, headlessOutput: true, contentMutex: &sync.Mutex{}, state: responseState}
	m.appendToOutputWithDisplay("answer text", "answer text")
	require.Empty(t, m.content, "headless mode must not buffer output for a stdout flush")
	require.Equal(t, "answer text", m.Output, "accumulated output stays available for saving")
	m.state = doneState
	out := captureStdout(t, func() { _ = m.viewContent() })
	require.Empty(t, out, "headless mode must never write to stdout")
}

func TestObserverReceivesPresentationEvents(t *testing.T) {
	rec := &recordingObserver{}
	m := &Mods{observer: rec}
	m.notifyChunk(proto.Chunk{Content: "hello", Thought: "hmm"})
	m.notifyToolCalls([]proto.ToolCall{{ID: "call_1"}})
	m.notifyToolResult(proto.ToolCallStatus{ID: "call_1", Name: "fs_read_file"})
	require.Equal(t, []proto.Chunk{{Content: "hello", Thought: "hmm"}}, rec.chunks)
	require.Equal(t, []string{"call_1"}, rec.calls)
	require.Equal(t, []string{"call_1"}, rec.results)

	// No observer installed: notifications are no-ops.
	bare := &Mods{}
	bare.notifyChunk(proto.Chunk{Content: "x"})
	bare.notifyToolCalls(nil)
	bare.notifyToolResult(proto.ToolCallStatus{})
}

type recordingObserver struct {
	chunks  []proto.Chunk
	calls   []string
	results []string
}

func (r *recordingObserver) Chunk(chunk proto.Chunk) { r.chunks = append(r.chunks, chunk) }
func (r *recordingObserver) ToolCalls(calls []proto.ToolCall) {
	for _, call := range calls {
		r.calls = append(r.calls, call.ID)
	}
}
func (r *recordingObserver) ToolResult(result proto.ToolCallStatus) {
	r.results = append(r.results, result.ID)
}

func TestRequestedToolCallsReadsCurrentRound(t *testing.T) {
	assistant := proto.Message{
		Role: proto.RoleAssistant,
		ToolCalls: []proto.ToolCall{{
			ID:       "call_42",
			Function: proto.Function{Name: "fs_read_file", Arguments: []byte(`{"path":"a"}`)},
		}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := stream.NewConversation(ctx, proto.Request{}, func(context.Context, proto.Request) stream.Round {
		return stream.Failed(nil, []proto.Message{assistant})
	})
	runner := &streamRunner{stream: st}
	require.False(t, st.Next(), "round ends immediately")
	calls := runner.requestedToolCalls()
	require.Len(t, calls, 1)
	require.Equal(t, "call_42", calls[0].ID)
}
