package app

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
	toolregistry "github.com/panjie/mods/internal/tools"
	"github.com/panjie/mods/internal/ui"
)

// Activity is presentation-only. The complete tool result remains in session
// messages; compact status lines never contribute to raw stdout.
type activityRecord struct {
	status  string
	read    bool
	failure string
	// pinned records always render on their own line: they never fold into
	// a counted run and never get absorbed by one. Skill loads are pinned so
	// the skills a run used remain visible while collapsed.
	pinned bool
}

const activityStatusLimit = 16384

func cloneActivityBlocks(src map[string][]activityRecord) map[string][]activityRecord {
	dst := maps.Clone(src)
	for key, records := range dst {
		dst[key] = slices.Clone(records)
	}
	return dst
}

func (m *Mods) recordActivity(name, status, output string, err error) {
	marker, ok := m.trailingToolResultBlockMarker()
	if !ok {
		return
	}
	if m.activityBlocks == nil {
		m.activityBlocks = map[string][]activityRecord{}
	}
	status = m.redactActivityText(status)
	status = reviewLiteral(ansi.Strip(status))
	read := false
	switch name {
	case "fs_read_file", "fs_list_dir", "fs_stat", "fs_search", "fs_largest", "fs_find_images", "fs_read_images", "fs_find_media", "fs_read_media":
		read = err == nil
	}
	failure := ""
	if err != nil {
		failure = OneLinePreview(m.redactActivityText(err.Error()))
		// Exit-only errors carry no diagnostic; preserve the first output line.
		var ec interface{ ExitCode() int }
		if errors.As(err, &ec) {
			if first, _, _ := strings.Cut(strings.TrimSpace(output), "\n"); first != "" {
				failure += " · " + OneLinePreview(m.redactActivityText(first))
			}
		}
	}
	m.activityBlocks[marker] = append(m.activityBlocks[marker], activityRecord{
		status:  status,
		read:    read,
		failure: failure,
		pinned:  name == toolregistry.LoadSkillToolName,
	})
	m.renderDirty = true
	m.flushRender()
}

// Only runs that actually fold can be expanded. Lone operations and pinned
// skill loads already show their status and have no extra fold to reveal.
// Collapsed thinking panels fold too: Ctrl+O reveals their reasoning.
func (m *Mods) hasFoldableActivity() bool {
	if len(m.thoughtPanels) > 0 {
		return true
	}
	for _, records := range m.activityBlocks {
		previous := false
		for _, item := range records {
			foldable := !item.pinned
			if previous && foldable {
				return true
			}
			previous = foldable
		}
	}
	return false
}

// collapsedActivitySummary describes a folded run of tool calls in plain text.
// It always carries the operation count and highlights any failures so hidden
// errors cannot go unnoticed, and keeps the newest call as trailing context
// when room allows. All-read runs use a friendlier label.
func collapsedActivitySummary(records []activityRecord) string {
	succeeded, failed, allRead := activityCounts(records)
	last := activitySummaryContext(records, allRead)
	if allRead {
		noun := "files"
		if len(records) == 1 {
			noun = "file"
		}
		line := fmt.Sprintf("✓ Read %d %s", len(records), noun)
		if last != "" {
			line += " · " + last
		}
		return line
	}
	var line string
	switch {
	case failed == 0:
		line = fmt.Sprintf("✓ %d tools", len(records))
	case succeeded == 0:
		line = fmt.Sprintf("✗ %d tools (%d failed)", len(records), failed)
	default:
		line = fmt.Sprintf("✗ %d tools (%d ok, %d failed)", len(records), succeeded, failed)
	}
	if last != "" {
		line += " · " + last
	}
	return line
}

func activityCounts(records []activityRecord) (succeeded, failed int, allRead bool) {
	allRead = true
	for _, record := range records {
		if record.failure != "" {
			failed++
		} else {
			succeeded++
		}
		if !record.read {
			allRead = false
		}
	}
	return succeeded, failed, allRead
}

func activitySummaryContext(records []activityRecord, allRead bool) string {
	if len(records) == 0 {
		return ""
	}
	last := records[len(records)-1].status
	if rest, ok := strings.CutPrefix(last, "✓ "); ok {
		last = rest
	} else if rest, ok := strings.CutPrefix(last, "✗ "); ok {
		last = rest
	}
	// Strip routine " · exit 0" so collapsed summaries stay concise.
	last = strings.TrimSuffix(last, " · exit 0")
	if allRead {
		if target, ok := strings.CutPrefix(last, "read "); ok && strings.TrimSpace(target) != "" {
			return strings.TrimSpace(target)
		}
	}
	return strings.TrimSpace(last)
}

func (m *Mods) renderCollapsedActivity(records []activityRecord) string {
	i := m.Styles.Interaction
	succeeded, failed, allRead := activityCounts(records)
	last := activitySummaryContext(records, allRead)

	marker := "✓"
	markerStyle := i.Success
	if failed > 0 {
		marker = "✗"
		markerStyle = i.Danger
	}
	if m.nerdGlyphs() {
		switch {
		case failed > 0:
			marker = ui.NerdCross
		case allRead:
			marker = ui.NerdFile
		default:
			marker = ui.NerdMark
		}
	}

	var b strings.Builder
	b.WriteString("  ")
	b.WriteString(markerStyle.Render(marker))
	b.WriteString(" ")
	if allRead {
		noun := "files"
		if len(records) == 1 {
			noun = "file"
		}
		b.WriteString(i.Body.Render(fmt.Sprintf("Read %d %s", len(records), noun)))
	} else {
		b.WriteString(i.Body.Render(fmt.Sprintf("%d tools", len(records))))
		if failed > 0 {
			b.WriteString(i.Muted.Render(" ("))
			if succeeded > 0 {
				b.WriteString(i.Muted.Render(fmt.Sprintf("%d ok, ", succeeded)))
			}
			b.WriteString(i.Danger.Render(fmt.Sprintf("%d failed", failed)))
			b.WriteString(i.Muted.Render(")"))
		}
	}
	if last != "" {
		b.WriteString(i.Subtle.Render(" · "))
		b.WriteString(i.Muted.Render(last))
	}
	return m.clampActivityLine(b.String())
}

func (m *Mods) renderActivity(records []activityRecord) string {
	var lines []string
	for i := 0; i < len(records); {
		item := records[i]
		end := i + 1
		if !m.activityExpanded && !item.pinned {
			// Collapse consecutive operations into a single summary line
			// so a long tool run cannot crowd out the response text.
			// Failed calls fold too: the summary marker and counts keep
			// them visible, and the short diagnostic renders underneath
			// its own status line once expanded. Reads fold together with
			// commands — an interleaved read must not split a command run.
			// Pinned records (skill loads) split runs: which skills a run
			// used stays readable while collapsed.
			for end < len(records) && !records[end].pinned {
				end++
			}
		}
		if end-i > 1 {
			lines = append(lines, m.renderCollapsedActivity(records[i:end]))
		} else {
			lines = append(lines, m.toolResultDisplayLine(item.status))
			if item.failure != "" {
				lines = append(lines, m.toolResultFailureLine(item.failure))
			}
		}
		i = end
	}
	return strings.Join(lines, "\n")
}

func (m *Mods) activityHelp() string {
	if m.Config == nil || m.Config.Raw || m.Config.Minimal || m.Config.HideToolStatus || !IsOutputTTY() {
		return ""
	}
	i := m.Styles.Interaction
	hint := func(key, label string) string {
		return i.Muted.Render(key) + " " + i.Subtle.Render(label)
	}
	var parts []string
	if m.hasFoldableActivity() {
		label := "expand"
		if m.activityExpanded {
			label = "collapse"
		}
		parts = append(parts, hint("Ctrl+O", label))
	}
	if m.todoPanelVisible() {
		if m.planExpanded {
			parts = append(parts, hint("↑↓", "plan"), hint("Ctrl+P", "collapse"))
		} else {
			parts = append(parts, hint("Ctrl+P", "plan"))
		}
	}
	if len(parts) == 0 || m.height < 12 {
		return ""
	}
	// Align with the text column (two-space margin + one-cell icon + space).
	const indent = "    "
	if m.width <= len(indent) {
		return ""
	}
	line := indent + strings.Join(parts, i.Subtle.Render(" · "))
	return ansi.Truncate(line, m.width, "…")
}
