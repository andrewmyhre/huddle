package server

import (
	"strings"
	"testing"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2611: a multi-line secret (a PEM key) reaches a stored event a line at a
// time (head, a line-per-record log). The server scrubs each of its long lines
// as well as the whole value, in every surface it stores.
var pemBody = []string{
	"MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj",
	"MMrXDcYNJLbzHgRMhWfNvtJ6DvZhZbSGsX0ZRtvgeD4cHQpGMBYV3S9/9D3cYdEF",
	"Hb7pCGdl3YbqTr8oPRjOQ6V5RlRBfLq0x0d0p3s8W3H6v9GzN2xwWzPO3oVF1LLG",
}

func TestSessionScrubsPEMExcerpt(t *testing.T) {
	t.Parallel()
	pem := "-----BEGIN PRIVATE KEY-----\n" + strings.Join(pemBody, "\n") + "\n-----END PRIVATE KEY-----\n"
	scrub := newLabScrubber([]byte(pem))
	excerpt := strings.Join(pemBody, "\n")
	c := newLabCounter()
	c.add(agentEvent("main", 1, &harnessv1.Message{Text: "key:\n" + excerpt}), scrub)
	c.add(agentEvent("main", 2, &harnessv1.TurnCompleted{TurnId: "turn-1", Error: excerpt}), scrub)
	s := c.summary()
	if want := "key:\n[redacted]\n[redacted]\n[redacted]"; s.FinalAnswer != want {
		t.Errorf("final answer = %q, want %q", s.FinalAnswer, want)
	}
	if len(s.Errors) != 1 || strings.Contains(s.Errors[0], pemBody[0]) {
		t.Errorf("errors = %q, want the excerpt redacted", s.Errors)
	}
	// A hook payload is JSON text, so each line is scrubbed as an escaped string too.
	hook := agentEvent("main", 3, &harnessv1.Hook{Name: "PostToolUse", PayloadJson: `{"out":"` + strings.ReplaceAll(excerpt, "\n", `\n`) + `"}`})
	got := scrubNested(hook, scrub).GetAgentEvent().GetHook().GetPayloadJson()
	for _, line := range pemBody {
		if strings.Contains(got, line) {
			t.Errorf("payload keeps a key line: %s", got)
		}
	}
	if !strings.Contains(got, "[redacted]") {
		t.Errorf("payload = %s, want redactions", got)
	}
}

// A single-line secret is not split into lines, so text that is not the
// secret is left alone.
func TestSingleLineSecretScrubsOnlyItself(t *testing.T) {
	t.Parallel()
	scrub := newLabScrubber([]byte("sk-live-abc123def456"))
	if got := scrub.text("key " + pemBody[0]); got != "key "+pemBody[0] {
		t.Errorf("text = %q, want unchanged", got)
	}
}
