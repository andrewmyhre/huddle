package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// conversationPool is a pool on a uniquely named, fully migrated test schema.
//
// It has the default organization, recreated after the migrations (see
// seedDefaultOrganization), because nearly every fixture puts its project
// there; migratedPool is the database exactly as the migrations leave it.
func conversationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	seedDefaultOrganization(t, pool)
	return pool
}

// migratedPool is a pool on a fully migrated, fresh test database, with
// nothing seeded: on a new install that means no organization at all
// (migration 000031).
func migratedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testPool(t, testMigrated(t))
}

// newProject inserts a test project row.
func newProject(t *testing.T, pool *pgxpool.Pool, id pgtype.UUID, slug string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		 VALUES ($1, $2, 'Test', 'u1', false, $3)`, id, slug, DefaultOrganization()); err != nil {
		t.Fatalf("insert project: %v", err)
	}
}

func idsFromConversations(convs []sqlc.ListSessionsByProjectRow) []pgtype.UUID {
	ids := make([]pgtype.UUID, len(convs))
	for i, c := range convs {
		ids[i] = c.ID
	}
	return ids
}

// appendParams is an AppendConversationEvents batch of rows for conv at
// generation gen.
func appendParams(conv pgtype.UUID, gen int64, rows []sqlc.SessionEvent) sqlc.AppendSessionEventsParams {
	p := sqlc.AppendSessionEventsParams{SessionID: conv, Generation: gen}
	for _, r := range rows {
		p.Seqs = append(p.Seqs, r.Seq)
		p.ReceivedAts = append(p.ReceivedAts, r.ReceivedAt)
		p.Kinds = append(p.Kinds, r.Kind)
		p.Events = append(p.Events, string(r.Event))
	}
	return p
}

// createConversation is a shortcut for the shared test fixture rows.
func createConversation(t *testing.T, q *sqlc.Queries, pool *pgxpool.Pool, id, project pgtype.UUID, status string) {
	t.Helper()
	if _, err := q.CreateSession(context.Background(), sqlc.CreateSessionParams{
		ID: id, ProjectID: project, CreatedBy: "u1", HarnessKind: "h",
		ProviderName: "p", Model: "m", Status: status,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
}

// TestConversationLifecycle: create starts in the status the caller gave with
// no result, get returns the row as stored, and a status change sets the
// status, summary and updated_at.
func TestConversationLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	providerID := testUUID(t, "11111111-1111-4111-8111-111111111111")
	if _, err := pool.Exec(ctx,
		`INSERT INTO providers (id, name, kind, base_url, organization_id)
		 VALUES ($1, 'Test', 'anthropic_api_key', 'https://api.anthropic.com', '00000000-0000-4000-8000-000000000001')`, providerID); err != nil {
		t.Fatalf("insert provider: %v", err)
	}

	convID := testUUID(t, "22222222-2222-4222-8222-222222222222")
	conv, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID:           convID,
		ProjectID:    projectID,
		CreatedBy:    "u1",
		HarnessKind:  "cline",
		ProviderID:   providerID,
		ProviderName: "Test",
		Model:        "m1",
		Status:       "running",
	})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if conv.Status != "running" || conv.Title != "" {
		t.Errorf("new conversation status = %q, title = %q, want running and empty", conv.Status, conv.Title)
	}
	if conv.Summary != nil {
		t.Errorf("new conversation summary = %v, want none", conv.Summary)
	}
	if !conv.CreatedAt.Valid || !conv.UpdatedAt.Valid {
		t.Error("new conversation created_at or updated_at not set")
	}

	got, err := q.GetSession(ctx, convID)
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if got.HarnessKind != "cline" || got.ProviderName != "Test" ||
		got.ProviderID != providerID || got.ProjectID != projectID || got.CreatedBy != "u1" || got.Status != "running" {
		t.Errorf("GetConversation = %+v", got)
	}

	// The database clock brackets the change, so updated_at is checked
	// against the clock that wrote it rather than this host's.
	before := dbClock(t, pool)
	done, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{
		Status:     "failed",
		Summary:    []byte(`{"errors":1}`),
		ID:         convID,
		Generation: 1,
	})
	after := dbClock(t, pool)
	if err != nil {
		t.Fatalf("SetConversationStatus: %v", err)
	}
	// jsonb drops insignificant whitespace, so compare the parsed value.
	var gotSummary, wantSummary map[string]any
	if err := json.Unmarshal(done.Summary, &gotSummary); err != nil {
		t.Fatalf("parse summary %q: %v", done.Summary, err)
	}
	if err := json.Unmarshal([]byte(`{"errors":1}`), &wantSummary); err != nil {
		t.Fatal(err)
	}
	if done.Status != "failed" || !reflect.DeepEqual(gotSummary, wantSummary) {
		t.Errorf("status-changed conversation = %+v", done)
	}
	if done.UpdatedAt.Time.Before(before) || done.UpdatedAt.Time.After(after) {
		t.Errorf("updated_at = %v, want set between %v and %v", done.UpdatedAt.Time, before, after)
	}

	// A provider delete nulls the id but keeps the name (ON DELETE SET NULL).
	if _, err := pool.Exec(ctx, `DELETE FROM providers WHERE id = $1`, providerID); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	orphan, err := q.GetSession(ctx, convID)
	if err != nil {
		t.Fatalf("GetConversation after provider delete: %v", err)
	}
	if orphan.ProviderID.Valid || orphan.ProviderName != "Test" {
		t.Errorf("orphaned conversation = provider_id %v, name %q, want NULL id and the name kept",
			orphan.ProviderID, orphan.ProviderName)
	}
}

// TestListConversationsByProject: only the project's conversations, newest
// updated_at first, with limit and offset paging.
func TestListConversationsByProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	a := testUUID(t, "aaaaaaaa-0000-4000-8000-aaaaaaaaaaaa")
	b := testUUID(t, "bbbbbbbb-0000-4000-8000-bbbbbbbbbbbb")
	newProject(t, pool, a, "test-a")
	newProject(t, pool, b, "test-b")
	caOld := testUUID(t, "11111111-1111-4111-8111-111111111111")
	caNew := testUUID(t, "22222222-2222-4222-8222-222222222222")
	cb := testUUID(t, "33333333-3333-4333-8333-333333333333")
	createConversation(t, q, pool, caOld, a, "running")
	createConversation(t, q, pool, caNew, a, "idle")
	createConversation(t, q, pool, cb, b, "running")
	// Deliberate, distinct timestamps: now() would collide at this rate.
	base := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		id pgtype.UUID
		at time.Time
	}{
		{caOld, base},
		{caNew, base.Add(time.Hour)},
		{cb, base.Add(2 * time.Hour)},
	} {
		if _, err := pool.Exec(ctx, `UPDATE sessions SET updated_at = $1 WHERE id = $2`,
			pgtype.Timestamptz{Time: c.at, Valid: true}, c.id); err != nil {
			t.Fatalf("set updated_at: %v", err)
		}
	}

	got, err := q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{
		ProjectID: a, RowOffset: 0, RowLimit: 10,
	})
	if err != nil {
		t.Fatalf("ListConversationsByProject: %v", err)
	}
	if len(got) != 2 || got[0].ID != caNew || got[1].ID != caOld {
		t.Errorf("project's conversations = %v, want a's two newest first", idsFromConversations(got))
	}
	page, err := q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{
		ProjectID: a, RowOffset: 1, RowLimit: 1,
	})
	if err != nil {
		t.Fatalf("ListConversationsByProject page: %v", err)
	}
	if len(page) != 1 || page[0].ID != caOld {
		t.Errorf("page (offset 1, limit 1) = %v, want the older conversation", idsFromConversations(page))
	}
}

// TestListConversationsByStatusAndCursor (IMM-2406): the status term keeps
// only that stored status before the page is cut, and the keyset term
// continues strictly after (updated_at, id), so two rows that share an
// updated_at are split across pages by id, each row exactly once.
func TestListConversationsByStatusAndCursor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	p := testUUID(t, "cccccccc-0000-4000-8000-cccccccccccc")
	newProject(t, pool, p, "test-cursor")
	// Ids are ascending so the tie on updated_at orders x before y.
	x := testUUID(t, "11111111-aaaa-4111-8111-111111111111")
	y := testUUID(t, "22222222-aaaa-4222-8222-222222222222")
	z := testUUID(t, "33333333-aaaa-4333-8333-333333333333")
	failedOld := testUUID(t, "44444444-aaaa-4444-8444-444444444444")
	createConversation(t, q, pool, x, p, "failed")
	createConversation(t, q, pool, y, p, "failed")
	createConversation(t, q, pool, z, p, "idle")
	createConversation(t, q, pool, failedOld, p, "failed")
	base := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		id pgtype.UUID
		at time.Time
	}{
		{failedOld, base},
		{x, base.Add(time.Hour)},
		{y, base.Add(time.Hour)},
		{z, base.Add(2 * time.Hour)},
	} {
		if _, err := pool.Exec(ctx, `UPDATE sessions SET updated_at = $1 WHERE id = $2`,
			pgtype.Timestamptz{Time: c.at, Valid: true}, c.id); err != nil {
			t.Fatalf("set updated_at: %v", err)
		}
	}

	failed := pgtype.Text{String: "failed", Valid: true}
	got, err := q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{
		ProjectID: p, Status: failed, RowLimit: 10,
	})
	if err != nil {
		t.Fatalf("status failed: %v", err)
	}
	if want := []pgtype.UUID{x, y, failedOld}; fmt.Sprint(idsFromConversations(got)) != fmt.Sprint(want) {
		t.Errorf("status failed = %v, want %v (the idle one left out)", idsFromConversations(got), want)
	}

	// Page through the failed rows two at a time, continuing after x's
	// neighbour: the cursor is the last row of the first page (x, the newer
	// of the tie is listed first on id), so y must come next.
	first, err := q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{
		ProjectID: p, Status: failed, RowLimit: 1,
	})
	if err != nil || len(first) != 1 || first[0].ID != x {
		t.Fatalf("first page = %v (%v), want x", idsFromConversations(first), err)
	}
	next, err := q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{
		ProjectID: p, Status: failed, RowLimit: 10,
		BeforeUpdatedAt: first[0].UpdatedAt, BeforeID: first[0].ID,
	})
	if err != nil {
		t.Fatalf("after cursor: %v", err)
	}
	if want := []pgtype.UUID{y, failedOld}; fmt.Sprint(idsFromConversations(next)) != fmt.Sprint(want) {
		t.Errorf("after x = %v, want %v: the tie must continue on id, not repeat x or skip y", idsFromConversations(next), want)
	}

	// The keyset is (updated_at, id), not updated_at alone: after (base+1h, x)
	// the tie's later id y is still listed, x itself is not, and the older
	// row follows. z is newer than the cursor, so it is not listed.
	after, err := q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{
		ProjectID: p, RowLimit: 10,
		BeforeUpdatedAt: pgtype.Timestamptz{Time: base.Add(time.Hour), Valid: true}, BeforeID: x,
	})
	if err != nil {
		t.Fatalf("cursor on tie: %v", err)
	}
	if want := []pgtype.UUID{y, failedOld}; fmt.Sprint(idsFromConversations(after)) != fmt.Sprint(want) {
		t.Errorf("after (base+1h, x) = %v, want %v", idsFromConversations(after), want)
	}
}

// TestMarkRunningConversationsInterrupted: every running conversation is
// swept to interrupted, queued ones with them, and the count is returned; idle ones are untouched,
// and a second sweep finds nothing.
func TestMarkRunningConversationsInterrupted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	idle := testUUID(t, "44444444-4444-4444-8444-444444444444")
	createConversation(t, q, pool, idle, projectID, "idle")
	running := []pgtype.UUID{
		testUUID(t, "55555555-5555-4555-8555-555555555555"),
		testUUID(t, "66666666-6666-4666-8666-666666666666"),
	}
	for _, id := range running {
		createConversation(t, q, pool, id, projectID, "running")
	}
	// A queued one (IMM-2413) has a run on this server too, so the sweep
	// takes it as it takes a running one.
	queued := testUUID(t, "77777777-7777-4777-8777-777777777777")
	createConversation(t, q, pool, queued, projectID, "queued")
	running = append(running, queued)

	// The database clock brackets the sweep, so updated_at is checked
	// against the clock that wrote it rather than this host's.
	before := dbClock(t, pool)
	n, err := q.MarkRunningSessionsInterrupted(ctx)
	after := dbClock(t, pool)
	if err != nil {
		t.Fatalf("MarkRunningConversationsInterrupted: %v", err)
	}
	if n != 3 {
		t.Fatalf("sweep = %d, want 3 (two running, one queued)", n)
	}
	for _, id := range running {
		got, err := q.GetSession(ctx, id)
		if err != nil {
			t.Fatalf("GetConversation: %v", err)
		}
		if got.Status != "interrupted" {
			t.Errorf("swept conversation status = %q, want interrupted", got.Status)
		}
		// The recorded cause a relaunch reads to keep its permission mode
		// (IMM-2635), written whether or not a summary was stored before.
		var sum struct {
			EndReason string `json:"end_reason"`
		}
		if err := json.Unmarshal(got.Summary, &sum); err != nil || sum.EndReason != "rollout" {
			t.Errorf("swept conversation summary = %s (%v), want end_reason rollout", got.Summary, err)
		}
		if got.UpdatedAt.Time.Before(before) || got.UpdatedAt.Time.After(after) {
			t.Errorf("swept conversation updated_at = %v, want set between %v and %v", got.UpdatedAt.Time, before, after)
		}
	}
	if got, err := q.GetSession(ctx, idle); err != nil || got.Status != "idle" {
		t.Errorf("idle conversation = %+v, want untouched", got)
	}
	if n, err := q.MarkRunningSessionsInterrupted(ctx); err != nil || n != 0 {
		t.Errorf("second sweep = %d, %v, want 0", n, err)
	}
}

// TestSweepSurvivesANonObjectSummary: a running conversation whose summary is
// the JSON scalar null (or any other non-object) is still swept, with the
// rollout reason (IMM-2635); jsonb_set on it would otherwise fail the whole
// startup sweep.
func TestSweepSurvivesANonObjectSummary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	ids := map[string]pgtype.UUID{
		"null":   testUUID(t, "a1111111-1111-4111-8111-111111111111"),
		"string": testUUID(t, "a2222222-2222-4222-8222-222222222222"),
		"array":  testUUID(t, "a3333333-3333-4333-8333-333333333333"),
		"object": testUUID(t, "a4444444-4444-4444-8444-444444444444"),
	}
	raw := map[string]string{"null": "null", "string": `"x"`, "array": "[1]", "object": `{"turns":2}`}
	for name, id := range ids {
		createConversation(t, q, pool, id, projectID, "running")
		if _, err := pool.Exec(ctx, "UPDATE sessions SET summary = $2::jsonb WHERE id = $1", id, raw[name]); err != nil {
			t.Fatalf("seed %s summary: %v", name, err)
		}
	}
	n, err := q.MarkRunningSessionsInterrupted(ctx)
	if err != nil || n != 4 {
		t.Fatalf("sweep = %d, %v, want 4 and no error", n, err)
	}
	for name, id := range ids {
		got, err := q.GetSession(ctx, id)
		if err != nil || got.Status != "interrupted" {
			t.Fatalf("%s: %+v, %v, want interrupted", name, got, err)
		}
		var sum map[string]any
		if err := json.Unmarshal(got.Summary, &sum); err != nil || sum["end_reason"] != "rollout" {
			t.Errorf("%s: summary %s (%v), want an object with end_reason rollout", name, got.Summary, err)
		}
		if name == "object" && sum["turns"] != float64(2) {
			t.Errorf("object: summary %s lost its other fields", got.Summary)
		}
	}
}

// TestConversationMessages: a message is stored when it is sent, its turn
// fields set by the completion, and the messages are listed in send order.
func TestConversationMessages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "22222222-2222-4222-8222-222222222222")
	createConversation(t, q, pool, convID, projectID, "running")
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC), Valid: true}
	for _, m := range []sqlc.InsertSessionMessageParams{
		{SessionID: convID, Generation: 1, N: 2, PromptID: "conv-x-2", Prompt: "second", SentAt: sent},
		{SessionID: convID, Generation: 1, N: 1, PromptID: "conv-x-1", Prompt: "first", SentAt: sent},
	} {
		if _, err := q.InsertSessionMessage(ctx, m); err != nil {
			t.Fatalf("InsertConversationMessage: %v", err)
		}
	}
	// A second copy of n 1 hits the (conversation_id, n) key.
	dup := sqlc.InsertSessionMessageParams{SessionID: convID, Generation: 1, N: 1, PromptID: "conv-x-1", Prompt: "first", SentAt: sent}
	if _, err := q.InsertSessionMessage(ctx, dup); sqlState(err) != "23505" {
		t.Errorf("inserting a duplicate (conversation_id, n) = %v, want a unique violation (23505)", err)
	}

	if n, err := q.CompleteSessionMessage(ctx, sqlc.CompleteSessionMessageParams{
		TurnID:      "turn-1",
		CompletedAt: sent,
		Success:     pgtype.Bool{Bool: true, Valid: true},
		Reply:       "the answer",
		SessionID:   convID,
		Generation:  1,
		N:           1,
	}); err != nil || n != 1 {
		t.Fatalf("CompleteConversationMessage: %v", err)
	}

	got, err := q.ListSessionMessages(ctx, convID)
	if err != nil {
		t.Fatalf("ListConversationMessages: %v", err)
	}
	if len(got) != 2 || got[0].N != 1 || got[1].N != 2 {
		t.Fatalf("messages = %+v, want n 1 then 2", got)
	}
	if got[0].TurnID != "turn-1" || !got[0].CompletedAt.Valid || !got[0].Success.Bool || got[0].Prompt != "first" || got[0].Reply != "the answer" {
		t.Errorf("message 1 = %+v, want its turn fields from the completion", got[0])
	}
	if got[1].TurnID != "" || got[1].CompletedAt.Valid || got[1].Success.Valid || got[1].Reply != "" {
		t.Errorf("message 2 = %+v, want no turn yet", got[1])
	}
}

// TestStructuredConversationMessages (IMM-2191): a message's output schema
// is stored with it and NULL for an unstructured one; the completion stores
// the structured value, error and failure; the CHECKs refuse a schema that
// is not an object and a failure that is not one of the named ones.
func TestStructuredConversationMessages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "33333333-3333-4333-8333-333333333333")
	createConversation(t, q, pool, convID, projectID, "running")
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC), Valid: true}
	schema := []byte(`{"type":"object","required":["n"]}`)
	for _, m := range []sqlc.InsertSessionMessageParams{
		{SessionID: convID, Generation: 1, N: 1, PromptID: "conv-x-1", Prompt: "structured", SentAt: sent, OutputSchema: schema},
		{SessionID: convID, Generation: 1, N: 2, PromptID: "conv-x-2", Prompt: "plain", SentAt: sent},
		{SessionID: convID, Generation: 1, N: 3, PromptID: "conv-x-3", Prompt: "fails", SentAt: sent, OutputSchema: schema},
	} {
		if _, err := q.InsertSessionMessage(ctx, m); err != nil {
			t.Fatalf("InsertConversationMessage: %v", err)
		}
	}
	notObject := sqlc.InsertSessionMessageParams{SessionID: convID, Generation: 1, N: 4, PromptID: "conv-x-4", Prompt: "x", SentAt: sent, OutputSchema: []byte(`[1]`)}
	if _, err := q.InsertSessionMessage(ctx, notObject); sqlState(err) != "23514" {
		t.Errorf("a schema that is not an object = %v, want a check violation (23514)", err)
	}
	complete := func(n int32, ok bool, value []byte, errText, failure string) error {
		_, err := q.CompleteSessionMessage(ctx, sqlc.CompleteSessionMessageParams{
			TurnID: fmt.Sprintf("turn-%d", n), CompletedAt: sent, Success: pgtype.Bool{Bool: ok, Valid: true},
			Error: errText, Failure: failure, StructuredOutput: value,
			SessionID: convID, Generation: 1, N: n,
		})
		return err
	}
	if err := complete(1, true, []byte(`{"n": 3}`), "", ""); err != nil {
		t.Fatal(err)
	}
	if err := complete(2, true, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := complete(3, false, nil, "the SDK gave up", "structured_output_retries"); err != nil {
		t.Fatal(err)
	}
	if err := complete(3, false, nil, "x", "something else"); sqlState(err) != "23514" {
		t.Errorf("an unknown failure = %v, want a check violation (23514)", err)
	}

	got, err := q.ListSessionMessages(ctx, convID)
	if err != nil {
		t.Fatalf("ListConversationMessages: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("%d messages, want 3", len(got))
	}
	jsonEq := func(a []byte, b string) bool {
		var x, y any
		return json.Unmarshal(a, &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
	}
	if m := got[0]; !jsonEq(m.OutputSchema, string(schema)) || !jsonEq(m.StructuredOutput, `{"n":3}`) || m.Error != "" || m.Failure != "" {
		t.Errorf("structured message = schema %s value %s error %q failure %q", m.OutputSchema, m.StructuredOutput, m.Error, m.Failure)
	}
	if m := got[1]; m.OutputSchema != nil || m.StructuredOutput != nil || m.Error != "" || m.Failure != "" {
		t.Errorf("unstructured message = schema %s value %s error %q failure %q, want all empty", m.OutputSchema, m.StructuredOutput, m.Error, m.Failure)
	}
	if m := got[2]; m.StructuredOutput != nil || m.Error != "the SDK gave up" || m.Failure != "structured_output_retries" || m.Success.Bool {
		t.Errorf("failed structured message = value %s error %q failure %q success %v", m.StructuredOutput, m.Error, m.Failure, m.Success.Bool)
	}
}

// TestFreshConversationMessages (IMM-2221): migration 000025 stores
// whether a message asked for a fresh turn, false unless it did.
func TestFreshConversationMessages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "33333333-3333-4333-8333-333333333333")
	createConversation(t, q, pool, convID, projectID, "running")
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC), Valid: true}
	for _, m := range []sqlc.InsertSessionMessageParams{
		{SessionID: convID, Generation: 1, N: 1, PromptID: "conv-x-1", Prompt: "plain", SentAt: sent},
		{SessionID: convID, Generation: 1, N: 2, PromptID: "conv-x-2", Prompt: "fresh", SentAt: sent, Fresh: true},
	} {
		if _, err := q.InsertSessionMessage(ctx, m); err != nil {
			t.Fatalf("InsertConversationMessage: %v", err)
		}
	}
	got, err := q.ListSessionMessages(ctx, convID)
	if err != nil {
		t.Fatalf("ListConversationMessages: %v", err)
	}
	if len(got) != 2 || got[0].Fresh || !got[1].Fresh {
		t.Fatalf("messages = %+v, want the second fresh only", got)
	}
}

// TestConversationMessageStopFailures: migration 000022 lets a message's
// failure say a stop cut its turn off, stopped (by a person) or interrupted
// (by Huddle), and still refuses any other value (IMM-2209).
func TestConversationMessageStopFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "33333333-3333-4333-8333-333333333334")
	createConversation(t, q, pool, convID, projectID, "running")
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC), Valid: true}
	// unattended_tool (000021) must survive 000022 rewriting the check.
	failures := []string{"stopped", "interrupted", "unattended_tool"}
	for i, failure := range failures {
		n := int32(i + 1)
		if _, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
			SessionID: convID, Generation: 1, N: n, PromptID: fmt.Sprintf("conv-y-%d", n), Prompt: "x", SentAt: sent,
		}); err != nil {
			t.Fatalf("InsertConversationMessage: %v", err)
		}
		if _, err := q.CompleteSessionMessage(ctx, sqlc.CompleteSessionMessageParams{
			TurnID: fmt.Sprintf("turn-%d", n), CompletedAt: sent, Success: pgtype.Bool{Bool: false, Valid: true},
			Error: "The session stopped before this message finished", Failure: failure,
			SessionID: convID, Generation: 1, N: n,
		}); err != nil {
			t.Fatalf("complete with failure %q: %v", failure, err)
		}
	}
	if _, err := q.CompleteSessionMessage(ctx, sqlc.CompleteSessionMessageParams{
		TurnID: "turn-1", CompletedAt: sent, Success: pgtype.Bool{Bool: false, Valid: true},
		Error: "x", Failure: "halted", SessionID: convID, Generation: 1, N: 1,
	}); sqlState(err) != "23514" {
		t.Errorf("an unknown failure = %v, want a check violation (23514)", err)
	}
	got, err := q.ListSessionMessages(ctx, convID)
	if err != nil {
		t.Fatalf("ListConversationMessages: %v", err)
	}
	if len(got) != 3 || got[0].Failure != "stopped" || got[1].Failure != "interrupted" || got[2].Failure != "unattended_tool" {
		t.Errorf("messages = %+v, want failures stopped, interrupted and unattended_tool", got)
	}
}

// TestConversationEvents: a batch of events goes in with one statement and
// comes back in seq order via cursor paging; a duplicate seq is refused.
func TestConversationEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "22222222-2222-4222-8222-222222222222")
	createConversation(t, q, pool, convID, projectID, "running")

	base := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	const total = 1000
	// Rows go in with seq in reverse, so the heap order is the opposite of
	// seq order and a page read without ORDER BY seq comes back wrong.
	rows := make([]sqlc.SessionEvent, total)
	for i := 1; i <= total; i++ {
		rows[total-i] = sqlc.SessionEvent{
			SessionID:  convID,
			Seq:        int64(i),
			ReceivedAt: pgtype.Timestamptz{Time: base.Add(time.Duration(i) * time.Microsecond), Valid: true},
			Kind:       "message",
			Event:      []byte(fmt.Sprintf(`{"n":%d}`, i)),
		}
	}
	if n, err := q.AppendSessionEvents(ctx, appendParams(convID, 1, rows)); err != nil || n != total {
		t.Fatalf("InsertConversationEvents = %d, %v, want %d", n, err, total)
	}
	// A second copy of seq 1 hits the (conversation_id, seq) key.
	if _, err := q.AppendSessionEvents(ctx, appendParams(convID, 1, []sqlc.SessionEvent{rows[0]})); sqlState(err) != "23505" {
		t.Errorf("inserting a duplicate (conversation_id, seq) = %v, want a unique violation (23505)", err)
	}

	// Cursor paging: after = the last seq seen, limit caps the page. The
	// primary key index would return seq order by itself, so the reads run
	// with index scans off: only the query's ORDER BY seq can then order
	// them.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL enable_indexscan = off; SET LOCAL enable_bitmapscan = off; SET LOCAL enable_indexonlyscan = off`); err != nil {
		t.Fatalf("disable index scans: %v", err)
	}
	qtx := q.WithTx(tx)
	const limit = 200
	var lastSeq int64
	var got []sqlc.SessionEvent
	for {
		page, err := qtx.ListSessionEventsAfter(ctx, sqlc.ListSessionEventsAfterParams{
			SessionID: convID, After: lastSeq, RowLimit: limit,
		})
		if err != nil {
			t.Fatalf("ListConversationEventsAfter (after %d): %v", lastSeq, err)
		}
		for i, e := range page {
			if e.Seq != lastSeq+int64(i)+1 {
				t.Fatalf("seq %d where lastSeq + %d = %d expected", e.Seq, i+1, lastSeq+int64(i)+1)
			}
			if e.SessionID != convID || e.Kind != "message" {
				t.Fatalf("event = %+v", e)
			}
			wantAt := base.Add(time.Duration(e.Seq) * time.Microsecond)
			if !e.ReceivedAt.Time.Equal(wantAt) {
				t.Fatalf("seq %d received_at = %v, want %v", e.Seq, e.ReceivedAt.Time, wantAt)
			}
			var payload struct{ N int64 }
			if err := json.Unmarshal(e.Event, &payload); err != nil || payload.N != e.Seq {
				t.Fatalf("seq %d event = %s (%v), want n = %d", e.Seq, e.Event, err, e.Seq)
			}
		}
		got = append(got, page...)
		if len(page) == 0 {
			break
		}
		if len(page) > limit {
			t.Fatalf("page of %d exceeds limit %d", len(page), limit)
		}
		lastSeq = page[len(page)-1].Seq
		if len(page) < limit {
			break
		}
	}
	if len(got) != total {
		t.Fatalf("paged %d events, want %d (lastSeq %d)", len(got), total, lastSeq)
	}
}

// TestDeleteProjectCascades: deleting a project removes its conversations
// and their messages and events (ON DELETE CASCADE).
func TestDeleteProjectCascades(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "22222222-2222-4222-8222-222222222222")
	createConversation(t, q, pool, convID, projectID, "running")
	base := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	sent := pgtype.Timestamptz{Time: base, Valid: true}
	for _, m := range []sqlc.InsertSessionMessageParams{
		{SessionID: convID, Generation: 1, N: 1, PromptID: "conv-x-1", Prompt: "first", SentAt: sent},
		{SessionID: convID, Generation: 1, N: 2, PromptID: "conv-x-2", Prompt: "second", SentAt: sent},
	} {
		if _, err := q.InsertSessionMessage(ctx, m); err != nil {
			t.Fatalf("InsertConversationMessage: %v", err)
		}
	}
	rows := []sqlc.SessionEvent{
		{SessionID: convID, Seq: 1, ReceivedAt: pgtype.Timestamptz{Time: base, Valid: true}, Kind: "message", Event: []byte(`{}`)},
		{SessionID: convID, Seq: 2, ReceivedAt: pgtype.Timestamptz{Time: base.Add(time.Microsecond), Valid: true}, Kind: "message", Event: []byte(`{}`)},
	}
	if n, err := q.AppendSessionEvents(ctx, appendParams(convID, 1, rows)); err != nil || n != 2 {
		t.Fatalf("insert events = %d, %v, want 2", n, err)
	}

	if _, err := pool.Exec(ctx, `DELETE FROM projects WHERE id = $1`, projectID); err != nil {
		t.Fatalf("delete project: %v", err)
	}
	if _, err := q.GetSession(ctx, convID); err == nil {
		t.Error("GetConversation succeeded after the project was deleted")
	}
	var msgs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM session_messages WHERE session_id = $1`, convID).Scan(&msgs); err != nil {
		t.Fatalf("count messages: %v", err)
	}
	if msgs != 0 {
		t.Errorf("%d messages survive their project's delete, want 0", msgs)
	}
	var events int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM session_events WHERE session_id = $1`, convID).Scan(&events); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if events != 0 {
		t.Errorf("%d events survive their project's delete, want 0", events)
	}
}

// TestConversationStatusCheck: the status column only accepts the six
// states (queued since IMM-2413), on both the raw insert and the query path.
func TestConversationStatusCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	insert := func(id pgtype.UUID, status string) error {
		_, err := pool.Exec(ctx, `
			INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_name, model, status)
			VALUES ($1, $2, 'u1', 'h', 'p', 'm', $3)`, id, projectID, status)
		return err
	}
	ids := []pgtype.UUID{
		testUUID(t, "11111111-1111-4111-8111-111111111111"),
		testUUID(t, "22222222-2222-4222-8222-222222222222"),
		testUUID(t, "33333333-3333-4333-8333-333333333333"),
		testUUID(t, "44444444-4444-4444-8444-444444444444"),
		testUUID(t, "66666666-6666-4666-8666-666666666666"),
		testUUID(t, "77777777-7777-4777-8777-777777777777"),
	}
	for i, status := range []string{"running", "idle", "failed", "interrupted", "stopped", "queued"} {
		if err := insert(ids[i], status); err != nil {
			t.Errorf("inserting status %q failed: %v", status, err)
		}
	}
	if err := insert(testUUID(t, "55555555-5555-4555-8555-555555555555"), "bogus"); sqlState(err) != "23514" {
		t.Errorf("inserting status 'bogus' = %v, want a check violation (23514)", err)
	}
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{Status: "bogus", ID: ids[0], Generation: 1}); sqlState(err) != "23514" {
		t.Errorf("SetConversationStatus to 'bogus' = %v, want a check violation (23514)", err)
	}
}

// TestConversationSingleReply: single_reply (IMM-2222, migration 000020)
// is stored as created, read back by GetConversation and ListActivity,
// survives a status change, and defaults to false.
func TestConversationSingleReply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999998")
	newProject(t, pool, projectID, "single")
	single := testUUID(t, "33333333-3333-4333-8333-333333333331")
	plain := testUUID(t, "33333333-3333-4333-8333-333333333332")
	created, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: single, ProjectID: projectID, CreatedBy: "u1", HarnessKind: "h",
		ProviderName: "p", Model: "m", Status: "running", SingleReply: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	createConversation(t, q, pool, plain, projectID, "running")
	if !created.SingleReply {
		t.Error("CreateConversation returned single_reply false")
	}
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: single, Generation: created.Generation, Status: "stopped"}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[pgtype.UUID]bool{single: true, plain: false} {
		got, err := q.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.SingleReply != want {
			t.Errorf("GetConversation %v: single_reply %v, want %v", id, got.SingleReply, want)
		}
	}
	rows, err := q.ListActivity(ctx, sqlc.ListActivityParams{Statuses: []string{"running", "stopped"}, ProjectID: projectID, RowLimit: 10, AllProjects: true})
	if err != nil {
		t.Fatal(err)
	}
	marked := map[pgtype.UUID]bool{}
	for _, r := range rows {
		marked[r.ID] = r.SingleReply
	}
	if len(rows) != 2 || !marked[single] || marked[plain] {
		t.Errorf("ListActivity single_reply = %v over %d rows, want only the single-reply one", marked, len(rows))
	}
}

// TestMarkRunningSingleReplyFailed: the startup sweep marks a running
// single-reply conversation failed, not interrupted (IMM-2222), since no
// message can resume it; a plain one is interrupted as before.
func TestMarkRunningSingleReplyFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999997")
	newProject(t, pool, projectID, "sweep-single")
	single := testUUID(t, "44444444-4444-4444-8444-444444444441")
	plain := testUUID(t, "44444444-4444-4444-8444-444444444442")
	if _, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: single, ProjectID: projectID, CreatedBy: "u1", HarnessKind: "h",
		ProviderName: "p", Model: "m", Status: "running", SingleReply: true,
	}); err != nil {
		t.Fatal(err)
	}
	createConversation(t, q, pool, plain, projectID, "running")
	n, err := q.MarkRunningSessionsInterrupted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("swept %d, want 2", n)
	}
	for id, want := range map[pgtype.UUID]string{single: "failed", plain: "interrupted"} {
		got, err := q.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != want || got.Generation != 2 {
			t.Errorf("after the sweep %v: status %q generation %d, want %q at 2", id, got.Status, got.Generation, want)
		}
	}
}

// TestConversationUnattended: unattended (IMM-2217, migration 000021) is
// stored as created, read back by GetConversation, survives a status
// change and defaults to false; session_messages.failure takes
// 'unattended_tool' and still refuses a value it does not know.
func TestConversationUnattended(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999997")
	newProject(t, pool, projectID, "unattended")
	unattended := testUUID(t, "33333333-3333-4333-8333-333333333341")
	plain := testUUID(t, "33333333-3333-4333-8333-333333333342")
	created, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: unattended, ProjectID: projectID, CreatedBy: "u1", HarnessKind: "h",
		ProviderName: "p", Model: "m", Status: "running", Unattended: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	createConversation(t, q, pool, plain, projectID, "running")
	if !created.Unattended {
		t.Error("CreateConversation returned unattended false")
	}
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: unattended, Generation: created.Generation, Status: "stopped"}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[pgtype.UUID]bool{unattended: true, plain: false} {
		got, err := q.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Unattended != want {
			t.Errorf("GetConversation %v: unattended %v, want %v", id, got.Unattended, want)
		}
	}

	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC), Valid: true}
	if _, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
		SessionID: unattended, Generation: created.Generation, N: 1, PromptID: "conv-u-1", Prompt: "run ls", SentAt: sent,
	}); err != nil {
		t.Fatalf("InsertConversationMessage: %v", err)
	}
	complete := func(failure string) error {
		_, err := q.CompleteSessionMessage(ctx, sqlc.CompleteSessionMessageParams{
			TurnID: "turn-1", CompletedAt: sent, Success: pgtype.Bool{Bool: false, Valid: true},
			Error: "the agent attempted a tool", Failure: failure,
			SessionID: unattended, Generation: created.Generation, N: 1,
		})
		return err
	}
	if err := complete("unattended_tool_x"); sqlState(err) != "23514" {
		t.Errorf("an unknown failure = %v, want a check violation (23514)", err)
	}
	if err := complete("unattended_tool"); err != nil {
		t.Fatalf("CompleteConversationMessage unattended_tool: %v", err)
	}
	got, err := q.ListSessionMessages(ctx, unattended)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Failure != "unattended_tool" || got[0].Success.Bool {
		t.Errorf("messages = %+v, want one failed with unattended_tool", got)
	}
}

// TestConversationMessageTemperature: a message's temperature (IMM-2219,
// migration 000023) is stored and read back, 0 included, NULL means none,
// and the column refuses a value outside 0 to 2.
func TestConversationMessageTemperature(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999996")
	newProject(t, pool, projectID, "temperature")
	id := testUUID(t, "33333333-3333-4333-8333-333333333351")
	createConversation(t, q, pool, id, projectID, "running")
	conv, err := q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC), Valid: true}
	insert := func(n int32, temp pgtype.Float8) error {
		_, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
			SessionID: id, Generation: conv.Generation, N: n, PromptID: fmt.Sprintf("conv-t-%d", n), Prompt: "m", SentAt: sent,
			Temperature: temp,
		})
		return err
	}
	if err := insert(1, pgtype.Float8{Float64: 0, Valid: true}); err != nil {
		t.Fatalf("insert at 0: %v", err)
	}
	if err := insert(2, pgtype.Float8{}); err != nil {
		t.Fatalf("insert with none: %v", err)
	}
	for _, bad := range []float64{-0.5, 2.5} {
		if err := insert(3, pgtype.Float8{Float64: bad, Valid: true}); sqlState(err) != "23514" {
			t.Errorf("insert at %v = %v, want a check violation (23514)", bad, err)
		}
	}
	got, err := q.ListSessionMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].Temperature.Valid || got[0].Temperature.Float64 != 0 || got[1].Temperature.Valid {
		t.Errorf("messages = %+v, want temperature 0 then none", got)
	}
}

// TestConversationMessagePriority (IMM-2025): "process next" stores a
// priority on a still-queued message, fenced on the run's generation, and
// for a conversation nobody runs puts the message above every queued one,
// while it is idle or interrupted.
func TestConversationMessagePriority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "33333333-3333-4333-8333-333333333335")
	createConversation(t, q, pool, convID, projectID, "running")
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC), Valid: true}
	for n := int32(1); n <= 3; n++ {
		if _, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
			SessionID: convID, Generation: 1, N: n, PromptID: fmt.Sprintf("conv-p-%d", n), Prompt: "x", SentAt: sent,
		}); err != nil {
			t.Fatalf("InsertConversationMessage: %v", err)
		}
	}
	priorities := func() []int64 {
		t.Helper()
		ms, err := q.ListSessionMessages(ctx, convID)
		if err != nil {
			t.Fatalf("ListConversationMessages: %v", err)
		}
		var out []int64
		for _, m := range ms {
			out = append(out, m.Priority)
		}
		return out
	}
	if got := priorities(); !reflect.DeepEqual(got, []int64{0, 0, 0}) {
		t.Fatalf("priorities of new messages = %v, want all 0", got)
	}

	set := func(gen int64, n int32, p int64) int64 {
		t.Helper()
		rows, err := q.SetSessionMessagePriority(ctx, sqlc.SetSessionMessagePriorityParams{
			SessionID: convID, Generation: gen, N: n, Priority: p,
		})
		if err != nil {
			t.Fatalf("SetConversationMessagePriority: %v", err)
		}
		return rows
	}
	if rows := set(2, 3, 1); rows != 0 {
		t.Errorf("a superseded run's write changed %d rows, want 0", rows)
	}
	if rows := set(1, 3, 1); rows != 1 {
		t.Errorf("the run's write changed %d rows, want 1", rows)
	}
	if got := priorities(); !reflect.DeepEqual(got, []int64{0, 0, 1}) {
		t.Errorf("priorities after moving 3 = %v, want [0 0 1]", got)
	}
	if _, err := q.ConsumeSessionMessage(ctx, sqlc.ConsumeSessionMessageParams{
		SessionID: convID, Generation: 1, N: 1, ConsumedAt: sent,
	}); err != nil {
		t.Fatalf("ConsumeConversationMessage: %v", err)
	}
	if rows := set(1, 1, 9); rows != 0 {
		t.Errorf("moving a consumed message changed %d rows, want 0", rows)
	}
	if rows := set(1, 99, 9); rows != 0 {
		t.Errorf("moving a message that does not exist changed %d rows, want 0", rows)
	}

	prioritize := func(n int32) int64 {
		t.Helper()
		rows, err := q.PrioritizeSessionMessage(ctx, sqlc.PrioritizeSessionMessageParams{SessionID: convID, N: n})
		if err != nil {
			t.Fatalf("PrioritizeConversationMessage: %v", err)
		}
		return rows
	}
	// Running: another run owns the queue.
	if rows := prioritize(2); rows != 0 {
		t.Errorf("a running conversation's message changed %d rows, want 0", rows)
	}
	for _, status := range []string{"idle", "interrupted"} {
		if _, err := pool.Exec(ctx, `UPDATE sessions SET status = $2 WHERE id = $1`, convID, status); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE session_messages SET priority = 0 WHERE session_id = $1 AND n = 2`, convID); err != nil {
			t.Fatal(err)
		}
		if rows := prioritize(2); rows != 1 {
			t.Errorf("an %s conversation's message changed %d rows, want 1", status, rows)
		}
		// Above message 3's 1; the consumed message 1 is not queued, so it
		// does not count.
		if got := priorities(); !reflect.DeepEqual(got, []int64{0, 2, 1}) {
			t.Errorf("priorities after moving 2 in an %s conversation = %v, want [0 2 1]", status, got)
		}
	}
	if rows := prioritize(1); rows != 0 {
		t.Errorf("a consumed message changed %d rows, want 0", rows)
	}
	if _, err := pool.Exec(ctx, `UPDATE sessions SET status = 'stopped' WHERE id = $1`, convID); err != nil {
		t.Fatal(err)
	}
	if rows := prioritize(3); rows != 0 {
		t.Errorf("a stopped conversation's message changed %d rows, want 0", rows)
	}
}

// TestCancelQueuedSessionMessage (IMM-2786): a queued message of a
// conversation nobody runs is settled as failed "cancelled" and kept, while
// the conversation is idle or interrupted; a running, stopped or consumed
// one, a completed message, an unknown one and a repeat change nothing, and
// the others of the conversation are left alone.
func TestCancelQueuedSessionMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-99999999999a")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "33333333-3333-4333-8333-33333333339a")
	createConversation(t, q, pool, convID, projectID, "running")
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC), Valid: true}
	for n := int32(1); n <= 4; n++ {
		if _, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
			SessionID: convID, Generation: 1, N: n, PromptID: fmt.Sprintf("conv-c-%d", n), Prompt: "x", SentAt: sent,
		}); err != nil {
			t.Fatalf("InsertSessionMessage: %v", err)
		}
	}
	if _, err := q.ConsumeSessionMessage(ctx, sqlc.ConsumeSessionMessageParams{SessionID: convID, Generation: 1, N: 1, ConsumedAt: sent}); err != nil {
		t.Fatal(err)
	}
	cancel := func(n int32) int64 {
		t.Helper()
		rows, err := q.CancelQueuedSessionMessage(ctx, sqlc.CancelQueuedSessionMessageParams{
			SessionID: convID, N: n, CompletedAt: sent, Error: "cancelled before it was sent",
		})
		if err != nil {
			t.Fatalf("CancelQueuedSessionMessage: %v", err)
		}
		return rows
	}
	if rows := cancel(2); rows != 0 {
		t.Errorf("a running conversation's message changed %d rows, want 0 (another run owns the queue)", rows)
	}
	if _, err := pool.Exec(ctx, `UPDATE sessions SET status = 'idle' WHERE id = $1`, convID); err != nil {
		t.Fatal(err)
	}
	if rows := cancel(1); rows != 0 {
		t.Errorf("a consumed message changed %d rows, want 0", rows)
	}
	if rows := cancel(99); rows != 0 {
		t.Errorf("an unknown message changed %d rows, want 0", rows)
	}
	if rows := cancel(2); rows != 1 {
		t.Fatalf("an idle conversation's queued message changed %d rows, want 1", rows)
	}
	if rows := cancel(2); rows != 0 {
		t.Errorf("a repeat changed %d rows, want 0", rows)
	}
	if _, err := pool.Exec(ctx, `UPDATE sessions SET status = 'interrupted' WHERE id = $1`, convID); err != nil {
		t.Fatal(err)
	}
	if rows := cancel(3); rows != 1 {
		t.Errorf("an interrupted conversation's queued message changed %d rows, want 1", rows)
	}
	if _, err := pool.Exec(ctx, `UPDATE sessions SET status = 'stopped' WHERE id = $1`, convID); err != nil {
		t.Fatal(err)
	}
	if rows := cancel(4); rows != 0 {
		t.Errorf("a stopped conversation's message changed %d rows, want 0", rows)
	}
	ms, err := q.ListSessionMessages(ctx, convID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		cancelled := m.N == 2 || m.N == 3
		if cancelled != (m.Failure == "cancelled") || cancelled != (m.CompletedAt.Valid && !m.Queued && m.Success.Valid && !m.Success.Bool && m.Error == "cancelled before it was sent") {
			t.Errorf("message %d = failure %q queued %v completed %v success %v error %q, cancelled want %v", m.N, m.Failure, m.Queued, m.CompletedAt.Valid, m.Success, m.Error, cancelled)
		}
		if m.N == 4 && !m.Queued {
			t.Error("message 4 of the stopped conversation is no longer queued")
		}
	}
}

// TestConversationMessageTurnInterrupted (IMM-2026, migration 000004):
// session_messages.failure takes 'turn_interrupted', apart from
// 'interrupted', and still refuses a value it does not know.
func TestConversationMessageTurnInterrupted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999996")
	newProject(t, pool, projectID, "turn-interrupted")
	id := testUUID(t, "33333333-3333-4333-8333-333333333351")
	createConversation(t, q, pool, id, projectID, "running")
	conv, err := q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	created := conv
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC), Valid: true}
	if _, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
		SessionID: id, Generation: created.Generation, N: 1, PromptID: "conv-t-1", Prompt: "go", SentAt: sent,
	}); err != nil {
		t.Fatalf("InsertConversationMessage: %v", err)
	}
	complete := func(failure string) error {
		_, err := q.CompleteSessionMessage(ctx, sqlc.CompleteSessionMessageParams{
			TurnID: "turn-1", CompletedAt: sent, Success: pgtype.Bool{Bool: false, Valid: true},
			Error: "interrupted", Failure: failure, SessionID: id, Generation: created.Generation, N: 1,
		})
		return err
	}
	if err := complete("turn_interrupted_x"); sqlState(err) != "23514" {
		t.Errorf("an unknown failure = %v, want a check violation (23514)", err)
	}
	if err := complete("turn_interrupted"); err != nil {
		t.Fatalf("CompleteConversationMessage turn_interrupted: %v", err)
	}
	got, err := q.ListSessionMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Failure != "turn_interrupted" {
		t.Errorf("messages = %+v, want one failed with turn_interrupted", got)
	}
}

// TestConversationMessageCancelled (IMM-2452, migration 000007):
// session_messages.failure takes 'cancelled', keeps the values before
// it, and still refuses one it does not know.
func TestConversationMessageCancelled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999995")
	newProject(t, pool, projectID, "turn-cancelled")
	id := testUUID(t, "33333333-3333-4333-8333-333333333352")
	createConversation(t, q, pool, id, projectID, "running")
	conv, err := q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC), Valid: true}
	for n := int32(1); n <= 2; n++ {
		if _, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
			SessionID: id, Generation: conv.Generation, N: n, PromptID: fmt.Sprintf("conv-c-%d", n), Prompt: "go", SentAt: sent,
		}); err != nil {
			t.Fatalf("InsertConversationMessage %d: %v", n, err)
		}
	}
	complete := func(n int32, failure string) error {
		_, err := q.CompleteSessionMessage(ctx, sqlc.CompleteSessionMessageParams{
			TurnID: "turn-1", CompletedAt: sent, Success: pgtype.Bool{Bool: false, Valid: true},
			Error: "cancelled", Failure: failure, SessionID: id, Generation: conv.Generation, N: n,
		})
		return err
	}
	if err := complete(1, "canceled"); sqlState(err) != "23514" {
		t.Errorf("an unknown failure = %v, want a check violation (23514)", err)
	}
	if err := complete(1, "cancelled"); err != nil {
		t.Fatalf("CompleteConversationMessage cancelled: %v", err)
	}
	if err := complete(2, "turn_interrupted"); err != nil {
		t.Fatalf("CompleteConversationMessage turn_interrupted: %v", err)
	}
	got, err := q.ListSessionMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Failure != "cancelled" || got[1].Failure != "turn_interrupted" {
		t.Errorf("messages = %+v, want cancelled then turn_interrupted", got)
	}
}

// TestDeleteConversation (IMM-2449): DeleteConversation deletes one
// conversation of the project that no run owns, and its messages, events
// and attachments with it by cascade; it leaves a conversation of another
// project (the project term), a running or queued one (the status term)
// and every other conversation (the id term) alone.
func TestDeleteConversation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999991")
	other := testUUID(t, "99999999-9999-4999-8999-999999999992")
	newProject(t, pool, project, "del-a")
	newProject(t, pool, other, "del-b")
	target := testUUID(t, "22222222-2222-4222-8222-222222222221")
	sibling := testUUID(t, "22222222-2222-4222-8222-222222222222")
	running := testUUID(t, "22222222-2222-4222-8222-222222222223")
	queued := testUUID(t, "22222222-2222-4222-8222-222222222224")
	base := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	for i, c := range []struct {
		id     pgtype.UUID
		status string
	}{{target, "running"}, {sibling, "running"}, {running, "running"}, {queued, "running"}} {
		createConversation(t, q, pool, c.id, project, c.status)
		if _, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
			SessionID: c.id, Generation: 1, N: 1, PromptID: fmt.Sprintf("conv-%d-1", i), Prompt: "hello",
			SentAt: pgtype.Timestamptz{Time: base, Valid: true},
		}); err != nil {
			t.Fatalf("InsertConversationMessage: %v", err)
		}
		rows := []sqlc.SessionEvent{{SessionID: c.id, Seq: 1, ReceivedAt: pgtype.Timestamptz{Time: base, Valid: true}, Kind: "message", Event: []byte(`{}`)}}
		if n, err := q.AppendSessionEvents(ctx, appendParams(c.id, 1, rows)); err != nil || n != 1 {
			t.Fatalf("insert event = %d, %v", n, err)
		}
		aid := testUUID(t, fmt.Sprintf("33333333-3333-4333-8333-33333333333%d", i))
		if err := q.InsertSessionAttachment(ctx, sqlc.InsertSessionAttachmentParams{
			ID: aid, SessionID: c.id, MediaType: "image/png", Data: []byte("png"),
		}); err != nil {
			t.Fatalf("InsertConversationAttachment: %v", err)
		}
	}
	setStatus := func(id pgtype.UUID, status string) {
		t.Helper()
		if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: id, Generation: 1, Status: status}); err != nil {
			t.Fatalf("SetConversationStatus %s: %v", status, err)
		}
	}
	setStatus(target, "idle")
	setStatus(sibling, "stopped")
	setStatus(queued, "queued")
	left := func(id pgtype.UUID) string {
		t.Helper()
		var convs, msgs, events, atts int
		for _, c := range []struct {
			q   string
			out *int
		}{
			{`SELECT count(*) FROM sessions WHERE id = $1`, &convs},
			{`SELECT count(*) FROM session_messages WHERE session_id = $1`, &msgs},
			{`SELECT count(*) FROM session_events WHERE session_id = $1`, &events},
			{`SELECT count(*) FROM session_attachments WHERE session_id = $1`, &atts},
		} {
			if err := pool.QueryRow(ctx, c.q, id).Scan(c.out); err != nil {
				t.Fatalf("%s: %v", c.q, err)
			}
		}
		return fmt.Sprintf("row=%d messages=%d events=%d attachments=%d", convs, msgs, events, atts)
	}
	const all, none = "row=1 messages=1 events=1 attachments=1", "row=0 messages=0 events=0 attachments=0"
	del := func(id, in pgtype.UUID) int64 {
		t.Helper()
		n, err := q.DeleteSession(ctx, sqlc.DeleteSessionParams{ID: id, ProjectID: in})
		if err != nil {
			t.Fatalf("DeleteConversation: %v", err)
		}
		return n
	}
	if n := del(target, other); n != 0 || left(target) != all {
		t.Errorf("delete through another project = %d rows, left %s; want 0 and all of it", n, left(target))
	}
	for name, id := range map[string]pgtype.UUID{"running": running, "queued": queued} {
		if n := del(id, project); n != 0 || left(id) != all {
			t.Errorf("delete of a %s one = %d rows, left %s; want 0 and all of it", name, n, left(id))
		}
	}
	if n := del(target, project); n != 1 {
		t.Fatalf("delete = %d rows, want 1", n)
	}
	if got := left(target); got != none {
		t.Errorf("after the delete: %s, want %s", got, none)
	}
	for name, id := range map[string]pgtype.UUID{"sibling": sibling, "running": running, "queued": queued} {
		if got := left(id); got != all {
			t.Errorf("%s after another's delete: %s, want %s", name, got, all)
		}
	}
	// The cascade is what deletes the children, so every table that
	// references conversations must cascade (conversations itself too, for a
	// child, IMM-2652): a new one that does not would
	// fail every delete with a foreign key violation.
	fks, err := pool.Query(ctx, `SELECT conrelid::regclass::text, confdeltype::text FROM pg_constraint
		WHERE contype = 'f' AND confrelid = 'sessions'::regclass ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer fks.Close()
	var got []string
	for fks.Next() {
		var table, action string
		if err := fks.Scan(&table, &action); err != nil {
			t.Fatal(err)
		}
		got = append(got, table+":"+action)
	}
	if err := fks.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"session_attachments:c", "session_branches:c", "session_dismissals:c", "session_ends:c", "session_events:c", "session_goal_proposals:c", "session_goals:c", "session_harness_cli:c", "session_message_mentions:c", "session_messages:c", "session_participants:c", "session_permission_modes:c", "session_personal_mcp:c", "session_profiles:c", "session_pull_requests:c", "session_reads:c", "session_repos_released:c", "session_resources:c", "session_subscription_shares:c", "session_undelivered_results:c", "sessions:c"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("foreign keys onto conversations = %v, want %v (each ON DELETE CASCADE)", got, want)
	}
}

// TestListProjectConversationIDsByStatus (IMM-2449): the project's
// conversations in any of the statuses, oldest first, at most row_limit.
func TestListProjectConversationIDsByStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999993")
	other := testUUID(t, "99999999-9999-4999-8999-999999999994")
	newProject(t, pool, project, "list-a")
	newProject(t, pool, other, "list-b")
	ids := []pgtype.UUID{
		testUUID(t, "44444444-4444-4444-8444-444444444441"),
		testUUID(t, "44444444-4444-4444-8444-444444444442"),
		testUUID(t, "44444444-4444-4444-8444-444444444443"),
		testUUID(t, "44444444-4444-4444-8444-444444444444"),
	}
	statuses := []string{"queued", "idle", "queued", "stopped"}
	base := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	for i, id := range ids {
		createConversation(t, q, pool, id, project, statuses[i])
		// Created in reverse id order, so the order is by created_at.
		if _, err := pool.Exec(ctx, `UPDATE sessions SET created_at = $2 WHERE id = $1`, id, base.Add(-time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	createConversation(t, q, pool, testUUID(t, "44444444-4444-4444-8444-444444444445"), other, "queued")
	list := func(limit int32, st ...string) []pgtype.UUID {
		t.Helper()
		got, err := q.ListProjectSessionIDsByStatus(ctx, sqlc.ListProjectSessionIDsByStatusParams{ProjectID: project, Statuses: st, RowLimit: limit})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got, want := list(10, "queued"), []pgtype.UUID{ids[2], ids[0]}; !reflect.DeepEqual(got, want) {
		t.Errorf("queued = %v, want %v (oldest first, this project only)", got, want)
	}
	if got, want := list(10, "queued", "idle"), []pgtype.UUID{ids[2], ids[1], ids[0]}; !reflect.DeepEqual(got, want) {
		t.Errorf("queued,idle = %v, want %v", got, want)
	}
	if got, want := list(1, "queued", "idle"), []pgtype.UUID{ids[2]}; !reflect.DeepEqual(got, want) {
		t.Errorf("limit 1 = %v, want %v", got, want)
	}
	// The count a bulk delete's confirmation names: the same filter.
	for _, c := range []struct {
		st   []string
		want int64
	}{{[]string{"queued"}, 2}, {[]string{"queued", "idle"}, 3}, {[]string{"failed"}, 0}} {
		n, err := q.CountProjectSessionsByStatus(ctx, sqlc.CountProjectSessionsByStatusParams{ProjectID: project, Statuses: c.st})
		if err != nil {
			t.Fatal(err)
		}
		if n != c.want {
			t.Errorf("count %v = %d, want %d (this project only)", c.st, n, c.want)
		}
	}
}

// TestLatestConversationContextUsage (IMM-2455, migration 000008): the
// newest context_usage event of the conversation, past later events of
// other kinds and never another conversation's; no rows without one; and
// the partial index the query is written for exists.
func TestLatestConversationContextUsage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999996")
	newProject(t, pool, projectID, "context-usage")
	id := testUUID(t, "33333333-3333-4333-8333-333333333353")
	other := testUUID(t, "33333333-3333-4333-8333-333333333354")
	createConversation(t, q, pool, id, projectID, "running")
	createConversation(t, q, pool, other, projectID, "running")
	if _, err := q.LatestSessionContextUsage(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("with no reading = %v, want no rows", err)
	}
	at := pgtype.Timestamptz{Time: time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC), Valid: true}
	add := func(conv pgtype.UUID, seqs []int64, kinds []string) {
		t.Helper()
		c, err := q.GetSession(ctx, conv)
		if err != nil {
			t.Fatal(err)
		}
		evs := make([]string, len(seqs))
		ats := make([]pgtype.Timestamptz, len(seqs))
		for i := range seqs {
			evs[i] = fmt.Sprintf(`{"n":%d}`, seqs[i])
			ats[i] = at
		}
		if _, err := q.AppendSessionEvents(ctx, sqlc.AppendSessionEventsParams{
			Seqs: seqs, ReceivedAts: ats, Kinds: kinds, Events: evs, SessionID: conv, Generation: c.Generation,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(id, []int64{1, 2, 3, 4}, []string{"context_usage", "context_usage", "message", "usage"})
	add(other, []int64{1, 2, 3, 4, 5}, []string{"message", "context_usage", "message", "message", "context_usage"})
	got, err := q.LatestSessionContextUsage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Seq != 2 || string(got.Event) != `{"n": 2}` && string(got.Event) != `{"n":2}` {
		t.Errorf("latest = seq %d %s, want seq 2", got.Seq, got.Event)
	}
	var def string
	// Scoped to this test's schema: pg_indexes spans every schema, and
	// indexdef on one a parallel test is dropping fails with "could not
	// open relation".
	if err := pool.QueryRow(ctx, `SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'session_events_context_usage_idx'`).Scan(&def); err != nil {
		t.Fatalf("the partial index: %v", err)
	}
	if !strings.Contains(def, "WHERE (kind = 'context_usage'::text)") {
		t.Errorf("index = %s, want partial on kind = 'context_usage'", def)
	}
}

// TestListSessionsByProjectTopLevel (IMM-2899): top_level keeps only sessions
// no parent started, and the term is in the WHERE, so it is applied before the
// page is cut. The child is the newest row, so a filter applied after the LIMIT
// would cut the page to the child and then drop it, leaving it empty.
func TestListSessionsByProjectTopLevel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newActivityFixture(t)
	older := f.add(t, 1, f.pa1, "idle", "m", 1)
	parent := f.add(t, 2, f.pa1, "running", "m", 2)
	child, err := f.child(t, 3, f.pa1, parent, "running", "toolu_1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.child(t, 4, f.pa1, child.ID, "running", "toolu_2"); err != nil {
		t.Fatal(err)
	}
	// The children are the newest rows, whatever the clock of the fixture.
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET updated_at = now() WHERE parent_session_id IS NOT NULL`); err != nil {
		t.Fatal(err)
	}

	all, err := f.q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{ProjectID: f.pa1, RowLimit: 10})
	if err != nil || len(all) != 4 {
		t.Fatalf("without top_level = %d rows, err %v, want all 4", len(all), err)
	}
	top, err := f.q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{ProjectID: f.pa1, TopLevel: true, RowLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(top) != 2 || top[0].ID != parent || top[1].ID != older {
		t.Errorf("top_level = %v, want the parent then the older root", idsFromConversations(top))
	}
	one, err := f.q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{ProjectID: f.pa1, TopLevel: true, RowLimit: 1})
	if err != nil || len(one) != 1 || one[0].ID != parent {
		t.Errorf("top_level with limit 1 = %v, err %v, want the parent: the filter must come before the LIMIT", idsFromConversations(one), err)
	}
}

// TestCountSessionChildren (IMM-2899): direct children only, grouped by parent;
// a grandchild counts for its own parent, not the root, and a session with no
// child has no row.
func TestCountSessionChildren(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newActivityFixture(t)
	root := f.add(t, 1, f.pa1, "running", "m", 1)
	lone := f.add(t, 2, f.pa1, "running", "m", 2)
	c1, err := f.child(t, 3, f.pa1, root, "running", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.child(t, 4, f.pa1, root, "idle", "t2"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.child(t, 5, f.pa1, c1.ID, "running", "t3"); err != nil {
		t.Fatal(err)
	}
	rows, err := f.q.CountSessionChildren(ctx, []pgtype.UUID{root, c1.ID, lone})
	if err != nil {
		t.Fatal(err)
	}
	got := map[pgtype.UUID]int64{}
	for _, r := range rows {
		got[r.ParentSessionID] = r.Children
	}
	if len(got) != 2 || got[root] != 2 || got[c1.ID] != 1 {
		t.Errorf("counts = %v, want root 2 (not 3 with its grandchild), child 1, and no row for a session with none", got)
	}
}

// TestListSessionChildren (IMM-2899): a session's direct children, oldest
// first; a grandchild and a root are not in it.
func TestListSessionChildren(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newActivityFixture(t)
	root := f.add(t, 1, f.pa1, "running", "m", 1)
	c1, err := f.child(t, 3, f.pa1, root, "running", "t1")
	if err != nil {
		t.Fatal(err)
	}
	c2, err := f.child(t, 4, f.pa1, root, "idle", "t2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.child(t, 5, f.pa1, c1.ID, "running", "t3"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET created_at = now() - interval '1 hour' WHERE id = $1`, c2.ID); err != nil {
		t.Fatal(err)
	}
	kids, err := f.q.ListSessionChildren(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(kids) != 2 || kids[0].ID != c2.ID || kids[1].ID != c1.ID {
		t.Errorf("children = %v, want the older then the newer, no grandchild", kids)
	}
}
