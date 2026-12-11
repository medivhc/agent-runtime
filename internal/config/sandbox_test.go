package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeSandboxConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSandboxConfigFromFile(t *testing.T) {
	path := writeSandboxConfig(t, `{
		"listen": "127.0.0.1:7419",
		"sandbox": {
			"enabled": true,
			"max_timeout": "30s",
			"memory_bytes": 104857600,
			"cpu_seconds": 10,
			"max_processes": 8,
			"max_open_files": 33,
			"max_output_bytes": 65536,
			"max_file_bytes": 1048576,
			"landlock": "off",
			"command_allowlist": ["ls", "/bin/cat"],
			"env_allowlist": ["PATH", "LANG"]
		}
	}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	sb := cfg.Sandbox
	if !sb.Enabled || sb.MaxTimeout != 30*time.Second || sb.MemoryBytes != 104857600 {
		t.Fatalf("sandbox = %+v", sb)
	}
	if sb.CPUSeconds != 10 || sb.MaxProcesses != 8 || sb.MaxOutputBytes != 65536 || sb.MaxFileBytes != 1048576 {
		t.Fatalf("sandbox limits = %+v", sb)
	}
	if sb.MaxOpenFiles != 33 {
		t.Fatalf("max open files = %d, want 33", sb.MaxOpenFiles)
	}
	if sb.Landlock != "off" {
		t.Fatalf("landlock = %q", sb.Landlock)
	}
	if len(sb.CommandAllowlist) != 2 || sb.CommandAllowlist[0] != "ls" || sb.CommandAllowlist[1] != "/bin/cat" {
		t.Fatalf("allowlist = %+v", sb.CommandAllowlist)
	}
	if len(sb.EnvAllowlist) != 2 || sb.EnvAllowlist[1] != "LANG" {
		t.Fatalf("env allowlist = %+v", sb.EnvAllowlist)
	}
}

func TestSandboxConfigFromEnv(t *testing.T) {
	t.Setenv("AGENT_RUNTIME_SANDBOX_ENABLED", "false")
	t.Setenv("AGENT_RUNTIME_SANDBOX_MAX_TIMEOUT", "12s")
	t.Setenv("AGENT_RUNTIME_SANDBOX_MEMORY_BYTES", "2048")
	t.Setenv("AGENT_RUNTIME_SANDBOX_CPU_SECONDS", "3")
	t.Setenv("AGENT_RUNTIME_SANDBOX_MAX_PROCESSES", "4")
	t.Setenv("AGENT_RUNTIME_SANDBOX_MAX_OPEN_FILES", "33")
	t.Setenv("AGENT_RUNTIME_SANDBOX_MAX_OUTPUT_BYTES", "512")
	t.Setenv("AGENT_RUNTIME_SANDBOX_MAX_FILE_BYTES", "1024")
	t.Setenv("AGENT_RUNTIME_SANDBOX_LANDLOCK", "require")
	t.Setenv("AGENT_RUNTIME_SANDBOX_COMMAND_ALLOWLIST", "ls, cat")
	t.Setenv("AGENT_RUNTIME_SANDBOX_ENV_ALLOWLIST", "PATH,LANG")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	sb := cfg.Sandbox
	if sb.Enabled {
		t.Fatal("enabled should be false")
	}
	if sb.MaxTimeout != 12*time.Second || sb.MemoryBytes != 2048 || sb.CPUSeconds != 3 {
		t.Fatalf("sandbox = %+v", sb)
	}
	if sb.MaxProcesses != 4 || sb.MaxOutputBytes != 512 || sb.MaxFileBytes != 1024 {
		t.Fatalf("sandbox limits = %+v", sb)
	}
	if sb.MaxOpenFiles != 33 {
		t.Fatalf("max open files = %d, want 33", sb.MaxOpenFiles)
	}
	if sb.Landlock != "require" {
		t.Fatalf("landlock = %q", sb.Landlock)
	}
	if len(sb.CommandAllowlist) != 2 || sb.CommandAllowlist[1] != "cat" {
		t.Fatalf("allowlist = %+v", sb.CommandAllowlist)
	}
	if len(sb.EnvAllowlist) != 2 || sb.EnvAllowlist[0] != "PATH" {
		t.Fatalf("env allowlist = %+v", sb.EnvAllowlist)
	}
}

func TestSandboxConfigRejectsBadValues(t *testing.T) {
	t.Setenv("AGENT_RUNTIME_SANDBOX_MAX_TIMEOUT", "nope")
	if _, err := Load(""); err == nil {
		t.Fatal("invalid duration should fail")
	}

	cases := []string{
		`{"listen":"127.0.0.1:7419","sandbox":{"max_timeout":"0s"}}`,
		`{"listen":"127.0.0.1:7419","sandbox":{"max_output_bytes":0}}`,
		`{"listen":"127.0.0.1:7419","sandbox":{"max_open_files":0}}`,
		`{"listen":"127.0.0.1:7419","sandbox":{"max_file_bytes":-1}}`,
		`{"listen":"127.0.0.1:7419","sandbox":{"command_allowlist":[""]}}`,
		`{"listen":"127.0.0.1:7419","sandbox":{"command_allowlist":["bad\x00cmd"]}}`,
		`{"listen":"127.0.0.1:7419","sandbox":{"landlock":"maybe"}}`,
	}
	for _, body := range cases {
		path := writeSandboxConfig(t, body)
		if _, err := Load(path); err == nil {
			t.Fatalf("config %s should fail", body)
		}
	}
}
