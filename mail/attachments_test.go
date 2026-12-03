package mail

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	netmail "net/mail"
	"strings"
	"testing"
	"time"
)

// TestBuildWithAttachments: a message with attachments is a multipart/mixed
// whose first part is the body and whose later parts round-trip the bytes.
func TestBuildWithAttachments(t *testing.T) {
	m := goodMessage()
	data := bytes.Repeat([]byte("a,b,c\n"), 100)
	m.Attachments = []Attachment{{Filename: "plan.csv", ContentType: "text/csv", Data: data}, {Filename: "n.bin", ContentType: "application/octet-stream", Data: []byte{0, 1, 2}}}
	raw, err := build(m, "<x@y.test>", time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	typ, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || typ != "multipart/mixed" {
		t.Fatalf("content type = %q %v", typ, err)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	var names []string
	var first string
	var got []byte
	for i := 0; ; i++ {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first, _, _ = mime.ParseMediaType(p.Header.Get("Content-Type"))
			continue
		}
		names = append(names, p.FileName())
		if p.FileName() == "plan.csv" {
			enc, _ := io.ReadAll(p)
			got, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(string(enc), "\r\n", ""))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if first != "multipart/alternative" || strings.Join(names, ",") != "plan.csv,n.bin" {
		t.Fatalf("first = %q, names = %v", first, names)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("attachment bytes differ: %d vs %d", len(got), len(data))
	}
}

func TestAttachmentValidation(t *testing.T) {
	ok := Attachment{Filename: "a.txt", ContentType: "text/plain", Data: []byte("x")}
	cases := map[string][]Attachment{
		"too many":      {ok, ok, ok, ok, ok, ok},
		"empty name":    {{Filename: "", ContentType: "text/plain", Data: []byte("x")}},
		"slash":         {{Filename: "../a.txt", ContentType: "text/plain", Data: []byte("x")}},
		"quote":         {{Filename: `a".txt`, ContentType: "text/plain", Data: []byte("x")}},
		"line break":    {{Filename: "a\r\nBcc: x", ContentType: "text/plain", Data: []byte("x")}},
		"bad type":      {{Filename: "a", ContentType: "not a type", Data: []byte("x")}},
		"empty":         {{Filename: "a", ContentType: "text/plain"}},
		"too big total": {{Filename: "a", ContentType: "text/plain", Data: make([]byte, MaxAttachmentBytes+1)}},
	}
	for name, at := range cases {
		m := goodMessage()
		m.Attachments = at
		if err := m.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ErrInvalid", name, err)
		}
	}
	m := goodMessage()
	m.Attachments = []Attachment{ok}
	if err := m.Validate(); err != nil {
		t.Fatalf("a good attachment: %v", err)
	}
}
