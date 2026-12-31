// Command magic-bot runs AI bot personas on chat platforms (Telegram, Feishu,
// DingTalk, Slack, email), a built-in web chat / JSON API, with tools,
// workspaces, long-term memory and scheduled reminders. See
// config.example.json.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/magicwubiao/magic-bot/internal/approval"
	"github.com/magicwubiao/magic-bot/internal/bot"
	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/connector"
	"github.com/magicwubiao/magic-bot/internal/gateway"
	"github.com/magicwubiao/magic-bot/internal/kb"
	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/mailbot"
	"github.com/magicwubiao/magic-bot/internal/mcp"
	"github.com/magicwubiao/magic-bot/internal/media"
	"github.com/magicwubiao/magic-bot/internal/metrics"
	"github.com/magicwubiao/magic-bot/internal/notify"
	"github.com/magicwubiao/magic-bot/internal/routine"
	"github.com/magicwubiao/magic-bot/internal/schedule"
	"github.com/magicwubiao/magic-bot/internal/session"
	"github.com/magicwubiao/magic-bot/internal/skill"
	"github.com/magicwubiao/magic-bot/internal/sso"
	"github.com/magicwubiao/magic-bot/internal/store"
	"github.com/magicwubiao/magic-bot/internal/tool"
	"github.com/magicwubiao/magic-bot/internal/workspace"
)

const version = "0.5.1"

// defaultAskFirst lists high-risk tools that wait for a human approval when a
// bot does not configure ask_first explicitly.
var defaultAskFirst = []string{"shell_exec", "workspace_delete", "email_send", "mcp_*"}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "magic-bot:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "config.json", "path to the config file")
	showVersion := flag.Bool("version", false, "print version and exit")
	checkOnly := flag.Bool("check", false, "validate the config file and exit")
	logLevel := flag.String("log-level", "info", "log level: debug, info, warn, error")
	logFormat := flag.String("log-format", "text", "log format: text or json")
	flag.Parse()

	if *showVersion {
		fmt.Println("magic-bot", version)
		return nil
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	channels := countChannels(cfg)
	if *checkOnly {
		fmt.Printf("config ok: bots=%d channels=%d data_dir=%s\n", len(cfg.Bots), channels, cfg.DataDir)
		return nil
	}
	if channels == 0 {
		return fmt.Errorf("no gateway channel is enabled (enable telegram / http / feishu / dingtalk / slack / email)")
	}

	logger := newLogger(*logLevel, *logFormat)
	warnInsecure(cfg, logger)

	db, err := store.Open(cfg.DatabasePath())
	if err != nil {
		return err
	}
	defer db.Close()

	pricing := make(map[string]store.Price, len(cfg.Pricing))
	for model, p := range cfg.Pricing {
		pricing[model] = store.Price{PromptPerMillion: p.PromptPerMillion, CompletionPerMillion: p.CompletionPerMillion}
	}

	sessions := session.NewSQL(db.SQL())
	if n, err := sessions.ImportLegacyDir(filepath.Join(cfg.DataDir, "sessions")); err != nil {
		logger.Warn("legacy session import failed", "err", err)
	} else if n > 0 {
		logger.Info("imported legacy file sessions into sqlite", "count", n)
	}
	sched, err := schedule.New(filepath.Join(cfg.DataDir, "schedules.json"), logger)
	if err != nil {
		return err
	}

	notifyHub := notify.NewHub(logger)

	manager := bot.NewManager(cfg.DefaultBot)
	// Chat turns (all channels, including /api/chat) are recorded in the same
	// usage_events ledger as /v1 so quotas, team pools and reports see them.
	manager.SetUsageSink(func(ctx context.Context, rec bot.UsageRecord) {
		price := pricing[rec.Model]
		if p, err := db.PricingByModel(ctx, rec.Model); err == nil {
			price = store.Price{PromptPerMillion: p.Prompt, CompletionPerMillion: p.Completion}
		}
		ev := &store.UsageEvent{
			UserID: rec.UserID, APIKeyID: rec.APIKeyID, Bot: rec.Bot, Model: rec.Model,
			PromptTokens: rec.PromptTokens, CompletionTokens: rec.CompletionTokens, TotalTokens: rec.TotalTokens,
			CostMicros: store.CostMicros(rec.PromptTokens, rec.CompletionTokens, price),
			Outcome:    rec.Outcome, LatencyMS: rec.Latency.Milliseconds(), RequestID: rec.RequestID,
		}
		wctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := db.RecordUsage(wctx, ev); err != nil {
			logger.Warn("record chat usage failed", "bot", rec.Bot, "err", err)
		}
	})
	clients := make(map[string]llm.Client, len(cfg.Providers))
	providers := make(map[string]bot.ProviderInfo, len(cfg.Providers))
	providerNames := make([]string, 0, len(cfg.Providers))
	for name, pcfg := range cfg.Providers {
		providerNames = append(providerNames, name)
		retries := 2
		if pcfg.MaxRetries != nil {
			retries = *pcfg.MaxRetries
		}
		maxConc := pcfg.MaxConcurrent
		if maxConc < 0 {
			maxConc = 0 // unlimited
		}
		client := llm.NewOpenAIWithOptions(pcfg.BaseURL, pcfg.APIKey, time.Duration(pcfg.TimeoutSeconds)*time.Second, llm.Options{
			MaxRetries:    retries,
			MaxConcurrent: maxConc,
		})
		clients[name] = client
		info := bot.ProviderInfo{
			Name: name, DefaultModel: pcfg.Model, EmbeddingModel: pcfg.EmbeddingModel,
			STTModel: pcfg.STTModel, TTSModel: pcfg.TTSModel, TTSVoice: pcfg.TTSVoice, ImageModel: pcfg.ImageModel,
			Client: client,
		}
		providers[name] = info
		manager.AddProvider(info)
	}
	sort.Strings(providerNames)
	router := bot.NewRouter(cfg.Routing, providers)

	// Knowledge base service (semantic search when a provider defines an
	// embedding_model, keyword fallback otherwise).
	var kbEmbed kb.Embedder
	embModel := ""
	if emb, model, ok := manager.EmbeddingProvider(); ok {
		kbEmbed = embeddingAdapter{client: emb, model: model}
		embModel = model
	}
	kbSvc := kb.New(db, kbEmbed, embModel, logger)
	if kbSvc.HasEmbeddings() {
		logger.Info("knowledge base embeddings enabled", "model", embModel)
	} else {
		logger.Info("knowledge base uses keyword search (set provider.embedding_model to enable embeddings)")
	}

	// MCP servers (best effort: failures are logged and the bot starts without them).
	mcpMgr := mcp.NewManager(logger)
	defer mcpMgr.CloseAll()
	for name, srv := range cfg.MCPServers {
		connectCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err := mcpMgr.Connect(connectCtx, name, mcp.Options{
			Command:   srv.Command,
			Args:      srv.Args,
			Env:       srv.Env,
			URL:       srv.URL,
			Transport: srv.Transport,
			Headers:   srv.Headers,
			Logger:    logger,
		})
		cancel()
		if err != nil {
			logger.Error("mcp server failed to start", "server", name, "err", err)
		}
	}

	// Grok-parity subsystems.
	approvalMgr := approval.New(db, 120*time.Second, logger)
	skillSvc := skill.New(db, logger)
	routineSvc := routine.New(db, logger)
	connectorSvc := connector.New(cfg.Connectors, db, cfg.Gateway.HTTP.APIKey, logger)
	ssoProvider := sso.New(cfg.SSO)

	var mailPlatform *mailbot.Platform
	if cfg.Gateway.Email.Enabled {
		mailPlatform = mailbot.New(cfg.Gateway.Email, cfg.Bots, logger)
	}
	// Per-bot media services (the first provider with media models wins per
	// bot); exposed to /api/media/* so any bot can be targeted with ?bot=name.
	// A provisioner can add bots at runtime from HTTP goroutines, so both maps
	// are guarded by mutexes.
	mediaByBot := map[string]*media.Service{}
	// workspacesByBot exposes each bot's managed workspace to /api/workspaces.
	workspacesByBot := map[string]*workspace.Workspace{}
	var (
		mediaMu sync.RWMutex
		wsMu    sync.RWMutex
	)

	// buildBot wires one bot from config: tools, workspace, skills, media,
	// approval policy, model routing and prompt extras.
	buildBot := func(name string, bcfg config.BotConfig) error {
		client, ok := clients[bcfg.Provider]
		if !ok {
			return fmt.Errorf("bot %q: unknown provider %q", name, bcfg.Provider)
		}
		pcfg := cfg.Providers[bcfg.Provider]
		memPath := bot.MemoryPath(cfg.DataDir, name, bcfg)
		tools := tool.ForBot(tool.Options{
			BotName:           name,
			MemoryFile:        memPath,
			Scheduler:         sched,
			Logger:            logger,
			Allow:             bcfg.Tools,
			AllowPrivateHosts: bcfg.AllowPrivateHosts,
		})
		if len(bcfg.KnowledgeBases) > 0 && allowExtraTool(bcfg.Tools, "knowledge_search") {
			for _, kbName := range bcfg.KnowledgeBases {
				if _, err := db.KBByName(context.Background(), kbName); err != nil {
					logger.Warn("bot references unknown knowledge base", "bot", name, "knowledge_base", kbName)
				}
			}
			tools.Register(kb.SearchTool(kbSvc, bcfg.KnowledgeBases))
		}
		for _, t := range mcpMgr.ToolsFor(bcfg.MCPServers) {
			if allowExtraTool(bcfg.Tools, t.Name()) {
				tools.Register(t)
			}
		}

		// Persistent workspace, shell (guarded by approval) and browser tools.
		wsRoot := bcfg.Workspace
		if wsRoot == "" {
			wsRoot = filepath.Join(cfg.DataDir, "workspaces", name)
		}
		ws, wsErr := workspace.New(wsRoot, bcfg.ShellAllowed(), logger)
		if wsErr == nil {
			ws.SetSandboxMode(cfg.Sandbox.Mode)
			ws.SetBrowserPath(cfg.Sandbox.Browser)
			ws.SetAllowPrivateHosts(bcfg.AllowPrivateHosts)
		}
		if wsErr != nil {
			logger.Warn("workspace unavailable", "bot", name, "err", wsErr)
		} else {
			wsMu.Lock()
			workspacesByBot[name] = ws
			wsMu.Unlock()
			for _, t := range ws.Tools() {
				if allowExtraTool(bcfg.Tools, t.Name()) {
					tools.Register(t)
				}
			}
		}

		// Speech / image generation tools when the provider configures models.
		if ws != nil && (pcfg.STTModel != "" || pcfg.TTSModel != "" || pcfg.ImageModel != "") {
			if mc, ok := client.(llm.MediaClient); ok {
				ms := media.New(mc, media.Models{
					STTModel:   pcfg.STTModel,
					TTSModel:   pcfg.TTSModel,
					TTSVoice:   pcfg.TTSVoice,
					ImageModel: pcfg.ImageModel,
				}, ws, logger)
				mediaMu.Lock()
				mediaByBot[name] = ms
				mediaMu.Unlock()
				for _, t := range ms.Tools() {
					if allowExtraTool(bcfg.Tools, t.Name()) {
						tools.Register(t)
					}
				}
			}
		}

		// Team skills (prompt injection + management tools).
		for _, t := range skillSvc.Tools(0) {
			if allowExtraTool(bcfg.Tools, t.Name()) {
				tools.Register(t)
			}
		}
		// Scheduled routines / event triggers.
		for _, t := range routineSvc.Tools() {
			if allowExtraTool(bcfg.Tools, t.Name()) {
				tools.Register(t)
			}
		}
		// OAuth connectors.
		if len(cfg.Connectors) > 0 {
			for _, t := range connectorSvc.Tools() {
				if allowExtraTool(bcfg.Tools, t.Name()) {
					tools.Register(t)
				}
			}
		}
		// Email tools.
		if mailPlatform != nil && allowExtraTool(bcfg.Tools, "email_send") {
			for _, t := range mailPlatform.SendTool(name) {
				tools.Register(t)
			}
		}
		// Multi-bot collaboration: consult another bot by name.
		if allowExtraTool(bcfg.Tools, "ask_bot") {
			tools.Register(tool.AskBotTool(name, manager.AskBot))
		}

		b := bot.New(name, bcfg, bcfg.Model, client, sessions, tools, cfg.DataDir, logger)
		askFirst := bcfg.AskFirst
		if askFirst == nil {
			askFirst = defaultAskFirst
		}
		b.SetApprovals(approvalMgr, askFirst, bcfg.AntiJobs)
		b.SetRouter(router)
		skillNames := bcfg.Skills
		connectorNames := bcfg.Connectors
		b.SetExtraPrompt(func() string {
			var sb strings.Builder
			if len(skillNames) > 0 {
				if p := skillSvc.PromptFor(context.Background(), skillNames); p != "" {
					sb.WriteString("\n\n")
					sb.WriteString(p)
				}
			}
			if len(connectorNames) > 0 && len(cfg.Connectors) > 0 {
				sb.WriteString("\n\n## Connectors\n可用连接器（用 connector_list 查看已连接账号，connector_request 调用）：")
				sb.WriteString(strings.Join(connectorNames, ", "))
			}
			return sb.String()
		})
		manager.Add(b)
		logger.Info("bot registered", "bot", name, "provider", bcfg.Provider, "model", bcfg.Model,
			"tools", tools.Names(), "memory", memPath, "daily_token_limit", bcfg.DailyTokenLimit,
			"workspace", wsRoot, "skills", bcfg.Skills, "connectors", bcfg.Connectors)
		return nil
	}

	for name, bcfg := range cfg.Bots {
		if err := buildBot(name, bcfg); err != nil {
			return err
		}
	}
	manager.SetBannedWords(cfg.Safety.BannedWords)
	manager.SetPromptGuard(cfg.Safety.InjectionEnabled(), cfg.Safety.InjectionBlocks(), cfg.Safety.IsolateEnabled())

	// Runtime provisioning (template install): register a bot, persist it so it
	// survives restarts.
	var provisionMu sync.Mutex
	manager.SetProvisioner(func(ctx context.Context, spec gateway.BotSpec) (string, error) {
		provisionMu.Lock()
		defer provisionMu.Unlock()
		name := slugify(spec.Name)
		if name == "" {
			return "", fmt.Errorf("invalid bot name")
		}
		if _, ok := cfg.Bots[name]; ok || manager.Has(name) {
			return "", fmt.Errorf("bot %q already exists", name)
		}
		bcfg := configFromSpec(cfg, spec)
		if err := buildBot(name, bcfg); err != nil {
			return "", err
		}
		manager.SetOwner(name, spec.OwnerID)
		raw, _ := json.Marshal(spec)
		if err := db.UpsertDynamicBot(ctx, &store.DynamicBot{Name: name, OwnerID: spec.OwnerID, Spec: string(raw)}); err != nil {
			logger.Warn("persist dynamic bot failed", "bot", name, "err", err)
		}
		return name, nil
	})

	// Runtime editing (POST/PATCH /api/bots): rebuild an existing dynamic bot
	// from its updated spec and persist it so the change survives restarts.
	manager.SetUpdater(func(ctx context.Context, spec gateway.BotSpec) (string, error) {
		provisionMu.Lock()
		defer provisionMu.Unlock()
		name := slugify(spec.Name)
		if name == "" {
			return "", fmt.Errorf("invalid bot name")
		}
		if _, ok := cfg.Bots[name]; ok {
			return "", fmt.Errorf("static bot %q cannot be edited", name)
		}
		if !manager.Has(name) {
			return "", fmt.Errorf("bot %q not found", name)
		}
		bcfg := configFromSpec(cfg, spec)
		if err := buildBot(name, bcfg); err != nil {
			return "", err
		}
		manager.SetOwner(name, spec.OwnerID)
		raw, _ := json.Marshal(spec)
		if err := db.UpsertDynamicBot(ctx, &store.DynamicBot{Name: name, OwnerID: spec.OwnerID, Spec: string(raw)}); err != nil {
			logger.Warn("persist dynamic bot failed", "bot", name, "err", err)
		}
		return name, nil
	})

	// Restore previously provisioned dynamic bots.
	if dynamics, err := db.ListDynamicBots(context.Background()); err != nil {
		logger.Warn("list dynamic bots failed", "err", err)
	} else {
		for _, d := range dynamics {
			if _, ok := cfg.Bots[d.Name]; ok || manager.Has(d.Name) {
				continue
			}
			var spec gateway.BotSpec
			if err := json.Unmarshal([]byte(d.Spec), &spec); err != nil {
				logger.Warn("invalid dynamic bot spec", "bot", d.Name, "err", err)
				continue
			}
			if err := buildBot(d.Name, configFromSpec(cfg, spec)); err != nil {
				logger.Warn("restore dynamic bot failed", "bot", d.Name, "err", err)
			} else {
				manager.SetOwner(d.Name, d.OwnerID)
			}
		}
	}

	gw := gateway.New(manager, logger)
	gw.SetWebhookListen(cfg.Gateway.WebhookListen)
	gw.SetLimits(cfg.Gateway.MaxConcurrentTurns, cfg.Gateway.UserRateLimitPerMinute)
	if cfg.Gateway.TurnTimeoutSeconds > 0 {
		gw.SetTurnTimeout(time.Duration(cfg.Gateway.TurnTimeoutSeconds) * time.Second)
	}

	if cfg.Gateway.Telegram.Enabled {
		gw.RegisterPlatform(gateway.NewTelegram(gateway.TelegramOptions{
			Token:        cfg.Gateway.Telegram.Token,
			AllowGroups:  cfg.Gateway.Telegram.AllowGroups,
			AllowedUsers: cfg.Gateway.Telegram.AllowedUsers,
			Stream:       cfg.Gateway.Telegram.StreamEnabled(),
			Logger:       logger,
			Transcribe:   telegramTranscriber(cfg, clients),
		}), cfg.Gateway.Telegram.Bot)
	}
	if cfg.Gateway.HTTP.Enabled {
		mediaMu.RLock()
		httpMedia := mediaByBot[cfg.DefaultBot]
		mediaMu.RUnlock()
		gw.EnableHTTP(gateway.HTTPServerOptions{
			Listen:             cfg.Gateway.HTTP.Listen,
			APIKey:             cfg.Gateway.HTTP.APIKey,
			BotName:            cfg.Gateway.HTTP.Bot,
			EnableUI:           cfg.Gateway.HTTP.UIEnabled(),
			Logger:             logger,
			Version:            version,
			RateLimitPerMinute: cfg.Gateway.HTTP.RateLimitPerMinute,
			RateLimitBurst:     cfg.Gateway.HTTP.RateLimitBurst,
			MaxBodyBytes:       cfg.Gateway.HTTP.MaxBodyBytes,
			CORSOrigins:        cfg.Gateway.HTTP.CORSOrigins,
			DB:                 db,
			Knowledge:          kbSvc,
			Pricing:            pricing,
			AllowRegistration:  cfg.Gateway.HTTP.AllowRegistration,
			SessionTTL:         time.Duration(cfg.Gateway.HTTP.SessionTTLHours) * time.Hour,
			Approvals:          approvalMgr,
			Skills:             skillSvc,
			Routines:           routineSvc,
			Connectors:         connectorSvc,
			Media:              httpMedia,
			OIDC:               ssoProvider,
			Plans:              cfg.Billing.Plans,
			DefaultPlan:        cfg.Billing.DefaultPlan,
			PublicURL:          cfg.Gateway.HTTP.PublicURL,
			Mailer:             accountMailer(cfg.Gateway.Email),
			MediaResolver: func(bot string) *media.Service {
				mediaMu.RLock()
				defer mediaMu.RUnlock()
				return mediaByBot[bot]
			},
			WorkspaceResolver: func(bot string) *workspace.Workspace {
				wsMu.RLock()
				defer wsMu.RUnlock()
				return workspacesByBot[bot]
			},
			Notifications: notifyHub,
			Scheduler:     sched,
			Payment:       cfg.Billing.Payment,
			SCIM:          cfg.SCIM,
			SAML:          cfg.SSO.SAML,
			Channels:      channelInfos(cfg),
		})
	}
	if cfg.Gateway.Feishu.Enabled {
		gw.RegisterWebhook(gateway.NewFeishu(gateway.FeishuOptions{
			AppID:             cfg.Gateway.Feishu.AppID,
			AppSecret:         cfg.Gateway.Feishu.AppSecret,
			VerificationToken: cfg.Gateway.Feishu.VerificationToken,
			EncryptKey:        cfg.Gateway.Feishu.EncryptKey,
			AllowedUsers:      cfg.Gateway.Feishu.AllowedUsers,
			Stream:            cfg.Gateway.Feishu.StreamEnabled(),
			Logger:            logger,
		}), cfg.Gateway.Feishu.Bot)
	}
	if cfg.Gateway.DingTalk.Enabled {
		gw.RegisterWebhook(gateway.NewDingTalk(gateway.DingTalkOptions{
			Secret: cfg.Gateway.DingTalk.Secret,
			Logger: logger,
		}), cfg.Gateway.DingTalk.Bot)
	}
	if cfg.Gateway.Slack.Enabled {
		gw.RegisterWebhook(gateway.NewSlack(gateway.SlackOptions{
			BotToken:      cfg.Gateway.Slack.BotToken,
			SigningSecret: cfg.Gateway.Slack.SigningSecret,
			AllowedUsers:  cfg.Gateway.Slack.AllowedUsers,
			Stream:        cfg.Gateway.Slack.StreamEnabled(),
			Logger:        logger,
		}), cfg.Gateway.Slack.Bot)
	}
	if mailPlatform != nil {
		gw.RegisterPlatform(mailPlatform, cfg.DefaultBot)
	}

	// Approval requests are pushed to the originating chat channel so an
	// operator can resolve them from the web console or the API.
	approvalMgr.SetNotify(func(ctx context.Context, r approval.Request) {
		if r.Platform == "" || r.ChannelID == "" {
			return
		}
		msg := fmt.Sprintf("工具 %s 需要人工审批（审批号 %s）\n参数: %s\n通过：POST /api/approvals/%s/resolve {\"approve\":true}",
			r.Tool, r.ID, r.Args, r.ID)
		if target := approvalNotifyTarget(r.Requester, r.Platform, r.ChannelID); target != "" {
			notifyHub.Publish(target, notify.Notification{Kind: "approval", Title: "需要人工审批", Body: msg, Link: "approvals"})
		}
		if err := gw.Send(ctx, r.Platform, r.ChannelID, msg); err != nil {
			logger.Warn("approval notify failed", "id", r.ID, "err", err)
		}
	})

	// Reminders are delivered through whichever platform registered the channel.
	sched.SetDeliver(func(ctx context.Context, platform, channelID, text string) error {
		if target := notify.TargetForChannel(platform, channelID); target != "" {
			notifyHub.Publish(target, notify.Notification{Kind: "reminder", Title: "⏰ 提醒", Body: text, Link: "reminders"})
			return nil
		}
		return gw.Send(ctx, platform, channelID, text)
	})

	routineSvc.SetRunner(func(ctx context.Context, botName, convID, text string) (string, error) {
		return manager.Reply(ctx, botName, convID, text)
	})
	routineSvc.SetDeliver(func(ctx context.Context, platform, channelID, text string) error {
		if target := notify.TargetForChannel(platform, channelID); target != "" {
			notifyHub.Publish(target, notify.Notification{Kind: "routine", Title: "例行任务", Body: text, Link: "routines"})
			return nil
		}
		return gw.Send(ctx, platform, channelID, text)
	})

	metrics.Default.Gauge("magicbot_build_info", "Build information", "version").Set(1, version)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("magic-bot starting", "version", version, "bots", manager.Names(), "channels", channels,
		"data_dir", cfg.DataDir, "database", cfg.DatabasePath(), "embedding_model", embModel,
		"connectors", connectorSvc.Names(), "routines", "enabled", "approvals", "enabled")
	sched.Start(ctx)
	routineSvc.Start(ctx)

	runErr := gw.Run(ctx)
	routineSvc.Stop()
	sched.Stop()

	if runErr != nil {
		return runErr
	}
	logger.Info("magic-bot stopped")
	return nil
}

// embeddingAdapter binds an embedding model to an llm.Embedder for the
// knowledge base service.
type embeddingAdapter struct {
	client llm.Embedder
	model  string
}

func (e embeddingAdapter) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return e.client.Embed(ctx, e.model, texts)
}

// allowExtraTool reports whether a non-builtin tool (knowledge_search, MCP)
// may be registered for a bot. An empty allow list permits every tool.
func allowExtraTool(allow []string, name string) bool {
	if len(allow) == 0 {
		return true
	}
	for _, a := range allow {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == strings.ToLower(name) || a == "*" {
			return true
		}
	}
	return false
}

func countChannels(cfg *config.Config) int {
	g := cfg.Gateway
	n := 0
	for _, enabled := range []bool{g.Telegram.Enabled, g.HTTP.Enabled, g.Feishu.Enabled, g.DingTalk.Enabled, g.Slack.Enabled, g.Email.Enabled} {
		if enabled {
			n++
		}
	}
	return n
}

// slugify turns a display name into a stable lowercase bot identifier.
func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case r > 127:
			// keep non-ASCII letters (e.g. CJK names) as-is
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 48 {
		out = strings.Trim(out[:48], "-")
	}
	return out
}

// configFromSpec builds a runtime bot configuration from a template spec,
// inheriting the default bot's provider.
func configFromSpec(cfg *config.Config, spec gateway.BotSpec) config.BotConfig {
	provider := ""
	if b, ok := cfg.Bots[cfg.DefaultBot]; ok {
		provider = b.Provider
	}
	if provider == "" {
		names := make([]string, 0, len(cfg.Providers))
		for n := range cfg.Providers {
			names = append(names, n)
		}
		sort.Strings(names)
		if len(names) > 0 {
			provider = names[0]
		}
	}
	return config.BotConfig{
		DisplayName:    spec.DisplayName,
		Provider:       provider,
		Model:          spec.Model,
		SystemPrompt:   spec.Prompt,
		MaxHistory:     40,
		Tools:          spec.Tools,
		MCPServers:     spec.MCPServers,
		KnowledgeBases: spec.KnowledgeBases,
		Skills:         spec.Skills,
		Connectors:     spec.Connectors,
	}
}

// warnInsecure logs warnings for settings that are risky in production.
func warnInsecure(cfg *config.Config, logger *slog.Logger) {
	g := cfg.Gateway
	if g.HTTP.Enabled {
		if g.HTTP.APIKey == "" {
			logger.Warn("http api has no api_key configured; anyone who can reach the listen address can use the bots")
		}
		if g.HTTP.APIKey == "" && !listenIsLoopback(g.HTTP.Listen) {
			logger.Warn("http api listens on a non-loopback address without api_key", "listen", g.HTTP.Listen)
		}
		if g.HTTP.PublicURL == "" {
			logger.Info("http api public_url is not set; OAuth callbacks are derived from each request's Host header")
		}
	}
	if g.DingTalk.Enabled && g.DingTalk.Secret == "" {
		logger.Warn("gateway.dingtalk.secret is empty; callback signatures are not verified")
	}
	if g.Feishu.Enabled && g.Feishu.VerificationToken == "" && g.Feishu.EncryptKey == "" {
		logger.Warn("gateway.feishu has neither verification_token nor encrypt_key; callbacks are not authenticated")
	}
	if !listenIsLoopback(g.WebhookListen) && (g.Feishu.Enabled || g.DingTalk.Enabled || g.Slack.Enabled) {
		logger.Info("webhook server is reachable externally; terminate TLS at a reverse proxy in production", "listen", g.WebhookListen)
	}
	if g.Email.Enabled && g.Email.Password == "" {
		logger.Warn("gateway.email is enabled without a password; IMAP/SMTP login will fail")
	}
	if cfg.SSO.Enabled && cfg.SSO.ClientSecret == "" {
		logger.Warn("sso is enabled without client_secret; token exchange with public clients only")
	}
	if len(cfg.Connectors) > 0 && g.HTTP.APIKey == "" {
		logger.Warn("oauth connector tokens are encrypted with a key derived from gateway.http.api_key; set api_key to a strong secret")
	}
}

func listenIsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func newLogger(level, format string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: lvl}
	var h slog.Handler
	if strings.EqualFold(strings.TrimSpace(format), "json") {
		h = slog.NewJSONHandler(os.Stderr, opts)
	} else {
		h = slog.NewTextHandler(os.Stderr, opts)
	}
	return slog.New(h).With("service", "magic-bot")
}

// accountMailer builds the transactional email sender from the gateway SMTP
// settings. Returns nil when SMTP is not configured, which disables email
// verification and password reset while keeping inline invite links working.
func accountMailer(cfg config.EmailConfig) gateway.Mailer {
	if strings.TrimSpace(cfg.SMTPHost) == "" {
		return nil
	}
	from := strings.TrimSpace(cfg.Username)
	if !strings.Contains(from, "@") {
		from = ""
	}
	return &gateway.SMTPMailer{
		Host:     strings.TrimSpace(cfg.SMTPHost),
		Port:     cfg.SMTPPort,
		Username: cfg.Username,
		Password: cfg.Password,
		From:     from,
		FromName: cfg.FromName,
	}
}

// telegramTranscriber returns a voice-to-text hook backed by the bot
// provider's stt_model, or nil when speech-to-text is not configured.
func telegramTranscriber(cfg *config.Config, clients map[string]llm.Client) func(context.Context, string, []byte) (string, error) {
	botName := cfg.Gateway.Telegram.Bot
	if botName == "" {
		botName = cfg.DefaultBot
	}
	bcfg, ok := cfg.Bots[botName]
	if !ok {
		return nil
	}
	pcfg, ok := cfg.Providers[bcfg.Provider]
	if !ok || strings.TrimSpace(pcfg.STTModel) == "" {
		return nil
	}
	mc, ok := clients[bcfg.Provider].(llm.MediaClient)
	if !ok {
		return nil
	}
	return func(ctx context.Context, filename string, audio []byte) (string, error) {
		return mc.Transcribe(ctx, pcfg.STTModel, filename, audio)
	}
}

// approvalNotifyTarget returns the notification inbox key for an approval
// request: local accounts map to their user id; external channels and the
// operator console go to the shared operator inbox.
func approvalNotifyTarget(requester, platform, channelID string) string {
	if strings.HasPrefix(requester, "user:") {
		if id := strings.TrimPrefix(requester, "user:"); id != "" {
			return "u" + id
		}
	}
	if target := notify.TargetForChannel(platform, channelID); target != "" {
		return target
	}
	return "operator"
}

// channelInfos summarizes the configured chat channels for the console status
// page without exposing any credentials.
func channelInfos(cfg *config.Config) []gateway.ChannelInfo {
	g := cfg.Gateway
	return []gateway.ChannelInfo{
		{Name: "http", Kind: "builtin", Enabled: g.HTTP.Enabled, Bot: g.HTTP.Bot, Endpoint: g.HTTP.Listen, Detail: "内置 Web 控制台 / OpenAI 兼容 API"},
		{Name: "telegram", Kind: "polling", Enabled: g.Telegram.Enabled, Bot: g.Telegram.Bot, Detail: "Telegram Bot 长轮询"},
		{Name: "feishu", Kind: "webhook", Enabled: g.Feishu.Enabled, Bot: g.Feishu.Bot, Endpoint: "/webhook/feishu", Detail: "飞书事件订阅回调"},
		{Name: "dingtalk", Kind: "webhook", Enabled: g.DingTalk.Enabled, Bot: g.DingTalk.Bot, Endpoint: "/webhook/dingtalk", Detail: "钉钉机器人回调"},
		{Name: "slack", Kind: "webhook", Enabled: g.Slack.Enabled, Bot: g.Slack.Bot, Endpoint: "/webhook/slack", Detail: "Slack Events API 回调"},
		{Name: "email", Kind: "email", Enabled: g.Email.Enabled, Detail: "IMAP 收件 / SMTP 发件"},
	}
}
