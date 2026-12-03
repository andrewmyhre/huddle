// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// RespondQuestion (IMM-2015) makes RespondPermission's guarantees for an
// agent's held questions.

func questionMsg(id string, seq uint64, reqID string) *harnessv1.FromHarness {
	ev := &harnessv1.AgentEvent{AgentId: id, Seq: seq}
	ev.Kind = &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: &harnessv1.QuestionAsked{
		RequestId: reqID, ToolCallId: "call-q",
		Questions: []*harnessv1.Question{{Question: "Which?", Options: []*harnessv1.QuestionOption{{Label: "A"}, {Label: "B"}}}},
	}}
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}}
}

func questionAnsweredMsg(id string, seq uint64, reqID string) *harnessv1.FromHarness {
	ev := &harnessv1.AgentEvent{AgentId: id, Seq: seq}
	ev.Kind = &harnessv1.AgentEvent_QuestionAnswered{QuestionAnswered: &harnessv1.QuestionAnswered{
		RequestId: reqID, Outcome: harnessv1.QuestionOutcome_QUESTION_OUTCOME_ANSWERED,
	}}
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}}
}

// questionHelloMsg is helloMsg advertising question_requests.
func questionHelloMsg() *harnessv1.FromHarness {
	m := helloMsg()
	m.GetHello().Capabilities.QuestionRequests = true
	return m
}

func answerOf(reqID, who string) *harnessv1.QuestionAnswer {
	return &harnessv1.QuestionAnswer{
		RequestId: reqID, Replies: []*harnessv1.QuestionReply{{Selected: []string{"A"}}},
		AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON, Answerer: who,
	}
}

// heldQuestion launches a session whose harness holds question q-1.
func heldQuestion(t *testing.T, th *testHub) (*Session, bidiStream, string) {
	t.Helper()
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	token := th.driver.dial(sess.ID()).Token
	s := th.attach(t, sess.ID(), token)
	send(t, s, questionHelloMsg())
	recvAttached(t, s, map[string]uint64{})
	send(t, s, startMsg("a1"))
	send(t, s, stateMsg("a1", 2, harnessv1.AgentState_AWAITING_PERMISSION))
	send(t, s, questionMsg("a1", 3, "q-1"))
	waitFor(t, "question held", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && len(n.QuestionRequests) == 1
	})
	return sess, s, token
}

func TestRespondQuestion(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.RespondQuestion(context.Background(), &harnessv1.QuestionAnswer{}); !errors.Is(err, ErrInvalidAnswer) {
		t.Fatalf("RespondQuestion(no id) = %v, want ErrInvalidAnswer", err)
	}
	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "u")); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("RespondQuestion before attach = %v, want ErrNotConnected", err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, questionHelloMsg())
	recvAttached(t, s, map[string]uint64{})
	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "u")); !errors.Is(err, ErrNotPending) {
		t.Fatalf("RespondQuestion(unknown) = %v, want ErrNotPending", err)
	}
	send(t, s, startMsg("a1"))
	send(t, s, stateMsg("a1", 2, harnessv1.AgentState_AWAITING_PERMISSION))
	send(t, s, questionMsg("a1", 3, "q-1"))
	waitFor(t, "question held", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && len(n.QuestionRequests) == 1
	})

	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "human-1")); err != nil {
		t.Fatalf("RespondQuestion: %v", err)
	}
	a := recvTo(t, s, 2*time.Second).GetQuestionAnswer()
	if a == nil || a.GetRequestId() != "q-1" || a.GetAnswerer() != "human-1" || len(a.GetReplies()) != 1 || a.GetReplies()[0].GetSelected()[0] != "A" {
		t.Fatalf("answer on stream = %v", a)
	}
	q := sess.View().Agent("a1").QuestionRequests
	if len(q) != 1 || q[0].Answer == nil || q[0].Answer.Answerer != "human-1" || q[0].Answer.At.IsZero() {
		t.Fatalf("questions = %+v, want q-1 still listed, answered, until closed", q)
	}
	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "human-2")); !errors.Is(err, ErrNotPending) {
		t.Fatalf("duplicate RespondQuestion = %v, want ErrNotPending", err)
	}
	send(t, s, questionAnsweredMsg("a1", 4, "q-1"))
	waitFor(t, "question closed", func() bool { return len(sess.View().Agent("a1").QuestionRequests) == 0 })
	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "human-3")); !errors.Is(err, ErrNotPending) {
		t.Fatalf("stale RespondQuestion = %v, want ErrNotPending", err)
	}
}

// Two people answering one question at once: exactly one answer is sent.
func TestRespondQuestionRaceOneWins(t *testing.T) {
	th := startHub(t)
	sess, s, _ := heldQuestion(t, th)
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = sess.RespondQuestion(context.Background(), answerOf("q-1", "racer"))
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrNotPending):
			t.Fatalf("racing RespondQuestion = %v, want nil or ErrNotPending", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d answers accepted, want exactly 1", ok)
	}
	if a := recvTo(t, s, 2*time.Second).GetQuestionAnswer(); a.GetRequestId() != "q-1" {
		t.Fatalf("answer on stream = %v", a)
	}
}

func TestRespondQuestionUnsupported(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t) // helloMsg: question_requests false
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	recvAttached(t, s, map[string]uint64{})
	send(t, s, startMsg("a1"))
	send(t, s, questionMsg("a1", 2, "q-1"))
	waitFor(t, "question applied", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && len(n.QuestionRequests) == 1
	})
	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "u")); !errors.Is(err, ErrQuestionsUnsupported) {
		t.Fatalf("RespondQuestion = %v, want ErrQuestionsUnsupported", err)
	}
	if a := sess.View().Agent("a1").QuestionRequests[0].Answer; a != nil {
		t.Fatalf("refused answer recorded: %+v", a)
	}
}

// Once the harness has exited its held questions are neither offered nor
// answerable.
func TestRespondQuestionAfterHarnessExit(t *testing.T) {
	th := startHub(t)
	sess, _, _ := heldQuestion(t, th)
	th.driver.handle(sess.ID()).exit()
	select {
	case <-sess.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done did not close after the harness exited")
	}
	if n := sess.View().Agent("a1"); n == nil || len(n.QuestionRequests) != 0 {
		t.Fatalf("after exit: %+v, want no question offered", n)
	}
	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "u")); !errors.Is(err, ErrNotPending) {
		t.Fatalf("RespondQuestion after exit = %v, want ErrNotPending", err)
	}
}

// A reconnect while a question is held keeps it answerable: the answer sent
// on the old stream is lost with it, and the resync snapshot lists it again.
func TestRespondQuestionAcrossReconnect(t *testing.T) {
	th := startHub(t)
	sess, _, token := heldQuestion(t, th)
	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "u")); err != nil {
		t.Fatalf("RespondQuestion on stream 1: %v", err)
	}
	s2 := th.attach(t, sess.ID(), token)
	send(t, s2, questionHelloMsg())
	recvAttached(t, s2, map[string]uint64{"a1": 3})
	sr := recvTo(t, s2, 2*time.Second).GetSnapshotRequest()
	if sr == nil {
		t.Fatal("no SnapshotRequest on stream 2")
	}
	pending := questionMsg("a1", 3, "q-1").GetAgentEvent().GetQuestionAsked()
	send(t, s2, snapshotMsg(sr.GetRequestId(), &harnessv1.AgentNode{
		AgentId: "a1", Name: "a1", State: harnessv1.AgentState_AWAITING_PERMISSION, LastSeq: 3,
		PendingQuestions: []*harnessv1.QuestionAsked{pending},
	}))
	waitFor(t, "resync left q-1 unanswered", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && len(n.QuestionRequests) == 1 && n.QuestionRequests[0].Answer == nil
	})
	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "u")); err != nil {
		t.Fatalf("RespondQuestion on stream 2: %v", err)
	}
	if a := recvTo(t, s2, 2*time.Second).GetQuestionAnswer(); a.GetRequestId() != "q-1" {
		t.Fatalf("answer on stream 2 = %v", a)
	}
}

// An answer whose send fails is reported, and the question stays answerable.
func TestRespondQuestionSendFailure(t *testing.T) {
	th := startHub(t)
	sess, s, _ := heldQuestion(t, th)
	sess.mu.Lock()
	real := sess.live
	sess.live = newAttach(failingStream{ctx: context.Background()})
	sess.mu.Unlock()
	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "u")); !errors.Is(err, errSendBroken) {
		t.Fatalf("RespondQuestion = %v, want the send error", err)
	}
	if q := sess.View().Agent("a1").QuestionRequests; len(q) != 1 || q[0].Answer != nil {
		t.Fatalf("after a failed send: %+v, want q-1 held and unanswered", q)
	}
	sess.mu.Lock()
	sess.live = real
	sess.mu.Unlock()
	if err := sess.RespondQuestion(context.Background(), answerOf("q-1", "u")); err != nil {
		t.Fatalf("RespondQuestion after the failure: %v", err)
	}
	if a := recvTo(t, s, 2*time.Second).GetQuestionAnswer(); a.GetRequestId() != "q-1" {
		t.Fatalf("answer on stream = %v", a)
	}
}
