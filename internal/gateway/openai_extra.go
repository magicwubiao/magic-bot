package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/llm"
)

// Additional OpenAI-compatible endpoints: embeddings, audio, images, legacy
// completions and the Responses API. They are thin adapters over the same
// provider clients used by the bots.

type embeddingResolver interface {
	EmbedModel(name string) (llm.Embedder, string, bool)
}

type mediaResolver interface {
	ResolveMedia(kind, model string) (llm.MediaClient, string, string, bool)
}

func gatewayRequestID(w http.ResponseWriter, r *http.Request) string {
	if id := strings.TrimSpace(w.Header().Get("X-Request-Id")); id != "" {
		return id
	}
	if id := strings.TrimSpace(r.Header.Get("X-Request-Id")); id != "" {
		return id
	}
	return newRequestID()
}

func parseEmbeddingInput(raw json.RawMessage) ([]string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, fmt.Errorf("input is required")
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("invalid input")
		}
		return []string{s}, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []string
		if err := json.Unmarshal(raw, &list); err == nil {
			if len(list) == 0 {
				return nil, fmt.Errorf("input must not be empty")
			}
			if len(list) > 2048 {
				return nil, fmt.Errorf("too many inputs (max 2048)")
			}
			return list, nil
		}
	}
	return nil, fmt.Errorf("input must be a string or an array of strings")
}

func (s *HTTPServer) handleV1Embeddings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	res, ok := s.handler.(embeddingResolver)
	if !ok {
		writeOpenAIError(w, http.StatusNotImplemented, "embedding gateway is not enabled", "server_error")
		return
	}
	var req struct {
		Model          string          `json:"model"`
		Input          json.RawMessage `json:"input"`
		EncodingFormat string          `json:"encoding_format,omitempty"`
	}
	if !s.decodeV1JSON(w, r, &req) {
		return
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		writeOpenAIError(w, http.StatusBadRequest, "model is required", "invalid_request_error")
		return
	}
	inputs, err := parseEmbeddingInput(req.Input)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
		return
	}
	client, resolved, found := res.EmbedModel(model)
	if !found {
		writeOpenAIError(w, http.StatusNotFound, fmt.Sprintf("embedding model %q is not configured", model), "invalid_request_error")
		return
	}
	p := principalFrom(r)
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeOpenAIError(w, status, msg, "rate_limit_error")
		return
	}
	rid := gatewayRequestID(w, r)
	start := time.Now()
	vecs, err := client.Embed(r.Context(), resolved, inputs)
	latency := time.Since(start)
	if err != nil {
		s.recordGatewayUsage(r.Context(), p, resolved, llm.Usage{}, "error", latency, rid)
		openaiGatewayRequests.Inc(resolved, "false", "error")
		status, msg := v1UpstreamError(err)
		writeOpenAIError(w, status, msg, "server_error")
		return
	}
	s.recordGatewayUsage(r.Context(), p, resolved, llm.Usage{}, "ok", latency, rid)
	openaiGatewayRequests.Inc(resolved, "false", "ok")
	data := make([]map[string]any, 0, len(vecs))
	for i, v := range vecs {
		data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": v})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list", "data": data, "model": resolved,
		"usage": map[string]any{"prompt_tokens": 0, "total_tokens": 0},
	})
}

func (s *HTTPServer) handleV1AudioTranscriptions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	res, ok := s.handler.(mediaResolver)
	if !ok {
		writeOpenAIError(w, http.StatusNotImplemented, "media gateway is not enabled", "server_error")
		return
	}
	var (
		model    string
		filename string
		audio    []byte
	)
	ct := r.Header.Get("Content-Type")
	switch {
	case strings.HasPrefix(ct, "multipart/form-data"):
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeOpenAIError(w, http.StatusBadRequest, "invalid multipart form", "invalid_request_error")
			return
		}
		model = strings.TrimSpace(r.FormValue("model"))
		f, hdr, err := r.FormFile("file")
		if err != nil {
			writeOpenAIError(w, http.StatusBadRequest, "file field is required", "invalid_request_error")
			return
		}
		defer f.Close()
		audio, _ = io.ReadAll(io.LimitReader(f, 24<<20))
		if hdr != nil {
			filename = hdr.Filename
		}
	case strings.HasPrefix(ct, "application/json"):
		var req struct {
			Model       string `json:"model"`
			Filename    string `json:"filename"`
			File        string `json:"file"`
			AudioBase64 string `json:"audio_base64"`
			DataBase64  string `json:"data_base64"`
		}
		if !s.decodeV1JSON(w, r, &req) {
			return
		}
		model, filename = strings.TrimSpace(req.Model), req.Filename
		b64 := req.AudioBase64
		if b64 == "" {
			b64 = req.DataBase64
		}
		if b64 == "" {
			b64 = req.File
		}
		b, err := decodeFlexibleBase64(b64)
		if err != nil {
			writeOpenAIError(w, http.StatusBadRequest, "invalid base64 audio", "invalid_request_error")
			return
		}
		audio = b
	default:
		model = strings.TrimSpace(r.URL.Query().Get("model"))
		filename = r.URL.Query().Get("filename")
		audio, _ = io.ReadAll(io.LimitReader(r.Body, 24<<20))
	}
	if len(audio) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "audio is required", "invalid_request_error")
		return
	}
	if len(audio) > 24<<20 {
		writeOpenAIError(w, http.StatusRequestEntityTooLarge, "audio too large (max 24 MiB)", "invalid_request_error")
		return
	}
	client, resolved, _, found := res.ResolveMedia("stt", model)
	if !found {
		writeOpenAIError(w, http.StatusNotImplemented, "speech-to-text is not configured", "server_error")
		return
	}
	p := principalFrom(r)
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeOpenAIError(w, status, msg, "rate_limit_error")
		return
	}
	rid := gatewayRequestID(w, r)
	start := time.Now()
	text, err := client.Transcribe(r.Context(), resolved, filename, audio)
	latency := time.Since(start)
	if err != nil {
		s.recordGatewayUsage(r.Context(), p, resolved, llm.Usage{}, "error", latency, rid)
		openaiGatewayRequests.Inc(resolved, "false", "error")
		status, msg := v1UpstreamError(err)
		writeOpenAIError(w, status, msg, "server_error")
		return
	}
	s.recordGatewayUsage(r.Context(), p, resolved, llm.Usage{}, "ok", latency, rid)
	openaiGatewayRequests.Inc(resolved, "false", "ok")
	writeJSON(w, http.StatusOK, map[string]any{"text": text})
}

func (s *HTTPServer) handleV1AudioSpeech(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	res, ok := s.handler.(mediaResolver)
	if !ok {
		writeOpenAIError(w, http.StatusNotImplemented, "media gateway is not enabled", "server_error")
		return
	}
	var req struct {
		Model          string  `json:"model"`
		Input          string  `json:"input"`
		Voice          string  `json:"voice"`
		ResponseFormat string  `json:"response_format"`
		Speed          float64 `json:"speed"`
	}
	if !s.decodeV1JSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Input) == "" {
		writeOpenAIError(w, http.StatusBadRequest, "input is required", "invalid_request_error")
		return
	}
	format := strings.ToLower(strings.TrimSpace(req.ResponseFormat))
	if format != "" && format != "mp3" {
		writeOpenAIError(w, http.StatusBadRequest, "only mp3 response_format is supported", "invalid_request_error")
		return
	}
	client, resolved, voice, found := res.ResolveMedia("tts", req.Model)
	if !found {
		writeOpenAIError(w, http.StatusNotImplemented, "text-to-speech is not configured", "server_error")
		return
	}
	if strings.TrimSpace(req.Voice) != "" {
		voice = req.Voice
	}
	p := principalFrom(r)
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeOpenAIError(w, status, msg, "rate_limit_error")
		return
	}
	rid := gatewayRequestID(w, r)
	start := time.Now()
	audio, mimeType, err := client.Speech(r.Context(), resolved, voice, req.Input)
	latency := time.Since(start)
	if err != nil {
		s.recordGatewayUsage(r.Context(), p, resolved, llm.Usage{}, "error", latency, rid)
		openaiGatewayRequests.Inc(resolved, "false", "error")
		status, msg := v1UpstreamError(err)
		writeOpenAIError(w, status, msg, "server_error")
		return
	}
	s.recordGatewayUsage(r.Context(), p, resolved, llm.Usage{}, "ok", latency, rid)
	openaiGatewayRequests.Inc(resolved, "false", "ok")
	if mimeType == "" {
		mimeType = "audio/mpeg"
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(audio)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(audio)
}

func (s *HTTPServer) handleV1ImagesGenerations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	res, ok := s.handler.(mediaResolver)
	if !ok {
		writeOpenAIError(w, http.StatusNotImplemented, "media gateway is not enabled", "server_error")
		return
	}
	var req struct {
		Model          string `json:"model"`
		Prompt         string `json:"prompt"`
		N              int    `json:"n"`
		Size           string `json:"size"`
		ResponseFormat string `json:"response_format"`
	}
	if !s.decodeV1JSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		writeOpenAIError(w, http.StatusBadRequest, "prompt is required", "invalid_request_error")
		return
	}
	if req.N == 0 {
		req.N = 1
	}
	if req.N < 1 || req.N > 4 {
		writeOpenAIError(w, http.StatusBadRequest, "n must be between 1 and 4", "invalid_request_error")
		return
	}
	format := strings.ToLower(strings.TrimSpace(req.ResponseFormat))
	if format == "" {
		format = "url"
	}
	if format != "url" && format != "b64_json" {
		writeOpenAIError(w, http.StatusBadRequest, "response_format must be url or b64_json", "invalid_request_error")
		return
	}
	client, resolved, _, found := res.ResolveMedia("image", req.Model)
	if !found {
		writeOpenAIError(w, http.StatusNotImplemented, "image generation is not configured", "server_error")
		return
	}
	p := principalFrom(r)
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeOpenAIError(w, status, msg, "rate_limit_error")
		return
	}
	rid := gatewayRequestID(w, r)
	start := time.Now()
	items := make([]map[string]any, 0, req.N)
	for i := 0; i < req.N; i++ {
		raw, err := client.GenerateImage(r.Context(), resolved, req.Prompt, req.Size)
		if err != nil {
			s.recordGatewayUsage(r.Context(), p, resolved, llm.Usage{}, "error", time.Since(start), rid)
			openaiGatewayRequests.Inc(resolved, "false", "error")
			status, msg := v1UpstreamError(err)
			writeOpenAIError(w, status, msg, "server_error")
			return
		}
		mimeType := "image/png"
		if len(raw) >= 3 && raw[0] == 0xff && raw[1] == 0xd8 {
			mimeType = "image/jpeg"
		} else if len(raw) >= 12 && string(raw[:4]) == "RIFF" && string(raw[8:12]) == "WEBP" {
			mimeType = "image/webp"
		}
		b64 := base64.StdEncoding.EncodeToString(raw)
		if format == "b64_json" {
			items = append(items, map[string]any{"b64_json": b64})
		} else {
			items = append(items, map[string]any{"url": "data:" + mimeType + ";base64," + b64})
		}
	}
	s.recordGatewayUsage(r.Context(), p, resolved, llm.Usage{}, "ok", time.Since(start), rid)
	openaiGatewayRequests.Inc(resolved, "false", "ok")
	writeJSON(w, http.StatusOK, map[string]any{"created": time.Now().Unix(), "data": items})
}

func (s *HTTPServer) handleV1Completions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	mg, ok := s.handler.(ModelGateway)
	if !ok {
		writeOpenAIError(w, http.StatusNotImplemented, "model gateway is not enabled", "server_error")
		return
	}
	var req struct {
		Model       string          `json:"model"`
		Prompt      json.RawMessage `json:"prompt"`
		MaxTokens   int             `json:"max_tokens"`
		Temperature *float64        `json:"temperature,omitempty"`
		TopP        *float64        `json:"top_p,omitempty"`
		Stream      bool            `json:"stream"`
		Echo        bool            `json:"echo,omitempty"`
	}
	if !s.decodeV1JSON(w, r, &req) {
		return
	}
	modelName := strings.TrimSpace(req.Model)
	if modelName == "" {
		writeOpenAIError(w, http.StatusBadRequest, "model is required", "invalid_request_error")
		return
	}
	prompts, err := parseV1Prompts(req.Prompt)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
		return
	}
	client, model, found := mg.ChatModel(modelName)
	if !found {
		writeOpenAIError(w, http.StatusNotFound, fmt.Sprintf("model %q not found", modelName), "invalid_request_error")
		return
	}
	p := principalFrom(r)
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeOpenAIError(w, status, msg, "rate_limit_error")
		return
	}
	rid := gatewayRequestID(w, r)
	created := time.Now().Unix()
	streamLabel := "false"
	if req.Stream {
		streamLabel = "true"
	}
	chatReq := func(prompt string) llm.Request {
		return llm.Request{
			Model: model, Messages: []llm.Message{{Role: "user", Content: prompt}},
			MaxTokens: req.MaxTokens, Temperature: req.Temperature, TopP: req.TopP,
		}
	}
	if !req.Stream {
		choices := make([]map[string]any, 0, len(prompts))
		var usage llm.Usage
		start := time.Now()
		for i, prompt := range prompts {
			resp, err := client.Chat(r.Context(), chatReq(prompt))
			latency := time.Since(start)
			if err != nil {
				s.recordGatewayUsage(r.Context(), p, model, llm.Usage{}, "error", latency, rid)
				openaiGatewayRequests.Inc(model, streamLabel, "error")
				status, msg := v1UpstreamError(err)
				writeOpenAIError(w, status, msg, "server_error")
				return
			}
			usage.PromptTokens += resp.Usage.PromptTokens
			usage.CompletionTokens += resp.Usage.CompletionTokens
			usage.TotalTokens += resp.Usage.TotalTokens
			text := resp.Content
			if req.Echo {
				text = prompt + text
			}
			finish := resp.FinishReason
			if finish == "" {
				finish = "stop"
			}
			choices = append(choices, map[string]any{"text": text, "index": i, "logprobs": nil, "finish_reason": finish})
		}
		s.recordGatewayUsage(r.Context(), p, model, usage, "ok", time.Since(start), rid)
		openaiGatewayRequests.Inc(model, streamLabel, "ok")
		writeJSON(w, http.StatusOK, map[string]any{
			"id": "cmpl-" + rid, "object": "text_completion", "created": created, "model": model,
			"choices": choices, "usage": usageJSON(usage),
		})
		return
	}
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
	started := false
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
	}
	var totalUsage llm.Usage
	start := time.Now()
	for i, prompt := range prompts {
		if req.Echo {
			ensureStarted()
			writeChunk(map[string]any{
				"id": "cmpl-" + rid, "object": "text_completion", "created": created, "model": model,
				"choices": []map[string]any{{"text": prompt, "index": i, "logprobs": nil, "finish_reason": nil}},
			})
		}
		resp, err := client.ChatStream(r.Context(), chatReq(prompt), func(delta string) {
			if delta == "" {
				return
			}
			ensureStarted()
			writeChunk(map[string]any{
				"id": "cmpl-" + rid, "object": "text_completion", "created": created, "model": model,
				"choices": []map[string]any{{"text": delta, "index": i, "logprobs": nil, "finish_reason": nil}},
			})
		})
		if err != nil {
			s.recordGatewayUsage(r.Context(), p, model, totalUsage, "error", time.Since(start), rid)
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
		totalUsage.PromptTokens += resp.Usage.PromptTokens
		totalUsage.CompletionTokens += resp.Usage.CompletionTokens
		totalUsage.TotalTokens += resp.Usage.TotalTokens
		finish := resp.FinishReason
		if finish == "" {
			finish = "stop"
		}
		ensureStarted()
		writeChunk(map[string]any{
			"id": "cmpl-" + rid, "object": "text_completion", "created": created, "model": model,
			"choices": []map[string]any{{"text": "", "index": i, "logprobs": nil, "finish_reason": finish}},
		})
	}
	s.recordGatewayUsage(r.Context(), p, model, totalUsage, "ok", time.Since(start), rid)
	openaiGatewayRequests.Inc(model, streamLabel, "ok")
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func parseV1Prompts(raw json.RawMessage) ([]string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, fmt.Errorf("prompt is required")
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("invalid prompt")
		}
		return []string{s}, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		if len(list) == 0 {
			return nil, fmt.Errorf("prompt must not be empty")
		}
		return list, nil
	}
	return nil, fmt.Errorf("prompt must be a string or an array of strings")
}

// --- Responses API ----------------------------------------------------------

type v1ResponsesRequest struct {
	Model           string          `json:"model"`
	Input           json.RawMessage `json:"input"`
	Instructions    string          `json:"instructions,omitempty"`
	MaxOutputTokens int             `json:"max_output_tokens,omitempty"`
	Temperature     *float64        `json:"temperature,omitempty"`
	TopP            *float64        `json:"top_p,omitempty"`
	Stream          bool            `json:"stream,omitempty"`
	Tools           []struct {
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
		Function    *struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function,omitempty"`
	} `json:"tools,omitempty"`
}

func convertResponsesInput(raw json.RawMessage) ([]llm.Message, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, fmt.Errorf("input is required")
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("invalid input")
		}
		return []llm.Message{{Role: "user", Content: s}}, nil
	}
	if !strings.HasPrefix(trimmed, "[") {
		return nil, fmt.Errorf("input must be a string or an array")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("invalid input array")
	}
	var out []llm.Message
	for i, item := range items {
		it := strings.TrimSpace(string(item))
		if strings.HasPrefix(it, `"`) {
			var s string
			if err := json.Unmarshal(item, &s); err != nil {
				return nil, fmt.Errorf("input[%d]: invalid string", i)
			}
			out = append(out, llm.Message{Role: "user", Content: s})
			continue
		}
		var obj struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(item, &obj); err != nil {
			return nil, fmt.Errorf("input[%d]: invalid item", i)
		}
		role := strings.TrimSpace(obj.Role)
		if role == "" {
			role = "user"
		}
		switch obj.Type {
		case "", "message":
		default:
			return nil, fmt.Errorf("input[%d]: unsupported item type %q", i, obj.Type)
		}
		text, images, err := parseV1Content(obj.Content)
		if err != nil {
			return nil, fmt.Errorf("input[%d]: %w", i, err)
		}
		if err := validateV1Images(images); err != nil {
			return nil, fmt.Errorf("input[%d]: %w", i, err)
		}
		out = append(out, llm.Message{Role: role, Content: text, ImageURLs: images})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("input must not be empty")
	}
	return out, nil
}

func responsesTools(req *v1ResponsesRequest) []llm.ToolDef {
	var out []llm.ToolDef
	for _, t := range req.Tools {
		name, desc, params := t.Name, t.Description, t.Parameters
		if t.Function != nil {
			name, desc, params = t.Function.Name, t.Function.Description, t.Function.Parameters
		}
		if strings.TrimSpace(name) == "" {
			continue
		}
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, llm.ToolDef{Name: name, Description: desc, Parameters: params})
	}
	return out
}

func buildResponsesObject(rid, model string, created int64, text string, calls []llm.ToolCall, u llm.Usage, status string) map[string]any {
	output := make([]map[string]any, 0, 1+len(calls))
	if text != "" || len(calls) == 0 {
		output = append(output, map[string]any{
			"id": "msg_" + rid, "type": "message", "status": "completed", "role": "assistant",
			"content": []map[string]any{{"type": "output_text", "text": text, "annotations": []any{}}},
		})
	}
	for i, tc := range calls {
		output = append(output, map[string]any{
			"id": fmt.Sprintf("fc_%s_%d", rid, i), "type": "function_call", "status": "completed",
			"call_id": tc.ID, "name": tc.Function.Name, "arguments": tc.Function.Arguments,
		})
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	return map[string]any{
		"id": "resp_" + rid, "object": "response", "created_at": created, "model": model, "status": status,
		"output": output, "output_text": text,
		"usage": map[string]any{
			"input_tokens": u.PromptTokens, "output_tokens": u.CompletionTokens, "total_tokens": total,
		},
	}
}

func (s *HTTPServer) handleV1Responses(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	mg, ok := s.handler.(ModelGateway)
	if !ok {
		writeOpenAIError(w, http.StatusNotImplemented, "model gateway is not enabled", "server_error")
		return
	}
	var req v1ResponsesRequest
	if !s.decodeV1JSON(w, r, &req) {
		return
	}
	modelName := strings.TrimSpace(req.Model)
	if modelName == "" {
		writeOpenAIError(w, http.StatusBadRequest, "model is required", "invalid_request_error")
		return
	}
	msgs, err := convertResponsesInput(req.Input)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
		return
	}
	if strings.TrimSpace(req.Instructions) != "" {
		msgs = append([]llm.Message{{Role: "system", Content: req.Instructions}}, msgs...)
	}
	client, model, found := mg.ChatModel(modelName)
	if !found {
		writeOpenAIError(w, http.StatusNotFound, fmt.Sprintf("model %q not found", modelName), "invalid_request_error")
		return
	}
	p := principalFrom(r)
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeOpenAIError(w, status, msg, "rate_limit_error")
		return
	}
	rid := gatewayRequestID(w, r)
	created := time.Now().Unix()
	streamLabel := "false"
	if req.Stream {
		streamLabel = "true"
	}
	lreq := llm.Request{
		Model: model, Messages: msgs, Tools: responsesTools(&req),
		MaxTokens: req.MaxOutputTokens, Temperature: req.Temperature, TopP: req.TopP,
	}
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
		writeJSON(w, http.StatusOK, buildResponsesObject(rid, model, created, resp.Content, resp.ToolCalls, resp.Usage, "completed"))
		return
	}
	flusher, _ := w.(http.Flusher)
	writeEvent := func(event string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	started := false
	startSSE := func() map[string]any {
		if !started {
			started = true
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Connection", "keep-alive")
			w.Header().Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
		}
		obj := buildResponsesObject(rid, model, created, "", nil, llm.Usage{}, "in_progress")
		writeEvent("response.created", map[string]any{"type": "response.created", "response": obj})
		return obj
	}
	startSSE()
	resp, err := client.ChatStream(r.Context(), lreq, func(delta string) {
		if delta == "" {
			return
		}
		writeEvent("response.output_text.delta", map[string]any{
			"type": "response.output_text.delta", "item_id": "msg_" + rid,
			"output_index": 0, "content_index": 0, "delta": delta,
		})
	})
	latency := time.Since(start)
	if err != nil {
		s.recordGatewayUsage(r.Context(), p, model, llm.Usage{}, "error", latency, rid)
		openaiGatewayRequests.Inc(model, streamLabel, "error")
		writeEvent("error", map[string]any{"type": "error", "error": map[string]any{"message": v1ErrorMessage(err), "type": "server_error"}})
		writeEvent("response.failed", map[string]any{
			"type":     "response.failed",
			"response": buildResponsesObject(rid, model, created, "", nil, llm.Usage{}, "failed"),
		})
		return
	}
	s.recordGatewayUsage(r.Context(), p, model, resp.Usage, "ok", latency, rid)
	openaiGatewayRequests.Inc(model, streamLabel, "ok")
	writeEvent("response.output_text.done", map[string]any{
		"type": "response.output_text.done", "item_id": "msg_" + rid,
		"output_index": 0, "content_index": 0, "text": resp.Content,
	})
	writeEvent("response.completed", map[string]any{
		"type":     "response.completed",
		"response": buildResponsesObject(rid, model, created, resp.Content, resp.ToolCalls, resp.Usage, "completed"),
	})
}

func decodeFlexibleBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "data:") {
		if i := strings.Index(s, ","); i >= 0 {
			s = s[i+1:]
		}
	}
	s = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		}
		return r
	}, s)
	if s == "" {
		return nil, fmt.Errorf("empty base64")
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}
