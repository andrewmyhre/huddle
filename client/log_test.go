package client

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// logRecord is one captured log call: its level, message and attributes.
type logRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

// captureHandler records every log call at or above min (every level when
// min is nil).
type captureHandler struct {
	mu   *sync.Mutex
	recs *[]logRecord
	min  *slog.Level
}

func (h captureHandler) Enabled(_ context.Context, l slog.Level) bool {
	return h.min == nil || l >= *h.min
}

func (h captureHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]any{}
	r.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.Any(); return true })
	h.mu.Lock()
	defer h.mu.Unlock()
	*h.recs = append(*h.recs, logRecord{level: r.Level, msg: r.Message, attrs: attrs})
	return nil
}

func (h captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h captureHandler) WithGroup(string) slog.Handler      { return h }

// capture is a logger recording into the records records returns, at
// every level, or at min and above when given.
func capture(min ...slog.Level) (*slog.Logger, func() []logRecord) {
	var mu sync.Mutex
	var recs []logRecord
	h := captureHandler{mu: &mu, recs: &recs}
	if len(min) > 0 {
		h.min = &min[0]
	}
	l := slog.New(h)
	return l, func() []logRecord {
		mu.Lock()
		defer mu.Unlock()
		return append([]logRecord(nil), recs...)
	}
}

// eventRecords are the records of logged events, by seq.
func eventRecords(t *testing.T, recs []logRecord) map[int64]logRecord {
	t.Helper()
	out := map[int64]logRecord{}
	for _, r := range recs {
		if r.msg != "huddle event" {
			continue
		}
		seq := r.attrs["seq"].(int64)
		if _, dup := out[seq]; dup {
			t.Errorf("seq %d logged twice", seq)
		}
		out[seq] = r
	}
	return out
}

// TestLogEventLevels: Watch logs every event it delivers once, at its
// kind's level, with the session, seq, kind, agent and the kind's fields,
// whether or not a handler is set; and never a tool's input, a thought's
// text or a question's text.
func TestLogEventLevels(t *testing.T) {
	l, records := capture()
	ag := func(seq int64, kind string, set func(*harnessv1.AgentEvent)) string {
		return storedAgent(t, seq, kind, "main", set)
	}
	s := &watchServer{statuses: []string{"stopped"}, opts: []Option{WithLogger(l)}, events: []string{
		stored(t, 1, "hello", &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{HarnessKind: "claude-agent-sdk"}}}),
		heartbeat(t, 2),
		agentStarted(t, 3, "main", ""),
		ag(4, "state_changed", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_StateChanged{StateChanged: &harnessv1.StateChanged{State: harnessv1.AgentState_WORKING}}
		}),
		turnStarted(t, 5, "p1"),
		ag(6, "tool_started", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_ToolStarted{ToolStarted: &harnessv1.ToolStarted{ToolCallId: "tc1", Name: "Bash", InputSummary: "rm -rf secret-input"}}
		}),
		ag(7, "tool_finished", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_ToolFinished{ToolFinished: &harnessv1.ToolFinished{ToolCallId: "tc1", Status: harnessv1.ToolStatus_DENIED, Error: "denied"}}
		}),
		message(t, 8, "main", "the answer"),
		ag(9, "thought", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_Thought{Thought: &harnessv1.Thought{Text: "private reasoning"}}
		}),
		ag(10, "provider_error", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_ProviderError{ProviderError: &harnessv1.ProviderError{StatusCode: 429, Kind: "rate_limit", Message: "slow down", Retrying: true, Attempt: 2}}
		}),
		ag(11, "permission_requested", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: &harnessv1.PermissionRequested{RequestId: "r1", ToolName: "Write", InputJson: `{"secret":"input-json"}`}}
		}),
		ag(12, "question_asked", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: &harnessv1.QuestionAsked{RequestId: "q1",
				Questions: []*harnessv1.Question{{Question: "private question?"}}}}
		}),
		turnCompleted(t, 13, "p1", true),
		turnCompleted(t, 14, "p2", false),
		ag(15, "agent_finished", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_AgentFinished{AgentFinished: &harnessv1.AgentFinished{State: harnessv1.AgentState_FAILED, Error: "crashed"}}
		}),
		ag(16, "usage", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_Usage{Usage: &harnessv1.Usage{InputTokens: 5}}
		}),
		`{"seq":17,"received_at":"2026-11-12T09:30:17Z","kind":"from_the_future","event":{"agent_event":{"agent_id":"main","seq":"17","from_the_future":{"x":1}}}}`,
		ag(18, "agent_finished", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_AgentFinished{AgentFinished: &harnessv1.AgentFinished{State: harnessv1.AgentState_STOPPED}}
		}),
	}}
	c := s.client(t)
	var messages []string
	if err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{Message: func(m Message) error {
		messages = append(messages, m.Text)
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(messages, []string{"the answer"}) {
		t.Errorf("handler got %v: logging changed delivery", messages)
	}
	D, I, W, E := slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError
	want := map[int64]struct {
		level  slog.Level
		kind   string
		fields map[string]any
	}{
		1:  {I, "hello", nil},
		2:  {D, "heartbeat", nil},
		3:  {I, "agent_started", nil},
		4:  {D, "state_changed", map[string]any{"state": "WORKING"}},
		5:  {I, "turn_started", map[string]any{"prompt_id": "p1", "turn_id": "turn-p1"}},
		6:  {I, "tool_started", map[string]any{"tool": "Bash", "tool_call_id": "tc1"}},
		7:  {I, "tool_finished", map[string]any{"status": "DENIED", "failed": true, "tool": "Bash", "tool_call_id": "tc1"}},
		8:  {I, "message", map[string]any{"text": "the answer"}},
		9:  {D, "thought", nil},
		10: {W, "provider_error", map[string]any{"provider_error_kind": "rate_limit", "status_code": int64(429), "retrying": true, "attempt": int64(2)}},
		11: {W, "permission_requested", map[string]any{"tool": "Write", "request_id": "r1"}},
		12: {W, "question_asked", map[string]any{"request_id": "q1"}},
		13: {I, "turn_completed", map[string]any{"prompt_id": "p1", "turn_id": "turn-p1", "success": true}},
		14: {E, "turn_completed", map[string]any{"prompt_id": "p2", "turn_id": "turn-p2", "success": false, "error": "the model gave up", "failure": FailureStructuredOutputRetries}},
		15: {E, "agent_finished", map[string]any{"state": "FAILED", "error": "crashed"}},
		16: {D, "usage", nil},
		17: {D, "from_the_future", nil},
		18: {I, "agent_finished", map[string]any{"state": "STOPPED"}},
	}
	got := eventRecords(t, records())
	if len(got) != len(want) {
		t.Errorf("%d events logged, want %d", len(got), len(want))
	}
	for seq, w := range want {
		r, ok := got[seq]
		if !ok {
			t.Errorf("seq %d (%s) not logged", seq, w.kind)
			continue
		}
		if r.level != w.level {
			t.Errorf("seq %d (%s) at %v, want %v", seq, w.kind, r.level, w.level)
		}
		base := map[string]any{"session_id": testConv, "seq": seq, "kind": w.kind}
		if seq != 1 && seq != 2 {
			base["agent_id"] = "main"
		}
		for k, v := range w.fields {
			base[k] = v
		}
		if !reflect.DeepEqual(r.attrs, base) {
			t.Errorf("seq %d (%s) attrs\n got %v\nwant %v", seq, w.kind, r.attrs, base)
		}
	}
	for _, r := range records() {
		for k, v := range r.attrs {
			if s, ok := v.(string); ok && (strings.Contains(s, "secret") || strings.Contains(s, "private")) {
				t.Errorf("%s logged %s = %q", r.msg, k, s)
			}
		}
	}
}

// TestLogMessageText: a message's text is logged whole up to 500
// characters (runes, not bytes) and cut to 500 plus ... beyond.
func TestLogMessageText(t *testing.T) {
	l, records := capture()
	exact := strings.Repeat("é", 500)
	long := strings.Repeat("é", 499) + "xyz"
	s := &watchServer{statuses: []string{"stopped"}, opts: []Option{WithLogger(l)}, events: []string{
		message(t, 1, "main", exact),
		message(t, 2, "main", long),
	}}
	if err := s.client(t).Watch(boundedCtx(t), testProject, testConv, Handlers{}); err != nil {
		t.Fatal(err)
	}
	got := eventRecords(t, records())
	if text := got[1].attrs["text"]; text != exact {
		t.Errorf("500 characters logged as %d bytes, want whole", len(text.(string)))
	}
	if text := got[2].attrs["text"]; text != strings.Repeat("é", 499)+"x..." {
		t.Errorf("502 characters logged as %q, want 500 and ...", text)
	}
}

// TestLogResumeNoDuplicates: an overlapping server's re-sent events, and
// a second Watch resumed with AfterSeq, log each event once; events read
// but not delivered (before AfterSeq) are not logged.
func TestLogResumeNoDuplicates(t *testing.T) {
	l, records := capture()
	s := &watchServer{statuses: []string{"stopped"}, overlap: true, pageSize: 2, opts: []Option{WithLogger(l)},
		events: []string{heartbeat(t, 1), heartbeat(t, 2), heartbeat(t, 3)}}
	c := s.client(t)
	if err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.events = append(s.events, heartbeat(t, 4), heartbeat(t, 5))
	s.mu.Unlock()
	if err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{}, AfterSeq(3)); err != nil {
		t.Fatal(err)
	}
	got := eventRecords(t, records())
	var seqs []int64
	for seq := range int64(6) {
		if _, ok := got[seq]; ok {
			seqs = append(seqs, seq)
		}
	}
	if !reflect.DeepEqual(seqs, []int64{1, 2, 3, 4, 5}) {
		t.Errorf("logged seqs %v, want 1 to 5 once each", seqs)
	}
}

// TestLogFoldedPromptOnce: a response's Watch on a prompt folded into a
// turn already running reads that turn again from its start; each event
// is still logged once, and events before the turn are not logged.
func TestLogFoldedPromptOnce(t *testing.T) {
	l, records := capture()
	folded := storedAgent(t, 4, "turn_completed", "main", func(e *harnessv1.AgentEvent) {
		e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{TurnId: "turn-p1", PromptId: "p2", Success: true}}
	})
	s := &watchServer{opts: []Option{WithLogger(l)}, events: []string{
		heartbeat(t, 1),
		turnStarted(t, 2, "p1"),
		message(t, 3, "main", "working"),
		folded,
		turnCompleted(t, 5, "p1", true),
	}}
	c := s.client(t)
	r := &SendMessageResponse{SessionID: testConv, PromptID: "p2", client: c, projectID: testProject}
	var delivered []int64
	if err := r.Watch(boundedCtx(t), Handlers{Any: func(e Event) error { delivered = append(delivered, e.Seq); return nil }}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(delivered, []int64{2, 3, 4}) {
		t.Fatalf("delivered %v, want the folded turn 2, 3, 4", delivered)
	}
	got := eventRecords(t, records())
	var seqs []int64
	for seq := range int64(6) {
		if _, ok := got[seq]; ok {
			seqs = append(seqs, seq)
		}
	}
	if !reflect.DeepEqual(seqs, []int64{2, 3, 4}) {
		t.Errorf("logged seqs %v, want 2, 3, 4 once each", seqs)
	}
}

// TestLogNothingWithoutLogger: with no WithLogger nothing is logged, not
// even to slog's default logger, and with WithLogger(nil) neither.
func TestLogNothingWithoutLogger(t *testing.T) {
	l, records := capture()
	old := slog.Default()
	slog.SetDefault(l)
	t.Cleanup(func() { slog.SetDefault(old) })
	for _, opts := range [][]Option{nil, {WithLogger(nil)}} {
		s := &watchServer{statuses: []string{"stopped"}, lost: []bool{true}, opts: opts, events: []string{
			message(t, 1, "main", "hi"), turnCompleted(t, 2, "p1", false),
		}}
		c := s.client(t)
		if err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.GetSession(boundedCtx(t), testProject, "missing"); err == nil {
			t.Fatal("GetSession of a missing session succeeded")
		}
	}
	if recs := records(); len(recs) != 0 {
		t.Errorf("%d records logged without a logger: %+v", len(recs), recs)
	}
}

// TestLogRequestErrors: a request answered with an error is logged at
// Error with its method, path and status; one ended by its ctx is not; no
// credential is logged.
func TestLogRequestErrors(t *testing.T) {
	l, records := capture()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { errorAnswer(w, http.StatusNotFound) }))
	t.Cleanup(srv.Close)
	c := New(srv.URL, nil, WithLogger(l), WithToken("hgo_tokenvalue"), WithHeader("CF-Access-Client-Secret", "headervalue"))
	if _, err := c.GetSession(boundedCtx(t), testProject, testConv); err == nil {
		t.Fatal("GetSession succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.GetSession(ctx, testProject, testConv); err == nil {
		t.Fatal("GetSession with an ended ctx succeeded")
	}
	recs := records()
	if len(recs) != 1 {
		t.Fatalf("%d records, want 1 (the ended ctx's not logged): %+v", len(recs), recs)
	}
	r := recs[0]
	want := map[string]any{"method": "GET", "path": "/api/v1/projects/" + testProject + "/sessions/" + testConv, "status": int64(404), "error": "down"}
	if r.level != slog.LevelError || r.msg != "huddle request failed" || !reflect.DeepEqual(r.attrs, want) {
		t.Errorf("record = %+v, want Error %v", r, want)
	}
	for k, v := range r.attrs {
		if s, ok := v.(string); ok && (strings.Contains(s, "tokenvalue") || strings.Contains(s, "headervalue")) {
			t.Errorf("logged a credential in %s: %q", k, s)
		}
	}
}

// TestLogLostHarness: Watch logs a lost harness at Error once each time
// the view becomes lost: lost, lost, back, lost is two records.
func TestLogLostHarness(t *testing.T) {
	l, records := capture()
	s := &watchServer{statuses: []string{"running", "running", "running", "running", "stopped"},
		lost: []bool{true, true, false, true, true}, opts: []Option{WithLogger(l)}}
	if err := s.client(t).Watch(boundedCtx(t), testProject, testConv, Handlers{}); err != nil {
		t.Fatal(err)
	}
	var lost []logRecord
	for _, r := range records() {
		if r.msg == "huddle harness lost" {
			lost = append(lost, r)
		}
	}
	if len(lost) != 2 {
		t.Fatalf("%d lost records, want 2: %+v", len(lost), lost)
	}
	want := map[string]any{"session_id": testConv, "status": "running"}
	if lost[0].level != slog.LevelError || !reflect.DeepEqual(lost[0].attrs, want) {
		t.Errorf("lost record = %+v, want Error %v", lost[0], want)
	}
}

// TestWaitForReplyLogs: with a logger, WaitForReply logs the events of the
// message's turn once each and answers as it does without one; without a
// logger it reads no events at all.
func TestWaitForReplyLogs(t *testing.T) {
	events := []string{
		heartbeat(t, 1),
		turnStarted(t, 2, "p1"),
		message(t, 3, "main", "the answer"),
		turnCompleted(t, 4, "p1", true),
	}
	msgs := []string{waitMsg("1", completed+`,"reply":"the answer"`)}
	l, records := capture()
	logged := &watchServer{statuses: []string{"idle"}, messages: msgs, events: events, opts: []Option{WithLogger(l)}}
	plain := &watchServer{statuses: []string{"idle"}, messages: msgs, events: events}
	a, aErr := logged.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	b, bErr := plain.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	if aErr != nil || bErr != nil || !reflect.DeepEqual(a, b) || a.Reply != "the answer" {
		t.Errorf("with a logger %+v, %v; without %+v, %v", a, aErr, b, bErr)
	}
	got := eventRecords(t, records())
	var seqs []int64
	for seq := range int64(5) {
		if _, ok := got[seq]; ok {
			seqs = append(seqs, seq)
		}
	}
	if !reflect.DeepEqual(seqs, []int64{2, 3, 4}) {
		t.Errorf("logged seqs %v, want the turn's 2, 3, 4", seqs)
	}
	if n, _ := plain.counts(); n != 0 {
		t.Errorf("without a logger WaitForReply read events %d times, want 0", n)
	}
}

// TestWaitForReplyLogsLostOnce: a harness lost while WaitForReply follows
// the turn, and still lost at its first poll for the answer, is logged
// once.
func TestWaitForReplyLogsLostOnce(t *testing.T) {
	l, records := capture()
	s := &watchServer{statuses: []string{"running", "idle"}, lost: []bool{true},
		messages: []string{waitMsg("1", ""), waitMsg("1", completed)},
		events:   []string{turnStarted(t, 1, "p1")}, opts: []Option{WithLogger(l)}}
	if _, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range records() {
		if r.msg == "huddle harness lost" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d lost records, want 1", n)
	}
}

// TestWaitForReplyLogsFailedTurn: a failed turn is logged at Error, and
// WaitForReply still answers its *TurnFailedError from the message.
func TestWaitForReplyLogsFailedTurn(t *testing.T) {
	l, records := capture()
	failed := `"completed_at":"` + testTime.Format("2006-01-02T15:04:05Z07:00") + `","success":false,"error":"the model gave up","failure":"structured_output_retries"`
	s := &watchServer{statuses: []string{"idle"}, messages: []string{waitMsg("1", failed)},
		events: []string{turnStarted(t, 1, "p1"), turnCompleted(t, 2, "p1", false)}, opts: []Option{WithLogger(l)}}
	m, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	var tf *TurnFailedError
	if m == nil || !errors.As(err, &tf) || tf.Failure != FailureStructuredOutputRetries {
		t.Fatalf("WaitForReply = %+v, %v", m, err)
	}
	if r := eventRecords(t, records())[2]; r.level != slog.LevelError || r.attrs["kind"] != "turn_completed" {
		t.Errorf("failed turn logged as %+v, want Error", r)
	}
}

// long is a 600-character text, and cut the 500 characters plus ... it is
// logged as.
var (
	long = strings.Repeat("x", 600)
	cut  = strings.Repeat("x", 500) + "..."
)

// recordsNamed are the records with message msg.
func recordsNamed(recs []logRecord, msg string) []logRecord {
	var out []logRecord
	for _, r := range recs {
		if r.msg == msg {
			out = append(out, r)
		}
	}
	return out
}

// TestLogCutsErrors: a turn's error, a tool's error (in its Debug record)
// and a request's error are each cut to 500 characters.
func TestLogCutsErrors(t *testing.T) {
	l, records := capture()
	s := &watchServer{statuses: []string{"stopped"}, opts: []Option{WithLogger(l)}, events: []string{
		storedAgent(t, 1, "turn_completed", "main", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{TurnId: "t1", PromptId: "p1", Error: long}}
		}),
		storedAgent(t, 2, "tool_finished", "main", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_ToolFinished{ToolFinished: &harnessv1.ToolFinished{ToolCallId: "tc1", Status: harnessv1.ToolStatus_ERRORED, Error: long}}
		}),
	}}
	if err := s.client(t).Watch(boundedCtx(t), testProject, testConv, Handlers{}); err != nil {
		t.Fatal(err)
	}
	if got := eventRecords(t, records())[1].attrs["error"]; got != cut {
		t.Errorf("turn error logged as %d characters, want 500 and ...", len(got.(string)))
	}
	tool := recordsNamed(records(), "huddle tool error")
	if len(tool) != 1 || tool[0].attrs["error"] != cut || tool[0].level != slog.LevelDebug {
		t.Errorf("tool error records = %+v, want one with the error cut", tool)
	}

	l, records = capture()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":400,"detail":"` + long + `"}`))
	}))
	t.Cleanup(srv.Close)
	if _, err := New(srv.URL, nil, WithLogger(l)).GetSession(boundedCtx(t), testProject, testConv); err == nil {
		t.Fatal("GetSession succeeded")
	}
	if req := recordsNamed(records(), "huddle request failed"); len(req) != 1 || req[0].attrs["error"] != cut {
		t.Errorf("request error records = %+v, want one with the error cut", req)
	}
}

// TestLogToolErrorAtDebugOnly: a failed tool is logged at Info with its
// name and failed true, and never its error text; the text is a Debug
// record of its own, so a logger at Info never sees it.
func TestLogToolErrorAtDebugOnly(t *testing.T) {
	l, records := capture(slog.LevelInfo)
	s := &watchServer{statuses: []string{"stopped"}, opts: []Option{WithLogger(l)}, events: []string{
		storedAgent(t, 1, "tool_started", "main", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_ToolStarted{ToolStarted: &harnessv1.ToolStarted{ToolCallId: "tc1", Name: "Bash"}}
		}),
		storedAgent(t, 2, "tool_finished", "main", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_ToolFinished{ToolFinished: &harnessv1.ToolFinished{ToolCallId: "tc1", Status: harnessv1.ToolStatus_ERRORED, Error: "token=hunter2"}}
		}),
		storedAgent(t, 3, "tool_finished", "main", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_ToolFinished{ToolFinished: &harnessv1.ToolFinished{ToolCallId: "tc2", Status: harnessv1.ToolStatus_SUCCEEDED}}
		}),
		storedAgent(t, 4, "tool_finished", "main", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_ToolFinished{ToolFinished: &harnessv1.ToolFinished{ToolCallId: "tc3", Status: harnessv1.ToolStatus_ERRORED}}
		}),
	}}
	if err := s.client(t).Watch(boundedCtx(t), testProject, testConv, Handlers{}); err != nil {
		t.Fatal(err)
	}
	got := eventRecords(t, records())
	if r := got[2]; r.level != slog.LevelInfo || r.attrs["tool"] != "Bash" || r.attrs["failed"] != true || r.attrs["error"] != nil {
		t.Errorf("failed tool = %+v, want Info, tool Bash, failed true, no error", r)
	}
	if r := got[3]; r.attrs["failed"] != false {
		t.Errorf("succeeded tool = %+v, want failed false", r)
	}
	if r := got[4]; r.attrs["failed"] != true {
		t.Errorf("errored tool with no error text = %+v, want failed true", r)
	}
	for _, r := range records() {
		for k, v := range r.attrs {
			if s, ok := v.(string); ok && strings.Contains(s, "hunter2") {
				t.Errorf("%s logged %s = %q at Info", r.msg, k, s)
			}
		}
	}
	if n := len(recordsNamed(records(), "huddle tool error")); n != 0 {
		t.Errorf("%d tool error records at Info, want 0", n)
	}
}

// TestLogTransportErrorNoQuery: a transport error's text names the path,
// not the URL with its query, both when it is logged at once and once a
// poll's retries are spent.
func TestLogTransportErrorNoQuery(t *testing.T) {
	shortenWatch(t)
	replyRetryBudget = 20 * time.Millisecond
	l, records := capture()
	c := New("http://127.0.0.1:1", nil, WithLogger(l))
	if _, err := c.ListActivity(boundedCtx(t), ActivityFilter{Model: "secret-model-filter"}); err == nil {
		t.Fatal("ListActivity succeeded")
	}
	if err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{}); err == nil {
		t.Fatal("Watch succeeded")
	}
	req := recordsNamed(records(), "huddle request failed")
	spent := recordsNamed(records(), "huddle request failed, retries spent")
	if len(req) != 1 || len(spent) != 1 {
		t.Fatalf("%d request records and %d retries-spent records, want 1 and 1", len(req), len(spent))
	}
	if e := req[0].attrs["error"].(string); !strings.Contains(e, "/api/v1/activity:") {
		t.Errorf("request error %q does not name the path", e)
	}
	if e := spent[0].attrs["error"].(string); !strings.Contains(e, "/sessions/"+testConv+"/events:") {
		t.Errorf("retries-spent error %q does not name the path", e)
	}
	for _, r := range records() {
		if e, ok := r.attrs["error"].(string); ok && (strings.Contains(e, "?") || strings.Contains(e, "secret-model-filter") || strings.Contains(e, "after_seq")) {
			t.Errorf("%s logged the query: %q", r.msg, e)
		}
	}
}

// TestWaitForReplyOutageSharesDeadline: through an outage, WaitForReply
// with a logger fails when it does without one: its poll shares the turn's
// following's retry deadline, so it gives up on its first failure rather
// than spend the budget again. Each retried failure is Debug, and the
// outage is one Error.
func TestWaitForReplyOutageSharesDeadline(t *testing.T) {
	down := make([]int, 10000)
	for i := range down {
		down[i] = http.StatusServiceUnavailable
	}
	l, records := capture()
	logged := &watchServer{eventErrs: down, sessionErrs: down, opts: []Option{WithLogger(l)}}
	plain := &watchServer{eventErrs: down, sessionErrs: down}
	lc, pc := logged.client(t), plain.client(t)
	replyRetryBudget = 50 * time.Millisecond
	for name, c := range map[string]*Client{"logger": lc, "no logger": pc} {
		_, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1")
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable {
			t.Errorf("%s: err = %v, want the 503", name, err)
		}
	}
	if _, sessions := logged.counts(); sessions != 1 {
		t.Errorf("with a logger the poll read the session %d times after the outage spent its retries, want 1", sessions)
	}
	if _, sessions := plain.counts(); sessions < 2 {
		t.Errorf("without a logger the poll read the session %d times, want its retries", sessions)
	}
	var errs, retrying int
	for _, r := range records() {
		switch {
		case r.level == slog.LevelError:
			errs++
		case r.msg == "huddle request failed, retrying" && r.level == slog.LevelDebug:
			retrying++
		}
	}
	if errs != 1 || retrying == 0 {
		t.Errorf("%d Error records and %d Debug retries, want 1 Error and some retries", errs, retrying)
	}
}

// TestLogRetriesThenRefusal: transient failures then a refusal end Watch
// with the refusal, logged once at Error as a failed request; the
// retried failures are Debug, and there is no retries-spent record,
// since the retries were not what ran out.
func TestLogRetriesThenRefusal(t *testing.T) {
	l, records := capture()
	s := &watchServer{eventErrs: []int{503, 503, 404}, opts: []Option{WithLogger(l)}}
	if err := s.client(t).Watch(boundedCtx(t), testProject, testConv, Handlers{}); err == nil {
		t.Fatal("Watch succeeded")
	}
	var got []string
	for _, r := range records() {
		got = append(got, r.level.String()+" "+r.msg)
	}
	want := []string{"DEBUG huddle request failed, retrying", "DEBUG huddle request failed, retrying", "ERROR huddle request failed"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("records %v, want %v", got, want)
	}
}
