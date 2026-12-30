package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestStartSSELegacyTransport(t *testing.T) {
	// All writes to the SSE response happen in the /sse handler goroutine;
	// async responders only enqueue payloads on this channel.
	sendCh := make(chan string, 32)
	send := func(payload string) {
		select {
		case sendCh <- payload:
		default:
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "event: endpoint\ndata: /messages?session=test\n\n")
		f.Flush()
		for {
			select {
			case payload := <-sendCh:
				if _, err := fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload); err != nil {
					return
				}
				f.Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/messages", func(w http.ResponseWriter, r *http.Request) {
		var req rpcMessage
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": protocolVersion, "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{"name": "echo", "description": "echo text", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("%v", p.Arguments["text"])}}}
		default:
			result = map[string]any{}
		}
		// Respond asynchronously over the SSE stream.
		go func(id json.RawMessage, res any) {
			raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": res})
			send(string(raw))
		}(req.ID, result)
		w.WriteHeader(http.StatusAccepted)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := StartSSE(ctx, "legacy", Options{URL: srv.URL + "/sse", Transport: "sse"})
	if err != nil {
		t.Fatalf("StartSSE: %v", err)
	}
	defer c.Close()
	tools := c.Tools()
	if len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("tools = %+v", tools)
	}
	out, err := c.CallTool(ctx, "echo", json.RawMessage(`{"text":"hello"}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if out != "hello" {
		t.Fatalf("CallTool out = %q", out)
	}
}
