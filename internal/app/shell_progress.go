package app

import (
	"context"
	"strings"

	"github.com/charmbracelet/x/ansi"
	toolregistry "github.com/panjie/mods/internal/tools"
)

func (m *Mods) handleShellProgress(_ context.Context, progress toolregistry.ShellProgress) {
	purpose := m.redactActivityText(progress.Purpose)
	command := m.redactActivityText(progress.Command)
	lastOutput := m.redactActivityText(progress.LastOutput)
	if m.secrets != nil {
		purpose = m.secrets.Redact(purpose)
		command = m.secrets.Redact(command)
		lastOutput = m.secrets.Redact(lastOutput)
	}
	m.sendToolOperationStatus(shellProgressStatusWithPurpose(progress.Tool, purpose, command, lastOutput, m.width))
}

func shellProgressStatus(tool, command string, lastOutput string, width int) string {
	return shellProgressStatusWithPurpose(tool, "", command, lastOutput, width)
}

func shellProgressStatusWithPurpose(tool, purpose, command, lastOutput string, width int) string {
	prefix := shellStatusPrefix(tool)
	if prefix == "" {
		prefix = "shell"
	}
	status := prefix
	summary := OneLinePreview(redactRemoteURLsForDisplay(purpose))
	if summary == "" {
		summary = ShellCommandPreview(redactRemoteURLsForDisplay(command))
	}
	if summary != "" {
		status += " " + summary
	}
	if output := shellProgressOutputPreview(lastOutput); output != "" {
		status += " · " + output
	}
	return TruncateOperationStatus(status, width)
}

func toolCompletionStatus(tool string, data []byte, err error, width int) string {
	return ToolResultStatus(tool, data, err, width)
}

func shellStatusPrefix(tool string) string {
	switch tool {
	case "shell_run":
		return "shell"
	case "powershell_run":
		return "powershell"
	case "process_run":
		return "process"
	default:
		return ""
	}
}

func shellProgressOutputPreview(output string) string {
	output = ansi.Strip(output)
	output = strings.Map(func(r rune) rune {
		if r < 32 && r != '\t' && r != '\n' && r != '\r' {
			return -1
		}
		return r
	}, output)
	output = strings.ReplaceAll(output, "\r", "\n")
	lines := strings.Split(output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return OneLinePreview(lines[i])
		}
	}
	return ""
}
