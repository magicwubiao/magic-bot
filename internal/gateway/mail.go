package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// Mailer delivers transactional account emails (verification, password reset,
// team invitations). When no Mailer is configured the HTTP server disables
// email-dependent flows and falls back to returning shareable links.
type Mailer interface {
	Send(ctx context.Context, to, subject, body string) error
}

// SMTPMailer sends plain-text mail through an SMTP relay (implicit TLS on port
// 465, STARTTLS via smtp.SendMail otherwise).
type SMTPMailer struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	FromName string
}

// Send implements Mailer.
func (m *SMTPMailer) Send(_ context.Context, to, subject, body string) error {
	if m == nil || strings.TrimSpace(m.Host) == "" {
		return fmt.Errorf("smtp host is not configured")
	}
	if m.Port == 0 {
		m.Port = 587
	}
	from := strings.TrimSpace(m.From)
	if from == "" {
		from = m.Username
	}
	if from == "" {
		return fmt.Errorf("smtp sender is not configured")
	}
	if strings.TrimSpace(to) == "" {
		return fmt.Errorf("recipient is required")
	}
	if strings.TrimSpace(subject) == "" {
		subject = "(no subject)"
	}
	headerFrom := from
	if m.FromName != "" {
		headerFrom = (&mail.Address{Name: m.FromName, Address: from}).String()
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "From: %s\r\n", headerFrom)
	fmt.Fprintf(&buf, "To: %s\r\n", to)
	fmt.Fprintf(&buf, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", subject))
	fmt.Fprintf(&buf, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	buf.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n")
	buf.WriteString(body)

	addr := net.JoinHostPort(m.Host, strconv.Itoa(m.Port))
	if m.Port == 465 {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 20 * time.Second}, "tcp", addr, &tls.Config{ServerName: m.Host, MinVersion: tls.VersionTLS12})
		if err != nil {
			return err
		}
		c, err := smtp.NewClient(conn, m.Host)
		if err != nil {
			_ = conn.Close()
			return err
		}
		defer c.Close()
		if m.Username != "" {
			if err := c.Auth(smtp.PlainAuth("", m.Username, m.Password, m.Host)); err != nil {
				return err
			}
		}
		if err := c.Mail(from); err != nil {
			return err
		}
		if err := c.Rcpt(to); err != nil {
			return err
		}
		w, err := c.Data()
		if err != nil {
			return err
		}
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
		return c.Quit()
	}
	var auth smtp.Auth
	if m.Username != "" {
		auth = smtp.PlainAuth("", m.Username, m.Password, m.Host)
	}
	return smtp.SendMail(addr, auth, from, []string{to}, buf.Bytes())
}
