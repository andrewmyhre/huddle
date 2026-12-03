package mail

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// A small in-process SMTP server: the only "mail server" any test here
// talks to. It listens on 127.0.0.1, speaks just enough of RFC 5321 (EHLO,
// STARTTLS, AUTH PLAIN, MAIL, RCPT, DATA, QUIT) and keeps what it is given.

type smtpReceived struct {
	From  string
	Rcpts []string
	Data  string
	Auth  string // the AUTH PLAIN argument, decoded
	TLS   bool
}

type fakeSMTP struct {
	t        *testing.T
	ln       net.Listener
	tlsCfg   *tls.Config
	trust    *x509.CertPool
	implicit bool
	// noSTARTTLS leaves STARTTLS out of the EHLO answer.
	noSTARTTLS bool
	user, pass string
	// echoPassword makes a failed AUTH answer quote the password it was given,
	// as a careless server might.
	echoPassword bool
	// refuseRcpt is an address RCPT answers 550 for.
	refuseRcpt string
	// badBanner answers the connection with this refusal instead of a
	// greeting, and hangs up.
	badBanner string
	// stall makes the server say nothing after the greeting.
	stall bool

	mu       sync.Mutex
	msgs     []smtpReceived
	authTry  int
	sessions int
}

func newFakeSMTP(t *testing.T, mod func(*fakeSMTP)) *fakeSMTP {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "smtp.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"smtp.test"}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeSMTP{t: t, ln: ln, trust: pool, user: "mailer", pass: "s3cret-smtp-password",
		tlsCfg: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	if mod != nil {
		mod(s)
	}
	go s.serve()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *fakeSMTP) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

// config is an SMTPConfig that reaches the server: the host name smtp.test is
// dialled at 127.0.0.1 and the server's certificate is the only trusted one.
func (s *fakeSMTP) config(mode string) SMTPConfig {
	return SMTPConfig{
		Host: "smtp.test", Port: s.port(), TLS: mode, Username: s.user, Password: s.pass,
		TLSConfig: &tls.Config{RootCAs: s.trust},
		Dial: func(ctx_ context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx_, network, s.ln.Addr().String())
		},
	}
}

func (s *fakeSMTP) received() []smtpReceived {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]smtpReceived(nil), s.msgs...)
}

func (s *fakeSMTP) authAttempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authTry
}

func (s *fakeSMTP) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(c)
	}
}

func (s *fakeSMTP) handle(raw net.Conn) {
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
	s.mu.Lock()
	s.sessions++
	s.mu.Unlock()
	var conn net.Conn = raw
	isTLS := false
	if s.implicit {
		conn = tls.Server(raw, s.tlsCfg)
		isTLS = true
	}
	r := bufio.NewReader(conn)
	say := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
	if s.badBanner != "" {
		say(s.badBanner)
		return
	}
	say("220 smtp.test ready")
	if s.stall {
		time.Sleep(5 * time.Second)
		return
	}
	var cur smtpReceived
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "EHLO"), strings.HasPrefix(up, "HELO"):
			say("250-smtp.test")
			if !isTLS && !s.noSTARTTLS {
				say("250-STARTTLS")
			}
			say("250 AUTH PLAIN")
		case up == "STARTTLS":
			say("220 go ahead")
			conn = tls.Server(raw, s.tlsCfg)
			r = bufio.NewReader(conn)
			say = func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
			isTLS = true
		case strings.HasPrefix(up, "AUTH PLAIN "):
			s.mu.Lock()
			s.authTry++
			s.mu.Unlock()
			b, _ := base64.StdEncoding.DecodeString(line[len("AUTH PLAIN "):])
			parts := strings.Split(string(b), "\x00")
			if len(parts) == 3 && parts[1] == s.user && parts[2] == s.pass {
				cur.Auth = string(b)
				say("235 ok")
			} else if s.echoPassword && len(parts) == 3 {
				say("535 bad credentials for " + parts[1] + " with password " + parts[2])
			} else {
				say("535 bad credentials")
			}
		case strings.HasPrefix(up, "MAIL FROM:"):
			cur.From = strings.Trim(line[len("MAIL FROM:"):], "<> ")
			say("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			a := strings.Trim(line[len("RCPT TO:"):], "<> ")
			if a == s.refuseRcpt {
				say("550 no such mailbox")
				continue
			}
			cur.Rcpts = append(cur.Rcpts, a)
			say("250 ok")
		case up == "DATA":
			say("354 go on")
			var sb strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				sb.WriteString(strings.TrimPrefix(l, "."))
			}
			cur.Data, cur.TLS = sb.String(), isTLS
			s.mu.Lock()
			s.msgs = append(s.msgs, cur)
			s.mu.Unlock()
			say("250 queued")
		case up == "QUIT":
			say("221 bye")
			return
		default:
			say("502 not implemented")
		}
	}
}
