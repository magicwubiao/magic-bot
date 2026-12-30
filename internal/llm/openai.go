package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/magicwubiao/magic-bot/internal/metrics"
)

const (
	// maxResponseBytes caps how much of a provider response we buffer.
	maxResponseBytes = 8 << 20
	// maxErrorBytes caps how much of an error body ends up in the error string.
	maxErrorBytes = 500
	// defaultMaxRetries is used by NewOpenAI when no Options are given.
	defaultMaxRetries = 2
	// defaultRetryBase is the initial backoff before the first retry.
	defaultRetryBase = 300 * time.Millisecond
	// maxRetryWait caps a single wait, including server Retry-After hints.
	maxRetryWait = 30 * time.Second
)

var (
	llmRetries = metrics.Default.Counter("magicbot_llm_retries_total", "Retries performed for retryable LLM request failures", "reason")
)

// APIError is returned for non-2xx responses from the provider.
type APIError struct {
	StatusCode int
	Body       string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	return fmt.Sprintf("llm: http %d: %s", e.StatusCode, e.Body)
}

// Options tunes retry and concurrency behaviour of OpenAIClient.
type Options struct {
	// MaxRetries is the number of retries after the first attempt for
	// retryable failures (HTTP 408/429/5xx and network errors). 0 disables
	// retries.
	MaxRetries int
	// MaxConcurrent bounds in-flight requests; 0 means unlimited.
	MaxConcurrent int
	// RetryBase is the first backoff delay (default 300ms); it doubles per try.
	RetryBase time.Duration
	// HTTPClient overrides the underlying client (tests).
	HTTPClient *http.Client
}

// OpenAIClient talks to any OpenAI-compatible /chat/completions endpoint
// (OpenAI, DeepSeek, Ollama, vLLM, SiliconFlow, etc.).
type OpenAIClient struct {
	endpoint   string
	root       string
	apiKey     string
	http       *http.Client
	maxRetries int
	retryBase  time.Duration
	sem        chan struct{}
}

// NewOpenAI builds a client for the given base URL (e.g. https://api.deepseek.com/v1).
// A base URL that already ends with /chat/completions is used as is.
func NewOpenAI(baseURL, apiKey string, timeout time.Duration) *OpenAIClient {
	return NewOpenAIWithOptions(baseURL, apiKey, timeout, Options{MaxRetries: defaultMaxRetries})
}

// NewOpenAIWithOptions is NewOpenAI with explicit retry and concurrency settings.
func NewOpenAIWithOptions(baseURL, apiKey string, timeout time.Duration, opts Options) *OpenAIClient {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	root := base
	if strings.HasSuffix(base, "/chat/completions") {
		root = strings.TrimSuffix(base, "/chat/completions")
	} else {
		base += "/chat/completions"
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	retries := opts.MaxRetries
	if retries < 0 {
		retries = 0
	}
	baseDelay := opts.RetryBase
	if baseDelay <= 0 {
		baseDelay = defaultRetryBase
	}
	c := &OpenAIClient{
		endpoint:   base,
		root:       root,
		apiKey:     apiKey,
		http:       client,
		maxRetries: retries,
		retryBase:  baseDelay,
	}
	if opts.MaxConcurrent > 0 {
		c.sem = make(chan struct{}, opts.MaxConcurrent)
	}
	return c
}

type openAIRequest struct {
	Model          string          `json:"model"`
	Messages       []Message       `json:"messages"`
	Tools          []oaTool        `json:"tools,omitempty"`
	Stream         bool            `json:"stream"`
	StreamOptions  *streamOptions  `json:"stream_options,omitempty"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
	Temperature    *float64        `json:"temperature,omitempty"`
	TopP           *float64        `json:"top_p,omitempty"`
	ResponseFormat json.RawMessage `json:"response_format,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type oaTool struct {
	Type     string     `json:"type"`
	Function oaFunction `json:"function"`
}

type oaFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type openAIResponse struct {
	Choices []struct {
		Message struct {
			Role      string     `json:"role"`
			Content   string     `json:"content"`
			ToolCalls []ToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage Usage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func buildRequest(req Request, stream bool) (*openAIRequest, error) {
	if req.Model == "" {
		return nil, fmt.Errorf("llm: model is required")
	}
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("llm: messages are required")
	}
	out := &openAIRequest{
		Model:          req.Model,
		Messages:       req.Messages,
		Stream:         stream,
		MaxTokens:      req.MaxTokens,
		Temperature:    req.Temperature,
		TopP:           req.TopP,
		ResponseFormat: req.ResponseFormat,
	}
	if stream {
		out.StreamOptions = &streamOptions{IncludeUsage: true}
	}
	if len(req.Tools) > 0 {
		out.Tools = make([]oaTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			params := t.Parameters
			if len(params) == 0 {
				params = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			out.Tools = append(out.Tools, oaTool{
				Type:     "function",
				Function: oaFunction{Name: t.Name, Description: t.Description, Parameters: params},
			})
		}
	}
	return out, nil
}

func (c *OpenAIClient) postOnce(ctx context.Context, url string, data []byte) (*http.Response, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("llm: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("llm: request failed: %w", err)
	}
	return resp, nil
}

// do posts payload, retrying retryable failures with exponential backoff. On
// success it returns a 2xx response whose body the caller must close. Non-2xx
// responses are returned as *APIError.
func (c *OpenAIClient) do(ctx context.Context, payload any) (*http.Response, error) {
	return c.doURL(ctx, c.endpoint, payload)
}

// doURL posts payload to url with retries (see do).
func (c *OpenAIClient) doURL(ctx context.Context, url string, payload any) (*http.Response, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("llm: encode request: %w", err)
	}
	attempts := c.maxRetries + 1
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if err := c.acquire(ctx); err != nil {
			return nil, err
		}
		resp, err := c.postOnce(ctx, url, data)
		if err == nil {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				if c.sem != nil {
					// Hold the concurrency slot until the caller closes the body.
					resp.Body = &releasingBody{ReadCloser: resp.Body, release: c.release}
				}
				return resp, nil
			}
			apiErr := readAPIError(resp)
			c.release()
			if !retryableStatus(apiErr.StatusCode) || attempt == attempts-1 {
				return nil, apiErr
			}
			llmRetries.Inc(retryReason(apiErr.StatusCode))
			if werr := sleepCtx(ctx, retryDelay(apiErr, c.retryBase, attempt)); werr != nil {
				return nil, werr
			}
			continue
		}
		c.release()
		if ctx.Err() != nil || attempt == attempts-1 {
			return nil, err
		}
		llmRetries.Inc("network")
		if werr := sleepCtx(ctx, backoffDelay(c.retryBase, attempt)); werr != nil {
			return nil, werr
		}
	}
	return nil, fmt.Errorf("llm: retries exhausted")
}

func (c *OpenAIClient) acquire(ctx context.Context) error {
	if c.sem == nil {
		return nil
	}
	select {
	case c.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("llm: waiting for a concurrency slot: %w", ctx.Err())
	}
}

func (c *OpenAIClient) release() {
	if c.sem != nil {
		<-c.sem
	}
}

// releasingBody returns the concurrency slot when the response body is closed
// (possibly more than once, only the first close releases).
type releasingBody struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

func (b *releasingBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}

func retryableStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func retryReason(code int) string {
	if code == http.StatusTooManyRequests {
		return "http_429"
	}
	return "http_" + strconv.Itoa(code)
}

// backoffDelay returns base * 2^attempt, capped at maxRetryWait.
func backoffDelay(base time.Duration, attempt int) time.Duration {
	d := base
	for i := 0; i < attempt; i++ {
		d *= 2
		if d >= maxRetryWait {
			return maxRetryWait
		}
	}
	if d > maxRetryWait {
		d = maxRetryWait
	}
	return d
}

func retryDelay(apiErr *APIError, base time.Duration, attempt int) time.Duration {
	if apiErr.RetryAfter > 0 {
		if apiErr.RetryAfter > maxRetryWait {
			return maxRetryWait
		}
		return apiErr.RetryAfter
	}
	return backoffDelay(base, attempt)
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(v, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("llm: request cancelled while retrying: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}

func readAPIError(resp *http.Response) *APIError {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	return &APIError{
		StatusCode: resp.StatusCode,
		Body:       truncate(strings.TrimSpace(string(body)), maxErrorBytes),
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
	}
}

// Chat implements Client.
func (c *OpenAIClient) Chat(ctx context.Context, req Request) (*Response, error) {
	payload, err := buildRequest(req, false)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, payload)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("llm: read response: %w", err)
	}
	return parseOpenAIResponse(body)
}

func parseOpenAIResponse(body []byte) (*Response, error) {
	var parsed openAIResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("llm: decode response: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return nil, fmt.Errorf("llm: provider error: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("llm: response has no choices")
	}
	choice := parsed.Choices[0]
	content := choice.Message.Content
	calls := normalizeToolCalls(choice.Message.ToolCalls)
	if strings.TrimSpace(content) == "" && len(calls) == 0 {
		return nil, fmt.Errorf("llm: response has empty content")
	}
	return &Response{Content: content, ToolCalls: calls, FinishReason: choice.FinishReason, Usage: parsed.Usage}, nil
}

func normalizeToolCalls(calls []ToolCall) []ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]ToolCall, 0, len(calls))
	for _, tc := range calls {
		if tc.Type == "" {
			tc.Type = "function"
		}
		out = append(out, tc)
	}
	return out
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// ChatStream implements Client. It parses SSE chunks from the provider and
// falls back to a plain JSON response when the provider ignores stream=true.
func (c *OpenAIClient) ChatStream(ctx context.Context, req Request, onDelta func(delta string)) (*Response, error) {
	payload, err := buildRequest(req, true)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, payload)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// Some gateways ignore stream=true and answer with a JSON document.
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		if err != nil {
			return nil, fmt.Errorf("llm: read response: %w", err)
		}
		parsed, err := parseOpenAIResponse(body)
		if err != nil {
			return nil, err
		}
		if onDelta != nil && parsed.Content != "" {
			onDelta(parsed.Content)
		}
		return parsed, nil
	}

	var content strings.Builder
	type accCall struct {
		id, typ, name, args string
	}
	calls := map[int]*accCall{}
	order := make([]int, 0, 2)
	var usage *Usage
	finish := ""

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return nil, fmt.Errorf("llm: decode stream chunk: %w", err)
		}
		if chunk.Error != nil && chunk.Error.Message != "" {
			return nil, fmt.Errorf("llm: provider stream error: %s", chunk.Error.Message)
		}
		if chunk.Usage != nil {
			u := *chunk.Usage
			usage = &u
		}
		for _, ch := range chunk.Choices {
			if ch.FinishReason != nil && *ch.FinishReason != "" {
				finish = *ch.FinishReason
			}
			if ch.Delta.Content != "" {
				content.WriteString(ch.Delta.Content)
				if onDelta != nil {
					onDelta(ch.Delta.Content)
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				acc := calls[tc.Index]
				if acc == nil {
					acc = &accCall{typ: "function"}
					calls[tc.Index] = acc
					order = append(order, tc.Index)
				}
				if tc.ID != "" {
					acc.id += tc.ID
				}
				if tc.Type != "" {
					acc.typ = tc.Type
				}
				acc.name += tc.Function.Name
				acc.args += tc.Function.Arguments
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("llm: read stream: %w", err)
	}

	out := &Response{Content: content.String(), FinishReason: finish}
	sort.Ints(order)
	for _, idx := range order {
		acc := calls[idx]
		if acc.name == "" {
			continue
		}
		// Some providers omit IDs on streamed tool calls; synthesize one so
		// the tool result message can reference it.
		id := acc.id
		if id == "" {
			id = fmt.Sprintf("call_%d", idx)
		}
		out.ToolCalls = append(out.ToolCalls, ToolCall{
			ID:       id,
			Type:     acc.typ,
			Function: ToolFunction{Name: acc.name, Arguments: acc.args},
		})
	}
	if usage != nil {
		out.Usage = *usage
	}
	if strings.TrimSpace(out.Content) == "" && len(out.ToolCalls) == 0 {
		return nil, fmt.Errorf("llm: response has empty content")
	}
	return out, nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	// Cut on a rune boundary so the message stays valid UTF-8.
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
