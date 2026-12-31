package bot

import (
	"context"
	"strings"
	"testing"
)

func TestGroupStreamScopeIsolationAndReset(t *testing.T) {
	m := NewManager("alpha")
	alpha, _ := namedBot(t, "alpha", "alpha reply")
	beta, _ := namedBot(t, "beta", "beta reply")
	m.Add(alpha)
	m.Add(beta)

	// Streaming emits the bot header as a delta and returns the combined reply.
	var deltas []string
	out, err := m.GroupReplyStream(context.Background(), "u1", "g1", []string{"alpha"}, "hello one", func(d string) {
		deltas = append(deltas, d)
	})
	if err != nil {
		t.Fatalf("GroupReplyStream: %v", err)
	}
	if !strings.Contains(out, "**alpha**") || !strings.Contains(out, "alpha reply") {
		t.Errorf("reply = %q", out)
	}
	if len(deltas) == 0 || strings.Join(deltas, "") == "" {
		t.Errorf("deltas = %v", deltas)
	}

	// Another scope reusing the same group id gets a separate conversation.
	if _, err := m.GroupReplyStream(context.Background(), "u2", "g1", []string{"alpha"}, "hello two", nil); err != nil {
		t.Fatalf("GroupReplyStream u2: %v", err)
	}

	h1, err := m.GroupHistory("u1", "g1")
	if err != nil {
		t.Fatalf("GroupHistory u1: %v", err)
	}
	if len(h1) != 2 || h1[0].Content != "hello one" || !strings.Contains(h1[1].Content, "alpha reply") {
		t.Fatalf("u1 history = %+v", h1)
	}
	for _, msg := range h1 {
		if strings.Contains(msg.Content, "hello two") {
			t.Fatalf("u1 history leaked u2 message: %+v", h1)
		}
	}
	h2, err := m.GroupHistory("u2", "g1")
	if err != nil {
		t.Fatalf("GroupHistory u2: %v", err)
	}
	if len(h2) != 2 || h2[0].Content != "hello two" {
		t.Fatalf("u2 history = %+v", h2)
	}
	for _, msg := range h2 {
		if strings.Contains(msg.Content, "hello one") {
			t.Fatalf("u2 history leaked u1 message: %+v", h2)
		}
	}

	// Per-bot conversation keys are scoped as well.
	c1, err := alpha.sessions.Load("alpha|group:u1:g1")
	if err != nil {
		t.Fatalf("load u1 conv: %v", err)
	}
	c2, err := alpha.sessions.Load("alpha|group:u2:g1")
	if err != nil {
		t.Fatalf("load u2 conv: %v", err)
	}
	for _, msg := range c1.Messages {
		if strings.Contains(msg.Content, "hello two") {
			t.Fatalf("u1 bot conversation leaked u2: %+v", c1.Messages)
		}
	}
	for _, msg := range c2.Messages {
		if strings.Contains(msg.Content, "hello one") {
			t.Fatalf("u2 bot conversation leaked u1: %+v", c2.Messages)
		}
	}

	// Reset clears only the requested scope.
	if err := m.ResetGroup(context.Background(), "u1", "g1"); err != nil {
		t.Fatalf("ResetGroup: %v", err)
	}
	if h1, _ = m.GroupHistory("u1", "g1"); len(h1) != 0 {
		t.Fatalf("u1 history after reset = %+v", h1)
	}
	if c1, _ = alpha.sessions.Load("alpha|group:u1:g1"); len(c1.Messages) != 0 {
		t.Fatalf("u1 bot conversation after reset = %+v", c1.Messages)
	}
	if h2, _ = m.GroupHistory("u2", "g1"); len(h2) != 2 {
		t.Fatalf("u2 history after u1 reset = %+v", h2)
	}
}
