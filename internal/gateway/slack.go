package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/magicwubiao/magic-bot/internal/format"
)

const (
	defaultSlackAPIBase = "https://slack.com"
	slackMaxBody        = 1 << 20
	slackSendChunk      = 3800
	slackMaxSkewSeconds = 300
	slackMaxImageBytes  = 8 << 20
	slackMaxImages      = 4
)

var reSlackMention = regexp.MustCompile(`<@[A-Z0-9]+(\|[^>]*)?>`)

// SlackOptions configures the Slack Events API adapter.
type SlackOptions struct {
	BotToken      string // xoxb-... used for chat.postMessage
	SigningSecret string // verifies X-Slack-Signature
	AllowedUsers  []string
	// Stream enables live streaming via chat.update (first creates the message).
	Stream bool
	// APIBase overrides https://slack.com (tests).
	APIBase    string
	HTTPClient *http.Client
	Logger     *slog.Logger
}

// Slack receives Events API callbacks on /webhook/slack and replies via
// chat.postMessage.
type Slack struct {
	base    string
	opts    SlackOptions
	client  *http.Client
	log     *slog.Logger
	allowed map[string]struct{}
	dedup   *dedupCache
	stream  bool

	mu   sync.Mutex
	emit func(Inbound)
}

// NewSlack builds the adapter.
func NewSlack(opts SlackOptions) *Slack {
	base := strings.TrimRight(strings.TrimSpace(opts.APIBase), "/")
	if base == "" {
		base = defaultSlackAPIBase
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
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
	return &Slack{base: base, opts: opts, client: client, log: logger, allowed: allowed, dedup: newDedup(2048), stream: opts.Stream}
}

func (s *Slack) Name() string                { return "slack" }
func (s *Slack) Path() string                { return "/webhook/slack" }
func (s *Slack) Close() error                { return nil }
func (s *Slack) BindEmit(emit func(Inbound)) { s.mu.Lock(); s.emit = emit; s.mu.Unlock() }
func (s *Slack) Start(ctx context.Context, _ func(Inbound)) error {
	<-ctx.Done()
	return nil
}

func slackSignature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

type slackFile struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Mimetype           string `json:"mimetype"`
	Filetype           string `json:"filetype"`
	URLPrivate         string `json:"url_private"`
	URLPrivateDownload string `json:"url_private_download"`
	Size               int64  `json:"size"`
}

type slackEvent struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	EventID   string `json:"event_id"`
	Event     struct {
		Type        string      `json:"type"`
		Channel     string      `json:"channel"`
		ChannelType string      `json:"channel_type"`
		User        string      `json:"user"`
		Text        string      `json:"text"`
		TS          string      `json:"ts"`
		BotID       string      `json:"bot_id"`
		SubType     string      `json:"subtype"`
		Files       []slackFile `json:"files"`
	} `json:"event"`
}

// HandleRequest implements WebhookHandler.
func (s *Slack) HandleRequest(r *http.Request) (int, string, []byte) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, slackMaxBody))
	if err != nil {
		return http.StatusBadRequest, "application/json", jsonBytes(map[string]string{"error": "bad body"})
	}

	// Verify Slack request signature when a signing secret is configured.
	if s.opts.SigningSecret != "" {
		ts := r.Header.Get("X-Slack-Request-Timestamp")
		sig := r.Header.Get("X-Slack-Signature")
		sec, err := strconv.ParseInt(ts, 10, 64)
		if err != nil || sig == "" {
			return http.StatusUnauthorized, "application/json", jsonBytes(map[string]string{"error": "missing signature"})
		}
		if skew := time.Now().Unix() - sec; skew > slackMaxSkewSeconds || skew < -slackMaxSkewSeconds {
			return http.StatusUnauthorized, "application/json", jsonBytes(map[string]string{"error": "stale timestamp"})
		}
		expect := slackSignature(s.opts.SigningSecret, ts, raw)
		if subtle.ConstantTimeCompare([]byte(sig), []byte(expect)) != 1 {
			return http.StatusUnauthorized, "application/json", jsonBytes(map[string]string{"error": "bad signature"})
		}
	}

	var ev slackEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return http.StatusBadRequest, "application/json", jsonBytes(map[string]string{"error": "bad json"})
	}

	if ev.Type == "url_verification" {
		return http.StatusOK, "text/plain; charset=utf-8", []byte(ev.Challenge)
	}

	ack := []byte(`{}`)
	if ev.Type != "event_callback" {
		return http.StatusOK, "application/json", ack
	}
	e := ev.Event
	if e.BotID != "" || e.User == "" || (e.SubType != "" && e.SubType != "file_share") {
		return http.StatusOK, "application/json", ack
	}

	var isGroup bool
	switch {
	case e.Type == "app_mention":
		isGroup = true
	case e.Type == "message" && e.ChannelType == "im":
		isGroup = false
	case e.Type == "message" && e.SubType == "file_share" && strings.Contains(e.Text, "<@"):
		// Channel file shares are only handled when the bot is mentioned.
		isGroup = true
	default:
		return http.StatusOK, "application/json", ack
	}

	// Slack delivers a mention both as app_mention and as message; dedupe on
	// channel+ts so the bot answers once.
	if s.dedup.SeenBefore("ts:" + e.Channel + ":" + e.TS) {
		return http.StatusOK, "application/json", ack
	}
	if len(s.allowed) > 0 {
		if _, ok := s.allowed[e.User]; !ok {
			return http.StatusOK, "application/json", ack
		}
	}

	text := strings.TrimSpace(reSlackMention.ReplaceAllString(e.Text, ""))
	text = strings.TrimSpace(html.UnescapeString(text))
	images := s.downloadImages(r.Context(), e.Files)
	if text == "" && len(images) == 0 {
		return http.StatusOK, "application/json", ack
	}

	s.mu.Lock()
	emit := s.emit
	s.mu.Unlock()
	if emit != nil {
		emit(Inbound{
			ID:         e.TS,
			Platform:   "slack",
			ChannelID:  e.Channel,
			UserID:     e.User,
			Text:       text,
			Images:     images,
			IsGroup:    isGroup,
			Mentioned:  true,
			ReceivedAt: time.Now(),
		})
	}
	return http.StatusOK, "application/json", ack
}

// Send posts a message with chat.postMessage.
// downloadImages fetches image attachments shared in the message (up to
// slackMaxImages, 8 MiB each) and embeds them as data URLs for vision models.
func (s *Slack) downloadImages(ctx context.Context, files []slackFile) []string {
	if len(files) == 0 {
		return nil
	}
	var out []string
	for _, f := range files {
		if len(out) >= slackMaxImages {
			break
		}
		if !strings.HasPrefix(strings.ToLower(f.Mimetype), "image/") {
			continue
		}
		if f.Size > slackMaxImageBytes {
			s.log.Warn("slack image too large, skipped", "file", f.ID, "size", f.Size)
			continue
		}
		u := strings.TrimSpace(f.URLPrivateDownload)
		if u == "" {
			u = strings.TrimSpace(f.URLPrivate)
		}
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		if s.opts.BotToken != "" {
			req.Header.Set("Authorization", "Bearer "+s.opts.BotToken)
		}
		resp, err := s.client.Do(req)
		if err != nil {
			s.log.Warn("slack image download failed", "file", f.ID, "err", err)
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, slackMaxImageBytes+1))
		resp.Body.Close()
		if readErr != nil || resp.StatusCode/100 != 2 || len(data) == 0 || len(data) > slackMaxImageBytes {
			s.log.Warn("slack image download rejected", "file", f.ID, "status", resp.StatusCode)
			continue
		}
		mime := strings.TrimSpace(f.Mimetype)
		if !strings.HasPrefix(mime, "image/") {
			mime = http.DetectContentType(data)
		}
		out = append(out, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
	}
	return out
}

func (s *Slack) Send(ctx context.Context, channelID, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	for _, chunk := range splitText(text, slackSendChunk) {
		if _, err := s.postMessage(ctx, channelID, chunk); err != nil {
			return err
		}
	}
	return nil
}

type slackPostResult struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	Channel string `json:"channel"`
	TS      string `json:"ts"`
}

// postMessage calls chat.postMessage and returns the timestamp of the new message.
func (s *Slack) postMessage(ctx context.Context, channelID, text string) (string, error) {
	payload, _ := json.Marshal(map[string]string{"channel": channelID, "text": format.SlackMrkdwn(text)})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+"/api/chat.postMessage", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+s.opts.BotToken)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("slack send: %w", err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	var out slackPostResult
	_ = json.Unmarshal(body, &out)
	if resp.StatusCode/100 != 2 || !out.OK {
		return "", fmt.Errorf("slack send: http %d ok=%v error=%s", resp.StatusCode, out.OK, out.Error)
	}
	return out.TS, nil
}

// updateMessage calls chat.update to replace the text of an existing message.
func (s *Slack) updateMessage(ctx context.Context, channelID, ts, text string) error {
	payload, _ := json.Marshal(map[string]string{"channel": channelID, "ts": ts, "text": format.SlackMrkdwn(text)})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+"/api/chat.update", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+s.opts.BotToken)
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("slack update: %w", err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	var out slackPostResult
	_ = json.Unmarshal(body, &out)
	if resp.StatusCode/100 != 2 || !out.OK {
		return fmt.Errorf("slack update: http %d ok=%v error=%s", resp.StatusCode, out.OK, out.Error)
	}
	return nil
}

// StartStream implements Streamer.
func (s *Slack) StartStream(_ context.Context, channelID string) (StreamSink, bool) {
	if !s.stream {
		return nil, false
	}
	return newEditSink(slackStreamEditor{sl: s}, channelID, streamMaxRunes, slackSendChunk), true
}

type slackStreamEditor struct{ sl *Slack }

func (e slackStreamEditor) createMessage(ctx context.Context, channelID, text string) (string, error) {
	return e.sl.postMessage(ctx, channelID, text)
}

func (e slackStreamEditor) editMessage(ctx context.Context, channelID, id, text string) error {
	return e.sl.updateMessage(ctx, channelID, id, text)
}

func (e slackStreamEditor) deliver(ctx context.Context, channelID, text string) error {
	return e.sl.Send(ctx, channelID, text)
}

func (e slackStreamEditor) streamLogger() *slog.Logger { return e.sl.log }
