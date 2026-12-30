package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// TestHelperProcess acts as a tiny MCP stdio server when invoked by the
// tests (GO_WANT_MCP_HELPER=1).
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_MCP_HELPER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": rawID(req.ID), "result": map[string]any{
				"protocolVersion": protocolVersion, "capabilities": map[string]any{},
				"serverInfo": map[string]any{"name": "fake", "version": "1.0"},
			}})
		case "notifications/initialized":
			// notification: no response
		case "tools/list":
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": rawID(req.ID), "result": map[string]any{
				"tools": []map[string]any{
					{"name": "echo", "description": "Echo text", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}},
					{"name": "fail", "description": "Always fails", "inputSchema": map[string]any{"type": "object"}},
					{"name": "add", "description": "Add numbers", "inputSchema": map[string]any{"type": "object"}},
				},
			}})
		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			switch p.Name {
			case "echo":
				var a struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal(p.Arguments, &a)
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": rawID(req.ID), "result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "echo:" + a.Text}},
				}})
			case "fail":
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": rawID(req.ID), "result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "boom"}}, "isError": true,
				}})
			case "add":
				var a struct {
					A float64 `json:"a"`
					B float64 `json:"b"`
				}
				_ = json.Unmarshal(p.Arguments, &a)
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": rawID(req.ID), "result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": jsonNumber(a.A + a.B)}},
				}})
			default:
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": rawID(req.ID), "error": map[string]any{"code": -32601, "message": "unknown tool"}})
			}
		default:
			if len(req.ID) > 0 && string(req.ID) != "null" {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": rawID(req.ID), "error": map[string]any{"code": -32601, "message": "unknown method"}})
			}
		}
	}
	os.Exit(0)
}

func rawID(id json.RawMessage) json.RawMessage { return id }

func jsonNumber(f float64) string {
	b, _ := json.Marshal(f)
	return string(b)
}

func helperEnv(extra ...string) map[string]string {
	m := map[string]string{"GO_WANT_MCP_HELPER": "1"}
	for _, kv := range extra {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func startHelper(t *testing.T, env ...string) *Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client, err := Start(ctx, "fake", Options{
		Command: os.Args[0],
		Args:    []string{"-test.run=TestHelperProcess", "--"},
		Env:     helperEnv(env...),
	})
	if err != nil {
		t.Fatalf("start helper: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestClientInitializeListCall(t *testing.T) {
	c := startHelper(t)
	tools := c.Tools()
	if len(tools) != 3 || tools[0].Name != "echo" || tools[0].Description != "Echo text" {
		t.Fatalf("tools = %+v", tools)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := c.CallTool(ctx, "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil || out != "echo:hi" {
		t.Fatalf("echo = %q err=%v", out, err)
	}
	out, err = c.CallTool(ctx, "add", json.RawMessage(`{"a":2,"b":3}`))
	if err != nil || out != "5" {
		t.Fatalf("add = %q err=%v", out, err)
	}
	if _, err := c.CallTool(ctx, "fail", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("fail err = %v", err)
	}
	if _, err := c.CallTool(ctx, "nope", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("unknown tool err = %v", err)
	}
}

func TestManagerToolsAndAdapters(t *testing.T) {
	m := NewManager(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := m.Connect(ctx, "fake", Options{
		Command: os.Args[0],
		Args:    []string{"-test.run=TestHelperProcess", "--"},
		Env:     helperEnv(),
	}); err != nil {
		t.Fatal(err)
	}
	defer m.CloseAll()
	tools := m.ToolsFor([]string{"fake", "missing"})
	if len(tools) != 3 {
		t.Fatalf("tools = %d", len(tools))
	}
	names := map[string]bool{}
	for _, tl := range tools {
		names[tl.Name()] = true
	}
	if !names["mcp_fake_echo"] || !names["mcp_fake_add"] {
		t.Fatalf("names = %v", names)
	}
	var echo interface {
		Execute(context.Context, json.RawMessage) (string, error)
	}
	for _, tl := range tools {
		if tl.Name() == "mcp_fake_echo" {
			echo = tl
		}
	}
	out, err := echo.Execute(ctx, json.RawMessage(`{"text":"from-tool"}`))
	if err != nil || out != "echo:from-tool" {
		t.Fatalf("adapter = %q err=%v", out, err)
	}
}

func TestExposedToolNameSanitizeAndTruncate(t *testing.T) {
	if got := ExposedToolName("my.server", "do thing"); got != "mcp_my_server_do_thing" {
		t.Fatalf("got %q", got)
	}
	long := ExposedToolName("server", strings.Repeat("x", 100))
	if len(long) > 64 || !strings.HasPrefix(long, "mcp_server_") {
		t.Fatalf("long = %q (len %d)", long, len(long))
	}
	if ExposedToolName("a", "b") == ExposedToolName("a", "c") {
		t.Fatal("distinct tools collided")
	}
}

func TestCallCancelledByContext(t *testing.T) {
	c := startHelper(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.CallTool(ctx, "echo", json.RawMessage(`{"text":"x"}`)); err == nil {
		t.Fatal("cancelled call should fail")
	}
}
