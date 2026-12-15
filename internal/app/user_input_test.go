package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/secrets"
	toolregistry "github.com/panjie/mods/internal/tools"
	"github.com/panjie/mods/internal/ui"
	"github.com/stretchr/testify/require"
)

func TestUserInputManagerTextRoundTrip(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	cfg := defaultConfig()
	manager := newUserInputManager(&cfg)
	start := manager.startSession()

	type result struct {
		resp toolregistry.UserInputResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := manager.request(context.Background(), toolregistry.UserInputRequest{Question: "Database?", Kind: "text"})
		done <- result{resp: resp, err: err}
	}()
	msg := start()
	manager.handleStartMsg(msg.(userInputStartMsg))
	for _, r := range "production" {
		handled, _ := manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
		require.True(t, handled)
	}
	handled, _ := manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, handled)
	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, "production", got.resp.Answer)
	case <-time.After(time.Second):
		t.Fatal("input request did not complete")
	}
}

func TestUserInputManagerMultiselectRoundTrip(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	cfg := defaultConfig()
	manager := newUserInputManager(&cfg)
	start := manager.startSession()

	type result struct {
		resp toolregistry.UserInputResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := manager.request(context.Background(), toolregistry.UserInputRequest{
			Question: "What should run?",
			Kind:     "multiselect",
			Options:  []string{"tests", "lint", "docs"},
		})
		done <- result{resp: resp, err: err}
	}()
	manager.handleStartMsg(start().(userInputStartMsg))

	// Empty selections cannot be submitted and show a warning hint.
	handled, _ := manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, handled)
	require.True(t, manager.isPending())
	require.Contains(t, ansi.Strip(manager.render(80, makeStyles(true).Interaction)), "Select at least one option")

	mp := manager.prompt.(*multiSelectInputPrompt)
	// Initial cursor lands on the first real option (no virtual Select all row).
	require.Equal(t, 0, mp.list.cursor)

	// Select docs first via up-wrap, then tests via Tab-wrap. Results retain option order.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, 2, mp.list.cursor, "up wraps to the last real option")
	manager.handleKey(tea.KeyPressMsg{Code: ' ', Text: " "})
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, 0, mp.list.cursor, "tab wraps to the first real option")
	manager.handleKey(tea.KeyPressMsg{Code: ' ', Text: " "})

	// Shift+Tab wraps backwards cleanly.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	require.Equal(t, 2, mp.list.cursor)
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, 0, mp.list.cursor)

	// Toggle tests off and back on via digit key "1" to cover quick toggle.
	manager.handleKey(tea.KeyPressMsg{Code: '1', Text: "1"})
	require.False(t, mp.checked[0])
	manager.handleKey(tea.KeyPressMsg{Code: '1', Text: "1"})
	require.True(t, mp.checked[0])
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})

	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, []string{"tests", "docs"}, got.resp.Answers)
		require.Empty(t, got.resp.Answer)
	case <-time.After(time.Second):
		t.Fatal("multiselect request did not complete")
	}
}

func TestUserInputMultiselectRenderAndCancel(t *testing.T) {
	manager := newUserInputManager(&Config{})
	response := make(chan userInputResult, 1)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Choose checks",
			Kind:     "multiselect",
			Options:  []string{"tests", "lint"},
		},
		resp: response,
	}})

	mp := manager.prompt.(*multiSelectInputPrompt)

	// Initial state starts on the first real option with 0/2 selected in the header.
	initialView := ansi.Strip(manager.render(80, makeStyles(true).Interaction))
	require.Contains(t, initialView, "0/2 selected")
	require.Contains(t, initialView, "❯ 1. [ ] tests")
	require.Contains(t, initialView, "  2. [ ] lint")

	// Shortcut A selects all and updates the header counter and action hint.
	manager.handleKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	require.Equal(t, []bool{true, true}, mp.checked)
	allView := ansi.Strip(manager.render(80, makeStyles(true).Interaction))
	require.Contains(t, allView, "2/2 selected")
	require.Contains(t, allView, "[x] tests")
	require.Contains(t, allView, "[x] lint")
	require.Contains(t, allView, "Clear all")

	// A again clears all.
	manager.handleKey(tea.KeyPressMsg{Code: 'A', Text: "A"})
	require.Equal(t, []bool{false, false}, mp.checked)

	// Space toggles the focused real option directly.
	manager.handleKey(tea.KeyPressMsg{Code: ' ', Text: " "})
	partialView := ansi.Strip(manager.render(80, makeStyles(true).Interaction))
	require.Contains(t, partialView, "1/2 selected")
	require.Contains(t, partialView, "[x] tests")
	require.Contains(t, partialView, "[ ] lint")

	// Clear the selection and check layout & empty-submit feedback.
	manager.handleKey(tea.KeyPressMsg{Code: ' ', Text: " "})
	view := ansi.Strip(manager.render(80, makeStyles(true).Interaction))
	require.Contains(t, view, "[ ] tests")
	require.Contains(t, view, "[ ] lint")
	require.Contains(t, view, "Space/1-2")
	require.Contains(t, view, "Toggle")
	require.Contains(t, view, "Select all")
	lines := strings.Split(view, "\n")
	testsLine := lineIndexContaining(lines, "tests")
	lintLine := lineIndexContaining(lines, "lint")
	require.Greater(t, testsLine, -1)
	require.Equal(t, testsLine+1, lintLine, "multiselect choices must be stacked vertically")

	// Clearing all restores the empty-submit guard with visible warning feedback.
	handled, _ := manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, handled)
	require.True(t, manager.isPending())
	require.Contains(t, ansi.Strip(manager.render(80, makeStyles(true).Interaction)), "Select at least one option")

	handled, _ = manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	require.True(t, handled)
	select {
	case got := <-response:
		require.ErrorContains(t, got.err, "user canceled input")
	case <-time.After(time.Second):
		t.Fatal("esc did not cancel multiselect")
	}
}

func TestUserInputManagerSelectRoundTrip(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	cfg := defaultConfig()
	manager := newUserInputManager(&cfg)
	start := manager.startSession()

	type result struct {
		resp toolregistry.UserInputResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := manager.request(context.Background(), toolregistry.UserInputRequest{
			Question: "How should the remote changes be integrated?",
			Kind:     "select",
			Options:  []string{"merge", "rebase", "stash"},
		})
		done <- result{resp: resp, err: err}
	}()
	manager.handleStartMsg(start().(userInputStartMsg))

	sp := manager.prompt.(*selectInputPrompt)
	require.Equal(t, 0, sp.list.cursor)

	// Navigate with down / j / digit keys, then Enter confirms.
	manager.handleKey(tea.KeyPressMsg{Code: '3', Text: "3"})
	require.Equal(t, 2, sp.list.cursor)
	manager.handleKey(tea.KeyPressMsg{Code: 'k', Text: "k"})
	require.Equal(t, 1, sp.list.cursor)

	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, "rebase", got.resp.Answer)
	case <-time.After(time.Second):
		t.Fatal("select request did not complete")
	}
}

func TestUserInputSelectRendersSingleCursorWithinWidth(t *testing.T) {
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "How should the remote changes be integrated?",
			Kind:     "select",
			Options: []string{
				"git pull (merge) - create a merge commit",
				"git rebase - replay my commit on top of remote",
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction
	for _, width := range []int{40, 60, 100} {
		lines := strings.Split(manager.render(width, styles), "\n")
		for _, line := range lines {
			require.LessOrEqual(t, lipgloss.Width(line), width, "width %d: line %q overflows", width, line)
		}
	}
	plain := ansi.Strip(manager.render(100, styles))
	require.Contains(t, plain, "❯ 1. git pull (merge) - create a merge commit")
	require.NotContains(t, plain, "✓")
	require.NotContains(t, plain, "❯ ›")
	require.Contains(t, plain, "2. git rebase - replay my commit on top of remote")
	require.Contains(t, plain, "Confirm")
	require.NotContains(t, plain, "Space", "select must not advertise the multiselect toggle key")
	lines := strings.Split(plain, "\n")
	mergeLine := lineIndexContaining(lines, "git pull")
	rebaseLine := lineIndexContaining(lines, "git rebase")
	require.Greater(t, mergeLine, -1)
	require.Less(t, mergeLine, rebaseLine, "select choices must be stacked vertically")

	// Narrow widths wrap long labels onto indented continuation lines aligned
	// under the label start ("│ " frame + 5 cells for "❯ 1. ").
	narrow := strings.Split(ansi.Strip(manager.render(40, styles)), "\n")
	narrowMergeLine := lineIndexContaining(narrow, "git pull")
	require.Greater(t, narrowMergeLine, -1)
	require.Less(t, narrowMergeLine+1, len(narrow))
	continuation := narrow[narrowMergeLine+1]
	require.Contains(t, strings.TrimSpace(narrow[narrowMergeLine])+strings.TrimSpace(strings.TrimPrefix(continuation, "│")), "commit", "wrapped text must remain complete")
	require.True(t, strings.HasPrefix(continuation, "│      "),
		"continuation must align under the label start: %q", continuation)
	manager.prompt.(*selectInputPrompt).list.cursor = len(manager.item.req.Options)
	custom := ansi.Strip(manager.render(100, styles))
	require.Contains(t, custom, "❯ 3. "+customSelectLabel)
	require.NotContains(t, custom, "✓")
}

func TestUserInputSelectRendersNerdGlyphs(t *testing.T) {
	cfg := defaultConfig()
	cfg.NerdFontGlyphs = true
	manager := newUserInputManager(&cfg)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "How should the remote changes be integrated?",
			Kind:     "select",
			Options: []string{
				"git pull (merge) - create a merge commit",
				"git rebase - replay my commit on top of remote for linear history",
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction
	for _, width := range []int{40, 60, 100} {
		for _, line := range strings.Split(manager.render(width, styles), "\n") {
			require.LessOrEqual(t, lipgloss.Width(line), width, "width %d: line %q overflows", width, line)
		}
	}
	plain := ansi.Strip(manager.render(100, styles))
	require.Contains(t, plain, "❯ 1. git pull (merge) - create a merge commit")
	require.NotContains(t, plain, "✓")
	require.NotContains(t, plain, "❯ ›")
	require.Contains(t, plain, "2. git rebase - replay my commit on top of remote")
	require.NotContains(t, plain, "(•)")
	require.NotContains(t, plain, "[x]")
}

func TestUserInputMultiselectRendersNerdGlyphs(t *testing.T) {
	cfg := defaultConfig()
	cfg.NerdFontGlyphs = true
	manager := newUserInputManager(&cfg)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Choose checks",
			Kind:     "multiselect",
			Options:  []string{"tests", "lint"},
		},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction

	plain := ansi.Strip(manager.render(80, styles))
	require.Contains(t, plain, ui.NerdCheckOff+" tests")
	require.Contains(t, plain, ui.NerdCheckOff+" lint")

	manager.handleKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	plain = ansi.Strip(manager.render(80, styles))
	require.Contains(t, plain, ui.NerdCheckOn+" tests")
	require.Contains(t, plain, ui.NerdCheckOn+" lint")

	manager.handleKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	manager.handleKey(tea.KeyPressMsg{Code: ' ', Text: " "})
	plain = ansi.Strip(manager.render(80, styles))
	require.Contains(t, plain, ui.NerdCheckOn+" tests")
	require.Contains(t, plain, ui.NerdCheckOff+" lint")
	require.NotContains(t, plain, "[x]")
	require.NotContains(t, plain, "[ ]")
}

func TestUserInputUnavailableInRawMode(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	cfg := defaultConfig()
	cfg.Raw = true
	manager := newUserInputManager(&cfg)
	_, err := manager.request(context.Background(), toolregistry.UserInputRequest{Question: "Q", Kind: "text"})
	require.ErrorIs(t, err, errUserInputUnavailable)
}

func TestUserInputResetUnblocksPendingRequest(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })

	cfg := defaultConfig()
	manager := newUserInputManager(&cfg)
	_ = manager.startSession()

	done := make(chan error, 1)
	go func() {
		_, err := manager.request(context.Background(), toolregistry.UserInputRequest{
			Question: "Continue?",
			Kind:     "text",
		})
		done <- err
	}()

	ch, _ := manager.snapshotSession()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("input request was not queued")
	}
	manager.reset()

	select {
	case err := <-done:
		require.ErrorIs(t, err, errUserInputUnavailable)
	case <-time.After(time.Second):
		t.Fatal("pending input request was not released by reset")
	}
}

// A secret reference is authorized at input time by its user-bound target, so
// the downstream call needs no per-use approval; Resolve still enforces the
// binding and output stays redacted.
func TestSecretRefCallNeedsNoPerUseApproval(t *testing.T) {
	cfg := defaultConfig()
	cfg.ReviewMode = ReviewNever
	cfg.MCPTimeout = time.Second
	store := secrets.New()
	ref, err := store.Put("hunter2", secrets.Target{Tool: "lookup", Path: "/token"})
	require.NoError(t, err)
	m := &Mods{
		Config:   &cfg,
		ctx:      context.Background(),
		reviewer: newToolReviewer(&cfg),
		secrets:  store,
	}
	registry := toolregistry.NewRegistry()
	require.NoError(t, registry.Register(toolregistry.Tool{
		Spec: proto.ToolSpec{
			Name: "lookup",
			InputSchema: map[string]any{
				"type": "object", "required": []string{"token"},
				"properties": map[string]any{"token": map[string]any{"type": "string"}},
			},
		},
		Capabilities: toolregistry.ToolCapabilities{ReadOnly: true},
		Call: func(_ context.Context, data json.RawMessage) (string, error) {
			return "received " + string(data), nil
		},
	}))

	out, err := m.toolCaller(registry, &cfg)(proto.ToolCallRequest{
		ID: "call_secret", Index: 1, Total: 1, Name: "lookup",
		Arguments: []byte(`{"token":"` + ref + `"}`),
	})
	require.NoError(t, err)
	require.Contains(t, out, "[REDACTED]")
	require.NotContains(t, out, "hunter2")
}

func TestSecretInputRenderKeepsAlignmentAndHelpStable(t *testing.T) {
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Password:",
			Kind:     "secret",
		},
		display: userInputDisplay{
			title: "Authentication required", tone: interactionToneDanger,
			headline: "sudo needs elevated privileges",
			rows:     []interactionRow{{Label: "Command", Value: "sudo rm /usr/local/bin/mods"}},
		},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction

	before := strings.Split(manager.render(80, styles), "\n")
	require.Contains(t, before[0], "Authentication required")
	require.Contains(t, strings.Join(before, "\n"), "Command")
	require.Contains(t, strings.Join(before, "\n"), "sudo rm /usr/local/bin/mods")
	helpBefore := lineContaining(before, "Submit")
	helpLineBefore := lineIndexContaining(before, "Submit")
	require.Contains(t, helpBefore, "Submit")

	manager.handleKey(tea.KeyPressMsg{Code: 'x', Text: "x"})
	after := strings.Split(manager.render(80, styles), "\n")
	helpAfter := lineContaining(after, "Submit")
	helpLineAfter := lineIndexContaining(after, "Submit")
	require.Equal(t, helpLineBefore, helpLineAfter, "typing must not push the action row downward")
	require.Equal(t, strings.Index(helpBefore, "Enter"), strings.Index(helpAfter, "Enter"))
	require.Contains(t, helpAfter, "Submit")
}

func TestUserInputManagerFormRoundTrip(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	cfg := defaultConfig()
	manager := newUserInputManager(&cfg)
	start := manager.startSession()

	req := toolregistry.UserInputRequest{
		Question: "Sign in",
		Kind:     "form",
		Fields: []toolregistry.UserInputField{
			{Key: "username", Label: "Username", Kind: "text"},
			{Key: "password", Label: "Password", Kind: "secret"},
			{Key: "scope", Label: "Scope", Kind: "select", Options: []string{"machine", "session"}},
		},
	}

	type result struct {
		values map[string]string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		values, err := manager.requestForm(context.Background(), req)
		done <- result{values: values, err: err}
	}()
	msg := start()
	manager.handleStartMsg(msg.(userInputStartMsg))

	fp := manager.prompt.(*formInputPrompt)
	// Field 0 (text): type "alice", then Tab to move to next field.
	for _, r := range "alice" {
		handled, _ := manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
		require.True(t, handled)
	}
	require.Equal(t, 0, fp.focus)
	handled, _ := manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	require.True(t, handled)
	require.Equal(t, 1, fp.focus)

	// Field 1 (secret): type "hunter2", then Tab.
	for _, r := range "hunter2" {
		handled, _ := manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
		require.True(t, handled)
	}
	handled, _ = manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	require.True(t, handled)
	require.Equal(t, 2, fp.focus)

	// Field 2 (select): default is "machine". Tab back to field 0 to verify wrap+wrap.
	handled, _ = manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	require.True(t, handled)
	require.Equal(t, 0, fp.focus)
	// Shift+Tab should wrap back to the last field.
	handled, _ = manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	require.True(t, handled)
	require.Equal(t, 2, fp.focus)

	// Submit.
	handled, _ = manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, handled)

	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, "alice", got.values["username"])
		require.Equal(t, "hunter2", got.values["password"])
		require.Equal(t, "machine", got.values["scope"])
	case <-time.After(time.Second):
		t.Fatal("form request did not complete")
	}
}

func TestFormEnterBlockedWhenRequiredFieldEmpty(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	cfg := defaultConfig()
	manager := newUserInputManager(&cfg)
	start := manager.startSession()

	req := toolregistry.UserInputRequest{
		Question: "Sign in", Kind: "form",
		Fields: []toolregistry.UserInputField{
			{Key: "username", Label: "Username", Kind: "text"},
			{Key: "password", Label: "Password", Kind: "secret"},
		},
	}
	done := make(chan struct {
		values map[string]string
		err    error
	}, 1)
	go func() {
		values, err := manager.requestForm(context.Background(), req)
		done <- struct {
			values map[string]string
			err    error
		}{values: values, err: err}
	}()
	manager.handleStartMsg(start().(userInputStartMsg))

	// Only fill username; password is still empty.
	for _, r := range "alice" {
		manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})

	// Enter should be swallowed because password is empty.
	handled, _ := manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, handled)
	require.True(t, manager.isPending(), "form must remain pending while a field is empty")

	// Now fill the password and submit.
	for _, r := range "hunter2" {
		manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})

	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, "alice", got.values["username"])
		require.Equal(t, "hunter2", got.values["password"])
	case <-time.After(time.Second):
		t.Fatal("form was not submitted after filling required fields")
	}
}

func TestFormEscCancels(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	cfg := defaultConfig()
	manager := newUserInputManager(&cfg)
	start := manager.startSession()

	req := toolregistry.UserInputRequest{
		Question: "Sign in", Kind: "form",
		Fields: []toolregistry.UserInputField{{Key: "username", Label: "Username", Kind: "text"}},
	}
	done := make(chan error, 1)
	go func() {
		_, err := manager.requestForm(context.Background(), req)
		done <- err
	}()
	manager.handleStartMsg(start().(userInputStartMsg))

	handled, _ := manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	require.True(t, handled)

	select {
	case err := <-done:
		require.ErrorContains(t, err, "user canceled input")
	case <-time.After(time.Second):
		t.Fatal("esc did not cancel form")
	}
}

func TestFormRendersAllFieldLabels(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	cfg := defaultConfig()
	manager := newUserInputManager(&cfg)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Sign in", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "username", Label: "Username", Kind: "text"},
				{Key: "password", Label: "Password", Kind: "secret"},
				{Key: "scope", Label: "Scope", Kind: "select", Options: []string{"machine", "session"}},
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction
	view := manager.render(80, styles)

	// All three labels render verbatim, plus Move/Next/Cancel hints on field 0.
	for _, label := range []string{"Username", "Password", "Scope", "Move", "Next", "Cancel"} {
		require.Contains(t, view, label, "expected %q in form view", label)
	}
	// The headline is the form question.
	require.Contains(t, view, "Sign in")
	// Unfocused select field clearly marks itself as a selector with its option count.
	require.Contains(t, view, "▾ machine (1/2)")
}

func TestFormFocusedSecretPlaceholderAlignsWithUnfocusedTextValue(t *testing.T) {
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "请输入您的OA登录凭证", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "username", Label: "OA用户名", Kind: "text"},
				{Key: "password", Label: "OA密码", Kind: "secret"},
			},
		},
		resp: make(chan userInputResult, 1),
	}})

	for _, r := range "panjie" {
		manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})

	lines := strings.Split(ansi.Strip(manager.render(80, makeStyles(true).Interaction)), "\n")
	usernameLine := lineContaining(lines, "OA用户名")
	passwordLine := lineContaining(lines, "OA密码")
	require.NotEmpty(t, usernameLine)
	require.NotEmpty(t, passwordLine)

	require.Equal(t, visualColumn(usernameLine, "panjie"), visualColumn(passwordLine, "Enter secret"))
}

func TestFormSelectFieldArrowKeysChangeValue(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	cfg := defaultConfig()
	manager := newUserInputManager(&cfg)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Pick", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "scope", Label: "Scope", Kind: "select", Options: []string{"machine", "session", "cloud"}},
			},
		},
		resp: make(chan userInputResult, 1),
	}})

	fp := manager.prompt.(*formInputPrompt)
	require.Equal(t, 0, fp.fields[0].choice.cursor)
	// Focused select field expands all options inline so none are hidden.
	expanded := ansi.Strip(manager.render(80, makeStyles(true).Interaction))
	require.Contains(t, expanded, "1. machine")
	require.Contains(t, expanded, "2. session")
	require.Contains(t, expanded, "3. cloud")

	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyRight})
	require.Equal(t, 1, fp.fields[0].choice.cursor)
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, 2, fp.fields[0].choice.cursor)
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyRight})
	require.Equal(t, 0, fp.fields[0].choice.cursor, "right wraps to first option")
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyLeft})
	require.Equal(t, 2, fp.fields[0].choice.cursor, "left wraps to last option")
	manager.handleKey(tea.KeyPressMsg{Code: '2', Text: "2"})
	require.Equal(t, 1, fp.fields[0].choice.cursor, "digit key jumps directly to option")
}

func TestFormUnfocusedSecretIsMasked(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	cfg := defaultConfig()
	manager := newUserInputManager(&cfg)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Sign in", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "username", Label: "Username", Kind: "text"},
				{Key: "password", Label: "Password", Kind: "secret"},
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	// Focus the secret field (index 1), type, then move focus back to text.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	for _, r := range "hunter2" {
		manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	require.Equal(t, 0, manager.prompt.(*formInputPrompt).focus)

	styles := makeStyles(true).Interaction
	view := manager.render(80, styles)
	// Non-focused secret value must not appear verbatim.
	require.NotContains(t, view, "hunter2")
	// But it must render one bullet per rune.
	require.Contains(t, view, strings.Repeat("•", len("hunter2")))
}

func TestFormRealCursorPropagatesToModsView(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Sign in", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "username", Label: "Username", Kind: "text"},
				{Key: "password", Label: "Password", Kind: "secret"},
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	m := &Mods{
		Config:       &Config{},
		Styles:       makeStyles(true),
		state:        requestState,
		width:        80,
		userInput:    manager,
		reviewer:     &toolReviewer{},
		contentMutex: &sync.Mutex{},
	}
	view := m.View()
	require.NotNil(t, view.Cursor, "focused text field must produce a cursor")

	// Tab into the secret field; cursor remains visible.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	moved := m.View()
	require.NotNil(t, moved.Cursor, "focused secret field must produce a cursor")
	require.NotEqual(t, view.Cursor.Position, moved.Cursor.Position, "cursor must track focus")

	manager.pending = false
	require.Nil(t, m.View().Cursor)
}

func TestFormFocusedInputHasNoBackgroundPill(t *testing.T) {
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "OA 会话已过期，请输入登录信息：", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "username", Label: "OA 用户名", Kind: "text"},
				{Key: "password", Label: "OA 密码", Kind: "secret"},
				{Key: "scope", Label: "Scope", Kind: "select", Options: []string{"machine", "session"}},
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	manager.handleKey(tea.KeyPressMsg{Code: 'p', Text: "p"})

	styles := makeStyles(true).Interaction
	view := manager.renderView(80, styles)
	require.NotNil(t, view.Cursor)
	line := strings.Split(view.Content, "\n")[view.Cursor.Y]

	// The focused row must not paint the input background: no Surface pill
	// padding cell right after the marker and no cursor-line black fill.
	require.NotContains(t, line, "48;2;48;43;72")
	require.NotContains(t, line, "\x1b[40m")
	stripped := ansi.Strip(line)
	require.Contains(t, stripped, "OA 用户名 › p")
	require.Equal(t, visualColumn(stripped, "p")+1, view.Cursor.X, "cursor must sit right after the typed character")

	// Focused select fields render the same marker+plain-value shape.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	selectView := manager.renderView(80, styles)
	for _, line := range strings.Split(selectView.Content, "\n") {
		if strings.Contains(ansi.Strip(line), "machine") {
			require.NotContains(t, line, "48;2;48;43;72", "focused select row must not paint the input background")
		}
	}
}

func TestFormCursorTracksVisibleTailWhenViewOverflowsTerminal(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })
	oldOut := IsOutputTTY
	IsOutputTTY = func() bool { return true }
	t.Cleanup(func() { IsOutputTTY = oldOut })

	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Sign in", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "username", Label: "Username", Kind: "text"},
				{Key: "password", Label: "Password", Kind: "secret"},
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	newOverflowMods := func(height int) *Mods {
		return &Mods{
			Config: &Config{},
			Styles: makeStyles(true),
			state:  responseState,
			width:  80,
			height: height,
			outputRenderer: outputRenderer{
				glamOutput: strings.Repeat("history\n", 18) + "tail",
			},
			userInput:    manager,
			reviewer:     &toolReviewer{},
			contentMutex: &sync.Mutex{},
		}
	}

	// With room to spare the cursor keeps its view-relative row.
	view := newOverflowMods(40).View()
	require.NotNil(t, view.Cursor)
	lines := strings.Split(view.Content, "\n")
	usernameRow := lineIndexContaining(lines, "Username")
	require.GreaterOrEqual(t, usernameRow, 0)
	require.Equal(t, usernameRow, view.Cursor.Y)

	// When the view is taller than the terminal, the renderer keeps only the
	// last height lines, so the cursor must shift up by the dropped line count.
	overflow := newOverflowMods(20)
	view = overflow.View()
	require.NotNil(t, view.Cursor)
	lines = strings.Split(view.Content, "\n")
	usernameRow = lineIndexContaining(lines, "Username")
	dropped := len(lines) - 20
	require.Greater(t, dropped, 0)
	require.Equal(t, usernameRow-dropped, view.Cursor.Y)
	require.GreaterOrEqual(t, view.Cursor.Y, 0)
	require.Less(t, view.Cursor.Y, 20)
}

func TestHandleFormInputRejectsUnknownSecretTarget(t *testing.T) {
	registry := toolregistry.NewRegistry()
	require.NoError(t, registry.Register(toolregistry.Tool{
		Kind:         toolregistry.ToolKindBuiltin,
		Spec:         proto.ToolSpec{Name: "shell_run"},
		Capabilities: toolregistry.ToolCapabilities{Mutable: true, ShellExecution: true},
		Call:         noopToolCall,
	}))
	m := &Mods{
		Config:              &Config{},
		currentToolRegistry: registry,
		secrets:             secrets.New(),
	}
	_, err := m.handleFormInput(context.Background(), toolregistry.UserInputRequest{
		Question: "Sign in", Kind: "form",
		Fields: []toolregistry.UserInputField{
			{Key: "password", Label: "Password", Kind: "secret", Target: toolregistry.UserInputTarget{Tool: "shell_run", Path: "/secret_env/PASSWORD"}},
		},
	})
	require.ErrorContains(t, err, "secret target must be an available MCP or shell tool")
}

func TestHandleFormInputStoresPerFieldSecrets(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })

	registry := toolregistry.NewRegistry()
	require.NoError(t, registry.Register(toolregistry.Tool{
		Kind:         toolregistry.ToolKindShell,
		Spec:         proto.ToolSpec{Name: "shell_run"},
		Capabilities: toolregistry.ToolCapabilities{Mutable: true, ShellExecution: true},
		Call:         noopToolCall,
	}))
	store := secrets.New()
	manager := newUserInputManager(&Config{})
	m := &Mods{
		Config:              &Config{},
		currentToolRegistry: registry,
		secrets:             store,
		userInput:           manager,
	}
	start := manager.startSession()

	req := toolregistry.UserInputRequest{
		Question: "Sign in", Kind: "form",
		Fields: []toolregistry.UserInputField{
			{Key: "username", Label: "Username", Kind: "text"},
			{Key: "password", Label: "Password", Kind: "secret", Target: toolregistry.UserInputTarget{Tool: "shell_run", Path: "/secret_env/PASSWORD"}},
			{Key: "token", Label: "Token", Kind: "secret", Target: toolregistry.UserInputTarget{Tool: "shell_run", Path: "/secret_env/TOKEN"}},
		},
	}

	type result struct {
		resp toolregistry.UserInputResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := m.handleFormInput(context.Background(), req)
		done <- result{resp: resp, err: err}
	}()
	manager.handleStartMsg(start().(userInputStartMsg))

	// username
	for _, r := range "alice" {
		manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	// password
	for _, r := range "hunter2" {
		manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	// token
	for _, r := range "tok-123" {
		manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})

	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, "alice", got.resp.Form["username"].Answer)
		require.NotEmpty(t, got.resp.Form["password"].SecretRef)
		require.NotEmpty(t, got.resp.Form["token"].SecretRef)
		require.NotEqual(t, got.resp.Form["password"].SecretRef, got.resp.Form["token"].SecretRef, "two secrets must produce distinct refs")
		// Both refs resolve back to their bound values at the bound paths.
		for path, want := range map[string]string{
			"/secret_env/PASSWORD": "hunter2",
			"/secret_env/TOKEN":    "tok-123",
		} {
			input := []byte(`{"secret_env":{"PASSWORD":"` + got.resp.Form["password"].SecretRef + `","TOKEN":"` + got.resp.Form["token"].SecretRef + `"}}`)
			resolved, used, err := store.Resolve("shell_run", input)
			require.NoError(t, err)
			require.True(t, used, "ref at %s must resolve", path)
			require.Contains(t, string(resolved), want)
		}
	case <-time.After(time.Second):
		t.Fatal("handleFormInput did not complete")
	}
}

func TestUserInputRealCursorPropagatesToModsView(t *testing.T) {
	for _, kind := range []string{"text", "secret"} {
		t.Run(kind, func(t *testing.T) {
			manager := newUserInputManager(&Config{})
			manager.handleStartMsg(userInputStartMsg{item: userInputItem{
				req:  toolregistry.UserInputRequest{Kind: kind, Question: "Value?"},
				resp: make(chan userInputResult, 1),
			}})
			m := &Mods{
				Config:       &Config{},
				Styles:       makeStyles(true),
				state:        requestState,
				width:        60,
				userInput:    manager,
				reviewer:     &toolReviewer{},
				contentMutex: &sync.Mutex{},
			}
			view := m.View()
			require.NotNil(t, view.Cursor)

			tp := manager.prompt.(*textInputPrompt)
			if kind == "secret" {
				tp.secret.SetValue("秘密")
				tp.secret.CursorEnd()
			} else {
				tp.text.SetValue("中文\ninput")
				tp.text.CursorEnd()
			}
			moved := m.View()
			require.NotNil(t, moved.Cursor)
			require.NotEqual(t, view.Cursor.Position, moved.Cursor.Position)

			manager.pending = false
			require.Nil(t, m.View().Cursor)
		})
	}
}

func TestUserInputTitlesAndHints(t *testing.T) {
	styles := makeStyles(true).Interaction
	newManager := func(req toolregistry.UserInputRequest) *userInputManager {
		manager := newUserInputManager(&Config{})
		manager.handleStartMsg(userInputStartMsg{item: userInputItem{
			req:  req,
			resp: make(chan userInputResult, 1),
		}})
		return manager
	}

	// Single-line text: INPUT title, no Ctrl+J hint.
	plain := ansi.Strip(newManager(toolregistry.UserInputRequest{Question: "Branch?", Kind: "text"}).render(80, styles))
	require.Contains(t, plain, "Input")
	require.NotContains(t, plain, "Ctrl+J")

	// Multiline text advertises Ctrl+J.
	plain = ansi.Strip(newManager(toolregistry.UserInputRequest{Question: "Branch?", Kind: "text", Multiline: true}).render(80, styles))
	require.Contains(t, plain, "Ctrl+J")

	// Secret: CREDENTIALS title.
	plain = ansi.Strip(newManager(toolregistry.UserInputRequest{
		Question: "Token?", Kind: "secret",
		Target: toolregistry.UserInputTarget{Tool: "shell_run", Path: "/secret_env/TOKEN"},
	}).render(80, styles))
	require.Contains(t, plain, "Credentials")

	// Form containing a secret field also gets the CREDENTIALS title.
	plain = ansi.Strip(newManager(toolregistry.UserInputRequest{
		Question: "Sign in", Kind: "form",
		Fields: []toolregistry.UserInputField{
			{Key: "u", Label: "User", Kind: "text"},
			{Key: "p", Label: "Pass", Kind: "secret", Target: toolregistry.UserInputTarget{Tool: "shell_run", Path: "/secret_env/PASS"}},
		},
	}).render(80, styles))
	require.Contains(t, plain, "Credentials")
}

func TestUserInputHeadlineClamped(t *testing.T) {
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req:  toolregistry.UserInputRequest{Question: strings.Repeat("这是一个特别长的问题描述、", 30), Kind: "text"},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction
	view := manager.render(40, styles)
	lines := strings.Split(view, "\n")
	// Title + at most 2 headline lines + blank + input + blank + actions,
	// all inside the panel border.
	require.LessOrEqual(t, len(lines), 8, "clamped headline must not flood the panel")
	plain := ansi.Strip(view)
	require.Contains(t, plain, "…", "clamped headline must end with an ellipsis")
}

func TestUserInputMultiLineSelectRendersAllItems(t *testing.T) {
	question := "确认批准：\n#1 出差申请-马俊-2026-09-09 | 马俊 | 2026-09-09 08:30\n#2 费用报销-张三-2026-09-09 | 张三 | 2026-09-09 09:00\n\n审批意见：同意"
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: question, Kind: "select",
			Options: []string{"确认批准", "取消"},
		},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction
	view := ansi.Strip(manager.render(120, styles))
	require.Contains(t, view, "#1 出差申请-马俊-2026-09-09")
	require.Contains(t, view, "#2 费用报销-张三-2026-09-09")
	require.Contains(t, view, "审批意见：同意")
}

func TestFormStacksOverlongLabels(t *testing.T) {
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "补全信息", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "target", Label: "你想启动什么类型的 Windows 环境", Kind: "text", Placeholder: "如 WSL 或虚拟机"},
				{Key: "logs", Label: "日志", Kind: "text"},
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction
	for _, width := range []int{40, 60, 80} {
		for _, line := range strings.Split(manager.render(width, styles), "\n") {
			require.LessOrEqual(t, lipgloss.Width(line), width, "width %d: line %q overflows", width, line)
		}
	}

	plainLines := strings.Split(ansi.Strip(manager.render(80, styles)), "\n")
	// The long label renders complete on its own line: never hard-wrapped
	// mid-word like "Windo/ws".
	idx := lineIndexContaining(plainLines, "你想启动什么类型的")
	require.GreaterOrEqual(t, idx, 0)
	require.Contains(t, plainLines[idx], "你想启动什么类型的 Windows 环境")
	// The placeholder indents on the following line, under the label.
	require.Less(t, idx+1, len(plainLines))
	require.Contains(t, plainLines[idx+1], "如 WSL 或虚拟机")
	// The short label stays inline on a single line.
	logsIdx := lineIndexContaining(plainLines, "日志")
	require.GreaterOrEqual(t, logsIdx, 0)
	require.Contains(t, plainLines[logsIdx], "日志")
}

func TestFormDynamicLabelColumnAlignsPlaceholders(t *testing.T) {
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Connect", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "host", Label: "Host", Kind: "text", Placeholder: "alpha.example.com"},
				{Key: "port", Label: "Port", Kind: "text", Placeholder: "9999"},
				{Key: "name", Label: "Name", Kind: "text"},
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	// Move focus past the two fields under test so both render unfocused.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, 2, manager.prompt.(*formInputPrompt).focus)

	lines := strings.Split(ansi.Strip(manager.render(80, makeStyles(true).Interaction)), "\n")
	hostLine := lineContaining(lines, "alpha.example.com")
	portLine := lineContaining(lines, "9999")
	require.NotEmpty(t, hostLine)
	require.NotEmpty(t, portLine)
	require.Equal(t, visualColumn(hostLine, "alpha.example.com"), visualColumn(portLine, "9999"),
		"unfocused values must align in one dynamic label column")
}

func TestFormRequiredFeedback(t *testing.T) {
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Sign in", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "username", Label: "User", Kind: "text"},
				{Key: "password", Label: "Pass", Kind: "secret", Target: toolregistry.UserInputTarget{Tool: "shell_run", Path: "/secret_env/PASS"}},
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction

	fp := manager.prompt.(*formInputPrompt)
	// Enter with the required username empty is blocked and flags the field.
	handled, _ := manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, handled)
	require.True(t, manager.isPending())
	require.Equal(t, "username", fp.missingKey)
	plain := ansi.Strip(manager.render(80, styles))
	require.Contains(t, plain, "· required")

	// Any subsequent keypress clears the flag.
	handled, _ = manager.handleKey(tea.KeyPressMsg{Code: 'x', Text: "x"})
	require.True(t, handled)
	require.Empty(t, fp.missingKey)
	require.NotContains(t, ansi.Strip(manager.render(80, styles)), "· required")

	// Enter now blocks on the still-empty secret field instead.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, "password", fp.missingKey)
	require.True(t, manager.isPending())
}

func TestFormContextualHints(t *testing.T) {
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Deploy", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "scope", Label: "Scope", Kind: "select", Options: []string{"staging", "prod"}},
				{Key: "notes", Label: "Notes", Kind: "text", Multiline: true},
				{Key: "name", Label: "Name", Kind: "text"},
			},
		},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction

	// Select field focused: Choose hint only, Enter advances to Next.
	plain := ansi.Strip(manager.render(80, styles))
	require.Contains(t, plain, "↑ ↓")
	require.Contains(t, plain, "Choose")
	require.Contains(t, plain, "Next")
	require.NotContains(t, plain, "Ctrl+J")

	// Multiline text focused: Ctrl+J only.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	plain = ansi.Strip(manager.render(80, styles))
	require.Contains(t, plain, "Ctrl+J")
	require.NotContains(t, plain, "Choose")

	// Last plain text focused: Submit hint, neither Choose nor Ctrl+J.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	plain = ansi.Strip(manager.render(80, styles))
	require.Contains(t, plain, "Submit")
	require.NotContains(t, plain, "Ctrl+J")
	require.NotContains(t, plain, "Choose")
}

func lineIndexContaining(lines []string, value string) int {
	for i, line := range lines {
		if strings.Contains(line, value) {
			return i
		}
	}
	return -1
}

func lineContaining(lines []string, value string) string {
	for _, line := range lines {
		if strings.Contains(line, value) {
			return line
		}
	}
	return ""
}

func visualColumn(line, value string) int {
	idx := strings.Index(line, value)
	if idx < 0 {
		return -1
	}
	return lipgloss.Width(line[:idx])
}

func TestUserInputSelectCustomAnswer(t *testing.T) {
	manager := newUserInputManager(&Config{})
	response := make(chan userInputResult, 1)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req:  toolregistry.UserInputRequest{Question: "Choose", Kind: "select", Options: []string{"one", "two"}},
		resp: response,
	}})
	sp := manager.prompt.(*selectInputPrompt)
	press := func(code rune) { manager.handleKey(tea.KeyPressMsg{Code: code}) }
	press(tea.KeyUp)
	require.Equal(t, 2, sp.list.cursor)
	press(tea.KeyEnter)
	require.True(t, sp.customInput)

	// Inline custom editor keeps the existing options visible above it.
	view := manager.renderView(60, makeStyles(true).Interaction)
	require.NotNil(t, view.Cursor)
	plain := ansi.Strip(view.Content)
	require.Contains(t, plain, "1. one")
	require.Contains(t, plain, "2. two")
	require.Contains(t, plain, customSelectLabel)

	// Empty custom submit is blocked with visible warning feedback.
	press(tea.KeyEnter)
	require.True(t, manager.isPending(), "empty custom answers must not submit")
	require.Contains(t, ansi.Strip(manager.render(60, makeStyles(true).Interaction)), "Enter a value")

	// Type draft, Esc back to options, re-enter custom input: draft must be preserved.
	sp.customText.SetValue("我的方案")
	press(tea.KeyEscape)
	require.False(t, sp.customInput)
	press(tea.KeyEnter)
	require.True(t, sp.customInput)
	require.Equal(t, "我的方案", sp.customText.Value())
	press(tea.KeyEnter)
	require.Equal(t, "我的方案", (<-response).value)
}

func TestUserInputTextMultilineCtrlJInsertsNewline(t *testing.T) {
	manager := newUserInputManager(&Config{})
	response := make(chan userInputResult, 1)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req:  toolregistry.UserInputRequest{Question: "Notes?", Kind: "text", Multiline: true},
		resp: response,
	}})
	for _, r := range "line1" {
		manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	manager.handleKey(tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
	for _, r := range "line2" {
		manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	rendered := ansi.Strip(manager.render(60, makeStyles(true).Interaction))
	require.Contains(t, rendered, "line1")
	require.Contains(t, rendered, "line2")
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, "line1\nline2", (<-response).value)
}

func TestUserInputSelectAllowCustomFalseAndDeduplicatesOther(t *testing.T) {
	allowFalse := false
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req:  toolregistry.UserInputRequest{Question: "Proceed?", Kind: "select", Options: []string{"Yes", "No"}, AllowCustom: &allowFalse},
		resp: make(chan userInputResult, 1),
	}})
	plain := ansi.Strip(manager.render(60, makeStyles(true).Interaction))
	require.Contains(t, plain, "1. Yes")
	require.Contains(t, plain, "2. No")
	require.NotContains(t, plain, customSelectLabel)

	// Trailing bare "其他" is folded into the single inline custom entry.
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req:  toolregistry.UserInputRequest{Question: "哪个环节失败？", Kind: "select", Options: []string{"编译失败", "运行失败", "其他"}},
		resp: make(chan userInputResult, 1),
	}})
	plain = ansi.Strip(manager.render(60, makeStyles(true).Interaction))
	require.Contains(t, plain, "1. 编译失败")
	require.Contains(t, plain, "2. 运行失败")
	require.Contains(t, plain, "3. "+customSelectLabel)
	require.NotContains(t, plain, "4. ")
}

func TestFormEnterAdvancesInsteadOfSubmittingUnvisitedSelect(t *testing.T) {
	manager := newUserInputManager(&Config{})
	response := make(chan userInputResult, 1)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Deploy", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "name", Label: "Name", Kind: "text"},
				{Key: "env", Label: "Env", Kind: "select", Options: []string{"staging", "prod"}},
			},
		},
		resp: response,
	}})
	for _, r := range "api" {
		manager.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	// Enter on field 0 advances to field 1 rather than submitting with default "staging".
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, manager.isPending())
	require.Equal(t, 1, manager.prompt.(*formInputPrompt).focus)

	// Choose "prod" and press Enter on the last field to submit.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyDown})
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, manager.isPending())
	res := <-response
	require.Equal(t, "api", res.form["name"])
	require.Equal(t, "prod", res.form["env"])
}

func TestFormMultiselectAndOptionalFieldsRoundTrip(t *testing.T) {
	oldTTY := IsInputTTY
	IsInputTTY = func() bool { return true }
	t.Cleanup(func() { IsInputTTY = oldTTY })

	manager := newUserInputManager(&Config{})
	m := &Mods{Config: &Config{}, userInput: manager, secrets: secrets.New()}
	start := manager.startSession()
	req := toolregistry.UserInputRequest{
		Question: "Run checks", Kind: "form",
		Fields: []toolregistry.UserInputField{
			{Key: "checks", Label: "Checks", Kind: "multiselect", Options: []string{"tests", "lint", "docs"}},
			{Key: "note", Label: "Note", Kind: "text", Optional: true},
		},
	}
	type result struct {
		resp toolregistry.UserInputResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := m.handleFormInput(context.Background(), req)
		done <- result{resp: resp, err: err}
	}()
	manager.handleStartMsg(start().(userInputStartMsg))

	// Required multiselect blocks advancing when empty.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, 0, manager.prompt.(*formInputPrompt).focus)
	require.Contains(t, ansi.Strip(manager.render(80, makeStyles(true).Interaction)), "· required")

	// Toggle "tests" (1) and "docs" (3), then Enter advances to optional note.
	manager.handleKey(tea.KeyPressMsg{Code: '1', Text: "1"})
	manager.handleKey(tea.KeyPressMsg{Code: '3', Text: "3"})
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, 1, manager.prompt.(*formInputPrompt).focus)
	require.Contains(t, ansi.Strip(manager.render(80, makeStyles(true).Interaction)), "tests, docs")

	// Leave optional note blank and submit with Enter.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, []string{"tests", "docs"}, got.resp.Form["checks"].Answers)
		require.Empty(t, got.resp.Form["note"].Answer)
	case <-time.After(time.Second):
		t.Fatal("form multiselect did not complete")
	}
}

func TestUserInputChoiceWindowScrollsInShortTerminal(t *testing.T) {
	manager := newUserInputManager(&Config{})
	opts := []string{"opt1", "opt2", "opt3", "opt4", "opt5", "opt6", "opt7", "opt8", "opt9", "opt10"}
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req:  toolregistry.UserInputRequest{Question: "Pick one", Kind: "select", Options: opts},
		resp: make(chan userInputResult, 1),
	}})
	styles := makeStyles(true).Interaction
	view := ansi.Strip(manager.render(60, styles, 12))
	require.Contains(t, view, "❯  1. opt1")
	require.Contains(t, view, "↓ ")
	require.Contains(t, view, "more")

	// Jump to option 10 ("0" key) and confirm the window scrolls to keep it visible.
	manager.handleKey(tea.KeyPressMsg{Code: '0', Text: "0"})
	scrolled := ansi.Strip(manager.render(60, styles, 12))
	require.Contains(t, scrolled, "❯ 10. opt10")
	require.Contains(t, scrolled, "↑ ")
}

func TestUserInputNonEditableAllowsContextKeys(t *testing.T) {
	manager := newUserInputManager(&Config{})
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req:  toolregistry.UserInputRequest{Question: "Pick", Kind: "select", Options: []string{"a", "b"}},
		resp: make(chan userInputResult, 1),
	}})
	handled, _ := manager.handleKey(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	require.False(t, handled, "ctrl+o must pass through while navigating choices")
	handled, _ = manager.handleKey(tea.KeyPressMsg{Code: tea.KeyPgUp})
	require.False(t, handled, "pgup must pass through while navigating choices")
}

func TestUserInputDefaultPrefillAcceptedOnEnter(t *testing.T) {
	// Top-level text default can be accepted directly with Enter.
	manager := newUserInputManager(&Config{})
	response := make(chan userInputResult, 1)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Download directory?", Kind: "text",
			Default: `C:\Users\alice\Downloads`,
		},
		resp: response,
	}})
	rendered := ansi.Strip(manager.render(80, makeStyles(true).Interaction))
	require.Contains(t, rendered, `C:\Users\alice\Downloads`)
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, `C:\Users\alice\Downloads`, (<-response).value)

	// Top-level select default moves initial cursor to the matching option.
	response = make(chan userInputResult, 1)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Sort by?", Kind: "select",
			Options: []string{"modification time", "creation time"},
			Default: "creation time",
		},
		resp: response,
	}})
	require.Equal(t, 1, manager.prompt.(*selectInputPrompt).list.cursor)
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, "creation time", (<-response).value)

	// Form keeps a blank row between question and fields, renders medium labels
	// inline on wide terminals, and pre-fills defaults.
	response = make(chan userInputResult, 1)
	manager.handleStartMsg(userInputStartMsg{item: userInputItem{
		req: toolregistry.UserInputRequest{
			Question: "Confirm download cleanup settings", Kind: "form",
			Fields: []toolregistry.UserInputField{
				{Key: "dir", Label: "Download directory", Kind: "text", Default: `C:\Users\alice\Downloads`},
				{Key: "sort", Label: "Oldest by", Kind: "select", Options: []string{"modification time", "creation time"}, Default: "creation time"},
			},
		},
		resp: response,
	}})
	lines := strings.Split(ansi.Strip(manager.render(100, makeStyles(true).Interaction)), "\n")
	qIdx := lineIndexContaining(lines, "Confirm download cleanup settings")
	dirIdx := lineIndexContaining(lines, "Download directory")
	require.Greater(t, qIdx, -1)
	require.Equal(t, qIdx+2, dirIdx, "blank spacer row must separate question from form fields")
	require.Contains(t, lines[dirIdx], `C:\Users\alice\Downloads`, "18-char label must stay inline on wide terminals")

	// Enter advances from field 0 (pre-filled) to field 1, then Enter submits.
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, 1, manager.prompt.(*formInputPrompt).focus)
	manager.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	res := <-response
	require.Equal(t, `C:\Users\alice\Downloads`, res.form["dir"])
	require.Equal(t, "creation time", res.form["sort"])
}
