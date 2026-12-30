package tool

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestEvalExpression(t *testing.T) {
	cases := map[string]string{
		"1+2*3":         "7",
		"(1+2)*3":       "9",
		"2^10":          "1024",
		"2^3^2":         "512",
		"2^-3":          "0.125",
		"-3+5":          "2",
		"10%3":          "1",
		" 1.5 * 2 ":     "3",
		"1e3+1":         "1001",
		"((((1+2))))":   "3",
		"0-0":           "0",
		"7/2":           "3.5",
		"1+2*(3+(4-1))": "13",
	}
	for expr, want := range cases {
		got, err := evalExpression(expr)
		if err != nil {
			t.Errorf("%q: %v", expr, err)
			continue
		}
		if s := strconv.FormatFloat(got, 'g', 12, 64); s != want {
			t.Errorf("%q = %s, want %s", expr, s, want)
		}
	}

	bad := []string{"", "1/0", "5%0", "abc", "1+", "((1+2)", "1..2", "1 2", "()", "2^(1/0)", "1e999"}
	for _, expr := range bad {
		if _, err := evalExpression(expr); err == nil {
			t.Errorf("%q should fail", expr)
		}
	}
	if _, err := evalExpression(strings.Repeat("(", 100) + "1" + strings.Repeat(")", 100)); err == nil {
		t.Error("deep nesting should fail")
	}
	if _, err := evalExpression(strings.Repeat("9", 600)); err == nil {
		t.Error("overlong expression should fail")
	}
}

func TestCalcTool(t *testing.T) {
	tool := CalcTool()
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"expression":"(12+8)*3/4"}`))
	if err != nil || out != "15" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"expression":"1/0"}`)); err == nil {
		t.Error("division by zero should error")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Error("missing expression should error")
	}
}

func TestBuiltinRegistryIncludesCalculator(t *testing.T) {
	reg := ForBot(Options{})
	if _, ok := reg.Lookup("calculator"); !ok {
		t.Errorf("calculator missing from %v", reg.Names())
	}
}

func TestToolExecutionTimeout(t *testing.T) {
	reg := NewRegistry(discardLogger())
	reg.SetTimeout(20 * time.Millisecond)
	reg.Register(NewFuncTool("slow", "slow tool", json.RawMessage(`{"type":"object"}`), func(ctx context.Context, _ json.RawMessage) (string, error) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
			return "done", nil
		}
	}))
	start := time.Now()
	out := reg.Execute(context.Background(), "slow", nil)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("timeout not enforced: %v", elapsed)
	}
	if !strings.HasPrefix(out, "error:") || !strings.Contains(out, "timed out") {
		t.Errorf("out = %q", out)
	}

	// A tool that ignores ctx and returns late is also reported as timeout.
	reg.Register(NewFuncTool("stubborn", "ignores ctx", json.RawMessage(`{"type":"object"}`), func(context.Context, json.RawMessage) (string, error) {
		time.Sleep(40 * time.Millisecond)
		return "late result", nil
	}))
	if out := reg.Execute(context.Background(), "stubborn", nil); !strings.Contains(out, "timed out") {
		t.Errorf("stubborn out = %q", out)
	}
}
