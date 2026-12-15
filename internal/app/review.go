package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/panjie/mods/internal/pathutil"
	toolregistry "github.com/panjie/mods/internal/tools"
	"github.com/panjie/mods/internal/ui"
)

var errReviewUnavailable = errors.New("tool execution requires review but interactive approval is unavailable")

// ReviewRequest is the presentation payload an external approval transport
// (such as ACP) receives. It carries the same redacted rows the terminal
// review banner shows; authorization semantics stay in requestApproval.
type ReviewRequest struct {
	// ID is the provider tool-call ID, when known.
	ID       string
	Tool     string
	Args     []byte
	Headline string
	Summary  string
	Rows     []ui.InteractionRow
	Choices  []string // MCP forms only, answered with ReviewChoice or ReviewDeny
}

// ReviewDecision is the external transport's answer to a ReviewRequest.
type ReviewDecision int

const (
	// ReviewDeny rejects this call only.
	ReviewDeny ReviewDecision = iota
	// ReviewApprove allows this call once.
	ReviewApprove
	// ReviewFullControl approves this call and switches the invocation to
	// in-memory full control (the F choice), never persisting a rule.
	ReviewFullControl
)

// ExternalReviewFunc replaces the terminal review prompt. It runs on the
// tool-caller goroutine and must honor ctx cancellation. Returning an error
// cancels the call without a denial reaching the model.
type ExternalReviewFunc func(ctx context.Context, req ReviewRequest) (ReviewDecision, error)

// WithExternalReview routes interactive approval through an external transport
// instead of the terminal. The approval gate itself is unchanged.
func WithExternalReview(fn ExternalReviewFunc) Option {
	return func(options *newOptions) {
		options.externalReview = fn
	}
}

// WithReviewFullControl shares a specific in-memory full-control flag across
// turns. ACP sessions use it so the F choice persists per session without ever
// touching session storage.
func WithReviewFullControl(ctx context.Context, flag *atomic.Bool) context.Context {
	return context.WithValue(ctx, reviewSessionKey{}, flag)
}

type reviewOptionAction int

const (
	reviewOptionApprove reviewOptionAction = iota
	reviewOptionDeny
	reviewOptionCancel
	reviewOptionFullControl
	reviewOptionChoice
)

type reviewOption struct {
	key    string
	label  string
	action reviewOptionAction
}

// toolReviewer manages interactive approval of tool executions (file writes,
// shell commands, etc.) before they run. It owns the review channel, approval
// state, and safety heuristics, isolating this concern from the main Mods model.
//
// Concurrency model:
//
//   - reviewChan is accessed from three goroutines: Update (startSession /
//     reset replace it), pollReviewCmd's tea.Cmd goroutine (reads), and the
//     tool-caller goroutine via requestApproval (writes). The mu mutex
//     guards the field load/store. Channel ops themselves are safe; callers
//     snapshot the channel pointer under the lock and then send/receive on
//     the snapshot so a concurrent reset does not race the receive.
//
//   - reviewMode and scope are immutable after construction. Full control
//     uses an atomic flag shared across chat turns.
//
//   - reviewPending, reviewItem, and selected are only
//     touched from the Update goroutine (handleStartMsg, handleKey, reset,
//     isPending, renderBanner) plus the View pass that Bubble Tea runs
//     synchronously after each Update.
type toolReviewer struct {
	mu                         sync.Mutex
	fullControl                atomic.Bool
	sharedFullControl          *atomic.Bool
	reviewChan                 chan toolReviewItem
	reviewSessionDone          chan struct{}
	reviewMode                 ReviewMode
	reviewPending              bool
	cancelRequested            bool
	reviewItem                 *toolReviewItem
	scope                      Scope
	selected                   int
	reviewPage                 int
	reviewSeen                 int
	reviewPages                int
	reviewLayout               string
	raw                        bool
	reviewAvailabilityKnown    bool
	interactiveReviewAvailable bool
	externalReview             ExternalReviewFunc
}

func newToolReviewer(cfg *Config) *toolReviewer {
	cwd := cfg.ResolveWorkingDir()
	return &toolReviewer{
		reviewMode:                 cfg.ReviewMode,
		scope:                      WorkingDirScope(cwd.Canonical),
		raw:                        cfg.Raw,
		reviewAvailabilityKnown:    true,
		interactiveReviewAvailable: !cfg.Raw && cfg.InteractiveTTYAvailable,
	}
}

// WithReviewSession shares an in-memory full-control choice across chat turns.
// Each invocation gets a fresh scope; nothing is written to session storage.
func WithReviewSession(ctx context.Context) context.Context {
	return context.WithValue(ctx, reviewSessionKey{}, &atomic.Bool{})
}

type reviewSessionKey struct{}

func newSessionToolReviewer(ctx context.Context, cfg *Config) *toolReviewer {
	r := newToolReviewer(cfg)
	r.sharedFullControl, _ = ctx.Value(reviewSessionKey{}).(*atomic.Bool)
	return r
}

func (r *toolReviewer) fullControlState() *atomic.Bool {
	if r.sharedFullControl != nil {
		return r.sharedFullControl
	}
	return &r.fullControl
}

func (r *toolReviewer) effectiveReviewMode() ReviewMode {
	if r.fullControlState().Load() {
		return ReviewNever
	}
	return r.reviewMode
}

func (r *toolReviewer) canReviewInteractively() bool {
	if r.externalReview != nil {
		return true
	}
	if r.raw {
		return false
	}
	if r.reviewAvailabilityKnown {
		return r.interactiveReviewAvailable
	}
	return IsInputTTY()
}

func (r *toolReviewer) reviewBypassSource(intent AccessIntent, safeDirSet []string) string {
	mode := ApprovalReviewMode(r.effectiveReviewMode())
	if ClassifyAccess(intent, r.scope, safeDirSet, mode) != DecisionAsk {
		return "auto"
	}
	return ""
}

func (r *toolReviewer) isPending() bool {
	return r.reviewPending && r.reviewItem != nil && r.reviewItem.resp != nil
}

// snapshotSession returns the current review channel and its lifetime signal
// atomically. The request channel itself is never closed: senders may already
// hold a snapshot when Update ends the session, so closing it would create a
// send-on-closed-channel race. Closing done wakes both senders and receivers.
func (r *toolReviewer) snapshotSession() (chan toolReviewItem, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reviewChan, r.reviewSessionDone
}

func (r *toolReviewer) stopSessionLocked() {
	if r.reviewSessionDone != nil {
		close(r.reviewSessionDone)
	}
	r.reviewChan = nil
	r.reviewSessionDone = nil
}

func (r *toolReviewer) pollReviewCmd() tea.Cmd {
	ch, done := r.snapshotSession()
	return func() tea.Msg {
		if ch == nil {
			return nil
		}
		select {
		case item := <-ch:
			return toolReviewStartMsg{item: item}
		case <-done:
			return nil
		}
	}
}

func (r *toolReviewer) startSession() tea.Cmd {
	r.mu.Lock()
	r.stopSessionLocked()
	r.reviewChan = make(chan toolReviewItem, 4)
	r.reviewSessionDone = make(chan struct{})
	ch := r.reviewChan
	done := r.reviewSessionDone
	r.mu.Unlock()
	return func() tea.Msg {
		select {
		case item := <-ch:
			return toolReviewStartMsg{item: item}
		case <-done:
			return nil
		}
	}
}

func (r *toolReviewer) handleStartMsg(msg toolReviewStartMsg) {
	if msg.item.consent != nil && msg.item.consent.Err() != nil {
		return
	}
	if msg.item.consent == nil && r.fullControlState().Load() {
		msg.item.resp <- reviewResponse{action: reviewActionApprove}
		return
	}
	r.reviewPending = true
	r.cancelRequested = false
	item := msg.item
	r.reviewItem = &item
	r.selected = 0
	r.reviewPage, r.reviewSeen, r.reviewPages = 0, -1, 0
	r.reviewLayout = ""
}

func (r *toolReviewer) reset() {
	r.mu.Lock()
	r.stopSessionLocked()
	r.mu.Unlock()
	r.reviewPending = false
	r.cancelRequested = false
	r.reviewItem = nil
	r.selected = 0
}

// handleKey processes a key press during review. Returns (handled, cmd).
// When review is not pending, returns (false, nil) so the caller can handle
// the key normally.
func (r *toolReviewer) handleKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if !r.isPending() {
		return false, nil
	}
	if r.cancelRequested {
		return true, nil
	}
	options := r.reviewOptions()
	r.normalizeReviewSelection(options)
	if item := r.reviewItem; item.consent != nil {
		switch msg.String() {
		case "y", "Y", "f", "F":
			return true, nil
		case "1", "2", "3", "4", "5", "6", "7", "8":
			choice := int(msg.String()[0] - '0')
			if choice <= item.choices {
				r.selected = choice
			}
			return true, nil
		}
	}
	switch msg.String() {
	case "pgdown", "down":
		if r.reviewPage+1 < r.reviewPages {
			r.reviewPage++
		}
		return true, nil
	case "pgup", "up":
		if r.reviewPage > 0 {
			r.reviewPage--
		}
		return true, nil
	case "y", "Y":
		if !r.canApprovePages() {
			return true, nil
		}
		r.reviewItem.resp <- reviewResponse{action: reviewActionApprove}
		r.reviewPending = false
		r.reviewItem = nil
		return true, r.pollReviewCmd()
	case "n", "N":
		r.reviewItem.resp <- reviewResponse{}
		r.reviewPending = false
		r.reviewItem = nil
		return true, r.pollReviewCmd()
	case "f", "F":
		if !r.canApprovePages() {
			return true, nil
		}
		r.fullControlState().Store(true)
		r.reviewItem.resp <- reviewResponse{action: reviewActionApprove}
		r.reviewPending = false
		r.reviewItem = nil
		return true, r.pollReviewCmd()
	case "ctrl+c", "esc":
		r.cancelRequested = true
		return true, msgCmd(reviewCancelMsg{})
	case "left":
		r.moveReviewSelection(options, -1)
		return true, nil
	case "right":
		r.moveReviewSelection(options, 1)
		return true, nil
	case "enter":
		if (options[r.selected].action == reviewOptionApprove || options[r.selected].action == reviewOptionFullControl) && !r.canApprovePages() {
			return true, nil
		}
		switch options[r.selected].action {
		case reviewOptionChoice:
			r.reviewItem.resp <- reviewResponse{choice: r.selected}
		case reviewOptionApprove:
			r.reviewItem.resp <- reviewResponse{action: reviewActionApprove}
		case reviewOptionDeny:
			r.reviewItem.resp <- reviewResponse{}
		case reviewOptionFullControl:
			r.fullControlState().Store(true)
			r.reviewItem.resp <- reviewResponse{action: reviewActionApprove}
		case reviewOptionCancel:
			r.cancelRequested = true
			return true, msgCmd(reviewCancelMsg{})
		}
		r.reviewPending = false
		r.reviewItem = nil
		return true, r.pollReviewCmd()
	}
	return true, nil
}

func (r *toolReviewer) reviewOptions() []reviewOption {
	if item := r.reviewItem; item != nil && item.consent != nil {
		options := []reviewOption{{key: "N", label: "Decline", action: reviewOptionDeny}}
		for i := 1; i <= item.choices; i++ {
			options = append(options, reviewOption{key: fmt.Sprint(i), label: "Option", action: reviewOptionChoice})
		}
		return append(options, reviewOption{key: "Ctrl+C", label: "Cancel task", action: reviewOptionCancel})
	}
	options := []reviewOption{
		{key: "Y", label: "Allow once", action: reviewOptionApprove},
		{key: "N", label: "Deny", action: reviewOptionDeny},
		{key: "F", label: "Full control (this session)", action: reviewOptionFullControl},
	}
	return append(options, reviewOption{key: "Ctrl+C", label: "Cancel task", action: reviewOptionCancel})
}

func (r *toolReviewer) reviewOptionEnabled(option reviewOption) bool {
	return option.action != reviewOptionApprove && option.action != reviewOptionFullControl || r.canApprovePages()
}

func (r *toolReviewer) normalizeReviewSelection(options []reviewOption) {
	if r.selected < 0 || r.selected >= len(options) {
		r.selected = 0
	}
	if !r.reviewOptionEnabled(options[r.selected]) {
		r.moveReviewSelection(options, 1)
	}
}

func (r *toolReviewer) moveReviewSelection(options []reviewOption, direction int) {
	for range len(options) {
		r.selected = (r.selected + direction + len(options)) % len(options)
		if r.reviewOptionEnabled(options[r.selected]) {
			return
		}
	}
}

func (r *toolReviewer) reviewActions() []interactionAction {
	options := r.reviewOptions()
	r.normalizeReviewSelection(options)
	var actions []interactionAction
	for i, option := range options {
		if r.reviewOptionEnabled(option) {
			actions = append(actions, interactionAction{Key: option.key, Label: option.label, Selected: i == r.selected})
		}
	}
	return actions
}

// buildAccessIntent describes native and MCP tools. Command declarations use a separate gate.
func buildAccessIntent(name string, data []byte, registry *toolregistry.Registry) AccessIntent {
	if registry != nil {
		if ext, ok := registry.IntentExtractor(name); ok {
			return ext(data)
		}
		if registry.ReadOnly(name) {
			return AccessIntent{Class: AccessRead}
		}
	}
	return AccessIntent{Class: AccessWrite}
}

// normalizeAffectedDirs reduces file paths to their parent directories and
// drops entries already covered by a broader directory, so the review
// summary only mentions directories. The
// external-path extractor occasionally reports a file path
// alongside (or instead of) its containing directory; without this, the
// summary would advertise a file name as if it were a dir.
func normalizeAffectedDirs(dirs []string) []string {
	return normalizeAffectedDirsForWorkingDir(dirs, "")
}

func normalizeAffectedDirsForWorkingDir(dirs []string, cwd string) []string {
	return pathutil.NormalizeDirs(dirs, pathutil.DefaultOptions(cwd, pathutil.FlavorPOSIX))
}

func normalizeAccessIntentDirs(intent AccessIntent, cwd string) AccessIntent {
	normalize := func(dirs []string) []string { return normalizeAffectedDirsForWorkingDir(dirs, cwd) }
	if intent.ReadDirs != nil || intent.WriteDirs != nil {
		if intent.ReadDirs != nil {
			intent.ReadDirs = normalize(intent.ReadDirs)
			if intent.ReadDirs == nil {
				intent.ReadDirs = []string{}
			}
		}
		if intent.WriteDirs != nil {
			intent.WriteDirs = normalize(intent.WriteDirs)
			if intent.WriteDirs == nil {
				intent.WriteDirs = []string{}
			}
		}
	} else if len(intent.Dirs) > 0 {
		intent.Dirs = normalize(intent.Dirs)
	}
	intent.RemoteOrigins = NormalizeRemoteOrigins(intent.RemoteOrigins)
	intent.ReadOrigins = NormalizeRemoteOrigins(intent.ReadOrigins)
	intent.WriteOrigins = NormalizeRemoteOrigins(intent.WriteOrigins)
	return intent
}

// reviewerDeps carries the dependencies requestApproval needs from its
// caller. Keeping them in a struct (instead of reaching into *Mods)
// lets the reviewer stay physically independent of the main model: it
// can be constructed, tested, and reasoned about without a live Mods.
//
// Command effects are supplied by the model and never independently classified.
type reviewerDeps struct {
	ctx           context.Context
	callID        string
	commandEffect toolregistry.CommandEffect
	accessIntent  AccessIntent
	safeDirs      []string
	redact        func(string) string
	executionRows []interactionRow
	onDecision    func(approvalTrace)
}

type approvalTrace struct {
	Source   string
	Detail   string
	Duration time.Duration
}

func (r *toolReviewer) requestApproval(deps reviewerDeps, name string, data []byte) (returnErr error) {
	started := time.Now()
	trace := approvalTrace{Source: "not reached"}
	defer func() {
		// Cancellation wins even if the session-closed channel or a response
		// becomes ready at the same time. It is not a denial to send to the model.
		if err := deps.ctx.Err(); err != nil {
			returnErr = err
			trace.Source = "cancelled"
		}
		trace.Duration = time.Since(started)
		if deps.commandEffect != "" {
			trace.Detail = "model declared " + string(deps.commandEffect) + "; " + trace.Detail
		}
		if deps.onDecision != nil {
			deps.onDecision(trace)
		}
	}()
	safeDirSet := deps.safeDirs
	if len(safeDirSet) == 0 {
		safeDirSet = safeDirs()
	}
	intent := deps.accessIntent
	if deps.commandEffect != "" {
		switch deps.commandEffect {
		case toolregistry.CommandReadOnly, toolregistry.CommandMayWrite:
		default:
			return fmt.Errorf("invalid command effect %q", deps.commandEffect)
		}
		if r.effectiveReviewMode() == ReviewNever {
			trace.Source = "review disabled"
			return nil
		}
		if deps.commandEffect == toolregistry.CommandReadOnly {
			trace.Source = "model declaration"
			trace.Detail = "allowed"
			return nil
		}
	} else if source := r.reviewBypassSource(intent, safeDirSet); source != "" {
		trace.Source = source
		trace.Detail = accessIntentSummary(intent)
		return nil
	}
	if !r.canReviewInteractively() {
		trace.Source = "unavailable"
		trace.Detail = "no interactive approval channel"
		return fmt.Errorf(
			"%w: %s requires approval, but no interactive approval channel is available; run interactively or use --review-mode never if non-interactive execution is intentional",
			errReviewUnavailable,
			name,
		)
	}
	respCh := make(chan reviewResponse, 1)
	presentation := formatReviewPresentationWithIntent(name, data, r.scope, intent)
	// Redact before quoting/numbering: those transformations can otherwise
	// split a multi-line secret or turn its characters into escape sequences.
	if deps.redact != nil {
		for i := range presentation.rows {
			switch presentation.rows[i].Label {
			case "Command":
				if name == "shell_run" || name == "powershell_run" {
					presentation.rows[i].Value = numberedReviewSource(redactRemoteURLsForDisplay(deps.redact(ExtractShellCommand(data))))
				}
				var args struct {
					Program string   `json:"program"`
					Args    []string `json:"args"`
				}
				if name == "process_run" && json.Unmarshal(data, &args) == nil {
					argv := append([]string{args.Program}, args.Args...)
					for j := range argv {
						argv[j] = deps.redact(argv[j])
					}
					presentation.rows[i].Value = quotedReviewArgv(argv)
				}
			}
		}
	}
	if len(deps.executionRows) > 0 {
		rows := presentation.rows[:0]
		for _, row := range presentation.rows {
			if row.Label != "Working dir" {
				rows = append(rows, row)
			}
		}
		presentation.rows = append(rows, deps.executionRows...)
	}
	for i := range presentation.rows {
		if deps.redact != nil {
			presentation.rows[i].Value = deps.redact(presentation.rows[i].Value)
		}
		presentation.rows[i].Value = redactRemoteURLsForDisplay(presentation.rows[i].Value)
	}
	item := toolReviewItem{
		name:         name,
		args:         data,
		summary:      formatReviewSummaryWithIntent(name, data, r.scope, intent),
		presentation: presentation,
		resp:         respCh,
	}
	if r.externalReview != nil {
		return r.requestExternalApproval(deps, item, &trace)
	}
	ch, done := r.snapshotSession()
	if ch == nil {
		trace.Source = "unavailable"
		trace.Detail = "review session ended"
		return fmt.Errorf("%w: %s", errReviewUnavailable, name)
	}
	select {
	case ch <- item:
		trace.Source = "user"
		trace.Detail = "waiting"
	case <-done:
		trace.Source = "unavailable"
		trace.Detail = "review session ended"
		return fmt.Errorf("%w: %s", errReviewUnavailable, name)
	case <-deps.ctx.Done():
		trace.Source = "cancelled"
		trace.Detail = "before prompt"
		return deps.ctx.Err()
	}
	select {
	case response := <-respCh:
		switch response.action {
		case reviewActionApprove:
			trace.Detail = "approved"
			return nil
		default:
			trace.Detail = "denied"
			return fmt.Errorf("execution denied by user for: %s", name)
		}
	case <-done:
		trace.Source = "unavailable"
		trace.Detail = "review session ended"
		return fmt.Errorf("%w: %s", errReviewUnavailable, name)
	case <-deps.ctx.Done():
		trace.Source = "cancelled"
		trace.Detail = "while waiting for user"
		return deps.ctx.Err()
	}
}

// requestExternalApproval hands the redacted review payload to an external
// transport (ACP). Denial and cancellation semantics match the terminal path;
// the deferred trace in requestApproval still lets cancellation win.
func (r *toolReviewer) requestExternalApproval(deps reviewerDeps, item toolReviewItem, trace *approvalTrace) error {
	req := ReviewRequest{
		ID:       deps.callID,
		Tool:     item.name,
		Args:     item.args,
		Headline: item.presentation.headline,
		Summary:  item.summary,
		Rows:     item.presentation.rows,
	}
	decision, err := r.externalReview(deps.ctx, req)
	if err != nil {
		trace.Source = "external"
		trace.Detail = "cancelled"
		return err
	}
	trace.Source = "external"
	switch decision {
	case ReviewApprove:
		trace.Detail = "approved"
		return nil
	case ReviewFullControl:
		r.fullControlState().Store(true)
		trace.Detail = "approved (full control)"
		return nil
	default:
		trace.Detail = "denied"
		return fmt.Errorf("execution denied by user for: %s", item.name)
	}
}

func accessIntentSummary(intent AccessIntent) string {
	groups := intent.Groups()
	parts := make([]string, 0, len(groups))
	for _, group := range groups {
		part := string(group.Class)
		if len(group.Dirs) > 0 {
			part += " · " + strings.Join(group.Dirs, ", ")
		}
		if len(group.Origins) > 0 {
			part += " · " + strings.Join(group.Origins, ", ")
		}
		parts = append(parts, part)
	}
	if len(intent.ProviderWriteTargets) > 0 {
		parts = append(parts, "provider write · "+strings.Join(intent.ProviderWriteTargets, ", "))
	}
	return strings.Join(parts, " · ")
}

func (r *toolReviewer) renderBanner(width int, styles ui.InteractionStyles, heights ...int) string {
	if width <= 0 {
		width = 80
	}
	if r.reviewItem.presentation.paged || pagedReviewTool(r.reviewItem.name) {
		height := 28
		if len(heights) > 0 {
			height = heights[0]
		}
		return r.renderPagedReview(width, height, styles)
	}
	actions := r.reviewActions()
	presentation := r.reviewItem.presentation
	if presentation.headline == "" && r.reviewItem.summary != "" {
		presentation = reviewPresentation{
			tone: interactionToneWarning, toneText: "Warning", headline: r.reviewItem.summary,
		}
	}
	rows := reviewOrderedRows(presentation.rows)
	return renderInteractionPanel(styles, width, interactionPanel{
		Title:    "Review",
		Tone:     presentation.tone,
		ToneText: presentation.toneText,
		Headline: presentation.headline,
		Rows:     rows,
		Actions:  actions,
	})
}
