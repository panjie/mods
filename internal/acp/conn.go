package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// maxLineBytes bounds one inbound JSON-RPC message. Prompts can carry base64
// media, so the limit is generous but finite.
const maxLineBytes = 32 << 20

// Handler implements the agent side of the protocol. Handle answers requests;
// HandleNotification consumes notifications (which must never be answered).
// Handle may run concurrently for different requests; notifications run on the
// read loop and must return quickly.
type Handler interface {
	Handle(ctx context.Context, method string, params json.RawMessage) (any, error)
	HandleNotification(ctx context.Context, method string, params json.RawMessage)
}

// Conn is a JSON-RPC 2.0 connection over newline-delimited streams. It is the
// agent's client-facing transport: it dispatches inbound requests to a Handler
// and lets the agent issue outbound requests (session/request_permission) and
// notifications (session/update).
type Conn struct {
	in  *bufio.Reader
	out io.Writer

	writeMu sync.Mutex

	nextID    atomic.Int64
	pendingMu sync.Mutex
	pending   map[int64]chan rpcResult

	done     chan struct{}
	doneOnce sync.Once
}

type rpcResult struct {
	result json.RawMessage
	err    error
}

// NewConn builds a connection over the given streams (typically os.Stdin and
// os.Stdout).
func NewConn(in io.Reader, out io.Writer) *Conn {
	return &Conn{
		in:      bufio.NewReader(in),
		out:     out,
		pending: map[int64]chan rpcResult{},
		done:    make(chan struct{}),
	}
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

func (m rpcMessage) hasID() bool {
	return len(m.ID) > 0 && string(m.ID) != "null"
}

// Notify sends a notification (no response is expected).
func (c *Conn) Notify(method string, params any) error {
	return c.write(rpcMessage{JSONRPC: "2.0", Method: method, Params: mustParams(params)})
}

// Call issues an outbound request and waits for the response. Cancelling ctx
// abandons the wait; a late response is discarded. The connection closing also
// unblocks the call.
func (c *Conn) Call(ctx context.Context, method string, params any, result any) error {
	id := c.nextID.Add(1)
	ch := make(chan rpcResult, 1)
	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()
	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
	}()

	if err := c.write(rpcMessage{JSONRPC: "2.0", ID: mustParams(id), Method: method, Params: mustParams(params)}); err != nil {
		return err
	}
	select {
	case res := <-ch:
		if res.err != nil {
			return res.err
		}
		if result != nil && len(res.result) > 0 {
			if err := json.Unmarshal(res.result, result); err != nil {
				return fmt.Errorf("acp: decode %s response: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return errors.New("acp: connection closed")
	}
}

func mustParams(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		// Only programming errors (unmarshalable types) reach this path.
		panic(fmt.Sprintf("acp: marshal params: %v", err))
	}
	return data
}

func (c *Conn) write(msg rpcMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("acp: marshal message: %w", err)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.done:
		return errors.New("acp: connection closed")
	default:
	}
	// json.Marshal escapes newlines, so the payload is always one line.
	if _, err := c.out.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("acp: write message: %w", err)
	}
	return nil
}

// Serve reads messages until EOF, a read error, or ctx cancellation. Requests
// are dispatched on their own goroutines so a long session/prompt cannot block
// session/cancel; notifications run inline.
func (c *Conn) Serve(ctx context.Context, h Handler) error {
	type readResult struct {
		line []byte
		err  error
	}
	lines := make(chan readResult)
	go func() {
		for {
			line, err := c.readLine()
			select {
			case lines <- readResult{line, err}:
			case <-c.done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			c.shutdown()
			return ctx.Err()
		case res := <-lines:
			if len(res.line) > 0 {
				c.dispatch(ctx, h, res.line)
			}
			if res.err != nil {
				c.shutdown()
				if errors.Is(res.err, io.EOF) {
					return nil
				}
				return res.err
			}
		}
	}
}

func (c *Conn) dispatch(ctx context.Context, h Handler, line []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		_ = c.write(rpcMessage{JSONRPC: "2.0", Error: &Error{Code: CodeParseError, Message: "invalid JSON: " + err.Error()}})
		return
	}
	switch {
	case msg.Method != "" && msg.hasID():
		go c.handleRequest(ctx, h, msg)
	case msg.Method != "":
		if msg.Method == MethodCancelRequest {
			var note CancelRequestNotification
			if json.Unmarshal(msg.Params, &note) == nil {
				c.cancelPending(note.RequestID)
			}
			return
		}
		h.HandleNotification(ctx, msg.Method, msg.Params)
	case msg.hasID():
		c.resolveResponse(msg)
	default:
		_ = c.write(rpcMessage{JSONRPC: "2.0", Error: &Error{Code: CodeInvalidRequest, Message: "message has neither method nor id"}})
	}
}

func (c *Conn) handleRequest(ctx context.Context, h Handler, msg rpcMessage) {
	defer func() {
		if r := recover(); r != nil {
			_ = c.write(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Error: Errorf("internal panic: %v", r)})
		}
	}()
	result, err := h.Handle(ctx, msg.Method, msg.Params)
	resp := rpcMessage{JSONRPC: "2.0", ID: msg.ID}
	if err != nil {
		var rpcErr *Error
		if errors.As(err, &rpcErr) {
			resp.Error = rpcErr
		} else {
			resp.Error = &Error{Code: CodeInternalError, Message: err.Error()}
		}
	} else {
		if result == nil {
			result = struct{}{}
		}
		resp.Result = mustParams(result)
	}
	_ = c.write(resp)
}

func (c *Conn) resolveResponse(msg rpcMessage) {
	var id int64
	if json.Unmarshal(msg.ID, &id) != nil {
		return
	}
	c.pendingMu.Lock()
	ch, ok := c.pending[id]
	c.pendingMu.Unlock()
	if !ok {
		return
	}
	res := rpcResult{result: msg.Result}
	if msg.Error != nil {
		res.err = msg.Error
	}
	select {
	case ch <- res:
	default:
	}
}

func (c *Conn) cancelPending(id int64) {
	c.pendingMu.Lock()
	ch, ok := c.pending[id]
	c.pendingMu.Unlock()
	if !ok {
		return
	}
	select {
	case ch <- rpcResult{err: &Error{Code: CodeRequestCancelled, Message: "request cancelled"}}:
	default:
	}
}

func (c *Conn) shutdown() {
	c.doneOnce.Do(func() {
		close(c.done)
		c.pendingMu.Lock()
		for id, ch := range c.pending {
			select {
			case ch <- rpcResult{err: errors.New("acp: connection closed")}:
			default:
			}
			delete(c.pending, id)
		}
		c.pendingMu.Unlock()
	})
}

func (c *Conn) readLine() ([]byte, error) {
	var line []byte
	for {
		chunk, err := c.in.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > maxLineBytes {
			return nil, fmt.Errorf("acp: inbound message exceeds %d bytes", maxLineBytes)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, err
	}
}
