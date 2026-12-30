package bot

import (
	"context"
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/errs"
	"github.com/magicwubiao/magic-bot/internal/llm"
)

func TestReplyStreamImagesMultimodal(t *testing.T) {
	b, client, _, store := newTestBot(t, config.BotConfig{MaxHistory: 10}, nil)

	images := []string{"data:image/png;base64,AAAA", "https://example.com/cat.png"}
	var deltas []string
	reply, err := b.ReplyStreamImages(context.Background(), "http:img1", "look at these", images, func(d string) {
		deltas = append(deltas, d)
	})
	if err != nil {
		t.Fatalf("ReplyStreamImages: %v", err)
	}
	if reply != "pong" {
		t.Fatalf("reply = %q", reply)
	}
	if len(deltas) == 0 {
		t.Error("expected streamed deltas")
	}
	reqs := client.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	msgs := reqs[0].Messages
	last := msgs[len(msgs)-1]
	if last.Role != "user" || last.Content != "look at these" {
		t.Fatalf("user message = %+v", last)
	}
	if len(last.ImageURLs) != 2 || last.ImageURLs[0] != images[0] || last.ImageURLs[1] != images[1] {
		t.Fatalf("image urls = %v", last.ImageURLs)
	}

	// Image-only turns are accepted and persisted with a text placeholder.
	reply, err = b.ReplyStreamImages(context.Background(), "http:img2", "   ", []string{"data:image/png;base64,BBBB"}, nil)
	if err != nil || reply != "pong" {
		t.Fatalf("image-only reply = %q, %v", reply, err)
	}
	reqs = client.requests()
	last = reqs[len(reqs)-1].Messages[len(reqs[len(reqs)-1].Messages)-1]
	if last.Content != "" || len(last.ImageURLs) != 1 {
		t.Fatalf("image-only message = %+v", last)
	}
	conv, err := store.Load("http:img2")
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if len(conv.Messages) != 2 || conv.Messages[0].Role != "user" || conv.Messages[0].Content != "[图片]" {
		t.Fatalf("persisted messages = %+v", conv.Messages)
	}
	// Earlier history is still plain text (images are not replayed from history).
	reqs = client.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	msgs2 := reqs[1].Messages
	for _, m := range msgs2[:len(msgs2)-1] {
		if len(m.ImageURLs) != 0 {
			t.Errorf("history message unexpectedly carries images: %+v", m)
		}
	}
}

func TestReplyStreamImagesValidation(t *testing.T) {
	b, client, _, _ := newTestBot(t, config.BotConfig{}, nil)

	cases := []struct {
		name   string
		images []string
	}{
		{"too many", []string{"https://a/1.png", "https://a/2.png", "https://a/3.png", "https://a/4.png", "https://a/5.png"}},
		{"empty entry", []string{"https://a/1.png", "   "}},
		{"bad scheme", []string{"ftp://example.com/x.png"}},
		{"non-base64 data", []string{"data:image/png,abc"}},
		{"too large", []string{"https://example.com/" + strings.Repeat("a", 8<<20)}},
		{"bad data type", []string{"data:text/plain;base64,AAAA"}},
	}
	for _, tc := range cases {
		_, err := b.ReplyStreamImages(context.Background(), "http:bad", "hi", tc.images, nil)
		if err == nil {
			t.Errorf("%s: expected error", tc.name)
			continue
		}
		if !errs.HasKind(err, errs.BadRequest) {
			t.Errorf("%s: kind = %q, want bad_request (%v)", tc.name, errs.KindOf(err), err)
		}
	}
	if len(client.requests()) != 0 {
		t.Fatalf("invalid images reached the model: %d calls", len(client.requests()))
	}

	// Empty text without images is rejected locally.
	if _, err := b.ReplyStreamImages(context.Background(), "http:empty", "   ", nil, nil); err == nil {
		t.Error("empty message should fail")
	}
	// Valid http(s) and base64 data URLs are accepted.
	_, err := b.ReplyStreamImages(context.Background(), "http:ok", "hi", []string{
		"https://example.com/a.jpg", "data:image/jpeg;base64,QUJD",
	}, nil)
	if err != nil {
		t.Fatalf("valid images rejected: %v", err)
	}
}

func TestBannedWordsInputAndOutput(t *testing.T) {
	b, client, _, store := newTestBot(t, config.BotConfig{}, nil)
	b.SetBannedWords([]string{"  Forbidden ", "", "secret"})

	// Input filtering happens before any model call.
	_, err := b.Reply(context.Background(), "http:mod1", "this is FORBIDDEN content")
	if !errs.HasKind(err, errs.Blocked) {
		t.Fatalf("input filter err = %v (kind %q), want blocked", err, errs.KindOf(err))
	}
	if len(client.requests()) != 0 {
		t.Fatal("blocked input still called the model")
	}

	// Output filtering swallows the reply and keeps it out of history.
	client.reply = "here is the SECRET answer"
	_, err = b.Reply(context.Background(), "http:mod2", "tell me something")
	if !errs.HasKind(err, errs.Blocked) {
		t.Fatalf("output filter err = %v, want blocked", err)
	}
	if len(client.requests()) != 1 {
		t.Fatalf("model calls = %d, want 1", len(client.requests()))
	}
	conv, err := store.Load("http:mod2")
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if len(conv.Messages) != 0 {
		t.Fatalf("blocked turn persisted: %+v", conv.Messages)
	}

	// Clearing the list disables filtering entirely.
	b.SetBannedWords(nil)
	client.reply = "forbidden secret"
	if reply, err := b.Reply(context.Background(), "http:mod3", "forbidden secret"); err != nil || reply != "forbidden secret" {
		t.Fatalf("filter not cleared: %q, %v", reply, err)
	}
}

type embedStubClient struct {
	*stubClient
	embedModel string
}

func (e *embedStubClient) Embed(_ context.Context, model string, inputs []string) ([][]float32, error) {
	e.embedModel = model
	out := make([][]float32, len(inputs))
	for i := range inputs {
		out[i] = []float32{1, 0, 0}
	}
	return out, nil
}

func TestManagerProvidersModelsAndFiltering(t *testing.T) {
	m := NewManager("helper")
	c1 := &stubClient{reply: "from p1"}
	c1e := &embedStubClient{stubClient: c1}
	c2 := &stubClient{reply: "from p2"}
	m.AddProvider(ProviderInfo{Name: "p1", DefaultModel: "m1", EmbeddingModel: "e1", Client: c1e})
	m.AddProvider(ProviderInfo{Name: "p2", DefaultModel: "m2", Client: c2})

	if cl, model, ok := m.ChatModel("p1"); !ok || cl != c1e || model != "m1" {
		t.Errorf("ChatModel(p1) = %v %q %v", cl, model, ok)
	}
	if cl, model, ok := m.ChatModel("m1"); !ok || cl != c1e || model != "m1" {
		t.Errorf("ChatModel(m1) = %v %q %v", cl, model, ok)
	}
	if cl, model, ok := m.ChatModel("p2/custom-model"); !ok || cl != c2 || model != "custom-model" {
		t.Errorf("ChatModel(p2/custom-model) = %v %q %v", cl, model, ok)
	}
	for _, bad := range []string{"", "nope", "p2/", "p9/m1"} {
		if _, _, ok := m.ChatModel(bad); ok {
			t.Errorf("ChatModel(%q) unexpectedly resolved", bad)
		}
	}
	models := m.Models()
	wantModels := map[string]bool{"m1": false, "p1/m1": false, "m2": false, "p2/m2": false}
	for _, id := range models {
		if _, ok := wantModels[id]; ok {
			wantModels[id] = true
		}
	}
	for id, seen := range wantModels {
		if !seen {
			t.Errorf("Models() missing %q (got %v)", id, models)
		}
	}

	if emb, model, ok := m.EmbeddingProvider(); !ok || model != "e1" || emb != llm.Embedder(c1e) {
		t.Errorf("EmbeddingProvider = %v %q %v", emb, model, ok)
	}
	noEmbed := NewManager("x")
	noEmbed.AddProvider(ProviderInfo{Name: "p", DefaultModel: "m", Client: &stubClient{}})
	if _, _, ok := noEmbed.EmbeddingProvider(); ok {
		t.Error("EmbeddingProvider without embedding model should be false")
	}

	// Manager-level filtering applies to bots and ReplyStreamImages routes.
	b, bClient, _, _ := newTestBot(t, config.BotConfig{}, nil)
	m.Add(b)
	m.SetBannedWords([]string{"forbidden"})
	_, err := m.Reply(context.Background(), "tester", "conv-1", "forbidden input")
	if !errs.HasKind(err, errs.Blocked) {
		t.Fatalf("manager filter err = %v, want blocked", err)
	}
	if len(bClient.requests()) != 0 {
		t.Fatal("blocked manager turn reached the model")
	}
	reply, err := m.ReplyStreamImages(context.Background(), "tester", "conv-2", "hi", []string{"https://example.com/x.png"}, nil)
	if err != nil || reply != "pong" {
		t.Fatalf("manager ReplyStreamImages = %q, %v", reply, err)
	}
	reqs := bClient.requests()
	if len(reqs) != 1 || len(reqs[0].Messages[len(reqs[0].Messages)-1].ImageURLs) != 1 {
		t.Fatalf("manager image routing failed: %+v", reqs)
	}
}
