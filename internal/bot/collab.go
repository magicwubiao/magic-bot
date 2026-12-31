package bot

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/errs"
	"github.com/magicwubiao/magic-bot/internal/gateway"
	"github.com/magicwubiao/magic-bot/internal/session"
)

// AskBot lets one bot consult another bot synchronously. The consulted bot
// gets its own conversation keyed by the pair so repeated questions share
// context.
func (m *Manager) AskBot(ctx context.Context, from, to, convID, message string) (string, error) {
	to = strings.TrimSpace(to)
	if to == "" {
		return "", fmt.Errorf("target bot is required")
	}
	target, err := m.resolve(to)
	if err != nil {
		names := m.Names()
		return "", fmt.Errorf("unknown bot %q (available: %s)", to, strings.Join(names, ", "))
	}
	key := sessionKey(target.Name(), "collab:"+from+":"+convID)
	return target.ReplyStream(ctx, key, message, nil)
}

// groupConvID builds the scoped conversation id for a group chat. scope
// isolates conversations per account (or API key) so different users reusing
// the same group id never share history.
func groupConvID(scope, groupID string) string {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		groupID = "default"
	}
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return "group:" + groupID
	}
	return "group:" + scope + ":" + groupID
}

// groupStore returns the shared session store used by registered bots (all
// bots are built with the same store), or nil when no bot is registered.
func (m *Manager) groupStore() *session.Store {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, b := range m.bots {
		if b.sessions != nil {
			return b.sessions
		}
	}
	return nil
}

func (m *Manager) loadGroupConv(convID string) *session.Conversation {
	key := "group|" + convID
	store := m.groupStore()
	if store == nil {
		return &session.Conversation{ID: key}
	}
	conv, err := store.Load(key)
	if err != nil || conv == nil {
		return &session.Conversation{ID: key}
	}
	conv.ID = key
	return conv
}

func (m *Manager) appendGroupHistory(convID, userText, replyText string) {
	store := m.groupStore()
	if store == nil {
		return
	}
	conv := m.loadGroupConv(convID)
	now := time.Now()
	conv.Messages = append(conv.Messages,
		session.Message{Role: "user", Content: userText, Time: now},
		session.Message{Role: "assistant", Content: replyText, Time: now},
	)
	if len(conv.Messages) > 400 {
		conv.Messages = conv.Messages[len(conv.Messages)-400:]
	}
	conv.UpdatedAt = now
	_ = store.Save(conv)
}

// GroupReply runs a multi-bot group conversation: each bot sees the user
// message plus earlier bots' replies in this round and adds its own response.
func (m *Manager) GroupReply(ctx context.Context, groupID string, bots []string, text string) (string, error) {
	return m.GroupReplyStream(ctx, "", groupID, bots, text, nil)
}

// GroupReplyStream is GroupReply with optional streaming deltas. scope scopes
// the stored history to one account; the combined transcript is also saved as
// the group's conversation history.
func (m *Manager) GroupReplyStream(ctx context.Context, scope, groupID string, bots []string, text string, onDelta func(string)) (string, error) {
	if len(bots) == 0 {
		bots = []string{m.DefaultBot()}
	}
	convID := groupConvID(scope, groupID)
	transcript := "用户: " + text
	var out strings.Builder
	for i, name := range bots {
		b, err := m.resolve(strings.TrimSpace(name))
		if err != nil {
			return "", errs.E(errs.BadRequest, "unknown bot %q", name)
		}
		prompt := transcript
		if len(bots) > 1 {
			prompt += "\n\n（这是多机器人协作群聊。你是「" + b.Name() + "」。请基于以上对话给出你的专业意见；需要其他机器人的信息时可以调用 ask_bot 询问；不要重复别人已经说过的内容。）"
		}
		key := sessionKey(b.Name(), convID)
		if onDelta != nil {
			onDelta("\n\n**" + b.Name() + "**\n")
		}
		reply, err := b.ReplyStream(ctx, key, prompt, onDelta)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&out, "**%s**\n%s\n\n", b.Name(), strings.TrimSpace(reply))
		transcript += "\n[" + b.Name() + "]: " + reply
		if i < len(bots)-1 && ctx.Err() != nil {
			break
		}
	}
	result := strings.TrimSpace(out.String())
	m.appendGroupHistory(convID, text, result)
	return result, nil
}

// GroupHistory returns the stored transcript of a group conversation.
func (m *Manager) GroupHistory(scope, groupID string) ([]gateway.SessionMessage, error) {
	conv := m.loadGroupConv(groupConvID(scope, groupID))
	out := make([]gateway.SessionMessage, 0, len(conv.Messages))
	for _, msg := range conv.Messages {
		out = append(out, gateway.SessionMessage{Role: msg.Role, Content: msg.Content, Time: msg.Time})
	}
	return out, nil
}

// ResetGroup clears a group's stored transcript and every bot's per-group
// conversation for that scope.
func (m *Manager) ResetGroup(ctx context.Context, scope, groupID string) error {
	convID := groupConvID(scope, groupID)
	if store := m.groupStore(); store != nil {
		if err := store.Reset("group|" + convID); err != nil {
			return err
		}
	}
	m.mu.RLock()
	bots := make([]*Bot, 0, len(m.bots))
	for _, b := range m.bots {
		bots = append(bots, b)
	}
	m.mu.RUnlock()
	for _, b := range bots {
		_ = b.Reset(ctx, sessionKey(b.Name(), convID))
	}
	return nil
}

// BotProvisionerFunc creates a runtime bot from a template spec.
type BotProvisionerFunc func(ctx context.Context, spec gateway.BotSpec) (string, error)

// SetProvisioner wires template installation to the runtime bot factory.
func (m *Manager) SetProvisioner(fn BotProvisionerFunc) {
	m.mu.Lock()
	m.provisioner = fn
	m.mu.Unlock()
}

// ProvisionBot implements gateway.BotProvisioner.
func (m *Manager) ProvisionBot(ctx context.Context, spec gateway.BotSpec) (string, error) {
	m.mu.RLock()
	fn := m.provisioner
	m.mu.RUnlock()
	if fn == nil {
		return "", fmt.Errorf("runtime bot provisioning is not configured")
	}
	return fn(ctx, spec)
}

// BotUpdaterFunc rebuilds an existing runtime bot from an updated spec.
type BotUpdaterFunc func(ctx context.Context, spec gateway.BotSpec) (string, error)

// SetUpdater wires runtime bot editing to the bot factory.
func (m *Manager) SetUpdater(fn BotUpdaterFunc) {
	m.mu.Lock()
	m.updater = fn
	m.mu.Unlock()
}

// UpdateBot implements gateway.BotUpdater.
func (m *Manager) UpdateBot(ctx context.Context, spec gateway.BotSpec) (string, error) {
	m.mu.RLock()
	fn := m.updater
	m.mu.RUnlock()
	if fn == nil {
		return "", fmt.Errorf("runtime bot editing is not configured")
	}
	return fn(ctx, spec)
}

// Has reports whether a bot with name is registered.
func (m *Manager) Has(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.bots[name]
	return ok
}
