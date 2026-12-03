package client

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const testImage = "11111111-2222-4333-8444-555555555555"

// TestHarnessImage (IMM-2483): WithHarnessImage sets the request's field
// for a new session, and with ForSession (or a hand-built request with a
// SessionID) it is ErrNewSessionOnly, nothing sent; SendMessage sends it as
// image_id on the create, leaves the field out when unset, and reads the
// session's image back.
func TestHarnessImage(t *testing.T) {
	req, err := NewMessage().WithMessage("hi").WithHarnessImage(testImage).Build()
	if err != nil || req.HarnessImage != testImage {
		t.Fatalf("request = %+v, %v", req, err)
	}
	if _, err := NewMessage().WithMessage("m").ForSession(testConv).WithHarnessImage(testImage).Build(); !errors.Is(err, ErrNewSessionOnly) {
		t.Errorf("with ForSession: Build err = %v, want ErrNewSessionOnly", err)
	}
	f0 := &fakeServer{}
	if _, err := newTestClient(t, f0).SendMessage(context.Background(), testProject, SendMessageRequest{SessionID: testConv, Message: "m", HarnessImage: testImage}); !errors.Is(err, ErrNewSessionOnly) || len(f0.calls) != 0 {
		t.Errorf("follow-up with an image: err = %v, %d calls; want ErrNewSessionOnly and none", err, len(f0.calls))
	}

	for _, image := range []string{testImage, ""} {
		conv := sessionBody("running")
		if image != "" {
			conv = strings.Replace(conv, `"status":"running"`, `"status":"running","image_id":"`+image+`","image_reference":"reg/huddle-go-harness-python@sha256:ab"`, 1)
		}
		f := &fakeServer{routes: map[string]route{
			"POST /api/v1/projects/" + testProject + "/sessions": {status: 201, body: `{"session":` + conv +
				`,"message":` + messageBody(1, "conv-"+testConv+"-1", "hi", false) + `}`},
		}}
		out, err := newTestClient(t, f).SendMessage(context.Background(), testProject, SendMessageRequest{Message: "hi", HarnessImage: image})
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(f.last().body), &body); err != nil {
			t.Fatal(err)
		}
		v, sent := body["image_id"]
		if image != "" && v != image {
			t.Errorf("create body = %v, want image_id %s", body, image)
		}
		if image == "" && sent {
			t.Errorf("create body = %v, want no image_id", body)
		}
		if out.Session == nil || out.Session.HarnessImage != image || (image != "") != (out.Session.HarnessImageReference != "") {
			t.Errorf("image %q: session = %+v", image, out.Session)
		}
	}
}
