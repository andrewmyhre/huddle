// Package mail sends an organization's email (IMM-2753, epic IMM-2752). A
// Sender is one configured backend, either AWS SES (the SESv2 API, signed by
// the AWS SDK) or SMTP, and Fake stands in for both in tests: nothing in this
// repository's tests sends a real message or calls AWS.
//
// The package knows nothing about organizations, secrets or HTTP routes. The
// server package opens an organization's sealed credentials, builds a Config
// and calls New; IMM-2754's Huddle Mail tool builds a Message and calls Send.
//
// Every Message is validated before it reaches a backend: addresses are
// parsed, and no header value may carry a CR or LF, so a subject or a display
// name taken from an agent cannot inject a header or a recipient.
package mail

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net/mail"
	"strings"
	"sync"
	"unicode/utf8"
)

// Limits on one message. They bound what a caller can ask a backend for; the
// Huddle Mail tool applies its own, tighter ones.
const (
	// MaxRecipients is the most To and Cc addresses together.
	MaxRecipients = 50
	// MaxSubjectBytes is the longest subject (RFC 5322's line limit).
	MaxSubjectBytes = 998
	// MaxBodyBytes is the longest text or HTML part.
	MaxBodyBytes = 1 << 20
	// MaxAttachments is the most attachments on one message.
	MaxAttachments = 5
	// MaxAttachmentBytes is the most the attachments of one message hold
	// together, before encoding. Receiving servers commonly refuse above
	// 25 MB once base64 has grown it by a third.
	MaxAttachmentBytes = 10 << 20
)

// Address is a mailbox: an optional display name and an address.
type Address struct {
	Name  string
	Email string
}

// String is the RFC 5322 form, encoded and quoted where the name needs it.
func (a Address) String() string {
	return (&mail.Address{Name: a.Name, Address: a.Email}).String()
}

// Attachment is one file sent with a message.
type Attachment struct {
	// Filename is shown to the recipient: no path, no control character and
	// no quote or backslash (the Validate rules).
	Filename string
	// ContentType is a media type such as text/csv; application/octet-stream
	// when the sender does not know.
	ContentType string
	Data        []byte
}

// Message is one email. To and Cc are bare addresses; there is no Bcc.
type Message struct {
	From    Address
	ReplyTo string
	To      []string
	Cc      []string
	Subject string
	Text    string
	HTML    string
	// Attachments are sent with the body (IMM-2754).
	Attachments []Attachment
}

// Sender sends a Message through one backend. It returns the backend's
// message id when it has one (SES) or the Message-ID header it generated
// (SMTP), for the audit row. A Sender is safe for concurrent use.
type Sender interface {
	Send(ctx context.Context, m Message) (messageID string, err error)
}

// ErrInvalid is the error a refused Message wraps; its text says why and
// never quotes a secret.
var ErrInvalid = errors.New("invalid message")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// headerSafe reports whether s can sit in a header: no CR, LF or NUL.
func headerSafe(s string) bool { return !strings.ContainsAny(s, "\r\n\x00") }

// bareAddress parses one address that must be a plain mailbox: no display
// name, no group, no comment, and a domain.
func bareAddress(field, s string) (string, error) {
	if !headerSafe(s) {
		return "", invalid("%s holds a line break", field)
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s {
		return "", invalid("%s is not a plain email address", field)
	}
	at := strings.LastIndexByte(s, '@')
	if at < 1 || !strings.Contains(s[at+1:], ".") || len(s) > 254 {
		return "", invalid("%s is not a plain email address", field)
	}
	return s, nil
}

// Validate reports why m cannot be sent, or nil.
func (m Message) Validate() error {
	if _, err := bareAddress("the sender", m.From.Email); err != nil {
		return err
	}
	if !headerSafe(m.From.Name) || !utf8.ValidString(m.From.Name) {
		return invalid("the sender's name holds a line break")
	}
	if m.ReplyTo != "" {
		if _, err := bareAddress("the reply-to address", m.ReplyTo); err != nil {
			return err
		}
	}
	if len(m.To) == 0 {
		return invalid("there is no recipient")
	}
	if len(m.To)+len(m.Cc) > MaxRecipients {
		return invalid("more than %d recipients", MaxRecipients)
	}
	for _, a := range m.To {
		if _, err := bareAddress("a recipient", a); err != nil {
			return err
		}
	}
	for _, a := range m.Cc {
		if _, err := bareAddress("a cc recipient", a); err != nil {
			return err
		}
	}
	if m.Subject == "" || len(m.Subject) > MaxSubjectBytes || !headerSafe(m.Subject) || !utf8.ValidString(m.Subject) {
		return invalid("the subject is empty, over %d bytes, or holds a line break", MaxSubjectBytes)
	}
	if m.Text == "" && m.HTML == "" {
		return invalid("the message has no body")
	}
	if len(m.Text) > MaxBodyBytes || len(m.HTML) > MaxBodyBytes || !utf8.ValidString(m.Text) || !utf8.ValidString(m.HTML) {
		return invalid("a body is over %d bytes or is not UTF-8", MaxBodyBytes)
	}
	return m.validateAttachments()
}

func (m Message) validateAttachments() error {
	if len(m.Attachments) > MaxAttachments {
		return invalid("more than %d attachments", MaxAttachments)
	}
	total := 0
	for _, a := range m.Attachments {
		if a.Filename == "" || len(a.Filename) > 255 || !utf8.ValidString(a.Filename) ||
			strings.ContainsFunc(a.Filename, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '"' || r == '\\' || r == '/' }) {
			return invalid("an attachment's file name is empty, too long, or holds a control character, quote, slash or backslash")
		}
		if _, _, err := mime.ParseMediaType(a.ContentType); err != nil || strings.ContainsAny(a.ContentType, "\r\n\x00") {
			return invalid("an attachment's content type is not a media type")
		}
		if len(a.Data) == 0 {
			return invalid("an attachment is empty")
		}
		total += len(a.Data)
		if total > MaxAttachmentBytes {
			return invalid("the attachments are over %d bytes together", MaxAttachmentBytes)
		}
	}
	return nil
}

// messageID mints a Message-ID header value for a sender in domain.
func messageID(domain string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "<" + hex.EncodeToString(b[:]) + "@" + domain + ">", nil
}

// Fake is a Sender that records what it was given, for tests of everything
// that sends. Err, when set, is returned instead of recording.
type Fake struct {
	mu   sync.Mutex
	sent []Message
	// Err is returned by Send when not nil.
	Err error
}

// Send records m after the same validation a real backend applies.
func (f *Fake) Send(_ context.Context, m Message) (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return "", f.Err
	}
	f.sent = append(f.sent, m)
	return fmt.Sprintf("fake-%d", len(f.sent)), nil
}

// Sent returns what was sent, oldest first.
func (f *Fake) Sent() []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Message(nil), f.sent...)
}

// Redact is err's text with every non-empty secret replaced, for an error
// that is shown to a person: a backend's answer can echo a credential back.
func Redact(err error, secrets ...string) string {
	s := err.Error()
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}

// Kinds of backend.
const (
	KindSES  = "ses"
	KindSMTP = "smtp"
)

// Config is one backend's settings, with its secrets open.
type Config struct {
	Kind string
	SES  SESConfig
	SMTP SMTPConfig
}

// New builds the Sender c describes, or says why it cannot.
func New(c Config) (Sender, error) {
	switch c.Kind {
	case KindSES:
		return newSES(c.SES)
	case KindSMTP:
		return newSMTP(c.SMTP)
	}
	return nil, fmt.Errorf("unknown email backend kind %q", c.Kind)
}
