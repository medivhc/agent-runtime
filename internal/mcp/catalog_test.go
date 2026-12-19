package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/tools"
)

type catalogKeepTool struct{}

func (catalogKeepTool) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        "keep",
		Description: "unmanaged tool",
		Parameters:  json.RawMessage(`{"type":"object"}`),
	}
}

func (catalogKeepTool) Call(context.Context, tools.Call) (tools.Result, error) {
	return tools.Result{Content: "keep"}, nil
}

func waitCatalog(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func toStrings(names []string) string {
	return strings.Join(names, ",")
}

func TestCatalogRefreshFromListChanged(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "catalog_refresh", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()

	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := registry.Register(catalogKeepTool{}); err != nil {
		t.Fatalf("Register keep: %v", err)
	}
	cat, err := RegisterServer(context.Background(), registry, "helper", c)
	if err != nil {
		t.Fatalf("RegisterServer: %v", err)
	}

	initial := cat.Names()
	for _, want := range []string{
		"mcp_helper_alpha",
		"mcp_helper_list_resources",
		"mcp_helper_read_resource",
		"mcp_helper_list_prompts",
		"mcp_helper_get_prompt",
	} {
		if _, ok := registry.Lookup(want); !ok {
			t.Fatalf("initial catalog missing %s; names=%s", want, toStrings(initial))
		}
	}
	if _, ok := registry.Lookup("mcp_helper_beta"); ok {
		t.Fatal("initial catalog unexpectedly has beta")
	}
	if cat.LastError() != nil {
		t.Fatalf("initial LastError = %v", cat.LastError())
	}

	errs := make(chan error, 4)
	cat.SetErrorHandler(func(err error) { errs <- err })

	// The server sends list_changed when alpha is called. The first refresh
	// attempt fails and must keep the initial catalog intact.
	res := registry.Invoke(context.Background(), tools.Call{
		ID:        "call_alpha",
		SessionID: "ses_1",
		Name:      "mcp_helper_alpha",
		Arguments: json.RawMessage(`{}`),
		Workspace: t.TempDir(),
	}, tools.InvokeOptions{Timeout: 2 * time.Second})
	if res.IsError || res.Content != "alpha ok" {
		t.Fatalf("alpha result = %+v", res)
	}
	waitCatalog(t, 2*time.Second, "first refresh failure", func() bool {
		return cat.LastError() != nil
	})
	if !strings.Contains(cat.LastError().Error(), "refresh failed") {
		t.Fatalf("LastError = %v, want refresh failed", cat.LastError())
	}
	select {
	case err := <-errs:
		if !strings.Contains(err.Error(), "refresh failed") {
			t.Fatalf("error handler = %v, want refresh failed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("error handler was not called")
	}
	if _, ok := registry.Lookup("mcp_helper_alpha"); !ok {
		t.Fatalf("alpha removed after failed refresh; names=%s", toStrings(cat.Names()))
	}
	if _, ok := registry.Lookup("mcp_helper_beta"); ok {
		t.Fatal("beta registered after failed refresh")
	}

	// Calling alpha again triggers a successful refresh that swaps alpha for beta
	// while preserving resource/prompt helpers and the unmanaged tool.
	res = registry.Invoke(context.Background(), tools.Call{
		ID:        "call_alpha_2",
		SessionID: "ses_1",
		Name:      "mcp_helper_alpha",
		Arguments: json.RawMessage(`{}`),
		Workspace: t.TempDir(),
	}, tools.InvokeOptions{Timeout: 2 * time.Second})
	if res.IsError || res.Content != "alpha ok" {
		t.Fatalf("second alpha result = %+v", res)
	}
	waitCatalog(t, 2*time.Second, "successful refresh", func() bool {
		_, hasBeta := registry.Lookup("mcp_helper_beta")
		return hasBeta && cat.LastError() == nil
	})
	if _, ok := registry.Lookup("mcp_helper_alpha"); ok {
		t.Fatalf("alpha still registered after refresh; names=%s", toStrings(cat.Names()))
	}
	for _, want := range []string{
		"mcp_helper_beta",
		"mcp_helper_list_resources",
		"mcp_helper_read_resource",
		"mcp_helper_list_prompts",
		"mcp_helper_get_prompt",
	} {
		if _, ok := registry.Lookup(want); !ok {
			t.Fatalf("refreshed catalog missing %s; names=%s", want, toStrings(cat.Names()))
		}
	}
	if names := toStrings(cat.Names()); strings.Contains(names, "alpha") {
		t.Fatalf("catalog Names still include alpha: %s", names)
	}
	specs := registry.Specs([]string{"mcp_helper_beta"})
	if len(specs) != 1 || !strings.Contains(specs[0].Description, "Refreshed beta") {
		t.Fatalf("beta spec = %+v", specs)
	}
	res = registry.Invoke(context.Background(), tools.Call{
		ID:        "call_beta",
		SessionID: "ses_1",
		Name:      "mcp_helper_beta",
		Arguments: json.RawMessage(`{}`),
		Workspace: t.TempDir(),
	}, tools.InvokeOptions{Timeout: 2 * time.Second})
	if res.IsError || res.Content != "beta ok" {
		t.Fatalf("beta result = %+v", res)
	}
	// Allow the list_changed emitted by the beta call to settle as a no-op swap.
	waitCatalog(t, 2*time.Second, "beta notification refresh", func() bool {
		return cat.LastError() == nil
	})

	cat.Close()
	cat.Close()
	for _, name := range []string{
		"mcp_helper_beta",
		"mcp_helper_list_resources",
		"mcp_helper_read_resource",
		"mcp_helper_list_prompts",
		"mcp_helper_get_prompt",
	} {
		if _, ok := registry.Lookup(name); ok {
			t.Fatalf("%s still registered after Close", name)
		}
	}
	if _, ok := registry.Lookup("keep"); !ok {
		t.Fatal("Close removed unmanaged tool")
	}
	if names := cat.Names(); len(names) != 0 {
		t.Fatalf("Names after Close = %v", names)
	}
	if err := cat.Refresh(context.Background()); !errors.Is(err, errCatalogClosed) {
		t.Fatalf("Refresh after Close error = %v, want errCatalogClosed", err)
	}
}

func TestRegisterServerInitialFailureLeavesRegistryUnchanged(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "catalog_refresh", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()

	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := registry.Register(existingTool{name: "mcp_helper_alpha"}); err != nil {
		t.Fatalf("Register existing: %v", err)
	}
	cat, err := RegisterServer(context.Background(), registry, "helper", c)
	if err == nil || cat != nil {
		t.Fatalf("RegisterServer collision = %v, %v; want failure", cat, err)
	}
	if !strings.Contains(err.Error(), "duplicate tool name") {
		t.Fatalf("RegisterServer error = %v", err)
	}
	specs := registry.Specs([]string{"mcp_helper_alpha"})
	if len(specs) != 1 || specs[0].Description != "existing" {
		t.Fatalf("existing tool changed: %+v", specs)
	}
	if len(registry.Specs(nil)) != 1 {
		t.Fatalf("registry has leaked tools: %+v", registry.Specs(nil))
	}
}

func TestRegisterServerValidatesArguments(t *testing.T) {
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	c, err := Connect(context.Background(), helperConfig(t, "catalog_refresh", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	if _, err := RegisterServer(context.Background(), nil, "helper", c); err == nil {
		t.Fatal("RegisterServer nil registry succeeded")
	}
	if _, err := RegisterServer(context.Background(), registry, "helper", nil); err == nil {
		t.Fatal("RegisterServer nil client succeeded")
	}
	if _, err := RegisterServer(context.Background(), registry, "  ", c); err == nil {
		t.Fatal("RegisterServer blank server succeeded")
	}
}

// existingTool is an unmanaged registry entry used for collision checks.
type existingTool struct{ name string }

func (e existingTool) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        e.name,
		Description: "existing",
		Parameters:  json.RawMessage(`{"type":"object"}`),
	}
}

func (e existingTool) Call(context.Context, tools.Call) (tools.Result, error) {
	return tools.Result{Content: "existing"}, nil
}
