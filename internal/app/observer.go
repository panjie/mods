package app

import (
	"github.com/panjie/mods/internal/proto"
)

// TurnObserver receives presentation-only events from the Update goroutine so
// a headless transport (such as ACP) can stream progress without a terminal.
// Implementations must not mutate model state and must not block for long:
// events are delivered synchronously inside Update.
type TurnObserver interface {
	// Chunk delivers one streaming delta (answer text, thought, or activity).
	Chunk(chunk proto.Chunk)
	// ToolCalls reports the tool calls the model just requested, before any
	// approval or execution happens.
	ToolCalls(calls []proto.ToolCall)
	// ToolResult reports one completed (or failed/denied) tool call.
	ToolResult(result proto.ToolCallStatus)
}

// WithTurnObserver installs a presentation observer for headless transports.
func WithTurnObserver(observer TurnObserver) Option {
	return func(options *newOptions) {
		options.turnObserver = observer
	}
}

// WithoutStdin stops the model from reading piped stdin as prompt input. The
// ACP transport owns stdin for JSON-RPC messages.
func WithoutStdin() Option {
	return func(options *newOptions) {
		options.skipStdin = true
	}
}

// WithoutTerminalOutput suppresses the raw-mode direct stdout flush. Headless
// transports deliver presentation events through the TurnObserver instead;
// stdout belongs to the protocol.
func WithoutTerminalOutput() Option {
	return func(options *newOptions) {
		options.headlessOutput = true
	}
}

// notifyChunk forwards a streaming delta to the observer, if any.
func (m *Mods) notifyChunk(chunk proto.Chunk) {
	if m.observer != nil {
		m.observer.Chunk(chunk)
	}
}

// notifyToolCalls forwards the model-requested tool batch to the observer.
func (m *Mods) notifyToolCalls(calls []proto.ToolCall) {
	if m.observer != nil && len(calls) > 0 {
		m.observer.ToolCalls(calls)
	}
}

// notifyToolResult forwards one tool outcome to the observer.
func (m *Mods) notifyToolResult(result proto.ToolCallStatus) {
	if m.observer != nil {
		m.observer.ToolResult(result)
	}
}
