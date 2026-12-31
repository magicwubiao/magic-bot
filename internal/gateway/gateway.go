// Package gateway carries messages between chat platforms and the bot core.
// Platforms only translate their wire protocol; routing, access rules,
// streaming, built-in commands and webhook dispatch live here so every
// channel behaves the same way.
package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/magicwubiao/magic-bot/internal/errs"
	"github.com/magicwubiao/magic-bot/internal/metrics"
	"github.com/magicwubiao/magic-bot/internal/ratelimit"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

var (
	inboundMessages = metrics.Default.Counter("magicbot_inbound_messages_total", "Inbound messages accepted for processing", "platform")
	turnOutcomes    = metrics.Default.Counter("magicbot_turn_outcomes_total", "Message turns by final outcome", "platform", "outcome")
	rateLimited     = metrics.Default.Counter("magicbot_rate_limited_total", "Requests rejected by rate limiting", "scope")
	dispatchPanics  = metrics.Default.Counter("magicbot_dispatch_panics_total", "Recovered panics while handling messages", "platform")
)

// Inbound is a normalized incoming message from any platform.
type Inbound struct {
	ID        string
	Platform  string
	ChannelID string
	UserID    string
	UserName  string
	Text      string
	Images    []string // optional http(s) or data:image URLs
	// BotName optionally overrides the channel's pinned bot for this message
	// (used when one transport routes to different bots, e.g. email aliases).
	BotName    string
	IsGroup    bool
	Mentioned  bool
	ReceivedAt time.Time
}

// BotInfo describes a registered bot for the management API.
type BotInfo struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name,omitempty"`
	Model       string   `json:"model"`
	Tools       []string `json:"tools"`
	Default     bool     `json:"default"`
	OwnerID     int64    `json:"owner_id,omitempty"`
	// Dynamic is true for bots created at runtime (template install or
	// POST /api/bots) and therefore editable/deletable from the console.
	Dynamic bool `json:"dynamic,omitempty"`
}

// SessionSummary describes one stored conversation for the management API.
type SessionSummary struct {
	ID        string    `json:"id"`
	Title     string    `json:"title,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	Messages  int       `json:"messages"`
}

// Handler is the bot core as seen by the gateway (implemented by bot.Manager).
type Handler interface {
	// Reply answers text in conversation convID as the named bot ("" = default).
	Reply(ctx context.Context, botName, convID, text string) (string, error)
	// Reset clears the history of convID for the named bot.
	Reset(ctx context.Context, botName, convID string) error
	// DefaultBot is the bot name used when a channel does not pin one.
	DefaultBot() string
}

// StreamingHandler is optionally implemented by handlers that stream deltas.
type StreamingHandler interface {
	ReplyStream(ctx context.Context, botName, convID, text string, onDelta func(delta string)) (string, error)
}

// ImageStreamingHandler is optionally implemented by handlers that accept
// images (as URLs or data URLs) in addition to text.
type ImageStreamingHandler interface {
	ReplyStreamImages(ctx context.Context, botName, convID, text string, images []string, onDelta func(delta string)) (string, error)
}

// BotLister is optionally implemented by handlers that can enumerate bots.
type BotLister interface {
	ListBots() []BotInfo
}

// SessionLister is optionally implemented by handlers that can list sessions.
type SessionLister interface {
	ListSessions(botName string) ([]SessionSummary, error)
}

// SessionMessage is one stored message of a conversation.
type SessionMessage struct {
	Role    string    `json:"role"`
	Content string    `json:"content"`
	Time    time.Time `json:"time"`
}

// SessionDetail is a stored conversation together with its messages.
type SessionDetail struct {
	SessionSummary
	Messages []SessionMessage `json:"messages"`
}

// MarshalJSON avoids the JSON name clash between the embedded summary's
// message count and the message list: the count is exposed as message_count
// while messages always stays an array.
func (d SessionDetail) MarshalJSON() ([]byte, error) {
	msgs := d.Messages
	if msgs == nil {
		msgs = []SessionMessage{}
	}
	return json.Marshal(struct {
		ID           string           `json:"id"`
		UpdatedAt    time.Time        `json:"updated_at"`
		MessageCount int              `json:"message_count"`
		Messages     []SessionMessage `json:"messages"`
	}{
		ID:           d.ID,
		UpdatedAt:    d.UpdatedAt,
		MessageCount: d.SessionSummary.Messages,
		Messages:     msgs,
	})
}

// SessionReader is optionally implemented by handlers that can read one session.
type SessionReader interface {
	GetSession(botName, sessionID string) (*SessionDetail, error)
}

// UsageInfo reports the usage counters of one bot for the management API.
type UsageInfo struct {
	Bot              string    `json:"bot"`
	Requests         int64     `json:"requests"`
	Errors           int64     `json:"errors"`
	PromptTokens     int64     `json:"prompt_tokens"`
	CompletionTokens int64     `json:"completion_tokens"`
	TotalTokens      int64     `json:"total_tokens"`
	ToolCalls        int64     `json:"tool_calls"`
	Day              string    `json:"day"`
	DayTokens        int64     `json:"day_tokens"`
	DailyTokenLimit  int64     `json:"daily_token_limit,omitempty"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// UsageReporter is optionally implemented by handlers that track usage.
// An empty botName means all bots.
type UsageReporter interface {
	Usage(botName string) ([]UsageInfo, error)
}

// Platform is a chat transport adapter.
type Platform interface {
	// Name is a stable lowercase identifier, e.g. "telegram".
	Name() string
	// Start connects and emits inbound messages until ctx is cancelled or a
	// fatal error occurs. It may be called once.
	Start(ctx context.Context, emit func(Inbound)) error
	// Send delivers text to channelID, splitting it as needed.
	Send(ctx context.Context, channelID, text string) error
	// Close releases resources. Safe to call after Start returns.
	Close() error
}

// TypingNotifier is optionally implemented by platforms that can show a
// "typing..." indicator while the model is generating.
type TypingNotifier interface {
	SendTyping(ctx context.Context, channelID string) error
}

// StreamSink receives accumulated reply text while the model generates.
type StreamSink interface {
	// Update is called with the full text generated so far (may be throttled).
	Update(ctx context.Context, fullText string)
	// Close finalizes the message with the authoritative final reply text.
	Close(ctx context.Context, finalText string) error
}

// Streamer is optionally implemented by platforms that can update a message
// live while the model streams. StartStream returns ok=false to fall back to
// the non-streaming path.
type Streamer interface {
	StartStream(ctx context.Context, channelID string) (sink StreamSink, ok bool)
}

// WebhookHandler is a Platform that receives events via the shared webhook
// HTTP server instead of polling.
type WebhookHandler interface {
	Platform
	// Path is the URL path this handler is mounted on, e.g. "/webhook/feishu".
	Path() string
	// BindEmit is called once before the server starts.
	BindEmit(emit func(Inbound))
	// HandleRequest processes one POST callback and returns the HTTP reply.
	HandleRequest(r *http.Request) (status int, contentType string, body []byte)
}

type platformEntry struct {
	platform Platform
	botName  string
}

type webhookEntry struct {
	handler WebhookHandler
	botName string
}

// Gateway owns the platform connections and dispatches inbound messages.
type Gateway struct {
	handler       Handler
	log           *slog.Logger
	entries       []platformEntry
	webhooks      []webhookEntry
	webhookListen string
	http          *HTTPServer

	turnSem     chan struct{}      // nil = unlimited concurrency
	userLimiter *ratelimit.Limiter // nil = disabled
	turnTimeout time.Duration      // 0 = no per-turn timeout
	turnWait    time.Duration      // how long to wait for a concurrency slot (default 15s)
	dispatchWG  sync.WaitGroup
}

// New creates a gateway wired to handler.
func New(handler Handler, logger *slog.Logger) *Gateway {
	if logger == nil {
		logger = slog.Default()
	}
	return &Gateway{handler: handler, log: logger, webhookListen: "127.0.0.1:8766"}
}

// SetLimits configures concurrency and per-user rate limiting for inbound
// messages. A non-positive maxConcurrentTurns means unlimited concurrency; a
// non-positive ratePerMinute disables rate limiting.
func (g *Gateway) SetLimits(maxConcurrentTurns, ratePerMinute int) {
	if maxConcurrentTurns > 0 {
		g.turnSem = make(chan struct{}, maxConcurrentTurns)
	} else {
		g.turnSem = nil
	}
	if ratePerMinute > 0 {
		burst := ratePerMinute / 3
		if burst < 1 {
			burst = 1
		}
		g.userLimiter = ratelimit.New(ratePerMinute, burst)
	} else {
		g.userLimiter = nil
	}
}

// SetTurnTimeout bounds how long one inbound message may take to answer.
func (g *Gateway) SetTurnTimeout(d time.Duration) {
	g.turnTimeout = d
}

// RegisterPlatform adds a polling/streaming platform adapter. botName pins the
// channel to a bot; empty means the handler's default bot.
func (g *Gateway) RegisterPlatform(p Platform, botName string) {
	g.entries = append(g.entries, platformEntry{platform: p, botName: botName})
}

// RegisterWebhook adds a callback-driven platform served by the shared
// webhook HTTP server on WebhookListen.
func (g *Gateway) RegisterWebhook(h WebhookHandler, botName string) {
	g.webhooks = append(g.webhooks, webhookEntry{handler: h, botName: botName})
}

// SetWebhookListen sets the listen address of the shared webhook server.
func (g *Gateway) SetWebhookListen(addr string) {
	if addr != "" {
		g.webhookListen = addr
	}
}

// EnableHTTP turns on the built-in JSON API and web UI.
func (g *Gateway) EnableHTTP(opts HTTPServerOptions) {
	g.http = NewHTTPServer(g.handler, opts)
}

// Send proactively delivers text to a channel (used by reminders).
func (g *Gateway) Send(ctx context.Context, platform, channelID, text string) error {
	for _, e := range g.entries {
		if e.platform.Name() == platform {
			return e.platform.Send(ctx, channelID, text)
		}
	}
	for _, w := range g.webhooks {
		if w.handler.Name() == platform {
			return w.handler.Send(ctx, channelID, text)
		}
	}
	return fmt.Errorf("gateway: unknown platform %q", platform)
}

// Run starts every registered channel and blocks until ctx is cancelled or a
// channel fails fatally. It always shuts down all channels before returning.
func (g *Gateway) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, len(g.entries)+2)
	var wg sync.WaitGroup

	for _, e := range g.entries {
		e := e
		wg.Add(1)
		go func() {
			defer wg.Done()
			emit := func(in Inbound) {
				g.startDispatch(runCtx, e.platform, e.botName, in)
			}
			if err := e.platform.Start(runCtx, emit); err != nil && runCtx.Err() == nil {
				errCh <- fmt.Errorf("platform %s: %w", e.platform.Name(), err)
			}
		}()
	}

	var whSrv *webhookServer
	if len(g.webhooks) > 0 {
		handlers := make([]WebhookHandler, 0, len(g.webhooks))
		for _, w := range g.webhooks {
			w := w
			emit := func(in Inbound) {
				g.startDispatch(runCtx, w.handler, w.botName, in)
			}
			w.handler.BindEmit(emit)
			handlers = append(handlers, w.handler)
		}
		whSrv = newWebhookServer(g.webhookListen, handlers, g.log)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := whSrv.Start(runCtx); err != nil && runCtx.Err() == nil {
				errCh <- fmt.Errorf("webhook server: %w", err)
			}
		}()
	}

	if g.http != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := g.http.Start(runCtx); err != nil && runCtx.Err() == nil {
				errCh <- fmt.Errorf("http api: %w", err)
			}
		}()
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errCh:
		cancel()
	}

	shutdownCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	for _, e := range g.entries {
		_ = e.platform.Close()
	}
	if whSrv != nil {
		_ = whSrv.Shutdown(shutdownCtx)
	}
	if g.http != nil {
		_ = g.http.Shutdown(shutdownCtx)
	}
	// Give in-flight turns a chance to finish before returning.
	inFlight := make(chan struct{})
	go func() {
		g.dispatchWG.Wait()
		close(inFlight)
	}()
	select {
	case <-inFlight:
	case <-shutdownCtx.Done():
		g.log.Warn("shutdown timed out with turns still in flight")
	}
	wg.Wait()
	return runErr
}

// startDispatch launches message handling in the background with panic
// recovery and tracking so shutdown can wait for in-flight turns.
func (g *Gateway) startDispatch(ctx context.Context, p Platform, botName string, in Inbound) {
	g.dispatchWG.Add(1)
	go func() {
		defer g.dispatchWG.Done()
		defer func() {
			if r := recover(); r != nil {
				dispatchPanics.Inc(p.Name())
				g.log.Error("panic while handling message", "platform", p.Name(), "channel", in.ChannelID, "panic", r, "stack", string(debug.Stack()))
			}
		}()
		g.dispatch(ctx, p, botName, in)
	}()
}

// dispatch handles one inbound message: filters, built-in commands, then the
// bot turn and reply delivery (streaming when both sides support it).
func (g *Gateway) dispatch(ctx context.Context, p Platform, botName string, in Inbound) {
	if in.Platform == "" {
		in.Platform = p.Name()
	}
	if in.ReceivedAt.IsZero() {
		in.ReceivedAt = time.Now()
	}
	text := strings.TrimSpace(in.Text)
	if text == "" && len(in.Images) == 0 {
		return
	}
	// In groups the bot only speaks when addressed.
	if in.IsGroup && !in.Mentioned {
		return
	}
	inboundMessages.Inc(in.Platform)

	// Per-user rate limit (silently drop to avoid amplifying spam).
	if g.userLimiter.Enabled() {
		key := in.Platform + ":" + in.UserID
		if in.UserID == "" {
			key = in.Platform + ":" + in.ChannelID
		}
		if ok, retry := g.userLimiter.Allow(key); !ok {
			rateLimited.Inc("user")
			turnOutcomes.Inc(in.Platform, "rate_limited")
			g.log.Warn("user rate limited", "platform", in.Platform, "user", in.UserID, "retry_after_ms", retry.Milliseconds())
			return
		}
	}

	convID := in.Platform + ":" + in.ChannelID
	if strings.TrimSpace(in.BotName) != "" {
		botName = in.BotName
	}
	resolvedBot := botName
	if resolvedBot == "" {
		resolvedBot = g.handler.DefaultBot()
	}
	turnCtx := tool.WithTurn(ctx, tool.Turn{
		BotName:   resolvedBot,
		Platform:  in.Platform,
		ChannelID: in.ChannelID,
		UserID:    in.UserID,
		ConvID:    convID,
	})
	if g.turnTimeout > 0 {
		var cancel context.CancelFunc
		turnCtx, cancel = context.WithTimeout(turnCtx, g.turnTimeout)
		defer cancel()
	}

	if reply, handled := g.handleCommand(turnCtx, p, botName, in, convID, text); handled {
		if reply != "" {
			g.send(turnCtx, p, in.ChannelID, reply)
		}
		return
	}

	// Bound concurrent turns; wait briefly for a slot, then ask the user to retry.
	if g.turnSem != nil {
		wait := g.turnWait
		if wait <= 0 {
			wait = 15 * time.Second
		}
		timer := time.NewTimer(wait)
		select {
		case g.turnSem <- struct{}{}:
			timer.Stop()
			defer func() { <-g.turnSem }()
		case <-timer.C:
			turnOutcomes.Inc(in.Platform, "busy")
			g.send(turnCtx, p, in.ChannelID, "当前请求较多，请稍后再试。")
			return
		case <-turnCtx.Done():
			timer.Stop()
			return
		}
	}

	// Streaming path: both the platform and the handler support it.
	if sh, ok := g.handler.(StreamingHandler); ok {
		if st, ok := p.(Streamer); ok {
			if sink, ok := st.StartStream(turnCtx, in.ChannelID); ok && sink != nil {
				g.dispatchStream(turnCtx, p, sh, sink, botName, convID, text, in.Images)
				return
			}
		}
	}

	if tn, ok := p.(TypingNotifier); ok {
		go func() {
			tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_ = tn.SendTyping(tctx, in.ChannelID)
		}()
	}

	var (
		reply string
		err   error
	)
	if len(in.Images) > 0 {
		if ih, ok := g.handler.(ImageStreamingHandler); ok {
			reply, err = ih.ReplyStreamImages(turnCtx, botName, convID, text, in.Images, nil)
		} else {
			reply, err = g.handler.Reply(turnCtx, botName, convID, text)
		}
	} else {
		reply, err = g.handler.Reply(turnCtx, botName, convID, text)
	}
	if err != nil {
		msg, _ := userFacingError(err)
		turnOutcomes.Inc(in.Platform, "error")
		g.log.Error("bot reply failed", "platform", in.Platform, "conv", convID, "kind", string(errs.KindOf(err)), "err", err)
		g.send(turnCtx, p, in.ChannelID, msg)
		return
	}
	turnOutcomes.Inc(in.Platform, "ok")
	if strings.TrimSpace(reply) != "" {
		g.send(turnCtx, p, in.ChannelID, reply)
	}
}

func (g *Gateway) dispatchStream(ctx context.Context, p Platform, sh StreamingHandler, sink StreamSink, botName, convID, text string, images []string) {
	var acc strings.Builder
	onDelta := func(delta string) {
		acc.WriteString(delta)
		sink.Update(ctx, acc.String())
	}
	var (
		reply string
		err   error
	)
	if len(images) > 0 {
		if ih, ok := g.handler.(ImageStreamingHandler); ok {
			reply, err = ih.ReplyStreamImages(ctx, botName, convID, text, images, onDelta)
		} else {
			reply, err = sh.ReplyStream(ctx, botName, convID, text, onDelta)
		}
	} else {
		reply, err = sh.ReplyStream(ctx, botName, convID, text, onDelta)
	}

	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	if err != nil {
		msg, _ := userFacingError(err)
		turnOutcomes.Inc(p.Name(), "error")
		g.log.Error("bot stream failed", "platform", p.Name(), "conv", convID, "kind", string(errs.KindOf(err)), "err", err)
		if cerr := sink.Close(sctx, msg); cerr != nil {
			g.log.Error("close stream sink failed", "err", cerr)
		}
		return
	}
	turnOutcomes.Inc(p.Name(), "ok")
	if cerr := sink.Close(sctx, reply); cerr != nil {
		g.log.Error("close stream sink failed", "platform", p.Name(), "conv", convID, "err", cerr)
	}
}

// userFacingError maps a classified error to a safe message for end users and
// an HTTP status code. Internal error details are never exposed.
func userFacingError(err error) (string, int) {
	switch errs.KindOf(err) {
	case errs.Quota:
		return "今日对话额度已用完，请明天再试或联系管理员。", http.StatusTooManyRequests
	case errs.InputTooLong:
		return "消息太长了，请精简后再发送。", http.StatusRequestEntityTooLarge
	case errs.RateLimited:
		return "请求过于频繁，请稍后再试。", http.StatusTooManyRequests
	case errs.BadRequest:
		return "请求无效，请检查后重试。", http.StatusBadRequest
	case errs.Blocked:
		return "内容未通过安全审核，请修改后再试。", http.StatusBadRequest
	default:
		return "抱歉，处理消息时出了点问题，请稍后再试。", http.StatusBadGateway
	}
}

func (g *Gateway) send(ctx context.Context, p Platform, channelID, text string) {
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := p.Send(sctx, channelID, text); err != nil {
		g.log.Error("send reply failed", "platform", p.Name(), "channel", channelID, "err", err)
	}
}

const helpText = "可用命令：\n/help - 显示帮助\n/new - 开启新对话（清空当前上下文）\n/id - 显示当前会话标识"

func (g *Gateway) handleCommand(ctx context.Context, p Platform, botName string, in Inbound, convID, text string) (string, bool) {
	if !strings.HasPrefix(text, "/") {
		return "", false
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", false
	}
	// "/new@mybot" in Telegram groups -> "new"
	cmd := strings.ToLower(strings.SplitN(strings.TrimPrefix(fields[0], "/"), "@", 2)[0])
	switch cmd {
	case "help", "start":
		return helpText, true
	case "new", "reset":
		if err := g.handler.Reset(ctx, botName, convID); err != nil {
			g.log.Error("reset failed", "conv", convID, "err", err)
			return "重置失败，请稍后再试。", true
		}
		return "已开启新对话，之前的上下文已清空。", true
	case "id":
		return fmt.Sprintf("platform=%s\nchannel=%s\nuser=%s", in.Platform, in.ChannelID, in.UserID), true
	}
	// Unknown slash text is passed through to the model.
	return "", false
}
