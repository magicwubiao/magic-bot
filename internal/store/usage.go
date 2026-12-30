package store

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"
)

// Price is the list price of a model in USD per one million tokens.
type Price struct {
	PromptPerMillion     float64 `json:"prompt_per_million"`
	CompletionPerMillion float64 `json:"completion_per_million"`
}

// CostMicros converts token counts to micro-USD using p.
func CostMicros(promptTokens, completionTokens int64, p Price) int64 {
	if promptTokens <= 0 && completionTokens <= 0 {
		return 0
	}
	if p.PromptPerMillion <= 0 && p.CompletionPerMillion <= 0 {
		return 0
	}
	// tokens * ($/1M) = micro-USD: (tokens/1e6 dollars) * 1e6.
	v := float64(promptTokens)*p.PromptPerMillion + float64(completionTokens)*p.CompletionPerMillion
	if v <= 0 {
		return 0
	}
	return int64(math.Round(v))
}

// UsageEvent is one billable model call.
type UsageEvent struct {
	ID               int64     `json:"id"`
	UserID           int64     `json:"user_id"`
	APIKeyID         int64     `json:"api_key_id"`
	Bot              string    `json:"bot"`
	Model            string    `json:"model"`
	PromptTokens     int64     `json:"prompt_tokens"`
	CompletionTokens int64     `json:"completion_tokens"`
	TotalTokens      int64     `json:"total_tokens"`
	CostMicros       int64     `json:"cost_micros"`
	Outcome          string    `json:"outcome"`
	LatencyMS        int64     `json:"latency_ms"`
	RequestID        string    `json:"request_id"`
	CreatedAt        time.Time `json:"created_at"`
}

// RecordUsage inserts a usage event. TotalTokens and CreatedAt are filled in
// when unset.
func (d *DB) RecordUsage(ctx context.Context, ev *UsageEvent) error {
	if ev.TotalTokens == 0 {
		ev.TotalTokens = ev.PromptTokens + ev.CompletionTokens
	}
	if ev.Outcome == "" {
		ev.Outcome = "ok"
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = d.now().UTC()
	}
	res, err := d.ExecContext(ctx,
		`INSERT INTO usage_events (user_id, api_key_id, bot, model, prompt_tokens, completion_tokens, total_tokens, cost_micros, outcome, latency_ms, request_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.UserID, ev.APIKeyID, ev.Bot, ev.Model, ev.PromptTokens, ev.CompletionTokens, ev.TotalTokens, ev.CostMicros, ev.Outcome, ev.LatencyMS, ev.RequestID, formatTime(ev.CreatedAt))
	if err != nil {
		return fmt.Errorf("store: record usage: %w", err)
	}
	ev.ID, _ = res.LastInsertId()
	return nil
}

// UsageTotals aggregates a period.
type UsageTotals struct {
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	CostMicros       int64   `json:"cost_micros"`
	CostUSD          float64 `json:"cost_usd"`
}

// UsageDaily is one day of the series.
type UsageDaily struct {
	Day              string  `json:"day"`
	Requests         int64   `json:"requests"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	CostMicros       int64   `json:"cost_micros"`
	CostUSD          float64 `json:"cost_usd"`
}

// UsageBreakdown is a grouped aggregate (by model or bot).
type UsageBreakdown struct {
	Key              string  `json:"key"`
	Requests         int64   `json:"requests"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	CostMicros       int64   `json:"cost_micros"`
	CostUSD          float64 `json:"cost_usd"`
}

// UsageReport is the billing dashboard payload.
type UsageReport struct {
	UserID  int64            `json:"user_id"`
	Days    int              `json:"days"`
	From    string           `json:"from"`
	To      string           `json:"to"`
	Totals  UsageTotals      `json:"totals"`
	Daily   []UsageDaily     `json:"daily"`
	ByModel []UsageBreakdown `json:"by_model"`
	ByBot   []UsageBreakdown `json:"by_bot"`
}

// MonthStart returns the start of the UTC month containing t.
func MonthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// MonthlyTokens sums tokens in a billing period, optionally scoped to a user
// or an API key.
func (d *DB) MonthlyTokens(ctx context.Context, userID, apiKeyID int64, since time.Time) (int64, error) {
	q := `SELECT COALESCE(SUM(total_tokens), 0) FROM usage_events WHERE created_at >= ?`
	args := []any{formatTime(since)}
	if userID > 0 {
		q += ` AND user_id = ?`
		args = append(args, userID)
	}
	if apiKeyID > 0 {
		q += ` AND api_key_id = ?`
		args = append(args, apiKeyID)
	}
	var n int64
	if err := d.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: monthly tokens: %w", err)
	}
	return n, nil
}

// RecentUsage returns the newest raw events.
func (d *DB) RecentUsage(ctx context.Context, userID int64, limit int) ([]UsageEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT id, user_id, api_key_id, bot, model, prompt_tokens, completion_tokens, total_tokens, cost_micros, outcome, latency_ms, request_id, created_at FROM usage_events`
	var args []any
	if userID > 0 {
		q += ` WHERE user_id = ?`
		args = append(args, userID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: recent usage: %w", err)
	}
	defer rows.Close()
	out := []UsageEvent{}
	for rows.Next() {
		var ev UsageEvent
		var created string
		if err := rows.Scan(&ev.ID, &ev.UserID, &ev.APIKeyID, &ev.Bot, &ev.Model, &ev.PromptTokens, &ev.CompletionTokens, &ev.TotalTokens, &ev.CostMicros, &ev.Outcome, &ev.LatencyMS, &ev.RequestID, &created); err != nil {
			return nil, fmt.Errorf("store: scan usage: %w", err)
		}
		ev.CreatedAt = parseTime(created)
		out = append(out, ev)
	}
	return out, rows.Err()
}

// UsageReport builds a per-day report for the last `days` days (UTC). A
// userID of 0 aggregates all users.
func (d *DB) UsageReport(ctx context.Context, userID int64, days int) (*UsageReport, error) {
	if days <= 0 {
		days = 30
	}
	if days > 365 {
		days = 365
	}
	now := d.now().UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(days - 1))
	where := ` WHERE created_at >= ?`
	args := []any{formatTime(start)}
	if userID > 0 {
		where += ` AND user_id = ?`
		args = append(args, userID)
	}

	rep := &UsageReport{UserID: userID, Days: days, From: start.Format("2006-01-02"), To: now.Format("2006-01-02"), Daily: []UsageDaily{}, ByModel: []UsageBreakdown{}, ByBot: []UsageBreakdown{}}

	if err := d.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN outcome != 'ok' THEN 1 ELSE 0 END), 0),
		        COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(completion_tokens), 0), COALESCE(SUM(total_tokens), 0), COALESCE(SUM(cost_micros), 0)
		 FROM usage_events`+where, args...).Scan(&rep.Totals.Requests, &rep.Totals.Errors, &rep.Totals.PromptTokens, &rep.Totals.CompletionTokens, &rep.Totals.TotalTokens, &rep.Totals.CostMicros); err != nil {
		return nil, fmt.Errorf("store: usage totals: %w", err)
	}
	rep.Totals.CostUSD = microsToUSD(rep.Totals.CostMicros)

	daily, err := d.usageGroups(ctx,
		`SELECT substr(created_at, 1, 10) AS k, COUNT(*), COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(completion_tokens), 0), COALESCE(SUM(total_tokens), 0), COALESCE(SUM(cost_micros), 0)
		 FROM usage_events`+where+` GROUP BY k ORDER BY k`, args...)
	if err != nil {
		return nil, err
	}
	for _, g := range daily {
		rep.Daily = append(rep.Daily, UsageDaily{Day: g.Key, Requests: g.Requests, PromptTokens: g.PromptTokens, CompletionTokens: g.CompletionTokens, TotalTokens: g.TotalTokens, CostMicros: g.CostMicros, CostUSD: microsToUSD(g.CostMicros)})
	}

	byModel, err := d.usageGroups(ctx,
		`SELECT model AS k, COUNT(*), COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(completion_tokens), 0), COALESCE(SUM(total_tokens), 0), COALESCE(SUM(cost_micros), 0)
		 FROM usage_events`+where+` GROUP BY model ORDER BY 6 DESC, 2 DESC`, args...)
	if err != nil {
		return nil, err
	}
	rep.ByModel = breakdowns(byModel)

	byBot, err := d.usageGroups(ctx,
		`SELECT bot AS k, COUNT(*), COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(completion_tokens), 0), COALESCE(SUM(total_tokens), 0), COALESCE(SUM(cost_micros), 0)
		 FROM usage_events`+where+` GROUP BY bot ORDER BY 6 DESC, 2 DESC`, args...)
	if err != nil {
		return nil, err
	}
	rep.ByBot = breakdowns(byBot)
	return rep, nil
}

type groupRow struct {
	Key              string
	Requests         int64
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
	CostMicros       int64
}

func (d *DB) usageGroups(ctx context.Context, q string, args ...any) ([]groupRow, error) {
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: usage report: %w", err)
	}
	defer rows.Close()
	var out []groupRow
	for rows.Next() {
		var g groupRow
		if err := rows.Scan(&g.Key, &g.Requests, &g.PromptTokens, &g.CompletionTokens, &g.TotalTokens, &g.CostMicros); err != nil {
			return nil, fmt.Errorf("store: scan usage group: %w", err)
		}
		g.Key = strings.TrimSpace(g.Key)
		if g.Key == "" {
			g.Key = "(unknown)"
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func breakdowns(rows []groupRow) []UsageBreakdown {
	out := make([]UsageBreakdown, 0, len(rows))
	for _, g := range rows {
		out = append(out, UsageBreakdown{
			Key: g.Key, Requests: g.Requests, PromptTokens: g.PromptTokens, CompletionTokens: g.CompletionTokens,
			TotalTokens: g.TotalTokens, CostMicros: g.CostMicros, CostUSD: microsToUSD(g.CostMicros),
		})
	}
	return out
}

func microsToUSD(micros int64) float64 {
	return math.Round(float64(micros)) / 1e6
}
