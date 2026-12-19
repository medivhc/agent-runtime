package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/medivhc/agent-runtime/internal/cred"
)

type fakeGrants struct {
	do func(context.Context, *http.Request) (*http.Response, error)
}

func (g *fakeGrants) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if g.do != nil {
		return g.do(ctx, req)
	}
	return nil, cred.ErrScopeDenied
}

func (g *fakeGrants) Env(context.Context, string) (string, error) { return "", cred.ErrScopeDenied }
func (g *fakeGrants) Close() error                                { return nil }

func TestHTTPRequestRegisteredAndValidatesArgs(t *testing.T) {
	r := newTestRegistry(t)
	if err := RegisterHTTPTool(r, HTTPToolOptions{}); err != nil {
		t.Fatalf("RegisterHTTPTool: %v", err)
	}
	specs := r.Specs(nil)
	if len(specs) != 1 || specs[0].Name != "http_request" {
		t.Fatalf("specs = %+v", specs)
	}

	// Missing url and unknown fields are schema errors.
	for _, args := range []string{`{}`, `{"url":"https://example.com","bogus":1}`} {
		res := r.Invoke(context.Background(), Call{Name: "http_request", Arguments: json.RawMessage(args)}, InvokeOptions{})
		if !res.IsError || res.Meta[MetaErrorCode] != "invalid_arguments" {
			t.Fatalf("args %s => %+v", args, res)
		}
	}

	// A credential name without an injected grant is denied before egress.
	tool := NewHTTPRequest(HTTPToolOptions{AllowPrivateIP: true})
	_, err := tool.Call(context.Background(), Call{
		Arguments: json.RawMessage(`{"url":"http://127.0.0.1:1/","credential":"github"}`),
	})
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("credential without grant error = %v, want ErrDenied", err)
	}
}

func TestHTTPRequestUsesGrantsAndSanitizesResponse(t *testing.T) {
	var seenAuth string
	grants := &fakeGrants{do: func(_ context.Context, req *http.Request) (*http.Response, error) {
		seenAuth = req.Header.Get("Authorization")
		req.Header.Set("Authorization", "Bearer injected")
		return &http.Response{
			StatusCode: http.StatusCreated,
			Header: http.Header{
				"Content-Type": {"application/json"},
				"Set-Cookie":   {"sid=secret-cookie"},
				"X-Request-Id": {"req-1"},
			},
			Body: io.NopCloser(strings.NewReader(`{"ok":true}`)),
		}, nil
	}}
	r := newTestRegistry(t)
	if err := RegisterHTTPTool(r, HTTPToolOptions{MaxResponseBytes: 64}); err != nil {
		t.Fatal(err)
	}
	res := r.Invoke(context.Background(), Call{
		Name:        "http_request",
		Arguments:   json.RawMessage(`{"method":"post","url":"https://api.example.com/repos?x=1","body":"hi","headers":{"X-Custom":"1"},"credential":"github"}`),
		Credentials: grants,
	}, InvokeOptions{})
	if res.IsError || res.Meta[MetaOutcome] != OutcomeOK || res.Meta["status_code"] != "201" {
		t.Fatalf("result = %+v", res)
	}
	if seenAuth != "" {
		t.Fatalf("caller should not pre-set Authorization: %q", seenAuth)
	}
	if strings.Contains(res.Content, "secret-cookie") || strings.Contains(res.Content, "set-cookie") {
		t.Fatalf("Set-Cookie leaked into result: %s", res.Content)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(res.Content), &payload); err != nil {
		t.Fatalf("decode result: %v (%s)", err, res.Content)
	}
	if payload["status"].(float64) != 201 || payload["body"] != `{"ok":true}` || payload["truncated"] != false {
		t.Fatalf("payload = %#v", payload)
	}
	headers := payload["headers"].(map[string]any)
	if headers["X-Request-Id"] != "req-1" {
		t.Fatalf("headers = %#v", headers)
	}
}

func TestHTTPRequestCredentialDeniedAndTruncation(t *testing.T) {
	r := newTestRegistry(t)
	if err := RegisterHTTPTool(r, HTTPToolOptions{MaxResponseBytes: 5}); err != nil {
		t.Fatal(err)
	}
	denied := r.Invoke(context.Background(), Call{
		Name:        "http_request",
		Arguments:   json.RawMessage(`{"url":"https://api.example.com/x","credential":"github"}`),
		Credentials: &fakeGrants{do: func(context.Context, *http.Request) (*http.Response, error) { return nil, cred.ErrScopeDenied }},
	}, InvokeOptions{})
	if !denied.IsError || denied.Meta[MetaOutcome] != OutcomeDenied {
		t.Fatalf("denied result = %+v", denied)
	}

	big := r.Invoke(context.Background(), Call{
		Name:      "http_request",
		Arguments: json.RawMessage(`{"url":"https://api.example.com/x"}`),
		Credentials: &fakeGrants{do: func(context.Context, *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("abcdefghij"))}, nil
		}},
	}, InvokeOptions{})
	if big.IsError {
		t.Fatalf("big result = %+v", big)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(big.Content), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["body"] != "abcde" || payload["truncated"] != true {
		t.Fatalf("payload = %#v", payload)
	}
}

func TestHTTPRequestRejectsPrivateTargetWithoutCredential(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("private server should not be contacted")
	}))
	defer server.Close()

	r := newTestRegistry(t)
	if err := RegisterHTTPTool(r, HTTPToolOptions{}); err != nil {
		t.Fatal(err)
	}
	res := r.Invoke(context.Background(), Call{
		Name:      "http_request",
		Arguments: json.RawMessage(`{"url":"` + server.URL + `/x"}`),
	}, InvokeOptions{})
	if !res.IsError || res.Meta[MetaOutcome] != OutcomeDenied {
		t.Fatalf("private target result = %+v", res)
	}
}
