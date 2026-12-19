package main

import (
	"context"
	"fmt"
	"os"
	"sort"

	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/mcp"
	"github.com/medivhc/agent-runtime/internal/tools"
)

// registerMCPTools connects every configured stdio MCP server and registers
// its remote tools plus capability helpers in registry. Each server receives
// workspace_root as its single MCP roots/list entry and the optional sampling
// handler. Catalog refreshes from
// list_changed notifications happen in the background. Servers are started in
// deterministic name order. The returned cleanup stops catalogs, closes all
// child processes, and is safe to call even when registration fails.
func registerMCPTools(ctx context.Context, cfg *config.Config, registry *tools.Registry, sampling mcp.SamplingHandler) (func(), error) {
	if cfg == nil || len(cfg.MCP) == 0 {
		return func() {}, nil
	}
	workspaceRoot, err := mcp.FileRoot(config.ExpandHome(cfg.WorkspaceRoot), "workspace")
	if err != nil {
		return nil, fmt.Errorf("mcp: workspace root: %w", err)
	}
	roots := []mcp.Root{workspaceRoot}
	names := make([]string, 0, len(cfg.MCP))
	for name := range cfg.MCP {
		names = append(names, name)
	}
	sort.Strings(names)

	var clients []*mcp.Client
	var catalogs []*mcp.Catalog
	cleanup := func() {
		for i := len(catalogs) - 1; i >= 0; i-- {
			catalogs[i].Close()
		}
		for i := len(clients) - 1; i >= 0; i-- {
			_ = clients[i].Close()
		}
	}
	fail := func(err error) (func(), error) {
		cleanup()
		return nil, err
	}

	for _, name := range names {
		serverName := name
		sc := cfg.MCP[name]
		client, err := mcp.Connect(ctx, mcp.ServerConfig{
			Name:     name,
			Command:  sc.Command,
			Args:     sc.Args,
			Env:      sc.Env,
			Timeout:  sc.Timeout,
			Roots:    roots,
			Sampling: sampling,
		})
		if err != nil {
			return fail(fmt.Errorf("mcp server %q: %w", name, err))
		}
		clients = append(clients, client)
		catalog, err := mcp.RegisterServer(ctx, registry, name, client)
		if err != nil {
			return fail(fmt.Errorf("mcp server %q: %w", name, err))
		}
		catalog.SetErrorHandler(func(err error) {
			fmt.Fprintf(os.Stderr, "mcp server %q: catalog refresh failed: %v\n", serverName, err)
		})
		catalogs = append(catalogs, catalog)
	}
	return cleanup, nil
}
