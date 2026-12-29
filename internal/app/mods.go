package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/glamour/v2"
	glamourstyles "charm.land/glamour/v2/styles"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/secrets"
	"github.com/panjie/mods/internal/selfhelp"
	"github.com/panjie/mods/internal/skills"
	"github.com/panjie/mods/internal/stream"
	toolregistry "github.com/panjie/mods/internal/tools"
	"github.com/panjie/mods/internal/ui"
)

type state int

const (
	startState state = iota
	configLoadedState
	requestState
	responseState
	doneState
	errorState
)

const (
	renderFrameInterval  = time.Second / 30
	terminalProbeTimeout = 250 * time.Millisecond
)

// Mods is the Bubble Tea model that manages reading stdin and querying
// LLM APIs (OpenAI, Anthropic, Google, Ollama, and others).
type Mods struct {
	// TurnCanceled records explicit user cancellation, not normal request cleanup.
	TurnCanceled bool

	outputRenderer
	Input           string
	Styles          Styles
	Error           *modsError
	state           state
	terminalReady   bool
	startupPending  tea.Msg
	terminalStarted time.Time
	rendererDark    bool
	rendererWidth   int
	retries         int
	glam            *glamour.TermRenderer
	glamViewport    viewport.Model
	// messages is the draft request history fed to the provider on each
	// turn. It is mutated by setupStreamContext (in a tea.Cmd goroutine
	// dispatched by startCompletionCmd) and re-read from the
	// stream on the Update goroutine after the stream finishes. Concurrent
	// access is serialized by Bubble Tea's program loop: a Cmd goroutine
	// publishes its writes via the returned tea.Msg, and the next Update
	// observes them through Bubble Tea's internal channel send/receive.
	// There is intentionally no per-field mutex; callers must not introduce
	// new background goroutines that touch m.messages outside this pattern.
	messages   []proto.Message
	transcript *stream.Transcript
	// compactedPrefix retains original history independently of the model view.
	compactedPrefix     []proto.Message
	compactedRetained   int // verbatim user messages duplicated in the model view
	compactedSkippedCut int // tool-loop cut skipped after failing to reduce text size
	// foldedToolMedia retains original earlier-turn RoleTool messages whose raw
	// media bytes were folded into text references in the model view, keyed by
	// 0-based non-system history index so Messages() and compaction preserve
	// the complete saved transcript.
	foldedToolMedia map[int]proto.Message
	historyArchive  *stream.Transcript
	compactedText   string
	// retryCheckpoint contains only completed model/tool rounds. Failed streams
	// may append partial assistant messages, so their history is not resumable.
	retryCheckpoint           *completionCheckpoint
	cancelRequest             []context.CancelFunc
	cancelMu                  sync.Mutex
	anim                      tea.Model
	activeOperation           string
	thinkActive               bool
	responseOutputStarted     bool
	responseBoundaryPending   bool
	width                     int
	height                    int
	showOperationStatus       bool
	projectInstructionsInTurn bool
	Thought                   string
	thoughtBuilder            strings.Builder
	thoughtFlushed            bool
	// todoItems mirrors the most recent todo_write plan so the bottom panel can
	// render persistent progress. Updated on the Update goroutine from
	// handleToolCallsDone; reset per turn by setupStreamContext when the
	// previous plan completed, and restored from session history on
	// --continue while still in progress.
	todoItems          []ui.TodoItem
	tokenUsage         proto.TokenUsage
	statsMu            sync.Mutex
	statsProvider      string
	statsModel         string
	turnDuration       time.Duration
	firstResponse      time.Duration
	modelDuration      time.Duration
	reviewDuration     time.Duration
	toolDuration       time.Duration
	statsModelRounds   int
	statsRetries       int
	statsCompactions   int
	debugTurn          int
	debugRound         int
	debugTurnStarted   time.Time
	debugTurnActive    bool
	debugRoundStarted  time.Time
	debugThoughtStart  int
	debugActivities    []string
	debugToolTotal     int
	debugToolRounds    int
	debugToolSucceeded int
	debugToolExited    int
	debugToolFailed    int
	debugToolDenied    int
	debugToolCancelled int

	db     *DB
	Config *Config

	content               []string
	contentMutex          *sync.Mutex
	operationMutex        sync.Mutex
	toolOperations        chan<- toolOperationStatusMsg
	currentToolRegistry   *toolregistry.Registry
	selfHelpFallback      string
	selfHelpReference     selfhelp.Reference
	toolSelectionInsertAt int

	// sessionMu guards activeRunner. activeRunner tracks the streamRunner
	// owning the in-flight provider stream (if any) so quit() and
	// startCompletionCmd can cancel the stream's context and release HTTP/SSE
	// + MCP resources rather than waiting for the provider goroutine to
	// finish on its own.
	sessionMu           sync.Mutex
	providerSessionOnce sync.Once
	providerSessionID   string
	activeRunner        *streamRunner

	stdinImageData []byte

	ctx context.Context

	// ctxCancel cancels ctx. Invoked by quit() so every provider HTTP request,
	// tool call, and approval/user-input select derived
	// from ctx aborts promptly when the user quits (Ctrl+C) instead of leaking
	// until process exit. Nil when *Mods is built without New (tests);
	// cancelContext is nil-safe.
	ctxCancel context.CancelFunc

	reviewer  *toolReviewer
	userInput *userInputManager
	secrets   *secrets.Store

	// observer and skipStdin support headless transports (ACP): presentation
	// events stream to the transport instead of a renderer, and stdin belongs
	// to the protocol rather than prompt input. headlessOutput suppresses the
	// raw-mode direct stdout flush so stdout stays protocol-only.
	observer       TurnObserver
	skipStdin      bool
	headlessOutput bool

	// skillCatalog contains installed skills from
	// skills.ScanDirs(cfg.ResolveSkillsDirs()) at New() time.
	skillCatalog []skills.Skill
}

func New(
	ctx context.Context,
	cfg *Config,
	db *DB,
	options ...Option,
) (*Mods, error) {
	var newOptions newOptions
	for _, option := range options {
		option(&newOptions)
	}
	started := time.Now()
	defer func() { debug.Printf("Startup: app=%s", time.Since(started)) }()
	isDark := ui.StderrIsDark()
	var gr *glamour.TermRenderer
	if !cfg.Raw {
		var err error
		gr, err = newMarkdownRenderer(cfg.WordWrap, isDark)
		if err != nil {
			return nil, fmt.Errorf("could not create glamour renderer: %w", err)
		}
	}
	vp := viewport.New()
	vp.GotoBottom()
	skillDirs := cfg.ResolveSkillsDirs()
	skillCatalog, scanErr := skills.ScanCatalogDirs(skillDirs)
	if scanErr != nil {
		debug.Printf("skills: scan %v failed: %v (proceeding without skills)", skillDirs, scanErr)
	}
	debug.Printf("Skills: loaded %d skill(s) from %v", len(skillCatalog), skillDirs)
	selfHelpReference := selfhelp.NewLazyReference(func() (selfhelp.Catalog, error) {
		reference, err := buildSelfHelpReference(newOptions.selfHelpFlags)
		if err != nil {
			return selfhelp.Catalog{}, err
		}
		return reference.Catalog(), nil
	})
	// Derive a cancellable child of ctx so quit() can abort every in-flight
	// provider HTTP request, tool call, and approval/
	// user-input select (all descend from m.ctx) when the user quits. The
	// parent ctx is untouched, so cancelling m.ctx does not affect any caller.
	requestCtx, requestCancel := context.WithCancel(ctx)
	styles := ui.MakeStylesWithTheme(cfg.Theme, isDark)
	styles.Interaction = ui.MakeInteractionStyles(cfg.Theme, isDark, ui.StaticBackgroundKnown())
	styles.Interaction.NerdGlyphs = cfg.NerdFontGlyphs
	reviewer := newSessionToolReviewer(ctx, cfg)
	reviewer.externalReview = newOptions.externalReview
	return &Mods{
		Styles:              styles,
		glam:                gr,
		rendererDark:        isDark,
		rendererWidth:       cfg.WordWrap,
		state:               startState,
		glamViewport:        vp,
		contentMutex:        &sync.Mutex{},
		showOperationStatus: IsOutputTTY() && IsErrorTTY() && !cfg.Raw && !cfg.HideToolStatus,
		db:                  db,
		Config:              cfg,
		reviewer:            reviewer,
		observer:            newOptions.turnObserver,
		skipStdin:           newOptions.skipStdin,
		headlessOutput:      newOptions.headlessOutput,
		userInput:           newUserInputManager(cfg),
		secrets:             secrets.New(),
		ctx:                 requestCtx,
		ctxCancel:           requestCancel,
		skillCatalog:        skillCatalog,
		selfHelpReference:   selfHelpReference,
	}, nil
}

func newMarkdownRenderer(wordWrap int, isDark bool) (*glamour.TermRenderer, error) {
	styleOption := glamour.WithEnvironmentConfig()
	if os.Getenv("GLAMOUR_STYLE") == "" {
		style := glamourstyles.LightStyle
		if isDark {
			style = glamourstyles.DarkStyle
		}
		styleOption = glamour.WithStandardStyle(style)
	}

	opts := []glamour.TermRendererOption{styleOption, glamour.WithWordWrap(max(0, wordWrap))}
	return glamour.NewTermRenderer(opts...)
}

func (m *Mods) Err() *modsError {
	return m.Error
}

func (m *Mods) RenderedOutput() string {
	return m.glamOutput
}

// RenderMarkdown renders standalone Markdown with the same Glamour renderer
// and word-wrap configuration used for model responses. It does not mutate
// the conversation's accumulated or rendered output.
func (m *Mods) RenderMarkdown(content string) (string, error) {
	if m.glam == nil {
		gr, err := newMarkdownRenderer(m.Config.WordWrap, m.rendererDark)
		if err != nil {
			return "", err
		}
		m.glam = gr
		m.rendererWidth = m.Config.WordWrap
	}
	return m.glam.Render(content)
}

func (m *Mods) Messages() []proto.Message {
	messages := m.messages
	if m.transcript != nil {
		messages = m.transcript.Snapshot()
	}
	if len(m.compactedPrefix) > 0 {
		messages = restoreCompactedTranscript(m.compactedPrefix, messages, m.compactedRetained)
	} else {
		messages = cloneCompletionMessages(messages)
	}
	return restoreFoldedToolMedia(messages, m.foldedToolMedia)
}

// TokenUsage returns token consumption accumulated for this interaction.
func (m *Mods) TokenUsage() proto.TokenUsage { return m.tokenUsage }

// ApprovalRules retains the session storage interface; new sessions never save grants.
func (m *Mods) ApprovalRules() []Rule {
	return nil
}

type startupSessionMsg struct{ result tea.Msg }

// Init implements tea.Model.
func (m *Mods) Init() tea.Cmd {
	// Terminal queries are only safe when the CLI has an interactive input
	// reader available to consume their replies. Otherwise those replies can
	// arrive after the program exits and be echoed by the user's shell.
	if m.Config.Raw || !m.Config.InteractiveTTYAvailable {
		m.terminalReady = true
		return m.findSessionDetails()
	}
	// Bubble Tea queries terminal modes 2026 and 2027 before running Init.
	// Prepare session data in parallel, but hold its result (including errors)
	// until the subsequently requested background-color reply arrives. Terminal replies are ordered,
	// so receiving BackgroundColorMsg also means the earlier mode replies have
	// been consumed by Bubble Tea's input loop.
	m.terminalStarted = time.Now()
	find := m.findSessionDetails()
	return tea.Batch(
		func() tea.Msg { return startupSessionMsg{result: find()} },
		tea.RequestBackgroundColor,
		tea.Tick(terminalProbeTimeout, func(time.Time) tea.Msg {
			return terminalProbeTimeoutMsg{}
		}),
	)
}

func (m *Mods) continueAfterTerminalProbe() tea.Cmd {
	if m.terminalReady {
		return nil
	}
	m.terminalReady = true
	debug.Printf("Startup: terminal=%s", time.Since(m.terminalStarted))
	pending := m.startupPending
	m.startupPending = nil
	if pending != nil {
		return msgCmd(pending)
	}
	return nil
}

// Update implements tea.Model.
func (m *Mods) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	if startup, ok := msg.(startupSessionMsg); ok {
		if !m.terminalReady {
			m.startupPending = startup.result
			return m, nil
		}
		return m, msgCmd(startup.result)
	}
	if msg, ok := msg.(tea.BackgroundColorMsg); ok {
		isDark := msg.IsDark()
		m.Styles = ui.MakeStylesWithTheme(m.Config.Theme, isDark)
		m.Styles.Interaction.NerdGlyphs = m.Config.NerdFontGlyphs
		if m.glam != nil && (m.rendererWidth != m.Config.WordWrap || (os.Getenv("GLAMOUR_STYLE") == "" && m.rendererDark != isDark)) {
			gr, err := newMarkdownRenderer(m.Config.WordWrap, isDark)
			if err != nil {
				return m, msgCmd(modsError{Err: err, ReasonText: "Could not update Markdown renderer for the terminal background."})
			}
			m.glam = gr
			m.rendererWidth = m.Config.WordWrap
		}
		m.rendererDark = isDark
		if cmd := m.continueAfterTerminalProbe(); cmd != nil {
			return m, cmd
		}
	}
	if _, ok := msg.(terminalProbeTimeoutMsg); ok {
		if cmd := m.continueAfterTerminalProbe(); cmd != nil {
			return m, cmd
		}
	}

	if handled, cmd := m.userInput.handleMsg(msg); handled {
		return m, cmd
	}

	switch msg := msg.(type) {
	case sessionDetailsMsg:
		m.Config.SessionWriteToID = msg.WriteID
		m.Config.SessionWriteToTitle = msg.Title
		m.Config.SessionReadFromID = msg.ReadID

		m.anim = NewAnim(m.Styles)
		cmds = append(cmds, m.anim.Init())
		m.state = configLoadedState
		cmds = append(cmds, m.readStdinCmd)

	case stdinImageInput:
		m.stdinImageData = msg.data
		if !m.hasPromptInput() {
			return m, m.quit
		}
		if m.Config.Dirs ||
			m.Config.ShowHelp ||
			m.Config.List ||
			m.Config.ListRoles ||
			m.Config.ListPrompts ||
			m.Config.ListSkills ||
			m.Config.Settings ||
			m.Config.ConfigSetup ||
			m.Config.ResetSettings {
			return m, m.quit
		}
		m.state = requestState
		cmds = append(cmds, m.startCompletionCmd(""))

	case retryMsg:
		// Schedule the retry via tea.Tick so the Update loop remains
		// responsive during the back-off. If the user quits before the tick
		// fires, the resulting completionInput is delivered to a stopped
		// Program and harmlessly dropped by Bubble Tea.
		return m, tea.Tick(msg.wait, func(time.Time) tea.Msg {
			return completionInput{content: msg.content}
		})

	case completionInput:
		if msg.content != "" {
			m.Input = RemoveWhitespace(msg.content)
		}
		if !m.hasPromptInput() {
			return m, m.quit
		}
		if m.Config.Dirs ||
			m.Config.ShowHelp ||
			m.Config.List ||
			m.Config.ListRoles ||
			m.Config.ListPrompts ||
			m.Config.ListSkills ||
			m.Config.Settings ||
			m.Config.ConfigSetup ||
			m.Config.ResetSettings {
			return m, m.quit
		}

		m.state = requestState
		cmds = append(cmds, m.startCompletionCmd(msg.content))
	case renderFlushMsg:
		m.renderFlushScheduled = false
		m.flushRender()
		return m, nil
	case streamEventMsg:
		if msg.runner != nil && m.isRetiredRunner(msg.runner) {
			return m, nil // A retired request cannot close or modify its successor.
		}
		switch msg.kind {
		case streamEventChunk:
			m.notifyChunk(msg.chunk)
			if msg.chunk.Activity != "" {
				m.setActiveOperation(msg.chunk.Activity)
				if len(m.debugActivities) == 0 || m.debugActivities[len(m.debugActivities)-1] != msg.chunk.Activity {
					m.debugActivities = append(m.debugActivities, msg.chunk.Activity)
				}
			}
			if msg.chunk.Thought != "" {
				m.appendThought(msg.chunk.Thought)
			}
			if msg.chunk.Content != "" {
				cmds = append(cmds, m.handleStreamChunk(msg))
				if flushCmd := m.scheduleRenderFlushCmd(); flushCmd != nil {
					cmds = append(cmds, flushCmd)
				}
			} else {
				cmds = append(cmds, msg.runner.receiveCmd())
			}
		case streamEventToolCallsStart:
			m.notifyToolCalls(msg.runner.requestedToolCalls())
			cmds = append(cmds, m.startToolCalls(msg.runner)...)
		case streamEventToolCalls:
			return m, m.handleToolCallsDone(msg)
		case streamEventCompacted:
			return m, m.handleContextCompacted(msg)
		case streamEventDone:
			m.flushRender()
			m.retries = 0
			usage := msg.runner.takeUsage()
			m.tokenUsage.Add(usage)
			if usage.Available() {
				debug.Printf("token usage: input=%d cached_input=%d output=%d reasoning_output=%d total=%d",
					usage.InputTokens, usage.CachedInputTokens, usage.OutputTokens, usage.ReasoningOutputTokens, usage.TotalTokens)
			}
			m.endTurn("complete", nil)
			m.state = doneState
			return m, m.quit
		case streamEventError:
			m.tokenUsage.Add(msg.runner.takeUsage())
			m.endModelRound("error", 0, msg.err)
			return m, msgCmd(msg.runner.errh(msg.err))
		}
	case toolOperationStatusMsg:
		if msg.done {
			m.setActiveOperation("")
			break
		}
		m.setActiveOperation(msg.content)
		if msg.ch != nil {
			cmds = append(cmds, m.pollToolOperationStatusCmd(msg.ch))
		}
	case toolReviewStartMsg:
		m.reviewer.handleStartMsg(msg)
		if !m.reviewer.isPending() {
			cmds = append(cmds, m.reviewer.pollReviewCmd())
		} else if msg.item.consent != nil {
			// A server can finish, disconnect or time out while its form is open.
			cmds = append(cmds, func() tea.Msg {
				<-msg.item.consent.Done()
				return consentExpiredMsg{resp: msg.item.resp}
			})
		}
		m.setActiveOperation("")
	case consentExpiredMsg:
		if item := m.reviewer.reviewItem; item != nil && item.resp == msg.resp {
			m.reviewer.reviewItem = nil
			m.reviewer.reviewPending = false
			cmds = append(cmds, m.reviewer.pollReviewCmd())
		}
	case reviewCancelMsg:
		m.cancelContext()
		m.reviewer.reset()
		m.TurnCanceled = true
		m.endTurn("cancelled", context.Canceled)
		m.state = doneState
		return m, m.quit
	case userInputStartMsg:
		if msg.item.ctx != nil && msg.item.ctx.Err() != nil {
			cmds = append(cmds, m.userInput.pollCmd())
			break
		}
		if focusCmd := m.userInput.handleStartMsg(msg); focusCmd != nil {
			cmds = append(cmds, focusCmd)
		}
		cmds = append(cmds, m.userInput.watchCancellation())
		m.setActiveOperation("")
	case userInputCancelMsg:
		cmds = append(cmds, m.userInput.handleCancelMsg(msg))
	case modsError:
		m.endTurn("failed", msg.Err)
		m.Error = &msg
		m.state = errorState
		return m, m.quit
	case error:
		m.endTurn("failed", msg)
		m.Error = &modsError{Err: msg, ReasonText: msg.Error()}
		m.state = errorState
		return m, m.quit
	case quitMsg:
		m.userInput.reset()
		return m, tea.Quit
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.glamViewport.SetWidth(m.width)
		m.glamViewport.SetHeight(m.height)
		m.renderDirty = true
		return m, nil
	case tea.KeyMsg:
		if handled, cmd := m.reviewer.handleKey(msg); handled {
			return m, cmd
		}
		if m.planExpanded && m.todoPanelVisible() {
			switch msg.String() {
			case "down", "pgdown":
				m.planOffset = min(len(m.todoItems)-1, m.planOffset+1)
				return m, nil
			case "up", "pgup":
				m.planOffset = max(0, m.planOffset-1)
				return m, nil
			}
		}
		switch msg.String() {
		case "ctrl+o":
			if m.hasFoldableActivity() {
				m.activityExpanded = !m.activityExpanded
				m.renderDirty = true
				m.flushRender()
			}
			return m, nil
		case "ctrl+p":
			m.planExpanded = !m.planExpanded
			m.planOffset = 0
			m.renderDirty = true
			return m, nil
		case "q", "ctrl+c":
			m.TurnCanceled = true
			m.endTurn("cancelled", context.Canceled)
			m.state = doneState
			return m, m.quit
		}
	}
	// Always forward messages to the animation so its self-rescheduling tick
	// chain survives hidden periods (pending user-input forms, approval
	// banners). If a tick message were dropped while the footer
	// is taken over by one of those surfaces, the chain would break and the
	// spinner would render a frozen frame forever once it becomes visible
	// again. Rendering stays gated by spinnerVisible in footerView; only the
	// tick chain is kept alive unconditionally.
	if m.anim != nil {
		var cmd tea.Cmd
		m.anim, cmd = m.anim.Update(msg)
		cmds = append(cmds, cmd)
	}
	if m.viewportNeeded() {
		// Only respond to keypresses when the viewport (i.e. the content) is
		// taller than the window.
		var cmd tea.Cmd
		m.glamViewport, cmd = m.glamViewport.Update(msg)
		cmds = append(cmds, cmd)
	}
	return m, tea.Batch(cmds...)
}

func msgCmd(msg tea.Msg) tea.Cmd {
	return func() tea.Msg {
		return msg
	}
}

func (m *Mods) addCancel(cancel context.CancelFunc) {
	m.cancelMu.Lock()
	defer m.cancelMu.Unlock()
	m.cancelRequest = append(m.cancelRequest, cancel)
}

// cancelContext cancels the request context (m.ctx), aborting every in-flight
// provider HTTP request, tool call, and approval/user-
// input select derived from it. Nil-safe so tests that build *Mods directly
// (without New) can still call quit().
func (m *Mods) cancelContext() {
	if m.ctxCancel != nil {
		m.ctxCancel()
	}
}

// setActiveRunner registers the runner that owns the current in-flight stream
// so quit() and the next startCompletion can cancel + release it.
// Replaces any previously registered runner without closing it; callers that
// need to swap should call closeActiveRunner() first.
func (m *Mods) setActiveRunner(r *streamRunner) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	m.activeRunner = r
}

// takeActiveRunner atomically clears m.activeRunner and returns the previous
// value (possibly nil). Use it before close()ing to avoid double-close races
// with the natural stream completion path.
func (m *Mods) takeActiveRunner() *streamRunner {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	r := m.activeRunner
	m.activeRunner = nil
	return r
}

// closeActiveRunner takes ownership of the current active runner (if any) and
// closes it. streamRunner.close() is idempotent so it is safe to call this
// even when the natural completion path may close the runner concurrently.
func (m *Mods) closeActiveRunner() {
	if r := m.takeActiveRunner(); r != nil {
		r.close()
	}
}

func (m *Mods) quit() tea.Msg {
	// Cancel the request context first so every in-flight provider HTTP
	// request, tool call, and approval/user-input
	// select derived from m.ctx aborts immediately. This closes the window
	// before setActiveRunner registers the stream runner, where
	// closeActiveRunner and the cancelRequest slice are both still empty and
	// would otherwise let an already-spawned completion goroutine continue
	// making HTTP requests against a context that never cancels.
	m.cancelContext()
	// Tear down the in-flight stream (cancels its context, releases HTTP
	// body + MCP resources) before draining the cancel slice for any tool
	// calls. close() is idempotent so racing with receiveCmd's error path
	// is harmless.
	m.closeActiveRunner()
	if m.secrets != nil {
		m.secrets.Clear()
	}
	m.cancelMu.Lock()
	cancels := m.cancelRequest
	m.cancelRequest = nil
	m.cancelMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	// Model state is not touched here: Cmds run on their own goroutines
	// concurrently with Update/View. userInput.reset() happens in Update when
	// quitMsg arrives so it can never race renderFormBody mid-render.
	return quitMsg{}
}

func (m *Mods) handleStreamChunk(msg streamEventMsg) tea.Cmd {
	content := msg.chunk.Content
	// Trim leading whitespace from the very first answer chunk so a newline left
	// over after a stripped </think> block does not render as a blank line above
	// the answer.
	if !m.responseOutputStarted && m.Output == "" {
		content = strings.TrimLeft(content, "\r\n")
	}
	if m.responseBoundaryPending {
		content = strings.TrimLeft(content, "\r\n")
		if content != "" {
			m.appendResponseBoundary()
			m.responseBoundaryPending = false
		}
	}
	if content == "" {
		return msg.runner.receiveCmd()
	}
	m.responseOutputStarted = true
	m.setActiveOperation("")
	if m.thinkActive && !m.thoughtFlushed {
		m.flushThought()
	} else if !m.thinkActive && !m.thoughtFlushed && strings.TrimSpace(m.Thought) != "" {
		m.thoughtFlushed = true
	}
	m.appendToOutput(content)
	// Use responseState while streaming so accumulated output remains visible
	// across text→tool→text rounds.
	m.state = responseState
	return msg.runner.receiveCmd()
}

func (m *Mods) startToolCalls(runner *streamRunner) []tea.Cmd {
	m.endModelRound("response received", 0, nil)
	// The model may reason and then immediately call a tool without emitting any
	// answer text; flush the thought so it is still shown.
	if m.thinkActive && !m.thoughtFlushed {
		m.flushThought()
	} else if !m.thinkActive && !m.thoughtFlushed && strings.TrimSpace(m.Thought) != "" {
		m.thoughtFlushed = true
	}
	ch := make(chan toolOperationStatusMsg, 8)
	m.setToolOperationChannel(ch)
	m.setActiveOperation("Running tools")
	m.state = responseState
	cmds := []tea.Cmd{m.pollToolOperationStatusCmd(ch), m.callToolsCmd(runner, ch)}
	cmds = append(cmds[:1], append([]tea.Cmd{m.reviewer.startSession(), m.userInput.startSession()}, cmds[1:]...)...)
	return cmds
}

// shellExitCoder is satisfied by errors that merely carry a non-zero process
// exit code (e.g. tools.ShellExitError). A non-zero shell exit is a normal
// command outcome (no match, file not found, etc.), not a tool-execution
// failure.
type shellExitCoder interface{ ExitCode() int }

func (m *Mods) handleToolCallsDone(msg streamEventMsg) tea.Cmd {
	m.setActiveOperation("")
	m.reviewer.reset()
	m.userInput.reset()
	completionStatus := ""
	var outputCmds []tea.Cmd
	for _, call := range msg.results {
		m.notifyToolResult(call)
		if call.Name == toolregistry.TodoWriteToolName && call.Err == nil {
			if items := ui.TodoItemsFromArgs(call.Arguments); len(items) > 0 {
				m.todoItems = items
			}
		}
		if !errors.Is(call.Err, errReviewUnavailable) {
			outputCmds = append(outputCmds, m.toolResultOutputCmd(call.Name, call.Arguments, call.Err, call.Output))
			if status := m.activityStatusWithOutput(call.Name, call.Arguments, call.Err, m.width, call.Output); status != "" {
				completionStatus = status
			}
		}
		if call.Err != nil {
			if errors.Is(call.Err, errReviewUnavailable) {
				msg.runner.close()
				m.currentToolRegistry = nil
				return tea.Sequence(append(outputCmds, msgCmd(modsError{
					Err:        call.Err,
					ReasonText: "Tool execution requires review.",
				}))...)
			}
			continue
		}
	}
	if len(msg.results) == 0 {
		warning := msg.runner.cleanup.ImageSearchWarning()
		msg.runner.close()
		m.messages = msg.runner.messages()
		if warning != "" {
			note := "\n\n[mods] " + warning + "\n"
			if m.Config.Format == "json" {
				fmt.Fprint(os.Stderr, note)
			} else {
				m.appendToOutput(note)
			}
			m.messages = append(m.messages, proto.Message{Role: proto.RoleAssistant, Content: note})
			if m.transcript != nil {
				m.transcript.Replace(m.messages)
			}
		}
		// The next generation round renders the spinner animation on its
		// own; mirroring a status line here would produce a duplicate row
		// while waiting for the model to respond.
		m.setActiveOperation("")
		return tea.Sequence(append(outputCmds, msgCmd(msg.runner.doneMsg()))...)
	}
	m.setActiveOperation(completionStatus)
	m.recordToolRoundDone(len(msg.results))
	// Reset per-round reasoning buffers so thinking emitted in subsequent
	// model rounds is captured and rendered instead of being suppressed by the
	// first round's thoughtFlushed flag.
	m.resetRoundThought()
	m.startModelRound()
	m.responseBoundaryPending = true
	m.saveCompletionCheckpoint(msg.runner.messages())
	// Completed tool batches must survive cancellation before the next reply.
	m.messages = m.transcript.Snapshot()
	next := m.compactToolLoopCmd(msg.runner)
	if next == nil {
		next = msg.runner.receiveCmd()
	}
	return tea.Sequence(append(outputCmds, next)...)
}

// A late event from a closed stream must not affect its replacement.
func (m *Mods) isRetiredRunner(r *streamRunner) bool {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.activeRunner != nil && m.activeRunner != r
}

func (m *Mods) hasPromptInput() bool {
	if m == nil {
		return false
	}
	if m.Input != "" || len(m.stdinImageData) > 0 {
		return true
	}
	if m.Config == nil {
		return false
	}
	return m.Config.Prefix != "" ||
		len(m.Config.Media) > 0 ||
		len(m.Config.Images) > 0 ||
		m.Config.ClipboardImage ||
		len(m.Config.Audio) > 0 ||
		len(m.Config.Video) > 0
}

// HasMediaInput reports whether the invocation carries any image, audio, or
// video attachment from CLI flags, stdin, clipboard, or turn input.
func (m *Mods) HasMediaInput() bool {
	if m == nil {
		return false
	}
	if len(m.stdinImageData) > 0 {
		return true
	}
	if m.Config == nil {
		return false
	}
	return len(m.Config.Media) > 0 ||
		len(m.Config.Images) > 0 ||
		m.Config.ClipboardImage ||
		len(m.Config.Audio) > 0 ||
		len(m.Config.Video) > 0
}

func (m *Mods) appendThought(delta string) {
	if m.thoughtBuilder.Len() == 0 && m.Thought != "" {
		m.thoughtBuilder.WriteString(m.Thought)
	}
	m.thoughtBuilder.WriteString(delta)
	m.Thought = m.thoughtBuilder.String()
}

func (m *Mods) resetRoundThought() {
	m.thoughtBuilder.Reset()
	m.Thought = ""
	m.thoughtFlushed = false
}
