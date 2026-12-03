package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"google.golang.org/protobuf/types/known/structpb"
)

// counted is the type the typed tests ask for.
type counted struct {
	N int `json:"n"`
}

// TestSendStructuredSetsTheSchema: SendStructured sends T's schema, for a
// new session and an existing one, accepts a request that already asks
// for T's own schema (as WithOutputType builds), and refuses any other
// schema with ErrSchemaConflict before sending.
func TestSendStructuredSetsTheSchema(t *testing.T) {
	want, err := SchemaFor[counted]()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions":                           {status: 201, body: createdJSON()},
		"POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages": {status: 202, body: `{"message":{"n":2,"prompt_id":"p2"}}`},
	}}
	c := newTestClient(t, f)
	var indented bytes.Buffer
	if err := json.Indent(&indented, want, " ", "  "); err != nil {
		t.Fatal(err)
	}
	same, err := NewMessage().ForSession(testConv).WithMessage("again").WithOutputType(counted{}).Build()
	if err != nil {
		t.Fatal(err)
	}
	for name, req := range map[string]SendMessageRequest{
		"new session":             {Message: "count"},
		"existing session":        {SessionID: testConv, Message: "again"},
		"already T's schema":      same,
		"T's schema, reformatted": {Message: "count", OutputSchema: json.RawMessage(indented.Bytes())},
		"an empty schema text":    {Message: "count", OutputSchema: json.RawMessage(nil)},
	} {
		sent, err := SendStructured[counted](context.Background(), c, testProject, req)
		if err != nil || sent == nil || sent.SessionID != testConv {
			t.Fatalf("%s: %+v, %v", name, sent, err)
		}
		var body struct {
			OutputSchema json.RawMessage `json:"output_schema"`
		}
		if err := json.Unmarshal([]byte(f.last().body), &body); err != nil {
			t.Fatal(err)
		}
		if !sameJSON(body.OutputSchema, want) {
			t.Errorf("%s: sent schema %s, want %s", name, body.OutputSchema, want)
		}
	}

	calls := len(f.calls)
	other, err := NewMessage().WithMessage("x").WithOutputSchema(`{"type":"object"}`).Build()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SendStructured[counted](context.Background(), c, testProject, other); !errors.Is(err, ErrSchemaConflict) {
		t.Errorf("another schema: err = %v, want ErrSchemaConflict", err)
	}
	if _, err := SendStructured[string](context.Background(), c, testProject, SendMessageRequest{Message: "x"}); err == nil {
		t.Error("a T SchemaFor refuses: no error")
	}
	if len(f.calls) != calls {
		t.Errorf("%d requests made for refused sends, want none", len(f.calls)-calls)
	}
}

// TestSendStructuredNoPromptID: like SendMessage, an answer with no prompt
// id comes back with the response, so SessionID is kept.
func TestSendStructuredNoPromptID(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions": {status: 201, body: `{"session":` + sessionBody("running") + `}`},
	}}
	sent, err := SendStructured[counted](context.Background(), newTestClient(t, f), testProject, SendMessageRequest{Message: "count"})
	if !errors.Is(err, ErrNoPromptID) || sent == nil || sent.SessionID != testConv {
		t.Errorf("= %+v, %v; want the response and ErrNoPromptID", sent, err)
	}
}

// structuredReply is a StructuredResponse for prompt p2 of testConv on c,
// as SendStructured answers it.
func structuredReply(c *Client) *StructuredResponse[counted] {
	return &StructuredResponse[counted]{SendMessageResponse: replyTo(c, "p2", false)}
}

// TestStructuredWaitForReply: WaitForReply decodes the value into T and
// returns the message; a failed turn is the *TurnFailedError with the
// message; a value that does not decode is a *StructuredDecodeError
// keeping the raw JSON; a response with no client is ErrNoClient.
func TestStructuredWaitForReply(t *testing.T) {
	schema := `,"output_schema":{"type":"object"}`
	for name, tc := range map[string]struct {
		msg   string
		check func(t *testing.T, v counted, m *SessionMessage, err error)
	}{
		"a value": {waitMsg("2", completed+schema+`,"structured_output":{"n":7}`), func(t *testing.T, v counted, m *SessionMessage, err error) {
			if err != nil || v.N != 7 || m == nil || m.PromptID != "p2" {
				t.Errorf("= %+v, %+v, %v; want n 7 and the message", v, m, err)
			}
		}},
		"a failed turn": {waitMsg("2", `"completed_at":"2026-11-12T09:30:00Z","success":false,"error":"gave up","failure":"structured_output_retries"`+schema), func(t *testing.T, v counted, m *SessionMessage, err error) {
			var tf *TurnFailedError
			if !errors.As(err, &tf) || tf.Failure != FailureStructuredOutputRetries || tf.Reason != "gave up" || m == nil || v != (counted{}) {
				t.Errorf("= %+v, %+v, %v; want a *TurnFailedError and the message", v, m, err)
			}
		}},
		"a value of the wrong type": {waitMsg("2", completed+schema+`,"structured_output":{"n":"seven"}`), func(t *testing.T, v counted, m *SessionMessage, err error) {
			var de *StructuredDecodeError
			if !errors.As(err, &de) || string(de.Raw) != `{"n":"seven"}` || m == nil {
				t.Errorf("= %+v, %+v, %v; want a *StructuredDecodeError with the raw value", v, m, err)
			}
			var ute *json.UnmarshalTypeError
			if !errors.As(err, &ute) {
				t.Errorf("err %v does not unwrap to the decode error", err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := &waitServer{details: []string{waitDetail("idle", waitMsg("1", completed), tc.msg)}}
			v, m, err := structuredReply(s.client(t)).WaitForReply(boundedCtx(t))
			tc.check(t, v, m, err)
		})
	}
	if _, _, err := (&StructuredResponse[counted]{SendMessageResponse: &SendMessageResponse{PromptID: "p2"}}).WaitForReply(boundedCtx(t)); err != ErrNoClient {
		t.Errorf("no client: %v, want ErrNoClient", err)
	}
	if _, _, err := (*StructuredResponse[counted])(nil).WaitForReply(boundedCtx(t)); err != ErrNoClient {
		t.Errorf("nil: %v, want ErrNoClient", err)
	}
}

// structuredCompleted is p's TurnCompleted, successful with value as its
// structured output.
func structuredCompleted(t *testing.T, seq int64, p string, value map[string]any) string {
	v, err := structpb.NewValue(value)
	if err != nil {
		t.Fatal(err)
	}
	return storedAgent(t, seq, "turn_completed", "main", func(e *harnessv1.AgentEvent) {
		e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{
			TurnId: "turn-" + p, PromptId: p, Success: true, StructuredOutput: v}}
	})
}

// TestStructuredWatchReply: WatchReply calls reply once, with the value of
// this message's turn decoded, after the caller's own TurnCompleted, and
// not for another prompt's turn; a value that does not decode ends the
// watch with a *StructuredDecodeError; a failed turn is Watch's
// *TurnFailedError, with reply not called.
func TestStructuredWatchReply(t *testing.T) {
	events := func(value map[string]any, ok bool) []string {
		last := structuredCompleted(t, 6, "p2", value)
		if !ok {
			last = turnCompleted(t, 6, "p2", false)
		}
		return []string{
			agentStarted(t, 1, "main", ""),
			turnStarted(t, 2, "p1"),
			structuredCompleted(t, 3, "p1", map[string]any{"n": 1}),
			turnStarted(t, 4, "p2"),
			message(t, 5, "main", "seven"),
			last,
		}
	}

	s := &watchServer{events: events(map[string]any{"n": 7}, true)}
	var order []string
	var got []counted
	h := Handlers{TurnCompleted: func(e TurnCompleted) error { order = append(order, "handler "+e.PromptID); return nil }}
	err := structuredReply(s.client(t)).WatchReply(boundedCtx(t), h, func(v counted, e TurnCompleted) error {
		order = append(order, "reply "+e.PromptID)
		got = append(got, v)
		return nil
	})
	if err != nil || !reflect.DeepEqual(got, []counted{{N: 7}}) || !reflect.DeepEqual(order, []string{"handler p2", "reply p2"}) {
		t.Errorf("= %v, values %v, order %v; want one reply of n 7 after the handler", err, got, order)
	}

	s = &watchServer{events: events(map[string]any{"n": "seven"}, true)}
	called := false
	err = structuredReply(s.client(t)).WatchReply(boundedCtx(t), Handlers{}, func(counted, TurnCompleted) error { called = true; return nil })
	var de *StructuredDecodeError
	if !errors.As(err, &de) || string(de.Raw) != `{"n":"seven"}` || called {
		t.Errorf("wrong type: %v (called %v), want a *StructuredDecodeError and no reply", err, called)
	}

	s = &watchServer{events: events(nil, false)}
	called = false
	err = structuredReply(s.client(t)).WatchReply(boundedCtx(t), Handlers{}, func(counted, TurnCompleted) error { called = true; return nil })
	var tf *TurnFailedError
	if !errors.As(err, &tf) || called {
		t.Errorf("failed turn: %v (called %v), want a *TurnFailedError and no reply", err, called)
	}

	s = &watchServer{events: events(map[string]any{"n": 7}, true)}
	if err := structuredReply(s.client(t)).WatchReply(boundedCtx(t), Handlers{}, func(counted, TurnCompleted) error { return StopWatch }); err != nil {
		t.Errorf("StopWatch from reply: %v, want nil", err)
	}
}

// structuredCompletedAs is structuredCompleted with the turn id given, as
// for a prompt folded into another prompt's turn.
func structuredCompletedAs(t *testing.T, seq int64, p, turnID string, value map[string]any) string {
	v, err := structpb.NewValue(value)
	if err != nil {
		t.Fatal(err)
	}
	return storedAgent(t, seq, "turn_completed", "main", func(e *harnessv1.AgentEvent) {
		e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{
			TurnId: turnID, PromptId: p, Success: true, StructuredOutput: v}}
	})
}

// TestStructuredWatchReplyFolded: p2 folded into p1's turn, so Watch
// rewinds to that turn's start and delivers p1's TurnCompleted too. The
// caller's handler sees both; reply fires only for p2's.
func TestStructuredWatchReplyFolded(t *testing.T) {
	s := &watchServer{events: []string{
		agentStarted(t, 1, "main", ""),
		turnStarted(t, 2, "p1"),
		message(t, 3, "main", "one"),
		structuredCompletedAs(t, 4, "p1", "turn-p1", map[string]any{"n": 1}),
		structuredCompletedAs(t, 5, "p2", "turn-p1", map[string]any{"n": 7}),
	}}
	var order []string
	var got []counted
	h := Handlers{TurnCompleted: func(e TurnCompleted) error { order = append(order, "handler "+e.PromptID); return nil }}
	err := structuredReply(s.client(t)).WatchReply(boundedCtx(t), h, func(v counted, e TurnCompleted) error {
		order = append(order, "reply "+e.PromptID)
		got = append(got, v)
		return nil
	})
	if err != nil || !reflect.DeepEqual(got, []counted{{N: 7}}) || !reflect.DeepEqual(order, []string{"handler p1", "handler p2", "reply p2"}) {
		t.Errorf("= %v, values %v, order %v; want p1's turn to the handler only and one reply of n 7", err, got, order)
	}
}

// TestStructuredWatchReplyStopWatch: the caller's TurnCompleted returning
// StopWatch from this message's turn still gets reply called, and the
// watch ends with nil; from a failed turn it is nil with no reply; any
// other error from it is returned with no reply.
func TestStructuredWatchReplyStopWatch(t *testing.T) {
	s := &watchServer{events: []string{
		agentStarted(t, 1, "main", ""),
		turnStarted(t, 2, "p2"),
		structuredCompleted(t, 3, "p2", map[string]any{"n": 7}),
	}}
	var got []counted
	h := Handlers{TurnCompleted: func(TurnCompleted) error { return StopWatch }}
	err := structuredReply(s.client(t)).WatchReply(boundedCtx(t), h, func(v counted, _ TurnCompleted) error {
		got = append(got, v)
		return nil
	})
	if err != nil || !reflect.DeepEqual(got, []counted{{N: 7}}) {
		t.Errorf("= %v, values %v; want nil and one reply of n 7", err, got)
	}
	// From a failed turn, StopWatch means nil, as with Watch, and no reply.
	failed := &watchServer{events: []string{s.events[0], s.events[1], turnCompleted(t, 3, "p2", false)}}
	called := false
	err = structuredReply(failed.client(t)).WatchReply(boundedCtx(t), h, func(counted, TurnCompleted) error { called = true; return nil })
	if err != nil || called {
		t.Errorf("StopWatch from a failed turn: %v (called %v), want nil and no reply", err, called)
	}
	boom := errors.New("boom")
	h = Handlers{TurnCompleted: func(TurnCompleted) error { return boom }}
	called = false
	s = &watchServer{events: s.events}
	err = structuredReply(s.client(t)).WatchReply(boundedCtx(t), h, func(counted, TurnCompleted) error { called = true; return nil })
	if !errors.Is(err, boom) || called {
		t.Errorf("handler error: %v (called %v), want it returned and no reply", err, called)
	}
}

// TestStructuredWatchReplyFromMessage: when the session says the turn
// completed but its TurnCompleted never arrives, Watch answers from the
// stored message after the grace; WatchReply then calls reply with the
// message's value and a TurnCompleted built from the message, and never
// the caller's TurnCompleted. A failed turn there is a *TurnFailedError
// with no reply, and a value of the wrong type a *StructuredDecodeError.
func TestStructuredWatchReplyFromMessage(t *testing.T) {
	events := []string{agentStarted(t, 1, "main", ""), turnStarted(t, 2, "p2"), message(t, 3, "main", "seven")}
	schema := `,"output_schema":{"type":"object"},"turn_id":"turn-p2"`
	server := func(done string) *watchServer {
		return &watchServer{statuses: []string{"idle"}, events: events,
			messages: []string{waitMsg("1", completed) + "," + waitMsg("2", done+schema)}}
	}

	s := server(completed + `,"structured_output":{"n":7}`)
	var got []counted
	var turns []TurnCompleted
	handled := false
	h := Handlers{TurnCompleted: func(TurnCompleted) error { handled = true; return nil }}
	err := structuredReply(s.client(t)).WatchReply(boundedCtx(t), h, func(v counted, e TurnCompleted) error {
		got, turns = append(got, v), append(turns, e)
		return nil
	})
	want := TurnCompleted{TurnID: "turn-p2", PromptID: "p2", Success: true, StructuredOutput: json.RawMessage(`{"n":7}`)}
	if err != nil || !reflect.DeepEqual(got, []counted{{N: 7}}) || len(turns) != 1 || handled {
		t.Fatalf("= %v, values %v, turns %d, handler called %v; want one reply of n 7 and no handler", err, got, len(turns), handled)
	}
	if !reflect.DeepEqual(turns[0], want) {
		t.Errorf("turn = %+v, want %+v", turns[0], want)
	}

	s = server(completed + `,"structured_output":{"n":7}`)
	if err := structuredReply(s.client(t)).WatchReply(boundedCtx(t), Handlers{}, func(counted, TurnCompleted) error { return StopWatch }); err != nil {
		t.Errorf("StopWatch from reply: %v, want nil", err)
	}
	// A reply of JSON null, which SessionMessage reads as nil: the built
	// TurnCompleted carries "null", as the event would, so it decodes.
	s = server(completed + `,"structured_output":null`)
	var nullErr error
	var nullRaw json.RawMessage
	err = structuredReply(s.client(t)).WatchReply(boundedCtx(t), Handlers{}, func(v counted, e TurnCompleted) error {
		nullRaw = e.StructuredOutput
		_, nullErr = DecodeTurnStructured[counted](e)
		return nil
	})
	if err != nil || string(nullRaw) != "null" || nullErr != nil {
		t.Errorf("null reply: %v, turn's value %q, its decode %v; want nil, \"null\" and no error", err, string(nullRaw), nullErr)
	}

	s = server(completed + `,"structured_output":{"n":7}`)
	if err := structuredReply(s.client(t)).WatchReply(boundedCtx(t), Handlers{}, nil); err != nil {
		t.Errorf("nil reply: %v, want nil", err)
	}
	boom := errors.New("boom")
	s = server(completed + `,"structured_output":{"n":7}`)
	if err := structuredReply(s.client(t)).WatchReply(boundedCtx(t), Handlers{}, func(counted, TurnCompleted) error { return boom }); !errors.Is(err, boom) {
		t.Errorf("reply's error: %v, want it returned", err)
	}

	s = server(completed + `,"structured_output":{"n":"seven"}`)
	called := false
	err = structuredReply(s.client(t)).WatchReply(boundedCtx(t), Handlers{}, func(counted, TurnCompleted) error { called = true; return nil })
	var de *StructuredDecodeError
	if !errors.As(err, &de) || string(de.Raw) != `{"n":"seven"}` || called {
		t.Errorf("wrong type: %v (called %v), want a *StructuredDecodeError and no reply", err, called)
	}

	s = server(`"completed_at":"2026-11-12T09:30:00Z","success":false,"error":"gave up","failure":"structured_output_retries"`)
	called = false
	err = structuredReply(s.client(t)).WatchReply(boundedCtx(t), Handlers{}, func(counted, TurnCompleted) error { called = true; return nil })
	var tf *TurnFailedError
	if !errors.As(err, &tf) || tf.Reason != "gave up" || called {
		t.Errorf("failed turn: %v (called %v), want a *TurnFailedError and no reply", err, called)
	}
}

// TestStructuredWatchReplyErrors: no client, or no prompt id, is refused
// before any request.
func TestStructuredWatchReplyErrors(t *testing.T) {
	if err := (&StructuredResponse[counted]{SendMessageResponse: &SendMessageResponse{PromptID: "p2"}}).WatchReply(boundedCtx(t), Handlers{}, nil); err != ErrNoClient {
		t.Errorf("no client: %v, want ErrNoClient", err)
	}
	if err := (*StructuredResponse[counted])(nil).WatchReply(boundedCtx(t), Handlers{}, nil); err != ErrNoClient {
		t.Errorf("nil: %v, want ErrNoClient", err)
	}
	s := &watchServer{}
	r := structuredReply(s.client(t))
	r.PromptID = ""
	if err := r.WatchReply(boundedCtx(t), Handlers{}, nil); err != ErrNoPromptID {
		t.Errorf("no prompt id: %v, want ErrNoPromptID", err)
	}
	if ev, ss := s.counts(); ev+ss != 0 {
		t.Errorf("%d requests, want none", ev+ss)
	}
}
