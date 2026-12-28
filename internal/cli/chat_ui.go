package cli

import (
	"fmt"
	"os"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	textclipboard "github.com/atotto/clipboard"
	"github.com/charmbracelet/x/ansi"
	"github.com/panjie/mods/internal/clipboard"
	imageutil "github.com/panjie/mods/internal/image"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/ui"
	"golang.org/x/term"
)

const (
	chatDefaultWidth = 80
	chatMinHeight    = 1
	chatMaxHeight    = 8
)

var chatTerminalWidth = func() int {
	width, _, err := term.GetSize(int(os.Stderr.Fd()))
	if err != nil || width <= 0 {
		return chatDefaultWidth
	}
	return width
}

type chatStyles struct {
	interaction ui.InteractionStyles
	userRail    lipgloss.Style
	text        lipgloss.Style
	mutedText   lipgloss.Style
}

func makeChatStyles() chatStyles {
	return makeChatStylesForTheme(ui.StderrIsDark())
}

func makeChatStylesForTheme(isDark bool) chatStyles {
	return makeChatStylesForInteraction(ui.MakeStylesWithTheme(config.Theme, isDark).Interaction)
}

func makeChatStylesForInteraction(interaction ui.InteractionStyles) chatStyles {
	interaction.NerdGlyphs = config.NerdFontGlyphs
	return chatStyles{
		interaction: interaction,
		userRail: lipgloss.NewStyle().
			BorderStyle(lipgloss.NormalBorder()).
			BorderLeft(true).
			BorderForeground(interaction.Palette.Accent).
			PaddingLeft(1),
		text:      interaction.Body,
		mutedText: interaction.Muted,
	}
}

func chatEmblem(nerd bool) string {
	if nerd {
		return ui.NerdSparkle
	}
	return "◆"
}

func chatAttachmentGlyph(kind string, nerd bool) string {
	if !nerd {
		return "◆"
	}
	switch kind {
	case "image":
		return ui.NerdImage
	case "audio":
		return ui.NerdAudio
	case "video":
		return ui.NerdVideo
	default:
		return ui.NerdAttach
	}
}

func renderChatBanner(width int) string {
	styles := makeChatStyles()
	width = normalizedChatWidth(width)
	meta := strings.Trim(strings.TrimSpace(config.API)+" / "+strings.TrimSpace(config.Model), " /")
	if role := strings.TrimSpace(config.Role); role != "" && role != "default" {
		if meta != "" {
			meta += " · "
		}
		meta += role
	}
	lines := []string{styles.interaction.Info.Render(chatEmblem(styles.interaction.NerdGlyphs)) + " " + styles.interaction.Title.Render("mods chat")}
	if meta != "" {
		lines = append(lines, ansi.Wrap(styles.interaction.Meta.Render(meta), width, ""))
	}
	if cwd := chatWorkingDir(); cwd != "" {
		lines = append(lines, ansi.Wrap(styles.interaction.Muted.Render(cwd), width, ""))
	}
	lines = append(lines, styles.interaction.Rule.Render(strings.Repeat("─", width)))
	return strings.Join(lines, "\n")
}

// chatWorkingDir shows the resolved context once at startup. The home
// directory collapses to "~" so the banner stays short on deep paths.
func chatWorkingDir() string {
	if config.HideChatPath {
		return ""
	}
	dir := strings.TrimSpace(config.ResolveWorkingDir().Canonical)
	if dir == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return dir
	}
	if dir == home {
		return "~"
	}
	if strings.HasPrefix(dir, home+string(os.PathSeparator)) {
		return "~" + strings.TrimPrefix(dir, home)
	}
	return dir
}

func normalizedChatWidth(width int) int {
	if width <= 0 {
		width = chatDefaultWidth
	}
	if config.WordWrap > 0 {
		return min(width, config.WordWrap)
	}
	return width
}

func renderChatUser(prompt string) {
	if !IsErrorTTY() {
		return
	}
	styles := makeChatStyles()
	width := normalizedChatWidth(chatTerminalWidth())
	bodyWidth := max(1, width-styles.userRail.GetHorizontalFrameSize())
	if config.WordWrap > 0 {
		prompt = ansi.Hardwrap(prompt, bodyWidth, false)
	}
	body := styles.userRail.Render(prompt)
	_, _ = lipgloss.Fprintln(chatOutput, "\n"+styles.interaction.Info.Bold(true).Render("You")+"\n"+body)
}

func renderChatAssistant() {
	if !IsErrorTTY() {
		return
	}
	styles := makeChatStyles()
	_, _ = lipgloss.Fprintln(chatOutput, "\n"+styles.interaction.Info.Render(chatEmblem(styles.interaction.NerdGlyphs))+" "+styles.interaction.Title.Render("mods"))
}

func renderChatSaved(id string) {
	if !IsErrorTTY() || len(id) < ShortIDLength {
		return
	}
	styles := makeChatStyles()
	marker := "✓"
	if config.NerdFontGlyphs {
		marker = ui.NerdMark
	}
	i := styles.interaction
	_, _ = lipgloss.Fprintln(chatOutput, "  "+i.Success.Render(marker)+" "+i.Muted.Render("Saved")+i.Subtle.Render(" · "+id[:ShortIDLength]))
}

type chatPromptModel struct {
	media           []proto.MediaAttachment
	pasting         bool
	pasteError      string
	textarea        textarea.Model
	width           int
	prompt          string
	killText        string
	history         []string
	historyIndex    int
	draft           string
	exit            bool
	done            bool
	isDark          bool
	backgroundKnown bool
}

func newChatPromptModel(history []string) chatPromptModel {
	isDark := ui.StderrIsDark()
	styles := makeChatStylesForInteraction(ui.MakeInteractionStyles(config.Theme, isDark, ui.StaticBackgroundKnown()))
	input := textarea.New()
	input.MaxWidth = 0
	input.Placeholder = "Type a message…"
	input.Prompt = ""
	input.ShowLineNumbers = false
	input.EndOfBufferCharacter = ' '
	input.DynamicHeight = true
	input.MinHeight = chatMinHeight
	input.MaxHeight = chatMaxHeight
	input.KeyMap.InsertNewline = key.NewBinding(
		key.WithKeys("enter"),
		key.WithHelp("enter", "new line"),
	)
	// Chat uses the panel rail for structure. A background on textarea.Base
	// colors its padded blank cells, which Apple Terminal renders as uneven
	// blocks. Keep the editor transparent and style only its text/cursor.
	inputStyles := input.Styles()
	inputStyles.Focused.Base = styles.text
	inputStyles.Focused.CursorLine = styles.text
	inputStyles.Focused.Text = styles.text
	inputStyles.Focused.Placeholder = styles.mutedText
	inputStyles.Focused.Prompt = styles.interaction.Info
	inputStyles.Focused.EndOfBuffer = styles.text
	inputStyles.Blurred = inputStyles.Focused
	input.SetStyles(inputStyles)
	input.SetVirtualCursor(false)
	input.SetWidth(chatDefaultWidth)
	_ = input.Focus()
	return chatPromptModel{
		textarea:        input,
		width:           chatDefaultWidth,
		history:         append([]string(nil), history...),
		historyIndex:    len(history),
		isDark:          isDark,
		backgroundKnown: ui.StaticBackgroundKnown(),
	}
}

func (m chatPromptModel) Init() tea.Cmd {
	return tea.Batch(m.textarea.Focus(), tea.RequestBackgroundColor)
}

func (m chatPromptModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	editKey := ""
	switch msg := msg.(type) {
	case tea.PasteMsg:
		// Windows Terminal sends an empty bracketed paste for an
		// image-only clipboard, even when its paste binding consumes Ctrl+V.
		// Nonempty pastes must stay on the textarea path: they are the text
		// supplied by the terminal, not a request to reread the clipboard.
		if msg.Content == "" {
			return m.startClipboardPaste()
		}
	case chatClipboardMsg:
		m.pasting = false
		m.pasteError = ""
		if msg.err != nil {
			m.pasteError = msg.err.Error()
			return m, nil
		}
		if len(msg.data) == 0 {
			m.textarea.InsertString(msg.text)
			return m, nil
		}
		total := len(msg.data)
		for _, a := range m.media {
			total += len(a.Data)
		}
		if len(m.media) >= imageutil.MaxImageCount || total > imageutil.MaxTotalImageBytes {
			m.pasteError = "Clipboard image exceeds attachment limits"
			return m, nil
		}
		m.media = append(m.media, proto.MediaAttachment{Kind: "image", Data: append([]byte(nil), msg.data...), MimeType: msg.mime, Source: fmt.Sprintf("clipboard image %d", len(m.media)+1)})
		return m, nil
	case tea.BackgroundColorMsg:
		m.isDark = msg.IsDark()
		m.backgroundKnown = true
		m.applyStyles()
		return m, nil
	case tea.WindowSizeMsg:
		m.resize(msg.Width)
		return m, nil
	case tea.KeyPressMsg:
		editKey = msg.String()
		switch msg.String() {
		case "ctrl+v", "ctrl+shift+v":
			return m.startClipboardPaste()
		// Legacy terminals may encode Alt+Backspace as ESC + Ctrl+H.
		case "alt+backspace", "ctrl+alt+h", "ctrl+x":
			if len(m.media) > 0 {
				m.media[len(m.media)-1] = proto.MediaAttachment{}
				m.media = m.media[:len(m.media)-1]
			}
			return m, nil
		case "ctrl+c":
			m.exit = true
			m.done = true
			return m, tea.Quit
		case "up":
			if m.onFirstLine() && m.recallPreviousHistory() {
				return m, nil
			}
		case "down":
			if m.onLastLine() && m.recallNextHistory() {
				return m, nil
			}
		case "ctrl+j", "ctrl+enter", "ctrl+s":
			return m.submit()
		case "enter":
			// Insert the newline ourselves instead of letting the textarea's
			// InsertNewline binding run: that path blocks once the logical
			// line count reaches MaxHeight (legacy content guard), which
			// silently swallows Enter after pasting a large multi-line
			// message even though the viewport is meant to scroll, not cap
			// content. InsertString uses the same insertion path as paste.
			m.textarea.InsertString("\n")
			return m, nil
		case "ctrl+y":
			if m.killText != "" {
				m.textarea.InsertString(m.killText)
			}
			return m, nil
		}
	}

	before := m.textarea.Value()
	killKey := editKey == "ctrl+k" || editKey == "ctrl+u" || editKey == "ctrl+w"
	var beforeKill []rune
	killOffset := 0
	if killKey {
		beforeKill = []rune(before)
		info := m.textarea.LineInfo()
		killOffset = info.StartColumn + info.ColumnOffset
		for _, line := range strings.Split(before, "\n")[:m.textarea.Line()] {
			killOffset += len([]rune(line)) + 1
		}
	}
	if press, ok := msg.(tea.KeyPressMsg); ok && key.Matches(press, m.textarea.KeyMap.DeleteCharacterForward) {
		info := m.textarea.LineInfo()
		column := info.StartColumn + info.ColumnOffset
		line := strings.Split(before, "\n")[m.textarea.Line()]
		if column < len([]rune(line)) {
			// Bubbles' forward delete also merges the following line when
			// removing the last character. Delete that character via backspace
			// instead; only a Delete already at EOL should remove the newline.
			m.textarea.SetCursorColumn(column + 1)
			msg = tea.KeyPressMsg{Code: tea.KeyBackspace}
		}
	}
	var cmd tea.Cmd
	m.textarea, cmd = m.textarea.Update(msg)
	if killKey {
		if removed := len(beforeKill) - len([]rune(m.textarea.Value())); removed > 0 {
			// Anchor the removed runes to the original cursor. A text diff
			// cannot identify the right occurrence when the input repeats.
			if editKey != "ctrl+k" {
				killOffset -= removed
			}
			m.killText = string(beforeKill[killOffset : killOffset+removed])
		}
	}
	return m, cmd
}

func (m chatPromptModel) startClipboardPaste() (tea.Model, tea.Cmd) {
	if m.pasting {
		return m, nil
	}
	m.pasting = true
	m.pasteError = ""
	return m, readChatClipboard
}

func (m chatPromptModel) onFirstLine() bool {
	return m.textarea.Line() == 0 && m.textarea.LineInfo().RowOffset == 0
}

func (m chatPromptModel) onLastLine() bool {
	info := m.textarea.LineInfo()
	return m.textarea.Line() >= m.textarea.LineCount()-1 && info.RowOffset >= info.Height-1
}

func (m *chatPromptModel) recallPreviousHistory() bool {
	if len(m.history) == 0 || m.historyIndex == 0 {
		return false
	}
	if m.historyIndex == len(m.history) {
		m.draft = m.textarea.Value()
	}
	m.historyIndex--
	m.loadHistoryValue(m.history[m.historyIndex])
	return true
}

func (m *chatPromptModel) recallNextHistory() bool {
	if len(m.history) == 0 || m.historyIndex == len(m.history) {
		return false
	}
	m.historyIndex++
	if m.historyIndex == len(m.history) {
		m.loadHistoryValue(m.draft)
		return true
	}
	m.loadHistoryValue(m.history[m.historyIndex])
	return true
}

func (m *chatPromptModel) loadHistoryValue(value string) {
	m.textarea.SetValue(value)
	m.textarea.MoveToEnd()
}

func (m chatPromptModel) submit() (tea.Model, tea.Cmd) {
	prompt := strings.TrimSpace(m.textarea.Value())
	if m.pasting || (prompt == "" && len(m.media) == 0) {
		return m, nil
	}
	m.prompt = prompt
	m.done = true
	return m, tea.Quit
}

func (m *chatPromptModel) resize(width int) {
	if width <= 0 {
		width = chatDefaultWidth
	}
	// Editing uses the terminal width independently of output wrapping.
	m.width = width
	styles := makeChatStylesForInteraction(ui.MakeInteractionStyles(config.Theme, m.isDark, m.backgroundKnown))
	innerWidth := ui.InteractionPanelInnerWidth(styles.interaction, m.width)
	m.textarea.SetWidth(innerWidth)
}

func (m *chatPromptModel) applyStyles() {
	styles := makeChatStylesForInteraction(ui.MakeInteractionStyles(config.Theme, m.isDark, m.backgroundKnown))
	inputStyles := m.textarea.Styles()
	inputStyles.Focused.Base = styles.text
	inputStyles.Focused.CursorLine = styles.text
	inputStyles.Focused.Text = styles.text
	inputStyles.Focused.Placeholder = styles.mutedText
	inputStyles.Focused.Prompt = styles.interaction.Info
	inputStyles.Focused.EndOfBuffer = styles.text
	inputStyles.Blurred = inputStyles.Focused
	m.textarea.SetStyles(inputStyles)
}

func (m chatPromptModel) View() tea.View {
	if m.done {
		return tea.NewView("")
	}
	styles := makeChatStylesForInteraction(ui.MakeInteractionStyles(config.Theme, m.isDark, m.backgroundKnown))
	body := m.textarea.View()
	for _, a := range m.media {
		glyph := chatAttachmentGlyph(a.Kind, styles.interaction.NerdGlyphs)
		body += "\n" + styles.interaction.Info.Render(glyph) + " " + styles.interaction.Muted.Render(a.Source)
	}
	if m.pasting {
		body += "\n" + styles.interaction.Muted.Render("Reading clipboard…")
	}
	if m.pasteError != "" {
		body += "\n" + styles.interaction.Danger.Render(m.pasteError)
	}
	actions := chatPromptActions(len(m.media) > 0)
	panel := ui.RenderInteractionPanelView(styles.interaction, m.width, ui.InteractionPanel{
		Title:   "Message",
		Tone:    ui.InteractionToneInfo,
		Body:    []string{body},
		Cursor:  m.textarea.Cursor(),
		Actions: actions,
	})
	panel.Content = "\n" + panel.Content
	panel = panel.Translate(0, 1)
	return panel.TeaView()
}

func chatPromptActions(hasImages bool) []ui.InteractionAction {
	actions := []ui.InteractionAction{
		{Key: "Ctrl+S", Label: "Send"},
		{Key: "Enter", Label: "New line"},
		{Key: "Ctrl+C", Label: "Exit"},
		{Key: "Ctrl+V", Label: "Paste"},
	}
	if hasImages {
		actions = append(actions, ui.InteractionAction{Key: "Ctrl+X", Label: "Remove image"})
	}
	return actions
}

func runInteractiveChatPrompt(history []string) (chatPromptResult, bool, error) {
	program := tea.NewProgram(
		newChatPromptModel(history),
		tea.WithInput(chatInput),
		tea.WithOutput(chatOutput),
	)
	result, err := program.Run()
	if err != nil {
		return chatPromptResult{}, false, err
	}
	model, ok := result.(chatPromptModel)
	if !ok {
		return chatPromptResult{}, false, fmt.Errorf("unexpected chat input model %T", result)
	}
	if model.exit {
		return chatPromptResult{}, true, nil
	}
	return chatPromptResult{Prompt: model.prompt, Media: model.media}, false, nil
}

type chatClipboardMsg struct {
	data       []byte
	mime, text string
	err        error
}

var chatReadImage = clipboard.ReadImage
var chatReadText = textclipboard.ReadAll

func readChatClipboard() tea.Msg {
	data, _, imageErr := chatReadImage()
	if imageErr == nil {
		if len(data) > imageutil.MaxTotalImageBytes {
			return chatClipboardMsg{err: fmt.Errorf("Clipboard image exceeds 20 MiB")}
		}
		mime, err := imageutil.DetectMimeType(data)
		if err == nil {
			err = imageutil.ValidateImage(data)
		}
		return chatClipboardMsg{data: data, mime: mime, err: err}
	}
	text, err := chatReadText()
	if err != nil || text == "" {
		return chatClipboardMsg{err: fmt.Errorf("Could not paste clipboard image: %w", imageErr)}
	}
	return chatClipboardMsg{text: text}
}
