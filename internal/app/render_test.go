package app

import (
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/ui"
	"github.com/stretchr/testify/require"
)

func newRenderTestMods(t *testing.T, thought string) *Mods {
	t.Helper()
	m := &Mods{
		Config:       &Config{},
		Styles:       makeStyles(true),
		state:        responseState,
		Thought:      thought,
		contentMutex: &sync.Mutex{},
		width:        40,
	}
	return m
}

func TestRenderMarkdownUsesConfiguredRendererWithoutMutatingOutput(t *testing.T) {
	gr, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle("notty"),
		glamour.WithWordWrap(30),
	)
	require.NoError(t, err)
	m := &Mods{
		glam: gr,
		outputRenderer: outputRenderer{
			Output:     "original",
			glamOutput: "rendered original",
		},
	}

	got, err := m.RenderMarkdown("# Skills\n\n- **alpha** — a description with enough words to wrap\n")

	require.NoError(t, err)
	require.Contains(t, got, "Skills")
	require.Contains(t, got, "alpha")
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		require.LessOrEqual(t, lipgloss.Width(line), 30)
	}
	require.Equal(t, "original", m.Output)
	require.Equal(t, "rendered original", m.glamOutput)
}

func TestThoughtMarkdown(t *testing.T) {
	t.Run("renders a labelled blockquote and a horizontal rule", func(t *testing.T) {
		got := thoughtMarkdown("The user is asking about X.\nI should consider Y.")
		require.Contains(t, got, "> **💭 thinking**", "should include the labelled blockquote header")
		require.Contains(t, got, "> The user is asking about X.", "first body line should be quoted")
		require.Contains(t, got, "> I should consider Y.", "second body line should be quoted")
		require.Contains(t, got, "\n---\n", "should include a horizontal rule separating thought from answer")
	})

	t.Run("blank lines become bare quote markers", func(t *testing.T) {
		got := thoughtMarkdown("line one\n\nline three")
		require.Contains(t, got, ">\n", "blank thought lines should be rendered as bare > markers")
		require.Contains(t, got, "> line one")
		require.Contains(t, got, "> line three")
	})
}

func TestThoughtDisplayBlock(t *testing.T) {
	t.Run("renders an interaction panel without the raw thinking marker", func(t *testing.T) {
		got := thoughtDisplayBlock(makeStyles(true).Interaction, 60, "The user is asking about X.\nI should consider Y.")
		plain := ansi.Strip(got)

		require.Contains(t, got, "│")
		require.Contains(t, plain, "Thinking")
		require.NotContains(t, plain, "-t")
		require.Contains(t, plain, "The user is asking about X.")
		require.Contains(t, plain, "I should consider Y.")
		require.NotContains(t, plain, "💭")
		require.NotContains(t, plain, "**")
		require.NotContains(t, plain, "---")
	})

	t.Run("blank lines are preserved in the panel body", func(t *testing.T) {
		got := thoughtDisplayBlock(makeStyles(true).Interaction, 60, "line one\n\nline three")
		plain := ansi.Strip(got)

		require.Contains(t, plain, "line one")
		require.Contains(t, plain, "line three")
		require.NotContains(t, plain, "---")
	})
}

func TestFlushThought(t *testing.T) {
	t.Run("non-empty thought is appended to output as a blockquote", func(t *testing.T) {
		m := newRenderTestMods(t, "deep thought\nsecond line")
		m.Config.Raw = true

		m.flushThought()

		require.True(t, m.thoughtFlushed)
		require.Contains(t, m.Output, "> **💭 thinking**")
		require.Contains(t, m.Output, "> deep thought")
		require.Contains(t, m.Output, "---")
	})

	t.Run("empty thought flushes nothing but marks flushed", func(t *testing.T) {
		m := newRenderTestMods(t, "   \n\t ")
		m.Config.Raw = true

		m.flushThought()

		require.True(t, m.thoughtFlushed, "thoughtFlushed should be set so we do not retry")
		require.Empty(t, m.Output, "no blockquote should be emitted for an empty thought")
	})

	t.Run("thought is trimmed before rendering", func(t *testing.T) {
		m := newRenderTestMods(t, "\n\n  actual thought  \n\n")
		m.Config.Raw = true

		m.flushThought()

		require.Contains(t, m.Output, "> actual thought")
	})

	t.Run("tty display folds thinking until expanded while raw output stays stable", func(t *testing.T) {
		oldExportedIsOutputTTY := IsOutputTTY
		IsOutputTTY = func() bool { return true }
		defer func() {
			IsOutputTTY = oldExportedIsOutputTTY
		}()

		gr, err := glamour.NewTermRenderer(glamour.WithStandardStyle("dark"))
		require.NoError(t, err)

		m := newRenderTestMods(t, "deep thought\nsecond line")
		m.glam = gr
		m.glamViewport = viewport.New(viewport.WithWidth(80), viewport.WithHeight(20))
		m.width = 80

		m.flushThought()

		require.True(t, m.thoughtFlushed)
		require.Contains(t, m.Output, "> **💭 thinking**")
		require.Contains(t, m.Output, "\n---\n")
		require.NotContains(t, m.displayOutput, "> _thinking_")
		require.Contains(t, m.displayOutput, "MODS_DISPLAY_BLOCK_")
		require.NotContains(t, m.displayOutput, "💭")
		require.NotContains(t, m.displayOutput, "**")
		require.NotContains(t, m.displayOutput, "\n---\n")
		plain := ansi.Strip(m.glamOutput)
		require.Contains(t, plain, "Thinking")
		require.Contains(t, plain, "24 chars", "collapsed summary should report the reasoning size")
		require.Contains(t, plain, "deep thought", "collapsed summary should keep a one-line preview")
		require.NotContains(t, plain, "second line", "collapsed summary must not spill the full reasoning")
		require.NotContains(t, plain, "MODS_DISPLAY_BLOCK_")
		require.NotContains(t, m.glamOutput, "💭")
		require.True(t, m.hasFoldableActivity(), "a folded thinking panel must be expandable via Ctrl+O")

		// Expanding the activity fold swaps the summary for the full panel.
		m.activityExpanded = true
		m.renderDirty = true
		m.flushRender()
		plain = ansi.Strip(m.glamOutput)
		require.Contains(t, m.glamOutput, "│")
		require.Contains(t, plain, "Thinking")
		require.Contains(t, plain, "deep thought")
		require.Contains(t, plain, "second line")
		require.NotContains(t, plain, "MODS_DISPLAY_BLOCK_")
		require.NotContains(t, m.glamOutput, "💭")
	})
}

func TestReplaceDisplayBlocks(t *testing.T) {
	m := &Mods{}
	marker := m.nextDisplayBlockMarker("│ THINKING\n│ body")

	got := m.replaceDisplayBlocks("before\n" + marker + "\nafter")

	require.Equal(t, "before\n│ THINKING\n│ body\nafter", got)
}

func TestCompletionOutputThoughtField(t *testing.T) {
	// Make sure the Update loop accumulates chunk.Thought into m.Thought and
	// flushes it on the first content chunk.

	m := &Mods{
		Config:              &Config{},
		Styles:              makeStyles(true),
		state:               requestState,
		contentMutex:        &sync.Mutex{},
		thinkActive:         true,
		showOperationStatus: true,
		reviewer:            &toolReviewer{},
	}
	m.Config.Raw = true

	// A thought-only chunk should accumulate but not flush.
	_, _ = m.Update(streamEventMsg{
		kind:   streamEventChunk,
		chunk:  proto.Chunk{Thought: "step one\nstep two"},
		runner: newStreamRunner(staticStream{}, nil, nil, func(err error) tea.Msg { return nil }),
	})
	require.Equal(t, "step one\nstep two", m.Thought)
	require.False(t, m.thoughtFlushed, "thought should not be flushed by a thought-only chunk")

	// The first content chunk should flush the thought ahead of the answer.
	_, _ = m.Update(streamEventMsg{
		kind:   streamEventChunk,
		chunk:  proto.Chunk{Content: "the answer"},
		runner: newStreamRunner(staticStream{}, nil, nil, func(err error) tea.Msg { return nil }),
	})
	require.True(t, m.thoughtFlushed, "first content chunk should flush the thought")
	require.Contains(t, m.Output, "> **💭 thinking**")
	require.Contains(t, m.Output, "> step one")
	thoughtIdx := strings.Index(m.Output, "step one")
	answerIdx := strings.Index(m.Output, "the answer")
	require.Less(t, thoughtIdx, answerIdx, "thinking block should appear before the answer")
}

func TestCompletionOutputDiscardsThoughtFieldWhenThinkInactive(t *testing.T) {
	m := &Mods{
		Config:              &Config{},
		Styles:              makeStyles(true),
		state:               requestState,
		contentMutex:        &sync.Mutex{},
		thinkActive:         false,
		showOperationStatus: true,
		reviewer:            &toolReviewer{},
	}
	m.Config.Raw = true
	runner := newStreamRunner(staticStream{}, nil, nil, func(err error) tea.Msg { return nil })

	_, _ = m.Update(streamEventMsg{
		kind:   streamEventChunk,
		chunk:  proto.Chunk{Thought: "private reasoning"},
		runner: runner,
	})
	_, _ = m.Update(streamEventMsg{
		kind:   streamEventChunk,
		chunk:  proto.Chunk{Content: "final answer"},
		runner: runner,
	})

	require.Equal(t, "final answer", m.Output)
	require.NotContains(t, m.Output, "private reasoning")
	require.True(t, m.thoughtFlushed)
}

func TestCompletionOutputTrimsLeadingNewlineOfFirstAnswerChunk(t *testing.T) {
	m := &Mods{
		Config:              &Config{},
		Styles:              makeStyles(true),
		state:               requestState,
		contentMutex:        &sync.Mutex{},
		thinkActive:         false,
		showOperationStatus: true,
		reviewer:            &toolReviewer{},
	}
	m.Config.Raw = true

	// A leftover leading newline (from a stripped </think>) must not start
	// the answer with a blank line.
	_, _ = m.Update(streamEventMsg{
		kind:   streamEventChunk,
		chunk:  proto.Chunk{Content: "\n你好"},
		runner: newStreamRunner(staticStream{}, nil, nil, func(err error) tea.Msg { return nil }),
	})
	require.Equal(t, "你好", m.Output)
}

func TestCompletionOutputSeparatesResponsesAfterToolCall(t *testing.T) {
	m := &Mods{
		Config:              &Config{},
		Styles:              makeStyles(true),
		state:               requestState,
		contentMutex:        &sync.Mutex{},
		showOperationStatus: true,
		reviewer:            &toolReviewer{},
	}
	m.Config.Raw = true
	errh := func(error) tea.Msg { return nil }

	_, _ = m.Update(streamEventMsg{
		kind:   streamEventChunk,
		chunk:  proto.Chunk{Content: "I'll check what's available and install GitHub CLI."},
		runner: newStreamRunner(staticStream{}, nil, nil, errh),
	})
	_, _ = m.Update(streamEventMsg{
		kind:    streamEventToolCalls,
		results: []proto.ToolCallStatus{{Name: "shell_run"}},
		runner:  newStreamRunner(staticStream{}, nil, nil, errh),
	})
	require.True(t, m.responseBoundaryPending)

	_, _ = m.Update(streamEventMsg{
		kind:   streamEventChunk,
		chunk:  proto.Chunk{Content: "\nThe installation seems to have succeeded."},
		runner: newStreamRunner(staticStream{}, nil, nil, errh),
	})

	require.Equal(t, "I'll check what's available and install GitHub CLI.\n\nThe installation seems to have succeeded.", m.Output)
	require.False(t, m.responseBoundaryPending)
}

func TestSessionOutputFlushesForNonTTY(t *testing.T) {
	oldIsOutputTTY := IsOutputTTY
	IsOutputTTY = func() bool { return false }
	t.Cleanup(func() { IsOutputTTY = oldIsOutputTTY })

	// Session continuation appends the saved transcript to the output; the
	// behavior under test is that such appended output still reaches a non-TTY
	// stdout. The command that used to produce it (readFromSession) is gone, so
	// the transcript is appended directly.
	m := &Mods{
		contentMutex: &sync.Mutex{},
		reviewer:     &toolReviewer{},
	}
	m.appendToOutput(proto.Session([]proto.Message{{Role: proto.RoleUser, Content: "show me"}}).String())
	_, _ = m.Update(streamEventMsg{kind: streamEventDone})

	output := captureStdout(t, func() { _ = m.View() })
	require.Contains(t, output, "**User**: show me")
}

// TestRenderWithOperationDropsSpinnerDuringPreOutputReview locks in fix ②:
// when a tool approval is pending and the model hasn't emitted any text yet,
// the spinner must not appear above the approval prompt (it's
// misleading — we're waiting on the user, not generating). Once there is model
// output, it's shown above the prompt as context.
func TestRenderWithOperationDropsSpinnerDuringPreOutputReview(t *testing.T) {
	oldTTY := IsOutputTTY
	IsOutputTTY = func() bool { return true }
	t.Cleanup(func() { IsOutputTTY = oldTTY })

	pendingReviewer := &toolReviewer{
		reviewMode:    ReviewAuto,
		reviewPending: true,
		reviewItem: &toolReviewItem{
			name: "shell_run",
			args: []byte(`{"command":"ls"}`),
			resp: make(chan reviewResponse, 1),
		},
	}
	m := &Mods{
		Config:              &Config{},
		Styles:              makeStyles(true),
		state:               responseState,
		contentMutex:        &sync.Mutex{},
		width:               60,
		showOperationStatus: true,
		reviewer:            pendingReviewer,
		anim:                staticModel("animating"),
	}

	t.Run("no model output yet: spinner paused, review prompt shown", func(t *testing.T) {
		m.responseOutputStarted = false
		got := m.renderWithOperation("")
		require.NotContains(t, got, "animating", "spinner must not appear above the approval prompt")
		require.Contains(t, got, "Run command?")
	})

	t.Run("model output present: output kept above the review prompt", func(t *testing.T) {
		m.responseOutputStarted = true
		got := m.renderWithOperation("partial answer so far")
		require.Contains(t, got, "partial answer so far")
		require.Contains(t, got, "Run command?")
		require.NotContains(t, got, "animating", "spinner stays paused while approval is pending")
	})

	t.Run("model output present: blank row separates output from the review prompt", func(t *testing.T) {
		m.responseOutputStarted = true
		lines := strings.Split(ansi.Strip(m.renderWithOperation("partial answer so far")), "\n")
		contentRow := lineIndexContaining(lines, "partial answer so far")
		require.Empty(t, strings.TrimSpace(lines[contentRow+1]))
		require.Contains(t, lines[contentRow+2], "Run command?")
	})
}

func TestRenderWithOperationShowsSpinnerAndToolLabel(t *testing.T) {
	oldTTY := IsOutputTTY
	IsOutputTTY = func() bool { return true }
	t.Cleanup(func() { IsOutputTTY = oldTTY })

	m := &Mods{
		Config:              &Config{},
		Styles:              makeStyles(true),
		state:               responseState,
		contentMutex:        &sync.Mutex{},
		width:               60,
		showOperationStatus: true,
		reviewer:            &toolReviewer{},
		anim:                staticModel("animating"),
	}
	m.setActiveOperation("Run: find . -name '*.go'")

	t.Run("no model output yet: spinner and tool label both shown", func(t *testing.T) {
		m.responseOutputStarted = false
		got := m.renderWithOperation("")
		require.Contains(t, got, "animating", "spinner stays on while a tool is running")
		require.Contains(t, got, "Run: find")
	})

	t.Run("model output present: output kept above spinner and tool label", func(t *testing.T) {
		m.responseOutputStarted = true
		got := m.renderWithOperation("partial answer so far")
		require.Contains(t, got, "partial answer so far")
		require.Contains(t, got, "animating")
		require.Contains(t, got, "Run: find")
	})

	t.Run("hide-tool-status hides the label but keeps the spinner", func(t *testing.T) {
		m.Config.HideToolStatus = true
		m.responseOutputStarted = false
		got := m.renderWithOperation("")
		require.Contains(t, got, "animating", "spinner stays on even with --hide-tool-status")
		require.NotContains(t, got, "Run: find", "tool label hidden by --hide-tool-status")
	})
}

func TestOperationStatusLineShowsRunningShellBadge(t *testing.T) {
	m := &Mods{
		Config:              &Config{},
		Styles:              makeStyles(true),
		width:               80,
		showOperationStatus: true,
		reviewer:            &toolReviewer{},
	}
	m.setActiveOperation("powershell 测试 GitHub IP · Downloading 42%")

	got := m.operationStatusLine()

	require.Equal(t, "powershell 测试 GitHub IP · Downloading 42%", ansi.Strip(got))
	require.Contains(t, got, "\x1b[")
	require.NotContains(t, ansi.Strip(got), "Running ")
}

func TestOperationStatusLineStylesShellCompletion(t *testing.T) {
	m := &Mods{
		Config: &Config{},
		Styles: makeStyles(true),
		width:  80,
	}
	m.setActiveOperation("✗ powershell npm test · exit 1")

	got := m.operationStatusLine()
	require.Equal(t, "✗ powershell npm test · exit 1", ansi.Strip(got))
	require.Contains(t, got, "\x1b[")
}

func TestToolResultDisplayLineUsesSharedThemeStyles(t *testing.T) {
	var themedSuccess []string
	for _, theme := range []string{"charm", "dracula"} {
		t.Run(theme, func(t *testing.T) {
			styles := ui.MakeStylesWithTheme(theme, true)
			m := &Mods{Styles: styles}

			success := m.toolResultDisplayLine("✓ read mods.go")
			require.Equal(t,
				"  "+styles.Interaction.Success.Render("✓")+" "+styles.Interaction.Body.Render("read")+" "+styles.Interaction.Muted.Render("mods.go"),
				success,
			)
			require.Equal(t, "  ✓ read mods.go", ansi.Strip(success))

			failure := m.toolResultDisplayLine("✗ delete mods.go · failed")
			require.Equal(t,
				"  "+styles.Interaction.Danger.Render("✗")+" "+styles.Interaction.Body.Render("delete")+" "+styles.Interaction.Muted.Render("mods.go")+styles.Interaction.Subtle.Render(" · ")+styles.Interaction.Danger.Render("failed"),
				failure,
			)
			themedSuccess = append(themedSuccess, success)
		})
	}
	require.NotEqual(t, themedSuccess[0], themedSuccess[1], "semantic marker must follow the configured theme")
}

func TestToolResultDisplayLineNerdGlyphs(t *testing.T) {
	styles := ui.MakeStylesWithTheme("dracula", true)
	cfg := &Config{}
	cfg.NerdFontGlyphs = true
	m := &Mods{Styles: styles, Config: cfg}

	success := m.toolResultDisplayLine("✓ read mods.go")
	require.Equal(t,
		"  "+styles.Interaction.Success.Render(ui.NerdMark)+" "+styles.Interaction.Body.Render("read")+" "+styles.Interaction.Muted.Render("mods.go"),
		success,
	)
	require.Equal(t, "  "+ui.NerdMark+" read mods.go", ansi.Strip(success))

	failure := m.toolResultDisplayLine("✗ delete mods.go · failed")
	require.Equal(t,
		"  "+styles.Interaction.Danger.Render(ui.NerdCross)+" "+styles.Interaction.Body.Render("delete")+" "+styles.Interaction.Muted.Render("mods.go")+styles.Interaction.Subtle.Render(" · ")+styles.Interaction.Danger.Render("failed"),
		failure,
	)

	// Loaded context and media use dedicated Nerd Font icons on success,
	// while failures always keep NerdCross.
	require.Contains(t, ansi.Strip(m.toolResultDisplayLine("✓ Project instructions: /repo/AGENTS.md")), "  "+ui.NerdDocument+" Project instructions: /repo/AGENTS.md")
	require.Contains(t, ansi.Strip(m.toolResultDisplayLine("✓ skill ai-year-in-review")), "  "+ui.NerdSkill+" skill ai-year-in-review")
	require.Contains(t, ansi.Strip(m.toolResultDisplayLine("✗ skill missing · not found")), "  "+ui.NerdCross+" skill missing")
	require.Contains(t, ansi.Strip(m.toolResultDisplayLine("✓ images img.png")), "  "+ui.NerdImage+" images img.png")
	require.Contains(t, ansi.Strip(m.toolResultDisplayLine("✓ media clip.mp4")), "  "+ui.NerdAttach+" media clip.mp4")

	// Folded all-read runs use NerdFile; mixed tool runs keep NerdMark.
	readFold := ansi.Strip(m.renderCollapsedActivity([]activityRecord{
		{status: "✓ read a.go", read: true},
		{status: "✓ read b.go", read: true},
	}))
	require.Contains(t, readFold, "  "+ui.NerdFile+" Read 2 files")
	mixedFold := ansi.Strip(m.renderCollapsedActivity([]activityRecord{
		{status: "✓ read a.go", read: true},
		{status: "✓ shell ls"},
	}))
	require.Contains(t, mixedFold, "  "+ui.NerdMark+" 2 tools")

	// Thinking summary and shell completion footer honor NerdFontGlyphs too.
	require.Contains(t, ansi.Strip(m.thoughtSummaryLine("check config")), "  "+ui.NerdThinking+" Thinking")
	require.Contains(t, ansi.Strip(m.shellCompletionStatusLine("✓ shell ls · exit 0")), ui.NerdMark+" shell ls")
	require.Contains(t, ansi.Strip(m.shellCompletionStatusLine("✗ shell ls · exit 1")), ui.NerdCross+" shell ls")
}

func TestToolResultTTYAppendsInlineDisplayBlockWithoutMutatingResponse(t *testing.T) {
	oldErrorTTY := IsErrorTTY
	IsErrorTTY = func() bool { return true }
	t.Cleanup(func() { IsErrorTTY = oldErrorTTY })

	gr, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle("dark"),
		glamour.WithWordWrap(52),
	)
	require.NoError(t, err)
	m := &Mods{
		Config:       &Config{InteractiveTTYAvailable: true},
		Styles:       ui.MakeStylesWithTheme("dracula", true),
		glam:         gr,
		glamViewport: viewport.New(viewport.WithWidth(52), viewport.WithHeight(10)),
		contentMutex: &sync.Mutex{},
		width:        52,
	}
	command := `say -v Kyoko "皇族数の確保に向けた皇室典範改正案は参院特別委員会で審議されました🙂"`
	data := []byte(`{"command":` + strconv.Quote(command) + `}`)
	cmd := m.toolResultOutputCmd("shell_run", data, nil)

	require.Nil(t, cmd)
	require.Empty(t, m.Output)
	require.Empty(t, m.glamOutput)
	require.Len(t, m.displayBlocks, 1)
	require.Equal(t, "MODS_DISPLAY_BLOCK_1\n\n", m.displayOutput)
	status := ToolResultStatus("shell_run", data, nil, m.toolResultStatusWidth())
	activityLine := m.toolResultDisplayLine(status)
	require.Equal(t, activityLine, m.displayBlocks["MODS_DISPLAY_BLOCK_1"])
	require.Contains(t, ansi.Strip(activityLine), "  ✓ shell ")
	require.Contains(t, ansi.Strip(activityLine), " · exit 0")
	require.LessOrEqual(t, lipgloss.Width(activityLine), 52)
	require.Contains(t, activityLine, m.Styles.Interaction.Success.Render("✓"))
}

// TestToolResultInlineBetweenTextRounds locks in the interleaving contract: a
// completed tool call's activity line is appended into the live message stream
// at the current position, between the surrounding text rounds, while the raw
// stream only ever gains whitespace paragraph boundaries.
func TestToolResultInlineBetweenTextRounds(t *testing.T) {
	oldErrorTTY := IsErrorTTY
	IsErrorTTY = func() bool { return true }
	t.Cleanup(func() { IsErrorTTY = oldErrorTTY })
	oldOutputTTY := IsOutputTTY
	IsOutputTTY = func() bool { return true }
	t.Cleanup(func() { IsOutputTTY = oldOutputTTY })

	gr, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle("dark"),
		glamour.WithWordWrap(52),
	)
	require.NoError(t, err)
	m := &Mods{
		Config:       &Config{InteractiveTTYAvailable: true},
		Styles:       ui.MakeStylesWithTheme("dracula", true),
		glam:         gr,
		glamViewport: viewport.New(viewport.WithWidth(52), viewport.WithHeight(10)),
		contentMutex: &sync.Mutex{},
		width:        52,
	}

	m.appendToOutput("intro text")
	cmd := m.toolResultOutputCmd("fs_read_file", []byte(`{"path":"mods.go"}`), nil)
	require.Nil(t, cmd)
	m.appendToOutput("closing text")

	// Raw stream carries only the whitespace paragraph boundary — never any
	// tool-status text.
	require.Equal(t, "intro text\n\nclosing text", m.Output)

	introIdx := strings.Index(m.displayOutput, "intro text")
	markerIdx := strings.Index(m.displayOutput, "MODS_DISPLAY_BLOCK_1")
	closingIdx := strings.Index(m.displayOutput, "closing text")
	require.GreaterOrEqual(t, introIdx, 0)
	require.Greater(t, markerIdx, introIdx)
	require.Greater(t, closingIdx, markerIdx)

	// The newline-bearing appends flush the render; force one final flush so
	// the trailing newline-less "closing text" round is included too (the
	// same thing View does on its next pass).
	m.flushRender()
	plain := ansi.Strip(m.glamOutput)
	railIdx := strings.Index(plain, "  ✓ read mods.go")
	introIdx = strings.Index(plain, "intro text")
	closingIdx = strings.Index(plain, "closing text")
	require.GreaterOrEqual(t, railIdx, 0)
	require.Greater(t, railIdx, introIdx)
	require.Greater(t, closingIdx, railIdx)
	require.NotContains(t, plain, "MODS_DISPLAY_BLOCK_1")
}

// TestConsecutiveToolResultsShareOneBlock locks in the merge contract: a run
// of consecutive tool results shares a single display block so their rail
// lines render adjacently (no blank line between them), while the surrounding
// text rounds keep exactly one blank line of separation.
func TestConsecutiveToolResultsShareOneBlock(t *testing.T) {
	oldErrorTTY := IsErrorTTY
	IsErrorTTY = func() bool { return true }
	t.Cleanup(func() { IsErrorTTY = oldErrorTTY })
	oldOutputTTY := IsOutputTTY
	IsOutputTTY = func() bool { return true }
	t.Cleanup(func() { IsOutputTTY = oldOutputTTY })

	gr, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle("dark"),
		glamour.WithWordWrap(52),
	)
	require.NoError(t, err)
	m := &Mods{
		Config:       &Config{InteractiveTTYAvailable: true},
		Styles:       ui.MakeStylesWithTheme("dracula", true),
		glam:         gr,
		glamViewport: viewport.New(viewport.WithWidth(52), viewport.WithHeight(10)),
		contentMutex: &sync.Mutex{},
		width:        52,
	}

	m.appendToOutput("intro text")
	require.Nil(t, m.toolResultOutputCmd("fs_read_file", []byte(`{"path":"mods.go"}`), nil))
	require.Nil(t, m.toolResultOutputCmd("shell_run", []byte(`{"command":"git diff"}`), nil))
	m.appendToOutput("closing text")
	m.flushRender()

	// The raw stream only ever gained whitespace paragraph boundaries.
	require.Equal(t, "intro text\n\nclosing text", m.Output)
	require.Equal(t, "intro text\n\nMODS_DISPLAY_BLOCK_1\n\nclosing text", m.displayOutput)

	// Both records merged into a single block: two rail lines joined by
	// exactly one newline.
	require.Len(t, m.displayBlocks, 1)
	status1 := m.toolResultDisplayLine(ToolResultStatus("fs_read_file", []byte(`{"path":"mods.go"}`), nil, m.toolResultStatusWidth()))
	status2 := m.toolResultDisplayLine(ToolResultStatus("shell_run", []byte(`{"command":"git diff"}`), nil, m.toolResultStatusWidth()))
	block := m.displayBlocks["MODS_DISPLAY_BLOCK_1"]
	require.Equal(t, status1+"\n"+status2, block)
	require.Equal(t, 1, strings.Count(block, "\n"))

	// Post-glamour the rail lines render adjacently with no marker leakage,
	// and the run keeps exactly one blank line (a whitespace-only gap with
	// two newlines) from each surrounding text round.
	plain := ansi.Strip(m.glamOutput)
	require.NotContains(t, plain, "MODS_DISPLAY_BLOCK_")
	joined := ansi.Strip(status1) + "\n" + ansi.Strip(status2)
	introIdx := strings.Index(plain, "intro text")
	railIdx := strings.Index(plain, joined)
	closingIdx := strings.Index(plain, "closing text")
	require.GreaterOrEqual(t, introIdx, 0)
	require.Greater(t, railIdx, introIdx)
	require.Greater(t, closingIdx, railIdx)
	gapBefore := plain[introIdx+len("intro text") : railIdx]
	gapAfter := plain[railIdx+len(joined) : closingIdx]
	require.Equal(t, 2, strings.Count(gapBefore, "\n"))
	require.Equal(t, "", strings.TrimSpace(gapBefore))
	require.Equal(t, 2, strings.Count(gapAfter, "\n"))
	require.Equal(t, "", strings.TrimSpace(gapAfter))
}

// TestToolResultRunLongerThanTwoSharesOneBlock guards the registry-based merge
// against the single-line heuristic it replaced: a run of three (or more)
// consecutive tool results must still share ONE display block — the second
// merge already makes the block multi-line, and that must not open a new
// marker for the third record.
func TestToolResultRunLongerThanTwoSharesOneBlock(t *testing.T) {
	oldErrorTTY := IsErrorTTY
	IsErrorTTY = func() bool { return true }
	t.Cleanup(func() { IsErrorTTY = oldErrorTTY })
	oldOutputTTY := IsOutputTTY
	IsOutputTTY = func() bool { return true }
	t.Cleanup(func() { IsOutputTTY = oldOutputTTY })

	gr, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle("dark"),
		glamour.WithWordWrap(52),
	)
	require.NoError(t, err)
	m := &Mods{
		Config:       &Config{InteractiveTTYAvailable: true},
		Styles:       ui.MakeStylesWithTheme("dracula", true),
		glam:         gr,
		glamViewport: viewport.New(viewport.WithWidth(52), viewport.WithHeight(10)),
		contentMutex: &sync.Mutex{},
		width:        52,
	}

	m.appendToOutput("intro text")
	require.Nil(t, m.toolResultOutputCmd("fs_read_file", []byte(`{"path":"mods.go"}`), nil))
	require.Nil(t, m.toolResultOutputCmd("shell_run", []byte(`{"command":"git diff"}`), nil))
	require.Nil(t, m.toolResultOutputCmd("shell_run", []byte(`{"command":"git log --oneline -5"}`), nil))
	m.appendToOutput("closing text")
	m.flushRender()

	// The raw stream only ever gained whitespace paragraph boundaries.
	require.Equal(t, "intro text\n\nclosing text", m.Output)
	require.Equal(t, "intro text\n\nMODS_DISPLAY_BLOCK_1\n\nclosing text", m.displayOutput)

	// All three records merged into a single block: three rail lines joined
	// by exactly two newlines.
	require.Len(t, m.displayBlocks, 1)
	status1 := m.toolResultDisplayLine(ToolResultStatus("fs_read_file", []byte(`{"path":"mods.go"}`), nil, m.toolResultStatusWidth()))
	status2 := m.toolResultDisplayLine(ToolResultStatus("shell_run", []byte(`{"command":"git diff"}`), nil, m.toolResultStatusWidth()))
	status3 := m.toolResultDisplayLine(ToolResultStatus("shell_run", []byte(`{"command":"git log --oneline -5"}`), nil, m.toolResultStatusWidth()))
	block := m.displayBlocks["MODS_DISPLAY_BLOCK_1"]
	require.Equal(t, status1+"\n"+status2+"\n"+status3, block)
	require.Equal(t, 2, strings.Count(block, "\n"))

	// Post-glamour the three rail lines render pairwise-adjacent (each pair
	// joined by exactly one newline) with no marker leakage, and the run
	// keeps exactly one blank line (a whitespace-only gap with two newlines)
	// from each surrounding text round.
	plain := ansi.Strip(m.glamOutput)
	require.NotContains(t, plain, "MODS_DISPLAY_BLOCK_")
	plain1 := ansi.Strip(status1)
	plain2 := ansi.Strip(status2)
	plain3 := ansi.Strip(status3)
	joined := plain1 + "\n" + plain2 + "\n" + plain3
	introIdx := strings.Index(plain, "intro text")
	railIdx := strings.Index(plain, joined)
	closingIdx := strings.Index(plain, "closing text")
	require.GreaterOrEqual(t, introIdx, 0)
	require.Greater(t, railIdx, introIdx)
	require.Greater(t, closingIdx, railIdx)
	gapBefore := plain[introIdx+len("intro text") : railIdx]
	gapAfter := plain[railIdx+len(joined) : closingIdx]
	require.Equal(t, 2, strings.Count(gapBefore, "\n"))
	require.Equal(t, "", strings.TrimSpace(gapBefore))
	require.Equal(t, 2, strings.Count(gapAfter, "\n"))
	require.Equal(t, "", strings.TrimSpace(gapAfter))
}

func TestToolResultKeepsJSONStdoutValid(t *testing.T) {
	oldOutputTTY := IsOutputTTY
	IsOutputTTY = func() bool { return false }
	t.Cleanup(func() { IsOutputTTY = oldOutputTTY })

	m := &Mods{
		Config:       &Config{PersistentConfig: PersistentConfig{Format: "json"}},
		state:        responseState,
		contentMutex: &sync.Mutex{},
		reviewer:     &toolReviewer{},
		width:        80,
	}
	m.appendToOutput(`{"ok":true}`)
	stderr := captureStderr(t, func() {
		require.Nil(t, m.toolResultOutputCmd("fs_read_file", []byte(`{"path":"mods.go"}`), nil))
	})
	stdout := captureStdout(t, func() { _ = m.View() })

	require.JSONEq(t, `{"ok":true}`, stdout)
	require.Contains(t, stderr, "✓ read mods.go")
	require.Equal(t, `{"ok":true}`, m.Output)
	require.Empty(t, m.RenderedOutput())
}

func TestViewShowsReviewBannerWhenStdoutIsNotTTYButReviewInputIsAvailable(t *testing.T) {
	oldOutputTTY := IsOutputTTY
	IsOutputTTY = func() bool { return false }
	t.Cleanup(func() { IsOutputTTY = oldOutputTTY })

	m := &Mods{
		Config:       &Config{InteractiveTTYAvailable: true},
		Styles:       makeStyles(true),
		state:        responseState,
		contentMutex: &sync.Mutex{},
		width:        60,
		reviewer: &toolReviewer{
			reviewAvailabilityKnown:    true,
			interactiveReviewAvailable: true,
			reviewPending:              true,
			reviewItem: &toolReviewItem{
				name: "fs_write_file",
				args: []byte(`{"path":"out.txt","content":"x"}`),
				resp: make(chan reviewResponse, 1),
			},
		},
	}
	m.appendToOutput("partial answer")

	var view string
	stdout := captureStdout(t, func() { view = m.View().Content })

	require.Equal(t, "partial answer", stdout)
	require.Contains(t, view, "Review")
}

func captureStdout(tb testing.TB, fn func()) string {
	tb.Helper()

	old := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(tb, err)
	os.Stdout = w
	defer func() { os.Stdout = old }()

	fn()
	require.NoError(tb, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(tb, err)
	return string(out)
}

func captureStderr(tb testing.TB, fn func()) string {
	tb.Helper()

	old := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(tb, err)
	os.Stderr = w
	defer func() { os.Stderr = old }()

	fn()
	require.NoError(tb, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(tb, err)
	return string(out)
}

func TestActivityFooterUsesOneIndicatorAndFitsTerminal(t *testing.T) {
	oldTTY := IsOutputTTY
	IsOutputTTY = func() bool { return true }
	t.Cleanup(func() { IsOutputTTY = oldTTY })
	m := newAnimatingMods()
	m.Styles = makeStyles(true)
	m.anim = NewAnim(m.Styles)
	m.width = 80
	require.Contains(t, ansi.Strip(m.statusFooterView()), "Connecting")
	require.Equal(t, "answer\n\n"+m.statusFooterView(), m.renderWithOperation("answer\n"))
	require.Equal(t, m.statusFooterView(), m.renderWithOperation(""))
	m.responseOutputStarted = true
	require.Contains(t, ansi.Strip(m.statusFooterView()), "Generating")
	m.setActiveOperation("Shell: go test ./...")
	footer := ansi.Strip(m.statusFooterView())
	require.Contains(t, footer, "Shell: go test ./...")
	require.NotContains(t, footer, "Working", "a detailed operation replaces the generic phase label")
	require.Equal(t, 1, strings.Count(footer, "⠋"))
	m.width = 24
	require.LessOrEqual(t, lipgloss.Width(m.statusFooterView()), 24)
	m.Config.HideToolStatus = true
	footer = ansi.Strip(m.statusFooterView())
	require.NotContains(t, footer, "go test")
	require.Contains(t, footer, "Working")
}

func TestMarkdownWrappingIsOptIn(t *testing.T) {
	t.Setenv("GLAMOUR_STYLE", "")
	text := strings.Repeat("long words ", 30)
	for _, width := range []int{0, 40} {
		renderer, err := newMarkdownRenderer(width, true)
		require.NoError(t, err)
		rendered, err := renderer.Render(text)
		require.NoError(t, err)
		plain := ansi.Strip(rendered)
		if width == 0 {
			require.Contains(t, plain, strings.TrimSpace(text))
		} else {
			require.NotContains(t, plain, strings.TrimSpace(text))
		}
	}
}

func TestRuntimeUIGridAlignmentAndDuplicateSuppression(t *testing.T) {
	oldTTY := IsOutputTTY
	IsOutputTTY = func() bool { return true }
	t.Cleanup(func() { IsOutputTTY = oldTTY })
	oldErrTTY := IsErrorTTY
	IsErrorTTY = func() bool { return true }
	t.Cleanup(func() { IsErrorTTY = oldErrTTY })

	m := newTodoTestMods(t)
	m.Config.InteractiveTTYAvailable = true
	m.showOperationStatus = true
	m.anim = NewAnim(m.Styles)
	m.width, m.height = 80, 24

	// Record two tool calls (one failed) so the inline activity block collapses.
	m.toolResultOutputCmd("powershell_run", []byte(`{"purpose":"检查 DNS 解析","command":"nslookup github.com"}`), nil, "ok")
	m.toolResultOutputCmd("powershell_run", []byte(`{"purpose":"验证 GitHub 最终连通性","command":"curl https://github.com"}`), errTestSentinel, "timeout")

	// Live running operation with a purpose should align on column 2 (icon) / column 4 (text).
	m.setActiveOperation("powershell 测试 GitHub 候选 IP 延迟")
	footer := ansi.Strip(m.statusFooterView())
	lines := strings.Split(footer, "\n")
	require.Len(t, lines, 2)
	require.True(t, strings.HasPrefix(lines[0], "  ⠋ powershell 测试 GitHub 候选 IP 延迟"), "got %q", lines[0])
	require.True(t, strings.HasPrefix(lines[1], "    Ctrl+O expand"), "got %q", lines[1])
	for _, line := range lines {
		require.Equal(t, m.width, ansi.StringWidth(line))
	}

	// Inline activity block also aligns on column 2 (icon) / column 4 (text).
	marker, ok := m.trailingToolResultBlockMarker()
	require.True(t, ok)
	activity := ansi.Strip(m.renderActivity(m.activityBlocks[marker]))
	require.True(t, strings.HasPrefix(activity, "  ✗ 2 tools (1 ok, 1 failed) · powershell 验证 GitHub 最终连通性"), "got %q", activity)
	require.Equal(t, activity+"\n\n"+footer, ansi.Strip(m.renderWithOperation(activity)))

	// Once a tool finishes and its inline block is already shown above, a trailing
	// completion status in activeOperation must not duplicate the line in the footer.
	m.setActiveOperation("✓ powershell 验证 GitHub 最终连通性 · exit 0")
	waitingFooter := ansi.Strip(m.statusFooterView())
	require.Contains(t, waitingFooter, "  ⠋ Connecting")
	require.NotContains(t, waitingFooter, "验证 GitHub 最终连通性")
}

var errTestSentinel = &testSentinelErr{}

type testSentinelErr struct{}

func (*testSentinelErr) Error() string { return "timeout" }
