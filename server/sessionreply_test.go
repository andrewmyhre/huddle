package server

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/client"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// TestSessionReply: a message's reply is the text of the root agent's
// last Message in its turn (IMM-2212), on the stored completion and on the
// live read path alike. A sub-agent's text, text outside the turn and a
// failed turn's text are never the reply.
func TestSessionReply(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// events are sent between the turn's TurnStarted and its
		// TurnCompleted; before are sent ahead of the TurnStarted.
		before, events []any
		agents         []string // the agent id of each event in events, "" for main
		fail           bool
		want           string
	}{
		{name: "an unstructured turn",
			events: []any{&harnessv1.Message{Text: "the answer"}},
			want:   "the answer"},
		{name: "text, a tool call, then text",
			events: []any{
				&harnessv1.Message{Text: "let me look"},
				&harnessv1.ToolStarted{ToolCallId: "t1", Name: "Read"},
				&harnessv1.ToolFinished{ToolCallId: "t1", Status: harnessv1.ToolStatus_SUCCEEDED},
				&harnessv1.Message{Text: "it says 42"},
			},
			want: "it says 42"},
		{name: "a sub-agent's text after the root's",
			events: []any{
				&harnessv1.AgentStarted{ParentAgentId: "main", Name: "helper"},
				&harnessv1.Message{Text: "the root's answer"},
				&harnessv1.Message{Text: "the sub-agent's notes"},
			},
			agents: []string{"sub", "", "sub"},
			want:   "the root's answer"},
		{name: "a failed turn",
			events: []any{&harnessv1.Message{Text: "partial"}},
			fail:   true, want: ""},
		{name: "a turn with no text",
			events: []any{&harnessv1.ToolStarted{ToolCallId: "t1", Name: "Read"}},
			want:   ""},
		{name: "text before the turn started",
			before: []any{&harnessv1.Message{Text: "stray"}},
			want:   ""},
		{name: "the credential and a NUL",
			events: []any{&harnessv1.Message{Text: "key " + convSecret + " a\x00b"}},
			want:   "key [redacted] ab"},
		// A NUL inside the credential must not hide it from the scrubber
		// and then vanish, joining it back together.
		{name: "a credential split by a NUL",
			events: []any{&harnessv1.Message{Text: "leak: " + convSecret[:6] + "\x00" + convSecret[6:]}},
			want:   "leak: [redacted]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan := &sessionPlan{}
			rig := newConvRig(t, plan)
			rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
				for _, k := range c.before {
					s.send(agentEvent("main", plan.next(), k))
				}
				s.send(agentEvent("main", plan.next(), &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}))
				for i, k := range c.events {
					agent := "main"
					if i < len(c.agents) && c.agents[i] != "" {
						agent = c.agents[i]
					}
					s.send(agentEvent(agent, plan.next(), k))
				}
				s.send(agentEvent("main", plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: !c.fail, Error: map[bool]string{true: "it failed"}[c.fail]}))
			}
			r := rig.start(t, "hello")
			rig.waitCompleted(t, 1)
			rig.store.mu.Lock()
			done := rig.store.complete[0]
			rig.store.mu.Unlock()
			if done.Reply != c.want || done.Success.Bool == c.fail {
				t.Errorf("stored reply = %q (success %v), want %q", done.Reply, done.Success.Bool, c.want)
			}
			if m := r.liveMessages()[0]; m.Reply != c.want || m.Message != "hello" {
				t.Errorf("live message reply = %q, message %q; want %q and the prompt", m.Reply, m.Message, c.want)
			}
		})
	}
}

// TestSessionReplyPerTurn: each message gets its own turn's reply, so
// a second turn with no text does not inherit the first's.
func TestSessionReplyPerTurn(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{bare: map[int]bool{2: true}}
	rig := newConvRig(t, plan)
	r := rig.start(t, "one")
	rig.waitCompleted(t, 1)
	if _, err := r.sendPrompt(context.Background(), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	rig.waitCompleted(t, 2)
	rig.store.mu.Lock()
	first, second := rig.store.complete[0].Reply, rig.store.complete[1].Reply
	rig.store.mu.Unlock()
	if first != "answer 1" || second != "" {
		t.Errorf("replies = %q, %q; want answer 1 and none", first, second)
	}
}

// TestTurnReplies: the turn bookkeeping on its own. A Message goes to the
// turn most recently started and still open, so a prompt failed under a
// turn of its own inside an open unprompted turn takes none of that turn's
// text; a turn completed a second time under the same id (a folded prompt)
// gets the same reply; a completion of a turn never started has none.
func TestTurnReplies(t *testing.T) {
	t.Parallel()
	var tr turnReplies
	tr.message("before any turn")
	tr.started("unprompted")
	tr.message("first")
	tr.started("failed")
	if got := tr.completed("failed"); got != "" {
		t.Errorf("failed turn's reply = %q, want none", got)
	}
	tr.message("second")
	if got := tr.completed("unprompted"); got != "second" {
		t.Errorf("unprompted turn's reply = %q, want second", got)
	}
	if got := tr.completed("unprompted"); got != "second" {
		t.Errorf("folded prompt's reply = %q, want the host turn's, second", got)
	}
	if got := tr.completed("never-started"); got != "" {
		t.Errorf("unknown turn's reply = %q, want none", got)
	}
	tr.message("between turns")
	tr.started("next")
	if got := tr.completed("next"); got != "" {
		t.Errorf("next turn's reply = %q, want none: text between turns is no turn's", got)
	}
	if len(tr.open) != 0 || len(tr.text) != 0 {
		t.Errorf("left open %v, text %v; want nothing", tr.open, tr.text)
	}

	// A turn that never completes (a harness that lost its TurnCompleted)
	// does not swallow the text of every turn after it.
	var leak turnReplies
	leak.started("stale")
	leak.started("later")
	leak.message("the later answer")
	if got := leak.completed("later"); got != "the later answer" {
		t.Errorf("a turn after a stale one = %q, want its own text", got)
	}
}

// TestReplyTextBounded: a stored reply is at most maxTurnReply bytes, cut
// on a rune boundary, and invalid UTF-8 is dropped.
func TestReplyTextBounded(t *testing.T) {
	t.Parallel()
	r := &sessionRun{}
	long := strings.Repeat("é", maxTurnReply)
	got := r.replyText(long)
	if len(got) > maxTurnReply || !strings.HasSuffix(got, "...") || !strings.HasPrefix(got, "éé") {
		t.Errorf("long reply: %d bytes, suffix %q", len(got), got[len(got)-5:])
	}
	if got := r.replyText("ok\xffok"); got != "okok" {
		t.Errorf("invalid UTF-8 = %q, want okok", got)
	}
}

// TestClientWaitForReplyReply: over the real router, the Go client's
// WaitForReply returns the turn's reply, with Message still the prompt.
func TestClientWaitForReplyReply(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvAPIRig(t, plan)
	srv := httptest.NewServer(rig.h)
	defer srv.Close()
	c := client.New(srv.URL, srv.Client(), client.WithHeader("Cookie", SessionCookie+"="+testSessionID))
	ctx := context.Background()
	sent, err := c.SendMessage(ctx, rig.project, client.SendMessageRequest{
		Provider: &client.Provider{ID: rig.provider, Model: "claude-test"}, Message: "what is it?",
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.WaitForReply(ctx, rig.project, sent.SessionID, sent.PromptID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Reply != "answer 1" || m.Message != "what is it?" {
		t.Errorf("WaitForReply = reply %q, message %q; want answer 1 and the prompt", m.Reply, m.Message)
	}
	// Once the session has ended its messages are read from the stored
	// rows, which keep the reply.
	if _, err := c.StopSession(ctx, rig.project, sent.SessionID); err != nil {
		t.Fatal(err)
	}
	d, err := c.GetSession(ctx, rig.project, sent.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if d.View != nil || len(d.Messages) != 1 || d.Messages[0].Reply != "answer 1" {
		t.Errorf("ended session: view %v, messages %+v; want no live view and the stored reply", d.View, d.Messages)
	}
}

// TestSessionReplyFolded: a prompt folded into a running turn (a
// TurnCompleted naming it with the host turn's id, after the host's own)
// gets the host turn's reply, on both stored rows.
func TestSessionReplyFolded(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvRig(t, plan)
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		if !strings.HasSuffix(promptID, "-1") {
			return // the folded prompt is answered by the host turn
		}
		s.send(agentEvent("main", plan.next(), &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
			agentEvent("main", plan.next(), &harnessv1.Message{Text: "both answered"}))
	}
	r := rig.start(t, "first")
	waitUntil(t, "the host turn started", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.replies.open) == 1 && r.replies.text["turn-1"] == "both answered"
	})
	p2, err := r.sendPrompt(context.Background(), "second", "u1", nil)
	if err != nil {
		t.Fatal(err)
	}
	p1 := "conv-" + r.idStr + "-1"
	rig.launcher.all()[0].send(
		agentEvent("main", plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: p1, Success: true}),
		agentEvent("main", plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: p2.PromptID, Success: true}),
	)
	rig.waitCompleted(t, 2)
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	for _, c := range rig.store.complete {
		if c.Reply != "both answered" || c.TurnID != "turn-1" {
			t.Errorf("message %d: reply %q turn %q, want the host turn's", c.N, c.Reply, c.TurnID)
		}
	}
}

// TestSessionReplyUnpromptedTurnCloses: a turn no prompt is waiting
// on (an unprompted one) still ends its reply when it completes, so the
// run keeps no entry for it and text after it attaches to no turn.
func TestSessionReplyUnpromptedTurnCloses(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvRig(t, plan)
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		s.send(
			agentEvent("main", plan.next(), &harnessv1.TurnStarted{TurnId: "turn-u"}),
			agentEvent("main", plan.next(), &harnessv1.Message{Text: "a background agent finished"}),
			agentEvent("main", plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-u", Success: true}),
			agentEvent("main", plan.next(), &harnessv1.Message{Text: "between turns"}),
			agentEvent("main", plan.next(), &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
			agentEvent("main", plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: true}),
		)
	}
	r := rig.start(t, "hello")
	rig.waitCompleted(t, 1)
	r.mu.Lock()
	open, text := append([]string(nil), r.replies.open...), len(r.replies.text)
	r.mu.Unlock()
	if len(open) != 0 || text != 0 {
		t.Errorf("after both turns: open %v, %d texts; want none", open, text)
	}
	rig.store.mu.Lock()
	reply := rig.store.complete[0].Reply
	rig.store.mu.Unlock()
	if reply != "" {
		t.Errorf("reply = %q, want none: the prompt's turn had no text", reply)
	}
}
