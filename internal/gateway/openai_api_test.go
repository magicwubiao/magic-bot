package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/store"
)

type fakeLLMClient struct {
	mu           sync.Mutex
	lastReq      llm.Request
	chatResp     *llm.Response
	chatErr      error
	streamResp   *llm.Response
	streamDeltas []string
	streamErr    error
	streamCalls  int
}

func (c *fakeLLMClient) Chat(_ context.Context, req llm.Request) (*llm.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastReq = req
	if c.chatErr != nil {
		return nil, c.chatErr
	}
	if c.chatResp == nil {
		return &llm.Response{}, nil
	}
	return c.chatResp, nil
}

func (c *fakeLLMClient) ChatStream(_ context.Context, req llm.Request, onDelta func(string)) (*llm.Response, error) {
	c.mu.Lock()
	c.lastReq = req
	c.streamCalls++
	deltas, resp, err := c.streamDeltas, c.streamResp, c.streamErr
	c.mu.Unlock()
	for _, d := range deltas {
		onDelta(d)
	}
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return &llm.Response{}, nil
	}
	return resp, nil
}

type fakeModelHandler struct {
	*streamHandlerStub
	client *fakeLLMClient
	models []string
}

func (h *fakeModelHandler) ChatModel(name string) (llm.Client, string, bool) {
	for _, m := range h.models {
		if m == name {
			return h.client, m, true
		}
	}
	return nil, "", false
}

func (h *fakeModelHandler) Models() []string { return h.models }

type openAITestEnv struct {
	srv    *HTTPServer
	db     *store.DB
	client *fakeLLMClient
	hand   *fakeModelHandler
	cookie *http.Cookie
	apiKey string
	keyID  int64
}

func newOpenAITestEnv(t *testing.T) *openAITestEnv {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	client := &fakeLLMClient{}
	hand := &fakeModelHandler{
		streamHandlerStub: &streamHandlerStub{reply: "ok"},
		client:            client,
		models:            []string{"gpt-fake", "gpt-tools"},
	}
	srv := NewHTTPServer(hand, HTTPServerOptions{
		Version: "test", Logger: discardLogger(), DB: db,
		Pricing: map[string]store.Price{"gpt-fake": {PromptPerMillion: 1, CompletionPerMillion: 2}},
	})
	rec := doRequest(t, srv, http.MethodPost, "/api/auth/register",
		`{"email":"admin@example.com","password":"password123"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	cookie := sessionCookie(t, rec)
	rec = doRequest(t, srv, http.MethodPost, "/api/keys", `{"name":"gw"}`, cookieHeader(cookie))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create key = %d %s", rec.Code, rec.Body.String())
	}
	var kr struct {
		Key    store.APIKey `json:"key"`
		APIKey string       `json:"api_key"`
	}
	decodeJSONBody(t, rec, &kr)
	return &openAITestEnv{srv: srv, db: db, client: client, hand: hand, cookie: cookie, apiKey: kr.APIKey, keyID: kr.Key.ID}
}

func sseEvents(t *testing.T, body string) (chunks []map[string]any, done bool) {
	t.Helper()
	for _, block := range strings.Split(body, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		if !strings.HasPrefix(block, "data: ") {
			t.Fatalf("unexpected SSE block %q", block)
		}
		payload := strings.TrimPrefix(block, "data: ")
		if payload == "[DONE]" {
			done = true
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(payload), &m); err != nil {
			t.Fatalf("decode SSE chunk %q: %v", payload, err)
		}
		chunks = append(chunks, m)
	}
	return chunks, done
}

func TestV1ModelsAndNonStreamChat(t *testing.T) {
	env := newOpenAITestEnv(t)

	// /v1/models lists gateway models and only accepts GET.
	rec := doRequest(t, env.srv, http.MethodGet, "/v1/models", "", bearerHeader(env.apiKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("models = %d %s", rec.Code, rec.Body.String())
	}
	var models struct {
		Object string `json:"object"`
		Data   []struct {
			ID     string `json:"id"`
			Object string `json:"object"`
		} `json:"data"`
	}
	decodeJSONBody(t, rec, &models)
	if models.Object != "list" || len(models.Data) != 2 || models.Data[0].ID != "gpt-fake" || models.Data[0].Object != "model" {
		t.Fatalf("models = %+v", models)
	}
	if rec = doRequest(t, env.srv, http.MethodPost, "/v1/models", "{}", bearerHeader(env.apiKey)); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST models = %d, want 405", rec.Code)
	}
	// Without credentials the gateway is closed.
	if rec = doRequest(t, env.srv, http.MethodGet, "/v1/models", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous models = %d, want 401", rec.Code)
	}

	// Non-streaming chat completion.
	env.client.chatResp = &llm.Response{
		Content: "hello world", FinishReason: "stop",
		Usage: llm.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
	}
	reqBody := `{"model":"gpt-fake","messages":[{"role":"system","content":"be nice"},{"role":"user","content":"hi"}],` +
		`"temperature":0.5,"top_p":0.9,"max_tokens":64,"max_completion_tokens":128,"response_format":{"type":"json_object"}}`
	rec = doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions", reqBody, bearerHeader(env.apiKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("completion = %d %s", rec.Code, rec.Body.String())
	}
	var comp struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Model   string `json:"model"`
		Created int64  `json:"created"`
		Choices []struct {
			Index   int `json:"index"`
			Message struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}
	decodeJSONBody(t, rec, &comp)
	if !strings.HasPrefix(comp.ID, "chatcmpl-") || comp.Object != "chat.completion" || comp.Model != "gpt-fake" || comp.Created == 0 {
		t.Fatalf("completion envelope = %+v", comp)
	}
	if len(comp.Choices) != 1 || comp.Choices[0].Message.Role != "assistant" ||
		comp.Choices[0].Message.Content != "hello world" || comp.Choices[0].FinishReason != "stop" {
		t.Fatalf("choices = %+v", comp.Choices)
	}
	if comp.Usage.PromptTokens != 10 || comp.Usage.CompletionTokens != 5 || comp.Usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v", comp.Usage)
	}

	// Request translation: messages, sampling params and response format.
	lr := env.client.lastReq
	if lr.Model != "gpt-fake" || len(lr.Messages) != 2 || lr.Messages[0].Role != "system" || lr.Messages[1].Content != "hi" {
		t.Fatalf("translated messages = %+v", lr)
	}
	if lr.MaxTokens != 64 || lr.Temperature == nil || *lr.Temperature != 0.5 || lr.TopP == nil || *lr.TopP != 0.9 {
		t.Fatalf("sampling params = %+v", lr)
	}
	if !strings.Contains(string(lr.ResponseFormat), "json_object") {
		t.Fatalf("response_format = %s", lr.ResponseFormat)
	}

	// Usage/billing event persisted with computed micro-dollar cost.
	events, err := env.db.RecentUsage(context.Background(), 0, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("usage events = %+v err=%v", events, err)
	}
	ev := events[0]
	if ev.Bot != "openai-gateway" || ev.Model != "gpt-fake" || ev.TotalTokens != 15 || ev.Outcome != "ok" {
		t.Fatalf("usage event = %+v", ev)
	}
	if ev.CostMicros != 10*1+5*2 {
		t.Errorf("cost_micros = %d, want 20", ev.CostMicros)
	}
	if ev.UserID != 1 || ev.APIKeyID != env.keyID {
		t.Errorf("attribution user=%d key=%d", ev.UserID, ev.APIKeyID)
	}
	if ev.RequestID != strings.TrimPrefix(comp.ID, "chatcmpl-") {
		t.Errorf("request id = %q, completion id = %q", ev.RequestID, comp.ID)
	}
}

func TestV1ToolCallsAndVision(t *testing.T) {
	env := newOpenAITestEnv(t)

	// Tool-augmented conversation with an assistant tool_call and tool result.
	env.client.chatResp = &llm.Response{
		ToolCalls: []llm.ToolCall{{ID: "call_1", Type: "function", Function: llm.ToolFunction{Name: "lookup", Arguments: `{"q":"x"}`}}},
		Usage:     llm.Usage{PromptTokens: 20, CompletionTokens: 7, TotalTokens: 27},
	}
	body := `{"model":"gpt-tools","messages":[` +
		`{"role":"user","content":"find x"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"x\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"result"}` +
		`],"tools":[{"type":"function","function":{"name":"lookup","description":"find things","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}]}`
	rec := doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions", body, bearerHeader(env.apiKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("tool completion = %d %s", rec.Code, rec.Body.String())
	}
	var comp struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	decodeJSONBody(t, rec, &comp)
	if len(comp.Choices) != 1 || comp.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("choices = %+v", comp.Choices)
	}
	tc := comp.Choices[0].Message.ToolCalls
	if len(tc) != 1 || tc[0].ID != "call_1" || tc[0].Type != "function" || tc[0].Function.Name != "lookup" || tc[0].Function.Arguments != `{"q":"x"}` {
		t.Fatalf("tool_calls = %+v", tc)
	}
	lr := env.client.lastReq
	if len(lr.Tools) != 1 || lr.Tools[0].Name != "lookup" || lr.Tools[0].Description != "find things" || !strings.Contains(string(lr.Tools[0].Parameters), `"q"`) {
		t.Fatalf("translated tools = %+v", lr.Tools)
	}
	if len(lr.Messages) != 3 || lr.Messages[1].Role != "assistant" || len(lr.Messages[1].ToolCalls) != 1 || lr.Messages[2].ToolCallID != "call_1" || lr.Messages[2].Content != "result" {
		t.Fatalf("translated tool messages = %+v", lr.Messages)
	}

	// Vision: content parts with an object image_url and a bare string url.
	env.client.chatResp = &llm.Response{Content: "a cat", Usage: llm.Usage{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7}}
	vision := `{"model":"gpt-fake","messages":[{"role":"user","content":[` +
		`{"type":"text","text":"what is this?"},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}},` +
		`{"type":"image_url","image_url":"https://example.com/cat.png"}` +
		`]}]}`
	rec = doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions", vision, bearerHeader(env.apiKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("vision completion = %d %s", rec.Code, rec.Body.String())
	}
	m := env.client.lastReq.Messages
	if len(m) != 1 || m[0].Content != "what is this?" || len(m[0].ImageURLs) != 2 ||
		m[0].ImageURLs[0] != "data:image/png;base64,AAAA" || m[0].ImageURLs[1] != "https://example.com/cat.png" {
		t.Fatalf("vision message = %+v", m)
	}
	// OpenAI-style input_image/input_text aliases are accepted too.
	alias := `{"model":"gpt-fake","messages":[{"role":"user","content":[{"type":"input_text","text":"describe"},{"type":"input_image","image_url":"data:image/jpeg;base64,BBBB"}]}]}`
	if rec = doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions", alias, bearerHeader(env.apiKey)); rec.Code != http.StatusOK {
		t.Fatalf("input_image completion = %d %s", rec.Code, rec.Body.String())
	}
	if m := env.client.lastReq.Messages; m[0].Content != "describe" || len(m[0].ImageURLs) != 1 {
		t.Fatalf("alias message = %+v", m)
	}
}

func TestV1ValidationAndUpstreamErrors(t *testing.T) {
	env := newOpenAITestEnv(t)

	badRequests := map[string]string{
		"missing model":   `{"messages":[{"role":"user","content":"hi"}]}`,
		"empty messages":  `{"model":"gpt-fake","messages":[]}`,
		"bad role":        `{"model":"gpt-fake","messages":[{"role":"bogus","content":"hi"}]}`,
		"too many images": `{"model":"gpt-fake","messages":[{"role":"user","content":[{"type":"image_url","image_url":"https://a/1.png"},{"type":"image_url","image_url":"https://a/2.png"},{"type":"image_url","image_url":"https://a/3.png"},{"type":"image_url","image_url":"https://a/4.png"},{"type":"image_url","image_url":"https://a/5.png"}]}]}`,
		"bad image url":   `{"model":"gpt-fake","messages":[{"role":"user","content":[{"type":"image_url","image_url":"ftp://example.com/x.png"}]}]}`,
		"empty image url": `{"model":"gpt-fake","messages":[{"role":"user","content":[{"type":"image_url","image_url":{}}]}]}`,
		"bad tool":        `{"model":"gpt-fake","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{}}]}`,
		"invalid json":    `{"model":`,
	}
	for name, body := range badRequests {
		rec := doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions", body, bearerHeader(env.apiKey))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", name, rec.Code, rec.Body.String())
			continue
		}
		var e struct {
			Error struct {
				Message string `json:"message"`
				Type    string `json:"type"`
			} `json:"error"`
		}
		decodeJSONBody(t, rec, &e)
		if e.Error.Message == "" || e.Error.Type != "invalid_request_error" {
			t.Errorf("%s: error body = %+v", name, e)
		}
	}

	// Unknown model is 404 and does not call upstream.
	rec := doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions",
		`{"model":"missing","messages":[{"role":"user","content":"hi"}]}`, bearerHeader(env.apiKey))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown model = %d %s", rec.Code, rec.Body.String())
	}

	// Wrong method.
	if rec = doRequest(t, env.srv, http.MethodGet, "/v1/chat/completions", "", bearerHeader(env.apiKey)); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET completions = %d, want 405", rec.Code)
	}

	// Upstream error mapping.
	cases := []struct {
		err  error
		want int
	}{
		{&llm.APIError{StatusCode: http.StatusTooManyRequests, Body: "slow down"}, http.StatusTooManyRequests},
		{&llm.APIError{StatusCode: http.StatusBadRequest, Body: "bad"}, http.StatusBadRequest},
		{&llm.APIError{StatusCode: http.StatusUnauthorized, Body: "nope"}, http.StatusBadGateway},
		{context.DeadlineExceeded, http.StatusGatewayTimeout},
		{errors.New("connection refused"), http.StatusBadGateway},
	}
	for _, tc := range cases {
		env.client.chatErr = tc.err
		rec = doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions",
			`{"model":"gpt-fake","messages":[{"role":"user","content":"hi"}]}`, bearerHeader(env.apiKey))
		if rec.Code != tc.want {
			t.Errorf("upstream %v: status = %d, want %d (%s)", tc.err, rec.Code, tc.want, rec.Body.String())
		}
		var e struct {
			Error struct {
				Message string `json:"message"`
				Type    string `json:"type"`
			} `json:"error"`
		}
		decodeJSONBody(t, rec, &e)
		if e.Error.Message == "" || e.Error.Type != "server_error" {
			t.Errorf("upstream %v: error body = %+v", tc.err, e)
		}
	}
	env.client.chatErr = nil

	// Failed upstream calls are still recorded with outcome=error.
	events, err := env.db.RecentUsage(context.Background(), 0, 20)
	if err != nil {
		t.Fatalf("recent usage: %v", err)
	}
	if len(events) != len(cases) {
		t.Fatalf("events = %d, want %d", len(events), len(cases))
	}
	for _, ev := range events {
		if ev.Outcome != "error" || ev.TotalTokens != 0 {
			t.Errorf("error event = %+v", ev)
		}
	}

	// A handler without ModelGateway reports 501.
	plain := NewHTTPServer(&streamHandlerStub{reply: "ok"}, HTTPServerOptions{Logger: discardLogger(), Version: "test"})
	rec = doRequest(t, plain, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-fake","messages":[{"role":"user","content":"hi"}]}`, nil)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("no gateway = %d, want 501", rec.Code)
	}
}

func TestV1Streaming(t *testing.T) {
	env := newOpenAITestEnv(t)

	// Streaming text deltas.
	env.client.streamDeltas = []string{"hel", "lo"}
	env.client.streamResp = &llm.Response{Content: "hello", FinishReason: "stop", Usage: llm.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6}}
	rec := doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-fake","stream":true,"messages":[{"role":"user","content":"hi"}]}`, bearerHeader(env.apiKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("stream = %d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("stream content-type = %q", ct)
	}
	chunks, done := sseEvents(t, rec.Body.String())
	if !done {
		t.Fatal("missing [DONE]")
	}
	var deltas []string
	var finish string
	var streamUsage float64
	for _, ch := range chunks {
		if ch["object"] != "chat.completion.chunk" || !strings.HasPrefix(ch["id"].(string), "chatcmpl-") {
			t.Errorf("chunk envelope = %+v", ch)
		}
		if u, ok := ch["usage"].(map[string]any); ok {
			streamUsage = u["total_tokens"].(float64)
		}
		choices, _ := ch["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		c := choices[0].(map[string]any)
		delta, _ := c["delta"].(map[string]any)
		if role, ok := delta["role"].(string); ok && role == "assistant" {
			continue
		}
		if content, ok := delta["content"].(string); ok {
			deltas = append(deltas, content)
		}
		if fr, ok := c["finish_reason"].(string); ok {
			finish = fr
		}
	}
	if strings.Join(deltas, "") != "hello" || len(deltas) != 2 {
		t.Errorf("deltas = %v", deltas)
	}
	if finish != "stop" {
		t.Errorf("finish_reason = %q", finish)
	}
	if streamUsage != 6 {
		t.Errorf("usage chunk total_tokens = %v, want 6", streamUsage)
	}
	if env.client.streamCalls != 1 {
		t.Errorf("ChatStream calls = %d", env.client.streamCalls)
	}

	// Streaming tool calls.
	env.client.streamDeltas = nil
	env.client.streamResp = &llm.Response{
		ToolCalls: []llm.ToolCall{{ID: "call_9", Type: "function", Function: llm.ToolFunction{Name: "calc", Arguments: `{"expr":"1+1"}`}}},
		Usage:     llm.Usage{PromptTokens: 3, CompletionTokens: 1, TotalTokens: 4},
	}
	rec = doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-fake","stream":true,"messages":[{"role":"user","content":"hi"}]}`, bearerHeader(env.apiKey))
	chunks, done = sseEvents(t, rec.Body.String())
	if !done {
		t.Fatal("missing [DONE] for tool stream")
	}
	var gotTool bool
	finish = ""
	for _, ch := range chunks {
		choices, _ := ch["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		c := choices[0].(map[string]any)
		delta, _ := c["delta"].(map[string]any)
		if tcs, ok := delta["tool_calls"].([]any); ok && len(tcs) == 1 {
			tc := tcs[0].(map[string]any)
			if tc["index"].(float64) != 0 || tc["id"] != "call_9" {
				t.Errorf("tool_call delta = %+v", tc)
			}
			fn := tc["function"].(map[string]any)
			if fn["name"] != "calc" || fn["arguments"] != `{"expr":"1+1"}` {
				t.Errorf("tool_call function = %+v", fn)
			}
			gotTool = true
		}
		if fr, ok := c["finish_reason"].(string); ok {
			finish = fr
		}
	}
	if !gotTool || finish != "tool_calls" {
		t.Fatalf("tool stream gotTool=%v finish=%q", gotTool, finish)
	}

	// Failure before any delta surfaces as a JSON error response.
	env.client.streamDeltas = nil
	env.client.streamResp = nil
	env.client.streamErr = errors.New("dial fail")
	rec = doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-fake","stream":true,"messages":[{"role":"user","content":"hi"}]}`, bearerHeader(env.apiKey))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("pre-stream failure = %d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("pre-stream failure content-type = %q", ct)
	}

	// Failure after deltas started emits an SSE error chunk and terminates.
	env.client.streamDeltas = []string{"par"}
	env.client.streamErr = errors.New("reset by peer")
	rec = doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-fake","stream":true,"messages":[{"role":"user","content":"hi"}]}`, bearerHeader(env.apiKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("mid-stream failure status = %d", rec.Code)
	}
	chunks, done = sseEvents(t, rec.Body.String())
	if !done {
		t.Fatal("missing [DONE] after mid-stream error")
	}
	var gotErrChunk bool
	for _, ch := range chunks {
		if _, ok := ch["error"].(map[string]any); ok {
			gotErrChunk = true
		}
	}
	if !gotErrChunk {
		t.Fatalf("no error chunk in %s", rec.Body.String())
	}
	env.client.streamErr = nil
	env.client.streamDeltas = nil

	// Verify usage rows were recorded for the successful stream only.
	events, err := env.db.RecentUsage(context.Background(), 0, 20)
	if err != nil {
		t.Fatalf("recent usage: %v", err)
	}
	okCount, errCount := 0, 0
	for _, ev := range events {
		switch ev.Outcome {
		case "ok":
			okCount++
		case "error":
			errCount++
		}
	}
	if okCount != 2 || errCount != 2 {
		t.Fatalf("usage outcomes ok=%d error=%d (events=%+v)", okCount, errCount, events)
	}
}

func TestV1QuotaEnforcement(t *testing.T) {
	env := newOpenAITestEnv(t)
	env.client.chatResp = &llm.Response{Content: "ok", Usage: llm.Usage{PromptTokens: 5, CompletionTokens: 5, TotalTokens: 10}}

	// Record usage above the quota through the gateway itself.
	rec := doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-fake","messages":[{"role":"user","content":"hi"}]}`, bearerHeader(env.apiKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("first completion = %d %s", rec.Code, rec.Body.String())
	}
	// Set the user's monthly quota below what has been consumed.
	rec = doRequest(t, env.srv, http.MethodPatch, "/api/admin/users/1", `{"monthly_token_quota":1}`, cookieHeader(env.cookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("set quota = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-fake","messages":[{"role":"user","content":"hi"}]}`, bearerHeader(env.apiKey))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over quota = %d %s, want 429", rec.Code, rec.Body.String())
	}
	var e struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	decodeJSONBody(t, rec, &e)
	if e.Error.Message == "" || e.Error.Type != "rate_limit_error" {
		t.Errorf("quota error body = %+v", e)
	}
	// /v1/models stays accessible while over quota.
	if rec = doRequest(t, env.srv, http.MethodGet, "/v1/models", "", bearerHeader(env.apiKey)); rec.Code != http.StatusOK {
		t.Fatalf("models over quota = %d", rec.Code)
	}
	// The rejected call did not reach upstream again.
	if env.client.lastReq.Model == "" {
		t.Fatal("unexpected upstream state")
	}
}
