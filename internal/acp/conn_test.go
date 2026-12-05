package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// testPipe wires a Conn to a manual client: requests are written to agentIn,
// responses and notifications are read from agentOut.
type testPipe struct {
	conn     *Conn
	agentIn  io.WriteCloser
	agentOut *bufio.Reader
}

func newTestPipe(t *testing.T) *testPipe {
	t.Helper()
	clientToAgent, agentIn := io.Pipe()
	agentOut, clientFromAgent := io.Pipe()
	t.Cleanup(func() {
		_ = clientToAgent.Close()
		_ = clientFromAgent.Close()
	})
	return &testPipe{
		conn:     NewConn(clientToAgent, clientFromAgent),
		agentIn:  agentIn,
		agentOut: bufio.NewReader(agentOut),
	}
}

type wireMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

func (p *testPipe) send(t *testing.T, msg wireMessage) {
	t.Helper()
	data, err := json.Marshal(msg)
	require.NoError(t, err)
	_, err = p.agentIn.Write(append(data, '\n'))
	require.NoError(t, err)
}

func (p *testPipe) read(t *testing.T) wireMessage {
	t.Helper()
	type result struct {
		line []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := p.agentOut.ReadBytes('\n')
		ch <- result{line, err}
	}()
	select {
	case res := <-ch:
		require.NoError(t, res.err)
		var msg wireMessage
		require.NoError(t, json.Unmarshal(res.line, &msg), "line: %s", res.line)
		return msg
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for agent message")
		return wireMessage{}
	}
}

func (p *testPipe) serve(t *testing.T, h Handler) chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- p.conn.Serve(ctx, h) }()
	return done
}

type funcHandler struct {
	handle func(ctx context.Context, method string, params json.RawMessage) (any, error)
	notify func(ctx context.Context, method string, params json.RawMessage)
}

func (h funcHandler) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	return h.handle(ctx, method, params)
}

func (h funcHandler) HandleNotification(ctx context.Context, method string, params json.RawMessage) {
	if h.notify != nil {
		h.notify(ctx, method, params)
	}
}

func TestConnRequestResponse(t *testing.T) {
	p := newTestPipe(t)
	p.serve(t, funcHandler{handle: func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		require.Equal(t, MethodInitialize, method)
		return InitializeResponse{ProtocolVersion: ProtocolVersion}, nil
	}})
	p.send(t, wireMessage{ID: json.RawMessage(`1`), Method: MethodInitialize, Params: json.RawMessage(`{"protocolVersion":1}`)})
	resp := p.read(t)
	require.Equal(t, json.RawMessage(`1`), resp.ID)
	require.Nil(t, resp.Error)
	var init InitializeResponse
	require.NoError(t, json.Unmarshal(resp.Result, &init))
	require.Equal(t, ProtocolVersion, init.ProtocolVersion)
}

func TestConnNotificationIsNotAnswered(t *testing.T) {
	p := newTestPipe(t)
	notified := make(chan string, 1)
	p.serve(t, funcHandler{
		handle: func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			return struct{}{}, nil
		},
		notify: func(_ context.Context, method string, _ json.RawMessage) {
			notified <- method
		},
	})
	p.send(t, wireMessage{Method: MethodSessionCancel, Params: json.RawMessage(`{"sessionId":"s1"}`)})
	select {
	case method := <-notified:
		require.Equal(t, MethodSessionCancel, method)
	case <-time.After(5 * time.Second):
		t.Fatal("notification was not dispatched")
	}
	// A following request still works, proving the read loop was not blocked.
	p.send(t, wireMessage{ID: json.RawMessage(`2`), Method: MethodInitialize})
	require.Equal(t, json.RawMessage(`2`), p.read(t).ID)
}

func TestConnOutboundCallAndResponse(t *testing.T) {
	p := newTestPipe(t)
	decision := make(chan string, 1)
	p.serve(t, funcHandler{handle: func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		var resp RequestPermissionResponse
		err := p.conn.Call(ctx, MethodRequestPermission, RequestPermissionRequest{SessionID: "s1"}, &resp)
		if err != nil {
			return nil, err
		}
		decision <- resp.Outcome.OptionID
		return PromptResponse{StopReason: StopEndTurn}, nil
	}})
	p.send(t, wireMessage{ID: json.RawMessage(`7`), Method: MethodSessionPrompt, Params: json.RawMessage(`{"sessionId":"s1"}`)})
	outbound := p.read(t)
	require.Equal(t, MethodRequestPermission, outbound.Method)
	require.NotEmpty(t, outbound.ID)
	p.send(t, wireMessage{ID: outbound.ID, Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)})
	require.Equal(t, "allow-once", <-decision)
	resp := p.read(t)
	require.Equal(t, json.RawMessage(`7`), resp.ID)
	var prompt PromptResponse
	require.NoError(t, json.Unmarshal(resp.Result, &prompt))
	require.Equal(t, StopEndTurn, prompt.StopReason)
}

func TestConnCancelRequestUnblocksOutboundCall(t *testing.T) {
	p := newTestPipe(t)
	callErr := make(chan error, 1)
	p.serve(t, funcHandler{handle: func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		callErr <- p.conn.Call(ctx, MethodRequestPermission, RequestPermissionRequest{}, nil)
		return struct{}{}, nil
	}})
	p.send(t, wireMessage{ID: json.RawMessage(`1`), Method: MethodSessionPrompt})
	outbound := p.read(t)
	p.send(t, wireMessage{Method: MethodCancelRequest, Params: json.RawMessage(`{"requestId":` + string(outbound.ID) + `}`)})
	err := <-callErr
	var rpcErr *Error
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, CodeRequestCancelled, rpcErr.Code)
}

func TestConnParseError(t *testing.T) {
	p := newTestPipe(t)
	p.serve(t, funcHandler{handle: func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		return struct{}{}, nil
	}})
	_, err := p.agentIn.Write([]byte("{not json}\n"))
	require.NoError(t, err)
	resp := p.read(t)
	require.NotNil(t, resp.Error)
	require.Equal(t, CodeParseError, resp.Error.Code)
}

func TestConnHandlerErrorBecomesRPCError(t *testing.T) {
	p := newTestPipe(t)
	p.serve(t, funcHandler{handle: func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		return nil, InvalidParams("unknown session %q", "s9")
	}})
	p.send(t, wireMessage{ID: json.RawMessage(`3`), Method: MethodSessionPrompt})
	resp := p.read(t)
	require.NotNil(t, resp.Error)
	require.Equal(t, CodeInvalidParams, resp.Error.Code)
	require.Contains(t, resp.Error.Message, "s9")
}

func TestConnLongRequestDoesNotBlockCancel(t *testing.T) {
	p := newTestPipe(t)
	release := make(chan struct{})
	p.serve(t, funcHandler{
		handle: func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			<-release
			return PromptResponse{StopReason: StopCancelled}, nil
		},
		notify: func(_ context.Context, method string, _ json.RawMessage) {
			if method == MethodSessionCancel {
				close(release)
			}
		},
	})
	p.send(t, wireMessage{ID: json.RawMessage(`1`), Method: MethodSessionPrompt})
	p.send(t, wireMessage{Method: MethodSessionCancel, Params: json.RawMessage(`{"sessionId":"s1"}`)})
	resp := p.read(t)
	require.Equal(t, json.RawMessage(`1`), resp.ID)
	var prompt PromptResponse
	require.NoError(t, json.Unmarshal(resp.Result, &prompt))
	require.Equal(t, StopCancelled, prompt.StopReason)
}

func TestConnContextCancellationStopsServe(t *testing.T) {
	p := newTestPipe(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- p.conn.Serve(ctx, funcHandler{handle: func(_ context.Context, _ string, _ json.RawMessage) (any, error) { return struct{}{}, nil }})
	}()
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop on context cancellation")
	}
}
