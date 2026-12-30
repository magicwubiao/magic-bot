package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/errs"
	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/metrics"
	"github.com/magicwubiao/magic-bot/internal/store"
)

var openaiGatewayRequests = metrics.Default.Counter("magicbot_openai_gateway_requests_total", "OpenAI-compatible gateway requests", "model", "stream", "outcome")

// ModelGateway is implemented by handlers that expose raw model access (the
// bot Manager). It powers /v1/models and /v1/chat/completions.
type ModelGateway interface {
	ChatModel(name string) (llm.Client, string, bool)
	Models() []string
}

// ModelLister is optionally implemented by handlers to list model ids.
type ModelLister interface {
	Models() []string
}

type v1Message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	ToolCalls  []llm.ToolCall  `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
}

type v1Tool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	} `json:"function"`
}

type v1ChatRequest struct {
	Model               string          `json:"model"`
	Messages            []v1Message     `json:"messages"`
	Stream              bool            `json:"stream"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	MaxTokens           int             `json:"max_tokens,omitempty"`
	MaxCompletionTokens int             `json:"max_completion_tokens,omitempty"`
	Tools               []v1Tool        `json:"tools,omitempty"`
	ResponseFormat      json.RawMessage `json:"response_format,omitempty"`
}

func (s *HTTPServer) handleV1Models(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	models := []string{}
	if ml, ok := s.handler.(ModelLister); ok {
		models = ml.Models()
	}
	data := make([]map[string]any, 0, len(models))
	now := time.Now().Unix()
	for _, m := range models {
		data = append(data, map[string]any{"id": m, "object": "model", "created": now, "owned_by": "magic-bot"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func writeOpenAIError(w http.ResponseWriter, status int, msg, typ string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": msg, "type": typ}})
}

// decodeV1JSON decodes a JSON body and reports failures in the OpenAI error
// envelope so SDK clients can parse them uniformly.
func (s *HTTPServer) decodeV1JSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, s.opts.MaxBodyBytes)).Decode(dst); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeOpenAIError(w, http.StatusRequestEntityTooLarge, "request body too large", "invalid_request_error")
			return false
		}
		writeOpenAIError(w, http.StatusBadRequest, "invalid json body", "invalid_request_error")
		return false
	}
	return true
}

func parseV1Content(raw json.RawMessage) (text string, images []string, err error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", nil, nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", nil, fmt.Errorf("invalid message content")
		}
		return text, nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var parts []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			ImageURL json.RawMessage `json:"image_url"`
		}
		if err := json.Unmarshal(raw, &parts); err != nil {
			return "", nil, fmt.Errorf("invalid message content parts")
		}
		var texts []string
		for _, p := range parts {
			switch p.Type {
			case "text", "input_text":
				texts = append(texts, p.Text)
			case "image_url", "input_image":
				u := ""
				if len(p.ImageURL) > 0 {
					var s string
					if err := json.Unmarshal(p.ImageURL, &s); err == nil {
						u = s
					} else {
						var obj struct {
							URL string `json:"url"`
						}
						if err := json.Unmarshal(p.ImageURL, &obj); err == nil {
							u = obj.URL
						}
					}
				}
				if u == "" {
					return "", nil, fmt.Errorf("image_url part requires a url")
				}
				images = append(images, u)
			}
		}
		return strings.Join(texts, "\n"), images, nil
	}
	return "", nil, fmt.Errorf("unsupported message content type")
}

func validateV1Images(images []string) error {
	if len(images) > 4 {
		return fmt.Errorf("too many images (max 4)")
	}
	for i, u := range images {
		if len(u) > 8<<20 {
			return fmt.Errorf("image %d is too large", i+1)
		}
		lower := strings.ToLower(strings.TrimSpace(u))
		if !strings.HasPrefix(lower, "data:image/") && !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
			return fmt.Errorf("image %d must be an http(s) URL or data:image URL", i+1)
		}
	}
	return nil
}

func convertV1Messages(in []v1Message) ([]llm.Message, error) {
	if len(in) == 0 {
		return nil, fmt.Errorf("messages must not be empty")
	}
	out := make([]llm.Message, 0, len(in))
	for i, m := range in {
		role := strings.TrimSpace(m.Role)
		switch role {
		case "system", "user", "assistant", "tool":
		default:
			return nil, fmt.Errorf("message %d has unsupported role %q", i, role)
		}
		text, images, err := parseV1Content(m.Content)
		if err != nil {
			return nil, fmt.Errorf("message %d: %w", i, err)
		}
		if err := validateV1Images(images); err != nil {
			return nil, fmt.Errorf("message %d: %w", i, err)
		}
		out = append(out, llm.Message{Role: role, Content: text, ImageURLs: images, ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID})
	}
	return out, nil
}

func (s *HTTPServer) handleV1ChatCompletions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	mg, ok := s.handler.(ModelGateway)
	if !ok {
		writeOpenAIError(w, http.StatusNotImplemented, "model gateway is not enabled", "server_error")
		return
	}
	var req v1ChatRequest
	if !s.decodeV1JSON(w, r, &req) {
		return
	}
	req.Model = strings.TrimSpace(req.Model)
	if req.Model == "" {
		writeOpenAIError(w, http.StatusBadRequest, "model is required", "invalid_request_error")
		return
	}
	msgs, err := convertV1Messages(req.Messages)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
		return
	}
	var tools []llm.ToolDef
	for i, t := range req.Tools {
		if t.Function.Name == "" {
			writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("tools[%d].function.name is required", i), "invalid_request_error")
			return
		}
		params := t.Function.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		tools = append(tools, llm.ToolDef{Name: t.Function.Name, Description: t.Function.Description, Parameters: params})
	}
	client, model, found := mg.ChatModel(req.Model)
	if !found {
		writeOpenAIError(w, http.StatusNotFound, fmt.Sprintf("model %q not found", req.Model), "invalid_request_error")
		return
	}
	p := principalFrom(r)
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeOpenAIError(w, status, msg, "rate_limit_error")
		return
	}
	maxTokens := req.MaxTokens
	if req.MaxCompletionTokens > 0 && maxTokens == 0 {
		maxTokens = req.MaxCompletionTokens
	}
	var rf json.RawMessage
	if t := strings.TrimSpace(string(req.ResponseFormat)); strings.HasPrefix(t, "{") {
		rf = req.ResponseFormat
	}
	lreq := llm.Request{
		Model: model, Messages: msgs, Tools: tools, MaxTokens: maxTokens,
		Temperature: req.Temperature, TopP: req.TopP, ResponseFormat: rf,
	}
	streamLabel := "false"
	if req.Stream {
		streamLabel = "true"
	}
	rid := newRequestID()
	if h := w.Header().Get("X-Request-Id"); h != "" {
		rid = h
	}
	created := time.Now().Unix()
	start := time.Now()

	if !req.Stream {
		resp, err := client.Chat(r.Context(), lreq)
		latency := time.Since(start)
		if err != nil {
			s.recordGatewayUsage(r.Context(), p, model, llm.Usage{}, "error", latency, rid)
			openaiGatewayRequests.Inc(model, streamLabel, "error")
			status, msg := v1UpstreamError(err)
			writeOpenAIError(w, status, msg, "server_error")
			return
		}
		s.recordGatewayUsage(r.Context(), p, model, resp.Usage, "ok", latency, rid)
		openaiGatewayRequests.Inc(model, streamLabel, "ok")
		finish := resp.FinishReason
		if len(resp.ToolCalls) > 0 {
			finish = "tool_calls"
		} else if finish == "" {
			finish = "stop"
		}
		msg := map[string]any{"role": "assistant", "content": resp.Content}
		if len(resp.ToolCalls) > 0 {
			msg["tool_calls"] = normalizeV1ToolCalls(resp.ToolCalls)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id": "chatcmpl-" + rid, "object": "chat.completion", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": finish}},
			"usage":   usageJSON(resp.Usage),
		})
		return
	}

	// Streaming response.
	started := false
	flusher, _ := w.(http.Flusher)
	writeChunk := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	ensureStarted := func() {
		if started {
			return
		}
		started = true
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		writeChunk(map[string]any{
			"id": "chatcmpl-" + rid, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant"}, "finish_reason": nil}},
		})
	}
	resp, err := client.ChatStream(r.Context(), lreq, func(delta string) {
		if delta == "" {
			return
		}
		ensureStarted()
		writeChunk(map[string]any{
			"id": "chatcmpl-" + rid, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": delta}, "finish_reason": nil}},
		})
	})
	latency := time.Since(start)
	if err != nil {
		s.recordGatewayUsage(r.Context(), p, model, llm.Usage{}, "error", latency, rid)
		openaiGatewayRequests.Inc(model, streamLabel, "error")
		if !started {
			status, msg := v1UpstreamError(err)
			writeOpenAIError(w, status, msg, "server_error")
			return
		}
		writeChunk(map[string]any{"error": map[string]any{"message": v1ErrorMessage(err), "type": "server_error"}})
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	}
	s.recordGatewayUsage(r.Context(), p, model, resp.Usage, "ok", latency, rid)
	openaiGatewayRequests.Inc(model, streamLabel, "ok")
	ensureStarted()
	finish := resp.FinishReason
	if len(resp.ToolCalls) > 0 {
		finish = "tool_calls"
		tcs := normalizeV1ToolCalls(resp.ToolCalls)
		for i := range tcs {
			tcs[i]["index"] = i
		}
		writeChunk(map[string]any{
			"id": "chatcmpl-" + rid, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"tool_calls": tcs}, "finish_reason": nil}},
		})
	} else if finish == "" {
		finish = "stop"
	}
	writeChunk(map[string]any{
		"id": "chatcmpl-" + rid, "object": "chat.completion.chunk", "created": created, "model": model,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": finish}},
	})
	writeChunk(map[string]any{
		"id": "chatcmpl-" + rid, "object": "chat.completion.chunk", "created": created, "model": model,
		"choices": []map[string]any{}, "usage": usageJSON(resp.Usage),
	})
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func normalizeV1ToolCalls(calls []llm.ToolCall) []map[string]any {
	out := make([]map[string]any, 0, len(calls))
	for _, tc := range calls {
		t := tc.Type
		if t == "" {
			t = "function"
		}
		out = append(out, map[string]any{
			"id": tc.ID, "type": t,
			"function": map[string]any{"name": tc.Function.Name, "arguments": tc.Function.Arguments},
		})
	}
	return out
}

func usageJSON(u llm.Usage) map[string]any {
	total := u.TotalTokens
	if total == 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	return map[string]any{"prompt_tokens": u.PromptTokens, "completion_tokens": u.CompletionTokens, "total_tokens": total}
}

// recordGatewayUsage persists a billable event for an OpenAI-compatible call.
func (s *HTTPServer) recordGatewayUsage(ctx context.Context, p *Principal, model string, u llm.Usage, outcome string, latency time.Duration, rid string) {
	s.recordUsage(ctx, p, "openai-gateway", model, u, outcome, latency, rid)
}

// recordUsage persists one billable or quota-relevant event in usage_events.
func (s *HTTPServer) recordUsage(ctx context.Context, p *Principal, bot, model string, u llm.Usage, outcome string, latency time.Duration, rid string) {
	if s.db == nil {
		return
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	ev := &store.UsageEvent{
		Bot: bot, Model: model,
		PromptTokens: int64(u.PromptTokens), CompletionTokens: int64(u.CompletionTokens), TotalTokens: int64(total),
		Outcome: outcome, LatencyMS: latency.Milliseconds(), RequestID: rid,
	}
	if p != nil {
		ev.UserID = p.UserID
		ev.APIKeyID = p.KeyID
	}
	ev.CostMicros = store.CostMicros(ev.PromptTokens, ev.CompletionTokens, s.priceFor(ctx, model))
	if err := s.db.RecordUsage(ctx, ev); err != nil {
		s.log.Warn("record usage failed", "err", err)
	}
}

func v1UpstreamError(err error) (int, string) {
	var apiErr *llm.APIError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.StatusCode == http.StatusTooManyRequests:
			return http.StatusTooManyRequests, "upstream model rate limit exceeded, please retry later"
		case apiErr.StatusCode == http.StatusBadRequest || apiErr.StatusCode == http.StatusUnprocessableEntity:
			return http.StatusBadRequest, "upstream model rejected the request"
		case apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden:
			return http.StatusBadGateway, "upstream model authentication failed"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "upstream model timed out"
	}
	if errs.HasKind(err, errs.Quota) {
		return http.StatusTooManyRequests, "quota exceeded"
	}
	return http.StatusBadGateway, "upstream model request failed"
}

func v1ErrorMessage(err error) string {
	_, msg := v1UpstreamError(err)
	return msg
}
