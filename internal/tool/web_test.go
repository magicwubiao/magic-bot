package tool

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTMLToText(t *testing.T) {
	in := `<html><head><title>T</title><style>.x{color:red}</style><script>alert(1)</script></head>
<body><h1>Hello</h1><p>World &amp; <b>friends</b></p><script>evil()</script><div>line2</div><!-- hidden --></body></html>`
	out := htmlToText(in)
	for _, bad := range []string{"alert", "evil", "color:red", "hidden", "<"} {
		if strings.Contains(out, bad) {
			t.Errorf("output should not contain %q:\n%s", bad, out)
		}
	}
	for _, want := range []string{"Hello", "World & friends", "line2"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestFetchURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<html><body><p>Hello 世界</p></body></html>")
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"a":1}`)
		case "/404":
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := srv.Client()
	ctx := context.Background()

	out, err := fetchURL(ctx, client, srv.URL+"/page", 0)
	if err != nil || !strings.Contains(out, "Hello 世界") {
		t.Fatalf("fetch page: out=%q err=%v", out, err)
	}

	out, err = fetchURL(ctx, client, srv.URL+"/page", 5)
	if err != nil || !strings.HasPrefix(out, "Hello") || !strings.HasSuffix(out, "(内容过长，已截断)") {
		t.Fatalf("truncated fetch: out=%q err=%v", out, err)
	}

	out, err = fetchURL(ctx, client, srv.URL+"/json", 0)
	if err != nil || !strings.Contains(out, `{"a":1}`) {
		t.Fatalf("fetch json: out=%q err=%v", out, err)
	}

	if _, err := fetchURL(ctx, client, srv.URL+"/404", 0); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("404 err = %v", err)
	}
	for _, bad := range []string{"", "file:///etc/passwd", "ftp://x/y", "not a url"} {
		if _, err := fetchURL(ctx, client, bad, 0); err == nil {
			t.Errorf("url %q should be rejected", bad)
		}
	}
}

const searchFixture = `<html><body>
<div class="result">
  <a rel="nofollow" class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2F&amp;rut=abc">The Go Programming Language</a>
  <a class="result__snippet" href="https://x">Go is <b>an</b> open source language.</a>
</div>
<div class="result">
  <a class="result__a" href="https://example.com/b">Example B</a>
  <a class="result__snippet" href="https://y">Snippet B &amp; more</a>
</div>
</body></html>`

func TestWebSearchTool(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query().Get("q")
		_, _ = io.WriteString(w, searchFixture)
	}))
	defer srv.Close()

	tool := WebSearchTool(srv.Client(), srv.URL)
	ctx := context.Background()

	out, err := tool.Execute(ctx, json.RawMessage(`{"query":"golang"}`))
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if gotQuery != "golang" {
		t.Errorf("query sent = %q", gotQuery)
	}
	for _, want := range []string{
		"1. The Go Programming Language",
		"https://go.dev/",
		"Go is an open source language.",
		"2. Example B",
		"https://example.com/b",
		"Snippet B & more",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("search output missing %q:\n%s", want, out)
		}
	}

	limited, err := tool.Execute(ctx, json.RawMessage(`{"query":"golang","count":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(limited, "Example B") {
		t.Errorf("count=1 should limit results:\n%s", limited)
	}

	empty := WebSearchTool(srv.Client(), srv.URL+"/empty")
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html><body>nothing here</body></html>`)
	}))
	defer srv2.Close()
	empty = WebSearchTool(srv2.Client(), srv2.URL)
	out, err = empty.Execute(ctx, json.RawMessage(`{"query":"zzz"}`))
	if err != nil || !strings.Contains(out, "没有搜索到结果") {
		t.Errorf("empty search: out=%q err=%v", out, err)
	}

	if _, err := tool.Execute(ctx, json.RawMessage(`{"query":"  "}`)); err == nil {
		t.Error("empty query should fail")
	}
}
