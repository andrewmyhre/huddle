package server

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/agentdocs"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// ctxSession is a LabSession that records the documents SetSessionContext
// was given (IMM-2776).
type ctxSession struct {
	LabSession
	docs []string
	err  error
}

func (s *ctxSession) SetSessionContext(_ context.Context, md string) error {
	if s.err != nil {
		return s.err
	}
	s.docs = append(s.docs, md)
	return nil
}

func launchedRun(sess LabSession) *sessionRun {
	f := agentdocs.SessionFacts{
		Project: "P", ProjectSlug: "p-slug", OrgSlug: "o-slug", SessionID: "s1", MCP: []string{"docs"}, Internet: false,
		Egress: []string{"namespace media (all ports)"}, SecretNames: []string{"K1"}, KubeAccess: "sa-p",
	}
	return &sessionRun{session: sess, facts: f, factsDoc: agentdocs.RenderSession(f), mcpOwner: "u1"}
}

// A changed fact is re-rendered from the run's stored launch facts plus the
// change: what did not change keeps its launch value.
func TestRefreshSessionContextReRendersLaunchFactsWithTheChange(t *testing.T) {
	t.Parallel()
	s := &ctxSession{}
	r := launchedRun(s)
	if err := r.setSessionMCP(context.Background(), []string{"docs", "my_notes", "monarch"}); err != nil {
		t.Fatal(err)
	}
	if len(s.docs) != 1 {
		t.Fatalf("sent %d documents, want 1", len(s.docs))
	}
	got := s.docs[0]
	for _, want := range []string{"mcp__monarch__*", "mcp__my_notes__*", "Personal servers: my_notes", "Project: P. Session id: s1.", "Link to files: /projects/p-slug?tab=files&org=o-slug.", "Secrets as env vars (names only): K1.", "Kubernetes access: you run in a pod as sa-p.", "namespace media (all ports)"} {
		if !strings.Contains(got, want) {
			t.Errorf("refreshed session.md lacks %q:\n%s", want, got)
		}
	}
	if err := r.setSessionNetwork(context.Background(), []runtime.ServiceEndpoint{{CIDR: "192.168.77.0/24", Protocol: "tcp", Ports: []int32{22}}}, nil, true); err != nil {
		t.Fatal(err)
	}
	got = s.docs[1]
	for _, want := range []string{"Internet: on", "192.168.77.0/24 tcp port 22", "In-cluster allow-list: empty.", "mcp__my_notes__*"} {
		if !strings.Contains(got, want) {
			t.Errorf("second refresh lacks %q (the MCP change must carry over):\n%s", want, got)
		}
	}
}

// A change that leaves the text as it was sends nothing, and the stored
// facts are not shared with the caller's slices.
func TestRefreshSessionContextSkipsAnUnchangedDocument(t *testing.T) {
	t.Parallel()
	s := &ctxSession{}
	r := launchedRun(s)
	names := []string{"docs"}
	if err := r.setSessionMCP(context.Background(), names); err != nil {
		t.Fatal(err)
	}
	if len(s.docs) != 0 {
		t.Fatalf("sent %d documents for an unchanged fact, want 0", len(s.docs))
	}
	names[0] = "mutated"
	if err := r.setSessionMCP(context.Background(), []string{"docs"}); err != nil {
		t.Fatal(err)
	}
	if len(s.docs) != 0 {
		t.Fatal("the caller's slice reached the stored facts")
	}
}

// A run whose session is not up yet keeps the change and sends it once the
// session is set; a session without the setter (not a hub) is left alone.
func TestRefreshSessionContextBeforeLaunchAndWithoutSetter(t *testing.T) {
	t.Parallel()
	r := launchedRun(nil)
	if err := r.setSessionNetwork(context.Background(), nil, nil, true); err != nil {
		t.Fatal(err)
	}
	s := &ctxSession{}
	r.session = s
	if err := r.refreshSessionContext(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(s.docs) != 1 || !strings.Contains(s.docs[0], "Internet: on") {
		t.Fatalf("catch-up sent %v, want one document with the internet switch on", s.docs)
	}
	plain := launchedRun(struct{ LabSession }{})
	if err := plain.setSessionNetwork(context.Background(), nil, nil, true); err != nil {
		t.Fatalf("a session without the setter: %v", err)
	}
}

// A refusal (over the byte budget) is returned and the stored document is
// not moved, so the next change still sends.
func TestRefreshSessionContextRefusalKeepsTheLastDocument(t *testing.T) {
	t.Parallel()
	s := &ctxSession{err: hub.ErrSessionContextTooLarge}
	r := launchedRun(s)
	before := r.factsDoc
	err := r.setSessionMCP(context.Background(), []string{"docs", "x"})
	if !errors.Is(err, hub.ErrSessionContextTooLarge) {
		t.Fatalf("err = %v, want the budget refusal", err)
	}
	if r.factsDoc != before || len(r.facts.MCP) != 1 {
		t.Fatal("a refused document was kept as sent")
	}
	s.err = nil
	if err := r.setSessionMCP(context.Background(), []string{"docs", "x"}); err != nil || len(s.docs) != 1 {
		t.Fatalf("retry: err %v docs %d, want one document", err, len(s.docs))
	}
}

// A text already sent is not sent again, and a change that edits the stored
// slices in place cannot reach the run's facts when the send is refused.
func TestRefreshSessionContextRemembersWhatWasSentAndCopiesFacts(t *testing.T) {
	t.Parallel()
	s := &ctxSession{}
	r := launchedRun(s)
	for i := 0; i < 2; i++ {
		if err := r.setSessionMCP(context.Background(), []string{"docs", "monarch"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.docs) != 1 {
		t.Fatalf("the same change sent %d documents, want 1", len(s.docs))
	}
	s.err = hub.ErrSessionContextTooLarge
	err := r.refreshSessionContext(context.Background(), func(f *agentdocs.SessionFacts) { f.MCP[0] = "edited" })
	if err == nil {
		t.Fatal("a failed send was not reported")
	}
	if r.facts.MCP[0] != "docs" {
		t.Fatalf("a refused change reached the stored facts: %v", r.facts.MCP)
	}
}

// A send that fails for any reason but the byte budget keeps the change, so a
// later change to another fact renders on top of it and sends the whole text.
func TestRefreshSessionContextKeepsTheFactsOnASendError(t *testing.T) {
	t.Parallel()
	s := &ctxSession{err: errors.New("stream down")}
	r := launchedRun(s)
	if err := r.setSessionMCP(context.Background(), []string{"docs", "monarch"}); err == nil {
		t.Fatal("a failed send was not reported")
	}
	s.err = nil
	if err := r.setSessionNetwork(context.Background(), nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if len(s.docs) != 1 || !strings.Contains(s.docs[0], "mcp__monarch__*") || !strings.Contains(s.docs[0], "Internet: on") {
		t.Fatalf("the later change dropped the earlier one: %v", s.docs)
	}
}
