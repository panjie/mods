package session

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/panjie/mods/internal/proto"
)

// ContextSummary is derived context, never a replacement for stored messages or
// approval state. Covered counts non-system messages in the original transcript.
type ContextSummary struct {
	Version int
	Covered int
	Digest  string
	Text    string
}

func NewContextSummary(prefix []proto.Message, text string) *ContextSummary {
	messages := contextMessages(prefix)
	return &ContextSummary{Version: 1, Covered: len(messages), Digest: contextDigest(messages), Text: text}
}

func (s *ContextSummary) Matches(messages []proto.Message) bool {
	if s == nil || s.Version != 1 || s.Covered <= 0 || len(s.Digest) != 64 || strings.TrimSpace(s.Text) == "" || len(s.Text) > 32*1024 {
		return false
	}
	history := contextMessages(messages)
	return s.Covered <= len(history) && s.Digest == contextDigest(history[:s.Covered])
}

func contextMessages(messages []proto.Message) []proto.Message {
	var history []proto.Message
	for _, message := range proto.NormalizeMedia(messages) {
		if message.Role != proto.RoleSystem {
			history = append(history, message)
		}
	}
	return history
}

func contextDigest(messages []proto.Message) string {
	// JSON orders provider-data map keys deterministically. Hash raw media bytes
	// directly with SHA-256 instead of Base64-marshaling multi-megabyte payloads
	// into a temporary JSON buffer, and include ThoughtSignature explicitly.
	type mediaDigest struct {
		Kind       string
		MimeType   string
		Source     string
		Audio      proto.AudioMetadata
		Video      proto.VideoMetadata
		DataSHA256 [32]byte
	}
	type record struct {
		Role         string
		Content      string
		Media        []mediaDigest
		ToolCalls    []proto.ToolCall
		ProviderData map[string]json.RawMessage
		Signatures   []string
	}
	rows := make([]record, len(messages))
	for i, message := range messages {
		rows[i].Role = message.Role
		rows[i].Content = message.Content
		rows[i].ToolCalls = message.ToolCalls
		rows[i].ProviderData = message.ProviderData
		if atts := message.Attachments(); len(atts) > 0 {
			rows[i].Media = make([]mediaDigest, len(atts))
			for j, a := range atts {
				rows[i].Media[j] = mediaDigest{
					Kind:       a.Kind,
					MimeType:   a.MimeType,
					Source:     a.Source,
					Audio:      a.Audio,
					Video:      a.Video,
					DataSHA256: sha256.Sum256(a.Data),
				}
			}
		}
		for _, call := range message.ToolCalls {
			rows[i].Signatures = append(rows[i].Signatures, call.Function.ThoughtSignature)
		}
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (c *DB) ReadContextSummary(id string, messages []proto.Message) (*ContextSummary, error) {
	var data []byte
	if err := c.db.Get(&data, `SELECT snapshot FROM context_summaries WHERE session_id = ?`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var summary ContextSummary
	if json.Unmarshal(data, &summary) != nil || !summary.Matches(messages) {
		return nil, nil
	}
	return &summary, nil
}
