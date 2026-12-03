package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// TestUnattendedBuild: Unattended sets the request's field for a new
// session, and with ForSession it is ErrNewSessionOnly, because a session
// is unattended or not from its start (IMM-2217).
func TestUnattendedBuild(t *testing.T) {
	req, err := NewMessage().WithMessage("run ls").Unattended().Build()
	if err != nil {
		t.Fatal(err)
	}
	if !req.Unattended || req.SessionID != "" {
		t.Errorf("request = %+v, want unattended for a new session", req)
	}
	plain, err := NewMessage().WithMessage("run ls").Build()
	if err != nil {
		t.Fatal(err)
	}
	if plain.Unattended {
		t.Error("a request without Unattended is unattended")
	}
	for name, b := range map[string]*MessageBuilder{
		"after ForSession":  NewMessage().WithMessage("m").ForSession(testConv).Unattended(),
		"before ForSession": NewMessage().WithMessage("m").Unattended().ForSession(testConv),
	} {
		if _, err := b.Build(); !errors.Is(err, ErrNewSessionOnly) {
			t.Errorf("%s: Build err = %v, want ErrNewSessionOnly", name, err)
		}
	}
}

// TestUnattendedSendMessage: an unattended request sends unattended true on
// the create, a plain one leaves it out, and the answered session says
// whether it is unattended.
func TestUnattendedSendMessage(t *testing.T) {
	for _, unattended := range []bool{true, false} {
		conv := sessionBody("running")
		if unattended {
			conv = strings.Replace(conv, `"status":"running"`, `"status":"running","unattended":true`, 1)
		}
		f := &fakeServer{routes: map[string]route{
			"POST /api/v1/projects/" + testProject + "/sessions": {status: 201, body: `{"session":` + conv +
				`,"message":` + messageBody(1, "conv-"+testConv+"-1", "run ls", false) + `}`},
		}}
		c := newTestClient(t, f)
		out, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{Message: "run ls", Unattended: unattended})
		if err != nil {
			t.Fatal(err)
		}
		if out.Session == nil || out.Session.Unattended != unattended {
			t.Errorf("unattended %v: session = %+v", unattended, out.Session)
		}
		r := f.last()
		if r.method != http.MethodPost || r.path != "/api/v1/projects/"+testProject+"/sessions" {
			t.Errorf("unattended %v: request %s %s", unattended, r.method, r.path)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(r.body), &body); err != nil {
			t.Fatalf("body: %v", err)
		}
		v, sent := body["unattended"]
		if unattended && v != true {
			t.Errorf("unattended create body = %v, want unattended true", body)
		}
		if !unattended && sent {
			t.Errorf("plain create body = %v, want no unattended field", body)
		}
	}
}

// TestUnattendedFollowUp: Unattended with a SessionID is ErrNewSessionOnly
// from SendMessage too, for a hand-built request, and nothing is sent.
func TestUnattendedFollowUp(t *testing.T) {
	f := &fakeServer{}
	c := newTestClient(t, f)
	_, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{SessionID: testConv, Message: "m", Unattended: true})
	if !errors.Is(err, ErrNewSessionOnly) {
		t.Errorf("err = %v, want ErrNewSessionOnly", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("%d requests made, want none", len(f.calls))
	}
}

// TestUnattendedTurnFailure: a stored turn_completed with
// TURN_FAILURE_UNATTENDED_TOOL reads as FailureUnattendedTool, and every
// TurnFailure value the proto has maps to a client constant, so a new one
// cannot be added without one.
func TestUnattendedTurnFailure(t *testing.T) {
	var tc TurnCompleted
	if err := json.Unmarshal([]byte(`{"turn_id":"t1","prompt_id":"p1","success":false,"error":"no tools","failure":"TURN_FAILURE_UNATTENDED_TOOL"}`), &tc); err != nil {
		t.Fatal(err)
	}
	if tc.Failure != "unattended_tool" {
		t.Errorf("failure = %q, want %q", tc.Failure, "unattended_tool")
	}
	if FailureUnattendedTool != "unattended_tool" {
		t.Errorf("FailureUnattendedTool = %q, want the API's unattended_tool", FailureUnattendedTool)
	}
	values := harnessv1.TurnFailure(0).Descriptor().Values()
	for i := range values.Len() {
		name := string(values.Get(i).Name())
		if name == "TURN_FAILURE_UNSPECIFIED" {
			continue
		}
		if turnFailures[name] == "" {
			t.Errorf("TurnFailure %s has no client Failure constant", name)
		}
	}
}
