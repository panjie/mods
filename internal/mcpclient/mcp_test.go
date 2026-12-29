package mcpclient

import (
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/panjie/mods/internal/approval"
	toolregistry "github.com/panjie/mods/internal/tools"
	"github.com/stretchr/testify/require"
)

func boolPtr(b bool) *bool { return &b }

func TestInferCapabilities(t *testing.T) {
	t.Run("readOnlyHint true is read-only", func(t *testing.T) {
		caps := inferCapabilities(mcp.Tool{
			Annotations: mcp.ToolAnnotation{ReadOnlyHint: boolPtr(true)},
		})
		require.True(t, caps.ReadOnly, "ReadOnlyHint=true should be ReadOnly")
		require.False(t, caps.Mutable, "ReadOnlyHint=true should not be Mutable")
	})

	t.Run("readOnlyHint false is mutable", func(t *testing.T) {
		caps := inferCapabilities(mcp.Tool{
			Annotations: mcp.ToolAnnotation{ReadOnlyHint: boolPtr(false)},
		})
		require.False(t, caps.ReadOnly)
		require.True(t, caps.Mutable, "explicit ReadOnlyHint=false must degrade to Mutable")
	})

	t.Run("nil hint is mutable (fail-closed)", func(t *testing.T) {
		caps := inferCapabilities(mcp.Tool{})
		require.False(t, caps.ReadOnly)
		require.True(t, caps.Mutable, "absent hint must fail-closed to Mutable")
	})

	t.Run("destructiveHint does not override readOnlyHint", func(t *testing.T) {
		// A server that sets both is contradictory; we honour readOnlyHint
		// since it is the explicit "does not modify" signal.
		caps := inferCapabilities(mcp.Tool{
			Annotations: mcp.ToolAnnotation{
				ReadOnlyHint:    boolPtr(true),
				DestructiveHint: boolPtr(true),
			},
		})
		require.True(t, caps.ReadOnly)
	})
}

func TestRemoteMCPIntentExtractor(t *testing.T) {
	extractor := remoteMCPIntentExtractor(
		toolregistry.ToolCapabilities{Mutable: true},
		"https://mcp.example.com",
	)
	require.NotNil(t, extractor)
	intent := extractor(nil)
	require.Equal(t, approval.AccessWrite, intent.Class)
	require.Equal(t, []string{"https://mcp.example.com"}, intent.RemoteOrigins)
	require.Nil(t, remoteMCPIntentExtractor(toolregistry.ToolCapabilities{ReadOnly: true}, "https://mcp.example.com"))
	require.Nil(t, remoteMCPIntentExtractor(toolregistry.ToolCapabilities{Mutable: true}, ""), "stdio MCP has no reusable remote origin")
}

func TestInputSchemaPreservesDefsAndAdditionalProperties(t *testing.T) {
	raw := []byte(`{"type":"object","properties":{"filter":{"$ref":"#/$defs/Filter"}},"$defs":{"Filter":{"type":"object","properties":{"tag":{"type":"string"}}}},"additionalProperties":false}`)
	schema := InputSchema(mcp.Tool{Name: "search", RawInputSchema: raw})
	require.Equal(t, "object", schema["type"])
	require.Contains(t, schema, "$defs")
	require.Equal(t, false, schema["additionalProperties"])
}
