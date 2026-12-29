package tools

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	localereader "github.com/mattn/go-localereader"
)

const (
	commandOutputLimit = 32 << 10
	processKillGrace   = 500 * time.Millisecond
)

type commandRunResult struct {
	ExitCode  *int
	Duration  time.Duration
	TimedOut  bool
	WaitError error
}

type commandRunner struct {
	Elevated     bool
	Parent       context.Context
	Timeout      time.Duration
	BuildCommand func(context.Context) *exec.Cmd
	Prepare      func(context.Context, *exec.Cmd) (func(), error)
	Stdout       io.Writer
	Stderr       io.Writer
	Progress     func(time.Duration)
	Interval     time.Duration
}

func (r commandRunner) Run() (commandRunResult, error) {
	if r.Parent == nil {
		r.Parent = context.Background()
	}
	if r.Timeout <= 0 {
		r.Timeout = DefaultShellTimeout
	}
	if r.BuildCommand == nil {
		return commandRunResult{}, fmt.Errorf("command builder is required")
	}
	if r.Elevated {
		return r.runElevated()
	}
	runCtx, cancel := context.WithTimeout(r.Parent, r.Timeout)
	defer cancel()

	cmd := r.BuildCommand(runCtx)
	if cmd == nil {
		return commandRunResult{}, fmt.Errorf("command builder returned nil")
	}
	if r.Prepare != nil {
		cleanup, err := r.Prepare(runCtx, cmd)
		if err != nil {
			return commandRunResult{}, err
		}
		defer cleanup()
	}
	cmd.Stdout = r.Stdout
	cmd.Stderr = r.Stderr
	cmd.WaitDelay = processKillGrace
	tree, err := newProcessTree(cmd, processKillGrace)
	if err != nil {
		return commandRunResult{}, err
	}
	defer tree.Close()

	if err := cmd.Start(); err != nil {
		return commandRunResult{}, err
	}
	if err := tree.Attach(cmd); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return commandRunResult{}, fmt.Errorf("could not manage process tree: %w", err)
	}
	started := time.Now()
	if r.Progress != nil {
		r.Progress(0)
	}

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	var tick <-chan time.Time
	var ticker *time.Ticker
	if r.Progress != nil {
		interval := r.Interval
		if interval <= 0 {
			interval = defaultShellProgressInterval
		}
		ticker = time.NewTicker(interval)
		tick = ticker.C
		defer ticker.Stop()
	}

	var waitErr error
	for {
		select {
		case waitErr = <-waitCh:
			goto finished
		case <-tick:
			r.Progress(time.Since(started))
		}
	}

finished:
	duration := time.Since(started)
	if r.Parent.Err() != nil {
		return commandRunResult{}, r.Parent.Err()
	}
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	result := commandRunResult{Duration: duration, TimedOut: timedOut, WaitError: waitErr}
	if !timedOut && cmd.ProcessState != nil {
		code := cmd.ProcessState.ExitCode()
		if code >= 0 {
			result.ExitCode = &code
		}
	}
	return result, nil
}

type outputBOM uint8

const (
	bomUnknown outputBOM = iota
	bomNone
	bomUTF8
	bomUTF16LE
	bomUTF16BE
)

type boundedOutput struct {
	mu        sync.Mutex
	limit     int
	headLimit int
	tailLimit int
	total     int64
	bom       outputBOM
	head      []byte
	tail      []byte
}

type boundedOutputSnapshot struct {
	Text         string
	Truncated    bool
	OmittedBytes int64
}

func newBoundedOutput(limit int) *boundedOutput {
	if limit <= 0 {
		limit = commandOutputLimit
	}
	headLimit := limit / 2
	return &boundedOutput{limit: limit, headLimit: headLimit, tailLimit: limit - headLimit}
}

func (w *boundedOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	original := len(p)
	w.total += int64(original)
	if remaining := w.headLimit - len(w.head); remaining > 0 {
		take := min(remaining, len(p))
		w.head = append(w.head, p[:take]...)
		p = p[take:]
	}
	if w.bom == bomUnknown && len(w.head) >= 2 {
		switch {
		case w.head[0] == 0xff && w.head[1] == 0xfe:
			w.bom = bomUTF16LE
		case w.head[0] == 0xfe && w.head[1] == 0xff:
			w.bom = bomUTF16BE
		case len(w.head) >= 3 && w.head[0] == 0xef && w.head[1] == 0xbb && w.head[2] == 0xbf:
			w.bom = bomUTF8
		case len(w.head) >= 3:
			w.bom = bomNone
		}
	}
	if len(p) > 0 {
		w.tail = append(w.tail, p...)
		if len(w.tail) > w.tailLimit {
			w.tail = append([]byte(nil), w.tail[len(w.tail)-w.tailLimit:]...)
		}
	}
	return original, nil
}

func (w *boundedOutput) Snapshot() boundedOutputSnapshot {
	w.mu.Lock()
	head := append([]byte(nil), w.head...)
	tail := append([]byte(nil), w.tail...)
	total := w.total
	bom := w.bom
	w.mu.Unlock()

	captured := int64(len(head) + len(tail))
	if total <= captured {
		return boundedOutputSnapshot{Text: decodeCommandOutput(append(head, tail...))}
	}
	omitted := total - captured
	marker := fmt.Sprintf("\n...[truncated %d bytes]...\n", omitted)
	if bom == bomUTF16LE || bom == bomUTF16BE {
		tailStartOffset := total - int64(len(tail))
		// UTF-16 payload starts at byte offset 2 (after the 2-byte BOM), so
		// code units begin at even offsets. Skip one byte if tail starts odd.
		if tailStartOffset%2 != 0 && len(tail) > 0 {
			tail = tail[1:]
		}
		return boundedOutputSnapshot{
			Text:         decodeCommandOutput(head) + marker + decodeUTF16(tail, bom),
			Truncated:    true,
			OmittedBytes: omitted,
		}
	}
	// Trim any multi-byte UTF-8 sequence split across the truncation boundary
	// so genuine UTF-8 output is not misdetected as invalid UTF-8 and mangled
	// by the legacy locale codepage fallback.
	head = trimIncompleteUTF8End(head)
	tail = trimIncompleteUTF8Start(tail)
	return boundedOutputSnapshot{
		Text:         decodeCommandOutput(head) + marker + decodeCommandOutput(tail),
		Truncated:    true,
		OmittedBytes: omitted,
	}
}

func (w *boundedOutput) LastLine() string {
	w.mu.Lock()
	tail := append([]byte(nil), w.tail...)
	total := w.total
	bom := w.bom
	fromTail := len(tail) > 0
	if !fromTail {
		tail = append(tail, w.head...)
	}
	w.mu.Unlock()
	var decoded string
	if fromTail && (bom == bomUTF16LE || bom == bomUTF16BE) {
		tailStartOffset := total - int64(len(tail))
		if tailStartOffset%2 != 0 && len(tail) > 0 {
			tail = tail[1:]
		}
		decoded = decodeUTF16(tail, bom)
	} else {
		if fromTail {
			tail = trimIncompleteUTF8Start(tail)
		}
		decoded = decodeCommandOutput(tail)
	}
	text := strings.ReplaceAll(decoded, "\r", "\n")
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return lines[i]
		}
	}
	return ""
}

// trimIncompleteUTF8End removes up to 3 trailing bytes that form the prefix of
// an incomplete UTF-8 sequence truncated at a fixed byte boundary.
func trimIncompleteUTF8End(b []byte) []byte {
	if len(b) == 0 || utf8.Valid(b) {
		return b
	}
	// Walk back at most 3 bytes to locate a UTF-8 start byte whose sequence
	// would extend past len(b).
	maxBack := min(3, len(b))
	for n := 1; n <= maxBack; n++ {
		idx := len(b) - n
		lead := b[idx]
		if (lead & 0xC0) == 0x80 {
			continue
		}
		var expected int
		switch {
		case lead >= 0xC2 && lead <= 0xDF:
			expected = 2
		case lead >= 0xE0 && lead <= 0xEF:
			expected = 3
		case lead >= 0xF0 && lead <= 0xF4:
			expected = 4
		default:
			return b
		}
		if n < expected {
			return b[:idx]
		}
		return b
	}
	return b
}

// trimIncompleteUTF8Start drops up to 3 leading UTF-8 continuation bytes left
// behind when slicing a tail buffer at a fixed byte offset.
func trimIncompleteUTF8Start(b []byte) []byte {
	if len(b) == 0 || utf8.Valid(b) {
		return b
	}
	drop := 0
	for drop < len(b) && drop < 3 && (b[drop]&0xC0) == 0x80 {
		drop++
	}
	if drop > 0 && utf8.Valid(b[drop:]) {
		return b[drop:]
	}
	return b
}

func decodeUTF16(payload []byte, bom outputBOM) string {
	var order binary.ByteOrder = binary.LittleEndian
	if bom == bomUTF16BE {
		order = binary.BigEndian
	}
	if len(payload)%2 != 0 {
		payload = payload[:len(payload)-1]
	}
	units := make([]uint16, len(payload)/2)
	for i := range units {
		units[i] = order.Uint16(payload[i*2:])
	}
	return string(utf16.Decode(units))
}

func decodeCommandOutput(out []byte) string {
	if len(out) >= 2 {
		switch {
		case out[0] == 0xff && out[1] == 0xfe:
			return decodeUTF16(out[2:], bomUTF16LE)
		case out[0] == 0xfe && out[1] == 0xff:
			return decodeUTF16(out[2:], bomUTF16BE)
		}
	}
	if bytes.HasPrefix(out, []byte{0xef, 0xbb, 0xbf}) {
		out = out[3:]
	}
	if !utf8.Valid(out) {
		if decoded, err := localereader.UTF8(out); err == nil {
			out = decoded
		}
	}
	return strings.ToValidUTF8(string(bytes.Clone(out)), "")
}
