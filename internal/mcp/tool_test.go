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

func TestRegisterResourcesAndInvoke(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()

	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	names, err := RegisterResources(registry, "helper", c)
	if err != nil {
		t.Fatalf("RegisterResources: %v", err)
	}
	wantNames := []string{"mcp_helper_list_resources", "mcp_helper_read_resource"}
	if len(names) != len(wantNames) {
		t.Fatalf("names = %v, want %v", names, wantNames)
	}
	for i, want := range wantNames {
		if names[i] != want {
			t.Fatalf("names = %v, want %v", names, wantNames)
		}
		if _, ok := registry.Lookup(want); !ok {
			t.Fatalf("%s not registered", want)
		}
	}
	listSpecs := registry.Specs([]string{"mcp_helper_list_resources"})
	if len(listSpecs) != 1 || !strings.Contains(listSpecs[0].Description, "[MCP helper]") {
		t.Fatalf("list spec = %+v", listSpecs)
	}
	readSpecs := registry.Specs([]string{"mcp_helper_read_resource"})
	if len(readSpecs) != 1 || !strings.Contains(string(readSpecs[0].Parameters), `"uri"`) {
		t.Fatalf("read spec = %+v", readSpecs)
	}

	invoke := func(name, args string) tools.Result {
		return registry.Invoke(context.Background(), tools.Call{
			ID:        "call_res",
			SessionID: "ses_1",
			Name:      name,
			Arguments: json.RawMessage(args),
			Workspace: t.TempDir(),
		}, tools.InvokeOptions{Timeout: 2 * time.Second})
	}

	res := invoke("mcp_helper_list_resources", `{}`)
	if res.IsError || res.Meta[tools.MetaOutcome] != tools.OutcomeOK {
		t.Fatalf("list result = %+v", res)
	}
	var listing struct {
		Resources         []Resource         `json:"resources"`
		ResourceTemplates []ResourceTemplate `json:"resourceTemplates"`
	}
	if err := json.Unmarshal([]byte(res.Content), &listing); err != nil {
		t.Fatalf("decode list content %q: %v", res.Content, err)
	}
	if len(listing.Resources) != 2 || listing.Resources[0].URI != "file:///a.txt" || listing.Resources[0].Title != "Alpha" {
		t.Fatalf("listing resources = %+v", listing.Resources)
	}
	if len(listing.ResourceTemplates) != 1 || listing.ResourceTemplates[0].URITemplate != "file:///{path}" {
		t.Fatalf("listing templates = %+v", listing.ResourceTemplates)
	}
	if string(res.Structured) != res.Content {
		t.Fatalf("list structured = %s, content = %s", res.Structured, res.Content)
	}

	res = invoke("mcp_helper_read_resource", `{"uri":"file:///a.txt"}`)
	if res.IsError || res.Content != "hello resource" {
		t.Fatalf("read text result = %+v", res)
	}
	if !strings.Contains(string(res.Structured), `"text":"hello resource"`) {
		t.Fatalf("read text structured = %s", res.Structured)
	}

	res = invoke("mcp_helper_read_resource", `{"uri":"file:///b.bin"}`)
	if res.IsError || !strings.Contains(res.Content, "[binary resource file:///b.bin (application/octet-stream)") || !strings.HasSuffix(res.Content, "AAEC") {
		t.Fatalf("read binary result = %+v", res)
	}
	if !strings.Contains(string(res.Structured), `"blob":"AAEC"`) {
		t.Fatalf("read binary structured = %s", res.Structured)
	}

	res = invoke("mcp_helper_read_resource", `{"uri":"file:///multi"}`)
	if res.IsError || res.Content != "one\ntwo" {
		t.Fatalf("read multi result = %+v", res)
	}

	res = invoke("mcp_helper_read_resource", `{}`)
	if !res.IsError || res.Meta[tools.MetaErrorCode] != "invalid_arguments" {
		t.Fatalf("read invalid args result = %+v", res)
	}

	res = invoke("mcp_helper_read_resource", `{"uri":"file:///missing"}`)
	if !res.IsError || res.Meta[tools.MetaErrorCode] != "tool_error" || !strings.Contains(res.Content, "resource not found") {
		t.Fatalf("read missing result = %+v", res)
	}

	if _, err := RegisterResources(registry, "helper", c); err == nil || !strings.Contains(err.Error(), "duplicate tool name") {
		t.Fatalf("duplicate RegisterResources err = %v", err)
	}

	collide := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if _, err := RegisterTools(collide, "bad", c, []ToolInfo{{Name: "list_resources"}}); err != nil {
		t.Fatalf("RegisterTools collision setup: %v", err)
	}
	if _, err := RegisterResources(collide, "bad", c); err == nil || !strings.Contains(err.Error(), "duplicate tool name") {
		t.Fatalf("colliding RegisterResources err = %v", err)
	}
}

func TestRegisterResourcesSkipsToolsOnlyServer(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "tools_only", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	names, err := RegisterResources(registry, "helper", c)
	if err != nil || len(names) != 0 {
		t.Fatalf("RegisterResources tools_only = %v, %v", names, err)
	}
	if _, ok := registry.Lookup("mcp_helper_list_resources"); ok {
		t.Fatal("resource helper registered for tools-only server")
	}
}

func TestRegisterPromptsAndInvoke(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()

	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	names, err := RegisterPrompts(registry, "helper", c)
	if err != nil {
		t.Fatalf("RegisterPrompts: %v", err)
	}
	wantNames := []string{"mcp_helper_list_prompts", "mcp_helper_get_prompt"}
	if len(names) != len(wantNames) {
		t.Fatalf("names = %v, want %v", names, wantNames)
	}
	for i, want := range wantNames {
		if names[i] != want {
			t.Fatalf("names = %v, want %v", names, wantNames)
		}
		if _, ok := registry.Lookup(want); !ok {
			t.Fatalf("%s not registered", want)
		}
	}
	listSpecs := registry.Specs([]string{"mcp_helper_list_prompts"})
	if len(listSpecs) != 1 || !strings.Contains(listSpecs[0].Description, "[MCP helper]") {
		t.Fatalf("prompt list spec = %+v", listSpecs)
	}
	getSpecs := registry.Specs([]string{"mcp_helper_get_prompt"})
	if len(getSpecs) != 1 || !strings.Contains(string(getSpecs[0].Parameters), `"arguments"`) {
		t.Fatalf("prompt get spec = %+v", getSpecs)
	}

	invoke := func(name, args string) tools.Result {
		return registry.Invoke(context.Background(), tools.Call{
			ID:        "call_prompt",
			SessionID: "ses_1",
			Name:      name,
			Arguments: json.RawMessage(args),
			Workspace: t.TempDir(),
		}, tools.InvokeOptions{Timeout: 2 * time.Second})
	}

	res := invoke("mcp_helper_list_prompts", `{}`)
	if res.IsError || res.Meta[tools.MetaOutcome] != tools.OutcomeOK {
		t.Fatalf("list prompts result = %+v", res)
	}
	var listing struct {
		Prompts []PromptInfo `json:"prompts"`
	}
	if err := json.Unmarshal([]byte(res.Content), &listing); err != nil {
		t.Fatalf("decode prompt list %q: %v", res.Content, err)
	}
	if len(listing.Prompts) != 2 || listing.Prompts[0].Name != "review" || len(listing.Prompts[0].Arguments) != 2 {
		t.Fatalf("prompt listing = %+v", listing.Prompts)
	}
	if string(res.Structured) != res.Content {
		t.Fatalf("list structured = %s, content = %s", res.Structured, res.Content)
	}

	res = invoke("mcp_helper_get_prompt", `{"name":"review","arguments":{"path":"main.go","tone":"brief"}}`)
	want := "user: Please review main.go (brief)\n\nassistant: I will review."
	if res.IsError || res.Content != want {
		t.Fatalf("get review result = %+v, want content %q", res, want)
	}
	var got GetPromptResult
	if err := json.Unmarshal(res.Structured, &got); err != nil {
		t.Fatalf("decode prompt get structured %s: %v", res.Structured, err)
	}
	if got.Description != "Review a file" || len(got.Messages) != 2 || got.Messages[0].Role != "user" {
		t.Fatalf("get review structured = %+v", got)
	}

	res = invoke("mcp_helper_get_prompt", `{"name":"media"}`)
	if res.IsError {
		t.Fatalf("get media result = %+v", res)
	}
	for _, wantPart := range []string{
		"user: look",
		"assistant: [image image/png, base64 length 12]",
		"user: embedded resource",
		"assistant: [binary resource file:///b.bin (application/octet-stream), base64 length 4]\nAAEC",
	} {
		if !strings.Contains(res.Content, wantPart) {
			t.Fatalf("media content missing %q:\n%s", wantPart, res.Content)
		}
	}
	if !strings.Contains(string(res.Structured), `"data":"iVBORw0KGgo="`) {
		t.Fatalf("media structured = %s", res.Structured)
	}

	res = invoke("mcp_helper_get_prompt", `{"name":"empty"}`)
	if res.IsError || res.Content != "" || string(res.Structured) != `{"description":"Nothing here","messages":[]}` {
		t.Fatalf("get empty result = %+v", res)
	}

	res = invoke("mcp_helper_get_prompt", `{}`)
	if !res.IsError || res.Meta[tools.MetaErrorCode] != "invalid_arguments" {
		t.Fatalf("get invalid args result = %+v", res)
	}

	res = invoke("mcp_helper_get_prompt", `{"name":"nope"}`)
	if !res.IsError || res.Meta[tools.MetaErrorCode] != "tool_error" || !strings.Contains(res.Content, "unknown prompt") {
		t.Fatalf("get unknown result = %+v", res)
	}

	if _, err := RegisterPrompts(registry, "helper", c); err == nil || !strings.Contains(err.Error(), "duplicate tool name") {
		t.Fatalf("duplicate RegisterPrompts err = %v", err)
	}

	collide := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if _, err := RegisterTools(collide, "bad", c, []ToolInfo{{Name: "list_prompts"}}); err != nil {
		t.Fatalf("RegisterTools collision setup: %v", err)
	}
	if _, err := RegisterPrompts(collide, "bad", c); err == nil || !strings.Contains(err.Error(), "duplicate tool name") {
		t.Fatalf("colliding RegisterPrompts err = %v", err)
	}
}

func TestRegisterPromptsSkipsToolsOnlyServer(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "tools_only", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	names, err := RegisterPrompts(registry, "helper", c)
	if err != nil || len(names) != 0 {
		t.Fatalf("RegisterPrompts tools_only = %v, %v", names, err)
	}
	if _, ok := registry.Lookup("mcp_helper_list_prompts"); ok {
		t.Fatal("prompt helper registered for tools-only server")
	}
}
