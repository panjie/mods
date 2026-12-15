package app

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	toolregistry "github.com/panjie/mods/internal/tools"
	"github.com/panjie/mods/internal/ui"
)

const (
	formLabelColMin             = 8
	formLabelColMax             = 24
	formExpandedChoiceMaxLines  = 6
	formMultilineFieldMaxHeight = 4
)

// userFormFieldState holds the per-field editor for one field of a kind=form
// request. Only the editor matching Field.Kind is populated.
type userFormFieldState struct {
	field   toolregistry.UserInputField
	text    textarea.Model
	secret  textinput.Model
	choice  choiceListModel
	checked []bool
}

// formInputPrompt handles kind="form" with text, secret, select, and
// multiselect fields. Focused select/multiselect fields expand inline so all
// options are visible; Enter advances through fields and submits on the last
// field (or via Ctrl+S from any field).
type formInputPrompt struct {
	fields     []userFormFieldState
	focus      int
	missingKey string
	nerd       bool
}

func newFormInputPrompt(req toolregistry.UserInputRequest, nerd bool) (*formInputPrompt, tea.Cmd) {
	p := &formInputPrompt{
		fields: make([]userFormFieldState, len(req.Fields)),
		nerd:   nerd,
	}
	for i, f := range req.Fields {
		state := userFormFieldState{field: f}
		switch f.Kind {
		case "secret":
			state.secret = newTextinputSecret()
		case "select":
			initial := 0
			if f.Default != "" {
				for idx, opt := range f.Options {
					if opt == f.Default {
						initial = idx
						break
					}
				}
			}
			state.choice = choiceListModel{count: len(f.Options), cursor: initial}
		case "multiselect":
			state.choice = choiceListModel{count: len(f.Options)}
			state.checked = make([]bool, len(f.Options))
		default:
			state.text = newTextareaSingleLine(f.Multiline)
			state.text.Placeholder = f.Placeholder
			if f.Default != "" {
				state.text.SetValue(f.Default)
				state.text.CursorEnd()
				syncTextareaHeight(&state.text, f.Multiline, formMultilineFieldMaxHeight)
			}
		}
		p.fields[i] = state
	}
	return p, p.focusEditor(0)
}

func (p *formInputPrompt) editable() bool {
	if len(p.fields) == 0 {
		return false
	}
	k := p.fields[p.focus].field.Kind
	return k != "select" && k != "multiselect"
}

func (p *formInputPrompt) focusIndex() int     { return p.focus }
func (p *formInputPrompt) inCustomInput() bool { return false }

func (p *formInputPrompt) focusEditor(i int) tea.Cmd {
	if i < 0 || i >= len(p.fields) {
		return nil
	}
	var focusCmd tea.Cmd
	for j := range p.fields {
		switch p.fields[j].field.Kind {
		case "secret":
			if j == i {
				focusCmd = p.fields[j].secret.Focus()
			} else {
				p.fields[j].secret.Blur()
			}
		case "text":
			if j == i {
				focusCmd = p.fields[j].text.Focus()
			} else {
				p.fields[j].text.Blur()
			}
		}
	}
	return focusCmd
}

func (p *formInputPrompt) moveFocus(delta int) tea.Cmd {
	if len(p.fields) == 0 {
		return nil
	}
	p.missingKey = ""
	p.focus = (p.focus + delta + len(p.fields)) % len(p.fields)
	return p.focusEditor(p.focus)
}

func (p *formInputPrompt) paste(content string) tea.Cmd {
	if !p.editable() {
		return nil
	}
	p.missingKey = ""
	msg := tea.PasteMsg{Content: content}
	field := &p.fields[p.focus]
	var cmd tea.Cmd
	if field.field.Kind == "secret" {
		field.secret, cmd = field.secret.Update(msg)
	} else {
		growTextareaForInput(&field.text, field.field.Multiline, strings.Count(content, "\n"), formMultilineFieldMaxHeight)
		field.text, cmd = field.text.Update(msg)
		syncTextareaHeight(&field.text, field.field.Multiline, formMultilineFieldMaxHeight)
	}
	return cmd
}

func (p *formInputPrompt) handleKey(msg tea.KeyMsg) (bool, userInputResult, tea.Cmd) {
	if len(p.fields) == 0 {
		return false, userInputResult{}, nil
	}
	switch msg.String() {
	case "tab":
		return false, userInputResult{}, p.moveFocus(1)
	case "shift+tab":
		return false, userInputResult{}, p.moveFocus(-1)
	case "ctrl+s":
		return p.trySubmit()
	case "enter":
		// On non-last fields, Enter validates the current field and advances
		// instead of silently submitting unvisited select fields.
		if p.focus < len(p.fields)-1 {
			if p.fieldMissing(p.focus) {
				p.missingKey = p.fields[p.focus].field.Key
				return false, userInputResult{}, nil
			}
			return false, userInputResult{}, p.moveFocus(1)
		}
		return p.trySubmit()
	}

	p.missingKey = ""
	state := &p.fields[p.focus]
	var cmd tea.Cmd
	switch state.field.Kind {
	case "secret":
		switch msg.String() {
		case "up":
			if len(p.fields) > 1 {
				return false, userInputResult{}, p.moveFocus(-1)
			}
		case "down":
			if len(p.fields) > 1 {
				return false, userInputResult{}, p.moveFocus(1)
			}
		}
		state.secret, cmd = state.secret.Update(msg)
	case "select":
		if _, ok := state.choice.jumpDigit(msg.String()); ok {
			return false, userInputResult{}, nil
		}
		switch msg.String() {
		case "left", "up", "k":
			state.choice.move(-1)
		case "right", "down", "j":
			state.choice.move(1)
		}
	case "multiselect":
		if idx, ok := state.choice.jumpDigit(msg.String()); ok {
			state.checked[idx] = !state.checked[idx]
			return false, userInputResult{}, nil
		}
		switch msg.String() {
		case "up", "k":
			state.choice.move(-1)
		case "down", "j":
			state.choice.move(1)
		case " ", "space":
			if state.choice.cursor >= 0 && state.choice.cursor < len(state.checked) {
				state.checked[state.choice.cursor] = !state.checked[state.choice.cursor]
			}
		case "a", "A":
			selectAll := formMultiCheckedCount(state) < len(state.checked)
			for i := range state.checked {
				state.checked[i] = selectAll
			}
		}
	default: // text
		if !state.field.Multiline && len(p.fields) > 1 {
			switch msg.String() {
			case "up":
				return false, userInputResult{}, p.moveFocus(-1)
			case "down":
				return false, userInputResult{}, p.moveFocus(1)
			}
		}
		if msg.String() == "ctrl+j" {
			growTextareaForInput(&state.text, state.field.Multiline, 1, formMultilineFieldMaxHeight)
		}
		state.text, cmd = state.text.Update(msg)
		syncTextareaHeight(&state.text, state.field.Multiline, formMultilineFieldMaxHeight)
	}
	return false, userInputResult{}, cmd
}

func (p *formInputPrompt) trySubmit() (bool, userInputResult, tea.Cmd) {
	values := make(map[string]string, len(p.fields))
	var multi map[string][]string
	for i := range p.fields {
		if p.fieldMissing(i) {
			p.missingKey = p.fields[i].field.Key
			p.focus = i
			return false, userInputResult{}, p.focusEditor(i)
		}
		field := p.fields[i].field
		if field.Kind == "multiselect" {
			if multi == nil {
				multi = make(map[string][]string)
			}
			multi[field.Key] = formMultiValues(&p.fields[i])
		} else {
			values[field.Key] = p.fieldValue(i)
		}
	}
	p.missingKey = ""
	return true, userInputResult{form: values, formMulti: multi}, nil
}

func (p *formInputPrompt) fieldMissing(i int) bool {
	if i < 0 || i >= len(p.fields) {
		return false
	}
	if p.fields[i].field.Optional {
		return false
	}
	if p.fields[i].field.Kind == "multiselect" {
		return formMultiCheckedCount(&p.fields[i]) == 0
	}
	return p.fieldValue(i) == ""
}

func (p *formInputPrompt) fieldValue(i int) string {
	if i < 0 || i >= len(p.fields) {
		return ""
	}
	state := &p.fields[i]
	switch state.field.Kind {
	case "secret":
		return strings.TrimSpace(state.secret.Value())
	case "select":
		return formSelectCurrent(state)
	default:
		return strings.TrimSpace(state.text.Value())
	}
}

func formSelectCurrent(state *userFormFieldState) string {
	if len(state.field.Options) > 0 && state.choice.cursor >= 0 && state.choice.cursor < len(state.field.Options) {
		return state.field.Options[state.choice.cursor]
	}
	return ""
}

func formMultiCheckedCount(state *userFormFieldState) int {
	n := 0
	for _, c := range state.checked {
		if c {
			n++
		}
	}
	return n
}

func formMultiValues(state *userFormFieldState) []string {
	values := make([]string, 0, len(state.field.Options))
	for i, opt := range state.field.Options {
		if i < len(state.checked) && state.checked[i] {
			values = append(values, opt)
		}
	}
	return values
}

// formLabelColumn sizes the inline label column from the actual labels,
// clamped so short forms stay compact, medium labels stay inline on wide
// terminals, and narrow terminals still leave room for the value column.
func formLabelColumn(fields []userFormFieldState, innerWidth int) int {
	maxWidth := 0
	for i := range fields {
		if w := lipgloss.Width(fields[i].field.Label); w > maxWidth {
			maxWidth = w
		}
	}
	colCap := formLabelColMax
	if innerWidth > 0 {
		colCap = min(colCap, max(formLabelColMin, innerWidth/3))
	}
	return min(max(maxWidth, formLabelColMin), colCap)
}

func (p *formInputPrompt) render(panel interactionPanel, innerWidth, maxHeight int, styles ui.InteractionStyles, width int) ui.CursorView {
	if len(p.fields) > 1 {
		panel.Meta = fmt.Sprintf("Field %d/%d", p.focus+1, len(p.fields))
	}
	labelCol := formLabelColumn(p.fields, innerWidth)
	choiceMaxLines := formExpandedChoiceMaxLines
	if maxHeight > 0 {
		// Leave room for chrome + other fields' single-line rows.
		avail := maxHeight - 7 - max(0, len(p.fields)-1)
		choiceMaxLines = max(3, min(formExpandedChoiceMaxLines, avail))
	}
	body := make([]string, 0, len(p.fields)*2+choiceMaxLines+1)
	// Separate the question headline from the form fields with a blank row.
	body = append(body, "")
	var cursor *tea.Cursor
	cursorBody := -1
	for i := range p.fields {
		state := &p.fields[i]
		focused := i == p.focus
		missing := p.missingKey != "" && state.field.Key == p.missingKey
		lines, lineCursor, cursorLine := renderFormField(state, focused, missing, p.nerd, innerWidth, labelCol, choiceMaxLines, styles)
		if lineCursor != nil {
			cursor = lineCursor
			cursorBody = len(body) + cursorLine
		}
		body = append(body, lines...)
	}
	panel.Body = body
	panel.Cursor = cursor
	panel.CursorBody = cursorBody

	enterLabel := "Submit"
	if p.focus < len(p.fields)-1 {
		enterLabel = "Next"
	}
	var actions []interactionAction
	if len(p.fields) > 0 {
		field := p.fields[p.focus].field
		switch field.Kind {
		case "select":
			actions = append(actions, interactionAction{Key: "↑ ↓", Label: "Choose"})
		case "multiselect":
			actions = append(actions, interactionAction{Key: "↑ ↓", Label: "Move"}, interactionAction{Key: "Space", Label: "Toggle"}, interactionAction{Key: "A", Label: "All"})
		case "secret":
			actions = append(actions, interactionAction{Key: "Ctrl+V", Label: "Paste"})
		default:
			if field.Multiline {
				actions = append(actions, interactionAction{Key: "Ctrl+J", Label: "New line"})
			}
		}
	}
	if len(p.fields) > 1 {
		actions = append(actions, interactionAction{Key: "Tab/Shift+Tab", Label: "Move"})
	}
	actions = append(actions, interactionAction{Key: "Enter", Label: enterLabel}, interactionAction{Key: "Esc", Label: "Cancel"})
	panel.Actions = actions
	return ui.RenderInteractionPanelView(styles, width, panel)
}

func renderFormField(state *userFormFieldState, focused, missing, nerd bool, innerWidth, labelCol, choiceMaxLines int, styles ui.InteractionStyles) ([]string, *tea.Cursor, int) {
	label := state.field.Label
	// Choice fields expand inline beneath their label when focused so all
	// options are immediately readable without blind left/right cycling.
	if focused && (state.field.Kind == "select" || state.field.Kind == "multiselect") {
		return renderFormExpandedChoice(state, missing, nerd, innerWidth, choiceMaxLines, styles), nil, -1
	}

	stacked := lipgloss.Width(label) > labelCol
	requiredSuffix := formRequiredSuffix(missing, styles)
	if stacked {
		return renderFormStackedField(state, focused, missing, innerWidth, requiredSuffix, styles)
	}

	unfocusedPrefix := styles.Label.Render(padFormLabel(label, labelCol)) + "   "
	focusedPrefix := padFormLabel(label, labelCol) + " " + styles.Cursor.Render("›") + " "
	contPrefix := strings.Repeat(" ", labelCol+3)

	switch state.field.Kind {
	case "secret":
		if focused {
			return renderFormSecretEditor(&state.secret, focusedPrefix, 0, innerWidth, styles, requiredSuffix)
		}
		value := renderMaskedValue(state.secret.Value())
		return []string{unfocusedPrefix + renderFormValueSlot(value, "", state.field.Optional, missing, innerWidth-labelCol-3, styles)}, nil, -1
	case "select":
		current := formSelectCurrent(state)
		summary := fmt.Sprintf("▾ %s (%d/%d)", current, state.choice.cursor+1, len(state.field.Options))
		summary = ansi.Truncate(summary, max(1, innerWidth-labelCol-3), "…")
		return []string{unfocusedPrefix + styles.Option.Render(summary)}, nil, -1
	case "multiselect":
		return []string{unfocusedPrefix + renderFormMultiSummary(state, missing, innerWidth-labelCol-3, styles)}, nil, -1
	default: // text
		if focused {
			return renderFormTextEditor(&state.text, state.field.Multiline, focusedPrefix, contPrefix, 0, innerWidth, styles, requiredSuffix)
		}
		val := strings.TrimSpace(state.text.Value())
		return []string{unfocusedPrefix + renderFormValueSlot(val, state.field.Placeholder, state.field.Optional, missing, innerWidth-labelCol-3, styles)}, nil, -1
	}
}

func renderFormStackedField(state *userFormFieldState, focused, missing bool, innerWidth int, requiredSuffix string, styles ui.InteractionStyles) ([]string, *tea.Cursor, int) {
	labelLine := ansi.Truncate(state.field.Label, max(1, innerWidth), "…")
	if focused {
		labelLine = styles.OptionActive.Render(labelLine)
	} else {
		labelLine = styles.Label.Render(labelLine)
	}
	focusedPrefix := "  " + styles.Cursor.Render("›") + " "
	contPrefix := "    "
	unfocusedPrefix := "    "
	valueWidth := max(1, innerWidth-4)
	switch state.field.Kind {
	case "secret":
		if focused {
			lines, cursor, lineOffset := renderFormSecretEditor(&state.secret, focusedPrefix, 1, innerWidth, styles, requiredSuffix)
			return append([]string{labelLine}, lines...), cursor, lineOffset
		}
		value := renderMaskedValue(state.secret.Value())
		return []string{labelLine, unfocusedPrefix + renderFormValueSlot(value, "", state.field.Optional, missing, valueWidth, styles)}, nil, -1
	case "select":
		current := formSelectCurrent(state)
		summary := fmt.Sprintf("▾ %s (%d/%d)", current, state.choice.cursor+1, len(state.field.Options))
		summary = ansi.Truncate(summary, valueWidth, "…")
		return []string{labelLine, unfocusedPrefix + styles.Option.Render(summary)}, nil, -1
	case "multiselect":
		return []string{labelLine, unfocusedPrefix + renderFormMultiSummary(state, missing, valueWidth, styles)}, nil, -1
	default: // text
		if focused {
			lines, cursor, lineOffset := renderFormTextEditor(&state.text, state.field.Multiline, focusedPrefix, contPrefix, 1, innerWidth, styles, requiredSuffix)
			return append([]string{labelLine}, lines...), cursor, lineOffset
		}
		val := strings.TrimSpace(state.text.Value())
		return []string{labelLine, unfocusedPrefix + renderFormValueSlot(val, state.field.Placeholder, state.field.Optional, missing, valueWidth, styles)}, nil, -1
	}
}

func renderFormExpandedChoice(state *userFormFieldState, missing, nerd bool, innerWidth, maxLines int, styles ui.InteractionStyles) []string {
	total := len(state.field.Options)
	meta := fmt.Sprintf("(%d/%d)", state.choice.cursor+1, total)
	if state.field.Kind == "multiselect" {
		meta = fmt.Sprintf("(%d/%d selected)", formMultiCheckedCount(state), total)
	}
	header := state.field.Label + " " + styles.Cursor.Render("›") + " " + styles.Muted.Render(meta)
	if missing {
		header += formRequiredSuffix(true, styles)
	}
	header = ansi.Truncate(header, max(1, innerWidth), "…")

	items := make([]interactionAction, 0, total)
	if state.field.Kind == "select" {
		for i, opt := range state.field.Options {
			items = append(items, interactionAction{
				Key:      formatChoiceNumber(i, total),
				Label:    opt,
				Selected: i == state.choice.cursor,
				MutedKey: i != state.choice.cursor,
			})
		}
	} else {
		on, off := "[x]", "[ ]"
		if nerd {
			on, off = ui.NerdCheckOn, ui.NerdCheckOff
		}
		for i, opt := range state.field.Options {
			checked := i < len(state.checked) && state.checked[i]
			marker := off
			if checked {
				marker = on
			}
			items = append(items, interactionAction{
				Key:      formatChoiceNumber(i, total) + " " + marker,
				Label:    opt,
				Selected: i == state.choice.cursor,
				Checked:  checked,
				MutedKey: !checked,
			})
		}
	}
	choiceWidth := max(1, innerWidth-2)
	choiceLines := renderWindowedChoices(&state.choice, items, choiceWidth, maxLines, styles)
	out := make([]string, 0, len(choiceLines)+1)
	out = append(out, header)
	for _, line := range choiceLines {
		out = append(out, "  "+line)
	}
	return out
}

func renderFormMultiSummary(state *userFormFieldState, missing bool, maxWidth int, styles ui.InteractionStyles) string {
	vals := formMultiValues(state)
	if len(vals) == 0 {
		if missing {
			return styles.Warning.Render("· required")
		}
		hint := "(none selected)"
		if state.field.Optional {
			hint = "(optional)"
		}
		return styles.Muted.Render(ansi.Truncate(hint, max(1, maxWidth), "…"))
	}
	summary := strings.Join(vals, ", ")
	return styles.Option.Render(ansi.Truncate(summary, max(1, maxWidth), "…"))
}

func renderFormTextEditor(editor *textarea.Model, multiline bool, firstPrefix, contPrefix string, lineOffset, innerWidth int, styles ui.InteractionStyles, suffix string) ([]string, *tea.Cursor, int) {
	prefixWidth := lipgloss.Width(firstPrefix)
	suffixWidth := lipgloss.Width(suffix)
	contentWidth := max(1, innerWidth-prefixWidth-suffixWidth)
	syncTextareaHeight(editor, multiline, formMultilineFieldMaxHeight)
	editor.SetWidth(contentWidth)
	rawLines := strings.Split(editor.View(), "\n")
	lines := make([]string, len(rawLines))
	for i, line := range rawLines {
		styled := formEditorStyle(styles).Render(line)
		if i == 0 {
			lines[i] = firstPrefix + styled + suffix
		} else {
			lines[i] = contPrefix + styled
		}
	}
	view := ui.NewCursorView(strings.Join(lines, "\n"), editor.Cursor()).
		Translate(prefixWidth, lineOffset)
	return lines, view.Cursor, lineOffset
}

func renderFormSecretEditor(editor *textinput.Model, prefix string, lineOffset, innerWidth int, styles ui.InteractionStyles, suffix string) ([]string, *tea.Cursor, int) {
	prefixWidth := lipgloss.Width(prefix)
	suffixWidth := lipgloss.Width(suffix)
	contentWidth := max(1, innerWidth-prefixWidth-suffixWidth)
	editor.SetWidth(max(1, contentWidth-1))
	view := ui.NewCursorView(editor.View(), editor.Cursor()).
		InStyle(formEditorStyle(styles)).
		Translate(prefixWidth, lineOffset)
	return []string{prefix + view.Content + suffix}, view.Cursor, lineOffset
}

func formRequiredSuffix(missing bool, styles ui.InteractionStyles) string {
	if !missing {
		return ""
	}
	return " " + styles.Warning.Render("· required")
}

func renderFormValueSlot(value, placeholder string, optional, missing bool, maxWidth int, styles ui.InteractionStyles) string {
	if value == "" && missing {
		return styles.Warning.Render("· required")
	}
	if value != "" {
		// Show first line preview for filled multiline fields.
		preview := strings.ReplaceAll(value, "\n", " ↵ ")
		return styles.Option.Render(ansi.Truncate(preview, max(1, maxWidth), "…"))
	}
	hint := placeholder
	if hint == "" && optional {
		hint = "(optional)"
	}
	return styles.Muted.Render(ansi.Truncate(hint, max(1, maxWidth), "…"))
}

// formEditorStyle renders focused form input content with the input
// foreground only, so the row keeps the panel's base background.
func formEditorStyle(styles ui.InteractionStyles) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(styles.Input.GetForeground())
}

func renderMaskedValue(value string) string {
	if value == "" {
		return ""
	}
	return strings.Repeat("•", utf8.RuneCountInString(value))
}

func padFormLabel(label string, width int) string {
	n := lipgloss.Width(label)
	if n >= width {
		return label
	}
	return label + strings.Repeat(" ", width-n)
}
