package bot

import (
	"context"
	"fmt"
	"strings"

	"github.com/magicwubiao/magic-bot/internal/errs"
	"github.com/magicwubiao/magic-bot/internal/gateway"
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

// GroupReply runs a multi-bot group conversation: each bot sees the user
// message plus earlier bots' replies in this round and adds its own response.
func (m *Manager) GroupReply(ctx context.Context, groupID string, bots []string, text string) (string, error) {
	if len(bots) == 0 {
		bots = []string{m.DefaultBot()}
	}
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
		key := sessionKey(b.Name(), "group:"+groupID)
		reply, err := b.ReplyStream(ctx, key, prompt, nil)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&out, "**%s**\n%s\n\n", b.Name(), strings.TrimSpace(reply))
		transcript += "\n[" + b.Name() + "]: " + reply
		if i < len(bots)-1 && ctx.Err() != nil {
			break
		}
	}
	return strings.TrimSpace(out.String()), nil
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
