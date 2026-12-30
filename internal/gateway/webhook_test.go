package gateway

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func feishuEncryptForTest(t *testing.T, plain, key string) string {
	t.Helper()
	k := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	padded := append([]byte(plain), bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, aes.BlockSize+len(padded))
	copy(out, iv)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out[aes.BlockSize:], padded)
	return base64.StdEncoding.EncodeToString(out)
}

func feishuMsgEvent(eventID, chatID, chatType, text string) string {
	content, _ := json.Marshal(map[string]string{"text": text})
	return fmt.Sprintf(`{
		"schema": "2.0",
		"header": {"event_id": %q, "event_type": "im.message.receive_v1", "token": "tok"},
		"event": {
			"sender": {"sender_id": {"open_id": "ou_user"}, "sender_type": "user"},
			"message": {
				"message_id": "om_1", "chat_id": %q, "chat_type": %q, "message_type": "text",
				"content": %q,
				"mentions": [{"key": "@_user_1", "name": "bot", "id": {"open_id": "ou_bot"}}]
			}
		}
	}`, eventID, chatID, chatType, string(content))
}

func TestFeishuHandshakeEventAndDedup(t *testing.T) {
	f := NewFeishu(FeishuOptions{AppID: "a", AppSecret: "s", VerificationToken: "tok", Logger: discardLogger()})
	var mu sync.Mutex
	var got []Inbound
	f.BindEmit(func(in Inbound) {
		mu.Lock()
		got = append(got, in)
		mu.Unlock()
	})
	handle := func(body string) (int, string, string) {
		req := httptest.NewRequest(http.MethodPost, "/webhook/feishu", strings.NewReader(body))
		status, ct, b := f.HandleRequest(req)
		return status, ct, string(b)
	}
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(got)
	}

	// Handshake.
	status, ct, body := handle(`{"type":"url_verification","challenge":"ch-1","token":"tok"}`)
	if status != http.StatusOK || !strings.Contains(body, `"ch-1"`) || !strings.Contains(ct, "json") {
		t.Fatalf("handshake: %d %s %s", status, ct, body)
	}
	// Wrong verification token.
	if status, _, _ := handle(`{"type":"url_verification","challenge":"x","token":"bad"}`); status != http.StatusUnauthorized {
		t.Errorf("bad token status = %d, want 401", status)
	}

	// Group text message with a mention placeholder.
	event := feishuMsgEvent("ev1", "oc_1", "group", "@_user_1 你好")
	if status, _, _ := handle(event); status != http.StatusOK {
		t.Fatalf("event status = %d", status)
	}
	if count() != 1 {
		t.Fatalf("emitted %d events, want 1", count())
	}
	mu.Lock()
	in := got[0]
	mu.Unlock()
	if in.Platform != "feishu" || in.ChannelID != "oc_1" || in.UserID != "ou_user" || in.Text != "你好" || !in.IsGroup || !in.Mentioned {
		t.Errorf("inbound = %+v", in)
	}

	// Platform retry with the same event_id is ignored.
	handle(event)
	if count() != 1 {
		t.Errorf("duplicate event emitted again: %d", count())
	}

	// p2p message.
	handle(feishuMsgEvent("ev2", "oc_p2p", "p2p", "hi"))
	if count() != 2 {
		t.Fatalf("emitted %d events, want 2", count())
	}
	mu.Lock()
	in = got[1]
	mu.Unlock()
	if in.IsGroup || !in.Mentioned || in.Text != "hi" {
		t.Errorf("p2p inbound = %+v", in)
	}

	// Non-text messages are ignored.
	img := `{"schema":"2.0","header":{"event_id":"ev3","event_type":"im.message.receive_v1","token":"tok"},"event":{"sender":{"sender_id":{"open_id":"ou_user"},"sender_type":"user"},"message":{"message_id":"om_3","chat_id":"oc_1","chat_type":"p2p","message_type":"image","content":"{}"}}}`
	handle(img)
	if count() != 2 {
		t.Errorf("image message should be ignored, count=%d", count())
	}
}

func TestFeishuAllowedUsersAndEncryption(t *testing.T) {
	f := NewFeishu(FeishuOptions{AppID: "a", AppSecret: "s", VerificationToken: "tok", EncryptKey: "enc-key", AllowedUsers: []string{"ou_other"}, Logger: discardLogger()})
	var mu sync.Mutex
	emitted := 0
	f.BindEmit(func(Inbound) { mu.Lock(); emitted++; mu.Unlock() })

	plain := feishuMsgEvent("ev-enc", "oc_1", "p2p", "hello")
	wrapped, _ := json.Marshal(map[string]string{"encrypt": feishuEncryptForTest(t, plain, "enc-key")})
	req := httptest.NewRequest(http.MethodPost, "/webhook/feishu", bytes.NewReader(wrapped))
	status, _, _ := f.HandleRequest(req)
	if status != http.StatusOK {
		t.Fatalf("encrypted event status = %d", status)
	}
	if emitted != 0 {
		t.Errorf("user outside allowed_users should be dropped, emitted=%d", emitted)
	}

	// Same encrypted payload from an allowed user (new event id so dedup does not drop it).
	plainAllowed := strings.Replace(strings.Replace(plain, "ou_user", "ou_other", 1), `"ev-enc"`, `"ev-enc-2"`, 1)
	wrapped, _ = json.Marshal(map[string]string{"encrypt": feishuEncryptForTest(t, plainAllowed, "enc-key")})
	req = httptest.NewRequest(http.MethodPost, "/webhook/feishu", bytes.NewReader(wrapped))
	if status, _, _ := f.HandleRequest(req); status != http.StatusOK {
		t.Fatalf("allowed encrypted event status = %d", status)
	}
	if emitted != 1 {
		t.Errorf("allowed user should be emitted, emitted=%d", emitted)
	}

	// Encrypted payload with no encrypt_key configured must be rejected.
	f2 := NewFeishu(FeishuOptions{AppID: "a", AppSecret: "s", Logger: discardLogger()})
	req = httptest.NewRequest(http.MethodPost, "/webhook/feishu", bytes.NewReader(wrapped))
	if status, _, _ := f2.HandleRequest(req); status != http.StatusBadRequest {
		t.Errorf("missing encrypt_key status = %d, want 400", status)
	}
}

func TestFeishuSend(t *testing.T) {
	var mu sync.Mutex
	tokenCalls := 0
	var sentBody map[string]string
	var gotAuth, gotQuery string

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			tokenCalls++
			_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"t-1","expire":7200}`)
		case "/open-apis/im/v1/messages":
			gotAuth = r.Header.Get("Authorization")
			gotQuery = r.URL.RawQuery
			_ = json.NewDecoder(r.Body).Decode(&sentBody)
			_, _ = io.WriteString(w, `{"code":0,"msg":"ok"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()

	f := NewFeishu(FeishuOptions{AppID: "a", AppSecret: "s", APIBase: api.URL, HTTPClient: api.Client(), Logger: discardLogger()})
	if err := f.Send(context.Background(), "oc_1", "你好"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if err := f.Send(context.Background(), "oc_1", "again"); err != nil {
		t.Fatalf("Send 2: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if tokenCalls != 1 {
		t.Errorf("token endpoint called %d times, want 1 (cached)", tokenCalls)
	}
	if gotAuth != "Bearer t-1" || !strings.Contains(gotQuery, "receive_id_type=chat_id") {
		t.Errorf("auth=%q query=%q", gotAuth, gotQuery)
	}
	if sentBody["receive_id"] != "oc_1" || sentBody["msg_type"] != "text" || !strings.Contains(sentBody["content"], "again") {
		t.Errorf("sent body = %v", sentBody)
	}

	// Upstream API error surfaces.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"t-2","expire":7200}`)
			return
		}
		_, _ = io.WriteString(w, `{"code":230001,"msg":"bad request"}`)
	}))
	defer bad.Close()
	f2 := NewFeishu(FeishuOptions{AppID: "a", AppSecret: "s", APIBase: bad.URL, HTTPClient: bad.Client(), Logger: discardLogger()})
	if err := f2.Send(context.Background(), "oc_1", "x"); err == nil || !strings.Contains(err.Error(), "230001") {
		t.Errorf("Send error = %v", err)
	}
}

func signSlackTest(secret string, body []byte) (ts, sig string) {
	ts = strconv.FormatInt(time.Now().Unix(), 10)
	return ts, slackSignature(secret, ts, body)
}

func slackRequest(body string, ts, sig string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/webhook/slack", strings.NewReader(body))
	if ts != "" {
		req.Header.Set("X-Slack-Request-Timestamp", ts)
	}
	if sig != "" {
		req.Header.Set("X-Slack-Signature", sig)
	}
	return req
}

func TestSlackVerifyAndEvents(t *testing.T) {
	s := NewSlack(SlackOptions{BotToken: "xoxb", SigningSecret: "sec", Logger: discardLogger()})
	var mu sync.Mutex
	var got []Inbound
	s.BindEmit(func(in Inbound) {
		mu.Lock()
		got = append(got, in)
		mu.Unlock()
	})
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(got) }

	// Unsigned request rejected.
	if status, _, _ := s.HandleRequest(slackRequest(`{"type":"url_verification","challenge":"c"}`, "", "")); status != http.StatusUnauthorized {
		t.Errorf("unsigned status = %d, want 401", status)
	}

	// url_verification with a valid signature echoes the challenge.
	body := `{"type":"url_verification","challenge":"chal"}`
	ts, sig := signSlackTest("sec", []byte(body))
	status, ct, resp := s.HandleRequest(slackRequest(body, ts, sig))
	if status != http.StatusOK || string(resp) != "chal" || !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("verification: %d %s %q", status, ct, resp)
	}

	// Bad signature and stale timestamp are rejected.
	if status, _, _ := s.HandleRequest(slackRequest(body, ts, "v0=deadbeef")); status != http.StatusUnauthorized {
		t.Errorf("bad signature status = %d", status)
	}
	oldTs := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
	if status, _, _ := s.HandleRequest(slackRequest(body, oldTs, slackSignature("sec", oldTs, []byte(body)))); status != http.StatusUnauthorized {
		t.Errorf("stale status = %d", status)
	}

	signed := func(b string) (int, string, []byte) {
		ts, sig := signSlackTest("sec", []byte(b))
		return s.HandleRequest(slackRequest(b, ts, sig))
	}

	// app_mention: strip the bot mention, mark as group.
	mention := `{"type":"event_callback","event_id":"Ev1","event":{"type":"app_mention","channel":"C1","user":"U1","text":"<@UBOT> hello there","ts":"111.222"}}`
	if status, _, _ := signed(mention); status != http.StatusOK {
		t.Fatalf("mention status = %d", status)
	}
	if count() != 1 {
		t.Fatalf("emitted %d, want 1", count())
	}
	mu.Lock()
	in := got[0]
	mu.Unlock()
	if in.Platform != "slack" || in.ChannelID != "C1" || in.UserID != "U1" || in.Text != "hello there" || !in.IsGroup || !in.Mentioned {
		t.Errorf("mention inbound = %+v", in)
	}

	// Slack also sends a message event for the same mention; must be deduped.
	dup := `{"type":"event_callback","event_id":"Ev2","event":{"type":"message","channel":"C1","channel_type":"channel","user":"U1","text":"<@UBOT> hello there","ts":"111.222"}}`
	signed(dup)
	if count() != 1 {
		t.Errorf("duplicate mention emitted again: %d", count())
	}

	// DM message.
	dm := `{"type":"event_callback","event_id":"Ev3","event":{"type":"message","channel":"D1","channel_type":"im","user":"U2","text":"hi &amp; bye","ts":"222.333"}}`
	signed(dm)
	if count() != 2 {
		t.Fatalf("emitted %d, want 2", count())
	}
	mu.Lock()
	in = got[1]
	mu.Unlock()
	if in.IsGroup || !in.Mentioned || in.ChannelID != "D1" || in.Text != "hi & bye" {
		t.Errorf("dm inbound = %+v", in)
	}

	// Bot messages and edits are ignored.
	signed(`{"type":"event_callback","event_id":"Ev4","event":{"type":"message","channel":"D1","channel_type":"im","user":"U2","text":"x","ts":"333.444","bot_id":"B1"}}`)
	signed(`{"type":"event_callback","event_id":"Ev5","event":{"type":"message","channel":"D1","channel_type":"im","user":"U2","text":"x","ts":"444.555","subtype":"message_changed"}}`)
	if count() != 2 {
		t.Errorf("bot/edited messages should be ignored, count=%d", count())
	}

	// Allowlist filters users.
	s2 := NewSlack(SlackOptions{BotToken: "x", SigningSecret: "sec", AllowedUsers: []string{"U9"}, Logger: discardLogger()})
	s2.BindEmit(func(Inbound) { t.Error("unexpected emit for non-allowed user") })
	ts2, sig2 := signSlackTest("sec", []byte(dm))
	s2.HandleRequest(slackRequest(dm, ts2, sig2))
}

func TestSlackSend(t *testing.T) {
	var mu sync.Mutex
	var gotAuth, gotChannel, gotText string
	fail := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/api/chat.postMessage" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotChannel, gotText = body["channel"], body["text"]
		if fail {
			_, _ = io.WriteString(w, `{"ok":false,"error":"not_in_channel"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer api.Close()

	s := NewSlack(SlackOptions{BotToken: "xoxb-1", APIBase: api.URL, HTTPClient: api.Client(), Logger: discardLogger()})
	if err := s.Send(context.Background(), "C1", "hello"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	mu.Lock()
	if gotAuth != "Bearer xoxb-1" || gotChannel != "C1" || gotText != "hello" {
		t.Errorf("auth=%q channel=%q text=%q", gotAuth, gotChannel, gotText)
	}
	fail = true
	mu.Unlock()
	if err := s.Send(context.Background(), "C1", "hello"); err == nil || !strings.Contains(err.Error(), "not_in_channel") {
		t.Errorf("Send error = %v", err)
	}
}

func TestDingTalkCallbackSignAndSend(t *testing.T) {
	var mu sync.Mutex
	var hookBodies []map[string]any
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		hookBodies = append(hookBodies, body)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok"}`)
	}))
	defer hookSrv.Close()

	d := NewDingTalk(DingTalkOptions{Secret: "dsec", Logger: discardLogger()})
	var emu sync.Mutex
	var got []Inbound
	d.BindEmit(func(in Inbound) { emu.Lock(); got = append(got, in); emu.Unlock() })

	payload := fmt.Sprintf(`{"msgtype":"text","text":{"content":"你好"},"msgId":"m1","conversationId":"cid1","conversationType":"2","senderId":"s1","senderNick":"张三","isInAtList":true,"sessionWebhook":%q,"sessionWebhookExpiredTime":%d}`,
		hookSrv.URL+"/hook", time.Now().Add(time.Hour).UnixMilli())

	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	doAt := func(timestamp, body, sign string) (int, string, []byte) {
		req := httptest.NewRequest(http.MethodPost, "/webhook/dingtalk", strings.NewReader(body))
		if sign != "" {
			req.Header.Set("timestamp", timestamp)
			req.Header.Set("sign", sign)
		}
		return d.HandleRequest(req)
	}
	do := func(body, sign string) (int, string, []byte) {
		return doAt(ts, body, sign)
	}
	goodSign := dingTalkSign("dsec", ts)

	// Missing / wrong signature rejected when secret is configured.
	if status, _, _ := do(payload, ""); status != http.StatusUnauthorized {
		t.Errorf("missing sign status = %d", status)
	}
	if status, _, _ := do(payload, "bad"); status != http.StatusUnauthorized {
		t.Errorf("bad sign status = %d", status)
	}
	// A correctly signed but stale timestamp is rejected (replay protection).
	oldTS := strconv.FormatInt(time.Now().Add(-2*time.Hour).UnixMilli(), 10)
	if status, _, _ := doAt(oldTS, payload, dingTalkSign("dsec", oldTS)); status != http.StatusUnauthorized {
		t.Errorf("stale timestamp status = %d, want 401", status)
	}
	if status, _, _ := doAt("not-a-number", payload, goodSign); status != http.StatusUnauthorized {
		t.Errorf("bad timestamp status = %d, want 401", status)
	}

	if status, _, _ := do(payload, goodSign); status != http.StatusOK {
		t.Fatalf("callback status = %d", status)
	}
	if len(got) != 1 {
		t.Fatalf("emitted %d, want 1", len(got))
	}
	in := got[0]
	if in.Platform != "dingtalk" || in.ChannelID != "cid1" || in.UserID != "s1" || in.Text != "你好" || !in.IsGroup || !in.Mentioned {
		t.Errorf("inbound = %+v", in)
	}

	// Duplicate msgId is ignored.
	do(payload, goodSign)
	if len(got) != 1 {
		t.Errorf("duplicate emitted: %d", len(got))
	}

	// Reply goes to the stored sessionWebhook.
	if err := d.Send(context.Background(), "cid1", "收到"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	mu.Lock()
	if len(hookBodies) != 1 {
		t.Fatalf("hook calls = %d, want 1", len(hookBodies))
	}
	text, _ := hookBodies[0]["text"].(map[string]any)
	if hookBodies[0]["msgtype"] != "text" || text["content"] != "收到" {
		t.Errorf("hook body = %v", hookBodies[0])
	}
	mu.Unlock()

	if err := d.Send(context.Background(), "cid-unknown", "x"); err == nil || !strings.Contains(err.Error(), "no session webhook") {
		t.Errorf("unknown conversation err = %v", err)
	}
}

func TestWebhookServerRoutes(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	f := NewFeishu(FeishuOptions{AppID: "a", AppSecret: "s", Logger: discardLogger()})
	srv := newWebhookServer(addr, []WebhookHandler{f}, discardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Start(ctx) }()

	client := &http.Client{Timeout: 2 * time.Second}
	var resp *http.Response
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err = client.Post("http://"+addr+"/webhook/feishu", "application/json", strings.NewReader(`{"type":"url_verification","challenge":"c1"}`))
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		cancel()
		t.Fatalf("webhook server did not start: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"c1"`) {
		t.Errorf("response: %d %s", resp.StatusCode, body)
	}

	// Non-POST is rejected.
	getResp, err := client.Get("http://" + addr + "/webhook/feishu")
	if err == nil {
		getResp.Body.Close()
		if getResp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("GET status = %d, want 405", getResp.StatusCode)
		}
	}

	cancel()
	shCtx, stopShut := context.WithTimeout(context.Background(), 2*time.Second)
	_ = srv.Shutdown(shCtx)
	stopShut()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("server returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("webhook server did not stop")
	}
}
