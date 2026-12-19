package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadMCPServers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{
		"listen": "127.0.0.1:7419",
		"mcp_servers": {
			"fs": {
				"command": "npx",
				"args": ["-y", "@modelcontextprotocol/server-filesystem", "/tmp/ws"],
				"env": {"MCP_LOG": "debug"},
				"timeout": "5s"
			},
			"git": {"command": "mcp-git"}
		}
	}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	fs, ok := cfg.MCP["fs"]
	if !ok {
		t.Fatal("fs server missing")
	}
	if fs.Command != "npx" || len(fs.Args) != 3 || fs.Args[1] != "@modelcontextprotocol/server-filesystem" {
		t.Fatalf("fs = %+v", fs)
	}
	if fs.Env["MCP_LOG"] != "debug" || fs.Timeout != 5*time.Second {
		t.Fatalf("fs env/timeout = %+v", fs)
	}
	git, ok := cfg.MCP["git"]
	if !ok {
		t.Fatal("git server missing")
	}
	if git.Timeout != 30*time.Second {
		t.Fatalf("default mcp timeout = %v, want 30s", git.Timeout)
	}
}

func TestLoadRejectsBadMCPServers(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		raw  string
	}{
		{"missing command", `{"listen":"127.0.0.1:1","mcp_servers":{"fs":{}}}`},
		{"bad name", `{"listen":"127.0.0.1:1","mcp_servers":{"bad name":{"command":"x"}}}`},
		{"bad timeout", `{"listen":"127.0.0.1:1","mcp_servers":{"fs":{"command":"x","timeout":"nope"}}}`},
		{"zero timeout", `{"listen":"127.0.0.1:1","mcp_servers":{"fs":{"command":"x","timeout":"0s"}}}`},
		{"bad env key", `{"listen":"127.0.0.1:1","mcp_servers":{"fs":{"command":"x","env":{"A=B":"c"}}}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, tc.name+".json")
			if err := os.WriteFile(path, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("Load succeeded, want error")
			}
		})
	}
}
