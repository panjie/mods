package google

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/panjie/mods/internal/proto"
	"github.com/stretchr/testify/require"
)

func TestFromProtoMessagesGroupsParallelToolResults(t *testing.T) {
	_, contents := fromProtoMessages([]proto.Message{
		{Role: proto.RoleUser, Content: "read two files"},
		{
			Role: proto.RoleAssistant,
			ToolCalls: []proto.ToolCall{
				{ID: "c1", Function: proto.Function{Name: "fs_read_file", Arguments: []byte(`{"path":"a.go"}`)}},
				{ID: "c2", Function: proto.Function{Name: "fs_read_file", Arguments: []byte(`{"path":"b.go"}`)}},
			},
		},
		{
			Role:      proto.RoleTool,
			Content:   "content A",
			ToolCalls: []proto.ToolCall{{ID: "c1", Function: proto.Function{Name: "fs_read_file"}}},
		},
		{
			Role:      proto.RoleTool,
			Content:   "content B",
			ToolCalls: []proto.ToolCall{{ID: "c2", Function: proto.Function{Name: "fs_read_file"}}},
		},
	})

	require.Len(t, contents, 3, "parallel tool results must be grouped into one user Content")
	require.Equal(t, geminiRoleUser, contents[2].Role)
	require.Len(t, contents[2].Parts, 2)
	require.Equal(t, "c1", contents[2].Parts[0].FunctionResponse.ID)
	require.Equal(t, "c2", contents[2].Parts[1].FunctionResponse.ID)
}

func TestStreamParsesFinalLineWithoutTrailingNewline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"final-chunk"}]}}]}`)
	}))
	defer server.Close()

	client := New(Config{BaseURL: server.URL, HTTPClient: server.Client(), AuthToken: "k"})
	st := client.Request(context.Background(), proto.Request{
		Model:    "gemini-2.5-pro",
		Messages: []proto.Message{{Role: proto.RoleUser, Content: "hi"}},
	})
	var out string
	for st.Next() {
		chunk, err := st.Current()
		if err != nil {
			continue
		}
		out += chunk.Content
	}
	require.NoError(t, st.Err())
	require.Equal(t, "final-chunk", out)
}
