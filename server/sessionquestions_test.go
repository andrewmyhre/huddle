package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/state"
)

// Agent questions end to end (IMM-2015, IMM-2016): the HTTP API, the
// session runner, the real hub over gRPC and the real local driver,
// with the fake harness binary (script "question") standing in for the
// Claude harness, which asks "Which colour?" (Red, Blue) and "Which sizes?"
// (S, M, L, multi_select).

func newQuestionRig(t *testing.T) *convAPIRig {
	t.Helper()
	return newPermissionRig(t, map[string]string{"FAKE_SCRIPT": "question"})
}

// pendingQuestions are the questions the live view lists.
func pendingQuestions(out ConversationOutput) []LabQuestionRequest {
	var all []LabQuestionRequest
	var walk func([]LabAgent)
	walk = func(as []LabAgent) {
		for _, a := range as {
			all = append(all, a.QuestionRequests...)
			walk(a.Children)
		}
	}
	if out.Body.View != nil {
		walk(out.Body.View.Roots)
	}
	return all
}

func (rig *convAPIRig) waitQuestion(t *testing.T, id string) LabQuestionRequest {
	t.Helper()
	var got []LabQuestionRequest
	waitUntil(t, "a pending question", func() bool {
		out := rig.get(t, id)
		failIfFailed(t, out)
		got = pendingQuestions(out)
		return len(got) == 1
	})
	return got[0]
}

func questionPath(project, id, requestID string) string {
	return strings.Replace(convPath(ConversationQuestionPath, project, id), "{requestID}", requestID, 1)
}

func (rig *convAPIRig) answerQ(t *testing.T, id, requestID string, answers ...map[string]any) int {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"answers": answers})
	return rig.do(t, http.MethodPost, questionPath(rig.project, id, requestID), string(b)).Code
}

// eventsAs lists the session's stored events through the API, as the
// session user (auth "") or with a bearer token.
func (rig *convAPIRig) eventsAs(t *testing.T, auth, id string) []LabEvent {
	t.Helper()
	path := convPath(ConversationEventsPath, rig.project, id) + "?limit=1000"
	rec := rig.do(t, http.MethodGet, path, "")
	if auth != "" {
		rec = rig.doBearer(t, auth, false, http.MethodGet, path, "")
	}
	var out ListConversationEventsOutput
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out.Body) != nil {
		t.Fatalf("events = %d: %s", rec.Code, rec.Body)
	}
	return out.Body.Events
}

// ofKind are the events of one kind, as their raw JSON bodies.
func ofKind(evs []LabEvent, kind string) []string {
	var out []string
	for _, e := range evs {
		if e.Kind == kind {
			b, _ := json.Marshal(e.Event)
			out = append(out, string(b))
		}
	}
	return out
}

// storedAnswers decodes the stored question_answered events.
func (rig *convAPIRig) storedAnswers(id string) []*harnessv1.QuestionAnswered {
	var out []*harnessv1.QuestionAnswered
	for _, e := range rig.db.storedEvents(id) {
		if e.Kind != "question_answered" {
			continue
		}
		var ev struct {
			AgentEvent struct {
				QuestionAnswered struct {
					RequestID  string `json:"request_id"`
					Outcome    string `json:"outcome"`
					AnsweredBy string `json:"answered_by"`
					Answerer   string `json:"answerer"`
					Answers    []struct {
						Question string   `json:"question"`
						Selected []string `json:"selected"`
						Custom   string   `json:"custom"`
						Discuss  bool     `json:"discuss"`
						Answer   string   `json:"answer"`
					} `json:"answers"`
				} `json:"question_answered"`
			} `json:"agent_event"`
		}
		if json.Unmarshal(e.Event, &ev) != nil {
			continue
		}
		q := ev.AgentEvent.QuestionAnswered
		qa := &harnessv1.QuestionAnswered{RequestId: q.RequestID, Answerer: q.Answerer,
			Outcome:    harnessv1.QuestionOutcome(harnessv1.QuestionOutcome_value[q.Outcome]),
			AnsweredBy: harnessv1.PermissionAnswerer(harnessv1.PermissionAnswerer_value[q.AnsweredBy])}
		for _, a := range q.Answers {
			qa.Answers = append(qa.Answers, &harnessv1.QuestionResponse{Question: a.Question, Selected: a.Selected, Custom: a.Custom, Discuss: a.Discuss, Answer: a.Answer})
		}
		out = append(out, qa)
	}
	return out
}

// TestQuestionEndToEnd: a question is held and shown, the same, to two
// viewers; refused answers (no permission, another's session, a bad
// shape) leave it pending; a person's answer reaches the agent and is
// stored with the question; a second answer is stale; and both questions
// and answers stay in the history after the turns and after the
// session ends.
func TestQuestionEndToEnd(t *testing.T) {
	t.Parallel()
	rig := newQuestionRig(t)
	c := rig.create(t, "ask")
	q := rig.waitQuestion(t, c.ID)
	want := LabQuestionRequest{RequestID: q.RequestID, ToolCallID: q.ToolCallID, Questions: []LabQuestion{
		{Question: "Which colour?", Header: "Colour", Options: []LabQuestionOption{{Label: "Red", Description: "warm"}, {Label: "Blue", Description: "cool"}}},
		{Question: "Which sizes?", Header: "Sizes", MultiSelect: true, Options: []LabQuestionOption{{Label: "S"}, {Label: "M"}, {Label: "L"}}},
	}}
	// Its deadline is the held-call timeout's (IMM-2177); the rest is the
	// question as asked.
	if q.ExpiresAt == nil {
		t.Fatal("pending question has no expires_at")
	}
	want.ExpiresAt = q.ExpiresAt
	if q.RequestID == "" || !reflect.DeepEqual(q, want) {
		t.Fatalf("pending question = %+v, want %+v", q, want)
	}

	// IMM-2016: a second viewer, here a Project Agent Client token, sees
	// the same question in the live view.
	viewer := "Bearer " + rig.mintRole(t, rig.project, "viewer", db.ProjectAgentClientRole)
	rec := rig.doBearer(t, viewer, false, http.MethodGet, convPath(ConversationPath, rig.project, c.ID), "")
	var other ConversationOutput
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &other.Body) != nil {
		t.Fatalf("second viewer get = %d: %s", rec.Code, rec.Body)
	}
	if got := pendingQuestions(other); len(got) != 1 || !reflect.DeepEqual(got[0], q) {
		t.Fatalf("second viewer sees %+v, want %+v", got, q)
	}

	stillPending := func(why string) {
		t.Helper()
		if got := pendingQuestions(rig.get(t, c.ID)); len(got) != 1 || got[0].RequestID != q.RequestID || got[0].Answered {
			t.Fatalf("after %s: %+v, want the question still pending and unanswered", why, got)
		}
	}
	red := map[string]any{"selected": []string{"Red"}}
	sizes := map[string]any{"selected": []string{"S", "L"}, "custom": " XL "}

	// Without AgentMessages: Create the answer is 403.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgRead, promptAnswer))
	if code := rig.answerQ(t, c.ID, q.RequestID, red, sizes); code != http.StatusForbidden {
		t.Fatalf("answer without AgentMessages: Create = %d, want 403", code)
	}
	stillPending("the 403")
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer))

	// An Agent Client token reaches only sessions it started.
	narrow := "Bearer " + rig.mintRole(t, rig.project, "narrow", db.AgentClientRole)
	body, _ := json.Marshal(map[string]any{"answers": []map[string]any{red, sizes}})
	if rec := rig.doBearer(t, narrow, false, http.MethodPost, questionPath(rig.project, c.ID, q.RequestID), string(body)); rec.Code != http.StatusNotFound {
		t.Fatalf("Agent Client answer on another's session = %d, want 404", rec.Code)
	}
	stillPending("the token 404")

	// Answers that do not fit the question are 422.
	for name, answers := range map[string][]map[string]any{
		"too few":                   {red},
		"unknown option":            {{"selected": []string{"Green"}}, sizes},
		"two for single":            {{"selected": []string{"Red", "Blue"}}, sizes},
		"option and custom, single": {{"selected": []string{"Red"}, "custom": "x"}, sizes},
		"empty":                     {{}, sizes},
		"blank custom":              {{"custom": "   "}, sizes},
		"discuss with an option":    {{"selected": []string{"Red"}, "discuss": true}, sizes},
		"repeated option":           {red, {"selected": []string{"S", "S"}}},
	} {
		if code := rig.answerQ(t, c.ID, q.RequestID, answers...); code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: answer = %d, want 422", name, code)
		}
	}
	stillPending("the 422s")
	if code := rig.answerQ(t, c.ID, "no-such-question", red, sizes); code != http.StatusConflict {
		t.Fatalf("answer to an unknown question = %d, want 409", code)
	}

	// The answer reaches the agent, in the order and form it was given.
	if code := rig.answerQ(t, c.ID, q.RequestID, red, sizes); code != http.StatusOK {
		t.Fatalf("answer = %d, want 200", code)
	}
	rig.waitTurns(t, c.ID, 1)
	waitUntil(t, "the reply stored", func() bool { return rig.lastMessage(c.ID) != "" })
	if got := rig.lastMessage(c.ID); got != "answers: Red | S, L, XL" {
		t.Fatalf("reply = %q, want %q", got, "answers: Red | S, L, XL")
	}
	if got := pendingQuestions(rig.get(t, c.ID)); len(got) != 0 {
		t.Fatalf("after the answer: %+v pending, want none", got)
	}
	if code := rig.answerQ(t, c.ID, q.RequestID, red, sizes); code != http.StatusConflict {
		t.Fatalf("second answer = %d, want 409", code)
	}

	// A second question, answered None of these / discuss, with a note.
	if rec := rig.send(t, c.ID, "ask"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	q2 := rig.waitQuestion(t, c.ID)
	if q2.RequestID == q.RequestID {
		t.Fatalf("second question reused id %s", q2.RequestID)
	}
	if code := rig.answerQ(t, c.ID, q2.RequestID, map[string]any{"discuss": true, "custom": "let's talk"}, map[string]any{"discuss": true}); code != http.StatusOK {
		t.Fatalf("discuss answer = %d, want 200", code)
	}
	rig.waitTurns(t, c.ID, 2)
	waitUntil(t, "the discuss reply stored", func() bool { return rig.lastMessage(c.ID) != "answers: Red | S, L, XL" })
	if got := rig.lastMessage(c.ID); got != "answers: discuss: let's talk | discuss" {
		t.Fatalf("reply = %q", got)
	}

	// The history keeps each question and its answer, by their own kinds,
	// with who answered and what the agent was told.
	waitUntil(t, "both answers stored", func() bool { return rig.storedKinds(c.ID)["question_answered"] == 2 })
	if k := rig.storedKinds(c.ID); k["question_asked"] != 2 {
		t.Fatalf("stored kinds = %v, want 2 question_asked", k)
	}
	got := rig.storedAnswers(c.ID)
	person := harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON
	answered := harnessv1.QuestionOutcome_QUESTION_OUTCOME_ANSWERED
	if len(got) != 2 || got[0].GetRequestId() != q.RequestID || got[0].GetOutcome() != answered || got[0].GetAnsweredBy() != person ||
		got[0].GetAnswerer() != testSub || len(got[0].GetAnswers()) != 2 ||
		got[0].GetAnswers()[0].GetAnswer() != "Red" || got[0].GetAnswers()[0].GetQuestion() != "Which colour?" ||
		strings.Join(got[0].GetAnswers()[1].GetSelected(), ",") != "S,L" || got[0].GetAnswers()[1].GetCustom() != "XL" ||
		got[0].GetAnswers()[1].GetAnswer() != "S, L, XL" {
		t.Fatalf("first stored answer = %v", got)
	}
	if a := got[1].GetAnswers(); got[1].GetRequestId() != q2.RequestID || len(a) != 2 || !a[0].GetDiscuss() || a[0].GetCustom() != "let's talk" || !a[1].GetDiscuss() {
		t.Fatalf("second stored answer = %v", got[1])
	}

	// After the session ends, a reload (a fresh read of the events)
	// still shows every question before its answer, and both viewers read
	// the same records.
	if rec := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, c.ID), ""); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d: %s", rec.Code, rec.Body)
	}
	evs := rig.eventsAs(t, "", c.ID)
	pos := map[string][]int{}
	for i, e := range evs {
		pos[e.Kind] = append(pos[e.Kind], i)
	}
	if len(pos["question_asked"]) != 2 || len(pos["question_answered"]) != 2 ||
		pos["question_asked"][0] > pos["question_answered"][0] || pos["question_asked"][1] > pos["question_answered"][1] {
		t.Fatalf("event order = %v, want each question before its answer", pos)
	}
	theirs := rig.eventsAs(t, viewer, c.ID)
	for _, k := range []string{"question_asked", "question_answered"} {
		if a, b := ofKind(evs, k), ofKind(theirs, k); !reflect.DeepEqual(a, b) || len(a) != 2 {
			t.Fatalf("%s: viewer 1 %v, viewer 2 %v; want the same two", k, a, b)
		}
	}
}

// TestQuestionDiesWithItsHarness: a question held by a harness that crashed
// is no longer offered, and answering it is 409.
func TestQuestionDiesWithItsHarness(t *testing.T) {
	t.Parallel()
	// See TestPermissionPromptDiesWithItsHarness: the question is pending only
	// until the crash.
	rig := newPermissionRig(t, map[string]string{"FAKE_SCRIPT": "question", "FAKE_CRASH_DELAY": "3s"})
	c := rig.create(t, "ask crash")
	q := rig.waitQuestion(t, c.ID)
	waitUntil(t, "the crashed harness's question withdrawn", func() bool { return len(pendingQuestions(rig.get(t, c.ID))) == 0 })
	if code := rig.answerQ(t, c.ID, q.RequestID, map[string]any{"selected": []string{"Red"}}, map[string]any{"selected": []string{"S"}}); code != http.StatusConflict {
		t.Fatalf("answer after the crash = %d, want 409", code)
	}
	waitUntil(t, "the session ended", func() bool { return rig.get(t, c.ID).Body.Conversation.Status == SessionFailed })
	// The question stays in the history even though it was never answered.
	if k := rig.storedKinds(c.ID); k["question_asked"] != 1 {
		t.Fatalf("stored kinds = %v, want the question kept", k)
	}
}

// TestAnswerQuestionMapsHubErrors: the hub's refusals reach the caller as
// the runner's own errors, so the handler can answer 409.
func TestAnswerQuestionMapsHubErrors(t *testing.T) {
	t.Parallel()
	held := func(err error) *sessionRun {
		return &sessionRun{session: &questionSession{err: err}}
	}
	a := &harnessv1.QuestionAnswer{RequestId: "q", Replies: []*harnessv1.QuestionReply{{Selected: []string{"A"}}}}
	for _, tc := range []struct{ hubErr, want error }{
		{hub.ErrNotPending, errQuestionNotPending},
		{hub.ErrInvalidAnswer, errQuestionNotPending},
		{hub.ErrQuestionsUnsupported, errQuestionsUnsupported},
		{hub.ErrNotConnected, errPermissionNoHarness},
	} {
		if err := held(tc.hubErr).answerQuestion(context.Background(), a); err != tc.want {
			t.Errorf("hub %v: answerQuestion = %v, want %v", tc.hubErr, err, tc.want)
		}
	}
	if err := held(nil).answerQuestion(context.Background(), a); err != nil {
		t.Errorf("accepted answer: %v", err)
	}
	if err := held(nil).answerQuestion(context.Background(), &harnessv1.QuestionAnswer{RequestId: "other"}); err != errQuestionNotPending {
		t.Errorf("unknown question: %v, want errQuestionNotPending", err)
	}
	if err := (&sessionRun{session: &fakeLabSession{}}).answerQuestion(context.Background(), a); err != errQuestionsUnsupported {
		t.Errorf("a session that takes no answers: %v, want errQuestionsUnsupported", err)
	}
	if err := (&sessionRun{}).answerQuestion(context.Background(), a); err != errPermissionNoHarness {
		t.Errorf("no session yet: %v, want errPermissionNoHarness", err)
	}
}

// questionSession holds question "q" (one single-select question with
// option A) and answers RespondQuestion with err.
type questionSession struct {
	fakeLabSession
	err error
}

func (s *questionSession) View() state.View {
	return state.View{Roots: []*state.Node{{ID: "main", QuestionRequests: []state.QuestionRequest{{
		RequestID: "q", Questions: []state.Question{{Text: "Which?", Options: []state.QuestionOption{{Label: "A"}}}},
	}}}}}
}

func (s *questionSession) RespondQuestion(context.Context, *harnessv1.QuestionAnswer) error {
	return s.err
}

func TestCheckReplies(t *testing.T) {
	t.Parallel()
	q := state.QuestionRequest{Questions: []state.Question{
		{Text: "one", Options: []state.QuestionOption{{Label: "A"}, {Label: "B"}}},
		{Text: "many", MultiSelect: true, Options: []state.QuestionOption{{Label: "X"}, {Label: "Y"}}},
	}}
	r := func(sel []string, custom string, discuss bool) *harnessv1.QuestionReply {
		return &harnessv1.QuestionReply{Selected: sel, Custom: custom, Discuss: discuss}
	}
	ok := [][]*harnessv1.QuestionReply{
		{r([]string{"A"}, "", false), r([]string{"X", "Y"}, "", false)},
		{r(nil, "mine", false), r([]string{"Y"}, "and more", false)},
		{r(nil, "", true), r(nil, "a note", true)},
	}
	for i, rs := range ok {
		if err := checkReplies(q, rs); err != nil {
			t.Errorf("ok %d: %v", i, err)
		}
	}
	bad := [][]*harnessv1.QuestionReply{
		{r([]string{"A"}, "", false)},
		{r([]string{"A"}, "", false), r([]string{"X"}, "", false), r(nil, "", true)},
		{r([]string{"C"}, "", false), r([]string{"X"}, "", false)},
		{r([]string{"A", "B"}, "", false), r([]string{"X"}, "", false)},
		{r([]string{"A"}, "c", false), r([]string{"X"}, "", false)},
		{r(nil, "", false), r([]string{"X"}, "", false)},
		{r([]string{"A"}, "", true), r([]string{"X"}, "", false)},
		{r([]string{"A"}, "", false), r([]string{"X", "X"}, "", false)},
	}
	for i, rs := range bad {
		var e errQuestionReplies
		if err := checkReplies(q, rs); !errors.As(err, &e) {
			t.Errorf("bad %d: %v, want errQuestionReplies", i, err)
		}
	}
}

func TestPersonAnswer(t *testing.T) {
	t.Parallel()
	in := &AnswerQuestionInput{RequestID: "q-1"}
	in.Body.Answers = []QuestionReplyBody{{Selected: []string{"A"}}, {Custom: "  mine  ", Discuss: true}}
	a := personAnswer(in, "user-1")
	if a.GetRequestId() != "q-1" || a.GetAnsweredBy() != harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON || a.GetAnswerer() != "user-1" ||
		len(a.GetReplies()) != 2 || a.GetReplies()[0].GetSelected()[0] != "A" || a.GetReplies()[1].GetCustom() != "mine" || !a.GetReplies()[1].GetDiscuss() {
		t.Fatalf("answer = %v", a)
	}
}
