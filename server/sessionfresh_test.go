package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// freshCaps is the Hello of a harness that runs fresh turns (IMM-2221).
func freshCaps() *harnessv1.Capabilities {
	return &harnessv1.Capabilities{FreshTurns: true, PromptConsumed: true}
}

// sendFresh posts message to session id with fresh set as given.
func (rig *convAPIRig) sendFresh(t *testing.T, id, message string, fresh bool) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"message": message, "fresh": fresh})
	return rig.do(t, http.MethodPost, convPath(ConversationMessagesPath, rig.project, id), string(b))
}

// TestFreshMessageAPI (IMM-2221): a message sent with fresh true reaches
// the harness as a fresh Prompt, is stored and shown fresh, and the answer
// says so; one sent with fresh false or without it goes as before. The
// create body has no fresh field, so a create that asks for one is 422.
func TestFreshMessageAPI(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.launcher.caps = freshCaps()
	c := rig.create(t, "remember the word kumquat")
	rig.waitTurns(t, c.ID, 1)

	rec := rig.sendFresh(t, c.ID, "what word?", true)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("fresh send = %d: %s", rec.Code, rec.Body)
	}
	var sent SendConversationMessageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &sent.Body); err != nil {
		t.Fatal(err)
	}
	if !sent.Body.Message.Fresh {
		t.Errorf("the answer's message fresh = false, want true")
	}
	rig.waitTurns(t, c.ID, 2)
	if rec := rig.sendFresh(t, c.ID, "and now?", false); rec.Code != http.StatusAccepted {
		t.Fatalf("plain send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 3)
	if rec := rig.send(t, c.ID, "and the field left out?"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	out := rig.waitTurns(t, c.ID, 4)

	want := []bool{false, true, false, false}
	if got := rig.launcher.sessions[0].freshList(); !slices.Equal(got, want) {
		t.Errorf("prompts sent fresh = %v, want %v", got, want)
	}
	var shown []bool
	for _, m := range out.Body.Messages {
		shown = append(shown, m.Fresh)
	}
	if !slices.Equal(shown, want) {
		t.Errorf("messages fresh = %v, want %v", shown, want)
	}
	if len(rig.launcher.all()) != 1 {
		t.Errorf("launched %d harnesses, want 1: a fresh message keeps the harness", len(rig.launcher.all()))
	}
	// Once the session has ended the messages are read from the store.
	rig.endIdle(t, c.ID, 3)
	shown = shown[:0]
	for _, m := range rig.get(t, c.ID).Body.Messages {
		shown = append(shown, m.Fresh)
	}
	if !slices.Equal(shown, want) {
		t.Errorf("stored messages fresh = %v, want %v", shown, want)
	}

	body, _ := json.Marshal(map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "hi", "fresh": true})
	if rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(body)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("create with fresh = %d, want 422: %s", rec.Code, rec.Body)
	}
}

// TestFreshNeedsTheCapability (IMM-2221): a fresh message due to go to a
// harness whose Hello did not advertise fresh_turns is never sent, since
// that harness would run it with the history; the session fails with
// the reason. A message that is not fresh goes to the same harness as
// before.
func TestFreshNeedsTheCapability(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.launcher.caps = &harnessv1.Capabilities{PromptConsumed: true}
	c := rig.create(t, "remember the word kumquat")
	// The first message, not fresh, runs on this harness as before.
	waitUntil(t, "the first turn or the end", func() bool {
		out := rig.get(t, c.ID)
		return out.Body.Conversation.Status != SessionRunning || (len(out.Body.Messages) == 1 && out.Body.Messages[0].CompletedAt != nil)
	})
	if ms := rig.get(t, c.ID).Body.Messages; len(ms) != 1 || ms[0].Success == nil || !*ms[0].Success {
		t.Fatalf("first message = %+v, want it answered", ms)
	}
	rig.waitTurns(t, c.ID, 1)
	rec := rig.sendFresh(t, c.ID, "what word?", true)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("fresh send to an old harness = %d, want 502: %s", rec.Code, rec.Body)
	}
	waitUntil(t, "the session to end", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
	if got := rig.launcher.sessions[0].promptList(); len(got) != 1 {
		t.Errorf("prompts sent = %v, want only the first", got)
	}
	out := rig.get(t, c.ID)
	if s := out.Body.Conversation.Status; s != SessionFailed {
		t.Errorf("status = %q, want failed", s)
	}
	if sum := out.Body.Conversation.Summary; sum == nil || !strings.Contains(strings.Join(sum.Errors, "|"), freshUnsupportedReason) {
		t.Errorf("summary = %+v, want the reason %q", sum, freshUnsupportedReason)
	}
}

// TestFreshResumes (IMM-2221): a fresh message to an idle session
// relaunches it and goes to the new harness fresh.
func TestFreshResumes(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.launcher.caps = freshCaps()
	c := rig.create(t, "remember the word kumquat")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	if rec := rig.sendFresh(t, c.ID, "what word?", true); rec.Code != http.StatusAccepted {
		t.Fatalf("fresh send to an idle session = %d: %s", rec.Code, rec.Body)
	}
	out := rig.waitTurns(t, c.ID, 2)
	sessions := rig.launcher.all()
	if len(sessions) != 2 {
		t.Fatalf("launched %d harnesses, want 2", len(sessions))
	}
	if got := sessions[1].freshList(); !slices.Equal(got, []bool{true}) {
		t.Errorf("relaunch's prompts fresh = %v, want [true]", got)
	}
	if ms := out.Body.Messages; len(ms) != 2 || ms[0].Fresh || !ms[1].Fresh {
		t.Errorf("messages = %+v, want the second fresh only", ms)
	}
}

// TestFreshQueuedKeepsFresh (IMM-2221): a fresh message still queued when
// its launch ended is sent fresh by the next one.
func TestFreshQueuedKeepsFresh(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.launcher.caps = freshCaps()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	at := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	prefix := "conv-" + uuidString(id) + "-"
	stored := []sqlc.SessionMessage{
		{SessionID: id, N: 1, PromptID: prefix + "1", Prompt: "fresh one", SentAt: at, Queued: true, Fresh: true},
		{SessionID: id, N: 2, PromptID: prefix + "2", Prompt: "plain one", SentAt: at, Queued: true},
	}
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	row := sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: rig.store.claim()}
	r, _, err := rig.runner.resumeSession(row, p, "", nil, sessionResume{from: SessionIdle, messages: stored})
	if err != nil {
		t.Fatal(err)
	}
	rig.waitCompleted(t, 2)
	if got := rig.launcher.all()[0].freshList(); !slices.Equal(got, []bool{true, false}) {
		t.Errorf("prompts fresh = %v, want [true false]", got)
	}
	r.requestStop()
	waitDone(t, r)
}
