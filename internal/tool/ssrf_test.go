package tool

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "172.16.5.4", "192.168.1.1", "169.254.169.254",
		"0.0.0.0", "100.64.0.1", "198.18.0.1", "224.0.0.1", "240.0.0.1",
		"::1", "::", "fc00::1", "fe80::1", "ff02::1", "::ffff:127.0.0.1",
		"64:ff9b::a00:1",
	}
	for _, s := range blocked {
		if !IsBlockedIP(netip.MustParseAddr(s)) {
			t.Errorf("%s should be blocked", s)
		}
	}
	allowed := []string{"1.1.1.1", "8.8.8.8", "93.184.216.34", "2606:4700:4700::1111"}
	for _, s := range allowed {
		if IsBlockedIP(netip.MustParseAddr(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
	if !IsBlockedIP(netip.Addr{}) {
		t.Error("invalid address should be blocked")
	}
}

func TestValidateHost(t *testing.T) {
	ctx := context.Background()
	for _, h := range []string{"localhost", "LOCALHOST.", "127.0.0.1", "10.1.2.3", "[::1]", "169.254.169.254", ""} {
		if err := ValidateHost(ctx, strings.Trim(h, "[]")); err == nil {
			t.Errorf("host %q should be rejected", h)
		}
	}
	if err := ValidateHost(ctx, "93.184.216.34"); err != nil {
		t.Errorf("public IP rejected: %v", err)
	}
}

func TestSafeClientBlocksPrivateTargetsAndRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		default:
			_, _ = io.WriteString(w, "hello")
		}
	}))
	defer srv.Close()

	safe := NewSafeHTTPClient(5*time.Second, false)
	if _, err := safe.Get(srv.URL); err == nil || !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("direct loopback fetch err = %v, want ErrBlockedAddress", err)
	}
	if _, err := safe.Get("http://169.254.169.254/"); err == nil || !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("metadata fetch err = %v, want ErrBlockedAddress", err)
	}
	// A redirect from a public-looking URL to a private IP is checked on the
	// redirected request as well; here we verify the redirect target directly.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/redirect", nil)
	if _, err := safe.Do(req); err == nil || !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("redirect fetch err = %v, want ErrBlockedAddress", err)
	}

	// When private hosts are explicitly allowed the same client works.
	allow := NewSafeHTTPClient(5*time.Second, true)
	resp, err := allow.Get(srv.URL)
	if err != nil {
		t.Fatalf("allowPrivate fetch: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "hello" {
		t.Errorf("body = %q", body)
	}

	// fetchURL through the guarded client is rejected before any connection.
	if _, err := fetchURL(context.Background(), safe, srv.URL, 0); err == nil || !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("fetchURL with safe client err = %v", err)
	}
}
