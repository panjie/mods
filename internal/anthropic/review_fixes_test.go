package anthropic

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/stream"
	"github.com/stretchr/testify/require"
)

func TestAdaptiveDefaultMaxTokensAndDisableThinking(t *testing.T) {
	t.Run("adaptive thinking raises implicit max tokens", func(t *testing.T) {
		cfg := DefaultConfig("test")
		cfg.ThinkingType = "adaptive"
		cfg.ThinkingActive = true
		client := newTestClient(t, cfg)

		st := client.Request(context.Background(), proto.Request{
			Model:    "claude-sonnet-4-6",
			Messages: []proto.Message{{Role: proto.RoleUser, Content: "hello"}},
		}).(*stream.Conversation).Round().(*Stream)

		require.Equal(t, int64(16384), st.request.MaxTokens)
		require.NotNil(t, st.request.Thinking.OfAdaptive)
	})

	t.Run("DisableThinking allows small MaxTokens for compaction", func(t *testing.T) {
		cfg := DefaultConfig("test")
		cfg.ThinkingType = "enabled"
		cfg.ThinkingActive = true
		cfg.ThinkingBudget = 8192
		client := newTestClient(t, cfg)
		limit := int64(2048)

		st := client.Request(context.Background(), proto.Request{
			Model:           "claude-sonnet-4-5-20250929",
			Messages:        []proto.Message{{Role: proto.RoleUser, Content: "summarize"}},
			MaxTokens:       &limit,
			DisableThinking: true,
		}).(*stream.Conversation).Round().(*Stream)

		require.NoError(t, st.Err())
		require.Equal(t, int64(2048), st.request.MaxTokens)
		require.Nil(t, st.request.Thinking.OfEnabled)
	})

	t.Run("truncated max_tokens response returns error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(
				"event: message_start\n" +
					"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-sonnet-4-6\",\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n" +
					"event: content_block_start\n" +
					"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
					"event: content_block_delta\n" +
					"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"cut\"}}\n\n" +
					"event: content_block_stop\n" +
					"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
					"event: message_delta\n" +
					"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":4096}}\n\n" +
					"event: message_stop\n" +
					"data: {\"type\":\"message_stop\"}\n\n",
			))
		}))
		defer server.Close()
		cfg := DefaultConfig("test")
		cfg.BaseURL = server.URL
		client := New(cfg)
		st := client.Request(context.Background(), proto.Request{
			Model:    "claude-sonnet-4-6",
			Messages: []proto.Message{{Role: proto.RoleUser, Content: "hello"}},
		})
		for st.Next() {
			_, _ = st.Current()
		}
		require.ErrorContains(t, st.Err(), "max_tokens")
	})
}
