package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"path"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/magicwubiao/magic-bot/internal/approval"
	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/connector"
	"github.com/magicwubiao/magic-bot/internal/errs"
	"github.com/magicwubiao/magic-bot/internal/kb"
	"github.com/magicwubiao/magic-bot/internal/media"
	"github.com/magicwubiao/magic-bot/internal/metrics"
	"github.com/magicwubiao/magic-bot/internal/notify"
	"github.com/magicwubiao/magic-bot/internal/ratelimit"
	"github.com/magicwubiao/magic-bot/internal/routine"
	"github.com/magicwubiao/magic-bot/internal/schedule"
	"github.com/magicwubiao/magic-bot/internal/session"
	"github.com/magicwubiao/magic-bot/internal/skill"
	"github.com/magicwubiao/magic-bot/internal/sso"
	"github.com/magicwubiao/magic-bot/internal/store"
	"github.com/magicwubiao/magic-bot/internal/tool"
	"github.com/magicwubiao/magic-bot/internal/workspace"
	"github.com/magicwubiao/magic-bot/web"
)

var (
	httpRequests = metrics.Default.Counter("magicbot_http_requests_total", "HTTP API requests by method, route and status", "method", "route", "status")
	httpDuration = metrics.Default.Histogram("magicbot_http_request_duration_seconds", "HTTP API request latency in seconds", nil, "method", "route")
)

const (
	defaultHTTPMaxBodyBytes = 8 << 20
	maxSessionsPageSize     = 200
)

// HTTPServerOptions configures the built-in JSON API and web chat UI.
type HTTPServerOptions struct {
	Listen string
	// APIKey, when set, requires Authorization: Bearer <key> or X-API-Key on
	// API, metrics and admin endpoints.
	APIKey string
	// BotName pins the API to a bot; empty means the handler's default bot.
	BotName  string
	EnableUI bool
	Logger   *slog.Logger
	// Version is reported by /healthz and /api/stats.
	Version string
	// Metrics is the registry exposed at /metrics; defaults to metrics.Default.
	Metrics *metrics.Registry
	// RateLimitPerMinute limits API requests per client per minute.
	// 0 disables the limiter (useful for tests).
	RateLimitPerMinute int
	// RateLimitBurst is the burst allowance of the rate limiter.
	RateLimitBurst int
	// MaxBodyBytes bounds JSON request bodies (chat with inline images needs
	// headroom above plain text). Defaults to 8 MiB.
	MaxBodyBytes int64
	// CORSOrigins enables cross-origin requests from the listed origins.
	CORSOrigins []string
	// DB enables accounts, API keys, usage accounting, knowledge bases and
	// audit logs. When nil the server runs in legacy single-key mode.
	DB *store.DB
	// Knowledge enables the knowledge base management API.
	Knowledge *kb.Service
	// Pricing maps model ids to token prices for cost accounting.
	Pricing map[string]store.Price
	// AllowRegistration allows anyone to register after the first admin.
	AllowRegistration bool
	// SessionTTL is the browser login lifetime (default 168h).
	SessionTTL time.Duration
	// Grok-parity subsystems (all optional; nil disables the related API).
	Approvals   *approval.Manager
	Skills      *skill.Service
	Routines    *routine.Service
	Connectors  *connector.Service
	Media       *media.Service
	OIDC        *sso.Provider
	Plans       []config.PlanConfig
	DefaultPlan string
	// PublicURL is the externally reachable origin used to build OAuth
	// redirect URLs (e.g. https://bot.example.com). Derived from the request
	// when empty.
	PublicURL string
	// Mailer sends transactional account emails. When nil, email verification
	// and password reset are disabled (invite links are returned inline).
	Mailer Mailer
	// MediaResolver optionally maps a bot name to its media service so
	// /api/media/* can target any bot's provider and workspace.
	MediaResolver func(bot string) *media.Service
	// WorkspaceResolver optionally maps a bot name to its managed workspace so
	// the console can list, read, write and delete workspace files.
	WorkspaceResolver func(bot string) *workspace.Workspace
	// Notifications powers the web console inbox and SSE push.
	Notifications *notify.Hub
	// Scheduler exposes pending reminders to the console.
	Scheduler *schedule.Scheduler
	// Payment configures the online payment gateway for plan orders.
	Payment config.PaymentConfig
	// SCIM configures the SCIM 2.0 provisioning API.
	SCIM config.SCIMConfig
	// SAML configures SAML 2.0 SP login (optional).
	SAML config.SAMLConfig
	// Channels describes the configured chat channels shown in the console.
	Channels []ChannelInfo
}

// ChannelInfo describes one configured chat channel for the status API.
type ChannelInfo struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Enabled  bool   `json:"enabled"`
	Bot      string `json:"bot,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// HTTPServer exposes the chat API, management endpoints and the web UI.
type HTTPServer struct {
	handler Handler
	opts    HTTPServerOptions
	log     *slog.Logger
	mux     *http.ServeMux
	metrics *metrics.Registry
	limiter *ratelimit.Limiter
	started time.Time

	db          *store.DB
	kb          *kb.Service
	loginLim    *ratelimit.Limiter
	keyLimiters map[int64]*ratelimit.Limiter
	oauthMu     sync.Mutex
	oauthStates map[string]oauthState

	mu  sync.Mutex
	srv *http.Server
}

// NewHTTPServer builds the API handler.
func NewHTTPServer(handler Handler, opts HTTPServerOptions) *HTTPServer {
	if opts.Listen == "" {
		opts.Listen = "127.0.0.1:8765"
	}
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = defaultHTTPMaxBodyBytes
	}
	if opts.Metrics == nil {
		opts.Metrics = metrics.Default
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s := &HTTPServer{
		handler:     handler,
		opts:        opts,
		log:         logger,
		metrics:     opts.Metrics,
		limiter:     ratelimit.New(opts.RateLimitPerMinute, opts.RateLimitBurst),
		started:     time.Now(),
		db:          opts.DB,
		kb:          opts.Knowledge,
		keyLimiters: make(map[int64]*ratelimit.Limiter),
		oauthStates: make(map[string]oauthState),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/readyz", s.handleReadyz)
	mux.HandleFunc("/metrics", s.admin(s.handleMetrics))
	mux.HandleFunc("/api/bots", s.auth(s.handleBots))
	mux.HandleFunc("/api/bots/", s.auth(s.handleBotByName))
	mux.HandleFunc("/api/workspaces", s.auth(s.handleWorkspaces))
	mux.HandleFunc("/api/workspaces/", s.auth(s.handleWorkspace))
	mux.HandleFunc("/api/sessions", s.auth(s.handleSessions))
	mux.HandleFunc("/api/sessions/", s.auth(s.handleSessionByID))
	mux.HandleFunc("/api/chat", s.auth(s.handleChat))
	mux.HandleFunc("/api/chat/stream", s.auth(s.handleChatStream))
	mux.HandleFunc("/api/reset", s.auth(s.handleReset))
	mux.HandleFunc("/api/stats", s.admin(s.handleStats))
	mux.HandleFunc("/api/usage", s.admin(s.handleUsage))
	// Accounts, API keys and billing.
	mux.HandleFunc("/api/auth/register", s.handleRegister)
	mux.HandleFunc("/api/auth/login", s.handleLogin)
	mux.HandleFunc("/api/auth/logout", s.handleLogout)
	mux.HandleFunc("/api/auth/me", s.handleMe)
	mux.HandleFunc("/api/auth/forgot-password", s.handleForgotPassword)
	mux.HandleFunc("/api/auth/reset-password", s.handleResetPassword)
	mux.HandleFunc("/api/auth/verify-email", s.handleVerifyEmail)
	mux.HandleFunc("/api/auth/resend-verification", s.auth(s.handleResendVerification))
	mux.HandleFunc("/api/auth/change-password", s.auth(s.handleChangePassword))
	mux.HandleFunc("/api/auth/sessions", s.auth(s.handleAuthSessions))
	mux.HandleFunc("/api/auth/sessions/", s.auth(s.handleAuthSessionByID))
	mux.HandleFunc("/api/auth/logout-all", s.auth(s.handleLogoutAll))
	mux.HandleFunc("/api/auth/2fa", s.auth(s.handleTwoFactor))
	mux.HandleFunc("/api/auth/2fa/", s.auth(s.handleTwoFactorAction))
	mux.HandleFunc("/api/keys", s.auth(s.handleKeys))
	mux.HandleFunc("/api/keys/", s.auth(s.handleKeyByID))
	mux.HandleFunc("/api/admin/users", s.admin(s.handleAdminUsers))
	mux.HandleFunc("/api/admin/users/", s.admin(s.handleAdminUserByID))
	mux.HandleFunc("/api/admin/audit", s.admin(s.handleAdminAudit))
	mux.HandleFunc("/api/admin/settings", s.admin(s.handleAdminSettings))
	mux.HandleFunc("/api/usage/summary", s.auth(s.handleUsageSummary))
	mux.HandleFunc("/api/usage/events", s.auth(s.handleUsageEvents))
	mux.HandleFunc("/api/pricing", s.auth(s.handlePricing))
	mux.HandleFunc("/api/pricing/", s.auth(s.handlePricingByModel))
	// Knowledge bases.
	mux.HandleFunc("/api/kb", s.auth(s.handleKB))
	mux.HandleFunc("/api/kb/", s.auth(s.handleKBByID))
	// Console notifications (SSE push) and reminders management.
	mux.HandleFunc("/api/notifications", s.auth(s.handleNotifications))
	mux.HandleFunc("/api/notifications/stream", s.auth(s.handleNotificationsStream))
	mux.HandleFunc("/api/notifications/read", s.auth(s.handleNotificationsRead))
	mux.HandleFunc("/api/notifications/", s.auth(s.handleNotificationItem))
	mux.HandleFunc("/api/channels", s.auth(s.handleChannels))
	mux.HandleFunc("/api/reminders", s.auth(s.handleReminders))
	mux.HandleFunc("/api/reminders/", s.auth(s.handleReminderByID))
	// SCIM 2.0 provisioning (bearer token auth handled in handlers).
	mux.HandleFunc("/scim/v2/ServiceProviderConfig", s.handleSCIMServiceProviderConfig)
	mux.HandleFunc("/scim/v2/Users", s.handleSCIMUsers)
	mux.HandleFunc("/scim/v2/Users/", s.handleSCIMUserByID)
	mux.HandleFunc("/scim/v2/Groups", s.handleSCIMGroups)
	// Grok-parity features: approvals, skills, routines, connectors, group
	// chat, media, teams/billing, templates and SSO.
	s.registerGrokRoutes(mux)
	// OpenAI-compatible gateway.
	mux.HandleFunc("/v1/models", s.auth(s.handleV1Models))
	mux.HandleFunc("/v1/chat/completions", s.auth(s.handleV1ChatCompletions))
	mux.HandleFunc("/v1/completions", s.auth(s.handleV1Completions))
	mux.HandleFunc("/v1/responses", s.auth(s.handleV1Responses))
	mux.HandleFunc("/v1/embeddings", s.auth(s.handleV1Embeddings))
	mux.HandleFunc("/v1/audio/transcriptions", s.auth(s.handleV1AudioTranscriptions))
	mux.HandleFunc("/v1/audio/speech", s.auth(s.handleV1AudioSpeech))
	mux.HandleFunc("/v1/images/generations", s.auth(s.handleV1ImagesGenerations))
	mux.HandleFunc("/manifest.webmanifest", s.handleManifest)
	mux.HandleFunc("/sw.js", s.handleServiceWorker)
	mux.HandleFunc("/icon.svg", s.handleIcon)
	if opts.EnableUI {
		mux.HandleFunc("/", s.handleUI)
	}
	s.mux = mux
	return s
}

// Handler returns the HTTP handler (middleware included) for tests.
func (s *HTTPServer) Handler() http.Handler { return s }

// Start listens and serves until ctx is cancelled.
func (s *HTTPServer) Start(ctx context.Context) error {
	srv := &http.Server{
		Addr:              s.opts.Listen,
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
		// WriteTimeout stays 0 because SSE streams are long-lived; handlers
		// bound their own work with contexts.
	}
	s.mu.Lock()
	s.srv = srv
	s.mu.Unlock()

	s.log.Info("http api listening", "addr", s.opts.Listen)
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown gracefully stops the server.
func (s *HTTPServer) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	srv := s.srv
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// statusWriter captures the status code and byte count while preserving
// http.Flusher and http.ResponseController support.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ServeHTTP applies security headers, CORS, request logging, metrics, rate
// limiting and panic recovery around the mux.
func (s *HTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rid := strings.TrimSpace(r.Header.Get("X-Request-Id"))
	if rid == "" {
		rid = newRequestID()
	}
	w.Header().Set("X-Request-Id", rid)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; media-src 'self' blob:; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")

	p := s.resolvePrincipal(r)
	r = withPrincipal(r, p)

	if s.applyCORS(w, r) {
		return
	}

	sw := &statusWriter{ResponseWriter: w}
	route := routeLabel(r.URL.Path)
	defer func() {
		if rec := recover(); rec != nil {
			s.log.Error("http handler panic", "panic", rec, "stack", string(debug.Stack()), "request_id", rid)
			if sw.status == 0 {
				writeError(sw, http.StatusInternalServerError, "internal server error")
			}
		}
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		dur := time.Since(start)
		httpRequests.Inc(r.Method, route, strconv.Itoa(status))
		httpDuration.Observe(dur.Seconds(), r.Method, route)
		s.log.Info("http request",
			"method", r.Method, "route", route, "status", status,
			"duration_ms", dur.Milliseconds(), "bytes", sw.bytes,
			"remote", clientIP(r), "request_id", rid)
	}()

	// CSRF defence in depth for cookie-authenticated state-changing requests.
	if p != nil && p.Source == "cookie" && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && !sameOrigin(r) {
		writeError(sw, http.StatusForbidden, "cross-origin request rejected")
		return
	}

	if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/v1/") {
		if lim, key := s.limiterFor(r, p); lim != nil {
			if ok, retry := lim.Allow(key); !ok {
				rateLimited.Inc("http")
				w.Header().Set("Retry-After", retryString(retry))
				writeError(sw, http.StatusTooManyRequests, "rate limit exceeded")
				return
			}
		}
	}
	s.mux.ServeHTTP(sw, r)
}

// limiterFor picks the per-key rate limiter when the API key has a custom RPM
// limit, otherwise the global per-user/IP limiter.
func (s *HTTPServer) limiterFor(r *http.Request, p *Principal) (*ratelimit.Limiter, string) {
	if p != nil && p.KeyID > 0 && p.KeyRPMLimit > 0 {
		s.mu.Lock()
		lim := s.keyLimiters[p.KeyID]
		if lim == nil {
			burst := p.KeyRPMLimit / 3
			if burst < 1 {
				burst = 1
			}
			lim = ratelimit.New(p.KeyRPMLimit, burst)
			s.keyLimiters[p.KeyID] = lim
		}
		s.mu.Unlock()
		return lim, "key:" + strconv.FormatInt(p.KeyID, 10)
	}
	if !s.limiter.Enabled() {
		return nil, ""
	}
	key := "ip:" + clientIP(r)
	if p != nil {
		switch {
		case p.UserID > 0:
			key = "user:" + strconv.FormatInt(p.UserID, 10)
		case p.KeyID > 0:
			key = "key:" + strconv.FormatInt(p.KeyID, 10)
		}
	}
	return s.limiter, key
}

func retryString(d time.Duration) string {
	n := int(math.Ceil(d.Seconds()))
	if n < 1 {
		n = 1
	}
	return strconv.Itoa(n)
}

func parseID(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.Contains(s, "/") {
		return 0, false
	}
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func (s *HTTPServer) applyCORS(w http.ResponseWriter, r *http.Request) bool {
	if len(s.opts.CORSOrigins) == 0 {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return false
	}
	allowed := false
	for _, o := range s.opts.CORSOrigins {
		if o != "" && strings.EqualFold(o, origin) {
			allowed = true
			break
		}
	}
	if !allowed {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Add("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-API-Key, X-Request-Id")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Max-Age", "600")
	if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

func (s *HTTPServer) clientKey(r *http.Request) string {
	if k := requestAPIKey(r); k != "" {
		return "key:" + k
	}
	return "ip:" + clientIP(r)
}

func clientIP(r *http.Request) string {
	// Honour reverse-proxy client headers (nginx / Caddy / cloud LBs) after
	// validating them, so per-IP rate limits bucket by the real client.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		for _, part := range strings.Split(xff, ",") {
			if ip := strings.TrimSpace(part); net.ParseIP(ip) != nil {
				return ip
			}
		}
	}
	if xr := strings.TrimSpace(r.Header.Get("X-Real-IP")); xr != "" && net.ParseIP(xr) != nil {
		return xr
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b[:])
}

func routeLabel(path string) string {
	switch path {
	case "/", "/healthz", "/readyz", "/metrics", "/api/bots", "/api/sessions",
		"/api/chat", "/api/chat/stream", "/api/reset", "/api/stats", "/api/usage",
		"/api/auth/register", "/api/auth/login", "/api/auth/logout", "/api/auth/me",
		"/api/keys", "/api/admin/users", "/api/admin/audit", "/api/admin/settings", "/api/usage/summary",
		"/api/usage/events", "/api/pricing", "/api/kb", "/v1/models", "/v1/chat/completions":
		return path
	}
	switch {
	case strings.HasPrefix(path, "/api/sessions/"):
		return "/api/sessions/{id}"
	case strings.HasPrefix(path, "/api/keys/"):
		return "/api/keys/{id}"
	case strings.HasPrefix(path, "/api/admin/users/"):
		return "/api/admin/users/{id}"
	case strings.HasPrefix(path, "/api/kb/"):
		return "/api/kb/{path}"
	}
	return "other"
}

type chatRequest struct {
	SessionID string   `json:"session_id"`
	Text      string   `json:"text"`
	Bot       string   `json:"bot,omitempty"`
	Images    []string `json:"images,omitempty"`
}

type resetRequest struct {
	SessionID string `json:"session_id"`
	Bot       string `json:"bot,omitempty"`
}

func (s *HTTPServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.opts.Version})
}

func (s *HTTPServer) handleReadyz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *HTTPServer) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(s.metrics.Text()))
}

func (s *HTTPServer) handleUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	files := web.Dist()
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" || name == "." {
		name = "index.html"
	}
	data, err := fs.ReadFile(files, name)
	if err != nil {
		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		// SPA fallback: unknown extension-less paths serve index.html so the
		// client-side router can handle them.
		name = "index.html"
		data, err = fs.ReadFile(files, name)
		if err != nil {
			http.Error(w, "web console is not built", http.StatusInternalServerError)
			return
		}
	}
	switch ext := strings.ToLower(path.Ext(name)); ext {
	case ".html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
	case ".js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	case ".css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=86400")
	case ".webmanifest":
		w.Header().Set("Content-Type", "application/manifest+json")
	default:
		if ct := mime.TypeByExtension(ext); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(data)
}

// handleChannels lists the configured chat channels (read-only; secrets are
// never exposed). Configuration lives in config.json.
func (s *HTTPServer) handleChannels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	out := make([]ChannelInfo, 0, len(s.opts.Channels))
	for _, c := range s.opts.Channels {
		if strings.HasPrefix(c.Endpoint, "/") {
			c.Endpoint = s.publicBase(r) + c.Endpoint
		}
		out = append(out, c)
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": out})
}

func (s *HTTPServer) handleBots(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		var bots []BotInfo
		if bl, ok := s.handler.(BotLister); ok {
			bots = bl.ListBots()
		}
		// Hide private dynamic bots from other accounts; admins/operators see all.
		p := principalFrom(r)
		dyn := s.dynamicBotNames(r.Context())
		visible := make([]BotInfo, 0, len(bots))
		for _, b := range bots {
			if !s.botVisibleTo(p, b) {
				continue
			}
			if dyn[b.Name] {
				b.Dynamic = true
			}
			visible = append(visible, b)
		}
		if visible == nil {
			visible = []BotInfo{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"bots": visible, "default_bot": s.handler.DefaultBot()})
	case http.MethodPost:
		if s.db == nil {
			writeError(w, http.StatusNotImplemented, "store is not enabled")
			return
		}
		prov, ok := s.handler.(BotProvisioner)
		if !ok {
			writeError(w, http.StatusNotImplemented, "runtime bot provisioning is not available")
			return
		}
		p := principalFrom(r)
		var req BotSpec
		if !s.decodeJSON(w, r, &req) {
			return
		}
		req.Name = strings.TrimSpace(req.Name)
		if req.Name == "" {
			writeError(w, http.StatusBadRequest, "name is required")
			return
		}
		if err := s.checkQuota(r.Context(), p); err != nil {
			msg, status := userFacingError(err)
			writeError(w, status, msg)
			return
		}
		if p != nil && p.UserID > 0 && !isOperator(p) {
			if list, err := s.db.ListDynamicBots(r.Context()); err == nil {
				owned := 0
				for _, d := range list {
					if d.OwnerID == p.UserID {
						owned++
					}
				}
				if owned >= maxDynamicBotsPerUser {
					writeError(w, http.StatusForbidden, "dynamic bot limit reached")
					return
				}
			}
		}
		req.OwnerID = ownerIDOf(p)
		name, err := prov.ProvisionBot(r.Context(), req)
		if err != nil {
			s.log.Warn("create bot failed", "bot", req.Name, "err", err)
			msg := err.Error()
			switch {
			case strings.Contains(msg, "already exists"):
				writeError(w, http.StatusConflict, "a bot with this name already exists")
			case strings.Contains(msg, "invalid bot name"):
				writeError(w, http.StatusBadRequest, "invalid bot name (use lowercase letters, digits and dashes)")
			default:
				writeError(w, http.StatusInternalServerError, "failed to create bot")
			}
			return
		}
		s.audit(r, p, "bot.create", "bot:"+name, "")
		writeJSON(w, http.StatusCreated, map[string]any{"bot": name})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// dynamicBotNames returns the set of runtime-provisioned bot names.
func (s *HTTPServer) dynamicBotNames(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	if s.db == nil {
		return out
	}
	list, err := s.db.ListDynamicBots(ctx)
	if err != nil {
		return out
	}
	for _, d := range list {
		out[d.Name] = true
	}
	return out
}

// BotRemover is optionally implemented by handlers that can unregister a bot
// at runtime (the bot manager qualifies).
type BotRemover interface {
	Remove(name string) bool
}

// BotUpdater is optionally implemented by handlers that can rebuild a runtime
// bot from an updated spec (the bot manager qualifies).
type BotUpdater interface {
	UpdateBot(ctx context.Context, spec BotSpec) (string, error)
}

// handleBotByName serves one bot: GET metadata (+spec for dynamic bots),
// PATCH/PUT updates a dynamic bot's spec, DELETE uninstalls it.
func (s *HTTPServer) handleBotByName(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/bots/"), "/")
	if rest == "" || strings.Contains(rest, "/") {
		writeError(w, http.StatusNotFound, "bot not found")
		return
	}
	p := principalFrom(r)
	var (
		info    BotInfo
		hasInfo bool
	)
	if bl, isLister := s.handler.(BotLister); isLister {
		for _, item := range bl.ListBots() {
			if item.Name == rest {
				info, hasInfo = item, true
				break
			}
		}
	} else {
		info, hasInfo = BotInfo{Name: rest}, true
	}
	var dyn *store.DynamicBot
	if s.db != nil {
		if d, err := s.db.DynamicBotByName(r.Context(), rest); err == nil {
			dyn = d
			info.Dynamic = true
		}
	}
	switch r.Method {
	case http.MethodGet:
		if !hasInfo {
			writeError(w, http.StatusNotFound, "bot not found")
			return
		}
		if !s.botVisibleTo(p, info) {
			writeError(w, http.StatusForbidden, "not allowed to access this bot")
			return
		}
		resp := map[string]any{"bot": info}
		if dyn != nil {
			var spec BotSpec
			if err := json.Unmarshal([]byte(dyn.Spec), &spec); err == nil {
				resp["spec"] = spec
			}
		}
		writeJSON(w, http.StatusOK, resp)
	case http.MethodPatch, http.MethodPut:
		if s.db == nil {
			writeError(w, http.StatusNotImplemented, "store is not enabled")
			return
		}
		if dyn == nil {
			if hasInfo {
				writeError(w, http.StatusBadRequest, "static bots are configured in config.json and cannot be edited from the console")
			} else {
				writeError(w, http.StatusNotFound, "bot not found")
			}
			return
		}
		if !s.canManage(p, dyn.OwnerID) {
			writeError(w, http.StatusForbidden, "not allowed to edit this bot")
			return
		}
		upd, ok := s.handler.(BotUpdater)
		if !ok {
			writeError(w, http.StatusNotImplemented, "runtime bot editing is not available")
			return
		}
		var existing BotSpec
		if strings.TrimSpace(dyn.Spec) != "" {
			_ = json.Unmarshal([]byte(dyn.Spec), &existing)
		}
		var req struct {
			DisplayName    *string   `json:"display_name"`
			Prompt         *string   `json:"prompt"`
			Model          *string   `json:"model"`
			Tools          *[]string `json:"tools"`
			Skills         *[]string `json:"skills"`
			MCPServers     *[]string `json:"mcp_servers"`
			KnowledgeBases *[]string `json:"knowledge_bases"`
			Connectors     *[]string `json:"connectors"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		if req.DisplayName != nil {
			existing.DisplayName = strings.TrimSpace(*req.DisplayName)
		}
		if req.Prompt != nil {
			existing.Prompt = *req.Prompt
		}
		if req.Model != nil {
			existing.Model = strings.TrimSpace(*req.Model)
		}
		if req.Tools != nil {
			existing.Tools = *req.Tools
		}
		if req.Skills != nil {
			existing.Skills = *req.Skills
		}
		if req.MCPServers != nil {
			existing.MCPServers = *req.MCPServers
		}
		if req.KnowledgeBases != nil {
			existing.KnowledgeBases = *req.KnowledgeBases
		}
		if req.Connectors != nil {
			existing.Connectors = *req.Connectors
		}
		existing.Name = rest
		existing.OwnerID = dyn.OwnerID
		if _, err := upd.UpdateBot(r.Context(), existing); err != nil {
			s.log.Warn("update bot failed", "bot", rest, "err", err)
			writeError(w, http.StatusInternalServerError, "failed to update bot")
			return
		}
		s.audit(r, p, "bot.update", "bot:"+rest, "")
		writeJSON(w, http.StatusOK, map[string]any{"bot": rest, "spec": existing})
	case http.MethodDelete:
		if s.db == nil {
			writeError(w, http.StatusNotImplemented, "store is not enabled")
			return
		}
		if dyn == nil {
			writeError(w, http.StatusNotFound, "dynamic bot not found")
			return
		}
		if !s.canManage(p, dyn.OwnerID) {
			writeError(w, http.StatusForbidden, "not allowed to uninstall this bot")
			return
		}
		remover, ok := s.handler.(BotRemover)
		if !ok {
			writeError(w, http.StatusNotImplemented, "runtime bot removal is not available")
			return
		}
		removed := remover.Remove(rest)
		if err := s.db.DeleteDynamicBot(r.Context(), rest); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to uninstall bot")
			return
		}
		s.audit(r, p, "bot.remove", "bot:"+rest, "")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bot": rest, "removed": removed})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// SessionPager is optionally implemented by handlers that can page session
// metadata in the data layer instead of loading every conversation.
type SessionPager interface {
	ListSessionsPage(botName, prefix string, limit, offset int) ([]SessionSummary, int, error)
}

// SessionSearcher is optionally implemented by handlers that can filter
// sessions by title text across the whole history (not just one page).
type SessionSearcher interface {
	SearchSessionsPage(botName, prefix, query string, limit, offset int) ([]SessionSummary, int, error)
}

// SessionRenamer is optionally implemented by handlers that can rename a
// stored conversation.
type SessionRenamer interface {
	SetSessionTitle(botName, sessionID, title string) error
}

func (s *HTTPServer) handleSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	limit, offset := 50, 0
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		if n > maxSessionsPageSize {
			n = maxSessionsPageSize
		}
		limit = n
	}
	if v := strings.TrimSpace(q.Get("offset")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "offset must be a non-negative integer")
			return
		}
		offset = n
	}
	// Accounts only see their own conversation namespace. Anonymous and static
	// API key principals keep full visibility (single-operator mode), and an
	// administrator account may opt into every namespace with all=1.
	p := principalFrom(r)
	prefix, scoped := sessionScope(p)
	showAll := scoped && p.IsAdmin() && q.Get("all") == "1"
	filterPrefix := ""
	if scoped && !showAll {
		filterPrefix = prefix
	}
	bot := strings.TrimSpace(q.Get("bot"))
	search := strings.TrimSpace(q.Get("q"))
	page := []SessionSummary{}
	total := 0
	if search != "" {
		if ss, ok := s.handler.(SessionSearcher); ok {
			list, n, err := ss.SearchSessionsPage(bot, filterPrefix, search, limit, offset)
			if err != nil {
				msg, status := userFacingError(err)
				s.log.Error("search sessions failed", "err", err)
				writeError(w, status, msg)
				return
			}
			if list == nil {
				list = []SessionSummary{}
			}
			writeJSON(w, http.StatusOK, map[string]any{"sessions": list, "total": n, "limit": limit, "offset": offset})
			return
		}
	}
	if sp, ok := s.handler.(SessionPager); ok {
		list, n, err := sp.ListSessionsPage(bot, filterPrefix, limit, offset)
		if err != nil {
			msg, status := userFacingError(err)
			s.log.Error("list sessions failed", "err", err)
			writeError(w, status, msg)
			return
		}
		if list != nil {
			page = list
		}
		total = n
		writeJSON(w, http.StatusOK, map[string]any{"sessions": page, "total": total, "limit": limit, "offset": offset})
		return
	}
	var sessions []SessionSummary
	if sl, ok := s.handler.(SessionLister); ok {
		list, err := sl.ListSessions(bot)
		if err != nil {
			msg, status := userFacingError(err)
			s.log.Error("list sessions failed", "err", err)
			writeError(w, status, msg)
			return
		}
		sessions = list
	}
	if filterPrefix != "" {
		owned := make([]SessionSummary, 0, len(sessions))
		for _, s := range sessions {
			if strings.HasPrefix(s.ID, filterPrefix) {
				owned = append(owned, s)
			}
		}
		sessions = owned
	}
	if sessions == nil {
		sessions = []SessionSummary{}
	}
	total = len(sessions)
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		page = sessions[offset:end]
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": page, "total": total, "limit": limit, "offset": offset})
}

// handleSessionByID serves GET (read one conversation) and DELETE (clear one
// conversation) on /api/sessions/{id}.
func (s *HTTPServer) handleSessionByID(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/sessions/")
	id = strings.TrimSpace(id)
	if id == "" || strings.Contains(id, "/") {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	bot := s.resolveBotName(r.URL.Query().Get("bot"))
	p := principalFrom(r)
	prefix, scoped := sessionScope(p)
	if scoped && !p.IsAdmin() && !strings.HasPrefix(id, prefix) {
		writeError(w, http.StatusForbidden, "session belongs to another user")
		return
	}
	switch r.Method {
	case http.MethodGet:
		sr, ok := s.handler.(SessionReader)
		if !ok {
			writeError(w, http.StatusNotFound, "session not found")
			return
		}
		detail, err := sr.GetSession(bot, id)
		if err != nil {
			msg, status := userFacingError(err)
			writeError(w, status, msg)
			return
		}
		if detail == nil || len(detail.Messages) == 0 {
			writeError(w, http.StatusNotFound, "session not found")
			return
		}
		writeJSON(w, http.StatusOK, detail)
	case http.MethodPatch, http.MethodPut:
		ren, ok := s.handler.(SessionRenamer)
		if !ok {
			writeError(w, http.StatusNotImplemented, "session renaming is not available")
			return
		}
		var req struct {
			Title string `json:"title"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		title := strings.TrimSpace(req.Title)
		if len([]rune(title)) > 120 {
			writeError(w, http.StatusBadRequest, "title is too long (max 120 characters)")
			return
		}
		if err := ren.SetSessionTitle(bot, id, title); err != nil {
			if errors.Is(err, session.ErrNotFound) {
				writeError(w, http.StatusNotFound, "session not found")
				return
			}
			msg, status := userFacingError(err)
			s.log.Error("rename session failed", "session", id, "err", err)
			writeError(w, status, msg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "title": title})
	case http.MethodDelete:
		if err := s.handler.Reset(r.Context(), bot, id); err != nil {
			msg, status := userFacingError(err)
			s.log.Error("delete session failed", "session", id, "err", err)
			writeError(w, status, msg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	stats := map[string]any{
		"version":            s.opts.Version,
		"started_at":         s.started.UTC().Format(time.RFC3339),
		"uptime_seconds":     int64(time.Since(s.started).Seconds()),
		"goroutines":         runtime.NumGoroutine(),
		"memory_alloc_bytes": mem.Alloc,
		"memory_sys_bytes":   mem.Sys,
		"metrics":            s.metrics.Snapshot(),
	}
	if bl, ok := s.handler.(BotLister); ok {
		bots := bl.ListBots()
		stats["bots"] = len(bots)
	}
	if ur, ok := s.handler.(UsageReporter); ok {
		if usage, err := ur.Usage(""); err == nil {
			stats["usage"] = usage
		}
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *HTTPServer) handleUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	usage := []UsageInfo{}
	if ur, ok := s.handler.(UsageReporter); ok {
		bot := strings.TrimSpace(r.URL.Query().Get("bot"))
		list, err := ur.Usage(bot)
		if err != nil {
			msg, status := userFacingError(err)
			writeError(w, status, msg)
			return
		}
		if list != nil {
			usage = list
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"usage": usage})
}

func (s *HTTPServer) decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	return s.decodeJSONLimit(w, r, dst, s.opts.MaxBodyBytes)
}

func (s *HTTPServer) decodeJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(dst)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid json body")
		return false
	}
	return true
}

func (s *HTTPServer) decodeChat(w http.ResponseWriter, r *http.Request) (chatRequest, bool) {
	var req chatRequest
	if !s.decodeJSON(w, r, &req) {
		return req, false
	}
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" && len(req.Images) == 0 {
		writeError(w, http.StatusBadRequest, "text or images is required")
		return req, false
	}
	return req, true
}

func (s *HTTPServer) resolveBotName(reqBot string) string {
	if bot := strings.TrimSpace(reqBot); bot != "" {
		return bot
	}
	if s.opts.BotName != "" {
		return s.opts.BotName
	}
	return s.handler.DefaultBot()
}

// canUseBot reports whether the caller may chat with botName. Statically
// configured bots and shared (owner 0) dynamic bots are open to every account;
// a private dynamic bot is only usable by its owner and administrators.
func (s *HTTPServer) canUseBot(r *http.Request, botName string) bool {
	p := principalFrom(r)
	if p == nil || p.IsAdmin() || p.Source == "static" || p.Source == "anonymous" || p.UserID <= 0 || s.db == nil {
		return true
	}
	d, err := s.db.DynamicBotByName(r.Context(), botName)
	if err != nil {
		return true
	}
	return d.OwnerID == 0 || d.OwnerID == p.UserID
}

// botAllowed reports whether botName exists and the caller may use it.
func (s *HTTPServer) botAllowed(r *http.Request, botName string) bool {
	botName = strings.TrimSpace(botName)
	if botName == "" || !s.canUseBot(r, botName) {
		return false
	}
	if bl, ok := s.handler.(BotLister); ok {
		for _, b := range bl.ListBots() {
			if b.Name == botName {
				return true
			}
		}
		return false
	}
	return true
}

// operatorPrincipal reports admin / single-operator principals that may act
// across accounts (usage views, approvals, routine delivery, events).
func isOperator(p *Principal) bool {
	return p != nil && (p.IsAdmin() || p.Source == "static" || p.Source == "anonymous")
}

// convIDFor namespaces API conversations per registered user so two accounts
// reusing "default" never share history. Anonymous/static callers keep the
// historical "http:<session>" namespace.
// sessionScope returns the conversation-id prefix owned by p. When scoped is
// false the principal is an anonymous or static-key operator, which sees every
// session (legacy single-operator behavior).
func sessionScope(p *Principal) (prefix string, scoped bool) {
	if p != nil && p.UserID > 0 {
		return fmt.Sprintf("http:u%d:", p.UserID), true
	}
	return "http:", false
}

func (s *HTTPServer) convIDFor(p *Principal, sessionID string) string {
	if p != nil && p.UserID > 0 {
		return fmt.Sprintf("http:u%d:%s", p.UserID, sessionID)
	}
	return "http:" + sessionID
}

func (s *HTTPServer) chatTurnContext(r *http.Request, botName, sessionID, convID string) context.Context {
	p := principalFrom(r)
	turn := tool.Turn{
		BotName:   botName,
		Platform:  "http",
		ChannelID: sessionID,
		ConvID:    convID,
		RequestID: r.Header.Get("X-Request-Id"),
	}
	if p != nil {
		turn.AccountUserID = p.UserID
		turn.APIKeyID = p.KeyID
		if p.UserID > 0 {
			turn.UserID = strconv.FormatInt(p.UserID, 10)
		}
	}
	return tool.WithTurn(r.Context(), turn)
}

func (s *HTTPServer) handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	req, ok := s.decodeChat(w, r)
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		sessionID = "default"
	}
	botName := s.resolveBotName(req.Bot)
	if !s.canUseBot(r, botName) {
		writeError(w, http.StatusForbidden, "not allowed to use this bot")
		return
	}
	p := principalFrom(r)
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeError(w, status, msg)
		return
	}
	convID := s.convIDFor(p, sessionID)
	turnCtx := s.chatTurnContext(r, botName, sessionID, convID)

	var (
		reply string
		err   error
	)
	if len(req.Images) > 0 {
		if ih, ok := s.handler.(ImageStreamingHandler); ok {
			reply, err = ih.ReplyStreamImages(turnCtx, botName, convID, req.Text, req.Images, nil)
		} else {
			err = errs.E(errs.BadRequest, "image input is not supported by this handler")
		}
	} else {
		reply, err = s.handler.Reply(turnCtx, botName, convID, req.Text)
	}
	if err != nil {
		msg, status := userFacingError(err)
		s.log.Error("http chat failed", "session", sessionID, "err", err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"reply": reply})
}

func (s *HTTPServer) handleChatStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	sh, ok := s.handler.(StreamingHandler)
	if !ok {
		writeError(w, http.StatusNotImplemented, "streaming not supported")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported by server")
		return
	}
	req, ok := s.decodeChat(w, r)
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		sessionID = "default"
	}
	botName := s.resolveBotName(req.Bot)
	if !s.canUseBot(r, botName) {
		writeError(w, http.StatusForbidden, "not allowed to use this bot")
		return
	}
	p := principalFrom(r)
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeError(w, status, msg)
		return
	}
	convID := s.convIDFor(p, sessionID)
	turnCtx := s.chatTurnContext(r, botName, sessionID, convID)

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	writeSSE := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}

	var (
		reply string
		err   error
	)
	if len(req.Images) > 0 {
		if ih, ok := s.handler.(ImageStreamingHandler); ok {
			reply, err = ih.ReplyStreamImages(turnCtx, botName, convID, req.Text, req.Images, func(delta string) {
				writeSSE(map[string]string{"delta": delta})
			})
		} else {
			err = errs.E(errs.BadRequest, "image input is not supported by this handler")
		}
	} else {
		reply, err = sh.ReplyStream(turnCtx, botName, convID, req.Text, func(delta string) {
			writeSSE(map[string]string{"delta": delta})
		})
	}
	if err != nil {
		msg, _ := userFacingError(err)
		s.log.Error("http chat stream failed", "session", sessionID, "err", err)
		writeSSE(map[string]string{"error": msg})
		return
	}
	writeSSE(map[string]any{"done": true, "reply": reply})
}

func (s *HTTPServer) handleReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req resetRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		sessionID = "default"
	}
	botName := s.resolveBotName(req.Bot)
	if !s.canUseBot(r, botName) {
		writeError(w, http.StatusForbidden, "not allowed to use this bot")
		return
	}
	convID := s.convIDFor(principalFrom(r), sessionID)
	if err := s.handler.Reset(r.Context(), botName, convID); err != nil {
		msg, status := userFacingError(err)
		s.log.Error("http reset failed", "session", sessionID, "err", err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func requestAPIKey(r *http.Request) string {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	if h := r.Header.Get("X-API-Key"); h != "" {
		return strings.TrimSpace(h)
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
