package cli

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/panjie/mods/internal/acp"
	"github.com/panjie/mods/internal/app"
	cfgpkg "github.com/panjie/mods/internal/config"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/testutil/mediafixture"
	"github.com/panjie/mods/internal/ui"
	"github.com/stretchr/testify/require"
)

// acpHarness drives an acpAgent over in-memory pipes, playing the editor side.
type acpHarness struct {
	t         *testing.T
	agent     *acpAgent
	conn      *acp.Conn
	toAgent   io.WriteCloser
	nextID    atomic.Int64
	writeMu   sync.Mutex
	pendingMu sync.Mutex
	pending   map[int64]chan acpWireMessage
	updates   chan acpWireMessage
	requests  chan acpWireMessage
}

type acpWireMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *acp.Error      `json:"error,omitempty"`
}

func acpTestConfig(t *testing.T) Config {
	t.Helper()
	cfg := Default()
	cfg.API, cfg.Model = "acp-test", "test-model"
	cfg.APIs = APIs{{Name: "acp-test", APIKey: "test-key", Models: map[string]Model{"test-model": {}}}}
	cfg.Raw = true
	cfg.InteractiveTTYAvailable = false
	cfg.NoSave = false
	cfg.NoInstructions = true
	cfg.WebSearch = false
	cfg.MCPServers = nil
	cfg.SkillsDirs = []string{filepath.Join(t.TempDir(), "skills")}
	return cfg
}

func newACPHarness(t *testing.T, base Config, database *DB) *acpHarness {
	t.Helper()
	saveDB := db
	db = database
	t.Cleanup(func() { db = saveDB })

	clientToAgent, agentIn := io.Pipe()
	agentOut, clientFromAgent := io.Pipe()
	conn := acp.NewConn(clientToAgent, clientFromAgent)
	h := &acpHarness{
		t:        t,
		agent:    newACPAgent(conn, base, database),
		conn:     conn,
		toAgent:  agentIn,
		pending:  map[int64]chan acpWireMessage{},
		updates:  make(chan acpWireMessage, 256),
		requests: make(chan acpWireMessage, 16),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- conn.Serve(ctx, h.agent) }()
	go h.readLoop(agentOut)
	t.Cleanup(func() {
		cancel()
		_ = clientToAgent.Close()
		_ = clientFromAgent.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("ACP serve did not stop")
		}
	})
	return h
}

func (h *acpHarness) readLoop(out *io.PipeReader) {
	reader := bufio.NewReader(out)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var msg acpWireMessage
			if json.Unmarshal(line, &msg) == nil {
				h.route(msg)
			}
		}
		if err != nil {
			return
		}
	}
}

func (h *acpHarness) route(msg acpWireMessage) {
	switch {
	case msg.Method != "" && len(msg.ID) > 0:
		h.requests <- msg
	case msg.Method != "":
		h.updates <- msg
	case len(msg.ID) > 0:
		var id int64
		if json.Unmarshal(msg.ID, &id) != nil {
			return
		}
		h.pendingMu.Lock()
		ch, ok := h.pending[id]
		h.pendingMu.Unlock()
		if ok {
			ch <- msg
		}
	}
}

func (h *acpHarness) write(msg acpWireMessage) {
	h.t.Helper()
	data, err := json.Marshal(msg)
	require.NoError(h.t, err)
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	_, err = h.toAgent.Write(append(data, '\n'))
	require.NoError(h.t, err)
}

// send issues a request and returns its ID without waiting for the response.
// The response channel is registered before the request is written so a fast
// reply cannot be dropped.
func (h *acpHarness) send(method string, params any) int64 {
	h.t.Helper()
	id := h.nextID.Add(1)
	ch := make(chan acpWireMessage, 1)
	h.pendingMu.Lock()
	h.pending[id] = ch
	h.pendingMu.Unlock()
	data, err := json.Marshal(params)
	require.NoError(h.t, err)
	h.write(acpWireMessage{ID: json.RawMessage(fmt.Sprintf("%d", id)), Method: method, Params: data})
	return id
}

func (h *acpHarness) waitResponse(id int64) acpWireMessage {
	h.t.Helper()
	h.pendingMu.Lock()
	ch, ok := h.pending[id]
	h.pendingMu.Unlock()
	require.True(h.t, ok, "waitResponse called for unknown request %d", id)
	defer func() {
		h.pendingMu.Lock()
		delete(h.pending, id)
		h.pendingMu.Unlock()
	}()
	select {
	case msg := <-ch:
		return msg
	case <-time.After(15 * time.Second):
		h.t.Fatalf("timed out waiting for response to request %d", id)
		return acpWireMessage{}
	}
}

func (h *acpHarness) request(method string, params any) acpWireMessage {
	h.t.Helper()
	return h.waitResponse(h.send(method, params))
}

func (h *acpHarness) notify(method string, params any) {
	h.t.Helper()
	data, err := json.Marshal(params)
	require.NoError(h.t, err)
	h.write(acpWireMessage{Method: method, Params: data})
}

func (h *acpHarness) respond(id json.RawMessage, result any) {
	h.t.Helper()
	data, err := json.Marshal(result)
	require.NoError(h.t, err)
	h.write(acpWireMessage{ID: id, Result: data})
}

func (h *acpHarness) nextUpdate() acpWireMessage {
	h.t.Helper()
	select {
	case msg := <-h.updates:
		require.Equal(h.t, acp.MethodSessionUpdate, msg.Method)
		return msg
	case <-time.After(15 * time.Second):
		h.t.Fatal("timed out waiting for session/update")
		return acpWireMessage{}
	}
}

func (h *acpHarness) nextRequest() acpWireMessage {
	h.t.Helper()
	select {
	case msg := <-h.requests:
		return msg
	case <-time.After(15 * time.Second):
		h.t.Fatal("timed out waiting for agent request")
		return acpWireMessage{}
	}
}

func decodeUpdate(t *testing.T, msg acpWireMessage) acp.SessionNotification {
	t.Helper()
	var note acp.SessionNotification
	require.NoError(t, json.Unmarshal(msg.Params, &note))
	return note
}

// acpUpdateTexts extracts text from either a message-chunk content block or a
// tool-call content array, as decoded from generic JSON.
func acpUpdateTexts(update acp.SessionUpdate) []string {
	var texts []string
	collect := func(block map[string]any) {
		if text, ok := block["text"].(string); ok {
			texts = append(texts, text)
		}
	}
	switch content := update.Content.(type) {
	case map[string]any:
		collect(content)
	case []any:
		for _, item := range content {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if block, ok := entry["content"].(map[string]any); ok {
				collect(block)
			}
		}
	}
	return texts
}

func stubACPTurn(t *testing.T, fn func(ctx context.Context, a *acpAgent, s *acpSession, input cfgpkg.TurnInput) (acp.PromptResponse, error)) {
	t.Helper()
	save := acpTurn
	acpTurn = fn
	t.Cleanup(func() { acpTurn = save })
}

func TestACPInitializeAndSessionLifecycle(t *testing.T) {
	base := acpTestConfig(t)
	h := newACPHarness(t, base, testDB(t))

	resp := h.request(acp.MethodInitialize, acp.InitializeRequest{ProtocolVersion: 1})
	require.Nil(t, resp.Error)
	var init acp.InitializeResponse
	require.NoError(t, json.Unmarshal(resp.Result, &init))
	require.Equal(t, acp.ProtocolVersion, init.ProtocolVersion)
	require.True(t, init.AgentCapabilities.LoadSession)
	require.True(t, init.AgentCapabilities.PromptCapabilities.Image)
	require.Equal(t, "mods", init.AgentInfo.Name)

	cwd := t.TempDir()
	resp = h.request(acp.MethodSessionNew, acp.NewSessionRequest{Cwd: cwd})
	require.Nil(t, resp.Error)
	var created acp.NewSessionResponse
	require.NoError(t, json.Unmarshal(resp.Result, &created))
	require.NotEmpty(t, created.SessionID)
	require.NotNil(t, created.Modes)
	require.Equal(t, string(ReviewAuto), created.Modes.CurrentModeID)

	var gotInput cfgpkg.TurnInput
	var gotSession *acpSession
	stubACPTurn(t, func(_ context.Context, _ *acpAgent, s *acpSession, input cfgpkg.TurnInput) (acp.PromptResponse, error) {
		gotInput, gotSession = input, s
		return acp.PromptResponse{StopReason: acp.StopEndTurn}, nil
	})
	resp = h.request(acp.MethodSessionPrompt, acp.PromptRequest{
		SessionID: created.SessionID,
		Prompt:    []acp.ContentBlock{acp.TextBlock("hello"), acp.TextBlock("world")},
	})
	require.Nil(t, resp.Error)
	var prompt acp.PromptResponse
	require.NoError(t, json.Unmarshal(resp.Result, &prompt))
	require.Equal(t, acp.StopEndTurn, prompt.StopReason)
	require.Equal(t, "hello\n\nworld", gotInput.Prompt)
	require.Equal(t, cwd, gotSession.cwd)

	// Mode switching reaches the session's review mode.
	resp = h.request(acp.MethodSessionSetMode, acp.SetSessionModeRequest{SessionID: created.SessionID, ModeID: string(ReviewNever)})
	require.Nil(t, resp.Error)
	require.Equal(t, ReviewNever, gotSession.reviewMode)
	resp = h.request(acp.MethodSessionSetMode, acp.SetSessionModeRequest{SessionID: created.SessionID, ModeID: "bogus"})
	require.NotNil(t, resp.Error)
	require.Equal(t, acp.CodeInvalidParams, resp.Error.Code)

	// Unknown sessions and methods fail with proper JSON-RPC errors.
	resp = h.request(acp.MethodSessionPrompt, acp.PromptRequest{SessionID: "missing", Prompt: []acp.ContentBlock{acp.TextBlock("x")}})
	require.NotNil(t, resp.Error)
	require.Equal(t, acp.CodeInvalidParams, resp.Error.Code)
	resp = h.request("session/unknown", struct{}{})
	require.NotNil(t, resp.Error)
	require.Equal(t, acp.CodeMethodNotFound, resp.Error.Code)

	// Relative cwd is rejected.
	resp = h.request(acp.MethodSessionNew, acp.NewSessionRequest{Cwd: "relative/path"})
	require.NotNil(t, resp.Error)
	require.Equal(t, acp.CodeInvalidParams, resp.Error.Code)
}

func TestACPSessionNewRequiresAPIKey(t *testing.T) {
	base := acpTestConfig(t)
	base.APIs = APIs{{Name: "acp-test", Models: map[string]Model{"test-model": {}}}}
	h := newACPHarness(t, base, testDB(t))
	resp := h.request(acp.MethodSessionNew, acp.NewSessionRequest{Cwd: t.TempDir()})
	require.NotNil(t, resp.Error)
	require.Equal(t, acp.CodeAuthRequired, resp.Error.Code)
}

func TestACPCancelDuringTurn(t *testing.T) {
	base := acpTestConfig(t)
	h := newACPHarness(t, base, testDB(t))
	resp := h.request(acp.MethodSessionNew, acp.NewSessionRequest{Cwd: t.TempDir()})
	var created acp.NewSessionResponse
	require.NoError(t, json.Unmarshal(resp.Result, &created))

	started := make(chan struct{})
	stubACPTurn(t, func(ctx context.Context, _ *acpAgent, _ *acpSession, _ cfgpkg.TurnInput) (acp.PromptResponse, error) {
		close(started)
		<-ctx.Done()
		return acp.PromptResponse{StopReason: acp.StopCancelled}, nil
	})
	id := h.send(acp.MethodSessionPrompt, acp.PromptRequest{SessionID: created.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("work")}})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not start")
	}
	h.notify(acp.MethodSessionCancel, acp.CancelNotification{SessionID: created.SessionID})
	resp = h.waitResponse(id)
	require.Nil(t, resp.Error)
	var prompt acp.PromptResponse
	require.NoError(t, json.Unmarshal(resp.Result, &prompt))
	require.Equal(t, acp.StopCancelled, prompt.StopReason)
}

func TestACPLoadSessionReplaysHistory(t *testing.T) {
	base := acpTestConfig(t)
	database := testDB(t)
	h := newACPHarness(t, base, database)

	id := "replay-session"
	messages := []proto.Message{
		{Role: proto.RoleUser, Content: "hi"},
		{Role: proto.RoleAssistant, Content: "answer", ToolCalls: []proto.ToolCall{{
			ID:       "c1",
			Function: proto.Function{Name: "fs_read_file", Arguments: []byte(`{"path":"a.txt"}`)},
		}}},
		{Role: proto.RoleTool, Content: "file content", ToolCalls: []proto.ToolCall{{ID: "c1"}}},
	}
	require.NoError(t, database.SaveSession(id, "replay", "acp-test", "test-model", messages, nil))

	resp := h.request(acp.MethodSessionLoad, acp.LoadSessionRequest{SessionID: id, Cwd: t.TempDir()})
	require.Nil(t, resp.Error)

	var kinds []string
	var texts []string
	for range 4 {
		note := decodeUpdate(t, h.nextUpdate())
		kinds = append(kinds, note.Update.SessionUpdate)
		texts = append(texts, acpUpdateTexts(note.Update)...)
	}
	require.Equal(t, []string{
		acp.UpdateUserMessageChunk,
		acp.UpdateAgentMessageChunk,
		acp.UpdateToolCall,
		acp.UpdateToolCallUpdate,
	}, kinds)
	require.Contains(t, texts, "hi")
	require.Contains(t, texts, "answer")
	require.Contains(t, texts, "file content")

	// The loaded session is usable for new turns.
	stubACPTurn(t, func(_ context.Context, _ *acpAgent, s *acpSession, _ cfgpkg.TurnInput) (acp.PromptResponse, error) {
		require.True(t, s.started)
		require.Equal(t, id, s.id)
		return acp.PromptResponse{StopReason: acp.StopEndTurn}, nil
	})
	resp = h.request(acp.MethodSessionPrompt, acp.PromptRequest{SessionID: id, Prompt: []acp.ContentBlock{acp.TextBlock("next")}})
	require.Nil(t, resp.Error)

	resp = h.request(acp.MethodSessionLoad, acp.LoadSessionRequest{SessionID: "missing", Cwd: t.TempDir()})
	require.NotNil(t, resp.Error)
	require.Equal(t, acp.CodeInvalidParams, resp.Error.Code)
}

func TestACPReviewBridge(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome acp.RequestPermissionOutcome
		want    app.ReviewDecision
		wantErr bool
	}{
		{"allow-once", acp.RequestPermissionOutcome{Outcome: acp.OutcomeSelected, OptionID: "allow-once"}, app.ReviewApprove, false},
		{"full-control", acp.RequestPermissionOutcome{Outcome: acp.OutcomeSelected, OptionID: "full-control"}, app.ReviewFullControl, false},
		{"deny", acp.RequestPermissionOutcome{Outcome: acp.OutcomeSelected, OptionID: "deny"}, app.ReviewDeny, false},
		{"cancelled", acp.RequestPermissionOutcome{Outcome: acp.OutcomeCancelled}, app.ReviewDeny, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := acpTestConfig(t)
			h := newACPHarness(t, base, testDB(t))
			resp := h.request(acp.MethodSessionNew, acp.NewSessionRequest{Cwd: t.TempDir()})
			var created acp.NewSessionResponse
			require.NoError(t, json.Unmarshal(resp.Result, &created))
			s, ok := h.agent.session(created.SessionID)
			require.True(t, ok)

			type result struct {
				decision app.ReviewDecision
				err      error
			}
			done := make(chan result, 1)
			go func() {
				decision, err := h.agent.reviewFunc(s)(context.Background(), app.ReviewRequest{
					ID:       "call_1",
					Tool:     "fs_write_file",
					Headline: "Write a file",
					Rows:     []ui.InteractionRow{{Label: "Target", Value: "out.txt"}},
				})
				done <- result{decision, err}
			}()

			req := h.nextRequest()
			require.Equal(t, acp.MethodRequestPermission, req.Method)
			var perm acp.RequestPermissionRequest
			require.NoError(t, json.Unmarshal(req.Params, &perm))
			require.Equal(t, created.SessionID, perm.SessionID)
			require.Equal(t, "call_1", perm.ToolCall.ToolCallID)
			require.Equal(t, acp.ToolKindEdit, perm.ToolCall.Kind)
			require.Len(t, perm.Options, 3)
			h.respond(req.ID, acp.RequestPermissionResponse{Outcome: tc.outcome})

			select {
			case res := <-done:
				require.Equal(t, tc.want, res.decision)
				if tc.wantErr {
					require.Error(t, res.err)
				} else {
					require.NoError(t, res.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("review decision did not arrive")
			}
		})
	}
}

func TestACPTurnInputConversion(t *testing.T) {
	root := t.TempDir()
	textFile := filepath.Join(root, "notes.txt")
	require.NoError(t, os.WriteFile(textFile, []byte("linked text"), 0o600))
	wavFile := filepath.Join(root, "sound.wav")
	require.NoError(t, os.WriteFile(wavFile, mediafixture.WAV(1), 0o600))

	var pngBuf []byte
	{
		img := image.NewRGBA(image.Rect(0, 0, 1, 1))
		img.Set(0, 0, color.RGBA{R: 255, A: 255})
		buf := &byteBuffer{}
		require.NoError(t, png.Encode(buf, img))
		pngBuf = buf.data
	}

	blocks := []acp.ContentBlock{
		acp.TextBlock("question"),
		{Type: acp.ContentImage, Data: base64.StdEncoding.EncodeToString(pngBuf), MimeType: "image/png"},
		{Type: acp.ContentAudio, Data: base64.StdEncoding.EncodeToString(mediafixture.WAV(1)), MimeType: "audio/wav"},
		{Type: acp.ContentResource, Resource: &acp.EmbeddedResource{URI: "file:///ctx", Text: "embedded context"}},
		{Type: acp.ContentResourceLink, URI: "file://" + textFile, Name: "notes.txt"},
		{Type: acp.ContentResourceLink, URI: "file://" + wavFile, Name: "sound.wav", MimeType: "audio/wav"},
	}
	input, err := acpTurnInput(context.Background(), blocks)
	require.NoError(t, err)
	require.Contains(t, input.Prompt, "question")
	require.Contains(t, input.Prompt, "embedded context")
	require.Contains(t, input.Prompt, "linked text")
	require.Len(t, input.Media, 3)
	require.Equal(t, "image", input.Media[0].Kind)
	require.Equal(t, "audio", input.Media[1].Kind)
	require.Equal(t, "audio", input.Media[2].Kind)
	require.Equal(t, wavFile, input.Media[2].Source)

	// Remote resource links are rejected; unsupported blocks fail closed.
	_, err = acpTurnInput(context.Background(), []acp.ContentBlock{{Type: acp.ContentResourceLink, URI: "https://example.com/x", Name: "x"}})
	require.Error(t, err)
	_, err = acpTurnInput(context.Background(), []acp.ContentBlock{{Type: "video"}})
	require.Error(t, err)
}

type byteBuffer struct{ data []byte }

func (b *byteBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	return len(p), nil
}

// TestACPEndToEndWriteTurn runs a real headless model turn against a local
// OpenAI-compatible fixture: streaming, tool approval through the editor,
// execution, and persistence all go through production code paths.
func TestACPEndToEndWriteTurn(t *testing.T) {
	for _, decision := range []string{"allow-once", "deny"} {
		t.Run(decision, func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "out.txt")
			var rounds atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				round := rounds.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				sse := func(event string) { fmt.Fprintf(w, "data: %s\n\n", event) }
				if round == 1 {
					args, _ := json.Marshal(fmt.Sprintf(`{"path":%q,"content":"acp-written"}`, target))
					sse(fmt.Sprintf(`{"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"fs_write_file","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, args))
				} else {
					sse(`{"choices":[{"index":0,"delta":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
				}
				sse("[DONE]")
			}))
			defer server.Close()

			base := acpTestConfig(t)
			base.APIs = APIs{{Name: "acp-test", APIKey: "test-key", BaseURL: server.URL + "/", Models: map[string]Model{"test-model": {}}}}
			base.ReviewMode = ReviewAlways
			base.WorkingDir = root
			base.BuiltinTools.Filesystem = cfgpkg.FilesystemAlways
			base.BuiltinTools.Shell = false

			database := testDB(t)
			h := newACPHarness(t, base, database)
			h.request(acp.MethodInitialize, acp.InitializeRequest{ProtocolVersion: 1})
			resp := h.request(acp.MethodSessionNew, acp.NewSessionRequest{Cwd: root})
			require.Nil(t, resp.Error)
			var created acp.NewSessionResponse
			require.NoError(t, json.Unmarshal(resp.Result, &created))

			id := h.send(acp.MethodSessionPrompt, acp.PromptRequest{
				SessionID: created.SessionID,
				Prompt:    []acp.ContentBlock{acp.TextBlock("write the file")},
			})

			// The model-requested tool call is announced before approval.
			note := decodeUpdate(t, h.nextUpdate())
			require.Equal(t, acp.UpdateToolCall, note.Update.SessionUpdate)
			require.Equal(t, "call_1", note.Update.ToolCallID)
			require.Equal(t, acp.ToolStatusPending, note.Update.Status)

			perm := h.nextRequest()
			require.Equal(t, acp.MethodRequestPermission, perm.Method)
			var permReq acp.RequestPermissionRequest
			require.NoError(t, json.Unmarshal(perm.Params, &permReq))
			require.Equal(t, "call_1", permReq.ToolCall.ToolCallID)
			h.respond(perm.ID, acp.RequestPermissionResponse{
				Outcome: acp.RequestPermissionOutcome{Outcome: acp.OutcomeSelected, OptionID: decision},
			})

			// The tool outcome is reported, then the final answer streams.
			note = decodeUpdate(t, h.nextUpdate())
			require.Equal(t, acp.UpdateToolCallUpdate, note.Update.SessionUpdate)
			require.Equal(t, "call_1", note.Update.ToolCallID)
			if decision == "allow-once" {
				require.Equal(t, acp.ToolStatusCompleted, note.Update.Status)
			} else {
				require.Equal(t, acp.ToolStatusFailed, note.Update.Status)
			}
			note = decodeUpdate(t, h.nextUpdate())
			require.Equal(t, acp.UpdateAgentMessageChunk, note.Update.SessionUpdate)

			resp = h.waitResponse(id)
			require.Nil(t, resp.Error)
			var prompt acp.PromptResponse
			require.NoError(t, json.Unmarshal(resp.Result, &prompt))
			require.Equal(t, acp.StopEndTurn, prompt.StopReason)
			require.Equal(t, int64(2), rounds.Load())

			data, err := os.ReadFile(target)
			if decision == "allow-once" {
				require.NoError(t, err)
				require.Equal(t, "acp-written", string(data))
			} else {
				require.True(t, os.IsNotExist(err), "denied write must not touch the file")
			}

			// The turn persisted under the ACP session ID.
			found, err := database.Find(created.SessionID)
			require.NoError(t, err)
			require.NotNil(t, found)
			var saved []proto.Message
			require.NoError(t, database.ReadMessages(created.SessionID, &saved))
			require.NotEmpty(t, saved)

			// A second turn continues the same session history.
			stubACPTurn(t, func(_ context.Context, _ *acpAgent, s *acpSession, _ cfgpkg.TurnInput) (acp.PromptResponse, error) {
				require.True(t, s.started)
				require.Equal(t, created.SessionID, s.id)
				return acp.PromptResponse{StopReason: acp.StopEndTurn}, nil
			})
			resp = h.request(acp.MethodSessionPrompt, acp.PromptRequest{
				SessionID: created.SessionID,
				Prompt:    []acp.ContentBlock{acp.TextBlock("again")},
			})
			require.Nil(t, resp.Error)
		})
	}
}

func TestACPFullControlChoicePersistsAcrossTurns(t *testing.T) {
	root := t.TempDir()
	var rounds atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		round := rounds.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		sse := func(event string) { fmt.Fprintf(w, "data: %s\n\n", event) }
		if round%2 == 1 {
			args, _ := json.Marshal(fmt.Sprintf(`{"path":%q,"content":"x%d"}`, filepath.Join(root, "out.txt"), round))
			sse(fmt.Sprintf(`{"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_%d","type":"function","function":{"name":"fs_write_file","arguments":%s}}]},"finish_reason":"tool_calls"}]}`, round, args))
		} else {
			sse(`{"choices":[{"index":0,"delta":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
		}
		sse("[DONE]")
	}))
	defer server.Close()

	base := acpTestConfig(t)
	base.APIs = APIs{{Name: "acp-test", APIKey: "test-key", BaseURL: server.URL + "/", Models: map[string]Model{"test-model": {}}}}
	base.ReviewMode = ReviewAlways
	base.WorkingDir = root
	base.BuiltinTools.Filesystem = cfgpkg.FilesystemAlways
	base.BuiltinTools.Shell = false

	h := newACPHarness(t, base, testDB(t))
	h.request(acp.MethodInitialize, acp.InitializeRequest{ProtocolVersion: 1})
	resp := h.request(acp.MethodSessionNew, acp.NewSessionRequest{Cwd: root})
	var created acp.NewSessionResponse
	require.NoError(t, json.Unmarshal(resp.Result, &created))

	// First turn: choose full control at the permission prompt.
	id := h.send(acp.MethodSessionPrompt, acp.PromptRequest{SessionID: created.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("one")}})
	h.nextUpdate() // tool_call
	perm := h.nextRequest()
	h.respond(perm.ID, acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Outcome: acp.OutcomeSelected, OptionID: "full-control"}})
	h.nextUpdate() // tool_call_update
	h.nextUpdate() // agent chunk
	require.Nil(t, h.waitResponse(id).Error)

	// Second turn: the same session must not ask again.
	id = h.send(acp.MethodSessionPrompt, acp.PromptRequest{SessionID: created.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("two")}})
	h.nextUpdate() // tool_call
	h.nextUpdate() // tool_call_update (no permission request in between)
	h.nextUpdate() // agent chunk
	require.Nil(t, h.waitResponse(id).Error)
	select {
	case req := <-h.requests:
		t.Fatalf("full control must not ask again, got %s", req.Method)
	default:
	}
	require.Equal(t, int64(4), rounds.Load())
}

func TestACPMCPConsentChoices(t *testing.T) {
	h := newACPHarness(t, acpTestConfig(t), testDB(t))
	resp := h.request(acp.MethodSessionNew, acp.NewSessionRequest{Cwd: t.TempDir()})
	var created acp.NewSessionResponse
	require.NoError(t, json.Unmarshal(resp.Result, &created))
	s, ok := h.agent.session(created.SessionID)
	require.True(t, ok)
	for _, tc := range []struct {
		option string
		want   app.ReviewDecision
	}{
		{"choice-1", app.ReviewChoice(1)}, {"deny", app.ReviewDeny}, {"full-control", app.ReviewDeny}, {"allow-once", app.ReviewDeny},
	} {
		done := make(chan app.ReviewDecision, 1)
		go func() {
			decision, err := h.agent.reviewFunc(s)(t.Context(), app.ReviewRequest{ID: "cua", Tool: "dsh_run", Headline: "MCP permission", Choices: []string{"Deny", "Allow Calendar"}})
			if err != nil {
				t.Error(err)
			}
			done <- decision
		}()
		req := h.nextRequest()
		var perm acp.RequestPermissionRequest
		require.NoError(t, json.Unmarshal(req.Params, &perm))
		require.Len(t, perm.Options, 3)
		require.Equal(t, "deny", perm.Options[0].OptionID)
		require.Equal(t, "Allow Calendar", perm.Options[2].Name)
		h.respond(req.ID, acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Outcome: acp.OutcomeSelected, OptionID: tc.option}})
		require.Equal(t, tc.want, <-done)
	}
}
