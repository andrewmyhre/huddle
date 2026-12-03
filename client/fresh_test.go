package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// TestFreshBuild (IMM-2221): Fresh sets the request's field for a message
// to an existing session, in either order with ForSession, and without
// ForSession it is ErrFreshNeedsSession: a new session has no history to
// leave out. Nothing sets it unasked.
func TestFreshBuild(t *testing.T) {
	for name, b := range map[string]*MessageBuilder{
		"after ForSession":  NewMessage().WithMessage("what word?").ForSession(testConv).Fresh(),
		"before ForSession": NewMessage().WithMessage("what word?").Fresh().ForSession(testConv),
	} {
		req, err := b.Build()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !req.Fresh || req.SessionID != testConv {
			t.Errorf("%s: request = %+v, want fresh for %s", name, req, testConv)
		}
	}
	plain, err := NewMessage().WithMessage("m").ForSession(testConv).Build()
	if err != nil {
		t.Fatal(err)
	}
	if plain.Fresh {
		t.Error("a request without Fresh is fresh")
	}
	if _, err := NewMessage().WithMessage("m").Fresh().Build(); !errors.Is(err, ErrFreshNeedsSession) {
		t.Errorf("Fresh without ForSession: Build err = %v, want ErrFreshNeedsSession", err)
	}
}

// TestFreshSendMessage (IMM-2221): a fresh message to a session sends
// fresh true, a plain one leaves the field out, and the answered message
// says whether it is fresh.
func TestFreshSendMessage(t *testing.T) {
	path := "/api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages"
	for _, fresh := range []bool{true, false} {
		msg := messageBody(2, "conv-"+testConv+"-2", "what word?", true)
		if fresh {
			msg = strings.Replace(msg, `"queued":true`, `"queued":true,"fresh":true`, 1)
		}
		f := &fakeServer{routes: map[string]route{"POST " + path: {status: 202, body: `{"message":` + msg + `}`}}}
		c := newTestClient(t, f)
		out, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{SessionID: testConv, Message: "what word?", Fresh: fresh})
		if err != nil {
			t.Fatalf("fresh %v: %v", fresh, err)
		}
		if out.Message.Fresh != fresh {
			t.Errorf("fresh %v: message fresh = %v", fresh, out.Message.Fresh)
		}
		r := f.last()
		if r.method != http.MethodPost || r.path != path {
			t.Errorf("fresh %v: request %s %s", fresh, r.method, r.path)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(r.body), &body); err != nil {
			t.Fatalf("body: %v", err)
		}
		v, sent := body["fresh"]
		if fresh && v != true {
			t.Errorf("fresh body = %v, want fresh true", body)
		}
		if !fresh && sent {
			t.Errorf("plain body = %v, want no fresh field", body)
		}
	}
}

// TestFreshNotHonoured (IMM-2221): an answer that does not mark a fresh
// message fresh is an error wrapping ErrFreshNotHonoured, with the
// response, since the turn may then see the session's history.
func TestFreshNotHonoured(t *testing.T) {
	path := "/api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages"
	f := &fakeServer{routes: map[string]route{"POST " + path: {status: 202, body: `{"message":` + messageBody(2, "conv-"+testConv+"-2", "what word?", true) + `}`}}}
	c := newTestClient(t, f)
	out, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{SessionID: testConv, Message: "what word?", Fresh: true})
	if !errors.Is(err, ErrFreshNotHonoured) {
		t.Fatalf("err = %v, want ErrFreshNotHonoured", err)
	}
	if out == nil || out.PromptID != "conv-"+testConv+"-2" || out.SessionID != testConv {
		t.Errorf("response = %+v, want the accepted message", out)
	}
}

// TestFreshNeedsSession (IMM-2221): a hand-built fresh request with no
// SessionID is ErrFreshNeedsSession from SendMessage, and nothing is sent.
func TestFreshNeedsSession(t *testing.T) {
	f := &fakeServer{}
	c := newTestClient(t, f)
	if _, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{Message: "m", Fresh: true}); !errors.Is(err, ErrFreshNeedsSession) {
		t.Errorf("err = %v, want ErrFreshNeedsSession", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("%d requests made, want none", len(f.calls))
	}
}
