package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/medivhc/agent-runtime/internal/tools"
)

var errCatalogClosed = errors.New("mcp: catalog closed")

// Catalog owns the registry entries derived from one MCP server. It registers
// the server's remote tools plus resource/prompt helpers and refreshes them
// atomically when the server sends list_changed notifications.
type Catalog struct {
	registry *tools.Registry
	client   *Client
	server   string

	ctx     context.Context
	cancel  context.CancelFunc
	trigger chan struct{}
	done    chan struct{}

	closeOnce sync.Once
	refreshMu sync.Mutex
	stateMu   sync.Mutex
	names     []string
	lastErr   error
	closed    bool
	onError   func(error)
}

// RegisterServer builds and registers the initial catalog for one connected
// MCP server, then watches for list_changed notifications and refreshes the
// registry in the background. The caller must Close the returned Catalog before
// closing the client.
func RegisterServer(ctx context.Context, r *tools.Registry, server string, client *Client) (*Catalog, error) {
	if r == nil {
		return nil, errors.New("mcp: nil tool registry")
	}
	if client == nil {
		return nil, errors.New("mcp: nil client")
	}
	server = strings.TrimSpace(server)
	if server == "" {
		return nil, errors.New("mcp: server name is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	c := &Catalog{
		registry: r,
		client:   client,
		server:   server,
		ctx:      baseCtx,
		cancel:   cancel,
		trigger:  make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
	client.SetNotificationHandler(c.handleNotification)
	go c.worker()
	if err := c.Refresh(ctx); err != nil {
		c.Close()
		return nil, fmt.Errorf("mcp: server %q: %w", server, err)
	}
	return c, nil
}

func (c *Catalog) handleNotification(method string, _ json.RawMessage) {
	switch method {
	case "notifications/tools/list_changed",
		"notifications/resources/list_changed",
		"notifications/prompts/list_changed":
	default:
		return
	}
	select {
	case <-c.ctx.Done():
		return
	default:
	}
	// Coalesce bursts: while one refresh is running, later notifications are
	// represented by the single buffered trigger and cause one follow-up pass.
	select {
	case c.trigger <- struct{}{}:
	default:
	}
}

func (c *Catalog) worker() {
	defer close(c.done)
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-c.trigger:
			timeout := c.client.cfg.Timeout
			if timeout <= 0 {
				timeout = DefaultTimeout
			}
			ctx, cancel := context.WithTimeout(c.ctx, timeout)
			err := c.Refresh(ctx)
			cancel()
			if err == nil || c.ctx.Err() != nil {
				continue
			}
			c.stateMu.Lock()
			handler := c.onError
			c.stateMu.Unlock()
			if handler != nil {
				handler(err)
			}
		}
	}
}

// Refresh rebuilds the server catalog from the current capability lists and
// atomically swaps this server's registry entries. On failure the previously
// registered entries remain active and the error is retained by LastError.
func (c *Catalog) Refresh(ctx context.Context) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()

	c.stateMu.Lock()
	if c.closed {
		c.stateMu.Unlock()
		return errCatalogClosed
	}
	old := append([]string(nil), c.names...)
	c.stateMu.Unlock()

	defer func() {
		c.stateMu.Lock()
		if err != nil {
			c.lastErr = err
		} else {
			c.lastErr = nil
		}
		c.stateMu.Unlock()
	}()

	add, names, err := c.build(ctx)
	if err != nil {
		return err
	}
	if err := c.registry.Replace(old, add); err != nil {
		return fmt.Errorf("replace tools: %w", err)
	}
	c.stateMu.Lock()
	c.names = names
	c.stateMu.Unlock()
	return nil
}

func (c *Catalog) build(ctx context.Context) ([]tools.Tool, []string, error) {
	infos, err := c.client.ListTools(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list tools: %w", err)
	}
	add := make([]tools.Tool, 0, len(infos)+4)
	names := make([]string, 0, len(infos)+4)
	for _, info := range infos {
		t, err := buildTool(c.server, c.client, info)
		if err != nil {
			return nil, nil, err
		}
		add = append(add, t)
		names = append(names, t.name)
	}
	if c.client.SupportsResources() {
		list := &resourceListTool{server: c.server, name: ToolName(c.server, "list_resources"), client: c.client}
		read := &resourceReadTool{server: c.server, name: ToolName(c.server, "read_resource"), client: c.client}
		add = append(add, list, read)
		names = append(names, list.name, read.name)
	}
	if c.client.SupportsPrompts() {
		list := &promptListTool{server: c.server, name: ToolName(c.server, "list_prompts"), client: c.client}
		get := &promptGetTool{server: c.server, name: ToolName(c.server, "get_prompt"), client: c.client}
		add = append(add, list, get)
		names = append(names, list.name, get.name)
	}
	return add, names, nil
}

// Names returns the registry names currently owned by this catalog.
func (c *Catalog) Names() []string {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return append([]string(nil), c.names...)
}

// LastError returns the most recent refresh error, cleared by a later success.
func (c *Catalog) LastError() error {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.lastErr
}

// SetErrorHandler installs a callback for asynchronous refresh failures.
func (c *Catalog) SetErrorHandler(handler func(error)) {
	c.stateMu.Lock()
	c.onError = handler
	c.stateMu.Unlock()
}

// Close stops the refresh worker, detaches notifications and removes this
// catalog's registered tools. It is idempotent.
func (c *Catalog) Close() {
	c.closeOnce.Do(func() {
		c.client.SetNotificationHandler(nil)
		c.cancel()
		<-c.done
		c.refreshMu.Lock()
		defer c.refreshMu.Unlock()
		c.stateMu.Lock()
		c.closed = true
		names := append([]string(nil), c.names...)
		c.names = nil
		c.lastErr = nil
		c.stateMu.Unlock()
		if len(names) > 0 {
			_ = c.registry.Replace(names, nil)
		}
	})
}
