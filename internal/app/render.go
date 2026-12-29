package app

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	toolregistry "github.com/panjie/mods/internal/tools"
	"github.com/panjie/mods/internal/ui"
)

const tabWidth = 4

type outputRenderer struct {
	planOffset           int
	activityBlocks       map[string][]activityRecord
	activityExpanded     bool
	thoughtPanels        map[string]thoughtPanel
	planExpanded         bool
	Output               string
	glamOutput           string
	displayOutput        string
	outputBuilder        strings.Builder
	displayOutputBuilder strings.Builder
	displayBlocks        map[string]string
	toolResultBlocks     map[string]bool // markers owned by compact tool-result runs (mergeable)
	displayBlockSeq      int
	glamHeight           int
	renderDirty          bool
	renderFlushScheduled bool
	lastRenderFlush      time.Time
	renderedUserInput    *ui.CursorView
	// Incremental Glamour cache for long streamed responses (>4 KiB): caches
	// pre-block-replacement rendered output for completed prefix blocks so
	// streaming frames only re-render the active tail.
	renderCachePrefix   string
	renderCacheRendered string
	renderCacheWidth    int
	renderCacheDark     bool
	renderCacheGlam     any
}

func (m *Mods) invalidateRenderCache() {
	m.renderCachePrefix = ""
	m.renderCacheRendered = ""
	m.renderCacheGlam = nil
}

func (m *Mods) viewportNeeded() bool {
	if m.todoPanelVisible() {
		return m.glamViewport.TotalLineCount() > m.glamViewport.Height()
	}
	return m.glamHeight > m.height
}

func (m *Mods) nerdGlyphs() bool {
	return (m.Config != nil && m.Config.NerdFontGlyphs) || m.Styles.Interaction.NerdGlyphs
}

func (m *Mods) interactionStyles() ui.InteractionStyles {
	s := m.Styles.Interaction
	if m.nerdGlyphs() {
		s.NerdGlyphs = true
	}
	return s
}

func (m *Mods) stylesWithNerd() Styles {
	s := m.Styles
	s.Interaction = m.interactionStyles()
	return s
}

// View implements tea.Model.
func (m *Mods) View() tea.View {
	var panel ui.CursorView
	if m.userInput.isPending() {
		panel = m.userInput.renderView(m.width, m.interactionStyles(), m.userInputMaxHeight())
		m.renderedUserInput = &panel
		defer func() { m.renderedUserInput = nil }()
	}
	content := m.viewContent()
	view := tea.NewView(content)
	if panel.Cursor != nil {
		cursor := *panel.Cursor
		contentHeight := lipgloss.Height(content)
		cursor.Y += max(0, contentHeight-lipgloss.Height(panel.Content))
		// When the view is taller than the terminal, the renderer keeps only
		// the last height lines. Translate the cursor into visible rows so the
		// terminal does not clamp it onto the bottom line.
		if m.height > 0 {
			if dropped := contentHeight - m.height; dropped > 0 {
				cursor.Y = max(0, cursor.Y-dropped)
			}
		}
		view.Cursor = &cursor
	}
	return view
}

func (m *Mods) userInputMaxHeight() int {
	if m.height <= 0 {
		return 0
	}
	return max(8, m.height-2)
}

func (m *Mods) viewContent() string {
	if m.headlessOutput {
		// The transport owns stdout; presentation goes through the observer.
		return ""
	}
	//nolint:exhaustive
	switch m.state {
	case errorState:
		return ""
	case requestState:
		if !debug.Enabled() {
			content := ""
			if !m.Config.Raw && IsOutputTTY() && len(m.activityBlocks) > 0 {
				m.flushRender()
				if m.viewportNeeded() {
					content = m.glamViewport.View()
				} else {
					content = m.glamOutput
				}
			}
			if m.todoPanelVisible() {
				return m.renderTodoLayout(content)
			}
			return m.renderWithOperation(content)
		}
	case responseState:
		m.flushRender()
		if !m.Config.Raw && !IsOutputTTY() && m.reviewer.isPending() && m.reviewer.canReviewInteractively() {
			m.flushBufferedContent()
			return m.renderWithOperation("")
		}
		if !m.Config.Raw && IsOutputTTY() {
			if m.todoPanelVisible() {
				return m.renderTodoLayout(m.glamOutput)
			}
			if m.viewportNeeded() {
				return m.renderWithOperation(m.glamViewport.View())
			}
			// We don't need the viewport yet.
			return m.renderWithOperation(m.glamOutput)
		}

		if IsOutputTTY() && !m.Config.Raw {
			return m.renderWithOperation(m.Output)
		}

		m.flushBufferedContent()
	case doneState:
		m.flushBufferedContent()
		if !IsOutputTTY() {
			fmt.Printf("\n")
		}
		return ""
	}
	return ""
}

func (m *Mods) flushBufferedContent() {
	m.contentMutex.Lock()
	defer m.contentMutex.Unlock()
	for _, c := range m.content {
		fmt.Print(c)
	}
	m.content = []string{}
}

func (m *Mods) renderWithOperation(content string) string {
	footer := m.footerView()
	if footer == "" {
		return content
	}
	if strings.TrimSpace(content) == "" {
		return footer
	}
	sep := "\n"
	if m.reviewer.isPending() || m.userInput.isPending() {
		sep = "\n\n"
	}
	return strings.TrimRight(content, "\r\n") + sep + footer
}

// footerView composes the persistent plan above the operation status or the
// active review/input panel. Reserve room for the answer and give input
// priority when the terminal cannot fit the full plan.
func (m *Mods) footerView() string {
	footer := m.statusFooterView()
	// Break the shared panel rail before a prompt that needs user action.
	// Count the blank row in the budget so small terminals still fit.
	gap := 0
	if footer != "" && (m.reviewer.isPending() || m.userInput.isPending()) {
		gap = 1
	}
	var plan string
	if m.todoPanelVisible() {
		footerHeight := 0
		if footer != "" {
			footerHeight = lipgloss.Height(footer) + gap
		}
		height := min(8, m.height/3, m.height-footerHeight-3)
		// Keep short plans fully visible when the terminal has room.
		if !m.planExpanded && len(m.todoItems) > 5 {
			height = min(4, height)
		}
		if height >= 4 && (!todoItemsAllCompleted(m.todoItems) || m.planExpanded) {
			if m.planExpanded {
				plan = ui.RenderTodoDock(m.interactionStyles(), m.width, height, m.todoItems, m.planOffset)
			} else {
				plan = ui.RenderTodoDock(m.interactionStyles(), m.width, height, m.todoItems)
			}
		} else if m.height-footerHeight > 1 {
			plan = ui.TodoFooterLine(m.stylesWithNerd(), m.todoItems, m.width)
		}
	} else if !m.userInput.isPending() && !m.reviewer.isPending() {
		plan = m.todoPlanLine()
	}
	if plan == "" {
		return footer
	}
	if footer == "" {
		return plan
	}
	return plan + strings.Repeat("\n", 1+gap) + footer
}

func (m *Mods) statusFooterView() string {
	if m.userInput.isPending() {
		if m.renderedUserInput != nil {
			return m.renderedUserInput.Content
		}
		return m.userInput.render(m.width, m.interactionStyles(), m.userInputMaxHeight())
	}
	if m.reviewer.isPending() {
		return m.reviewer.renderBanner(m.width, m.interactionStyles(), m.height)
	}

	var op string
	if m.showOperationStatus && !m.Config.HideToolStatus {
		if active := strings.TrimSpace(m.getActiveOperation()); active != "" {
			// When a completed tool call was already appended into the inline
			// activity block right above, avoid duplicating it in the footer
			// while waiting for the next model response.
			if !(isShellCompletionStatus(active) && m.hasTrailingToolResultBlock()) {
				op = active
			}
		}
	}

	var elapsed time.Duration
	if a, ok := m.anim.(Anim); ok {
		elapsed = a.Elapsed()
	}

	var footer string
	if m.spinnerVisible() {
		if op != "" {
			if spin := m.spinnerLineFor(true); spin != "" {
				footer = "  " + spin + " " + m.operationStatusLineFor(op, elapsed)
			} else {
				footer = "  " + m.operationStatusLineFor(op, elapsed)
			}
		} else if spin := m.spinnerLineFor(false); spin != "" {
			footer = "  " + spin
		}
	} else if op != "" {
		footer = "  " + m.operationStatusLineFor(op, 0)
	}

	if m.width > 0 && footer != "" {
		footer = ansi.Truncate(footer, m.width, "…")
	}
	if hint := m.activityHelp(); hint != "" {
		footer += "\n" + hint
	}
	return strings.TrimPrefix(footer, "\n")
}

func (m *Mods) hasTrailingToolResultBlock() bool {
	_, ok := m.trailingToolResultBlockMarker()
	return ok
}

// todoPlanLine renders the persistent plan progress line shown above the
// operation status while a todo_write plan is active. It follows the same
// gating as the operation line and yields to the user-input and review
// banners (which take over the footer earlier in footerView).
func (m *Mods) todoPlanLine() string {
	if m.Config == nil || !m.showOperationStatus || m.Config.Raw || m.Config.Minimal || m.Config.HideToolStatus || len(m.todoItems) == 0 || m.todoPanelVisible() {
		return ""
	}
	return ui.TodoFooterLine(m.stylesWithNerd(), m.todoItems, m.width)
}

// spinnerPhase derives the activity label from the current runtime state.
func (m *Mods) spinnerPhase() SpinnerPhase {
	op := strings.TrimSpace(m.getActiveOperation())
	if op != "" && !isShellCompletionStatus(op) {
		return PhaseTool
	}
	if m.responseOutputStarted || m.thinkActive {
		return PhaseStreaming
	}
	return PhaseConnecting
}

// spinnerVisible reports whether the bottom spinner should render right now.
// It is false for terminal states, plan review (banner surface), pending
// approval, debug, raw, and non-TTY — all the cases that previously suppressed
// the spinner. It only gates rendering: the animation's tick chain is kept
// alive unconditionally in mods.Update so the spinner is always animating
// whenever it becomes visible.
func (m *Mods) spinnerVisible() bool {
	if debug.Enabled() || m.Config.Raw || !IsOutputTTY() || m.anim == nil || m.userInput.isPending() {
		return false
	}
	switch m.state {
	case doneState, errorState:
		return false
	default:
		return true
	}
}

// spinnerLine uses a single indicator beside an operation, or a phase label
// when no detailed operation is visible. Test models retain their own View.
func (m *Mods) spinnerLine() string {
	hasOp := m.showOperationStatus && !m.Config.HideToolStatus && strings.TrimSpace(m.getActiveOperation()) != ""
	return m.spinnerLineFor(hasOp)
}

func (m *Mods) spinnerLineFor(hasOp bool) string {
	phase := m.spinnerPhase()
	if a, ok := m.anim.(Anim); ok {
		a.Styles = m.Styles
		a.SetPhase(phase)
		m.anim = a
		if hasOp {
			return a.Indicator()
		}
	}
	return m.anim.View().Content
}

func (m *Mods) operationStatusLine() string {
	return m.operationStatusLineFor(m.getActiveOperation(), 0)
}

func (m *Mods) operationStatusLineFor(text string, elapsed time.Duration) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if line := m.shellCompletionStatusLine(text); line != "" {
		return line
	}
	i := m.Styles.Interaction
	elapsedLabel := ui.FormatElapsed(elapsed)
	// Budget excludes the two-space margin + spinner glyph + space (4 cells).
	availWidth := 0
	if m.width > 4 {
		availWidth = m.width - 4
	}
	verb, detail, tail := ui.SplitToolOperation(text)
	if availWidth > 0 {
		reserved := 0
		if verb != "" {
			reserved += ansi.StringWidth(verb) + 1
		}
		if elapsedLabel != "" {
			reserved += ansi.StringWidth(" · " + elapsedLabel)
		}
		if tail != "" {
			// Keep a compact tail if room permits; drop tail before verb.
			tailBudget := availWidth - reserved - 3
			if tailBudget > 8 {
				tail = TruncateOperationStatus(tail, min(tailBudget, 36))
				reserved += ansi.StringWidth(" · " + tail)
			} else {
				tail = ""
			}
		}
		if detail != "" {
			if detailBudget := availWidth - reserved; detailBudget > 0 {
				detail = TruncateOperationStatus(detail, detailBudget)
			} else {
				detail = ""
			}
		}
	}

	var b strings.Builder
	if verb != "" {
		b.WriteString(i.Title.Render(verb))
		if detail != "" {
			b.WriteString(" ")
			b.WriteString(i.Body.Render(detail))
		}
	} else {
		b.WriteString(i.Body.Render(detail))
	}
	if tail != "" {
		b.WriteString(i.Subtle.Render(" · "))
		b.WriteString(i.Muted.Render(tail))
	}
	if elapsedLabel != "" {
		b.WriteString(i.Subtle.Render(" · " + elapsedLabel))
	}
	return b.String()
}

func (m *Mods) shellCompletionStatusLine(text string) string {
	i := m.Styles.Interaction
	budget := max(1, m.activityMaxWidth()-4)
	switch {
	case strings.HasPrefix(text, "✓ "):
		rest := strings.TrimPrefix(text, "✓ ")
		glyph, glyphStyle := "✓", i.Success
		if m.nerdGlyphs() {
			glyph, glyphStyle = nerdActivityGlyph(rest, i)
		}
		return glyphStyle.Render(glyph) + " " + m.styleToolStatusBody(rest, false, budget)
	case strings.HasPrefix(text, "✗ "):
		rest := strings.TrimPrefix(text, "✗ ")
		glyph := "✗"
		if m.nerdGlyphs() {
			glyph = ui.NerdCross
		}
		return i.Danger.Render(glyph) + " " + m.styleToolStatusBody(rest, true, budget)
	default:
		return ""
	}
}

func isShellCompletionStatus(text string) bool {
	return strings.HasPrefix(text, "✓ ") || strings.HasPrefix(text, "✗ ")
}

func (m *Mods) appendToOutput(s string) {
	m.appendToOutputWithDisplay(s, s)
}

func (m *Mods) appendResponseBoundary() {
	if m.Output == "" || strings.HasSuffix(m.Output, "\n") || strings.HasSuffix(m.Output, "\r") {
		return
	}
	m.appendToOutput("\n\n")
}

// toolResultOutputCmd emits a compact one-line activity record for a completed
// tool call. In TTY interactive mode the record is appended into the live
// message stream as a display block (the same mechanism as the Thinking
// panel): appendToOutputWithDisplayBlock receives an empty raw contribution,
// so Output and RenderedOutput stay model-output-only, and the append runs
// synchronously inside Update (handleToolCallsDone) on the thread that owns
// the render state. Consecutive records share a single display block so their
// rail lines render adjacently. Without an interactive TTY the record is
// written directly to stderr instead.
//
// HideToolStatus suppresses these records too: the flag's name promises to hide
// tool status, and the completed-call summary is part of that surface (the
// footer's running label is gated separately via showOperationStatus).
func (m *Mods) toolResultOutputCmd(name string, data []byte, err error, output ...string) tea.Cmd {
	if m.Config.Raw || m.Config.Minimal || m.Config.HideToolStatus {
		return nil
	}
	if name == toolregistry.TodoWriteToolName && err == nil && IsOutputTTY() && m.updateTodoPanel(data) {
		return nil
	}
	rawOutput := ""
	if len(output) > 0 {
		rawOutput = output[0]
	}
	status := m.activityStatusWithOutput(name, data, err, m.toolResultStatusWidth(), rawOutput)
	if status == "" {
		return nil
	}
	if m.secrets != nil {
		status = m.secrets.Redact(status)
	}
	if m.Config.InteractiveTTYAvailable && IsErrorTTY() {
		m.appendToolResultDisplayBlock(m.toolResultDisplayLine(status))
		if len(output) > 0 {
			activityStatus := m.activityStatusWithOutput(name, data, err, activityStatusLimit, rawOutput)
			m.recordActivity(name, activityStatus, output[0], err)
		}
		return nil
	}
	_, _ = fmt.Fprintln(os.Stderr, status)
	return nil
}

func (m *Mods) toolResultStatusWidth() int {
	width := m.activityMaxWidth()
	// Leave room for the unified two-space left margin so each result stays
	// on one physical terminal line.
	return max(1, width-2)
}

func (m *Mods) activityMaxWidth() int {
	width := m.width
	if m.Config != nil && m.Config.WordWrap > 0 && (width <= 0 || m.Config.WordWrap < width) {
		width = m.Config.WordWrap
	}
	if width <= 0 {
		width = 80
	}
	return width
}

func (m *Mods) clampActivityLine(line string) string {
	maxWidth := m.activityMaxWidth()
	if ansi.StringWidth(line) <= maxWidth {
		return line
	}
	return ansi.Truncate(line, maxWidth, "…")
}

func (m *Mods) toolResultDisplayLine(status string) string {
	i := m.Styles.Interaction
	marker := ""
	failed := false
	switch {
	case strings.HasPrefix(status, "✓ "):
		marker = "✓"
	case strings.HasPrefix(status, "✗ "):
		marker = "✗"
		failed = true
	}
	if marker == "" {
		return m.clampActivityLine("  " + i.Muted.Render(status))
	}
	rest := strings.TrimPrefix(status, marker+" ")
	markerStyle := i.Success
	if failed {
		markerStyle = i.Danger
	}
	glyph := marker
	if m.nerdGlyphs() {
		if failed {
			glyph = ui.NerdCross
		} else {
			glyph, markerStyle = nerdActivityGlyph(rest, i)
		}
	}
	bodyBudget := max(1, m.activityMaxWidth()-4)
	line := "  " + markerStyle.Render(glyph) + " " + m.styleToolStatusBody(rest, failed, bodyBudget)
	return m.clampActivityLine(line)
}

// nerdActivityGlyph selects a semantic Nerd Font icon for loaded context and
// media resources while keeping ordinary completed tool runs on NerdMark.
func nerdActivityGlyph(rest string, i ui.InteractionStyles) (string, lipgloss.Style) {
	if strings.HasPrefix(rest, projectInstructionsPrefix) {
		return ui.NerdDocument, i.Info
	}
	verb, _, _ := ui.SplitToolOperation(rest)
	switch verb {
	case "skill", "load skill":
		return ui.NerdSkill, i.Info
	case "images":
		return ui.NerdImage, i.Success
	case "media":
		return ui.NerdAttach, i.Success
	default:
		return ui.NerdMark, i.Success
	}
}

func (m *Mods) styleToolStatusBody(rest string, failed bool, maxWidth int) string {
	i := m.Styles.Interaction
	if restPath, ok := strings.CutPrefix(rest, projectInstructionsPrefix); ok {
		label := projectInstructionsPrefix
		path := strings.TrimSpace(restPath)
		if maxWidth > 0 && path != "" {
			if budget := maxWidth - ansi.StringWidth(label) - 1; budget > 0 {
				path = TruncateOperationStatus(path, budget)
			} else {
				path = ""
			}
		}
		var b strings.Builder
		b.WriteString(i.Info.Render(label))
		if path != "" {
			b.WriteString(" ")
			b.WriteString(i.Muted.Render(path))
		}
		return b.String()
	}
	verb, detail, tail := ui.SplitToolOperation(rest)
	if maxWidth > 0 {
		reserved := 0
		if verb != "" {
			reserved += ansi.StringWidth(verb)
			if detail != "" {
				reserved++
			}
		}
		if tail != "" {
			tailPart := " · " + tail
			tailW := ansi.StringWidth(tailPart)
			if detail != "" {
				detailBudget := maxWidth - reserved - tailW
				if detailBudget >= 10 {
					detail = TruncateOperationStatus(detail, detailBudget)
				} else {
					// Preserve verb + tail when detail would be squeezed too thin.
					detail = ""
					if verb != "" {
						reserved = ansi.StringWidth(verb)
					}
					if avail := maxWidth - reserved - 3; avail > 0 && tailW > maxWidth-reserved {
						tail = TruncateOperationStatus(tail, avail)
					}
				}
			} else if avail := maxWidth - reserved - 3; avail > 0 && tailW > maxWidth-reserved {
				tail = TruncateOperationStatus(tail, avail)
			}
		} else if detail != "" {
			if detailBudget := maxWidth - reserved; detailBudget > 0 {
				detail = TruncateOperationStatus(detail, detailBudget)
			}
		}
	}
	var b strings.Builder
	if verb != "" {
		verbStyle := i.Body
		if verb == "skill" || verb == "load skill" {
			verbStyle = i.Info
		}
		b.WriteString(verbStyle.Render(verb))
		if detail != "" {
			b.WriteString(" ")
			if verb == "skill" {
				b.WriteString(i.Body.Render(detail))
			} else {
				b.WriteString(i.Muted.Render(detail))
			}
		}
	} else {
		b.WriteString(i.Muted.Render(detail))
	}
	if tail != "" {
		b.WriteString(i.Subtle.Render(" · "))
		if failed {
			b.WriteString(i.Danger.Render(tail))
		} else {
			b.WriteString(i.Subtle.Render(tail))
		}
	}
	return b.String()
}

func (m *Mods) toolResultFailureLine(failure string) string {
	i := m.Styles.Interaction
	return m.clampActivityLine("    " + i.Subtle.Render("└ ") + i.Muted.Render(failure))
}

func (m *Mods) appendToOutputWithDisplay(raw, display string) {
	m.outputBuilder.WriteString(raw)
	m.Output = m.outputBuilder.String()
	m.displayOutputBuilder.WriteString(display)
	m.displayOutput = m.displayOutputBuilder.String()
	if !IsOutputTTY() || m.Config.Raw {
		if m.headlessOutput || raw == "" {
			return
		}
		if m.contentMutex != nil {
			m.contentMutex.Lock()
			m.content = append(m.content, raw)
			m.contentMutex.Unlock()
		}
		return
	}

	m.renderDirty = true
	if !m.shouldFlushRender(display) {
		return
	}
	m.flushRender()
}

func (m *Mods) appendToOutputWithDisplayBlock(raw, block string) string {
	// The marker is replaced by its block via an exact whole-line match after
	// glamour rendering, so it must start on its own line. When the display
	// stream does not end in a newline (e.g. a block appended mid-stream
	// right after streamed text), word wrap would glue the marker to that
	// text and defeat the replacement — insert a paragraph boundary first.
	if s := m.displayOutputBuilder.String(); s != "" && !strings.HasSuffix(s, "\n") {
		m.appendToOutputWithDisplay("\n\n", "\n\n")
	}
	marker := m.nextDisplayBlockMarker(block)
	m.appendToOutputWithDisplay(raw, marker+"\n\n")
	if m.renderDirty {
		m.flushRender()
	}
	return marker
}

func (m *Mods) nextDisplayBlockMarker(block string) string {
	if m.displayBlocks == nil {
		m.displayBlocks = map[string]string{}
	}
	m.displayBlockSeq++
	marker := fmt.Sprintf("MODS_DISPLAY_BLOCK_%d", m.displayBlockSeq)
	m.displayBlocks[marker] = block
	return marker
}

// appendToolResultDisplayBlock appends a one-line tool-result record into the
// live message stream. Merge membership is tracked by registry, not line
// count: the first record of a run opens a display block and registers its
// marker as mergeable, and every subsequent consecutive record appends to
// that block — so a run of any length keeps rendering its rail lines
// adjacently. Thinking and todo panels are never registered and never merge;
// thinking folds through the Ctrl+O thought-panel registry instead.
func (m *Mods) appendToolResultDisplayBlock(line string) {
	if strings.Contains(line, "\n") { // defensive: never merge multi-line content
		m.appendToOutputWithDisplayBlock("", line)
		return
	}
	if marker, ok := m.trailingToolResultBlockMarker(); ok {
		m.displayBlocks[marker] += "\n" + line
		m.renderDirty = true
		m.flushRender()
		return
	}
	marker := m.appendToOutputWithDisplayBlock("", line)
	if m.toolResultBlocks == nil {
		m.toolResultBlocks = map[string]bool{}
	}
	m.toolResultBlocks[marker] = true
}

// trailingToolResultBlockMarker reports the marker of a mergeable tool-result
// block ending the display stream as `marker line + exactly one blank line`.
// Thinking panels are not registered and never merge.
func (m *Mods) trailingToolResultBlockMarker() (string, bool) {
	s := m.displayOutputBuilder.String()
	if !strings.HasSuffix(s, "\n\n") {
		return "", false
	}
	withoutBlank := s[:len(s)-2]
	marker := withoutBlank
	if idx := strings.LastIndexByte(withoutBlank, '\n'); idx >= 0 {
		marker = withoutBlank[idx+1:]
	}
	if !m.toolResultBlocks[marker] {
		return "", false
	}
	return marker, true
}

func (m *Mods) shouldFlushRender(_ string) bool {
	if m.lastRenderFlush.IsZero() {
		return true
	}
	return time.Since(m.lastRenderFlush) >= renderFrameInterval
}

func (m *Mods) scheduleRenderFlushCmd() tea.Cmd {
	if !m.renderDirty || m.renderFlushScheduled || !IsOutputTTY() || m.Config.Raw {
		return nil
	}
	m.renderFlushScheduled = true
	wait := renderFrameInterval - time.Since(m.lastRenderFlush)
	if wait < time.Millisecond {
		wait = time.Millisecond
	}
	return tea.Tick(wait, func(time.Time) tea.Msg { return renderFlushMsg{} })
}

func (m *Mods) renderDisplayMarkdown(display string) string {
	const incrementalThreshold = 4096
	if len(display) <= incrementalThreshold {
		rendered, _ := m.RenderMarkdown(preprocessMarkdownForRender(display))
		return rendered
	}
	splitAt := safeMarkdownBlockBoundary(display)
	if splitAt <= 0 {
		rendered, _ := m.RenderMarkdown(preprocessMarkdownForRender(display))
		return rendered
	}
	prefix := display[:splitAt]
	tail := display[splitAt:]
	// Reuse cached prefix rendering whenever the renderer instance, width, and
	// theme match and the prefix matches or extends the cached prefix.
	cacheValid := m.renderCachePrefix != "" &&
		m.renderCacheWidth == m.rendererWidth &&
		m.renderCacheDark == m.rendererDark &&
		m.renderCacheGlam == m.glam
	var renderedPrefix string
	switch {
	case cacheValid && prefix == m.renderCachePrefix:
		renderedPrefix = m.renderCacheRendered
	case cacheValid && strings.HasPrefix(prefix, m.renderCachePrefix):
		delta := prefix[len(m.renderCachePrefix):]
		renderedDelta, _ := m.RenderMarkdown(preprocessMarkdownForRender(delta))
		renderedPrefix = joinRenderedMarkdownBlocks(m.renderCacheRendered, renderedDelta)
		m.renderCachePrefix = prefix
		m.renderCacheRendered = renderedPrefix
	default:
		renderedPrefix, _ = m.RenderMarkdown(preprocessMarkdownForRender(prefix))
		m.renderCachePrefix = prefix
		m.renderCacheRendered = renderedPrefix
		m.renderCacheWidth = m.rendererWidth
		m.renderCacheDark = m.rendererDark
		m.renderCacheGlam = m.glam
	}
	if strings.TrimSpace(tail) == "" {
		return renderedPrefix
	}
	renderedTail, _ := m.RenderMarkdown(preprocessMarkdownForRender(tail))
	return joinRenderedMarkdownBlocks(renderedPrefix, renderedTail)
}

func joinRenderedMarkdownBlocks(prefix, suffix string) string {
	prefix = strings.TrimRightFunc(prefix, unicode.IsSpace)
	suffix = strings.TrimLeft(suffix, "\n")
	if prefix == "" {
		return suffix
	}
	if suffix == "" {
		return prefix
	}
	return prefix + "\n\n" + suffix
}

// safeMarkdownBlockBoundary finds the last byte offset in display that starts a
// fresh top-level Markdown block outside fenced code blocks and list/quote/table
// continuations, so rendering display[:offset] and display[offset:] separately
// stays faithful while keeping per-frame streaming cost O(1).
func safeMarkdownBlockBoundary(display string) int {
	fenced := false
	fenceChar := byte(0)
	fenceLen := 0
	offset := 0
	best := 0
	prevBlank := false
	for offset < len(display) {
		nl := strings.IndexByte(display[offset:], '\n')
		var line string
		var nextOffset int
		if nl < 0 {
			line = display[offset:]
			nextOffset = len(display)
		} else {
			line = display[offset : offset+nl]
			nextOffset = offset + nl + 1
		}
		trimmed := strings.TrimLeft(line, " ")
		if !fenced {
			if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
				ch := trimmed[0]
				n := 0
				for n < len(trimmed) && trimmed[n] == ch {
					n++
				}
				if n >= 3 {
					fenced = true
					fenceChar = ch
					fenceLen = n
				}
			}
		} else if len(trimmed) >= fenceLen && trimmed[0] == fenceChar {
			n := 0
			for n < len(trimmed) && trimmed[n] == fenceChar {
				n++
			}
			if n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				fenced = false
				fenceChar = 0
				fenceLen = 0
			}
		}
		if !fenced && prevBlank && trimmed != "" && isIndependentBlockStart(line) {
			best = offset
		}
		prevBlank = !fenced && strings.TrimSpace(line) == ""
		offset = nextOffset
	}
	return best
}

func isIndependentBlockStart(line string) bool {
	if line == "" {
		return false
	}
	// Do not split before indented blocks, list items, blockquotes, or tables.
	switch line[0] {
	case ' ', '\t', '-', '*', '+', '>', '|':
		return false
	}
	if line[0] >= '0' && line[0] <= '9' {
		i := 0
		for i < len(line) && line[i] >= '0' && line[i] <= '9' {
			i++
		}
		if i < len(line) && (line[i] == '.' || line[i] == ')') {
			return false
		}
	}
	return true
}

func (m *Mods) flushRender() {
	if !m.renderDirty || !IsOutputTTY() || m.Config.Raw {
		return
	}
	wasAtBottom := m.glamViewport.ScrollPercent() == 1.0
	oldHeight := m.glamHeight
	m.glamOutput = m.renderDisplayMarkdown(m.displayOutput)
	m.glamOutput = strings.TrimRightFunc(m.glamOutput, unicode.IsSpace)
	m.glamOutput = strings.ReplaceAll(m.glamOutput, "\t", strings.Repeat(" ", tabWidth))
	m.glamOutput = m.replaceDisplayBlocks(m.glamOutput)
	m.glamHeight = lipgloss.Height(m.glamOutput)
	m.glamOutput += "\n"
	content := m.glamOutput
	if m.width > 0 {
		content = lipgloss.NewStyle().
			MaxWidth(m.width).
			Render(m.glamOutput)
	}
	if m.todoPanelVisible() {
		footerHeight := 0
		if footer := m.footerView(); footer != "" {
			footerHeight = lipgloss.Height(footer)
		}
		m.setTodoViewport(m.glamOutput, m.width, max(1, m.height-footerHeight))
	} else {
		m.glamViewport.SetContent(content)
	}
	if oldHeight < m.glamHeight && wasAtBottom {
		// If the viewport's at the bottom and we've received a new
		// line of content, follow the output by auto scrolling to
		// the bottom.
		m.glamViewport.GotoBottom()
	}
	m.renderDirty = false
	m.lastRenderFlush = time.Now()
}

// preprocessMarkdownForRender prepares streamed display markdown for glamour:
// ordered task checkboxes are escaped first so item numbers survive, then
// single newlines become hard line breaks while paragraph boundaries stay
// intact.
func preprocessMarkdownForRender(display string) string {
	preprocessed := escapeOrderedTaskCheckboxes(display)
	preprocessed = strings.ReplaceAll(preprocessed, "\n\n", "\r")
	preprocessed = strings.ReplaceAll(preprocessed, "\n", "  \n")
	return strings.ReplaceAll(preprocessed, "\r", "\n\n")
}

// orderedTaskMarkerRe matches a GFM task checkbox at the start of an ordered
// list item. Leading indent is capped at three spaces so indented code blocks
// never match.
var orderedTaskMarkerRe = regexp.MustCompile(`^([ ]{0,3}\d{1,9}[.)] +)\[([ xX]\])`)

// escapeOrderedTaskCheckboxes escapes GFM task checkboxes that begin ordered
// list items. Glamour renders ordered task items with the checkbox in place
// of the item number, so a numbered todo list such as "4. [ ] fix" loses its
// numbering from the first pending item onward. Escaping the bracket keeps
// the marker as literal text and preserves the number. Bullet task lists,
// fenced code blocks, and indented code are left untouched.
func escapeOrderedTaskCheckboxes(md string) string {
	if !strings.Contains(md, "[") {
		return md
	}
	lines := strings.Split(md, "\n")
	fenced := false
	for i, line := range lines {
		opening := strings.TrimLeft(line, " ")
		if strings.HasPrefix(opening, "```") || strings.HasPrefix(opening, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		lines[i] = orderedTaskMarkerRe.ReplaceAllString(line, "$1\\[$2")
	}
	return strings.Join(lines, "\n")
}

func (m *Mods) replaceDisplayBlocks(rendered string) string {
	if len(m.displayBlocks) == 0 {
		return rendered
	}
	lines := strings.Split(rendered, "\n")
	changed := false
	for i, line := range lines {
		marker := strings.TrimSpace(ansi.Strip(line))
		block, ok := m.displayBlocks[marker]
		if !ok {
			continue
		}
		if panel, exists := m.thoughtPanels[marker]; exists {
			block = m.renderThoughtPanel(panel.thought)
		}
		if records, exists := m.activityBlocks[marker]; exists {
			block = m.renderActivity(records)
		}
		lines[i] = block
		changed = true
	}
	if !changed {
		return rendered
	}
	return strings.Join(lines, "\n")
}

// flushThought renders the accumulated reasoning/thinking content before the
// answer. Raw output keeps the explicit markdown separator for compatibility.
// The TTY display folds the reasoning into a one-line summary — like completed
// tool calls — and Ctrl+O expands it into the full interaction panel.
func (m *Mods) flushThought() {
	m.thoughtFlushed = true
	thought := strings.TrimSpace(m.Thought)
	if thought == "" {
		return
	}
	if !IsOutputTTY() || m.Config.Raw {
		m.appendToOutputWithDisplayBlock(thoughtMarkdown(thought), thoughtMarkdown(thought))
		return
	}
	marker := m.appendToOutputWithDisplayBlock(thoughtMarkdown(thought), m.thoughtSummaryLine(thought))
	if m.thoughtPanels == nil {
		m.thoughtPanels = map[string]thoughtPanel{}
	}
	m.thoughtPanels[marker] = thoughtPanel{thought: thought}
}

// thoughtPanel remembers the reasoning text behind a display-block marker so
// replaceDisplayBlocks can re-render it collapsed or expanded as Ctrl+O
// toggles the shared activity fold.
type thoughtPanel struct {
	thought string
}

// renderThoughtPanel renders one thinking block for the current fold state:
// a single rail summary line while collapsed, the full interaction panel once
// expanded.
func (m *Mods) renderThoughtPanel(thought string) string {
	if m.activityExpanded {
		return thoughtDisplayBlock(m.Styles.Interaction, m.width, thought)
	}
	return m.thoughtSummaryLine(thought)
}

// thoughtSummaryLine folds reasoning into one aligned summary line using a
// calm accent diamond so thinking stays visually distinct from tool outcomes.
func (m *Mods) thoughtSummaryLine(thought string) string {
	i := m.Styles.Interaction
	glyph := "◇"
	if m.nerdGlyphs() {
		glyph = ui.NerdThinking
	}
	var b strings.Builder
	b.WriteString("  ")
	b.WriteString(i.Info.Render(glyph))
	b.WriteString(" ")
	b.WriteString(i.Body.Render("Thinking"))
	b.WriteString(i.Subtle.Render(fmt.Sprintf(" · %d chars", len([]rune(thought)))))
	if preview := OneLinePreview(thought); preview != "" {
		b.WriteString(i.Subtle.Render(" · "))
		b.WriteString(i.Muted.Render(preview))
	}
	return m.clampActivityLine(b.String())
}

// thoughtMarkdown formats reasoning content as a labelled markdown
// blockquote followed by a horizontal rule.
func thoughtMarkdown(thought string) string {
	var b strings.Builder
	b.WriteString("> **💭 thinking**\n>\n")
	for _, line := range strings.Split(thought, "\n") {
		if strings.TrimSpace(line) == "" {
			b.WriteString(">\n")
			continue
		}
		b.WriteString("> ")
		b.WriteString(line)
		b.WriteString("\n")
	}
	b.WriteString("\n---\n\n")
	return b.String()
}

func thoughtDisplayBlock(styles ui.InteractionStyles, width int, thought string) string {
	return renderInteractionPanel(styles, width, interactionPanel{
		Title: "Thinking",
		Tone:  interactionToneInfo,
		Body:  strings.Split(thought, "\n"),
	})
}
