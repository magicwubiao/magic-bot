// Package llm defines the chat completion abstraction used by the bot core
// and the OpenAI-compatible client implementation.
package llm

import (
	"context"
	"encoding/json"
)

// Message is one chat message. Content is empty for assistant messages that
// only carry tool calls; ToolCallID is set on role="tool" result messages.
// ImageURLs (data: or https URLs) are sent as OpenAI content parts.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ImageURLs  []string   `json:"-"`
}

type imageURL struct {
	URL string `json:"url"`
}

type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

// MarshalJSON emits a plain string content when the message has no images and
// an OpenAI content-part array when it has image URLs.
func (m Message) MarshalJSON() ([]byte, error) {
	if len(m.ImageURLs) == 0 {
		return json.Marshal(struct {
			Role       string     `json:"role"`
			Content    string     `json:"content,omitempty"`
			ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
			ToolCallID string     `json:"tool_call_id,omitempty"`
		}{m.Role, m.Content, m.ToolCalls, m.ToolCallID})
	}
	parts := make([]contentPart, 0, len(m.ImageURLs)+1)
	if m.Content != "" {
		parts = append(parts, contentPart{Type: "text", Text: m.Content})
	}
	for _, u := range m.ImageURLs {
		parts = append(parts, contentPart{Type: "image_url", ImageURL: &imageURL{URL: u}})
	}
	return json.Marshal(struct {
		Role       string        `json:"role"`
		Content    []contentPart `json:"content"`
		ToolCalls  []ToolCall    `json:"tool_calls,omitempty"`
		ToolCallID string        `json:"tool_call_id,omitempty"`
	}{m.Role, parts, m.ToolCalls, m.ToolCallID})
}

// ToolCall is one tool invocation requested by the model.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type,omitempty"`
	Function ToolFunction `json:"function"`
}

// ToolFunction names the tool and carries its raw JSON arguments.
type ToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolDef describes a tool exposed to the model.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Request is a single chat completion request.
type Request struct {
	Model          string
	Messages       []Message
	Tools          []ToolDef
	MaxTokens      int
	Temperature    *float64
	TopP           *float64
	ResponseFormat json.RawMessage
}

// Usage reports token consumption when the provider returns it.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Response is a completed assistant reply. When the model wants to call tools,
// Content may be empty and ToolCalls is populated.
type Response struct {
	Content      string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        Usage
}

// Client sends a chat request and returns the assistant's full reply.
type Client interface {
	Chat(ctx context.Context, req Request) (*Response, error)
	// ChatStream behaves like Chat but invokes onDelta for each content delta
	// as it arrives. Returned Response.Content is always the full text.
	ChatStream(ctx context.Context, req Request, onDelta func(delta string)) (*Response, error)
}

// Embedder turns text into vectors using an OpenAI-compatible /embeddings API.
type Embedder interface {
	Embed(ctx context.Context, model string, inputs []string) ([][]float32, error)
}
