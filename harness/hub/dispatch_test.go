// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import (
	"context"
	"errors"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// RespondDispatch (IMM-2653) reaches the harness on the stream whole, is
// refused before a stream is attached or without a request id, and a
// DispatchRequested from the harness reaches Events and leaves the tree
// alone.
func TestRespondDispatch(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	res := &harnessv1.DispatchResult{RequestId: "d1", Text: "done", Branch: "huddle/x"}
	if err := sess.RespondDispatch(context.Background(), res); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("RespondDispatch before attach = %v, want ErrNotConnected", err)
	}
	if err := sess.RespondDispatch(context.Background(), &harnessv1.DispatchResult{}); !errors.Is(err, ErrInvalidDispatch) {
		t.Fatalf("RespondDispatch with no id = %v, want ErrInvalidDispatch", err)
	}
	token := th.driver.dial(sess.ID()).Token
	s := th.attach(t, sess.ID(), token)
	send(t, s, helloMsg())
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	recvAttached(t, s, map[string]uint64{})

	send(t, s, &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
		DispatchRequested: &harnessv1.DispatchRequested{RequestId: "d1", Prompt: "go"}}})
	select {
	case m := <-sess.Events():
		if m.GetHello() == nil {
			t.Fatalf("first event = %v, want the Hello", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no Hello event")
	}
	select {
	case m := <-sess.Events():
		if d := m.GetDispatchRequested(); d == nil || d.GetRequestId() != "d1" || d.GetPrompt() != "go" {
			t.Fatalf("event = %v, want DispatchRequested d1", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DispatchRequested did not reach Events")
	}

	if err := sess.RespondDispatch(context.Background(), res); err != nil {
		t.Fatalf("RespondDispatch: %v", err)
	}
	got := recvTo(t, s, 2*time.Second)
	if r := got.GetDispatchResult(); r == nil || r.GetRequestId() != "d1" || r.GetText() != "done" || r.GetBranch() != "huddle/x" {
		t.Fatalf("message on stream = %v, want the DispatchResult", got)
	}
}

// RespondAgents (IMM-3097) reaches the harness whole, is refused before a
// stream is attached or without a request id, and the Attached the hub sends
// first says it answers agent requests; a ListAgentsRequested from the
// harness reaches Events.
func TestRespondAgents(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	res := &harnessv1.AgentsResult{RequestId: "a1", Agents: []*harnessv1.AgentInfo{{SessionId: "c1", State: "running"}}}
	if err := sess.RespondAgents(context.Background(), res); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("RespondAgents before attach = %v, want ErrNotConnected", err)
	}
	if err := sess.RespondAgents(context.Background(), &harnessv1.AgentsResult{}); !errors.Is(err, ErrInvalidDispatch) {
		t.Fatalf("RespondAgents with no id = %v, want ErrInvalidDispatch", err)
	}
	token := th.driver.dial(sess.ID()).Token
	s := th.attach(t, sess.ID(), token)
	send(t, s, helloMsg())
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	if a := recvTo(t, s, 2*time.Second).GetAttached(); a == nil || !a.GetAgentControl() {
		t.Fatalf("Attached = %v, want agent_control true", a)
	}

	send(t, s, &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_ListAgentsRequested{
		ListAgentsRequested: &harnessv1.ListAgentsRequested{RequestId: "a1"}}})
	for seen := false; !seen; {
		select {
		case m := <-sess.Events():
			if r := m.GetListAgentsRequested(); r != nil {
				seen = r.GetRequestId() == "a1"
			}
		case <-time.After(2 * time.Second):
			t.Fatal("ListAgentsRequested did not reach Events")
		}
	}
	if err := sess.RespondAgents(context.Background(), res); err != nil {
		t.Fatalf("RespondAgents: %v", err)
	}
	got := recvTo(t, s, 2*time.Second)
	if r := got.GetAgentsResult(); r == nil || r.GetRequestId() != "a1" || len(r.GetAgents()) != 1 || r.GetAgents()[0].GetSessionId() != "c1" {
		t.Fatalf("message on stream = %v, want the AgentsResult", got)
	}
}
