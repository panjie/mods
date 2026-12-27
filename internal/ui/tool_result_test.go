package ui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestToolResultStatus(t *testing.T) {
	shellArgs := []byte(`{"command":"ls -la"}`)

	t.Run("shell success", func(t *testing.T) {
		got := ToolResultStatus("shell_run", shellArgs, nil, 120)
		require.Equal(t, "\u2713 shell ls -la \u00b7 exit 0", got)
	})

	t.Run("shell prefers purpose", func(t *testing.T) {
		got := ToolResultStatus("powershell_run", []byte(`{"purpose":"检查 GitHub 连通性","command":"curl.exe -sS https://github.com"}`), nil, 120)
		require.Equal(t, "\u2713 powershell 检查 GitHub 连通性 \u00b7 exit 0", got)
	})

	t.Run("shell exit error", func(t *testing.T) {
		got := ToolResultStatus("shell_run", shellArgs, exitCodeErr{code: 2}, 120)
		require.Equal(t, "\u2717 shell ls -la \u00b7 exit 2", got)
	})

	t.Run("wrapped shell exit error", func(t *testing.T) {
		err := fmt.Errorf("boom: %w", exitCodeErr{code: 7})
		got := ToolResultStatus("shell_run", shellArgs, err, 120)
		require.Equal(t, "\u2717 shell ls -la \u00b7 exit 7", got)
	})

	t.Run("non exit error", func(t *testing.T) {
		err := errors.New("command not found")
		got := ToolResultStatus("shell_run", shellArgs, err, 120)
		require.Equal(t, "\u2717 shell ls -la \u00b7 command not found", got)
	})

	t.Run("powershell", func(t *testing.T) {
		got := ToolResultStatus("powershell_run", []byte(`{"command":"Get-ChildItem"}`), nil, 120)
		require.Equal(t, "\u2713 powershell Get-ChildItem \u00b7 exit 0", got)
	})

	t.Run("process", func(t *testing.T) {
		got := ToolResultStatus("process_run", []byte(`{"program":"go","args":["test","./..."]}`), nil, 120)
		require.Equal(t, "✓ process go test ./...", got)
	})

	t.Run("non shell tool", func(t *testing.T) {
		got := ToolResultStatus("fs_read_file", []byte(`{"path":"/a"}`), nil, 120)
		require.Equal(t, "\u2713 read /a", got)
	})

	t.Run("user input shows question", func(t *testing.T) {
		got := ToolResultStatus("request_user_input", []byte(`{"question":"你的16寸MacBook内存多大","kind":"select"}`), nil, 120)
		require.Equal(t, "\u2713 ask 你的16寸MacBook内存多大", got)
	})

	t.Run("user input failure keeps reason", func(t *testing.T) {
		got := ToolResultStatus("request_user_input", []byte(`{"question":"你的16寸MacBook内存多大","kind":"select"}`), errors.New("select input requires at least 2 options"), 120)
		require.Equal(t, "\u2717 ask 你的16寸MacBook内存多大 \u00b7 select input requires at least 2 options", got)
	})

	t.Run("user input echoes non-secret answer and masks secrets", func(t *testing.T) {
		got := ToolResultStatusWithOutput("request_user_input", []byte(`{"question":"Environment?","kind":"select"}`), nil, 120, `{"answer":"prod"}`)
		require.Equal(t, "\u2713 ask Environment? \u00b7 prod", got)

		got = ToolResultStatusWithOutput("request_user_input", []byte(`{"question":"Checks?","kind":"multiselect"}`), nil, 120, `{"answers":["tests","docs"]}`)
		require.Equal(t, "\u2713 ask Checks? \u00b7 tests, docs", got)

		got = ToolResultStatusWithOutput("request_user_input", []byte(`{"question":"Token?","kind":"secret"}`), nil, 120, `{"secret_ref":"mods-secret://abc"}`)
		require.Equal(t, "\u2713 ask Token? \u00b7 ••••", got)
		require.NotContains(t, got, "mods-secret")

		formArgs := []byte(`{"question":"Sign in","kind":"form","fields":[{"key":"username"},{"key":"password"},{"key":"checks"}]}`)
		formOut := `{"form":{"password":{"secret_ref":"mods-secret://p"},"username":{"answer":"alice"},"checks":{"answers":["tests","lint"]}}}`
		got = ToolResultStatusWithOutput("request_user_input", formArgs, nil, 120, formOut)
		require.Equal(t, "\u2713 ask Sign in \u00b7 username=alice, password=••••, checks=tests, lint", got)
	})

	t.Run("missing command still shows tool", func(t *testing.T) {
		got := ToolResultStatus("shell_run", []byte(`{}`), nil, 120)
		require.Equal(t, "\u2713 shell \u00b7 exit 0", got)
	})

	t.Run("command collapsed to one line", func(t *testing.T) {
		got := ToolResultStatus("shell_run", []byte(`{"command":"echo a\n echo b"}`), nil, 120)
		require.Equal(t, "\u2713 shell echo a \u00b7 exit 0", got)
	})

	t.Run("leading comment hidden in preview", func(t *testing.T) {
		got := ToolResultStatus("shell_run", []byte(`{"command":"# probe cwd config\nls .opencode*"}`), exitCodeErr{code: 1}, 120)
		require.Equal(t, "\u2717 shell ls .opencode* \u00b7 exit 1", got)
	})
}

func TestToolResultStatusTruncates(t *testing.T) {
	got := ToolResultStatus("fs_search", []byte(`{"query":"very long query","path":"/repo"}`), nil, 24)
	require.Equal(t, "\u2713 search very long quer…", got)
}

func TestToolResultStatusTruncatesWideContentToOneTerminalLine(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{name: "Japanese", command: `say -v Kyoko "皇族数の確保に向けた皇室典範改正案は参院特別委員会で審議されました"`},
		{name: "emoji", command: `printf "🙂🙂🙂🙂🙂🙂🙂🙂 deployment finished"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ToolResultStatus("shell_run", []byte(fmt.Sprintf(`{"command":%q}`, tc.command)), nil, 48)
			require.NotContains(t, got, "\n")
			require.LessOrEqual(t, ansi.StringWidth(got), 48)
			require.True(t, strings.HasSuffix(got, " \u00b7 exit 0"), got)
		})
	}
}

// When the failure reason cannot share the line with a full-width argument
// summary, the summary is dropped first and the detail is truncated in place
// so the reason stays visible.
func TestToolResultStatusPrefersDetailOverSummary(t *testing.T) {
	t.Run("both fit when summary shrinks", func(t *testing.T) {
		got := ToolResultStatus("fs_read_file", []byte(`{"path":"`+strings.Repeat("a", 80)+`"}`), errors.New("permission denied"), 60)
		require.True(t, strings.HasPrefix(got, "✗ read aaa"), got)
		require.True(t, strings.HasSuffix(got, " · permission denied"), got)
	})

	t.Run("summary dropped before detail", func(t *testing.T) {
		got := ToolResultStatus("fs_delete_file", []byte(`{"path":"`+strings.Repeat("a", 80)+`"}`), errors.New("execution denied by review"), 46)
		require.Equal(t, "✗ delete · execution denied by review", got)
	})

	t.Run("detail truncated last", func(t *testing.T) {
		got := ToolResultStatus("fs_delete_file", []byte(`{}`), errors.New(strings.Repeat("boom ", 30)), 40)
		require.True(t, strings.HasPrefix(got, "✗ delete · boom"), got)
		require.LessOrEqual(t, ansi.StringWidth(got), 40)
		require.True(t, strings.HasSuffix(got, "…"), got)
	})
}

type exitCodeErr struct{ code int }

func (e exitCodeErr) Error() string { return fmt.Sprintf("exit %d", e.code) }
func (e exitCodeErr) ExitCode() int { return e.code }
