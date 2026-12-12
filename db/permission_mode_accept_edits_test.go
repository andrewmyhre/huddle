package db

import (
	"context"
	"testing"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Migration 000024 (IMM-2579), against Postgres: the tables take accept_edits
// as a mode and as a previous mode, for a conversation and for a project
// default, and still refuse any other value.
func TestPermissionModeAcceptEdits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "a3400000-0000-4000-8000-0000000000a4")
	if _, err := q.CreateProject(ctx, projectIn(t, DefaultOrganizationID, "a3400000-0000-4000-8000-0000000000a4", "edits-mode")); err != nil {
		t.Fatal(err)
	}
	conv := testUUID(t, "a3400000-0000-4000-8000-0000000000c1")
	if _, err := pool.Exec(ctx, `INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_name, model, status)
		VALUES ($1, $2, 'u1', 'claude-agent-sdk', 'p', 'm', 'idle')`, conv, project); err != nil {
		t.Fatal(err)
	}
	set := func(mode, audit string) sqlc.SetSessionPermissionModeRow {
		t.Helper()
		r, err := q.SetSessionPermissionMode(ctx, sqlc.SetSessionPermissionModeParams{
			SessionID: conv, Mode: mode, SetBy: "u1", Actor: "u1", AuditID: testUUID(t, audit), ProjectID: project, Subject: "conversation c1"})
		if err != nil {
			t.Fatalf("set %s: %v", mode, err)
		}
		return r
	}
	if r := set("accept_edits", "a3400000-0000-4000-8000-0000000000d1"); r.Mode != "accept_edits" || r.PreviousMode != "ask" {
		t.Fatalf("set = %+v, want accept_edits from ask", r)
	}
	if r := set("auto", "a3400000-0000-4000-8000-0000000000d2"); r.Mode != "auto" || r.PreviousMode != "accept_edits" {
		t.Fatalf("set = %+v, want auto from accept_edits (previous_mode takes the new value)", r)
	}
	if _, err := q.SetSessionPermissionMode(ctx, sqlc.SetSessionPermissionModeParams{
		SessionID: conv, Mode: "accept-edits", SetBy: "u1", Actor: "u1", AuditID: testUUID(t, "a3400000-0000-4000-8000-0000000000d3"), ProjectID: project, Subject: "x"}); err == nil {
		t.Fatal("a misspelt mode was stored")
	}
	// The audit actor is its own argument (IMM-3235): a workflow step's mode
	// is set by "workflow run" and audited as the run's starter.
	if _, err := q.SetSessionPermissionMode(ctx, sqlc.SetSessionPermissionModeParams{
		SessionID: conv, Mode: "accept_edits", SetBy: "workflow run", Actor: "u3", AuditID: testUUID(t, "a3400000-0000-4000-8000-0000000000d4"), ProjectID: project, Subject: "conversation c1"}); err != nil {
		t.Fatal(err)
	}
	var actor string
	if err := pool.QueryRow(ctx, `SELECT actor FROM project_audit_events WHERE id = $1`, testUUID(t, "a3400000-0000-4000-8000-0000000000d4")).Scan(&actor); err != nil || actor != "u3" {
		t.Fatalf("audit actor = %q, %v, want u3", actor, err)
	}
	if row, err := q.GetSessionPermissionMode(ctx, conv); err != nil || row.SetBy != "workflow run" {
		t.Fatalf("set_by = %+v, %v, want workflow run", row, err)
	}
	p, err := q.SetProjectPermissionMode(ctx, sqlc.SetProjectPermissionModeParams{ProjectID: project, Mode: "accept_edits", SetBy: "u2", AuditID: testUUID(t, "a3400000-0000-4000-8000-0000000000e1")})
	if err != nil || p.Mode != "accept_edits" || p.PreviousMode != "ask" {
		t.Fatalf("project default = %+v, %v, want accept_edits from ask", p, err)
	}
}
