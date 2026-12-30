package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
)

// Transcribe calls the OpenAI-compatible /audio/transcriptions endpoint.
func (c *OpenAIClient) Transcribe(ctx context.Context, model, filename string, audio []byte) (string, error) {
	if strings.TrimSpace(model) == "" {
		return "", fmt.Errorf("llm: transcription model is required")
	}
	if len(audio) == 0 {
		return "", fmt.Errorf("llm: audio is empty")
	}
	if filename == "" {
		filename = "audio.mp3"
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("model", model)
	_ = mw.WriteField("response_format", "json")
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, strings.ReplaceAll(filename, `"`, "")))
	h.Set("Content-Type", audioContentType(filename))
	part, err := mw.CreatePart(h)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(audio); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.root+"/audio/transcriptions", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &APIError{StatusCode: resp.StatusCode, Body: truncateErr(string(data))}
	}
	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", fmt.Errorf("llm: decode transcription: %w", err)
	}
	return strings.TrimSpace(parsed.Text), nil
}

func audioContentType(filename string) string {
	lower := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(lower, ".wav"):
		return "audio/wav"
	case strings.HasSuffix(lower, ".ogg"), strings.HasSuffix(lower, ".oga"):
		return "audio/ogg"
	case strings.HasSuffix(lower, ".m4a"):
		return "audio/mp4"
	case strings.HasSuffix(lower, ".webm"):
		return "audio/webm"
	default:
		return "audio/mpeg"
	}
}

// Speech calls /audio/speech and returns the synthesized audio and its MIME type.
func (c *OpenAIClient) Speech(ctx context.Context, model, voice, input string) ([]byte, string, error) {
	if strings.TrimSpace(model) == "" {
		model = "tts-1"
	}
	if strings.TrimSpace(voice) == "" {
		voice = "alloy"
	}
	if strings.TrimSpace(input) == "" {
		return nil, "", fmt.Errorf("llm: speech input is empty")
	}
	payload := map[string]any{"model": model, "voice": voice, "input": input, "response_format": "mp3"}
	resp, err := c.doURL(ctx, c.root+"/audio/speech", payload)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, "", err
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "audio/mpeg"
	}
	return data, ct, nil
}

// GenerateImage calls /images/generations and returns PNG/JPEG bytes.
func (c *OpenAIClient) GenerateImage(ctx context.Context, model, prompt, size string) ([]byte, error) {
	if strings.TrimSpace(prompt) == "" {
		return nil, fmt.Errorf("llm: image prompt is empty")
	}
	payload := map[string]any{"prompt": prompt, "n": 1, "response_format": "b64_json"}
	if model != "" {
		payload["model"] = model
	}
	if size != "" {
		payload["size"] = size
	}
	resp, err := c.doURL(ctx, c.root+"/images/generations", payload)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Data []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("llm: decode image response: %w", err)
	}
	if len(parsed.Data) == 0 {
		return nil, fmt.Errorf("llm: image response contained no data")
	}
	if parsed.Data[0].B64JSON != "" {
		raw, err := base64.StdEncoding.DecodeString(parsed.Data[0].B64JSON)
		if err != nil {
			return nil, fmt.Errorf("llm: decode image b64: %w", err)
		}
		return raw, nil
	}
	if parsed.Data[0].URL != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.Data[0].URL, nil)
		if err != nil {
			return nil, err
		}
		ir, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		defer ir.Body.Close()
		if ir.StatusCode < 200 || ir.StatusCode >= 300 {
			return nil, fmt.Errorf("llm: download generated image: HTTP %d", ir.StatusCode)
		}
		return io.ReadAll(io.LimitReader(ir.Body, 32<<20))
	}
	return nil, fmt.Errorf("llm: image response had neither b64_json nor url")
}

func truncateErr(s string) string {
	if len(s) > maxErrorBytes {
		return s[:maxErrorBytes]
	}
	return s
}

// MediaClient is optionally implemented by clients supporting speech and
// image generation.
type MediaClient interface {
	Transcribe(ctx context.Context, model, filename string, audio []byte) (string, error)
	Speech(ctx context.Context, model, voice, input string) ([]byte, string, error)
	GenerateImage(ctx context.Context, model, prompt, size string) ([]byte, error)
}

var _ MediaClient = (*OpenAIClient)(nil)
