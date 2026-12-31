// Package bot implements the conversational core: one Bot is a persona bound
// to an LLM provider, a persisted chat history, a tool registry, an optional
// memory file and usage accounting.
package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/magicwubiao/magic-bot/internal/approval"
	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/errs"
	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/metrics"
	"github.com/magicwubiao/magic-bot/internal/session"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

const (
	defaultSystemPrompt    = "You are a helpful assistant."
	defaultMaxToolRound    = 6
	defaultMaxInputChars   = 8000
	defaultMaxContextChars = 32000
	maxToolResultRunes     = 8000
	maxMemoryRunes         = 16000
)

var (
	botTurns    = metrics.Default.Counter("magicbot_bot_turns_total", "Bot turns by outcome", "bot", "outcome")
	llmRequests = metrics.Default.Counter("magicbot_llm_requests_total", "LLM requests by outcome", "bot", "model", "outcome")
	llmDuration = metrics.Default.Histogram("magicbot_llm_request_duration_seconds", "LLM request latency in seconds", nil, "bot", "model")
	llmTokens   = metrics.Default.Counter("magicbot_llm_tokens_total", "LLM tokens consumed", "bot", "model", "kind")
	activeTurns = metrics.Default.Gauge("magicbot_active_turns", "Bot turns currently being processed", "bot")
	moderation  = metrics.Default.Counter("magicbot_moderation_blocked_total", "Messages blocked by content moderation", "stage")
)

const (
	maxImagesPerTurn   = 4
	maxImageURLLength  = 8 << 20
	maxImageURLLengthS = "8 MiB"
)

// MemoryPath resolves the markdown memory file for a bot.
func MemoryPath(dataDir, name string, cfg config.BotConfig) string {
	if cfg.MemoryFile != "" {
		if filepath.IsAbs(cfg.MemoryFile) {
			return cfg.MemoryFile
		}
		return filepath.Join(dataDir, cfg.MemoryFile)
	}
	return filepath.Join(dataDir, "memories", name+".md")
}

// UsageRecord is one completed chat turn handed to the configured usage sink
// (typically persisted into the usage_events ledger for billing and quotas).
type UsageRecord struct {
	Bot              string
	Model            string
	Platform         string
	ConvID           string
	RequestID        string
	UserID           int64 // local account id (0 for external platform users)
	APIKeyID         int64
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
	ToolCalls        int
	Outcome          string
	Latency          time.Duration
}

// UsageSink receives one record per chat turn.
type UsageSink func(ctx context.Context, rec UsageRecord)

// Bot is a single conversational persona.
type Bot struct {
	name       string
	display    string
	model      string
	system     string
	memoryBase string // base memory path resolved per turn/identity
	maxHist    int
	maxContext int // rune budget for history sent to the model (0 = unlimited)
	maxInput   int // rune limit per user message (0 = unlimited)
	maxRounds  int
	dailyLimit int64
	injectTime bool
	client     llm.Client
	sessions   *session.Store
	tools      *tool.Registry
	usage      *usageTracker
	usageSink  UsageSink
	log        *slog.Logger
	banned     []string // lowercase substrings blocked in input and output
	// Prompt-injection defenses (see guard.go).
	guardEnabled bool
	guardBlock   bool
	isolateTools bool

	approvals   *approval.Manager
	askFirst    []string
	antiJobs    []string
	router      *Router
	extraPrompt func() string

	lockMu sync.Mutex
	locks  map[string]*convLock
}

// convLock is a reference-counted per-conversation mutex so the lock map does
// not grow forever with every conversation id ever seen.
type convLock struct {
	mu   sync.Mutex
	refs int
}

// New builds a bot. model is the already-resolved model id (bot override or
// provider default). dataDir is the root for resolving MemoryFile and storing
// usage counters.
func New(name string, cfg config.BotConfig, model string, client llm.Client, sessions *session.Store, tools *tool.Registry, dataDir string, logger *slog.Logger) *Bot {
	if logger == nil {
		logger = slog.Default()
	}
	maxRounds := cfg.MaxToolRounds
	if maxRounds <= 0 {
		maxRounds = defaultMaxToolRound
	}
	maxInput := cfg.MaxInputChars
	if maxInput == 0 {
		maxInput = defaultMaxInputChars
	}
	if maxInput < 0 {
		maxInput = 0
	}
	maxContext := cfg.MaxContextChars
	if maxContext == 0 {
		maxContext = defaultMaxContextChars
	}
	if maxContext < 0 {
		maxContext = 0
	}
	usageFile := ""
	if dataDir != "" {
		usageFile = filepath.Join(dataDir, "usage", safeBotFile(name)+".json")
	}
	return &Bot{
		name:       name,
		display:    strings.TrimSpace(cfg.DisplayName),
		model:      model,
		system:     cfg.SystemPrompt,
		memoryBase: MemoryPath(dataDir, name, cfg),
		maxHist:    cfg.MaxHistory,
		maxContext: maxContext,
		maxInput:   maxInput,
		maxRounds:  maxRounds,
		dailyLimit: cfg.DailyTokenLimit,
		injectTime: cfg.TimeInjected(),
		client:     client,
		sessions:   sessions,
		tools:      tools,
		usage:      loadUsage(usageFile, name),
		log:        logger.With("bot", name),
	}
}

// Name returns the bot's configured name.
func (b *Bot) Name() string { return b.name }

// Model returns the model id this bot uses.
func (b *Bot) Model() string { return b.model }

// DisplayName returns the human friendly label configured for the bot
// (falling back to the bot name).
func (b *Bot) DisplayName() string {
	if b.display != "" {
		return b.display
	}
	return b.name
}

// SetApprovals configures human-in-the-loop approval for tool calls matching
// askFirst patterns and a hard deny list (anti-jobs).
func (b *Bot) SetApprovals(m *approval.Manager, askFirst, antiJobs []string) {
	b.approvals = m
	b.askFirst = askFirst
	b.antiJobs = antiJobs
}

// SetRouter configures automatic per-task model selection and fallbacks.
func (b *Bot) SetRouter(r *Router) {
	b.router = r
}

// SetExtraPrompt registers a function whose text is appended to the system
// prompt on every turn (e.g. enabled skills).
func (b *Bot) SetExtraPrompt(fn func() string) {
	b.extraPrompt = fn
}

// SetUsageSink registers the billing/usage recorder called after every turn.
func (b *Bot) SetUsageSink(fn UsageSink) {
	b.usageSink = fn
}

// Tools returns the names of the tools this bot can call.
func (b *Bot) Tools() []string {
	if b.tools == nil {
		return nil
	}
	return b.tools.Names()
}

// Usage returns a snapshot of this bot's usage counters.
func (b *Bot) Usage() Usage { return b.usage.snapshot() }

// DailyTokenLimit returns the configured daily token cap (0 = unlimited).
func (b *Bot) DailyTokenLimit() int64 { return b.dailyLimit }

// SetBannedWords configures case-insensitive substrings blocked in input and
// output. Empty clears the filter.
func (b *Bot) SetBannedWords(words []string) {
	out := make([]string, 0, len(words))
	for _, w := range words {
		if w = strings.ToLower(strings.TrimSpace(w)); w != "" {
			out = append(out, w)
		}
	}
	b.banned = out
}

// SetPromptGuard configures prompt-injection detection, block-vs-warn mode and
// untrusted tool-output isolation.
func (b *Bot) SetPromptGuard(enabled, block, isolate bool) {
	b.guardEnabled = enabled
	b.guardBlock = block
	b.isolateTools = isolate
}

// blocked returns true when s contains a banned word.
func (b *Bot) blocked(s string) bool {
	if len(b.banned) == 0 || s == "" {
		return false
	}
	lower := strings.ToLower(s)
	for _, w := range b.banned {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// Reply runs one assistant turn for convID without streaming.
func (b *Bot) Reply(ctx context.Context, convID, text string) (string, error) {
	return b.ReplyStreamImages(ctx, convID, text, nil, nil)
}

// ReplyStream runs one assistant turn and streams content deltas to onDelta.
func (b *Bot) ReplyStream(ctx context.Context, convID, text string, onDelta func(delta string)) (string, error) {
	return b.ReplyStreamImages(ctx, convID, text, nil, onDelta)
}

// ReplyStreamImages runs one assistant turn with optional image inputs (http(s)
// URLs or data:image URLs). Turns on the same conversation are serialized;
// different conversations run concurrently.
func (b *Bot) ReplyStreamImages(ctx context.Context, convID, text string, images []string, onDelta func(delta string)) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" && len(images) == 0 {
		return "", fmt.Errorf("bot %q: empty message", b.name)
	}
	if b.maxInput > 0 && text != "" {
		if n := utf8.RuneCountInString(text); n > b.maxInput {
			return "", errs.E(errs.InputTooLong, "message has %d characters, limit is %d", n, b.maxInput)
		}
	}
	if err := validateImages(images); err != nil {
		return "", err
	}
	if b.blocked(text) {
		moderation.Inc("input")
		botTurns.Inc(b.name, "blocked")
		return "", errs.E(errs.Blocked, "message blocked by content filter")
	}
	if b.guardEnabled {
		if hits := DetectPromptInjection(text); len(hits) > 0 {
			moderation.Inc("injection_input")
			b.log.Warn("prompt-injection heuristics matched input", "conv", convID, "patterns", strings.Join(hits, ","))
			if b.guardBlock {
				botTurns.Inc(b.name, "blocked")
				return "", errs.E(errs.Blocked, "message blocked by prompt-injection filter")
			}
		}
	}
	if b.dailyLimit > 0 && b.usage.todayTokens() >= b.dailyLimit {
		b.usage.recordError()
		botTurns.Inc(b.name, "quota")
		return "", errs.E(errs.Quota, "daily token limit reached (%d tokens)", b.dailyLimit)
	}

	unlock := b.lock(convID)
	defer unlock()

	activeTurns.Inc(b.name)
	defer activeTurns.Dec(b.name)

	conv, err := b.sessions.Load(convID)
	if err != nil {
		return "", err
	}

	history := trimHistory(conv.Messages, b.maxHist, b.maxContext)

	msgs := make([]llm.Message, 0, len(history)+4)
	msgs = append(msgs, llm.Message{Role: "system", Content: b.systemPrompt(ctx)})
	for _, m := range history {
		msgs = append(msgs, llm.Message{Role: m.Role, Content: m.Content})
	}
	msgs = append(msgs, llm.Message{Role: "user", Content: text, ImageURLs: images})

	start := time.Now()
	reply, stats, err := b.runAgent(ctx, msgs, onDelta, RouteInput{Text: text, HasImages: len(images) > 0, HasTools: b.tools != nil && len(b.tools.Defs()) > 0})
	latency := time.Since(start)
	b.usage.recordTurn(int64(stats.promptTokens), int64(stats.completionTokens), int64(stats.toolCalls), err != nil)
	b.emitUsage(ctx, stats, latency, err)
	if err != nil {
		botTurns.Inc(b.name, "error")
		if errs.KindOf(err) == "" {
			return "", errs.Wrap(errs.Unavailable, err)
		}
		return "", err
	}
	if b.blocked(reply) {
		moderation.Inc("output")
		botTurns.Inc(b.name, "blocked")
		return "", errs.E(errs.Blocked, "reply blocked by content filter")
	}
	botTurns.Inc(b.name, "ok")

	now := time.Now()
	storedText := text
	if storedText == "" {
		storedText = "[图片]"
	}
	conv.Messages = append(conv.Messages,
		session.Message{Role: "user", Content: storedText, Time: now},
		session.Message{Role: "assistant", Content: reply, Time: now},
	)
	if b.maxHist > 0 && len(conv.Messages) > b.maxHist {
		conv.Messages = conv.Messages[len(conv.Messages)-b.maxHist:]
	}
	conv.UpdatedAt = now
	if err := b.sessions.Save(conv); err != nil {
		// The reply is still valid; only history persistence failed.
		b.log.Error("save session failed", "conv", convID, "err", err)
	}
	b.log.Info("turn finished", "conv", convID, "elapsed_ms", time.Since(start).Milliseconds(),
		"reply_chars", utf8.RuneCountInString(reply), "tool_calls", stats.toolCalls,
		"prompt_tokens", stats.promptTokens, "completion_tokens", stats.completionTokens)
	return reply, nil
}

func validateImages(images []string) error {
	if len(images) > maxImagesPerTurn {
		return errs.E(errs.BadRequest, "too many images (max %d)", maxImagesPerTurn)
	}
	for i, raw := range images {
		u := strings.TrimSpace(raw)
		if u == "" {
			return errs.E(errs.BadRequest, "image %d is empty", i+1)
		}
		if len(u) > maxImageURLLength {
			return errs.E(errs.BadRequest, "image %d exceeds %s", i+1, maxImageURLLengthS)
		}
		lower := strings.ToLower(u)
		switch {
		case strings.HasPrefix(lower, "data:image/"):
			if !strings.Contains(lower, ";base64,") {
				return errs.E(errs.BadRequest, "image %d data URL must be base64 encoded", i+1)
			}
		case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		default:
			return errs.E(errs.BadRequest, "image %d must be an http(s) URL or data:image URL", i+1)
		}
	}
	return nil
}

// turnStats accumulates model usage across the rounds of one turn.
type turnStats struct {
	promptTokens     int
	completionTokens int
	totalTokens      int
	toolCalls        int
	model            string
}

// emitUsage forwards one turn to the configured usage sink with the caller
// identity taken from the turn metadata in ctx.
func (b *Bot) emitUsage(ctx context.Context, stats turnStats, latency time.Duration, turnErr error) {
	if b.usageSink == nil {
		return
	}
	turn, _ := tool.TurnFrom(ctx)
	uid := turn.AccountUserID
	if uid == 0 && (turn.Platform == "" || turn.Platform == "http") && turn.UserID != "" {
		if id, err := strconv.ParseInt(turn.UserID, 10, 64); err == nil {
			uid = id
		}
	}
	model := stats.model
	if model == "" {
		model = b.model
	}
	outcome := "ok"
	if turnErr != nil {
		outcome = "error"
	}
	rec := UsageRecord{
		Bot: b.name, Model: model, Platform: turn.Platform, ConvID: turn.ConvID,
		RequestID: turn.RequestID, UserID: uid, APIKeyID: turn.APIKeyID,
		PromptTokens: int64(stats.promptTokens), CompletionTokens: int64(stats.completionTokens),
		TotalTokens: int64(stats.totalTokens),
		ToolCalls:   stats.toolCalls, Outcome: outcome, Latency: latency,
	}
	if rec.TotalTokens == 0 {
		rec.TotalTokens = rec.PromptTokens + rec.CompletionTokens
	}
	b.usageSink(ctx, rec)
}

// runAgent is the tool-calling loop. It returns the concatenation of all
// assistant text emitted across rounds.
func (b *Bot) runAgent(ctx context.Context, msgs []llm.Message, onDelta func(string), in RouteInput) (string, turnStats, error) {
	var stats turnStats
	maxRounds := b.maxRounds
	if maxRounds <= 0 {
		maxRounds = defaultMaxToolRound
	}
	var defs []llm.ToolDef
	if b.tools != nil {
		defs = b.tools.Defs()
	}
	var cands []candidate
	if b.router != nil {
		cands = b.router.Candidates(in, b.client, b.model)
	}
	if len(cands) == 0 {
		cands = []candidate{{Client: b.client, Model: b.model, Spec: "default"}}
	}

	var parts []string
	for round := 0; round <= maxRounds; round++ {
		var (
			resp      *llm.Response
			err       error
			usedModel = cands[0].Model
		)
		for ci, cand := range cands {
			if cand.Client == nil {
				continue
			}
			req := llm.Request{Model: cand.Model, Messages: msgs, Tools: defs}
			roundStart := time.Now()
			if onDelta != nil {
				resp, err = cand.Client.ChatStream(ctx, req, onDelta)
			} else {
				resp, err = cand.Client.Chat(ctx, req)
			}
			llmDuration.Observe(time.Since(roundStart).Seconds(), b.name, cand.Model)
			if err == nil {
				usedModel = cand.Model
				break
			}
			llmRequests.Inc(b.name, cand.Model, "error")
			b.log.Warn("model call failed, trying next candidate", "round", round, "model", cand.Model, "candidate", ci, "err", err)
		}
		if err != nil {
			if len(parts) == 0 {
				return "", stats, err
			}
			b.log.Warn("model call failed mid-turn, returning partial reply", "round", round, "err", err)
			break
		}
		llmRequests.Inc(b.name, usedModel, "ok")
		stats.model = usedModel
		stats.promptTokens += resp.Usage.PromptTokens
		stats.completionTokens += resp.Usage.CompletionTokens
		if resp.Usage.TotalTokens > 0 {
			stats.totalTokens += resp.Usage.TotalTokens
		} else {
			stats.totalTokens += resp.Usage.PromptTokens + resp.Usage.CompletionTokens
		}
		if resp.Usage.PromptTokens > 0 {
			llmTokens.Add(float64(resp.Usage.PromptTokens), b.name, usedModel, "prompt")
		}
		if resp.Usage.CompletionTokens > 0 {
			llmTokens.Add(float64(resp.Usage.CompletionTokens), b.name, usedModel, "completion")
		}
		if c := strings.TrimSpace(resp.Content); c != "" {
			parts = append(parts, c)
		}
		if len(resp.ToolCalls) == 0 || len(defs) == 0 {
			break
		}
		if round == maxRounds {
			parts = append(parts, "（需要的步骤过多，我先停在这里。可以把问题拆小一点再问我。）")
			break
		}

		b.log.Debug("model requested tools", "round", round, "calls", len(resp.ToolCalls))
		msgs = append(msgs, llm.Message{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls})
		for _, tc := range resp.ToolCalls {
			stats.toolCalls++
			result := b.executeTool(ctx, tc)
			if r := []rune(result); len(r) > maxToolResultRunes {
				result = string(r[:maxToolResultRunes]) + "\n...(工具结果过长，已截断)"
			}
			if b.isolateTools {
				if hits := DetectPromptInjection(result); len(hits) > 0 {
					moderation.Inc("injection_tool")
					b.log.Warn("prompt-injection heuristics matched tool output", "tool", tc.Function.Name, "patterns", strings.Join(hits, ","))
				}
				result = WrapUntrusted(tc.Function.Name, result)
			}
			msgs = append(msgs, llm.Message{Role: "tool", ToolCallID: tc.ID, Content: result})
		}
	}

	reply := strings.Join(parts, "\n\n")
	if strings.TrimSpace(reply) == "" {
		return "", stats, fmt.Errorf("bot %q: model returned no content", b.name)
	}
	return reply, stats, nil
}

// executeTool applies anti-job deny rules and human approval before running a
// model-requested tool call.
func (b *Bot) executeTool(ctx context.Context, tc llm.ToolCall) string {
	name := tc.Function.Name
	if approval.MatchAny(b.antiJobs, name) {
		b.log.Info("tool denied by anti-job policy", "tool", name)
		return fmt.Sprintf("error: tool %q is forbidden by this bot's anti-job policy; do not retry, tell the user it is not allowed.", name)
	}
	if b.approvals != nil && approval.MatchAny(b.askFirst, name) {
		turn, _ := tool.TurnFrom(ctx)
		uid, requester := approvalIdentity(turn)
		args := tc.Function.Arguments
		if len(args) > 4000 {
			args = args[:4000] + "..."
		}
		approved, reason := b.approvals.Ask(ctx, approval.Request{
			UserID: uid, Requester: requester, Bot: b.name, Platform: turn.Platform, ChannelID: turn.ChannelID,
			ConvID: turn.ConvID, Tool: name, Args: args,
		})
		if !approved {
			b.log.Info("tool not approved", "tool", name, "reason", reason)
			return fmt.Sprintf("error: tool %q requires human approval and was not executed (%s). Tell the user the action was not approved and what you intended to do.", name, reason)
		}
	}
	return b.tools.Execute(ctx, name, json.RawMessage(tc.Function.Arguments))
}

// Reset clears the stored history of convID.
func (b *Bot) Reset(_ context.Context, convID string) error {
	unlock := b.lock(convID)
	defer unlock()
	return b.sessions.Reset(convID)
}

// approvalIdentity derives a stable, platform-prefixed requester identity and
// an account user id (when the turn comes from a local account) from turn.
func approvalIdentity(turn tool.Turn) (int64, string) {
	if turn.AccountUserID > 0 {
		return turn.AccountUserID, "user:" + strconv.FormatInt(turn.AccountUserID, 10)
	}
	if (turn.Platform == "" || turn.Platform == "http") && turn.UserID != "" {
		if id, err := strconv.ParseInt(turn.UserID, 10, 64); err == nil && id > 0 {
			return id, "user:" + strconv.FormatInt(id, 10)
		}
	}
	switch {
	case turn.Platform != "" && turn.UserID != "":
		return 0, turn.Platform + ":" + turn.UserID
	case turn.Platform != "" && turn.ChannelID != "":
		return 0, turn.Platform + ":channel:" + turn.ChannelID
	case turn.ConvID != "":
		return 0, "conv:" + turn.ConvID
	}
	return 0, ""
}

func (b *Bot) lock(convID string) func() {
	b.lockMu.Lock()
	if b.locks == nil {
		b.locks = make(map[string]*convLock)
	}
	l := b.locks[convID]
	if l == nil {
		l = &convLock{}
		b.locks[convID] = l
	}
	l.refs++
	b.lockMu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		b.lockMu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(b.locks, convID)
		}
		b.lockMu.Unlock()
	}
}

// trimHistory applies the message-count and rune-budget limits, keeping the
// most recent messages.
func trimHistory(history []session.Message, maxCount, maxChars int) []session.Message {
	if maxCount > 0 && len(history) > maxCount {
		history = history[len(history)-maxCount:]
	}
	if maxChars <= 0 || len(history) == 0 {
		return history
	}
	total := 0
	start := len(history)
	for i := len(history) - 1; i >= 0; i-- {
		n := utf8.RuneCountInString(history[i].Content)
		if total+n > maxChars && start < len(history) {
			break
		}
		total += n
		start = i
		if total >= maxChars {
			break
		}
	}
	return history[start:]
}

// systemPrompt assembles the persona, current time (optional) and, if present,
// the long-term memory file scoped to the current caller identity. The memory
// file is re-read on every turn so manual edits take effect without a restart.
func (b *Bot) systemPrompt(ctx context.Context) string {
	parts := make([]string, 0, 3)
	persona := strings.TrimSpace(b.system)
	if persona == "" {
		persona = defaultSystemPrompt
	}
	parts = append(parts, persona)

	if b.injectTime {
		now := time.Now()
		parts = append(parts, "Current date and time: "+now.Format("2006-01-02 15:04 MST, Monday")+" ("+now.Location().String()+")")
	}

	if b.memoryBase != "" {
		turn, _ := tool.TurnFrom(ctx)
		memPath := tool.ResolveMemoryPath(b.memoryBase, turn)
		if data, err := os.ReadFile(memPath); err == nil {
			if mem := strings.TrimSpace(string(data)); mem != "" {
				if r := []rune(mem); len(r) > maxMemoryRunes {
					mem = string(r[:maxMemoryRunes]) + "\n...(memory truncated)"
				}
				parts = append(parts, "## Long-term memory\n\n"+mem)
			}
		}
	}
	if b.extraPrompt != nil {
		if extra := strings.TrimSpace(b.extraPrompt()); extra != "" {
			parts = append(parts, extra)
		}
	}
	if b.guardEnabled || b.isolateTools {
		parts = append(parts, untrustedSystemRule)
	}
	return strings.Join(parts, "\n\n")
}
