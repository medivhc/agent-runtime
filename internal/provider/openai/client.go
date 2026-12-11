// Package openai implements the OpenAI-compatible Chat Completions provider.
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

const (
	defaultMaxRetries  = 4
	defaultHTTPTimeout = 120 * time.Second
	maxErrorBody       = 1 << 20
	maxResponseBody    = 64 << 20
	backoffBase        = 500 * time.Millisecond
	maxBackoff         = 8 * time.Second
)

// Config configures the OpenAI-compatible client.
type Config struct {
	BaseURL    string
	APIKey     string // resolved by config/cred at startup; never persisted
	HTTPClient *http.Client
	// Timeout bounds a whole request (including streamed body). Zero selects
	// the production default.
	Timeout time.Duration
	// MaxRetries is the number of retries after the first attempt. Zero
	// selects the production default unless DisableRetries is set.
	MaxRetries int
	// DisableRetries makes MaxRetries=0 mean "do not retry".
	DisableRetries bool
	// BackoffBase/BackoffMax configure exponential backoff. Zero values
	// select the production defaults.
	BackoffBase time.Duration
	BackoffMax  time.Duration
}

// Client is the OpenAI-compatible provider adapter.
type Client struct {
	cfg        Config
	httpClient *http.Client
	baseURL    string
	maxRetries int
	backoffMin time.Duration
	backoffMax time.Duration

	// Test seams. Production values sleep, add jitter and read the wall clock.
	sleep  func(context.Context, time.Duration) error
	jitter func(time.Duration) time.Duration
	now    func() time.Time
}

// New builds the client.
func New(cfg Config) (*Client, error) {
	base, err := normalizeBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	if cfg.MaxRetries < 0 {
		return nil, fmt.Errorf("openai: MaxRetries must be >= 0")
	}
	if cfg.Timeout < 0 {
		return nil, fmt.Errorf("openai: Timeout must be >= 0")
	}
	if cfg.BackoffBase < 0 || cfg.BackoffMax < 0 {
		return nil, fmt.Errorf("openai: backoff durations must be >= 0")
	}
	retries := cfg.MaxRetries
	if cfg.DisableRetries {
		retries = 0
	} else if retries == 0 {
		retries = defaultMaxRetries
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = defaultHTTPTimeout
	}
	backoffMin := cfg.BackoffBase
	if backoffMin == 0 {
		backoffMin = backoffBase
	}
	backoffMax := cfg.BackoffMax
	if backoffMax == 0 {
		backoffMax = maxBackoff
	}
	if backoffMax < backoffMin {
		return nil, fmt.Errorf("openai: BackoffMax must be >= BackoffBase")
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: timeout}
	}
	return &Client{
		cfg:        cfg,
		httpClient: hc,
		baseURL:    base,
		maxRetries: retries,
		backoffMin: backoffMin,
		backoffMax: backoffMax,
		sleep:      sleepContext,
		jitter:     defaultJitter,
		now:        time.Now,
	}, nil
}

func normalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("openai: BaseURL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("openai: invalid BaseURL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("openai: BaseURL scheme must be http or https, got %q", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("openai: BaseURL must include a host")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func (c *Client) endpoint() string {
	if strings.HasSuffix(c.baseURL, "/chat/completions") {
		return c.baseURL
	}
	return c.baseURL + "/chat/completions"
}

// Name returns the adapter name.
func (c *Client) Name() string { return "openai" }

// Capabilities returns the adapter capabilities.
func (c *Client) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Streaming:         true,
		ToolCalls:         true,
		ParallelToolCalls: true,
		StrictJSONSchema:  false,
		UsageInStream:     false,
	}
}

// Chat performs a non-streaming completion.
func (c *Client) Chat(ctx context.Context, req provider.ChatRequest) (resp provider.ChatResponse, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, span := tracing.Start(ctx, "provider.chat")
	start := time.Now()
	tracing.Event(ctx, tracing.LevelInfo, "provider.request",
		tracing.Str("provider", "openai"),
		tracing.Str("model", req.Model),
		tracing.Bool("stream", false),
		tracing.Int("messages", int64(len(req.Messages))),
	)
	defer func() {
		if err != nil {
			tracing.Event(ctx, tracing.LevelError, "provider.error",
				tracing.Str("provider", "openai"),
				tracing.Str("model", req.Model),
				tracing.Str("kind", providerKind(err)),
				tracing.Dur("dur", time.Since(start)),
				tracing.Err(err),
			)
		} else {
			tracing.Event(ctx, tracing.LevelInfo, "provider.response",
				tracing.Str("provider", "openai"),
				tracing.Str("model", req.Model),
				tracing.Str("finish", string(resp.FinishReason)),
				tracing.Str("request", resp.ProviderRequestID),
				tracing.Int("in_tokens", int64(resp.Usage.PromptTokens)),
				tracing.Int("out_tokens", int64(resp.Usage.CompletionTokens)),
				tracing.Dur("dur", time.Since(start)),
			)
		}
		tracing.End(ctx, span)
	}()
	wire, err := buildRequest(req, false, c.Capabilities().StrictJSONSchema)
	if err != nil {
		return provider.ChatResponse{}, err
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return provider.ChatResponse{}, fmt.Errorf("openai: encode request: %w", err)
	}

	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return provider.ChatResponse{}, err
		}
		resp, err := c.doChat(ctx, body)
		if err == nil {
			if !resp.Usage.Estimated && resp.Usage == (domain.Usage{}) {
				resp.Usage = estimateUsage(req.Messages, resp.Message.Content, resp.ToolCalls)
			}
			return resp, nil
		}
		if ctx.Err() != nil {
			return provider.ChatResponse{}, ctx.Err()
		}
		if attempt >= c.maxRetries || !retryable(err) {
			return provider.ChatResponse{}, err
		}
		delay := c.retryDelay(attempt, retryAfter(err))
		tracing.Event(ctx, tracing.LevelWarn, "provider.retry",
			tracing.Str("kind", providerKind(err)),
			tracing.Int("attempt", int64(attempt+1)),
			tracing.Dur("delay", delay),
		)
		if err := c.sleep(ctx, delay); err != nil {
			return provider.ChatResponse{}, err
		}
	}
}

func (c *Client) doChat(ctx context.Context, body []byte) (provider.ChatResponse, error) {
	httpReq, err := c.newRequest(ctx, body, false)
	if err != nil {
		return provider.ChatResponse{}, err
	}
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return provider.ChatResponse{}, c.transportError(ctx, err)
	}
	defer resp.Body.Close()

	requestID := requestIDFromHeader(resp.Header)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return provider.ChatResponse{}, c.statusError(resp.StatusCode, requestID, resp.Header.Get("Retry-After"), raw)
	}

	var wire chatResponseWire
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBody))
	if err := dec.Decode(&wire); err != nil {
		return provider.ChatResponse{}, &provider.Error{
			Kind:       provider.ErrServer,
			StatusCode: resp.StatusCode,
			RequestID:  requestID,
			Message:    "openai: invalid response body",
			Err:        err,
		}
	}
	out := responseFromWire(wire)
	if out.ProviderRequestID == "" {
		out.ProviderRequestID = requestID
	}
	return out, nil
}

func (c *Client) newRequest(ctx context.Context, body []byte, stream bool) (*http.Request, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(), bytes.NewReader(body))
	if err != nil {
		return nil, &provider.Error{Kind: provider.ErrBadRequest, Message: "openai: build request", Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	if stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	}
	if c.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	return httpReq, nil
}

func requestIDFromHeader(h http.Header) string {
	for _, name := range []string{"x-request-id", "openai-request-id", "request-id"} {
		if v := h.Get(name); v != "" {
			return v
		}
	}
	return ""
}

func (c *Client) transportError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var nerr interface{ Timeout() bool }
	kind := provider.ErrUnavailable
	msg := "openai: request failed"
	if errors.As(err, &nerr) && nerr.Timeout() {
		kind = provider.ErrTimeout
		msg = "openai: request timed out"
	}
	return &provider.Error{Kind: kind, Message: msg, Err: err}
}

var secretPattern = regexp.MustCompile(`sk-[A-Za-z0-9_-]{6,}`)

func (c *Client) redact(s string) string {
	if c.cfg.APIKey != "" {
		s = strings.ReplaceAll(s, c.cfg.APIKey, "[redacted]")
	}
	s = secretPattern.ReplaceAllString(s, "[redacted]")
	return truncateUTF8(s, 1024)
}

type errorEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	} `json:"error"`
	Message string `json:"message"`
}

func (c *Client) statusError(status int, requestID, retryAfterHeader string, raw []byte) error {
	message := ""
	var env errorEnvelope
	if err := json.Unmarshal(raw, &env); err == nil {
		message = env.Error.Message
		if message == "" {
			message = env.Message
		}
	}
	if message == "" {
		trimmed := strings.TrimSpace(string(raw))
		if trimmed != "" {
			message = truncateUTF8(trimmed, 512)
		} else {
			message = http.StatusText(status)
		}
	}
	message = c.redact(message)

	kind := classifyStatus(status, message)
	return &provider.Error{
		Kind:       kind,
		StatusCode: status,
		RetryAfter: c.parseRetryAfter(retryAfterHeader),
		RequestID:  requestID,
		Message:    message,
	}
}

func classifyStatus(status int, message string) provider.ErrorKind {
	lower := strings.ToLower(message)
	contextRelated := strings.Contains(lower, "context_length") ||
		strings.Contains(lower, "context window") ||
		strings.Contains(lower, "maximum context length") ||
		strings.Contains(lower, "too many tokens") ||
		strings.Contains(lower, "reduce the length")

	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return provider.ErrAuth
	case status == http.StatusTooManyRequests:
		return provider.ErrRateLimit
	case status == http.StatusRequestTimeout:
		return provider.ErrTimeout
	case status >= 500:
		return provider.ErrServer
	case contextRelated:
		return provider.ErrContext
	case status >= 400:
		return provider.ErrBadRequest
	default:
		return provider.ErrServer
	}
}

func retryable(err error) bool {
	var perr *provider.Error
	if errors.As(err, &perr) {
		switch perr.Kind {
		case provider.ErrRateLimit, provider.ErrServer, provider.ErrTimeout, provider.ErrUnavailable:
			return true
		default:
			return false
		}
	}
	return false
}

func retryAfter(err error) time.Duration {
	var perr *provider.Error
	if errors.As(err, &perr) {
		return perr.RetryAfter
	}
	return 0
}

func (c *Client) retryDelay(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return retryAfter
	}
	if attempt > 30 {
		attempt = 30
	}
	base := c.backoffMin
	limit := c.backoffMax
	if base <= 0 {
		base = backoffBase
	}
	if limit <= 0 || limit < base {
		limit = maxBackoff
	}
	delay := base
	for i := 0; i < attempt; i++ {
		if delay >= limit || delay > limit/2 {
			delay = limit
			break
		}
		delay *= 2
	}
	if delay > limit {
		delay = limit
	}
	return delay + c.jitter(delay)
}

func (c *Client) parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		d := t.Sub(c.now())
		if d <= 0 {
			return 0
		}
		return d
	}
	return 0
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func defaultJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	max := int64(d / 4)
	if max <= 0 {
		return 0
	}
	return time.Duration(rand.Int63n(max))
}

func providerKind(err error) string {
	var perr *provider.Error
	if errors.As(err, &perr) {
		return string(perr.Kind)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return string(provider.ErrTimeout)
	case errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		return ""
	}
}

var _ provider.Provider = (*Client)(nil)
