package server

import (
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// splitSecret is a credential for the split-scrub tests.
const splitSecret = "sk-ant-api03-SPLIT-0123456789"

// splitAt is splitSecret with sep after its sixth character.
func splitAt(sep string) string { return splitSecret[:6] + sep + splitSecret[6:] }

// rejoin is t as a reader that drops every scrubIgnorable character and
// every byte that is not UTF-8 would show it.
func rejoin(t string) string {
	var b strings.Builder
	for i := 0; i < len(t); {
		r, n := scrubText(t, i)
		if !scrubIgnorable(r) {
			b.WriteString(t[i : i+n])
		}
		i += n
	}
	return b.String()
}

// TestLabScrubberSplitCredential: the scrub removes a credential split by
// any character a reader may drop or show as nothing (IMM-2216), in text
// and in JSON as encoding/json and protojson write it, and keeps the JSON
// valid. A split by a character a reader keeps is not the credential's
// text and stays.
func TestLabScrubberSplitCredential(t *testing.T) {
	t.Parallel()
	s := newLabScrubber([]byte(splitSecret))
	covered := []struct{ name, sep string }{
		{"NUL", "\x00"},
		{"two NULs", "\x00\x00"},
		{"SOH", "\x01"},
		{"unit separator", "\x1f"},
		{"tab", "\t"},
		{"newline", "\n"},
		{"DEL", "\x7f"},
		{"C1 NEL", "\u0085"},
		{"soft hyphen", "\u00ad"},
		{"zero-width space", "\u200b"},
		{"zero-width joiner", "\u200d"},
		{"right-to-left mark", "\u200f"},
		{"word joiner", "\u2060"},
		{"BOM", "\ufeff"},
		{"variation selector", "\ufe0f"},
		{"Hangul filler", "\u3164"},
		{"a tag character", "\U000E0041"},
		{"a mix", "\x00\u200b\u00ad"},
	}
	for _, c := range covered {
		t.Run(c.name, func(t *testing.T) {
			in := "leak: " + splitAt(c.sep) + " end"
			if got, want := s.text(in), "leak: [redacted] end"; got != want {
				t.Errorf("text = %q, want %q", got, want)
			}
			for enc, b := range map[string][]byte{
				"encoding/json": mustJSON(t, map[string]string{"k": in}),
				"protojson":     mustProtoJSON(t, &harnessv1.Message{Text: in}),
			} {
				out := s.json(b)
				var m map[string]string
				if err := json.Unmarshal(out, &m); err != nil {
					t.Fatalf("%s: scrubbed JSON %s is invalid: %v", enc, out, err)
				}
				for _, v := range m {
					if v != "leak: [redacted] end" {
						t.Errorf("%s: scrubbed value = %q, want the credential redacted", enc, v)
					}
				}
			}
		})
	}
	// An astral format character written as a surrogate-pair escape (a tag,
	// U+E0041) is one character.
	if got := string(s.json([]byte(`{"k":"` + splitAt(`\udb40\udc41`) + `"}`))); got != `{"k":"[redacted]"}` {
		t.Errorf("surrogate-pair split = %s, want it redacted", got)
	}
	// A byte that is not UTF-8, in text (JSON as written here is UTF-8).
	if got := s.text(splitAt("\xff")); got != "[redacted]" {
		t.Errorf("text split by an invalid byte = %q, want it redacted", got)
	}
	// Not covered: these characters show, so the text is not the
	// credential and nothing rejoins it.
	for _, sep := range []string{" ", "\u00a0", "\u0301", "-", "\u2028"} {
		in := splitAt(sep)
		if got := s.text(in); got != in {
			t.Errorf("text(%q) = %q, want it kept", in, got)
		}
	}
	// A credential written with JSON escapes for its own characters is
	// still the credential.
	if got := string(s.json([]byte(`{"k":"\u0073k-ant-api03-SPLIT-0123456789"}`))); got != `{"k":"[redacted]"}` {
		t.Errorf("escaped credential = %s", got)
	}
}

// TestLabScrubberDropsNUL: a NUL anywhere is dropped, as Postgres stores
// none (text refuses it, jsonb refuses \u0000), with or without a
// credential to scrub. Text that only looks like an escape is kept, and a
// near miss keeps its ignorable characters.
func TestLabScrubberDropsNUL(t *testing.T) {
	t.Parallel()
	for _, s := range []labScrubber{{}, newLabScrubber([]byte(splitSecret))} {
		if got := s.text("a\x00b"); got != "ab" {
			t.Errorf("text = %q, want ab", got)
		}
		if got := string(s.json(mustJSON(t, map[string]string{"k": "a\x00b"}))); got != `{"k":"ab"}` {
			t.Errorf("json = %s", got)
		}
		if got := string(s.json([]byte(`{"k":"a\\u0000b"}`))); got != `{"k":"a\\u0000b"}` {
			t.Errorf("an escaped backslash before u0000 = %s, want it kept", got)
		}
		if got := s.text("sk-ant\u200b-api03-other"); got != "sk-ant\u200b-api03-other" {
			t.Errorf("near miss = %q, want it kept", got)
		}
	}
	// The match stops at an unescaped quote, the end of a JSON string: a
	// credential that holds `":"` is not found across a key and its value,
	// where replacing it would break the JSON.
	quoted := newLabScrubber([]byte(`sk-ant-x":"y`))
	if got := string(quoted.json([]byte(`{"sk-ant-x":"y"}`))); got != `{"sk-ant-x":"y"}` {
		t.Errorf("across a key and value = %s, want it kept", got)
	}
	if got := string(quoted.json(mustJSON(t, map[string]string{"k": `sk-ant-x":"y`}))); got != `{"k":"[redacted]"}` {
		t.Errorf("the quoted credential in a string = %s, want it redacted", got)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// mustProtoJSON is m as protojson writes it, re-keyed to {"k": text} so the
// tests read it as the encoding/json form.
func mustProtoJSON(t *testing.T, m *harnessv1.Message) []byte {
	t.Helper()
	b, err := protojson.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.Replace(string(b), `"text"`, `"k"`, 1))
}
