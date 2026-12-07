package client

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// foldedCompletion is p's TurnCompleted folded into turn hostTurn: it
// names p with the host turn's id, and p has no TurnStarted of its own.
func foldedCompletion(t *testing.T, seq int64, p, hostTurn string, ok bool) string {
	return storedAgent(t, seq, "turn_completed", "main", func(e *harnessv1.AgentEvent) {
		tc := &harnessv1.TurnCompleted{TurnId: hostTurn, PromptId: p, Success: ok}
		if !ok {
			tc.Error = "the model gave up"
		}
		e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: tc}
	})
}

// TestResponseWatchFoldedPrompt: p2 was folded into p1's running turn, so
// the log has TS(p1), a message, TC(p1) and TC(p2) with p1's turn id
// (turnBinding.test.ts R2). Watching p2 delivers that turn from its start,
// calls TurnCompleted for p2, and returns its outcome.
func TestResponseWatchFoldedPrompt(t *testing.T) {
	for _, ok := range []bool{true, false} {
		t.Run(strconv.FormatBool(ok), func(t *testing.T) {
			s := &watchServer{events: []string{
				heartbeat(t, 1),
				turnStarted(t, 2, "p1"),
				message(t, 3, "main", "for p1 and p2"),
				turnCompleted(t, 4, "p1", true),
				foldedCompletion(t, 5, "p2", "turn-p1", ok),
			}}
			c := s.client(t)
			var seqs []int64
			var done []string
			h := anyOnly(&seqs)
			h.TurnCompleted = func(e TurnCompleted) error { done = append(done, e.PromptID+"@"+e.TurnID); return nil }
			err := replyTo(c, "p2", false).Watch(boundedCtx(t), h)
			var tf *TurnFailedError
			switch {
			case ok && err != nil:
				t.Fatalf("err = %v, want nil", err)
			case !ok && (!errors.As(err, &tf) || tf.Reason != "the model gave up"):
				t.Fatalf("err = %v, want the folded turn's failure", err)
			}
			if !reflect.DeepEqual(seqs, []int64{2, 3, 4, 5}) {
				t.Errorf("delivered %v, want the host turn from its start, 2 to 5", seqs)
			}
			if !reflect.DeepEqual(done, []string{"p1@turn-p1", "p2@turn-p1"}) {
				t.Errorf("TurnCompleted calls %v, want p1's then p2's", done)
			}
		})
	}
}

// TestResponseWatchFoldedNoStart: the host turn's TurnStarted is not in
// the log (another turn id), so only the folded TurnCompleted is
// delivered, and it ends the watch at once rather than after the grace.
func TestResponseWatchFoldedNoStart(t *testing.T) {
	s := &watchServer{events: []string{
		turnStarted(t, 1, "p1"),
		foldedCompletion(t, 2, "p2", "turn-elsewhere", true),
	}}
	c := s.client(t)
	var seqs []int64
	if err := replyTo(c, "p2", false).Watch(boundedCtx(t), anyOnly(&seqs)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seqs, []int64{2}) {
		t.Errorf("delivered %v, want only the folded completion, 2", seqs)
	}
	if _, sessions := s.counts(); sessions != 0 {
		t.Errorf("%d status reads, want none: the event ended it", sessions)
	}
}

// TestResponseWatchStopWatchOnFailedTurn: StopWatch from the TurnCompleted
// of a failed turn makes Watch nil, as documented.
func TestResponseWatchStopWatchOnFailedTurn(t *testing.T) {
	s := &watchServer{events: replyEvents(t, false)}
	c := s.client(t)
	err := replyTo(c, "p2", false).Watch(boundedCtx(t), Handlers{TurnCompleted: func(TurnCompleted) error { return StopWatch }})
	if err != nil {
		t.Errorf("err = %v, want nil for StopWatch", err)
	}
}

// TestWatchUnknownEnumValues: an enum value newer than the server's proto
// names is written as a number by protojson; it reads as UNKNOWN_<n>, in
// a typed event and in a response's own turn reading, and does not end
// Watch.
func TestWatchUnknownEnumValues(t *testing.T) {
	s := &watchServer{events: []string{
		storedAgent(t, 1, "state_changed", "main", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_StateChanged{StateChanged: &harnessv1.StateChanged{State: harnessv1.AgentState(9), Activity: harnessv1.Activity(12)}}
		}),
		turnStarted(t, 2, "p1"),
		storedAgent(t, 3, "turn_completed", "main", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{
				TurnId: "turn-p1", PromptId: "p1", Error: "new", Failure: harnessv1.TurnFailure(99)}}
		}),
	}}
	if !strings.Contains(s.events[0], `"state":9`) || !strings.Contains(s.events[2], `"failure":99`) {
		t.Fatalf("the encoder did not write numbers: %s / %s", s.events[0], s.events[2])
	}
	c := s.client(t)
	var states []StateChanged
	var done []TurnCompleted
	err := replyTo(c, "p1", true).Watch(boundedCtx(t), Handlers{
		StateChanged:  func(e StateChanged) error { states = append(states, e); return nil },
		TurnCompleted: func(e TurnCompleted) error { done = append(done, e); return nil },
	})
	var tf *TurnFailedError
	if !errors.As(err, &tf) || tf.Failure != "" || tf.Reason != "new" {
		t.Errorf("err = %v, want a TurnFailedError with no Failure constant", err)
	}
	if len(states) != 1 || states[0].State != "UNKNOWN_9" || states[0].Activity != "UNKNOWN_12" {
		t.Errorf("states %+v, want UNKNOWN_9 and UNKNOWN_12", states)
	}
	if len(done) != 1 || done[0].Failure != "" {
		t.Errorf("TurnCompleted %+v, want one with Failure empty", done)
	}
	var e Enum
	if err := e.UnmarshalJSON([]byte(`true`)); err == nil {
		t.Error("a bool read as an enum")
	}
}

// TestWatchDecodeErrorCanBeSkipped: the DecodeError names the event's Seq
// and kind, and AfterSeq(Seq) resumes past it.
func TestWatchDecodeErrorCanBeSkipped(t *testing.T) {
	bad := `{"seq":2,"received_at":"2026-11-12T09:30:02Z","kind":"message","event":{"agent_event":{"agent_id":"main","seq":"2","message":{"text":5}}}}`
	s := &watchServer{statuses: []string{"stopped"}, events: []string{message(t, 1, "main", "a"), bad, message(t, 3, "main", "c")}}
	c := s.client(t)
	var texts []string
	h := Handlers{Message: func(m Message) error { texts = append(texts, m.Text); return nil }}
	err := c.Watch(boundedCtx(t), testProject, testConv, h)
	var de *DecodeError
	if !errors.As(err, &de) || de.Seq != 2 || de.Kind != "message" || de.Err == nil {
		t.Fatalf("err = %v, want a DecodeError at seq 2", err)
	}
	if err := c.Watch(boundedCtx(t), testProject, testConv, h, AfterSeq(de.Seq)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(texts, []string{"a", "c"}) {
		t.Errorf("messages %v, want a, then c after the skip", texts)
	}
}

// TestWatchMalformedAgentStarted: with no AgentStarted handler, an
// agent_started Watch cannot read is skipped; with one, it is a
// DecodeError.
func TestWatchMalformedAgentStarted(t *testing.T) {
	bad := `{"seq":1,"received_at":"2026-11-12T09:30:01Z","kind":"agent_started","event":{"agent_event":{"agent_id":"sub-1","seq":"1","agent_started":{"parent_agent_id":7,"name":7}}}}`
	events := []string{bad, message(t, 2, "sub-1", "hi")}
	s := &watchServer{statuses: []string{"stopped"}, events: events}
	c := s.client(t)
	var seqs []int64
	if err := c.Watch(boundedCtx(t), testProject, testConv, anyOnly(&seqs)); err != nil {
		t.Fatalf("no handler: %v, want nil", err)
	}
	if !reflect.DeepEqual(seqs, []int64{1, 2}) {
		t.Errorf("delivered %v, want 1 and 2", seqs)
	}
	err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{AgentStarted: func(AgentStarted) error { return nil }})
	var de *DecodeError
	if !errors.As(err, &de) || de.Seq != 1 || de.Kind != "agent_started" {
		t.Errorf("with a handler: %v, want a DecodeError at seq 1", err)
	}
}

// TestWatchPageCounts measures the resume cost: AfterSeq over a 5000-event
// history reads it in pages of watchPageLimit, asked for as limit.
func TestWatchPageCounts(t *testing.T) {
	events := make([]string, 5000)
	for i := range events {
		events[i] = heartbeat(t, int64(i+1))
	}
	for _, tc := range []struct{ limit, pages int }{{1000, 5}, {500, 10}} {
		s := &watchServer{statuses: []string{"stopped"}, events: events}
		c := s.client(t)
		old := watchPageLimit
		watchPageLimit = tc.limit
		var seqs []int64
		err := c.Watch(boundedCtx(t), testProject, testConv, anyOnly(&seqs), AfterSeq(4990))
		watchPageLimit = old
		if err != nil {
			t.Fatal(err)
		}
		if len(seqs) != 10 || seqs[0] != 4991 {
			t.Errorf("limit %d: delivered %d from %v, want 10 from 4991", tc.limit, len(seqs), seqs[:1])
		}
		// The pages with events, then the two empty reads around the
		// final status.
		if calls, _ := s.counts(); calls != tc.pages+2 {
			t.Errorf("limit %d: %d events requests, want %d pages and 2 empty", tc.limit, calls, tc.pages)
		}
		if s.limits[0] != strconv.Itoa(tc.limit) {
			t.Errorf("asked limit=%s, want %d", s.limits[0], tc.limit)
		}
	}
}

// protoStructs maps each proto message a stored event can hold to the
// client struct that decodes it. The envelope messages (FromHarness,
// AgentEvent) and well-known types are not here: the envelope is read by
// openEnvelope, Timestamp is time.Time and Value is json.RawMessage.
var protoStructs = map[string]reflect.Type{
	"Hello": reflect.TypeFor[Hello](), "Capabilities": reflect.TypeFor[Capabilities](),
	"RepoCloneReport": reflect.TypeFor[RepoCloneReport](), "Heartbeat": reflect.TypeFor[Heartbeat](), "Snapshot": reflect.TypeFor[Snapshot](),
	"AgentNode": reflect.TypeFor[SnapshotAgent](), "ToolCall": reflect.TypeFor[SnapshotTool](),
	"Task": reflect.TypeFor[SnapshotTask](), "AgentStarted": reflect.TypeFor[AgentStarted](),
	"StateChanged": reflect.TypeFor[StateChanged](), "ToolStarted": reflect.TypeFor[ToolStarted](),
	"ToolFinished": reflect.TypeFor[ToolFinished](), "TurnStarted": reflect.TypeFor[TurnStarted](),
	"TurnCompleted": reflect.TypeFor[TurnCompleted](), "Message": reflect.TypeFor[Message](),
	"AgentFinished": reflect.TypeFor[AgentFinished](), "Hook": reflect.TypeFor[Hook](),
	"ProviderError": reflect.TypeFor[ProviderError](), "Compaction": reflect.TypeFor[Compaction](),
	"WorkspaceChanged": reflect.TypeFor[WorkspaceChanged](), "TaskUpdated": reflect.TypeFor[TaskUpdated](),
	"Progress": reflect.TypeFor[Progress](), "Usage": reflect.TypeFor[Usage](),
	"PermissionRequested": reflect.TypeFor[PermissionRequested](), "PermissionSuggestion": reflect.TypeFor[PermissionSuggestion](),
	"PermissionResolved": reflect.TypeFor[PermissionResolved](), "Thought": reflect.TypeFor[Thought](),
	"QuestionAsked": reflect.TypeFor[QuestionAsked](), "Question": reflect.TypeFor[Question](),
	"QuestionOption": reflect.TypeFor[QuestionOption](), "QuestionAnswered": reflect.TypeFor[QuestionAnswered](),
	"QuestionResponse": reflect.TypeFor[QuestionResponse](), "PromptConsumed": reflect.TypeFor[PromptConsumed](),
	"TurnCancellation": reflect.TypeFor[TurnCancellation](), "ContextUsage": reflect.TypeFor[ContextUsage](),
	"AgentModelChanged":      reflect.TypeFor[AgentModelChanged](),
	"BackgroundTasksChanged": reflect.TypeFor[BackgroundTasksChanged](), "BackgroundTask": reflect.TypeFor[BackgroundTask](),
}

// movedToMeta are proto fields the client reads into AgentMeta rather
// than the struct's own tags.
var movedToMeta = map[string]bool{"AgentStarted.parent_agent_id": true}

// jsonFields are a struct's own JSON field names, embedded meta excluded.
func jsonFields(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous || name == "-" {
			continue
		}
		out[name] = true
	}
	return out
}

// TestStructsCoverEveryProtoField walks every message a stored event can
// hold, recursively from FromHarness, and checks each against its client
// struct's JSON tags both ways: a proto field the client does not read,
// or a tag the proto does not have, fails here.
func TestStructsCoverEveryProtoField(t *testing.T) {
	seen := map[string]bool{}
	var walk func(md protoreflect.MessageDescriptor)
	walk = func(md protoreflect.MessageDescriptor) {
		name := string(md.Name())
		if seen[name] || md.ParentFile().Package() != "huddle.harness.v1" {
			return
		}
		seen[name] = true
		fields := md.Fields()
		for i := range fields.Len() {
			if m := fields.Get(i).Message(); m != nil {
				walk(m)
			}
		}
		if name == "FromHarness" || name == "AgentEvent" {
			return
		}
		if name == "DispatchRequested" || name == "DispatchCancel" || name == "DispatchDetach" || name == "ListAgentsRequested" || name == "ReadAgentRequested" || name == "StopAgentRequested" || name == "WorktreeReport" || name == "BranchReport" ||
			name == "McpListTools" || name == "McpCallTool" || name == "McpCancel" || name == "SkillFetch" || name == "SkillsLoaded" || name == "SkillSkipped" ||
			name == "LoginUrl" || name == "LoginResult" || name == "GoalOutcome" || name == "GoalProposal" {
			// Never a stored event (IMM-2653, IMM-2656): the server answers
			// or folds it into a notice and stores nothing (a BranchReport, IMM-2952, is kept as the session's branch, not as an event). The login kinds
			// (IMM-2961) come from a claude-login launch, which is no session. A GoalOutcome (IMM-3058) is recorded on the session's goal and noticed, never stored as an event. A GoalProposal (IMM-3060) is kept as the session's pending proposal and noticed.
			return
		}
		st, ok := protoStructs[name]
		if !ok {
			t.Errorf("no client struct for proto message %s", name)
			return
		}
		tags := jsonFields(st)
		for i := range fields.Len() {
			f := string(fields.Get(i).Name())
			if !tags[f] && !movedToMeta[name+"."+f] {
				t.Errorf("%s.%s has no field in client.%s", name, f, st.Name())
			}
			delete(tags, f)
		}
		for f := range tags {
			t.Errorf("client.%s has a %q field %s does not", st.Name(), f, name)
		}
	}
	walk((&harnessv1.FromHarness{}).ProtoReflect().Descriptor())
	for name := range protoStructs {
		if !seen[name] {
			t.Errorf("protoStructs names %s, which no stored event holds", name)
		}
	}
}

// turnStartedAs is p's TurnStarted under turn id turnID.
func turnStartedAs(t *testing.T, seq int64, p, turnID string) string {
	return storedAgent(t, seq, "turn_started", "main", func(e *harnessv1.AgentEvent) {
		e.Kind = &harnessv1.AgentEvent_TurnStarted{TurnStarted: &harnessv1.TurnStarted{TurnId: turnID, PromptId: p}}
	})
}

// TestResponseWatchFoldedAfterResume: before IMM-2209 turn ids were per
// harness process ('turn-' plus a counter), so a log from then reuses
// turn-1 after a resume. A prompt folded into the new turn-1 replays from
// the new one's TurnStarted, the latest with that id, not the session's
// first turn.
func TestResponseWatchFoldedAfterResume(t *testing.T) {
	s := &watchServer{events: []string{
		turnStartedAs(t, 1, "p1", "turn-1"), // the first harness
		message(t, 2, "main", "old"),
		foldedCompletion(t, 3, "p1", "turn-1", true),
		stored(t, 4, "hello", &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{HarnessId: "h2"}}}),
		turnStartedAs(t, 5, "p3", "turn-1"), // the resumed harness
		message(t, 6, "main", "new"),
		foldedCompletion(t, 7, "p3", "turn-1", true),
		foldedCompletion(t, 8, "p4", "turn-1", true),
	}}
	c := s.client(t)
	var seqs []int64
	if err := replyTo(c, "p4", false).Watch(boundedCtx(t), anyOnly(&seqs)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seqs, []int64{5, 6, 7, 8}) {
		t.Errorf("delivered %v, want the resumed harness's turn-1, 5 to 8", seqs)
	}
}

// TestResponseWatchFoldedAfterResumeUniqueIDs: since IMM-2209 the
// harness mints turn ids unique within the session, so each launch's turns
// have their own. A prompt folded into the resumed launch's turn replays
// from that turn's TurnStarted, and one folded into the first launch's turn
// (completed after the resume, as a late completion would be) from that one.
func TestResponseWatchFoldedAfterResumeUniqueIDs(t *testing.T) {
	const first, second = "0196f1b2-7c3a-7a10-9f00-000000000001", "0196f1b2-9d4e-7b20-8a00-000000000002"
	events := []string{
		turnStartedAs(t, 1, "p1", first), // the first harness
		message(t, 2, "main", "old"),
		foldedCompletion(t, 3, "p1", first, true),
		stored(t, 4, "hello", &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{HarnessId: "h2"}}}),
		turnStartedAs(t, 5, "p3", second), // the resumed harness
		message(t, 6, "main", "new"),
		foldedCompletion(t, 7, "p3", second, true),
		foldedCompletion(t, 8, "p4", second, true),
		foldedCompletion(t, 9, "p2", first, true),
	}
	for _, tc := range []struct {
		prompt string
		want   []int64
	}{
		{"p4", []int64{5, 6, 7, 8}},
		{"p2", []int64{1, 2, 3, 4, 5, 6, 7, 8, 9}},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			s := &watchServer{events: events}
			var seqs []int64
			if err := replyTo(s.client(t), tc.prompt, false).Watch(boundedCtx(t), anyOnly(&seqs)); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(seqs, tc.want) {
				t.Errorf("delivered %v, want %v", seqs, tc.want)
			}
		})
	}
}

// TestResponseWatchTwoFolded: two prompts folded into one turn each end
// their own Watch on their own TurnCompleted.
func TestResponseWatchTwoFolded(t *testing.T) {
	events := []string{
		turnStartedAs(t, 1, "p1", "turn-1"),
		message(t, 2, "main", "for all three"),
		foldedCompletion(t, 3, "p1", "turn-1", true),
		foldedCompletion(t, 4, "p2", "turn-1", true),
		foldedCompletion(t, 5, "p3", "turn-1", false),
		heartbeat(t, 6),
	}
	for _, tc := range []struct {
		prompt string
		want   []int64
		failed bool
	}{{"p2", []int64{1, 2, 3, 4}, false}, {"p3", []int64{1, 2, 3, 4, 5}, true}} {
		s := &watchServer{events: events}
		c := s.client(t)
		var seqs []int64
		var last string
		h := anyOnly(&seqs)
		h.TurnCompleted = func(e TurnCompleted) error { last = e.PromptID; return nil }
		err := replyTo(c, tc.prompt, false).Watch(boundedCtx(t), h)
		var tf *TurnFailedError
		if tc.failed != errors.As(err, &tf) || (!tc.failed && err != nil) {
			t.Errorf("%s: err = %v, want failed=%v", tc.prompt, err, tc.failed)
		}
		if !reflect.DeepEqual(seqs, tc.want) || last != tc.prompt {
			t.Errorf("%s: delivered %v ending on %s, want %v ending on its own", tc.prompt, seqs, last, tc.want)
		}
	}
}

// TestTurnCompletedStopFailures: a stored turn_completed's stop failures
// read as the client's constants (IMM-2209), so a caller can tell a turn a
// person stopped, or a restart cut off, from a real failure.
func TestTurnCompletedStopFailures(t *testing.T) {
	for enum, want := range map[string]string{
		"TURN_FAILURE_STOPPED":          FailureStopped,
		"TURN_FAILURE_INTERRUPTED":      FailureInterrupted,
		"TURN_FAILURE_TURN_INTERRUPTED": FailureTurnInterrupted,
		"TURN_FAILURE_UNSPECIFIED":      "",
	} {
		var e TurnCompleted
		if err := e.UnmarshalJSON([]byte(`{"turn_id":"t","prompt_id":"p","failure":"` + enum + `"}`)); err != nil {
			t.Fatal(err)
		}
		if e.Failure != want {
			t.Errorf("%s reads as %q, want %q", enum, e.Failure, want)
		}
	}
	if FailureStopped != "stopped" || FailureInterrupted != "interrupted" {
		t.Errorf("constants = %q, %q, want the API's values", FailureStopped, FailureInterrupted)
	}
}
