package mcpclient

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/require"
)

func TestMCPConsentForms(t *testing.T) {
	var h consentHandler
	var req mcp.ElicitationRequest
	req.Params.Message = "Allow access?"
	req.Params.RequestedSchema = json.RawMessage(`{"type":"object","properties":{"allow":{"type":"boolean"}},"required":["allow"]}`)
	result, err := h.Elicit(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, mcp.ElicitationResponseActionCancel, result.Action)
	end := h.bind(t.Context(), "server", "run")
	result, err = h.Elicit(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, mcp.ElicitationResponseActionDecline, result.Action)
	end()
	asked := 0
	ctx := WithConsent(t.Context(), func(_ context.Context, form ConsentRequest) (int, error) {
		asked++
		require.Equal(t, "server", form.Server)
		require.Equal(t, "run", form.Tool)
		return 0, nil
	})
	defer h.bind(ctx, "server", "run")()
	result, err = h.Elicit(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, mcp.ElicitationResponseActionAccept, result.Action)
	require.Equal(t, map[string]any{"allow": true}, result.Content)
	for _, schema := range []string{
		`{"type":"object","properties":{"password":{"type":"string"}}}`,
		`{"type":"object","properties":{"a":{"type":"boolean"},"b":{"type":"boolean"}}}`,
		`{"type":"object","properties":{"a":{"type":"string","enum":["A","A"]}}}`,
		`{"type":"object","properties":{"a":{"type":"string","enum":["A\u001b"]}}}`,
		`{"type":"object","properties":{"a":{"type":"boolean"}},"required":["other"]}`,
		`{"type":"object","properties":{},"oneOf":[]}`,
	} {
		req.Params.RequestedSchema = json.RawMessage(schema)
		result, err = h.Elicit(t.Context(), req)
		require.NoError(t, err)
		require.Equal(t, mcp.ElicitationResponseActionDecline, result.Action, schema)
		require.Nil(t, result.Content)
	}
	req.Params.Mode = "url"
	req.Params.URL = "https://example.org/"
	req.Params.RequestedSchema = nil
	result, err = h.Elicit(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, mcp.ElicitationResponseActionDecline, result.Action)
	require.Equal(t, 1, asked)
}

func TestMCPConsentExpiresWithCall(t *testing.T) {
	var h consentHandler
	started := make(chan struct{})
	ctx := WithConsent(t.Context(), func(ctx context.Context, _ ConsentRequest) (int, error) {
		close(started)
		<-ctx.Done()
		return 0, nil // stale approval must not be sent
	})
	end := h.bind(ctx, "fixture", "run")
	done := make(chan *mcp.ElicitationResult, 1)
	go func() {
		var req mcp.ElicitationRequest
		req.Params.Message = "Proceed?"
		req.Params.RequestedSchema = json.RawMessage(`{"type":"object","properties":{}}`)
		result, _ := h.Elicit(t.Context(), req)
		done <- result
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no question")
	}
	end()
	select {
	case res := <-done:
		require.Equal(t, mcp.ElicitationResponseActionCancel, res.Action)
		require.Nil(t, res.Content)
	case <-time.After(time.Second):
		t.Fatal("question outlived tool call")
	}
}
