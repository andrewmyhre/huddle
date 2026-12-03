package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// TLS modes of an SMTP backend. There is no plaintext mode: a password and a
// message never cross the network in the clear.
const (
	// TLSStartTLS connects in plaintext (typically port 587) and upgrades
	// with STARTTLS; a server that does not offer it is refused.
	TLSStartTLS = "starttls"
	// TLSImplicit speaks TLS from the first byte (typically port 465).
	TLSImplicit = "implicit"
)

// DialFunc opens the connection to the SMTP server. The server package's one
// refuses addresses that are not public; a test's dials the in-process fake.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// SMTPConfig is an SMTP backend. Username and Password are both set or both
// empty.
type SMTPConfig struct {
	Host     string
	Port     int
	TLS      string
	Username string
	Password string
	// Dial opens connections; nil dials directly.
	Dial DialFunc
	// TLSConfig is the base TLS configuration; nil uses the system roots. Its
	// ServerName is always set to Host. Tests trust their own certificate
	// with it.
	TLSConfig *tls.Config
	// Timeout bounds the whole send; 0 means 30 seconds.
	Timeout time.Duration
}

// ConnectError is a failure to reach or start talking to an SMTP server: the
// dial, the greeting, or the TLS handshake. Its text is fixed and carries no
// address, banner or certificate detail, so a caller that shows it to a person
// cannot be used to probe what an arbitrary host answers; the cause is kept
// for Unwrap, for a log.
type ConnectError struct{ Err error }

func (e *ConnectError) Error() string { return "could not reach the SMTP server" }
func (e *ConnectError) Unwrap() error { return e.Err }

type smtpSender struct{ c SMTPConfig }

func newSMTP(c SMTPConfig) (Sender, error) {
	if c.Host == "" || strings.ContainsAny(c.Host, " \t\r\n/@") {
		return nil, errors.New("the SMTP host is not a host name")
	}
	if c.Port < 1 || c.Port > 65535 {
		return nil, errors.New("the SMTP port is not between 1 and 65535")
	}
	if c.TLS != TLSStartTLS && c.TLS != TLSImplicit {
		return nil, fmt.Errorf("the SMTP TLS mode must be %q or %q", TLSStartTLS, TLSImplicit)
	}
	if (c.Username == "") != (c.Password == "") {
		return nil, errors.New("the SMTP username and password go together")
	}
	return &smtpSender{c: c}, nil
}

func (s *smtpSender) Send(ctx context.Context, m Message) (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	at := strings.LastIndexByte(m.From.Email, '@')
	id, err := messageID(m.From.Email[at+1:])
	if err != nil {
		return "", err
	}
	body, err := build(m, id, time.Now())
	if err != nil {
		return "", err
	}
	timeout := s.c.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dial := s.c.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	conn, err := dial(ctx, "tcp", net.JoinHostPort(s.c.Host, strconv.Itoa(s.c.Port)))
	if err != nil {
		return "", &ConnectError{Err: fmt.Errorf("connect to the SMTP server: %w", err)}
	}
	// The timeout and a cancelled context both close the connection, which
	// ends a stuck exchange.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer conn.Close()

	cfg := &tls.Config{}
	if s.c.TLSConfig != nil {
		cfg = s.c.TLSConfig.Clone()
	}
	cfg.ServerName = s.c.Host
	if s.c.TLS == TLSImplicit {
		conn = tls.Client(conn, cfg)
	}
	c, err := smtp.NewClient(conn, s.c.Host)
	if err != nil {
		return "", &ConnectError{Err: fmt.Errorf("SMTP greeting: %w", err)}
	}
	defer c.Close()
	if s.c.TLS == TLSStartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return "", &ConnectError{Err: errors.New("the SMTP server does not offer STARTTLS, and a plaintext connection is never used")}
		}
		if err := c.StartTLS(cfg); err != nil {
			return "", &ConnectError{Err: fmt.Errorf("SMTP STARTTLS: %w", err)}
		}
	}
	if s.c.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.c.Username, s.c.Password, s.c.Host)); err != nil {
			return "", fmt.Errorf("SMTP authentication: %w", err)
		}
	}
	if err := c.Mail(m.From.Email); err != nil {
		return "", fmt.Errorf("SMTP sender refused: %w", err)
	}
	for _, rcpt := range append(append([]string(nil), m.To...), m.Cc...) {
		if err := c.Rcpt(rcpt); err != nil {
			return "", fmt.Errorf("SMTP recipient refused: %w", err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return "", fmt.Errorf("SMTP DATA: %w", err)
	}
	if _, err := w.Write(body); err != nil {
		return "", fmt.Errorf("SMTP DATA: %w", err)
	}
	if err := w.Close(); err != nil {
		return "", fmt.Errorf("SMTP message refused: %w", err)
	}
	_ = c.Quit()
	return id, nil
}
