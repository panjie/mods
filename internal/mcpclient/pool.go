package mcpclient

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sync"

	"github.com/mark3labs/mcp-go/mcp"
	"golang.org/x/sync/errgroup"
)

type poolKey struct{}

// WithSessionPool retains MCP transports across sequential chat turns. Only
// transports and discovery results are shared; tool registries and approval
// contexts remain request-local. Call close after the chat loop exits.
func WithSessionPool(ctx context.Context) (context.Context, func() error) {
	lifetime, cancel := context.WithCancel(ctx)
	p := &sessionPool{ctx: lifetime, cancel: cancel}
	return context.WithValue(ctx, poolKey{}, p), p.close
}

type sessionPool struct {
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	session *ToolSession
	key     [32]byte
	busy    bool
	closed  bool
}

func (p *sessionPool) close() error {
	// Cancel first so an in-flight discovery or tool call cannot hold up close.
	p.cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	return p.session.Close()
}

func acquireSession(ctx context.Context, cfg *Config) (*ToolSession, func() error, error) {
	p, _ := ctx.Value(poolKey{}).(*sessionPool)
	if p == nil || len(cfg.MCPServers) == 0 {
		s, err := NewToolSession(ctx, cfg)
		if err != nil {
			return nil, nil, err
		}
		return s, s.Close, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if p.closed || p.ctx.Err() != nil {
		return nil, nil, context.Canceled
	}
	if p.busy {
		// Concurrent requests must not refresh or close another request's tools.
		s, err := NewToolSession(ctx, cfg)
		if err != nil {
			return nil, nil, err
		}
		return s, s.Close, nil
	}
	env := make(map[string][]string)
	for name, server := range EnabledServers(cfg) {
		env[name] = mcpSubprocessEnv(server)
	}
	data, err := json.Marshal(struct {
		Servers map[string]MCPServerConfig
		Env     map[string][]string
	}{cfg.MCPServers, env})
	if err != nil {
		return nil, nil, err
	}
	key := sha256.Sum256(data)
	if p.session != nil && p.key != key {
		_ = p.session.Close()
		p.session = nil
	}
	if p.session != nil {
		// Refresh schemas/annotations each turn, reconnecting only servers
		// marked invalid or whose transport failed, so one failing server does
		// not tear down healthy pooled sessions.
		if err := p.session.refresh(ctx, cfg); err != nil {
			_ = p.session.Close()
			p.session = nil
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
		}
	}
	if p.session == nil {
		lifetime, cancel := context.WithCancel(p.ctx)
		stop := context.AfterFunc(ctx, cancel)
		s, err := NewToolSession(lifetime, cfg)
		stopped := stop()
		if err != nil || !stopped || ctx.Err() != nil {
			cancel()
			_ = s.Close()
			if err == nil {
				err = ctx.Err()
				if err == nil {
					err = context.Canceled
				}
			}
			return nil, nil, err
		}
		s.poolCancel = cancel
		p.session, p.key = s, key
	}
	p.busy = true
	var once sync.Once
	release := func() error {
		once.Do(func() { p.mu.Lock(); p.busy = false; p.mu.Unlock() })
		return nil
	}
	return p.session, release, nil
}

func (s *ToolSession) refresh(ctx context.Context, cfg *Config) error {
	setupCtx, cancel := context.WithTimeout(ctx, cfg.MCPTimeout)
	defer cancel()
	var group errgroup.Group
	for name, server := range s.servers {
		name, server := name, server
		group.Go(func() error {
			server.mu.Lock()
			defer server.mu.Unlock()
			needsReconnect := server.invalid.Swap(false) || server.client == nil
			if !needsReconnect {
				result, err := server.client.ListTools(setupCtx, mcp.ListToolsRequest{})
				if err == nil {
					server.tools = result.Tools
					return nil
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				needsReconnect = true
			}
			if server.cancel != nil {
				server.cancel()
				server.cancel = nil
			}
			if server.client != nil {
				_ = server.client.Close()
				server.client = nil
			}
			lifetime := s.lifetimeCtx
			if lifetime == nil {
				lifetime = ctx
			}
			reconnected, err := connectServerSession(lifetime, setupCtx, name, server.config)
			if err != nil {
				server.invalid.Store(true)
				return err
			}
			server.client = reconnected.client
			server.cancel = reconnected.cancel
			server.tools = reconnected.tools
			server.remoteOrigin = reconnected.remoteOrigin
			return nil
		})
	}
	return group.Wait()
}
