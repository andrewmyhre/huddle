package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// IMM-2968: switch a running conversation onto the owner's own Claude
// subscription, through PUT .../model (the provider-switch path), with
// subscription_id.

func (rig *convAPIRig) switchToSubscription(t *testing.T, id, sub, model string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.switchBody(t, id, map[string]string{"subscription_id": sub, "model": model})
}

func (rig *convAPIRig) switchBody(t *testing.T, id string, body map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	return rig.do(t, http.MethodPut, convPath(ConversationModelPath, rig.project, id), string(b))
}

// idleOnProvider is a conversation on the rig's provider that has had a turn
// and ended between turns (idle).
func idleOnProvider(t *testing.T, rig *convAPIRig) Conversation {
	t.Helper()
	c := rig.create(t, "my name is Ada")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	return c
}

// TestSwitchToSubscription: the owner of an idle conversation switches it onto
// their subscription. The row is a subscription session in every respect, the
// next message relaunches through the subscription plan (mount, no key, only
// Anthropic's addresses) on the same SDK session (the history), the change is
// audited and noticed, and it cannot be switched back.
func TestSwitchToSubscription(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	rig.api.WithProjectSecrets(func(context.Context, pgtype.UUID) (map[string]string, error) {
		return map[string]string{"ANTHROPIC_API_KEY": "sk-project", "KEEP": "1"}, nil
	})
	c := idleOnProvider(t, rig)
	first := rig.launcher.all()[0]

	rec := rig.switchToSubscription(t, c.ID, subMine, "opus")
	if rec.Code != http.StatusOK {
		t.Fatalf("switch = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	got := out.Body.Conversation
	if got.SubscriptionID == nil || *got.SubscriptionID != subMine || got.ProviderID != nil || got.ProviderName != SubscriptionProviderName || got.Model != "opus" {
		t.Fatalf("answered %+v, want a subscription session on opus", got)
	}
	row := rig.storedRow(c.ID)
	if !isSubscriptionSession(row) || row.ProviderID.Valid || row.Model != "opus" {
		t.Fatalf("stored row %+v is not a subscription session", row)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d launches after the switch, want the relaunch left to the next message", n)
	}
	if audits := rig.modelAuditSubjects(); len(audits) != 1 || !strings.Contains(audits[0], "to "+SubscriptionProviderName+"/opus") {
		t.Errorf("audits = %v, want one naming the subscription", audits)
	}
	if notices := rig.modelNotices(t, c.ID); len(notices) != 1 || !strings.Contains(notices[0], SubscriptionProviderName+"/opus") {
		t.Errorf("notices = %v", notices)
	}

	// The next message launches through the subscription plan.
	if rec := rig.send(t, c.ID, "what is my name?"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	waitUntil(t, "relaunched", func() bool { return len(rig.launcher.all()) == 2 })
	spec := rig.launcher.all()[1].spec
	if spec.SubscriptionID != subMine {
		t.Errorf("spec.SubscriptionID = %q, want %q", spec.SubscriptionID, subMine)
	}
	if spec.Env["CLAUDE_SECURESTORAGE_CONFIG_DIR"] != runtime.AuthMountPath || spec.Env["HUDDLE_PROVIDER"] != "subscription" || spec.Env["HUDDLE_MODEL"] != "opus" {
		t.Errorf("launch env = %v", envNames(spec.Env))
	}
	for _, k := range forbiddenEnv {
		if v, ok := spec.Env[k]; ok {
			t.Errorf("the switched launch carries %s=%q", k, v)
		}
	}
	if spec.Env["KEEP"] != "1" {
		t.Error("an ordinary project secret was dropped")
	}
	want := []runtime.Endpoint{{CIDR: "160.79.104.10/32", Port: 443}, {CIDR: "2607:6bc0::10/128", Port: 443}}
	if !reflect.DeepEqual(spec.ProviderEgress, want) {
		t.Errorf("provider egress = %v, want Anthropic's addresses only %v", spec.ProviderEgress, want)
	}
	if a, b := first.spec.Env[SessionIDEnv], spec.Env[SessionIDEnv]; a == "" || a != b {
		t.Errorf("SDK session id %q then %q: the switch must keep the history", a, b)
	}
	rig.waitTurns(t, c.ID, 2)

	// Switching back to a provider stays refused, and a repeat of the switch
	// (or another subscription) is refused the same way.
	rig.endIdle(t, c.ID, 0)
	for name, body := range map[string]map[string]string{
		"to a provider":           {"provider_id": rig.provider, "model": "claude-test"},
		"to a model alone":        {"model": "sonnet"},
		"to a subscription again": {"subscription_id": subMine, "model": "sonnet"},
	} {
		rec := rig.switchBody(t, c.ID, body)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "keeps its subscription") {
			t.Errorf("%s = %d %s, want 422", name, rec.Code, rec.Body)
		}
	}
	if row := rig.storedRow(c.ID); row.Model != "opus" || !isSubscriptionSession(row) {
		t.Errorf("a refused change moved the row: %+v", row)
	}
}

// TestSwitchToSubscriptionOnlyWithNoTurn: only running and queued carry a turn,
// and those are a 409; failed is no status a model change admits (409 too).
// Idle, interrupted and stopped switch.
func TestSwitchToSubscriptionOnlyWithNoTurn(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	c := rig.create(t, "work")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	id := mustUUID(t, c.ID)
	setStatus := func(status string) {
		rig.db.mu.Lock()
		row := rig.db.convs[id]
		row.Status = status
		rig.db.convs[id] = row
		rig.db.mu.Unlock()
	}
	for _, status := range []string{SessionRunning, SessionQueued, SessionFailed} {
		setStatus(status)
		rec := rig.switchToSubscription(t, c.ID, subMine, "sonnet")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no turn is running") {
			t.Errorf("switch while %s = %d %s, want 409", status, rec.Code, rec.Body)
		}
		if isSubscriptionSession(rig.storedRow(c.ID)) {
			t.Errorf("a conversation %s was switched", status)
		}
	}
	for _, status := range []string{SessionStopped, SessionInterrupted} {
		setStatus(status)
		if rec := rig.switchToSubscription(t, c.ID, subMine, "sonnet"); rec.Code != http.StatusOK {
			t.Fatalf("switch while %s = %d %s, want 200", status, rec.Code, rec.Body)
		}
		if !isSubscriptionSession(rig.storedRow(c.ID)) {
			t.Errorf("a %s conversation was not switched", status)
		}
		rig.db.mu.Lock()
		row := rig.db.convs[id]
		row.SubscriptionID, row.ProviderID, row.ProviderName, row.Model = pgtype.UUID{}, mustUUID(t, rig.provider), "Claude", "claude-test"
		rig.db.convs[id] = row
		rig.db.mu.Unlock()
	}
}

// TestSwitchStatusIsReReadBeforeTheRestart: a turn that began after the first
// read (the row the checks saw was idle) is a 409 and is not stopped.
func TestSwitchStatusIsReReadBeforeTheRestart(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	c := rig.create(t, "work")
	rig.waitTurns(t, c.ID, 1)
	if rig.api.runner.activeSession(c.ID) == nil {
		t.Fatal("no live run")
	}
	id := mustUUID(t, c.ID)
	rig.db.mu.Lock()
	row := rig.db.convs[id]
	row.Status = SessionRunning
	rig.db.convs[id] = row
	rig.db.mu.Unlock()
	idleRow := row
	idleRow.Status = SessionIdle
	in := &ChangeModelInput{ProjectID: rig.project, SessionID: c.ID}
	in.Body.SubscriptionID, in.Body.Model = subMine, "sonnet"
	p, err := rig.api.planSubscription(LabHarnessClaude, subMine, testSub, "sonnet")
	if err != nil {
		t.Fatal(err)
	}
	p.subscription = subMine
	_, err = rig.api.changeModelRestart(context.Background(), idleRow, p, testSub, in)
	if err == nil || !strings.Contains(err.Error(), "a turn started since") {
		t.Fatalf("restart over a running row = %v, want the 409", err)
	}
	if rig.api.runner.activeSession(c.ID) == nil {
		t.Error("the run was stopped by a switch that must have been refused")
	}
}

// TestSwitchOnlyFromAnAnthropicProvider: a session whose provider is not an
// Anthropic API-key one (or was deleted) is 422 and unchanged.
func TestSwitchOnlyFromAnAnthropicProvider(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	c := idleOnProvider(t, rig)
	id := mustUUID(t, c.ID)
	provID := mustUUID(t, rig.provider)
	for _, kind := range []ProviderKind{KindOllama, "openai_compatible", "litellm", "deepseek"} {
		rig.db.mu.Lock()
		rig.db.choices[0].Kind = string(kind)
		rig.db.mu.Unlock()
		rec := rig.switchToSubscription(t, c.ID, subMine, "sonnet")
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Only a session on an Anthropic provider can move to your subscription") {
			t.Errorf("switch from %s = %d %s, want 422", kind, rec.Code, rec.Body)
		}
		if isSubscriptionSession(rig.storedRow(c.ID)) {
			t.Errorf("a %s session was switched", kind)
		}
	}
	// A provider since deleted.
	rig.db.mu.Lock()
	rig.db.choices[0].Kind = string(KindAnthropicAPIKey)
	row := rig.db.convs[id]
	row.ProviderID = pgtype.UUID{}
	rig.db.convs[id] = row
	rig.db.mu.Unlock()
	if rec := rig.switchToSubscription(t, c.ID, subMine, "sonnet"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("switch from a deleted provider = %d %s, want 422", rec.Code, rec.Body)
	}
	// And the Anthropic one switches.
	rig.db.mu.Lock()
	row.ProviderID = provID
	rig.db.convs[id] = row
	rig.db.mu.Unlock()
	if rec := rig.switchToSubscription(t, c.ID, subMine, "sonnet"); rec.Code != http.StatusOK {
		t.Errorf("switch from an Anthropic provider = %d %s, want 200", rec.Code, rec.Body)
	}
}

// TestSwitchToSubscriptionOwnerOnly: another user, a participant and a project
// token are refused, and nothing is written.
func TestSwitchToSubscriptionOwnerOnly(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	c := idleOnProvider(t, rig)
	id := mustUUID(t, c.ID)
	path := convPath(ConversationModelPath, rig.project, c.ID)
	body := `{"subscription_id":"` + subMine + `","model":"sonnet"}`

	// A joined participant (not the owner) is 403.
	const otherSession = "00000000000000000000000000000000000000000000000000000000000000f3"
	rig.sessions.mu.Lock()
	rig.sessions.data[otherSession] = map[string]string{sessionSub: "someone-joined", sessionName: "Other"}
	rig.sessions.ttl[otherSession] = SessionTTL
	rig.sessions.mu.Unlock()
	rig.db.setParticipant(sqlc.SessionParticipant{SessionID: id, UserID: "someone-joined", Role: "member", State: ParticipantJoined})
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: otherSession})
	rec := httptest.NewRecorder()
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "only the owner") {
		t.Errorf("a participant's switch = %d %s, want 403 from the owner check", rec.Code, rec.Body)
	}
	// A participant naming the participant's OWN subscription is refused too:
	// the conversation is not theirs to move.
	if isSubscriptionSession(rig.storedRow(c.ID)) {
		t.Fatal("a participant switched the conversation")
	}

	// A user who is no participant at all cannot reach it.
	const strangerSession = "00000000000000000000000000000000000000000000000000000000000000f4"
	rig.sessions.mu.Lock()
	rig.sessions.data[strangerSession] = map[string]string{sessionSub: "a-stranger", sessionName: "Stranger"}
	rig.sessions.ttl[strangerSession] = SessionTTL
	rig.sessions.mu.Unlock()
	req = httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: strangerSession})
	rec = httptest.NewRecorder()
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("a stranger's switch = %d %s, want 403 or 404", rec.Code, rec.Body)
	}

	// A project token, over the route.
	tok := rig.mint(t, rig.project, "ci")
	rec = rig.doBearer(t, "Bearer "+tok, false, http.MethodPut, path, body)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("a token's switch = %d %s, want 403 or 404", rec.Code, rec.Body)
	}

	// And the check itself, which a token that owns its own conversation
	// reaches: by "token:..." is refused whoever created the row.
	row := rig.db.convs[id]
	row.CreatedBy = "token:ci"
	in := &ChangeModelInput{}
	in.Body.SubscriptionID, in.Body.Model = subMine, "sonnet"
	project, err := rig.api.project(context.Background(), rig.project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.subscriptionSwitchPlan(context.Background(), row, project, "token:ci", in); err == nil || !strings.Contains(err.Error(), "only the owner") {
		t.Errorf("a token owner's switch = %v, want the owner refusal", err)
	}
	if isSubscriptionSession(rig.storedRow(c.ID)) {
		t.Error("a refused switch wrote the row")
	}
}

// TestSwitchToSubscriptionRefusals: the choice's own checks, the same as a
// create's: a subscription of another user's is 404, one not signed in 409, a
// provider with it or no model or a non-subscription model 422, and a project
// whose providers exclude Anthropic 409.
func TestSwitchToSubscriptionRefusals(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	c := idleOnProvider(t, rig)
	for _, tc := range []struct {
		name string
		body map[string]string
		code int
		want string
	}{
		{"another user's", map[string]string{"subscription_id": subOther, "model": "sonnet"}, http.StatusNotFound, "no such subscription"},
		{"inactive", map[string]string{"subscription_id": subOff, "model": "sonnet"}, http.StatusConflict, "sign in again"},
		{"no model", map[string]string{"subscription_id": subMine}, http.StatusUnprocessableEntity, "model is required"},
		{"a model outside the list", map[string]string{"subscription_id": subMine, "model": "claude-sonnet-4-5"}, http.StatusUnprocessableEntity, "must be one of"},
		{"a non-Claude model", map[string]string{"subscription_id": subMine, "model": "gpt-5"}, http.StatusUnprocessableEntity, "must be one of"},
		{"with a provider", map[string]string{"subscription_id": subMine, "model": "sonnet", "provider_id": rig.provider}, http.StatusUnprocessableEntity, "not both"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := rig.switchBody(t, c.ID, tc.body)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("switch = %d %s, want %d containing %q", rec.Code, rec.Body, tc.code, tc.want)
			}
			if isSubscriptionSession(rig.storedRow(c.ID)) {
				t.Error("a refused switch wrote the row")
			}
		})
	}

	// A project that only allows other providers refuses it (409).
	pid := mustUUID(t, rig.project)
	rig.db.mu.Lock()
	p := rig.db.projects[pid]
	p.RestrictProviders = true
	rig.db.projects[pid] = p
	local := mustUUID(t, "66666666-6666-4666-8666-666666666666")
	rig.db.choices = append(rig.db.choices, sqlc.ListProviderChoicesRow{ID: local, Name: "Local", Kind: string(KindOllama)})
	rig.db.providers[pid] = []sqlc.ProjectProvider{{ProjectID: pid, ProviderID: local}}
	rig.db.mu.Unlock()
	rec := rig.switchToSubscription(t, c.ID, subMine, "sonnet")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "none of them is Anthropic") {
		t.Errorf("switch in a restricted project = %d %s, want 409", rec.Code, rec.Body)
	}
	if isSubscriptionSession(rig.storedRow(c.ID)) {
		t.Error("a restricted project's switch wrote the row")
	}
}

// TestSwitchToSubscriptionRestartsALiveIdleSession: an idle conversation whose
// harness is still up is stopped and reopened by the same request, as a model
// change does, and then launches on the subscription.
func TestSwitchToSubscriptionRestartsALiveIdleSession(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	c := rig.create(t, "my name is Ada")
	rig.waitTurns(t, c.ID, 1)
	// waitTurns sees the live status; the switch plan reads the stored row,
	// which lags by up to one flush.
	waitUntil(t, "the stored status is idle", func() bool { return rig.storedRow(c.ID).Status == SessionIdle })
	first := rig.launcher.all()[0]
	if rig.api.runner.activeSession(c.ID) == nil {
		t.Fatal("no live run to switch")
	}
	rec := rig.switchToSubscription(t, c.ID, subMine, "haiku")
	if rec.Code != http.StatusOK {
		t.Fatalf("switch = %d: %s", rec.Code, rec.Body)
	}
	first.mu.Lock()
	stops := first.stops
	first.mu.Unlock()
	if stops == 0 || rig.api.runner.activeSession(c.ID) != nil {
		t.Errorf("stops %d, run still live %v: the harness was not restarted", stops, rig.api.runner.activeSession(c.ID) != nil)
	}
	if row := rig.storedRow(c.ID); !isSubscriptionSession(row) || keepsPermissionMode(row.Summary) != SessionEndRestart {
		t.Errorf("stored %+v, want a subscription session reopened with end_reason restart", row)
	}
}
