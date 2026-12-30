package mailbot

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/config"
)

type fakeDNS struct {
	txt map[string][]string
	ips map[string][]net.IP
}

func (f fakeDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	return f.txt[strings.ToLower(name)], nil
}
func (f fakeDNS) LookupIP(_ context.Context, name string) ([]net.IP, error) {
	return f.ips[strings.ToLower(name)], nil
}

func TestMailAuthSPFDKIMDMARC(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))

	raw := "From: alice@example.com\r\n" +
		"To: bot@example.com\r\n" +
		"Subject: Hello 你好\r\n" +
		"Date: Wed, 30 Dec 2026 12:00:00 +0800\r\n" +
		"Message-ID: <abc@example.com>\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n" +
		"\r\n" +
		"hello body\r\n"

	p := &Platform{cfg: config.EmailConfig{
		DKIMDomain: "example.com", DKIMSelector: "s1", DKIMPrivateKey: privPEM,
	}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	signed, err := p.signOutbound([]byte(raw))
	if err != nil {
		t.Fatalf("signOutbound: %v", err)
	}
	if !strings.HasPrefix(string(signed), "DKIM-Signature: v=1; a=rsa-sha256;") {
		t.Fatalf("missing DKIM header: %.120s", signed)
	}
	fields, body := splitMessage(signed)
	fake := fakeDNS{
		txt: map[string][]string{
			"s1._domainkey.example.com": {"v=DKIM1; k=rsa; p=" + base64.StdEncoding.EncodeToString(der)},
			"example.com":               {"v=spf1 ip4:203.0.113.0/24 -all"},
			"_dmarc.example.com":        {"v=DMARC1; p=reject; rua=mailto:dmarc@example.com"},
		},
		ips: map[string][]net.IP{"mail.example.com": {net.ParseIP("203.0.113.5")}},
	}
	status, aligned, domain := verifyDKIM(ctx, fake, fields, body, "example.com")
	if status != "pass" || !aligned || domain != "example.com" {
		t.Fatalf("verifyDKIM = (%s, %v, %s)", status, aligned, domain)
	}
	// Tampering with the body breaks DKIM.
	tampered := fields
	_, tamperedBody := splitMessage([]byte(strings.Replace(string(signed), "hello body", "hello bodX", 1)))
	if st, _, _ := verifyDKIM(ctx, fake, tampered, tamperedBody, "example.com"); st == "pass" {
		t.Fatal("tampered body should not verify")
	}

	if got := checkSPF(ctx, fake, "example.com", "203.0.113.9"); got != "pass" {
		t.Fatalf("SPF pass = %s", got)
	}
	if got := checkSPF(ctx, fake, "example.com", "198.51.100.9"); got != "fail" {
		t.Fatalf("SPF fail = %s", got)
	}
	if got := checkSPF(ctx, fake, "example.com", ""); got != "unknown" {
		t.Fatalf("SPF unknown = %s", got)
	}
	if got := checkSPF(ctx, fake, "example.org", "203.0.113.9"); got != "none" {
		t.Fatalf("SPF none = %s", got)
	}
	if st, pol := checkDMARC(ctx, fake, "example.com", "fail", true); st != "pass" || pol != "reject" {
		t.Fatalf("DMARC aligned dkim = (%s, %s)", st, pol)
	}
	if st, pol := checkDMARC(ctx, fake, "example.com", "fail", false); st != "fail" || pol != "reject" {
		t.Fatalf("DMARC fail = (%s, %s)", st, pol)
	}
	if st, pol := checkDMARC(ctx, fake, "other.test", "pass", true); st != "none" || pol != "none" {
		t.Fatalf("DMARC none = (%s, %s)", st, pol)
	}

	// ALIAS: a/ip mechanisms use LookupIP.
	alias := fakeDNS{txt: map[string][]string{"example.com": {"v=spf1 a:mail.example.com -all"}}, ips: fake.ips}
	if got := checkSPF(ctx, alias, "example.com", "203.0.113.5"); got != "pass" {
		t.Fatalf("SPF a mechanism = %s", got)
	}
}
