package tool

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/magicwubiao/magic-bot/internal/schedule"
)

// Options configures the built-in toolset for one bot.
type Options struct {
	BotName        string
	MemoryFile     string
	Scheduler      *schedule.Scheduler
	Logger         *slog.Logger
	SearchEndpoint string
	// Allow restricts the toolset to the listed names (case-insensitive).
	// Empty means all built-in tools. Names that match nothing yield no tools.
	Allow []string
	// HTTPClient overrides the client used by web tools (tests).
	HTTPClient *http.Client
	// AllowPrivateHosts lets web_fetch/web_search reach private, loopback and
	// reserved addresses (intranet pages or a self-hosted search endpoint).
	// Disabled by default to prevent SSRF.
	AllowPrivateHosts bool
}

// ForBot builds the tool registry for one bot.
func ForBot(opts Options) *Registry {
	reg := NewRegistry(opts.Logger)

	client := opts.HTTPClient
	if client == nil {
		client = NewSafeHTTPClient(webFetchTimeout, opts.AllowPrivateHosts)
	}
	reg.Register(WebFetchTool(client))
	reg.Register(WebSearchTool(client, opts.SearchEndpoint))
	reg.Register(TimeTool())
	reg.Register(CalcTool())
	if strings.TrimSpace(opts.MemoryFile) != "" {
		for _, t := range MemoryTools(opts.MemoryFile) {
			reg.Register(t)
		}
	}
	for _, t := range RemindTools(opts.Scheduler) {
		reg.Register(t)
	}

	return Filter(reg, opts.Allow)
}

// Filter returns a registry containing only the allowed tools. An empty allow
// list keeps everything.
func Filter(reg *Registry, allow []string) *Registry {
	if len(allow) == 0 {
		return reg
	}
	want := make(map[string]struct{}, len(allow))
	for _, n := range allow {
		if n = strings.ToLower(strings.TrimSpace(n)); n != "" {
			want[n] = struct{}{}
		}
	}
	out := NewRegistry(reg.log)
	for _, n := range reg.Names() {
		if _, ok := want[strings.ToLower(n)]; ok {
			if t, ok := reg.Lookup(n); ok {
				out.Register(t)
			}
		}
	}
	return out
}
