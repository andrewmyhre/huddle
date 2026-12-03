package server

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// IMM-2661: the /conversations routes answer what they answered before the
// /sessions family existed, byte for byte. testdata/conversations_old_shape.json
// was recorded from the code at e0c74fa6 (before the alias), by running this
// test there with UPDATE_GOLDEN=1; it holds each response with its uuids,
// times, clock readings and event counts (which depend on how far the run has got) replaced by placeholders. It uses nothing of the
// alias, so it records and checks the same way on either side of it.

var (
	goldenUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	goldenTime = regexp.MustCompile(`\d{4}-\d\d-\d\dT[0-9:.]+(Z|[+-]\d\d:\d\d)`)
	goldenMS   = regexp.MustCompile(`("(?:wall_time_ms|total_time_ms|events|last_seq|elapsed_ms|duration_ms)":)\d+`)
)

func scrubGolden(s string) string {
	s = goldenUUID.ReplaceAllString(s, "<uuid>")
	s = goldenTime.ReplaceAllString(s, "<time>")
	// starting depends on whether the fake harness has said Hello yet
	// (IMM-2722), as the event counts do on how far the run has got.
	s = strings.ReplaceAll(s, `"starting":true,`, "")
	return goldenMS.ReplaceAllString(s, "${1}0")
}

func TestConversationRoutesAreUnchanged(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.api.streamPoll, rig.api.streamHeartbeat = time.Hour, time.Hour
	rig.api.fileAccess = ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch, convDelete))
	got := map[string]json.RawMessage{}
	note := func(name string, code int, body string) {
		t.Helper()
		b, err := json.Marshal(map[string]any{"status": code, "body": scrubGolden(body)})
		if err != nil {
			t.Fatal(err)
		}
		got[name] = b
	}

	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "first"))
	note("create", rec.Code, rec.Body.String())
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	rec = rig.do(t, http.MethodPatch, convPath(ConversationPath, rig.project, created.Body.Conversation.ID), `{"title":"Renamed"}`)
	note("rename created", rec.Code, rec.Body.String())
	// The rest read sessions stored with no run in flight here, so no
	// response depends on how far a run has got.
	id, _ := rig.seededSession(t, 2)
	for _, c := range []struct{ name, method, tmpl, query, body string }{
		{"get", http.MethodGet, ConversationPath, "", ""},
		{"list", http.MethodGet, ConversationsPath, "?limit=5", ""},
		{"events", http.MethodGet, ConversationEventsPath, "", ""},
		{"participants", http.MethodGet, ConversationParticipantsPath, "", ""},
		{"rename", http.MethodPatch, ConversationPath, "", `{"title":"Renamed"}`},
		{"read", http.MethodPut, ConversationReadPath, "", `{"seq":0}`},
		{"stop", http.MethodPost, ConversationStopPath, "", ""},
		{"get stopped", http.MethodGet, ConversationPath, "", ""},
		{"delete many dry run", http.MethodDelete, ConversationsPath, "?status=stopped&dry_run=true", ""},
		{"get unknown", http.MethodGet, ConversationPath, "", ""},
		{"get bad id", http.MethodGet, ConversationPath, "", ""},
	} {
		target := id
		switch c.name {
		case "get unknown":
			target = "00000000-0000-4000-8000-000000000001"
		case "get bad id":
			target = "nope"
		}
		rec := rig.do(t, c.method, convPath(c.tmpl, rig.project, target)+c.query, c.body)
		note(c.name, rec.Code, rec.Body.String())
	}

	// The state stream's row frame.
	srv := streamServer(t, rig)
	id2, _ := rig.seededSession(t, 1)
	s := rig.openStream(t, srv, rig.project, id2, "?state=true", nil)
	frame := s.stateFrame(t, "conversation", loadFactor*5*time.Second)
	note("state frame "+frame.event, http.StatusOK, frame.data)

	const path = "testdata/conversations_old_shape.json"
	if os.Getenv("UPDATE_GOLDEN") != "" {
		b, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]json.RawMessage
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != len(got) {
		t.Errorf("golden has %d responses, run has %d", len(want), len(got))
	}
	for name, w := range want {
		g, ok := got[name]
		if !ok {
			t.Errorf("%s: not in this run", name)
			continue
		}
		var wm, gm map[string]any
		_ = json.Unmarshal(w, &wm)
		_ = json.Unmarshal(g, &gm)
		if wm["status"] != gm["status"] || wm["body"] != gm["body"] {
			t.Errorf("%s changed:\n golden %v %v\n got    %v %v", name, wm["status"], strings.TrimSpace(wm["body"].(string)), gm["status"], strings.TrimSpace(gm["body"].(string)))
		}
	}
}
