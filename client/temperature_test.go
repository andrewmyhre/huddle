package client

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

// TestTemperatureBuild: WithTemperature sets the request's temperature, for
// a new session and for an existing one (it is a per-message hint, not a
// new-session option), 0 included, and Build refuses one outside
// MinTemperature to MaxTemperature (IMM-2219).
func TestTemperatureBuild(t *testing.T) {
	for name, b := range map[string]*MessageBuilder{
		"new session":      NewMessage().WithMessage("score it").WithTemperature(0),
		"existing session": NewMessage().WithMessage("score it").ForSession(testConv).WithTemperature(0),
	} {
		req, err := b.Build()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if req.Temperature == nil || *req.Temperature != 0 {
			t.Errorf("%s: Temperature = %v, want 0", name, req.Temperature)
		}
	}
	plain, err := NewMessage().WithMessage("m").Build()
	if err != nil {
		t.Fatal(err)
	}
	if plain.Temperature != nil {
		t.Errorf("a request without WithTemperature has temperature %v", *plain.Temperature)
	}
	for _, ok := range []float64{MinTemperature, 0.7, 1, MaxTemperature} {
		if _, err := NewMessage().WithMessage("m").WithTemperature(ok).Build(); err != nil {
			t.Errorf("temperature %v: %v", ok, err)
		}
	}
	for _, bad := range []float64{-0.01, MaxTemperature + 0.01, math.NaN(), math.Inf(1)} {
		if _, err := NewMessage().WithMessage("m").WithTemperature(bad).Build(); !errors.Is(err, ErrTemperatureRange) {
			t.Errorf("temperature %v: Build err = %v, want ErrTemperatureRange", bad, err)
		}
	}
}

// TestTemperatureSendMessage: the temperature goes in the create body and
// in a follow-up's body, as a number (0 included), is left out when nil,
// and a hand-built request out of range is refused before anything is
// sent. The answered message reads back its temperature.
func TestTemperatureSendMessage(t *testing.T) {
	zero := 0.0
	stored := func(n int, id string) string {
		return strings.Replace(messageBody(n, id, "m", false), `"output_schema":null`, `"output_schema":null,"temperature":0`, 1)
	}
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions": {status: 201, body: `{"session":` + sessionBody("running") +
			`,"message":` + stored(1, "conv-"+testConv+"-1") + `}`},
		"POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages": {status: 202, body: `{"message":` + stored(2, "conv-"+testConv+"-2") + `}`},
	}}
	c := newTestClient(t, f)
	for _, req := range []SendMessageRequest{
		{Message: "m", Temperature: &zero},
		{Message: "m", SessionID: testConv, Temperature: &zero},
	} {
		out, err := c.SendMessage(context.Background(), testProject, req)
		if err != nil {
			t.Fatal(err)
		}
		if out.Message.Temperature == nil || *out.Message.Temperature != 0 {
			t.Errorf("session %q: answered temperature = %v, want 0", req.SessionID, out.Message.Temperature)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(f.last().body), &body); err != nil {
			t.Fatal(err)
		}
		if v, ok := body["temperature"]; !ok || v != float64(0) {
			t.Errorf("session %q: body = %v, want temperature 0", req.SessionID, body)
		}
	}
	if _, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{Message: "m", SessionID: testConv}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.last().body, "temperature") {
		t.Errorf("a message without a temperature sent %s", f.last().body)
	}
	n := len(f.calls)
	bad := 2.5
	if _, err := c.SendMessage(context.Background(), testProject, SendMessageRequest{Message: "m", Temperature: &bad}); !errors.Is(err, ErrTemperatureRange) {
		t.Errorf("SendMessage err = %v, want ErrTemperatureRange", err)
	}
	if len(f.calls) != n {
		t.Error("an out-of-range temperature was sent")
	}
}
