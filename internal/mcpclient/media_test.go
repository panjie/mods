package mcpclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/testutil/mediafixture"
	"github.com/panjie/mods/internal/tools"
	"github.com/stretchr/testify/require"
)

func TestMCPMediaResults(t *testing.T) {
	var pixels bytes.Buffer
	require.NoError(t, png.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	encode := base64.StdEncoding.EncodeToString
	imageBlock := mcp.NewImageContent(encode(pixels.Bytes()), "image/png")
	audioBlock := mcp.NewAudioContent(encode(mediafixture.WAV(1)), "audio/wav")
	result := &mcp.CallToolResult{Content: []mcp.Content{mcp.NewTextContent("before"), imageBlock, mcp.NewTextContent("after"), audioBlock}}
	registry := tools.NewRegistry()
	registry.ConfigureMedia(true, true, nil)
	got, err := toolResult(t.Context(), registry, "fixture", result)
	require.NoError(t, err)
	require.Equal(t, "before[MCP fixture image #2]after[MCP fixture audio #4]", got.Text)
	require.Len(t, got.Media, 2)
	require.Equal(t, pixels.Bytes(), got.Media[0].Data)
	require.Equal(t, "MCP fixture image #2", got.Media[0].Source)
	require.Equal(t, mediafixture.WAV(1), got.Media[1].Data)
	require.EqualValues(t, 1000, got.Media[1].Audio.DurationMillis)
	legacy, err := toolResultText(result)
	require.NoError(t, err)
	require.Equal(t, "before[Non-text content]after[Non-text content]", legacy)
	for _, tc := range []struct {
		block mcp.Content
		want  string
	}{
		{mcp.NewImageContent("!", "image/png"), "Base64"},
		{mcp.NewImageContent(encode(pixels.Bytes()[:12]), "image/png"), "invalid image"},
		{mcp.NewImageContent(imageBlock.Data, "image/jpeg"), "MIME type"},
		{mcp.NewAudioContent(audioBlock.Data, "audio/mpeg"), "MIME type"},
	} {
		got, err := toolResult(t.Context(), registry, "fixture", &mcp.CallToolResult{Content: []mcp.Content{imageBlock, tc.block}})
		require.ErrorContains(t, err, tc.want)
		require.Empty(t, got.Media)
	}
	_, err = decodeAttachment("image", imageBlock.Data, "image/png", 2)
	require.ErrorContains(t, err, "limit")
	registry.ConfigureMedia(false, false, nil)
	for _, block := range []mcp.Content{imageBlock, audioBlock} {
		_, err = toolResult(t.Context(), registry, "fixture", &mcp.CallToolResult{Content: []mcp.Content{block}})
		require.ErrorContains(t, err, "does not support")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = toolResult(ctx, registry, "fixture", result)
	require.ErrorIs(t, err, context.Canceled)
}

func TestMCPMediaSharesHistoryAndNativeBudget(t *testing.T) {
	var pixels bytes.Buffer
	require.NoError(t, png.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	block := mcp.NewImageContent(base64.StdEncoding.EncodeToString(pixels.Bytes()), "image/png")
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "test.png"), pixels.Bytes(), 0600))
	registry := tools.NewRegistry()
	require.NoError(t, tools.RegisterImages(registry, tools.FilesystemConfig{Root: root}))
	history := proto.Message{}
	for range 63 {
		history.Media = append(history.Media, proto.MediaAttachment{Kind: "image", Data: pixels.Bytes(), MimeType: "image/png"})
	}
	registry.ConfigureMedia(true, false, []proto.Message{history})
	_, err := toolResult(t.Context(), registry, "fixture", &mcp.CallToolResult{Content: []mcp.Content{block, block}})
	require.ErrorContains(t, err, "budget exhausted")
	_, err = toolResult(t.Context(), registry, "fixture", &mcp.CallToolResult{Content: []mcp.Content{block}})
	require.NoError(t, err, "failed batch must not consume budget")
	result, err := registry.CallResult(t.Context(), "fs_read_images", []byte(`{"paths":["test.png"]}`))
	require.Error(t, err)
	require.Contains(t, result.Text, "budget exhausted")
}
