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

func TestSplitText(t *testing.T) {
	t.Run("fits in one chunk", func(t *testing.T) {
		got := splitText("short", 100)
		if len(got) != 1 || got[0] != "short" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("prefers newline boundary", func(t *testing.T) {
		text := strings.Repeat("a", 25) + "\n" + strings.Repeat("b", 25)
		chunks := splitText(text, 30)
		if len(chunks) != 2 {
			t.Fatalf("got %d chunks: %q", len(chunks), chunks)
		}
		if chunks[0] != strings.Repeat("a", 25) || chunks[1] != strings.Repeat("b", 25) {
			t.Errorf("chunks = %q", chunks)
		}
	})

	t.Run("hard splits long lines by rune", func(t *testing.T) {
		chunks := splitText(strings.Repeat("汉", 10), 4)
		if len(chunks) != 3 {
			t.Fatalf("got %d chunks", len(chunks))
		}
		total := 0
		for _, c := range chunks {
			n := len([]rune(c))
			if n > 4 || n == 0 {
				t.Errorf("chunk %q has %d runes", c, n)
			}
			total += n
		}
		if total != 10 {
			t.Errorf("total runes = %d, want 10", total)
		}
	})
}

func newTestTelegram(t *testing.T, opts TelegramOptions) *Telegram {
	t.Helper()
	if opts.Token == "" {
		opts.Token = "test-token"
	}
	tg := NewTelegram(opts)
	tg.botID = 99
	tg.username = "MyBot"
	return tg
}

func TestToInboundPrivateAndFilters(t *testing.T) {
	tg := newTestTelegram(t, TelegramOptions{AllowGroups: true, AllowedUsers: []string{"@Alice", "123"}})

	private := &tgMessage{
		MessageID: 1,
		From:      &tgUser{ID: 555, UserName: "alice"},
		Chat:      tgChat{ID: 555, Type: "private"},
		Text:      "hi",
	}
	in, ok := tg.toInbound(private)
	if !ok {
		t.Fatal("allowed private message should pass")
	}
	if in.Platform != "telegram" || in.ChannelID != "555" || in.UserID != "555" || !in.Mentioned || in.IsGroup {
		t.Errorf("inbound = %+v", in)
	}

	// Not in the allow list.
	private.From = &tgUser{ID: 556, UserName: "bob"}
	if _, ok := tg.toInbound(private); ok {
		t.Error("user outside allowed_users should be dropped")
	}

	// Allowed by numeric ID.
	private.From = &tgUser{ID: 123, UserName: "bob"}
	if _, ok := tg.toInbound(private); !ok {
		t.Error("user allowed by id should pass")
	}

	// Bot senders are ignored.
	private.From = &tgUser{ID: 123, IsBot: true}
	if _, ok := tg.toInbound(private); ok {
		t.Error("messages from bots should be dropped")
	}

	// Non-text messages are dropped in V1.
	photo := &tgMessage{From: &tgUser{ID: 555, UserName: "alice"}, Chat: tgChat{ID: 555, Type: "private"}}
	if _, ok := tg.toInbound(photo); ok {
		t.Error("message without text or caption should be dropped")
	}

	// Caption is used when Text is empty.
	photo.Caption = "看看这个"
	if in, ok := tg.toInbound(photo); !ok || in.Text != "看看这个" {
		t.Errorf("caption fallback: ok=%v in=%+v", ok, in)
	}
}

func TestToInboundGroupMentions(t *testing.T) {
	tg := newTestTelegram(t, TelegramOptions{AllowGroups: true})

	group := func() *tgMessage {
		return &tgMessage{
			MessageID: 10,
			From:      &tgUser{ID: 555, UserName: "alice"},
			Chat:      tgChat{ID: -1001, Type: "supergroup"},
			Text:      "hello everyone",
		}
	}

	// Plain group chatter: passes the adapter but is not marked mentioned.
	in, ok := tg.toInbound(group())
	if !ok {
		t.Fatal("group message should pass adapter when groups are allowed")
	}
	if !in.IsGroup || in.Mentioned {
		t.Errorf("inbound = %+v, want group & not mentioned", in)
	}

	// @mention entity.
	m := group()
	m.Text = "@mybot 你好"
	m.Entities = []tgEntity{{Type: "mention"}}
	if in, _ := tg.toInbound(m); !in.Mentioned {
		t.Error("@mention should set Mentioned")
	}

	// Mention of a different bot does not count.
	m = group()
	m.Text = "@otherbot hi"
	m.Entities = []tgEntity{{Type: "mention"}}
	if in, _ := tg.toInbound(m); in.Mentioned {
		t.Error("mention of another user should not set Mentioned")
	}

	// /command@mybot.
	m = group()
	m.Text = "/new@mybot"
	m.Entities = []tgEntity{{Type: "bot_command"}}
	if in, _ := tg.toInbound(m); !in.Mentioned {
		t.Error("bot_command with @username should set Mentioned")
	}

	// Reply to one of the bot's messages.
	m = group()
	m.Text = "yes"
	m.ReplyToMessage = &tgMessage{From: &tgUser{ID: 99}}
	if in, _ := tg.toInbound(m); !in.Mentioned {
		t.Error("reply to bot message should set Mentioned")
	}

	// Reply to someone else does not count.
	m.ReplyToMessage = &tgMessage{From: &tgUser{ID: 1000}}
	if in, _ := tg.toInbound(m); in.Mentioned {
		t.Error("reply to another user should not set Mentioned")
	}
}

func TestGroupDisabledByDefault(t *testing.T) {
	tg := newTestTelegram(t, TelegramOptions{})
	m := &tgMessage{
		From: &tgUser{ID: 555, UserName: "alice"},
		Chat: tgChat{ID: -1001, Type: "group"},
		Text: "@mybot hi",
	}
	if _, ok := tg.toInbound(m); ok {
		t.Error("group message should be dropped when AllowGroups is false")
	}
}

func TestTelegramSendAndAPIError(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var bodies []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, body)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true,"result":{"id":42,"username":"testbot"}}`)
	}))
	defer srv.Close()

	tg := NewTelegram(TelegramOptions{Token: "T0KEN", APIBase: srv.URL, HTTPClient: srv.Client()})
	if err := tg.Send(context.Background(), "123", "hello"); err != nil {
		t.Fatalf("Send: %v", err)
	}

	mu.Lock()
	gotPath := paths[0]
	gotBody := bodies[0]
	mu.Unlock()
	if gotPath != "/botT0KEN/sendMessage" {
		t.Errorf("path = %q", gotPath)
	}
	if gotBody["chat_id"] != "123" || gotBody["text"] != "hello" {
		t.Errorf("body = %v", gotBody)
	}

	tg.botID = 0
	tg.username = ""
	me, err := tg.getMe(context.Background())
	if err != nil {
		t.Fatalf("getMe: %v", err)
	}
	if me.ID != 42 || me.UserName != "testbot" {
		t.Errorf("me = %+v", me)
	}
}

func TestTelegramSendSplitsLongText(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	}))
	defer srv.Close()

	tg := NewTelegram(TelegramOptions{Token: "t", APIBase: srv.URL, HTTPClient: srv.Client()})
	if err := tg.Send(context.Background(), "1", strings.Repeat("x", 9000)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 3 {
		t.Fatalf("sent %d requests, want 3 chunks", len(bodies))
	}
	total := 0
	for _, b := range bodies {
		text, _ := b["text"].(string)
		if n := len([]rune(text)); n == 0 || n > telegramSendChunkLen {
			t.Errorf("chunk has %d runes", n)
		}
		total += len([]rune(b["text"].(string)))
	}
	if total != 9000 {
		t.Errorf("total runes = %d, want 9000", total)
	}
}

func TestTelegramAPIErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
	}))
	defer srv.Close()

	tg := NewTelegram(TelegramOptions{Token: "bad", APIBase: srv.URL, HTTPClient: srv.Client()})
	err := tg.Start(context.Background(), func(Inbound) {})
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("Start err = %v, want 401 Unauthorized", err)
	}
}

func TestTelegramStartEmitsAndStops(t *testing.T) {
	var mu sync.Mutex
	updateCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":99,"is_bot":true,"username":"mybot"}}`)
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			mu.Lock()
			updateCalls++
			call := updateCalls
			mu.Unlock()
			if call == 1 {
				_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":5,"message":{"message_id":1,"from":{"id":555,"username":"alice"},"chat":{"id":555,"type":"private"},"text":"ping"}}]}`)
				return
			}
			// Subsequent polls return nothing; the client stays until ctx ends.
			_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
		}
	}))
	defer srv.Close()

	tg := NewTelegram(TelegramOptions{Token: "t", APIBase: srv.URL, HTTPClient: srv.Client()})

	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan Inbound, 1)
	done := make(chan error, 1)
	go func() {
		done <- tg.Start(ctx, func(in Inbound) { got <- in })
	}()

	in := <-got
	if in.Text != "ping" || in.ChannelID != "555" {
		t.Errorf("inbound = %+v", in)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Start returned %v after cancel, want nil", err)
	}
}
