// Package config loads and validates the magic-bot configuration file.
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	defaultDataDir            = "data"
	defaultProviderType       = "openai"
	defaultTimeoutSeconds     = 120
	defaultMaxHistory         = 40
	defaultMaxToolRounds      = 6
	defaultHTTPListen         = "127.0.0.1:8765"
	defaultWebhookListen      = "127.0.0.1:8766"
	defaultMaxInputChars      = 8000
	defaultMaxContextChars    = 32000
	defaultMaxRetries         = 2
	defaultMaxConcurrent      = 16
	defaultHTTPRateLimit      = 120
	defaultHTTPBurst          = 30
	defaultHTTPMaxBodyBytes   = 8 << 20
	defaultMaxConcurrentTurns = 32
	defaultUserRateLimit      = 30
	defaultUserBurst          = 10
	defaultTurnTimeoutSecs    = 300
)

// Config is the top-level configuration of magic-bot.
type Config struct {
	// DataDir holds sessions, per-bot memory files and other runtime state.
	// Relative paths are resolved against the directory of the config file.
	DataDir string `json:"data_dir"`
	// DefaultBot is used when a platform does not pin a bot explicitly.
	DefaultBot string                    `json:"default_bot"`
	Providers  map[string]ProviderConfig `json:"providers"`
	Bots       map[string]BotConfig      `json:"bots"`
	Gateway    GatewayConfig             `json:"gateway"`
	// Pricing maps a model id to its token price (for cost accounting).
	Pricing map[string]PricingConfig `json:"pricing,omitempty"`
	// MCPServers configures stdio MCP servers available to bots.
	MCPServers map[string]MCPServerConfig `json:"mcp_servers,omitempty"`
	// Safety configures content moderation.
	Safety SafetyConfig `json:"safety"`
	// Routing configures automatic per-task model selection and fallbacks.
	Routing RoutingConfig `json:"routing,omitempty"`
	// Connectors configures OAuth2 API connectors available to bots.
	Connectors map[string]ConnectorConfig `json:"connectors,omitempty"`
	// Billing configures subscription plans and pooled team quotas.
	Billing BillingConfig `json:"billing,omitempty"`
	// SSO configures OpenID Connect single sign-on.
	SSO SSOConfig `json:"sso,omitempty"`
	// Sandbox configures OS-level sandboxing and the headless browser.
	Sandbox SandboxConfig `json:"sandbox,omitempty"`
	// SCIM configures the SCIM 2.0 user provisioning API.
	SCIM SCIMConfig `json:"scim,omitempty"`
}

// SCIMConfig configures the SCIM 2.0 provisioning API (Bearer token auth).
type SCIMConfig struct {
	Enabled bool   `json:"enabled,omitempty"`
	Token   string `json:"token,omitempty"`
}

// SandboxConfig configures shell_exec isolation and headless rendering.
type SandboxConfig struct {
	// Mode selects the shell sandbox: "auto" (default; bwrap/firejail when
	// available), "none", "bwrap" or "firejail".
	Mode string `json:"mode,omitempty"`
	// Browser overrides the headless browser executable used by browser_open
	// (e.g. C://Program Files\Google\Chrome\Application\chrome.exe).
	Browser string `json:"browser,omitempty"`
}

// ProviderConfig describes one OpenAI-compatible chat completion endpoint.
type ProviderConfig struct {
	// Type is "openai" (OpenAI-compatible). Defaults to "openai".
	Type string `json:"type"`
	// BaseURL is the API root, e.g. https://api.deepseek.com/v1.
	BaseURL string `json:"base_url"`
	// APIKey is sent as a Bearer token. Supports ${ENV_VAR} expansion.
	// May be empty for local servers that do not check auth.
	APIKey string `json:"api_key"`
	// Model is the default model for bots that do not pin their own.
	Model string `json:"model"`
	// TimeoutSeconds bounds a single completion request. Defaults to 120.
	TimeoutSeconds int `json:"timeout_seconds"`
	// MaxRetries is how many times a retryable failure (HTTP 429/5xx, network
	// error) is retried. Defaults to 2; 0 disables retries.
	MaxRetries *int `json:"max_retries,omitempty"`
	// MaxConcurrent bounds in-flight requests to this provider. Defaults to
	// 16; a negative value means unlimited.
	MaxConcurrent int `json:"max_concurrent,omitempty"`
	// EmbeddingModel enables the provider's /embeddings endpoint for
	// knowledge-base ingestion and semantic search.
	EmbeddingModel string `json:"embedding_model,omitempty"`
	// Speech/media models (optional).
	STTModel   string `json:"stt_model,omitempty"`
	TTSModel   string `json:"tts_model,omitempty"`
	TTSVoice   string `json:"tts_voice,omitempty"`
	ImageModel string `json:"image_model,omitempty"`
}

// BotConfig describes one bot persona.
type BotConfig struct {
	DisplayName string `json:"display_name,omitempty"`
	// Provider must reference a key in Config.Providers.
	Provider string `json:"provider"`
	// Model overrides the provider's default model.
	Model string `json:"model,omitempty"`
	// SystemPrompt is the persona and standing instructions.
	SystemPrompt string `json:"system_prompt,omitempty"`
	// MemoryFile is an optional markdown file injected into the system prompt
	// on every turn. Relative paths resolve against DataDir. When empty, the
	// bot reads <DataDir>/memories/<name>.md if it exists.
	MemoryFile string `json:"memory_file,omitempty"`
	// MaxHistory is the number of past user/assistant messages kept in the
	// conversation and sent as context. Defaults to 40 (20 turns).
	MaxHistory int `json:"max_history,omitempty"`
	// MaxToolRounds bounds how many model->tool->model rounds one turn may use.
	// Defaults to 6.
	MaxToolRounds int `json:"max_tool_rounds,omitempty"`
	// Tools restricts the toolset to the listed names (no input = all
	// built-in tools; a list that matches nothing, e.g. ["none"], disables tools).
	Tools []string `json:"tools,omitempty"`
	// MaxInputChars bounds a single user message in runes. Defaults to 8000;
	// a negative value means unlimited.
	MaxInputChars int `json:"max_input_chars,omitempty"`
	// MaxContextChars bounds the characters of conversation history sent to
	// the model. Defaults to 32000; a negative value means unlimited.
	MaxContextChars int `json:"max_context_chars,omitempty"`
	// DailyTokenLimit caps the tokens this bot may consume per local day.
	// 0 means unlimited.
	DailyTokenLimit int64 `json:"daily_token_limit,omitempty"`
	// InjectTime appends the current local date/time to the system prompt.
	// Defaults to true.
	InjectTime *bool `json:"inject_time,omitempty"`
	// AllowPrivateHosts lets the web tools reach private/loopback addresses
	// (intranet pages, self-hosted search). Disabled by default (SSRF guard).
	AllowPrivateHosts bool `json:"allow_private_hosts,omitempty"`
	// KnowledgeBases binds knowledge bases (by name) to this bot and registers
	// the knowledge_search tool.
	KnowledgeBases []string `json:"knowledge_bases,omitempty"`
	// MCPServers lists MCP servers (keys in mcp_servers) whose tools this bot
	// may call.
	MCPServers []string `json:"mcp_servers,omitempty"`
	// Workspace is the persistent working directory (default
	// <data_dir>/workspaces/<bot>; relative paths resolve against DataDir).
	// Workspace tools are enabled by default; restrict the bot's tools list
	// (e.g. ["none"]) to disable them.
	Workspace string `json:"workspace,omitempty"`
	// Skills lists skill names injected into this bot's system prompt.
	Skills []string `json:"skills,omitempty"`
	// Connectors lists OAuth connector names this bot may call.
	Connectors []string `json:"connectors,omitempty"`
	// EmailAddress is this bot's own mailbox address when gateway.email is on.
	EmailAddress string `json:"email_address,omitempty"`
	// AskFirst lists tool name patterns that require human approval first.
	AskFirst []string `json:"ask_first,omitempty"`
	// AntiJobs lists tool name patterns this bot must never call (hard deny).
	AntiJobs []string `json:"anti_jobs,omitempty"`
	// AllowShell enables the shell_exec tool in the workspace (default true).
	AllowShell *bool `json:"allow_shell,omitempty"`
}

// ShellAllowed reports whether the shell_exec tool is enabled.
func (b BotConfig) ShellAllowed() bool { return b.AllowShell == nil || *b.AllowShell }

// PricingConfig is the list price of a model in USD per million tokens.
type PricingConfig struct {
	PromptPerMillion     float64 `json:"prompt_per_million"`
	CompletionPerMillion float64 `json:"completion_per_million"`
}

// MCPServerConfig describes a stdio MCP server process or a remote
// Streamable-HTTP MCP endpoint.
type MCPServerConfig struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	// URL enables Streamable-HTTP transport instead of stdio.
	URL       string            `json:"url,omitempty"`
	Transport string            `json:"transport,omitempty"` // "stdio" (default) | "http" | "sse"
	Headers   map[string]string `json:"headers,omitempty"`
}

// RoutingConfig selects models per task and provides an ordered fallback list.
type RoutingConfig struct {
	Rules     []RoutingRule `json:"rules,omitempty"`
	Fallbacks []string      `json:"fallbacks,omitempty"`
}

// RoutingRule picks a model when all non-zero match conditions hold.
type RoutingRule struct {
	Match RoutingMatch `json:"match"`
	Model string       `json:"model"` // "<provider>/<model>" or "<provider>"
}

// RoutingMatch describes the conditions of a routing rule.
type RoutingMatch struct {
	Keywords  []string `json:"keywords,omitempty"`
	HasTools  *bool    `json:"has_tools,omitempty"`
	HasImages *bool    `json:"has_images,omitempty"`
	MinChars  int      `json:"min_chars,omitempty"`
	MaxChars  int      `json:"max_chars,omitempty"`
}

// ConnectorConfig describes one OAuth2 API connector.
type ConnectorConfig struct {
	// Kind chooses the default API base and headers: github, slack, google,
	// notion, or generic (requires api_base).
	Kind         string   `json:"kind,omitempty"`
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	AuthURL      string   `json:"auth_url,omitempty"`
	TokenURL     string   `json:"token_url,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	APIBase      string   `json:"api_base,omitempty"`
	// RedirectURL overrides the default <public_url>/api/oauth/<name>/callback.
	RedirectURL string `json:"redirect_url,omitempty"`
}

// BillingConfig configures plans and seats.
type BillingConfig struct {
	Plans []PlanConfig `json:"plans,omitempty"`
	// DefaultPlan is assigned to new users (default "free").
	DefaultPlan string `json:"default_plan,omitempty"`
	// Payment configures the online payment gateway for paid plan orders.
	Payment PaymentConfig `json:"payment,omitempty"`
}

// PaymentConfig configures online payment (currently Stripe Checkout).
type PaymentConfig struct {
	// Provider is "stripe" (empty disables online payment).
	Provider string `json:"provider,omitempty"`
	// SecretKey is the Stripe secret API key (sk_...).
	SecretKey string `json:"secret_key,omitempty"`
	// WebhookSecret verifies Stripe-Signature on /api/billing/payment/webhook.
	WebhookSecret string `json:"webhook_secret,omitempty"`
	// Currency is the ISO currency code (default "usd").
	Currency string `json:"currency,omitempty"`
	// APIBase overrides the Stripe API origin (default https://api.stripe.com).
	APIBase string `json:"api_base,omitempty"`
	// SuccessURL / CancelURL are where Stripe Checkout returns the customer.
	SuccessURL string `json:"success_url,omitempty"`
	CancelURL  string `json:"cancel_url,omitempty"`
}

// PlanConfig describes one subscription plan.
type PlanConfig struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	PriceCents    int64    `json:"price_cents"`
	MonthlyTokens int64    `json:"monthly_tokens"`
	MaxSeats      int      `json:"max_seats"`
	Features      []string `json:"features,omitempty"`
}

// SSOConfig configures OpenID Connect login.
type SSOConfig struct {
	Enabled        bool     `json:"enabled"`
	Issuer         string   `json:"issuer"`
	ClientID       string   `json:"client_id"`
	ClientSecret   string   `json:"client_secret"`
	RedirectURL    string   `json:"redirect_url,omitempty"`
	Scopes         []string `json:"scopes,omitempty"`
	AutoProvision  *bool    `json:"auto_provision,omitempty"`
	DefaultRole    string   `json:"default_role,omitempty"`
	AllowedDomains []string `json:"allowed_domains,omitempty"`
	// Label is shown on the login page.
	Label string `json:"label,omitempty"`
	// SAML configures SAML 2.0 SP login (HTTP-Redirect request, HTTP-POST
	// response).
	SAML SAMLConfig `json:"saml,omitempty"`
}

// SAMLConfig configures a SAML 2.0 service provider.
type SAMLConfig struct {
	Enabled     bool   `json:"enabled,omitempty"`
	IdPSSOURL   string `json:"idp_sso_url,omitempty"`
	IdPEntityID string `json:"idp_entity_id,omitempty"`
	// IdPCertificate is the IdP signing certificate in PEM or base64 DER form.
	IdPCertificate string `json:"idp_certificate,omitempty"`
	// EntityID is this SP's entity id (defaults to <public_url>/api/auth/saml/metadata).
	EntityID string `json:"entity_id,omitempty"`
	// ACSURL overrides the Assertion Consumer Service URL.
	ACSURL string `json:"acs_url,omitempty"`
	// NameIDFormat sets Format in AuthnRequest (default unspecified).
	NameIDFormat   string   `json:"name_id_format,omitempty"`
	AttributeEmail string   `json:"attribute_email,omitempty"` // default "email" then NameID
	AttributeName  string   `json:"attribute_name,omitempty"`  // default "displayName" / "name"
	AutoProvision  *bool    `json:"auto_provision,omitempty"`
	DefaultRole    string   `json:"default_role,omitempty"`
	AllowedDomains []string `json:"allowed_domains,omitempty"`
	Label          string   `json:"label,omitempty"`
}

// AutoProvisionEnabled reports whether unknown SSO users are created on first login.
func (s SSOConfig) AutoProvisionEnabled() bool { return s.AutoProvision == nil || *s.AutoProvision }

// EmailConfig configures the per-bot IMAP/SMTP email channel.
type EmailConfig struct {
	Enabled     bool   `json:"enabled"`
	IMAPHost    string `json:"imap_host"`
	IMAPPort    int    `json:"imap_port"`
	SMTPHost    string `json:"smtp_host"`
	SMTPPort    int    `json:"smtp_port"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	FromName    string `json:"from_name,omitempty"`
	PollSeconds int    `json:"poll_seconds,omitempty"`
	// Bots maps bot names to their email addresses (also settable per bot as
	// bots.<name>.email_address).
	Bots map[string]string `json:"bots,omitempty"`
	// VerifyInbound enables SPF/DKIM/DMARC verification of inbound mail
	// (default true).
	VerifyInbound *bool `json:"verify_inbound,omitempty"`
	// AuthPolicy is "annotate" (default) or "reject" (drop mail that fails
	// DMARC when VerifyInbound is enabled).
	AuthPolicy string `json:"auth_policy,omitempty"`
	// DNSResolver overrides the DNS server used for authentication lookups
	// (e.g. "1.1.1.1:53"); empty uses the system resolver.
	DNSResolver string `json:"dns_resolver,omitempty"`
	// DKIMDomain / DKIMSelector / DKIMPrivateKey enable outbound DKIM signing.
	// DKIMPrivateKey accepts PEM text, a file path, or a ${ENV} reference.
	DKIMDomain     string `json:"dkim_domain,omitempty"`
	DKIMSelector   string `json:"dkim_selector,omitempty"`
	DKIMPrivateKey string `json:"dkim_private_key,omitempty"`
}

// VerifyInboundEnabled reports whether inbound SPF/DKIM/DMARC checks run.
func (e EmailConfig) VerifyInboundEnabled() bool {
	return e.VerifyInbound == nil || *e.VerifyInbound
}

// AuthReject reports whether inbound mail failing DMARC should be dropped.
func (e EmailConfig) AuthReject() bool {
	return strings.EqualFold(strings.TrimSpace(e.AuthPolicy), "reject")
}

// SafetyConfig configures content filtering.
type SafetyConfig struct {
	// BannedWords blocks messages (and replies) containing any of these
	// substrings, case-insensitively.
	BannedWords []string `json:"banned_words,omitempty"`
	// PromptInjection enables prompt-injection heuristics and external-content
	// isolation (default true).
	PromptInjection *bool `json:"prompt_injection,omitempty"`
	// InjectionAction is "warn" (default: annotate and continue) or "block".
	InjectionAction string `json:"injection_action,omitempty"`
	// IsolateToolOutput wraps tool results in untrusted-data delimiters
	// (default true).
	IsolateToolOutput *bool `json:"isolate_tool_output,omitempty"`
}

// InjectionEnabled reports whether prompt-injection defenses are active.
func (s SafetyConfig) InjectionEnabled() bool { return s.PromptInjection == nil || *s.PromptInjection }

// InjectionBlocks reports whether detected injections block the turn.
func (s SafetyConfig) InjectionBlocks() bool {
	return strings.EqualFold(strings.TrimSpace(s.InjectionAction), "block")
}

// IsolateEnabled reports whether tool output is isolated as untrusted data.
func (s SafetyConfig) IsolateEnabled() bool {
	return s.IsolateToolOutput == nil || *s.IsolateToolOutput
}

// TimeInjected reports whether the current time is added to the system prompt.
func (b BotConfig) TimeInjected() bool { return b.InjectTime == nil || *b.InjectTime }

// GatewayConfig configures the external channels.
type GatewayConfig struct {
	Telegram TelegramConfig `json:"telegram"`
	HTTP     HTTPConfig     `json:"http"`
	Feishu   FeishuConfig   `json:"feishu"`
	DingTalk DingTalkConfig `json:"dingtalk"`
	Slack    SlackConfig    `json:"slack"`
	Email    EmailConfig    `json:"email"`
	// WebhookListen is the address for the shared webhook callback server
	// used by feishu / dingtalk / slack when enabled.
	WebhookListen string `json:"webhook_listen"`
	// MaxConcurrentTurns bounds concurrent message handling across all
	// platforms. Defaults to 32; a negative value means unlimited.
	MaxConcurrentTurns int `json:"max_concurrent_turns,omitempty"`
	// UserRateLimitPerMinute limits messages per user (per platform) per
	// minute. Defaults to 30; a negative value disables the limit.
	UserRateLimitPerMinute int `json:"user_rate_limit_per_minute,omitempty"`
	// TurnTimeoutSeconds bounds one message turn including tool rounds.
	// Defaults to 300.
	TurnTimeoutSeconds int `json:"turn_timeout_seconds,omitempty"`
}

// TelegramConfig configures the Telegram long-polling adapter.
type TelegramConfig struct {
	Enabled bool `json:"enabled"`
	// Token is the bot token from @BotFather. Supports ${ENV_VAR} expansion.
	Token string `json:"token"`
	// AllowGroups enables responding in group chats (only when mentioned).
	AllowGroups bool `json:"allow_groups"`
	// AllowedUsers restricts who may talk to the bot. Accepts numeric user IDs
	// or @usernames. Empty means everyone.
	AllowedUsers []string `json:"allowed_users,omitempty"`
	// Stream enables live message editing while the model streams. Default true.
	Stream *bool `json:"stream,omitempty"`
	// Bot pins this channel to a named bot. Empty means DefaultBot.
	Bot string `json:"bot,omitempty"`
}

// StreamEnabled reports whether live streaming edits are enabled.
func (t TelegramConfig) StreamEnabled() bool { return t.Stream == nil || *t.Stream }

// HTTPConfig configures the built-in JSON API.
type HTTPConfig struct {
	Enabled bool   `json:"enabled"`
	Listen  string `json:"listen"`
	// APIKey, when set, requires Authorization: Bearer <key> on API calls.
	APIKey string `json:"api_key"`
	// EnableUI serves the built-in web chat page at "/". Default true.
	EnableUI *bool `json:"enable_ui,omitempty"`
	// Bot pins this channel to a named bot. Empty means DefaultBot.
	Bot string `json:"bot,omitempty"`
	// RateLimitPerMinute limits API requests per key/IP per minute. Defaults
	// to 120; a negative value disables the limit.
	RateLimitPerMinute int `json:"rate_limit_per_minute,omitempty"`
	// RateLimitBurst is the burst allowance for the rate limiter. Defaults to 30.
	RateLimitBurst int `json:"rate_limit_burst,omitempty"`
	// MaxBodyBytes bounds JSON request bodies. Defaults to 8 MiB (the same
	// default the HTTP server applies) so inline chat images fit.
	MaxBodyBytes int64 `json:"max_body_bytes,omitempty"`
	// CORSOrigins enables CORS for the listed origins (e.g. ["https://app.example.com"]).
	// Empty disables CORS headers (same-origin only).
	CORSOrigins []string `json:"cors_origins,omitempty"`
	// AllowRegistration lets anyone create an account after the first admin
	// has been registered. Default false (admin creates users); an explicit
	// administrator setting in the console overrides this default at runtime.
	AllowRegistration bool `json:"allow_registration,omitempty"`
	// SessionTTLHours is the browser login validity. Defaults to 168 (7 days).
	SessionTTLHours int `json:"session_ttl_hours,omitempty"`
	// PublicURL is the externally reachable origin (e.g. https://bot.example.com)
	// used to build OAuth callbacks and SSO redirect URLs. Derived from the
	// request when empty.
	PublicURL string `json:"public_url,omitempty"`
}

// UIEnabled reports whether the built-in web chat page is served.
func (h HTTPConfig) UIEnabled() bool { return h.EnableUI == nil || *h.EnableUI }

// FeishuConfig configures the Feishu (Lark) event-subscription adapter.
type FeishuConfig struct {
	Enabled           bool     `json:"enabled"`
	AppID             string   `json:"app_id"`
	AppSecret         string   `json:"app_secret"`
	VerificationToken string   `json:"verification_token"`
	EncryptKey        string   `json:"encrypt_key"`
	AllowedUsers      []string `json:"allowed_users,omitempty"` // open_id list; empty = everyone
	Bot               string   `json:"bot,omitempty"`
	// Stream enables editing the sent message while the model streams.
	// Default false (requires message update permission).
	Stream *bool `json:"stream,omitempty"`
}

// StreamEnabled reports whether Feishu streaming updates are enabled.
func (f FeishuConfig) StreamEnabled() bool { return f.Stream != nil && *f.Stream }

// DingTalkConfig configures the DingTalk outgoing-robot webhook adapter.
type DingTalkConfig struct {
	Enabled bool `json:"enabled"`
	// Secret, when set, verifies the callback sign/timestamp headers.
	Secret string `json:"secret"`
	Bot    string `json:"bot,omitempty"`
}

// SlackConfig configures the Slack Events API adapter.
type SlackConfig struct {
	Enabled       bool     `json:"enabled"`
	BotToken      string   `json:"bot_token"`      // xoxb-...
	SigningSecret string   `json:"signing_secret"` // verifies X-Slack-Signature
	AllowedUsers  []string `json:"allowed_users,omitempty"`
	Bot           string   `json:"bot,omitempty"`
	// Stream enables editing the posted message via chat.update while the
	// model streams. Default true.
	Stream *bool `json:"stream,omitempty"`
}

// StreamEnabled reports whether Slack streaming updates are enabled.
func (s SlackConfig) StreamEnabled() bool { return s.Stream == nil || *s.Stream }

// Load reads, expands, normalizes and validates the config at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return Parse(data, filepath.Dir(path))
}

// Parse decodes a JSON config document. baseDir is used to resolve relative paths.
// Unknown fields are rejected so typos in keys fail fast instead of being
// silently ignored.
func Parse(data []byte, baseDir string) (*Config, error) {
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("parse config: unexpected trailing data")
	}
	cfg.normalize(baseDir)
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func expandEnv(s string) string {
	return os.Expand(s, func(key string) string { return os.Getenv(key) })
}

func (c *Config) normalize(baseDir string) {
	if c.DataDir == "" {
		c.DataDir = defaultDataDir
	}
	c.DataDir = expandEnv(c.DataDir)
	if !filepath.IsAbs(c.DataDir) && baseDir != "" {
		c.DataDir = filepath.Join(baseDir, c.DataDir)
	}

	g := &c.Gateway
	g.Telegram.Token = strings.TrimSpace(expandEnv(g.Telegram.Token))
	g.HTTP.APIKey = strings.TrimSpace(expandEnv(g.HTTP.APIKey))
	g.Feishu.AppID = strings.TrimSpace(expandEnv(g.Feishu.AppID))
	g.Feishu.AppSecret = strings.TrimSpace(expandEnv(g.Feishu.AppSecret))
	g.Feishu.VerificationToken = strings.TrimSpace(expandEnv(g.Feishu.VerificationToken))
	g.Feishu.EncryptKey = strings.TrimSpace(expandEnv(g.Feishu.EncryptKey))
	g.DingTalk.Secret = strings.TrimSpace(expandEnv(g.DingTalk.Secret))
	g.Slack.BotToken = strings.TrimSpace(expandEnv(g.Slack.BotToken))
	g.Slack.SigningSecret = strings.TrimSpace(expandEnv(g.Slack.SigningSecret))
	g.Email.IMAPHost = strings.TrimSpace(expandEnv(g.Email.IMAPHost))
	g.Email.SMTPHost = strings.TrimSpace(expandEnv(g.Email.SMTPHost))
	g.Email.Username = strings.TrimSpace(expandEnv(g.Email.Username))
	g.Email.Password = expandEnv(g.Email.Password)
	g.Email.FromName = strings.TrimSpace(expandEnv(g.Email.FromName))
	if g.Email.IMAPPort == 0 {
		g.Email.IMAPPort = 993
	}
	if g.Email.SMTPPort == 0 {
		g.Email.SMTPPort = 587
	}
	if g.Email.PollSeconds <= 0 {
		g.Email.PollSeconds = 30
	}
	for k, v := range g.Email.Bots {
		g.Email.Bots[k] = strings.ToLower(strings.TrimSpace(expandEnv(v)))
	}

	if g.HTTP.Listen == "" {
		g.HTTP.Listen = defaultHTTPListen
	}
	if g.WebhookListen == "" {
		g.WebhookListen = defaultWebhookListen
	}
	if g.MaxConcurrentTurns == 0 {
		g.MaxConcurrentTurns = defaultMaxConcurrentTurns
	}
	if g.UserRateLimitPerMinute == 0 {
		g.UserRateLimitPerMinute = defaultUserRateLimit
	}
	if g.TurnTimeoutSeconds <= 0 {
		g.TurnTimeoutSeconds = defaultTurnTimeoutSecs
	}
	if g.HTTP.RateLimitPerMinute == 0 {
		g.HTTP.RateLimitPerMinute = defaultHTTPRateLimit
	}
	if g.HTTP.RateLimitBurst <= 0 {
		g.HTTP.RateLimitBurst = defaultHTTPBurst
	}
	if g.HTTP.MaxBodyBytes <= 0 {
		g.HTTP.MaxBodyBytes = defaultHTTPMaxBodyBytes
	}
	if g.HTTP.SessionTTLHours <= 0 {
		g.HTTP.SessionTTLHours = 168
	}
	for i, o := range g.HTTP.CORSOrigins {
		g.HTTP.CORSOrigins[i] = strings.TrimRight(strings.TrimSpace(o), "/")
	}

	for name, p := range c.Providers {
		if p.Type == "" {
			p.Type = defaultProviderType
		}
		if p.TimeoutSeconds <= 0 {
			p.TimeoutSeconds = defaultTimeoutSeconds
		}
		if p.MaxRetries == nil {
			n := defaultMaxRetries
			p.MaxRetries = &n
		}
		if p.MaxConcurrent == 0 {
			p.MaxConcurrent = defaultMaxConcurrent
		}
		p.BaseURL = strings.TrimRight(strings.TrimSpace(expandEnv(p.BaseURL)), "/")
		p.APIKey = expandEnv(p.APIKey)
		p.Model = strings.TrimSpace(p.Model)
		p.EmbeddingModel = strings.TrimSpace(p.EmbeddingModel)
		p.STTModel = strings.TrimSpace(p.STTModel)
		p.TTSModel = strings.TrimSpace(p.TTSModel)
		p.TTSVoice = strings.TrimSpace(p.TTSVoice)
		p.ImageModel = strings.TrimSpace(p.ImageModel)
		c.Providers[name] = p
	}

	for model, price := range c.Pricing {
		if price.PromptPerMillion < 0 {
			price.PromptPerMillion = 0
		}
		if price.CompletionPerMillion < 0 {
			price.CompletionPerMillion = 0
		}
		c.Pricing[model] = price
	}
	for name, srv := range c.MCPServers {
		srv.Command = strings.TrimSpace(expandEnv(srv.Command))
		for i, a := range srv.Args {
			srv.Args[i] = expandEnv(a)
		}
		env := make(map[string]string, len(srv.Env))
		for k, v := range srv.Env {
			env[k] = expandEnv(v)
		}
		srv.Env = env
		c.MCPServers[name] = srv
	}
	banned := make([]string, 0, len(c.Safety.BannedWords))
	seen := make(map[string]struct{}, len(c.Safety.BannedWords))
	for _, w := range c.Safety.BannedWords {
		w = strings.ToLower(strings.TrimSpace(expandEnv(w)))
		if w == "" {
			continue
		}
		if _, ok := seen[w]; ok {
			continue
		}
		seen[w] = struct{}{}
		banned = append(banned, w)
	}
	c.Safety.BannedWords = banned

	for name, b := range c.Bots {
		b.Provider = strings.TrimSpace(b.Provider)
		b.Model = strings.TrimSpace(b.Model)
		b.MemoryFile = strings.TrimSpace(expandEnv(b.MemoryFile))
		if b.MaxHistory <= 0 {
			b.MaxHistory = defaultMaxHistory
		}
		if b.MaxToolRounds <= 0 {
			b.MaxToolRounds = defaultMaxToolRounds
		}
		if b.MaxInputChars == 0 {
			b.MaxInputChars = defaultMaxInputChars
		}
		if b.MaxContextChars == 0 {
			b.MaxContextChars = defaultMaxContextChars
		}
		if b.Provider != "" {
			if p, ok := c.Providers[b.Provider]; ok && b.Model == "" {
				b.Model = p.Model
			}
		}
		b.KnowledgeBases = trimList(b.KnowledgeBases)
		b.MCPServers = trimList(b.MCPServers)
		b.Skills = trimList(b.Skills)
		b.Connectors = trimList(b.Connectors)
		b.AskFirst = trimList(b.AskFirst)
		b.AntiJobs = trimList(b.AntiJobs)
		b.Workspace = strings.TrimSpace(expandEnv(b.Workspace))
		b.EmailAddress = strings.ToLower(strings.TrimSpace(expandEnv(b.EmailAddress)))
		if b.Workspace == "" {
			b.Workspace = filepath.Join(c.DataDir, "workspaces", name)
		} else if !filepath.IsAbs(b.Workspace) {
			b.Workspace = filepath.Join(c.DataDir, b.Workspace)
		}
		c.Bots[name] = b
	}
	for name, m := range c.MCPServers {
		m.URL = strings.TrimSpace(expandEnv(m.URL))
		m.Transport = strings.ToLower(strings.TrimSpace(m.Transport))
		if m.Transport == "" {
			if m.URL != "" {
				m.Transport = "http"
			} else {
				m.Transport = "stdio"
			}
		}
		hd := make(map[string]string, len(m.Headers))
		for k, v := range m.Headers {
			hd[k] = expandEnv(v)
		}
		m.Headers = hd
		c.MCPServers[name] = m
	}
	for name, cc := range c.Connectors {
		cc.Kind = strings.ToLower(strings.TrimSpace(cc.Kind))
		if cc.Kind == "" {
			cc.Kind = name
		}
		cc.ClientID = strings.TrimSpace(expandEnv(cc.ClientID))
		cc.ClientSecret = expandEnv(cc.ClientSecret)
		cc.AuthURL = strings.TrimSpace(expandEnv(cc.AuthURL))
		cc.TokenURL = strings.TrimSpace(expandEnv(cc.TokenURL))
		cc.APIBase = strings.TrimRight(strings.TrimSpace(expandEnv(cc.APIBase)), "/")
		cc.RedirectURL = strings.TrimSpace(expandEnv(cc.RedirectURL))
		cc.Scopes = trimList(cc.Scopes)
		c.Connectors[name] = cc
	}
	for i, r := range c.Routing.Rules {
		c.Routing.Rules[i].Model = strings.TrimSpace(r.Model)
		c.Routing.Rules[i].Match.Keywords = trimList(r.Match.Keywords)
	}
	for i, f := range c.Routing.Fallbacks {
		c.Routing.Fallbacks[i] = strings.TrimSpace(f)
	}
	if c.Billing.DefaultPlan == "" {
		c.Billing.DefaultPlan = "free"
	}
	for i, p := range c.Billing.Plans {
		p.ID = strings.ToLower(strings.TrimSpace(p.ID))
		c.Billing.Plans[i] = p
	}
	c.SSO.Issuer = strings.TrimRight(strings.TrimSpace(expandEnv(c.SSO.Issuer)), "/")
	c.SSO.ClientID = strings.TrimSpace(expandEnv(c.SSO.ClientID))
	c.SSO.ClientSecret = expandEnv(c.SSO.ClientSecret)
	c.SSO.RedirectURL = strings.TrimSpace(expandEnv(c.SSO.RedirectURL))
	c.SSO.Label = strings.TrimSpace(c.SSO.Label)
	if len(c.SSO.Scopes) == 0 {
		c.SSO.Scopes = []string{"openid", "email", "profile"}
	}
	if c.SSO.DefaultRole == "" {
		c.SSO.DefaultRole = "user"
	}
	c.SSO.AllowedDomains = trimList(c.SSO.AllowedDomains)

	// An explicit default is not required when there is only one bot.
	if c.DefaultBot == "" && len(c.Bots) == 1 {
		for name := range c.Bots {
			c.DefaultBot = name
		}
	}
}

func (c *Config) validate() error {
	if len(c.Providers) == 0 {
		return fmt.Errorf("config: at least one provider is required")
	}
	if len(c.Bots) == 0 {
		return fmt.Errorf("config: at least one bot is required")
	}
	for name, p := range c.Providers {
		if p.Type != defaultProviderType {
			return fmt.Errorf("config: provider %q has unsupported type %q (only %q is supported)", name, p.Type, defaultProviderType)
		}
		if p.BaseURL == "" {
			return fmt.Errorf("config: provider %q requires base_url", name)
		}
		if p.Model == "" {
			return fmt.Errorf("config: provider %q requires model", name)
		}
		if p.MaxRetries != nil && (*p.MaxRetries < 0 || *p.MaxRetries > 10) {
			return fmt.Errorf("config: provider %q max_retries must be between 0 and 10", name)
		}
	}
	for name, b := range c.Bots {
		if b.Provider == "" {
			return fmt.Errorf("config: bot %q requires provider", name)
		}
		if _, ok := c.Providers[b.Provider]; !ok {
			return fmt.Errorf("config: bot %q references unknown provider %q", name, b.Provider)
		}
		if b.Model == "" {
			return fmt.Errorf("config: bot %q has no model (set model on the bot or provider)", name)
		}
	}
	if c.DefaultBot == "" {
		return fmt.Errorf("config: default_bot is required when multiple bots are configured")
	}
	if _, ok := c.Bots[c.DefaultBot]; !ok {
		return fmt.Errorf("config: default_bot %q is not defined in bots", c.DefaultBot)
	}
	for name, srv := range c.MCPServers {
		if srv.Transport == "http" || srv.Transport == "sse" {
			if srv.URL == "" {
				return fmt.Errorf("config: mcp_servers.%s requires url for %s transport", name, srv.Transport)
			}
		} else if srv.Command == "" {
			return fmt.Errorf("config: mcp_servers.%s requires command", name)
		}
	}
	if c.SSO.Enabled && (c.SSO.Issuer == "" || c.SSO.ClientID == "") {
		return fmt.Errorf("config: sso requires issuer and client_id when enabled")
	}
	for name, b := range c.Bots {
		for _, srv := range b.MCPServers {
			if _, ok := c.MCPServers[srv]; !ok {
				return fmt.Errorf("config: bot %q references unknown mcp server %q", name, srv)
			}
		}
	}
	if c.Gateway.HTTP.SessionTTLHours > 24*90 {
		return fmt.Errorf("config: gateway.http.session_ttl_hours must be at most 2160")
	}

	g := c.Gateway
	if g.Telegram.Enabled {
		if g.Telegram.Token == "" {
			return fmt.Errorf("config: gateway.telegram.token is required when telegram is enabled")
		}
		if err := c.checkChannelBot("gateway.telegram.bot", g.Telegram.Bot); err != nil {
			return err
		}
	}
	if g.HTTP.Enabled {
		if err := c.checkChannelBot("gateway.http.bot", g.HTTP.Bot); err != nil {
			return err
		}
	}
	if g.Feishu.Enabled {
		if g.Feishu.AppID == "" || g.Feishu.AppSecret == "" {
			return fmt.Errorf("config: gateway.feishu requires app_id and app_secret")
		}
		if err := c.checkChannelBot("gateway.feishu.bot", g.Feishu.Bot); err != nil {
			return err
		}
	}
	if g.DingTalk.Enabled {
		if err := c.checkChannelBot("gateway.dingtalk.bot", g.DingTalk.Bot); err != nil {
			return err
		}
	}
	if g.Slack.Enabled {
		if g.Slack.BotToken == "" || g.Slack.SigningSecret == "" {
			return fmt.Errorf("config: gateway.slack requires bot_token and signing_secret")
		}
		if err := c.checkChannelBot("gateway.slack.bot", g.Slack.Bot); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) checkChannelBot(field, bot string) error {
	if bot == "" {
		return nil
	}
	if _, ok := c.Bots[bot]; !ok {
		return fmt.Errorf("config: %s references unknown bot %q", field, bot)
	}
	return nil
}

// DatabasePath returns the default SQLite database path inside DataDir.
func (c *Config) DatabasePath() string {
	return filepath.Join(c.DataDir, "magic-bot.db")
}

func trimList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
