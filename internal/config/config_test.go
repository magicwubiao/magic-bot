package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestLoadExpandsEnvAndAppliesDefaults(t *testing.T) {
	t.Setenv("MAGIC_TEST_KEY", "sk-test")
	t.Setenv("MAGIC_TEST_TOKEN", "tg-token")
	dir := t.TempDir()
	path := writeConfig(t, dir, `{
		"providers": {
			"deepseek": {"base_url": "https://api.deepseek.com/v1/", "api_key": "${MAGIC_TEST_KEY}", "model": "deepseek-chat"}
		},
		"bots": {
			"assistant": {"provider": "deepseek", "system_prompt": "hi"}
		},
		"gateway": {
			"telegram": {"enabled": true, "token": "${MAGIC_TEST_TOKEN}"}
		}
	}`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DefaultBot != "assistant" {
		t.Errorf("DefaultBot = %q, want assistant", cfg.DefaultBot)
	}
	if want := filepath.Join(dir, "data"); cfg.DataDir != want {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, want)
	}
	p := cfg.Providers["deepseek"]
	if p.APIKey != "sk-test" {
		t.Errorf("APIKey = %q", p.APIKey)
	}
	if p.BaseURL != "https://api.deepseek.com/v1" {
		t.Errorf("BaseURL = %q (trailing slash should be trimmed)", p.BaseURL)
	}
	if p.Type != "openai" || p.TimeoutSeconds != 120 {
		t.Errorf("provider defaults not applied: %+v", p)
	}
	b := cfg.Bots["assistant"]
	if b.Model != "deepseek-chat" {
		t.Errorf("bot model = %q, want inherited deepseek-chat", b.Model)
	}
	if b.MaxHistory != 40 {
		t.Errorf("MaxHistory = %d, want 40", b.MaxHistory)
	}
	if cfg.Gateway.Telegram.Token != "tg-token" {
		t.Errorf("telegram token = %q", cfg.Gateway.Telegram.Token)
	}
	if cfg.Gateway.HTTP.Listen != "127.0.0.1:8765" {
		t.Errorf("http listen = %q", cfg.Gateway.HTTP.Listen)
	}
}

func TestBotModelOverrideWins(t *testing.T) {
	cfg, err := Parse([]byte(`{
		"providers": {"p": {"base_url": "http://localhost:1/v1", "model": "default-model"}},
		"bots": {
			"a": {"provider": "p"},
			"b": {"provider": "p", "model": "custom-model"}
		},
		"default_bot": "a"
	}`), "")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Bots["a"].Model != "default-model" {
		t.Errorf("a.Model = %q", cfg.Bots["a"].Model)
	}
	if cfg.Bots["b"].Model != "custom-model" {
		t.Errorf("b.Model = %q", cfg.Bots["b"].Model)
	}
}

func TestValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		json    string
		wantSub string
	}{
		{
			name:    "no providers",
			json:    `{"bots": {"a": {"provider": "p"}}}`,
			wantSub: "at least one provider",
		},
		{
			name:    "no bots",
			json:    `{"providers": {"p": {"base_url": "http://x", "model": "m"}}}`,
			wantSub: "at least one bot",
		},
		{
			name:    "unknown provider",
			json:    `{"providers": {"p": {"base_url": "http://x", "model": "m"}}, "bots": {"a": {"provider": "q"}}}`,
			wantSub: `unknown provider "q"`,
		},
		{
			name:    "multiple bots without default",
			json:    `{"providers": {"p": {"base_url": "http://x", "model": "m"}}, "bots": {"a": {"provider": "p"}, "b": {"provider": "p"}}}`,
			wantSub: "default_bot is required",
		},
		{
			name:    "default bot missing",
			json:    `{"providers": {"p": {"base_url": "http://x", "model": "m"}}, "bots": {"a": {"provider": "p"}}, "default_bot": "zzz"}`,
			wantSub: `default_bot "zzz" is not defined`,
		},
		{
			name:    "telegram without token",
			json:    `{"providers": {"p": {"base_url": "http://x", "model": "m"}}, "bots": {"a": {"provider": "p"}}, "gateway": {"telegram": {"enabled": true}}}`,
			wantSub: "telegram.token is required",
		},
		{
			name:    "telegram unknown bot",
			json:    `{"providers": {"p": {"base_url": "http://x", "model": "m"}}, "bots": {"a": {"provider": "p"}}, "gateway": {"telegram": {"enabled": true, "token": "t", "bot": "nope"}}}`,
			wantSub: `gateway.telegram.bot references unknown bot "nope"`,
		},
		{
			name:    "unsupported provider type",
			json:    `{"providers": {"p": {"type": "anthropic", "base_url": "http://x", "model": "m"}}, "bots": {"a": {"provider": "p"}}}`,
			wantSub: "unsupported type",
		},
		{
			name:    "missing base url",
			json:    `{"providers": {"p": {"model": "m"}}, "bots": {"a": {"provider": "p"}}}`,
			wantSub: "requires base_url",
		},
		{
			name:    "missing model",
			json:    `{"providers": {"p": {"base_url": "http://x"}}, "bots": {"a": {"provider": "p"}}}`,
			wantSub: "requires model",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.json), "")
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nope.json")); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestV2DefaultsAndFlags(t *testing.T) {
	cfg, err := Parse([]byte(`{
		"providers": {"p": {"base_url": "http://x", "model": "m"}},
		"bots": {"a": {"provider": "p", "tools": ["web_fetch"]}},
		"gateway": {"telegram": {"enabled": true, "token": "t", "stream": false}, "http": {"enabled": true, "enable_ui": false}}
	}`), "")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	b := cfg.Bots["a"]
	if b.MaxToolRounds != 6 {
		t.Errorf("MaxToolRounds = %d, want 6", b.MaxToolRounds)
	}
	if len(b.Tools) != 1 || b.Tools[0] != "web_fetch" {
		t.Errorf("Tools = %v", b.Tools)
	}
	if cfg.Gateway.WebhookListen != "127.0.0.1:8766" {
		t.Errorf("WebhookListen = %q", cfg.Gateway.WebhookListen)
	}
	if cfg.Gateway.Telegram.StreamEnabled() {
		t.Error("telegram stream explicitly false should report disabled")
	}
	if cfg.Gateway.HTTP.UIEnabled() {
		t.Error("http ui explicitly false should report disabled")
	}

	// Defaults when the flags are omitted.
	cfg2, err := Parse([]byte(`{
		"providers": {"p": {"base_url": "http://x", "model": "m"}},
		"bots": {"a": {"provider": "p"}}
	}`), "")
	if err != nil {
		t.Fatalf("Parse defaults: %v", err)
	}
	if !cfg2.Gateway.Telegram.StreamEnabled() || !cfg2.Gateway.HTTP.UIEnabled() {
		t.Error("stream and ui should default to enabled")
	}
}

func TestV3HardeningDefaults(t *testing.T) {
	cfg, err := Parse([]byte(`{
		"providers": {"p": {"base_url": "http://x", "model": "m"}},
		"bots": {"a": {"provider": "p"}},
		"gateway": {"http": {"enabled": true, "cors_origins": ["https://app.example.com/"]}}
	}`), "")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	p := cfg.Providers["p"]
	if p.MaxRetries == nil || *p.MaxRetries != 2 || p.MaxConcurrent != 16 {
		t.Errorf("provider retry defaults = %v / %d", p.MaxRetries, p.MaxConcurrent)
	}
	b := cfg.Bots["a"]
	if b.MaxInputChars != 8000 || b.MaxContextChars != 32000 || !b.TimeInjected() {
		t.Errorf("bot defaults = %+v", b)
	}
	if cfg.Gateway.MaxConcurrentTurns != 32 || cfg.Gateway.UserRateLimitPerMinute != 30 || cfg.Gateway.TurnTimeoutSeconds != 300 {
		t.Errorf("gateway limits = %+v", cfg.Gateway)
	}
	h := cfg.Gateway.HTTP
	if h.RateLimitPerMinute != 120 || h.RateLimitBurst != 30 || h.MaxBodyBytes != 8<<20 {
		t.Errorf("http limits = %+v", h)
	}
	if len(h.CORSOrigins) != 1 || h.CORSOrigins[0] != "https://app.example.com" {
		t.Errorf("cors origins = %v", h.CORSOrigins)
	}
	if cfg.Gateway.Feishu.StreamEnabled() {
		t.Error("feishu stream should default to disabled")
	}
	if !cfg.Gateway.Slack.StreamEnabled() {
		t.Error("slack stream should default to enabled")
	}

	// Explicit negative values disable limits; max_retries is honored.
	zero, neg := 0, -1
	cfg2, err := Parse([]byte(`{
		"providers": {"p": {"base_url": "http://x", "model": "m", "max_retries": 0, "max_concurrent": -1}},
		"bots": {"a": {"provider": "p", "max_input_chars": -1, "max_context_chars": -1, "inject_time": false}},
		"gateway": {"max_concurrent_turns": -1, "user_rate_limit_per_minute": -1,
			"http": {"rate_limit_per_minute": -1, "cors_origins": []},
			"feishu": {"enabled": false, "stream": true}, "slack": {"stream": false}}
	}`), "")
	if err != nil {
		t.Fatalf("Parse explicit: %v", err)
	}
	if *cfg2.Providers["p"].MaxRetries != zero || cfg2.Providers["p"].MaxConcurrent != neg {
		t.Errorf("explicit provider settings = %+v", cfg2.Providers["p"])
	}
	if cfg2.Bots["a"].MaxInputChars != -1 || cfg2.Bots["a"].TimeInjected() {
		t.Errorf("explicit bot settings = %+v", cfg2.Bots["a"])
	}
	if cfg2.Gateway.HTTP.RateLimitPerMinute != -1 || cfg2.Gateway.UserRateLimitPerMinute != -1 || cfg2.Gateway.MaxConcurrentTurns != -1 {
		t.Errorf("explicit gateway settings = %+v", cfg2.Gateway)
	}
	if !cfg2.Gateway.Feishu.StreamEnabled() || cfg2.Gateway.Slack.StreamEnabled() {
		t.Error("explicit stream flags not honored")
	}
}

func TestMaxRetriesValidation(t *testing.T) {
	_, err := Parse([]byte(`{
		"providers": {"p": {"base_url": "http://x", "model": "m", "max_retries": 99}},
		"bots": {"a": {"provider": "p"}}
	}`), "")
	if err == nil || !strings.Contains(err.Error(), "max_retries") {
		t.Errorf("err = %v, want max_retries validation", err)
	}
}

func TestWebhookChannelValidation(t *testing.T) {
	base := `"providers": {"p": {"base_url": "http://x", "model": "m"}}, "bots": {"a": {"provider": "p"}}`
	cases := []struct {
		name, gateway, wantSub string
	}{
		{"feishu missing creds", `{"feishu": {"enabled": true}}`, "feishu requires app_id and app_secret"},
		{"feishu unknown bot", `{"feishu": {"enabled": true, "app_id": "x", "app_secret": "y", "bot": "nope"}}`, `unknown bot "nope"`},
		{"slack missing creds", `{"slack": {"enabled": true}}`, "slack requires bot_token and signing_secret"},
		{"dingtalk unknown bot", `{"dingtalk": {"enabled": true, "bot": "nope"}}`, `unknown bot "nope"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(`{`+base+`, "gateway": `+tc.gateway+`}`), "")
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantSub)
			}
		})
	}
}
