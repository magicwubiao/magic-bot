package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/tool"
)

type streamHandlerStub struct {
	mu         sync.Mutex
	calls      []replyCall
	resets     []string
	reply      string
	deltas     []string
	err        error
	usedStream bool
	lastTurn   tool.Turn
	hasTurn    bool
}

func (s *streamHandlerStub) Reply(ctx context.Context, bot, conv, text string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, replyCall{bot: bot, conv: conv, text: text})
	if t, ok := tool.TurnFrom(ctx); ok {
		s.lastTurn = t
		s.hasTurn = true
	}
	return s.reply, s.err
}

func (s *streamHandlerStub) ReplyStream(ctx context.Context, bot, conv, text string, onDelta func(delta string)) (string, error) {
	s.mu.Lock()
	s.usedStream = true
	s.calls = append(s.calls, replyCall{bot: bot, conv: conv, text: text})
	deltas, reply, err := s.deltas, s.reply, s.err
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
	for _, d := range deltas {
		onDelta(d)
	}
	return reply, nil
}

func (s *streamHandlerStub) Reset(_ context.Context, _, conv string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resets = append(s.resets, conv)
	return nil
}

func (s *streamHandlerStub) DefaultBot() string { return "helper" }

type fakeSink struct {
	mu      sync.Mutex
	updates []string
	final   string
	closes  int
}

func (s *fakeSink) Update(_ context.Context, full string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates = append(s.updates, full)
}

func (s *fakeSink) Close(_ context.Context, final string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.final = final
	s.closes++
	return nil
}

type fakeStreamPlatform struct {
	*fakePlatform
	enabled bool
	sink    *fakeSink
}

func newFakeStreamPlatform(enabled bool) *fakeStreamPlatform {
	return &fakeStreamPlatform{fakePlatform: &fakePlatform{name: "telegram"}, enabled: enabled}
}

func (f *fakeStreamPlatform) StartStream(_ context.Context, _ string) (StreamSink, bool) {
	if !f.enabled {
		return nil, false
	}
	f.sink = &fakeSink{}
	return f.sink, true
}

func TestDispatchStreaming(t *testing.T) {
	h := &streamHandlerStub{deltas: []string{"你", "好"}, reply: "你好"}
	g := newTestGateway(h)
	p := newFakeStreamPlatform(true)

	g.dispatch(context.Background(), p, "", Inbound{ChannelID: "42", UserID: "7", Text: "hi"})

	h.mu.Lock()
	calls, used := h.calls, h.usedStream
	h.mu.Unlock()
	if !used || len(calls) != 1 || calls[0].conv != "telegram:42" {
		t.Fatalf("calls = %+v, usedStream=%v", calls, used)
	}
	if p.sink == nil {
		t.Fatal("sink was not created")
	}
	if len(p.sink.updates) != 2 || p.sink.updates[0] != "你" || p.sink.updates[1] != "你好" {
		t.Errorf("sink updates = %q", p.sink.updates)
	}
	if p.sink.final != "你好" || p.sink.closes != 1 {
		t.Errorf("sink final = %q closes=%d", p.sink.final, p.sink.closes)
	}
	if sent := p.messages(); len(sent) != 0 {
		t.Errorf("streamed reply must not also be sent as a plain message: %+v", sent)
	}
}

func TestDispatchStreamingDisabledFallsBackToPlain(t *testing.T) {
	h := &streamHandlerStub{reply: "完整回复"}
	g := newTestGateway(h)
	p := newFakeStreamPlatform(false)

	g.dispatch(context.Background(), p, "", Inbound{ChannelID: "42", Text: "hi"})

	h.mu.Lock()
	used := h.usedStream
	calls := len(h.calls)
	h.mu.Unlock()
	if used || calls != 1 {
		t.Fatalf("expected non-streaming path, usedStream=%v calls=%d", used, calls)
	}
	if sent := p.messages(); len(sent) != 1 || sent[0].text != "完整回复" {
		t.Errorf("sent = %+v", sent)
	}
}

func TestDispatchStreamingErrorSendsFallback(t *testing.T) {
	h := &streamHandlerStub{err: errors.New("boom")}
	g := newTestGateway(h)
	p := newFakeStreamPlatform(true)

	g.dispatch(context.Background(), p, "", Inbound{ChannelID: "42", Text: "hi"})

	if p.sink == nil || p.sink.closes != 1 || !strings.Contains(p.sink.final, "抱歉") {
		t.Fatalf("sink = %+v, want fallback close", p.sink)
	}
}

func TestDispatchPassesTurnContext(t *testing.T) {
	h := &streamHandlerStub{reply: "ok"}
	g := newTestGateway(h)

	// Explicit bot name.
	g.dispatch(context.Background(), &fakePlatform{name: "telegram"}, "mybot",
		Inbound{ChannelID: "42", UserID: "7", Text: "hi"})
	h.mu.Lock()
	if !h.hasTurn || h.lastTurn.BotName != "mybot" || h.lastTurn.Platform != "telegram" || h.lastTurn.ChannelID != "42" || h.lastTurn.UserID != "7" || h.lastTurn.ConvID != "telegram:42" {
		t.Errorf("turn = %+v (has=%v)", h.lastTurn, h.hasTurn)
	}
	h.mu.Unlock()

	// Empty bot name resolves to the default bot.
	h2 := &streamHandlerStub{reply: "ok"}
	g2 := newTestGateway(h2)
	g2.dispatch(context.Background(), &fakePlatform{name: "telegram"}, "", Inbound{ChannelID: "42", Text: "hi"})
	h2.mu.Lock()
	if h2.lastTurn.BotName != "helper" {
		t.Errorf("default bot in turn = %q, want helper", h2.lastTurn.BotName)
	}
	h2.mu.Unlock()
}

func TestHTTPChatStream(t *testing.T) {
	h := &streamHandlerStub{deltas: []string{"你", "好"}, reply: "你好"}
	srv := NewHTTPServer(h, HTTPServerOptions{Logger: discardLogger()})

	req := httptest.NewRequest(http.MethodPost, "/api/chat/stream", strings.NewReader(`{"session_id":"s1","text":"hi"}`))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Errorf("content-type = %q", ct)
	}

	var frames []map[string]any
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data:")), &m); err != nil {
			t.Fatalf("bad sse frame %q: %v", line, err)
		}
		frames = append(frames, m)
	}
	if len(frames) != 3 {
		t.Fatalf("frames = %v", frames)
	}
	if frames[0]["delta"] != "你" || frames[1]["delta"] != "好" {
		t.Errorf("delta frames = %v", frames[:2])
	}
	if frames[2]["done"] != true || frames[2]["reply"] != "你好" {
		t.Errorf("done frame = %v", frames[2])
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.calls) != 1 || h.calls[0].bot != "helper" || h.calls[0].conv != "http:s1" {
		t.Errorf("calls = %+v", h.calls)
	}
}

func TestHTTPChatStreamError(t *testing.T) {
	h := &streamHandlerStub{err: errors.New("upstream down")}
	srv := NewHTTPServer(h, HTTPServerOptions{Logger: discardLogger()})
	req := httptest.NewRequest(http.MethodPost, "/api/chat/stream", strings.NewReader(`{"text":"hi"}`))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("body = %s, want error frame", rec.Body.String())
	}
}

type listerHandler struct {
	*stubHandler
	bots     []BotInfo
	sessions []SessionSummary
}

func (l *listerHandler) ListBots() []BotInfo { return l.bots }

func (l *listerHandler) ListSessions(string) ([]SessionSummary, error) { return l.sessions, nil }

func TestHTTPBotsAndSessions(t *testing.T) {
	lh := &listerHandler{
		stubHandler: &stubHandler{},
		bots:        []BotInfo{{Name: "helper", Model: "m", Tools: []string{"web_fetch"}, Default: true}},
		sessions:    []SessionSummary{{ID: "telegram:42", Messages: 2}},
	}
	srv := NewHTTPServer(lh, HTTPServerOptions{Logger: discardLogger()})

	req := httptest.NewRequest(http.MethodGet, "/api/bots", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/bots status = %d", rec.Code)
	}
	var botsBody struct {
		Bots       []BotInfo `json:"bots"`
		DefaultBot string    `json:"default_bot"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &botsBody); err != nil {
		t.Fatal(err)
	}
	if len(botsBody.Bots) != 1 || botsBody.Bots[0].Name != "helper" || botsBody.DefaultBot != "helper" {
		t.Errorf("bots = %+v", botsBody)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/sessions?bot=helper", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	var sessBody struct {
		Sessions []SessionSummary `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sessBody); err != nil {
		t.Fatal(err)
	}
	if len(sessBody.Sessions) != 1 || sessBody.Sessions[0].ID != "telegram:42" {
		t.Errorf("sessions = %+v", sessBody)
	}

	// A handler without the optional listers yields empty arrays, not errors.
	plain := NewHTTPServer(&stubHandler{}, HTTPServerOptions{Logger: discardLogger()})
	rec = httptest.NewRecorder()
	plain.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/bots", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"bots":[]`) {
		t.Errorf("plain /api/bots = %d %s", rec.Code, rec.Body.String())
	}
}

func TestHTTPUI(t *testing.T) {
	srv := NewHTTPServer(&stubHandler{}, HTTPServerOptions{EnableUI: true, Logger: discardLogger()})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"<!doctype html>", `id="root"`, "/assets/", "manifest.webmanifest"} {
		if !strings.Contains(body, want) {
			t.Errorf("UI index missing %q", want)
		}
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("index content-type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("index cache-control = %q", cc)
	}

	// Locate the hashed JS bundle and check it carries the client routes.
	m := regexp.MustCompile(`src="(/assets/[^"]+\.js)"`).FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("index does not reference a JS bundle: %s", body)
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, m[1], nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("asset status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("asset content-type = %q", ct)
	}
	js := rec.Body.String()
	for _, want := range []string{"/api/chat/stream", "/api/bots", "/api/approvals", "/api/media/"} {
		if !strings.Contains(js, want) {
			t.Errorf("JS bundle missing %q", want)
		}
	}

	// Extension-less unknown paths fall back to the SPA shell.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="root"`) {
		t.Errorf("SPA fallback = %d", rec.Code)
	}
	// Missing static assets still 404.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/missing.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing asset status = %d, want 404", rec.Code)
	}

	disabled := NewHTTPServer(&stubHandler{}, HTTPServerOptions{Logger: discardLogger()})
	rec = httptest.NewRecorder()
	disabled.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("UI disabled status = %d, want 404", rec.Code)
	}
}
