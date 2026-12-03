package server

import "testing"

// TestSessionLogLinesCarrySessionID (IMM-2664): the server's log lines name a
// session with the key session_id, not the old conversation_id. Starting a
// session logs "session started" with the new key; the old key must not
// appear on any line of the run.
func TestSessionLogLinesCarrySessionID(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	created := rig.create(t, "say hi")
	var started bool
	for _, e := range logEntries(t, rig.logs) {
		if _, old := e["conversation_id"]; old {
			t.Errorf("log line %v carries the old key conversation_id", e)
		}
		if e["msg"] == "session started" {
			started = true
			if e["session_id"] != created.ID {
				t.Errorf("session started: session_id = %v, want %s", e["session_id"], created.ID)
			}
		}
	}
	if !started {
		t.Fatalf("no \"session started\" log line: %s", rig.logs)
	}
}
