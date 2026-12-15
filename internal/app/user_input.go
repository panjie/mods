package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
	"github.com/panjie/mods/internal/secrets"
	toolregistry "github.com/panjie/mods/internal/tools"
	"github.com/panjie/mods/internal/ui"
)

var errUserInputUnavailable = errors.New("interactive user input is unavailable")

var userInputReadClipboard = clipboard.ReadAll

type userInputPasteMsg struct {
	item        *userInputItem
	focus       int
	customInput bool
	content     string
	err         error
}

type userInputResult struct {
	value     string
	values    []string
	form      map[string]string
	formMulti map[string][]string
	err       error
}

type userInputItem struct {
	req      toolregistry.UserInputRequest
	display  userInputDisplay
	resp     chan userInputResult
	ctx      context.Context
	finished chan struct{}
}

type userInputDisplay struct {
	title    string
	tone     interactionTone
	headline string
	rows     []interactionRow
}

// userInputManager bridges background tool calls to the Bubble Tea Update/View
// loop. Active UI state lives inside prompt (isolated per input kind).
type userInputManager struct {
	mu          sync.Mutex
	ch          chan userInputItem
	sessionDone chan struct{}
	pending     bool
	item        *userInputItem
	prompt      userInputPrompt
	cfg         *Config
}

func newUserInputManager(cfg *Config) *userInputManager { return &userInputManager{cfg: cfg} }

func (u *userInputManager) available() bool {
	return u != nil && IsInputTTY() && u.cfg != nil && !u.cfg.Raw && !u.cfg.Minimal
}

func (u *userInputManager) snapshotSession() (chan userInputItem, <-chan struct{}) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.ch, u.sessionDone
}

func (u *userInputManager) stopSessionLocked() {
	if u.sessionDone != nil {
		close(u.sessionDone)
	}
	u.ch = nil
	u.sessionDone = nil
}

func (u *userInputManager) startSession() tea.Cmd {
	if u == nil {
		return nil
	}
	u.mu.Lock()
	u.stopSessionLocked()
	u.ch = make(chan userInputItem, 4)
	u.sessionDone = make(chan struct{})
	ch := u.ch
	done := u.sessionDone
	u.mu.Unlock()
	return func() tea.Msg {
		select {
		case item := <-ch:
			return userInputStartMsg{item: item}
		case <-done:
			return nil
		}
	}
}

func (u *userInputManager) pollCmd() tea.Cmd {
	ch, done := u.snapshotSession()
	return func() tea.Msg {
		if ch == nil {
			return nil
		}
		select {
		case item := <-ch:
			return userInputStartMsg{item: item}
		case <-done:
			return nil
		}
	}
}

func (u *userInputManager) reset() {
	if u == nil {
		return
	}
	u.mu.Lock()
	u.stopSessionLocked()
	u.mu.Unlock()
	u.pending = false
	u.item = nil
	u.prompt = nil
}

func (u *userInputManager) isPending() bool {
	return u != nil && u.pending && u.item != nil
}

func (u *userInputManager) ensurePrompt() userInputPrompt {
	if u.prompt == nil && u.item != nil {
		nerd := u.cfg != nil && u.cfg.NerdFontGlyphs
		u.prompt, _ = newUserInputPrompt(u.item.req, nerd)
	}
	return u.prompt
}

func (u *userInputManager) requestRaw(ctx context.Context, req toolregistry.UserInputRequest, display userInputDisplay) (userInputResult, error) {
	if !u.available() {
		return userInputResult{}, errUserInputUnavailable
	}
	ch, done := u.snapshotSession()
	if ch == nil {
		return userInputResult{}, errUserInputUnavailable
	}
	resp := make(chan userInputResult, 1)
	select {
	case ch <- userInputItem{req: req, display: display, resp: resp, ctx: ctx, finished: make(chan struct{})}:
	case <-done:
		return userInputResult{}, errUserInputUnavailable
	case <-ctx.Done():
		return userInputResult{}, ctx.Err()
	}
	select {
	case result := <-resp:
		if result.err != nil {
			return userInputResult{}, result.err
		}
		return result, nil
	case <-done:
		return userInputResult{}, errUserInputUnavailable
	case <-ctx.Done():
		return userInputResult{}, ctx.Err()
	}
}

func (u *userInputManager) request(ctx context.Context, req toolregistry.UserInputRequest) (toolregistry.UserInputResponse, error) {
	return u.requestWithDisplay(ctx, req, userInputDisplay{})
}

func (u *userInputManager) requestWithDisplay(ctx context.Context, req toolregistry.UserInputRequest, display userInputDisplay) (toolregistry.UserInputResponse, error) {
	result, err := u.requestRaw(ctx, req, display)
	if err != nil {
		return toolregistry.UserInputResponse{}, err
	}
	if req.Kind == "multiselect" {
		return toolregistry.UserInputResponse{Answers: result.values}, nil
	}
	return toolregistry.UserInputResponse{Answer: result.value}, nil
}

// requestForm runs a kind=form prompt and returns the raw per-field single
// string answers keyed by Field.Key.
func (u *userInputManager) requestForm(ctx context.Context, req toolregistry.UserInputRequest) (map[string]string, error) {
	result, err := u.requestRaw(ctx, req, userInputDisplay{})
	if err != nil {
		return nil, err
	}
	return result.form, nil
}

func (u *userInputManager) handleStartMsg(msg userInputStartMsg) tea.Cmd {
	if u == nil {
		return nil
	}
	item := msg.item
	nerd := u.cfg != nil && u.cfg.NerdFontGlyphs
	prompt, cmd := newUserInputPrompt(item.req, nerd)
	u.pending = true
	u.item = &item
	u.prompt = prompt
	return cmd
}

func (u *userInputManager) finish(result userInputResult) tea.Cmd {
	u.item.resp <- result
	if u.item.finished != nil {
		close(u.item.finished)
	}
	u.pending = false
	u.item = nil
	u.prompt = nil
	return u.pollCmd()
}

// watchCancellation returns a message for this exact request. UI state is only
// mutated by Update; a late cancellation cannot dismiss a newer request.
func (u *userInputManager) watchCancellation() tea.Cmd {
	if !u.isPending() || u.item.ctx == nil {
		return nil
	}
	item := *u.item
	_, done := u.snapshotSession()
	return func() tea.Msg {
		select {
		case <-item.ctx.Done():
			return userInputCancelMsg{resp: item.resp, err: item.ctx.Err()}
		case <-item.finished:
		case <-done:
		}
		return nil
	}
}

func (u *userInputManager) handleCancelMsg(msg userInputCancelMsg) tea.Cmd {
	if u.isPending() && u.item.resp == msg.resp {
		return u.finish(userInputResult{err: msg.err})
	}
	return nil
}

// handleMsg routes terminal pastes and asynchronous clipboard results as well
// as keys. Bind clipboard reads to the request and field that initiated them
// so a delayed password paste cannot land in another input.
func (u *userInputManager) handleMsg(msg tea.Msg) (bool, tea.Cmd) {
	if pasted, ok := msg.(userInputPasteMsg); ok {
		if !u.isPending() {
			return true, nil
		}
		prompt := u.ensurePrompt()
		if u.item != pasted.item || prompt.focusIndex() != pasted.focus || prompt.inCustomInput() != pasted.customInput || pasted.err != nil {
			return true, nil
		}
		return true, prompt.paste(pasted.content)
	}
	if !u.isPending() {
		return false, nil
	}
	switch msg := msg.(type) {
	case tea.PasteMsg:
		return true, u.ensurePrompt().paste(msg.Content)
	case tea.KeyMsg:
		return u.handleKey(msg)
	}
	return false, nil
}

func (u *userInputManager) handleKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if !u.isPending() {
		return false, nil
	}
	prompt := u.ensurePrompt()
	keyStr := msg.String()
	if keyStr == "ctrl+c" {
		return false, nil
	}
	// Let users scroll earlier conversation context or expand activity/thinking
	// while navigating non-editable choice lists.
	if !prompt.editable() {
		switch keyStr {
		case "ctrl+o", "pgup", "pgdown":
			return false, nil
		}
	}
	if keyStr == "esc" && !prompt.inCustomInput() {
		return true, u.finish(userInputResult{err: fmt.Errorf("user canceled input")})
	}
	if _, pressed := msg.(tea.KeyPressMsg); pressed && prompt.editable() {
		switch keyStr {
		case "ctrl+v", "ctrl+shift+v", "shift+insert":
			result := userInputPasteMsg{
				item:        u.item,
				focus:       prompt.focusIndex(),
				customInput: prompt.inCustomInput(),
			}
			read := userInputReadClipboard
			return true, func() tea.Msg {
				result.content, result.err = read()
				return result
			}
		}
	}
	done, res, cmd := prompt.handleKey(msg)
	if done {
		return true, u.finish(res)
	}
	return true, cmd
}

func (u *userInputManager) render(width int, styles ui.InteractionStyles, maxHeights ...int) string {
	return u.renderView(width, styles, maxHeights...).Content
}

func (u *userInputManager) renderView(width int, styles ui.InteractionStyles, maxHeights ...int) ui.CursorView {
	if !u.isPending() {
		return ui.CursorView{}
	}
	if width <= 0 {
		width = 80
	}
	maxHeight := 0
	if len(maxHeights) > 0 && maxHeights[0] > 0 {
		maxHeight = maxHeights[0]
	}
	req := u.item.req
	display := u.item.display
	if display.title == "" {
		display.title = "Input"
		display.tone = interactionToneInfo
		display.headline = req.Question
		if req.Kind == "secret" {
			display.title = "Credentials"
			display.tone = interactionToneDanger
		}
		if req.Kind == "form" {
			for _, f := range req.Fields {
				if f.Kind == "secret" {
					display.title = "Credentials"
					display.tone = interactionToneDanger
					break
				}
			}
		}
		if req.Target.Tool != "" {
			display.rows = append(display.rows, interactionRow{Label: "Target", Value: req.Target.Tool + req.Target.Path})
		}
	}
	panel := interactionPanel{
		Title: display.title, Tone: display.tone, Headline: display.headline, Rows: display.rows,
	}
	innerWidth := interactionPanelInnerWidth(styles, width)
	maxHeadlineLines := maxInteractionHeadlineLines
	if (req.Kind == "select" || req.Kind == "multiselect") && strings.ContainsAny(panel.Headline, "\n\r") {
		maxHeadlineLines = maxMultiLineQuestionLines
		if maxHeight > 0 {
			// Keep room for title, options window, and actions bar on short terminals.
			maxHeadlineLines = min(maxHeadlineLines, max(3, maxHeight/2))
		}
	}
	panel.Headline = clampInteractionHeadline(panel.Headline, innerWidth, maxHeadlineLines)
	return u.ensurePrompt().render(panel, innerWidth, maxHeight, styles, width)
}

func (m *Mods) handleSudoPrompt(ctx context.Context, prompt, command string) (string, error) {
	question := strings.TrimSpace(prompt)
	if question == "" {
		question = "sudo password"
	}
	resp, err := m.userInput.requestWithDisplay(ctx, toolregistry.UserInputRequest{
		Question: question,
		Kind:     "secret",
	}, userInputDisplay{
		title:    "Credentials",
		tone:     interactionToneDanger,
		headline: "sudo needs elevated privileges",
		rows:     []interactionRow{{Label: "Command", Value: command}},
	})
	if err != nil {
		return "", err
	}
	return resp.Answer, nil
}

func (m *Mods) handleUserInput(ctx context.Context, req toolregistry.UserInputRequest) (toolregistry.UserInputResponse, error) {
	if req.Kind == "form" {
		return m.handleFormInput(ctx, req)
	}
	if req.Kind == "secret" {
		tool, ok := m.currentToolRegistry.Tool(req.Target.Tool)
		if !ok || (tool.Kind != toolregistry.ToolKindMCP && tool.Kind != toolregistry.ToolKindShell) {
			return toolregistry.UserInputResponse{}, fmt.Errorf("secret target must be an available MCP or shell tool")
		}
	}
	resp, err := m.userInput.request(ctx, req)
	if err != nil {
		return resp, err
	}
	if req.Kind != "secret" {
		return resp, nil
	}
	ref, err := m.secrets.Put(resp.Answer, secrets.Target{Tool: req.Target.Tool, Path: req.Target.Path})
	if err != nil {
		return toolregistry.UserInputResponse{}, err
	}
	return toolregistry.UserInputResponse{SecretRef: ref}, nil
}

// handleFormInput validates every secret target up front, runs the form UI,
// then stores each secret via secrets.Put and assembles the keyed response.
func (m *Mods) handleFormInput(ctx context.Context, req toolregistry.UserInputRequest) (toolregistry.UserInputResponse, error) {
	for _, f := range req.Fields {
		if f.Kind != "secret" {
			continue
		}
		tool, ok := m.currentToolRegistry.Tool(f.Target.Tool)
		if !ok || (tool.Kind != toolregistry.ToolKindMCP && tool.Kind != toolregistry.ToolKindShell) {
			return toolregistry.UserInputResponse{}, fmt.Errorf("secret target must be an available MCP or shell tool")
		}
	}
	raw, err := m.userInput.requestRaw(ctx, req, userInputDisplay{})
	if err != nil {
		return toolregistry.UserInputResponse{}, err
	}
	form := make(map[string]toolregistry.FieldResponse, len(req.Fields))
	for _, f := range req.Fields {
		switch f.Kind {
		case "secret":
			v := raw.form[f.Key]
			if v == "" && f.Optional {
				form[f.Key] = toolregistry.FieldResponse{}
				continue
			}
			ref, err := m.secrets.Put(v, secrets.Target{Tool: f.Target.Tool, Path: f.Target.Path})
			if err != nil {
				return toolregistry.UserInputResponse{}, err
			}
			form[f.Key] = toolregistry.FieldResponse{SecretRef: ref}
		case "multiselect":
			form[f.Key] = toolregistry.FieldResponse{Answers: raw.formMulti[f.Key]}
		default:
			form[f.Key] = toolregistry.FieldResponse{Answer: raw.form[f.Key]}
		}
	}
	return toolregistry.UserInputResponse{Form: form}, nil
}
