package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime/local"
)

// Permission prompts end to end (IMM-2011): the HTTP API, the session
// runner, the real hub over gRPC and the real local driver, with the fake
// harness binary (harness/hub/internal/fakeharness, script "permission")
// standing in for the Claude harness.

var (
	fakeHarnessOnce sync.Once
	fakeHarnessBin  string
	fakeHarnessErr  error
)

// fakeHarnessBinary builds the fake harness once per test binary.
func fakeHarnessBinary(t *testing.T) string {
	t.Helper()
	fakeHarnessOnce.Do(func() {
		dir, err := os.MkdirTemp("", "fakeharness-server")
		if err != nil {
			fakeHarnessErr = err
			return
		}
		fakeHarnessBin = filepath.Join(dir, "fakeharness")
		out, err := exec.Command("go", "build", "-o", fakeHarnessBin, "github.com/andrewmyhre/huddle/harness/hub/internal/fakeharness").CombinedOutput()
		if err != nil {
			fakeHarnessErr = &buildFailure{err: err, out: string(out)}
		}
	})
	if fakeHarnessErr != nil {
		t.Fatalf("build fake harness: %v", fakeHarnessErr)
	}
	return fakeHarnessBin
}

type buildFailure struct {
	err error
	out string
}

func (b *buildFailure) Error() string { return b.err.Error() + ": " + b.out }

// newPermissionRig is a session API rig whose sessions launch the
// fake harness through a real hub, with every session permission and
// PermissionPrompts: Answer granted. env is added to each launch's env.
func newPermissionRig(t *testing.T, env map[string]string) *convAPIRig {
	t.Helper()
	return newPermissionRigWith(t, env, nil)
}

// newPermissionRigWith is newPermissionRig with the launcher wrapped by wrap
// when it is not nil, so a test can make a session misbehave.
func newPermissionRigWith(t *testing.T, env map[string]string, wrap func(LabLauncher) LabLauncher) *convAPIRig {
	t.Helper()
	bin := fakeHarnessBinary(t)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Options{Driver: local.New(zap.NewNop()), Addr: lis.Addr().String(), Logger: zap.NewNop()})
	srv := grpc.NewServer()
	h.Register(srv)
	go func() { _ = srv.Serve(lis) }()
	// Registered first, so it runs after the rig's cleanup has stopped
	// every session.
	t.Cleanup(srv.Stop)
	var launcher LabLauncher = HubLauncher(h)
	if wrap != nil {
		launcher = wrap(launcher)
	}
	rig := newConvAPIRigWith(t, nil, launcher)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead, rulesCreate, rulesDelete))
	// The always-allow route checks PermissionPrompts: Answer itself.
	rig.api.WithActivityAccess(ActivityAccess{Authorizer: rig.authz})
	plan := rig.api.plan
	rig.api.plan = func(ctx context.Context, org pgtype.UUID, c LabConfig) (labPlan, error) {
		p, err := plan(ctx, org, c)
		if err != nil {
			return p, err
		}
		p.harness = LabHarness{Command: []string{bin}}
		p.env["FAKE_SCRIPT"] = "permission"
		for k, v := range env {
			p.env[k] = v
		}
		return p, nil
	}
	return rig
}

// pendingRequests are the permission requests the live view lists.
func pendingRequests(out ConversationOutput) []LabPermissionRequest {
	var all []LabPermissionRequest
	var walk func([]LabAgent)
	walk = func(as []LabAgent) {
		for _, a := range as {
			all = append(all, a.PermissionRequests...)
			walk(a.Children)
		}
	}
	if out.Body.View != nil {
		walk(out.Body.View.Roots)
	}
	return all
}

// failIfFailed stops a wait for the harness to do something once the
// session has failed: it never will, and the wait would otherwise run
// out its whole bound before saying nothing (IMM-2544: a harness that died
// before Hello made these waits time out at 30s with no reason).
func failIfFailed(t *testing.T, out ConversationOutput) {
	t.Helper()
	if out.Body.Conversation.Status == "failed" {
		t.Fatalf("the session failed while the test waited: %v", out.Body.Conversation.Summary.Errors)
	}
}

// waitPending waits until the live view lists exactly one request and
// returns it.
func (rig *convAPIRig) waitPending(t *testing.T, id string) LabPermissionRequest {
	t.Helper()
	var got []LabPermissionRequest
	waitUntil(t, "a pending permission request", func() bool {
		out := rig.get(t, id)
		failIfFailed(t, out)
		got = pendingRequests(out)
		return len(got) == 1
	})
	return got[0]
}

func (rig *convAPIRig) answer(t *testing.T, id, requestID string, body map[string]any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	return rig.do(t, http.MethodPost, strings.Replace(convPath(ConversationPermissionPath, rig.project, id), "{requestID}", requestID, 1), string(b)).Code
}

// lastMessage is the text of the session's last assistant message.
func (rig *convAPIRig) lastMessage(id string) string {
	text := ""
	for _, m := range rig.db.storedEvents(id) {
		var ev struct {
			AgentEvent struct {
				Message struct {
					Text string `json:"text"`
				} `json:"message"`
			} `json:"agent_event"`
		}
		if json.Unmarshal(m.Event, &ev) == nil && ev.AgentEvent.Message.Text != "" {
			text = ev.AgentEvent.Message.Text
		}
	}
	return text
}

// storedKinds counts the session's stored events by kind.
func (rig *convAPIRig) storedKinds(id string) map[string]int {
	out := map[string]int{}
	for _, e := range rig.db.storedEvents(id) {
		out[e.Kind]++
	}
	return out
}

// TestPermissionPromptEndToEnd: a gated tool call is held and listed in the
// live view with its input; a caller without PermissionPrompts: Answer gets
// 403 and the request stays pending; an allow runs the call, a deny does
// not and the agent gets the reason; a stale answer is 409; the request,
// the resolution (naming who answered) and the outcome are in the
// session log.
func TestPermissionPromptEndToEnd(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	c := rig.create(t, "run ls")
	req := rig.waitPending(t, c.ID)
	if req.ToolName != "Bash" || req.InputJSON != `{"command":"ls"}` || req.InputTruncated || req.Answered ||
		len(req.Suggestions) != 1 || req.Suggestions[0].ID != "s0" {
		t.Fatalf("pending request = %+v", req)
	}

	// Done when: a user without the permission cannot answer.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead))
	if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusForbidden {
		t.Fatalf("answer without PermissionPrompts: Answer = %d, want 403", code)
	}
	if got := pendingRequests(rig.get(t, c.ID)); len(got) != 1 || got[0].RequestID != req.RequestID || got[0].Answered {
		t.Fatalf("after the 403: %+v, want the request still pending and unanswered", got)
	}

	// Neither project token role holds it either, the wide one included.
	path := strings.Replace(convPath(ConversationPermissionPath, rig.project, c.ID), "{requestID}", req.RequestID, 1)
	for i, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole} {
		auth := "Bearer " + rig.mintRole(t, rig.project, fmt.Sprintf("tok-%d", i), role)
		if rec := rig.doBearer(t, auth, false, http.MethodPost, path, `{"allow":true}`); rec.Code != http.StatusForbidden {
			t.Fatalf("answer with a %s token = %d, want 403", role, rec.Code)
		}
	}
	if got := pendingRequests(rig.get(t, c.ID)); len(got) != 1 || got[0].Answered {
		t.Fatalf("after the token 403s: %+v, want the request still pending", got)
	}

	// Done when: an allowed tool runs.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer))
	if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("allow = %d, want 200", code)
	}
	rig.waitTurns(t, c.ID, 1)
	// Wait for any reply, then assert its text, so a wrong outcome fails
	// as an assertion rather than as a wait running out.
	waitUntil(t, "the allowed call's reply stored", func() bool { return rig.lastMessage(c.ID) != "" })
	if got := rig.lastMessage(c.ID); got != "ran ls" {
		t.Fatalf("reply after the allow = %q, want %q", got, "ran ls")
	}
	if got := pendingRequests(rig.get(t, c.ID)); len(got) != 0 {
		t.Fatalf("after the allow: %+v pending, want none", got)
	}
	// A second answer to the same request is stale.
	if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": false}); code != http.StatusConflict {
		t.Fatalf("stale answer = %d, want 409", code)
	}

	// Done when: a denied tool does not run, and the agent gets the reason.
	if rec := rig.send(t, c.ID, "run rm -rf /"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	req2 := rig.waitPending(t, c.ID)
	if req2.RequestID == req.RequestID || req2.InputJSON != `{"command":"rm -rf /"}` {
		t.Fatalf("second request = %+v", req2)
	}
	if code := rig.answer(t, c.ID, req2.RequestID, map[string]any{"allow": false, "message": "not on this machine", "suggestion_ids": []string{"s0"}}); code != http.StatusOK {
		t.Fatalf("deny = %d, want 200", code)
	}
	rig.waitTurns(t, c.ID, 2)
	waitUntil(t, "the denied call's reply stored", func() bool { return rig.lastMessage(c.ID) != "ran ls" })
	if got := rig.lastMessage(c.ID); got != "denied: not on this machine" {
		t.Fatalf("reply after the deny = %q, want %q (the call must not run)", got, "denied: not on this machine")
	}

	// The log holds both requests and both resolutions, with the outcome
	// and the answerer the harness applied.
	waitUntil(t, "both resolutions stored", func() bool { return rig.storedKinds(c.ID)["permission_resolved"] == 2 })
	if k := rig.storedKinds(c.ID); k["permission_requested"] != 2 {
		t.Fatalf("stored kinds = %v, want 2 permission_requested", k)
	}
	var outcomes []string
	for _, e := range rig.db.storedEvents(c.ID) {
		if e.Kind != "permission_resolved" {
			continue
		}
		var ev struct {
			AgentEvent struct {
				PermissionResolved struct {
					Outcome    string `json:"outcome"`
					AnsweredBy string `json:"answered_by"`
					Answerer   string `json:"answerer"`
				} `json:"permission_resolved"`
			} `json:"agent_event"`
		}
		if err := json.Unmarshal(e.Event, &ev); err != nil {
			t.Fatal(err)
		}
		r := ev.AgentEvent.PermissionResolved
		outcomes = append(outcomes, r.Outcome+"/"+r.AnsweredBy+"/"+r.Answerer)
	}
	want := []string{
		"PERMISSION_OUTCOME_ALLOWED/PERMISSION_ANSWERER_PERSON/" + testSub,
		"PERMISSION_OUTCOME_DENIED/PERMISSION_ANSWERER_PERSON/" + testSub,
	}
	if strings.Join(outcomes, ",") != strings.Join(want, ",") {
		t.Fatalf("resolutions = %v, want %v", outcomes, want)
	}
}

// TestSessionsTurnPermissionPromptsOn: every session launch, a
// resume included, sets AskPermissionEnv, which is what makes the harness
// hold a call (the fake harness denies at once without it).
func TestSessionsTurnPermissionPromptsOn(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	_, row := rig.endIdle(t)
	if v, ok := rig.launcher.all()[0].spec.Env[AskPermissionEnv]; !ok || v != "1" {
		t.Fatalf("launch env %s = %q (set %v), want 1", AskPermissionEnv, v, ok)
	}
	if _, _, err := rig.resume(t, row, "again"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the resume launched", func() bool { return len(rig.launcher.all()) == 2 })
	if v := rig.launcher.all()[1].spec.Env[AskPermissionEnv]; v != "1" {
		t.Fatalf("resume env %s = %q, want 1", AskPermissionEnv, v)
	}
}

// TestPermissionPromptDiesWithItsHarness (carry-over 2): a request held by
// a harness that crashed is no longer offered, and answering it is 409.
func TestPermissionPromptDiesWithItsHarness(t *testing.T) {
	t.Parallel()
	// The request is pending only until the harness crashes: hold it long
	// enough for a starved node to look (IMM-2544).
	rig := newPermissionRig(t, map[string]string{"FAKE_CRASH_DELAY": "3s"})
	c := rig.create(t, "crash ls")
	req := rig.waitPending(t, c.ID)
	var out ConversationOutput
	waitUntil(t, "the crashed harness's request withdrawn", func() bool {
		out = rig.get(t, c.ID)
		return len(pendingRequests(out)) == 0
	})
	if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusConflict {
		t.Fatalf("answer after the crash = %d, want 409", code)
	}
	waitUntil(t, "the session ended", func() bool { return rig.get(t, c.ID).Body.Conversation.Status == SessionFailed })
}

// TestDecidePermissionMapsHubErrors: the hub's refusals reach the caller
// as the runner's own errors, so the handler can answer 409.
func TestDecidePermissionMapsHubErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		hubErr, want error
	}{
		{hub.ErrNotPending, errPermissionNotPending},
		{hub.ErrInvalidDecision, errPermissionNotPending},
		{hub.ErrPermissionsUnsupported, errPermissionsUnsupported},
		{hub.ErrNotConnected, errPermissionNoHarness},
	} {
		r := &sessionRun{session: &refusingSession{err: tc.hubErr}}
		if err := r.decidePermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "r"}); err != tc.want {
			t.Errorf("hub %v: decidePermission = %v, want %v", tc.hubErr, err, tc.want)
		}
	}
	r := &sessionRun{session: &fakeLabSession{}}
	if err := r.decidePermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "r"}); err != errPermissionsUnsupported {
		t.Errorf("a session that takes no decisions: %v, want errPermissionsUnsupported", err)
	}
	if err := (&sessionRun{}).decidePermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "r"}); err != errPermissionNoHarness {
		t.Errorf("no session yet: %v, want errPermissionNoHarness", err)
	}
}

func TestPersonDecision(t *testing.T) {
	t.Parallel()
	in := &AnswerPermissionInput{RequestID: "req-1"}
	in.Body.Allow, in.Body.Message, in.Body.SuggestionIDs = false, "  not here  ", []string{"s0"}
	d := personDecision(in, "user-1")
	if d.GetRequestId() != "req-1" || d.GetAllow() || d.GetMessage() != "not here" ||
		d.GetAnsweredBy() != harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON || d.GetAnswerer() != "user-1" {
		t.Fatalf("deny decision = %v", d)
	}
	if len(d.GetSuggestionIds()) != 0 {
		t.Fatalf("deny carries suggestion_ids %v, want none (rules apply only with an allow)", d.GetSuggestionIds())
	}
	in.Body.Allow = true
	if d := personDecision(in, "user-1"); !d.GetAllow() || strings.Join(d.GetSuggestionIds(), ",") != "s0" {
		t.Fatalf("allow decision = %v, want allow with suggestion s0", d)
	}
}

type refusingSession struct {
	fakeLabSession
	err error
}

func (s *refusingSession) RespondPermission(context.Context, *harnessv1.PermissionDecision) error {
	return s.err
}

// storedEvents is a copy of the session's stored events.
func (m *memConvDB) storedEvents(id string) []sqlc.SessionEvent {
	var u pgtype.UUID
	_ = u.Scan(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sqlc.SessionEvent(nil), m.events[u]...)
}
