package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

type embedRequest struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	EncodingFormat string   `json:"encoding_format"`
}

type embedResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Embed calls the provider's OpenAI-compatible /embeddings endpoint.
func (c *OpenAIClient) Embed(ctx context.Context, model string, inputs []string) ([][]float32, error) {
	if model == "" {
		return nil, fmt.Errorf("llm: embedding model is required")
	}
	if len(inputs) == 0 {
		return nil, nil
	}
	if c.root == "" {
		return nil, fmt.Errorf("llm: embedding endpoint is not configured")
	}
	payload := embedRequest{Model: model, Input: inputs, EncodingFormat: "float"}
	resp, err := c.doURL(ctx, c.root+"/embeddings", payload)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("llm: read embedding response: %w", err)
	}
	var parsed embedResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("llm: decode embedding response: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return nil, fmt.Errorf("llm: embedding provider error: %s", parsed.Error.Message)
	}
	if len(parsed.Data) != len(inputs) {
		return nil, fmt.Errorf("llm: embedding response has %d vectors, want %d", len(parsed.Data), len(inputs))
	}
	sort.Slice(parsed.Data, func(i, j int) bool { return parsed.Data[i].Index < parsed.Data[j].Index })
	out := make([][]float32, len(inputs))
	for i, d := range parsed.Data {
		out[i] = d.Embedding
	}
	return out, nil
}

// SupportsEmbeddings reports whether the client exposes an embedding endpoint.
func (c *OpenAIClient) SupportsEmbeddings() bool {
	return strings.TrimSpace(c.root) != ""
}
