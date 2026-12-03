package db

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// ListRequests (IMM-2024) against Postgres: each WHERE term has its own
// test, so deleting any one of them fails one. It reuses the Activity
// fixture (two organizations, three projects).

// addMessage inserts message n of conversation c: state is "queued",
// "running" (taken in, turn open) or "done" (completed), sent by who,
// accepted minutes after t0.
func (f *activityFixture) addMessage(t *testing.T, c pgtype.UUID, n int, by, state string, minutes int) {
	t.Helper()
	var set string
	switch state {
	case "queued":
		set = `queued = true`
	case "running":
		set = `queued = false, consumed_at = now()`
	case "done":
		set = `queued = false, consumed_at = now(), completed_at = now()`
	default:
		t.Fatalf("unknown state %q", state)
	}
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx,
		`INSERT INTO session_messages (session_id, n, prompt_id, prompt, sent_at, created_by)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		c, n, fmt.Sprintf("p%d", n), fmt.Sprintf("prompt %d", n), f.t0.Add(time.Duration(minutes)*time.Minute), by); err != nil {
		t.Fatalf("insert message: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE session_messages SET `+set+` WHERE session_id = $1 AND n = $2`, c, n); err != nil {
		t.Fatalf("set message state: %v", err)
	}
}

// requestKeys lists rows as "<conversation>/<n>", a conversation being the
// number add gave it.
func requestKeys(rows []sqlc.ListRequestsRow) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%d/%d", r.SessionID.Bytes[15], r.N))
	}
	return out
}

func (f *activityFixture) requests(t *testing.T, p sqlc.ListRequestsParams) []sqlc.ListRequestsRow {
	t.Helper()
	if p.RowLimit == 0 {
		p.RowLimit = 1000
	}
	// Array arguments must not be NULL.
	if p.ReadableOrganizationIds == nil {
		p.ReadableOrganizationIds = []pgtype.UUID{}
	}
	if p.ReadableProjectIds == nil {
		p.ReadableProjectIds = []pgtype.UUID{}
	}
	if p.OwnOrganizationIds == nil {
		p.OwnOrganizationIds = []pgtype.UUID{}
	}
	if p.OwnProjectIds == nil {
		p.OwnProjectIds = []pgtype.UUID{}
	}
	rows, err := f.q.ListRequests(context.Background(), p)
	if err != nil {
		t.Fatalf("ListRequests: %v", err)
	}
	return rows
}

func requestsEqual(t *testing.T, got []sqlc.ListRequestsRow, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if k := requestKeys(got); !reflect.DeepEqual(k, want) {
		t.Fatalf("requests = %v, want %v", k, want)
	}
}

// TestListRequestsWhichMessagesCount: a queued message counts in a running,
// queued (IMM-2413), idle or interrupted conversation but not in a stopped
// or failed one; a taken-in message with an open turn counts only in a
// running or queued conversation (both have a run);
// a completed one never does.
func TestListRequestsWhichMessagesCount(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	for i, status := range []string{"running", "idle", "interrupted", "stopped", "failed", "queued"} {
		c := f.add(t, i+1, f.pa1, status, "m", i)
		f.addMessage(t, c, 1, "u1", "queued", 10+i)
		f.addMessage(t, c, 2, "u1", "running", 20+i)
		f.addMessage(t, c, 3, "u1", "done", 30+i)
	}
	rows := f.requests(t, sqlc.ListRequestsParams{AllProjects: true})
	requestsEqual(t, rows, "1/1", "2/1", "3/1", "6/1", "1/2", "6/2")
	for _, r := range rows {
		if r.Queued != (r.N == 1) {
			t.Errorf("row %d/%d queued = %v", r.SessionID.Bytes[15], r.N, r.Queued)
		}
	}
}

// TestListRequestsOrder: oldest accepted first, then conversation id, then
// n, so a tie is stable.
func TestListRequestsOrder(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	a := f.add(t, 1, f.pa1, "running", "m", 0)
	b := f.add(t, 2, f.pa1, "running", "m", 0)
	f.addMessage(t, b, 2, "u1", "queued", 5)
	f.addMessage(t, b, 1, "u1", "queued", 5)
	f.addMessage(t, a, 1, "u1", "queued", 5)
	f.addMessage(t, a, 2, "u1", "queued", 1)
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{AllProjects: true}), "1/2", "1/1", "2/1", "2/2")
}

// TestListRequestsReadableSet: a row needs the caller to read requests in
// its project (all, the project, or its organization); none of them, none.
func TestListRequestsReadableSet(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	for i, p := range []pgtype.UUID{f.pa1, f.pa2, f.pb1} {
		c := f.add(t, i+1, p, "running", "m", i)
		f.addMessage(t, c, 1, "someone", "queued", i)
	}
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{AllProjects: true}), "1/1", "2/1", "3/1")
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{ReadableOrganizationIds: []pgtype.UUID{f.orgA}}), "1/1", "2/1")
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{ReadableProjectIds: []pgtype.UUID{f.pb1}}), "3/1")
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{}))
}

// TestListRequestsOwnSet: a message the caller sent is listed where it has
// the own read (all, the project, or its organization), and another's is
// not; the own sets do nothing for a sender who is not the caller.
func TestListRequestsOwnSet(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	for i, p := range []pgtype.UUID{f.pa1, f.pa2, f.pb1} {
		c := f.add(t, i+1, p, "running", "m", i)
		f.addMessage(t, c, 1, "me", "queued", i)
		f.addMessage(t, c, 2, "them", "queued", i)
	}
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{Sender: "me", OwnAllProjects: true}), "1/1", "2/1", "3/1")
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{Sender: "me", OwnOrganizationIds: []pgtype.UUID{f.orgB}}), "3/1")
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{Sender: "me", OwnProjectIds: []pgtype.UUID{f.pa2}}), "2/1")
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{Sender: "nobody", OwnAllProjects: true}))
	// The own sets add to the read sets: read all of org A, own in org B.
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{
		Sender: "me", ReadableOrganizationIds: []pgtype.UUID{f.orgA}, OwnOrganizationIds: []pgtype.UUID{f.orgB},
	}), "1/1", "1/2", "2/1", "2/2", "3/1")
}

// TestListRequestsFilters: project_id and provider_id each narrow, and
// together they intersect.
func TestListRequestsFilters(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	p1 := testUUID(t, "c1000000-0000-4000-8000-0000000000c1")
	p2 := testUUID(t, "c2000000-0000-4000-8000-0000000000c2")
	ctx := context.Background()
	for _, p := range []pgtype.UUID{p1, p2} {
		if _, err := f.pool.Exec(ctx, `INSERT INTO providers (id, name, kind, base_url, organization_id)
			 VALUES ($1, $2, 'anthropic_api_key', 'https://x', $3)`, p, fmt.Sprintf("prov-%d", p.Bytes[15]), f.orgA); err != nil {
			t.Fatalf("insert provider: %v", err)
		}
	}
	a := f.add(t, 1, f.pa1, "running", "m", 0)
	b := f.add(t, 2, f.pa2, "running", "m", 1)
	for _, c := range []struct{ id, prov pgtype.UUID }{{a, p1}, {b, p2}} {
		if _, err := f.pool.Exec(ctx, `UPDATE sessions SET provider_id = $2 WHERE id = $1`, c.id, c.prov); err != nil {
			t.Fatal(err)
		}
		f.addMessage(t, c.id, 1, "u1", "queued", 1)
	}
	all := sqlc.ListRequestsParams{AllProjects: true}
	requestsEqual(t, f.requests(t, all), "1/1", "2/1")
	byProject := all
	byProject.ProjectID = f.pa2
	requestsEqual(t, f.requests(t, byProject), "2/1")
	byProvider := all
	byProvider.ProviderID = p1
	requestsEqual(t, f.requests(t, byProvider), "1/1")
	both := all
	both.ProjectID, both.ProviderID = f.pa2, p1
	requestsEqual(t, f.requests(t, both))
	byConversation := all
	byConversation.SessionID = b
	requestsEqual(t, f.requests(t, byConversation), "2/1")
}

// TestListRequestsRowFields: a row carries its project, provider name,
// model, the prompt cut to 1000 characters, and the sender.
func TestListRequestsRowFields(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	c := f.add(t, 1, f.pa1, "running", "model-x", 0)
	f.addMessage(t, c, 1, "me", "queued", 3)
	if _, err := f.pool.Exec(context.Background(), `UPDATE session_messages SET prompt = $1 WHERE session_id = $2`, strings.Repeat("x", 1500), c); err != nil {
		t.Fatal(err)
	}
	rows := f.requests(t, sqlc.ListRequestsParams{AllProjects: true})
	if len(rows) != 1 {
		t.Fatalf("rows = %v", requestKeys(rows))
	}
	r := rows[0]
	if r.CreatedBy != "me" || r.Model != "model-x" || r.ProviderName != "p" || r.ProjectSlug != "web" || r.ProjectName != "Web A" ||
		r.OrganizationSlug != "org-a" || r.ProjectID != f.pa1 || r.OrganizationID != f.orgA || r.SessionStatus != "running" || len(r.Prompt) != 1000 || !r.Queued {
		t.Fatalf("row = %+v", r)
	}
}

// TestListRequestsRowLimit: the limit cuts the oldest-first list.
func TestListRequestsRowLimit(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	c := f.add(t, 1, f.pa1, "running", "m", 0)
	for n := 1; n <= 3; n++ {
		f.addMessage(t, c, n, "u1", "queued", n)
	}
	requestsEqual(t, f.requests(t, sqlc.ListRequestsParams{AllProjects: true, RowLimit: 2}), "1/1", "1/2")
}
