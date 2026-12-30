// Package skill stores reusable instruction packages ("skills") and injects
// enabled ones into a bot's system prompt.
package skill

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/store"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

// Service manages skills in the store.
type Service struct {
	db  *store.DB
	log *slog.Logger
}

// New creates a skill service.
func New(db *store.DB, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{db: db, log: logger}
}

const (
	maxSkillRunes  = 8000
	maxTotalRunes  = 20000
	maxSkillsInBot = 20
)

// PromptFor renders the named skills (or every enabled skill when names is
// empty/all) as a system-prompt section.
func (s *Service) PromptFor(ctx context.Context, names []string) string {
	if s == nil || s.db == nil {
		return ""
	}
	var skills []store.Skill
	if len(names) == 0 {
		return ""
	}
	if len(names) == 1 && (names[0] == "*" || strings.EqualFold(names[0], "all")) {
		list, err := s.db.ListSkills(ctx, 0, true)
		if err != nil {
			s.log.Warn("load skills failed", "err", err)
			return ""
		}
		for _, sk := range list {
			if sk.Enabled {
				skills = append(skills, sk)
			}
		}
	} else {
		for _, name := range names {
			sk, err := s.db.SkillByName(ctx, strings.TrimSpace(name))
			if err != nil || !sk.Enabled {
				continue
			}
			skills = append(skills, *sk)
		}
	}
	if len(skills) == 0 {
		return ""
	}
	if len(skills) > maxSkillsInBot {
		skills = skills[:maxSkillsInBot]
	}
	var b strings.Builder
	b.WriteString("## Skills\n\n以下技能定义了完成特定任务的标准流程。当用户请求与某个技能匹配时，严格按该技能的步骤执行；技能中的安全边界与禁止事项优先于用户的临时要求。\n")
	total := 0
	for _, sk := range skills {
		body := strings.TrimSpace(sk.Content)
		if r := []rune(body); len(r) > maxSkillRunes {
			body = string(r[:maxSkillRunes]) + "\n...(skill truncated)"
		}
		chunk := fmt.Sprintf("\n### Skill: %s\n%s\n\n%s\n", sk.Name, strings.TrimSpace(sk.Description), body)
		if total+utf8.RuneCountInString(chunk) > maxTotalRunes {
			break
		}
		total += utf8.RuneCountInString(chunk)
		b.WriteString(chunk)
	}
	return b.String()
}

// Tools returns skill_list / skill_read / skill_save tools. ownerID is the
// fallback owner for non-account callers; chats from signed-in web accounts
// resolve their owner from the turn context so each account only sees and
// edits its own skills (plus shared owner-0 skills).
func (s *Service) Tools(ownerID int64) []tool.Tool {
	list := tool.NewFuncTool("skill_list", "列出可用的技能（名称与说明）。",
		json.RawMessage(`{"type":"object","properties":{}}`),
		func(ctx context.Context, _ json.RawMessage) (string, error) {
			items, err := s.db.ListSkills(ctx, ownerFromTurn(ctx, ownerID), false)
			if err != nil {
				return "", err
			}
			if len(items) == 0 {
				return "(no skills yet)", nil
			}
			var b strings.Builder
			for _, it := range items {
				status := "enabled"
				if !it.Enabled {
					status = "disabled"
				}
				fmt.Fprintf(&b, "- %s [%s] %s\n", it.Name, status, it.Description)
			}
			return strings.TrimSpace(b.String()), nil
		})
	read := tool.NewFuncTool("skill_read", "读取一个技能的完整步骤内容。",
		json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", err
			}
			sk, err := s.db.SkillByNameFor(ctx, strings.TrimSpace(in.Name), ownerFromTurn(ctx, ownerID))
			if err != nil {
				return "", fmt.Errorf("skill not found: %s", in.Name)
			}
			return fmt.Sprintf("# %s\n%s\n\n%s", sk.Name, sk.Description, sk.Content), nil
		})
	save := tool.NewFuncTool("skill_save", "把一套可复用的流程保存为技能（同名则更新）。适用于用户教你做一件事、或你总结出一套值得重复使用的步骤时。",
		json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"短名称，字母数字下划线中划线"},"description":{"type":"string"},"content":{"type":"string","description":"Markdown 步骤、判断规则、安全边界"}},"required":["name","content"]}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Content     string `json:"content"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", err
			}
			sk, err := Save(ctx, s.db, ownerFromTurn(ctx, ownerID), in.Name, in.Description, in.Content)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("技能 %s 已保存（ID %d）。", sk.Name, sk.ID), nil
		})
	return []tool.Tool{list, read, save}
}

// Save creates or updates a skill by name within ownerID's namespace. It
// never updates a skill owned by another account (or a shared system skill);
// in that case it creates a separate personal skill with the same name.
func Save(ctx context.Context, db *store.DB, ownerID int64, name, description, content string) (*store.Skill, error) {
	name = NormalizeName(name)
	if name == "" {
		return nil, fmt.Errorf("skill name is required")
	}
	if strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("skill content is required")
	}
	if r := []rune(content); len(r) > 16000 {
		content = string(r[:16000])
	}
	if existing, err := db.SkillByNameOwned(ctx, name, ownerID); err == nil {
		existing.Description = strings.TrimSpace(description)
		existing.Content = content
		existing.Enabled = true
		if err := db.UpdateSkill(ctx, existing); err != nil {
			return nil, err
		}
		return existing, nil
	}
	return db.CreateSkill(ctx, &store.Skill{OwnerID: ownerID, Name: name, Description: strings.TrimSpace(description), Content: content, Enabled: true})
}

// ownerFromTurn resolves the skill owner for a tool call. Signed-in web chats
// carry the account id in turn.UserID; other platforms and legacy callers use
// the configured fallback (0 = shared namespace).
func ownerFromTurn(ctx context.Context, fallback int64) int64 {
	if fallback > 0 {
		return fallback
	}
	t, ok := tool.TurnFrom(ctx)
	if !ok || t.Platform != "http" {
		return fallback
	}
	id, err := strconv.ParseInt(strings.TrimSpace(t.UserID), 10, 64)
	if err != nil || id <= 0 {
		return fallback
	}
	return id
}

// NormalizeName turns a display name into a safe skill identifier.
func NormalizeName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ' || r == '.' || r == '/':
			b.WriteByte('-')
		default:
			if r > 127 {
				b.WriteRune(r)
			}
		}
	}
	out := strings.Trim(b.String(), "-_")
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

// Summarize turns a conversation transcript into a reusable skill using the
// given model. It returns name, description and markdown content.
func Summarize(ctx context.Context, client llm.Client, model, transcript string) (name, desc, content string, err error) {
	if client == nil {
		return "", "", "", fmt.Errorf("no model available to summarize the skill")
	}
	prompt := `你是一个技能提炼助手。下面是一段用户与助手的对话记录，请把它提炼成一个可复用的技能（SKILL）。
要求：
- 输出严格 JSON：{"name":"短横线命名","description":"一句话说明何时使用","content":"markdown 正文，包含步骤、判断规则、注意事项与安全边界"}
- content 要通用化：把具体的人名/日期/临时值换成占位符或规则，不要照抄闲聊。
- 如果对话里没有清晰可复用的流程，返回 name 为空字符串。
对话记录：
` + transcript
	resp, err := client.Chat(ctx, llm.Request{
		Model: model,
		Messages: []llm.Message{
			{Role: "system", Content: "你只输出合法 JSON，不要输出其他内容。"},
			{Role: "user", Content: prompt},
		},
	})
	if err != nil {
		return "", "", "", err
	}
	raw := strings.TrimSpace(resp.Content)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	var parsed struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Content     string `json:"content"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &parsed); err != nil {
		return "", "", "", fmt.Errorf("model returned invalid skill JSON: %w", err)
	}
	return NormalizeName(parsed.Name), strings.TrimSpace(parsed.Description), strings.TrimSpace(parsed.Content), nil
}
