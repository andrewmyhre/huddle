// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package state

import (
	"errors"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Agent questions (IMM-2015): held, answered, closed, resynced and withdrawn
// by the same rules as permission requests.

func wireQuestion(reqID, toolCall string) *harnessv1.QuestionAsked {
	return &harnessv1.QuestionAsked{RequestId: reqID, ToolCallId: toolCall, Questions: []*harnessv1.Question{
		{Question: "Which colour?", Header: "Colour", Options: []*harnessv1.QuestionOption{{Label: "Red", Description: "warm"}, {Label: "Blue"}}},
		{Question: "Which sizes?", Header: "Sizes", MultiSelect: true, Options: []*harnessv1.QuestionOption{{Label: "S"}, {Label: "L"}}},
	}}
}

func asked(id string, seq uint64, reqID, toolCall string) *harnessv1.AgentEvent {
	ev := base(id, seq)
	ev.Kind = &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: wireQuestion(reqID, toolCall)}
	return ev
}

func questionDone(id string, seq uint64, reqID string, outcome harnessv1.QuestionOutcome) *harnessv1.AgentEvent {
	ev := base(id, seq)
	ev.Kind = &harnessv1.AgentEvent_QuestionAnswered{QuestionAnswered: &harnessv1.QuestionAnswered{RequestId: reqID, Outcome: outcome}}
	return ev
}

func questionTree(t *testing.T) (*Tree, *clock) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting), toolStart("a", 3, "call-q"), asked("a", 4, "q-1", "call-q"))
	return tr, c
}

func TestQuestionAsked(t *testing.T) {
	tr, c := questionTree(t)
	n := tr.View(c.now()).Agent("a")
	if n.State != awaiting {
		t.Fatalf("state = %v, want AWAITING_PERMISSION kept while the question's tool is in flight", n.State)
	}
	if len(n.QuestionRequests) != 1 {
		t.Fatalf("questions = %+v, want one", n.QuestionRequests)
	}
	q := n.QuestionRequests[0]
	if q.RequestID != "q-1" || q.ToolCallID != "call-q" || len(q.Questions) != 2 || q.Answer != nil || !q.RequestedAt.Equal(at(4).AsTime()) {
		t.Fatalf("question = %+v", q)
	}
	if q0, q1 := q.Questions[0], q.Questions[1]; q0.Text != "Which colour?" || q0.Header != "Colour" || q0.MultiSelect ||
		len(q0.Options) != 2 || q0.Options[0].Label != "Red" || q0.Options[0].Description != "warm" || !q1.MultiSelect {
		t.Fatalf("questions = %+v", q.Questions)
	}

	// The hub answers: still listed, answered, and not answerable twice.
	ans := QuestionAnswerAudit{AnsweredBy: person, Answerer: "u-1", At: c.now()}
	if !tr.AnswerQuestion("q-1", ans) {
		t.Fatal("AnswerQuestion = false, want true")
	}
	if tr.AnswerQuestion("q-1", ans) {
		t.Fatal("second AnswerQuestion = true, want false")
	}
	if tr.AnswerQuestion("nope", ans) || tr.AnswerQuestion("", ans) {
		t.Fatal("AnswerQuestion for no held question = true, want false")
	}
	n = tr.View(c.now()).Agent("a")
	if len(n.QuestionRequests) != 1 || n.QuestionRequests[0].Answer == nil || n.QuestionRequests[0].Answer.Answerer != "u-1" {
		t.Fatalf("after answer: %+v", n.QuestionRequests)
	}

	// A close for an id nobody holds changes nothing; the right one closes it.
	mustApply(t, tr, c, questionDone("a", 5, "q-9", harnessv1.QuestionOutcome_QUESTION_OUTCOME_ANSWERED))
	if n = tr.View(c.now()).Agent("a"); len(n.QuestionRequests) != 1 {
		t.Fatalf("unknown close dropped the question: %+v", n.QuestionRequests)
	}
	mustApply(t, tr, c, questionDone("a", 6, "q-1", harnessv1.QuestionOutcome_QUESTION_OUTCOME_ANSWERED))
	if n = tr.View(c.now()).Agent("a"); len(n.QuestionRequests) != 0 {
		t.Fatalf("after close: %+v, want none", n.QuestionRequests)
	}
	if tr.AnswerQuestion("q-1", ans) {
		t.Fatal("AnswerQuestion after close = true, want false (stale)")
	}
}

func TestQuestionViewDetached(t *testing.T) {
	tr, c := questionTree(t)
	v := tr.View(c.now())
	v.Agent("a").QuestionRequests[0].Questions[0].Options[0].Label = "changed"
	if got := tr.View(c.now()).Agent("a").QuestionRequests[0].Questions[0].Options[0].Label; got != "Red" {
		t.Fatalf("the view shares the tree's options: %q", got)
	}
}

func TestQuestionDroppedWhenAgentFinishes(t *testing.T) {
	tr, c := questionTree(t)
	mustApply(t, tr, c, finish("a", 5, stopped, ""))
	if n := tr.View(c.now()).Agent("a"); len(n.QuestionRequests) != 0 {
		t.Fatalf("finished agent holds %+v", n.QuestionRequests)
	}
	if tr.AnswerQuestion("q-1", QuestionAnswerAudit{At: c.now()}) {
		t.Fatal("AnswerQuestion on a finished agent = true, want false")
	}
}

func TestQuestionNotOfferedWhileLost(t *testing.T) {
	tr, c := questionTree(t)
	c.advance(DefaultLivenessTimeout + time.Second)
	n := tr.View(c.now()).Agent("a")
	if n.State != harnessv1.AgentState_LOST || len(n.QuestionRequests) != 0 {
		t.Fatalf("lost: state %v, questions %+v; want LOST with none offered", n.State, n.QuestionRequests)
	}
	if tr.AnswerQuestion("q-1", QuestionAnswerAudit{At: c.now()}) {
		t.Fatal("AnswerQuestion on a LOST agent = true, want false")
	}
	tr.Heartbeat(c.now())
	if n := tr.View(c.now()).Agent("a"); len(n.QuestionRequests) != 1 {
		t.Fatalf("after heartbeat: %+v, want q-1 listed", n.QuestionRequests)
	}
}

func TestUnanswerQuestion(t *testing.T) {
	tr, c := questionTree(t)
	if tr.UnanswerQuestion("q-1") {
		t.Fatal("UnanswerQuestion before any answer = true")
	}
	if !tr.AnswerQuestion("q-1", QuestionAnswerAudit{At: c.now()}) || !tr.UnanswerQuestion("q-1") {
		t.Fatal("answer then unanswer failed")
	}
	if !tr.AnswerQuestion("q-1", QuestionAnswerAudit{At: c.now()}) {
		t.Fatal("AnswerQuestion after unanswer = false, want true")
	}
}

func TestQuestionValidation(t *testing.T) {
	tr, c := questionTree(t)
	bad := []*harnessv1.AgentEvent{}
	ev := base("a", 5)
	ev.Kind = &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: &harnessv1.QuestionAsked{RequestId: "q-2"}} // no questions
	bad = append(bad, ev)
	ev = base("a", 6)
	ev.Kind = &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: wireQuestion("", "c")} // no id
	bad = append(bad, ev)
	bad = append(bad, questionDone("a", 7, "", harnessv1.QuestionOutcome_QUESTION_OUTCOME_ANSWERED))
	bad = append(bad, questionDone("a", 8, "q-1", harnessv1.QuestionOutcome_QUESTION_OUTCOME_UNSPECIFIED))
	for _, e := range bad {
		if err := tr.Apply(e, c.now()); !errors.Is(err, ErrInvalidEvent) {
			t.Fatalf("Apply(seq %d) = %v, want ErrInvalidEvent", e.GetSeq(), err)
		}
	}
	n := tr.View(c.now()).Agent("a")
	if len(n.QuestionRequests) != 1 || n.QuestionRequests[0].RequestID != "q-1" || n.LastSeq != 8 {
		t.Fatalf("after invalid events: %+v at seq %d, want q-1 kept and every seq consumed", n.QuestionRequests, n.LastSeq)
	}
	// A repeated id is the same question.
	mustApply(t, tr, c, asked("a", 9, "q-1", "other"))
	if n := tr.View(c.now()).Agent("a"); len(n.QuestionRequests) != 1 || n.QuestionRequests[0].ToolCallID != "call-q" {
		t.Fatalf("repeat: %+v", n.QuestionRequests)
	}
}

// IMM-2015: a reconnect while a question is held keeps it answerable, by the
// rules snapshotPermissions applies to permission requests.
func TestSnapshotKeepsPendingQuestion(t *testing.T) {
	snap := func(t *testing.T, tr *Tree, c *clock, node *harnessv1.AgentNode) *Node {
		t.Helper()
		if err := tr.ApplySnapshot(&harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{node}}, c.now()); err != nil {
			t.Fatalf("ApplySnapshot: %v", err)
		}
		return tr.View(c.now()).Agent("a")
	}
	t.Run("node lists the question", func(t *testing.T) {
		tr, c := questionTree(t)
		if !tr.AnswerQuestion("q-1", QuestionAnswerAudit{At: c.now()}) {
			t.Fatal("AnswerQuestion = false")
		}
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: awaiting, LastSeq: 4,
			PendingQuestions: []*harnessv1.QuestionAsked{wireQuestion("q-1", "call-q")}})
		if len(n.QuestionRequests) != 1 || n.QuestionRequests[0].Answer != nil || !n.QuestionRequests[0].RequestedAt.Equal(at(4).AsTime()) {
			t.Fatalf("after resync: %+v, want q-1 unanswered with its first RequestedAt", n.QuestionRequests)
		}
		if !tr.AnswerQuestion("q-1", QuestionAnswerAudit{At: c.now()}) {
			t.Fatal("question not answerable after resync")
		}
	})
	t.Run("node omits both fields but still awaits", func(t *testing.T) {
		tr, c := questionTree(t)
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: awaiting, LastSeq: 4})
		if len(n.QuestionRequests) != 1 {
			t.Fatalf("questions = %+v, want q-1 kept", n.QuestionRequests)
		}
	})
	t.Run("node lists a permission request but no question", func(t *testing.T) {
		// The question was answered and a call is now held instead: the
		// question is gone, and the request is what the agent waits on.
		tr, c := questionTree(t)
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: awaiting, LastSeq: 4,
			PendingPermissions: []*harnessv1.PermissionRequested{wirePermission("req-1", "call-1", "Bash", "{}")}})
		if len(n.QuestionRequests) != 0 || len(n.PermissionRequests) != 1 {
			t.Fatalf("questions %+v, requests %+v", n.QuestionRequests, n.PermissionRequests)
		}
	})
	t.Run("node lists a question but no permission request", func(t *testing.T) {
		tr, c := newTree(t)
		mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting), permRequest("a", 3, "req-1", "call-1", "Bash", "{}"))
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: awaiting, LastSeq: 3,
			PendingQuestions: []*harnessv1.QuestionAsked{wireQuestion("q-1", "call-q")}})
		if len(n.PermissionRequests) != 0 || len(n.QuestionRequests) != 1 {
			t.Fatalf("requests %+v, questions %+v; want the stale request dropped", n.PermissionRequests, n.QuestionRequests)
		}
	})
	t.Run("node is no longer waiting", func(t *testing.T) {
		tr, c := questionTree(t)
		if n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: working, LastSeq: 4}); len(n.QuestionRequests) != 0 {
			t.Fatalf("questions = %+v, want none", n.QuestionRequests)
		}
	})
	t.Run("terminal node holds nothing", func(t *testing.T) {
		tr, c := questionTree(t)
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: stopped, LastSeq: 4,
			PendingQuestions: []*harnessv1.QuestionAsked{wireQuestion("q-1", "call-q")}})
		if len(n.QuestionRequests) != 0 {
			t.Fatalf("questions = %+v", n.QuestionRequests)
		}
	})
	t.Run("invalid and duplicate entries are dropped", func(t *testing.T) {
		tr, c := newTree(t)
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: awaiting, LastSeq: 5,
			PendingQuestions: []*harnessv1.QuestionAsked{
				wireQuestion("q-7", "c"), wireQuestion("q-7", "c"), wireQuestion("", "c"), {RequestId: "q-8"},
			}})
		if len(n.QuestionRequests) != 1 || n.QuestionRequests[0].RequestID != "q-7" {
			t.Fatalf("questions = %+v", n.QuestionRequests)
		}
	})
}

func TestQuestionRequestsCapability(t *testing.T) {
	tr := New(Options{})
	if tr.QuestionRequestsSupported() {
		t.Fatal("supported before Hello")
	}
	tr.Hello(&harnessv1.Hello{Capabilities: &harnessv1.Capabilities{QuestionRequests: true}}, t0)
	if !tr.QuestionRequestsSupported() || !tr.View(t0).Capabilities.QuestionRequests {
		t.Fatal("Hello's question_requests not recorded")
	}
}
