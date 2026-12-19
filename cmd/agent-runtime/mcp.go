package main

import (
	"context"
	"fmt"
	"sort"

	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/mcp"
	"github.com/medivhc/agent-runtime/internal/tools"
)

// registerMCPTools connects every configured stdio MCP server, lists its tools
// and registers them (plus resource helper tools when the server advertises
// resources) in registry. Servers are started in deterministic name order. The
// returned cleanup closes all child processes and is safe to call even when
// registration fails.
func registerMCPTools(ctx context.Context, cfg *config.Config, registry *tools.Registry) (func(), error) {
	if cfg == nil || len(cfg.MCP) == 0 {
		return func() {}, nil
	}
	names := make([]string, 0, len(cfg.MCP))
	for name := range cfg.MCP {
		names = append(names, name)
	}
	sort.Strings(names)

	var clients []*mcp.Client
	cleanup := func() {
		for i := len(clients) - 1; i >= 0; i-- {
			_ = clients[i].Close()
		}
	}
	fail := func(err error) (func(), error) {
		cleanup()
		return nil, err
	}

	for _, name := range names {
		sc := cfg.MCP[name]
		client, err := mcp.Connect(ctx, mcp.ServerConfig{
			Name:    name,
			Command: sc.Command,
			Args:    sc.Args,
			Env:     sc.Env,
			Timeout: sc.Timeout,
		})
		if err != nil {
			return fail(fmt.Errorf("mcp server %q: %w", name, err))
		}
		clients = append(clients, client)
		infos, err := client.ListTools(ctx)
		if err != nil {
			return fail(fmt.Errorf("mcp server %q: list tools: %w", name, err))
		}
		if _, err := mcp.RegisterTools(registry, name, client, infos); err != nil {
			return fail(fmt.Errorf("mcp server %q: %w", name, err))
		}
		if _, err := mcp.RegisterResources(registry, name, client); err != nil {
			return fail(fmt.Errorf("mcp server %q: %w", name, err))
		}
		if _, err := mcp.RegisterPrompts(registry, name, client); err != nil {
			return fail(fmt.Errorf("mcp server %q: %w", name, err))
		}
	}
	return cleanup, nil
}
