package server

import (
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/state"
)

// nestedLeak is JSON text as the harness writes a tool input with
// JSON.stringify: the credential split by a NUL, which is the six
// characters \u0000 inside it (IMM-2216 review of #136).
func nestedLeak(t *testing.T, secret string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"command": "echo " + nulSplit(secret)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `\u0000`) {
		t.Fatalf("nested leak %s holds no \\u0000 escape", b)
	}
	return string(b)
}

// leaksNested reports whether a reader recovers secret from JSON text: it
// decodes every string, and any string that is itself JSON text (or JSON
// cut short, as input_summary is) once more, then drops what rejoin drops.
func leaksNested(text, secret string) bool {
	var v any
	if json.Unmarshal([]byte(text), &v) != nil {
		// Cut JSON: undo its escapes by hand as a lenient reader would.
		r := strings.NewReplacer(`\u0000`, "", `​`, "", `\"`, `"`, `\\`, `\`)
		return strings.Contains(rejoin(r.Replace(text)), secret)
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case string:
			return strings.Contains(rejoin(v), secret) || (len(v) > 1 && (v[0] == '{' || v[0] == '[') && leaksNested(v, secret))
		case []any:
			for _, e := range v {
				if walk(e) {
					return true
				}
			}
		case map[string]any:
			for k, e := range v {
				if walk(k) || walk(e) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

// nestedEvents are one event per JSON-text field of the protocol carrying
// leak: ToolStarted.input_summary (whole and cut short),
// PermissionRequested.input_json, Hook.payload_json, and a Snapshot's
// pending permission.
func nestedEvents(leak string) map[string]*harnessv1.FromHarness {
	return map[string]*harnessv1.FromHarness{
		"input_summary": agentEvent("main", 3, &harnessv1.ToolStarted{ToolCallId: "t1", Name: "Bash", InputSummary: leak}),
		"input_summary cut": agentEvent("main", 4, &harnessv1.ToolStarted{ToolCallId: "t2", Name: "Bash",
			InputSummary: leak[:len(leak)-2] + "..."}),
		"input_json":   agentEvent("main", 5, &harnessv1.PermissionRequested{RequestId: "r1", ToolCallId: "t1", ToolName: "Bash", InputJson: leak}),
		"payload_json": agentEvent("main", 6, &harnessv1.Hook{Name: "PreToolUse", PayloadJson: leak}),
		"snapshot": {Msg: &harnessv1.FromHarness_Snapshot{Snapshot: &harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{{
			AgentId: "main", PendingPermissions: []*harnessv1.PermissionRequested{{RequestId: "r2", ToolCallId: "t3", ToolName: "Bash", InputJson: leak}},
		}}}}},
	}
}

// TestScrubNested: every JSON-text field, at any depth, is scrubbed as
// JSON before the event is marshalled, so the stored event JSON holds no
// credential even once its nested JSON is decoded. Without scrubNested
// the same check finds it (the oracle can fail). The message the hub
// shares is not changed.
func TestScrubNested(t *testing.T) {
	t.Parallel()
	s := newLabScrubber([]byte(splitSecret))
	for name, m := range nestedEvents(nestedLeak(t, splitSecret)) {
		t.Run(name, func(t *testing.T) {
			before := proto.Clone(m)
			marshal := func(m *harnessv1.FromHarness) string {
				b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				return string(s.json(b))
			}
			if !leaksNested(marshal(m), splitSecret) {
				t.Fatal("control: the outer scrub alone already removes it, so this test pins nothing")
			}
			if got := marshal(scrubNested(m, s)); leaksNested(got, splitSecret) {
				t.Errorf("stored event %s leaks the credential through its nested JSON", got)
			}
			if !proto.Equal(m, before) {
				t.Error("scrubNested changed the shared message")
			}
		})
	}
	// Nothing to scrub: the same message comes back, no copy.
	m := agentEvent("main", 1, &harnessv1.ToolStarted{ToolCallId: "t1", Name: "Read", InputSummary: `{"path":"a"}`})
	if scrubNested(m, s) != m {
		t.Error("a clean message was copied")
	}
}

// TestSessionScrubsNestedFields: through a session run, the stored
// events and the live view keep no credential split inside a JSON-text
// field.
func TestSessionScrubsNestedFields(t *testing.T) {
	t.Parallel()
	leak := nestedLeak(t, convSecret)
	plan := &sessionPlan{hang: map[int]bool{1: true}}
	rig := newConvRig(t, plan)
	events := nestedEvents(leak)
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		// The fake's view is set by hand, as the hub's tree would hold it.
		s.mu.Lock()
		s.view = state.View{Helloed: true, Roots: []*state.Node{{
			ID: "main", State: harnessv1.AgentState_WORKING,
			Tools:              []state.Tool{{ID: "t1", Name: "Bash", InputSummary: leak}},
			PermissionRequests: []state.PermissionRequest{{RequestID: "r1", ToolCallID: "t1", ToolName: "Bash", InputJSON: leak}},
		}}}
		s.mu.Unlock()
		s.send(agentEvent("main", 1, &harnessv1.AgentStarted{Name: "main"}),
			agentEvent("main", 2, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}))
		for _, name := range []string{"input_summary", "input_summary cut", "input_json", "payload_json"} {
			s.send(events[name])
		}
	}
	r := rig.start(t, "hi")
	waitUntil(t, "the events stored", func() bool {
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		return len(rig.store.events) >= 7
	})
	v := r.view()
	if v == nil || len(v.Roots) == 0 {
		t.Fatalf("view = %+v, want the root", v)
	}
	enc, _ := json.Marshal(v)
	if leaksNested(string(enc), convSecret) {
		t.Errorf("the live view leaks the credential through nested JSON: %s", enc)
	}
	if !strings.Contains(string(enc), "[redacted]") {
		t.Errorf("the live view %s shows no redaction, so it pins nothing", enc)
	}
	rig.store.mu.Lock()
	for _, e := range rig.store.events {
		if leaksNested(string(e.Event), convSecret) {
			t.Errorf("stored %s event leaks the credential through nested JSON: %s", e.Kind, e.Event)
		}
	}
	rig.store.mu.Unlock()
	r.requestStop()
	waitDone(t, r)
}
