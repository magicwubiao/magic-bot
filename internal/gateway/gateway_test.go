package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type replyCall struct {
	bot, conv, text string
}

type stubHandler struct {
	mu       sync.Mutex
	calls    []replyCall
	resets   []string
	reply    string
	err      error
	resetErr error
}

func (h *stubHandler) Reply(_ context.Context, bot, conv, text string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, replyCall{bot: bot, conv: conv, text: text})
	if h.err != nil {
		return "", h.err
	}
	return h.reply, nil
}

func (h *stubHandler) Reset(_ context.Context, _, conv string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.resets = append(h.resets, conv)
	return h.resetErr
}

func (h *stubHandler) DefaultBot() string { return "helper" }

func (h *stubHandler) snapshot() ([]replyCall, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]replyCall(nil), h.calls...), append([]string(nil), h.resets...)
}

type sentMsg struct {
	channel, text string
}

type fakePlatform struct {
	name string
	mu   sync.Mutex
	sent []sentMsg
}

func (f *fakePlatform) Name() string { return f.name }

func (f *fakePlatform) Start(ctx context.Context, _ func(Inbound)) error {
	<-ctx.Done()
	return nil
}

func (f *fakePlatform) Send(_ context.Context, channelID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentMsg{channel: channelID, text: text})
	return nil
}

func (f *fakePlatform) Close() error { return nil }

func (f *fakePlatform) messages() []sentMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentMsg(nil), f.sent...)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestGateway(h Handler) *Gateway {
	return New(h, discardLogger())
}

func TestDispatchPrivateMessage(t *testing.T) {
	h := &stubHandler{reply: "hello"}
	g := newTestGateway(h)
	p := &fakePlatform{name: "telegram"}

	g.dispatch(context.Background(), p, "", Inbound{ChannelID: "42", UserID: "7", Text: "  你好 "})

	calls, _ := h.snapshot()
	if len(calls) != 1 {
		t.Fatalf("handler calls = %+v", calls)
	}
	if calls[0].bot != "" || calls[0].conv != "telegram:42" || calls[0].text != "你好" {
		t.Errorf("call = %+v", calls[0])
	}
	sent := p.messages()
	if len(sent) != 1 || sent[0].channel != "42" || sent[0].text != "hello" {
		t.Errorf("sent = %+v", sent)
	}
}

func TestDispatchGroupRequiresMention(t *testing.T) {
	h := &stubHandler{reply: "hello"}
	g := newTestGateway(h)
	p := &fakePlatform{name: "telegram"}
	ctx := context.Background()

	g.dispatch(ctx, p, "", Inbound{ChannelID: "-100", Text: "hi", IsGroup: true})
	if calls, _ := h.snapshot(); len(calls) != 0 {
		t.Fatalf("unmentioned group message should be ignored, got %+v", calls)
	}

	g.dispatch(ctx, p, "", Inbound{ChannelID: "-100", Text: "hi", IsGroup: true, Mentioned: true})
	if calls, _ := h.snapshot(); len(calls) != 1 {
		t.Fatalf("mentioned group message should be handled, got %+v", calls)
	}
	if sent := p.messages(); len(sent) != 1 || sent[0].channel != "-100" {
		t.Errorf("sent = %+v", sent)
	}
}

func TestDispatchEmptyTextIgnored(t *testing.T) {
	h := &stubHandler{reply: "hello"}
	g := newTestGateway(h)
	g.dispatch(context.Background(), &fakePlatform{name: "telegram"}, "", Inbound{ChannelID: "1", Text: "   "})
	if calls, _ := h.snapshot(); len(calls) != 0 {
		t.Fatalf("empty text should be ignored, got %+v", calls)
	}
}

func TestCommands(t *testing.T) {
	ctx := context.Background()
	newPlatform := func() *fakePlatform { return &fakePlatform{name: "telegram"} }

	t.Run("new resets without calling bot", func(t *testing.T) {
		h := &stubHandler{reply: "x"}
		g := newTestGateway(h)
		p := newPlatform()
		g.dispatch(ctx, p, "helper", Inbound{ChannelID: "42", Text: "/new"})
		calls, resets := h.snapshot()
		if len(calls) != 0 {
			t.Errorf("model should not be called for /new: %+v", calls)
		}
		if len(resets) != 1 || resets[0] != "telegram:42" {
			t.Errorf("resets = %v", resets)
		}
		if sent := p.messages(); len(sent) != 1 || !strings.Contains(sent[0].text, "新对话") {
			t.Errorf("sent = %+v", sent)
		}
	})

	t.Run("reset with telegram suffix", func(t *testing.T) {
		h := &stubHandler{}
		g := newTestGateway(h)
		p := newPlatform()
		g.dispatch(ctx, p, "", Inbound{ChannelID: "42", Text: "/reset@mybot extra args"})
		if _, resets := h.snapshot(); len(resets) != 1 {
			t.Errorf("resets = %v", resets)
		}
	})

	t.Run("help", func(t *testing.T) {
		h := &stubHandler{}
		g := newTestGateway(h)
		p := newPlatform()
		g.dispatch(ctx, p, "", Inbound{ChannelID: "42", Text: "/help"})
		if calls, _ := h.snapshot(); len(calls) != 0 {
			t.Errorf("model should not be called for /help")
		}
		if sent := p.messages(); len(sent) != 1 || !strings.Contains(sent[0].text, "/new") {
			t.Errorf("sent = %+v", sent)
		}
	})

	t.Run("id", func(t *testing.T) {
		h := &stubHandler{}
		g := newTestGateway(h)
		p := newPlatform()
		g.dispatch(ctx, p, "", Inbound{ChannelID: "42", UserID: "7", Text: "/id"})
		sent := p.messages()
		if len(sent) != 1 || !strings.Contains(sent[0].text, "channel=42") || !strings.Contains(sent[0].text, "user=7") {
			t.Errorf("sent = %+v", sent)
		}
	})

	t.Run("unknown slash goes to model", func(t *testing.T) {
		h := &stubHandler{reply: "path answer"}
		g := newTestGateway(h)
		p := newPlatform()
		g.dispatch(ctx, p, "", Inbound{ChannelID: "42", Text: "/etc/hosts 是什么"})
		if calls, _ := h.snapshot(); len(calls) != 1 {
			t.Fatalf("unknown slash command should be passed to model, got %+v", calls)
		}
	})

	t.Run("reset failure reports error", func(t *testing.T) {
		h := &stubHandler{resetErr: errors.New("disk full")}
		g := newTestGateway(h)
		p := newPlatform()
		g.dispatch(ctx, p, "", Inbound{ChannelID: "42", Text: "/new"})
		if sent := p.messages(); len(sent) != 1 || !strings.Contains(sent[0].text, "重置失败") {
			t.Errorf("sent = %+v", sent)
		}
	})
}

func TestDispatchHandlerErrorSendsFallback(t *testing.T) {
	h := &stubHandler{reply: "never", err: errors.New("boom")}
	g := newTestGateway(h)
	p := &fakePlatform{name: "telegram"}

	g.dispatch(context.Background(), p, "", Inbound{ChannelID: "42", Text: "hi"})

	sent := p.messages()
	if len(sent) != 1 || !strings.Contains(sent[0].text, "抱歉") {
		t.Fatalf("sent = %+v, want fallback message", sent)
	}
}

func TestHTTPChat(t *testing.T) {
	h := &stubHandler{reply: "hi there"}
	srv := NewHTTPServer(h, HTTPServerOptions{APIKey: "secret", BotName: "helper", Logger: discardLogger()})

	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"session_id":"s1","text":"hello"}`))
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["reply"] != "hi there" {
		t.Errorf("reply = %q", body["reply"])
	}
	calls, _ := h.snapshot()
	if len(calls) != 1 || calls[0].bot != "helper" || calls[0].conv != "http:s1" || calls[0].text != "hello" {
		t.Errorf("calls = %+v", calls)
	}
}

func TestHTTPAuth(t *testing.T) {
	h := &stubHandler{reply: "x"}
	srv := NewHTTPServer(h, HTTPServerOptions{APIKey: "secret", Logger: discardLogger()})

	for _, tc := range []struct {
		name string
		key  string
		want int
	}{
		{"missing", "", http.StatusUnauthorized},
		{"wrong", "nope", http.StatusUnauthorized},
		{"bearer ok", "secret", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"text":"hi"}`))
			if tc.key != "" {
				req.Header.Set("Authorization", "Bearer "+tc.key)
			}
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}

	t.Run("x-api-key", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"text":"hi"}`))
		req.Header.Set("X-API-Key", "secret")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	})

	t.Run("healthz needs no auth", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	})
}

func TestHTTPChatErrors(t *testing.T) {
	h := &stubHandler{reply: "x", err: errors.New("upstream")}
	srv := NewHTTPServer(h, HTTPServerOptions{Logger: discardLogger()})

	t.Run("invalid json", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{`))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d", rec.Code)
		}
	})

	t.Run("empty text", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"text":"  "}`))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d", rec.Code)
		}
	})

	t.Run("method not allowed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/chat", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d", rec.Code)
		}
	})

	t.Run("handler failure", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"text":"hi"}`))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
	})
}

func TestHTTPReset(t *testing.T) {
	h := &stubHandler{}
	srv := NewHTTPServer(h, HTTPServerOptions{BotName: "helper", Logger: discardLogger()})

	req := httptest.NewRequest(http.MethodPost, "/api/reset", strings.NewReader(`{"session_id":"s1"}`))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if _, resets := h.snapshot(); len(resets) != 1 || resets[0] != "http:s1" {
		t.Errorf("resets = %v", resets)
	}
}
