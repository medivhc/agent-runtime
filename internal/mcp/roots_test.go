package mcp

import (
	"context"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFileRoot(t *testing.T) {
	if _, err := FileRoot("  ", "ws"); err == nil || !strings.Contains(err.Error(), "root path is required") {
		t.Fatalf("FileRoot blank err = %v", err)
	}
	if _, err := FileRoot("bad\x00path", "ws"); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Fatalf("FileRoot NUL err = %v", err)
	}
	dir := filepath.Join(t.TempDir(), "work space")
	root, err := FileRoot(dir, "  workspace  ")
	if err != nil {
		t.Fatalf("FileRoot: %v", err)
	}
	if root.Name != "workspace" {
		t.Fatalf("root.Name = %q", root.Name)
	}
	if !strings.HasPrefix(root.URI, "file:///") || strings.Contains(root.URI, " ") {
		t.Fatalf("root.URI = %q, want escaped absolute file URI", root.URI)
	}
	parsed, err := url.Parse(root.URI)
	if err != nil {
		t.Fatalf("url.Parse(URI): %v", err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme != "file" || filepath.FromSlash(parsed.Path) != abs {
		t.Fatalf("parsed root = %+v, want path %q", parsed, abs)
	}
}

type rootsHelperResult struct {
	Advertised bool            `json:"advertised"`
	Response   json.RawMessage `json:"response"`
}

func callShowRoots(t *testing.T, c *Client) rootsHelperResult {
	t.Helper()
	res, err := c.CallTool(context.Background(), "show_roots", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallTool show_roots: %v", err)
	}
	if res.IsError {
		t.Fatalf("show_roots result error: %+v", res)
	}
	var got rootsHelperResult
	if err := json.Unmarshal([]byte(res.Text()), &got); err != nil {
		t.Fatalf("decode show_roots %q: %v", res.Text(), err)
	}
	return got
}

func TestRootsCapabilityAnswersRootsList(t *testing.T) {
	cfg := helperConfig(t, "roots", 2*time.Second)
	cfg.Roots = []Root{{URI: "file:///tmp/workspace", Name: "workspace"}}
	c, err := Connect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()

	if !c.SupportsRoots() {
		t.Fatal("SupportsRoots = false, want true")
	}
	roots := c.Roots()
	if len(roots) != 1 || roots[0].URI != "file:///tmp/workspace" || roots[0].Name != "workspace" {
		t.Fatalf("Roots = %+v", roots)
	}
	roots[0].URI = "changed"
	if again := c.Roots(); len(again) != 1 || again[0].URI != "file:///tmp/workspace" {
		t.Fatalf("Roots mutation leaked: %+v", again)
	}

	got := callShowRoots(t, c)
	if !got.Advertised {
		t.Fatal("initialize did not advertise roots capability")
	}
	var list rootsListResult
	if err := json.Unmarshal(got.Response, &list); err != nil {
		t.Fatalf("decode roots/list response %s: %v", got.Response, err)
	}
	if len(list.Roots) != 1 || list.Roots[0].URI != "file:///tmp/workspace" || list.Roots[0].Name != "workspace" {
		t.Fatalf("roots/list response = %+v", list)
	}
}

func TestRootsCapabilityDisabledWithoutRoots(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "roots", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	if c.SupportsRoots() {
		t.Fatal("SupportsRoots = true without configured roots")
	}
	if roots := c.Roots(); len(roots) != 0 {
		t.Fatalf("Roots = %+v, want empty", roots)
	}
	got := callShowRoots(t, c)
	if got.Advertised {
		t.Fatal("initialize advertised roots without configured roots")
	}
	var rpcErr struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(got.Response, &rpcErr); err != nil {
		t.Fatalf("decode method-not-found %s: %v", got.Response, err)
	}
	if rpcErr.Code != -32601 {
		t.Fatalf("roots/list error code = %d, want -32601", rpcErr.Code)
	}
}

func TestServerConfigNormalizesAndValidatesRoots(t *testing.T) {
	cfg := ServerConfig{
		Name: "helper",
		Roots: []Root{
			{URI: "  file:///tmp/a  ", Name: "  a  "},
		},
	}
	norm := cfg.normalized()
	if len(norm.Roots) != 1 || norm.Roots[0].URI != "file:///tmp/a" || norm.Roots[0].Name != "a" {
		t.Fatalf("normalized roots = %+v", norm.Roots)
	}
	norm.Roots[0].URI = "file:///changed"
	if cfg.Roots[0].URI != "  file:///tmp/a  " {
		t.Fatalf("normalized mutated config roots: %+v", cfg.Roots)
	}

	cases := []struct {
		name  string
		roots []Root
		want  string
	}{
		{name: "empty uri", roots: []Root{{Name: "x"}}, want: "uri is required"},
		{name: "no scheme", roots: []Root{{URI: "/tmp/ws"}}, want: "invalid uri"},
		{name: "control", roots: []Root{{URI: "file:///tmp/a\nb"}}, want: "control characters"},
		{name: "duplicate", roots: []Root{{URI: "file:///tmp/a"}, {URI: "file:///tmp/a"}}, want: "duplicate root"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Connect(context.Background(), ServerConfig{
				Name:    "bad",
				Command: "/definitely/not/started",
				Roots:   tc.roots,
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Connect error = %v, want %q", err, tc.want)
			}
		})
	}
}
