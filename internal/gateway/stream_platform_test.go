package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestSlackStreamingCreateFlushAndUpdate(t *testing.T) {
	var mu sync.Mutex
	var posts []string
	var updates []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/chat.postMessage":
			mu.Lock()
			posts = append(posts, body["text"])
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"111.222"}`)
		case "/api/chat.update":
			mu.Lock()
			updates = append(updates, body)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"111.222"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sl := NewSlack(SlackOptions{BotToken: "xoxb-test", APIBase: srv.URL, HTTPClient: srv.Client(), Stream: true, Logger: discardLogger()})
	sink, ok := sl.StartStream(context.Background(), "C1")
	if !ok {
		t.Fatal("StartStream returned false")
	}
	ctx := context.Background()
	sink.Update(ctx, "你")
	sink.Update(ctx, "你好")
	es, ok := sink.(*editSink)
	if !ok {
		t.Fatalf("sink type = %T", sink)
	}
	es.flush() // simulate a tick
	if err := sink.Close(ctx, "你好世界"); err != nil {
		t.Fatalf("Close: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 1 || posts[0] != "你好" {
		t.Errorf("postMessage calls = %q, want [你好]", posts)
	}
	if len(updates) != 1 || updates[0]["text"] != "你好世界" || updates[0]["ts"] != "111.222" || updates[0]["channel"] != "C1" {
		t.Errorf("chat.update calls = %+v", updates)
	}
}

func TestSlackStreamingFallsBackWhenMessageDeleted(t *testing.T) {
	var mu sync.Mutex
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat.postMessage":
			mu.Lock()
			posts++
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"111.222"}`)
		case "/api/chat.update":
			_, _ = io.WriteString(w, `{"ok":false,"error":"message_not_found"}`)
		}
	}))
	defer srv.Close()

	sl := NewSlack(SlackOptions{BotToken: "x", APIBase: srv.URL, HTTPClient: srv.Client(), Stream: true, Logger: discardLogger()})
	sink, _ := sl.StartStream(context.Background(), "C1")
	ctx := context.Background()
	sink.Update(ctx, "部分")
	sink.(*editSink).flush()
	if err := sink.Close(ctx, "完整回复"); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if posts != 2 {
		t.Errorf("postMessage calls = %d, want 2 (streamed + fallback)", posts)
	}
}

func TestSlackStreamingDisabled(t *testing.T) {
	sl := NewSlack(SlackOptions{BotToken: "x"})
	if _, ok := sl.StartStream(context.Background(), "C1"); ok {
		t.Error("StartStream should return false when stream is disabled")
	}
}

func TestFeishuStreamingCreateFlushAndUpdate(t *testing.T) {
	var mu sync.Mutex
	var created, patched []map[string]string
	var patchPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "tenant_access_token"):
			_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"t-1","expire":7200}`)
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/im/v1/messages"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			created = append(created, body)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"code":0,"data":{"message_id":"om_1"}}`)
		case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/im/v1/messages/"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			patched = append(patched, body)
			patchPath = r.URL.Path
			mu.Unlock()
			_, _ = io.WriteString(w, `{"code":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fs := NewFeishu(FeishuOptions{AppID: "a", AppSecret: "s", APIBase: srv.URL, HTTPClient: srv.Client(), Stream: true, Logger: discardLogger()})
	sink, ok := fs.StartStream(context.Background(), "oc_1")
	if !ok {
		t.Fatal("StartStream returned false")
	}
	ctx := context.Background()
	sink.Update(ctx, "你")
	sink.Update(ctx, "你好")
	sink.(*editSink).flush()
	if err := sink.Close(ctx, "你好世界"); err != nil {
		t.Fatalf("Close: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(created) != 1 || !strings.Contains(created[0]["content"], "你好") {
		t.Errorf("created = %+v", created)
	}
	if len(patched) != 1 || !strings.Contains(patched[0]["content"], "你好世界") || patched[0]["msg_type"] != "text" {
		t.Errorf("patched = %+v", patched)
	}
	if !strings.HasSuffix(patchPath, "/open-apis/im/v1/messages/om_1") {
		t.Errorf("patch path = %q", patchPath)
	}
}

func TestFeishuRefreshesExpiredTokenOnce(t *testing.T) {
	var mu sync.Mutex
	tokenCalls, msgCalls := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "tenant_access_token"):
			mu.Lock()
			tokenCalls++
			n := tokenCalls
			mu.Unlock()
			_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"t-`+string(rune('0'+n))+`","expire":7200}`)
		case strings.Contains(r.URL.Path, "/im/v1/messages"):
			mu.Lock()
			msgCalls++
			n := msgCalls
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"code":99991663,"msg":"token invalid"}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer t-2" {
				t.Errorf("second attempt auth = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"message_id":"om_2"}}`)
		}
	}))
	defer srv.Close()

	fs := NewFeishu(FeishuOptions{AppID: "a", AppSecret: "s", APIBase: srv.URL, HTTPClient: srv.Client(), Logger: discardLogger()})
	if err := fs.Send(context.Background(), "oc_1", "hi"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if tokenCalls != 2 || msgCalls != 2 {
		t.Errorf("tokenCalls=%d msgCalls=%d, want 2/2", tokenCalls, msgCalls)
	}
}

func TestTelegram429Retry(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			_, _ = io.WriteString(w, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 1","parameters":{"retry_after":1}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":7}}`)
	}))
	defer srv.Close()

	tg := NewTelegram(TelegramOptions{Token: "t", APIBase: srv.URL, HTTPClient: srv.Client(), Logger: discardLogger()})
	if err := tg.Send(context.Background(), "42", "hello"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Errorf("calls = %d, want 2 (429 retried once)", calls)
	}
}

func TestTelegramStreamingSink(t *testing.T) {
	var mu sync.Mutex
	var edits []string
	msgs := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			msgs++
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":5}}`)
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if s, ok := body["text"].(string); ok {
				edits = append(edits, s)
			}
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		case strings.HasSuffix(r.URL.Path, "/sendChatAction"):
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	defer srv.Close()

	tg := NewTelegram(TelegramOptions{Token: "t", APIBase: srv.URL, HTTPClient: srv.Client(), Stream: true, Logger: discardLogger()})
	sink, ok := tg.StartStream(context.Background(), "42")
	if !ok {
		t.Fatal("StartStream returned false")
	}
	ctx := context.Background()
	sink.Update(ctx, "部分")
	sink.Update(ctx, "部分内容")
	sink.(*editSink).flush()
	if err := sink.Close(ctx, "最终内容"); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if msgs != 1 {
		t.Errorf("sendMessage calls = %d, want 1", msgs)
	}
	if len(edits) != 1 || edits[0] != "最终内容" {
		t.Errorf("edits = %q", edits)
	}
}
