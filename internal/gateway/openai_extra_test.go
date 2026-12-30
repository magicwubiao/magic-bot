package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/media"
	"github.com/magicwubiao/magic-bot/internal/store"
)

type fakeMediaClient struct {
	mu sync.Mutex

	embedModel string
	embedInput []string
	embeddings [][]float32

	transcribeModel string
	transcribeFile  string
	transcribeAudio []byte
	transcribeText  string

	speechModel string
	speechVoice string
	speechInput string
	speechAudio []byte
	speechMime  string

	imageModel  string
	imagePrompt string
	imageSize   string
	imageData   []byte
}

func (c *fakeMediaClient) Embed(_ context.Context, model string, inputs []string) ([][]float32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.embedModel, c.embedInput = model, inputs
	if c.embeddings != nil {
		return c.embeddings, nil
	}
	out := make([][]float32, len(inputs))
	for i := range inputs {
		out[i] = []float32{1, float32(i)}
	}
	return out, nil
}

func (c *fakeMediaClient) Transcribe(_ context.Context, model, filename string, audio []byte) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.transcribeModel, c.transcribeFile, c.transcribeAudio = model, filename, audio
	return c.transcribeText, nil
}

func (c *fakeMediaClient) Speech(_ context.Context, model, voice, input string) ([]byte, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.speechModel, c.speechVoice, c.speechInput = model, voice, input
	audio := c.speechAudio
	if audio == nil {
		audio = []byte("mp3-bytes")
	}
	mime := c.speechMime
	if mime == "" {
		mime = "audio/mpeg"
	}
	return audio, mime, nil
}

func (c *fakeMediaClient) GenerateImage(_ context.Context, model, prompt, size string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.imageModel, c.imagePrompt, c.imageSize = model, prompt, size
	data := c.imageData
	if data == nil {
		data = []byte{0x89, 'P', 'N', 'G', 1, 2, 3}
	}
	return data, nil
}

type mediaGatewayHandler struct {
	*fakeModelHandler
	media *fakeMediaClient
}

func (h *mediaGatewayHandler) EmbedModel(name string) (llm.Embedder, string, bool) {
	if name == "" {
		return nil, "", false
	}
	if prov, model, ok := strings.Cut(name, "/"); ok {
		if prov == "openai" && model != "" {
			return h.media, model, true
		}
		return nil, "", false
	}
	return h.media, name, true
}

func (h *mediaGatewayHandler) ResolveMedia(kind, model string) (llm.MediaClient, string, string, bool) {
	switch kind {
	case "stt":
		if model == "" {
			model = "whisper-1"
		}
	case "tts":
		if model == "" {
			model = "tts-1"
		}
	case "image":
		if model == "" {
			model = "dall-e-3"
		}
	default:
		return nil, "", "", false
	}
	return h.media, model, "alloy", true
}

func newMediaGatewayEnv(t *testing.T) (*HTTPServer, *mediaGatewayHandler, map[string]string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "gw.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	resp := &llm.Response{Content: "hello", Usage: llm.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5}, FinishReason: "stop"}
	chat := &fakeLLMClient{chatResp: resp, streamResp: resp, streamDeltas: []string{"he", "llo"}}
	hand := &mediaGatewayHandler{
		fakeModelHandler: &fakeModelHandler{
			streamHandlerStub: &streamHandlerStub{reply: "ok"},
			client:            chat,
			models:            []string{"gpt-fake"},
		},
		media: &fakeMediaClient{transcribeText: "hello world"},
	}
	srv := NewHTTPServer(hand, HTTPServerOptions{Version: "test", Logger: testLogger(), DB: db})
	rec := doRequest(t, srv, http.MethodPost, "/api/auth/register",
		`{"email":"admin@example.com","password":"password123"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	return srv, hand, cookieHeader(sessionCookie(t, rec))
}

func doRawRequest(srv *HTTPServer, method, path string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, body)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, r)
	return rec
}

func jsonRequest(t *testing.T, srv *HTTPServer, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	h := map[string]string{"Content-Type": "application/json"}
	for k, v := range headers {
		h[k] = v
	}
	return doRawRequest(srv, http.MethodPost, path, strings.NewReader(body), h)
}

func multipartRequest(t *testing.T, srv *HTTPServer, path string, fields map[string]string, fileField, filename string, data []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if fileField != "" {
		fw, err := mw.CreateFormFile(fileField, filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(data)
	}
	_ = mw.Close()
	h := map[string]string{"Content-Type": mw.FormDataContentType()}
	for k, v := range headers {
		h[k] = v
	}
	return doRawRequest(srv, http.MethodPost, path, &buf, h)
}

func TestV1Embeddings(t *testing.T) {
	srv, hand, auth := newMediaGatewayEnv(t)
	rec := jsonRequest(t, srv, "/v1/embeddings", `{"model":"openai/text-embedding-3-small","input":["a","b"]}`, auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("embeddings = %d %s", rec.Code, rec.Body.String())
	}
	if hand.media.embedModel != "text-embedding-3-small" || len(hand.media.embedInput) != 2 {
		t.Fatalf("embed call = %q %v", hand.media.embedModel, hand.media.embedInput)
	}
	var resp struct {
		Object string `json:"object"`
		Data   []struct {
			Embedding []float32 `json:"embedding"`
			Index     int       `json:"index"`
		} `json:"data"`
	}
	decodeJSONBody(t, rec, &resp)
	if resp.Object != "list" || len(resp.Data) != 2 || resp.Data[1].Index != 1 {
		t.Fatalf("embeddings response = %s", rec.Body.String())
	}
	if rec := jsonRequest(t, srv, "/v1/embeddings", `{"model":"m","input":123}`, auth); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid input = %d", rec.Code)
	}
	if rec := jsonRequest(t, srv, "/v1/embeddings", `{"input":"x"}`, auth); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing model = %d", rec.Code)
	}
}

func TestV1AudioTranscriptionsAndSpeech(t *testing.T) {
	srv, hand, auth := newMediaGatewayEnv(t)
	rec := multipartRequest(t, srv, "/v1/audio/transcriptions",
		map[string]string{"model": "whisper-1"}, "file", "clip.mp3", []byte("audio-bytes"), auth)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hello world") {
		t.Fatalf("transcribe = %d %s", rec.Code, rec.Body.String())
	}
	if hand.media.transcribeModel != "whisper-1" || hand.media.transcribeFile != "clip.mp3" || string(hand.media.transcribeAudio) != "audio-bytes" {
		t.Fatalf("transcribe call = %q %q %q", hand.media.transcribeModel, hand.media.transcribeFile, hand.media.transcribeAudio)
	}
	if rec := multipartRequest(t, srv, "/v1/audio/transcriptions", nil, "", "", nil, auth); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing file = %d", rec.Code)
	}

	rec = jsonRequest(t, srv, "/v1/audio/speech", `{"model":"tts-1","input":"hi","voice":"nova"}`, auth)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/mpeg" || rec.Body.String() != "mp3-bytes" {
		t.Fatalf("speech = %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if hand.media.speechVoice != "nova" || hand.media.speechInput != "hi" {
		t.Fatalf("speech call = %q %q", hand.media.speechVoice, hand.media.speechInput)
	}
	if rec := jsonRequest(t, srv, "/v1/audio/speech", `{"model":"tts-1","input":""}`, auth); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty speech input = %d", rec.Code)
	}
}

func TestV1ImageCompletionsAndResponses(t *testing.T) {
	srv, hand, auth := newMediaGatewayEnv(t)
	rec := jsonRequest(t, srv, "/v1/images/generations", `{"model":"dall-e-3","prompt":"a cat","size":"512x512","response_format":"b64_json"}`, auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("images = %d %s", rec.Code, rec.Body.String())
	}
	var img struct {
		Data []struct {
			B64 string `json:"b64_json"`
		} `json:"data"`
	}
	decodeJSONBody(t, rec, &img)
	if len(img.Data) != 1 || img.Data[0].B64 == "" {
		t.Fatalf("images response = %s", rec.Body.String())
	}
	if raw, _ := base64.StdEncoding.DecodeString(img.Data[0].B64); string(raw) != string(hand.media.imageData) && len(raw) != 7 {
		t.Fatalf("image bytes = %v", raw)
	}
	if hand.media.imagePrompt != "a cat" || hand.media.imageSize != "512x512" {
		t.Fatalf("image call = %q %q", hand.media.imagePrompt, hand.media.imageSize)
	}

	// Legacy completions.
	rec = jsonRequest(t, srv, "/v1/completions", `{"model":"gpt-fake","prompt":"say hi"}`, auth)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"text":"hello"`) {
		t.Fatalf("completions = %d %s", rec.Code, rec.Body.String())
	}
	if hand.client.lastReq.Messages[0].Content != "say hi" {
		t.Fatalf("completion request = %+v", hand.client.lastReq)
	}
	// Streaming completions.
	rec = jsonRequest(t, srv, "/v1/completions", `{"model":"gpt-fake","prompt":"say hi","stream":true}`, auth)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("stream completions = %d %s", rec.Code, rec.Body.String())
	}

	// Responses API (non-streaming).
	rec = jsonRequest(t, srv, "/v1/responses", `{"model":"gpt-fake","instructions":"be brief","input":"hello"}`, auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("responses = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Object     string `json:"object"`
		OutputText string `json:"output_text"`
		Output     []struct {
			Type string `json:"type"`
		} `json:"output"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	decodeJSONBody(t, rec, &resp)
	if resp.Object != "response" || resp.OutputText != "hello" || len(resp.Output) != 1 || resp.Usage.InputTokens != 3 {
		t.Fatalf("responses body = %s", rec.Body.String())
	}
	if len(hand.client.lastReq.Messages) != 2 || hand.client.lastReq.Messages[0].Role != "system" {
		t.Fatalf("responses request = %+v", hand.client.lastReq)
	}
	// Responses API (array input parts).
	rec = jsonRequest(t, srv, "/v1/responses",
		`{"model":"gpt-fake","input":[{"role":"user","content":[{"type":"input_text","text":"part"}]}]}`, auth)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"output_text":"hello"`) {
		t.Fatalf("responses array input = %d %s", rec.Code, rec.Body.String())
	}
	// Responses API (streaming).
	rec = jsonRequest(t, srv, "/v1/responses", `{"model":"gpt-fake","input":"hi","stream":true}`, auth)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "response.output_text.delta") || !strings.Contains(body, "response.completed") {
		t.Fatalf("stream responses = %d %s", rec.Code, body)
	}
}

func TestMediaAPIResolvesBotAndParses(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "media.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	logger := testLogger()
	defaultClient := &fakeMediaClient{transcribeText: "default-bot", speechAudio: []byte("d-audio")}
	altClient := &fakeMediaClient{transcribeText: "alt-bot", speechAudio: []byte("a-audio")}
	defaultSvc := media.New(defaultClient, media.Models{STTModel: "whisper-1", TTSModel: "tts-1", TTSVoice: "alloy"}, nil, logger)
	altSvc := media.New(altClient, media.Models{STTModel: "whisper-1", TTSModel: "tts-1", TTSVoice: "nova"}, nil, logger)
	srv := NewHTTPServer(&streamHandlerStub{reply: "ok"}, HTTPServerOptions{
		Version: "test", Logger: logger, DB: db, Media: defaultSvc,
		MediaResolver: func(bot string) *media.Service {
			if bot == "alt" {
				return altSvc
			}
			if bot == "main" {
				return defaultSvc
			}
			return nil
		},
	})
	rec := jsonRequest(t, srv, "/api/auth/register", `{"email":"admin@example.com","password":"password123"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	auth := cookieHeader(sessionCookie(t, rec))

	// Default bot media endpoint.
	rec = multipartRequest(t, srv, "/api/media/transcribe", nil, "file", "a.mp3", []byte("abc"), auth)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "default-bot") {
		t.Fatalf("default transcribe = %d %s", rec.Code, rec.Body.String())
	}
	// Target the alt bot.
	rec = multipartRequest(t, srv, "/api/media/transcribe", map[string]string{"bot": "alt"}, "file", "a.mp3", []byte("abc"), auth)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "alt-bot") {
		t.Fatalf("alt transcribe = %d %s", rec.Code, rec.Body.String())
	}
	if altClient.transcribeModel != "whisper-1" {
		t.Fatalf("alt transcribe model = %q", altClient.transcribeModel)
	}
	// Unknown bot is rejected.
	rec = multipartRequest(t, srv, "/api/media/transcribe", map[string]string{"bot": "nope"}, "file", "a.mp3", []byte("abc"), auth)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("unknown bot = %d %s", rec.Code, rec.Body.String())
	}
	// JSON with data_base64 alias.
	rec = jsonRequest(t, srv, "/api/media/transcribe?bot=alt",
		`{"filename":"x.wav","data_base64":"`+base64.StdEncoding.EncodeToString([]byte("xyz"))+`"}`, auth)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "alt-bot") || string(altClient.transcribeAudio) != "xyz" {
		t.Fatalf("json transcribe = %d %s audio=%q", rec.Code, rec.Body.String(), altClient.transcribeAudio)
	}
	// Speech raw and JSON modes.
	rec = jsonRequest(t, srv, "/api/media/speech?bot=alt", `{"text":"hi"}`, auth)
	if rec.Code != http.StatusOK || rec.Body.String() != "a-audio" || rec.Header().Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("speech raw = %d %q", rec.Code, rec.Body.String())
	}
	if altClient.speechVoice != "nova" {
		t.Fatalf("alt voice = %q", altClient.speechVoice)
	}
	rec = jsonRequest(t, srv, "/api/media/speech?bot=alt", `{"text":"hi","format":"json"}`, auth)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"audio_base64"`) || !strings.Contains(rec.Body.String(), `"mime":"audio/mpeg"`) {
		t.Fatalf("speech json = %d %s", rec.Code, rec.Body.String())
	}
	// Parse with data_base64 alias and multipart upload.
	rec = jsonRequest(t, srv, "/api/media/parse",
		`{"filename":"note.md","data_base64":"`+base64.StdEncoding.EncodeToString([]byte("# Title\nbody"))+`"}`, auth)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Title") {
		t.Fatalf("parse json = %d %s", rec.Code, rec.Body.String())
	}
	rec = multipartRequest(t, srv, "/api/media/parse", nil, "file", "note.txt", []byte("hello doc"), auth)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hello doc") {
		t.Fatalf("parse multipart = %d %s", rec.Code, rec.Body.String())
	}
	if rec := jsonRequest(t, srv, "/api/media/parse", `{"filename":"x.txt"}`, auth); rec.Code != http.StatusBadRequest {
		t.Fatalf("parse missing content = %d", rec.Code)
	}
}
