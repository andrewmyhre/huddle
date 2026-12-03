package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These tests serve GET /api/v1/requests (IMM-2024) through the real router
// and guard over the session rig's in-memory store, with the caller's
// bindings over the real role definitions. The store's ListRequests
// filters as the SQL does (the SQL itself is tested against Postgres in
// db/requests_test.go).

// ListRequests is the request queue over the rig's maps, filtered and
// ordered as the SQL is.
func (m *memConvDB) ListRequests(_ context.Context, a sqlc.ListRequestsParams) ([]sqlc.ListRequestsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, a)
	if m.failRequests {
		return nil, errStoreDown
	}
	var out []sqlc.ListRequestsRow
	for id, ms := range m.messages {
		c := m.convs[id]
		p := m.projects[c.ProjectID]
		for _, msg := range ms {
			open := (msg.Queued && slices.Contains([]string{SessionRunning, SessionIdle, SessionInterrupted}, c.Status)) ||
				(!msg.Queued && msg.ConsumedAt.Valid && !msg.CompletedAt.Valid && c.Status == SessionRunning)
			read := a.AllProjects || slices.Contains(a.ReadableOrganizationIds, p.OrganizationID) || slices.Contains(a.ReadableProjectIds, c.ProjectID)
			own := msg.CreatedBy == a.Sender &&
				(a.OwnAllProjects || slices.Contains(a.OwnOrganizationIds, p.OrganizationID) || slices.Contains(a.OwnProjectIds, c.ProjectID))
			if !open || !(read || own) ||
				(a.ProjectID.Valid && c.ProjectID != a.ProjectID) ||
				(a.ProviderID.Valid && c.ProviderID != a.ProviderID) ||
				(a.SessionID.Valid && id != a.SessionID) {
				continue
			}
			out = append(out, sqlc.ListRequestsRow{
				SessionID: id, N: msg.N, CreatedBy: msg.CreatedBy, Prompt: msg.Prompt, SentAt: msg.SentAt,
				Queued: msg.Queued, ConsumedAt: msg.ConsumedAt, Priority: msg.Priority, ProjectID: c.ProjectID, ProviderID: c.ProviderID,
				ProviderName: c.ProviderName, Model: c.Model, SessionStatus: c.Status,
				ProjectSlug: p.Slug, ProjectName: p.Name, OrganizationID: p.OrganizationID, OrganizationSlug: m.orgs[p.OrganizationID].Slug,
			})
		}
	}
	slices.SortFunc(out, func(x, y sqlc.ListRequestsRow) int {
		if c := x.SentAt.Time.Compare(y.SentAt.Time); c != 0 {
			return c
		}
		if c := strings.Compare(uuidString(x.SessionID), uuidString(y.SessionID)); c != 0 {
			return c
		}
		return int(x.N - y.N)
	})
	if int(a.RowLimit) < len(out) {
		out = out[:a.RowLimit]
	}
	return out, nil
}

var requestsT0 = time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)

// requestRig is the Activity rig (two organizations, one project each).
type requestRig struct{ *activityRig }

func newRequestRig(t *testing.T) *requestRig { return &requestRig{newActivityRig(t, nil)} }

// conv adds a session of status in project on provider (a name; its id
// is made up per name) and returns its id.
func (rig *requestRig) conv(t *testing.T, project, status, provider string) pgtype.UUID {
	t.Helper()
	id := mustUUID(t, rig.stored(t, project, status, "claude-test", requestsT0))
	pid, ok := rig.db.providerNames[provider]
	if !ok {
		var err error
		if pid, err = newUUID(); err != nil {
			t.Fatal(err)
		}
		rig.db.providerNames[provider] = pid
	}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	c := rig.db.convs[id]
	c.ProviderID, c.ProviderName = pid, provider
	rig.db.convs[id] = c
	return id
}

// msg stores message n of session id, accepted offset seconds after
// requestsT0 by who. state: "queued", "running" or "done".
func (rig *requestRig) msg(id pgtype.UUID, n int, by, state string, offset int, prompt string) {
	m := sqlc.SessionMessage{
		SessionID: id, N: int32(n), PromptID: "p", Prompt: prompt, CreatedBy: by,
		SentAt: pgtype.Timestamptz{Time: requestsT0.Add(time.Duration(offset) * time.Second), Valid: true},
	}
	at := pgtype.Timestamptz{Time: requestsT0.Add(time.Hour), Valid: true}
	switch state {
	case "queued":
		m.Queued = true
	case "running":
		m.ConsumedAt = at
	case "done":
		m.ConsumedAt, m.CompletedAt = at, at
	}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	rig.db.messages[id] = append(rig.db.messages[id], m)
}

func (rig *requestRig) list(t *testing.T, query string) []RequestItem {
	t.Helper()
	rec := rig.do(t, http.MethodGet, RequestsPath+query, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s%s = %d: %s", RequestsPath, query, rec.Code, rec.Body)
	}
	var out ListRequestsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Requests
}

// keys names each item as "<state>:<session n>@position" for
// comparison, with the session named by names.
func requestKeys(items []RequestItem, names map[string]string) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.State + ":" + names[it.SessionID] + "/" + string(rune('0'+it.N)) + "@" + string(rune('0'+it.Position))
	}
	return out
}

// TestRequestsRoleDecidesVisibility: with a project role that grants
// Requests: Read the caller sees every request of the project, not another
// project's; with only Requests: ReadOwn (Agent Client) it sees just the
// ones it sent; with a role that grants neither it sees none.
func TestRequestsRoleDecidesVisibility(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	mine := rig.conv(t, rig.project, SessionRunning, "Claude")
	rig.msg(mine, 1, testSub, "queued", 1, "mine")
	rig.msg(mine, 2, "someone-else", "queued", 2, "theirs")
	elsewhere := rig.conv(t, rig.other, SessionRunning, "Claude")
	rig.msg(elsewhere, 1, testSub, "queued", 3, "mine, other project")
	rig.msg(elsewhere, 2, "someone-else", "queued", 4, "theirs, other project")
	prompts := func(items []RequestItem) []string {
		out := []string{}
		for _, it := range items {
			out = append(out, it.Prompt)
		}
		return out
	}
	projectDomain := rig.project

	t.Run("project role with Requests: Read", func(t *testing.T) {
		rig.bindAs(t, db.Binding{Role: "Contributor", Domain: projectDomain})
		if got, want := prompts(rig.list(t, "")), []string{"mine", "theirs"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("contributor sees %v, want %v", got, want)
		}
	})
	t.Run("organization role reaches its projects only", func(t *testing.T) {
		rig.bindAs(t, db.Binding{Role: db.OrganizationManagerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgB))})
		if got, want := prompts(rig.list(t, "")), []string{"mine, other project", "theirs, other project"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("org B manager sees %v, want %v", got, want)
		}
	})
	t.Run("ReadOwn only: the caller's own", func(t *testing.T) {
		rig.bindAs(t, db.Binding{Role: db.AgentClientRole, Domain: projectDomain})
		if got, want := prompts(rig.list(t, "")), []string{"mine"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("own-only caller sees %v, want %v", got, want)
		}
	})
	t.Run("a role with neither", func(t *testing.T) {
		rig.bindAs(t, db.Binding{Role: db.ProviderManagerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgA))},
			db.Binding{Role: db.AdminRole, Domain: db.Global})
		if got := rig.list(t, ""); len(got) != 0 {
			t.Fatalf("sees %v, want nothing", prompts(got))
		}
	})
	t.Run("no binding at all", func(t *testing.T) {
		rig.bindAs(t)
		if got := rig.list(t, ""); len(got) != 0 {
			t.Fatalf("sees %v, want nothing", prompts(got))
		}
	})
	t.Run("Read in one project, ReadOwn in the other", func(t *testing.T) {
		rig.bindAs(t, db.Binding{Role: "Contributor", Domain: projectDomain},
			db.Binding{Role: db.AgentClientRole, Domain: rig.other})
		if got, want := prompts(rig.list(t, "")), []string{"mine", "mine, other project", "theirs"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("sees %v, want %v", got, want)
		}
	})
}

// TestRequestsAuthorizerFailureFailsClosed: with no access configured, or
// an authorizer that errors, nothing is listed.
func TestRequestsAuthorizerFailureFailsClosed(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	c := rig.conv(t, rig.project, SessionRunning, "Claude")
	rig.msg(c, 1, testSub, "queued", 1, "mine")
	rig.api.activity = ActivityAccess{}
	if got := rig.list(t, ""); len(got) != 0 {
		t.Fatalf("no access configured: %v", got)
	}
}

// TestRequestsStateAndOrdering: running requests come before queued ones
// within a provider, each group in acceptance order, positions count from
// 1 per provider, a finished message and a session that is not live
// are left out, and providers are listed by name.
func TestRequestsStateAndOrdering(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	a := rig.conv(t, rig.project, SessionRunning, "Claude")
	b := rig.conv(t, rig.project, SessionIdle, "Claude")
	c := rig.conv(t, rig.project, SessionRunning, "Qwen")
	stopped := rig.conv(t, rig.project, SessionStopped, "Claude")
	rig.msg(a, 1, "u", "queued", 10, "a1 queued")
	rig.msg(b, 1, "u", "queued", 5, "b1 queued, oldest")
	rig.msg(a, 2, "u", "running", 20, "a2 running, newer")
	rig.msg(c, 1, "u", "running", 30, "c1")
	rig.msg(c, 2, "u", "done", 31, "c2 done")
	rig.msg(stopped, 1, "u", "queued", 1, "stopped conversation")
	rig.msg(stopped, 2, "u", "running", 2, "stopped conversation, running")
	names := map[string]string{uuidString(a): "a", uuidString(b): "b", uuidString(c): "c"}
	got := rig.list(t, "")
	want := []string{
		"running:a/2@1", "queued:b/1@2", "queued:a/1@3", // Claude
		"running:c/1@1", // Qwen
	}
	if k := requestKeys(got, names); !reflect.DeepEqual(k, want) {
		t.Fatalf("queue = %v, want %v", k, want)
	}
}

// TestRequestsFilters: project_id and provider_id reach the store and
// narrow the rows; a non-uuid is 422.
func TestRequestsFilters(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: db.OrganizationOwnerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgA))},
		db.Binding{Role: db.OrganizationOwnerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgB))})
	a := rig.conv(t, rig.project, SessionRunning, "Claude")
	b := rig.conv(t, rig.other, SessionRunning, "Qwen")
	rig.msg(a, 1, "u", "queued", 1, "in a")
	rig.msg(b, 1, "u", "queued", 2, "in b")
	if got := rig.list(t, ""); len(got) != 2 {
		t.Fatalf("unfiltered = %d rows", len(got))
	}
	got := rig.list(t, "?project_id="+rig.other)
	if len(got) != 1 || got[0].Prompt != "in b" {
		t.Fatalf("project filter = %+v", got)
	}
	rig.db.mu.Lock()
	last := rig.db.requests[len(rig.db.requests)-1]
	rig.db.mu.Unlock()
	if uuidString(last.ProjectID) != rig.other || last.ProviderID.Valid {
		t.Fatalf("params = %+v", last)
	}
	got = rig.list(t, "?provider_id="+uuidString(rig.db.providerNames["Claude"]))
	if len(got) != 1 || got[0].Prompt != "in a" || got[0].ProviderName != "Claude" {
		t.Fatalf("provider filter = %+v", got)
	}
	got = rig.list(t, "?conversation_id="+uuidString(b))
	if len(got) != 1 || got[0].Prompt != "in b" {
		t.Fatalf("session filter = %+v", got)
	}
	// IMM-2662: session_id filters like conversation_id, and each item carries both keys.
	got = rig.list(t, "?session_id="+uuidString(b))
	if len(got) != 1 || got[0].Prompt != "in b" || got[0].SessionID != uuidString(b) || got[0].ConversationID != got[0].SessionID {
		t.Fatalf("session filter = %+v", got)
	}
	if got = rig.list(t, "?session_id="+uuidString(b)+"&conversation_id="+uuidString(b)); len(got) != 1 {
		t.Fatalf("both names for one session = %+v", got)
	}
	if rec := rig.do(t, http.MethodGet, RequestsPath+"?session_id="+uuidString(b)+"&conversation_id="+uuidString(a), ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("two different sessions = %d, want 422", rec.Code)
	}
	for _, q := range []string{"?project_id=p0", "?provider_id=Claude", "?conversation_id=c0", "?session_id=c0"} {
		if rec := rig.do(t, http.MethodGet, RequestsPath+q, ""); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET %s = %d, want 422", q, rec.Code)
		}
	}
}

// TestRequestsLiveOverlay: where this server has the session in
// flight its run decides the state: a message the store has as queued but
// the run says the agent took in is running; one the store has as running
// but the run says is not yet taken in is queued, and waiting when it has
// not been handed to the harness; one the run says finished is left out; a
// message the run does not know keeps the stored state.
func TestRequestsLiveOverlay(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	a := rig.conv(t, rig.project, SessionRunning, "Claude")
	for n := 1; n <= 5; n++ {
		rig.msg(a, n, "u", "queued", n, "m")
	}
	rig.msg(a, 6, "u", "running", 6, "stored running, run does not know it")
	rig.api.runner.mu.Lock()
	if rig.api.runner.active == nil {
		rig.api.runner.active = map[string]*sessionRun{}
	}
	rig.api.runner.active[uuidString(a)] = &sessionRun{prompts: []labPrompt{
		{n: 1, sent: true, consumedAt: requestsT0},                       // the store lags: running
		{n: 2, sent: true, done: true, ok: true, consumedAt: requestsT0}, // finished
		{n: 3, sent: true},   // handed over, not taken in
		{n: 4},               // waiting for a slot
		{n: 5, queued: true}, // waiting for a slot
	}}
	rig.api.runner.mu.Unlock()
	got := rig.list(t, "")
	type st struct {
		State   string
		Waiting bool
	}
	have := map[int]st{}
	for _, it := range got {
		have[it.N] = st{it.State, it.Waiting}
	}
	want := map[int]st{
		1: {RequestRunning, false}, 3: {RequestQueued, false}, 4: {RequestQueued, true}, 5: {RequestQueued, true},
		6: {RequestRunning, false},
	}
	if !reflect.DeepEqual(have, want) {
		t.Fatalf("states = %v, want %v", have, want)
	}
	if got[0].N != 1 && got[0].N != 6 || got[1].State != RequestRunning {
		t.Fatalf("running requests are not first: %+v", got)
	}
}

// TestRequestsPromptIsCut: a long prompt is cut to 200 characters and
// marked; a short one and one of exactly 200 are not.
func TestRequestsPromptIsCut(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	c := rig.conv(t, rig.project, SessionRunning, "Claude")
	rig.msg(c, 1, "u", "queued", 1, strings.Repeat("é", 201))
	rig.msg(c, 2, "u", "queued", 2, strings.Repeat("é", 200))
	got := rig.list(t, "")
	if len(got) != 2 || got[0].Prompt != strings.Repeat("é", 200)+"..." || got[1].Prompt != strings.Repeat("é", 200) {
		t.Fatalf("prompts = %q", []string{got[0].Prompt, got[1].Prompt})
	}
}

// TestRequestsItemFields: a row carries its project, session, sender,
// provider, model and accept time.
func TestRequestsItemFields(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	c := rig.conv(t, rig.project, SessionRunning, "Claude")
	rig.msg(c, 1, "sub-1", "queued", 7, "hello")
	got := rig.list(t, "")
	want := RequestItem{
		ProjectID: rig.project, ProjectSlug: "p0", ProjectName: "P0", OrganizationSlug: "org-a", ConversationID: uuidString(c), SessionID: uuidString(c), N: 1,
		Sender: "sub-1", Prompt: "hello", ProviderID: uuidString(rig.db.providerNames["Claude"]), ProviderName: "Claude",
		Model: "claude-test", State: RequestQueued, Position: 1, CreatedAt: requestsT0.Add(7 * time.Second),
	}
	if len(got) != 1 {
		t.Fatalf("rows = %+v", got)
	}
	got[0].CreatedAt = got[0].CreatedAt.UTC()
	if !reflect.DeepEqual(got[0], want) {
		t.Fatalf("row =\n%+v\nwant\n%+v", got[0], want)
	}
}

// TestRequestsStoreFailureAndRefusals: a store error is a 500 that says
// nothing of it, a project token is refused, and an unauthenticated call is
// 401.
func TestRequestsStoreFailureAndRefusals(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.db.mu.Lock()
	rig.db.failRequests = true
	rig.db.mu.Unlock()
	rec := rig.do(t, http.MethodGet, RequestsPath, "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), errStoreDown.Error()) {
		t.Fatalf("GET = %d: %s", rec.Code, rec.Body)
	}
	for i, role := range []string{"", db.ProjectAgentClientRole} {
		secret := rig.mintRole(t, rig.project, "req"+string(rune('a'+i)), role)
		if rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodGet, RequestsPath, ""); rec.Code != http.StatusForbidden {
			t.Errorf("token role %q: GET = %d, want 403: %s", role, rec.Code, rec.Body)
		}
	}
}

// TestTruncatePrompt pins the cut at its boundary.
func TestTruncatePrompt(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"":                       "",
		strings.Repeat("a", 200): strings.Repeat("a", 200),
		strings.Repeat("a", 201): strings.Repeat("a", 200) + "...",
		strings.Repeat("é", 201): strings.Repeat("é", 200) + "...",
	} {
		if got := truncatePrompt(in); got != want {
			t.Errorf("truncatePrompt(%d chars) = %d chars", len(in), len(got))
		}
	}
}

// stubAccess is an authorizer and role reader that grants what its map says,
// keyed "<domain>|<verb>", and fails for a domain in fail.
type stubAccess struct {
	bindings []db.Binding
	grants   map[string]bool
	fail     map[string]bool
}

func (s stubAccess) RoleBindingsOf(string) ([]db.Binding, error) { return s.bindings, nil }

func (s stubAccess) Authorize(_ string, sc db.Scope, object, action string) (bool, error) {
	domain := db.Global
	switch {
	case sc.Organization != "":
		domain = sc.Organization
	case sc.Project != "":
		domain = sc.Project
	}
	if object != string(Requests) {
		return false, nil
	}
	if s.fail[domain] {
		return false, errStoreDown
	}
	return s.grants[domain+"|"+action], nil
}

// TestRequestScopeOf pins how each domain's answer lands in the scope: a
// Read goes to the read sets and a ReadOwn to the own sets, in the global,
// organization and project domains alike; Read wins over ReadOwn in one
// domain; and a domain that errors or that grants neither adds nothing.
func TestRequestScopeOf(t *testing.T) {
	t.Parallel()
	org, proj := db.OrganizationDomain(mustNewUUID(t)), uuidString(mustNewUUID(t))
	cases := []struct {
		name   string
		domain string
		grants map[string]bool
		fail   bool
		want   func(requestScope) bool
	}{
		{"global read", db.Global, map[string]bool{db.Global + "|Read": true}, false, func(s requestScope) bool { return s.all && !s.ownAll }},
		{"global own", db.Global, map[string]bool{db.Global + "|ReadOwn": true}, false, func(s requestScope) bool { return s.ownAll && !s.all }},
		{"org read", org, map[string]bool{org + "|Read": true}, false, func(s requestScope) bool { return len(s.orgs) == 1 && len(s.ownOrgs) == 0 }},
		{"org own", org, map[string]bool{org + "|ReadOwn": true}, false, func(s requestScope) bool { return len(s.ownOrgs) == 1 && len(s.orgs) == 0 }},
		{"project read", proj, map[string]bool{proj + "|Read": true}, false, func(s requestScope) bool { return len(s.projects) == 1 && len(s.ownProjects) == 0 }},
		{"project own", proj, map[string]bool{proj + "|ReadOwn": true}, false, func(s requestScope) bool { return len(s.ownProjects) == 1 && len(s.projects) == 0 }},
		{"read wins over own", proj, map[string]bool{proj + "|Read": true, proj + "|ReadOwn": true}, false, func(s requestScope) bool { return len(s.projects) == 1 && len(s.ownProjects) == 0 }},
		{"neither", proj, map[string]bool{}, false, func(s requestScope) bool { return reflect.DeepEqual(s, requestScope{}) }},
		{"error", proj, map[string]bool{proj + "|Read": true}, true, func(s requestScope) bool { return reflect.DeepEqual(s, requestScope{}) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			acc := stubAccess{bindings: []db.Binding{{Role: "r", Domain: c.domain}}, grants: c.grants, fail: map[string]bool{}}
			if c.fail {
				acc.fail[c.domain] = true
			}
			api := &SessionAPI{activity: ActivityAccess{Authorizer: acc, Roles: acc}, log: zap.NewNop()}
			got, err := api.requestScopeOf(context.Background(), "sub")
			if err != nil {
				t.Fatal(err)
			}
			if !c.want(got) {
				t.Fatalf("scope = %+v", got)
			}
		})
	}
}

func mustNewUUID(t *testing.T) pgtype.UUID {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestRequestsOrganizationScopedReadOwn: an Agent Client bound in an
// organization (ReadOwn only) sees just the requests it sent, in that
// organization's projects and no other.
func TestRequestsOrganizationScopedReadOwn(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	a := rig.conv(t, rig.project, SessionRunning, "Claude")
	b := rig.conv(t, rig.other, SessionRunning, "Claude")
	rig.msg(a, 1, testSub, "queued", 1, "mine in A")
	rig.msg(a, 2, "someone-else", "queued", 2, "theirs in A")
	rig.msg(b, 1, testSub, "queued", 3, "mine in B")
	rig.bindAs(t, db.Binding{Role: db.AgentClientRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgA))})
	got := rig.list(t, "")
	if len(got) != 1 || got[0].Prompt != "mine in A" {
		t.Fatalf("sees %+v, want only \"mine in A\"", got)
	}
}

// TestRequestsTruncated: a listing that reaches the row cap says so; one
// under it does not.
func TestRequestsTruncated(t *testing.T) {
	// Serial: sets the package variable maxRequests.
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	c := rig.conv(t, rig.project, SessionRunning, "Claude")
	for n := 1; n <= 3; n++ {
		rig.msg(c, n, "u", "queued", n, "m")
	}
	old := maxRequests
	t.Cleanup(func() { maxRequests = old })
	body := func() ListRequestsOutput {
		rec := rig.do(t, http.MethodGet, RequestsPath, "")
		var out ListRequestsOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		return out
	}
	maxRequests = 4
	if out := body(); out.Body.Truncated || len(out.Body.Requests) != 3 {
		t.Fatalf("under the cap: truncated=%v rows=%d", out.Body.Truncated, len(out.Body.Requests))
	}
	maxRequests = 3
	if out := body(); !out.Body.Truncated || len(out.Body.Requests) != 3 {
		t.Fatalf("at the cap: truncated=%v rows=%d", out.Body.Truncated, len(out.Body.Requests))
	}
	maxRequests = 2
	if out := body(); !out.Body.Truncated || len(out.Body.Requests) != 2 {
		t.Fatalf("over the cap: truncated=%v rows=%d", out.Body.Truncated, len(out.Body.Requests))
	}
}

// TestProcessNextWithOnlyPatchOwnOverHTTP: a caller whose project grant is
// Requests: PatchOwn (no Patch) may process-next the request it sent and
// gets 404 for one somebody else sent; a caller with neither is 403.
func TestProcessNextWithOnlyPatchOwnOverHTTP(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "two")
	queueThird(rig, id, cid)
	rig.db.mu.Lock()
	rig.db.messages[id][1].CreatedBy = testSub // message 2 is mine; 3 is u2's
	rig.db.mu.Unlock()

	own := map[string]bool{rig.project + "|Requests|PatchOwn": true}
	rig.authz.set(own)
	if rec := rig.processNext(t, rig.project, cid, 2); rec.Code != http.StatusOK {
		t.Fatalf("own message = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.processNext(t, rig.project, cid, 3); rec.Code != http.StatusNotFound {
		t.Fatalf("another sender's message = %d, want 404: %s", rec.Code, rec.Body)
	}
	rig.authz.set(map[string]bool{})
	if rec := rig.processNext(t, rig.project, cid, 2); rec.Code != http.StatusForbidden {
		t.Fatalf("no grant = %d, want 403", rec.Code)
	}
}

// installRun registers a live run for session id with the prompts.
func (rig *requestRig) installRun(id pgtype.UUID, prompts []labPrompt) *sessionRun {
	run := &sessionRun{prompts: prompts}
	rig.api.runner.mu.Lock()
	defer rig.api.runner.mu.Unlock()
	if rig.api.runner.active == nil {
		rig.api.runner.active = map[string]*sessionRun{}
	}
	rig.api.runner.active[uuidString(id)] = run
	return run
}

// order names the items "<session>/<n>" in listing order.
func order(items []RequestItem, names map[string]string) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = names[it.SessionID] + "/" + string(rune('0'+it.N))
	}
	return out
}

// TestRequestsStoredPriorityOrdersASession: with no run here, a
// session's queued messages are listed by stored priority (highest
// first), then n, not by acceptance; a message at the top is position 1.
func TestRequestsStoredPriorityOrdersASession(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	a := rig.conv(t, rig.project, SessionIdle, "Claude")
	for n := 1; n <= 3; n++ {
		rig.msg(a, n, "u", "queued", n, "m")
	}
	rig.db.mu.Lock()
	rig.db.messages[a][2].Priority = 1 // message 3 was moved up
	rig.db.mu.Unlock()
	names := map[string]string{uuidString(a): "a"}
	if got, want := order(rig.list(t, ""), names), []string{"a/3", "a/1", "a/2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for i, it := range rig.list(t, "") {
		if it.Position != i+1 {
			t.Fatalf("position %d at index %d", it.Position, i)
		}
	}
}

// TestRequestsFollowTheSlotLine: sessions whose wait is in this
// server's slot line are ordered by the line, a promoted wait leads, a
// session's second message comes after every session's first, and
// a session outside the line (the store's view) follows the ones in it.
func TestRequestsFollowTheSlotLine(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	a := rig.conv(t, rig.project, SessionRunning, "Claude")
	b := rig.conv(t, rig.project, SessionRunning, "Claude")
	c := rig.conv(t, rig.project, SessionIdle, "Claude")
	rig.msg(a, 1, "u", "queued", 1, "a1")
	rig.msg(a, 2, "u", "queued", 2, "a2")
	rig.msg(b, 1, "u", "queued", 3, "b1")
	rig.msg(c, 1, "u", "queued", 0, "c1, oldest, no run")
	slots := newProviderSlots()
	slots.join("p", 1, true, time.Time{}) // holds the only slot
	slotA, slotB := slots.join("p", 1, true, time.Time{}), slots.join("p", 1, true, time.Time{})
	ra := rig.installRun(a, []labPrompt{{n: 1, queued: true}, {n: 2, queued: true}})
	rb := rig.installRun(b, []labPrompt{{n: 1, queued: true}})
	ra.slotWait.Store(slotA)
	rb.slotWait.Store(slotB)
	names := map[string]string{uuidString(a): "a", uuidString(b): "b", uuidString(c): "c"}
	if got, want := order(rig.list(t, ""), names), []string{"a/1", "b/1", "c/1", "a/2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("in line order = %v, want %v", got, want)
	}
	if !slotB.promote() {
		t.Fatal("promote did not move the wait")
	}
	if got, want := order(rig.list(t, ""), names), []string{"b/1", "a/1", "c/1", "a/2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after promote = %v, want %v", got, want)
	}
	// Process next on a2 (live priority) puts it first in its session.
	ra.mu.Lock()
	ra.prompts[1].priority = 1
	ra.mu.Unlock()
	if got, want := order(rig.list(t, ""), names), []string{"b/1", "a/2", "c/1", "a/1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after priority = %v, want %v", got, want)
	}
	// A message the harness already holds leads its session whatever the priority.
	ra.mu.Lock()
	ra.prompts[0].sent = true
	ra.mu.Unlock()
	if got, want := order(rig.list(t, ""), names), []string{"a/1", "b/1", "c/1", "a/2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("held message = %v, want %v", got, want)
	}
}

// TestRequestsCanProcessNext: the flag needs a queued, unsent message in a
// session this server runs or will resume, and a patch grant.
func TestRequestsCanProcessNext(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	idle := rig.conv(t, rig.project, SessionIdle, "Claude")
	otherServer := rig.conv(t, rig.project, SessionRunning, "Claude")
	live := rig.conv(t, rig.project, SessionRunning, "Claude")
	ending := rig.conv(t, rig.project, SessionRunning, "Claude")
	rig.msg(idle, 1, "u", "queued", 1, "stored, will resume, already next")
	rig.msg(idle, 2, "u", "queued", 1, "stored, will resume, behind another")
	rig.msg(otherServer, 1, "u", "queued", 2, "another server's run")
	rig.msg(live, 1, "u", "queued", 3, "waiting")
	rig.msg(live, 2, "u", "queued", 4, "with the harness")
	rig.msg(live, 3, "u", "running", 5, "running")
	rig.msg(live, 4, "u", "queued", 5, "unsent but not a queued message of the run")
	rig.msg(ending, 1, "u", "queued", 6, "run is closing")
	runLive := rig.installRun(live, []labPrompt{
		{n: 1, queued: true}, {n: 2, queued: true, sent: true}, {n: 3, sent: true, consumedAt: requestsT0}, {n: 4},
	})
	// Its wait is second in the provider's line, so moving it matters.
	slots := newProviderSlots()
	slots.join("p", 1, true, time.Time{})
	slots.join("p", 1, true, time.Time{})
	runLive.slotWait.Store(slots.join("p", 1, true, time.Time{}))
	// A session's only message: movable when others are ahead in the
	// line, not when its wait is first.
	first := rig.conv(t, rig.project, SessionRunning, "Claude")
	behind := rig.conv(t, rig.project, SessionRunning, "Claude")
	rig.msg(first, 1, "u", "queued", 7, "first in line")
	rig.msg(behind, 1, "u", "queued", 8, "behind")
	slots2 := newProviderSlots()
	slots2.join("p", 1, true, time.Time{})
	rig.installRun(first, []labPrompt{{n: 1, queued: true}}).slotWait.Store(slots2.join("p", 1, true, time.Time{}))
	rig.installRun(behind, []labPrompt{{n: 1, queued: true}}).slotWait.Store(slots2.join("p", 1, true, time.Time{}))
	rig.installRun(ending, []labPrompt{{n: 1, queued: true}}).closing = true
	key := func(it RequestItem) string {
		return uuidString(mustUUID(t, it.SessionID)) + "/" + string(rune('0'+it.N))
	}
	got := map[string]bool{}
	for _, it := range rig.list(t, "") {
		got[key(it)] = it.CanProcessNext
	}
	want := map[string]bool{
		uuidString(idle) + "/1": false, uuidString(idle) + "/2": true, uuidString(otherServer) + "/1": false,
		uuidString(live) + "/1": true, uuidString(live) + "/2": false, uuidString(live) + "/3": false, uuidString(live) + "/4": false,
		uuidString(ending) + "/1": false, uuidString(first) + "/1": false, uuidString(behind) + "/1": true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("can_process_next = %v, want %v", got, want)
	}
}

// TestRequestsCanProcessNextByGrant: Requests: PatchOwn lets the sender
// move its own request only; no role with the verb hides the button.
func TestRequestsCanProcessNextByGrant(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	a := rig.conv(t, rig.project, SessionIdle, "Claude")
	rig.msg(a, 1, testSub, "queued", 1, "mine")
	rig.msg(a, 2, "someone-else", "queued", 2, "theirs")
	rig.msg(a, 3, testSub, "queued", 3, "mine, behind")
	flags := func() map[int]bool {
		out := map[int]bool{}
		for _, it := range rig.list(t, "") {
			out[it.N] = it.CanProcessNext
		}
		return out
	}
	rig.bindAs(t, db.Binding{Role: db.AgentClientRole, Domain: rig.project})
	if got, want := flags(), map[int]bool{1: false, 3: true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("PatchOwn: %v, want %v", got, want)
	}
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	if got, want := flags(), map[int]bool{1: false, 2: true, 3: true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Patch: %v, want %v", got, want)
	}
}

// TestRequestScopeCovers: each term of the scope test on its own.
func TestRequestScopeCovers(t *testing.T) {
	t.Parallel()
	proj, org, other := mustNewUUID(t), mustNewUUID(t), mustNewUUID(t)
	cases := []struct {
		name string
		sc   requestScope
		by   string
		want bool
	}{
		{"nothing", requestScope{}, "me", false},
		{"all", requestScope{all: true}, "x", true},
		{"organization", requestScope{orgs: []pgtype.UUID{org}}, "x", true},
		{"project", requestScope{projects: []pgtype.UUID{proj}}, "x", true},
		{"another project", requestScope{projects: []pgtype.UUID{other}, orgs: []pgtype.UUID{other}}, "me", false},
		{"own all, mine", requestScope{ownAll: true}, "me", true},
		{"own all, theirs", requestScope{ownAll: true}, "x", false},
		{"own org, mine", requestScope{ownOrgs: []pgtype.UUID{org}}, "me", true},
		{"own org, theirs", requestScope{ownOrgs: []pgtype.UUID{org}}, "x", false},
		{"own project, mine", requestScope{ownProjects: []pgtype.UUID{proj}}, "me", true},
		{"own project, theirs", requestScope{ownProjects: []pgtype.UUID{proj}}, "x", false},
		{"own another project", requestScope{ownProjects: []pgtype.UUID{other}}, "me", false},
	}
	for _, c := range cases {
		if got := c.sc.covers(proj, org, c.by, "me"); got != c.want {
			t.Errorf("%s: covers = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestRequestsHoldersOfASlotLeadTheirRound: a session that already holds
// a granted slot (its message is with the harness, or its wait was granted)
// is served before sessions still waiting in the provider's line.
func TestRequestsHoldersOfASlotLeadTheirRound(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	waiter := rig.conv(t, rig.project, SessionRunning, "Claude")
	granted := rig.conv(t, rig.project, SessionRunning, "Claude")
	held := rig.conv(t, rig.project, SessionRunning, "Claude")
	rig.msg(waiter, 1, "u", "queued", 1, "w")
	rig.msg(granted, 1, "u", "queued", 2, "g")
	rig.msg(held, 1, "u", "queued", 3, "h")
	slots := newProviderSlots()
	gSlot := slots.join("p", 2, true, time.Time{}) // granted at once
	slots.join("p", 2, true, time.Time{})          // fills the provider
	wSlot := slots.join("p", 2, true, time.Time{}) // waits
	rig.installRun(waiter, []labPrompt{{n: 1, queued: true}}).slotWait.Store(wSlot)
	rig.installRun(granted, []labPrompt{{n: 1, queued: true}}).slotWait.Store(gSlot)
	rig.installRun(held, []labPrompt{{n: 1, queued: true, sent: true}})
	names := map[string]string{uuidString(waiter): "waiter", uuidString(granted): "granted", uuidString(held): "held"}
	if got, want := order(rig.list(t, ""), names), []string{"granted/1", "held/1", "waiter/1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

// TestRequestsCanRedirect: each term of the flag. Queued and not yet with
// the harness, the session between turns (a live run: Hello said, no
// turn open, not ending), and a session this server runs or will resume.
func TestRequestsCanRedirect(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	stored := rig.conv(t, rig.project, SessionIdle, "Claude")
	otherServer := rig.conv(t, rig.project, SessionRunning, "Claude")
	idle := rig.conv(t, rig.project, SessionRunning, "Claude")
	cold := rig.conv(t, rig.project, SessionRunning, "Claude")
	sent := rig.conv(t, rig.project, SessionRunning, "Claude")
	turn := rig.conv(t, rig.project, SessionRunning, "Claude")
	closing := rig.conv(t, rig.project, SessionRunning, "Claude")
	rig.msg(stored, 1, "u", "queued", 1, "stored")
	rig.msg(otherServer, 1, "u", "queued", 2, "another server")
	rig.msg(idle, 1, "u", "queued", 4, "live and idle")
	rig.msg(sent, 1, "u", "queued", 4, "the harness holds it")
	rig.msg(cold, 1, "u", "queued", 5, "harness has not said Hello")
	rig.msg(turn, 1, "u", "queued", 6, "a turn is open")
	rig.msg(turn, 2, "u", "running", 6, "the open turn")
	rig.msg(closing, 1, "u", "queued", 7, "ending")
	rig.installRun(idle, []labPrompt{{n: 1, queued: true}}).helloed = true
	rig.installRun(sent, []labPrompt{{n: 1, queued: true, sent: true}}).helloed = true
	rig.installRun(cold, []labPrompt{{n: 1, queued: true}})
	rig.installRun(turn, []labPrompt{{n: 1, queued: true}, {n: 2, sent: true, consumedAt: requestsT0}}).helloed = true
	c := rig.installRun(closing, []labPrompt{{n: 1, queued: true}})
	c.helloed, c.closing = true, true
	got := map[string]bool{}
	for _, it := range rig.list(t, "") {
		got[it.SessionID+"/"+string(rune('0'+it.N))] = it.CanRedirect
	}
	id := uuidString
	want := map[string]bool{
		id(stored) + "/1": true, id(otherServer) + "/1": false,
		id(idle) + "/1": true, id(sent) + "/1": false, id(cold) + "/1": false,
		id(turn) + "/1": false, id(turn) + "/2": false, id(closing) + "/1": false,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("can_redirect = %v, want %v", got, want)
	}
}

// TestRequestsCanRedirectByGrant: Requests: Patch redirects any request; the
// Own variant only when every queued message of the session is the
// caller's, since the whole session moves.
func TestRequestsCanRedirectByGrant(t *testing.T) {
	t.Parallel()
	rig := newRequestRig(t)
	mixed := rig.conv(t, rig.project, SessionIdle, "Claude")
	mine := rig.conv(t, rig.project, SessionIdle, "Claude")
	rig.msg(mixed, 1, testSub, "queued", 1, "mine")
	rig.msg(mixed, 2, "someone-else", "queued", 2, "theirs")
	rig.msg(mine, 1, testSub, "queued", 3, "mine")
	rig.msg(mine, 2, testSub, "queued", 4, "mine too")
	// Somebody else's message the agent already answered is not in the queue.
	rig.msg(mine, 3, "someone-else", "done", 5, "theirs, answered")
	flags := func() map[string]bool {
		out := map[string]bool{}
		for _, it := range rig.list(t, "") {
			out[it.SessionID+"/"+string(rune('0'+it.N))] = it.CanRedirect
		}
		return out
	}
	id := uuidString
	rig.bindAs(t, db.Binding{Role: db.AgentClientRole, Domain: rig.project})
	if got, want := flags(), map[string]bool{id(mixed) + "/1": false, id(mine) + "/1": true, id(mine) + "/2": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("PatchOwn: %v, want %v", got, want)
	}
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	if got, want := flags(), map[string]bool{id(mixed) + "/1": true, id(mixed) + "/2": true, id(mine) + "/1": true, id(mine) + "/2": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Patch: %v, want %v", got, want)
	}
}
