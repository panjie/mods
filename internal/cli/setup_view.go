package cli

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/panjie/mods/internal/chatgpt"
	"github.com/panjie/mods/internal/ui"
)

func (m *setupModel) styles() ui.InteractionStyles {
	s := ui.MakeInteractionStyles(config.Theme, m.isDark, m.backgroundKnown)
	s.NerdGlyphs = config.NerdFontGlyphs
	return s
}
func (m *setupModel) panelWidth() int { return max(1, min(92, m.width-1)) }
func (m *setupModel) contentWidth() int {
	return ui.InteractionPanelInnerWidth(m.styles(), m.panelWidth())
}
func (m *setupModel) styleInputs() {
	s := m.styles()
	ti := textinput.DefaultStyles(m.isDark)
	ti.Focused = textinput.StyleState{Text: s.Body, Placeholder: s.Muted, Suggestion: s.Muted, Prompt: s.Title}
	ti.Blurred = ti.Focused
	ti.Cursor.Color = s.Palette.Accent
	m.input.SetStyles(ti)
	m.filter.SetStyles(ti)
	ta := textarea.DefaultStyles(m.isDark)
	ta.Focused = textarea.StyleState{Text: s.Body, Placeholder: s.Muted, Prompt: s.Title, EndOfBuffer: s.Muted, CursorLine: s.Body}
	ta.Blurred = ta.Focused
	ta.Cursor.Color = s.Palette.Accent
	m.area.SetStyles(ta)
}
func (m *setupModel) heading() (string, string) {
	switch m.page {
	case setupProvider:
		description := "Choose the API backend mods uses by default."
		if m.provider != addProviderOption && m.api() != "" {
			description += " Current: " + m.api() + "."
		}
		return "Provider", description
	case setupName:
		return "New provider name", "Lowercase letters, digits, '-' and '_'."
	case setupProtocol:
		return "API type", "Choose the protocol this endpoint speaks."
	case setupEndpoint:
		return "Provider endpoint", "Base URL for " + m.api() + ". Shared by this provider's models."
	case setupCredentials:
		return "API key", "Prefer an environment variable so secrets stay out of mods.yml."
	case setupKey:
		return "Saved API key", "Stored in plaintext in mods.yml."
	case setupAuth:
		if m.api() == "chatgpt" {
			return "Continue with ChatGPT", "Sign in with your ChatGPT plan. Manage accounts with --chatgpt-auth."
		}
		return "GitHub Copilot sign in", "Authorize mods with GitHub's device flow."
	case setupDiscovery:
		description := "Choose the models this provider exposes."
		if unknown := m.draft().unconfirmed; len(unknown) > 0 {
			description += "\nUnconfirmed protocol (set it manually in mods.yml): " + strings.Join(unknown, ", ")
		}
		return "Discover models", description
	case setupManual:
		return "New models", configWizardManualModelsDescription(m.draft().discoveryErr)
	case setupDefault:
		return "Default model", "Used when no --model is given."
	case setupFilesystem:
		return "Filesystem", "Let mods read and write local files."
	case setupShell:
		return "Shell execution", "Let mods run shell commands. Tool review controls approval."
	case setupSearch:
		return "Web search", "Let mods search the web when the model supports tools."
	case setupSearchProvider:
		return "Search provider", "Where web_search sends queries."
	case setupSearchURL:
		return "Custom search URL", "Endpoint receiving /search?q=...&limit=... ."
	case setupSearchCredentials:
		return "Search credentials", "Prefer an environment variable for the search key."
	case setupSearchKey:
		return "Saved search key", "Stored in plaintext in mods.yml."
	case setupReview:
		return "Tool review", "Choose when tool calls need your approval."
	case setupStorage:
		return "Config file location", "Portable keeps config and sessions beside the executable."
	case setupSummary:
		return "Review configuration", "Enter saves. Esc returns to editing."
	case setupConnectionFailed:
		return "Connection test failed", "The test did not complete. Save anyway?"
	}
	return "mods setup", ""
}

// summaryGroups is the structured presentation of the review page. Rows stay
// aligned per section so users can scan provider, tools, safety, and storage
// independently instead of reading one long label/value stream.
func (m *setupModel) summaryGroups() []ui.InteractionGroup {
	d := m.draft()
	names, _ := configWizardModelNames(m.api(), d.selected, d.manual)

	providerRows := []ui.InteractionRow{
		{Label: "API", Value: m.api()},
		{Label: "API type", Value: m.protocol()},
		{Label: "Base URL", Value: m.redact(m.endpoint())},
		{Label: "Default model", Value: defaultModelSummary(d.defaultModel)},
		{Label: "Models", Value: fmt.Sprintf("%d", len(names))},
	}
	if m.api() == "chatgpt" {
		providerRows = append(providerRows, ui.InteractionRow{Label: "Authentication", Value: "ChatGPT subscription"})
		st, _ := chatgpt.DefaultStore().Load()
		if account, ok := st.Selected(); ok {
			providerRows = append(providerRows, ui.InteractionRow{Label: "Account", Value: account.Email + " (" + account.ClientID + ")"})
		}
	} else if m.protocol() != "ollama" {
		providerRows = append(providerRows, ui.InteractionRow{Label: "API key", Value: setupStorageLabel(d.storage)})
		if d.storage == "env" && m.api() != "github-copilot" {
			providerRows = append(providerRows, ui.InteractionRow{Label: "Key environment", Value: resolveEnvVar(m.api())})
		}
	}

	toolRows := []ui.InteractionRow{
		{Label: "Filesystem", Value: m.data.fsMode},
		{Label: "Shell", Value: boolLabel(m.data.shellOn)},
		{Label: "Web search", Value: boolLabel(m.data.webSearchOn)},
	}
	if m.data.webSearchOn {
		toolRows = append(toolRows, ui.InteractionRow{Label: "Search provider", Value: m.data.webSearchProvider})
		if m.data.webSearchProvider == "custom" {
			toolRows = append(toolRows, ui.InteractionRow{Label: "Search URL", Value: m.redact(m.data.webSearchProviderValue)})
		}
		toolRows = append(toolRows, ui.InteractionRow{Label: "Search key", Value: m.data.webSearchKeyStorage})
		if m.data.webSearchKeyStorage == "env" {
			toolRows = append(toolRows, ui.InteractionRow{Label: "Search environment", Value: m.data.webSearchAPIKeyEnv})
		}
	}

	mode := "Standard"
	if m.data.portable {
		mode = "Portable"
	}
	return []ui.InteractionGroup{
		{Title: "Provider", Rows: providerRows},
		{Title: "Tools", Rows: toolRows},
		{Title: "Safety", Rows: []ui.InteractionRow{{Label: "Tool review", Value: m.data.reviewMode}}},
		{Title: "Storage", Rows: []ui.InteractionRow{
			{Label: "Mode", Value: mode},
			{Label: "Config file", Value: m.savePath()},
		}},
	}
}

func defaultModelSummary(model string) string {
	if strings.TrimSpace(model) == "" {
		return "not selected"
	}
	return model
}

// summary preserves the plain label/value form for callers that need a
// copyable review (tests and future export), while View renders summaryGroups.
func (m *setupModel) summary() string {
	var lines []string
	for i, group := range m.summaryGroups() {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, group.Title)
		for _, row := range group.Rows {
			lines = append(lines, "  "+row.Label+": "+row.Value)
		}
	}
	return strings.Join(lines, "\n")
}
func (m *setupModel) redact(text string) string {
	for _, secret := range []string{m.draft().key, m.data.webSearchAPIKey, resolveKeyForDiscovery(m.api(), m.draft().key)} {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}
func (m *setupModel) View() tea.View {
	if m.done || m.canceled {
		return tea.NewView("")
	}
	w := m.contentWidth()
	s := m.styles()
	if m.width < 16 || m.height < 8 {
		return tea.NewView(ansi.Truncate("Enlarge terminal. Ctrl+C cancels.", max(1, m.width-1), ""))
	}
	title, description := m.heading()
	description = m.redact(description)
	pages := m.pages()
	step := slices.Index(pages, m.page) + 1
	if m.page == setupConnectionFailed {
		step = len(pages)
	}
	progress := fmt.Sprintf("Step %d/%d", max(1, step), len(pages))
	if w < 40 {
		progress = fmt.Sprintf("%d/%d", max(1, step), len(pages))
	}
	panel := ui.InteractionPanel{
		Title:    ansi.Truncate(title, max(1, w-lipgloss.Width(progress)-1), "…"),
		Meta:     progress,
		Progress: ui.InteractionProgress{Current: max(1, step), Total: len(pages)},
		Actions:  m.actions(),
	}
	if m.err != nil {
		panel.Tone = ui.InteractionToneDanger
		panel.ToneText = "Error"
	}
	if m.filtering {
		panel.Body = []string{m.filter.View()}
	}
	fixedHeight := lipgloss.Height(ui.RenderInteractionPanel(s, m.panelWidth(), panel))
	// A short terminal still needs room for content. Keep the essential keys;
	// the full keyboard map remains active regardless of available space.
	if fixedHeight > m.height-3 {
		panel.Actions = []ui.InteractionAction{{Key: "enter", Label: "next"}, {Key: "esc", Label: "back"}, {Key: "ctrl+c", Label: "cancel"}}
		fixedHeight = lipgloss.Height(ui.RenderInteractionPanel(s, m.panelWidth(), panel))
	}
	maxVisible := 18
	if m.page == setupSummary {
		// The review page is a reference table; use the terminal height so the
		// user can scan every section without paging through a short window.
		maxVisible = max(1, m.height-1)
	}
	visible := max(1, min(m.height-1, maxVisible)-fixedHeight)
	// Keep headings and help fixed. Long descriptions and bodies scroll together.
	lines := strings.Split(ansi.Wrap(s.Muted.Render(description), w, ""), "\n")
	lines = append(lines, "")
	lines = append(lines, m.statusLines(s, w)...)
	focusLine := -1
	focusEnd := -1
	switch {
	case m.isInput():
		focusLine = len(lines)
		lines = append(lines, m.input.View())
		focusEnd = len(lines) - 1
	case m.page == setupManual:
		focusLine = len(lines)
		lines = append(lines, strings.Split(m.area.View(), "\n")...)
		focusEnd = len(lines) - 1
	case m.page == setupSummary:
		lines = append(lines, ui.RenderInteractionGroups(s, w, m.summaryGroups())...)
	case m.page == setupAuth && m.api() == "chatgpt":
		if m.device.VerificationURI != "" {
			if m.browserErr == nil {
				lines = append(lines, "Browser opened. Complete ChatGPT authorization there.")
			} else {
				lines = append(lines, "Could not open your browser automatically.", "Open this URL in your browser:")
				lines = append(lines, strings.Split(ansi.Wrap(m.device.VerificationURI, w, ""), "\n")...)
			}
		} else {
			st, _ := chatgpt.DefaultStore().Load()
			a, ok := st.Selected()
			if ok {
				lines = append(lines, "Account: "+a.Email+" ("+a.ClientID+")")
			}
			if chatgpt.DefaultStore().SignedIn() {
				lines = append(lines, "[OK] Signed in. Enter continues.")
			} else {
				lines = append(lines, "Enter to continue with ChatGPT.")
			}
		}
	case m.page == setupAuth:
		if m.device.UserCode != "" {
			lines = append(lines, "Open this URL in your browser:")
			lines = append(lines, strings.Split(ansi.Wrap(m.device.VerificationURI, w, ""), "\n")...)
			lines = append(lines, "Device code: "+s.Title.Render(m.device.UserCode))
		} else if !configWizardWaitingForCopilotAuth(m.api(), m.draft().key) {
			lines = append(lines, s.Success.Render("[OK] Already signed in. Enter continues."))
		} else {
			lines = append(lines, "Enter to sign in or retry.")
		}
	default:
		opts := m.filtered()
		if len(opts) == 0 && m.busy == "" && m.err == nil && m.filtering {
			lines = append(lines, "No matches. Clear the filter to see all options.")
		}
		for i, o := range opts {
			focused := i == m.cursor
			if focused {
				focusLine = len(lines)
			}
			// Provider rows pair a name with an auxiliary description, so they
			// truncate instead of wrapping; other pages wrap to keep values
			// (paths, model names) fully visible.
			current := o.Value == m.value()
			if m.page == setupDiscovery {
				current = slices.Contains(m.draft().selected, o.Value)
			}
			if m.page == setupProvider {
				// Provider labels already carry their configured marker; the
				// heading names the active provider.
				current = false
			}
			lines = append(lines, setupOptionLines(s, w, o.Key, focused, m.page == setupDiscovery, current, m.page != setupProvider)...)
			if focused {
				focusEnd = len(lines) - 1
			}
		}
	}
	offset := min(m.scroll, max(0, len(lines)-visible))
	if focusLine >= 0 && !m.manualScroll {
		if focusLine < offset {
			offset = focusLine
		}
		if focusEnd >= offset+visible {
			if focusEnd-focusLine+1 > visible {
				offset = focusLine
			} else {
				offset = max(focusLine, focusEnd-visible+1)
			}
		}
	}
	body := append([]string{}, lines[offset:min(len(lines), offset+visible)]...)
	// The body can contain Bubbles-generated ANSI, so truncate by display cells.
	for i, line := range body {
		body[i] = ansi.Truncate(line, w, "")
	}
	// Keep actions at a stable screen row as results and errors arrive.
	for len(body) < visible {
		body = append(body, "")
	}
	panel.Body = append(panel.Body, body...)
	return tea.NewView(ui.RenderInteractionPanel(s, m.panelWidth(), panel))
}

func setupStorageLabel(storage string) string {
	if storage == "config" {
		return "saved in config"
	}
	return "environment variable"
}

// Option geometry is independent of focus and selection. A fixed gutter keeps
// the cursor, checkbox, label, and wrapped continuations in their own columns.
// When wrap is false, overlong labels are truncated with an ellipsis instead,
// so an option always stays on a single line.
func setupOptionLines(s ui.InteractionStyles, width int, label string, focused, multi, checked, wrap bool) []string {
	cursorGlyph, checkMark := "❯", "✓"
	checkOn, checkOff := "[x]", "[ ]"
	if s.NerdGlyphs {
		cursorGlyph, checkMark = ui.NerdChevron, ui.NerdMark
		checkOn, checkOff = ui.NerdCheckOn, ui.NerdCheckOff
	}
	cursor := "  "
	switch {
	case focused:
		cursor = s.Cursor.Render(cursorGlyph) + " "
	case !multi && checked:
		// A quiet check marks the current single-select value even after the
		// cursor moves away, without adding another gutter column.
		cursor = s.Success.Render(checkMark) + " "
	}
	check := ""
	if multi {
		if checked {
			check = s.Success.Render(checkOn) + " "
		} else {
			check = s.Muted.Render(checkOff) + " "
		}
	}
	prefix := cursor + check
	prefixWidth := lipgloss.Width(prefix)
	style := s.Option
	if focused {
		style = s.OptionActive
	}
	if !wrap {
		line := ansi.Truncate(ansi.Strip(label), max(1, width-prefixWidth), "…")
		return []string{prefix + style.Render(line)}
	}
	indent := strings.Repeat(" ", prefixWidth)
	wrapped := strings.Split(ansi.Wrap(ansi.Strip(label), max(1, width-prefixWidth), ""), "\n")
	lines := make([]string, 0, len(wrapped))
	for i, line := range wrapped {
		gutter := indent
		if i == 0 {
			gutter = prefix
		}
		lines = append(lines, gutter+style.Render(line))
	}
	return lines
}

func (m *setupModel) actions() []ui.InteractionAction {
	if m.exitArmed {
		return []ui.InteractionAction{{Key: "esc", Label: "again to exit without saving"}}
	}
	next := "next"
	if m.page == setupSummary {
		next = "save"
	}
	actions := []ui.InteractionAction{}
	if len(m.options()) > 0 {
		moveKey := "↑↓/j/k"
		if m.filtering {
			moveKey = "↑↓"
		}
		actions = append(actions, ui.InteractionAction{Key: moveKey, Label: "move"}, ui.InteractionAction{Key: "/", Label: "filter"})
	}
	if m.page == setupDiscovery {
		actions = append(actions, ui.InteractionAction{Key: "space", Label: "select"}, ui.InteractionAction{Key: "m", Label: "manual"}, ui.InteractionAction{Key: "r", Label: "retry"})
	}
	if m.page == setupManual {
		actions = append(actions, ui.InteractionAction{Key: "ctrl+j", Label: "new line"})
	}
	actions = append(actions, ui.InteractionAction{Key: "enter", Label: next}, ui.InteractionAction{Key: "esc", Label: "back"})
	if m.page == setupSummary {
		actions = append(actions, ui.InteractionAction{Key: "pgup/pgdn", Label: "scroll"})
	}
	quitKey := "q/ctrl+c"
	if m.isInput() || m.page == setupManual || m.filtering {
		quitKey = "ctrl+c"
	}
	return append(actions, ui.InteractionAction{Key: quitKey, Label: "cancel"})
}

func (m *setupModel) statusLines(s ui.InteractionStyles, width int) []string {
	busyGlyph, errGlyph, okGlyph := "●", "!", "✓"
	if s.NerdGlyphs {
		busyGlyph, errGlyph, okGlyph = ui.NerdProgress, ui.NerdAlert, ui.NerdMark
	}
	var lines []string
	switch {
	case m.busy != "":
		lines = setupStatusText(s.Muted, s.Info.Render(busyGlyph+" "), m.busy+"…", width)
	case m.err != nil:
		lines = setupStatusText(s.Danger, s.Danger.Render(errGlyph+" "), m.redact(m.err.Error()), width)
		guidance := ""
		switch m.page {
		case setupDiscovery:
			guidance = "Press r to retry, m to enter models manually, or Esc to check the endpoint and credentials."
		case setupAuth:
			guidance = "Press Enter to retry sign in, or Esc to go back."
		case setupConnectionFailed:
			guidance = "Choose whether to save anyway, or Esc to review the connection settings."
		default:
			guidance = "Correct the value and press Enter, or Esc to go back."
		}
		lines = append(lines, setupStatusText(s.Muted, "  ", guidance, width)...)
	case m.page == setupDiscovery && m.draft().discovered:
		lines = setupStatusText(s.Muted, s.Success.Render(okGlyph+" "), fmt.Sprintf("Found %d models · %d selected", len(m.draft().models), len(m.draft().selected)), width)
	}
	if len(lines) == 0 {
		return nil
	}
	return append(lines, "")
}

// setupStatusText wraps status text under a fixed gutter so wrapped error
// details and recovery guidance stay aligned.
func setupStatusText(style lipgloss.Style, prefix, text string, width int) []string {
	prefixWidth := lipgloss.Width(prefix)
	available := max(1, width-prefixWidth)
	var lines []string
	for i, physical := range strings.Split(text, "\n") {
		for j, part := range strings.Split(ansi.Wrap(physical, available, ""), "\n") {
			if len(lines) == 0 && i == 0 && j == 0 {
				lines = append(lines, prefix+style.Render(part))
				continue
			}
			lines = append(lines, strings.Repeat(" ", prefixWidth)+style.Render(part))
		}
	}
	return lines
}
