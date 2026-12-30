package format

import (
	"strings"
	"testing"
)

func TestTelegramHTML(t *testing.T) {
	md := "# Title\n\n**bold** and *italic* and `code` and ~~gone~~\n\n- item [link](https://example.com/?a=1&b=2)\n\n```go\nif a < b && c > d {\n}\n```\n<script>alert(1)</script>"
	got := TelegramHTML(md)
	for _, want := range []string{
		"<b>Title</b>",
		"<b>bold</b>",
		"<i>italic</i>",
		"<code>code</code>",
		"<s>gone</s>",
		"• item",
		`<a href="https://example.com/?a=1&amp;b=2">link</a>`,
		"<pre>if a &lt; b &amp;&amp; c &gt; d {",
		"&lt;script&gt;alert(1)&lt;/script&gt;",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("TelegramHTML missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<script>") {
		t.Errorf("raw HTML was not escaped: %s", got)
	}
	// Unclosed fence still renders as pre.
	if out := TelegramHTML("```\nplain"); !strings.Contains(out, "<pre>plain</pre>") {
		t.Errorf("unclosed fence = %q", out)
	}
}

func TestSlackMrkdwn(t *testing.T) {
	md := "## Head\n**bold** *ital* `a<b` [site](https://e.com?a=1&b=2)\n- one\n```\nx < y\n```"
	got := SlackMrkdwn(md)
	for _, want := range []string{
		"*Head*",
		"*bold*",
		"_ital_",
		"`a&lt;b`",
		"<https://e.com?a=1&amp;b=2|site>",
		"• one",
		"```\nx &lt; y\n```",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("SlackMrkdwn missing %q in:\n%s", want, got)
		}
	}
}

func TestPlainTextUnchanged(t *testing.T) {
	s := "hello world, 你好"
	if got := TelegramHTML(s); got != s {
		t.Fatalf("telegram plain = %q", got)
	}
	if got := SlackMrkdwn(s); got != s {
		t.Fatalf("slack plain = %q", got)
	}
}
