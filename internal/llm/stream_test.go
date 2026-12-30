package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func sseServer(t *testing.T, events []string, sawRequest func(openAIRequest)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if sawRequest != nil {
			sawRequest(req)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			_, _ = io.WriteString(w, "data: "+e+"\n\n")
		}
	}))
}

func TestChatStreamSSE(t *testing.T) {
	var gotReq openAIRequest
	srv := sseServer(t, []string{
		`{"choices":[{"delta":{"role":"assistant","content":"你"}}]}`,
		`{"choices":[{"delta":{"content":"好"}}]}`,
		`{"choices":[{"delta":{"content":"！"},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`,
		`[DONE]`,
	}, func(req openAIRequest) { gotReq = req })
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", 5*time.Second)
	var deltas []string
	resp, err := c.ChatStream(context.Background(), Request{
		Model:    "m",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools:    []ToolDef{{Name: "web_search", Description: "search", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}, func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if resp.Content != "你好！" {
		t.Errorf("content = %q", resp.Content)
	}
	if len(deltas) != 3 || deltas[0] != "你" || deltas[1] != "好" || deltas[2] != "！" {
		t.Errorf("deltas = %q", deltas)
	}
	if resp.Usage.TotalTokens != 8 || resp.FinishReason != "stop" {
		t.Errorf("resp = %+v", resp)
	}
	if !gotReq.Stream || gotReq.StreamOptions == nil || !gotReq.StreamOptions.IncludeUsage {
		t.Errorf("stream flags not set: %+v", gotReq)
	}
	if len(gotReq.Tools) != 1 || gotReq.Tools[0].Type != "function" || gotReq.Tools[0].Function.Name != "web_search" {
		t.Errorf("tools = %+v", gotReq.Tools)
	}
}

func TestChatStreamAssemblesToolCalls(t *testing.T) {
	srv := sseServer(t, []string{
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"web_search","arguments":"{\"query\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"go\"}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"web_fetch","arguments":"{\"url\":\"https://go.dev\"}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	}, nil)
	defer srv.Close()

	c := NewOpenAI(srv.URL, "", 5*time.Second)
	resp, err := c.ChatStream(context.Background(), Request{
		Model:    "m",
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if resp.Content != "" {
		t.Errorf("content = %q", resp.Content)
	}
	if len(resp.ToolCalls) != 2 {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
	tc0, tc1 := resp.ToolCalls[0], resp.ToolCalls[1]
	if tc0.ID != "call_a" || tc0.Function.Name != "web_search" || tc0.Function.Arguments != `{"query":"go"}` {
		t.Errorf("tc0 = %+v", tc0)
	}
	if tc1.ID != "call_b" || tc1.Function.Name != "web_fetch" || tc1.Function.Arguments != `{"url":"https://go.dev"}` {
		t.Errorf("tc1 = %+v", tc1)
	}
	if resp.FinishReason != "tool_calls" {
		t.Errorf("finish = %q", resp.FinishReason)
	}
}

func TestChatStreamFallsBackToJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"whole answer"}}]}`)
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "", 5*time.Second)
	var deltas []string
	resp, err := c.ChatStream(context.Background(), Request{
		Model:    "m",
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if resp.Content != "whole answer" || len(deltas) != 1 || deltas[0] != "whole answer" {
		t.Errorf("resp=%q deltas=%q", resp.Content, deltas)
	}
}

func TestChatStreamErrors(t *testing.T) {
	t.Run("stream error event", func(t *testing.T) {
		srv := sseServer(t, []string{`{"error":{"message":"overloaded"}}`}, nil)
		defer srv.Close()
		c := NewOpenAI(srv.URL, "", 5*time.Second)
		_, err := c.ChatStream(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
		if err == nil || !strings.Contains(err.Error(), "overloaded") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("empty stream", func(t *testing.T) {
		srv := sseServer(t, []string{`[DONE]`}, nil)
		defer srv.Close()
		c := NewOpenAI(srv.URL, "", 5*time.Second)
		if _, err := c.ChatStream(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil); err == nil {
			t.Fatal("empty stream should fail")
		}
	})

	t.Run("http error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `slow down`)
		}))
		defer srv.Close()
		c := NewOpenAI(srv.URL, "", 5*time.Second)
		_, err := c.ChatStream(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
		if err == nil || !strings.Contains(err.Error(), "429") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestChatParsesToolCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{
			"choices": [{"message": {
				"role": "assistant",
				"content": "",
				"tool_calls": [{"id": "call_1", "type": "function", "function": {"name": "current_time", "arguments": "{}"}}]
			}, "finish_reason": "tool_calls"}]
		}`)
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "", 5*time.Second)
	resp, err := c.Chat(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "几点"}}})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != "current_time" || resp.ToolCalls[0].ID != "call_1" {
		t.Errorf("tool calls = %+v", resp.ToolCalls)
	}
	if resp.Content != "" {
		t.Errorf("content = %q", resp.Content)
	}
}
