package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testProject = "11111111-1111-1111-1111-111111111111"
	testConv    = "22222222-2222-2222-2222-222222222222"
	testProv    = "33333333-3333-3333-3333-333333333333"
)

var testTime = time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)

func sessionBody(status string) string {
	return `{"id":"` + testConv + `","project_id":"` + testProject +
		`","created_by":"sub-1","title":"t","harness":"claude-agent-sdk","provider_id":"` + testProv +
		`","provider_name":"openai","model":"gpt-5","status":"` + status +
		`","summary":null,"created_at":"` + testTime.Format(time.RFC3339) +
		`","updated_at":"` + testTime.Format(time.RFC3339) + `"}`
}

// createdJSON is a create's answer: the new session and its first message.
func createdJSON() string {
	return `{"session":` + sessionBody("running") + `,"message":` + messageBody(1, "conv-"+testConv+"-1", "hi", false) + `}`
}

// fakeServer answers fixed bodies per "METHOD /path" and records every call.
type fakeServer struct {
	mu     sync.Mutex
	calls  []call
	routes map[string]route
}

type call struct {
	method string
	path   string
	query  map[string][]string
	body   string
}

type route struct {
	status int
	body   string
}

func (f *fakeServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		r.Body.Close()
		f.mu.Lock()
		f.calls = append(f.calls, call{method: r.Method, path: r.URL.Path, query: r.URL.Query(), body: string(data)})
		f.mu.Unlock()
		rt, ok := f.routes[r.Method+" "+r.URL.Path]
		if !ok {
			rt = route{status: http.StatusNotFound, body: `{"status":404,"detail":"no such session"}`}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rt.status)
		io.WriteString(w, rt.body)
	})
}

func (f *fakeServer) last() call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func newTestClient(t *testing.T, f *fakeServer) *Client {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	return New(srv.URL, nil)
}

// messageBody is one message as the API answers it.
func messageBody(n int, promptID, text string, queued bool) string {
	return `{"n":` + strconv.Itoa(n) + `,"prompt_id":"` + promptID + `","message":"` + text + `","sent_at":"` +
		testTime.Format(time.RFC3339) + `","turn_id":"","completed_at":null,"success":null,"created_by":"sub-1","queued":` +
		strconv.FormatBool(queued) + `,"output_schema":null,"structured_output":null}`
}

// TestSendMessageNewSession: with no SessionID, SendMessage is POST
// .../sessions carrying the new-session fields, and answers the new
// session's id, the first message's prompt id and queued from the
// server's message, and the session itself.
func TestSendMessageNewSession(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions": {status: 201, body: `{"session":` + sessionBody("running") +
			`,"message":` + messageBody(1, "conv-"+testConv+"-1", "List the files here.", true) + `}`},
	}}
	c := newTestClient(t, f)
	out, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{
		Provider: &Provider{ID: testProv, Model: "gpt-5"}, Harness: "claude-agent-sdk",
		Message: "List the files here.", Title: "t",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.SessionID != testConv || out.PromptID != "conv-"+testConv+"-1" || !out.Queued {
		t.Errorf("answer = %+v, want session %s, its first prompt id, queued", out, testConv)
	}
	if m := out.Message; m.N != 1 || m.PromptID != out.PromptID || m.Message != "List the files here." || m.CreatedBy != "sub-1" {
		t.Errorf("message = %+v", m)
	}
	if s := out.Session; s == nil || s.ID != testConv || s.Status != "running" || !reflect.DeepEqual(s.Provider, &Provider{ID: testProv, Name: "openai", Model: "gpt-5"}) {
		t.Errorf("session = %+v", s)
	}
	r := f.last()
	if r.method != http.MethodPost || r.path != "/api/v1/projects/"+testProject+"/sessions" {
		t.Errorf("request: %s %s", r.method, r.path)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(r.body), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	want := map[string]string{"provider_id": testProv, "model": "gpt-5", "harness": "claude-agent-sdk", "message": "List the files here.", "title": "t"}
	if len(body) != len(want) {
		t.Errorf("body = %v, want %v", body, want)
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("body[%s] = %q, want %q", k, body[k], v)
		}
	}
}

// TestSendMessageSingleReply: SingleReply is sent as single_reply true on
// a create (IMM-2222), and a create without it sends no single_reply at
// all (TestSendMessageNewSession counts its keys), so an older server is
// never sent a field it does not know.
func TestSendMessageSingleReply(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions": {status: 201, body: `{"session":` + sessionBody("running") +
			`,"message":` + messageBody(1, "conv-"+testConv+"-1", "once", true) + `}`},
	}}
	c := newTestClient(t, f)
	if _, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{Message: "once", SingleReply: true}); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.last().body), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body["single_reply"] != true || len(body) != 2 {
		t.Errorf("body = %v, want message and single_reply true", body)
	}
}

// TestSendMessageNotQueued: Queued is the server's, both ways: a message
// answered queued false, to a new session or an existing one, is not
// queued, so it is read from the answer rather than assumed.
func TestSendMessageNotQueued(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions": {status: 201, body: `{"session":` + sessionBody("running") +
			`,"message":` + messageBody(1, "conv-"+testConv+"-1", "hi", false) + `}`},
		"POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages": {status: 202, body: `{"message":` + messageBody(2, "p2", "again", false) + `}`},
	}}
	c := newTestClient(t, f)
	for name, req := range map[string]SendMessageRequest{
		"new session":      {Message: "hi"},
		"existing session": {SessionID: testConv, Message: "again"},
	} {
		out, err := c.SendMessage(context.Background(), testProject, req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if out.Queued || out.Message.Queued {
			t.Errorf("%s: Queued = %v (message %v), want false as answered", name, out.Queued, out.Message.Queued)
		}
	}
}

// TestSendMessageNewSessionOnlyFields: with a SessionID, each new-session
// field on its own is ErrNewSessionOnly, and no request is made.
func TestSendMessageNewSessionOnlyFields(t *testing.T) {
	f := &fakeServer{}
	c := newTestClient(t, f)
	for name, req := range map[string]SendMessageRequest{
		"provider":     {SessionID: testConv, Message: "m", Provider: &Provider{ID: testProv}},
		"model":        {SessionID: testConv, Message: "m", Provider: &Provider{Model: "gpt-5"}},
		"harness":      {SessionID: testConv, Message: "m", Harness: "claude-agent-sdk"},
		"title":        {SessionID: testConv, Message: "m", Title: "t"},
		"single":       {SessionID: testConv, Message: "m", SingleReply: true},
		"subscription": {SessionID: testConv, Message: "m", SubscriptionID: "5d0c7a1e-1c2b-4a52-8a43-aa1d2e7c9b77"},
	} {
		if _, err := c.SendMessage(context.Background(), testProject, req); !errors.Is(err, ErrNewSessionOnly) {
			t.Errorf("%s with a session id: err = %v, want ErrNewSessionOnly", name, err)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("%d requests made, want none", len(f.calls))
	}
}

func TestListSessions(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"GET /api/v1/projects/" + testProject + "/sessions": {status: 200, body: `{"sessions":[` + sessionBody("stopped") + `]}`},
	}}
	c := newTestClient(t, f)
	list, err := c.ListSessions(context.Background(), testProject, 5, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != testConv {
		t.Errorf("unexpected list: %+v", list)
	}
	r := f.last()
	if r.method != http.MethodGet {
		t.Errorf("method %s", r.method)
	}
	if r.query["limit"][0] != "5" || r.query["offset"][0] != "10" {
		t.Errorf("query: %v", r.query)
	}
}

func TestGetSession(t *testing.T) {
	detail := `{"session":` + sessionBody("running") + `,"messages":[{"n":1,"prompt_id":"p1","message":"hello","sent_at":"` +
		testTime.Format(time.RFC3339) + `","turn_id":"turn-1","completed_at":null,"success":null}]` +
		`,"view":{"helloed":true,"harness_kind":"claude-agent-sdk","harness_version":"1.0","lost":false,"gap":false,"roots":[{"id":"a1","parent_id":"","parent_tool_call_id":"","name":"root","model":"gpt-5","provider":"openai","state":"WORKING","activity":"","background":false,"terminal":false,"error":"","turn_open":true,"last_message":"","provider_error":"","tools":[{"id":"t1","name":"Bash","input_summary":"","lost":false}],"children":[]}]}}`
	f := &fakeServer{routes: map[string]route{
		"GET /api/v1/projects/" + testProject + "/sessions/" + testConv: {status: 200, body: detail},
	}}
	c := newTestClient(t, f)
	out, err := c.GetSession(context.Background(), testProject, testConv)
	if err != nil {
		t.Fatal(err)
	}
	if out.Session.ID != testConv {
		t.Errorf("session: %+v", out.Session)
	}
	if len(out.Messages) != 1 || out.Messages[0].N != 1 || out.Messages[0].PromptID != "p1" {
		t.Errorf("messages: %+v", out.Messages)
	}
	if out.View == nil || !out.View.Helloed || len(out.View.Roots) != 1 || out.View.Roots[0].State != "WORKING" || len(out.View.Roots[0].Tools) != 1 || out.View.Roots[0].Tools[0].Name != "Bash" {
		t.Errorf("view: %+v", out.View)
	}
}

// TestSendMessageExistingSession: with a SessionID, SendMessage is POST
// .../sessions/{id}/messages with only the message, and answers the
// session id, the prompt id and queued from the stored message; Session is
// nil, since none was started.
func TestSendMessageExistingSession(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages": {status: 202, body: `{"message":` + messageBody(2, "p2", "second", true) + `}`},
	}}
	c := newTestClient(t, f)
	out, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{SessionID: testConv, Message: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if out.SessionID != testConv || out.PromptID != "p2" || !out.Queued || out.Session != nil {
		t.Errorf("answer = %+v", out)
	}
	if m := out.Message; m.N != 2 || m.PromptID != "p2" || m.Message != "second" || m.CompletedAt != nil || m.Success != nil {
		t.Errorf("message: %+v", m)
	}
	r := f.last()
	if r.method != http.MethodPost {
		t.Errorf("method %s", r.method)
	}
	if r.body != `{"message":"second"}` {
		t.Errorf("body = %s, want only the message", r.body)
	}
}

func TestListEvents(t *testing.T) {
	ev := func(seq int64) string {
		return `{"seq":` + strconv.FormatInt(seq, 10) + `,"received_at":"` + testTime.Format(time.RFC3339) + `","kind":"message","event":{}}`
	}
	page := `{"events":[` + ev(6) + `,` + ev(7) + `],"next_after_seq":7}`
	f := &fakeServer{routes: map[string]route{
		"GET /api/v1/projects/" + testProject + "/sessions/" + testConv + "/events": {status: 200, body: page},
	}}
	c := newTestClient(t, f)
	out, err := c.ListEvents(context.Background(), testProject, testConv, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Events) != 2 || out.Events[0].Seq != 6 || out.Events[1].Kind != "message" || out.NextAfterSeq != 7 {
		t.Errorf("page: %+v", out)
	}
	r := f.last()
	if r.query["after_seq"][0] != "5" {
		t.Errorf("query: %v", r.query)
	}
}

func TestStopSession(t *testing.T) {
	detail := `{"session":` + sessionBody("stopped") + `,"messages":[` +
		`{"n":1,"prompt_id":"p1","message":"hello","sent_at":"` + testTime.Format(time.RFC3339) +
		`","turn_id":"turn-1","completed_at":"` + testTime.Format(time.RFC3339) + `","success":true}]` +
		`,"view":null}`
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/stop": {status: 200, body: detail},
	}}
	c := newTestClient(t, f)
	out, err := c.StopSession(context.Background(), testProject, testConv)
	if err != nil {
		t.Fatal(err)
	}
	if out.Session.Status != "stopped" || len(out.Messages) != 1 || out.View != nil {
		t.Errorf("detail: %+v", out)
	}
	r := f.last()
	if r.method != http.MethodPost || r.body != "" {
		t.Errorf("request: %s %q", r.method, r.body)
	}
}

// TestCompact (IMM-2455): Compact is POST .../compact with no body and
// answers the request; a 409 or 501 is an *APIError with its status.
func TestCompact(t *testing.T) {
	path := "POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/compact"
	f := &fakeServer{routes: map[string]route{
		path: {status: 202, body: `{"request_id":"c-1","requested_by":"sub-1","requested_at":"` + testTime.Format(time.RFC3339) + `"}`},
	}}
	c := newTestClient(t, f)
	out, err := c.Compact(context.Background(), testProject, testConv)
	if err != nil {
		t.Fatal(err)
	}
	if out.RequestID != "c-1" || out.RequestedBy != "sub-1" || !out.RequestedAt.Equal(testTime) {
		t.Errorf("response: %+v", out)
	}
	if r := f.last(); r.method != http.MethodPost || r.body != "" {
		t.Errorf("request: %s %q", r.method, r.body)
	}
	for _, status := range []int{409, 501} {
		f := &fakeServer{routes: map[string]route{path: {status: status, body: `{"title":"no","status":` + strconv.Itoa(status) + `,"detail":"no"}`}}}
		_, err := newTestClient(t, f).Compact(context.Background(), testProject, testConv)
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != status {
			t.Errorf("status %d: err = %v, want an *APIError with it", status, err)
		}
	}
}

// TestSessionContextUsage (IMM-2455): the read's context decodes into
// Session.Context, and ContextUsage reports it; without one it is false.
func TestSessionContextUsage(t *testing.T) {
	with := strings.TrimSuffix(sessionBody("idle"), "}") +
		`,"context":{"used_tokens":30000,"window_tokens":200000,"fraction":0.15,"estimated":true,"model":"claude-test","measured_at":"` +
		testTime.Format(time.RFC3339) + `"},"compacting":true}`
	var s Session
	if err := json.Unmarshal([]byte(with), &s); err != nil {
		t.Fatal(err)
	}
	got, ok := s.ContextUsage()
	want := SessionContext{UsedTokens: 30000, WindowTokens: 200000, Fraction: 0.15, Estimated: true, Model: "claude-test", MeasuredAt: testTime}
	if !ok || got.UsedTokens != want.UsedTokens || got.WindowTokens != want.WindowTokens || got.Fraction != want.Fraction ||
		!got.Estimated || got.Model != want.Model || !got.MeasuredAt.Equal(testTime) || !s.Compacting {
		t.Errorf("ContextUsage = %+v, %v (compacting %v), want %+v", got, ok, s.Compacting, want)
	}
	var none Session
	if err := json.Unmarshal([]byte(sessionBody("idle")), &none); err != nil {
		t.Fatal(err)
	}
	if _, ok := none.ContextUsage(); ok || none.Compacting {
		t.Error("a session without a reading reports one")
	}
}

func TestDeleteSession(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"DELETE /api/v1/projects/" + testProject + "/sessions/" + testConv: {status: 204},
	}}
	c := newTestClient(t, f)
	if err := c.DeleteSession(context.Background(), testProject, testConv); err != nil {
		t.Fatal(err)
	}
	if r := f.last(); r.method != http.MethodDelete || r.body != "" {
		t.Errorf("request: %s %q", r.method, r.body)
	}
	if err := c.DeleteSession(context.Background(), testProject, ""); !errors.Is(err, ErrMissingID) {
		t.Errorf("no session id: %v, want ErrMissingID", err)
	}
}

func TestDeleteSessions(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"DELETE /api/v1/projects/" + testProject + "/sessions": {status: 200, body: `{"matched":150,"deleted":3,"skipped":1,"stopped_ids":["s-9"],"has_more":true}`},
	}}
	c := newTestClient(t, f)
	out, err := c.DeleteSessions(context.Background(), testProject, 7, "queued", "idle")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*out, DeletedSessions{Matched: 150, Deleted: 3, Skipped: 1, StoppedIDs: []string{"s-9"}, HasMore: true}) {
		t.Errorf("out = %+v", out)
	}
	if r := f.last(); r.method != http.MethodDelete || strings.Join(r.query["status"], "|") != "queued,idle" || strings.Join(r.query["limit"], "|") != "7" || len(r.query["dry_run"]) != 0 {
		t.Errorf("request: %s %v", r.method, r.query)
	}
	if _, err := c.DeleteSessions(context.Background(), testProject, 7); err == nil {
		t.Error("no status: want an error")
	}
	for _, limit := range []int{0, 101} {
		if _, err := c.DeleteSessions(context.Background(), testProject, limit, "queued"); err == nil {
			t.Errorf("limit %d: want an error", limit)
		}
	}
	if _, err := c.CountSessions(context.Background(), testProject, "queued"); err != nil {
		t.Fatal(err)
	}
	if r := f.last(); strings.Join(r.query["dry_run"], "|") != "true" || len(r.query["limit"]) != 0 || strings.Join(r.query["status"], "|") != "queued" {
		t.Errorf("count request: %v", r.query)
	}
}

func TestAPIError(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages": {status: 409, body: `{"status":409,"detail":"the conversation has ended"}`},
	}}
	c := newTestClient(t, f)
	_, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{SessionID: testConv, Message: "second"})
	if err == nil {
		t.Fatal("expected an error")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("not an *APIError: %T %v", err, err)
	}
	if apiErr.Status != 409 || apiErr.Detail != "the conversation has ended" {
		t.Errorf("APIError: %+v", apiErr)
	}
}

func TestStreamInOrderNoDuplicates(t *testing.T) {
	var mu sync.Mutex
	var afterSeqs []int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)
		mu.Lock()
		afterSeqs = append(afterSeqs, after)
		mu.Unlock()
		var seqs []int64
		if after == 0 {
			seqs = []int64{1, 2, 3}
		} else if after == 3 {
			seqs = []int64{4, 5}
		}
		events := make([]Event, 0, len(seqs))
		for _, s := range seqs {
			events = append(events, Event{Seq: s, Kind: "message", ReceivedAt: testTime})
		}
		next := after
		if len(seqs) > 0 {
			next = seqs[len(seqs)-1]
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(EventPage{Events: events, NextAfterSeq: next})
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := c.Stream(ctx, testProject, testConv, 0)
	var got []int64
	for i := 0; i < 5; i++ {
		ev := <-ch
		got = append(got, ev.Seq)
	}
	cancel()
	for range ch {
	}
	want := []int64{1, 2, 3, 4, 5}
	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	// The poll after the last page may still be in flight when the context is
	// canceled, so only the first two polls are guaranteed to be recorded.
	if len(afterSeqs) < 2 || afterSeqs[0] != 0 || afterSeqs[1] != 3 {
		t.Errorf("poll after_seq progression: %v", afterSeqs)
	}
}

// TestSendMessageOnASubscription (IMM-2958): SubscriptionID goes out as the
// create's subscription_id with the model, and not with a provider.
func TestSendMessageOnASubscription(t *testing.T) {
	const sub = "5d0c7a1e-1c2b-4a52-8a43-aa1d2e7c9b77"
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions": {status: 201, body: `{"session":` + sessionBody("running") +
			`,"message":` + messageBody(1, "conv-"+testConv+"-1", "hi", true) + `}`},
	}}
	c := newTestClient(t, f)
	if _, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{
		SubscriptionID: sub, Provider: &Provider{Model: "sonnet"}, Message: "hi",
	}); err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(f.last().body), &body); err != nil {
		t.Fatal(err)
	}
	if body["subscription_id"] != sub || body["model"] != "sonnet" || body["provider_id"] != "" {
		t.Errorf("body = %v, want subscription_id and model only", body)
	}
	n := len(f.calls)
	if _, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{
		SubscriptionID: sub, Provider: &Provider{ID: testProv, Model: "sonnet"}, Message: "hi",
	}); err == nil {
		t.Error("a subscription with a provider id was sent")
	}
	if len(f.calls) != n {
		t.Error("a request was made for the refused combination")
	}
}
