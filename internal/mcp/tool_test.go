package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/medivhc/agent-runtime/internal/tools"
)

func TestToolName(t *testing.T) {
	if got := ToolName("fs", "read_file"); got != "mcp_fs_read_file" {
		t.Fatalf("ToolName = %q", got)
	}
	got := ToolName("my server", "tool.name")
	if !strings.HasPrefix(got, "mcp_my_server_tool_name_") {
		t.Fatalf("sanitized ToolName = %q", got)
	}
	if len(got) > maxToolNameLen {
		t.Fatalf("ToolName length = %d, want <= %d", len(got), maxToolNameLen)
	}
	other := ToolName("my-server", "tool_name")
	if got == other {
		t.Fatalf("distinct remote names collapsed to %q", got)
	}
	longA := ToolName("server", strings.Repeat("a", 100))
	longB := ToolName("server", strings.Repeat("a", 99)+"b")
	if len(longA) > maxToolNameLen || len(longB) > maxToolNameLen {
		t.Fatalf("long names not bounded: %d, %d", len(longA), len(longB))
	}
	if longA == longB {
		t.Fatalf("long names collapsed to %q", longA)
	}
}

func TestRegisterToolsAndInvoke(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	infos, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	names, err := RegisterTools(registry, "helper", c, infos)
	if err != nil {
		t.Fatalf("RegisterTools: %v", err)
	}
	if len(names) != len(infos) {
		t.Fatalf("registered %d names, want %d", len(names), len(infos))
	}
	if _, ok := registry.Lookup("mcp_helper_echo"); !ok {
		t.Fatalf("mcp_helper_echo not registered; names=%v", names)
	}
	if _, ok := registry.Lookup("mcp_helper_structured"); !ok {
		t.Fatalf("mcp_helper_structured not registered")
	}

	echoSpecs := registry.Specs([]string{"mcp_helper_echo"})
	if len(echoSpecs) != 1 || !strings.Contains(echoSpecs[0].Description, "[MCP helper]") {
		t.Fatalf("echo spec = %+v", echoSpecs)
	}
	structSpecs := registry.Specs([]string{"mcp_helper_structured"})
	if len(structSpecs) != 1 || string(structSpecs[0].Parameters) != `{"type":"object"}` {
		t.Fatalf("structured spec = %+v", structSpecs)
	}

	invoke := func(name, args string) tools.Result {
		return registry.Invoke(context.Background(), tools.Call{
			ID:        "call_1",
			SessionID: "ses_1",
			Name:      name,
			Arguments: json.RawMessage(args),
			Workspace: t.TempDir(),
		}, tools.InvokeOptions{Timeout: 2 * time.Second})
	}

	res := invoke("mcp_helper_echo", `{"message":"hello"}`)
	if res.IsError || res.Content != `echo:{"message":"hello"}` {
		t.Fatalf("echo result = %+v", res)
	}
	if res.Meta[tools.MetaOutcome] != tools.OutcomeOK {
		t.Fatalf("echo meta = %+v", res.Meta)
	}

	res = invoke("mcp_helper_echo", `{}`)
	if !res.IsError || res.Meta[tools.MetaErrorCode] != "invalid_arguments" {
		t.Fatalf("schema violation result = %+v", res)
	}

	res = invoke("mcp_helper_fail", `{}`)
	if !res.IsError || res.Meta[tools.MetaOutcome] != tools.OutcomeError || res.Meta[tools.MetaErrorCode] != "mcp_tool_error" {
		t.Fatalf("remote error result = %+v", res)
	}
	if res.Content != "boom" {
		t.Fatalf("remote error content = %q", res.Content)
	}

	res = invoke("mcp_helper_structured", `{}`)
	if res.IsError || res.Content != `{"answer":42}` || string(res.Structured) != `{"answer":42}` {
		t.Fatalf("structured result = %+v", res)
	}

	// Registering the same server tools twice must fail on duplicate names.
	registry2 := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if _, err := RegisterTools(registry2, "helper", c, infos); err != nil {
		t.Fatalf("first RegisterTools: %v", err)
	}
	if _, err := RegisterTools(registry2, "helper", c, infos); err == nil {
		t.Fatal("duplicate RegisterTools succeeded")
	}
}

func TestRegisterToolsRejectsInvalidSchema(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	_, err = RegisterTools(registry, "bad", c, []ToolInfo{{
		Name:        "broken",
		InputSchema: json.RawMessage(`{not-json`),
	}})
	if err == nil || !strings.Contains(err.Error(), "invalid inputSchema") {
		t.Fatalf("RegisterTools invalid schema err = %v", err)
	}
}
