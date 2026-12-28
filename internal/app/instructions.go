package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/panjie/mods/internal/textutil"
)

const projectInstructionsPrefix = "Project instructions:"

// maxInstructionsBytes caps how much of AGENTS.md is injected as project
// context, keeping per-turn token cost bounded for very large files.
const maxInstructionsBytes = 16 * 1024

// loadProjectInstructions reads AGENTS.md from the cwd root to inject as
// project context. It returns "" when disabled (cfg.NoInstructions), in
// minimal mode, when no cwd is configured, or when AGENTS.md is absent
// (the common case). A missing file is not an error: most cwds have no
// AGENTS.md and the model simply runs without project-specific guidance.
func loadProjectInstructions(cfg *Config) string {
	content, _ := readProjectInstructions(cfg)
	return content
}

// readProjectInstructions returns the trimmed AGENTS.md content and its path.
// An empty content (and path) means nothing was loaded, so callers can use the
// path to announce a real load without repeating the gating rules.
func readProjectInstructions(cfg *Config) (string, string) {
	if cfg == nil || cfg.NoInstructions || cfg.Minimal {
		return "", ""
	}
	root := cfg.ResolveWorkingDir().Canonical
	if root == "" {
		return "", ""
	}
	path := filepath.Join(root, "AGENTS.md")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	content := strings.TrimRight(string(data), "\r\n")
	if len(content) > maxInstructionsBytes {
		omitted := len(content) - maxInstructionsBytes
		content = textutil.TruncateUTF8Bytes(content, maxInstructionsBytes) +
			fmt.Sprintf("\n\n[... AGENTS.md truncated: %d more bytes omitted ...]", omitted)
	}
	return content, path
}

// projectInstructionsStatus returns the unstyled one-line record announcing
// AGENTS.md was loaded as project context, or "" when the notice is hidden or
// the file contributes no instructions.
func (m *Mods) projectInstructionsStatus() string {
	cfg := m.Config
	if cfg == nil {
		return ""
	}
	if !m.showOperationStatus || !cfg.InteractiveTTYAvailable || cfg.Minimal || cfg.NoInstructions {
		return ""
	}
	content, path := readProjectInstructions(cfg)
	if content == "" || path == "" {
		return ""
	}
	return "✓ " + projectInstructionsPrefix + " " + path
}

// projectInstructionsNoticeLine renders the one-time record that announces
// AGENTS.md was loaded as project context, mirroring the tool-result records
// shown for load_skill. It returns "" when the notice is hidden, already shown,
// or when the file contributes no instructions.
func (m *Mods) projectInstructionsNoticeLine() string {
	cfg := m.Config
	if cfg == nil || cfg.ProjectInstructionsNoticeShown {
		return ""
	}
	status := m.projectInstructionsStatus()
	if status == "" {
		return ""
	}
	return m.toolResultDisplayLine(status)
}

// recordProjectInstructionsNotice appends the one-time AGENTS.md load record
// into the live activity block so it renders directly above any skill loads
// and tool calls without an intervening blank line. Retries that clear display
// state before the first checkpoint re-record it for the same turn; later chat
// turns observe ProjectInstructionsNoticeShown and skip it.
func (m *Mods) recordProjectInstructionsNotice() bool {
	cfg := m.Config
	if cfg == nil {
		return false
	}
	if cfg.ProjectInstructionsNoticeShown && !m.projectInstructionsInTurn {
		return false
	}
	status := m.projectInstructionsStatus()
	if status == "" {
		return false
	}
	cfg.ProjectInstructionsNoticeShown = true
	m.projectInstructionsInTurn = true
	m.appendToolResultDisplayBlock(m.toolResultDisplayLine(status))
	if marker, ok := m.trailingToolResultBlockMarker(); ok {
		if m.activityBlocks == nil {
			m.activityBlocks = map[string][]activityRecord{}
		}
		m.activityBlocks[marker] = append(m.activityBlocks[marker], activityRecord{
			status: status,
			pinned: true,
		})
		m.renderDirty = true
		m.flushRender()
	}
	return true
}
