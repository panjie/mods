package mcpclient

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/panjie/mods/internal/audio"
	imageutil "github.com/panjie/mods/internal/image"
	"github.com/panjie/mods/internal/media"
	"github.com/panjie/mods/internal/proto"
	"github.com/panjie/mods/internal/tools"
)

// toolResult preserves block order in the text with references to the ordered
// attachments. Keep the legacy text-only projection for Registry.Call.
func toolResult(ctx context.Context, registry *tools.Registry, name string, result *mcp.CallToolResult) (proto.ToolResult, error) {
	if result.IsError {
		_, err := toolResultText(result)
		return proto.ToolResult{}, err
	}
	var text strings.Builder
	var out proto.ToolResult
	var usage media.Usage
	for i, block := range result.Content {
		if err := ctx.Err(); err != nil {
			return proto.ToolResult{}, err
		}
		var kind, data, mime string
		switch b := block.(type) {
		case mcp.TextContent:
			text.WriteString(b.Text)
			continue
		case mcp.ImageContent:
			kind, data, mime = "image", b.Data, b.MIMEType
		case mcp.AudioContent:
			kind, data, mime = "audio", b.Data, b.MIMEType
		default:
			text.WriteString("[Non-text content]")
			continue
		}
		a, err := decodeAttachment(kind, data, mime, imageutil.MaxTotalImageBytes-usage.Bytes)
		if err != nil {
			return proto.ToolResult{}, fmt.Errorf("MCP %s block %d: %w", name, i+1, err)
		}
		usage.Add(a)
		if err := usage.Validate(); err != nil {
			return proto.ToolResult{}, err
		}
		a.Source = fmt.Sprintf("MCP %s %s #%d", name, kind, i+1)
		fmt.Fprintf(&text, "[%s]", a.Source)
		out.Media = append(out.Media, a)
	}
	if len(out.Media) > 0 {
		if err := ctx.Err(); err != nil {
			return proto.ToolResult{}, err
		}
		if err := registry.ReserveToolMedia(out.Media); err != nil {
			return proto.ToolResult{}, fmt.Errorf("MCP %s: %w", name, err)
		}
	}
	out.Text = text.String()
	return out, nil
}

func decodeAttachment(kind, encoded, mime string, remaining int) (proto.MediaAttachment, error) {
	if kind == "audio" {
		remaining = min(remaining, audio.MaxBytes)
	}
	var a proto.MediaAttachment
	if len(encoded) > base64.StdEncoding.EncodedLen(remaining) {
		return a, fmt.Errorf("%s exceeds inline media limit", kind)
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) > remaining {
		return a, fmt.Errorf("invalid or oversized Base64 %s", kind)
	}
	switch kind {
	case "image":
		a.Kind, a.Data = kind, data
		a.MimeType, err = imageutil.DetectMimeType(data)
		if err == nil {
			err = imageutil.ValidateImage(data)
		}
	case "audio":
		a, err = audio.Parse(data)
	default:
		return a, fmt.Errorf("unsupported media kind %q", kind)
	}
	if err != nil {
		return proto.MediaAttachment{}, err
	}
	if !strings.EqualFold(a.MimeType, mime) {
		return proto.MediaAttachment{}, fmt.Errorf("%s MIME type does not match content", kind)
	}
	return a, nil
}
