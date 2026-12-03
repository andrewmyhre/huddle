package state

import (
	"testing"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

func providerErr(id string, seq uint64, msg string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_ProviderError{ProviderError: &harnessv1.ProviderError{
		StatusCode: 500, Kind: "server_error", Message: msg, Retrying: true,
	}}
	return e
}

// IMM-2103: a ProviderError is valid, keeps the state, shows its message
// until the agent produces output or starts a turn, and survives a snapshot.
func TestProviderErrorShownUntilOutput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		clear func(id string, seq uint64) *harnessv1.AgentEvent
	}{
		{"message", func(id string, seq uint64) *harnessv1.AgentEvent { return message(id, seq, "hi") }},
		{"tool started", func(id string, seq uint64) *harnessv1.AgentEvent { return toolStart(id, seq, "t1") }},
		{"turn started", func(id string, seq uint64) *harnessv1.AgentEvent { return turnStart(id, seq, "turn-2", "") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, c := newTree(t)
			mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, working), providerErr("a", 3, "HTTP 500"))
			n := tr.View(c.now()).Agent("a")
			if n.ProviderError != "HTTP 500" || n.StoredState != working {
				t.Fatalf("after ProviderError = %+v", n)
			}
			mustApply(t, tr, c, providerErr("a", 4, "HTTP 503"))
			if n := tr.View(c.now()).Agent("a"); n.ProviderError != "HTTP 503" {
				t.Fatalf("latest ProviderError = %q", n.ProviderError)
			}
			snap := &harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{{AgentId: "a", State: working, LastSeq: 4}}}
			if err := tr.ApplySnapshot(snap, c.now()); err != nil {
				t.Fatal(err)
			}
			if n := tr.View(c.now()).Agent("a"); n.ProviderError != "HTTP 503" {
				t.Fatalf("after snapshot ProviderError = %q", n.ProviderError)
			}
			mustApply(t, tr, c, tc.clear("a", 5))
			if n := tr.View(c.now()).Agent("a"); n.ProviderError != "" {
				t.Fatalf("after %s ProviderError = %q", tc.name, n.ProviderError)
			}
		})
	}
}
