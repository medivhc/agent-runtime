package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type samplingHelperResult struct {
	Advertised bool            `json:"advertised"`
	Response   json.RawMessage `json:"response"`
}

func callAskSampling(t *testing.T, c *Client) samplingHelperResult {
	t.Helper()
	res, err := c.CallTool(context.Background(), "ask", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallTool ask: %v", err)
	}
	if res.IsError {
		t.Fatalf("ask result error: %+v", res)
	}
	var got samplingHelperResult
	if err := json.Unmarshal([]byte(res.Text()), &got); err != nil {
		t.Fatalf("decode ask %q: %v", res.Text(), err)
	}
	return got
}

func TestSamplingCapabilityHandlesCreateMessage(t *testing.T) {
	requests := make(chan SamplingRequest, 1)
	cfg := helperConfig(t, "sampling", 2*time.Second)
	cfg.Sampling = func(_ context.Context, req SamplingRequest) (SamplingResponse, error) {
		requests <- req
		return SamplingResponse{Model: "fake-model"}, nil
	}
	c, err := Connect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	if !c.SupportsSampling() {
		t.Fatal("SupportsSampling = false, want true")
	}

	got := callAskSampling(t, c)
	if !got.Advertised {
		t.Fatal("initialize did not advertise sampling capability")
	}
	var resp SamplingResponse
	if err := json.Unmarshal(got.Response, &resp); err != nil {
		t.Fatalf("decode sampling response %s: %v", got.Response, err)
	}
	if resp.Role != "assistant" || resp.Content.Type != "text" || resp.Model != "fake-model" || resp.StopReason != "endTurn" {
		t.Fatalf("sampling response = %+v", resp)
	}

	select {
	case req := <-requests:
		if req.MaxTokens != 64 || req.SystemPrompt != "be brief" || req.IncludeContext != "none" {
			t.Fatalf("sampling request = %+v", req)
		}
		if req.Temperature == nil || *req.Temperature != 0.2 {
			t.Fatalf("temperature = %v", req.Temperature)
		}
		if len(req.StopSequences) != 2 || req.StopSequences[0] != "END" || req.StopSequences[1] != "STOP" {
			t.Fatalf("stopSequences = %+v", req.StopSequences)
		}
		if len(req.Messages) != 2 || req.Messages[0].Role != "user" || req.Messages[1].Role != "assistant" {
			t.Fatalf("messages = %+v", req.Messages)
		}
		var first struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(req.Messages[0].Content, &first); err != nil || first.Type != "text" || first.Text != "hello sample" {
			t.Fatalf("first message content = %s (%v)", req.Messages[0].Content, err)
		}
		if !strings.Contains(string(req.ModelPreferences), "ignored-model") || !strings.Contains(string(req.Metadata), "t1") {
			t.Fatalf("preferences=%s metadata=%s", req.ModelPreferences, req.Metadata)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sampling handler was not called")
	}
}

func TestSamplingHandlerErrorBecomesJSONRPCError(t *testing.T) {
	cfg := helperConfig(t, "sampling", 2*time.Second)
	cfg.Sampling = func(context.Context, SamplingRequest) (SamplingResponse, error) {
		return SamplingResponse{}, errors.New("provider down")
	}
	c, err := Connect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	got := callAskSampling(t, c)
	if !got.Advertised {
		t.Fatal("sampling capability not advertised")
	}
	var rpcErr struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(got.Response, &rpcErr); err != nil {
		t.Fatalf("decode sampling error %s: %v", got.Response, err)
	}
	if rpcErr.Code != -32000 || !strings.Contains(rpcErr.Message, "sampling failed: provider down") {
		t.Fatalf("sampling rpc error = %+v", rpcErr)
	}
}

func TestSamplingCapabilityDisabledWithoutHandler(t *testing.T) {
	c, err := Connect(context.Background(), helperConfig(t, "sampling", 2*time.Second))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	if c.SupportsSampling() {
		t.Fatal("SupportsSampling = true without handler")
	}
	got := callAskSampling(t, c)
	if got.Advertised {
		t.Fatal("initialize advertised sampling without handler")
	}
	var rpcErr struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(got.Response, &rpcErr); err != nil {
		t.Fatalf("decode method-not-found %s: %v", got.Response, err)
	}
	if rpcErr.Code != -32601 {
		t.Fatalf("sampling error code = %d, want -32601", rpcErr.Code)
	}
}

func TestValidateSamplingRequest(t *testing.T) {
	valid := SamplingRequest{
		Messages: []SamplingMessage{{
			Role:    "user",
			Content: json.RawMessage(`{"type":"text","text":"hello"}`),
		}},
		MaxTokens: 32,
	}
	if err := validateSamplingRequest(&valid); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	cases := []struct {
		name    string
		mutate  func(*SamplingRequest)
		wantErr string
	}{
		{name: "no messages", mutate: func(r *SamplingRequest) { r.Messages = nil }, wantErr: "messages are required"},
		{name: "zero max tokens", mutate: func(r *SamplingRequest) { r.MaxTokens = 0 }, wantErr: "maxTokens must be > 0"},
		{name: "bad includeContext", mutate: func(r *SamplingRequest) { r.IncludeContext = "everything" }, wantErr: "invalid includeContext"},
		{name: "bad role", mutate: func(r *SamplingRequest) { r.Messages[0].Role = "system" }, wantErr: "role must be user or assistant"},
		{name: "bad content json", mutate: func(r *SamplingRequest) { r.Messages[0].Content = json.RawMessage(`{`) }, wantErr: "content is invalid JSON"},
		{name: "missing content type", mutate: func(r *SamplingRequest) {
			r.Messages[0].Content = json.RawMessage(`{"text":"x"}`)
		}, wantErr: "content type is required"},
		{name: "missing text field", mutate: func(r *SamplingRequest) {
			r.Messages[0].Content = json.RawMessage(`{"type":"text"}`)
		}, wantErr: "missing text"},
		{name: "too many messages", mutate: func(r *SamplingRequest) {
			r.Messages = make([]SamplingMessage, maxSamplingMessages+1)
		}, wantErr: "more than"},
		{name: "too many stops", mutate: func(r *SamplingRequest) {
			r.StopSequences = make([]string, maxSamplingStopSequences+1)
		}, wantErr: "stopSequences"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := valid
			req.Messages = append([]SamplingMessage(nil), valid.Messages...)
			tc.mutate(&req)
			err := validateSamplingRequest(&req)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validate error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestNormalizeSamplingResponse(t *testing.T) {
	resp := SamplingResponse{}
	if err := normalizeSamplingResponse(&resp); err != nil {
		t.Fatalf("normalize defaults: %v", err)
	}
	if resp.Role != "assistant" || resp.Content.Type != "text" || resp.StopReason != "endTurn" {
		t.Fatalf("normalized response = %+v", resp)
	}
	badRole := SamplingResponse{Role: "user", Content: SamplingContent{Type: "text"}}
	if err := normalizeSamplingResponse(&badRole); err == nil {
		t.Fatal("invalid role accepted")
	}
	badType := SamplingResponse{Role: "assistant", Content: SamplingContent{Type: "image"}}
	if err := normalizeSamplingResponse(&badType); err == nil {
		t.Fatal("invalid content type accepted")
	}
}
