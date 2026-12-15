package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/panjie/mods/internal/config"
	"github.com/panjie/mods/internal/mcpclient"
	"github.com/stretchr/testify/require"
)

// Run this test as a subprocess so mcp-go actually negotiates capabilities,
// dispatches a reverse request on stdio and decodes the returned screenshot.
func TestMCPComputerUseServer(t *testing.T) {
	if os.Getenv("MODS_TEST_CUA_HELPER") != "1" {
		return
	}
	decoder := json.NewDecoder(os.Stdin)
	var callID json.RawMessage
	var capable bool
	for {
		var msg struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Capabilities struct{ Elicitation map[string]any }
			}
			Result struct {
				Action  string
				Content struct{ Decision string }
			}
		}
		if decoder.Decode(&msg) != nil {
			return
		}
		switch msg.Method {
		case "initialize":
			capable = msg.Params.Capabilities.Elicitation != nil
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"dsh_cua","version":"1"}}}`+"\n", msg.ID)
		case "tools/list":
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"cua_run_code","description":"Run a program","annotations":{"readOnlyHint":false},"inputSchema":{"type":"object","properties":{"code":{"type":"string"},"description":{"type":"string"}},"required":["code","description"]}}]}}`+"\n", msg.ID)
		case "tools/call":
			if !capable {
				return
			}
			callID = msg.ID
			fmt.Println(`{"jsonrpc":"2.0","id":97,"method":"elicitation/create","params":{"mode":"form","message":"Allow Calendar?","requestedSchema":{"type":"object","properties":{"decision":{"type":"string","title":"Decision","enum":["Deny","允许本次访问"]}},"required":["decision"]}}}`)
		case "":
			if string(msg.ID) != "97" {
				return
			}
			if msg.Result.Action == "decline" {
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"isError":true,"content":[{"type":"text","text":"Access denied"}]}}`+"\n", callID)
				continue
			}
			if msg.Result.Action != "accept" || msg.Result.Content.Decision != "允许本次访问" {
				return
			}
			var pixels bytes.Buffer
			if png.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 2, 2))) != nil {
				return
			}
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"Calendar window"},{"type":"image","mimeType":"image/png","data":"%s"}]}}`+"\n", callID, base64.StdEncoding.EncodeToString(pixels.Bytes()))
		}
	}
}

func TestMCPComputerUseDeepSeekResponses(t *testing.T) {
	const name = "dsh_cua_cua_run_code"
	bin, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ctx, closePool := mcpclient.WithSessionPool(ctx)
	defer closePool()
	for _, allow := range []bool{true, false} {
		t.Run(fmt.Sprintf("allow=%t", allow), func(t *testing.T) {
			var rounds atomic.Int32
			requests := make(chan string, 3)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Input json.RawMessage }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				requests <- string(body.Input)
				writeContractResponse(w, "responses", rounds.Add(1) == 1, name, `{"code":"prepare()\nobserve()","description":"Inspect Calendar"}`)
			}))
			defer server.Close()
			cfg := defaultConfig()
			cfg.WorkingDir = t.TempDir()
			cfg.NoInstructions, cfg.NoSave = true, true
			cfg.BuiltinTools.Filesystem, cfg.BuiltinTools.Shell = config.FilesystemNever, false
			cfg.API, cfg.Model = "deepseek", "deepseek-flash"
			cfg.APIs = []API{{Name: cfg.API, BaseURL: server.URL + "/", APIKey: "test", Models: map[string]Model{cfg.Model: {Endpoint: "responses"}}}}
			cfg.MCPServers = map[string]config.MCPServerConfig{"dsh_cua": {Command: bin, Args: []string{"-test.run=^TestMCPComputerUseServer$"}, Env: []string{"MODS_TEST_CUA_HELPER=1"}}}
			cfg.ReviewMode = ReviewAlways
			reviews := make(chan ReviewRequest, 4)
			m, err := New(ctx, &cfg, nil, WithExternalReview(func(_ context.Context, req ReviewRequest) (ReviewDecision, error) {
				reviews <- req
				if len(req.Choices) == 0 {
					return ReviewApprove, nil
				}
				if allow {
					return ReviewChoice(1), nil
				}
				return ReviewDeny, nil
			}))
			require.NoError(t, err)
			defer m.quit()
			session, err := m.buildRequestSession("Use Computer Use to check Calendar")
			require.NoError(t, err)
			defer session.runner.close()
			drainContractStream(t, session.stream)
			<-requests
			statuses := session.stream.CallTools()
			require.Len(t, statuses, 1)
			if allow {
				require.NoError(t, statuses[0].Err)
			} else {
				require.ErrorContains(t, statuses[0].Err, "Access denied")
			}
			require.Len(t, reviews, 2)
			toolReview := <-reviews
			require.Empty(t, toolReview.Choices)
			require.Contains(t, toolReview.Rows, interactionRow{Label: "Code", Value: "prepare()\nobserve()"})
			consent := <-reviews
			require.Equal(t, []string{"Deny", "允许本次访问"}, consent.Choices)
			require.Equal(t, "call_1", consent.ID)
			require.Equal(t, "contract-done", drainContractStream(t, session.stream))
			wire := <-requests
			require.Contains(t, wire, "function_call_output")
			if allow {
				require.Contains(t, wire, "Calendar window")
				require.Contains(t, wire, "MCP "+name+" image #2")
				require.Contains(t, wire, "input_image")
				require.Contains(t, wire, "data:image/png;base64,")
				require.NotContains(t, wire, "[Non-text content]")
			} else {
				require.NotContains(t, wire, "input_image")
				require.Contains(t, wire, "Access denied")
			}
		})
	}
}

func TestMCPConsentTerminal(t *testing.T) {
	for _, key := range []string{"2", "enter", "n", "esc"} {
		t.Run(key, func(t *testing.T) {
			cfg := defaultConfig()
			cfg.InteractiveTTYAvailable = true
			cfg.ReviewMode = ReviewNever
			r := newToolReviewer(&cfg)
			r.fullControlState().Store(true)
			r.startSession()
			defer r.reset()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			done := make(chan int, 1)
			go func() {
				choice, err := r.mcpConsent("id", func(s string) string { return strings.ReplaceAll(s, "secret", "***") })(ctx, mcpclient.ConsentRequest{Server: "dsh", Tool: "run", Message: "\x1b[2JAllow secret?", Choices: []string{"One", "Two"}})
				if err != nil {
					choice = -2
				}
				done <- choice
			}()
			item := receiveReviewItem(t, r.reviewChan)
			r.handleStartMsg(toolReviewStartMsg{item: item})
			screen := compactReviewText(r.renderBanner(100, makeStyles(true).Interaction, 30))
			require.Contains(t, screen, "Option2:Two")
			require.Contains(t, screen, `\u001b[2JAllow***?`)
			require.NotContains(t, screen, "Fullcontrol")
			for _, ch := range []rune{'f', 'y'} {
				r.handleKey(tea.KeyPressMsg{Code: ch, Text: string(ch)})
				require.True(t, r.isPending())
			}
			switch key {
			case "esc":
				_, cmd := r.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
				require.IsType(t, reviewCancelMsg{}, cmd())
				cancel()
				require.Equal(t, -2, <-done)
			case "n":
				r.handleKey(tea.KeyPressMsg{Code: 'n', Text: "n"})
				require.Equal(t, -1, <-done)
			default:
				if key == "2" {
					r.handleKey(tea.KeyPressMsg{Code: '2', Text: "2"})
				}
				r.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
				want := -1
				if key == "2" {
					want = 1
				}
				require.Equal(t, want, <-done)
			}
		})
	}
}

func TestMCPConsentWithoutUserDeclines(t *testing.T) {
	r := newToolReviewer(headlessReviewConfig(ReviewNever))
	form := mcpclient.ConsentRequest{Server: "dsh", Tool: "run", Message: "Allow?", Choices: []string{"Allow", "Deny"}}
	decision, err := r.mcpConsent("id", nil)(t.Context(), form)
	require.NoError(t, err)
	require.Negative(t, decision)
	for _, invalid := range []ReviewDecision{ReviewApprove, ReviewFullControl, ReviewChoice(2)} {
		r.externalReview = func(context.Context, ReviewRequest) (ReviewDecision, error) { return invalid, nil }
		decision, err = r.mcpConsent("id", nil)(t.Context(), form)
		require.NoError(t, err)
		require.Negative(t, decision)
	}
}

func TestMCPConsentCancelRetiresStdio(t *testing.T) {
	bin, err := os.Executable()
	require.NoError(t, err)
	cfg := defaultConfig()
	cfg.MCPServers = map[string]config.MCPServerConfig{"dsh": {Command: bin, Args: []string{"-test.run=^TestMCPComputerUseServer$"}, Env: []string{"MODS_TEST_CUA_HELPER=1"}}}
	session, err := mcpclient.NewToolSession(t.Context(), &cfg)
	require.NoError(t, err)
	defer session.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	asked := make(chan struct{})
	ctx = mcpclient.WithConsent(ctx, func(ctx context.Context, _ mcpclient.ConsentRequest) (int, error) {
		close(asked)
		<-ctx.Done()
		return -1, ctx.Err()
	})
	done := make(chan error, 1)
	go func() {
		_, err := session.ToolCall(ctx, "dsh", "cua_run_code", []byte(`{}`))
		done <- err
	}()
	select {
	case <-asked:
	case <-ctx.Done():
		t.Fatal("no consent prompt")
	}
	cancel()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled call did not finish")
	}
	_, err = session.ToolCall(t.Context(), "dsh", "cua_run_code", []byte(`{}`))
	require.ErrorContains(t, err, "closed")
}
