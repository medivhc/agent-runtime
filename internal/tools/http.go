package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/domain"
)

const (
	defaultHTTPResponseBytes = 1 << 20
	maxHTTPResponseBytes     = 4 << 20
)

// HTTPToolOptions configures the built-in http_request tool.
type HTTPToolOptions struct {
	MaxResponseBytes int64
	AllowPrivateIP   bool
	Client           *http.Client
}

func (o HTTPToolOptions) normalized() HTTPToolOptions {
	if o.MaxResponseBytes <= 0 {
		o.MaxResponseBytes = defaultHTTPResponseBytes
	}
	if o.MaxResponseBytes > maxHTTPResponseBytes {
		o.MaxResponseBytes = maxHTTPResponseBytes
	}
	return o
}

// RegisterHTTPTool registers http_request.
func RegisterHTTPTool(r *Registry, opts HTTPToolOptions) error {
	return r.Register(NewHTTPRequest(opts))
}

const httpRequestSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "properties": {
    "method": {"type": "string", "default": "GET", "description": "HTTP method: GET, POST, PUT, PATCH, DELETE, HEAD"},
    "url": {"type": "string", "minLength": 1, "description": "Absolute http(s) URL"},
    "headers": {"type": "object", "additionalProperties": {"type": "string"}},
    "body": {"type": "string"},
    "credential": {"type": "string", "description": "Optional configured credential id injected by the runtime"}
  },
  "required": ["url"],
  "additionalProperties": false
}`

// HTTPRequest performs bounded outbound HTTP requests. When a credential is
// declared, the runtime supplies cred.Grants and the model never sees the
// secret; the grant enforces host/method/path scope and injects the header.
type HTTPRequest struct {
	opts   HTTPToolOptions
	client *http.Client
}

// NewHTTPRequest builds the http_request tool.
func NewHTTPRequest(opts HTTPToolOptions) *HTTPRequest {
	opts = opts.normalized()
	client := opts.Client
	if client == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
		client = &http.Client{Transport: tr}
	} else {
		clone := *client
		client = &clone
	}
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &HTTPRequest{opts: opts, client: client}
}

// Spec implements Tool.
func (t *HTTPRequest) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        "http_request",
		Description: "Perform a scoped HTTP request. Optional credentials are injected by the runtime.",
		Parameters:  json.RawMessage(httpRequestSchema),
	}
}

type httpRequestArgs struct {
	Method     string            `json:"method"`
	URL        string            `json:"url"`
	Headers    map[string]string `json:"headers"`
	Body       string            `json:"body"`
	Credential string            `json:"credential"`
}

// RequiredCredentials implements Credentialed.
func (t *HTTPRequest) RequiredCredentials(call Call) ([]string, error) {
	var args httpRequestArgs
	if err := decodeArguments(call.Arguments, &args); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.Credential)
	if id == "" {
		return nil, nil
	}
	return []string{id}, nil
}

// Call implements Tool.
func (t *HTTPRequest) Call(ctx context.Context, call Call) (Result, error) {
	var args httpRequestArgs
	if err := decodeArguments(call.Arguments, &args); err != nil {
		return Result{}, err
	}
	method := strings.ToUpper(strings.TrimSpace(args.Method))
	if method == "" {
		method = http.MethodGet
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead:
	default:
		return Result{}, fmt.Errorf("http_request: unsupported method %q", args.Method)
	}
	u, err := url.Parse(strings.TrimSpace(args.URL))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return Result{}, errors.New("http_request: url must be an absolute http(s) URL without userinfo")
	}

	var bodyReader io.Reader
	if args.Body != "" {
		bodyReader = strings.NewReader(args.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bodyReader)
	if err != nil {
		return Result{}, fmt.Errorf("http_request: build request: %w", err)
	}
	for name, value := range args.Headers {
		if !validHeaderName(name) || strings.ContainsAny(value, "\r\n") {
			return Result{}, fmt.Errorf("http_request: invalid header %q", name)
		}
		switch strings.ToLower(name) {
		case "host", "content-length", "transfer-encoding", "connection",
			"proxy-connection", "upgrade", "te", "trailer":
			return Result{}, fmt.Errorf("http_request: header %q is managed by the runtime", name)
		}
		req.Header.Set(name, value)
	}

	if strings.TrimSpace(args.Credential) != "" && call.Credentials == nil {
		return Result{}, &DeniedError{Reason: "credential requested without a runtime grant"}
	}

	var resp *http.Response
	if call.Credentials != nil {
		resp, err = call.Credentials.Do(ctx, req)
		if err != nil {
			if errors.Is(err, cred.ErrScopeDenied) || errors.Is(err, cred.ErrCredentialNotFound) ||
				errors.Is(err, cred.ErrCredentialInvalid) || errors.Is(err, cred.ErrLeaseExpired) {
				return Result{}, &DeniedError{Reason: "credential scope denied"}
			}
			return Result{}, fmt.Errorf("http_request: credential egress failed: %w", err)
		}
	} else {
		if !t.opts.AllowPrivateIP {
			if err := rejectPrivateTarget(ctx, u.Hostname()); err != nil {
				return Result{}, &DeniedError{Reason: err.Error()}
			}
		}
		resp, err = t.client.Do(req)
		if err != nil {
			return Result{}, fmt.Errorf("http_request: request failed: %w", err)
		}
	}
	defer resp.Body.Close()

	limit := t.opts.MaxResponseBytes
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return Result{}, fmt.Errorf("http_request: read response: %w", err)
	}
	truncated := false
	if int64(len(raw)) > limit {
		raw = raw[:limit]
		truncated = true
	}
	body := string(raw)
	if !utf8.ValidString(body) {
		body = strings.ToValidUTF8(body, "\uFFFD")
	}
	headers := make(map[string]string, len(resp.Header))
	for name, values := range resp.Header {
		switch strings.ToLower(name) {
		case "set-cookie", "set-cookie2":
			continue
		}
		headers[name] = strings.Join(values, ", ")
	}
	payload := map[string]any{
		"status":    resp.StatusCode,
		"headers":   headers,
		"body":      body,
		"truncated": truncated,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return Result{}, fmt.Errorf("http_request: encode result: %w", err)
	}
	return Result{
		Content: string(encoded),
		Meta:    map[string]string{"status_code": strconv.Itoa(resp.StatusCode)},
	}, nil
}

func validHeaderName(name string) bool {
	if name == "" || strings.ContainsAny(name, " \t\r\n:") {
		return false
	}
	for _, r := range name {
		if r <= 0x20 || r >= 0x7f {
			return false
		}
	}
	return true
}

func rejectPrivateTarget(ctx context.Context, host string) error {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return errors.New("target host is empty")
	}
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return fmt.Errorf("resolve target host: %w", err)
		}
		for _, a := range addrs {
			ips = append(ips, a.IP)
		}
	}
	for _, ip := range ips {
		if ip == nil {
			continue
		}
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
			return errors.New("target host is in a private or loopback range")
		}
	}
	return nil
}

var _ Credentialed = (*HTTPRequest)(nil)
