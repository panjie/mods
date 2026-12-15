package app

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	toolregistry "github.com/panjie/mods/internal/tools"
	"github.com/panjie/mods/internal/ui"
)

const (
	maxInteractionHeadlineLines = 2
	maxMultiLineQuestionLines   = 40
	maxMultilineTextareaHeight  = 5
	customSelectLabel           = "Other (type custom answer)…"
)

// userInputPrompt owns the interaction state and rendering for one active
// request_user_input dialog, isolating each input kind from the others.
type userInputPrompt interface {
	handleKey(msg tea.KeyMsg) (done bool, result userInputResult, cmd tea.Cmd)
	paste(content string) tea.Cmd
	editable() bool
	focusIndex() int
	inCustomInput() bool
	render(panel interactionPanel, innerWidth, maxHeight int, styles ui.InteractionStyles, width int) ui.CursorView
}

func newUserInputPrompt(req toolregistry.UserInputRequest, nerd bool) (userInputPrompt, tea.Cmd) {
	switch req.Kind {
	case "form":
		return newFormInputPrompt(req, nerd)
	case "select":
		return newSelectInputPrompt(req), nil
	case "multiselect":
		return newMultiSelectInputPrompt(req, nerd), nil
	case "secret":
		return newTextInputPrompt(true, false, "", "")
	default:
		return newTextInputPrompt(false, req.Multiline, req.Default, req.Placeholder)
	}
}

func newTextinputSecret() textinput.Model {
	ti := textinput.New()
	ti.EchoMode = textinput.EchoPassword
	ti.EchoCharacter = '•'
	ti.Placeholder = "Enter secret"
	ti.Prompt = ""
	ti.SetVirtualCursor(false)
	return ti
}

func newTextareaSingleLine(multiline bool) textarea.Model {
	ta := textarea.New()
	ta.Prompt = ""
	ta.ShowLineNumbers = false
	ta.SetHeight(1)
	ta.SetVirtualCursor(false)
	// The default cursor-line style paints a solid background across the
	// whole line; interaction panels style inputs themselves, so drop it.
	styles := ta.Styles()
	styles.Focused.CursorLine = lipgloss.NewStyle()
	styles.Blurred.CursorLine = lipgloss.NewStyle()
	ta.SetStyles(styles)
	if multiline {
		ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("ctrl+j"), key.WithHelp("ctrl+j", "new line"))
	} else {
		ta.KeyMap.InsertNewline = key.NewBinding(key.WithDisabled())
	}
	return ta
}

func syncTextareaHeight(ta *textarea.Model, multiline bool, maxLines int) {
	if !multiline {
		ta.SetHeight(1)
		return
	}
	if maxLines <= 0 {
		maxLines = maxMultilineTextareaHeight
	}
	lines := strings.Count(ta.Value(), "\n") + 1
	ta.SetHeight(min(max(1, lines), min(maxMultilineTextareaHeight, maxLines)))
}

func growTextareaForInput(ta *textarea.Model, multiline bool, extraLines, maxLines int) {
	if !multiline {
		return
	}
	if maxLines <= 0 {
		maxLines = maxMultilineTextareaHeight
	}
	lines := strings.Count(ta.Value(), "\n") + 1 + extraLines
	target := min(max(1, lines), min(maxMultilineTextareaHeight, maxLines))
	if target > ta.Height() {
		ta.SetHeight(target)
	}
}

func renderPrefixedTextarea(ta *textarea.Model, firstPrefix, contPrefix string, contentWidth int, style lipgloss.Style) ui.CursorView {
	ta.SetWidth(max(1, contentWidth))
	rawLines := strings.Split(ta.View(), "\n")
	for i := range rawLines {
		if i == 0 {
			rawLines[i] = firstPrefix + rawLines[i]
		} else {
			rawLines[i] = contPrefix + rawLines[i]
		}
	}
	return ui.NewCursorView(strings.Join(rawLines, "\n"), ta.Cursor()).
		Translate(lipgloss.Width(firstPrefix), 0).
		InStyle(style)
}

// choiceListModel manages cursor navigation, digit jumping, and sliding-window
// scrolling for any vertical list of choices.
type choiceListModel struct {
	count       int
	cursor      int
	windowStart int
}

func (c *choiceListModel) move(delta int) {
	if c.count <= 0 {
		return
	}
	c.cursor = (c.cursor + delta + c.count) % c.count
}

func (c *choiceListModel) jumpDigit(keyStr string) (int, bool) {
	if c.count <= 0 || len(keyStr) != 1 {
		return -1, false
	}
	ch := keyStr[0]
	var idx int
	switch {
	case ch >= '1' && ch <= '9':
		idx = int(ch - '1')
	case ch == '0':
		idx = 9
	default:
		return -1, false
	}
	if idx >= c.count {
		return -1, false
	}
	c.cursor = idx
	return idx, true
}

func (c *choiceListModel) visibleRange(maxItems int) (start, end int) {
	if c.count <= 0 {
		return 0, 0
	}
	if maxItems <= 0 || maxItems >= c.count {
		c.windowStart = 0
		return 0, c.count
	}
	if c.cursor < c.windowStart {
		c.windowStart = c.cursor
	}
	if c.cursor >= c.windowStart+maxItems {
		c.windowStart = c.cursor - maxItems + 1
	}
	if c.windowStart > c.count-maxItems {
		c.windowStart = c.count - maxItems
	}
	if c.windowStart < 0 {
		c.windowStart = 0
	}
	return c.windowStart, min(c.count, c.windowStart+maxItems)
}

func formatChoiceNumber(index, total int) string {
	if total >= 10 {
		return fmt.Sprintf("%2d.", index+1)
	}
	return fmt.Sprintf("%d.", index+1)
}

func choiceJumpKeyHint(total int) string {
	if total <= 1 {
		return ""
	}
	if total >= 10 {
		return "1-9/0"
	}
	return fmt.Sprintf("1-%d", total)
}

// renderWindowedChoices renders stacked choice actions constrained to maxLines
// (if > 0), keeping the focused item visible and adding quiet scroll hints when
// items are hidden above or below the window.
func renderWindowedChoices(list *choiceListModel, items []interactionAction, innerWidth, maxLines int, styles ui.InteractionStyles) []string {
	if len(items) == 0 {
		return nil
	}
	rendered := make([][]string, len(items))
	totalLines := 0
	for i, item := range items {
		lines := ui.RenderStackedInteractionAction(styles, innerWidth, item)
		rendered[i] = lines
		totalLines += len(lines)
	}
	if maxLines <= 0 || totalLines <= maxLines {
		out := make([]string, 0, totalLines)
		for _, lines := range rendered {
			out = append(out, lines...)
		}
		return out
	}
	// Reserve up to 2 lines for "↑ N more" / "↓ N more" scroll markers.
	budget := max(1, maxLines-2)
	start := list.windowStart
	if start < 0 || start >= len(items) {
		start = 0
	}
	if list.cursor < start {
		start = list.cursor
	}
	// Advance start until the focused item fits in budget.
	for start < list.cursor {
		used := 0
		for i := start; i <= list.cursor; i++ {
			used += len(rendered[i])
		}
		if used <= budget {
			break
		}
		start++
	}
	end := start
	used := 0
	for end < len(items) {
		if end > start && used+len(rendered[end]) > budget {
			break
		}
		used += len(rendered[end])
		end++
	}
	// Backfill earlier items if space remains above start.
	for start > 0 && used+len(rendered[start-1]) <= budget {
		start--
		used += len(rendered[start])
	}
	list.windowStart = start

	out := make([]string, 0, used+2)
	if start > 0 {
		out = append(out, "  "+styles.Muted.Render(fmt.Sprintf("↑ %d more", start)))
	}
	for i := start; i < end; i++ {
		out = append(out, rendered[i]...)
	}
	if end < len(items) {
		out = append(out, "  "+styles.Muted.Render(fmt.Sprintf("↓ %d more", len(items)-end)))
	}
	return out
}

// isGenericOtherOption reports whether a model-provided trailing option is a
// bare "Other" placeholder that would duplicate the local inline custom-answer
// entry.
func isGenericOtherOption(option string) bool {
	s := strings.TrimSpace(option)
	s = strings.TrimRight(s, ".…")
	s = strings.TrimSpace(s)
	switch strings.ToLower(s) {
	case "other", "其他", "其它":
		return true
	default:
		return false
	}
}

// textInputPrompt handles kind="text" and kind="secret".
type textInputPrompt struct {
	secretMode bool
	multiline  bool
	text       textarea.Model
	secret     textinput.Model
	missing    bool
}

func newTextInputPrompt(secretMode, multiline bool, defaultVal, placeholder string) (*textInputPrompt, tea.Cmd) {
	p := &textInputPrompt{secretMode: secretMode, multiline: multiline}
	if secretMode {
		p.secret = newTextinputSecret()
		return p, p.secret.Focus()
	}
	p.text = newTextareaSingleLine(multiline)
	p.text.Placeholder = placeholder
	if defaultVal != "" {
		p.text.SetValue(defaultVal)
		p.text.CursorEnd()
		syncTextareaHeight(&p.text, multiline, maxMultilineTextareaHeight)
	}
	return p, p.text.Focus()
}

func (p *textInputPrompt) editable() bool      { return true }
func (p *textInputPrompt) focusIndex() int     { return 0 }
func (p *textInputPrompt) inCustomInput() bool { return false }

func (p *textInputPrompt) paste(content string) tea.Cmd {
	p.missing = false
	msg := tea.PasteMsg{Content: content}
	var cmd tea.Cmd
	if p.secretMode {
		p.secret, cmd = p.secret.Update(msg)
	} else {
		growTextareaForInput(&p.text, p.multiline, strings.Count(content, "\n"), maxMultilineTextareaHeight)
		p.text, cmd = p.text.Update(msg)
		syncTextareaHeight(&p.text, p.multiline, maxMultilineTextareaHeight)
	}
	return cmd
}

func (p *textInputPrompt) handleKey(msg tea.KeyMsg) (bool, userInputResult, tea.Cmd) {
	if msg.String() == "enter" {
		value := strings.TrimSpace(p.text.Value())
		if p.secretMode {
			value = strings.TrimSpace(p.secret.Value())
		}
		if value == "" {
			p.missing = true
			return false, userInputResult{}, nil
		}
		return true, userInputResult{value: value}, nil
	}
	p.missing = false
	var cmd tea.Cmd
	if p.secretMode {
		p.secret, cmd = p.secret.Update(msg)
	} else {
		if msg.String() == "ctrl+j" {
			growTextareaForInput(&p.text, p.multiline, 1, maxMultilineTextareaHeight)
		}
		p.text, cmd = p.text.Update(msg)
		syncTextareaHeight(&p.text, p.multiline, maxMultilineTextareaHeight)
	}
	return false, userInputResult{}, cmd
}

func (p *textInputPrompt) render(panel interactionPanel, innerWidth, maxHeight int, styles ui.InteractionStyles, width int) ui.CursorView {
	contentWidth := max(1, innerWidth-styles.Input.GetHorizontalFrameSize()-2)
	var input ui.CursorView
	if p.secretMode {
		// textinput renders an additional cursor cell when the value is
		// non-empty and the cursor is at the end. Reserve that cell so typing
		// cannot wrap the input row and push the action row downward.
		p.secret.SetWidth(max(1, contentWidth-1))
		input = ui.NewCursorView("› "+p.secret.View(), p.secret.Cursor()).Translate(2, 0).InStyle(styles.Input)
		panel.Actions = []interactionAction{{Key: "Ctrl+V", Label: "Paste"}, {Key: "Enter", Label: "Submit"}, {Key: "Esc", Label: "Cancel"}}
	} else {
		availLines := maxMultilineTextareaHeight
		if maxHeight > 0 {
			availLines = max(1, min(maxMultilineTextareaHeight, maxHeight-6))
		}
		syncTextareaHeight(&p.text, p.multiline, availLines)
		input = renderPrefixedTextarea(&p.text, "› ", "  ", contentWidth, styles.Input)
		actions := []interactionAction{{Key: "Enter", Label: "Submit"}, {Key: "Esc", Label: "Cancel"}}
		if p.multiline {
			actions = append([]interactionAction{{Key: "Ctrl+J", Label: "New line"}}, actions...)
		}
		panel.Actions = actions
	}
	panel.Body = []string{"", input.Content}
	if p.missing {
		panel.Body = append(panel.Body, "  "+styles.Warning.Render("Enter a value before submitting"))
	}
	panel.Cursor = input.Cursor
	panel.CursorBody = 1
	return ui.RenderInteractionPanelView(styles, width, panel)
}

// selectInputPrompt handles kind="select" with numbered options, optional
// inline custom-answer editing (preserving option context and draft text), and
// sliding-window height adaptation.
type selectInputPrompt struct {
	options       []string
	allowCustom   bool
	list          choiceListModel
	customInput   bool
	customText    textarea.Model
	customReady   bool
	customMissing bool
}

func newSelectInputPrompt(req toolregistry.UserInputRequest) *selectInputPrompt {
	allowCustom := req.AllowsCustom()
	opts := append([]string(nil), req.Options...)
	if allowCustom && len(opts) > 1 && isGenericOtherOption(opts[len(opts)-1]) {
		opts = opts[:len(opts)-1]
	}
	total := len(opts)
	if allowCustom {
		total++
	}
	initial := 0
	if req.Default != "" {
		for i, opt := range opts {
			if opt == req.Default {
				initial = i
				break
			}
		}
	}
	return &selectInputPrompt{
		options:     opts,
		allowCustom: allowCustom,
		list:        choiceListModel{count: total, cursor: initial},
	}
}

func (p *selectInputPrompt) editable() bool      { return p.customInput }
func (p *selectInputPrompt) focusIndex() int     { return p.list.cursor }
func (p *selectInputPrompt) inCustomInput() bool { return p.customInput }

func (p *selectInputPrompt) ensureCustomEditor() {
	if p.customReady {
		return
	}
	p.customText = newTextareaSingleLine(false)
	p.customText.Placeholder = "Type your answer"
	p.customReady = true
}

func (p *selectInputPrompt) paste(content string) tea.Cmd {
	if !p.customInput {
		return nil
	}
	p.customMissing = false
	var cmd tea.Cmd
	p.customText, cmd = p.customText.Update(tea.PasteMsg{Content: content})
	return cmd
}

func (p *selectInputPrompt) handleKey(msg tea.KeyMsg) (bool, userInputResult, tea.Cmd) {
	if p.customInput {
		switch msg.String() {
		case "esc":
			p.customInput = false
			p.customMissing = false
			p.customText.Blur()
			return false, userInputResult{}, nil
		case "shift+tab":
			p.customInput = false
			p.customMissing = false
			p.customText.Blur()
			p.list.move(-1)
			return false, userInputResult{}, nil
		case "enter":
			if value := strings.TrimSpace(p.customText.Value()); value != "" {
				return true, userInputResult{value: value}, nil
			}
			p.customMissing = true
			return false, userInputResult{}, nil
		}
		p.customMissing = false
		var cmd tea.Cmd
		p.customText, cmd = p.customText.Update(msg)
		return false, userInputResult{}, cmd
	}

	if _, ok := p.list.jumpDigit(msg.String()); ok {
		return false, userInputResult{}, nil
	}
	switch msg.String() {
	case "up", "k", "shift+tab":
		p.list.move(-1)
	case "down", "j", "tab":
		p.list.move(1)
	case "enter", " ", "space":
		if p.list.cursor < len(p.options) {
			return true, userInputResult{value: p.options[p.list.cursor]}, nil
		}
		if p.allowCustom {
			p.customInput = true
			p.customMissing = false
			p.ensureCustomEditor()
			return false, userInputResult{}, p.customText.Focus()
		}
	}
	return false, userInputResult{}, nil
}

func (p *selectInputPrompt) render(panel interactionPanel, innerWidth, maxHeight int, styles ui.InteractionStyles, width int) ui.CursorView {
	total := p.list.count
	items := make([]interactionAction, 0, total)
	for i, option := range p.options {
		items = append(items, interactionAction{
			Key:      formatChoiceNumber(i, total),
			Label:    option,
			Selected: i == p.list.cursor,
			MutedKey: i != p.list.cursor,
		})
	}
	if p.allowCustom {
		items = append(items, interactionAction{
			Key:      formatChoiceNumber(len(p.options), total),
			Label:    customSelectLabel,
			Selected: p.list.cursor == len(p.options),
			MutedKey: p.list.cursor != len(p.options),
		})
	}

	if p.customInput {
		panel.Actions = []interactionAction{{Key: "Enter", Label: "Submit"}, {Key: "Esc", Label: "Back"}}
	} else {
		actions := []interactionAction{{Key: "↑ ↓", Label: "Move"}}
		if jump := choiceJumpKeyHint(total); jump != "" {
			actions = append(actions, interactionAction{Key: jump, Label: "Jump"})
		}
		actions = append(actions, interactionAction{Key: "Enter", Label: "Confirm"}, interactionAction{Key: "Esc", Label: "Cancel"})
		panel.Actions = actions
	}

	choiceBudget := computeChoiceLineBudget(panel, innerWidth, maxHeight, styles, width)
	if p.customInput && choiceBudget > 0 {
		// Reserve lines for the inline custom editor (and optional warning).
		reserve := 1
		if p.customMissing {
			reserve++
		}
		choiceBudget = max(1, choiceBudget-reserve)
	}
	choiceLines := renderWindowedChoices(&p.list, items, innerWidth, choiceBudget, styles)

	body := make([]string, 0, len(choiceLines)+3)
	body = append(body, "")
	body = append(body, choiceLines...)
	if p.customInput {
		indentWidth := 2 + lipgloss.Width(formatChoiceNumber(len(p.options), total)) + 1
		indent := strings.Repeat(" ", indentWidth)
		editorPrefix := indent + styles.Cursor.Render("›") + " "
		prefixWidth := indentWidth + 2
		contentWidth := max(1, innerWidth-prefixWidth)
		p.customText.SetWidth(contentWidth)
		editorView := ui.NewCursorView(p.customText.View(), p.customText.Cursor()).
			InStyle(formEditorStyle(styles)).
			Translate(prefixWidth, 0)
		panel.Cursor = editorView.Cursor
		panel.CursorBody = len(body)
		body = append(body, editorPrefix+editorView.Content)
		if p.customMissing {
			body = append(body, indent+"  "+styles.Warning.Render("Enter a value before submitting"))
		}
	}
	panel.Body = body
	return ui.RenderInteractionPanelView(styles, width, panel)
}

// multiSelectInputPrompt handles kind="multiselect" without a virtual
// "Select all" row at index 0. Users toggle with Space or 1-9, select/clear
// all with A, and see a live count plus an explicit warning on empty submit.
type multiSelectInputPrompt struct {
	options      []string
	list         choiceListModel
	checked      []bool
	nerd         bool
	emptyWarning bool
}

func newMultiSelectInputPrompt(req toolregistry.UserInputRequest, nerd bool) *multiSelectInputPrompt {
	return &multiSelectInputPrompt{
		options: append([]string(nil), req.Options...),
		list:    choiceListModel{count: len(req.Options)},
		checked: make([]bool, len(req.Options)),
		nerd:    nerd,
	}
}

func (p *multiSelectInputPrompt) editable() bool      { return false }
func (p *multiSelectInputPrompt) focusIndex() int     { return p.list.cursor }
func (p *multiSelectInputPrompt) inCustomInput() bool { return false }
func (p *multiSelectInputPrompt) paste(string) tea.Cmd {
	return nil
}

func (p *multiSelectInputPrompt) checkedCount() int {
	n := 0
	for _, c := range p.checked {
		if c {
			n++
		}
	}
	return n
}

func (p *multiSelectInputPrompt) toggleAll() {
	selectAll := p.checkedCount() < len(p.checked)
	for i := range p.checked {
		p.checked[i] = selectAll
	}
}

func (p *multiSelectInputPrompt) selectedValues() []string {
	values := make([]string, 0, len(p.options))
	for i, option := range p.options {
		if i < len(p.checked) && p.checked[i] {
			values = append(values, option)
		}
	}
	return values
}

func (p *multiSelectInputPrompt) handleKey(msg tea.KeyMsg) (bool, userInputResult, tea.Cmd) {
	p.emptyWarning = false
	if idx, ok := p.list.jumpDigit(msg.String()); ok {
		p.checked[idx] = !p.checked[idx]
		return false, userInputResult{}, nil
	}
	switch msg.String() {
	case "up", "k", "shift+tab":
		p.list.move(-1)
	case "down", "j", "tab":
		p.list.move(1)
	case " ", "space":
		if p.list.cursor >= 0 && p.list.cursor < len(p.checked) {
			p.checked[p.list.cursor] = !p.checked[p.list.cursor]
		}
	case "a", "A":
		p.toggleAll()
	case "enter":
		values := p.selectedValues()
		if len(values) == 0 {
			p.emptyWarning = true
			return false, userInputResult{}, nil
		}
		return true, userInputResult{values: values}, nil
	}
	return false, userInputResult{}, nil
}

func (p *multiSelectInputPrompt) render(panel interactionPanel, innerWidth, maxHeight int, styles ui.InteractionStyles, width int) ui.CursorView {
	selectedCount := p.checkedCount()
	panel.Meta = fmt.Sprintf("%d/%d selected", selectedCount, len(p.options))

	on, off := "[x]", "[ ]"
	if p.nerd {
		on, off = ui.NerdCheckOn, ui.NerdCheckOff
	}
	total := len(p.options)
	items := make([]interactionAction, 0, total)
	for i, option := range p.options {
		checked := i < len(p.checked) && p.checked[i]
		marker := off
		if checked {
			marker = on
		}
		items = append(items, interactionAction{
			Key:      formatChoiceNumber(i, total) + " " + marker,
			Label:    option,
			Selected: i == p.list.cursor,
			Checked:  checked,
			MutedKey: !checked,
		})
	}

	toggleKey := "Space"
	if jump := choiceJumpKeyHint(total); jump != "" {
		toggleKey = "Space/" + jump
	}
	allLabel := "Select all"
	if selectedCount == len(p.options) && len(p.options) > 0 {
		allLabel = "Clear all"
	}
	panel.Actions = []interactionAction{
		{Key: "↑ ↓", Label: "Move"},
		{Key: toggleKey, Label: "Toggle"},
		{Key: "A", Label: allLabel},
		{Key: "Enter", Label: "Submit"},
		{Key: "Esc", Label: "Cancel"},
	}

	choiceBudget := computeChoiceLineBudget(panel, innerWidth, maxHeight, styles, width)
	if p.emptyWarning && choiceBudget > 0 {
		choiceBudget = max(1, choiceBudget-1)
	}
	choiceLines := renderWindowedChoices(&p.list, items, innerWidth, choiceBudget, styles)

	body := make([]string, 0, len(choiceLines)+2)
	body = append(body, "")
	body = append(body, choiceLines...)
	if p.emptyWarning {
		body = append(body, "  "+styles.Warning.Render("Select at least one option (Space to toggle)"))
	}
	panel.Body = body
	return ui.RenderInteractionPanelView(styles, width, panel)
}

// computeChoiceLineBudget estimates how many terminal rows remain for stacked
// choices inside maxHeight after accounting for the panel frame, title,
// headline, rows, and action footer. Returns 0 when unconstrained.
func computeChoiceLineBudget(panel interactionPanel, _ int, maxHeight int, styles ui.InteractionStyles, width int) int {
	if maxHeight <= 0 {
		return 0
	}
	chrome := panel
	chrome.Body = nil
	chrome.Choices = nil
	chrome.Cursor = nil
	overhead := lipgloss.Height(ui.RenderInteractionPanel(styles, width, chrome)) + 1 // +1 for spacer before choices
	return max(3, maxHeight-overhead)
}

// clampInteractionHeadline bounds a model-supplied headline to maxLines
// wrapped lines with an ellipsis, so an overlong question cannot flood the
// panel (validation caps it too; this is defense in depth).
func clampInteractionHeadline(headline string, width, maxLines int) string {
	if headline == "" || width <= 1 || maxLines <= 0 {
		return headline
	}
	lines := strings.Split(ansi.Hardwrap(headline, width, false), "\n")
	if len(lines) <= maxLines {
		return headline
	}
	lines = lines[:maxLines]
	last := len(lines) - 1
	if lipgloss.Width(lines[last]) < width-1 {
		lines[last] += "…"
	} else {
		lines[last] = ansi.Truncate(lines[last], width-1, "…")
	}
	return strings.Join(lines, "\n")
}
