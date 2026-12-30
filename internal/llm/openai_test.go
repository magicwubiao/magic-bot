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

func TestOpenAIChatSuccess(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody openAIRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"choices": [{"message": {"role": "assistant", "content": "你好"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5}
		}`)
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL+"/v1/", "k1", 5*time.Second)
	resp, err := c.Chat(context.Background(), Request{
		Model:    "m1",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	if gotPath != "/v1/chat/completions" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "Bearer k1" {
		t.Errorf("auth = %q", gotAuth)
	}
	if gotBody.Model != "m1" || gotBody.Stream {
		t.Errorf("body = %+v", gotBody)
	}
	if len(gotBody.Messages) != 1 || gotBody.Messages[0].Content != "hi" {
		t.Errorf("messages = %+v", gotBody.Messages)
	}
	if resp.Content != "你好" {
		t.Errorf("content = %q", resp.Content)
	}
	if resp.Usage.TotalTokens != 5 {
		t.Errorf("usage = %+v", resp.Usage)
	}
}

func TestOpenAIChatErrors(t *testing.T) {
	t.Run("http error includes status and body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"bad key"}}`)
		}))
		defer srv.Close()

		c := NewOpenAI(srv.URL, "k", time.Second)
		_, err := c.Chat(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}})
		if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "bad key") {
			t.Fatalf("err = %v, want 401 + body", err)
		}
	})

	t.Run("no choices", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"choices": []}`)
		}))
		defer srv.Close()
		c := NewOpenAI(srv.URL, "", time.Second)
		if _, err := c.Chat(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}); err == nil {
			t.Fatal("expected error for empty choices")
		}
	})

	t.Run("empty content", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"choices": [{"message": {"role": "assistant", "content": "  "}}]}`)
		}))
		defer srv.Close()
		c := NewOpenAI(srv.URL, "", time.Second)
		if _, err := c.Chat(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}); err == nil {
			t.Fatal("expected error for empty content")
		}
	})

	t.Run("request validation", func(t *testing.T) {
		c := NewOpenAI("http://127.0.0.1:1", "", time.Second)
		if _, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hi"}}}); err == nil {
			t.Fatal("expected error for missing model")
		}
		if _, err := c.Chat(context.Background(), Request{Model: "m"}); err == nil {
			t.Fatal("expected error for missing messages")
		}
	})

	t.Run("provider error field", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"error":{"message":"rate limited","type":"rate_limit"}}`)
		}))
		defer srv.Close()
		c := NewOpenAI(srv.URL, "", time.Second)
		_, err := c.Chat(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}})
		if err == nil || !strings.Contains(err.Error(), "rate limited") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestNewOpenAIDoesNotDoubleSuffix(t *testing.T) {
	c := NewOpenAI("https://example.com/v1/chat/completions/", "", time.Second)
	if c.endpoint != "https://example.com/v1/chat/completions" {
		t.Fatalf("endpoint = %q", c.endpoint)
	}
}
