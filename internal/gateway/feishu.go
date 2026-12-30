package gateway

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	defaultFeishuAPIBase = "https://open.feishu.cn"
	feishuMaxBody        = 4 << 20
	feishuSendChunk      = 4000
	feishuMaxImageBytes  = 8 << 20
)

// FeishuOptions configures the Feishu (Lark) event-subscription adapter.
type FeishuOptions struct {
	AppID             string
	AppSecret         string
	VerificationToken string
	EncryptKey        string
	AllowedUsers      []string // open_id list; empty = everyone
	// Stream enables editing the sent message while the model streams.
	Stream bool
	// APIBase overrides https://open.feishu.cn (tests / Lark international).
	APIBase    string
	HTTPClient *http.Client
	Logger     *slog.Logger
}

// Feishu receives im.message.receive_v1 events on /webhook/feishu and replies
// through the Open API with a tenant access token.
type Feishu struct {
	base    string
	opts    FeishuOptions
	client  *http.Client
	log     *slog.Logger
	allowed map[string]struct{}
	dedup   *dedupCache
	stream  bool

	mu   sync.Mutex
	emit func(Inbound)

	tokenMu  sync.Mutex
	token    string
	tokenExp time.Time
}

// NewFeishu builds the adapter.
func NewFeishu(opts FeishuOptions) *Feishu {
	base := strings.TrimRight(strings.TrimSpace(opts.APIBase), "/")
	if base == "" {
		base = defaultFeishuAPIBase
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	allowed := make(map[string]struct{}, len(opts.AllowedUsers))
	for _, u := range opts.AllowedUsers {
		if u = strings.TrimSpace(u); u != "" {
			allowed[u] = struct{}{}
		}
	}
	return &Feishu{
		base:    base,
		opts:    opts,
		client:  client,
		log:     logger,
		allowed: allowed,
		dedup:   newDedup(1024),
		stream:  opts.Stream,
	}
}

func (f *Feishu) Name() string                { return "feishu" }
func (f *Feishu) Path() string                { return "/webhook/feishu" }
func (f *Feishu) Close() error                { return nil }
func (f *Feishu) BindEmit(emit func(Inbound)) { f.mu.Lock(); f.emit = emit; f.mu.Unlock() }
func (f *Feishu) Start(ctx context.Context, _ func(Inbound)) error {
	<-ctx.Done()
	return nil
}

func (f *Feishu) currentEmit() func(Inbound) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.emit
}

func (f *Feishu) tenantToken(ctx context.Context) (string, error) {
	f.tokenMu.Lock()
	defer f.tokenMu.Unlock()
	if f.token != "" && time.Now().Before(f.tokenExp.Add(-60*time.Second)) {
		return f.token, nil
	}
	payload, _ := json.Marshal(map[string]string{"app_id": f.opts.AppID, "app_secret": f.opts.AppSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.base+"/open-apis/auth/v3/tenant_access_token/internal", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("feishu token: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Code   int    `json:"code"`
		Msg    string `json:"msg"`
		Token  string `json:"tenant_access_token"`
		Expire int    `json:"expire"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Code != 0 || out.Token == "" {
		return "", fmt.Errorf("feishu token: code %d %s", out.Code, out.Msg)
	}
	f.token = out.Token
	expire := out.Expire
	if expire <= 0 {
		expire = 7200
	}
	f.tokenExp = time.Now().Add(time.Duration(expire) * time.Second)
	return f.token, nil
}

// Send replies to a chat via the Open API.
func (f *Feishu) Send(ctx context.Context, channelID, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	for _, chunk := range splitText(text, feishuSendChunk) {
		if _, err := f.sendText(ctx, channelID, chunk); err != nil {
			return err
		}
	}
	return nil
}

// sendText posts one text message and returns its message_id.
func (f *Feishu) sendText(ctx context.Context, channelID, text string) (string, error) {
	content, _ := json.Marshal(map[string]string{"text": text})
	payload, _ := json.Marshal(map[string]string{
		"receive_id": channelID,
		"msg_type":   "text",
		"content":    string(content),
	})
	out, err := f.doJSON(ctx, http.MethodPost, "/open-apis/im/v1/messages?receive_id_type=chat_id", payload)
	if err != nil {
		return "", err
	}
	if out.HTTPStatus/100 != 2 || out.Code != 0 {
		return "", fmt.Errorf("feishu send: http %d code %d: %s", out.HTTPStatus, out.Code, out.Msg)
	}
	return out.MessageID, nil
}

// updateText replaces the text of an existing message (used for streaming).
func (f *Feishu) updateText(ctx context.Context, messageID, text string) error {
	content, _ := json.Marshal(map[string]string{"text": text})
	payload, _ := json.Marshal(map[string]string{
		"msg_type": "text",
		"content":  string(content),
	})
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	out, err := f.doJSON(ctx, http.MethodPatch, path, payload)
	if err != nil {
		return err
	}
	if out.HTTPStatus/100 != 2 || out.Code != 0 {
		return fmt.Errorf("feishu update: http %d code %d: %s", out.HTTPStatus, out.Code, out.Msg)
	}
	return nil
}

type feishuAPIResult struct {
	Code       int    `json:"code"`
	Msg        string `json:"msg"`
	HTTPStatus int    `json:"-"`
	MessageID  string `json:"-"`
}

// doJSON calls the Open API with the tenant token and decodes code/msg and
// data.message_id. A 401/invalid-token response clears the cached token and
// retries once.
func (f *Feishu) doJSON(ctx context.Context, method, path string, payload []byte) (feishuAPIResult, error) {
	for attempt := 0; ; attempt++ {
		token, err := f.tenantToken(ctx)
		if err != nil {
			return feishuAPIResult{}, err
		}
		req, err := http.NewRequestWithContext(ctx, method, f.base+path, bytes.NewReader(payload))
		if err != nil {
			return feishuAPIResult{}, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := f.client.Do(req)
		if err != nil {
			return feishuAPIResult{}, fmt.Errorf("feishu request: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()

		var parsed struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				MessageID string `json:"message_id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(body, &parsed)
		// 99991663 = invalid/expired tenant access token.
		if (resp.StatusCode == http.StatusUnauthorized || parsed.Code == 99991663) && attempt == 0 {
			f.invalidateToken()
			continue
		}
		return feishuAPIResult{Code: parsed.Code, Msg: parsed.Msg, HTTPStatus: resp.StatusCode, MessageID: parsed.Data.MessageID}, nil
	}
}

func (f *Feishu) invalidateToken() {
	f.tokenMu.Lock()
	f.token = ""
	f.tokenExp = time.Time{}
	f.tokenMu.Unlock()
}

// StartStream implements Streamer.
func (f *Feishu) StartStream(_ context.Context, channelID string) (StreamSink, bool) {
	if !f.stream {
		return nil, false
	}
	return newEditSink(feishuStreamEditor{fs: f}, channelID, streamMaxRunes, feishuSendChunk), true
}

type feishuStreamEditor struct{ fs *Feishu }

func (e feishuStreamEditor) createMessage(ctx context.Context, channelID, text string) (string, error) {
	return e.fs.sendText(ctx, channelID, text)
}

func (e feishuStreamEditor) editMessage(ctx context.Context, _ string, id, text string) error {
	return e.fs.updateText(ctx, id, text)
}

func (e feishuStreamEditor) deliver(ctx context.Context, channelID, text string) error {
	return e.fs.Send(ctx, channelID, text)
}

func (e feishuStreamEditor) streamLogger() *slog.Logger { return e.fs.log }

type feishuEnvelope struct {
	Encrypt string `json:"encrypt"`
}

type feishuEvent struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Token     string `json:"token"`
	Header    struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		Token     string `json:"token"`
	} `json:"header"`
	Event struct {
		Sender struct {
			SenderID struct {
				OpenID string `json:"open_id"`
			} `json:"sender_id"`
			SenderType string `json:"sender_type"`
		} `json:"sender"`
		Message struct {
			MessageID   string `json:"message_id"`
			ChatID      string `json:"chat_id"`
			ChatType    string `json:"chat_type"`
			MessageType string `json:"message_type"`
			Content     string `json:"content"`
			Mentions    []struct {
				Key  string `json:"key"`
				Name string `json:"name"`
				ID   struct {
					OpenID string `json:"open_id"`
				} `json:"id"`
			} `json:"mentions"`
		} `json:"message"`
	} `json:"event"`
}

// HandleRequest implements WebhookHandler.
func (f *Feishu) HandleRequest(r *http.Request) (int, string, []byte) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, feishuMaxBody))
	if err != nil {
		return http.StatusBadRequest, "application/json", jsonBytes(map[string]string{"error": "bad body"})
	}

	body := raw
	var env feishuEnvelope
	if json.Unmarshal(raw, &env) == nil && env.Encrypt != "" {
		if f.opts.EncryptKey == "" {
			f.log.Warn("feishu: encrypted event received but no encrypt_key configured")
			return http.StatusBadRequest, "application/json", jsonBytes(map[string]string{"error": "encrypt_key not configured"})
		}
		plain, err := feishuDecrypt(env.Encrypt, f.opts.EncryptKey)
		if err != nil {
			f.log.Warn("feishu: decrypt failed", "err", err)
			return http.StatusBadRequest, "application/json", jsonBytes(map[string]string{"error": "decrypt failed"})
		}
		body = plain
	}

	var ev feishuEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return http.StatusBadRequest, "application/json", jsonBytes(map[string]string{"error": "bad json"})
	}

	// URL verification handshake.
	if ev.Type == "url_verification" {
		if !f.tokenMatches(ev.Token) {
			return http.StatusUnauthorized, "application/json", jsonBytes(map[string]string{"error": "bad token"})
		}
		return http.StatusOK, "application/json", jsonBytes(map[string]string{"challenge": ev.Challenge})
	}

	// Event v2 verification token check.
	if f.opts.VerificationToken != "" {
		tok := ev.Header.Token
		if tok == "" {
			tok = ev.Token
		}
		if !f.tokenMatches(tok) {
			return http.StatusUnauthorized, "application/json", jsonBytes(map[string]string{"error": "bad token"})
		}
	}

	ack := []byte(`{}`)
	if ev.Header.EventType != "im.message.receive_v1" {
		return http.StatusOK, "application/json", ack
	}
	if ev.Event.Sender.SenderType != "" && ev.Event.Sender.SenderType != "user" {
		return http.StatusOK, "application/json", ack
	}
	if f.dedup.SeenBefore(ev.Header.EventID) {
		return http.StatusOK, "application/json", ack
	}
	msg := ev.Event.Message
	if msg.ChatID == "" || (msg.MessageType != "text" && msg.MessageType != "image") {
		return http.StatusOK, "application/json", ack
	}
	openID := ev.Event.Sender.SenderID.OpenID
	if len(f.allowed) > 0 {
		if _, ok := f.allowed[openID]; !ok {
			return http.StatusOK, "application/json", ack
		}
	}

	var text string
	var images []string
	switch msg.MessageType {
	case "text":
		var content struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(msg.Content), &content); err != nil {
			return http.StatusOK, "application/json", ack
		}
		text = content.Text
	case "image":
		var content struct {
			ImageKey string `json:"image_key"`
		}
		if err := json.Unmarshal([]byte(msg.Content), &content); err != nil || content.ImageKey == "" {
			return http.StatusOK, "application/json", ack
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		data, mime, err := f.downloadImage(ctx, msg.MessageID, content.ImageKey)
		cancel()
		if err != nil {
			f.log.Warn("feishu image download failed", "message", msg.MessageID, "err", err)
			return http.StatusOK, "application/json", ack
		}
		images = append(images, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
	}
	isGroup := msg.ChatType != "p2p"
	mentioned := !isGroup
	// Feishu only delivers group messages that mention the bot; strip the
	// @_user_N placeholders from the text.
	for _, m := range msg.Mentions {
		if m.Key != "" {
			text = strings.ReplaceAll(text, m.Key, "")
		}
		if isGroup {
			mentioned = true
		}
	}
	text = strings.TrimSpace(text)
	if text == "" && len(images) == 0 {
		return http.StatusOK, "application/json", ack
	}

	if emit := f.currentEmit(); emit != nil {
		emit(Inbound{
			ID:         msg.MessageID,
			Platform:   "feishu",
			ChannelID:  msg.ChatID,
			UserID:     openID,
			Text:       text,
			Images:     images,
			IsGroup:    isGroup,
			Mentioned:  mentioned,
			ReceivedAt: time.Now(),
		})
	}
	return http.StatusOK, "application/json", ack
}

// downloadImage fetches an image resource attached to a message through the
// Open API and returns its bytes and detected MIME type.
func (f *Feishu) downloadImage(ctx context.Context, messageID, imageKey string) ([]byte, string, error) {
	token, err := f.tenantToken(ctx)
	if err != nil {
		return nil, "", err
	}
	u := fmt.Sprintf("%s/open-apis/im/v1/messages/%s/resources/%s?type=image",
		f.base, url.PathEscape(messageID), url.PathEscape(imageKey))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, "", fmt.Errorf("feishu resource download: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, feishuMaxImageBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 {
		return nil, "", fmt.Errorf("feishu resource download: empty body")
	}
	if len(data) > feishuMaxImageBytes {
		return nil, "", fmt.Errorf("feishu image exceeds %d bytes", feishuMaxImageBytes)
	}
	mime := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if !strings.HasPrefix(mime, "image/") {
		mime = http.DetectContentType(data)
	}
	if !strings.HasPrefix(mime, "image/") {
		mime = "image/jpeg"
	}
	return data, mime, nil
}

// tokenMatches checks the verification token in constant time. An empty
// configured token disables the check.
func (f *Feishu) tokenMatches(token string) bool {
	if f.opts.VerificationToken == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(f.opts.VerificationToken)) == 1
}

// feishuDecrypt implements Feishu's AES-256-CBC event encryption:
// key = SHA256(encryptKey), iv = first 16 bytes of the ciphertext, PKCS7 padding.
func feishuDecrypt(encrypted, encryptKey string) ([]byte, error) {
	key := sha256.Sum256([]byte(encryptKey))
	data, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return nil, err
	}
	if len(data) < 2*aes.BlockSize || len(data)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("invalid ciphertext length %d", len(data))
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	iv := data[:aes.BlockSize]
	ct := data[aes.BlockSize:]
	plain := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ct)
	pad := int(plain[len(plain)-1])
	if pad <= 0 || pad > aes.BlockSize || pad > len(plain) {
		return nil, fmt.Errorf("invalid padding")
	}
	return plain[:len(plain)-pad], nil
}

func jsonBytes(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
