package runtime

import (
	"strings"
	"unicode/utf8"
)

// MinSecretLine is the shortest line of a multi-line secret that is redacted
// on its own (IMM-2611). A PEM body line is 64 characters; a shorter line
// such as a bare brace is left alone so ordinary output is not blanked.
const MinSecretLine = 16

// SecretLines returns the lines of a multi-line secret that are redacted on
// their own: each trimmed, of at least MinSecretLine characters, once each.
// A single-line secret has none. A line reaches output on its own (head, a
// line-per-record log), where the whole value never matches. Mirrored by
// redactionValues in harnesses/claude/src/redact-values.ts: keep them in step.
func SecretLines(secret string) []string {
	if !strings.ContainsAny(secret, "\r\n") {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, raw := range strings.FieldsFunc(secret, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line := strings.TrimSpace(raw)
		if utf8.RuneCountInString(line) >= MinSecretLine && !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	return out
}
