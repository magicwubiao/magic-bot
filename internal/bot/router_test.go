package bot

import (
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/config"
)

func boolPtr(b bool) *bool { return &b }

func testRouter() (*Router, *stubClient, *stubClient) {
	c1 := &stubClient{reply: "from-c1"}
	c2 := &stubClient{reply: "from-c2"}
	r := NewRouter(config.RoutingConfig{
		Rules: []config.RoutingRule{
			{Match: config.RoutingMatch{Keywords: []string{"代码", "code"}}, Model: "fast/coder"},
			{Match: config.RoutingMatch{HasImages: boolPtr(true)}, Model: "vision"},
			{Match: config.RoutingMatch{MinChars: 50}, Model: "big/planner"},
			{Match: config.RoutingMatch{HasTools: boolPtr(true)}, Model: "slow"},
		},
		Fallbacks: []string{"big/backup"},
	}, map[string]ProviderInfo{
		"default": {Name: "default", DefaultModel: "m-default", Client: c1},
		"fast":    {Name: "fast", DefaultModel: "m-fast", Client: c2},
		"vision":  {Name: "vision", DefaultModel: "m-vision", Client: c2},
		"big":     {Name: "big", DefaultModel: "m-big", Client: c1},
		"slow":    {Name: "slow", DefaultModel: "m-slow", Client: c1},
	})
	return r, c1, c2
}

func TestRouterResolve(t *testing.T) {
	r, c1, c2 := testRouter()
	cases := []struct {
		spec  string
		model string
		cl    *stubClient
	}{
		{"fast/coder", "coder", c2},
		{"default", "m-default", c1},
		{"m-big", "m-big", c1},
		{"", "", nil},
		{"nope", "", nil},
		{"nope/model", "", nil},
	}
	for _, c := range cases {
		cl, model, ok := r.Resolve(c.spec)
		if c.cl == nil {
			if ok {
				t.Errorf("Resolve(%q) unexpectedly succeeded", c.spec)
			}
			continue
		}
		if !ok || model != c.model || cl != c.cl {
			t.Errorf("Resolve(%q) = (%v, %q, %v)", c.spec, cl, model, ok)
		}
	}
}

func TestRouterCandidatesOrderAndDedup(t *testing.T) {
	r, _, c2 := testRouter()
	res := &stubClient{reply: "default"}
	got := r.Candidates(RouteInput{Text: "请帮我写一段代码", HasTools: true}, res, "m-default")
	var specs []string
	for _, c := range got {
		specs = append(specs, c.Model)
	}
	// Matching rules (coder, slow), fallback backup, then the default model.
	want := []string{"coder", "m-slow", "backup", "m-default"}
	if strings.Join(specs, ",") != strings.Join(want, ",") {
		t.Fatalf("candidates = %v, want %v", specs, want)
	}
	if got[len(got)-1].Client != res {
		t.Errorf("default candidate client mismatch")
	}

	// Image routing.
	imgs := r.Candidates(RouteInput{Text: "看图", HasImages: true}, res, "m-default")
	found := false
	for _, c := range imgs {
		if c.Model == "m-vision" && c.Client == c2 {
			found = true
		}
	}
	if !found {
		t.Errorf("image rule did not select m-vision: %+v", imgs)
	}

	// Short text without keywords → only fallback + default.
	short := r.Candidates(RouteInput{Text: "hi"}, res, "m-default")
	if len(short) != 2 || short[0].Spec != "big/backup" || short[1].Spec != "default" {
		t.Errorf("short candidates = %+v", short)
	}

	// MinChars only applies when text is long enough.
	long := r.Candidates(RouteInput{Text: strings.Repeat("长", 60)}, res, "m-default")
	if len(long) == 0 || long[0].Model != "planner" {
		t.Errorf("long candidates = %+v", long)
	}

	// A fallback identical to the default must not duplicate it.
	r2 := NewRouter(config.RoutingConfig{Fallbacks: []string{"m-default"}}, r.providers)
	dedup := r2.Candidates(RouteInput{Text: "x"}, res, "m-default")
	if len(dedup) != 1 {
		t.Errorf("dedup candidates = %+v", dedup)
	}

	// Nil router still yields the default.
	var nilRouter *Router
	only := nilRouter.Candidates(RouteInput{Text: "x"}, res, "m-default")
	if len(only) != 1 || only[0].Model != "m-default" {
		t.Errorf("nil router candidates = %+v", only)
	}
}
