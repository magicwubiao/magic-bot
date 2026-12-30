package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/schedule"
)

// RemindTools returns remind / list_reminders / cancel_reminder bound to sched.
// Reminders are scoped to the conversation that created them.
func RemindTools(sched *schedule.Scheduler) []Tool {
	if sched == nil {
		return nil
	}

	remind := NewFuncTool(
		"remind",
		"设置一次性定时提醒，到点后系统会主动在该会话里发消息提醒用户。适合“10 分钟后提醒我…”“明天 9 点提醒我…”这类请求。",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"when": {"type": "string", "description": "提醒时间：相对时长如 10m、2h；当天时间如 15:30；日期时间如 2026-12-31 09:00 或 RFC3339"},
				"text": {"type": "string", "description": "提醒内容，一句话"}
			},
			"required": ["when", "text"]
		}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				When string `json:"when"`
				Text string `json:"text"`
			}
			if err := decodeArgs(args, &in); err != nil {
				return "", err
			}
			turn, ok := TurnFrom(ctx)
			if !ok || turn.Platform == "" || turn.ChannelID == "" {
				return "", fmt.Errorf("当前会话不支持设置提醒")
			}
			now := time.Now()
			due, err := parseWhen(in.When, now)
			if err != nil {
				return "", err
			}
			if !due.After(now) {
				return "", fmt.Errorf("提醒时间必须在未来")
			}
			job, err := sched.Add(turn.BotName, turn.Platform, reminderChannel(turn), in.Text, due)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("已设置提醒（ID: %s，时间: %s）", job.ID, due.Format("2006-01-02 15:04:05 MST")), nil
		},
	)

	list := NewFuncTool(
		"list_reminders",
		"列出当前会话尚未触发的提醒。",
		json.RawMessage(`{"type": "object", "properties": {}}`),
		func(ctx context.Context, _ json.RawMessage) (string, error) {
			turn, ok := TurnFrom(ctx)
			if !ok {
				return "", fmt.Errorf("当前会话不支持提醒")
			}
			jobs := sched.List(turn.BotName, turn.Platform, reminderChannel(turn))
			if len(jobs) == 0 {
				return "当前会话没有待触发的提醒。", nil
			}
			var b strings.Builder
			for _, j := range jobs {
				fmt.Fprintf(&b, "%s  %s  %s\n", j.ID, j.DueAt.Format("2006-01-02 15:04"), j.Text)
			}
			return strings.TrimSpace(b.String()), nil
		},
	)

	cancel := NewFuncTool(
		"cancel_reminder",
		"取消当前会话中的某条提醒，需要提供 list_reminders 返回的 ID。",
		json.RawMessage(`{
			"type": "object",
			"properties": {"id": {"type": "string", "description": "提醒 ID，如 r-1a2b3c4d"}},
			"required": ["id"]
		}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				ID string `json:"id"`
			}
			if err := decodeArgs(args, &in); err != nil {
				return "", err
			}
			turn, ok := TurnFrom(ctx)
			if !ok {
				return "", fmt.Errorf("当前会话不支持提醒")
			}
			if !sched.Cancel(strings.TrimSpace(in.ID), turn.BotName, turn.Platform, reminderChannel(turn)) {
				return "", fmt.Errorf("未找到提醒 %q（可用 list_reminders 查看）", in.ID)
			}
			return "已取消提醒 " + strings.TrimSpace(in.ID), nil
		},
	)

	return []Tool{remind, list, cancel}
}

// reminderChannel scopes web-console reminders to the owner's conversation
// namespace so the SSE notification hub can route them back to the account.
func reminderChannel(turn Turn) string {
	if turn.Platform == "http" && turn.ConvID != "" {
		return turn.ConvID
	}
	return turn.ChannelID
}

// parseWhen accepts a Go duration ("10m", "2h"), RFC3339, common local date
// formats, or "HH:MM" (today, or tomorrow if already past).
func parseWhen(when string, now time.Time) (time.Time, error) {
	w := strings.TrimSpace(when)
	if w == "" {
		return time.Time{}, fmt.Errorf("when is required")
	}
	if d, err := time.ParseDuration(w); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("when must be in the future")
		}
		return now.Add(d), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, w, now.Location()); err == nil {
			return t, nil
		}
	}
	if t, err := time.ParseInLocation("15:04", w, now.Location()); err == nil {
		due := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
		if !due.After(now) {
			due = due.AddDate(0, 0, 1)
		}
		return due, nil
	}
	return time.Time{}, fmt.Errorf("无法解析时间 %q，请使用如 10m、2h、15:30、2026-12-31 09:00 或 RFC3339 格式", when)
}
