package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/color"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/ui"
	"github.com/stretchr/testify/require"
)

func TestRunChatSendsFormerExitCommandsAsMessages(t *testing.T) {
	withChatTest(t, "/exit\n/quit\n", func(calls *[]string) {
		require.NoError(t, runChat(context.Background(), nil, nil))
		require.Equal(t, []string{"/exit", "/quit"}, *calls)
	})
}

func TestRunChatIgnoresEmptyLines(t *testing.T) {
	withChatTest(t, "\nhello\n", func(calls *[]string) {
		require.NoError(t, runChat(context.Background(), nil, nil))
		require.Equal(t, []string{"hello"}, *calls)
	})
}

func TestRunChatUsesArgsBeforePromptedInput(t *testing.T) {
	withChatTest(t, "second\n", func(calls *[]string) {
		require.NoError(t, runChat(context.Background(), []string{"first"}, nil))
		require.Equal(t, []string{"first", "second"}, *calls)
	})
}

func TestRunChatPreservesSessionID(t *testing.T) {
	withChatTest(t, "second\n", func(calls *[]string) {
		var continues []string
		chatTurn = func(ctx context.Context, prompt string, _ []tea.ProgramOption) (*Mods, error) {
			*calls = append(*calls, prompt)
			continues = append(continues, turnConfig(ctx).Continue)
			turnConfig(ctx).SessionWriteToID = "df31ae23ab8b75b5643c2f846c570997edc71333"
			return &Mods{Config: turnConfig(ctx)}, nil
		}

		require.NoError(t, runChat(context.Background(), []string{"first"}, nil))

		require.Equal(t, []string{"first", "second"}, *calls)
		require.Equal(t, []string{"", "df31ae23ab8b75b5643c2f846c570997edc71333"}, continues)
	})
}

func TestChatConsumesInitialMedia(t *testing.T) {
	withChatTest(t, "follow up\n", func(_ *[]string) {
		config.Images, config.Audio, config.Video = []string{"image"}, []string{"audio"}, []string{"video"}
		config.ClipboardImage = true
		turn := 0
		chatTurn = func(ctx context.Context, _ string, _ []tea.ProgramOption) (*Mods, error) {
			turn++
			config := turnConfig(ctx)
			if turn == 1 {
				require.NotEmpty(t, config.Images)
			} else {
				require.Empty(t, config.Images)
				require.Empty(t, config.Audio)
				require.Empty(t, config.Video)
				require.False(t, config.ClipboardImage)
			}
			turnConfig(ctx).SessionWriteToID = "df31ae23ab8b75b5643c2f846c570997edc71333"
			return &Mods{Config: turnConfig(ctx)}, nil
		}
		require.NoError(t, runChat(context.Background(), []string{"first"}, nil))
		require.Equal(t, 2, turn)
	})
}

func TestRunChatRejectsNoSave(t *testing.T) {
	withChatTest(t, "", func(_ *[]string) {
		config.NoSave = true

		err := runChat(context.Background(), nil, nil)

		require.Error(t, err)
		merr, ok := err.(modsError)
		require.True(t, ok)
		require.Equal(t, "Chat mode requires session saving.", merr.ReasonText)
	})
}

func TestRunChatRejectsSessionActions(t *testing.T) {
	withChatTest(t, "", func(_ *[]string) {
		config.ListPrompts = true

		err := runChat(context.Background(), nil, nil)

		require.Error(t, err)
		merr, ok := err.(modsError)
		require.True(t, ok)
		require.Equal(t, "Chat mode cannot be combined with one-shot session actions.", merr.ReasonText)
	})
}

func TestRunChatRejectsListSkills(t *testing.T) {
	withChatTest(t, "", func(_ *[]string) {
		config.ListSkills = true

		err := runChat(context.Background(), nil, nil)

		require.Error(t, err)
		merr, ok := err.(modsError)
		require.True(t, ok)
		require.Equal(t, "Chat mode cannot be combined with one-shot session actions.", merr.ReasonText)
	})
}

func TestValidateChatModeRejectsConfigSetup(t *testing.T) {
	withChatTest(t, "", func(_ *[]string) {
		config.Chat = true
		config.ConfigSetup = true

		err := validateChatMode()

		require.Error(t, err)
		merr, ok := err.(modsError)
		require.True(t, ok)
		require.Equal(t, "Chat mode cannot be combined with one-shot session actions.", merr.ReasonText)
	})
}

func TestRunChatTurnPrintsTTYOutput(t *testing.T) {
	saveConfig := config
	saveOneTurn := oneTurn
	saveIsOutputTTY := IsOutputTTY
	defer func() {
		config = saveConfig
		oneTurn = saveOneTurn
		IsOutputTTY = saveIsOutputTTY
	}()

	config = Config{Chat: true}
	IsOutputTTY = func() bool { return true }
	oneTurn = func(_ context.Context, _ []tea.ProgramOption) (*Mods, error) {
		mods := &Mods{}
		mods.Output = "hello"
		return mods, nil
	}

	stdout := captureStdout(t, func() {
		_, err := runChatTurn(context.Background(), "prompt", nil)
		require.NoError(t, err)
	})

	require.Equal(t, "hello", stdout)
}

func TestRunChatPrintsBannerAndPrompt(t *testing.T) {
	var output bytes.Buffer
	withChatTest(t, "", func(_ *[]string) {
		chatOutput = &output

		require.NoError(t, runChat(context.Background(), nil, nil))

		got := output.String()
		require.Contains(t, got, "mods chat: press Ctrl+C to quit.")
		require.Contains(t, got, "mods> ")
	})
}

func TestGatherInteractivePromptUsesChatComposerForOneShotPrompt(t *testing.T) {
	withInteractivePromptTest(t, func(calls *[]string) {
		config = Config{PersistentConfig: PersistentConfig{
			API:   "openai",
			Model: "gpt-4o",
			APIs:  APIs{{Name: "openai", Models: map[string]Model{"gpt-4o": {}}}},
		}}

		err := gatherInteractivePrompt()

		require.NoError(t, err)
		require.Equal(t, []string{"hello from composer"}, *calls)
		require.Equal(t, "hello from composer", config.Prefix)
	})
}

func TestGatherInteractivePromptComposerCancelReturnsUserCanceled(t *testing.T) {
	withInteractivePromptTest(t, func(calls *[]string) {
		config = Config{PersistentConfig: PersistentConfig{
			API:   "openai",
			Model: "gpt-4o",
			APIs:  APIs{{Name: "openai", Models: map[string]Model{"gpt-4o": {}}}},
		}}
		chatPromptInput = func([]string) (chatPromptResult, bool, error) {
			*calls = append(*calls, "cancel")
			return chatPromptResult{}, true, nil
		}

		err := gatherInteractivePrompt()

		require.Error(t, err)
		merr, ok := err.(modsError)
		require.True(t, ok)
		require.Equal(t, "User canceled.", merr.ReasonText)
		require.Empty(t, config.Prefix)
	})
}

func TestRunChatRendersEnhancedUIOnlyToStderr(t *testing.T) {
	withChatTest(t, "", func(calls *[]string) {
		config.API = "openai"
		config.Model = "gpt-5"
		config.Role = "reviewer"
		IsErrorTTY = func() bool { return true }
		chatTerminalWidth = func() int { return 80 }
		chatPromptInput = func([]string) (chatPromptResult, bool, error) {
			return chatPromptResult{}, true, nil
		}

		stdout := captureStdout(t, func() {
			require.NoError(t, runChat(context.Background(), []string{"hello"}, nil))
		})

		require.Empty(t, stdout)
		require.Equal(t, []string{"hello"}, *calls)
		got := ansi.Strip(chatOutput.(*bytes.Buffer).String())
		require.Contains(t, got, "mods")
		require.Contains(t, got, "openai / gpt-5")
		require.Contains(t, got, "reviewer")
		require.Contains(t, got, "You")
		require.Contains(t, got, "hello")
		require.Contains(t, got, "mods")
		require.Contains(t, got, "Saved")
		require.Contains(t, got, "df31ae2")
		require.NotContains(t, got, "Session saved:")
	})
}

func TestRunChatPassesAccumulatedHistoryToPrompt(t *testing.T) {
	withChatTest(t, "", func(calls *[]string) {
		IsErrorTTY = func() bool { return true }
		prompts := []string{"second"}
		var histories [][]string
		chatPromptInput = func(history []string) (chatPromptResult, bool, error) {
			histories = append(histories, append([]string(nil), history...))
			if len(prompts) == 0 {
				return chatPromptResult{}, true, nil
			}
			prompt := prompts[0]
			prompts = prompts[1:]
			return chatPromptResult{Prompt: prompt}, false, nil
		}

		require.NoError(t, runChat(context.Background(), []string{"first"}, nil))

		require.Equal(t, []string{"first", "second"}, *calls)
		require.Equal(t, [][]string{{"first"}, {"first", "second"}}, histories)
	})
}

func TestChatBannerWrapsMetadataWithoutRepeatingActions(t *testing.T) {
	saveConfig := config
	t.Cleanup(func() { config = saveConfig })
	config.API = "anthropic"
	config.Model = "claude-sonnet"
	config.Role = "default"

	for _, width := range []int{28, 30, 60, 80, 120} {
		rendered := renderChatBanner(width)
		for _, line := range strings.Split(rendered, "\n") {
			require.LessOrEqual(t, lipgloss.Width(line), width, line)
		}
		plain := ansi.Strip(rendered)
		require.Contains(t, plain, "mods")
		require.Contains(t, strings.Join(strings.Fields(plain), " "), "anthropic / claude-sonnet")
		require.NotContains(t, plain, "Ctrl+Enter")
		require.NotContains(t, plain, "/exit")
		require.NotContains(t, plain, "/quit")
	}
}

func TestChatStylesFollowConfiguredTheme(t *testing.T) {
	saveConfig := config
	t.Cleanup(func() { config = saveConfig })

	tests := map[string]color.Color{
		"charm":      lipgloss.Color("#7D56F4"),
		"dracula":    lipgloss.Color("#BD93F9"),
		"catppuccin": lipgloss.Color("#CBA6F7"),
		"base16":     lipgloss.Color("#7CAFC2"),
		"unknown":    lipgloss.Color("#7D56F4"),
	}
	for theme, accent := range tests {
		config.Theme = theme
		require.Equal(t, accent, makeChatStyles().interaction.Palette.Accent)
	}
}

func TestChatPromptEnterAddsNewlineAndCtrlJSubmits(t *testing.T) {
	model := newChatPromptModel(nil)
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyExtended, Text: "hello"})
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyEnter})
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyExtended, Text: "world"})
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})

	require.True(t, model.done)
	require.False(t, model.exit)
	require.Equal(t, "hello\nworld", model.prompt)
}

func TestChatPromptEnhancedCtrlEnterSubmits(t *testing.T) {
	model := newChatPromptModel(nil)
	model.textarea.SetValue("hello")
	updated, _ := model.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModCtrl})
	result := updated.(chatPromptModel)
	require.True(t, result.done)
	require.Equal(t, "hello", result.prompt)
}

func TestChatPromptCtrlSSubmits(t *testing.T) {
	model := newChatPromptModel(nil)
	model.textarea.SetValue("hello")
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	require.True(t, model.done)
	require.Equal(t, "hello", model.prompt)
}

func TestChatPromptEnhancedCtrlCExits(t *testing.T) {
	model := newChatPromptModel(nil)
	updated, _ := model.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	result := updated.(chatPromptModel)
	require.True(t, result.done)
	require.True(t, result.exit)
}

func TestChatPromptEmacsEditing(t *testing.T) {
	model := newChatPromptModel(nil)
	model.textarea.SetValue("hello world")
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyExtended, Text: "X"})
	require.Equal(t, "Xhello world", model.textarea.Value())

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 'e', Mod: tea.ModCtrl})
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyExtended, Text: "Y"})
	require.Equal(t, "Xhello worldY", model.textarea.Value())

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl})
	require.Equal(t, "Xhello ", model.textarea.Value())
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	require.Equal(t, "Xhello worldY", model.textarea.Value())
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	require.Empty(t, model.textarea.Value())
}

func TestChatPromptChineseDeletionKeepsRemainingTextVisible(t *testing.T) {
	for name, keys := range map[string][]tea.KeyPressMsg{
		"backspace": {{Code: tea.KeyLeft}, {Code: tea.KeyBackspace}},
		"delete":    {{Code: tea.KeyHome}, {Code: tea.KeyDelete}},
	} {
		t.Run(name, func(t *testing.T) {
			model := newChatPromptModel(nil)
			model.resize(80)
			model = updateChatPrompt(t, model, tea.PasteMsg{Content: "你好"})
			var output bytes.Buffer
			renderer := uv.NewTerminalRenderer(&output, []string{"TERM=xterm-256color"})
			renderer.SetColorProfile(colorprofile.Ascii)
			renderer.Resize(80, 24)
			renderer.SetRelativeCursor(true)
			draw := func() {
				buffer := uv.NewScreenBuffer(80, lipgloss.Height(model.View().Content))
				uv.NewStyledString(model.View().Content).Draw(buffer, buffer.Bounds())
				renderer.Render(buffer.RenderBuffer)
				require.NoError(t, renderer.Flush())
			}
			draw()
			for _, key := range keys {
				output.Reset()
				model = updateChatPrompt(t, model, key)
				draw()
			}
			require.Equal(t, "好", model.textarea.Value())
			require.Contains(t, ansi.Strip(model.View().Content), "好")
			require.Contains(t, output.String(), "好")
			// Checking View alone misses this regression: the renderer wrote
			// 好, moved back onto its continuation cell, then erased the glyph.
			require.NotContains(t, output.String(), "好"+ansi.CursorBackward(1)+ansi.EraseLineRight)
			require.Equal(t, 2, model.View().Cursor.X)
		})
	}
}

func TestChatPromptDeletePreservesFollowingLine(t *testing.T) {
	for _, text := range []string{"ab\ncd", "你好\n世界", strings.Repeat("界", 20) + "你好\n世界"} {
		t.Run(text, func(t *testing.T) {
			model := newChatPromptModel(nil)
			model.resize(20)
			model = updateChatPrompt(t, model, tea.PasteMsg{Content: text})
			model.textarea.MoveToBegin()
			lines := strings.SplitN(text, "\n", 2)
			first := []rune(lines[0])
			model.textarea.SetCursorColumn(len(first) - 1)
			model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyDelete})
			remaining := string(first[:len(first)-1])
			require.Equal(t, remaining+"\n"+lines[1], model.textarea.Value())
			// Deleting again at the line boundary should merge the two lines.
			model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyDelete})
			require.Equal(t, remaining+lines[1], model.textarea.Value())
		})
	}
}

func TestChatPromptChineseKillAndYank(t *testing.T) {
	for _, tt := range []struct {
		text   string
		column int
		key    rune
		after  string
		killed string
	}{
		{"你们", 1, 'u', "们", "你"},
		{"你们你", 2, 'u', "你", "你们"},
		{"上一行\n你们你", 2, 'u', "上一行\n你", "你们"},
		{"你们你", 1, 'k', "你", "们你"},
		{"你们 你", 2, 'w', " 你", "你们"},
		{"上一行\n下一行", 0, 'u', "上一行下一行", "\n"},
	} {
		t.Run(tt.text+"/ctrl+"+string(tt.key), func(t *testing.T) {
			model := newChatPromptModel(nil)
			model = updateChatPrompt(t, model, tea.PasteMsg{Content: tt.text})
			model.textarea.SetCursorColumn(tt.column)
			model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tt.key, Mod: tea.ModCtrl})
			require.Equal(t, tt.after, model.textarea.Value())
			require.Equal(t, tt.killed, model.killText)
			model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
			require.Equal(t, tt.text, model.textarea.Value())
		})
	}
}

func TestChatPromptUpDownCyclesHistoryAndRestoresDraft(t *testing.T) {
	model := newChatPromptModel([]string{"first", "second"})
	model.textarea.SetValue("draft")

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, "second", model.textarea.Value())
	require.Equal(t, 1, model.historyIndex)

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, "first", model.textarea.Value())
	require.Equal(t, 0, model.historyIndex)

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, "first", model.textarea.Value())
	require.Equal(t, 0, model.historyIndex)

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, "second", model.textarea.Value())
	require.Equal(t, 1, model.historyIndex)

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, "draft", model.textarea.Value())
	require.Equal(t, 2, model.historyIndex)
}

func TestChatPromptHistoryNavigationPreservesMultilineArrowMovement(t *testing.T) {
	model := newChatPromptModel([]string{"previous"})
	model.textarea.SetValue("one\ntwo")
	model.textarea.MoveToEnd()
	require.Equal(t, 1, model.textarea.Line())

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, "one\ntwo", model.textarea.Value())
	require.Equal(t, 0, model.textarea.Line())
	require.Equal(t, 1, model.historyIndex)

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, "previous", model.textarea.Value())
	require.Equal(t, 0, model.historyIndex)
}

func TestChatPromptHistoryNavigationPreservesWrappedLineMovement(t *testing.T) {
	oldWrap := config.WordWrap
	config.WordWrap = 80
	t.Cleanup(func() { config.WordWrap = oldWrap })
	model := newChatPromptModel([]string{"previous"})
	model.resize(18)
	model.textarea.SetValue(strings.Repeat("wrapped ", 8))
	model.textarea.MoveToEnd()
	require.Greater(t, model.textarea.LineInfo().RowOffset, 0)

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyUp})
	require.NotEqual(t, "previous", model.textarea.Value())
	require.Equal(t, 1, model.historyIndex)

	for model.textarea.LineInfo().RowOffset > 0 {
		model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyUp})
	}
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, "previous", model.textarea.Value())
	require.Equal(t, 0, model.historyIndex)
}

func TestChatPromptDownMovesWithinMultilineInputBeforeHistory(t *testing.T) {
	model := newChatPromptModel([]string{"previous"})
	model.textarea.SetValue("one\ntwo")
	model.textarea.MoveToBegin()
	require.Equal(t, 0, model.textarea.Line())

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, "one\ntwo", model.textarea.Value())
	require.Equal(t, 1, model.textarea.Line())
	require.Equal(t, 1, model.historyIndex)
}

func TestChatPromptOmitsHistoryHint(t *testing.T) {
	require.NotContains(t, ansi.Strip(newChatPromptModel(nil).View().Content), "History")
	require.NotContains(t, ansi.Strip(newChatPromptModel([]string{"previous"}).View().Content), "History")
}

func TestRunInteractiveChatPromptRecognizesKittyCtrlEnter(t *testing.T) {
	saveInput := chatInput
	saveOutput := chatOutput
	t.Cleanup(func() {
		chatInput = saveInput
		chatOutput = saveOutput
	})
	chatInput = strings.NewReader("hello\x1b[13;5u")
	chatOutput = &bytes.Buffer{}

	prompt, exit, err := runInteractiveChatPrompt(nil)
	require.NoError(t, err)
	require.False(t, exit)
	require.Equal(t, "hello", prompt.Prompt)
}

func TestRunInteractiveChatPromptRecognizesKittyCtrlS(t *testing.T) {
	saveInput := chatInput
	saveOutput := chatOutput
	t.Cleanup(func() {
		chatInput = saveInput
		chatOutput = saveOutput
	})
	chatInput = strings.NewReader("hello\x1b[115;5u")
	chatOutput = &bytes.Buffer{}

	prompt, exit, err := runInteractiveChatPrompt(nil)
	require.NoError(t, err)
	require.False(t, exit)
	require.Equal(t, "hello", prompt.Prompt)
}

func TestRunInteractiveChatPromptRecognizesKittyCtrlC(t *testing.T) {
	saveInput := chatInput
	saveOutput := chatOutput
	t.Cleanup(func() {
		chatInput = saveInput
		chatOutput = saveOutput
	})
	chatInput = strings.NewReader("\x1b[99;5u")
	chatOutput = &bytes.Buffer{}

	prompt, exit, err := runInteractiveChatPrompt(nil)
	require.NoError(t, err)
	require.True(t, exit)
	require.Empty(t, prompt)
}

func TestChatPromptIgnoresBlankCtrlEnterAndCtrlCExits(t *testing.T) {
	model := newChatPromptModel(nil)
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
	require.False(t, model.done)

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	require.True(t, model.done)
	require.True(t, model.exit)
	require.Empty(t, model.prompt)
}

func TestChatPromptResizesWithinBounds(t *testing.T) {
	oldWrap := config.WordWrap
	config.WordWrap = 80
	t.Cleanup(func() { config.WordWrap = oldWrap })
	model := newChatPromptModel(nil)
	require.True(t, model.textarea.DynamicHeight)
	require.Equal(t, chatMinHeight, model.textarea.MinHeight)
	require.Equal(t, chatMaxHeight, model.textarea.MaxHeight)
	require.Equal(t, chatMinHeight, model.textarea.Height())

	model = updateChatPrompt(t, model, tea.WindowSizeMsg{Width: 28, Height: 20})
	model.textarea.SetValue(strings.Repeat("a long wrapped line ", 12))
	require.Equal(t, chatMaxHeight, model.textarea.Height())

	for _, line := range strings.Split(model.View().Content, "\n") {
		require.LessOrEqual(t, lipgloss.Width(line), 28)
	}

	model.textarea.SetValue("short")
	require.Equal(t, chatMinHeight, model.textarea.Height())
}

func TestChatPromptDynamicHeightTracksPasteAndTerminalResize(t *testing.T) {
	oldWrap := config.WordWrap
	config.WordWrap = 80
	t.Cleanup(func() { config.WordWrap = oldWrap })
	model := newChatPromptModel(nil)
	model = updateChatPrompt(t, model, tea.WindowSizeMsg{Width: 28, Height: 20})
	model = updateChatPrompt(t, model, tea.PasteMsg{Content: strings.Repeat("wrapped content ", 12)})
	require.Equal(t, chatMaxHeight, model.textarea.Height())

	model = updateChatPrompt(t, model, tea.WindowSizeMsg{Width: 120, Height: 20})
	// A wider terminal reduces the soft-wrapped editor height.
	require.Equal(t, 2, model.textarea.Height())

	model = updateChatPrompt(t, model, tea.WindowSizeMsg{Width: 28, Height: 20})
	require.Equal(t, chatMaxHeight, model.textarea.Height())
}

func TestChatPromptEnterInsertsNewlineAfterLargePaste(t *testing.T) {
	model := newChatPromptModel(nil)
	content := strings.Repeat("pasted line\n", chatMaxHeight+2) + "last"
	model = updateChatPrompt(t, model, tea.PasteMsg{Content: content})
	require.Greater(t, model.textarea.LineCount(), chatMaxHeight)
	model.textarea.MoveToEnd()

	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, content+"\n", model.textarea.Value())
}

func TestChatPromptTracksTerminalWidth(t *testing.T) {
	model := newChatPromptModel(nil)
	for _, width := range []int{60, 120, 180, 72} {
		model = updateChatPrompt(t, model, tea.WindowSizeMsg{Width: width, Height: 30})
		require.Equal(t, width, model.width)

		widest := 0
		for _, line := range strings.Split(model.View().Content, "\n") {
			lineWidth := lipgloss.Width(line)
			require.LessOrEqual(t, lineWidth, width, line)
			widest = max(widest, lineWidth)
		}
		require.Equal(t, width, widest, "message input should match the terminal width")
	}
}

func TestChatPromptTypingKeepsActionRowStable(t *testing.T) {
	model := newChatPromptModel(nil)
	model = updateChatPrompt(t, model, tea.WindowSizeMsg{Width: 30, Height: 20})
	before := chatActionLine(model.View().Content, "Ctrl+S", "Send")
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyExtended, Text: "a"})
	after := chatActionLine(model.View().Content, "Ctrl+S", "Send")
	require.NotEqual(t, -1, before)
	require.Equal(t, before, after)
}

func TestChatPromptUsesRealCursorAtEmptyPlaceholder(t *testing.T) {
	model := newChatPromptModel(nil)
	view := model.View()
	visible := ansi.Strip(view.Content)
	require.NotContains(t, visible, "▏")
	require.Contains(t, visible, "Type a message…")
	require.NotNil(t, view.Cursor)

	styles := makeChatStyles()
	require.Equal(t, styles.text.GetBackground(), model.textarea.Styles().Focused.Base.GetBackground())
}

func TestChatPromptRealCursorTracksTextWrappingAndResize(t *testing.T) {
	model := newChatPromptModel(nil)
	model.resize(24)

	assertCursor := func() {
		t.Helper()
		local := model.textarea.Cursor()
		view := model.View()
		require.NotNil(t, local)
		require.NotNil(t, view.Cursor)
		require.Equal(t, local.X+2, view.Cursor.X)
		require.Equal(t, local.Y+2, view.Cursor.Y)
	}

	assertCursor()
	model.textarea.SetValue("中文abc")
	model.textarea.CursorEnd()
	assertCursor()
	model.textarea.SetValue("第一行\n第二行")
	model.textarea.CursorEnd()
	assertCursor()
	model.textarea.SetValue(strings.Repeat("界", 30))
	model.textarea.CursorEnd()
	assertCursor()
	model.resize(16)
	assertCursor()
	model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: tea.KeyLeft})
	assertCursor()
}

func chatActionLine(view, keyText, label string) int {
	for i, line := range strings.Split(ansi.Strip(view), "\n") {
		if strings.Contains(line, keyText) && strings.Contains(line, label) {
			return i
		}
	}
	return -1
}

func updateChatPrompt(t *testing.T, model chatPromptModel, msg tea.Msg) chatPromptModel {
	t.Helper()
	updated, _ := model.Update(msg)
	result, ok := updated.(chatPromptModel)
	require.True(t, ok)
	return result
}

func withChatTest(t *testing.T, input string, fn func(calls *[]string)) {
	t.Helper()

	saveConfig := config
	saveIsInputTTY := IsInputTTY
	saveIsErrorTTY := IsErrorTTY
	saveChatTurn := chatTurn
	saveChatPromptInput := chatPromptInput
	saveChatTerminalWidth := chatTerminalWidth
	saveChatInput := chatInput
	saveChatOutput := chatOutput
	defer func() {
		config = saveConfig
		IsInputTTY = saveIsInputTTY
		IsErrorTTY = saveIsErrorTTY
		chatTurn = saveChatTurn
		chatPromptInput = saveChatPromptInput
		chatTerminalWidth = saveChatTerminalWidth
		chatInput = saveChatInput
		chatOutput = saveChatOutput
	}()

	config = Config{Chat: true}
	IsInputTTY = func() bool { return true }
	IsErrorTTY = func() bool { return false }
	chatInput = strings.NewReader(input)
	chatOutput = &bytes.Buffer{}
	calls := []string{}
	chatTurn = func(ctx context.Context, prompt string, _ []tea.ProgramOption) (*Mods, error) {
		calls = append(calls, prompt)
		turnConfig(ctx).SessionWriteToID = "df31ae23ab8b75b5643c2f846c570997edc71333"
		return &Mods{Config: turnConfig(ctx)}, nil
	}

	fn(&calls)
}

func withInteractivePromptTest(t *testing.T, fn func(calls *[]string)) {
	t.Helper()

	saveConfig := config
	saveIsInputTTY := IsInputTTY
	saveIsErrorTTY := IsErrorTTY
	saveAskInfoPrompt := askInfoPrompt
	saveChatPromptInput := chatPromptInput
	saveChatInput := chatInput
	saveChatOutput := chatOutput
	defer func() {
		config = saveConfig
		IsInputTTY = saveIsInputTTY
		IsErrorTTY = saveIsErrorTTY
		askInfoPrompt = saveAskInfoPrompt
		chatPromptInput = saveChatPromptInput
		chatInput = saveChatInput
		chatOutput = saveChatOutput
	}()

	IsInputTTY = func() bool { return true }
	IsErrorTTY = func() bool { return true }
	chatInput = strings.NewReader("")
	chatOutput = &bytes.Buffer{}
	calls := []string{}
	chatPromptInput = func([]string) (chatPromptResult, bool, error) {
		calls = append(calls, "hello from composer")
		return chatPromptResult{Prompt: "hello from composer"}, false, nil
	}

	fn(&calls)
}

func TestRenderChatSavedNerdGlyphs(t *testing.T) {
	saveConfig := config
	saveIsErrorTTY := IsErrorTTY
	saveChatOutput := chatOutput
	t.Cleanup(func() {
		config = saveConfig
		IsErrorTTY = saveIsErrorTTY
		chatOutput = saveChatOutput
	})

	config = Config{}
	config.NerdFontGlyphs = true
	IsErrorTTY = func() bool { return true }
	chatOutput = &bytes.Buffer{}

	renderChatSaved("df31ae23ab8b75b5643c2f846c570997edc71333")

	got := ansi.Strip(chatOutput.(*bytes.Buffer).String())
	require.Contains(t, got, ui.NerdMark+" Saved")
	require.NotContains(t, got, "✓")

	banner := ansi.Strip(renderChatBanner(80))
	require.Contains(t, banner, ui.NerdSparkle+" mods chat")
	require.NotContains(t, banner, "◆")

	model := newChatPromptModel(nil)
	model.media = []proto.MediaAttachment{
		{Kind: "image", Source: "shot.png"},
		{Kind: "audio", Source: "clip.wav"},
		{Kind: "video", Source: "demo.mp4"},
		{Kind: "other", Source: "doc.bin"},
	}
	promptView := ansi.Strip(model.View().Content)
	require.Contains(t, promptView, ui.NerdImage+" shot.png")
	require.Contains(t, promptView, ui.NerdAudio+" clip.wav")
	require.Contains(t, promptView, ui.NerdVideo+" demo.mp4")
	require.Contains(t, promptView, ui.NerdAttach+" doc.bin")
}

func TestChatBannerShowsBrandAndRule(t *testing.T) {
	saveConfig := config
	t.Cleanup(func() { config = saveConfig })
	config.API = "openai"
	config.Model = "gpt-5"
	config.Role = "reviewer"

	rendered := ansi.Strip(renderChatBanner(80))
	require.Contains(t, rendered, "◆ mods chat")
	require.Contains(t, rendered, "openai / gpt-5")
	require.Contains(t, rendered, "─")
	require.NotContains(t, rendered, "Ctrl+Enter")
}

func TestChatBannerCanHideWorkingDirectory(t *testing.T) {
	saved := config
	t.Cleanup(func() { config = saved })
	config.WorkingDir = t.TempDir()
	config.HideChatPath = false
	require.NotEmpty(t, chatWorkingDir())
	config.HideChatPath = true
	require.Empty(t, chatWorkingDir())
	require.NotContains(t, renderChatBanner(80), config.WorkingDir)
}

func TestChatPromptSoftWrapUsesTerminalWidthIndependentlyOfOutput(t *testing.T) {
	oldWrap := config.WordWrap
	t.Cleanup(func() { config.WordWrap = oldWrap })
	for _, outputWidth := range []int{0, 40, 80} {
		config.WordWrap = outputWidth
		model := newChatPromptModel(nil)
		model.resize(140)
		content := strings.Repeat("x", 120)
		model = updateChatPrompt(t, model, tea.PasteMsg{Content: content})
		require.Equal(t, 1, model.textarea.Height())
		for range 40 {
			model = updateChatPrompt(t, model, tea.KeyPressMsg{Code: 'x', Text: "x"})
		}
		require.Equal(t, 2, model.textarea.Height())
		require.Equal(t, strings.Repeat("x", 160), model.textarea.Value())
		require.Equal(t, 1, model.textarea.LineCount())
		require.Greater(t, model.textarea.LineInfo().RowOffset, 0)
		model.resize(200)
		require.Equal(t, 1, model.textarea.Height())
	}
}

func TestFinishOneTurnProgramTreatsConsoleInterruptAsCancellation(t *testing.T) {
	mods := &Mods{}
	mods.Output = "partial answer"
	interrupted := fmt.Errorf("%w: %w", tea.ErrProgramKilled, tea.ErrInterrupted)

	result, err := finishOneTurnProgram(mods, interrupted)

	require.NoError(t, err)
	require.Same(t, mods, result)
	require.True(t, result.TurnCanceled)
	require.Equal(t, "partial answer", result.Output)
}

func TestFinishOneTurnProgramReportsOtherRunErrorsAsProgramFailure(t *testing.T) {
	boom := errors.New("renderer stopped")

	_, err := finishOneTurnProgram(&Mods{}, fmt.Errorf("%w: %w", tea.ErrProgramKilled, boom))

	require.Error(t, err)
	merr, ok := err.(modsError)
	require.True(t, ok)
	require.Equal(t, "Bubble Tea program failed.", merr.ReasonText)
	require.ErrorIs(t, err, boom)
	require.NotContains(t, err.Error(), "Couldn't start")
}

func TestFinishOneTurnProgramPropagatesTurnError(t *testing.T) {
	mods := &Mods{}
	want := modsError{Err: errors.New("boom"), ReasonText: "Turn failed."}
	mods.Error = &want

	result, err := finishOneTurnProgram(mods, nil)

	require.Same(t, mods, result)
	require.Equal(t, want, err)
}

func TestRunChatStopsAfterSignalCancelledItsContext(t *testing.T) {
	withChatTest(t, "second\n", func(calls *[]string) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		chatTurn = func(ctx context.Context, prompt string, _ []tea.ProgramOption) (*Mods, error) {
			*calls = append(*calls, prompt)
			cancel()
			return &Mods{Config: turnConfig(ctx), TurnCanceled: true}, nil
		}

		require.NoError(t, runChat(ctx, []string{"first"}, nil))
		require.Equal(t, []string{"first"}, *calls)
	})
}
