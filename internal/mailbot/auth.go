package mailbot

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"time"
)

// AuthResult summarizes SPF/DKIM/DMARC checks for an inbound message.
type AuthResult struct {
	SPF         string `json:"spf"`          // pass, fail, softfail, neutral, none, unknown
	DKIM        string `json:"dkim"`         // pass, fail, none
	DMARC       string `json:"dmarc"`        // pass, fail, none
	DMARCPolicy string `json:"dmarc_policy"` // none, quarantine, reject
	FromDomain  string `json:"from_domain"`
	SenderIP    string `json:"sender_ip,omitempty"`
}

func (a *AuthResult) String() string {
	if a == nil {
		return ""
	}
	return fmt.Sprintf("spf=%s dkim=%s dmarc=%s policy=%s from=%s", a.SPF, a.DKIM, a.DMARC, a.DMARCPolicy, a.FromDomain)
}

type dnsClient interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
	LookupIP(ctx context.Context, name string) ([]net.IP, error)
}

type netDNS struct {
	r *net.Resolver
}

func newNetDNS(server string) *netDNS {
	r := net.DefaultResolver
	if strings.TrimSpace(server) != "" {
		addr := strings.TrimSpace(server)
		r = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				d := net.Dialer{Timeout: 3 * time.Second}
				if !strings.Contains(addr, ":") {
					addr = net.JoinHostPort(addr, "53")
				}
				return d.DialContext(ctx, "udp", addr)
			},
		}
	}
	return &netDNS{r: r}
}

func (d *netDNS) LookupTXT(ctx context.Context, name string) ([]string, error) {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return d.r.LookupTXT(cctx, name)
}

func (d *netDNS) LookupIP(ctx context.Context, name string) ([]net.IP, error) {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	addrs, err := d.r.LookupIPAddr(cctx, name)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.IP)
	}
	return out, nil
}

// headerField is one unfolded-or-folded raw header field.
type headerField struct {
	Name  string
	Value string // value including fold newlines, without the leading name
	Raw   string // full "Name: value" text with fold newlines
}

var reFold = regexp.MustCompile(`\r?\n[ \t]+`)
var reWSP = regexp.MustCompile(`[ \t]+`)

// splitMessage splits raw RFC822 bytes into header fields and the raw body.
func splitMessage(raw []byte) ([]headerField, []byte) {
	idx := bytes.Index(raw, []byte("\r\n\r\n"))
	sep := 4
	if idx < 0 {
		idx = bytes.Index(raw, []byte("\n\n"))
		sep = 2
	}
	var head, body []byte
	if idx < 0 {
		head = raw
	} else {
		head = raw[:idx]
		body = raw[idx+sep:]
	}
	lines := strings.Split(strings.ReplaceAll(string(head), "\r\n", "\n"), "\n")
	var fields []headerField
	for _, line := range lines {
		if line == "" {
			continue
		}
		if (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) && len(fields) > 0 {
			last := &fields[len(fields)-1]
			last.Raw += "\n" + line
			last.Value += "\n" + line
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimPrefix(value, " ")
		fields = append(fields, headerField{Name: strings.TrimSpace(name), Value: value, Raw: line})
	}
	return fields, body
}

func headerValue(fields []headerField, name string) string {
	name = strings.ToLower(name)
	for _, f := range fields {
		if strings.ToLower(f.Name) == name {
			return strings.TrimSpace(f.Value)
		}
	}
	return ""
}

// canonicalHeaderRelaxed implements RFC 6376 relaxed header canonicalization.
func canonicalHeaderRelaxed(name, value string) string {
	v := reFold.ReplaceAllString(value, " ")
	v = reWSP.ReplaceAllString(v, " ")
	v = strings.TrimSpace(v)
	return strings.ToLower(strings.TrimSpace(name)) + ":" + v
}

// canonicalBodyRelaxed implements RFC 6376 relaxed body canonicalization.
func canonicalBodyRelaxed(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		l = strings.ReplaceAll(l, "\t", " ")
		l = reWSP.ReplaceAllString(l, " ")
		lines[i] = strings.TrimRight(l, " ")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\r\n") + "\r\n"
}

// canonicalBodySimple implements RFC 6376 simple body canonicalization.
func canonicalBodySimple(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	lines := strings.Split(body, "\n")
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\r\n") + "\r\n"
}

// parseTagList parses DKIM-style "k=v; k2=v2" tag lists.
func parseTagList(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(s, ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		if key == "" {
			continue
		}
		out[key] = strings.TrimSpace(v)
	}
	return out
}

func stripAllSpace(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n':
			return -1
		}
		return r
	}, s)
}

var reDKIMBValue = regexp.MustCompile(`(?i)(\bb\s*=\s*)[^;]*`)

// verifyDKIM checks every DKIM-Signature header against the message. It
// returns the overall status, whether any passing signature is aligned with
// fromDomain, and the signing domain of the first passing signature.
func verifyDKIM(ctx context.Context, dns dnsClient, fields []headerField, body []byte, fromDomain string) (status string, aligned bool, domain string) {
	sigs := 0
	for _, f := range fields {
		if !strings.EqualFold(f.Name, "DKIM-Signature") {
			continue
		}
		sigs++
		tags := parseTagList(f.Value)
		if tags["a"] == "" || tags["d"] == "" || tags["s"] == "" || tags["bh"] == "" || tags["b"] == "" || tags["h"] == "" {
			continue
		}
		if !strings.EqualFold(tags["a"], "rsa-sha256") {
			continue
		}
		// Body hash.
		c := strings.ToLower(strings.ReplaceAll(tags["c"], " ", ""))
		bodyCanon := "simple"
		if c != "" {
			if parts := strings.Split(c, "/"); len(parts) == 2 {
				bodyCanon = parts[1]
			}
		}
		var canonBody string
		if bodyCanon == "relaxed" {
			canonBody = canonicalBodyRelaxed(string(body))
		} else {
			canonBody = canonicalBodySimple(string(body))
		}
		bhSum := sha256.Sum256([]byte(canonBody))
		if base64.StdEncoding.EncodeToString(bhSum[:]) != stripAllSpace(tags["bh"]) {
			continue
		}
		// Public key from DNS.
		var pkey string
		for _, txt := range lookupTXT(ctx, dns, tags["s"]+"._domainkey."+tags["d"]) {
			pt := parseTagList(txt)
			if p, ok := pt["p"]; ok && strings.TrimSpace(p) != "" {
				pkey = stripAllSpace(p)
				break
			}
		}
		if pkey == "" {
			continue
		}
		pub, err := parseRSAPublicKey(pkey)
		if err != nil {
			continue
		}
		// Build the signing input: headers listed in h= (first unused match),
		// then the DKIM-Signature header with an empty b= value.
		var data strings.Builder
		used := make([]bool, len(fields))
		ok := true
		for _, hn := range strings.Split(tags["h"], ":") {
			hn = strings.ToLower(strings.TrimSpace(hn))
			found := false
			for i, f := range fields {
				if used[i] || strings.ToLower(f.Name) != hn {
					continue
				}
				used[i] = true
				data.WriteString(canonicalHeaderRelaxed(f.Name, f.Value))
				data.WriteString("\r\n")
				found = true
				break
			}
			if !found {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		stripped := reDKIMBValue.ReplaceAllString(f.Value, "${1}")
		data.WriteString(canonicalHeaderRelaxed("dkim-signature", stripped))
		sigBytes, err := base64.StdEncoding.DecodeString(stripAllSpace(tags["b"]))
		if err != nil {
			continue
		}
		digest := sha256.Sum256([]byte(data.String()))
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sigBytes); err != nil {
			continue
		}
		status = "pass"
		d := strings.ToLower(tags["d"])
		if domain == "" {
			domain = d
		}
		if fromDomain != "" && (fromDomain == d || strings.HasSuffix(fromDomain, "."+d)) {
			aligned = true
		}
	}
	if status == "" {
		if sigs > 0 {
			return "fail", false, ""
		}
		return "none", false, ""
	}
	return status, aligned, domain
}

func parseRSAPublicKey(b64 string) (*rsa.PublicKey, error) {
	der, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	if key, err := x509.ParsePKIXPublicKey(der); err == nil {
		if pub, ok := key.(*rsa.PublicKey); ok {
			return pub, nil
		}
	}
	if pub, err := x509.ParsePKCS1PublicKey(der); err == nil {
		return pub, nil
	}
	return nil, fmt.Errorf("unsupported DKIM public key")
}

func lookupTXT(ctx context.Context, dns dnsClient, name string) []string {
	if dns == nil {
		return nil
	}
	recs, err := dns.LookupTXT(ctx, name)
	if err != nil {
		return nil
	}
	return recs
}

// --- SPF -------------------------------------------------------------------

func qualifierResult(q byte) string {
	switch q {
	case '-':
		return "fail"
	case '~':
		return "softfail"
	case '?':
		return "neutral"
	default:
		return "pass"
	}
}

func checkSPF(ctx context.Context, dns dnsClient, domain, ipStr string) string {
	return evalSPF(ctx, dns, domain, ipStr, 0)
}

func evalSPF(ctx context.Context, dns dnsClient, domain, ipStr string, depth int) string {
	if depth > 5 || dns == nil || domain == "" {
		return "none"
	}
	var record string
	for _, txt := range lookupTXT(ctx, dns, domain) {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(txt)), "v=spf1") {
			record = strings.TrimSpace(txt)
			break
		}
	}
	if record == "" {
		return "none"
	}
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return "unknown" // record exists but no sender IP available to evaluate
	}
	terms := strings.Fields(record)[1:]
	redirect := ""
	for _, term := range terms {
		if term == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(term), "redirect=") {
			redirect = term[len("redirect="):]
			continue
		}
		q := byte('+')
		switch term[0] {
		case '+', '-', '~', '?':
			q = term[0]
			term = term[1:]
		}
		lower := strings.ToLower(term)
		switch {
		case lower == "all":
			return qualifierResult(q)
		case strings.HasPrefix(lower, "ip4:"):
			if matchCIDR(term[4:], ip, false) {
				return qualifierResult(q)
			}
		case strings.HasPrefix(lower, "ip6:"):
			if matchCIDR(term[4:], ip, true) {
				return qualifierResult(q)
			}
		case lower == "a" || strings.HasPrefix(lower, "a:") || strings.HasPrefix(lower, "a/"):
			target, cidr := domain, 0
			rest := strings.TrimPrefix(term[1:], ":")
			if i := strings.Index(rest, "/"); i >= 0 {
				cidr = atoiSafe(rest[i+1:])
				rest = rest[:i]
			}
			if rest != "" {
				target = rest
			}
			if ipInHost(ctx, dns, target, ip, cidr) {
				return qualifierResult(q)
			}
		case strings.HasPrefix(lower, "include:"):
			if evalSPF(ctx, dns, term[len("include:"):], ipStr, depth+1) == "pass" {
				return qualifierResult(q)
			}
		}
	}
	if redirect != "" {
		return evalSPF(ctx, dns, redirect, ipStr, depth+1)
	}
	return "neutral"
}

func atoiSafe(s string) int {
	n := 0
	neg := false
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	if neg {
		return -n
	}
	return n
}

func matchCIDR(expr string, ip net.IP, v6 bool) bool {
	host, bitsStr, _ := strings.Cut(expr, "/")
	netIP := net.ParseIP(strings.TrimSpace(host))
	if netIP == nil {
		return false
	}
	totalBits := 32
	var cand net.IP
	if v6 {
		netIP = netIP.To16()
		cand = ip.To16()
		totalBits = 128
	} else {
		netIP = netIP.To4()
		cand = ip.To4()
	}
	if netIP == nil || cand == nil {
		return false
	}
	prefix := totalBits
	if bitsStr != "" {
		if n := atoiSafe(bitsStr); n > 0 && n <= totalBits {
			prefix = n
		}
	}
	mask := net.CIDRMask(prefix, totalBits)
	return cand.Mask(mask).Equal(netIP.Mask(mask))
}

func ipInHost(ctx context.Context, dns dnsClient, host string, ip net.IP, cidr int) bool {
	ips, err := dns.LookupIP(ctx, host)
	if err != nil {
		return false
	}
	bits := 32
	if ip.To4() == nil {
		bits = 128
	}
	if cidr <= 0 {
		cidr = bits
	}
	if cidr > bits {
		cidr = bits
	}
	mask := net.CIDRMask(cidr, bits)
	for _, candidate := range ips {
		c := candidate
		if len(c) != len(ip) {
			if bits == 32 {
				c = c.To4()
			} else {
				c = c.To16()
			}
		}
		if c != nil && c.Mask(mask).Equal(ip.Mask(mask)) {
			return true
		}
	}
	return false
}

// --- DMARC -----------------------------------------------------------------

func checkDMARC(ctx context.Context, dns dnsClient, fromDomain, spfStatus string, dkimAligned bool) (status, policy string) {
	policy = "none"
	if fromDomain == "" {
		return "none", "none"
	}
	var record string
	for _, txt := range lookupTXT(ctx, dns, "_dmarc."+fromDomain) {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(txt)), "v=dmarc1") {
			record = strings.TrimSpace(txt)
			break
		}
	}
	if record == "" {
		return "none", "none"
	}
	tags := parseTagList(record)
	p := strings.ToLower(strings.TrimSpace(tags["p"]))
	switch p {
	case "quarantine", "reject":
		policy = p
	default:
		policy = "none"
	}
	spfAligned := spfStatus == "pass"
	if spfAligned || dkimAligned {
		return "pass", policy
	}
	return "fail", policy
}

var (
	reRecvBracketIP = regexp.MustCompile(`\[([0-9a-fA-F:.]+)\]`)
	reIPv4          = regexp.MustCompile(`\b(\d{1,3}(?:\.\d{1,3}){3})\b`)
)

// extractSenderIP makes a best-effort guess at the originating client IP from
// the topmost Received header.
func extractSenderIP(fields []headerField) string {
	for _, f := range fields {
		if !strings.EqualFold(f.Name, "Received") {
			continue
		}
		if m := reRecvBracketIP.FindStringSubmatch(f.Value); len(m) == 2 {
			if ip := net.ParseIP(m[1]); ip != nil && !ip.IsPrivate() && !ip.IsLoopback() {
				return ip.String()
			}
		}
		if m := reIPv4.FindStringSubmatch(f.Value); len(m) == 2 {
			if ip := net.ParseIP(m[1]); ip != nil && !ip.IsPrivate() && !ip.IsLoopback() {
				return ip.String()
			}
		}
		break
	}
	return ""
}

// verifyInbound runs SPF, DKIM and DMARC checks on one inbound raw message.
func (p *Platform) verifyInbound(ctx context.Context, raw []byte, fromAddr string) *AuthResult {
	if !p.cfg.VerifyInboundEnabled() {
		return nil
	}
	fromDomain := ""
	if i := strings.LastIndex(fromAddr, "@"); i >= 0 && i+1 < len(fromAddr) {
		fromDomain = strings.ToLower(strings.TrimSpace(fromAddr[i+1:]))
	}
	fields, body := splitMessage(raw)
	ip := extractSenderIP(fields)
	spf := checkSPF(ctx, p.dns, fromDomain, ip)
	dkim, aligned, _ := verifyDKIM(ctx, p.dns, fields, body, fromDomain)
	dmarc, policy := checkDMARC(ctx, p.dns, fromDomain, spf, aligned)
	res := &AuthResult{SPF: spf, DKIM: dkim, DMARC: dmarc, DMARCPolicy: policy, FromDomain: fromDomain, SenderIP: ip}
	p.log.Info("inbound mail authentication", "from", fromAddr, "result", res.String())
	return res
}

// --- Outbound DKIM signing ------------------------------------------------

func loadDKIMPrivateKey(value string) (*rsa.PrivateKey, error) {
	data := []byte(value)
	if !strings.Contains(value, "BEGIN") {
		if b, err := os.ReadFile(value); err == nil {
			data = b
		} else if strings.Contains(value, "\\n") {
			data = []byte(strings.ReplaceAll(value, "\\n", "\n"))
		}
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("dkim: invalid private key PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("dkim: parse private key: %w", err)
	}
	k, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("dkim: private key is not RSA")
	}
	return k, nil
}

// signOutbound adds a DKIM-Signature header (rsa-sha256, relaxed/relaxed) when
// DKIM signing is configured; otherwise msg is returned unchanged.
func (p *Platform) signOutbound(msg []byte) ([]byte, error) {
	cfg := p.cfg
	if strings.TrimSpace(cfg.DKIMDomain) == "" || strings.TrimSpace(cfg.DKIMSelector) == "" || strings.TrimSpace(cfg.DKIMPrivateKey) == "" {
		return msg, nil
	}
	key, err := loadDKIMPrivateKey(cfg.DKIMPrivateKey)
	if err != nil {
		return nil, err
	}
	sep := []byte("\r\n\r\n")
	idx := bytes.Index(msg, sep)
	if idx < 0 {
		return msg, nil
	}
	headPart, bodyPart := msg[:idx], msg[idx+len(sep):]
	fields, _ := splitMessage(append(append([]byte(nil), headPart...), sep...))
	bodyHash := sha256.Sum256([]byte(canonicalBodyRelaxed(string(bodyPart))))
	bh := base64.StdEncoding.EncodeToString(bodyHash[:])
	hNames := []string{"from", "to", "subject", "date", "message-id"}
	var hPresent []string
	var data strings.Builder
	used := make([]bool, len(fields))
	for _, hn := range hNames {
		for i, f := range fields {
			if used[i] || strings.ToLower(f.Name) != hn {
				continue
			}
			used[i] = true
			hPresent = append(hPresent, hn)
			data.WriteString(canonicalHeaderRelaxed(f.Name, f.Value))
			data.WriteString("\r\n")
			break
		}
	}
	dkimValue := fmt.Sprintf("v=1; a=rsa-sha256; c=relaxed/relaxed; d=%s; s=%s; t=%d; h=%s; bh=%s; b=",
		strings.TrimSpace(cfg.DKIMDomain), strings.TrimSpace(cfg.DKIMSelector), time.Now().Unix(), strings.Join(hPresent, ":"), bh)
	data.WriteString(canonicalHeaderRelaxed("dkim-signature", dkimValue))
	digest := sha256.Sum256([]byte(data.String()))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString("DKIM-Signature: ")
	out.WriteString(dkimValue)
	out.WriteString(base64.StdEncoding.EncodeToString(sig))
	out.WriteString("\r\n")
	out.Write(headPart)
	out.Write(sep)
	out.Write(bodyPart)
	return out.Bytes(), nil
}
