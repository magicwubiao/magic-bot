package tool

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// ErrBlockedAddress is returned when a request would reach a private,
// loopback, link-local or otherwise reserved address.
var ErrBlockedAddress = errors.New("blocked private or reserved address")

var blockedPrefixes = func() []netip.Prefix {
	cidrs := []string{
		"0.0.0.0/8",       // "this" network
		"100.64.0.0/10",   // carrier-grade NAT
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // documentation
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"240.0.0.0/4",     // reserved
		"255.255.255.255/32",
		"100::/64",       // discard-only
		"2001:db8::/32",  // documentation
		"64:ff9b::/96",   // NAT64 (may embed private IPv4)
		"64:ff9b:1::/48", // local-use NAT64
	}
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		if p, err := netip.ParsePrefix(c); err == nil {
			out = append(out, p)
		}
	}
	return out
}()

// IsBlockedIP reports whether ip may not be contacted by user-influenced
// requests: loopback, private, link-local, multicast, unspecified and
// reserved ranges are blocked.
func IsBlockedIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidateHost checks that host (a hostname or IP literal) does not resolve
// to a blocked address. Resolution failures fail closed.
func ValidateHost(ctx context.Context, host string) error {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return fmt.Errorf("empty host")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("host %q: %w", host, ErrBlockedAddress)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if IsBlockedIP(ip) {
			return fmt.Errorf("host %q: %w", host, ErrBlockedAddress)
		}
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(lctx, "ip", host)
	if err != nil {
		return fmt.Errorf("resolve host %q: %w", host, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("host %q has no addresses", host)
	}
	for _, ip := range addrs {
		if IsBlockedIP(ip) {
			return fmt.Errorf("host %q resolves to %s: %w", host, ip, ErrBlockedAddress)
		}
	}
	return nil
}

// safeTransport validates the target host of every request (including each
// redirect hop) before delegating to the underlying transport.
type safeTransport struct {
	base http.RoundTripper
}

func (t *safeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil {
		return nil, errors.New("nil request url")
	}
	if err := ValidateHost(req.Context(), req.URL.Hostname()); err != nil {
		return nil, err
	}
	return t.base.RoundTrip(req)
}

// NewSafeHTTPClient returns an HTTP client for fetching user/model supplied
// URLs. Unless allowPrivate is true it refuses to connect to private,
// loopback, link-local or reserved addresses and limits redirects.
func NewSafeHTTPClient(timeout time.Duration, allowPrivate bool) *http.Client {
	if timeout <= 0 {
		timeout = webFetchTimeout
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.ResponseHeaderTimeout = 20 * time.Second
	var rt http.RoundTripper = base
	if !allowPrivate {
		rt = &safeTransport{base: base}
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if s := req.URL.Scheme; s != "http" && s != "https" {
				return fmt.Errorf("redirect to unsupported scheme %q", s)
			}
			return nil
		},
	}
}
