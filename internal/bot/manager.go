package bot

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/magicwubiao/magic-bot/internal/errs"
	"github.com/magicwubiao/magic-bot/internal/gateway"
	"github.com/magicwubiao/magic-bot/internal/llm"
)

// ProviderInfo describes one configured LLM provider for model routing and
// the OpenAI-compatible gateway.
type ProviderInfo struct {
	Name           string
	DefaultModel   string
	EmbeddingModel string
	STTModel       string
	TTSModel       string
	TTSVoice       string
	ImageModel     string
	Client         llm.Client
}

// Manager owns the configured bots and routes requests by name.
// It satisfies gateway.Handler plus the optional lister interfaces.
type Manager struct {
	mu          sync.RWMutex
	bots        map[string]*Bot
	owners      map[string]int64
	providers   map[string]ProviderInfo
	defaultBot  string
	provisioner BotProvisionerFunc
	updater     BotUpdaterFunc
	usageSink   UsageSink
}

// NewManager creates an empty manager with the given default bot name.
func NewManager(defaultBot string) *Manager {
	return &Manager{
		bots: make(map[string]*Bot), owners: make(map[string]int64),
		providers: make(map[string]ProviderInfo), defaultBot: defaultBot,
	}
}

// AddProvider registers a provider for OpenAI-compatible model routing.
func (m *Manager) AddProvider(p ProviderInfo) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.providers[p.Name] = p
}

// SetPromptGuard applies prompt-injection defenses to every registered bot.
func (m *Manager) SetPromptGuard(enabled, block, isolate bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, b := range m.bots {
		b.SetPromptGuard(enabled, block, isolate)
	}
}

// SetBannedWords applies the content filter to every registered bot.
func (m *Manager) SetBannedWords(words []string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, b := range m.bots {
		b.SetBannedWords(words)
	}
}

// ChatModel resolves a gateway model name to a client and real model id. It
// accepts a bot name, a provider name, a provider's default model, or
// "<provider>/<model>".
func (m *Manager) ChatModel(name string) (llm.Client, string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", false
	}
	if b, ok := m.bots[name]; ok {
		return b.client, b.model, true
	}
	if p, ok := m.providers[name]; ok {
		return p.Client, p.DefaultModel, true
	}
	for _, p := range m.providers {
		if p.DefaultModel == name {
			return p.Client, name, true
		}
	}
	if prov, model, ok := strings.Cut(name, "/"); ok {
		if p, exists := m.providers[prov]; exists && model != "" {
			return p.Client, model, true
		}
	}
	return nil, "", false
}

// Models lists the model identifiers exposed by /v1/models.
func (m *Manager) Models() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	seen := map[string]struct{}{}
	var out []string
	add := func(s string) {
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	for _, p := range m.providers {
		if p.DefaultModel != "" {
			add(p.DefaultModel)
			add(p.Name + "/" + p.DefaultModel)
		}
		for _, extra := range []string{p.EmbeddingModel, p.STTModel, p.TTSModel, p.ImageModel} {
			if extra != "" {
				add(extra)
				add(p.Name + "/" + extra)
			}
		}
	}
	sort.Strings(out)
	return out
}

// EmbeddingProvider returns the first provider configured with an embedding
// model.
func (m *Manager) EmbeddingProvider() (llm.Embedder, string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.providers))
	for n := range m.providers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := m.providers[n]
		if p.EmbeddingModel == "" {
			continue
		}
		if emb, ok := p.Client.(llm.Embedder); ok {
			return emb, p.EmbeddingModel, true
		}
	}
	return nil, "", false
}

// SetUsageSink installs the usage recorder on every registered bot and on
// bots added later (e.g. template-provisioned bots).
func (m *Manager) SetUsageSink(fn UsageSink) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.usageSink = fn
	for _, b := range m.bots {
		b.SetUsageSink(fn)
	}
}

// Add registers a bot under its name. Adding the same name twice replaces it.
func (m *Manager) Add(b *Bot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.usageSink != nil {
		b.SetUsageSink(m.usageSink)
	}
	m.bots[b.Name()] = b
}

// SetOwner records which account owns a dynamically provisioned bot (0 means
// shared / statically configured).
func (m *Manager) SetOwner(name string, ownerID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ownerID <= 0 {
		delete(m.owners, name)
		return
	}
	m.owners[name] = ownerID
}

// OwnerOf returns the owning account id of a registered bot (0 if shared).
func (m *Manager) OwnerOf(name string) int64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.owners[name]
}

// Remove unregisters a bot at runtime. It returns false if no such bot exists.
func (m *Manager) Remove(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.bots[name]; !ok {
		return false
	}
	delete(m.bots, name)
	delete(m.owners, name)
	return true
}

// DefaultBot returns the name used when a caller does not pin a bot.
func (m *Manager) DefaultBot() string { return m.defaultBot }

// Names returns the registered bot names, sorted.
func (m *Manager) Names() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.bots))
	for name := range m.bots {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Reply routes a message to the named bot (empty name = default bot).
func (m *Manager) Reply(ctx context.Context, botName, convID, text string) (string, error) {
	return m.ReplyStream(ctx, botName, convID, text, nil)
}

// ReplyStream routes a streaming message to the named bot.
func (m *Manager) ReplyStream(ctx context.Context, botName, convID, text string, onDelta func(delta string)) (string, error) {
	b, err := m.resolve(botName)
	if err != nil {
		return "", err
	}
	return b.ReplyStream(ctx, sessionKey(b.Name(), convID), text, onDelta)
}

// ReplyStreamImages routes a streaming message with optional images to the
// named bot.
func (m *Manager) ReplyStreamImages(ctx context.Context, botName, convID, text string, images []string, onDelta func(delta string)) (string, error) {
	b, err := m.resolve(botName)
	if err != nil {
		return "", err
	}
	return b.ReplyStreamImages(ctx, sessionKey(b.Name(), convID), text, images, onDelta)
}

// Reset clears the conversation history for the named bot (empty name = default bot).
func (m *Manager) Reset(ctx context.Context, botName, convID string) error {
	b, err := m.resolve(botName)
	if err != nil {
		return err
	}
	return b.Reset(ctx, sessionKey(b.Name(), convID))
}

// ListBots implements gateway.BotLister.
func (m *Manager) ListBots() []gateway.BotInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.bots))
	for name := range m.bots {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]gateway.BotInfo, 0, len(names))
	for _, name := range names {
		b := m.bots[name]
		out = append(out, gateway.BotInfo{
			Name:        b.Name(),
			DisplayName: b.DisplayName(),
			Model:       b.Model(),
			Tools:       b.Tools(),
			Default:     b.Name() == m.defaultBot,
			OwnerID:     m.owners[name],
		})
	}
	return out
}

// ListSessions implements gateway.SessionLister for one bot.
func (m *Manager) ListSessions(botName string) ([]gateway.SessionSummary, error) {
	out, _, err := m.ListSessionsPage(botName, "", 0, 0)
	return out, err
}

// ListSessionsPage implements gateway.SessionPager: it returns one page of
// session metadata for sessions whose id (after the bot prefix) starts with
// prefix, without loading message bodies.
func (m *Manager) ListSessionsPage(botName, prefix string, limit, offset int) ([]gateway.SessionSummary, int, error) {
	b, err := m.resolve(botName)
	if err != nil {
		return nil, 0, err
	}
	fullPrefix := b.Name() + "|" + prefix
	summaries, total, err := b.sessions.ListSummaries(fullPrefix, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	strip := b.Name() + "|"
	out := make([]gateway.SessionSummary, 0, len(summaries))
	for _, c := range summaries {
		out = append(out, gateway.SessionSummary{
			ID:        strings.TrimPrefix(c.ID, strip),
			Title:     c.Title,
			UpdatedAt: c.UpdatedAt,
			Messages:  c.Messages,
		})
	}
	return out, total, nil
}

// SearchSessionsPage implements gateway.SessionSearcher: like
// ListSessionsPage but keeps only sessions whose title (or id) matches query.
func (m *Manager) SearchSessionsPage(botName, prefix, query string, limit, offset int) ([]gateway.SessionSummary, int, error) {
	b, err := m.resolve(botName)
	if err != nil {
		return nil, 0, err
	}
	fullPrefix := b.Name() + "|" + prefix
	summaries, total, err := b.sessions.SearchSummaries(fullPrefix, query, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	strip := b.Name() + "|"
	out := make([]gateway.SessionSummary, 0, len(summaries))
	for _, c := range summaries {
		out = append(out, gateway.SessionSummary{
			ID:        strings.TrimPrefix(c.ID, strip),
			Title:     c.Title,
			UpdatedAt: c.UpdatedAt,
			Messages:  c.Messages,
		})
	}
	return out, total, nil
}

// SetSessionTitle implements gateway.SessionRenamer: it renames a stored
// conversation (empty title reverts to the derived first-message label).
func (m *Manager) SetSessionTitle(botName, sessionID, title string) error {
	b, err := m.resolve(botName)
	if err != nil {
		return err
	}
	return b.sessions.SetTitle(sessionKey(b.Name(), sessionID), title)
}

// GetSession implements gateway.SessionReader.
func (m *Manager) GetSession(botName, sessionID string) (*gateway.SessionDetail, error) {
	b, err := m.resolve(botName)
	if err != nil {
		return nil, err
	}
	conv, err := b.sessions.Load(sessionKey(b.Name(), sessionID))
	if err != nil {
		return nil, err
	}
	detail := &gateway.SessionDetail{
		SessionSummary: gateway.SessionSummary{
			ID:        sessionID,
			Title:     conv.DisplayTitle(),
			UpdatedAt: conv.UpdatedAt,
			Messages:  len(conv.Messages),
		},
		Messages: make([]gateway.SessionMessage, 0, len(conv.Messages)),
	}
	for _, msg := range conv.Messages {
		detail.Messages = append(detail.Messages, gateway.SessionMessage{Role: msg.Role, Content: msg.Content, Time: msg.Time})
	}
	return detail, nil
}

// Usage implements gateway.UsageReporter. An empty botName returns all bots.
func (m *Manager) Usage(botName string) ([]gateway.UsageInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var names []string
	if botName == "" {
		for name := range m.bots {
			names = append(names, name)
		}
		sort.Strings(names)
	} else {
		name := botName
		if _, ok := m.bots[name]; !ok {
			return nil, fmt.Errorf("unknown bot %q", name)
		}
		names = []string{name}
	}
	out := make([]gateway.UsageInfo, 0, len(names))
	for _, n := range names {
		b := m.bots[n]
		u := b.Usage()
		out = append(out, gateway.UsageInfo{
			Bot:              n,
			Requests:         u.Requests,
			Errors:           u.Errors,
			PromptTokens:     u.PromptTokens,
			CompletionTokens: u.CompletionTokens,
			TotalTokens:      u.TotalTokens,
			ToolCalls:        u.ToolCalls,
			Day:              u.Day,
			DayTokens:        u.DayTokens,
			DailyTokenLimit:  b.DailyTokenLimit(),
			UpdatedAt:        u.UpdatedAt,
		})
	}
	return out, nil
}

func (m *Manager) resolve(name string) (*Bot, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if name == "" {
		name = m.defaultBot
	}
	b, ok := m.bots[name]
	if !ok {
		return nil, errs.E(errs.BadRequest, "unknown bot %q", name)
	}
	return b, nil
}

// sessionKey namespaces a conversation id by bot so two bots addressed over
// the same channel never share history.
func sessionKey(botName, convID string) string {
	return botName + "|" + convID
}
