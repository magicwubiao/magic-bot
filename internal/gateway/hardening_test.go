package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/errs"
)

type richHandler struct {
	*streamHandlerStub
	bots     []BotInfo
	sessions []SessionSummary
	detail   *SessionDetail
	usage    []UsageInfo
}

func (h *richHandler) ListBots() []BotInfo { return h.bots }
func (h *richHandler) ListSessions(string) ([]SessionSummary, error) {
	return h.sessions, nil
}
func (h *richHandler) GetSession(_, id string) (*SessionDetail, error) {
	if h.detail != nil && h.detail.ID == id {
		return h.detail, nil
	}
	return &SessionDetail{SessionSummary: SessionSummary{ID: id}}, nil
}
func (h *richHandler) Usage(string) ([]UsageInfo, error) { return h.usage, nil }

func doRequest(t *testing.T, srv *HTTPServer, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, r)
	return rec
}

// metricValue extracts the floating point value of the sample line that starts
// with prefix (e.g. `name{labels} `).
func metricValue(t *testing.T, text, prefix string) float64 {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, prefix)), 64)
			if err != nil {
				t.Fatalf("bad metric line %q: %v", line, err)
			}
			return v
		}
	}
	return 0
}

func TestHTTPHealthSecurityHeadersMetricsAndStats(t *testing.T) {
	h := &richHandler{
		streamHandlerStub: &streamHandlerStub{reply: "ok"},
		bots:              []BotInfo{{Name: "helper", Model: "m", Default: true}},
		usage:             []UsageInfo{{Bot: "helper", Requests: 3, TotalTokens: 42}},
	}
	srv := NewHTTPServer(h, HTTPServerOptions{Version: "9.9.9", Logger: discardLogger()})

	rec := doRequest(t, srv, http.MethodGet, "/healthz", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "9.9.9") {
		t.Fatalf("healthz = %d %s", rec.Code, rec.Body.String())
	}
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP = %q", csp)
	}
	if rec.Header().Get("X-Request-Id") == "" {
		t.Error("X-Request-Id missing")
	}
	if rid := rec.Header().Get("X-Request-Id"); rid != "" {
		rec2 := doRequest(t, srv, http.MethodGet, "/healthz", "", map[string]string{"X-Request-Id": "trace-123"})
		if got := rec2.Header().Get("X-Request-Id"); got != "trace-123" {
			t.Errorf("request id not echoed: %q", got)
		}
	}

	if rec := doRequest(t, srv, http.MethodGet, "/readyz", "", nil); rec.Code != http.StatusOK {
		t.Errorf("readyz = %d", rec.Code)
	}

	before := doRequest(t, srv, http.MethodGet, "/metrics", "", nil).Body.String()
	if ct := doRequest(t, srv, http.MethodGet, "/metrics", "", nil).Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Errorf("metrics content-type = %q", ct)
	}
	healthPrefix := `magicbot_http_requests_total{method="GET",route="/healthz",status="200"} `
	beforeHealth := metricValue(t, before, healthPrefix)

	for i := 0; i < 2; i++ {
		if rec := doRequest(t, srv, http.MethodPost, "/api/chat", `{"text":"hi"}`, nil); rec.Code != http.StatusOK {
			t.Fatalf("chat = %d %s", rec.Code, rec.Body.String())
		}
		if rec := doRequest(t, srv, http.MethodGet, "/healthz", "", nil); rec.Code != http.StatusOK {
			t.Fatalf("healthz = %d", rec.Code)
		}
	}
	after := doRequest(t, srv, http.MethodGet, "/metrics", "", nil).Body.String()
	if afterHealth := metricValue(t, after, healthPrefix); afterHealth < beforeHealth+2 {
		t.Errorf("healthz metric did not increase: before=%v after=%v", beforeHealth, afterHealth)
	}
	if v := metricValue(t, after, `magicbot_http_requests_total{method="POST",route="/api/chat",status="200"} `); v < 2 {
		t.Errorf("chat metric = %v, want >= 2", v)
	}
	if !strings.Contains(after, "magicbot_http_request_duration_seconds_bucket") {
		t.Error("duration histogram missing from /metrics")
	}

	rec = doRequest(t, srv, http.MethodGet, "/api/stats", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("stats = %d %s", rec.Code, rec.Body.String())
	}
	var stats map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats["version"] != "9.9.9" || stats["bots"] != float64(1) || stats["goroutines"] == nil {
		t.Errorf("stats = %v", stats)
	}
	if _, ok := stats["metrics"].([]any); !ok {
		t.Errorf("stats.metrics missing: %v", stats["metrics"])
	}
	if usage, ok := stats["usage"].([]any); !ok || len(usage) != 1 {
		t.Errorf("stats.usage = %v", stats["usage"])
	}

	rec = doRequest(t, srv, http.MethodGet, "/api/usage?bot=helper", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"total_tokens":42`) {
		t.Errorf("usage = %d %s", rec.Code, rec.Body.String())
	}

	// No UsageReporter: empty list, not an error.
	plain := NewHTTPServer(&stubHandler{}, HTTPServerOptions{Logger: discardLogger()})
	rec = doRequest(t, plain, http.MethodGet, "/api/usage", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"usage":[]`) {
		t.Errorf("plain usage = %d %s", rec.Code, rec.Body.String())
	}
}

func TestHTTPRateLimit(t *testing.T) {
	srv := NewHTTPServer(&stubHandler{reply: "ok"}, HTTPServerOptions{
		Logger:             discardLogger(),
		RateLimitPerMinute: 60,
		RateLimitBurst:     1,
	})
	rec := doRequest(t, srv, http.MethodPost, "/api/chat", `{"text":"one"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("first chat = %d", rec.Code)
	}
	rec = doRequest(t, srv, http.MethodPost, "/api/chat", `{"text":"two"}`, nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second chat = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("Retry-After header missing")
	}
	if !strings.Contains(rec.Body.String(), "rate limit") {
		t.Errorf("body = %s", rec.Body.String())
	}
	// Health checks are never rate limited.
	for i := 0; i < 5; i++ {
		if rec := doRequest(t, srv, http.MethodGet, "/healthz", "", nil); rec.Code != http.StatusOK {
			t.Fatalf("healthz = %d", rec.Code)
		}
	}
}

type panicHandler struct{ *stubHandler }

func (h *panicHandler) Reply(context.Context, string, string, string) (string, error) {
	panic("handler exploded")
}

func TestHTTPPanicRecovery(t *testing.T) {
	srv := NewHTTPServer(&panicHandler{stubHandler: &stubHandler{}}, HTTPServerOptions{Logger: discardLogger()})
	rec := doRequest(t, srv, http.MethodPost, "/api/chat", `{"text":"hi"}`, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "internal server error") {
		t.Errorf("body = %s", rec.Body.String())
	}
	if rec := doRequest(t, srv, http.MethodGet, "/healthz", "", nil); rec.Code != http.StatusOK {
		t.Errorf("server unusable after panic: %d", rec.Code)
	}
}

func TestHTTPBodyLimit(t *testing.T) {
	srv := NewHTTPServer(&stubHandler{reply: "ok"}, HTTPServerOptions{Logger: discardLogger(), MaxBodyBytes: 32})
	body := `{"text":"` + strings.Repeat("x", 100) + `"}`
	rec := doRequest(t, srv, http.MethodPost, "/api/chat", body, nil)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413: %s", rec.Code, rec.Body.String())
	}
}

func TestHTTPErrorMapping(t *testing.T) {
	cases := []struct {
		err        error
		wantStatus int
		wantBody   string
	}{
		{errs.E(errs.Quota, "limit"), http.StatusTooManyRequests, "额度"},
		{errs.E(errs.InputTooLong, "long"), http.StatusRequestEntityTooLarge, "太长"},
		{errs.E(errs.BadRequest, "bad"), http.StatusBadRequest, "请求无效"},
		{errors.New("plain"), http.StatusBadGateway, "抱歉"},
	}
	for _, tc := range cases {
		h := &stubHandler{err: tc.err}
		srv := NewHTTPServer(h, HTTPServerOptions{Logger: discardLogger()})
		rec := doRequest(t, srv, http.MethodPost, "/api/chat", `{"text":"hi"}`, nil)
		if rec.Code != tc.wantStatus || !strings.Contains(rec.Body.String(), tc.wantBody) {
			t.Errorf("%v -> %d %s", tc.err, rec.Code, rec.Body.String())
		}
	}
}

func TestHTTPSessionDetailDeletePagination(t *testing.T) {
	h := &richHandler{
		streamHandlerStub: &streamHandlerStub{reply: "ok"},
		sessions: []SessionSummary{
			{ID: "telegram:1", Messages: 2},
			{ID: "telegram:2", Messages: 4},
			{ID: "telegram:3", Messages: 6},
		},
		detail: &SessionDetail{
			SessionSummary: SessionSummary{ID: "telegram:2", Messages: 2},
			Messages: []SessionMessage{
				{Role: "user", Content: "hi", Time: time.Now()},
				{Role: "assistant", Content: "hello", Time: time.Now()},
			},
		},
	}
	srv := NewHTTPServer(h, HTTPServerOptions{Logger: discardLogger()})

	rec := doRequest(t, srv, http.MethodGet, "/api/sessions?limit=2&offset=1", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("sessions = %d %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Sessions []SessionSummary `json:"sessions"`
		Total    int              `json:"total"`
		Limit    int              `json:"limit"`
		Offset   int              `json:"offset"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || page.Limit != 2 || page.Offset != 1 || len(page.Sessions) != 2 {
		t.Errorf("page = %+v", page)
	}
	if page.Sessions[0].ID != "telegram:2" || page.Sessions[1].ID != "telegram:3" {
		t.Errorf("page ids = %+v", page.Sessions)
	}
	for _, q := range []string{"?limit=0", "?limit=abc", "?offset=-1"} {
		if rec := doRequest(t, srv, http.MethodGet, "/api/sessions"+q, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("sessions%s = %d, want 400", q, rec.Code)
		}
	}

	rec = doRequest(t, srv, http.MethodGet, "/api/sessions/telegram:2", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"content":"hello"`) {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, `"message_count":2`) || !strings.Contains(body, `"messages":[{`) {
		t.Errorf("detail should expose message_count and messages array: %s", body)
	}
	if rec := doRequest(t, srv, http.MethodGet, "/api/sessions/unknown", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown session = %d, want 404", rec.Code)
	}
	if rec := doRequest(t, srv, http.MethodGet, "/api/sessions/", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("empty session id = %d, want 404", rec.Code)
	}

	rec = doRequest(t, srv, http.MethodDelete, "/api/sessions/telegram:2", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	h.mu.Lock()
	resets := append([]string(nil), h.resets...)
	h.mu.Unlock()
	if len(resets) != 1 || resets[0] != "telegram:2" {
		t.Errorf("resets = %v", resets)
	}
	if rec := doRequest(t, srv, http.MethodPost, "/api/sessions/telegram:2", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST session = %d, want 405", rec.Code)
	}

	// Handler without SessionReader: reading one session yields 404.
	plain := NewHTTPServer(&stubHandler{}, HTTPServerOptions{Logger: discardLogger()})
	if rec := doRequest(t, plain, http.MethodGet, "/api/sessions/telegram:2", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("plain detail = %d, want 404", rec.Code)
	}
}

func TestHTTPMetricsAndStatsRequireAuth(t *testing.T) {
	srv := NewHTTPServer(&stubHandler{}, HTTPServerOptions{APIKey: "secret", Logger: discardLogger()})
	for _, path := range []string{"/metrics", "/api/stats", "/api/usage"} {
		if rec := doRequest(t, srv, http.MethodGet, path, "", nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without key = %d, want 401", path, rec.Code)
		}
		if rec := doRequest(t, srv, http.MethodGet, path, "", map[string]string{"Authorization": "Bearer secret"}); rec.Code != http.StatusOK {
			t.Errorf("%s with key = %d, want 200", path, rec.Code)
		}
	}
	if rec := doRequest(t, srv, http.MethodGet, "/readyz", "", nil); rec.Code != http.StatusOK {
		t.Errorf("readyz with auth enabled = %d, want 200", rec.Code)
	}
}

func TestHTTPCORS(t *testing.T) {
	srv := NewHTTPServer(&stubHandler{}, HTTPServerOptions{
		Logger:      discardLogger(),
		EnableUI:    true,
		CORSOrigins: []string{"https://app.example.com"},
	})
	rec := doRequest(t, srv, http.MethodOptions, "/api/chat", "", map[string]string{
		"Origin":                         "https://app.example.com",
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "authorization",
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight = %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Errorf("ACAO = %q", got)
	}
	if !strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Errorf("allow headers = %q", rec.Header().Get("Access-Control-Allow-Headers"))
	}
	rec = doRequest(t, srv, http.MethodGet, "/healthz", "", map[string]string{"Origin": "https://app.example.com"})
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Errorf("simple request ACAO = %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
	rec = doRequest(t, srv, http.MethodGet, "/healthz", "", map[string]string{"Origin": "https://evil.example"})
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("disallowed origin got ACAO: %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestDispatchClassifiedErrorsUseFriendlyMessages(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{errs.E(errs.Quota, "limit"), "额度"},
		{errs.E(errs.InputTooLong, "long"), "太长"},
		{errs.E(errs.RateLimited, "slow"), "频繁"},
		{errors.New("boom"), "抱歉"},
	}
	for _, tc := range cases {
		g := newTestGateway(&stubHandler{err: tc.err})
		p := &fakePlatform{name: "telegram"}
		g.dispatch(context.Background(), p, "", Inbound{ChannelID: "1", Text: "hi"})
		sent := p.messages()
		if len(sent) != 1 || !strings.Contains(sent[0].text, tc.want) {
			t.Errorf("%v: sent = %+v, want %q", tc.err, sent, tc.want)
		}
	}
}

func TestDispatchUserRateLimitDrops(t *testing.T) {
	h := &stubHandler{reply: "ok"}
	g := newTestGateway(h)
	g.SetLimits(0, 3) // burst = 3/3 = 1
	p := &fakePlatform{name: "telegram"}
	ctx := context.Background()

	g.dispatch(ctx, p, "", Inbound{ChannelID: "1", UserID: "u1", Text: "one"})
	g.dispatch(ctx, p, "", Inbound{ChannelID: "1", UserID: "u1", Text: "two"})
	if calls, _ := h.snapshot(); len(calls) != 1 {
		t.Fatalf("calls = %d, want 1 (second dropped)", len(calls))
	}
	// Another user is unaffected.
	g.dispatch(ctx, p, "", Inbound{ChannelID: "1", UserID: "u2", Text: "three"})
	if calls, _ := h.snapshot(); len(calls) != 2 {
		t.Errorf("calls after other user = %d, want 2", len(calls))
	}
}

type blockingHandler struct {
	*stubHandler
	entered chan struct{}
	release chan struct{}
}

func (h *blockingHandler) Reply(ctx context.Context, bot, conv, text string) (string, error) {
	select {
	case h.entered <- struct{}{}:
	default:
	}
	<-h.release
	return h.stubHandler.Reply(ctx, bot, conv, text)
}

func TestDispatchConcurrencyLimitRepliesBusy(t *testing.T) {
	h := &blockingHandler{
		stubHandler: &stubHandler{reply: "hello"},
		entered:     make(chan struct{}, 1),
		release:     make(chan struct{}),
	}
	g := newTestGateway(h)
	g.SetLimits(1, 0)
	g.turnWait = 30 * time.Millisecond
	p1 := &fakePlatform{name: "telegram"}
	p2 := &fakePlatform{name: "telegram"}
	ctx := context.Background()

	done := make(chan struct{})
	go func() {
		g.dispatch(ctx, p1, "", Inbound{ChannelID: "1", UserID: "u1", Text: "first"})
		close(done)
	}()
	<-h.entered

	start := time.Now()
	g.dispatch(ctx, p2, "", Inbound{ChannelID: "2", UserID: "u2", Text: "second"})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("busy reply took too long: %v", elapsed)
	}
	if sent := p2.messages(); len(sent) != 1 || !strings.Contains(sent[0].text, "稍后再试") {
		t.Errorf("p2 sent = %+v, want busy notice", sent)
	}
	close(h.release)
	<-done
	if sent := p1.messages(); len(sent) != 1 || sent[0].text != "hello" {
		t.Errorf("p1 sent = %+v", sent)
	}
	if calls, _ := h.snapshot(); len(calls) != 1 {
		t.Errorf("handler calls = %d, want 1", len(calls))
	}
}

type slowHandler struct{ *stubHandler }

func (h *slowHandler) Reply(ctx context.Context, _, _, _ string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func TestDispatchTurnTimeout(t *testing.T) {
	g := newTestGateway(&slowHandler{stubHandler: &stubHandler{}})
	g.SetTurnTimeout(30 * time.Millisecond)
	p := &fakePlatform{name: "telegram"}
	start := time.Now()
	g.dispatch(context.Background(), p, "", Inbound{ChannelID: "1", Text: "hi"})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("turn timeout not applied: %v", elapsed)
	}
	if sent := p.messages(); len(sent) != 1 || !strings.Contains(sent[0].text, "抱歉") {
		t.Errorf("sent = %+v", sent)
	}
}

func TestStartDispatchRecoversPanic(t *testing.T) {
	g := newTestGateway(&panicHandler{stubHandler: &stubHandler{}})
	g.startDispatch(context.Background(), &fakePlatform{name: "telegram"}, "", Inbound{ChannelID: "1", Text: "hi"})
	done := make(chan struct{})
	go func() {
		g.dispatchWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatch goroutine did not finish after panic")
	}
}

func TestDedupCacheTTLAndEviction(t *testing.T) {
	now := time.Unix(1000, 0)
	d := newDedup(2)
	d.now = func() time.Time { return now }

	if d.SeenBefore("a") {
		t.Fatal("first sight should be false")
	}
	if !d.SeenBefore("a") {
		t.Fatal("second sight within ttl should be true")
	}
	now = now.Add(11 * time.Minute)
	if d.SeenBefore("a") {
		t.Fatal("entry should expire after ttl")
	}
	d.SeenBefore("b")
	d.SeenBefore("c")
	if len(d.seen) > 2 {
		t.Errorf("cache grew past max: %d", len(d.seen))
	}
	if d.SeenBefore("") {
		t.Error("empty key must never dedup")
	}
}

func TestDispatchStreamClassifiedError(t *testing.T) {
	h := &streamHandlerStub{err: errs.E(errs.Quota, "limit")}
	g := newTestGateway(h)
	p := newFakeStreamPlatform(true)
	g.dispatch(context.Background(), p, "", Inbound{ChannelID: "42", Text: "hi"})
	if p.sink == nil || p.sink.closes != 1 || !strings.Contains(p.sink.final, "额度") {
		t.Fatalf("sink = %+v, want quota message", p.sink)
	}
}
