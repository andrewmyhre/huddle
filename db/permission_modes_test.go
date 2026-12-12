package db

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Migration 000020 and the queries of IMM-2581, against Postgres.

// TestPermissionModeQueries: no row reads as no rows (ask); a set returns
// the mode and the one it replaced, and writes the project's audit row only
// when the mode changed, naming both, in the same statement; a project
// default is copied into a new conversation unless it is ask or the
// conversation already has a mode; the table refuses a mode other than ask
// or auto and an empty setter; and deleting the conversation or the project
// takes its rows.
func TestPermissionModeQueries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "a3000000-0000-4000-8000-0000000000a3")
	if _, err := q.CreateProject(ctx, projectIn(t, DefaultOrganizationID, "a3000000-0000-4000-8000-0000000000a3", "modes")); err != nil {
		t.Fatal(err)
	}
	conv := testUUID(t, "a3100000-0000-4000-8000-0000000000c1")
	if _, err := pool.Exec(ctx, `INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_name, model, status)
		VALUES ($1, $2, 'u1', 'claude-agent-sdk', 'p', 'm', 'idle')`, conv, project); err != nil {
		t.Fatal(err)
	}
	audits := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT actor || '|' || kind || '|' || action || '|' || subject FROM project_audit_events
			WHERE project_id = $1 AND kind = 'permission_mode' ORDER BY at, id`, project)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	set := func(mode string, audit string) sqlc.SetSessionPermissionModeRow {
		t.Helper()
		r, err := q.SetSessionPermissionMode(ctx, sqlc.SetSessionPermissionModeParams{
			SessionID: conv, Mode: mode, SetBy: "u1", Actor: "u1", AuditID: testUUID(t, audit), ProjectID: project, Subject: "conversation c1"})
		if err != nil {
			t.Fatalf("set %s: %v", mode, err)
		}
		return r
	}

	if _, err := q.GetSessionPermissionMode(ctx, conv); err == nil {
		t.Fatal("a conversation with no mode read one, want no rows")
	}
	if r := set("auto", "a3200000-0000-4000-8000-0000000000d1"); r.Mode != "auto" || r.PreviousMode != "ask" {
		t.Fatalf("first set = %+v, want auto from ask", r)
	}
	if r := set("auto", "a3200000-0000-4000-8000-0000000000d2"); r.Mode != "auto" || r.PreviousMode != "auto" {
		t.Fatalf("repeat = %+v, want auto from auto", r)
	}
	if r := set("ask", "a3200000-0000-4000-8000-0000000000d3"); r.Mode != "ask" || r.PreviousMode != "auto" {
		t.Fatalf("back = %+v, want ask from auto", r)
	}
	if got, want := audits(), []string{"u1|permission_mode|set|conversation c1: ask -> auto", "u1|permission_mode|set|conversation c1: auto -> ask"}; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("audit rows = %v, want %v (a repeat writes none)", got, want)
	}
	if _, err := q.SetSessionPermissionMode(ctx, sqlc.SetSessionPermissionModeParams{
		SessionID: conv, Mode: "yolo", SetBy: "u1", Actor: "u1", AuditID: testUUID(t, "a3200000-0000-4000-8000-0000000000d4"), ProjectID: project, Subject: "x"}); err == nil {
		t.Fatal("a mode other than ask and auto was stored")
	}
	if _, err := q.SetSessionPermissionMode(ctx, sqlc.SetSessionPermissionModeParams{
		SessionID: conv, Mode: "auto", SetBy: "", Actor: "", AuditID: testUUID(t, "a3200000-0000-4000-8000-0000000000d5"), ProjectID: project, Subject: "x"}); err == nil {
		t.Fatal("an empty setter was stored")
	}
	if got := audits(); len(got) != 2 {
		t.Fatalf("a refused write left audit rows: %v", got)
	}

	// The project default, and its copy into a new conversation.
	if _, err := q.GetProjectPermissionMode(ctx, project); err == nil {
		t.Fatal("a project with no default read one")
	}
	other := testUUID(t, "a3100000-0000-4000-8000-0000000000c2")
	third := testUUID(t, "a3100000-0000-4000-8000-0000000000c3")
	for _, id := range []string{"a3100000-0000-4000-8000-0000000000c2", "a3100000-0000-4000-8000-0000000000c3"} {
		if _, err := pool.Exec(ctx, `INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_name, model, status)
			VALUES ($1, $2, 'u1', 'claude-agent-sdk', 'p', 'm', 'idle')`, id, project); err != nil {
			t.Fatal(err)
		}
	}
	// inherit copies the effective default the caller resolved (IMM-2928).
	inherit := func(session pgtype.UUID) {
		t.Helper()
		d, err := q.GetPermissionModeDefaults(ctx, project)
		if err != nil {
			t.Fatal(err)
		}
		if d.OrganizationMode.Valid || d.InstallMode.Valid {
			t.Fatalf("defaults = %+v, want the organization and install unset", d)
		}
		if !d.ProjectMode.Valid || d.ProjectMode.String == "ask" {
			return // the server copies nothing for ask or no default
		}
		if err := q.InheritPermissionMode(ctx, sqlc.InheritPermissionModeParams{SessionID: session, Mode: d.ProjectMode.String, SetBy: "project default"}); err != nil {
			t.Fatal(err)
		}
	}
	inherit(other)
	if _, err := q.GetSessionPermissionMode(ctx, other); err == nil {
		t.Fatal("a conversation inherited a default that was never set")
	}
	pset := func(mode, audit string) sqlc.SetProjectPermissionModeRow {
		t.Helper()
		r, err := q.SetProjectPermissionMode(ctx, sqlc.SetProjectPermissionModeParams{ProjectID: project, Mode: mode, SetBy: "u2", AuditID: testUUID(t, audit)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := pset("auto", "a3200000-0000-4000-8000-0000000000e1"); r.Mode != "auto" || !r.Inserted {
		t.Fatalf("project set = %+v, want a new auto row", r)
	}
	inherit(other)
	row, err := q.GetSessionPermissionMode(ctx, other)
	if err != nil || row.Mode != "auto" || row.SetBy != "project default" {
		t.Fatalf("inherited = %+v, %v, want auto set by the project default", row, err)
	}
	// A conversation that already has a mode keeps it.
	inherit(conv)
	if row, _ := q.GetSessionPermissionMode(ctx, conv); row.Mode != "ask" {
		t.Fatalf("an existing mode was overwritten by the default: %+v", row)
	}
	// A default of ask copies nothing.
	if r := pset("ask", "a3200000-0000-4000-8000-0000000000e2"); r.Inserted || r.PreviousMode != "auto" {
		t.Fatalf("project set = %+v, want ask from auto on the existing row", r)
	}
	inherit(third)
	if _, err := q.GetSessionPermissionMode(ctx, third); err == nil {
		t.Fatal("a default of ask was copied")
	}
	if got := audits(); len(got) != 4 || got[2] != "u2|permission_mode|set|project default: inherit -> auto" || got[3] != "u2|permission_mode|set|project default: auto -> ask" {
		t.Fatalf("audit rows = %v", got)
	}

	// Deleting a conversation takes its mode.
	if _, err := pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetSessionPermissionMode(ctx, other); err == nil {
		t.Fatal("a deleted conversation's mode survived")
	}
}
