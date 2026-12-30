package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	dingTalkMaxBody   = 1 << 20
	dingTalkSendChunk = 4000
	// dingTalkMaxSkew bounds how far a signed callback timestamp may be from
	// the server clock, preventing replay of old callbacks.
	dingTalkMaxSkew = time.Hour
)

// DingTalkOptions configures the DingTalk outgoing-robot webhook adapter.
type DingTalkOptions struct {
	// Secret, when set, verifies the sign/timestamp callback headers.
	Secret     string
	HTTPClient *http.Client
	Logger     *slog.Logger
}

// DingTalk receives robot callback messages on /webhook/dingtalk and replies
// through the per-message sessionWebhook URL (valid for a limited window
// after each inbound message).
type DingTalk struct {
	opts   DingTalkOptions
	client *http.Client
	log    *slog.Logger
	dedup  *dedupCache

	mu    sync.Mutex
	emit  func(Inbound)
	hooks map[string]dingHook
}

type dingHook struct {
	url       string
	expiresAt time.Time
}

// NewDingTalk builds the adapter.
func NewDingTalk(opts DingTalkOptions) *DingTalk {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &DingTalk{
		opts:   opts,
		client: client,
		log:    logger,
		dedup:  newDedup(1024),
		hooks:  make(map[string]dingHook),
	}
}

func (d *DingTalk) Name() string                { return "dingtalk" }
func (d *DingTalk) Path() string                { return "/webhook/dingtalk" }
func (d *DingTalk) Close() error                { return nil }
func (d *DingTalk) BindEmit(emit func(Inbound)) { d.mu.Lock(); d.emit = emit; d.mu.Unlock() }
func (d *DingTalk) Start(ctx context.Context, _ func(Inbound)) error {
	<-ctx.Done()
	return nil
}

func dingTalkSign(secret, timestamp string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "\n" + secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

type dingCallback struct {
	MsgType string `json:"msgtype"`
	Text    struct {
		Content string `json:"content"`
	} `json:"text"`
	MsgID                     string `json:"msgId"`
	ConversationID            string `json:"conversationId"`
	ConversationType          string `json:"conversationType"`
	SenderID                  string `json:"senderId"`
	SenderNick                string `json:"senderNick"`
	IsInAtList                bool   `json:"isInAtList"`
	SessionWebhook            string `json:"sessionWebhook"`
	SessionWebhookExpiredTime int64  `json:"sessionWebhookExpiredTime"`
}

// HandleRequest implements WebhookHandler.
func (d *DingTalk) HandleRequest(r *http.Request) (int, string, []byte) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, dingTalkMaxBody))
	if err != nil {
		return http.StatusBadRequest, "application/json", jsonBytes(map[string]string{"error": "bad body"})
	}

	if d.opts.Secret != "" {
		ts := strings.TrimSpace(r.Header.Get("timestamp"))
		sign := r.Header.Get("sign")
		ms, err := strconv.ParseInt(ts, 10, 64)
		if ts == "" || err != nil || sign == "" {
			d.log.Warn("dingtalk: missing signature headers")
			return http.StatusUnauthorized, "application/json", jsonBytes(map[string]string{"error": "bad signature"})
		}
		if skew := time.Now().UnixMilli() - ms; skew > dingTalkMaxSkew.Milliseconds() || skew < -dingTalkMaxSkew.Milliseconds() {
			d.log.Warn("dingtalk: timestamp outside allowed window")
			return http.StatusUnauthorized, "application/json", jsonBytes(map[string]string{"error": "stale timestamp"})
		}
		expect := dingTalkSign(d.opts.Secret, ts)
		if subtle.ConstantTimeCompare([]byte(sign), []byte(expect)) != 1 {
			d.log.Warn("dingtalk: signature verification failed")
			return http.StatusUnauthorized, "application/json", jsonBytes(map[string]string{"error": "bad signature"})
		}
	}

	var cb dingCallback
	if err := json.Unmarshal(raw, &cb); err != nil {
		return http.StatusBadRequest, "application/json", jsonBytes(map[string]string{"error": "bad json"})
	}
	if cb.MsgID != "" && d.dedup.SeenBefore(cb.MsgID) {
		return http.StatusOK, "application/json", []byte(`{}`)
	}

	text := strings.TrimSpace(cb.Text.Content)
	if text == "" || cb.ConversationID == "" {
		return http.StatusOK, "application/json", []byte(`{}`)
	}
	isGroup := cb.ConversationType == "2"
	mentioned := !isGroup || cb.IsInAtList

	if cb.SessionWebhook != "" {
		exp := time.Now().Add(90 * time.Minute)
		if cb.SessionWebhookExpiredTime > 0 {
			exp = time.UnixMilli(cb.SessionWebhookExpiredTime)
		}
		d.mu.Lock()
		if len(d.hooks) > 4096 {
			now := time.Now()
			for k, h := range d.hooks {
				if now.After(h.expiresAt) {
					delete(d.hooks, k)
				}
			}
		}
		d.hooks[cb.ConversationID] = dingHook{url: cb.SessionWebhook, expiresAt: exp}
		emit := d.emit
		d.mu.Unlock()

		if emit != nil {
			emit(Inbound{
				ID:         cb.MsgID,
				Platform:   "dingtalk",
				ChannelID:  cb.ConversationID,
				UserID:     cb.SenderID,
				UserName:   cb.SenderNick,
				Text:       text,
				IsGroup:    isGroup,
				Mentioned:  mentioned,
				ReceivedAt: time.Now(),
			})
		}
	}
	return http.StatusOK, "application/json", []byte(`{}`)
}

// Send posts to the stored sessionWebhook of the conversation.
func (d *DingTalk) Send(ctx context.Context, channelID, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	d.mu.Lock()
	hook, ok := d.hooks[channelID]
	d.mu.Unlock()
	if !ok || hook.url == "" {
		return fmt.Errorf("dingtalk: no session webhook for conversation %q (replies are only possible within the session window)", channelID)
	}
	if time.Now().After(hook.expiresAt) {
		return fmt.Errorf("dingtalk: session webhook expired; wait for the user's next message")
	}

	for _, chunk := range splitText(text, dingTalkSendChunk) {
		payload, _ := json.Marshal(map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": chunk},
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook.url, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := d.client.Do(req)
		if err != nil {
			return fmt.Errorf("dingtalk send: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		var out struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		_ = json.Unmarshal(body, &out)
		if resp.StatusCode/100 != 2 || out.ErrCode != 0 {
			return fmt.Errorf("dingtalk send: http %d errcode %d: %s", resp.StatusCode, out.ErrCode, out.ErrMsg)
		}
	}
	return nil
}
