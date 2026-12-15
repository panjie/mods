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
	lastRenderFlush      time.Time
	renderedUserInput    *ui.CursorView
}

func (m *Mods) viewportNeeded() bool {
	if m.todoPanelVisible() {
		return m.glamViewport.TotalLineCount() > m.glamViewport.Height()
	}
	return m.glamHeight > m.height
}

// View implements tea.Model.
func (m *Mods) View() tea.View {
	var panel ui.CursorView
	if m.userInput.isPending() {
		panel = m.userInput.renderView(m.width, m.Styles.Interaction, m.userInputMaxHeight())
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
			if m.todoPanelVisible() {
				return m.renderTodoLayout("")
			}
			return m.renderWithOperation("")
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
				plan = ui.RenderTodoDock(m.Styles.Interaction, m.width, height, m.todoItems, m.planOffset)
			} else {
				plan = ui.RenderTodoDock(m.Styles.Interaction, m.width, height, m.todoItems)
			}
		} else if m.height-footerHeight > 1 {
			plan = ui.TodoFooterLine(m.Styles, m.todoItems, m.width)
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
		return m.userInput.render(m.width, m.Styles.Interaction, m.userInputMaxHeight())
	}
	if m.reviewer.isPending() {
		return m.reviewer.renderBanner(m.width, m.Styles.Interaction, m.height)
	}

	var opLine string
	if m.showOperationStatus && !m.Config.HideToolStatus {
		if op := strings.TrimSpace(m.getActiveOperation()); op != "" {
			opLine = m.operationStatusLine()
		}
	}

	footer := opLine
	if m.spinnerVisible() {
		if spin := m.spinnerLine(); spin != "" {
			if opLine != "" {
				footer = spin + " " + opLine
			} else {
				footer = spin
			}
		}
	}

	if m.width > 0 {
		footer = ansi.Truncate(footer, m.width, "…")
	}
	if hint := m.activityHelp(); hint != "" {
		footer += "\n" + hint
	}
	return strings.TrimPrefix(footer, "\n")
}

// todoPlanLine renders the persistent plan progress line shown above the
// operation status while a todo_write plan is active. It follows the same
// gating as the operation line and yields to the user-input and review
// banners (which take over the footer earlier in footerView).
func (m *Mods) todoPlanLine() string {
	if m.Config == nil || !m.showOperationStatus || m.Config.Raw || m.Config.Minimal || m.Config.HideToolStatus || len(m.todoItems) == 0 || m.todoPanelVisible() {
		return ""
	}
	return ui.TodoFooterLine(m.Styles, m.todoItems, m.width)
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
	phase := m.spinnerPhase()
	if a, ok := m.anim.(Anim); ok {
		a.Styles = m.Styles
		a.SetPhase(phase)
		m.anim = a
		if m.showOperationStatus && !m.Config.HideToolStatus && strings.TrimSpace(m.getActiveOperation()) != "" {
			return a.Indicator()
		}
	}
	return m.anim.View().Content
}

func (m *Mods) operationStatusLine() string {
	text := m.getActiveOperation()
	text = TruncateOperationStatus(text, m.width)
	if line := m.shellCompletionStatusLine(text); line != "" {
		return line
	}
	if line := m.runningShellStatusLine(text); line != "" {
		return line
	}
	return statusBadge("Running", m.Styles.Interaction.Muted) + m.Styles.Comment.Render(" "+text)
}

func (m *Mods) shellCompletionStatusLine(text string) string {
	switch {
	case strings.HasPrefix(text, "✓ "):
		return statusBadge("Done", m.Styles.Interaction.Success) + m.Styles.Comment.Render(" "+strings.TrimPrefix(text, "✓ "))
	case strings.HasPrefix(text, "✗ "):
		return statusBadge("Failed", m.Styles.Interaction.Danger) + m.Styles.Comment.Render(" "+strings.TrimPrefix(text, "✗ "))
	default:
		return ""
	}
}

func isShellCompletionStatus(text string) bool {
	return strings.HasPrefix(text, "✓ ") || strings.HasPrefix(text, "✗ ")
}

func (m *Mods) runningShellStatusLine(text string) string {
	if _, _, _, ok := runningShellStatus(text); !ok {
		return ""
	}
	return statusBadge("Running", m.Styles.Interaction.Muted) + m.Styles.Comment.Render(" "+text)
}

func statusBadge(label string, style lipgloss.Style) string {
	return style.Render(fmt.Sprintf("%-7s", label))
}

func runningShellStatus(text string) (prefix, command, suffix string, ok bool) {
	for _, marker := range []string{"shell  ", "powershell  ", "process  ", "Shell - ", "PS - ", "Shell: ", "PS: "} {
		if after, found := strings.CutPrefix(text, marker); found {
			command, suffix, _ = strings.Cut(after, "  · last: ")
			if suffix != "" {
				suffix = "  · last: " + suffix
			}
			return marker, strings.TrimSpace(command), suffix, true
		}
	}
	return "", "", "", false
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
	width := m.width
	if m.Config != nil && m.Config.WordWrap > 0 && (width <= 0 || m.Config.WordWrap < width) {
		width = m.Config.WordWrap
	}
	if width <= 0 {
		width = 80
	}
	// The TTY activity line has a four-cell rail ("  │ "). Leave room for it so
	// the result always remains a single physical line.
	return max(1, width-4)
}

func (m *Mods) toolResultDisplayLine(status string) string {
	const rail = "  │ "
	marker := ""
	switch {
	case strings.HasPrefix(status, "✓ "):
		marker = "✓"
	case strings.HasPrefix(status, "✗ "):
		marker = "✗"
	}
	if marker == "" {
		return m.Styles.Comment.Render(rail + status)
	}
	rest := strings.TrimPrefix(status, marker)
	markerStyle := m.Styles.Interaction.Success
	if marker == "✗" {
		markerStyle = m.Styles.Interaction.Danger
	}
	if m.Config != nil && m.Config.NerdFontGlyphs {
		if marker == "✓" {
			marker = ui.NerdMark
		} else {
			marker = ui.NerdCross
		}
	}
	return m.Styles.Comment.Render(rail) + markerStyle.Render(marker) + m.Styles.Comment.Render(rest)
}

func (m *Mods) appendToOutputWithDisplay(raw, display string) {
	m.outputBuilder.WriteString(raw)
	m.Output = m.outputBuilder.String()
	m.displayOutputBuilder.WriteString(display)
	m.displayOutput = m.displayOutputBuilder.String()
	if !IsOutputTTY() || m.Config.Raw {
		if m.headlessOutput {
			return
		}
		m.contentMutex.Lock()
		m.content = append(m.content, raw)
		m.contentMutex.Unlock()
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
	if !strings.HasSuffix(s, "\n") {
		return "", false
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	if len(lines) < 2 || lines[len(lines)-1] != "" {
		return "", false
	}
	marker := lines[len(lines)-2]
	if !m.toolResultBlocks[marker] {
		return "", false
	}
	return marker, true
}

func (m *Mods) shouldFlushRender(display string) bool {
	if strings.ContainsAny(display, "\n\r") {
		return true
	}
	if m.lastRenderFlush.IsZero() {
		return true
	}
	return time.Since(m.lastRenderFlush) >= renderFrameInterval
}

func (m *Mods) flushRender() {
	if !m.renderDirty || !IsOutputTTY() || m.Config.Raw {
		return
	}
	wasAtBottom := m.glamViewport.ScrollPercent() == 1.0
	oldHeight := m.glamHeight
	m.glamOutput, _ = m.RenderMarkdown(preprocessMarkdownForRender(m.displayOutput))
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

// thoughtSummaryLine folds reasoning into one rail line, matching the
// completed-tool-call summary style: a marker, the reasoning size, and the
// first line as a preview so the user can tell whether it is worth expanding.
func (m *Mods) thoughtSummaryLine(thought string) string {
	width := max(1, m.toolResultStatusWidth())
	line := fmt.Sprintf("✓ Thinking · %d chars", len([]rune(thought)))
	if preview := OneLinePreview(thought); preview != "" {
		line += "  ·  " + preview
	}
	return m.toolResultDisplayLine(ansi.Truncate(line, width, "…"))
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
