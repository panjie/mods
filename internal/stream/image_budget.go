package stream

import (
	"encoding/json"
	"errors"

	"github.com/panjie/mods/internal/media"
	"github.com/panjie/mods/internal/proto"
)

const maxMediaWireRequestBytes = 40 * 1024 * 1024

var errMediaWireBudgetExceeded = errors.New("media request exceeds 40 MiB wire budget; media search is incomplete")

type limitedCountingWriter struct {
	limit int
	n     int
}

func (w *limitedCountingWriter) Write(p []byte) (int, error) {
	w.n += len(p)
	if w.n > w.limit {
		return 0, errMediaWireBudgetExceeded
	}
	return len(p), nil
}

// ValidateMedia bounds cumulative media, including replayed conversation data.
func ValidateMedia(messages []proto.Message) error { return media.Validate(messages) }

// ValidateMediaWireRequest reserves headroom under provider request limits
// without allocating a full marshaled copy of the request payload.
func ValidateMediaWireRequest(messages []proto.Message, request any) error {
	if err := ValidateMedia(messages); err != nil {
		return err
	}
	hasMedia := false
	for _, m := range messages {
		if len(m.Attachments()) > 0 {
			hasMedia = true
			break
		}
	}
	if !hasMedia {
		return nil
	}
	// json.Encoder appends one trailing newline; allow 1 byte for it.
	counter := &limitedCountingWriter{limit: maxMediaWireRequestBytes + 1}
	if err := json.NewEncoder(counter).Encode(request); err != nil {
		if errors.Is(err, errMediaWireBudgetExceeded) {
			return errMediaWireBudgetExceeded
		}
		return err
	}
	if counter.n-1 > maxMediaWireRequestBytes {
		return errMediaWireBudgetExceeded
	}
	return nil
}

// Failed returns a stream that reports a validation error without making I/O.
func Failed(err error, messages []proto.Message) Stream {
	return &failedStream{err: err, messages: messages}
}

type failedStream struct {
	err      error
	messages []proto.Message
}

func (s *failedStream) Next() bool                        { return false }
func (s *failedStream) Current() (proto.Chunk, error)     { return proto.Chunk{}, s.err }
func (s *failedStream) Close() error                      { return nil }
func (s *failedStream) Err() error                        { return s.err }
func (s *failedStream) Messages() []proto.Message         { return s.messages }
func (s *failedStream) Usage() proto.TokenUsage           { return proto.TokenUsage{} }
func (s *failedStream) CallTools() []proto.ToolCallStatus { return nil }

// ValidateImages is retained for image-only callers; it validates all media.
func ValidateImages(messages []proto.Message) error { return ValidateMedia(messages) }

// ValidateImageWireRequest is the legacy name for the shared request guard.
func ValidateImageWireRequest(messages []proto.Message, request any) error {
	return ValidateMediaWireRequest(messages, request)
}
