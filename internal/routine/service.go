package routine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/magicwubiao/magic-bot/internal/store"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

// Runner executes a routine prompt through a bot and returns its reply.
type Runner func(ctx context.Context, botName, convID, text string) (string, error)

// Deliver sends routine output to a chat channel.
type Deliver func(ctx context.Context, platform, channelID, text string) error

// Service schedules and executes routines.
type Service struct {
	db       *store.DB
	log      *slog.Logger
	run      Runner
	deliver  Deliver
	now      func() time.Time
	interval time.Duration
	sem      chan struct{}

	mu      sync.Mutex
	started bool
	stopCh  chan struct{}
	doneCh  chan struct{}
}

// New creates a routine service.
func New(db *store.DB, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		db: db, log: logger, now: time.Now, interval: 15 * time.Second,
		sem: make(chan struct{}, 8), stopCh: make(chan struct{}), doneCh: make(chan struct{}),
	}
}

// SetRunner wires the bot runtime.
func (s *Service) SetRunner(r Runner) { s.run = r }

// SetDeliver wires channel delivery.
func (s *Service) SetDeliver(d Deliver) { s.deliver = d }

// SetInterval overrides the scheduler tick (tests).
func (s *Service) SetInterval(d time.Duration) {
	if d > 0 {
		s.interval = d
	}
}

// Start launches the background ticker.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	go func() {
		defer close(s.doneCh)
		t := time.NewTicker(s.interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.stopCh:
				return
			case <-t.C:
				s.Tick(ctx)
			}
		}
	}()
}

// Stop stops the ticker.
func (s *Service) Stop() {
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if started {
		<-s.doneCh
	}
}

// Tick fires every enabled cron routine whose next_run_at is due.
func (s *Service) Tick(ctx context.Context) {
	routines, err := s.db.ListRoutines(ctx, 0, true)
	if err != nil {
		s.log.Warn("routine tick list failed", "err", err)
		return
	}
	now := s.now()
	for i := range routines {
		r := routines[i]
		if !r.Enabled || strings.TrimSpace(r.Cron) == "" {
			continue
		}
		if r.NextRunAt == nil || r.NextRunAt.IsZero() {
			if next, err := NextCron(r.Cron, now); err == nil {
				r.NextRunAt = &next
				_ = s.db.UpdateRoutine(ctx, &r)
			}
			continue
		}
		if r.NextRunAt.After(now) {
			continue
		}
		// Advance the schedule before execution so a slow run cannot double fire.
		if next, err := NextCron(r.Cron, now); err == nil {
			r.NextRunAt = &next
			_ = s.db.UpdateRoutine(ctx, &r)
		}
		go func(rt store.Routine) {
			select {
			case s.sem <- struct{}{}:
				defer func() { <-s.sem }()
			case <-ctx.Done():
				return
			}
			_, _ = s.Trigger(ctx, &rt, "cron", "", "")
		}(r)
	}
}

// Trigger executes a routine once and records the run. idemKey deduplicates
// event-driven runs per routine.
func (s *Service) Trigger(ctx context.Context, r *store.Routine, triggeredBy, event, idemKey string) (*store.RoutineRun, error) {
	if s.run == nil {
		return nil, fmt.Errorf("routine runner is not configured")
	}
	start := s.now().UTC()
	run := &store.RoutineRun{RoutineID: r.ID, TriggeredBy: triggeredBy, IdemKey: strings.TrimSpace(idemKey), Status: "running", StartedAt: start, FinishedAt: start}
	if err := s.db.AddRoutineRun(ctx, run); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, store.ErrConflict
		}
		return nil, err
	}
	prompt := expand(r.Prompt, event, "")
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	// Attribute the turn to the routine owner so usage is billed to their
	// account and per-user memory stays isolated.
	rctx = tool.WithTurn(rctx, tool.Turn{
		BotName: r.Bot, Platform: "routine", ChannelID: r.ID,
		ConvID: "routine:" + r.ID, AccountUserID: r.OwnerID,
	})
	out, err := s.run(rctx, r.Bot, "routine:"+r.ID, prompt)
	finish := s.now().UTC()
	run.FinishedAt = finish
	run.DurationMs = finish.Sub(start).Milliseconds()
	run.Output = truncate(out, 8000)
	status := "ok"
	if err != nil {
		status = "error"
		run.Error = truncate(err.Error(), 1000)
	} else if r.DryRun {
		status = "dry_run"
	}
	run.Status = status
	if err == nil && !r.DryRun && r.Platform != "" && r.ChannelID != "" && s.deliver != nil {
		dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Second)
		if derr := s.deliver(dctx, r.Platform, r.ChannelID, out); derr != nil {
			s.log.Error("routine delivery failed", "routine", r.ID, "err", derr)
			if run.Error == "" {
				run.Error = "delivery failed: " + truncate(derr.Error(), 300)
			}
		}
		dcancel()
	}
	_ = s.db.UpdateRoutineRun(context.Background(), run.ID, run.Status, run.Output, run.Error, finish, run.DurationMs)
	s.log.Info("routine ran", "routine", r.ID, "bot", r.Bot, "status", run.Status, "ms", run.DurationMs)
	return run, nil
}

// Emit triggers every enabled routine listening for event (exact or glob).
func (s *Service) Emit(ctx context.Context, event, payload, idemKey string) (int, error) {
	return s.EmitScoped(ctx, 0, true, event, payload, idemKey)
}

// EmitScoped triggers enabled routines listening for event. When all is false
// only routines owned by ownerID are matched (regular API callers cannot
// trigger other accounts' routines).
func (s *Service) EmitScoped(ctx context.Context, ownerID int64, all bool, event, payload, idemKey string) (int, error) {
	routines, err := s.db.ListRoutines(ctx, 0, true)
	if err != nil {
		return 0, err
	}
	n := 0
	for i := range routines {
		r := routines[i]
		if !all && r.OwnerID != ownerID {
			continue
		}
		if !r.Enabled || strings.TrimSpace(r.Event) == "" || !matchEvent(r.Event, event) {
			continue
		}
		key := strings.TrimSpace(idemKey)
		if key != "" {
			key = r.ID + ":" + key
		}
		go func(rt store.Routine) {
			gctx := context.WithoutCancel(ctx)
			select {
			case s.sem <- struct{}{}:
				defer func() { <-s.sem }()
			case <-ctx.Done():
				return
			}
			if _, err := s.Trigger(gctx, &rt, "event", event, key); err != nil && !errors.Is(err, store.ErrConflict) {
				s.log.Warn("routine event run failed", "routine", rt.ID, "err", err)
			}
		}(r)
		n++
	}
	return n, nil
}

func matchEvent(pattern, event string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	e := strings.ToLower(strings.TrimSpace(event))
	if p == "" || e == "" {
		return false
	}
	if p == e || p == "*" {
		return true
	}
	if strings.ContainsAny(p, "*?[") {
		ok, _ := path.Match(p, e)
		return ok
	}
	return false
}

func expand(prompt, event, payload string) string {
	out := strings.ReplaceAll(prompt, "{{event}}", event)
	return strings.ReplaceAll(out, "{{payload}}", truncate(payload, 6000))
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "...(truncated)"
}

// Create validates and stores a new routine with its next run computed.
func (s *Service) Create(ctx context.Context, r *store.Routine) error {
	r.ID = newRoutineID()
	r.Name = strings.TrimSpace(r.Name)
	r.Prompt = strings.TrimSpace(r.Prompt)
	r.Cron = strings.TrimSpace(r.Cron)
	r.Event = strings.TrimSpace(r.Event)
	if r.Name == "" {
		r.Name = "routine"
	}
	if r.Prompt == "" {
		return fmt.Errorf("prompt is required")
	}
	if r.Cron == "" && r.Event == "" {
		return fmt.Errorf("cron or event trigger is required")
	}
	if r.Cron != "" {
		next, err := NextCron(r.Cron, s.now())
		if err != nil {
			return err
		}
		r.NextRunAt = &next
	}
	return s.db.CreateRoutine(ctx, r)
}

// Update validates mutable fields and recomputes next_run_at for cron changes.
func (s *Service) Update(ctx context.Context, r *store.Routine) error {
	r.Cron = strings.TrimSpace(r.Cron)
	r.Event = strings.TrimSpace(r.Event)
	if r.Cron != "" {
		next, err := NextCron(r.Cron, s.now())
		if err != nil {
			return err
		}
		r.NextRunAt = &next
	} else {
		r.NextRunAt = nil
	}
	if r.Prompt == "" {
		return fmt.Errorf("prompt is required")
	}
	if r.Cron == "" && r.Event == "" {
		return fmt.Errorf("cron or event trigger is required")
	}
	return s.db.UpdateRoutine(ctx, r)
}

func newRoutineID() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("rt-%d", time.Now().UnixNano())
	}
	return "rt-" + hex.EncodeToString(b[:])
}

// Tools exposes routine management to bots, scoped to the current conversation.
func (s *Service) Tools() []tool.Tool {
	create := tool.NewFuncTool("routine_create", "创建一个例行任务（Routine）：按 cron 定时或在事件发生时自动执行 prompt，并把结果发回当前会话。支持试运行（dry_run）、暂停/恢复。",
		json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"prompt":{"type":"string","description":"每次执行时发给你的指令，可用 {{event}} 与 {{payload}} 占位符"},"cron":{"type":"string","description":"5 段 cron，如 0 9 * * 1-5；或 @daily/@hourly/@weekly"},"event":{"type":"string","description":"事件名或通配符（如 slack.message、github.*），与 cron 至少填一个"},"dry_run":{"type":"boolean","description":"只执行并记录，不发送到对话渠道"}},"required":["name","prompt"]}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Name   string `json:"name"`
				Prompt string `json:"prompt"`
				Cron   string `json:"cron"`
				Event  string `json:"event"`
				DryRun bool   `json:"dry_run"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", err
			}
			turn, _ := tool.TurnFrom(ctx)
			owner := routineOwnerFromTurn(turn)
			r := &store.Routine{OwnerID: owner, Bot: turn.BotName, Name: in.Name, Prompt: in.Prompt, Cron: in.Cron, Event: in.Event, Enabled: true, DryRun: in.DryRun}
			if turn.Platform != "" && turn.Platform != "http" {
				r.Platform, r.ChannelID = turn.Platform, turn.ChannelID
			}
			if turn.Platform == "http" {
				r.Platform, r.ChannelID = "http", "console"
			}
			if err := s.Create(ctx, r); err != nil {
				return "", err
			}
			next := ""
			if r.NextRunAt != nil {
				next = r.NextRunAt.Format("2006-01-02 15:04")
			}
			return fmt.Sprintf("已创建例行任务 %s（ID %s，下次运行 %s）。", r.Name, r.ID, next), nil
		})

	list := tool.NewFuncTool("routine_list", "列出当前机器人的例行任务（ID、触发方式、状态、下次运行时间）。",
		json.RawMessage(`{"type":"object","properties":{}}`),
		func(ctx context.Context, _ json.RawMessage) (string, error) {
			turn, _ := tool.TurnFrom(ctx)
			rs, err := s.db.ListRoutinesByOwnerBot(ctx, routineOwnerFromTurn(turn), turn.BotName)
			if err != nil {
				return "", err
			}
			if len(rs) == 0 {
				return "(no routines)", nil
			}
			var b strings.Builder
			for _, r := range rs {
				trig := r.Cron
				if r.Event != "" {
					if trig != "" {
						trig += " | "
					}
					trig += "event:" + r.Event
				}
				next := "-"
				if r.NextRunAt != nil {
					next = r.NextRunAt.Format("2006-01-02 15:04")
				}
				state := "enabled"
				if !r.Enabled {
					state = "paused"
				}
				fmt.Fprintf(&b, "%s  %s  [%s]  %s  next=%s\n", r.ID, r.Name, state, trig, next)
			}
			return strings.TrimSpace(b.String()), nil
		})

	del := tool.NewFuncTool("routine_delete", "删除一个例行任务。",
		json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", err
			}
			rt, err := s.ownedRoutine(ctx, strings.TrimSpace(in.ID))
			if err != nil {
				return "", fmt.Errorf("routine not found")
			}
			if err := s.db.DeleteRoutine(ctx, rt.ID); err != nil {
				return "", fmt.Errorf("routine not found")
			}
			return "已删除例行任务 " + in.ID, nil
		})

	runNow := tool.NewFuncTool("routine_run", "立即执行一个例行任务（可先以试运行验证）。",
		json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"dry_run":{"type":"boolean"}},"required":["id"]}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				ID     string `json:"id"`
				DryRun bool   `json:"dry_run"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", err
			}
			r, err := s.ownedRoutine(ctx, strings.TrimSpace(in.ID))
			if err != nil {
				return "", fmt.Errorf("routine not found: %s", in.ID)
			}
			cp := *r
			if in.DryRun {
				cp.DryRun = true
			}
			run, err := s.Trigger(ctx, &cp, "manual", "", "")
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("status=%s\n%s\n%s", run.Status, run.Output, run.Error), nil
		})
	return []tool.Tool{create, list, del, runNow}
}

// routineOwnerFromTurn maps a web account to its numeric owner id. Channel
// chats (Telegram, Feishu, ...) do not have local accounts and stay in the
// shared owner-0 namespace.
func routineOwnerFromTurn(turn tool.Turn) int64 {
	if turn.Platform != "http" {
		return 0
	}
	id, err := strconv.ParseInt(strings.TrimSpace(turn.UserID), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// ownedRoutine loads a routine and verifies it belongs to the caller's
// namespace so one account cannot run or delete another's routines by id.
func (s *Service) ownedRoutine(ctx context.Context, id string) (*store.Routine, error) {
	rt, err := s.db.RoutineByID(ctx, id)
	if err != nil {
		return nil, err
	}
	turn, _ := tool.TurnFrom(ctx)
	if rt.OwnerID != routineOwnerFromTurn(turn) {
		return nil, store.ErrNotFound
	}
	return rt, nil
}
