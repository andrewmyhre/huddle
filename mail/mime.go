package mail

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"
)

// build renders m as an RFC 5322 message with the given Message-ID and date.
// The text part and the HTML part, when both are there, are a
// multipart/alternative; bodies are quoted-printable UTF-8. Bcc is never
// written. m must have passed Validate.
func build(m Message, id string, now time.Time) ([]byte, error) {
	var b bytes.Buffer
	h := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	h("From", m.From.String())
	h("To", joinAddrs(m.To))
	if len(m.Cc) > 0 {
		h("Cc", joinAddrs(m.Cc))
	}
	if m.ReplyTo != "" {
		h("Reply-To", m.ReplyTo)
	}
	h("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	h("Date", now.UTC().Format(time.RFC1123Z))
	h("Message-ID", id)
	h("MIME-Version", "1.0")
	if len(m.Attachments) > 0 {
		return buildMixed(&b, m)
	}
	switch {
	case m.HTML == "":
		h("Content-Type", `text/plain; charset="utf-8"`)
		h("Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		if err := writeQP(&b, m.Text); err != nil {
			return nil, err
		}
	case m.Text == "":
		h("Content-Type", `text/html; charset="utf-8"`)
		h("Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		if err := writeQP(&b, m.HTML); err != nil {
			return nil, err
		}
	default:
		var raw [12]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, err
		}
		boundary := "huddle-" + hex.EncodeToString(raw[:])
		h("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
		b.WriteString("\r\n")
		for _, part := range []struct{ typ, body string }{{"text/plain", m.Text}, {"text/html", m.HTML}} {
			b.WriteString("--" + boundary + "\r\n")
			b.WriteString("Content-Type: " + part.typ + "; charset=\"utf-8\"\r\n")
			b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
			if err := writeQP(&b, part.body); err != nil {
				return nil, err
			}
			b.WriteString("\r\n")
		}
		b.WriteString("--" + boundary + "--\r\n")
	}
	return b.Bytes(), nil
}

func writeQP(b *bytes.Buffer, s string) error {
	w := quotedprintable.NewWriter(b)
	if _, err := w.Write([]byte(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n"))); err != nil {
		return err
	}
	return w.Close()
}

func joinAddrs(list []string) string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = (&mail.Address{Address: a}).String()
	}
	return strings.Join(out, ", ")
}

// buildMixed finishes b, whose headers are written, as a multipart/mixed
// message: the body (a text part, an HTML part, or an alternative of both)
// and then one base64 part per attachment.
func buildMixed(b *bytes.Buffer, m Message) ([]byte, error) {
	outer, err := boundary()
	if err != nil {
		return nil, err
	}
	b.WriteString(`Content-Type: multipart/mixed; boundary="` + outer + "\"\r\n\r\n")
	b.WriteString("--" + outer + "\r\n")
	switch {
	case m.HTML == "":
		b.WriteString("Content-Type: text/plain; charset=\"utf-8\"\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		if err := writeQP(b, m.Text); err != nil {
			return nil, err
		}
	case m.Text == "":
		b.WriteString("Content-Type: text/html; charset=\"utf-8\"\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		if err := writeQP(b, m.HTML); err != nil {
			return nil, err
		}
	default:
		inner, err := boundary()
		if err != nil {
			return nil, err
		}
		b.WriteString(`Content-Type: multipart/alternative; boundary="` + inner + "\"\r\n\r\n")
		for _, part := range []struct{ typ, body string }{{"text/plain", m.Text}, {"text/html", m.HTML}} {
			b.WriteString("--" + inner + "\r\n")
			b.WriteString("Content-Type: " + part.typ + "; charset=\"utf-8\"\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
			if err := writeQP(b, part.body); err != nil {
				return nil, err
			}
			b.WriteString("\r\n")
		}
		b.WriteString("--" + inner + "--")
	}
	b.WriteString("\r\n")
	for _, a := range m.Attachments {
		name := mime.QEncoding.Encode("utf-8", a.Filename)
		b.WriteString("--" + outer + "\r\n")
		b.WriteString("Content-Type: " + a.ContentType + "; name=\"" + name + "\"\r\n")
		b.WriteString("Content-Disposition: attachment; filename=\"" + name + "\"\r\n")
		b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		enc := base64.StdEncoding.EncodeToString(a.Data)
		for len(enc) > 76 {
			b.WriteString(enc[:76] + "\r\n")
			enc = enc[76:]
		}
		b.WriteString(enc + "\r\n")
	}
	b.WriteString("--" + outer + "--\r\n")
	return b.Bytes(), nil
}

func boundary() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "huddle-" + hex.EncodeToString(raw[:]), nil
}
