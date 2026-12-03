package client

import (
	"errors"
	"net/http"
	"strconv"
	"testing"
)

// TestWaitForReplyPollsSince (IMM-2456): every poll asks for the messages
// from the prompt id on, and a server answering only those (the message
// first) is waited on to the reply as one answering every message is.
func TestWaitForReplyPollsSince(t *testing.T) {
	s := &waitServer{details: []string{
		waitDetail("running", waitMsg("7", "")),
		waitDetail("running", waitMsg("7", "")),
		waitDetail("idle", waitMsg("7", completed)),
	}}
	m, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p7")
	if err != nil || m.PromptID != "p7" || m.CompletedAt == nil {
		t.Fatalf("WaitForReply = %+v, %v", m, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queries) != 3 {
		t.Fatalf("%d polls, want 3", len(s.queries))
	}
	for i, q := range s.queries {
		if q != "since=p7" {
			t.Errorf("poll %d query = %q, want since=p7", i, q)
		}
	}
}

// TestWaitForReplyUnknownSince (IMM-2456): the server's 422 at query.since
// is ErrPromptNotFound, at once; a 422 elsewhere, or another 4xx at
// query.since, stays the *APIError.
func TestWaitForReplyUnknownSince(t *testing.T) {
	for _, c := range []struct {
		name, loc    string
		status       int
		promptNotFnd bool
	}{
		{"since", "query.since", http.StatusUnprocessableEntity, true},
		{"elsewhere", "path.sessionID", http.StatusUnprocessableEntity, false},
		{"not 422", "query.since", http.StatusBadRequest, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &waitServer{
				details:  []string{waitDetail("running", waitMsg("1", ""))},
				statuses: []int{c.status},
				problem:  `{"status":` + strconv.Itoa(c.status) + `,"detail":"bad","errors":[{"message":"no","location":"` + c.loc + `"}]}`,
			}
			_, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p9")
			if got := errors.Is(err, ErrPromptNotFound); got != c.promptNotFnd {
				t.Errorf("WaitForReply error = %v, ErrPromptNotFound %v, want %v", err, got, c.promptNotFnd)
			}
			var apiErr *APIError
			if !c.promptNotFnd && (!errors.As(err, &apiErr) || apiErr.Status != c.status) {
				t.Errorf("WaitForReply error = %v, want the %d *APIError", err, c.status)
			}
			if n := s.pollCount(); n != 1 {
				t.Errorf("%d polls, want 1", n)
			}
		})
	}
}

// TestGetSessionSinceEmpty: an empty prompt id sends no since, as
// GetSession; a prompt id is sent escaped.
func TestGetSessionSinceEmpty(t *testing.T) {
	s := &waitServer{details: []string{waitDetail("idle", waitMsg("1", completed))}}
	c := s.client(t)
	if _, err := c.GetSessionSince(boundedCtx(t), testProject, testConv, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetSessionSince(boundedCtx(t), testProject, testConv, "p 1&x"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queries) != 2 || s.queries[0] != "" || s.queries[1] != "since=p+1%26x" {
		t.Errorf("queries = %q, want none, then since=p+1%%26x", s.queries)
	}
}
