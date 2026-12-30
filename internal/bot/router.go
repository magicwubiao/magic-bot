package bot

import (
	"strings"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/llm"
)

// RouteInput describes the task used to pick a model.
type RouteInput struct {
	Text      string
	HasImages bool
	HasTools  bool
}

// Router resolves routing rules and fallbacks to concrete clients/models.
type Router struct {
	rules     []config.RoutingRule
	fallbacks []string
	providers map[string]ProviderInfo
}

// NewRouter builds a router from configuration and registered providers.
func NewRouter(cfg config.RoutingConfig, providers map[string]ProviderInfo) *Router {
	return &Router{rules: cfg.Rules, fallbacks: cfg.Fallbacks, providers: providers}
}

type candidate struct {
	Client llm.Client
	Model  string
	Spec   string
}

// Resolve maps a "<provider>/<model>" or "<provider>" spec to a client/model.
func (r *Router) Resolve(spec string) (llm.Client, string, bool) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, "", false
	}
	if prov, model, ok := strings.Cut(spec, "/"); ok {
		if p, exists := r.providers[prov]; exists && model != "" {
			return p.Client, model, true
		}
	}
	if p, ok := r.providers[spec]; ok {
		return p.Client, p.DefaultModel, true
	}
	for _, p := range r.providers {
		if p.DefaultModel == spec {
			return p.Client, spec, true
		}
	}
	return nil, "", false
}

// Candidates returns the ordered model attempts for a turn: matching rules,
// then configured fallbacks, then the bot's default.
func (r *Router) Candidates(in RouteInput, defaultClient llm.Client, defaultModel string) []candidate {
	var specs []string
	seen := map[string]bool{}
	add := func(spec string, client llm.Client, model string) {
		key := model
		if key == "" {
			key = spec
		}
		if client == nil || seen[key] {
			return
		}
		seen[key] = true
		specs = append(specs, spec)
		if spec == "" {
			// default candidate marker
			specs[len(specs)-1] = "\x00default"
		}
	}
	if r != nil {
		lower := strings.ToLower(in.Text)
		for _, rule := range r.rules {
			if !matchRule(rule.Match, lower, in) {
				continue
			}
			if c, m, ok := r.Resolve(rule.Model); ok {
				add(rule.Model, c, m)
			}
		}
		for _, spec := range r.fallbacks {
			if c, m, ok := r.Resolve(spec); ok {
				add(spec, c, m)
			}
		}
	}
	if defaultClient != nil {
		add("", defaultClient, defaultModel)
	}
	out := make([]candidate, 0, len(specs))
	for _, spec := range specs {
		if spec == "\x00default" {
			out = append(out, candidate{Client: defaultClient, Model: defaultModel, Spec: "default"})
			continue
		}
		c, m, ok := r.Resolve(spec)
		if ok {
			out = append(out, candidate{Client: c, Model: m, Spec: spec})
		}
	}
	return out
}

func matchRule(m config.RoutingMatch, lowerText string, in RouteInput) bool {
	if m.HasTools != nil && *m.HasTools != in.HasTools {
		return false
	}
	if m.HasImages != nil && *m.HasImages != in.HasImages {
		return false
	}
	n := len([]rune(in.Text))
	if m.MinChars > 0 && n < m.MinChars {
		return false
	}
	if m.MaxChars > 0 && n > m.MaxChars {
		return false
	}
	if len(m.Keywords) > 0 {
		hit := false
		for _, k := range m.Keywords {
			if k != "" && strings.Contains(lowerText, strings.ToLower(k)) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}
