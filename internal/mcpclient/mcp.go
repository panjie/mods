package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/panjie/mods/internal/approval"
	"github.com/panjie/mods/internal/debug"
	"github.com/panjie/mods/internal/platform"
	"github.com/panjie/mods/internal/proto"
	toolregistry "github.com/panjie/mods/internal/tools"
	"golang.org/x/sync/errgroup"
)

func EnabledServers(cfg *Config) iter.Seq2[string, MCPServerConfig] {
	return func(yield func(string, MCPServerConfig) bool) {
		names := slices.Collect(maps.Keys(cfg.MCPServers))
		slices.Sort(names)
		for _, name := range names {
			if !yield(name, cfg.MCPServers[name]) {
				return
			}
		}
	}
}

func Tools(ctx context.Context, cfg *Config) (map[string][]mcp.Tool, error) {
	var mu sync.Mutex
	var wg errgroup.Group
	result := map[string][]mcp.Tool{}
	for sname, server := range EnabledServers(cfg) {
		wg.Go(func() error {
			serverTools, err := ToolsFor(ctx, sname, server)
			if errors.Is(err, context.DeadlineExceeded) {
				return modsError{
					Err:        fmt.Errorf("timeout while listing tools for %q - make sure the configuration is correct. If your server requires a docker container, make sure it's running", sname),
					ReasonText: "Could not list tools",
				}
			}
			if err != nil {
				return modsError{
					Err:        err,
					ReasonText: "Could not list tools",
				}
			}
			mu.Lock()
			result[sname] = append(result[sname], serverTools...)
			mu.Unlock()
			return nil
		})
	}
	if err := wg.Wait(); err != nil {
		return nil, err //nolint:wrapcheck
	}
	return result, nil
}

func RegisterTools(ctx context.Context, cfg *Config, registry *toolregistry.Registry) error {
	session, release, err := acquireSession(ctx, cfg)
	if err != nil {
		return err
	}
	registry.AddCloser(release)
	for sname, serverSession := range session.servers {
		serverTools := serverSession.tools
		for _, tool := range serverTools {
			name := fmt.Sprintf("%s_%s", sname, tool.Name)
			spec := proto.ToolSpec{
				Name:        name,
				Description: tool.Description,
				InputSchema: InputSchema(tool),
			}
			// Capture sname and tool.Name explicitly so the closure does not
			// rely on string splitting, which breaks when server names contain
			// underscores.
			capturedSname := sname
			capturedToolName := tool.Name
			capabilities := inferCapabilities(tool)
			intentExtractor := remoteMCPIntentExtractor(capabilities, serverSession.remoteOrigin)
			if err := registry.Register(toolregistry.Tool{
				Spec:            spec,
				Kind:            toolregistry.ToolKindMCP,
				TimeoutPolicy:   toolregistry.TimeoutPolicyCaller,
				Capabilities:    capabilities,
				IntentExtractor: intentExtractor,
				Call: func(ctx context.Context, data json.RawMessage) (string, error) {
					return session.ToolCall(ctx, capturedSname, capturedToolName, data)
				},
				CallResult: func(ctx context.Context, data json.RawMessage) (proto.ToolResult, error) {
					result, err := session.call(ctx, capturedSname, capturedToolName, data)
					if err != nil {
						return proto.ToolResult{}, err
					}
					return toolResult(ctx, registry, name, result)
				},
			}); err != nil {
				_ = release()
				return err
			}
		}
	}
	return nil
}

func remoteMCPIntentExtractor(capabilities toolregistry.ToolCapabilities, remoteOrigin string) func(json.RawMessage) approval.AccessIntent {
	if !capabilities.Mutable || remoteOrigin == "" {
		return nil
	}
	return func(json.RawMessage) approval.AccessIntent {
		return approval.AccessIntent{WriteCoverage: approval.CoverageComplete, Class: approval.AccessWrite, RemoteOrigins: []string{remoteOrigin}}
	}
}

// inferCapabilities maps an MCP tool's self-declared annotations to mods'
// internal ToolCapabilities. The MCP protocol's readOnlyHint signals that a
// tool does not modify its environment; when a server explicitly sets it to
// true, mods treats the tool as read-only so it can skip interactive review
// (matching built-in read-only tools like fs_read_file and web_search).
//
// When the hint is absent or false the tool degrades fail-closed to mutable,
// preserving the conservative default so unannotated or write-capable tools
// still require approval.
func inferCapabilities(tool mcp.Tool) toolregistry.ToolCapabilities {
	if hint := tool.Annotations.ReadOnlyHint; hint != nil && *hint {
		return toolregistry.ToolCapabilities{ReadOnly: true}
	}
	return toolregistry.ToolCapabilities{Mutable: true}
}

// IsReadOnly reports whether an MCP tool self-declares as read-only via its
// readOnlyHint annotation. It is the public projection of inferCapabilities
// for callers (e.g. --list-tools) that only need the read/mutable distinction
// without importing the tools registry types.
func IsReadOnly(tool mcp.Tool) bool {
	return inferCapabilities(tool).ReadOnly
}

type ToolSession struct {
	lifetimeCtx context.Context
	poolCancel  context.CancelFunc
	servers     map[string]*toolServerSession
}

type toolServerSession struct {
	invalid      atomic.Bool
	config       MCPServerConfig
	consent      consentHandler
	client       *client.Client
	cancel       context.CancelFunc
	tools        []mcp.Tool
	remoteOrigin string
	mu           sync.Mutex
}

func NewToolSession(ctx context.Context, cfg *Config) (*ToolSession, error) {
	// Bound discovery separately from the lifetime of connected transports.
	// In particular SSE.Start retains its context for the event stream.
	setupCtx, setupCancel := context.WithTimeout(ctx, cfg.MCPTimeout)
	defer setupCancel()
	var mu sync.Mutex
	var wg errgroup.Group
	session := &ToolSession{
		lifetimeCtx: ctx,
		servers:     map[string]*toolServerSession{},
	}
	for sname, server := range EnabledServers(cfg) {
		sname, server := sname, server
		wg.Go(func() error {
			ss, err := connectServerSession(ctx, setupCtx, sname, server)
			if err != nil {
				return err
			}
			mu.Lock()
			session.servers[sname] = ss
			mu.Unlock()
			return nil
		})
	}
	if err := wg.Wait(); err != nil {
		_ = session.Close()
		return nil, err //nolint:wrapcheck
	}
	return session, nil
}

func connectServerSession(lifetimeCtx, setupCtx context.Context, sname string, server MCPServerConfig) (*toolServerSession, error) {
	started := time.Now()
	defer func() { debug.Printf("Startup: MCP %s=%s", sname, time.Since(started)) }()
	connectionCtx, cancel := context.WithCancel(lifetimeCtx)
	stopSetupCancellation := context.AfterFunc(setupCtx, cancel)
	defer stopSetupCancellation()
	retained := false
	var cli *client.Client
	defer func() {
		if !retained {
			cancel()
			if cli != nil {
				_ = cli.Close()
			}
		}
	}()
	var err error
	ss := &toolServerSession{config: server, cancel: cancel}
	cli, err = initClient(connectionCtx, setupCtx, server, &ss.consent)
	if err != nil && setupCtx.Err() != nil {
		err = setupCtx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, modsError{
			Err:        fmt.Errorf("timeout while listing tools for %q - make sure the configuration is correct. If your server requires a docker container, make sure it's running", sname),
			ReasonText: "Could not list tools",
		}
	}
	if err != nil {
		return nil, modsError{
			Err:        fmt.Errorf("could not setup %s: %w", sname, err),
			ReasonText: "Could not list tools",
		}
	}
	tools, err := cli.ListTools(setupCtx, mcp.ListToolsRequest{})
	if err != nil {
		return nil, modsError{
			Err:        fmt.Errorf("could not setup %s: %w", sname, err),
			ReasonText: "Could not list tools",
		}
	}
	// Once discovery succeeds, the setup deadline must no longer cancel
	// the connection. Check the race with deadline expiry before retaining it.
	stopSetupCancellation()
	if err := setupCtx.Err(); err != nil {
		return nil, modsError{Err: fmt.Errorf("could not setup %s: %w", sname, err), ReasonText: "Could not list tools"}
	}
	origin := ""
	if server.Type == "http" || server.Type == "sse" {
		origin, _ = approval.NormalizeRemoteOrigin(server.URL)
	}
	ss.client, ss.tools, ss.remoteOrigin = cli, tools.Tools, origin
	retained = true
	return ss, nil
}

func (s *ToolSession) Close() error {
	if s == nil {
		return nil
	}
	if s.poolCancel != nil {
		s.poolCancel()
	}
	var errs []error
	for name, server := range s.servers {
		server.mu.Lock()
		if server.cancel != nil {
			server.cancel()
			server.cancel = nil
		}
		if server.client != nil {
			if err := server.client.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close MCP %s: %w", name, err))
			}
			server.client = nil
		}
		server.mu.Unlock()
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

func (s *ToolSession) ToolCall(ctx context.Context, sname, tool string, data []byte) (string, error) {
	result, err := s.call(ctx, sname, tool, data)
	if err != nil {
		return "", err
	}
	return toolResultText(result)
}

func (s *ToolSession) call(ctx context.Context, sname, tool string, data []byte) (*mcp.CallToolResult, error) {
	server, ok := s.servers[sname]
	if !ok {
		return nil, fmt.Errorf("mcp: server is not available: %q", sname)
	}
	var args map[string]any
	if len(data) > 0 {
		if err := json.Unmarshal(data, &args); err != nil {
			return nil, fmt.Errorf("mcp: %w: %s", err, string(data))
		}
	}

	server.mu.Lock()
	defer server.mu.Unlock()
	if server.client == nil {
		return nil, fmt.Errorf("mcp: server is closed: %q", sname)
	}
	request := mcp.CallToolRequest{}
	request.Params.Name = tool
	request.Params.Arguments = args
	// The connection may outlive this turn. Only this invocation may answer
	// reverse requests, including when the transport is pooled across turns.
	end := server.consent.bind(ctx, sname, tool)
	defer end()
	result, err := server.client.CallTool(ctx, request)
	if err != nil {
		server.invalid.Store(true)
		if ctx.Err() != nil {
			// A timed-out program must not receive new calls or prompt on a
			// later turn while the invalid server waits for replacement.
			server.cancel()
			_ = server.client.Close()
			server.client = nil
		}
		return nil, fmt.Errorf("mcp: %w", err)
	}
	return result, nil
}

func InputSchema(tool mcp.Tool) map[string]any {
	var schema map[string]any
	if len(tool.RawInputSchema) > 0 {
		_ = json.Unmarshal(tool.RawInputSchema, &schema)
	}
	if schema == nil {
		if raw, err := json.Marshal(tool.InputSchema); err == nil {
			_ = json.Unmarshal(raw, &schema)
		}
	}
	if schema == nil {
		schema = map[string]any{}
	}
	if t, ok := schema["type"].(string); !ok || t == "" {
		schema["type"] = "object"
	}
	return schema
}

// InitClient creates and initializes an MCP client.
func InitClient(ctx context.Context, server MCPServerConfig) (*client.Client, error) {
	return initClient(ctx, ctx, server, nil)
}

// initClient starts the transport with its lifetime context while using the
// bounded setup context for protocol initialization. The caller must cancel
// lifetimeCtx if setup expires while Start is waiting for an SSE endpoint.
func initClient(lifetimeCtx, setupCtx context.Context, server MCPServerConfig, consent *consentHandler) (*client.Client, error) {
	var cli *client.Client
	var err error

	switch server.Type {
	case "", "stdio":
		env := mcpSubprocessEnv(server)
		// The convenience constructor starts stdio with context.Background.
		// Start it below with the connection lifetime so pending forms expire
		// on shutdown and a stuck helper cannot hold up cancellation.
		stdio := transport.NewStdioWithOptions(
			server.Command,
			env,
			server.Args,
			transport.WithCommandFunc(func(ctx context.Context, command string, env []string, args []string) (*exec.Cmd, error) {
				cmd := exec.CommandContext(ctx, command, args...)
				// Let Close deliver EOF before forcing an unresponsive helper out.
				cmd.Cancel = nil
				cmd.WaitDelay = 2 * time.Second
				// env passed in here is the filtered env from above; it
				// already contains everything we want the subprocess to
				// see, so don't append os.Environ() again.
				cmd.Env = env
				platform.HideCommandWindow(cmd)
				return cmd, nil
			}),
		)
		cli = client.NewClient(stdio)
	case "sse":
		if err = validateMCPRemoteURL(server.URL); err == nil {
			cli, err = client.NewSSEMCPClient(server.URL, client.WithHTTPClient(mcpHTTPClient()))
		}
	case "http":
		if err = validateMCPRemoteURL(server.URL); err == nil {
			cli, err = client.NewStreamableHttpClient(server.URL, transport.WithHTTPBasicClient(mcpHTTPClient()))
		}
	default:
		return nil, fmt.Errorf("unsupported MCP server type: %q, supported types are: stdio, sse, http", server.Type)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to create MCP client: %w", err)
	}

	if _, ok := cli.GetTransport().(transport.BidirectionalInterface); ok && consent != nil {
		client.WithElicitationHandler(consent)(cli)
	}
	if err := cli.Start(lifetimeCtx); err != nil {
		cli.Close() //nolint:errcheck,gosec
		return nil, fmt.Errorf("failed to start MCP client: %w", err)
	}

	if _, err := cli.Initialize(setupCtx, mcp.InitializeRequest{}); err != nil {
		cli.Close() //nolint:errcheck,gosec
		return nil, fmt.Errorf("failed to initialize MCP client: %w", err)
	}

	return cli, nil
}

func ToolsFor(ctx context.Context, name string, server MCPServerConfig) ([]mcp.Tool, error) {
	cli, err := InitClient(ctx, server)
	if err != nil {
		return nil, fmt.Errorf("could not setup %s: %w", name, err)
	}
	defer cli.Close() //nolint:errcheck

	tools, err := cli.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		return nil, fmt.Errorf("could not setup %s: %w", name, err)
	}
	return tools.Tools, nil
}

func toolResultText(result *mcp.CallToolResult) (string, error) {
	var sb strings.Builder
	for _, content := range result.Content {
		switch content := content.(type) {
		case mcp.TextContent:
			sb.WriteString(content.Text)
		default:
			sb.WriteString("[Non-text content]")
		}
	}
	if result.IsError {
		return "", errors.New(sb.String())
	}
	return sb.String(), nil
}
