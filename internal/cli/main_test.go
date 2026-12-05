package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	debugpkg "github.com/panjie/mods/internal/debug"
	"github.com/panjie/mods/internal/proto"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

func TestDebugStartupUsesParsedDebugSetting(t *testing.T) {
	var output bytes.Buffer
	restoreOutput := debugpkg.SetOutputForTest(&output)
	previousConfig := config
	config = Default()
	config.Debug = true
	config.SettingsPath = "/tmp/mods.yml"
	config.API = "openai"
	config.Model = "gpt-test"
	debug.SetEnabled(config.Debug)
	t.Cleanup(func() {
		debug.SetEnabled(false)
		config = previousConfig
		restoreOutput()
	})

	debugStartup()
	require.Contains(t, output.String(), "DEBUG startup")
	require.Contains(t, output.String(), "/tmp/mods.yml")
	require.Contains(t, output.String(), "openai/gpt-test")
}

func TestIsCompletionCmd(t *testing.T) {
	for args, is := range map[string]bool{
		"":                                     false,
		"something":                            false,
		"something something":                  false,
		"completion for my bash script how to": false,
		"completion bash how to":               false,
		"completion":                           false,
		"completion -h":                        true,
		"completion --help":                    true,
		"completion help":                      true,
		"completion bash":                      true,
		"completion fish":                      true,
		"completion zsh":                       true,
		"completion powershell":                true,
		"completion bash -h":                   true,
		"completion fish -h":                   true,
		"completion zsh -h":                    true,
		"completion powershell -h":             true,
		"completion bash --help":               true,
		"completion fish --help":               true,
		"completion zsh --help":                true,
		"completion powershell --help":         true,
		"__complete":                           true,
		"__complete blah blah blah":            true,
		"__completeNoDesc":                     true,
		"__completeNoDesc blah blah blah":      true,
	} {
		t.Run(args, func(t *testing.T) {
			vargs := append([]string{"mods"}, strings.Fields(args)...)
			if b := isCompletionCmd(vargs); b != is {
				t.Errorf("%v: expected %v, got %v", vargs, is, b)
			}
		})
	}
}

func TestSessionCompletions(t *testing.T) {
	saveDB := db
	defer func() { db = saveDB }()

	db = testDB(t)
	const id = "df31ae23ab8b75b5643c2f846c570997edc71333"
	require.NoError(t, db.Save(id, "message 1", "openai", "gpt-4o"))

	results := sessionCompletions("df31")
	require.Equal(t, []string{"df31ae2\tmessage 1"}, results)
}

func TestHelpOrVersionRequested(t *testing.T) {
	for args, is := range map[string]bool{
		"":                        false,
		"mods":                    false,
		"mods something":          false,
		"mods --version":          true,
		"mods -v":                 true,
		"mods --help":             true,
		"mods -h":                 true,
		"mods --help-all":         false,
		"mods --model gpt-4":      false,
		"mods -v -m gpt-4":        true,
		"mods -m gpt-4 --version": true,
		"mods something --help":   true,
		"mods --help something":   true,
		// Everything after "--" is prompt text, so it must not be read as a
		// help/version request; the old string scan got these wrong and made
		// the prompt path skip the configuration file.
		"mods -- --help":          false,
		"mods -- -h":              false,
		"mods -- --version":       false,
		"mods -- -v":              false,
		"mods -- --help a prompt": false,
		// Explicitly disabled, and values consumed by another flag, are not
		// help requests either.
		"mods --help=false":   false,
		"mods -h=false":       false,
		"mods --model --help": false,
	} {
		t.Run(args, func(t *testing.T) {
			vargs := append([]string{"mods"}, strings.Fields(args)...)
			if b := helpOrVersionRequested(vargs); b != is {
				t.Errorf("%v: expected %v, got %v", vargs, is, b)
			}
		})
	}
}

func TestExecuteHelpAndVersionBypassConfigLoad(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		wantOutput string
	}{
		{name: "help", args: []string{"mods", "--help"}, wantOutput: "Usage:"},
		{name: "version", args: []string{"mods", "--version"}, wantOutput: "mods version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			savedArgs := os.Args
			savedEnsure := Ensure
			savedConfig := config
			savedDB := db
			savedIsInputTTY := IsInputTTY
			t.Cleanup(func() {
				os.Args = savedArgs
				Ensure = savedEnsure
				config = savedConfig
				db = savedDB
				IsInputTTY = savedIsInputTTY
				rootCmd.SetArgs(nil)
			})

			calledEnsure := false
			Ensure = func() (Config, error) {
				calledEnsure = true
				return Config{}, fmt.Errorf("Ensure must not be called for %v", tc.args)
			}
			IsInputTTY = func() bool { return true }
			os.Args = tc.args

			var code int
			var stderr string
			stdout := captureStdout(t, func() {
				stderr = captureStderr(t, func() {
					code = execute()
				})
			})

			require.False(t, calledEnsure)
			require.Equal(t, 0, code)
			require.Empty(t, stderr)
			require.Contains(t, stdout, tc.wantOutput)
		})
	}
}

// TestExecutePromptContainingHelpTokenLoadsConfig locks in the fix for a
// hand-rolled argv scan that treated any bare "--help"/"-h"/"--version"/"-v"
// token as a help request. The scan ignored pflag's "--" terminator, so a
// prompt such as `mods -- "--help"` was misrouted: execute() skipped Ensure()
// and the session DB, then Cobra ran the prompt anyway, and the turn used a
// default configuration with a nil database.
func TestExecutePromptContainingHelpTokenLoadsConfig(t *testing.T) {
	for _, args := range [][]string{
		{"mods", "--", "--help"},
		{"mods", "--", "-h"},
		{"mods", "--", "--version"},
		{"mods", "--", "-v"},
	} {
		t.Run(strings.Join(args[1:], " "), func(t *testing.T) {
			savedArgs := os.Args
			savedEnsure := Ensure
			savedConfig := config
			savedDB := db
			savedIsInputTTY := IsInputTTY
			t.Cleanup(func() {
				os.Args = savedArgs
				Ensure = savedEnsure
				config = savedConfig
				db = savedDB
				IsInputTTY = savedIsInputTTY
				rootCmd.SetArgs(nil)
			})

			calledEnsure := false
			Ensure = func() (Config, error) {
				calledEnsure = true
				return Config{}, fmt.Errorf("sentinel: config load must be attempted")
			}
			IsInputTTY = func() bool { return true }
			os.Args = args

			var code int
			var stderr string
			_ = captureStdout(t, func() {
				stderr = captureStderr(t, func() {
					code = execute()
				})
			})

			require.True(t, calledEnsure, "a prompt must load the configuration file")
			require.Equal(t, 1, code)
			require.Contains(t, stderr, "Could not load your configuration file")
		})
	}
}

func TestMinimalFlagRegistered(t *testing.T) {
	require.NotNil(t, rootCmd.Flags().Lookup("minimal"))
}

func TestRoleShortFlagUsesLowercaseR(t *testing.T) {
	flag := rootCmd.Flags().Lookup("role")
	require.NotNil(t, flag)
	require.Equal(t, "r", flag.Shorthand)

	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"-r", "shell"}))
		require.Equal(t, "shell", config.Role)
	})

	withTestConfig(t, Config{}, func() {
		require.Error(t, rootCmd.Flags().Parse([]string{"-R", "shell"}))
	})
}

func TestReasoningShortFlagUsesLowercaseR(t *testing.T) {
	withTestConfig(t, Config{}, func() {
		rawFlag := rootCmd.Flags().Lookup("raw")
		require.NotNil(t, rawFlag)
		require.Empty(t, rawFlag.Shorthand)

		thinkFlag := rootCmd.Flags().Lookup("think")
		require.NotNil(t, thinkFlag)
		require.Equal(t, "t", thinkFlag.Shorthand)

		require.NoError(t, rootCmd.Flags().Parse([]string{"-t"}))
		require.True(t, config.Think)
	})

	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"--raw"}))
		require.True(t, config.Raw)
	})

	withTestConfig(t, Config{}, func() {
		require.Error(t, rootCmd.Flags().Parse([]string{"-T"}))
	})
}

func TestReviewModeFlags(t *testing.T) {
	flag := rootCmd.Flags().Lookup("review-mode")
	require.NotNil(t, flag)
	require.Equal(t, "V", flag.Shorthand)
	noReviewFlag := rootCmd.Flags().Lookup("no-review")
	require.NotNil(t, noReviewFlag)
	require.Equal(t, "N", noReviewFlag.Shorthand)
	require.Equal(t, "true", noReviewFlag.NoOptDefVal)

	require.Nil(t, rootCmd.Flags().Lookup("review"))

	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"--review-mode", "auto"}))
		require.Equal(t, ReviewAuto, config.ReviewMode)
	})

	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"--review-mode", "always"}))
		require.Equal(t, ReviewAlways, config.ReviewMode)
	})

	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"-V", "never"}))
		require.Equal(t, ReviewNever, config.ReviewMode)
	})

	withTestConfig(t, Config{PersistentConfig: PersistentConfig{ReviewMode: ReviewAuto}}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"-N"}))
		require.Equal(t, ReviewNever, config.ReviewMode)
	})

	withTestConfig(t, Config{PersistentConfig: PersistentConfig{ReviewMode: ReviewAlways}}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"--no-review"}))
		require.Equal(t, ReviewNever, config.ReviewMode)
	})

	withTestConfig(t, Config{PersistentConfig: PersistentConfig{ReviewMode: ReviewAuto}}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"-N", "--review-mode", "always"}))
		require.Equal(t, ReviewAlways, config.ReviewMode)
	})

	withTestConfig(t, Config{PersistentConfig: PersistentConfig{ReviewMode: ReviewAuto}}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"--review-mode", "always", "-N"}))
		require.Equal(t, ReviewNever, config.ReviewMode)
	})

	withTestConfig(t, Config{}, func() {
		require.Error(t, rootCmd.Flags().Parse([]string{"--review", "auto"}))
		require.Error(t, rootCmd.Flags().Parse([]string{"--review", "mutable"}))
	})
}

func TestClipboardImageShortFlag(t *testing.T) {
	withTestConfig(t, Config{}, func() {
		flag := rootCmd.Flags().Lookup("clipboard-image")
		require.NotNil(t, flag)
		require.Equal(t, "I", flag.Shorthand)

		require.NoError(t, rootCmd.Flags().Parse([]string{"-I"}))
		require.True(t, config.ClipboardImage)
	})
}

func TestChatFlagRegistered(t *testing.T) {
	flag := rootCmd.Flags().Lookup("chat")
	require.NotNil(t, flag)
	require.Empty(t, flag.Shorthand)
}

func TestAskInfoOptionsOnlyIncludesAPIsWithConfiguredModels(t *testing.T) {
	cfg := Config{PersistentConfig: PersistentConfig{
		API:   "fujitsu-google",
		Model: "gemini-3.5-flash",
		APIs: APIs{
			{Name: "openai"},
			{Name: "google"},
			{Name: "fujitsu-google", Models: map[string]Model{"gemini-3.5-flash": {}}},
			{Name: "custom", Models: map[string]Model{"custom-model": {}}},
		},
	}}

	apis, models, foundModel := askInfoOptions(&cfg)

	require.Equal(t, []string{"fujitsu-google", "custom"}, optionValues(apis))
	require.Equal(t, []string{"gemini-3.5-flash"}, optionValues(models["fujitsu-google"]))
	require.Equal(t, []string{"custom-model"}, optionValues(models["custom"]))
	require.True(t, foundModel)
	require.Equal(t, "fujitsu-google", cfg.API)
	require.Equal(t, "gemini-3.5-flash", cfg.Model)
}

func TestAskInfoOptionsReportsNoConfiguredModels(t *testing.T) {
	cfg := Config{PersistentConfig: PersistentConfig{
		APIs: APIs{{Name: "openai"}, {Name: "google"}},
	}}

	apis, models, foundModel := askInfoOptions(&cfg)

	require.Empty(t, apis)
	require.Empty(t, models)
	require.False(t, foundModel)
}

func optionValues(options []setupOption) []string {
	values := make([]string, 0, len(options))
	for _, option := range options {
		values = append(values, option.Value)
	}
	return values
}

func TestImageShortFlagStillUsesLowercaseI(t *testing.T) {
	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"-i", "assets/mods-product.png"}))
		require.Equal(t, []string{"assets/mods-product.png"}, config.Images)
		require.False(t, config.ClipboardImage)
	})
}

func TestBuildTeaProgramOptionsMarksPipeReviewAvailableWhenStderrTTY(t *testing.T) {
	savedConfig := config
	savedIsInputTTY := IsInputTTY
	savedIsOutputTTY := IsOutputTTY
	savedIsErrorTTY := IsErrorTTY
	savedCanOpenReviewTTY := canOpenReviewTTY
	t.Cleanup(func() {
		config = savedConfig
		IsInputTTY = savedIsInputTTY
		IsOutputTTY = savedIsOutputTTY
		IsErrorTTY = savedIsErrorTTY
		canOpenReviewTTY = savedCanOpenReviewTTY
	})

	config = Config{}
	IsInputTTY = func() bool { return false }
	IsOutputTTY = func() bool { return true }
	IsErrorTTY = func() bool { return true }
	canOpenReviewTTY = func() bool { return true }

	_ = buildTeaProgramOptions()

	require.True(t, config.InteractiveTTYAvailable)
}

func TestBuildTeaProgramOptionsDoesNotMarkPipeReviewAvailableWhenTTYCannotOpen(t *testing.T) {
	savedConfig := config
	savedIsInputTTY := IsInputTTY
	savedIsOutputTTY := IsOutputTTY
	savedIsErrorTTY := IsErrorTTY
	savedCanOpenReviewTTY := canOpenReviewTTY
	t.Cleanup(func() {
		config = savedConfig
		IsInputTTY = savedIsInputTTY
		IsOutputTTY = savedIsOutputTTY
		IsErrorTTY = savedIsErrorTTY
		canOpenReviewTTY = savedCanOpenReviewTTY
	})

	config = Config{}
	IsInputTTY = func() bool { return false }
	IsOutputTTY = func() bool { return true }
	IsErrorTTY = func() bool { return true }
	canOpenReviewTTY = func() bool { return false }

	_ = buildTeaProgramOptions()

	require.False(t, config.InteractiveTTYAvailable)
}

func TestBuildTeaProgramOptionsDoesNotMarkTTYReviewAvailableWhenStderrIsNotTTY(t *testing.T) {
	savedConfig := config
	savedIsInputTTY := IsInputTTY
	savedIsOutputTTY := IsOutputTTY
	savedIsErrorTTY := IsErrorTTY
	savedCanOpenReviewTTY := canOpenReviewTTY
	t.Cleanup(func() {
		config = savedConfig
		IsInputTTY = savedIsInputTTY
		IsOutputTTY = savedIsOutputTTY
		IsErrorTTY = savedIsErrorTTY
		canOpenReviewTTY = savedCanOpenReviewTTY
	})

	config = Config{}
	IsInputTTY = func() bool { return true }
	IsOutputTTY = func() bool { return true }
	IsErrorTTY = func() bool { return false }
	canOpenReviewTTY = func() bool { return true }

	_ = buildTeaProgramOptions()

	require.False(t, config.InteractiveTTYAvailable)
}

func TestBuildTeaProgramOptionsDoesNotMarkRawPipeReviewAvailable(t *testing.T) {
	savedConfig := config
	savedIsInputTTY := IsInputTTY
	savedIsOutputTTY := IsOutputTTY
	savedIsErrorTTY := IsErrorTTY
	savedCanOpenReviewTTY := canOpenReviewTTY
	t.Cleanup(func() {
		config = savedConfig
		IsInputTTY = savedIsInputTTY
		IsOutputTTY = savedIsOutputTTY
		IsErrorTTY = savedIsErrorTTY
		canOpenReviewTTY = savedCanOpenReviewTTY
	})

	config = Config{PersistentConfig: PersistentConfig{Raw: true}}
	IsInputTTY = func() bool { return false }
	IsOutputTTY = func() bool { return true }
	IsErrorTTY = func() bool { return true }
	canOpenReviewTTY = func() bool { return true }

	_ = buildTeaProgramOptions()

	require.False(t, config.InteractiveTTYAvailable)
}

type quitImmediatelyModel struct{}

func (quitImmediatelyModel) Init() tea.Cmd { return tea.Quit }

func (m quitImmediatelyModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return m, nil }

func (quitImmediatelyModel) View() tea.View { return tea.NewView("") }

func TestBuildTeaProgramOptionsDisablesRendererWithoutTerminalInput(t *testing.T) {
	savedConfig := config
	savedIsInputTTY := IsInputTTY
	savedIsOutputTTY := IsOutputTTY
	savedIsErrorTTY := IsErrorTTY
	savedCanOpenReviewTTY := canOpenReviewTTY
	t.Cleanup(func() {
		config = savedConfig
		IsInputTTY = savedIsInputTTY
		IsOutputTTY = savedIsOutputTTY
		IsErrorTTY = savedIsErrorTTY
		canOpenReviewTTY = savedCanOpenReviewTTY
	})

	t.Setenv("TERM", "xterm-ghostty")
	config = Config{}
	IsInputTTY = func() bool { return false }
	IsOutputTTY = func() bool { return true }
	IsErrorTTY = func() bool { return true }
	canOpenReviewTTY = func() bool { return false }

	output := captureStderr(t, func() {
		_, err := tea.NewProgram(quitImmediatelyModel{}, buildTeaProgramOptions()...).Run()
		require.NoError(t, err)
	})

	require.Empty(t, output)
	require.False(t, config.InteractiveTTYAvailable)
}

func TestShowTokenUsageFlagAndFormatting(t *testing.T) {
	flag := rootCmd.Flags().Lookup("show-token-usage")
	require.NotNil(t, flag)
	require.Equal(t, "s", flag.Shorthand)

	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"--show-token-usage"}))
		require.True(t, config.ShowTokenUsage)
	})

	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"-s"}))
		require.True(t, config.ShowTokenUsage)
	})
	require.Equal(t, "Token usage: unavailable", tokenUsageLine(proto.TokenUsage{}, 0))
	require.Equal(t, "Token usage: input 7,735, output 9, total 7,744", tokenUsageLine(proto.TokenUsage{
		InputTokens: 7735, OutputTokens: 9, TotalTokens: 7744,
	}, 0))
	require.Equal(t, "Token usage: input 100, output 20, total 120, cached input 40, reasoning output 7", tokenUsageLine(proto.TokenUsage{
		InputTokens: 100, CachedInputTokens: 40, OutputTokens: 20, ReasoningOutputTokens: 7, TotalTokens: 120,
	}, 0))
}

func TestFormatTokenCount(t *testing.T) {
	for _, test := range []struct {
		value int64
		want  string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1,000"},
		{7735, "7,735"},
		{123456789, "123,456,789"},
	} {
		require.Equal(t, test.want, formatTokenCount(test.value))
	}
}

func TestStyledTokenUsageLine(t *testing.T) {
	styles := Styles{
		Comment: lipgloss.NewStyle().Foreground(lipgloss.Color("#757575")),
		Flag: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#3EEFCF")).
			Bold(true),
	}

	got := styledTokenUsageLine(proto.TokenUsage{
		InputTokens: 7735, OutputTokens: 9, TotalTokens: 7744,
	}, 0, styles)
	require.Equal(t, "  Tokens  7,735 input  ·  9 output  ·  7,744 total", ansi.Strip(got))
	require.NotEqual(t, ansi.Strip(got), got, "TTY status line must contain styling")
	require.Contains(t, got, styles.Flag.Render("7,735"))

	unavailable := styledTokenUsageLine(proto.TokenUsage{}, 0, styles)
	require.Equal(t, "  Tokens  unavailable", ansi.Strip(unavailable))
	require.NotEqual(t, ansi.Strip(unavailable), unavailable)
}

func TestPrintTokenUsageNonTTYUsesOnlyStderr(t *testing.T) {
	savedConfig := config
	savedIsErrorTTY := IsErrorTTY
	defer func() {
		config = savedConfig
		IsErrorTTY = savedIsErrorTTY
	}()
	config.ShowTokenUsage = true
	IsErrorTTY = func() bool { return false }

	var stderr string
	stdout := captureStdout(t, func() {
		stderr = captureStderr(t, func() {
			printInteractionStats(&Mods{})
		})
	})
	require.Empty(t, stdout)
	require.Equal(t, "Token usage: unavailable\n", stderr)
	require.NotContains(t, stderr, "\x1b[")
}

func TestPrintTokenUsageTTYAddsSpacingAndStyle(t *testing.T) {
	savedConfig := config
	savedIsErrorTTY := IsErrorTTY
	savedStderrStyles := StderrStyles
	defer func() {
		config = savedConfig
		IsErrorTTY = savedIsErrorTTY
		StderrStyles = savedStderrStyles
	}()
	config.ShowTokenUsage = true
	IsErrorTTY = func() bool { return true }
	styles := Styles{
		Comment: lipgloss.NewStyle().Foreground(lipgloss.Color("#757575")),
		Flag: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#3EEFCF")).
			Bold(true),
	}
	StderrStyles = func() Styles { return styles }

	var stderr string
	stdout := captureStdout(t, func() {
		stderr = captureStderr(t, func() {
			printInteractionStats(&Mods{})
		})
	})
	require.Empty(t, stdout)
	require.Equal(t, "\n  Tokens  unavailable\n", ansi.Strip(stderr))
	require.Equal(t, ansi.Strip(stderr), stderr, "Lip Gloss writer must downgrade captured non-TTY output")
}

func TestNoSaveFlag(t *testing.T) {
	flag := rootCmd.Flags().Lookup("no-save")
	require.NotNil(t, flag)
	require.Equal(t, "n", flag.Shorthand)

	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"--no-save"}))
		require.True(t, config.NoSave)
	})

	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Parse([]string{"-n"}))
		require.True(t, config.NoSave)
	})
}

func TestRoleNames(t *testing.T) {
	withTestConfig(t, Config{
		PersistentConfig: PersistentConfig{
			Roles: map[string][]string{
				"default": {"You are helpful."},
				"shell":   {"You are a shell expert."},
				"go-dev":  {"You write Go code."},
			},
		},
	}, func() {
		t.Run("all roles", func(t *testing.T) {
			roles := roleNames("")
			require.Len(t, roles, 3)
			require.Contains(t, roles, "default")
			require.Contains(t, roles, "shell")
			require.Contains(t, roles, "go-dev")
		})

		t.Run("prefix filter", func(t *testing.T) {
			roles := roleNames("go")
			require.Len(t, roles, 1)
			require.Equal(t, "go-dev", roles[0])
		})

		t.Run("no match prefix", func(t *testing.T) {
			roles := roleNames("nonexistent")
			require.Empty(t, roles)
		})
	})
}

func TestIsNoArgs(t *testing.T) {
	t.Run("empty config", func(t *testing.T) {
		withTestConfig(t, Config{}, func() {
			require.True(t, isNoArgs())
		})
	})
	t.Run("with prefix", func(t *testing.T) {
		withTestConfig(t, Config{Prefix: "hello"}, func() {
			require.False(t, isNoArgs())
		})
	})
	t.Run("with list prompts", func(t *testing.T) {
		withTestConfig(t, Config{ListPrompts: true}, func() {
			require.False(t, isNoArgs())
		})
	})
	t.Run("with list skills", func(t *testing.T) {
		withTestConfig(t, Config{ListSkills: true}, func() {
			require.False(t, isNoArgs())
		})
	})
	t.Run("with dirs", func(t *testing.T) {
		withTestConfig(t, Config{Dirs: true}, func() {
			require.False(t, isNoArgs())
		})
	})
	t.Run("with show help", func(t *testing.T) {
		withTestConfig(t, Config{ShowHelp: true}, func() {
			require.False(t, isNoArgs())
		})
	})
	t.Run("with chat", func(t *testing.T) {
		withTestConfig(t, Config{Chat: true}, func() {
			require.False(t, isNoArgs())
		})
	})
	t.Run("with skills dirs listing", func(t *testing.T) {
		// showSkillsDirs is set by extractSkillsDirsAction before Cobra parses,
		// so it is an input to isNoArgs that no Config field can express. The
		// copy of isNoArgs that used to live in this file omitted it, which is
		// exactly the drift the real function must be tested for.
		saved := showSkillsDirs
		showSkillsDirs = true
		t.Cleanup(func() { showSkillsDirs = saved })
		withTestConfig(t, Config{}, func() {
			require.False(t, isNoArgs())
		})
	})
}

func TestHelpUsageShowsAllPublicFlags(t *testing.T) {
	flags := rootCmd.Flags()
	require.True(t, flagVisibleInUsage(flags.Lookup("model")))
	require.Nil(t, flags.Lookup("workspace"))
	require.Nil(t, flags.Lookup("cwd"))
	require.True(t, flagVisibleInUsage(flags.Lookup("word-wrap")))
	require.False(t, flagVisibleInUsage(flags.Lookup("memprofile")))
	require.Nil(t, flags.Lookup("help-all"))

	output := captureStdout(t, func() {
		require.NoError(t, usageFunc(rootCmd))
	})
	flags.VisitAll(func(f *pflag.Flag) {
		if f.Hidden {
			require.NotContains(t, output, "--"+f.Name)
			return
		}
		require.Contains(t, output, "--"+f.Name)
	})
	require.NotContains(t, output, "[advanced]")
	require.NotContains(t, output, "--help-all")
}

func TestUsageIntroAndPromptSyntax(t *testing.T) {
	withTestConfig(t, Config{}, func() {
		output := captureStdout(t, func() {
			require.NoError(t, usageFunc(rootCmd))
		})

		require.Contains(t, output, helpIntroSummary)
		require.Contains(t, output, "inspect and edit files")
		require.Contains(t, output, "run shell commands")
		require.Contains(t, output, "[PROMPT...]")
		require.NotContains(t, output, "[PREFIX TERM]")
		require.Equal(t, helpIntroSummary, rootCmd.Short)
	})
}

func TestHelpGroupsEveryPublicFlagInDeclaredOrder(t *testing.T) {
	groups := groupedUsageFlags(rootCmd.Flags())
	require.Empty(t, groups[flagCategoryOther])

	seen := make(map[string]int)
	for _, category := range flagCategorySpecs {
		flags := groups[category.Name]
		names := make([]string, 0, len(flags))
		for _, f := range flags {
			names = append(names, f.Name)
			seen[f.Name]++
		}
		declared := make([]string, 0, len(category.Flags))
		for _, spec := range category.Flags {
			declared = append(declared, spec.Name)
		}
		require.Equal(t, declared, names, category.Name)
	}

	rootCmd.Flags().VisitAll(func(f *pflag.Flag) {
		if !f.Hidden {
			require.Equal(t, 1, seen[f.Name], f.Name)
		}
	})
}

// TestFlagTableMatchesRegistration is the drift guard for the flag surface. A
// public flag must be declared in flagCategorySpecs and registered in
// registerFlags with the same shorthand and tier, so adding a flag to only one
// of the two places fails here instead of surfacing as a missing help entry or
// an uncategorized flag.
func TestFlagTableMatchesRegistration(t *testing.T) {
	declared := make(map[string]flagSpec)
	for _, category := range flagCategorySpecs {
		for _, spec := range category.Flags {
			require.NotContains(t, declared, spec.Name, "duplicate table entry for --%s", spec.Name)
			declared[spec.Name] = spec
		}
	}

	rootCmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Hidden {
			return
		}
		spec, ok := declared[f.Name]
		require.Truef(t, ok, "--%s is registered but missing from flagCategorySpecs", f.Name)
		require.Equal(t, f.Shorthand, spec.Short, "--%s shorthand", f.Name)
		require.Equal(t, spec.Advanced, flagIsAdvanced(f), "--%s advanced tier", f.Name)
		delete(declared, f.Name)
	})
	require.Empty(t, declared, "flags declared in flagCategorySpecs but not registered")
}

// TestOneShotRoleAssignments locks which flags carry each predicate role. The
// roles drive isNoArgs, hasChatSessionAction and the first-run auto-config
// skips, so changing one of these sets changes when mods treats an invocation
// as "no arguments" or as a side-effect action. Make such a change here, on
// purpose.
func TestOneShotRoleAssignments(t *testing.T) {
	require.ElementsMatch(t, []string{"chatgpt-auth",
		"settings", "list-sessions", "continue", "continue-last", "reset-settings",
		"config", "list-mcps", "list-tools", "list-prompts", "list-skills",
	}, sessionActionFlags, "mutually exclusive one-shot actions")
	require.Equal(t, []string{"continue"}, sessionCompleteFlags, "flags taking a session id")

	require.ElementsMatch(t, []string{"chatgpt-auth",
		"help", "chat", "acp", "watch", "list-sessions", "list-roles", "list-prompts", "list-tools",
		"list-skills", "list-mcps", "config", "settings", "dirs", "reset-settings",
	}, flagNamesWithRole(roleNoArgs), "flags that make the invocation non-empty")

	require.ElementsMatch(t, []string{"chatgpt-auth",
		"acp", "list-sessions", "list-roles", "list-prompts", "list-tools", "list-skills",
		"list-mcps", "config", "settings", "dirs", "reset-settings",
	}, flagNamesWithRole(roleBlocksChat), "flags that cannot be combined with --chat")

	require.ElementsMatch(t, []string{"chatgpt-auth",
		"acp", "list-sessions", "list-roles", "list-prompts", "list-tools", "list-skills",
		"list-mcps", "config", "settings", "dirs", "reset-settings",
	}, flagNamesWithRole(roleBlocksAutoConfig), "flags that skip first-run auto configuration")

	require.ElementsMatch(t, []string{"chatgpt-auth",
		"list-sessions", "list-roles", "list-prompts", "list-tools", "list-skills",
		"list-mcps", "dirs",
	}, flagNamesWithRole(roleBlocksPassiveAutoConfig), "flags that skip the auto-created config cleanup")
}

func TestSelfHelpCatalogMatchesEveryPublicFlag(t *testing.T) {
	categories := make(map[string]string)
	for _, category := range flagCategorySpecs {
		for _, spec := range category.Flags {
			categories[spec.Name] = category.Name
		}
	}
	catalog := selfHelpFlagGroups(rootCmd.Flags())
	documented := make(map[string]selfhelpFlagTestEntry)
	for _, group := range catalog {
		for _, flag := range group.Flags {
			documented[flag.Name] = selfhelpFlagTestEntry{
				category:    group.Name,
				shorthand:   flag.Shorthand,
				description: flag.Description,
				advanced:    flag.Advanced,
			}
		}
	}
	rootCmd.Flags().VisitAll(func(flag *pflag.Flag) {
		if flag.Hidden {
			return
		}
		require.Equal(t, selfhelpFlagTestEntry{
			category:    categories[flag.Name],
			shorthand:   flag.Shorthand,
			description: flag.Usage,
			advanced:    flagIsAdvanced(flag),
		}, documented[flag.Name], flag.Name)
	})
	require.Len(t, documented, lenVisibleFlags(rootCmd.Flags()))
}

type selfhelpFlagTestEntry struct {
	category    string
	shorthand   string
	description string
	advanced    bool
}

func lenVisibleFlags(flags *pflag.FlagSet) int {
	count := 0
	flags.VisitAll(func(flag *pflag.Flag) {
		if !flag.Hidden {
			count++
		}
	})
	return count
}

func TestRegisteredFlagDescriptionsContainNoTerminalSequences(t *testing.T) {
	rootCmd.Flags().VisitAll(func(flag *pflag.Flag) {
		require.NotContains(t, flag.Usage, "\x1b", flag.Name)
	})
}

func TestListSkillsIsMutuallyExclusiveWithSessionActions(t *testing.T) {
	flag := rootCmd.Flags().Lookup(flagListSkills)
	require.NotNil(t, flag)
	groups := flag.Annotations["cobra_annotation_mutually_exclusive"]
	require.Len(t, groups, 1)
	require.Contains(t, groups[0], flagListPrompts)
	require.Contains(t, groups[0], flagListTools)
}

func TestDirsActionUsesSessions(t *testing.T) {
	withTestConfig(t, Config{
		SettingsPath: filepath.Join(t.TempDir(), "mods.yml"),
		SessionDir:   filepath.Join(t.TempDir(), "sessions"),
	}, func() {
		output := captureStdout(t, func() {
			require.NoError(t, runDirsAction([]string{"sessions"}))
		})
		require.Equal(t, config.SessionDir+"\n", output)

		output = captureStdout(t, func() {
			require.NoError(t, runDirsAction(nil))
		})
		require.Equal(t, fmt.Sprintf(
			"Configuration: %s\n     Sessions: %s\n",
			filepath.Dir(config.SettingsPath),
			config.SessionDir,
		), output)

		require.Error(t, runDirsAction([]string{"cache"}))
	})
}

func TestDirsBypassesBubbleTea(t *testing.T) {
	saveRunOneTurn := runOneTurnProgram
	defer func() { runOneTurnProgram = saveRunOneTurn }()

	called := false
	runOneTurnProgram = func(context.Context, []tea.ProgramOption) (*Mods, error) {
		called = true
		return nil, nil
	}

	withTestConfig(t, Config{Dirs: true, SettingsExisted: true}, func() {
		output := captureStdout(t, func() {
			require.NoError(t, rootCmd.RunE(rootCmd, nil))
		})
		require.Contains(t, output, "Configuration: ")
	})
	require.False(t, called)
}

func TestReadOnlyOneShotActionsBypassBubbleTea(t *testing.T) {
	tests := map[string]func(*Config){
		"dirs":          func(cfg *Config) { cfg.Dirs = true },
		"list roles":    func(cfg *Config) { cfg.ListRoles = true },
		"list prompts":  func(cfg *Config) { cfg.ListPrompts = true },
		"list skills":   func(cfg *Config) { cfg.ListSkills, cfg.Raw = true, true },
		"list sessions": func(cfg *Config) { cfg.List = true },
		"list MCPs":     func(cfg *Config) { cfg.MCPList = true },
		"list tools":    func(cfg *Config) { cfg.MCPListTools = true },
	}

	for name, configure := range tests {
		t.Run(name, func(t *testing.T) {
			saveRunOneTurn := runOneTurnProgram
			saveDB := db
			t.Cleanup(func() {
				runOneTurnProgram = saveRunOneTurn
				db = saveDB
			})

			cfg := Default()
			cfg.SettingsExisted = true
			cfg.SettingsPath = filepath.Join(t.TempDir(), "mods.yml")
			cfg.SessionDir = t.TempDir()
			cfg.SkillsDirs = []string{t.TempDir()}
			configure(&cfg)
			db = testDB(t)

			called := false
			runOneTurnProgram = func(context.Context, []tea.ProgramOption) (*Mods, error) {
				called = true
				return nil, nil
			}

			withTestConfig(t, cfg, func() {
				cmd := *rootCmd
				cmd.SetContext(context.Background())
				_ = captureStderr(t, func() {
					_ = captureStdout(t, func() {
						require.NoError(t, rootCmd.RunE(&cmd, nil))
					})
				})
			})
			require.False(t, called)
		})
	}
}

func TestAdvancedFlagsStillParse(t *testing.T) {
	withTestConfig(t, Config{}, func() {
		require.NoError(t, rootCmd.Flags().Set("max-retries", "12"))

		require.Equal(t, 12, config.MaxRetries)
	})
}

func TestSkillsDirsFlagAppendsMultipleDirs(t *testing.T) {
	withTestConfig(t, Config{}, func() {
		require.NotNil(t, rootCmd.Flags().Lookup("skills-dirs"))
		require.NoError(t, rootCmd.Flags().Set("skills-dirs", "/one"))
		require.NoError(t, rootCmd.Flags().Set("skills-dirs", "/two"))
		require.Equal(t, []string{"/one", "/two"}, config.SkillsDirs)
	})
}

func TestExtractSkillsDirsAction(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantArgs   []string
		wantAction bool
	}{
		{
			name:     "no flag",
			args:     []string{"hello"},
			wantArgs: []string{"hello"},
		},
		{
			name:       "bare flag",
			args:       []string{"--skills-dirs"},
			wantArgs:   []string{},
			wantAction: true,
		},
		{
			name:     "space separated directory",
			args:     []string{"--skills-dirs", "./project-skills", "hello"},
			wantArgs: []string{"--skills-dirs", "./project-skills", "hello"},
		},
		{
			name:     "equals directory",
			args:     []string{"--skills-dirs=./project-skills"},
			wantArgs: []string{"--skills-dirs=./project-skills"},
		},
		{
			name:       "bare flag before another option",
			args:       []string{"--skills-dirs", "--raw"},
			wantArgs:   []string{"--raw"},
			wantAction: true,
		},
		{
			name:       "configured directories followed by action",
			args:       []string{"--skills-dirs", "/one", "--skills-dirs", "/two", "--skills-dirs"},
			wantArgs:   []string{"--skills-dirs", "/one", "--skills-dirs", "/two"},
			wantAction: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotArgs, gotAction := extractSkillsDirsAction(tc.args)
			require.Equal(t, tc.wantArgs, gotArgs)
			require.Equal(t, tc.wantAction, gotAction)
		})
	}
}

func TestSkillsDirsActionPrintsEffectiveAbsolutePathsAndBypassesBubbleTea(t *testing.T) {
	saveRunOneTurn := runOneTurnProgram
	saveShowSkillsDirs := showSkillsDirs
	t.Cleanup(func() {
		runOneTurnProgram = saveRunOneTurn
		showSkillsDirs = saveShowSkillsDirs
	})

	root := t.TempDir()
	t.Chdir(root)
	called := false
	runOneTurnProgram = func(context.Context, []tea.ProgramOption) (*Mods, error) {
		called = true
		return nil, nil
	}
	showSkillsDirs = true

	withTestConfig(t, Config{
		PersistentConfig: PersistentConfig{
			SkillsDirs: []string{"relative-skills", filepath.Join(root, "missing-skills")},
		},
		SettingsExisted: true,
	}, func() {
		output := captureStdout(t, func() {
			require.NoError(t, rootCmd.RunE(rootCmd, nil))
		})
		require.Equal(t,
			filepath.Join(root, "relative-skills")+"\n"+
				filepath.Join(root, "missing-skills")+"\n",
			output,
		)
	})
	require.False(t, called)
}

func TestReadmeDescribesPromptWorkflow(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	require.NoError(t, err)

	readme := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, readme, "[PROMPT...]")
	require.Contains(t, readme, "grouped by purpose")
	require.Contains(t, readme, "reads and edits files")
	require.Contains(t, readme, "runs shell commands")
	require.Contains(t, readme, "review step")
}

func ensureTestFlags() {
	if rootCmd.Flags().Lookup("minimal") == nil {
		initFlags()
	}
}

func captureStdout(tb testing.TB, fn func()) string {
	tb.Helper()

	old := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(tb, err)
	os.Stdout = w
	defer func() {
		os.Stdout = old
	}()
	readDone := make(chan struct {
		out []byte
		err error
	}, 1)
	go func() {
		out, err := io.ReadAll(r)
		readDone <- struct {
			out []byte
			err error
		}{out: out, err: err}
	}()

	fn()

	require.NoError(tb, w.Close())
	result := <-readDone
	require.NoError(tb, result.err)
	require.NoError(tb, r.Close())
	return string(result.out)
}

func TestListPromptsOutputsBuiltinMarkdown(t *testing.T) {
	output := captureStdout(t, listPrompts)

	require.Contains(t, output, "## identity\n\n")
	require.NotContains(t, output, "## shell-classifier\n\n")
	require.Contains(t, output, "## temporary-directory-template\n\n")
	require.Contains(t, output, "You are running inside mods")
	require.NotContains(t, output, "Analyze this shell command for review.")
}

// TestNextBackupPathAvoidsOverwrite locks in the fix for resetSettings:
// the previous .bak (which may contain plaintext API keys) is never
// silently clobbered. Successive resets land at .bak, .bak.1, .bak.2, ...
func TestNextBackupPathAvoidsOverwrite(t *testing.T) {
	t.Run("returns base when none exists", func(t *testing.T) {
		base := filepath.Join(t.TempDir(), "mods.yml.bak")
		got, err := nextBackupPath(base)
		require.NoError(t, err)
		require.Equal(t, base, got)
	})

	t.Run("appends numeric suffix when base exists", func(t *testing.T) {
		dir := t.TempDir()
		base := filepath.Join(dir, "mods.yml.bak")
		require.NoError(t, os.WriteFile(base, []byte("first"), 0o600))

		second, err := nextBackupPath(base)
		require.NoError(t, err)
		require.Equal(t, base+".1", second)

		// Simulate the previous slot also being taken.
		require.NoError(t, os.WriteFile(second, []byte("second"), 0o600))
		third, err := nextBackupPath(base)
		require.NoError(t, err)
		require.Equal(t, base+".2", third)
	})
}

func TestNonSessionActionsDoNotOpenDatabase(t *testing.T) {
	for _, action := range []string{"dirs", "roles", "prompts", "skills", "mcps", "tools", "no-save"} {
		t.Run(action, func(t *testing.T) {
			oldDB, oldRun := db, runOneTurnProgram
			db = nil
			t.Cleanup(func() {
				if db != nil {
					_ = db.Close()
				}
				db = oldDB
				runOneTurnProgram = oldRun
			})
			cfg := Default()
			cfg.SettingsExisted = true
			cfg.SessionDir = filepath.Join(t.TempDir(), "absent-sessions")
			cfg.SkillsDirs = []string{t.TempDir()}
			switch action {
			case "dirs":
				cfg.Dirs = true
			case "roles":
				cfg.ListRoles = true
			case "prompts":
				cfg.ListPrompts = true
			case "skills":
				cfg.ListSkills = true
			case "mcps":
				cfg.MCPList = true
			case "tools":
				cfg.MCPListTools = true
			case "no-save":
				cfg.NoSave = true
				cfg.Raw = true
			}
			runOneTurnProgram = func(context.Context, []tea.ProgramOption) (*Mods, error) {
				require.Nil(t, db)
				return &Mods{}, nil
			}
			withTestConfig(t, cfg, func() {
				cmd := *rootCmd
				cmd.SetContext(context.Background())
				_ = captureStdout(t, func() {
					_ = captureStderr(t, func() {
						args := []string(nil)
						if action == "no-save" {
							args = []string{"hello"}
						}
						require.NoError(t, rootCmd.RunE(&cmd, args))
					})
				})
				require.Nil(t, db)
				require.NoDirExists(t, cfg.SessionDir)
			})
		})
	}
}
