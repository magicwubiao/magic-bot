package tool

import (
	"context"
	"encoding/json"
	"fmt"
)

// AskBotFunc asks another bot and returns its reply.
type AskBotFunc func(ctx context.Context, from, to, convID, message string) (string, error)

// AskBotTool exposes ask_bot to a bot so teams of bots can consult each other
// and hand off questions during a conversation.
func AskBotTool(self string, fn AskBotFunc) Tool {
	return NewFuncTool(
		"ask_bot",
		"向另一个机器人提问或请求协助（多 Bot 协作）。适合把需要其他专长的问题交给对应机器人，例如向研究 Bot 要资料、向审阅 Bot 要检查意见。",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"bot": {"type": "string", "description": "目标机器人名称"},
				"message": {"type": "string", "description": "要问它的问题或交给它的任务"}
			},
			"required": ["bot", "message"]
		}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Bot     string `json:"bot"`
				Message string `json:"message"`
			}
			if err := decodeArgs(args, &in); err != nil {
				return "", err
			}
			if fn == nil {
				return "", fmt.Errorf("multi-bot collaboration is not configured")
			}
			conv := "conv"
			if t, ok := TurnFrom(ctx); ok && t.ConvID != "" {
				conv = t.ConvID
			}
			return fn(ctx, self, in.Bot, conv, in.Message)
		})
}
