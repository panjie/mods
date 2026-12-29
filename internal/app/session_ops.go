package app

import (
	"bufio"
	"io"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"
)

func (m *Mods) findSessionDetails() tea.Cmd {
	return func() tea.Msg {
		started := time.Now()
		defer func() { debug.Printf("Startup: session=%s", time.Since(started)) }()
		continueLast := m.Config.ContinueLast || m.Config.Continue != ""
		readID := m.Config.Continue
		writeID := m.Config.Continue
		title := writeID

		if readID != "" || continueLast {
			found, err := m.findReadID(readID)
			if err != nil {
				return modsError{
					Err:        err,
					ReasonText: "Could not find the session.",
				}
			}
			if found != nil {
				readID = found.ID
				if continueLast && found.Title != "" {
					title = found.Title
				}
			}
		}

		if continueLast {
			writeID = readID
		}

		if writeID == "" {
			writeID = NewID()
		}

		if !IDPattern.MatchString(writeID) {
			found, err := m.db.Find(writeID)
			if err != nil {
				writeID = NewID()
			} else {
				writeID = found.ID
			}
		}

		debug.Printf("Session: write_id=%s, read_id=%s, continue_last=%v, title=%s",
			writeID[:min(ShortIDLength, len(writeID))], readID[:min(ShortIDLength, len(readID))], continueLast, title)

		return sessionDetailsMsg{
			WriteID: writeID,
			Title:   title,
			ReadID:  readID,
		}
	}
}

func (m *Mods) findReadID(in string) (*Session, error) {
	if in != "" {
		return m.db.Find(in)
	}
	if m.Config.ContinueLast || m.Config.Continue != "" {
		found, err := m.db.FindHEAD()
		if err != nil {
			return nil, err
		}
		return found, nil
	}
	return nil, ErrNoMatches
}

func (m *Mods) readStdinCmd() tea.Msg {
	if m.skipStdin {
		debug.Printf("Stdin: owned by external transport, no prompt input read")
		return completionInput{""}
	}
	if !IsInputTTY() {
		reader := bufio.NewReader(os.Stdin)
		stdinBytes, err := m.readLimitedStdin(reader)
		if err != nil {
			return modsError{Err: err, ReasonText: "Unable to read stdin."}
		}

		debug.Printf("Stdin: pipe mode, %d bytes read", len(stdinBytes))
		debug.Printf("Stdin image mode: %v", m.Config.StdinImage)

		if m.Config.StdinImage {
			return stdinImageInput{data: stdinBytes}
		}
		return completionInput{IncreaseIndent(string(stdinBytes))}
	}
	debug.Printf("Stdin: TTY mode, no piped input")
	return completionInput{""}
}

func (m *Mods) readLimitedStdin(reader io.Reader) ([]byte, error) {
	return io.ReadAll(reader)
}
