// Package mailbot implements a per-bot email channel (IMAP inbox polling +
// SMTP replies) with an approval-friendly email_send tool.
package mailbot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/gateway"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

// Platform is the email gateway platform. One mailbox serves multiple bots:
// the recipient address selects the bot.
type Platform struct {
	cfg     config.EmailConfig
	botCfg  map[string]config.BotConfig
	botAddr map[string]string // bot name -> address
	log     *slog.Logger
	stopCh  chan struct{}
	dns     *netDNS
}

// New creates the email platform from config. botCfgs is the bots map.
func New(cfg config.EmailConfig, botCfgs map[string]config.BotConfig, logger *slog.Logger) *Platform {
	if logger == nil {
		logger = slog.Default()
	}
	addr := map[string]string{}
	for bot, a := range cfg.Bots {
		if a != "" {
			addr[bot] = strings.ToLower(strings.TrimSpace(a))
		}
	}
	for bot, bc := range botCfgs {
		if bc.EmailAddress != "" {
			addr[bot] = strings.ToLower(strings.TrimSpace(bc.EmailAddress))
		}
	}
	return &Platform{cfg: cfg, botCfg: botCfgs, botAddr: addr, log: logger, stopCh: make(chan struct{}), dns: newNetDNS(cfg.DNSResolver)}
}

// AddressFor returns the configured email address of a bot.
func (p *Platform) AddressFor(bot string) string {
	return p.botAddr[bot]
}

// Name implements gateway.Platform.
func (p *Platform) Name() string { return "email" }

// Start polls the IMAP inbox for unseen messages until ctx is cancelled.
func (p *Platform) Start(ctx context.Context, emit func(gateway.Inbound)) error {
	if p.cfg.IMAPHost == "" || p.cfg.Username == "" {
		return fmt.Errorf("email: imap_host and username are required")
	}
	interval := time.Duration(p.cfg.PollSeconds) * time.Second
	if interval <= 0 {
		interval = 30 * time.Second
	}
	p.poll(ctx, emit) // immediate first poll
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-p.stopCh:
			return nil
		case <-t.C:
			p.poll(ctx, emit)
		}
	}
}

// Close implements gateway.Platform.
func (p *Platform) Close() error {
	select {
	case <-p.stopCh:
	default:
		close(p.stopCh)
	}
	return nil
}

func (p *Platform) poll(ctx context.Context, emit func(gateway.Inbound)) {
	msgs, err := p.fetchUnseen(ctx)
	if err != nil {
		p.log.Warn("email poll failed", "err", err)
		return
	}
	for _, m := range msgs {
		toAddrs := append(append([]string{}, m.To...), m.Cc...)
		bot := ""
		for _, a := range toAddrs {
			a = strings.ToLower(strings.TrimSpace(a))
			for name, addr := range p.botAddr {
				if a == addr {
					bot = name
					break
				}
			}
			if bot != "" {
				break
			}
		}
		if m.Auth != nil && p.cfg.AuthReject() && m.Auth.DMARC != "pass" {
			p.log.Warn("email dropped by authentication policy", "from", m.From, "auth", m.Auth.String())
			continue
		}
		body := strings.TrimSpace(m.Body)
		if len([]rune(body)) > 12000 {
			body = string([]rune(body)[:12000]) + "\n...(truncated)"
		}
		prefix := ""
		if m.Auth != nil {
			prefix = "[mail-auth] " + m.Auth.String() + "\n"
		}
		text := body
		if m.Subject != "" {
			text = "Subject: " + m.Subject + "\n\n" + body
		}
		text = prefix + text
		channelID := encodeChannel(m.From, m.Subject, m.MessageID)
		emit(gateway.Inbound{
			ID: m.MessageID, Platform: "email", ChannelID: channelID, UserID: m.From,
			UserName: m.FromName, Text: text, BotName: bot, ReceivedAt: time.Now(),
		})
	}
}

// Send delivers a reply to the recipient encoded in channelID.
func (p *Platform) Send(ctx context.Context, channelID, text string) error {
	to, subject, msgID := decodeChannel(channelID)
	if to == "" {
		to = channelID
	}
	if subject != "" && !strings.HasPrefix(strings.ToLower(subject), "re:") {
		subject = "Re: " + subject
	}
	from := p.cfg.Username
	for _, a := range p.botAddr {
		if a != "" && from == "" {
			from = a
		}
	}
	_, err := p.SendMail(ctx, from, to, subject, text, msgID)
	return err
}

// SendMail sends an email through the configured SMTP server.
func (p *Platform) SendMail(ctx context.Context, from, to, subject, body, inReplyTo string) (string, error) {
	if from == "" {
		from = p.cfg.Username
	}
	if p.cfg.SMTPHost == "" || p.cfg.Username == "" {
		return "", fmt.Errorf("email: smtp_host and username are required")
	}
	to = strings.TrimSpace(to)
	if _, err := mail.ParseAddress(to); err != nil {
		return "", fmt.Errorf("invalid recipient: %w", err)
	}
	if strings.TrimSpace(subject) == "" {
		subject = "(no subject)"
	}
	msgID := newMessageID(from)
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "From: %s\r\n", from)
	fmt.Fprintf(&buf, "To: %s\r\n", to)
	fmt.Fprintf(&buf, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", subject))
	fmt.Fprintf(&buf, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&buf, "Message-ID: %s\r\n", msgID)
	if inReplyTo != "" {
		fmt.Fprintf(&buf, "In-Reply-To: %s\r\nReferences: %s\r\n", inReplyTo, inReplyTo)
	}
	buf.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&buf)
	_, _ = qp.Write([]byte(body))
	_ = qp.Close()

	rawMsg, err := p.signOutbound(buf.Bytes())
	if err != nil {
		return "", fmt.Errorf("dkim sign: %w", err)
	}

	addr := net.JoinHostPort(p.cfg.SMTPHost, strconv.Itoa(p.cfg.SMTPPort))
	if p.cfg.SMTPPort == 465 {
		tlsConn, err := tls.DialWithDialer(&net.Dialer{Timeout: 20 * time.Second}, "tcp", addr, &tls.Config{ServerName: p.cfg.SMTPHost, MinVersion: tls.VersionTLS12})
		if err != nil {
			return "", err
		}
		c, err := smtp.NewClient(tlsConn, p.cfg.SMTPHost)
		if err != nil {
			tlsConn.Close()
			return "", err
		}
		defer c.Close()
		if err := c.Auth(smtp.PlainAuth("", p.cfg.Username, p.cfg.Password, p.cfg.SMTPHost)); err != nil {
			return "", err
		}
		if err := c.Mail(from); err != nil {
			return "", err
		}
		if err := c.Rcpt(to); err != nil {
			return "", err
		}
		w, err := c.Data()
		if err != nil {
			return "", err
		}
		if _, err := w.Write(rawMsg); err != nil {
			return "", err
		}
		if err := w.Close(); err != nil {
			return "", err
		}
		_ = c.Quit()
		return msgID, nil
	}
	auth := smtp.PlainAuth("", p.cfg.Username, p.cfg.Password, p.cfg.SMTPHost)
	if err := smtp.SendMail(addr, auth, from, []string{to}, rawMsg); err != nil {
		return "", err
	}
	return msgID, nil
}

// SendTool returns the email_send tool bound to a bot's address.
func (p *Platform) SendTool(bot string) []tool.Tool {
	from := p.AddressFor(bot)
	if from == "" {
		from = p.cfg.Username
	}
	send := tool.NewFuncTool("email_send", "以邮件形式发送消息给收件人（高风险外部动作，可能触发人工审批）。",
		json.RawMessage(`{"type":"object","properties":{"to":{"type":"string","description":"收件人邮箱"},"subject":{"type":"string"},"body":{"type":"string"}},"required":["to","body"]}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				To      string `json:"to"`
				Subject string `json:"subject"`
				Body    string `json:"body"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", err
			}
			id, err := p.SendMail(ctx, from, in.To, in.Subject, in.Body, "")
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("已发送邮件给 %s（Message-ID: %s）", in.To, id), nil
		})
	return []tool.Tool{send}
}

func encodeChannel(addr, subject, msgID string) string {
	b, _ := json.Marshal([]string{addr, subject, msgID})
	return "email:" + base64.RawURLEncoding.EncodeToString(b)
}

func decodeChannel(ch string) (addr, subject, msgID string) {
	raw := strings.TrimPrefix(ch, "email:")
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return ch, "", ""
	}
	var parts []string
	if json.Unmarshal(b, &parts) != nil || len(parts) < 3 {
		return ch, "", ""
	}
	return parts[0], parts[1], parts[2]
}

func newMessageID(from string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	domain := "magic-bot.local"
	if i := strings.LastIndex(from, "@"); i >= 0 && i+1 < len(from) {
		domain = from[i+1:]
	}
	return fmt.Sprintf("<%s@%s>", hex.EncodeToString(b[:]), domain)
}

func imapQuote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

type imapConn struct {
	conn net.Conn
	r    *bufio.Reader
	w    *bufio.Writer
	tag  int
}

func dialIMAP(host string, port int, timeout time.Duration) (*imapConn, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	d := &net.Dialer{Timeout: timeout}
	conn, err := tls.DialWithDialer(d, "tcp", addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	if err != nil {
		return nil, err
	}
	c := &imapConn{conn: conn, r: bufio.NewReaderSize(conn, 64*1024), w: bufio.NewWriterSize(conn, 16*1024)}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	line, err := c.r.ReadString('\n')
	if err != nil {
		conn.Close()
		return nil, err
	}
	if !strings.HasPrefix(strings.ToUpper(line), "* OK") {
		conn.Close()
		return nil, fmt.Errorf("imap: unexpected greeting: %s", strings.TrimSpace(line))
	}
	return c, nil
}

func (c *imapConn) close() {
	if c.w != nil {
		_, _ = c.w.WriteString("z LOGOUT\r\n")
		_ = c.w.Flush()
	}
	_ = c.conn.Close()
}

func (c *imapConn) nextTag() string {
	c.tag++
	return fmt.Sprintf("a%d", c.tag)
}

// readLiteralAware reads lines until the tagged completion, collecting any
// literals ({n} followed by n bytes).
type imapResp struct {
	lines    []string
	literals [][]byte
}

func (c *imapConn) readUntil(tag string) (*imapResp, error) {
	resp := &imapResp{}
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(trimmed, tag+" ") {
			// final tagged response
			return resp, nil
		}
		if n, ok := literalSize(trimmed); ok {
			buf := make([]byte, n)
			if _, err := io.ReadFull(c.r, buf); err != nil {
				return nil, err
			}
			resp.literals = append(resp.literals, buf)
			resp.lines = append(resp.lines, trimmed)
			continue
		}
		resp.lines = append(resp.lines, trimmed)
	}
}

func literalSize(line string) (int, bool) {
	i := strings.LastIndex(line, "{")
	if i < 0 || !strings.HasSuffix(line, "}") {
		return 0, false
	}
	n, err := strconv.Atoi(line[i+1 : len(line)-1])
	if err != nil || n < 0 || n > 16<<20 {
		return 0, false
	}
	return n, true
}

func (c *imapConn) cmd(format string, args ...any) (*imapResp, error) {
	tag := c.nextTag()
	if _, err := fmt.Fprintf(c.w, tag+" "+format+"\r\n", args...); err != nil {
		return nil, err
	}
	if err := c.w.Flush(); err != nil {
		return nil, err
	}
	return c.readUntil(tag)
}

type emailMsg struct {
	UID       string
	From      string
	FromName  string
	To        []string
	Cc        []string
	Subject   string
	Body      string
	MessageID string
	Auto      bool
	Auth      *AuthResult
}

func (p *Platform) fetchUnseen(ctx context.Context) ([]*emailMsg, error) {
	c, err := dialIMAP(p.cfg.IMAPHost, p.cfg.IMAPPort, 20*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.close()
	if _, err := c.cmd("LOGIN %s %s", imapQuote(p.cfg.Username), imapQuote(p.cfg.Password)); err != nil {
		return nil, fmt.Errorf("imap login: %w", err)
	}
	if _, err := c.cmd("SELECT INBOX"); err != nil {
		return nil, fmt.Errorf("imap select: %w", err)
	}
	search, err := c.cmd("UID SEARCH UNSEEN")
	if err != nil {
		return nil, err
	}
	var uids []string
	for _, line := range search.lines {
		if strings.HasPrefix(strings.ToUpper(line), "* SEARCH") {
			uids = append(uids, strings.Fields(strings.TrimSpace(line))[2:]...)
		}
	}
	if len(uids) == 0 {
		return nil, nil
	}
	if len(uids) > 20 {
		uids = uids[:20]
	}
	var out []*emailMsg
	for _, uid := range uids {
		if ctx.Err() != nil {
			return out, nil
		}
		resp, err := c.cmd("UID FETCH %s (BODY.PEEK[])", uid)
		if err != nil || len(resp.literals) == 0 {
			continue
		}
		rawMsg := resp.literals[len(resp.literals)-1]
		msg, err := parseEmail(rawMsg)
		if err != nil {
			continue
		}
		msg.Auth = p.verifyInbound(ctx, rawMsg, msg.From)
		msg.UID = uid
		// Skip auto-generated and our own messages to avoid loops.
		if msg.isAuto() || strings.EqualFold(msg.From, p.cfg.Username) {
			_, _ = c.cmd("UID STORE %s +FLAGS (\\Seen)", uid)
			continue
		}
		out = append(out, msg)
		_, _ = c.cmd("UID STORE %s +FLAGS (\\Seen)", uid)
	}
	return out, nil
}

func parseEmail(raw []byte) (*emailMsg, error) {
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	dec := new(mime.WordDecoder)
	subj, _ := dec.DecodeHeader(m.Header.Get("Subject"))
	fromAddr, fromName := "", ""
	if addr, err := mail.ParseAddress(m.Header.Get("From")); err == nil {
		fromAddr, fromName = addr.Address, addr.Name
	} else {
		fromAddr = strings.TrimSpace(m.Header.Get("From"))
	}
	msg := &emailMsg{From: strings.ToLower(fromAddr), FromName: fromName, Subject: subj, MessageID: strings.TrimSpace(m.Header.Get("Message-ID"))}
	msg.To = parseAddressList(m.Header.Get("To"))
	msg.Cc = parseAddressList(m.Header.Get("Cc"))
	if xot := m.Header.Get("X-Original-To"); xot != "" {
		msg.To = append(msg.To, strings.ToLower(strings.TrimSpace(xot)))
	}
	msg.Body = extractBody(m)
	auto := strings.ToLower(m.Header.Get("Auto-Submitted"))
	prec := strings.ToLower(m.Header.Get("Precedence"))
	msg.Auto = (auto != "" && auto != "no") || prec == "bulk" || prec == "junk" || prec == "list"
	return msg, nil
}

func (m *emailMsg) isAuto() bool { return m.Auto }

func parseAddressList(h string) []string {
	if strings.TrimSpace(h) == "" {
		return nil
	}
	addrs, err := mail.ParseAddressList(h)
	if err != nil {
		var out []string
		for _, part := range strings.Split(h, ",") {
			if p := strings.ToLower(strings.TrimSpace(part)); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, strings.ToLower(a.Address))
	}
	return out
}

func extractBody(m *mail.Message) string {
	return extractBodyPart(m.Header.Get("Content-Type"), m.Header.Get("Content-Transfer-Encoding"), m.Body)
}

func extractBodyPart(contentType, enc string, r io.Reader) string {
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if strings.HasPrefix(mediaType, "multipart/") {
		mr := multipart.NewReader(r, params["boundary"])
		fallback := ""
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			pm, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
			if pm == "text/plain" || pm == "" {
				data, _ := io.ReadAll(io.LimitReader(part, 1<<20))
				part.Close()
				return decodeTransfer(part.Header.Get("Content-Transfer-Encoding"), data)
			}
			if pm == "text/html" && fallback == "" {
				data, _ := io.ReadAll(io.LimitReader(part, 1<<20))
				part.Close()
				fallback = stripHTML(decodeTransfer(part.Header.Get("Content-Transfer-Encoding"), data))
				continue
			}
			// Nested multipart/alternative
			if strings.HasPrefix(pm, "multipart/") {
				nested := extractBodyPart(part.Header.Get("Content-Type"), "", part)
				part.Close()
				if strings.TrimSpace(nested) != "" {
					fallback = nested
				}
				continue
			}
			part.Close()
		}
		return fallback
	}
	if mediaType == "text/html" {
		data, _ := io.ReadAll(io.LimitReader(r, 1<<20))
		return stripHTML(decodeTransfer(enc, data))
	}
	data, _ := io.ReadAll(io.LimitReader(r, 1<<20))
	return decodeTransfer(enc, data)
}

func stripHTML(s string) string {
	inTag := false
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '<':
			inTag = true
		case '>':
			inTag = false
			b.WriteByte(' ')
		default:
			if !inTag {
				b.WriteRune(r)
			}
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func decodeTransfer(enc string, data []byte) string {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "base64":
		if b, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, bytes.NewReader(bytes.TrimSpace(data)))); err == nil {
			return string(b)
		}
	case "quoted-printable":
		if b, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(data))); err == nil {
			return string(b)
		}
	}
	return string(data)
}
