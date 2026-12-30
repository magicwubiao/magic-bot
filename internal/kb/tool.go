package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/magicwubiao/magic-bot/internal/tool"
)

type searchArgs struct {
	Query string `json:"query"`
	TopK  int    `json:"top_k"`
}

// SearchTool builds the knowledge_search tool bound to the given KB names.
func SearchTool(svc *Service, kbNames []string) tool.Tool {
	params := json.RawMessage(`{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": "What to look up in the knowledge bases"},
    "top_k": {"type": "integer", "description": "Maximum number of passages to return (1-20, default 5)"}
  },
  "required": ["query"]
}`)
	desc := "Search the knowledge bases for passages relevant to the question. Use this before answering questions about documented products, policies or internal facts. Knowledge bases: " + strings.Join(kbNames, ", ")
	return tool.NewFuncTool("knowledge_search", desc, params, func(ctx context.Context, raw json.RawMessage) (string, error) {
		var args searchArgs
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
		}
		hits, err := svc.Search(ctx, kbNames, args.Query, args.TopK)
		if err != nil {
			return "", err
		}
		if len(hits) == 0 {
			return "No relevant passages found in the knowledge bases.", nil
		}
		var b strings.Builder
		for i, h := range hits {
			fmt.Fprintf(&b, "[%d] %s (%s, score %.3f, %s)\n%s\n\n", i+1, h.DocTitle, h.KBName, h.Score, h.Mode, h.Content)
		}
		return strings.TrimSpace(b.String()), nil
	})
}
