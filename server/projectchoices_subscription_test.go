package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The caller's own subscriptions among a project's launch choices, and the
// personal default (IMM-2959).

// subRow is one registered subscription as the registry stores it.
func subRow(t *testing.T, id, owner, name, status string, def bool) sqlc.UserClaudeSubscription {
	t.Helper()
	r := sqlc.UserClaudeSubscription{ID: mustUUID(t, id), OwnerUserID: owner, Status: status, IsDefault: def,
		AccountEmail: pgtype.Text{String: "private-" + id[:4] + "@example.com", Valid: true}, AccountOrg: pgtype.Text{String: "Secret Org", Valid: true}}
	if name != "" {
		r.Name = pgtype.Text{String: name, Valid: true}
	}
	return r
}

// withSubscriptions registers rows and the caller's launch-on-subscription setting.
func (rig *convAPIRig) withSubscriptions(on *bool, rows ...sqlc.UserClaudeSubscription) {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	rig.db.subRows = rows
	if on != nil {
		rig.db.userSubDefault = map[string]bool{testSub: *on}
	}
}

func boolp(b bool) *bool { return &b }

func (rig *convAPIRig) restrictTo(t *testing.T, kind string, listed bool) {
	t.Helper()
	pid, provID := mustUUID(t, rig.project), mustUUID(t, rig.provider)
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

func subNames(cs []ProjectSubscriptionChoice) string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return strings.Join(out, "|")
}

// TestProjectChoicesListOnlyMySubscriptions: the caller's active subscriptions,
// labelled by name, with the fixed Claude models; another user's never appear,
// nor do signed-out or never-signed-in ones, and no account detail is served.
func TestProjectChoicesListOnlyMySubscriptions(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	const pending = "3b0c7a1e-1c2b-4a52-8a43-aa1d2e7c9b11"
	const unnamed = "4b0c7a1e-1c2b-4a52-8a43-aa1d2e7c9b22"
	rig.withSubscriptions(nil,
		subRow(t, subMine, testSub, "work", SubscriptionActive, false),
		subRow(t, unnamed, testSub, "", SubscriptionActive, false),
		subRow(t, subOff, testSub, "old", SubscriptionSignedOut, false),
		subRow(t, pending, testSub, "new", "pending_login", false),
		subRow(t, subOther, "someone-else", "theirs", SubscriptionActive, true),
	)
	rec := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), "")
	raw := rec.Body.String()
	var out ListProjectProvidersOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if got, want := subNames(out.Body.Subscriptions), "My Claude subscription: work|My Claude subscription"; got != want {
		t.Errorf("subscriptions = %q, want %q", got, want)
	}
	for _, c := range out.Body.Subscriptions {
		if c.ID == subOther || c.ID == subOff || c.ID == pending {
			t.Errorf("subscription %s is listed though it is not the caller's active one", c.ID)
		}
		if !slices.Equal(c.Models, SubscriptionModels) {
			t.Errorf("models of %s = %v, want %v", c.Name, c.Models, SubscriptionModels)
		}
	}
	for _, leak := range []string{"example.com", "Secret Org", "theirs", "someone-else"} {
		if strings.Contains(raw, leak) {
			t.Errorf("the choices body carries %q: %s", leak, raw)
		}
	}
	if out.Body.DefaultSource != nil && *out.Body.DefaultSource == DefaultSourceSubscription || out.Body.DefaultSubscription != nil {
		t.Errorf("a setting never saved made the subscription the default: %v %v", out.Body.DefaultSource, out.Body.DefaultSubscription)
	}
}

// TestSubscriptionModelsAreAcceptedByTheLaunch: every model the picker offers
// is one a launch accepts, so the picker never offers a refusal.
func TestSubscriptionModelsAreAcceptedByTheLaunch(t *testing.T) {
	t.Parallel()
	if len(SubscriptionModels) == 0 || !slices.Contains(SubscriptionModels, DefaultSubscriptionModel) {
		t.Fatalf("SubscriptionModels = %v, DefaultSubscriptionModel = %q", SubscriptionModels, DefaultSubscriptionModel)
	}
	for _, m := range SubscriptionModels {
		if _, err := SubscriptionEnv(m); err != nil {
			t.Errorf("SubscriptionEnv(%q) = %v", m, err)
		}
	}
}

// TestProjectChoicesOmitSubscriptionsTheLaunchWouldRefuse: a project whose
// allowed providers exclude Anthropic lists none (the launch is 409), one that
// admits Anthropic lists them, a project token has none, a server with no
// registry lists none, and an unreadable list is 500, never an empty one.
func TestProjectChoicesOmitSubscriptionsTheLaunchWouldRefuse(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	rig.withSubscriptions(boolp(true), subRow(t, subMine, testSub, "work", SubscriptionActive, true))
	if n := len(rig.listChoices(t).Body.Subscriptions); n != 1 {
		t.Fatalf("unrestricted: %d subscriptions, want 1", n)
	}
	rig.restrictTo(t, string(KindOllama), true)
	out := rig.listChoices(t)
	if len(out.Body.Subscriptions) != 0 || out.Body.DefaultSubscription != nil {
		t.Errorf("restricted without Anthropic: subscriptions %v default %v, want none", out.Body.Subscriptions, out.Body.DefaultSubscription)
	}
	// The same project refuses the launch: the picker and the create agree.
	if res, _ := rig.createOnSubscription(t, subMine, "sonnet"); res.code != http.StatusConflict {
		t.Errorf("create under that restriction = %d, want 409", res.code)
	}
	rig.restrictTo(t, string(KindAnthropicAPIKey), true)
	if n := len(rig.listChoices(t).Body.Subscriptions); n != 1 {
		t.Errorf("restricted to Anthropic: %d subscriptions, want 1", n)
	}

	// A project token is not a person.
	// Even a subscription registered under the token's own actor name is not offered to it.
	rig.withSubscriptions(boolp(true), subRow(t, subMine, "token:lister", "tok", SubscriptionActive, true))
	rig.db.userSubDefault["token:lister"] = true
	auth := "Bearer " + rig.mint(t, rig.project, "lister")
	rec := rig.doBearer(t, auth, false, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"subscriptions":[]`) {
		t.Errorf("token list = %d %s, want 200 with no subscriptions", rec.Code, rec.Body)
	}

	rig.withSubscriptions(boolp(true), subRow(t, subMine, testSub, "work", SubscriptionActive, true))
	rig.db.mu.Lock()
	rig.db.failSubs = true
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("unreadable subscriptions = %d, want 500", rec.Code)
	}
	rig.db.mu.Lock()
	rig.db.failSubs, rig.db.failSettings = false, true
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("unreadable settings = %d, want 500", rec.Code)
	}

	bare := newConvAPIRig(t, nil)
	bare.withSubscriptions(boolp(true), subRow(t, subMine, testSub, "work", SubscriptionActive, true))
	if got := bare.listChoices(t).Body.Subscriptions; len(got) != 0 {
		t.Errorf("a server with no subscription registry lists %v", got)
	}
}

// TestSubscriptionDefaultOrder: the personal default decides ahead of the
// project, organization and install defaults, and only when the setting is on
// and the default subscription is active, the caller's and allowed here;
// otherwise the ordinary tiers decide as before.
func TestSubscriptionDefaultOrder(t *testing.T) {
	t.Parallel()
	source := func(o ListProjectProvidersOutput) string {
		if o.Body.DefaultSource == nil {
			return "none"
		}
		return *o.Body.DefaultSource
	}
	rig, _ := newSubRig(t)
	pid := mustUUID(t, rig.project)
	rig.db.mu.Lock()
	p := rig.db.projects[pid]
	p.DefaultProviderID, p.DefaultModel = mustUUID(t, rig.provider), pgtype.Text{String: "claude-test", Valid: true}
	rig.db.projects[pid] = p
	rig.db.mu.Unlock()

	active := subRow(t, subMine, testSub, "work", SubscriptionActive, true)
	cases := []struct {
		name string
		on   *bool
		rows []sqlc.UserClaudeSubscription
		want string
	}{
		{"setting on, default active", boolp(true), []sqlc.UserClaudeSubscription{active}, "subscription"},
		{"setting off", boolp(false), []sqlc.UserClaudeSubscription{active}, "project"},
		{"setting never saved", nil, []sqlc.UserClaudeSubscription{active}, "project"},
		{"default signed out", boolp(true), []sqlc.UserClaudeSubscription{subRow(t, subMine, testSub, "work", SubscriptionSignedOut, true)}, "project"},
		{"active but not the default", boolp(true), []sqlc.UserClaudeSubscription{subRow(t, subMine, testSub, "work", SubscriptionActive, false)}, "project"},
		{"only another user's default", boolp(true), []sqlc.UserClaudeSubscription{subRow(t, subOther, "someone-else", "x", SubscriptionActive, true)}, "project"},
	}
	for _, tc := range cases {
		rig.withSubscriptions(tc.on, tc.rows...)
		rig.db.mu.Lock()
		if tc.on == nil {
			rig.db.userSubDefault = nil
		}
		rig.db.mu.Unlock()
		out := rig.listChoices(t)
		if got := source(out); got != tc.want {
			t.Errorf("%s: default_source = %s, want %s", tc.name, got, tc.want)
		}
		if tc.want == "subscription" {
			// The tiers' own default stays beside it: the provider launch it falls back to.
			if out.Body.Default == nil || out.Body.Default.Model != "claude-test" || out.Body.DefaultSubscription == nil || out.Body.DefaultSubscription.SubscriptionID != subMine || out.Body.DefaultSubscription.Model != DefaultSubscriptionModel {
				t.Errorf("%s: default %v, default_subscription %v", tc.name, out.Body.Default, out.Body.DefaultSubscription)
			}
		} else if out.Body.DefaultSubscription != nil || out.Body.Default == nil {
			t.Errorf("%s: default %v, default_subscription %v, want the project's default only", tc.name, out.Body.Default, out.Body.DefaultSubscription)
		}
	}

	// A restriction that excludes Anthropic falls through to the project.
	rig.withSubscriptions(boolp(true), active)
	rig.restrictTo(t, string(KindOllama), true)
	if got := source(rig.listChoices(t)); got == "subscription" {
		t.Errorf("restricted without Anthropic: default_source = %s", got)
	}
}

// TestCreateFollowsTheSubscriptionDefault: a create that names no provider and
// no model does what GET .../providers shows: it launches on the default
// subscription when the setting is on, and on the project's default when it is
// off. A create that names a provider is never redirected.
func TestCreateFollowsTheSubscriptionDefault(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	pid := mustUUID(t, rig.project)
	rig.db.mu.Lock()
	p := rig.db.projects[pid]
	p.DefaultProviderID, p.DefaultModel = mustUUID(t, rig.provider), pgtype.Text{String: "claude-test", Valid: true}
	rig.db.projects[pid] = p
	rig.db.mu.Unlock()
	rig.withSubscriptions(boolp(true), subRow(t, subMine, testSub, "work", SubscriptionActive, true))

	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), subCreateBody(nil))
	var created ConversationCreatedOutput
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &created.Body) != nil {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	c := created.Body.Conversation
	if c.SubscriptionID == nil || *c.SubscriptionID != subMine || c.ProviderID != nil || c.Model != DefaultSubscriptionModel {
		t.Errorf("default create = subscription %v provider %v model %q, want the subscription on %s", c.SubscriptionID, c.ProviderID, c.Model, DefaultSubscriptionModel)
	}
	waitUntil(t, "launched", func() bool { return len(rig.launcher.all()) == 1 })
	env := rig.launcher.all()[0].spec.Env
	if env["HUDDLE_PROVIDER"] != "subscription" || env["CLAUDE_SECURESTORAGE_CONFIG_DIR"] == "" || env["ANTHROPIC_API_KEY"] != "" {
		t.Errorf("planned env = %v, want the subscription's, with no API key", envNames(env))
	}

	// A model named, or a provider named, is the caller's choice.
	rec = rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), subCreateBody(map[string]string{"provider_id": rig.provider, "model": "claude-test"}))
	created = ConversationCreatedOutput{}
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &created.Body) != nil || created.Body.Conversation.SubscriptionID != nil {
		t.Errorf("create with a provider = %d %s, want a session on the provider", rec.Code, rec.Body)
	}

	// Setting off: the project's default.
	rig.withSubscriptions(boolp(false), subRow(t, subMine, testSub, "work", SubscriptionActive, true))
	rec = rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), subCreateBody(nil))
	created = ConversationCreatedOutput{}
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &created.Body) != nil || created.Body.Conversation.SubscriptionID != nil || created.Body.Conversation.Model != "claude-test" {
		t.Errorf("create with the setting off = %d %s, want the project's default", rec.Code, rec.Body)
	}
}

// TestStepChoiceFollowsTheStarterSubscription (IMM-3175): a workflow step with
// no profile model resolves on the engine's own context, which has no actor, so
// the starter is named explicitly. The starter's default subscription decides
// exactly as it would for a session they created by hand; setting off, no
// active subscription, a project restricted away from Anthropic, or a token
// owner all fall through to the provider default.
func TestStepChoiceFollowsTheStarterSubscription(t *testing.T) {
	t.Parallel()
	rig, _ := newSubRig(t)
	pid := mustUUID(t, rig.project)
	rig.db.mu.Lock()
	p := rig.db.projects[pid]
	p.DefaultProviderID, p.DefaultModel = mustUUID(t, rig.provider), pgtype.Text{String: "claude-test", Valid: true}
	rig.db.projects[pid] = p
	rig.db.mu.Unlock()
	project := func() sqlc.Project {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		return rig.db.projects[pid]
	}
	// The engine's context: no token, no login session.
	resolve := func(owner string) sessionChoice {
		t.Helper()
		c, err := rig.api.resolveChoice(context.Background(), project(), "", "", "", owner)
		if err != nil {
			t.Fatalf("resolveChoice: %v", err)
		}
		return c
	}

	rig.withSubscriptions(boolp(true), subRow(t, subMine, testSub, "work", SubscriptionActive, true))
	if c := resolve(testSub); c.subscription != subMine || c.provider != "" || c.model != DefaultSubscriptionModel || c.owner != testSub {
		t.Errorf("setting on, active default: %+v, want the starter's subscription and no provider", c)
	}
	if c := resolve("token:ci"); c.subscription != "" || c.provider == "" {
		t.Errorf("token owner: %+v, want the provider default", c)
	}

	rig.withSubscriptions(boolp(false), subRow(t, subMine, testSub, "work", SubscriptionActive, true))
	if c := resolve(testSub); c.subscription != "" || c.provider == "" {
		t.Errorf("setting off: %+v, want the provider default", c)
	}

	rig.withSubscriptions(boolp(true), subRow(t, subMine, testSub, "work", SubscriptionSignedOut, true))
	if c := resolve(testSub); c.subscription != "" || c.provider == "" {
		t.Errorf("no active subscription: %+v, want the provider default", c)
	}

	rig.withSubscriptions(boolp(true), subRow(t, subMine, testSub, "work", SubscriptionActive, true))
	rig.restrictTo(t, string(KindOllama), true)
	if c := resolve(testSub); c.subscription != "" || c.provider == "" {
		t.Errorf("project restricted away from Anthropic: %+v, want the provider default", c)
	}
}
