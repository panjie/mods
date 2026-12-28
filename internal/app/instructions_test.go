package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/testutil"
	"github.com/panjie/mods/internal/ui"
)

func TestLoadProjectInstructions(t *testing.T) {
	cfgWith := func(root string) *Config {
		cfg := &Config{}
		cfg.WorkingDir = root
		return cfg
	}
	writeAgents := func(t *testing.T, root, body string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(body), 0o644))
	}

	t.Run("nil config is safe", func(t *testing.T) {
		require.Empty(t, loadProjectInstructions(nil))
	})

	t.Run("disabled by flag", func(t *testing.T) {
		root := t.TempDir()
		writeAgents(t, root, "# Agents\nUse task check.")
		cfg := cfgWith(root)
		cfg.NoInstructions = true
		require.Empty(t, loadProjectInstructions(cfg))
	})

	t.Run("disabled in minimal mode", func(t *testing.T) {
		root := t.TempDir()
		writeAgents(t, root, "# Agents\nUse task check.")
		cfg := cfgWith(root)
		cfg.Minimal = true
		require.Empty(t, loadProjectInstructions(cfg))
	})

	t.Run("missing file is empty (not an error)", func(t *testing.T) {
		require.Empty(t, loadProjectInstructions(cfgWith(t.TempDir())))
	})

	t.Run("present file returns content", func(t *testing.T) {
		root := t.TempDir()
		writeAgents(t, root, "# Agents\nBuild: `task check` then `task test`.")
		got := loadProjectInstructions(cfgWith(root))
		require.Contains(t, got, "task check")
		require.Contains(t, got, "task test")
	})

	t.Run("large file is truncated", func(t *testing.T) {
		root := t.TempDir()
		body := strings.Repeat("a", maxInstructionsBytes+500)
		writeAgents(t, root, body)
		got := loadProjectInstructions(cfgWith(root))
		require.Contains(t, got, "truncated")
		require.Less(t, len(got), len(body))
	})

	t.Run("unicode truncation remains valid UTF-8", func(t *testing.T) {
		root := t.TempDir()
		body := strings.Repeat("你", maxInstructionsBytes/3+2)
		writeAgents(t, root, body)
		got := loadProjectInstructions(cfgWith(root))
		require.True(t, utf8.ValidString(got))
		require.Contains(t, got, "truncated")
	})
}

// TestSetupStreamContextInjectsAgentsMD verifies the end-to-end wiring:
// setupStreamContext injects AGENTS.md as a system message, and --no-instructions
// suppresses it.
func TestSetupStreamContextInjectsAgentsMD(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# Agents\nBuild with `task check`."), 0o644))

	newMods := func(modify func(*Config)) *Mods {
		cfg := Config{}
		cfg.WorkingDir = root
		if modify != nil {
			modify(&cfg)
		}
		cfg.ApplyDefaults()
		cfg.Roles = map[string][]string{}
		return &Mods{Config: &cfg, Styles: makeStyles(true), ctx: context.Background()}
	}
	systemJoin := func(m *Mods) string {
		var sb strings.Builder
		for _, msg := range m.messages {
			if msg.Role == proto.RoleSystem {
				sb.WriteString(msg.Content)
				sb.WriteByte('\n')
			}
		}
		return sb.String()
	}

	t.Run("injected by default", func(t *testing.T) {
		m := newMods(nil)
		require.NoError(t, m.setupStreamContext("hello"))
		joined := systemJoin(m)
		require.Contains(t, joined, "Project instructions (AGENTS.md)")
		require.Contains(t, joined, "task check")
	})

	t.Run("suppressed by no-instructions", func(t *testing.T) {
		m := newMods(func(c *Config) { c.NoInstructions = true })
		require.NoError(t, m.setupStreamContext("hello"))
		require.NotContains(t, systemJoin(m), "Project instructions (AGENTS.md)")
	})

	t.Run("suppressed in minimal mode", func(t *testing.T) {
		m := newMods(func(c *Config) { c.Minimal = true })
		require.NoError(t, m.setupStreamContext("hello"))
		require.NotContains(t, systemJoin(m), "Project instructions (AGENTS.md)")
	})
}

// TestProjectInstructionsNotice covers the one-time tool-style record that
// announces AGENTS.md was loaded. The record follows the same visibility
// switches as tool status records and is emitted once per process.
func TestProjectInstructionsNotice(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# Agents\nBuild with `task check`."), 0o644))

	newMods := func(modify func(*Config)) *Mods {
		cfg := Config{}
		cfg.WorkingDir = root
		cfg.ApplyDefaults()
		cfg.Roles = map[string][]string{}
		cfg.InteractiveTTYAvailable = true
		cfg.WordWrap = 200
		if modify != nil {
			modify(&cfg)
		}
		return &Mods{Config: &cfg, Styles: makeStyles(true), showOperationStatus: true, width: 200}
	}

	t.Run("announces the loaded file once per process", func(t *testing.T) {
		m := newMods(nil)
		line := m.projectInstructionsNoticeLine()
		plain := ansi.Strip(line)
		const marker = "Project instructions: "
		index := strings.Index(plain, marker)
		require.NotEqual(t, -1, index, "notice should name the loaded file: %q", plain)
		// Status lines cap at 120 cells, so long temporary paths are truncated;
		// whatever remains must still be the prefix of the announced path.
		shown := strings.TrimSuffix(strings.TrimSpace(plain[index+len(marker):]), "...")
		want := filepath.Join(root, "AGENTS.md")
		require.NotEmpty(t, shown)
		require.True(t, strings.HasPrefix(want, shown), "notice should identify %s, rendered %q", want, shown)

		require.True(t, m.recordProjectInstructionsNotice())
		require.True(t, m.Config.ProjectInstructionsNoticeShown)
		// A second turn with a fresh Mods instance skips the already-shown notice.
		nextTurn := newMods(func(c *Config) { c.ProjectInstructionsNoticeShown = m.Config.ProjectInstructionsNoticeShown })
		require.False(t, nextTurn.recordProjectInstructionsNotice())
	})

	t.Run("hidden by no-instructions", func(t *testing.T) {
		m := newMods(func(c *Config) { c.NoInstructions = true })
		require.Empty(t, m.projectInstructionsNoticeLine())
	})

	t.Run("hidden in minimal mode", func(t *testing.T) {
		m := newMods(func(c *Config) { c.Minimal = true })
		require.Empty(t, m.projectInstructionsNoticeLine())
	})

	t.Run("hidden when tool status is hidden", func(t *testing.T) {
		m := newMods(nil)
		m.showOperationStatus = false
		require.Empty(t, m.projectInstructionsNoticeLine())
	})

	t.Run("hidden without an interactive terminal", func(t *testing.T) {
		m := newMods(func(c *Config) { c.InteractiveTTYAvailable = false })
		require.Empty(t, m.projectInstructionsNoticeLine())
	})

	t.Run("hidden when AGENTS.md is missing", func(t *testing.T) {
		m := newMods(func(c *Config) { c.WorkingDir = t.TempDir() })
		require.Empty(t, m.projectInstructionsNoticeLine())
	})

	t.Run("hidden when AGENTS.md is blank", func(t *testing.T) {
		blankRoot := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(blankRoot, "AGENTS.md"), []byte("\n\n"), 0o644))
		m := newMods(func(c *Config) { c.WorkingDir = blankRoot })
		require.Empty(t, m.projectInstructionsNoticeLine())
	})

	t.Run("merges adjacently with skill and tool lines without blank line", func(t *testing.T) {
		withOutputTTY(t, true)
		oldErrTTY := IsErrorTTY
		IsErrorTTY = func() bool { return true }
		t.Cleanup(func() { IsErrorTTY = oldErrTTY })

		m := newTodoTestMods(t)
		m.Config.WorkingDir = root
		m.Config.InteractiveTTYAvailable = true
		m.Config.NerdFontGlyphs = true
		m.showOperationStatus = true
		m.width, m.height = 120, 24

		require.True(t, m.recordProjectInstructionsNotice())
		require.Empty(t, m.Output, "notice must never pollute raw model output")
		require.False(t, m.hasFoldableActivity(), "pinned notice alone is not foldable")

		// Visible during requestState before the first response chunk arrives.
		m.state = requestState
		reqView := ansi.Strip(m.viewContent())
		require.Contains(t, reqView, ui.NerdDocument+" Project instructions:")

		m.toolResultOutputCmd("load_skill", []byte(`{"name":"ai-year-in-review"}`), nil, "skill body")
		m.toolResultOutputCmd("fs_read_file", []byte(`{"path":"a.go"}`), nil, "a")
		m.toolResultOutputCmd("shell_run", []byte(`{"command":"echo hi","purpose":"check"}`), nil, "hi")

		plain := strings.TrimSpace(ansi.Strip(m.glamOutput))
		lines := strings.Split(plain, "\n")
		require.Len(t, lines, 3, "instructions, skill, and folded tools must render without blank lines between them: %q", plain)
		require.Contains(t, lines[0], ui.NerdDocument+" Project instructions:")
		require.Contains(t, lines[1], ui.NerdSkill+" skill ai-year-in-review")
		require.Contains(t, lines[2], ui.NerdMark+" 2 tools")
		require.Empty(t, m.Output)
	})
}
