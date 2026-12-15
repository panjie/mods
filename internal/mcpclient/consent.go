package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"unicode"

	"github.com/mark3labs/mcp-go/mcp"
)

// ConsentRequest is a closed choice. Never collect free text, credentials or
// URLs from the user on behalf of an MCP server.
type ConsentRequest struct {
	Server, Tool, Message, Field, Title, Description string
	Choices                                          []string
	boolean                                          bool
}

// ConsentFunc returns a zero-based choice, a negative index to decline, or
// an error to cancel. The server's labels have no implicit approval semantics.
type ConsentFunc func(context.Context, ConsentRequest) (int, error)

type consentKey struct{}

func WithConsent(ctx context.Context, ask ConsentFunc) context.Context {
	return context.WithValue(ctx, consentKey{}, ask)
}

type activeCall struct {
	ctx          context.Context
	server, tool string
}

// MCP stdio dispatches reverse requests on a transport goroutine. The tool
// session serializes calls per server, but holds its mutex during CallTool.
type consentHandler struct {
	active atomic.Pointer[activeCall]
}

func (h *consentHandler) bind(ctx context.Context, server, tool string) func() {
	ctx, cancel := context.WithCancel(ctx)
	h.active.Store(&activeCall{ctx: ctx, server: server, tool: tool})
	return func() {
		h.active.Store(nil)
		cancel()
	}
}

func (h *consentHandler) Elicit(transportCtx context.Context, request mcp.ElicitationRequest) (*mcp.ElicitationResult, error) {
	result := &mcp.ElicitationResult{}
	result.Action = mcp.ElicitationResponseActionCancel
	call := h.active.Load()
	if call == nil || call.ctx.Err() != nil || transportCtx.Err() != nil {
		return result, nil
	}
	ask, _ := call.ctx.Value(consentKey{}).(ConsentFunc)
	form, ok := consentForm(request.Params)
	if ask == nil || !ok {
		result.Action = mcp.ElicitationResponseActionDecline
		return result, nil
	}
	form.Server, form.Tool = call.server, call.tool
	ctx, cancel := context.WithCancel(call.ctx)
	defer cancel()
	stop := context.AfterFunc(transportCtx, cancel)
	defer stop()
	index, err := ask(ctx, form)
	if err != nil || ctx.Err() != nil || transportCtx.Err() != nil {
		return result, nil
	}
	if index < 0 || index >= len(form.Choices) {
		result.Action = mcp.ElicitationResponseActionDecline
		return result, nil
	}
	result.Action = mcp.ElicitationResponseActionAccept
	content := map[string]any{}
	if form.Field != "" {
		if form.boolean {
			content[form.Field] = index == 0
		} else {
			content[form.Field] = form.Choices[index]
		}
	}
	result.Content = content
	return result, nil
}

// DSH asks for a single string enum named decision. Support the same form
// from any server without guessing what localized labels mean.
func consentForm(p mcp.ElicitationParams) (ConsentRequest, bool) {
	var form ConsentRequest
	if p.Mode != "" && p.Mode != mcp.ElicitationModeForm || p.URL != "" || strings.TrimSpace(p.Message) == "" || len(p.Message) > 8192 {
		return form, false
	}
	var schema struct {
		Schema     string `json:"$schema"`
		Type       string `json:"type"`
		Properties map[string]struct {
			Type        string   `json:"type"`
			Title       string   `json:"title"`
			Description string   `json:"description"`
			Enum        []string `json:"enum"`
		} `json:"properties"`
		Required             []string `json:"required"`
		AdditionalProperties bool     `json:"additionalProperties"`
	}
	raw, err := json.Marshal(p.RequestedSchema)
	if err != nil || len(raw) > 16384 {
		return form, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&schema) != nil || schema.Type != "object" || schema.Properties == nil || len(schema.Properties) > 1 || schema.AdditionalProperties {
		return form, false
	}
	form.Message = p.Message
	if len(schema.Properties) == 0 {
		form.Choices = []string{"Accept"}
		return form, len(schema.Required) == 0
	}
	for key, field := range schema.Properties {
		if !validLabel(key) || len(schema.Required) > 1 || len(schema.Required) == 1 && schema.Required[0] != key {
			return form, false
		}
		form.Field, form.Title, form.Description = key, field.Title, field.Description
		if field.Type == "boolean" && field.Enum == nil {
			form.boolean = true
			form.Choices = []string{"Yes (true)", "No (false)"}
			return form, true
		}
		if field.Type != "string" || len(field.Enum) == 0 || len(field.Enum) > 8 {
			return form, false
		}
		seen := make(map[string]bool)
		for _, label := range field.Enum {
			if !validLabel(label) || seen[label] {
				return form, false
			}
			seen[label] = true
		}
		form.Choices = field.Enum
	}
	return form, true
}

func validLabel(s string) bool {
	return len(s) > 0 && len(s) <= 256 && s == strings.TrimSpace(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
	})
}
