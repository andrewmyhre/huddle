package server

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/andrewmyhre/huddle/harness/state"
)

// IMM-2625: POST .../agents/{agentID}/dismiss retires a finished sub-agent
// through the session and maps the tree's refusals to statuses.

var retireHooks sync.Map // *fakeLabSession -> func(string) error

// RetireAgent (IMM-2625) reaches the test's hook.
func (s *fakeLabSession) RetireAgent(id string) error {
	if f, ok := retireHooks.Load(s); ok {
		return f.(func(string) error)(id)
	}
	return nil
}

func TestDismissAgent(t *testing.T) {
	t.Parallel()
	s := newCompactRig(t, compactCaps)
	path := func(agent string) string {
		return strings.Replace(convPath(ConversationAgentDismissPath, s.project, s.c.ID), "{agentID}", agent, 1)
	}
	var got []string
	retireHooks.Store(s.sess, func(id string) error {
		got = append(got, id)
		switch id {
		case "gone":
			return state.ErrNoAgent
		case "running":
			return state.ErrNotRetirable
		}
		return nil
	})
	if rec := s.do(t, http.MethodPost, path("failed-1"), ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"agent_id":"failed-1"`) {
		t.Fatalf("dismiss = %d %s, want 200 naming the agent", rec.Code, rec.Body)
	}
	if rec := s.do(t, http.MethodPost, path("gone"), ""); rec.Code != http.StatusNotFound {
		t.Errorf("dismiss of an agent the tree no longer holds = %d, want 404", rec.Code)
	}
	if rec := s.do(t, http.MethodPost, path("running"), ""); rec.Code != http.StatusConflict {
		t.Errorf("dismiss of an agent that cannot be retired = %d, want 409", rec.Code)
	}
	if strings.Join(got, ",") != "failed-1,gone,running" {
		t.Errorf("RetireAgent calls = %v", got)
	}
}
