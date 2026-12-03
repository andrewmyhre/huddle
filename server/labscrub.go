package server

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// The credential scrub tolerates a split credential (IMM-2216). Agent output
// can put a character inside the credential that a later reader drops or
// shows as nothing: a NUL (which Postgres refuses, and which a log shipper or
// UI may strip), another control character, a zero-width space, a soft
// hyphen, a byte that is not UTF-8. Replacing only the exact text would keep
// such a credential, non-contiguous, until that reader rejoined it. So the
// scrub matches the credential with any run of scrubIgnorable characters
// between its characters and replaces the whole span, those characters
// included. Inside JSON it matches the decoded string, so an escape
// (\u0000, \u200b, \n, or the credential's own characters written as
// \u0073) hides nothing either.
//
// What it does not cover, by design: characters a reader keeps, such as a
// space or a no-break space, combining marks, homoglyphs, and encodings
// (base64, URL or HTML escapes, a split across two events). A credential
// written that way is not the credential's text.

// scrubIgnorable reports whether r is a character a reader may drop or
// render as nothing: every C0 and C1 control and DEL, the format characters
// (Cf: soft hyphen, zero-width space and joiners, bidi controls, word
// joiner, BOM, tags), variation selectors and the other default-ignorable
// code points. scrubInvalid stands for a byte that is not UTF-8.
func scrubIgnorable(r rune) bool {
	switch {
	case r == scrubInvalid, r < 0x20, r >= 0x7f && r <= 0x9f:
		return true
	case r < 0xa0:
		return false
	}
	return unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

const (
	// scrubInvalid is a byte that is not UTF-8, in text.
	scrubInvalid rune = -1
	// scrubQuote is an unescaped double quote in JSON: the end of a
	// string, which a match never crosses.
	scrubQuote rune = -2
)

// scrubText decodes the character at t[i] and its length.
func scrubText(t string, i int) (rune, int) {
	r, n := utf8.DecodeRuneInString(t[i:])
	if r == utf8.RuneError && n <= 1 {
		return scrubInvalid, 1
	}
	return r, n
}

// scrubJSON decodes the character at t[i] of JSON text and its length: an
// escape as the character it stands for, an unescaped quote as scrubQuote.
// t is read from its start, so a backslash is always the start of an
// escape (encoding/json and protojson both write valid JSON).
func scrubJSON(t string, i int) (rune, int) {
	switch t[i] {
	case '"':
		return scrubQuote, 1
	case '\\':
		if i+1 >= len(t) {
			return '\\', 1
		}
		switch t[i+1] {
		case 'b':
			return '\b', 2
		case 'f':
			return '\f', 2
		case 'n':
			return '\n', 2
		case 'r':
			return '\r', 2
		case 't':
			return '\t', 2
		case 'u':
			if i+6 <= len(t) {
				var r rune
				for _, c := range t[i+2 : i+6] {
					switch {
					case c >= '0' && c <= '9':
						r = r<<4 | (c - '0')
					case c >= 'a' && c <= 'f':
						r = r<<4 | (c - 'a' + 10)
					case c >= 'A' && c <= 'F':
						r = r<<4 | (c - 'A' + 10)
					default:
						return '\\', 1
					}
				}
				// A surrogate pair is one character: combine it, so an
				// astral format character (a tag) is seen as one.
				if r >= 0xd800 && r < 0xdc00 && i+12 <= len(t) && t[i+6] == '\\' && t[i+7] == 'u' {
					if lo, m := scrubJSON(t, i+6); m == 6 && lo >= 0xdc00 && lo < 0xe000 {
						return 0x10000 + (r-0xd800)<<10 + (lo - 0xdc00), 12
					}
				}
				return r, 6
			}
			return '\\', 1
		default:
			return rune(t[i+1]), 2
		}
	}
	return scrubText(t, i)
}

// scrubSplit replaces every match of secret in t, with scrubIgnorable
// characters allowed between its characters, by labRedacted, and drops
// every NUL outside a match (Postgres stores none: not in text, nor as
// \u0000 in jsonb). decode reads one character of t. With no secret it only
// drops NULs.
func scrubSplit(t string, secret []rune, decode func(string, int) (rune, int)) string {
	var b strings.Builder
	copied := 0 // t[:copied] is decided: written to b, or nothing changed yet
	changed := false
	for i := 0; i < len(t); {
		r, n := decode(t, i)
		if r == 0 {
			b.WriteString(t[copied:i])
			copied, changed = i+n, true
			i += n
			continue
		}
		if len(secret) == 0 || r != secret[0] {
			i += n
			continue
		}
		end, k := i+n, 1
		for k < len(secret) && end < len(t) {
			c, m := decode(t, end)
			if c == secret[k] {
				k++
			} else if !scrubIgnorable(c) {
				break
			}
			end += m
		}
		if k < len(secret) {
			i += n
			continue
		}
		b.WriteString(t[copied:i])
		b.WriteString(labRedacted)
		copied, changed = end, true
		i = end
	}
	if !changed {
		return t
	}
	b.WriteString(t[copied:])
	return b.String()
}

// scrubNestedFields are the string fields of the harness protocol that hold
// JSON text: the harness writes them with JSON.stringify, so a NUL or a
// zero-width character in a tool's input is an escape inside them
// (\u0000), which the event's own JSON escapes again (\\u0000). The outer
// scrub decodes one level only, so these are scrubbed as JSON first, at
// every depth (a Snapshot's pending permissions included).
var scrubNestedFields = map[protoreflect.Name]bool{
	"input_json": true, "input_summary": true, "payload_json": true,
}

// scrubNested is m with every scrubNestedFields value scrubbed as JSON, a
// copy when anything changed (m is shared with the hub's tree), else m.
func scrubNested(m *harnessv1.FromHarness, s labScrubber) *harnessv1.FromHarness {
	if !scrubNestedWalk(m.ProtoReflect(), s, false) {
		return m
	}
	c := proto.Clone(m).(*harnessv1.FromHarness)
	scrubNestedWalk(c.ProtoReflect(), s, true)
	return c
}

// scrubNestedWalk reports whether scrubbing m's nested JSON fields would
// change anything, and with set makes the change.
func scrubNestedWalk(m protoreflect.Message, s labScrubber, set bool) bool {
	changed := false
	type edit struct {
		fd protoreflect.FieldDescriptor
		v  string
	}
	var edits []edit // set after Range: a message is not changed while ranged
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.Kind() == protoreflect.StringKind && !fd.IsList() && !fd.IsMap() && scrubNestedFields[fd.Name()]:
			in := v.String()
			if out := string(s.json([]byte(in))); out != in {
				changed = true
				edits = append(edits, edit{fd, out})
			}
		case fd.Kind() == protoreflect.MessageKind && fd.IsList():
			l := v.List()
			for i := 0; i < l.Len(); i++ {
				if scrubNestedWalk(l.Get(i).Message(), s, set) {
					changed = true
				}
			}
		case fd.Kind() == protoreflect.MessageKind && !fd.IsMap():
			if scrubNestedWalk(v.Message(), s, set) {
				changed = true
			}
		}
		return !changed || set
	})
	if set {
		for _, e := range edits {
			m.Set(e.fd, protoreflect.ValueOfString(e.v))
		}
	}
	return changed
}

// scrubViewNested scrubs the JSON-text fields of a view (a tool's input
// summary, a permission request's input) as JSON, before the view itself is.
func scrubViewNested(agents []LabAgent, s labScrubber) {
	for i := range agents {
		a := &agents[i]
		for j := range a.Tools {
			a.Tools[j].InputSummary = string(s.json([]byte(a.Tools[j].InputSummary)))
		}
		for j := range a.PermissionRequests {
			a.PermissionRequests[j].InputJSON = string(s.json([]byte(a.PermissionRequests[j].InputJSON)))
		}
		scrubViewNested(a.Children, s)
	}
}
