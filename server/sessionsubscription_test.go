package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/runtime/kube"
	"github.com/andrewmyhre/huddle/volumes"
)

// Sessions on a Claude subscription (IMM-2958).

const (
	subMine  = "5d0c7a1e-1c2b-4a52-8a43-aa1d2e7c9b77"
	subOther = "9a1b7a1e-1c2b-4a52-8a43-aa1d2e7c9b88"
	subOff   = "7e3c7a1e-1c2b-4a52-8a43-aa1d2e7c9b99"
)

// fakeSubs is the subscription registry: id to owner and status.
type fakeSubs struct {
	mu        sync.Mutex
	owner     map[string]string
	status    map[string]string
	signedOut []string
	opened    int
	// lastLogin is when a subscription last signed in; markErr fails the next
	// that many MarkSignedOutSince calls.
	lastLogin map[string]time.Time
	markErr   int
}

func newFakeSubs() *fakeSubs {
	return &fakeSubs{
		owner:  map[string]string{subMine: testSub, subOther: "someone-else", subOff: testSub},
		status: map[string]string{subMine: SubscriptionActive, subOther: SubscriptionActive, subOff: SubscriptionSignedOut},
	}
}

func (f *fakeSubs) OpenSubscription(_ context.Context, owner, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if o, ok := f.owner[id]; !ok || o != owner {
		return "", ErrNoSubscription
	}
	if f.status[id] != SubscriptionActive {
		return "", ErrSubscriptionNotActive
	}
	f.opened++
	return "claude-auth-" + id, nil
}

func (f *fakeSubs) MarkSignedOutSince(_ context.Context, owner, id string, since time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.markErr > 0 {
		f.markErr--
		return false, errors.New("store down")
	}
	if f.owner[id] != owner {
		return false, ErrNoSubscription
	}
	if f.status[id] != SubscriptionActive || f.lastLogin[id].After(since) {
		return false, nil
	}
	f.status[id] = SubscriptionSignedOut
	f.signedOut = append(f.signedOut, owner+"/"+id)
	return true, nil
}

// subRig is a session API rig with a subscription registry wired, as Serve
// wires it (WithSubscriptions over the planner's planSubscription).
func newSubRig(t *testing.T) (*convAPIRig, *fakeSubs) {
	t.Helper()
	rig := newConvAPIRig(t, nil)
	subs := newFakeSubs()
	planner := &HarnessPlanner{harnesses: map[string]LabHarness{LabHarnessClaude: {Image: "registry.invalid/harness:1"}}}
	rig.api.planSubscription = func(harness, sub, owner, model string) (labPlan, error) {
		return planner.planSubscription(LabConfig{Harness: harness, Model: model}, sub, owner)
	}
	rig.api.WithSubscriptions(subs)
	// The rig's provider is an Anthropic one (IMM-2968: only such a session may switch).
	rig.db.mu.Lock()
	for i := range rig.db.choices {
		rig.db.choices[i].Kind = string(KindAnthropicAPIKey)
	}
	rig.db.mu.Unlock()
	// Per-launch egress on, as the operator's setting does: the CLI's two hosts
	// resolve through the same LaunchEgress as a provider's address.
	res := &subResolver{answers: map[string][]netip.Addr{
		"api.anthropic.com":   {netip.MustParseAddr("160.79.104.10"), netip.MustParseAddr("2607:6bc0::10")},
		"platform.claude.com": {netip.MustParseAddr("160.79.104.10"), netip.MustParseAddr("2607:6bc0::10")},
	}}
	rig.resolver = res
	planner.providers = (&ProviderAPI{}).WithLaunchEgress(&LaunchEgress{Resolver: res})
	rig.api.withEgress = planner.forLaunch
	return rig, subs
}

// subResolver answers by host.
type subResolver struct {
	mu      sync.Mutex
	answers map[string][]netip.Addr
	asked   []string
}

func (r *subResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, host)
	if a, ok := r.answers[host]; ok {
		return a, nil
	}
	return nil, errors.New("no such host")
}

func subCreateBody(extra map[string]string) string {
	m := map[string]string{"message": "hello", "title": "On my plan"}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func (rig *convAPIRig) createOnSubscription(t *testing.T, sub, model string) (*subHTTPResult, Conversation) {
	t.Helper()
	body := map[string]string{"subscription_id": sub}
	if model != "" {
		body["model"] = model
	}
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), subCreateBody(body))
	res := &subHTTPResult{code: rec.Code, body: rec.Body.String()}
	var out ConversationCreatedOutput
	if rec.Code == http.StatusCreated {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
	}
	return res, out.Body.Conversation
}

type subHTTPResult struct {
	code int
	body string
}

// forbiddenEnv are the variables that would take precedence over a login.
var forbiddenEnv = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"}

func envNames(env map[string]string) []string {
	var out []string
	for k := range env {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestSubscriptionEnvHasNoKey: the planned env is the mount, the provider and
// the model, and no variable that would take precedence over the login. A
// model that is not a Claude model is refused.
func TestSubscriptionEnvHasNoKey(t *testing.T) {
	t.Parallel()
	env, err := SubscriptionEnv("sonnet")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"CLAUDE_SECURESTORAGE_CONFIG_DIR": runtime.AuthMountPath,
		"HUDDLE_MODEL":                    "sonnet",
		"HUDDLE_PROVIDER":                 "subscription",
	}
	if len(env) != len(want) {
		t.Errorf("env = %v, want exactly %v", envNames(env), want)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("env[%s] = %q, want %q", k, env[k], v)
		}
	}
	for _, k := range forbiddenEnv {
		if _, ok := env[k]; ok {
			t.Errorf("the subscription env sets %s", k)
		}
	}
	for _, m := range []string{"claude-sonnet-4-5", "opus", "haiku[1m]", "claude-opus-5-5[1m]"} {
		if _, err := SubscriptionEnv(m); err != nil {
			t.Errorf("model %q refused: %v", m, err)
		}
	}
	for _, m := range []string{"", "gpt-5", "qwen38-27b-general", "claude-", "sonnet; rm", "../opus"} {
		if _, err := SubscriptionEnv(m); err == nil {
			t.Errorf("model %q accepted", m)
		}
	}
}

// TestPlanSubscriptionPlansTheMount: the plan through the real planner has
// the synthetic provider, no credential and the env above, and an unknown
// harness is refused.
func TestPlanSubscriptionPlansTheMount(t *testing.T) {
	t.Parallel()
	l := &HarnessPlanner{harnesses: map[string]LabHarness{LabHarnessClaude: {Image: "img"}}}
	p, err := l.planSubscription(LabConfig{Harness: LabHarnessClaude, Model: " opus "}, subMine, testSub)
	if err != nil {
		t.Fatal(err)
	}
	if p.subscription != subMine || p.subscriptionOwner != testSub || p.cfg.Model != "opus" || p.secret != nil {
		t.Errorf("plan = %+v", p)
	}
	if p.provider.ID.Valid || p.provider.Name != SubscriptionProviderName || ProviderKind(p.provider.Kind) != KindClaudeSubscription {
		t.Errorf("provider = %+v, want the synthetic one", p.provider)
	}
	for _, k := range forbiddenEnv {
		if _, ok := p.env[k]; ok {
			t.Errorf("plan env sets %s", k)
		}
	}
	if p.env["CLAUDE_SECURESTORAGE_CONFIG_DIR"] != runtime.AuthMountPath || p.env["HUDDLE_PROVIDER"] != "subscription" || p.env["HUDDLE_MODEL"] != "opus" {
		t.Errorf("plan env = %v", p.env)
	}
	if _, err := l.planSubscription(LabConfig{Harness: "other", Model: "opus"}, subMine, testSub); err == nil {
		t.Error("an unknown harness was planned")
	}
	if _, err := l.planSubscription(LabConfig{Harness: LabHarnessClaude, Model: "gpt-5"}, subMine, testSub); err == nil {
		t.Error("a non-Claude model was planned")
	}
}

// TestCreateOnSubscription: a create on the owner's active subscription
// launches with the mount and no API key (even with a project secret that
// names one), records the subscription on the session with no provider, and
// forces the internet rule the CLI needs.
func TestCreateOnSubscription(t *testing.T) {
	t.Parallel()
	rig, subs := newSubRig(t)
	rig.api.WithProjectSecrets(func(context.Context, pgtype.UUID) (map[string]string, error) {
		return map[string]string{
			"ANTHROPIC_API_KEY": "sk-from-a-project-secret", "ANTHROPIC_BASE_URL": "https://elsewhere.invalid",
			"CLAUDE_CODE_OAUTH_TOKEN": "tok", "ANTHROPIC_AUTH_TOKEN": "tok2", "MY_SECRET": "kept",
		}, nil
	})
	res, c := rig.createOnSubscription(t, subMine, "sonnet")
	if res.code != http.StatusCreated {
		t.Fatalf("create = %d: %s", res.code, res.body)
	}
	if c.SubscriptionID == nil || *c.SubscriptionID != subMine || c.ProviderID != nil || c.ProviderName != SubscriptionProviderName || c.Model != "sonnet" {
		t.Errorf("conversation = %+v", c)
	}
	waitUntil(t, "launched", func() bool { return len(rig.launcher.all()) == 1 })
	spec := rig.launcher.all()[0].spec
	for _, k := range forbiddenEnv {
		if v, ok := spec.Env[k]; ok {
			t.Errorf("the launch env carries %s=%q", k, v)
		}
	}
	if spec.Env["MY_SECRET"] != "kept" {
		t.Error("an ordinary project secret was dropped with the forbidden ones")
	}
	if spec.Env["CLAUDE_SECURESTORAGE_CONFIG_DIR"] != runtime.AuthMountPath || spec.Env["HUDDLE_PROVIDER"] != "subscription" || spec.Env["HUDDLE_MODEL"] != "sonnet" {
		t.Errorf("launch env = %v", envNames(spec.Env))
	}
	if spec.SubscriptionID != subMine {
		t.Errorf("spec.SubscriptionID = %q, want %q", spec.SubscriptionID, subMine)
	}
	if spec.InternetEgress {
		t.Error("a launch on a subscription got the internet rule though the project's toggle is off")
	}
	want := []runtime.Endpoint{{CIDR: "160.79.104.10/32", Port: 443}, {CIDR: "2607:6bc0::10/128", Port: 443}}
	if !reflect.DeepEqual(spec.ProviderEgress, want) {
		t.Errorf("provider egress = %v, want the Anthropic hosts' addresses %v", spec.ProviderEgress, want)
	}
	rig.resolver.mu.Lock()
	asked := slices.Clone(rig.resolver.asked)
	rig.resolver.mu.Unlock()
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"api.anthropic.com", "platform.claude.com"}) {
		t.Errorf("hosts resolved = %v, want exactly the CLI's two", asked)
	}
	subs.mu.Lock()
	defer subs.mu.Unlock()
	if subs.opened != 1 {
		t.Errorf("the subscription was opened %d times, want 1", subs.opened)
	}
}

// TestCreateOnSubscriptionRefusals: the choice's rules. Another user's id is
// 404 (as an unknown one is), a subscription that is not signed in is 409, a
// provider with it or no model is 422, and a server with no registry is 503.
func TestCreateOnSubscriptionRefusals(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	unknown := "11111111-2222-4333-8444-555555555555"
	for _, tc := range []struct {
		name, sub, model string
		extra            map[string]string
		code             int
		want             string
	}{
		{"another user's", subOther, "sonnet", nil, http.StatusNotFound, "no such subscription"},
		{"unknown", unknown, "sonnet", nil, http.StatusNotFound, "no such subscription"},
		{"not a uuid", "mine", "sonnet", nil, http.StatusUnprocessableEntity, ""},
		{"signed out", subOff, "sonnet", nil, http.StatusConflict, "sign in again"},
		{"no model", subMine, "", nil, http.StatusUnprocessableEntity, "model is required"},
		{"a non-Claude model", subMine, "gpt-5", nil, http.StatusUnprocessableEntity, "Claude model"},
		{"with a provider", subMine, "sonnet", map[string]string{"provider_id": rig.provider}, http.StatusUnprocessableEntity, "not both"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]string{"subscription_id": tc.sub}
			if tc.model != "" {
				body["model"] = tc.model
			}
			for k, v := range tc.extra {
				body[k] = v
			}
			rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), subCreateBody(body))
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("create = %d %s, want %d containing %q", rec.Code, rec.Body, tc.code, tc.want)
			}
		})
	}
	rig.db.mu.Lock()
	n := len(rig.db.convs)
	rig.db.mu.Unlock()
	if n != 0 {
		t.Errorf("%d sessions were stored by refused creates", n)
	}
	// A server with no registry wired refuses rather than falling back to a provider.
	off := newConvAPIRig(t, nil)
	rec := off.do(t, http.MethodPost, convPath(ConversationsPath, off.project, ""), subCreateBody(map[string]string{"subscription_id": subMine, "model": "sonnet"}))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("create with no registry = %d %s, want 503", rec.Code, rec.Body)
	}
}

// TestResumeOnSubscription: a resume opens the subscription again for its
// owner. Signed out since: 409 that says to sign in. Deleted since: 409 that
// says so (the row keeps no subscription id, only the provider name). Another
// user resuming: 403. Never a fall back to a provider.
func TestResumeOnSubscription(t *testing.T) {
	t.Parallel()
	rig, subs := newSubRig(t)
	res, c := rig.createOnSubscription(t, subMine, "sonnet")
	if res.code != http.StatusCreated {
		t.Fatalf("create = %d: %s", res.code, res.body)
	}
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)

	// Signed out since the last launch.
	subs.mu.Lock()
	subs.status[subMine] = SubscriptionSignedOut
	subs.mu.Unlock()
	rec := rig.send(t, c.ID, "again")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "sign in again") {
		t.Fatalf("resume on a signed-out subscription = %d %s, want 409 sign in again", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d launches, want the first only", n)
	}

	// Signed in again: resumes, with the mount and no key.
	subs.mu.Lock()
	subs.status[subMine] = SubscriptionActive
	subs.mu.Unlock()
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d %s", rec.Code, rec.Body)
	}
	waitUntil(t, "relaunched", func() bool { return len(rig.launcher.all()) == 2 })
	spec := rig.launcher.all()[1].spec
	if spec.SubscriptionID != subMine || spec.Env["CLAUDE_SECURESTORAGE_CONFIG_DIR"] != runtime.AuthMountPath {
		t.Errorf("resumed spec = %+v", spec)
	}
	for _, k := range forbiddenEnv {
		if _, ok := spec.Env[k]; ok {
			t.Errorf("the resumed env carries %s", k)
		}
	}
	rig.waitTurns(t, c.ID, 2)
	rig.endIdle(t, c.ID, 0)

	// Deleted since (ON DELETE SET NULL).
	id, _ := parseUUID(c.ID)
	rig.db.mu.Lock()
	row := rig.db.convs[id]
	row.SubscriptionID = pgtype.UUID{}
	rig.db.convs[id] = row
	rig.db.mu.Unlock()
	rec = rig.send(t, c.ID, "once more")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "provider has been deleted (or its Claude subscription)") {
		t.Fatalf("resume after the subscription was deleted = %d %s, want 409 naming the subscription", rec.Code, rec.Body)
	}
}

// TestSubscriptionSessionsKeepTheirModel: a model or provider change, and a
// temperature, are refused for a conversation on a subscription.
func TestSubscriptionSessionsKeepTheirModel(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	_, c := rig.createOnSubscription(t, subMine, "sonnet")
	rig.waitTurns(t, c.ID, 1)
	rec := rig.do(t, http.MethodPut, convPath(ConversationModelPath, rig.project, c.ID), `{"provider_id":"`+rig.provider+`","model":"claude-test"}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "keeps its subscription") {
		t.Errorf("change model = %d %s, want 422", rec.Code, rec.Body)
	}
	if _, err := redirectChoice(sqlc.Session{SubscriptionID: mustUUID(t, subMine)}, "", "opus"); err == nil {
		t.Error("a redirect of a subscription session was accepted")
	}
	if err := rig.api.checkMessageTemperature(context.Background(), sqlc.Session{SubscriptionID: mustUUID(t, subMine)}, floatPtr(0.5)); err == nil {
		t.Error("a temperature on a subscription session was accepted")
	}
}

func floatPtr(f float64) *float64 { return &f }

// TestOnlyTheOwnerResumesAndSends: a participant cannot message a
// conversation on the owner's subscription until the owner shares it, and only
// the owner resumes it either way (the server's own resume of queued messages,
// by "", is not a person).
func TestOnlyTheOwnerResumesAndSends(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	_, c := rig.createOnSubscription(t, subMine, "sonnet")
	rig.waitTurns(t, c.ID, 1)
	id := mustUUID(t, c.ID)
	other := "someone-joined"
	rig.db.setParticipant(sqlc.SessionParticipant{SessionID: id, UserID: other, Role: "member", State: ParticipantJoined})
	ctx := noteRequestSession(context.Background(), &Session{UserID: other})
	row := rig.db.convs[id]

	// The gate itself.
	if err := rig.api.checkSubscriptionSend(ctx, row, other); err == nil || !strings.Contains(err.Error(), "only the owner can message it") {
		t.Errorf("a participant's send = %v, want refused", err)
	}
	if err := rig.api.checkSubscriptionSend(ctx, row, testSub); err != nil {
		t.Errorf("the owner's send = %v", err)
	}
	// Through the route.
	in := &SendConversationMessageInput{ProjectID: rig.project, SessionID: c.ID}
	in.Body.Message = "can I use this?"
	if _, err := rig.api.sendMessage(ctx, in); err == nil || !strings.Contains(err.Error(), "only the owner can message it") {
		t.Errorf("sendMessage by a participant = %v, want the subscription gate", err)
	}
	// A session on a provider is not gated.
	plain := rig.create(t, "plain")
	pid := mustUUID(t, plain.ID)
	if err := rig.api.checkSubscriptionSend(ctx, rig.db.convs[pid], other); err != nil {
		t.Errorf("a provider session was gated: %v", err)
	}

	// A project token is refused even once shared (checked below as well).
	if err := rig.api.checkSubscriptionSend(ctx, row, "token:ci"); err == nil || !strings.Contains(err.Error(), "project token") {
		t.Errorf("a token's send = %v, want refused", err)
	}

	// The owner's opt-in lets them message it.
	rig.db.mu.Lock()
	rig.db.shares = map[pgtype.UUID]sqlc.SessionSubscriptionShare{id: {SessionID: id, SharedBy: testSub}}
	rig.db.mu.Unlock()
	if err := rig.api.checkSubscriptionSend(ctx, row, other); err != nil {
		t.Errorf("a participant's send after the owner shared it = %v", err)
	}
	if err := rig.api.checkSubscriptionSend(ctx, row, "token:ci"); err == nil {
		t.Error("a project token could message a shared subscription conversation")
	}

	// The resume itself refuses a participant, shared or not.
	rig.endIdle(t, c.ID, 0)
	idle := rig.db.convs[id]
	before := len(rig.launcher.all())
	if _, _, err := rig.api.resume(ctx, idle, "x", other, nil, nil, false, keyedSend{}); err == nil || !strings.Contains(err.Error(), "only the owner") {
		t.Errorf("resume by a participant = %v, want refused", err)
	}
	if n := len(rig.launcher.all()); n != before {
		t.Errorf("%d launches after a refused resume, want %d", n, before)
	}

	// Resume: owner only, shared or not; "" is the server.
	if err := checkSubscriptionResume(row, other); err == nil || !strings.Contains(err.Error(), "only the owner") {
		t.Errorf("a participant's resume = %v, want refused even when shared", err)
	}
	if err := checkSubscriptionResume(row, testSub); err != nil {
		t.Errorf("the owner's resume = %v", err)
	}
	if err := checkSubscriptionResume(row, ""); err != nil {
		t.Errorf("the server's resume = %v", err)
	}
	if err := checkSubscriptionResume(rig.db.convs[pid], other); err != nil {
		t.Errorf("a provider session's resume was gated: %v", err)
	}
}

// TestSubscriptionErrorsAreActedOn: a failed login marks the subscription
// signed out and says so once; a plan limit says so once with its reset time;
// a run on a provider is never touched.
func TestSubscriptionErrorsAreActedOn(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	mk := func(sub string) (*sessionRun, *fakeSubs) {
		subs := newFakeSubs()
		subs.lastLogin = map[string]time.Time{}
		c := newSessionRunner(newMemConvDB(), zap.NewNop())
		c.subscriptions = subs
		return &sessionRun{c: c, log: zap.NewNop(), subscription: sub, subscriptionOwner: testSub, scrub: newLabScrubber(), started: started}, subs
	}
	notices := func(r *sessionRun) []string {
		r.mu.Lock()
		defer r.mu.Unlock()
		var out []string
		for _, e := range r.pending {
			if e.kind == noticeEventKind {
				out = append(out, string(e.event))
			}
		}
		return out
	}
	pe := func(kind string, status int32, msg string) *harnessv1.ProviderError {
		return &harnessv1.ProviderError{Kind: kind, StatusCode: status, Message: msg}
	}

	// The SDK's authentication kind, and a specific CLI message, sign it out.
	for _, e := range []*harnessv1.ProviderError{
		pe("authentication_failed", 401, "x"),
		pe("authentication_error", 0, ""),
		pe("", 401, "OAuth token has expired. Please run /login"),
		pe("", 0, "OAuth token has been revoked"),
	} {
		r, subs := mk(subMine)
		r.noteSubscriptionError(e)
		r.noteSubscriptionError(e)
		if len(subs.signedOut) != 1 || subs.signedOut[0] != testSub+"/"+subMine || subs.status[subMine] != SubscriptionSignedOut {
			t.Errorf("%v: signed out = %v (status %s), want the owner's subscription once", e, subs.signedOut, subs.status[subMine])
		}
		if n := notices(r); len(n) != 1 || !strings.Contains(n[0], NoticeSubscriptionSignedOut) || !strings.Contains(n[0], "Sign in again") {
			t.Errorf("%v: notices = %v, want one sign-in-again notice", e, n)
		}
	}

	// A bare 401, "/login" in some text, and ordinary errors do not.
	for _, e := range []*harnessv1.ProviderError{
		pe("", 401, "unauthorized"),
		pe("invalid_request", 401, "nope"),
		pe("", 0, "the file says: run /login to continue"),
		pe("server_error", 500, "overloaded"),
	} {
		r, subs := mk(subMine)
		r.noteSubscriptionError(e)
		if len(subs.signedOut) != 0 || len(notices(r)) != 0 {
			t.Errorf("%v signed the subscription out (%v) or raised %v", e, subs.signedOut, notices(r))
		}
	}

	// Signed in again since the run began: the error is about the old login.
	r, subs := mk(subMine)
	subs.lastLogin[subMine] = started.Add(time.Minute)
	r.noteSubscriptionError(pe("authentication_failed", 401, ""))
	if len(subs.signedOut) != 0 || len(notices(r)) != 0 || subs.status[subMine] != SubscriptionActive {
		t.Errorf("a login newer than the run was signed out: %v %v", subs.signedOut, notices(r))
	}
	// A login before the run began does not protect it.
	r, subs = mk(subMine)
	subs.lastLogin[subMine] = started.Add(-time.Minute)
	r.noteSubscriptionError(pe("authentication_failed", 401, ""))
	if len(subs.signedOut) != 1 {
		t.Errorf("a login older than the run stopped the mark: %v", subs.signedOut)
	}

	// A mark that fails is not counted as done: the next error tries again.
	r, subs = mk(subMine)
	subs.markErr = 1
	r.noteSubscriptionError(pe("authentication_failed", 401, ""))
	if len(subs.signedOut) != 0 || len(notices(r)) != 0 {
		t.Fatalf("a failed mark raised a notice: %v %v", subs.signedOut, notices(r))
	}
	r.noteSubscriptionError(pe("authentication_failed", 401, ""))
	if len(subs.signedOut) != 1 || len(notices(r)) != 1 {
		t.Errorf("the retry after a failed mark: signed out %v, notices %v, want one of each", subs.signedOut, notices(r))
	}

	// A plan limit says so once, with the reset time, and signs nothing out.
	r, subs = mk(subMine)
	r.noteSubscriptionError(pe("rate_limit", 429, "Claude AI usage limit reached|1767225600"))
	r.noteSubscriptionError(pe("rate_limit", 429, "again"))
	n := notices(r)
	if len(n) != 1 || !strings.Contains(n[0], "Subscription limit reached") || !strings.Contains(n[0], "2026-01-01 00:00 UTC") {
		t.Errorf("limit notices = %v, want one with the reset time", n)
	}
	if len(subs.signedOut) != 0 {
		t.Error("a plan limit signed the subscription out")
	}

	// A context or output limit is the request's, not the plan's.
	r, _ = mk(subMine)
	r.noteSubscriptionError(pe("", 429, "context limit reached"))
	r.noteSubscriptionError(pe("invalid_request", 400, "output token limit reached"))
	r.noteSubscriptionError(pe("", 400, "prompt is too long: max_tokens exceeded"))
	if n := notices(r); len(n) != 0 {
		t.Errorf("a request limit read as a plan limit: %v", n)
	}

	// A run on a provider is never touched.
	r, subs = mk("")
	r.noteSubscriptionError(pe("authentication_failed", 401, "bad key"))
	if len(subs.signedOut) != 0 || len(notices(r)) != 0 {
		t.Error("a provider run's error touched a subscription")
	}
}

func TestSubscriptionLimitParsing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind   string
		status int32
		msg    string
		hit    bool
		resets string
	}{
		{"", 0, "5-hour limit reached - resets 3pm (UTC)", true, "3pm (UTC)"},
		{"", 0, "context limit reached", false, ""},
		{"", 0, "Claude AI usage limit reached|1767225600", true, "2026-01-01 00:00 UTC"},
		{"rate_limit", 429, "slow down", true, ""},
		{"server_error", 500, "boom", false, ""},
	} {
		hit, resets := subscriptionLimitHit(tc.kind, tc.status, tc.msg)
		if hit != tc.hit || resets != tc.resets {
			t.Errorf("limit(%q) = %v %q, want %v %q", tc.msg, hit, resets, tc.hit, tc.resets)
		}
	}
	if got := subscriptionLimitText(""); got != "Subscription limit reached. Try again later." {
		t.Errorf("text = %q", got)
	}
	_ = time.Second
}

// TestStripSubscriptionEnvAtLaunch: launchSession removes what would win over
// the login, whichever source put it there.
func TestStripSubscriptionEnv(t *testing.T) {
	t.Parallel()
	env := map[string]string{"ANTHROPIC_API_KEY": "k", "ANTHROPIC_FOO": "x", "CLAUDE_CODE_OAUTH_TOKEN": "t", "CLAUDE_CODE_USE_BEDROCK": "1", "PATH": "/bin", "HUDDLE_MODEL": "m"}
	stripSubscriptionEnv(env)
	if len(env) != 2 || env["PATH"] == "" || env["HUDDLE_MODEL"] == "" {
		t.Errorf("env after strip = %v", env)
	}
}

// TestPlannedPodOfASubscriptionSession: the spec a real create plans (through
// planSubscription and launchSession), turned into a pod by the real Kubernetes
// driver, carries the huddle-go/subscription label and the claude-auth-<id>
// claim that admission's pod rule matches one to the other (the CEL harness,
// deploy_subscription_cel_test.go, evaluates that rule on the same pod shape),
// the credential store variable, and in its Secret none of the variables that
// would take precedence over the login.
func TestPlannedPodOfASubscriptionSession(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	rig.api.WithProjectSecrets(func(context.Context, pgtype.UUID) (map[string]string, error) {
		return map[string]string{"ANTHROPIC_API_KEY": "sk-project", "CLAUDE_CODE_OAUTH_TOKEN": "tok", "KEEP": "1"}, nil
	})
	res, _ := rig.createOnSubscription(t, subMine, "opus")
	if res.code != http.StatusCreated {
		t.Fatalf("create = %d: %s", res.code, res.body)
	}
	waitUntil(t, "launched", func() bool { return len(rig.launcher.all()) == 1 })
	spec := rig.launcher.all()[0].spec

	d, err := kube.New(kube.Options{
		Client: fake.NewClientset(), Namespace: "agents", ImageRepo: "registry.invalid/harness",
		Hub:       kube.HubPeer{Namespace: "hub", PodLabels: map[string]string{"app": "api"}, Port: 9090},
		Providers: []kube.Endpoint{{CIDR: "160.79.104.0/23", Port: 443}},
	})
	if err != nil {
		t.Fatal(err)
	}
	pod := d.Pod("launch-1", spec, runtime.DialInfo{Addr: "hub:9090", Token: "t"})
	if got := pod.Labels[kube.LoginLabel]; got != subMine {
		t.Errorf("pod label %s = %q, want %q", kube.LoginLabel, got, subMine)
	}
	var claims []string
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			claims = append(claims, v.PersistentVolumeClaim.ClaimName)
		}
	}
	if want := volumes.ClaudeAuthVolumeName(subMine); !slices.Contains(claims, want) {
		t.Errorf("pod claims = %v, want %s among them", claims, want)
	}
	var store string
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == "CLAUDE_SECURESTORAGE_CONFIG_DIR" {
			store = e.Value
		}
	}
	if store != runtime.AuthMountPath {
		t.Errorf("CLAUDE_SECURESTORAGE_CONFIG_DIR = %q, want %q", store, runtime.AuthMountPath)
	}
	sec := d.Secret("launch-1", spec, runtime.DialInfo{Addr: "hub:9090", Token: "t"})
	for _, k := range forbiddenEnv {
		if _, ok := sec.Data[k]; ok {
			t.Errorf("the pod's Secret holds %s", k)
		}
	}
	if string(sec.Data["KEEP"]) != "1" || string(sec.Data["HUDDLE_PROVIDER"]) != "subscription" {
		t.Errorf("the pod's Secret lost an ordinary variable: %v", sec.Data)
	}
}

// TestShareSubscriptionRoutes: the owner opts participants in and out of
// messaging a conversation on their subscription. Anyone else is 403 (a joined
// participant included), a conversation on a provider is 409, and the opt-in
// is what lifts the send gate.
func TestShareSubscriptionRoutes(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	_, c := rig.createOnSubscription(t, subMine, "sonnet")
	rig.waitTurns(t, c.ID, 1)
	id := mustUUID(t, c.ID)
	path := convPath(ConversationSubscriptionSharePath, rig.project, c.ID)

	shared := func() bool {
		_, err := rig.db.GetSessionSubscriptionShare(context.Background(), id)
		return err == nil
	}
	if shared() {
		t.Fatal("a new conversation is shared")
	}
	if rec := rig.do(t, http.MethodPut, path, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"shared":true`) || !shared() {
		t.Fatalf("share = %d %s (shared %v)", rec.Code, rec.Body, shared())
	}
	if rec := rig.do(t, http.MethodPut, path, ""); rec.Code != http.StatusOK {
		t.Errorf("a repeat share = %d, want 200 (idempotent)", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, path, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"shared":false`) || shared() {
		t.Fatalf("unshare = %d %s (shared %v)", rec.Code, rec.Body, shared())
	}

	// Another person, joined, is not the owner.
	const otherSession = "00000000000000000000000000000000000000000000000000000000000000f2"
	rig.sessions.mu.Lock()
	rig.sessions.data[otherSession] = map[string]string{sessionSub: "someone-joined", sessionName: "Other"}
	rig.sessions.ttl[otherSession] = SessionTTL
	rig.sessions.mu.Unlock()
	rig.db.setParticipant(sqlc.SessionParticipant{SessionID: id, UserID: "someone-joined", Role: "member", State: ParticipantJoined})
	req := httptest.NewRequest(http.MethodPut, path, nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: otherSession})
	rec := httptest.NewRecorder()
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || shared() {
		t.Errorf("a participant's share = %d %s (shared %v), want 403 and not shared", rec.Code, rec.Body, shared())
	}

	// A conversation on a provider has no subscription to share.
	plain := rig.create(t, "plain")
	if rec := rig.do(t, http.MethodPut, convPath(ConversationSubscriptionSharePath, rig.project, plain.ID), ""); rec.Code != http.StatusConflict {
		t.Errorf("share on a provider conversation = %d %s, want 409", rec.Code, rec.Body)
	}
}

// TestSubscriptionRespectsAProviderRestriction: a project with no restriction
// allows a subscription; one that restricts its providers to a list with no
// Anthropic provider in it refuses it (409, on a create and again on a resume);
// one whose list has an Anthropic provider allows it.
func TestSubscriptionRespectsAProviderRestriction(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	pid := mustUUID(t, rig.project)
	provID := mustUUID(t, rig.provider)
	restrict := func(kind string, listed bool) {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		p := rig.db.projects[pid]
		p.RestrictProviders = true
		rig.db.projects[pid] = p
		rig.db.choices = []sqlc.ListProviderChoicesRow{{ID: provID, Name: "Claude", Kind: kind}}
		rig.db.providers[pid] = nil
		if listed {
			rig.db.providers[pid] = []sqlc.ProjectProvider{{ProjectID: pid, ProviderID: provID}}
		}
	}
	// No restriction: allowed.
	res, c := rig.createOnSubscription(t, subMine, "sonnet")
	if res.code != http.StatusCreated {
		t.Fatalf("unrestricted create = %d %s", res.code, res.body)
	}
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)

	// Restricted to a local provider only: refused on create and on resume.
	restrict(string(KindOllama), true)
	res, _ = rig.createOnSubscription(t, subMine, "sonnet")
	if res.code != http.StatusConflict || !strings.Contains(res.body, "none of them is Anthropic") {
		t.Errorf("create under a restriction without Anthropic = %d %s, want 409", res.code, res.body)
	}
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "none of them is Anthropic") {
		t.Errorf("resume under a restriction without Anthropic = %d %s, want 409", rec.Code, rec.Body)
	}
	// Restricted to nothing at all: refused too.
	restrict(string(KindAnthropicAPIKey), false)
	if res, _ = rig.createOnSubscription(t, subMine, "sonnet"); res.code != http.StatusConflict {
		t.Errorf("create under an empty restriction = %d, want 409", res.code)
	}
	// Restricted to a list that has an Anthropic provider: allowed.
	restrict(string(KindAnthropicAPIKey), true)
	if res, _ = rig.createOnSubscription(t, subMine, "sonnet"); res.code != http.StatusCreated {
		t.Errorf("create under a restriction that admits Anthropic = %d %s", res.code, res.body)
	}
}

// TestIsSubscriptionSessionKeysOnTheColumn: the provider name is display text.
// A session whose name says "Claude subscription" but has no subscription id
// (a provider that happens to be so named, or a subscription since deleted) is
// not gated, and a session with the id is, whatever its name.
func TestIsSubscriptionSessionKeysOnTheColumn(t *testing.T) {
	t.Parallel()
	named := sqlc.Session{ProviderName: SubscriptionProviderName}
	if isSubscriptionSession(named) {
		t.Error("a session was taken for a subscription's by its provider name")
	}
	if err := checkSubscriptionResume(named, "someone-else"); err != nil {
		t.Errorf("a session with only the name was resume-gated: %v", err)
	}
	if !isSubscriptionSession(sqlc.Session{SubscriptionID: mustUUID(t, subMine), ProviderName: "Other"}) {
		t.Error("a session with the column was not taken for a subscription's")
	}
}
