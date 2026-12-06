// Package mail sends Fieldline's transactional email over Gmail SMTP.
//
// One mailbox sits behind every message (GMAIL_ACCOUNT). Personalisation is
// only the From display name, never the address:
//
//   - Fieldline          the default brand name
//   - Fieldline Updates  notifications, digests and product updates
//   - Fieldline Support  account recovery and support replies
//   - "<Name> via Fieldline"  invitations and other person-triggered mail
//
// Site crews open mail from a person they know more readily than mail from an
// app, so invitations and member-triggered updates use ViaName.
package mail

import (
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// Display names shown to recipients.
const (
	NameBrand   = "Fieldline"
	NameUpdates = "Fieldline Updates"
	NameSupport = "Fieldline Support"

	viaSuffix = " via Fieldline"

	defaultHost = "smtp.gmail.com"
	defaultPort = 587

	sendTimeout = 30 * time.Second
)

// Message is one plain-text email. From is a display name only; the address is
// always the configured account.
type Message struct {
	To      string
	Subject string
	Text    string
	From    string // display name; empty means NameBrand
	ReplyTo string
}

// Mailer sends through one Gmail account with an app password.
type Mailer struct {
	Host     string
	Port     int
	Account  string
	Password string
}

// New builds a Mailer pointed at Gmail. It still needs Account and Password.
func New(account, password string) *Mailer {
	return &Mailer{Host: defaultHost, Port: defaultPort, Account: account, Password: password}
}

// Enabled reports whether the mailer has credentials to send with.
func (m *Mailer) Enabled() bool {
	return m != nil && m.Account != "" && m.Password != ""
}

// ViaName turns an actor's name into a person-triggered display name, e.g.
// "Raj via Fieldline". An empty actor falls back to the brand name.
func ViaName(actor string) string {
	actor = strings.TrimSpace(sanitize(actor))
	if actor == "" {
		return NameBrand
	}
	return actor + viaSuffix
}

// Send delivers one message. It is safe to call on a nil or unconfigured
// Mailer only through Enabled first; unconfigured Send returns an error.
func (m *Mailer) Send(msg Message) error {
	if !m.Enabled() {
		return errors.New("mail: GMAIL_ACCOUNT and APP_PASSWORD are not set")
	}
	to, data, err := m.build(msg)
	if err != nil {
		return err
	}
	// smtp.SendMail has no timeout, so dial and drive the client ourselves
	// under one deadline for the whole exchange.
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(m.Host, strconv.Itoa(m.Port)), sendTimeout)
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(sendTimeout))
	c, err := smtp.NewClient(conn, m.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if err := c.StartTLS(&tls.Config{ServerName: m.Host}); err != nil {
		return err
	}
	if err := c.Auth(smtp.PlainAuth("", m.Account, m.Password, m.Host)); err != nil {
		return err
	}
	if err := c.Mail(m.Account); err != nil {
		return err
	}
	for _, addr := range to {
		if err := c.Rcpt(addr); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// build returns the envelope recipients and the raw RFC 5322 message.
func (m *Mailer) build(msg Message) ([]string, []byte, error) {
	to, err := mail.ParseAddress(msg.To)
	if err != nil {
		return nil, nil, fmt.Errorf("mail: invalid recipient %q: %w", msg.To, err)
	}
	display := strings.TrimSpace(sanitize(msg.From))
	if display == "" {
		display = NameBrand
	}
	from := (&mail.Address{Name: display, Address: m.Account}).String()

	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to.String() + "\r\n")
	b.WriteString("Subject: " + encodeSubject(sanitize(msg.Subject)) + "\r\n")
	if msg.ReplyTo != "" {
		if reply, err := mail.ParseAddress(msg.ReplyTo); err == nil {
			b.WriteString("Reply-To: " + reply.String() + "\r\n")
		}
	}
	b.WriteString("Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("Content-Transfer-Encoding: 8bit\r\n")
	b.WriteString("\r\n")
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(msg.Text, "\r\n", "\n"), "\n", "\r\n"))
	return []string{to.Address}, []byte(b.String()), nil
}

// encodeSubject RFC 2047-encodes a subject that carries non-ASCII text.
func encodeSubject(s string) string {
	for _, r := range s {
		if r > 127 {
			return mime.QEncoding.Encode("UTF-8", s)
		}
	}
	return s
}

// sanitize removes CR/LF so a crafted name or subject cannot inject headers.
func sanitize(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}
