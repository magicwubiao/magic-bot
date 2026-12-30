package mailbot

import (
	"encoding/base64"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/config"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestChannelRoundTrip(t *testing.T) {
	ch := encodeChannel("bob@example.com", "你好，世界 <test>", "<msg-1@example.com>")
	if !strings.HasPrefix(ch, "email:") {
		t.Fatalf("channel = %q", ch)
	}
	addr, subj, msgID := decodeChannel(ch)
	if addr != "bob@example.com" || subj != "你好，世界 <test>" || msgID != "<msg-1@example.com>" {
		t.Errorf("decoded = (%q, %q, %q)", addr, subj, msgID)
	}
	// Plain channel ids (legacy) fall back to treating the whole id as an address.
	addr, subj, msgID = decodeChannel("plain@example.com")
	if addr != "plain@example.com" || subj != "" || msgID != "" {
		t.Errorf("fallback = (%q, %q, %q)", addr, subj, msgID)
	}
}

func TestAddressRouting(t *testing.T) {
	p := New(config.EmailConfig{
		Username: "box@example.com",
		Bots:     map[string]string{"assistant": "a@example.com", "other": "A@Example.com"},
	}, map[string]config.BotConfig{
		"assistant": {EmailAddress: "support@example.com"},
	}, quietLogger())
	if got := p.AddressFor("assistant"); got != "support@example.com" {
		t.Errorf("assistant address = %q, want bot-level override", got)
	}
	if got := p.AddressFor("other"); got != "a@example.com" {
		t.Errorf("other address = %q", got)
	}
	if got := p.AddressFor("unknown"); got != "" {
		t.Errorf("unknown address = %q", got)
	}
	if p.Name() != "email" {
		t.Errorf("Name = %q", p.Name())
	}
}

func TestParseEmailMultipart(t *testing.T) {
	plain := base64.StdEncoding.EncodeToString([]byte("你好 Bob,\nplease check the report."))
	html := base64.StdEncoding.EncodeToString([]byte("<p>Hello <b>Bob</b></p>"))
	raw := "From: Alice <Alice@Example.com>\r\n" +
		"To: Support <support@example.com>, a@example.com\r\n" +
		"Subject: =?UTF-8?B?" + base64.StdEncoding.EncodeToString([]byte("Re: 报告")) + "?=\r\n" +
		"Message-ID: <abc@example.com>\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=\"bnd\"\r\n" +
		"\r\n" +
		"--bnd\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: base64\r\n" +
		"\r\n" + plain + "\r\n" +
		"--bnd\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: base64\r\n" +
		"\r\n" + html + "\r\n" +
		"--bnd--\r\n"

	m, err := parseEmail([]byte(raw))
	if err != nil {
		t.Fatalf("parseEmail: %v", err)
	}
	if m.From != "alice@example.com" || m.FromName != "Alice" {
		t.Errorf("from = %q (%q)", m.From, m.FromName)
	}
	if m.Subject != "Re: 报告" {
		t.Errorf("subject = %q", m.Subject)
	}
	if m.MessageID != "<abc@example.com>" {
		t.Errorf("message-id = %q", m.MessageID)
	}
	if len(m.To) != 2 || m.To[0] != "support@example.com" || m.To[1] != "a@example.com" {
		t.Errorf("to = %#v", m.To)
	}
	if !strings.Contains(m.Body, "please check the report.") || strings.Contains(m.Body, "<p>") {
		t.Errorf("body = %q", m.Body)
	}
	if m.Auto {
		t.Error("regular email marked auto")
	}
}

func TestParseEmailHTMLFallbackAndAuto(t *testing.T) {
	raw := "From: bob@example.com\r\n" +
		"To: box@example.com\r\n" +
		"Subject: hi\r\n" +
		"Auto-Submitted: auto-replied\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"\r\n" +
		"<html><body><h1>Title</h1><p>Body &amp; text</p></body></html>"
	m, err := parseEmail([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !m.Auto {
		t.Error("Auto-Submitted: auto-replied should mark the message auto")
	}
	if strings.Contains(m.Body, "<h1>") || !strings.Contains(m.Body, "Title") || !strings.Contains(m.Body, "Body") {
		t.Errorf("html body = %q", m.Body)
	}
}

func TestParseEmailQuotedPrintable(t *testing.T) {
	raw := "From: bob@example.com\r\n" +
		"To: box@example.com\r\n" +
		"Subject: qp\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n" +
		"\r\n" +
		"Hello=20World=\r\n!"
	m, err := parseEmail([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if m.Body != "Hello World!" {
		t.Errorf("body = %q", m.Body)
	}
}

func TestParseEmailPrecedenceBulk(t *testing.T) {
	raw := "From: list@example.com\r\nTo: box@example.com\r\nSubject: news\r\nPrecedence: bulk\r\n\r\nhello"
	m, err := parseEmail([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !m.Auto {
		t.Error("Precedence: bulk should be auto")
	}
}
