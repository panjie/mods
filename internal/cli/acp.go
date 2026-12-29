package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/panjie/mods/internal/acp"
	"github.com/panjie/mods/internal/app"
	audioutil "github.com/panjie/mods/internal/audio"
	cfgpkg "github.com/panjie/mods/internal/config"
	imageutil "github.com/panjie/mods/internal/image"
	"github.com/panjie/mods/internal/mcpclient"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/session"
	"github.com/panjie/mods/internal/ui"
	videoutil "github.com/panjie/mods/internal/video"
)

// acpTurn runs one headless model turn for a session/prompt request. It is a
// variable so tests can exercise the protocol without a provider.
var acpTurn = runACPTurn

// runACP serves the Agent Client Protocol over stdio. Each session/prompt runs
// one headless Bubble Tea turn, exactly like a --chat turn but with the review
// prompt and streaming output bridged to the editor instead of a terminal.
func runACP(ctx context.Context) error {
	if err := validateACPMode(); err != nil {
		return err
	}
	if err := ensureSessionDB(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, closePool := mcpclient.WithSessionPool(ctx)
	defer closePool() //nolint:errcheck

	base := config.Clone()
	base.Raw = true
	base.InteractiveTTYAvailable = false
	base.Chat = false
	base.Continue, base.ContinueLast = "", false
	base.NoSave = false
	base.StdinImage, base.ClipboardImage = false, false

	agent := newACPAgent(acp.NewConn(os.Stdin, os.Stdout), base, db)
	debug.Printf("ACP: serving protocol v%d over stdio", acp.ProtocolVersion)
	return agent.conn.Serve(ctx, agent)
}

func validateACPMode() error {
	if config.Chat {
		return modsError{
			Err:        newUserErrorf("--acp cannot be combined with --chat"),
			ReasonText: "ACP mode cannot be combined with chat mode.",
		}
	}
	if config.Watch != "" {
		return modsError{
			Err:        newUserErrorf("--acp cannot be combined with --watch"),
			ReasonText: "ACP mode cannot be combined with watch mode.",
		}
	}
	if config.Continue != "" || config.ContinueLast {
		return modsError{
			Err:        newUserErrorf("--acp manages its own sessions; remove --continue/--continue-last"),
			ReasonText: "ACP mode manages its own sessions.",
		}
	}
	if config.NoSave {
		return modsError{
			Err:        newUserErrorf("--acp requires session saving; remove --no-save"),
			ReasonText: "ACP mode requires session saving.",
		}
	}
	if config.StdinImage {
		return modsError{
			Err:        newUserErrorf("--acp cannot read stdin as an image; stdin carries the protocol"),
			ReasonText: "ACP mode owns stdin.",
		}
	}
	if len(config.Images) > 0 || len(config.Audio) > 0 || len(config.Video) > 0 || config.ClipboardImage || config.Compact || len(config.Media) > 0 {
		return modsError{
			Err:        newUserErrorf("--acp takes prompts and media from the editor; remove media/compact flags"),
			ReasonText: "ACP mode takes input from the editor.",
		}
	}
	if config.Prefix != "" {
		return modsError{
			Err:        newUserErrorf("--acp takes prompts from the editor; remove prompt arguments"),
			ReasonText: "ACP mode takes input from the editor.",
		}
	}
	return nil
}

// acpSession is one editor conversation. Its ID doubles as the mods session ID
// in mods.db, so session/load works across agent restarts.
type acpSession struct {
	id                string
	cwd               string
	mcpServers        map[string]cfgpkg.MCPServerConfig
	started           bool
	instructionsShown bool
	fullControl       atomic.Bool

	// modeMu guards reviewMode: session/set_mode may arrive while a turn is
	// running and applies to the next turn.
	modeMu     sync.Mutex
	reviewMode ReviewMode

	cancelMu sync.Mutex
	cancel   context.CancelFunc
}

func (s *acpSession) currentReviewMode() ReviewMode {
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	return s.reviewMode
}

func (s *acpSession) setReviewMode(mode ReviewMode) {
	s.modeMu.Lock()
	s.reviewMode = mode
	s.modeMu.Unlock()
}

func (s *acpSession) setCancel(cancel context.CancelFunc) {
	s.cancelMu.Lock()
	s.cancel = cancel
	s.cancelMu.Unlock()
}

func (s *acpSession) cancelTurn() {
	s.cancelMu.Lock()
	cancel := s.cancel
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

type acpAgent struct {
	conn    *acp.Conn
	options cfgpkg.InvocationOptions
	base    cfgpkg.Config
	db      *DB

	mu       sync.Mutex
	sessions map[string]*acpSession

	// turnSem serializes model turns across sessions (capacity 1): one process
	// runs one headless Bubble Tea program at a time, mirroring --chat, while
	// allowing queued prompts to observe session/cancel immediately.
	turnSem chan struct{}
}

func newACPAgent(conn *acp.Conn, base cfgpkg.Config, db *DB) *acpAgent {
	return &acpAgent{
		conn:     conn,
		options:  cfgpkg.NewInvocationOptions(base),
		base:     base,
		db:       db,
		sessions: map[string]*acpSession{},
		turnSem:  make(chan struct{}, 1),
	}
}

func (a *acpAgent) session(id string) (*acpSession, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[id]
	return s, ok
}

// Handle implements acp.Handler for requests.
func (a *acpAgent) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case acp.MethodInitialize:
		var req acp.InitializeRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, acp.InvalidParams("invalid initialize params: %v", err)
		}
		return acp.InitializeResponse{
			ProtocolVersion: acp.ProtocolVersion,
			AgentCapabilities: acp.AgentCapabilities{
				LoadSession: true,
				PromptCapabilities: acp.PromptCapabilities{
					Image:           true,
					Audio:           true,
					EmbeddedContext: true,
				},
				// Remote MCP transports cannot carry the client's auth headers
				// through mods' MCP config today; advertise stdio only.
				McpCapabilities: acp.McpCapabilities{},
			},
			AuthMethods: []acp.AuthMethod{},
			AgentInfo:   &acp.Implementation{Name: "mods", Title: "Mods", Version: Version},
		}, nil

	case acp.MethodAuthenticate:
		return nil, acp.InvalidParams("mods authenticates through its configuration; run `mods --config` in a terminal")

	case acp.MethodSessionNew:
		var req acp.NewSessionRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, acp.InvalidParams("invalid session/new params: %v", err)
		}
		return a.newSession(req)

	case acp.MethodSessionLoad:
		var req acp.LoadSessionRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, acp.InvalidParams("invalid session/load params: %v", err)
		}
		return a.loadSession(req)

	case acp.MethodSessionPrompt:
		var req acp.PromptRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, acp.InvalidParams("invalid session/prompt params: %v", err)
		}
		return a.prompt(ctx, req)

	case acp.MethodSessionSetMode:
		var req acp.SetSessionModeRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, acp.InvalidParams("invalid session/set_mode params: %v", err)
		}
		return a.setMode(req)

	default:
		return nil, &acp.Error{Code: acp.CodeMethodNotFound, Message: "unknown method: " + method}
	}
}

// HandleNotification implements acp.Handler for notifications.
func (a *acpAgent) HandleNotification(_ context.Context, method string, params json.RawMessage) {
	if method != acp.MethodSessionCancel {
		return
	}
	var note acp.CancelNotification
	if json.Unmarshal(params, &note) != nil {
		return
	}
	if s, ok := a.session(note.SessionID); ok {
		s.cancelTurn()
	}
}

func (a *acpAgent) newSession(req acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	if !filepath.IsAbs(req.Cwd) {
		return acp.NewSessionResponse{}, acp.InvalidParams("cwd must be an absolute path")
	}
	servers, err := acpMCPServers(req.McpServers, a.base.MCPServers)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	if !HasAPIKey(&a.base) {
		return acp.NewSessionResponse{}, &acp.Error{
			Code:    acp.CodeAuthRequired,
			Message: fmt.Sprintf("no API key configured for %s; run `mods --config` in a terminal, then reconnect", a.base.API),
		}
	}
	id := session.NewID()
	s := &acpSession{
		id:         id,
		cwd:        filepath.Clean(req.Cwd),
		mcpServers: servers,
		reviewMode: a.base.ReviewMode,
	}
	a.mu.Lock()
	a.sessions[id] = s
	a.mu.Unlock()
	return acp.NewSessionResponse{SessionID: id, Modes: acpModes(s.reviewMode)}, nil
}

func (a *acpAgent) loadSession(req acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	if !filepath.IsAbs(req.Cwd) {
		return acp.LoadSessionResponse{}, acp.InvalidParams("cwd must be an absolute path")
	}
	found, err := a.db.Find(req.SessionID)
	if err != nil || found == nil {
		return acp.LoadSessionResponse{}, acp.InvalidParams("unknown session %q", req.SessionID)
	}
	var messages []proto.Message
	if err := a.db.ReadMessages(found.ID, &messages); err != nil {
		return acp.LoadSessionResponse{}, acp.Errorf("could not read session: %v", err)
	}
	servers, err := acpMCPServers(req.McpServers, a.base.MCPServers)
	if err != nil {
		return acp.LoadSessionResponse{}, err
	}
	s := &acpSession{
		id:         found.ID,
		cwd:        filepath.Clean(req.Cwd),
		mcpServers: servers,
		started:    true,
		reviewMode: a.base.ReviewMode,
	}
	a.mu.Lock()
	a.sessions[s.id] = s
	a.mu.Unlock()
	for _, msg := range messages {
		a.replayMessage(s, msg)
	}
	return acp.LoadSessionResponse{Modes: acpModes(s.reviewMode)}, nil
}

// replayMessage streams one persisted message back to the client as
// session/update notifications, per the session/load contract.
func (a *acpAgent) replayMessage(s *acpSession, msg proto.Message) {
	sessionID := s.id
	notify := func(update acp.SessionUpdate) {
		if err := a.conn.Notify(acp.MethodSessionUpdate, acp.SessionNotification{SessionID: sessionID, Update: update}); err != nil {
			debug.Printf("ACP: replay update failed: %v", err)
		}
	}
	switch msg.Role {
	case proto.RoleUser:
		if msg.Content != "" {
			notify(acp.MessageChunkUpdate(acp.UpdateUserMessageChunk, msg.Content))
		}
		for _, att := range msg.Attachments() {
			switch att.Kind {
			case "image":
				notify(acp.SessionUpdate{SessionUpdate: acp.UpdateUserMessageChunk, Content: acp.ContentBlock{
					Type: acp.ContentImage, Data: base64.StdEncoding.EncodeToString(att.Data), MimeType: att.MimeType, URI: att.Source,
				}})
			case "audio":
				notify(acp.SessionUpdate{SessionUpdate: acp.UpdateUserMessageChunk, Content: acp.ContentBlock{
					Type: acp.ContentAudio, Data: base64.StdEncoding.EncodeToString(att.Data), MimeType: att.MimeType, URI: att.Source,
				}})
			case "video":
				label := att.Source
				if label == "" {
					label = att.MimeType
				}
				notify(acp.MessageChunkUpdate(acp.UpdateUserMessageChunk, fmt.Sprintf("[Video attachment: %s]", label)))
			}
		}
	case proto.RoleAssistant:
		if msg.Content != "" {
			notify(acp.MessageChunkUpdate(acp.UpdateAgentMessageChunk, msg.Content))
		}
		for _, call := range msg.ToolCalls {
			notify(acp.ToolCallUpdateNotification(acp.UpdateToolCall, acp.ToolCallUpdate{
				ToolCallID: call.ID,
				Title:      ui.ToolOperationLabel(call.Function.Name, call.Function.Arguments, 120),
				Kind:       acpToolKind(call.Function.Name),
				Status:     acp.ToolStatusPending,
				RawInput:   acpRawJSON(call.Function.Arguments),
				Locations:  acpToolLocations(s.cwd, call.Function.Arguments),
			}))
		}
	case proto.RoleTool:
		for _, call := range msg.ToolCalls {
			status := acp.ToolStatusCompleted
			if call.IsError {
				status = acp.ToolStatusFailed
			}
			notify(acp.ToolCallUpdateNotification(acp.UpdateToolCallUpdate, acp.ToolCallUpdate{
				ToolCallID: call.ID,
				Status:     status,
				Content:    []acp.ToolCallContent{acp.TextToolContent(msg.Content)},
			}))
		}
	}
}

func (a *acpAgent) setMode(req acp.SetSessionModeRequest) (struct{}, error) {
	s, ok := a.session(req.SessionID)
	if !ok {
		return struct{}{}, acp.InvalidParams("unknown session %q", req.SessionID)
	}
	switch ReviewMode(req.ModeID) {
	case ReviewAuto, ReviewAlways, ReviewNever:
	default:
		return struct{}{}, acp.InvalidParams("unknown mode %q", req.ModeID)
	}
	s.setReviewMode(ReviewMode(req.ModeID))
	return struct{}{}, nil
}

func acpModes(current ReviewMode) *acp.SessionModeState {
	return &acp.SessionModeState{
		AvailableModes: []acp.SessionMode{
			{ID: string(ReviewAuto), Name: "Auto", Description: "Review writes and risky operations (default)"},
			{ID: string(ReviewAlways), Name: "Always review", Description: "Review every write operation"},
			{ID: string(ReviewNever), Name: "Full control", Description: "Skip review prompts for this session"},
		},
		CurrentModeID: string(current),
	}
}

// acpMCPServers converts client-provided MCP entries and overlays them on the
// user's configured servers. Only stdio is supported over ACP today.
func acpMCPServers(servers []acp.McpServer, base map[string]cfgpkg.MCPServerConfig) (map[string]cfgpkg.MCPServerConfig, error) {
	merged := maps.Clone(base)
	if merged == nil {
		merged = map[string]cfgpkg.MCPServerConfig{}
	}
	for _, s := range servers {
		switch s.Type {
		case "", "stdio":
			env := make([]string, 0, len(s.Env))
			for _, e := range s.Env {
				env = append(env, e.Name+"="+e.Value)
			}
			merged[s.Name] = cfgpkg.MCPServerConfig{
				Type:    "stdio",
				Command: s.Command,
				Args:    s.Args,
				Env:     env,
			}
		default:
			return nil, acp.InvalidParams("MCP server %q uses transport %q; mods supports stdio MCP servers over ACP", s.Name, s.Type)
		}
	}
	return merged, nil
}

func (a *acpAgent) prompt(ctx context.Context, req acp.PromptRequest) (acp.PromptResponse, error) {
	s, ok := a.session(req.SessionID)
	if !ok {
		return acp.PromptResponse{}, acp.InvalidParams("unknown session %q", req.SessionID)
	}
	input, err := acpTurnInput(ctx, req.Prompt)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	if strings.TrimSpace(input.Prompt) == "" && len(input.Media) == 0 {
		return acp.PromptResponse{}, acp.InvalidParams("prompt is empty")
	}
	// Register turn cancellation BEFORE waiting for the turn slot so a
	// session/cancel arriving while queued unblocks this prompt immediately.
	turnCtx, cancel := context.WithCancel(ctx)
	s.setCancel(cancel)
	defer func() {
		s.setCancel(nil)
		cancel()
	}()
	select {
	case a.turnSem <- struct{}{}:
		defer func() { <-a.turnSem }()
	case <-turnCtx.Done():
		return acp.PromptResponse{StopReason: acp.StopCancelled}, nil
	}
	return acpTurn(turnCtx, a, s, input)
}

// runACPTurn runs one headless model turn and persists the result, mirroring
// runChatTurn's lifecycle without any terminal output.
func runACPTurn(ctx context.Context, a *acpAgent, s *acpSession, input cfgpkg.TurnInput) (acp.PromptResponse, error) {
	createdPlaceholder := false
	if !s.started {
		title := strings.TrimSpace(FirstLine(input.Prompt))
		if title == "" {
			title = "ACP session"
		}
		// Create the session with an empty transcript up front so the ACP
		// session ID is also the mods session ID from the very first turn.
		if err := a.db.SaveSession(s.id, title, a.base.API, a.base.Model, nil, nil); err != nil {
			return acp.PromptResponse{}, acp.Errorf("could not create session: %v", err)
		}
		createdPlaceholder = true
	}
	cleanupPlaceholder := func() {
		if createdPlaceholder && !s.started {
			_ = a.db.Delete(s.id)
		}
	}
	cfg := a.options.ForTurn(input, s.id)
	cfg.WorkingDir = s.cwd
	cfg.MCPServers = s.mcpServers
	cfg.ReviewMode = s.currentReviewMode()
	cfg.ProjectInstructionsNoticeShown = s.instructionsShown
	ctx = app.WithReviewFullControl(ctx, &s.fullControl)

	observer := &acpObserver{conn: a.conn, sessionID: s.id, cwd: s.cwd}
	mods, err := newMods(ctx, &cfg, a.db,
		withSelfHelpCLI(registeredSelfHelpFlags),
		app.WithTurnObserver(observer),
		app.WithExternalReview(a.reviewFunc(s)),
		app.WithoutStdin(),
		app.WithoutTerminalOutput(),
	)
	if err != nil {
		cleanupPlaceholder()
		return acp.PromptResponse{}, acp.Errorf("could not start turn: %v", err)
	}
	p := tea.NewProgram(mods, tea.WithInput(nil), tea.WithoutRenderer())
	m, err := p.Run()
	if err != nil {
		cleanupPlaceholder()
		return acp.PromptResponse{}, acp.Errorf("could not run turn: %v", err)
	}
	mods = m.(*Mods)
	s.instructionsShown = mods.Config.ProjectInstructionsNoticeShown

	if mods.TurnCanceled || ctx.Err() != nil || (mods.Error != nil && errors.Is(mods.Error.Err, context.Canceled)) {
		cleanupPlaceholder()
		return acp.PromptResponse{StopReason: acp.StopCancelled}, nil
	}
	if mods.Error != nil {
		cleanupPlaceholder()
		return acp.PromptResponse{}, acp.Errorf("%s %v", mods.Error.ReasonText, mods.Error.Err)
	}
	if _, _, err := persistSession(mods); err != nil {
		cleanupPlaceholder()
		return acp.PromptResponse{}, acp.Errorf("could not save session: %v", err)
	}
	s.started = true
	return acp.PromptResponse{StopReason: acp.StopEndTurn}, nil
}

// reviewFunc bridges the approval gate to session/request_permission. The
// gate itself (declaration checks, access classification, path revalidation)
// stays in app.requestApproval; only the decision source changes.
func (a *acpAgent) reviewFunc(s *acpSession) app.ExternalReviewFunc {
	return func(ctx context.Context, req app.ReviewRequest) (app.ReviewDecision, error) {
		title := req.Headline
		if title == "" {
			title = req.Summary
		}
		if title == "" {
			title = req.Tool
		}
		var body strings.Builder
		for _, row := range req.Rows {
			fmt.Fprintf(&body, "**%s**\n\n%s\n\n", row.Label, row.Value)
		}
		callID := req.ID
		if callID == "" {
			callID = session.NewID()
		}
		options := []acp.PermissionOption{
			{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
			{OptionID: "full-control", Name: "Full control (this session)", Kind: acp.PermissionAllowAlways},
			{OptionID: "deny", Name: "Deny", Kind: acp.PermissionRejectOnce},
		}
		if len(req.Choices) > 0 {
			options = []acp.PermissionOption{{OptionID: "deny", Name: "Decline", Kind: acp.PermissionRejectOnce}}
			for i, label := range req.Choices {
				options = append(options, acp.PermissionOption{
					OptionID: fmt.Sprintf("choice-%d", i), Name: label, Kind: acp.PermissionAllowOnce,
				})
			}
		}
		var resp acp.RequestPermissionResponse
		err := a.conn.Call(ctx, acp.MethodRequestPermission, acp.RequestPermissionRequest{
			SessionID: s.id,
			ToolCall: acp.ToolCallUpdate{
				ToolCallID: callID,
				Title:      title,
				Kind:       acpToolKind(req.Tool),
				Status:     acp.ToolStatusPending,
				Content:    []acp.ToolCallContent{acp.TextToolContent(body.String())},
				RawInput:   acpRawJSON(req.Args),
				Locations:  acpToolLocations(s.cwd, req.Args),
			},
			Options: options,
		}, &resp)
		if err != nil {
			return app.ReviewDeny, err
		}
		if resp.Outcome.Outcome == acp.OutcomeCancelled {
			return app.ReviewDeny, context.Canceled
		}
		if len(req.Choices) > 0 {
			for i := range req.Choices {
				if resp.Outcome.OptionID == options[i+1].OptionID && resp.Outcome.Outcome == acp.OutcomeSelected {
					return app.ReviewChoice(i), nil
				}
			}
			return app.ReviewDeny, nil
		}
		switch resp.Outcome.OptionID {
		case "allow-once":
			return app.ReviewApprove, nil
		case "full-control":
			return app.ReviewFullControl, nil
		default:
			return app.ReviewDeny, nil
		}
	}
}

// acpObserver streams presentation events to the editor as session/update
// notifications. It runs on the Update goroutine and only writes to the conn.
type acpObserver struct {
	conn      *acp.Conn
	sessionID string
	cwd       string
}

func (o *acpObserver) notify(update acp.SessionUpdate) {
	if err := o.conn.Notify(acp.MethodSessionUpdate, acp.SessionNotification{SessionID: o.sessionID, Update: update}); err != nil {
		debug.Printf("ACP: session/update failed: %v", err)
	}
}

func (o *acpObserver) Chunk(chunk proto.Chunk) {
	if chunk.Thought != "" {
		o.notify(acp.MessageChunkUpdate(acp.UpdateAgentThoughtChunk, chunk.Thought))
	}
	if chunk.Content != "" {
		o.notify(acp.MessageChunkUpdate(acp.UpdateAgentMessageChunk, chunk.Content))
	}
}

func (o *acpObserver) ToolCalls(calls []proto.ToolCall) {
	for _, call := range calls {
		o.notify(acp.ToolCallUpdateNotification(acp.UpdateToolCall, acp.ToolCallUpdate{
			ToolCallID: call.ID,
			Title:      ui.ToolOperationLabel(call.Function.Name, call.Function.Arguments, 120),
			Kind:       acpToolKind(call.Function.Name),
			Status:     acp.ToolStatusPending,
			RawInput:   acpRawJSON(call.Function.Arguments),
			Locations:  acpToolLocations(o.cwd, call.Function.Arguments),
		}))
	}
}

func (o *acpObserver) ToolResult(result proto.ToolCallStatus) {
	status := acp.ToolStatusCompleted
	if result.Err != nil {
		status = acp.ToolStatusFailed
	}
	o.notify(acp.ToolCallUpdateNotification(acp.UpdateToolCallUpdate, acp.ToolCallUpdate{
		ToolCallID: result.ID,
		Status:     status,
		Content:    []acp.ToolCallContent{acp.TextToolContent(result.Output)},
	}))
}

func acpToolKind(name string) string {
	switch name {
	case "fs_read_file", "fs_list_dir", "fs_stat", "fs_read_images", "fs_read_media":
		return acp.ToolKindRead
	case "fs_search", "fs_largest", "fs_find_images", "fs_find_media", "web_search":
		return acp.ToolKindSearch
	case "fs_write_file", "fs_replace", "fs_apply_patch", "fs_mkdir":
		return acp.ToolKindEdit
	case "fs_delete_file", "fs_delete_dir":
		return acp.ToolKindDelete
	case "fs_copy", "fs_move":
		return acp.ToolKindMove
	case "shell_run", "powershell_run", "process_run":
		return acp.ToolKindExecute
	case "http_download", "web_fetch":
		return acp.ToolKindFetch
	case "todo_write":
		return acp.ToolKindThink
	default:
		return acp.ToolKindOther
	}
}

// acpRawJSON passes tool arguments through as rawInput when they are valid
// JSON; malformed arguments are omitted rather than guessed at.
func acpRawJSON(data []byte) any {
	if len(data) == 0 || !json.Valid(data) {
		return nil
	}
	return json.RawMessage(data)
}

// acpToolLocations reports the file a tool targets so editors can follow
// along. Paths are resolved against the session cwd; ACP requires absolute
// paths.
func acpToolLocations(cwd string, args []byte) []acp.ToolCallLocation {
	var parsed struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(args, &parsed) != nil || parsed.Path == "" {
		return nil
	}
	path := parsed.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	return []acp.ToolCallLocation{{Path: filepath.Clean(path)}}
}

// maxACPResourceTextBytes bounds text pulled in from resource links so one
// referenced file cannot flood the prompt.
const maxACPResourceTextBytes = 256 << 10

// acpTurnInput converts ACP content blocks into one turn's prompt and media.
func acpTurnInput(ctx context.Context, blocks []acp.ContentBlock) (cfgpkg.TurnInput, error) {
	var input cfgpkg.TurnInput
	var text []string
	for i, block := range blocks {
		switch block.Type {
		case acp.ContentText:
			text = append(text, block.Text)

		case acp.ContentImage:
			att, err := acpImageAttachment(block.Data, block.URI, i)
			if err != nil {
				return cfgpkg.TurnInput{}, err
			}
			input.Media = append(input.Media, att)

		case acp.ContentAudio:
			data, err := base64.StdEncoding.DecodeString(block.Data)
			if err != nil {
				return cfgpkg.TurnInput{}, acp.InvalidParams("audio block %d: invalid base64: %v", i, err)
			}
			att, err := audioutil.Parse(data)
			if err != nil {
				return cfgpkg.TurnInput{}, acp.InvalidParams("audio block %d: %v", i, err)
			}
			att.Source = acpMediaSource(block.URI, "audio", i)
			input.Media = append(input.Media, att)

		case acp.ContentResource:
			if block.Resource == nil {
				return cfgpkg.TurnInput{}, acp.InvalidParams("resource block %d: missing resource", i)
			}
			res := block.Resource
			switch {
			case res.Text != "":
				text = append(text, fmt.Sprintf("Context from %s:\n\n%s", res.URI, res.Text))
			case res.Blob != "":
				data, err := base64.StdEncoding.DecodeString(res.Blob)
				if err != nil {
					return cfgpkg.TurnInput{}, acp.InvalidParams("resource block %d: invalid base64: %v", i, err)
				}
				att, err := acpMediaFromBytes(data, res.MimeType, res.URI, i)
				if err != nil {
					return cfgpkg.TurnInput{}, err
				}
				if att.Kind == "" {
					text = append(text, fmt.Sprintf("Context from %s:\n\n%s", res.URI, string(data)))
				} else {
					input.Media = append(input.Media, att)
				}
			default:
				return cfgpkg.TurnInput{}, acp.InvalidParams("resource block %d: empty resource", i)
			}

		case acp.ContentResourceLink:
			part, att, err := acpResourceLink(ctx, block, i)
			if err != nil {
				return cfgpkg.TurnInput{}, err
			}
			if part != "" {
				text = append(text, part)
			}
			if att.Kind != "" {
				input.Media = append(input.Media, att)
			}

		default:
			return cfgpkg.TurnInput{}, acp.InvalidParams("unsupported content block type %q", block.Type)
		}
	}
	input.Prompt = strings.Join(text, "\n\n")
	return input, nil
}

func acpMediaSource(uri, kind string, index int) string {
	if uri != "" {
		return uri
	}
	return fmt.Sprintf("acp-%s-%d", kind, index+1)
}

func acpImageAttachment(data64, uri string, index int) (proto.MediaAttachment, error) {
	data, err := base64.StdEncoding.DecodeString(data64)
	if err != nil {
		return proto.MediaAttachment{}, acp.InvalidParams("image block %d: invalid base64: %v", index, err)
	}
	mime, err := imageutil.DetectMimeType(data)
	if err != nil {
		return proto.MediaAttachment{}, acp.InvalidParams("image block %d: %v", index, err)
	}
	if err := imageutil.ValidateImage(data); err != nil {
		return proto.MediaAttachment{}, acp.InvalidParams("image block %d: %v", index, err)
	}
	return proto.MediaAttachment{
		Kind:     "image",
		Data:     data,
		MimeType: mime,
		Source:   acpMediaSource(uri, "image", index),
	}, nil
}

// acpMediaFromBytes classifies embedded binary resources. Non-media text is
// returned with an empty Kind so the caller can inline it as context.
func acpMediaFromBytes(data []byte, mime, uri string, index int) (proto.MediaAttachment, error) {
	switch {
	case strings.HasPrefix(mime, "image/"):
		return acpImageAttachment(base64.StdEncoding.EncodeToString(data), uri, index)
	case strings.HasPrefix(mime, "audio/"):
		att, err := audioutil.Parse(data)
		if err != nil {
			return proto.MediaAttachment{}, acp.InvalidParams("resource %s: %v", uri, err)
		}
		att.Source = acpMediaSource(uri, "audio", index)
		return att, nil
	default:
		return proto.MediaAttachment{}, nil
	}
}

// acpResourceLink reads a referenced local file. Only file:// URIs (or plain
// absolute paths) are accepted; remote resources must be embedded by the client.
func acpResourceLink(ctx context.Context, block acp.ContentBlock, index int) (string, proto.MediaAttachment, error) {
	path, err := acpFilePath(block.URI)
	if err != nil {
		return "", proto.MediaAttachment{}, acp.InvalidParams("resource_link %d: %v", index, err)
	}
	mime := block.MimeType
	if mime == "" {
		mime = mimeFromExtension(path)
	}
	switch {
	case strings.HasPrefix(mime, "image/"):
		data, detected, err := imageutil.ReadImage(path)
		if err != nil {
			return "", proto.MediaAttachment{}, acp.InvalidParams("resource_link %d: %v", index, err)
		}
		return "", proto.MediaAttachment{Kind: "image", Data: data, MimeType: detected, Source: path}, nil
	case strings.HasPrefix(mime, "audio/"):
		att, err := audioutil.Read(path)
		if err != nil {
			return "", proto.MediaAttachment{}, acp.InvalidParams("resource_link %d: %v", index, err)
		}
		att.Source = path
		return "", att, nil
	case strings.HasPrefix(mime, "video/"):
		att, err := videoutil.Read(ctx, path)
		if err != nil {
			return "", proto.MediaAttachment{}, acp.InvalidParams("resource_link %d: %v", index, err)
		}
		att.Source = path
		return "", att, nil
	default:
		data, err := os.ReadFile(path)
		if err != nil {
			return "", proto.MediaAttachment{}, acp.InvalidParams("resource_link %d: %v", index, err)
		}
		if len(data) > maxACPResourceTextBytes {
			return "", proto.MediaAttachment{}, acp.InvalidParams("resource_link %d: %s exceeds the %d byte context limit", index, path, maxACPResourceTextBytes)
		}
		return fmt.Sprintf("Contents of %s:\n\n%s", path, string(data)), proto.MediaAttachment{}, nil
	}
}

func acpFilePath(uri string) (string, error) {
	if strings.HasPrefix(uri, "file://") {
		rest := strings.TrimPrefix(uri, "file://")
		if runtime.GOOS == "windows" && len(rest) >= 2 && rest[1] == ':' {
			return filepath.Clean(rest), nil
		}
		u, err := url.Parse(uri)
		if err != nil {
			return "", fmt.Errorf("invalid file URI: %w", err)
		}
		path := u.Path
		if runtime.GOOS == "windows" && len(path) > 2 && path[0] == '/' && path[2] == ':' {
			path = path[1:]
		}
		if !filepath.IsAbs(path) {
			return "", fmt.Errorf("file URI must carry an absolute path")
		}
		return filepath.Clean(path), nil
	}
	if filepath.IsAbs(uri) {
		return filepath.Clean(uri), nil
	}
	return "", fmt.Errorf("only local file resources are supported; embed remote content as a resource block")
}

func mimeFromExtension(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".wav":
		return "audio/wav"
	case ".mp3":
		return "audio/mpeg"
	case ".mp4":
		return "video/mp4"
	default:
		return ""
	}
}
