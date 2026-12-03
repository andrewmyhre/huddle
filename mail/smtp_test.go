package mail

import (
	"context"
	"errors"
	"io"
	"mime"
	"net"
	netmail "net/mail"
	"strings"
	"testing"
	"time"
)

func goodMessage() Message {
	return Message{
		From:    Address{Name: "Planner (Acme)", Email: "planner.acme@mail.acme.test"},
		ReplyTo: "ada@acme.test",
		To:      []string{"bob@acme.test"},
		Cc:      []string{"cy@acme.test"},
		Subject: "Weekly plan",
		Text:    "Hello Bob.\nSecond line.",
		HTML:    "<p>Hello Bob.</p>",
	}
}

// TestSMTPSendsThroughSTARTTLS: the message reaches the server over TLS,
// authenticated, with every header in place and no Bcc.
func TestSMTPSendsThroughSTARTTLS(t *testing.T) {
	t.Parallel()
	srv := newFakeSMTP(t, nil)
	s, err := New(Config{Kind: KindSMTP, SMTP: srv.config(TLSStartTLS)})
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Send(context.Background(), goodMessage())
	if err != nil {
		t.Fatal(err)
	}
	got := srv.received()
	if len(got) != 1 {
		t.Fatalf("%d messages, want 1", len(got))
	}
	r := got[0]
	if !r.TLS {
		t.Error("the message crossed the network without TLS")
	}
	if r.Auth != "\x00mailer\x00s3cret-smtp-password" {
		t.Errorf("auth = %q", r.Auth)
	}
	if r.From != "planner.acme@mail.acme.test" {
		t.Errorf("envelope from = %q", r.From)
	}
	if strings.Join(r.Rcpts, ",") != "bob@acme.test,cy@acme.test" {
		t.Errorf("envelope recipients = %v, want To then Cc", r.Rcpts)
	}
	msg, err := netmail.ReadMessage(strings.NewReader(r.Data))
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"To": "<bob@acme.test>", "Cc": "<cy@acme.test>", "Reply-To": "ada@acme.test",
		"Subject": "Weekly plan", "Message-ID": id,
	} {
		if g := msg.Header.Get(k); g != want {
			t.Errorf("header %s = %q, want %q", k, g, want)
		}
	}
	from, err := msg.Header.AddressList("From")
	if err != nil || len(from) != 1 || from[0].Name != "Planner (Acme)" || from[0].Address != "planner.acme@mail.acme.test" {
		t.Errorf("From = %v, %v", from, err)
	}
	if !strings.HasSuffix(id, "@mail.acme.test>") {
		t.Errorf("message id %q is not at the sender's domain", id)
	}
	if msg.Header.Get("Bcc") != "" || strings.Contains(strings.ToLower(r.Data), "bcc:") {
		t.Error("a Bcc header was written")
	}
	mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/alternative" || params["boundary"] == "" {
		t.Fatalf("content type = %q %v %v", mt, params, err)
	}
	body, _ := io.ReadAll(msg.Body)
	if !strings.Contains(string(body), "text/plain") || !strings.Contains(string(body), "text/html") ||
		!strings.Contains(string(body), "Second line.") || !strings.Contains(string(body), "<p>Hello Bob.</p>") {
		t.Errorf("body parts missing:\n%s", body)
	}
}

func TestSMTPImplicitTLS(t *testing.T) {
	t.Parallel()
	srv := newFakeSMTP(t, func(s *fakeSMTP) { s.implicit = true })
	s, err := New(Config{Kind: KindSMTP, SMTP: srv.config(TLSImplicit)})
	if err != nil {
		t.Fatal(err)
	}
	m := goodMessage()
	m.HTML = ""
	if _, err := s.Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	got := srv.received()
	if len(got) != 1 || !got[0].TLS {
		t.Fatalf("received %+v", got)
	}
	msg, _ := netmail.ReadMessage(strings.NewReader(got[0].Data))
	if mt, _, _ := mime.ParseMediaType(msg.Header.Get("Content-Type")); mt != "text/plain" {
		t.Errorf("a text-only message is %q", mt)
	}
}

// TestSMTPNeverFallsBackToPlaintext: a server that does not offer STARTTLS
// is refused before the password or the message is sent.
func TestSMTPNeverFallsBackToPlaintext(t *testing.T) {
	t.Parallel()
	srv := newFakeSMTP(t, func(s *fakeSMTP) { s.noSTARTTLS = true })
	s, _ := New(Config{Kind: KindSMTP, SMTP: srv.config(TLSStartTLS)})
	_, err := s.Send(context.Background(), goodMessage())
	if ce := asConnectError(t, err); !strings.Contains(ce.Unwrap().Error(), "STARTTLS") {
		t.Fatalf("cause = %v", ce.Unwrap())
	}
	if n := srv.authAttempts(); n != 0 {
		t.Errorf("the password was offered %d times to a server with no TLS", n)
	}
	if len(srv.received()) != 0 {
		t.Error("a message reached a server with no TLS")
	}
}

// TestSMTPFailures: each protocol refusal is an error, and nothing is stored.
func TestSMTPFailures(t *testing.T) {
	t.Parallel()
	t.Run("bad password", func(t *testing.T) {
		t.Parallel()
		srv := newFakeSMTP(t, func(s *fakeSMTP) { s.echoPassword = true })
		cfg := srv.config(TLSStartTLS)
		cfg.Password = "wrong-password-value"
		s, _ := New(Config{Kind: KindSMTP, SMTP: cfg})
		_, err := s.Send(context.Background(), goodMessage())
		if err == nil || !strings.Contains(err.Error(), "authentication") {
			t.Fatalf("err = %v", err)
		}
		// The server echoed the password into its answer: Redact removes it.
		if !strings.Contains(err.Error(), "wrong-password-value") {
			t.Fatal("the fake server did not echo the password, so this test proves nothing")
		}
		if got := Redact(err, cfg.Password); strings.Contains(got, "wrong-password-value") || !strings.Contains(got, "[redacted]") {
			t.Errorf("Redact left the password: %q", got)
		}
		if len(srv.received()) != 0 {
			t.Error("a message was sent after a failed login")
		}
	})
	t.Run("recipient refused", func(t *testing.T) {
		t.Parallel()
		srv := newFakeSMTP(t, func(s *fakeSMTP) { s.refuseRcpt = "cy@acme.test" })
		s, _ := New(Config{Kind: KindSMTP, SMTP: srv.config(TLSStartTLS)})
		_, err := s.Send(context.Background(), goodMessage())
		if err == nil || !strings.Contains(err.Error(), "recipient refused") {
			t.Fatalf("err = %v", err)
		}
		if len(srv.received()) != 0 {
			t.Error("a message was delivered although a recipient was refused")
		}
	})
	t.Run("untrusted certificate", func(t *testing.T) {
		t.Parallel()
		srv := newFakeSMTP(t, nil)
		cfg := srv.config(TLSStartTLS)
		cfg.TLSConfig = nil // system roots do not trust the test certificate
		s, _ := New(Config{Kind: KindSMTP, SMTP: cfg})
		_, err := s.Send(context.Background(), goodMessage())
		asConnectError(t, err)
		if srv.authAttempts() != 0 || len(srv.received()) != 0 {
			t.Error("credentials or a message went to a server whose certificate failed")
		}
	})
	t.Run("dial error", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("refused by the dialer")
		cfg := SMTPConfig{Host: "smtp.test", Port: 587, TLS: TLSStartTLS,
			Dial: func(context.Context, string, string) (net.Conn, error) { return nil, boom }}
		s, _ := New(Config{Kind: KindSMTP, SMTP: cfg})
		_, err := s.Send(context.Background(), goodMessage())
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want the dialer's error", err)
		}
		if ce := asConnectError(t, err); strings.Contains(ce.Error(), "refused by the dialer") {
			t.Errorf("the connect error's text carries the cause: %q", ce.Error())
		}
	})
	t.Run("refusing greeting", func(t *testing.T) {
		t.Parallel()
		srv := newFakeSMTP(t, func(s *fakeSMTP) { s.badBanner = "554 no service, secret-banner-text" })
		s, _ := New(Config{Kind: KindSMTP, SMTP: srv.config(TLSStartTLS)})
		_, err := s.Send(context.Background(), goodMessage())
		ce := asConnectError(t, err)
		if strings.Contains(ce.Error(), "secret-banner") || !strings.Contains(ce.Unwrap().Error(), "secret-banner") {
			t.Errorf("banner in text %q or missing from the cause %v", ce.Error(), ce.Unwrap())
		}
	})
	t.Run("stalled server", func(t *testing.T) {
		t.Parallel()
		srv := newFakeSMTP(t, func(s *fakeSMTP) { s.stall = true })
		cfg := srv.config(TLSStartTLS)
		cfg.Timeout = 300 * time.Millisecond
		s, _ := New(Config{Kind: KindSMTP, SMTP: cfg})
		start := time.Now()
		_, err := s.Send(context.Background(), goodMessage())
		asConnectError(t, err) // no greeting: a connect failure, with no banner to show
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("a stalled server held the send for %v, want about 300ms", d)
		}
	})
	t.Run("cancelled context", func(t *testing.T) {
		t.Parallel()
		srv := newFakeSMTP(t, func(s *fakeSMTP) { s.stall = true })
		s, _ := New(Config{Kind: KindSMTP, SMTP: srv.config(TLSStartTLS)})
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(200*time.Millisecond, cancel)
		start := time.Now()
		if _, err := s.Send(ctx, goodMessage()); err == nil {
			t.Fatal("a cancelled send was not an error")
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("a cancelled send took %v", d)
		}
	})
}

func TestSMTPConfigRefusals(t *testing.T) {
	t.Parallel()
	ok := SMTPConfig{Host: "smtp.example.com", Port: 587, TLS: TLSStartTLS, Username: "u", Password: "p"}
	if _, err := New(Config{Kind: KindSMTP, SMTP: ok}); err != nil {
		t.Fatalf("the control config is refused: %v", err)
	}
	for name, mod := range map[string]func(*SMTPConfig){
		"no host":            func(c *SMTPConfig) { c.Host = "" },
		"host with a path":   func(c *SMTPConfig) { c.Host = "a/b" },
		"host with userinfo": func(c *SMTPConfig) { c.Host = "u@h" },
		"port 0":             func(c *SMTPConfig) { c.Port = 0 },
		"port 65536":         func(c *SMTPConfig) { c.Port = 65536 },
		"plaintext":          func(c *SMTPConfig) { c.TLS = "none" },
		"no tls mode":        func(c *SMTPConfig) { c.TLS = "" },
		"user without pw":    func(c *SMTPConfig) { c.Password = "" },
		"pw without user":    func(c *SMTPConfig) { c.Username = "" },
	} {
		c := ok
		mod(&c)
		if _, err := New(Config{Kind: KindSMTP, SMTP: c}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := New(Config{Kind: "pigeon"}); err == nil {
		t.Error("an unknown kind was accepted")
	}
	// Port 1 and 65535 are the edges that are allowed.
	for _, p := range []int{1, 65535} {
		c := ok
		c.Port = p
		if _, err := New(Config{Kind: KindSMTP, SMTP: c}); err != nil {
			t.Errorf("port %d refused: %v", p, err)
		}
	}
	// An unauthenticated relay is allowed: both empty.
	c := ok
	c.Username, c.Password = "", ""
	if _, err := New(Config{Kind: KindSMTP, SMTP: c}); err != nil {
		t.Errorf("no credentials refused: %v", err)
	}
}

// TestMessageValidation: what a backend never sees. Each refusal wraps
// ErrInvalid, and a control (the good message) proves the table is not
// refusing everything.
func TestMessageValidation(t *testing.T) {
	t.Parallel()
	if err := goodMessage().Validate(); err != nil {
		t.Fatalf("the control message is refused: %v", err)
	}
	long := strings.Repeat("a", MaxSubjectBytes+1)
	many := make([]string, MaxRecipients+1)
	for i := range many {
		many[i] = "x@acme.test"
	}
	for name, mod := range map[string]func(*Message){
		"subject line break":      func(m *Message) { m.Subject = "hi\r\nBcc: evil@evil.test" },
		"subject LF":              func(m *Message) { m.Subject = "hi\nBcc: evil@evil.test" },
		"subject empty":           func(m *Message) { m.Subject = "" },
		"subject too long":        func(m *Message) { m.Subject = long },
		"subject not utf-8":       func(m *Message) { m.Subject = "a\xffb" },
		"from name line break":    func(m *Message) { m.From.Name = "A\r\nBcc: evil@evil.test" },
		"from not an address":     func(m *Message) { m.From.Email = "nobody" },
		"from with a name":        func(m *Message) { m.From.Email = "A <a@acme.test>" },
		"recipient with a name":   func(m *Message) { m.To = []string{"Bob <bob@acme.test>"} },
		"recipient line break":    func(m *Message) { m.To = []string{"bob@acme.test\r\nBcc: evil@evil.test"} },
		"recipient no domain dot": func(m *Message) { m.To = []string{"bob@localhost"} },
		"cc line break":           func(m *Message) { m.Cc = []string{"cy@acme.test\nBcc: evil@evil.test"} },
		"cc invalid":              func(m *Message) { m.Cc = []string{"cy"} },
		"reply-to line break":     func(m *Message) { m.ReplyTo = "a@acme.test\r\nBcc: e@e.test" },
		"reply-to invalid":        func(m *Message) { m.ReplyTo = "nope" },
		"no recipient":            func(m *Message) { m.To = nil },
		"too many recipients":     func(m *Message) { m.To = many },
		"no body":                 func(m *Message) { m.Text, m.HTML = "", "" },
		"text too big":            func(m *Message) { m.Text = strings.Repeat("a", MaxBodyBytes+1) },
		"html not utf-8":          func(m *Message) { m.HTML = "\xff" },
	} {
		m := goodMessage()
		mod(&m)
		err := m.Validate()
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ErrInvalid", name, err)
		}
	}
	// The limits' edges are allowed.
	m := goodMessage()
	m.Subject = strings.Repeat("a", MaxSubjectBytes)
	m.To = many[:MaxRecipients]
	m.Cc = nil
	m.Text = strings.Repeat("a", MaxBodyBytes)
	if err := m.Validate(); err != nil {
		t.Errorf("a message at every limit is refused: %v", err)
	}
	m.To = many[:MaxRecipients-1]
	m.Cc = many[:1]
	if err := m.Validate(); err != nil {
		t.Errorf("To and Cc together at the limit are refused: %v", err)
	}
	m.Cc = many[:2]
	if err := m.Validate(); err == nil {
		t.Error("To and Cc together over the limit are accepted")
	}
	// HTML only is a message.
	h := goodMessage()
	h.Text = ""
	if err := h.Validate(); err != nil {
		t.Errorf("an HTML-only message is refused: %v", err)
	}
}

// TestSMTPRefusesAHeaderInjectionBeforeConnecting: an invalid message never
// opens a connection.
func TestSMTPRefusesAHeaderInjectionBeforeConnecting(t *testing.T) {
	t.Parallel()
	srv := newFakeSMTP(t, nil)
	s, _ := New(Config{Kind: KindSMTP, SMTP: srv.config(TLSStartTLS)})
	m := goodMessage()
	m.Subject = "hello\r\nBcc: evil@evil.test"
	if _, err := s.Send(context.Background(), m); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
	srv.mu.Lock()
	n := srv.sessions
	srv.mu.Unlock()
	if n != 0 || len(srv.received()) != 0 {
		t.Errorf("an invalid message opened %d sessions", n)
	}
}

// TestSMTPEncodesNonASCII: a non-ASCII subject and display name survive the
// trip as encoded words, and the body as quoted-printable UTF-8.
func TestSMTPEncodesNonASCII(t *testing.T) {
	t.Parallel()
	srv := newFakeSMTP(t, nil)
	s, _ := New(Config{Kind: KindSMTP, SMTP: srv.config(TLSStartTLS)})
	m := goodMessage()
	m.HTML = ""
	m.Subject = "Réunion à 15 h"
	m.From.Name = "Équipe (Acme)"
	m.Text = "Café ☕\nline two"
	if _, err := s.Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	r := srv.received()[0]
	msg, err := netmail.ReadMessage(strings.NewReader(r.Data))
	if err != nil {
		t.Fatal(err)
	}
	raw := msg.Header.Get("Subject")
	if strings.ContainsRune(raw, 'é') || !strings.HasPrefix(raw, "=?utf-8?") {
		t.Errorf("subject %q is not an encoded word", raw)
	}
	dec := new(mime.WordDecoder)
	if got, _ := dec.DecodeHeader(raw); got != m.Subject {
		t.Errorf("subject decodes to %q", got)
	}
	from, _ := msg.Header.AddressList("From")
	if len(from) != 1 || from[0].Name != m.From.Name {
		t.Errorf("From = %v", from)
	}
	if msg.Header.Get("Content-Transfer-Encoding") != "quoted-printable" {
		t.Errorf("cte = %q", msg.Header.Get("Content-Transfer-Encoding"))
	}
	// Control: the body is not sent raw.
	if strings.Contains(r.Data, "Café") {
		t.Error("the body was sent as raw UTF-8, not quoted-printable")
	}
}

// asConnectError requires err to be a ConnectError with the fixed text and
// returns it.
func asConnectError(t *testing.T, err error) *ConnectError {
	t.Helper()
	var ce *ConnectError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want a *ConnectError", err)
	}
	if ce.Error() != "could not reach the SMTP server" || ce.Unwrap() == nil {
		t.Fatalf("connect error = %q cause %v", ce.Error(), ce.Unwrap())
	}
	return ce
}

// TestSMTPRefusalsAreNotConnectErrors: a server that answered and refused
// the login or a recipient is not "unreachable": its answer is shown.
func TestSMTPRefusalsAreNotConnectErrors(t *testing.T) {
	t.Parallel()
	srv := newFakeSMTP(t, func(s *fakeSMTP) { s.refuseRcpt = "cy@acme.test" })
	s, _ := New(Config{Kind: KindSMTP, SMTP: srv.config(TLSStartTLS)})
	_, err := s.Send(context.Background(), goodMessage())
	var ce *ConnectError
	if err == nil || errors.As(err, &ce) {
		t.Fatalf("err = %v, want a plain refusal", err)
	}
}
