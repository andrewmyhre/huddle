package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These tests cover "redirect" (IMM-2027): a queued request moves its
// session to another provider and/or model, effective from its next
// turn. The row holds the choice, so the resume that sends the queued
// message launches on it.

func (rig *convAPIRig) redirect(t *testing.T, project, cid string, n int, body string) *httptest.ResponseRecorder {
	t.Helper()
	path := convPath(ConversationMessageRedirectPath, project, cid)
	return rig.do(t, http.MethodPost, strings.Replace(path, "{n}", strconv.Itoa(n), 1), body)
}

func redirectBody(provider, model string) string {
	m := map[string]string{}
	if provider != "" {
		m["provider_id"] = provider
	}
	if model != "" {
		m["model"] = model
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func (rig *convAPIRig) choiceOf(id pgtype.UUID) (string, string, int64) {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	c := rig.db.convs[id]
	return uuidString(c.ProviderID) + "/" + c.ProviderName, c.Model, c.Generation
}

// TestRedirectStoredSwitchesTheChoiceAndResumeUsesIt: a session that
// ended idle with a queued message is moved to another model, then to
// another provider; the row says so, a repeat changes nothing, and the
// resume that sends the message launches on the new choice (its env, and
// the provider whose slot line it joins).
func TestRedirectStoredSwitchesTheChoiceAndResumeUsesIt(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "two")
	_, _, gen := rig.choiceOf(id)

	var out struct {
		Message      ConversationMessage `json:"message"`
		ProviderID   string              `json:"provider_id"`
		ProviderName string              `json:"provider_name"`
		Model        string              `json:"model"`
	}
	rec := rig.redirect(t, rig.project, cid, 2, redirectBody("", "claude-other"))
	if rec.Code != http.StatusOK {
		t.Fatalf("redirect to a model = %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Message.N != 2 || !out.Message.Queued ||
		out.Model != "claude-other" || out.ProviderID != rig.provider || out.ProviderName != "Claude" {
		t.Fatalf("body = %s (%v)", rec.Body, err)
	}
	if prov, model, g := rig.choiceOf(id); prov != rig.provider+"/Claude" || model != "claude-other" || g != gen {
		t.Fatalf("row = %s %s gen %d, want the same provider on claude-other, generation %d", prov, model, g, gen)
	}

	// By name, to the second provider.
	rec = rig.redirect(t, rig.project, cid, 2, redirectBody(rig.second, "claude-test"))
	if rec.Code != http.StatusOK {
		t.Fatalf("redirect to a provider = %d: %s", rec.Code, rec.Body)
	}
	if prov, model, _ := rig.choiceOf(id); prov != rig.second+"/Second" || model != "claude-test" {
		t.Fatalf("row = %s %s, want the second provider on claude-test", prov, model)
	}
	// A repeat answers the same and writes nothing; a message the turn
	// finished is still refused, and so is another sender's for an
	// own-only caller, even with the choice the session already has.
	writes := rig.db.redirects
	if rec := rig.redirect(t, rig.project, cid, 2, redirectBody(rig.second, "claude-test")); rec.Code != http.StatusOK {
		t.Fatalf("repeat = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.redirect(t, rig.project, cid, 1, redirectBody(rig.second, "claude-test")); rec.Code != http.StatusConflict {
		t.Errorf("repeat for a finished message = %d, want 409: %s", rec.Code, rec.Body)
	}
	in := &RedirectInput{ProjectID: rig.project, SessionID: cid, N: 2}
	in.Body.ProviderID, in.Body.Model = rig.second, "claude-test"
	own := noteRequestToken(noteOwnOnly(context.Background()), &Token{Name: "me"})
	if _, err := rig.api.Redirect(own, in); errStatus(err) != http.StatusNotFound {
		t.Errorf("repeat for another sender's message = %v, want 404", err)
	}
	if rig.db.redirects != writes {
		t.Errorf("repeats wrote the row %d more times", rig.db.redirects-writes)
	}
}

// TestRedirectResumesOnTheNewChoice: with the automatic resume on, the
// redirect itself brings the session back: the harness launched for the
// queued message runs the new model, and its run is on the new provider's
// slot line.
func TestRedirectResumesOnTheNewChoice(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.runner.autoResume = rig.api.resumeQueued
	cid, id := rig.queueOn(t, "two")
	// A finished message with a temperature does not stand in the way: only
	// the queued ones are sent again.
	rig.db.mu.Lock()
	rig.db.messages[id][0].Temperature = pgtype.Float8{Float64: 0.5, Valid: true}
	rig.db.mu.Unlock()
	launches := len(rig.launcher.all())
	if rec := rig.redirect(t, rig.project, cid, 2, redirectBody(rig.second, "claude-other")); rec.Code != http.StatusOK {
		t.Fatalf("redirect = %d: %s", rec.Code, rec.Body)
	}
	waitUntil(t, "the resumed harness gets the message", func() bool {
		all := rig.launcher.all()
		return len(all) > launches && len(all[launches].promptList()) == 1
	})
	if got := rig.launcher.all()[launches].spec.Env["HUDDLE_MODEL"]; got != "claude-other" {
		t.Errorf("resumed on model %q, want claude-other", got)
	}
	r := rig.api.runner.activeSession(cid)
	if r == nil || uuidString(r.provider) != rig.second {
		t.Fatalf("the resumed run is on provider %v, want the second", r)
	}
}

// TestRedirectBusyAndMoved: a resume in progress is told to try again, and a
// claim that beats the write is tried once more, then refused.
func TestRedirectBusyAndMoved(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "two")

	done, ok := rig.api.runner.beginResume(cid)
	if !ok {
		t.Fatal("beginResume")
	}
	rec := rig.redirect(t, rig.project, cid, 2, redirectBody("", "claude-other"))
	done()
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "being resumed") {
		t.Errorf("during a resume = %d %s, want 409 saying so", rec.Code, rec.Body)
	}
	if _, model, _ := rig.choiceOf(id); model != "claude-test" {
		t.Errorf("model = %s after the refusal", model)
	}

	rig.db.mu.Lock()
	rig.db.redirectNoRows = 1
	rig.db.mu.Unlock()
	if rec := rig.redirect(t, rig.project, cid, 2, redirectBody("", "claude-other")); rec.Code != http.StatusOK {
		t.Errorf("one lost race = %d %s, want it tried again and 200", rec.Code, rec.Body)
	}
	rig.db.mu.Lock()
	rig.db.redirectNoRows = 2
	rig.db.mu.Unlock()
	if rec := rig.redirect(t, rig.project, cid, 2, redirectBody("", "claude-test")); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), "changed while") {
		t.Errorf("two lost races = %d %s, want 409 saying it changed", rec.Code, rec.Body)
	}
}

// TestRedirectRefusals: each refusal, with its status and a text that says
// why, and none of them changes the row.
func TestRedirectRefusals(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "two")
	prov, model, gen := rig.choiceOf(id)
	other := rig.second
	// Requests: Patch in both projects, so the other one answers 404 for
	// the session, not 403 for the permission.
	both := grantsIn(rig.project, convRead, msgCreate, msgRead, reqPatch)
	for k := range grantsIn(rig.other, reqPatch) {
		both[k] = true
	}
	rig.authz.set(both)

	for _, tc := range []struct {
		name    string
		project string
		n       int
		body    string
		want    int
		text    string
	}{
		{"neither field", rig.project, 2, `{}`, http.StatusUnprocessableEntity, "provider_id or model is required"},
		{"provider without model", rig.project, 2, redirectBody(other, ""), http.StatusUnprocessableEntity, "model is required"},
		{"model not allowed", rig.project, 2, redirectBody("", "claude-nope"), http.StatusUnprocessableEntity, ""},
		{"unknown provider", rig.project, 2, redirectBody("00000000-0000-4000-8000-000000000001", "claude-test"), http.StatusUnprocessableEntity, "no such provider"},
		{"unknown message", rig.project, 99, redirectBody("", "claude-other"), http.StatusNotFound, ""},
		{"message of a finished turn", rig.project, 1, redirectBody("", "claude-other"), http.StatusConflict, "not queued"},
		{"another project", rig.other, 2, redirectBody("", "claude-other"), http.StatusNotFound, ""},
	} {
		rec := rig.redirect(t, tc.project, cid, tc.n, tc.body)
		if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.text) {
			t.Errorf("%s = %d %s, want %d containing %q", tc.name, rec.Code, rec.Body, tc.want, tc.text)
		}
	}
	for status, text := range map[string]string{
		SessionStopped: "ended",
		SessionFailed:  "ended",
		// Running with no run here: another server owns its queue.
		SessionRunning: "another server",
	} {
		rig.db.mu.Lock()
		row := rig.db.convs[id]
		row.Status = status
		rig.db.convs[id] = row
		rig.db.mu.Unlock()
		rec := rig.redirect(t, rig.project, cid, 2, redirectBody("", "claude-other"))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), text) {
			t.Errorf("a %s session = %d %s, want 409 containing %q", status, rec.Code, rec.Body, text)
		}
	}
	rig.db.mu.Lock()
	row := rig.db.convs[id]
	row.Status = SessionIdle
	rig.db.convs[id] = row
	rig.db.mu.Unlock()

	// A queued message whose temperature the new provider refuses: the
	// message was queued with one on an openai-style provider, and the
	// target is Anthropic, which takes none.
	temp := 0.5
	rig.db.mu.Lock()
	rig.db.messages[id][1].Temperature = pgtype.Float8{Float64: temp, Valid: true}
	rig.db.mu.Unlock()
	if rec := rig.redirect(t, rig.project, cid, 2, redirectBody("", "claude-other")); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "queued message 2") {
		t.Errorf("temperature = %d %s, want 422 naming queued message 2", rec.Code, rec.Body)
	}

	rig.authz.set(grantsIn(rig.project, convRead, msgCreate, msgRead))
	if rec := rig.redirect(t, rig.project, cid, 2, redirectBody("", "claude-other")); rec.Code != http.StatusForbidden {
		t.Errorf("without Requests: Patch = %d, want 403: %s", rec.Code, rec.Body)
	}
	if p, m, g := rig.choiceOf(id); p != prov || m != model || g != gen {
		t.Errorf("a refusal changed the row to %s %s gen %d", p, m, g)
	}
}

// TestRedirectOwnOnly: a caller marked own-only reaches only the requests
// it sent, and another's answers 404 as an unknown one does.
func TestRedirectOwnOnly(t *testing.T) {
	t.Parallel()
	me := &Token{Name: "me"}
	ctx := noteRequestToken(noteOwnOnly(context.Background()), me)
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "two")
	in := &RedirectInput{ProjectID: rig.project, SessionID: cid, N: 2}
	in.Body.Model = "claude-other"
	if _, err := rig.api.Redirect(ctx, in); errStatus(err) != http.StatusNotFound {
		t.Errorf("another sender's message = %v, want 404", err)
	}
	if _, model, _ := rig.choiceOf(id); model != "claude-test" {
		t.Errorf("a refused redirect set the model to %s", model)
	}
	// Own message n, but another sender's message is queued too: the whole
	// session would move, so 404.
	rig.db.mu.Lock()
	rig.db.messages[id][1].CreatedBy = me.Actor()
	rig.db.mu.Unlock()
	queueThird(rig, id, cid)
	if _, err := rig.api.Redirect(ctx, in); errStatus(err) != http.StatusNotFound {
		t.Errorf("own message beside another sender's queued one = %v, want 404", err)
	}
	if _, model, _ := rig.choiceOf(id); model != "claude-test" {
		t.Errorf("a refused redirect set the model to %s", model)
	}
	rig.db.mu.Lock()
	rig.db.messages[id][2].CreatedBy = me.Actor()
	rig.db.mu.Unlock()
	if _, err := rig.api.Redirect(ctx, in); err != nil {
		t.Errorf("all queued messages own: %v", err)
	}
	if _, model, _ := rig.choiceOf(id); model != "claude-other" {
		t.Errorf("model = %s, want claude-other", model)
	}
}

// TestRedirectWhileATurnRuns: a turn of the session is open, so the
// request cannot move: 409 saying so, and nothing changes.
func TestRedirectWhileATurnRuns(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	c := rig.create(t, "first")
	waitUntil(t, "the first message sent", func() bool {
		all := rig.launcher.all()
		return len(all) == 1 && len(all[0].promptList()) == 1
	})
	if rec := rig.send(t, c.ID, "second"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	// Message 1 is the turn running (taken in); message 2 is with the
	// harness behind it.
	for n, text := range map[int]string{1: "not queued", 2: "a turn of the conversation is running"} {
		rec := rig.redirect(t, rig.project, c.ID, n, redirectBody("", "claude-other"))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), text) {
			t.Errorf("redirect %d during a turn = %d, want 409 containing %q: %s", n, rec.Code, text, rec.Body)
		}
	}
	var id pgtype.UUID
	_ = id.Scan(c.ID)
	if _, model, _ := rig.choiceOf(id); model != "claude-test" {
		t.Errorf("model = %s after refusals, want claude-test", model)
	}
	r := rig.api.runner.activeSession(c.ID)
	if r == nil {
		t.Fatal("the run ended")
	}
	r.mu.Lock()
	closing := r.closing
	r.mu.Unlock()
	if closing {
		t.Error("a refused redirect stopped the run from sending")
	}
}

// TestRedirectMovesTheSlotLine: session b waits for the only slot of
// provider 1, which a holds. Redirected to provider 2 (free), b leaves
// provider 1's line, its harness is relaunched on provider 2 and its
// message is sent there while a still holds provider 1's slot.
func TestRedirectMovesTheSlotLine(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.api.runner.autoResume = rig.api.resumeQueued
	rig.api.runner.slots.limitOf = func(context.Context, pgtype.UUID) (*int32, error) { return &one, nil }
	a := rig.create(t, "a")
	waitUntil(t, "a holds the slot", func() bool {
		running, _ := rig.api.runner.slots.counts(rig.provider)
		return running == 1
	})
	b := rig.create(t, "b")
	waitUntil(t, "b waits for the slot", func() bool {
		_, waiting := rig.api.runner.slots.counts(rig.provider)
		return waiting == 1
	})
	rb := rig.api.runner.activeSession(b.ID)
	// b has no pod while it waits (IMM-2438).
	rb.mu.Lock()
	helloed, waiting := rb.helloed, rb.launchWaiting
	rb.mu.Unlock()
	if helloed || !waiting {
		t.Fatalf("b helloed %v, waiting to launch %v; want no harness and waiting", helloed, waiting)
	}

	// Another sender's request, for a caller who reaches only its own: 404,
	// and the run is left sending.
	own := noteRequestToken(noteOwnOnly(context.Background()), &Token{Name: "me"})
	in := &RedirectInput{ProjectID: rig.project, SessionID: b.ID, N: 1}
	in.Body.ProviderID, in.Body.Model = rig.second, "claude-test"
	if _, err := rig.api.Redirect(own, in); errStatus(err) != http.StatusNotFound {
		t.Fatalf("another sender's request on a live run = %v, want 404", err)
	}
	rb.mu.Lock()
	closing := rb.closing
	rb.mu.Unlock()
	if closing {
		t.Fatal("a refused redirect stopped b from sending")
	}

	rec := rig.redirect(t, rig.project, b.ID, 1, redirectBody(rig.second, "claude-test"))
	if rec.Code != http.StatusOK {
		t.Fatalf("redirect = %d: %s", rec.Code, rec.Body)
	}
	select {
	case <-rb.redirectReq:
	default:
		t.Error("the redirect returned before the run was told to end")
	}
	waitUntil(t, "b is relaunched on the second provider and its message sent", func() bool {
		r := rig.api.runner.activeSession(b.ID)
		all := rig.launcher.all()
		return r != nil && r != rb && uuidString(r.provider) == rig.second && len(all) == 2 && len(all[1].promptList()) == 1
	})
	if _, waiting := rig.api.runner.slots.counts(rig.provider); waiting != 0 {
		t.Errorf("provider 1 still has %d waiting", waiting)
	}
	if running, _ := rig.api.runner.slots.counts(rig.provider); running != 1 {
		t.Errorf("provider 1 running = %d, want a alone", running)
	}
	// b waited with no pod (IMM-2438), so it launched exactly one, on the
	// second provider: a's and b's.
	if n := len(rig.launcher.all()); n != 2 {
		t.Errorf("%d harnesses launched, want a's and b's relaunch only", n)
	}
	if len(rig.launcher.all()[0].promptList()) != 1 {
		t.Errorf("a was disturbed")
	}
	_ = a
}

// TestHoldRedirect: the run's own checks, each by itself.
func TestHoldRedirect(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	a := rig.startOn(t, "a", provider, &one)
	rig.waitTurnStarted(t)
	b := waitingOn(t, rig, "b1", provider, &one, 1)

	if _, err := a.holdRedirect(1); err != errMessageNotQueued && err != errTurnRunning {
		t.Errorf("a turn is open: %v, want a refusal", err)
	}
	if _, err := b.holdRedirect(99); err != errNoSuchMessage {
		t.Errorf("unknown message: %v", err)
	}
	b.mu.Lock()
	b.helloed, b.launchWaiting = false, false
	b.mu.Unlock()
	if _, err := b.holdRedirect(1); err != errHarnessStarting {
		t.Errorf("before Hello: %v, want %v", err, errHarnessStarting)
	}
	b.mu.Lock()
	b.helloed = true
	b.mu.Unlock()
	// A turn open for another message: the unsent one cannot move.
	a.mu.Lock()
	extra := a.prompts[0]
	extra.n, extra.sent, extra.queued, extra.done = 5, false, true, false
	a.prompts = append(a.prompts, extra)
	a.mu.Unlock()
	if _, err := a.holdRedirect(5); err != errTurnRunning {
		t.Errorf("an unsent message beside an open turn: %v, want %v", err, errTurnRunning)
	}
	m, err := b.holdRedirect(1)
	if err != nil || m.N != 1 || !m.Queued {
		t.Fatalf("hold = %+v, %v", m, err)
	}
	// Held: nothing more is sent, and a second hold finds it ending.
	if _, err := b.holdRedirect(1); err != errSessionEnded {
		t.Errorf("second hold: %v, want %v", err, errSessionEnded)
	}
	// A user's stop in the hold window still wins: the run ends stopped,
	// not idle, so nothing resumes it.
	if !b.requestStop() {
		t.Fatal("a stop during the redirect hold was refused")
	}
	b.endForRedirect()
	b.endForRedirect()
	select {
	case <-b.redirectReq:
	default:
		t.Error("endForRedirect did not close redirectReq")
	}
	waitDone(t, b)
	sts := rig.store.statusList()
	if len(sts) == 0 || sts[len(sts)-1] != SessionStopped {
		t.Errorf("statuses = %v, want the last to be stopped", sts)
	}
}

// redirectFlag is can_redirect for message n of session id as the
// listing computes it (rankRequests over the stored row and the live run),
// for a caller whose patch scope is full (every request of the project) or
// own only (its own, and then every queued message must be its own).
func (rig *convAPIRig) redirectFlag(t *testing.T, id pgtype.UUID, n int, caller string, own bool) bool {
	t.Helper()
	rig.db.mu.Lock()
	c := rig.db.convs[id]
	var m sqlc.SessionMessage
	for _, x := range rig.db.messages[id] {
		if int(x.N) == n {
			m = x
		}
	}
	rig.db.mu.Unlock()
	row := sqlc.ListRequestsRow{
		SessionID: id, N: m.N, CreatedBy: m.CreatedBy, Prompt: m.Prompt, Queued: m.Queued, ConsumedAt: m.ConsumedAt,
		ProjectID: c.ProjectID, ProviderID: c.ProviderID, ProviderName: c.ProviderName, Model: c.Model, SessionStatus: c.Status,
	}
	sc := requestScope{projects: []pgtype.UUID{c.ProjectID}}
	if own {
		sc = requestScope{ownProjects: []pgtype.UUID{c.ProjectID}}
	}
	items := rankRequests([]sqlc.ListRequestsRow{row}, rig.api.runner.activeSession, sc, caller, rig.api.queuedAllMine(context.Background(), caller))
	if len(items) != 1 {
		t.Fatalf("rankRequests listed %d items, want 1 (the message is done?)", len(items))
	}
	return items[0].CanRedirect
}

// TestRedirectFlagMatchesTheEndpoint pins can_redirect to the endpoint it
// predicts: for each state, a row the listing flags is accepted by Redirect
// (to another model, so it is a real move) and one it does not flag is
// refused, with the status of its reason.
func TestRedirectFlagMatchesTheEndpoint(t *testing.T) {
	t.Parallel()
	me := &Token{Name: "me"}
	newIdle := func() (*convAPIRig, string, pgtype.UUID) {
		rig := newConvAPIRig(t, nil)
		cid, id := rig.queueOn(t, "two")
		return rig, cid, id
	}
	setStatus := func(rig *convAPIRig, id pgtype.UUID, status string) {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		c := rig.db.convs[id]
		c.Status = status
		rig.db.convs[id] = c
	}
	cases := []struct {
		name   string
		setup  func(t *testing.T) (*convAPIRig, string, pgtype.UUID, int)
		own    bool
		caller string
		flag   bool
		status int
	}{
		{name: "idle and queued", flag: true, status: http.StatusOK, caller: "u1",
			setup: func(t *testing.T) (*convAPIRig, string, pgtype.UUID, int) { r, c, id := newIdle(); return r, c, id, 2 }},
		{name: "run lives on another server", flag: false, status: http.StatusConflict, caller: "u1",
			setup: func(t *testing.T) (*convAPIRig, string, pgtype.UUID, int) {
				r, c, id := newIdle()
				setStatus(r, id, SessionRunning)
				return r, c, id, 2
			}},
		{name: "own only, another's queued message beside it", flag: false, status: http.StatusNotFound, own: true, caller: me.Actor(),
			setup: func(t *testing.T) (*convAPIRig, string, pgtype.UUID, int) {
				r, c, id := newIdle()
				r.db.mu.Lock()
				r.db.messages[id][1].CreatedBy = me.Actor()
				r.db.mu.Unlock()
				queueThird(r, id, c)
				return r, c, id, 2
			}},
		{name: "own only, every queued message own", flag: true, status: http.StatusOK, own: true, caller: me.Actor(),
			setup: func(t *testing.T) (*convAPIRig, string, pgtype.UUID, int) {
				r, c, id := newIdle()
				r.db.mu.Lock()
				r.db.messages[id][1].CreatedBy = me.Actor()
				r.db.mu.Unlock()
				return r, c, id, 2
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig, cid, id, n := tc.setup(t)
			got := rig.redirectFlag(t, id, n, tc.caller, tc.own)
			if got != tc.flag {
				t.Fatalf("can_redirect = %v, want %v", got, tc.flag)
			}
			ctx := signedInCtx(context.Background())
			if tc.own {
				ctx = noteRequestToken(noteOwnOnly(ctx), me)
			}
			in := &RedirectInput{ProjectID: rig.project, SessionID: cid, N: n}
			in.Body.Model = "claude-other"
			_, err := rig.api.Redirect(ctx, in)
			status := http.StatusOK
			if err != nil {
				status = errStatus(err)
			}
			if status != tc.status {
				t.Fatalf("Redirect = %d (%v), want %d", status, err, tc.status)
			}
		})
	}
}

// TestRedirectFlagMatchesTheEndpointDuringATurn: a live run whose turn is
// open: no message of it is flagged, and the endpoint refuses each.
func TestRedirectFlagMatchesTheEndpointDuringATurn(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	c := rig.create(t, "first")
	waitUntil(t, "the first message sent", func() bool {
		all := rig.launcher.all()
		return len(all) == 1 && len(all[0].promptList()) == 1
	})
	if rec := rig.send(t, c.ID, "second"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	var id pgtype.UUID
	_ = id.Scan(c.ID)
	for _, n := range []int{1, 2} {
		rig.db.mu.Lock()
		stored := len(rig.db.messages[id])
		rig.db.mu.Unlock()
		if n > stored {
			continue
		}
		if rig.redirectFlag(t, id, n, "u1", false) {
			t.Errorf("message %d is flagged while a turn runs", n)
		}
		if rec := rig.redirect(t, rig.project, c.ID, n, redirectBody("", "claude-other")); rec.Code != http.StatusConflict {
			t.Errorf("redirect %d during a turn = %d, want 409", n, rec.Code)
		}
	}
}

// TestRedirectSameChoiceRunsTheRequestChecks: a redirect to the choice the
// session already has answers 200 only where a real one could, so it
// cannot confirm a message the caller may not reach nor a turn that runs.
func TestRedirectSameChoiceRunsTheRequestChecks(t *testing.T) {
	t.Parallel()
	me := &Token{Name: "me"}
	own := noteRequestToken(noteOwnOnly(context.Background()), me)
	same := func(rig *convAPIRig, cid string, n int) *RedirectInput {
		in := &RedirectInput{ProjectID: rig.project, SessionID: cid, N: n}
		in.Body.Model = "claude-test"
		return in
	}
	t.Run("own only, another sender's queued message beside it", func(t *testing.T) {
		rig := newConvAPIRig(t, nil)
		cid, id := rig.queueOn(t, "two")
		rig.db.mu.Lock()
		rig.db.messages[id][1].CreatedBy = me.Actor()
		rig.db.mu.Unlock()
		queueThird(rig, id, cid)
		if _, err := rig.api.Redirect(own, same(rig, cid, 2)); errStatus(err) != http.StatusNotFound {
			t.Errorf("same choice, own-only = %v, want 404", err)
		}
		rig.db.mu.Lock()
		rig.db.messages[id][2].CreatedBy = me.Actor()
		rig.db.mu.Unlock()
		if _, err := rig.api.Redirect(own, same(rig, cid, 2)); err != nil {
			t.Errorf("same choice, every queued message own = %v, want 200", err)
		}
	})
	t.Run("the run lives on another server", func(t *testing.T) {
		rig := newConvAPIRig(t, nil)
		cid, id := rig.queueOn(t, "two")
		rig.db.mu.Lock()
		c := rig.db.convs[id]
		c.Status = SessionRunning
		rig.db.convs[id] = c
		rig.db.mu.Unlock()
		if _, err := rig.api.Redirect(signedInCtx(context.Background()), same(rig, cid, 2)); errStatus(err) != http.StatusConflict {
			t.Errorf("same choice on another server's run = %v, want 409", err)
		}
	})
	t.Run("a turn is running", func(t *testing.T) {
		rig := newConvAPIRig(t, nil)
		h := newSerialHarness(func(string) bool { return true })
		h.install(rig.launcher)
		c := rig.create(t, "first")
		waitUntil(t, "the first message sent", func() bool {
			all := rig.launcher.all()
			return len(all) == 1 && len(all[0].promptList()) == 1
		})
		if rec := rig.send(t, c.ID, "second"); rec.Code != http.StatusAccepted {
			t.Fatalf("send = %d: %s", rec.Code, rec.Body)
		}
		if _, err := rig.api.Redirect(signedInCtx(context.Background()), same(rig, c.ID, 2)); errStatus(err) != http.StatusConflict {
			t.Errorf("same choice during a turn = %v, want 409", err)
		}
		r := rig.api.runner.activeSession(c.ID)
		r.mu.Lock()
		closing := r.closing
		r.mu.Unlock()
		if closing {
			t.Error("a same-choice redirect stopped the run from sending")
		}
	})
}

// TestRedirectLiveSameChoiceOwnOnly: the own-only rule holds on a run this
// server holds too, for a redirect to the choice it already has.
func TestRedirectLiveSameChoiceOwnOnly(t *testing.T) {
	t.Parallel()
	me := &Token{Name: "me"}
	own := noteRequestToken(noteOwnOnly(context.Background()), me)
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "two")
	rig.db.mu.Lock()
	rig.db.messages[id][1].CreatedBy = me.Actor()
	rig.db.mu.Unlock()
	queueThird(rig, id, cid)
	run := &sessionRun{id: id, helloed: true, prompts: []labPrompt{{n: 2, queued: true, author: me.Actor()}, {n: 3, queued: true, author: "u2"}}}
	rig.api.runner.mu.Lock()
	if rig.api.runner.active == nil {
		rig.api.runner.active = map[string]*sessionRun{}
	}
	rig.api.runner.active[cid] = run
	rig.api.runner.mu.Unlock()
	in := &RedirectInput{ProjectID: rig.project, SessionID: cid, N: 2}
	in.Body.Model = "claude-test"
	if _, err := rig.api.Redirect(own, in); errStatus(err) != http.StatusNotFound {
		t.Errorf("same choice on a live run beside another sender's queued message = %v, want 404", err)
	}
	if got := rig.redirectFlag(t, id, 2, me.Actor(), true); got {
		t.Error("can_redirect is true beside another sender's queued message")
	}
}

// TestQueuedAllMineReadsOncePerSession: one listing reads a
// session's queued senders once, however many of its requests it shows.
func TestQueuedAllMineReadsOncePerSession(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "two")
	queueThird(rig, id, cid)
	allMine := rig.api.queuedAllMine(context.Background(), "u1")
	for range 3 {
		if allMine(cid) {
			t.Fatal("u2 has a queued message, so not all are u1's")
		}
	}
	rig.db.mu.Lock()
	reads := rig.db.senderReads
	rig.db.mu.Unlock()
	if reads != 1 {
		t.Errorf("queued senders read %d times for one session, want 1", reads)
	}
}

// signedInCtx is ctx as a signed-in request's: the caller is the rig's
// test user, who started every session the rig creates, which the
// participants checks (IMM-2606) need to know.
func signedInCtx(ctx context.Context) context.Context {
	return noteRequestSession(ctx, &Session{UserID: testSub})
}
