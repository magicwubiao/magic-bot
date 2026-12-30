package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/magicwubiao/magic-bot/internal/format"
)

const (
	defaultTelegramAPIBase = "https://api.telegram.org"
	// telegramSendChunkLen leaves headroom under Telegram's 4096-character cap.
	telegramSendChunkLen  = 4000
	telegramPollTimeout   = 30
	telegramMaxBody       = 4 << 20
	telegramMaxPhotoBytes = 4 << 20
	telegramMaxAudioBytes = 20 << 20
)

// TelegramOptions configures the Telegram long-polling adapter.
type TelegramOptions struct {
	Token        string
	AllowGroups  bool
	AllowedUsers []string // numeric user IDs or @usernames; empty = everyone
	// Stream enables live message editing while the model streams.
	Stream bool
	// APIBase overrides https://api.telegram.org (for tests or a local Bot API server).
	APIBase    string
	HTTPClient *http.Client
	Logger     *slog.Logger
	// Transcribe optionally converts voice/audio messages to text (configured
	// from the bot provider's speech-to-text model).
	Transcribe func(ctx context.Context, filename string, audio []byte) (string, error)
}

// Telegram is a dependency-free Telegram Bot API adapter using long polling.
type Telegram struct {
	token       string
	base        string
	allowGroups bool
	stream      bool
	allowed     map[string]struct{}
	client      *http.Client
	log         *slog.Logger
	transcribe  func(ctx context.Context, filename string, audio []byte) (string, error)

	mu       sync.RWMutex
	botID    int64
	username string
}

// NewTelegram builds a Telegram adapter. Call Start to connect.
func NewTelegram(opts TelegramOptions) *Telegram {
	base := strings.TrimRight(strings.TrimSpace(opts.APIBase), "/")
	if base == "" {
		base = defaultTelegramAPIBase
	}
	client := opts.HTTPClient
	if client == nil {
		// Must exceed the 30s long-poll window.
		client = &http.Client{Timeout: 90 * time.Second}
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	allowed := make(map[string]struct{}, len(opts.AllowedUsers))
	for _, u := range opts.AllowedUsers {
		u = strings.ToLower(strings.TrimSpace(u))
		if u != "" {
			allowed[u] = struct{}{}
		}
	}
	return &Telegram{
		token:       strings.TrimSpace(opts.Token),
		base:        base,
		allowGroups: opts.AllowGroups,
		stream:      opts.Stream,
		allowed:     allowed,
		client:      client,
		log:         logger,
		transcribe:  opts.Transcribe,
	}
}

func (t *Telegram) Name() string { return "telegram" }

func (t *Telegram) Close() error { return nil }

type tgUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	UserName  string `json:"username"`
	FirstName string `json:"first_name"`
}

type tgChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type tgEntity struct {
	Type   string  `json:"type"`
	Offset int     `json:"offset"`
	Length int     `json:"length"`
	User   *tgUser `json:"user,omitempty"`
}

type tgPhotoSize struct {
	FileID   string `json:"file_id"`
	FileSize int    `json:"file_size"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

type tgAudioFile struct {
	FileID   string `json:"file_id"`
	FileSize int    `json:"file_size"`
	MimeType string `json:"mime_type"`
	FileName string `json:"file_name"`
	Duration int    `json:"duration"`
}

type tgMessage struct {
	MessageID      int64         `json:"message_id"`
	From           *tgUser       `json:"from"`
	Chat           tgChat        `json:"chat"`
	Text           string        `json:"text"`
	Caption        string        `json:"caption"`
	Photo          []tgPhotoSize `json:"photo"`
	Voice          *tgAudioFile  `json:"voice"`
	Audio          *tgAudioFile  `json:"audio"`
	Entities       []tgEntity    `json:"entities"`
	ReplyToMessage *tgMessage    `json:"reply_to_message"`
}

type tgUpdate struct {
	UpdateID int64      `json:"update_id"`
	Message  *tgMessage `json:"message"`
}

type tgResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

const (
	telegramMaxRetries   = 2
	telegramMaxRetryWait = 30 * time.Second
)

func (t *Telegram) call(ctx context.Context, method string, payload any, out any) error {
	if t.token == "" {
		return fmt.Errorf("telegram: token is empty")
	}
	var bodyBytes []byte
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("telegram %s: encode payload: %w", method, err)
		}
		bodyBytes = b
	}
	url := fmt.Sprintf("%s/bot%s/%s", t.base, t.token, method)

	for attempt := 0; ; attempt++ {
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
		if err != nil {
			return fmt.Errorf("telegram %s: build request: %w", method, err)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := t.client.Do(req)
		if err != nil {
			return fmt.Errorf("telegram %s: %w", method, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, telegramMaxBody))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("telegram %s: read response: %w", method, readErr)
		}

		var parsed tgResponse
		if err := json.Unmarshal(data, &parsed); err != nil {
			return fmt.Errorf("telegram %s: http %d: non-json response", method, resp.StatusCode)
		}
		if parsed.OK {
			if out != nil && len(parsed.Result) > 0 {
				if err := json.Unmarshal(parsed.Result, out); err != nil {
					return fmt.Errorf("telegram %s: decode result: %w", method, err)
				}
			}
			return nil
		}
		// Telegram rate limiting: wait retry_after and retry a couple of times.
		if parsed.ErrorCode == http.StatusTooManyRequests && attempt < telegramMaxRetries {
			wait := time.Duration(parsed.Parameters.RetryAfter) * time.Second
			if wait <= 0 {
				wait = time.Second
			}
			if wait > telegramMaxRetryWait {
				wait = telegramMaxRetryWait
			}
			t.log.Warn("telegram rate limited, retrying", "method", method, "retry_after", wait.String())
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("telegram %s: %w", method, ctx.Err())
			case <-timer.C:
			}
			continue
		}
		if parsed.Description != "" {
			return fmt.Errorf("telegram %s: %d %s", method, parsed.ErrorCode, parsed.Description)
		}
		return fmt.Errorf("telegram %s: http %d", method, resp.StatusCode)
	}
}

func (t *Telegram) getMe(ctx context.Context) (*tgUser, error) {
	var me tgUser
	if err := t.call(ctx, "getMe", nil, &me); err != nil {
		return nil, err
	}
	return &me, nil
}

func (t *Telegram) setCommands(ctx context.Context) error {
	return t.call(ctx, "setMyCommands", map[string]any{
		"commands": []map[string]string{
			{"command": "help", "description": "显示帮助"},
			{"command": "new", "description": "开启新对话（清空上下文）"},
			{"command": "id", "description": "显示当前会话标识"},
		},
	}, nil)
}

func (t *Telegram) getUpdates(ctx context.Context, offset int64, timeoutSec int) ([]tgUpdate, error) {
	payload := map[string]any{
		"offset":          offset,
		"timeout":         timeoutSec,
		"allowed_updates": []string{"message"},
	}
	var updates []tgUpdate
	if err := t.call(ctx, "getUpdates", payload, &updates); err != nil {
		return nil, err
	}
	return updates, nil
}

// Start validates the token and long-polls for updates until ctx is cancelled.
func (t *Telegram) Start(ctx context.Context, emit func(Inbound)) error {
	me, err := t.getMe(ctx)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.botID = me.ID
	t.username = me.UserName
	t.mu.Unlock()
	t.log.Info("telegram connected", "username", me.UserName)

	// Best-effort command menu; failure must not prevent the bot from running.
	if err := t.setCommands(ctx); err != nil && ctx.Err() == nil {
		t.log.Debug("telegram setMyCommands failed", "err", err)
	}

	var offset int64
	for {
		if ctx.Err() != nil {
			return nil
		}
		updates, err := t.getUpdates(ctx, offset, telegramPollTimeout)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			t.log.Warn("telegram getUpdates failed, retrying", "err", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(3 * time.Second):
			}
			continue
		}
		for _, u := range updates {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			if u.Message == nil {
				continue
			}
			if in, ok := t.toInbound(u.Message); ok {
				if len(u.Message.Photo) > 0 {
					if err := t.attachPhoto(ctx, u.Message, &in); err != nil {
						t.log.Warn("telegram photo download failed", "err", err)
					}
				}
				if u.Message.Voice != nil || u.Message.Audio != nil {
					if err := t.attachVoice(ctx, u.Message, &in); err != nil {
						t.log.Warn("telegram voice transcription failed", "err", err)
					}
				}
				if len(in.Images) == 0 && strings.TrimSpace(in.Text) == "" {
					continue
				}
				emit(in)
			}
		}
	}
}

func (t *Telegram) toInbound(m *tgMessage) (Inbound, bool) {
	if m == nil || m.From == nil || m.From.IsBot {
		return Inbound{}, false
	}
	text := m.Text
	if strings.TrimSpace(text) == "" {
		text = m.Caption
	}
	if strings.TrimSpace(text) == "" && len(m.Photo) == 0 && m.Voice == nil && m.Audio == nil {
		// Stickers, videos, documents, ... are not supported.
		return Inbound{}, false
	}

	isGroup := m.Chat.Type != "private"
	if isGroup && !t.allowGroups {
		return Inbound{}, false
	}
	if !t.isAllowed(m.From) {
		return Inbound{}, false
	}

	mentioned := true
	if isGroup {
		mentioned = t.isMentioned(m, text)
	}

	return Inbound{
		ID:         fmt.Sprintf("tg-%d-%d", m.Chat.ID, m.MessageID),
		Platform:   "telegram",
		ChannelID:  fmt.Sprintf("%d", m.Chat.ID),
		UserID:     fmt.Sprintf("%d", m.From.ID),
		UserName:   m.From.UserName,
		Text:       text,
		IsGroup:    isGroup,
		Mentioned:  mentioned,
		ReceivedAt: time.Now(),
	}, true
}

func (t *Telegram) isAllowed(u *tgUser) bool {
	if len(t.allowed) == 0 {
		return true
	}
	if _, ok := t.allowed[fmt.Sprintf("%d", u.ID)]; ok {
		return true
	}
	if u.UserName != "" {
		name := strings.ToLower(u.UserName)
		if _, ok := t.allowed["@"+name]; ok {
			return true
		}
		if _, ok := t.allowed[name]; ok {
			return true
		}
	}
	return false
}

// isMentioned reports whether a group message addresses this bot: a reply to
// one of the bot's messages, an @username mention, or a /command@username.
func (t *Telegram) isMentioned(m *tgMessage, text string) bool {
	t.mu.RLock()
	username := t.username
	botID := t.botID
	t.mu.RUnlock()

	if m.ReplyToMessage != nil && m.ReplyToMessage.From != nil && botID != 0 && m.ReplyToMessage.From.ID == botID {
		return true
	}

	handle := ""
	if username != "" {
		handle = "@" + strings.ToLower(username)
	}
	lowerText := strings.ToLower(text)
	for _, e := range m.Entities {
		switch e.Type {
		case "mention", "bot_command":
			if handle != "" && strings.Contains(lowerText, handle) {
				return true
			}
		case "text_mention":
			if e.User != nil && botID != 0 && e.User.ID == botID {
				return true
			}
		}
	}
	return false
}

// attachPhoto downloads the largest photo of a message and embeds it as a
// data URL so the model can see it.
func (t *Telegram) attachPhoto(ctx context.Context, m *tgMessage, in *Inbound) error {
	if len(m.Photo) == 0 {
		return nil
	}
	best := m.Photo[len(m.Photo)-1]
	if best.FileSize > telegramMaxPhotoBytes {
		return fmt.Errorf("photo too large (%d bytes)", best.FileSize)
	}
	data, err := t.fetchFile(ctx, best.FileID, telegramMaxPhotoBytes)
	if err != nil {
		return err
	}
	mime := http.DetectContentType(data)
	if !strings.HasPrefix(mime, "image/") {
		mime = "image/jpeg"
	}
	in.Images = append(in.Images, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
	return nil
}

// attachVoice downloads a voice note or audio file and appends its
// transcription to the inbound text. Without a configured transcriber the
// message is left untouched (and dropped by the caller when it has no text).
func (t *Telegram) attachVoice(ctx context.Context, m *tgMessage, in *Inbound) error {
	media := m.Voice
	if media == nil {
		media = m.Audio
	}
	if media == nil {
		return nil
	}
	if t.transcribe == nil {
		return fmt.Errorf("speech transcription is not configured (set provider.stt_model)")
	}
	if media.FileSize > telegramMaxAudioBytes {
		return fmt.Errorf("audio too large (%d bytes)", media.FileSize)
	}
	data, err := t.fetchFile(ctx, media.FileID, telegramMaxAudioBytes)
	if err != nil {
		return err
	}
	filename := strings.TrimSpace(media.FileName)
	if filename == "" {
		filename = "voice" + audioFileExt(media.MimeType)
	}
	text, err := t.transcribe(ctx, filename, data)
	if err != nil {
		return err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("transcription returned no text")
	}
	if strings.TrimSpace(in.Text) != "" {
		in.Text = strings.TrimSpace(in.Text) + "\n\n[语音转写]\n" + text
	} else {
		in.Text = text
	}
	return nil
}

func audioFileExt(mimeType string) string {
	m := strings.ToLower(strings.TrimSpace(mimeType))
	switch {
	case strings.Contains(m, "ogg"):
		return ".ogg"
	case strings.Contains(m, "wav"):
		return ".wav"
	case strings.Contains(m, "mp4"), strings.Contains(m, "m4a"):
		return ".m4a"
	case strings.Contains(m, "webm"):
		return ".webm"
	case strings.Contains(m, "mpeg"), strings.Contains(m, "mp3"):
		return ".mp3"
	default:
		return ".ogg"
	}
}

// fetchFile resolves a Telegram file id and downloads its bytes (bounded by
// maxBytes).
func (t *Telegram) fetchFile(ctx context.Context, fileID string, maxBytes int64) ([]byte, error) {
	var file struct {
		FilePath string `json:"file_path"`
	}
	if err := t.call(ctx, "getFile", map[string]any{"file_id": fileID}, &file); err != nil {
		return nil, err
	}
	if file.FilePath == "" {
		return nil, fmt.Errorf("getFile returned no file_path")
	}
	url := fmt.Sprintf("%s/file/bot%s/%s", t.base, t.token, file.FilePath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("download file: http %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxBytes)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("downloaded file is empty")
	}
	return data, nil
}

// Send delivers text to channelID, splitting long messages into chunks. Model
// Markdown is rendered to Telegram-safe HTML with a plain-text fallback.
func (t *Telegram) Send(ctx context.Context, channelID, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	for _, chunk := range splitText(text, telegramSendChunkLen) {
		if _, err := t.sendText(ctx, channelID, chunk); err != nil {
			return err
		}
	}
	return nil
}

// sendText sends Markdown rendered as HTML, falling back to plain text when
// Telegram rejects the entities (e.g. unbalanced markup).
func (t *Telegram) sendText(ctx context.Context, channelID, markdown string) (int64, error) {
	formatted := format.TelegramHTML(markdown)
	id, err := t.sendMessageHTML(ctx, channelID, formatted)
	if err == nil {
		return id, nil
	}
	if !isParseError(err) {
		return 0, err
	}
	return t.sendMessage(ctx, channelID, markdown)
}

func isParseError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "can't parse entities") || strings.Contains(s, "parse entities") || strings.Contains(s, "unsupported start tag")
}

func (t *Telegram) sendMessageHTML(ctx context.Context, channelID, html string) (int64, error) {
	var out struct {
		MessageID int64 `json:"message_id"`
	}
	err := t.call(ctx, "sendMessage", map[string]any{
		"chat_id":                  channelID,
		"text":                     html,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}, &out)
	return out.MessageID, err
}

func (t *Telegram) sendMessage(ctx context.Context, channelID, text string) (int64, error) {
	var out struct {
		MessageID int64 `json:"message_id"`
	}
	err := t.call(ctx, "sendMessage", map[string]any{
		"chat_id":                  channelID,
		"text":                     text,
		"disable_web_page_preview": true,
	}, &out)
	return out.MessageID, err
}

func (t *Telegram) editMessage(ctx context.Context, channelID string, messageID int64, text string) error {
	return t.call(ctx, "editMessageText", map[string]any{
		"chat_id":                  channelID,
		"message_id":               messageID,
		"text":                     text,
		"disable_web_page_preview": true,
	}, nil)
}

// SendTyping shows the "typing..." indicator in the chat.
func (t *Telegram) SendTyping(ctx context.Context, channelID string) error {
	return t.call(ctx, "sendChatAction", map[string]any{
		"chat_id": channelID,
		"action":  "typing",
	}, nil)
}

// splitText splits text into chunks of at most limit runes, preferring
// newline boundaries. A single overlong line is hard-split.
func splitText(text string, limit int) []string {
	if limit <= 0 {
		return []string{text}
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return []string{text}
	}

	var chunks []string
	for len(runes) > limit {
		cut := limit
		for i := limit; i > 0; i-- {
			if runes[i] == '\n' {
				cut = i
				break
			}
		}
		chunks = append(chunks, strings.TrimRight(string(runes[:cut]), "\n"))
		runes = runes[cut:]
		for len(runes) > 0 && runes[0] == '\n' {
			runes = runes[1:]
		}
	}
	if len(runes) > 0 {
		chunks = append(chunks, string(runes))
	}
	return chunks
}
