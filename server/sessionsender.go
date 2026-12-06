package server

import (
	"context"
	"strings"
	"unicode"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2023: the agent is told who sent each message. Every user prompt the
// run hands to the harness (dispatch, the one place that calls
// Session.Prompt) starts with "[From <name>] ". The stored message text, the
// API and the UI never carry the prefix: it is added on the wire only.
//
// The name is the sender's display name from the user directory (the same
// rows GET /api/v1/users answers the Sessions list's "Started by" from),
// else the local part of their email, never the email itself, so an address
// stays out of the model's context.

// senderUnknown names a sender the directory has no usable name or email
// for (a subject that never signed in, or a lookup that failed).
const senderUnknown = "unknown user"

// senderAutomated names a sender that is a service token (created_by
// "token:<id>"), not a person; the id means nothing to the agent.
const senderAutomated = "an automated client"

// maxSenderRunes bounds a name in the prefix, so one odd display name
// cannot swell every prompt.
const maxSenderRunes = 80

// userNameLookup reads the directory rows of some subjects
// (sqlc.Queries.GetUsersBySubject). A runner without one sends text as it
// is; the server always wires it.
type userNameLookup func(ctx context.Context, subjects []string) ([]sqlc.User, error)

// senderLabel is the name the prefix carries for a directory row.
func senderLabel(u sqlc.User) string {
	if n := cleanSenderName(u.Name); n != "" {
		return n
	}
	if i := strings.LastIndex(u.Email, "@"); i > 0 {
		if n := cleanSenderName(u.Email[:i]); n != "" {
			return n
		}
	}
	return senderUnknown
}

// cleanSenderName makes a claim safe inside the brackets: control characters
// (a newline would end the prefix line) become spaces, a bracket is dropped
// so a name cannot close the prefix early, and the result is trimmed and cut.
func cleanSenderName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '[' || r == ']':
			return -1
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if rs := []rune(s); len(rs) > maxSenderRunes {
		s = strings.TrimSpace(string(rs[:maxSenderRunes]))
	}
	return s
}

// senderPrefix is "[From <label>] ", or "" for a message with no sender.
func senderPrefix(label string) string {
	if label == "" {
		return ""
	}
	return "[From " + label + "] "
}

// senderLabels resolves the labels of subjects not yet in r.senders with one
// directory read, so a turn that drains several queued messages costs one
// query however many senders it has. A failed read is logged and the
// subjects are labelled senderUnknown for this send only (not cached), so
// the message still goes and a later one asks again.
func (r *sessionRun) senderLabels(ctx context.Context, subjects []string) map[string]string {
	out := make(map[string]string, len(subjects))
	var want []string
	seen := map[string]bool{}
	for _, s := range subjects {
		switch {
		case s == "":
			out[s] = ""
		case strings.HasPrefix(s, subagentSubjectPrefix):
			// A finished sub-agent's result (IMM-3096): no sender, no prefix.
			out[s] = ""
		case strings.HasPrefix(s, db.TokenSubjectPrefix):
			out[s] = senderAutomated
		default:
			if l, ok := r.senders[s]; ok {
				out[s] = l
			} else if !seen[s] {
				seen[s] = true
				want = append(want, s)
			}
		}
	}
	if len(want) == 0 || r.c.names == nil {
		return out
	}
	rows, err := r.c.names(ctx, want)
	if err != nil {
		r.log.Warn("session: read the senders' names failed; their messages are labelled unknown", zap.Error(err))
		for _, s := range want {
			out[s] = senderUnknown
		}
		return out
	}
	found := map[string]bool{}
	for _, u := range rows {
		l := senderLabel(u)
		out[u.Subject] = l
		found[u.Subject] = true
		r.senders[u.Subject] = l
	}
	for _, s := range want {
		if !found[s] {
			// Cached too: a subject that never signed in is read once a run.
			out[s] = senderUnknown
			r.senders[s] = senderUnknown
		}
	}
	return out
}
