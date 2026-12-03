package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Migration 000076 and the queries of IMM-2928 (a default permission mode at
// the install, organization and project tiers), against Postgres. Runs only
// where HUDDLE_TEST_DATABASE_URL is set (CI).

func modeText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }

// TestDefaultPermissionModeTiers: GetPermissionModeDefaults returns each
// tier's own value and NULL for a tier that has none; the organization and
// install writes touch only their mode column, so the default provider and
// the project limit on the same rows survive; a mode other than the three is
// refused by the column's CHECK; NULL clears; and no such project is no rows.
func TestDefaultPermissionModeTiers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "a4000000-0000-4000-8000-0000000000a4")
	if _, err := q.CreateProject(ctx, projectIn(t, DefaultOrganizationID, "a4000000-0000-4000-8000-0000000000a4", "tiers")); err != nil {
		t.Fatal(err)
	}
	org := DefaultOrganization()
	defaults := func() sqlc.GetPermissionModeDefaultsRow {
		t.Helper()
		d, err := q.GetPermissionModeDefaults(ctx, project)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := defaults(); d.ProjectMode.Valid || d.OrganizationMode.Valid || d.InstallMode.Valid {
		t.Fatalf("a fresh project has defaults %+v, want none", d)
	}
	if _, err := q.GetPermissionModeDefaults(ctx, testUUID(t, "a4000000-0000-4000-8000-0000000000ff")); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("defaults of no project: %v, want no rows", err)
	}

	// The project's limit lives on the organization row this column joins.
	if _, err := q.SetOrganizationProjectLimit(ctx, sqlc.SetOrganizationProjectLimitParams{OrganizationID: org, ProjectLimit: pgtype.Int4{Int32: 7, Valid: true}}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetOrganizationPermissionMode(ctx, sqlc.SetOrganizationPermissionModeParams{OrganizationID: org, Mode: modeText("auto")}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetInstallPermissionMode(ctx, modeText("accept_edits")); err != nil {
		t.Fatal(err)
	}
	if d := defaults(); d.ProjectMode.Valid || d.OrganizationMode != modeText("auto") || d.InstallMode != modeText("accept_edits") {
		t.Fatalf("defaults = %+v, want org auto and install accept_edits only", d)
	}
	if lim, err := q.GetOrganizationPermissionMode(ctx, org); err != nil || lim != modeText("auto") {
		t.Fatalf("organization mode = %v, %v", lim, err)
	}
	if m, err := q.GetInstallPermissionMode(ctx); err != nil || m != modeText("accept_edits") {
		t.Fatalf("install mode = %v, %v", m, err)
	}
	var limit int
	if err := pool.QueryRow(ctx, `SELECT project_limit FROM organization_settings WHERE organization_id = $1`, org).Scan(&limit); err != nil || limit != 7 {
		t.Fatalf("project limit after a mode write = %d, %v, want 7 kept", limit, err)
	}
	// The provider default writers keep the mode too.
	if _, err := q.SetOrganizationDefault(ctx, sqlc.SetOrganizationDefaultParams{OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.SetInstallDefault(ctx, sqlc.SetInstallDefaultParams{}); err != nil {
		t.Fatal(err)
	}
	if d := defaults(); d.OrganizationMode != modeText("auto") || d.InstallMode != modeText("accept_edits") {
		t.Fatalf("a provider-default write cleared a mode: %+v", d)
	}

	// The project's own row is the third tier.
	if _, err := q.SetProjectPermissionMode(ctx, sqlc.SetProjectPermissionModeParams{ProjectID: project, Mode: "ask", SetBy: "u1", AuditID: testUUID(t, "a4100000-0000-4000-8000-0000000000e1")}); err != nil {
		t.Fatal(err)
	}
	if d := defaults(); d.ProjectMode != modeText("ask") {
		t.Fatalf("defaults = %+v, want the project's ask", d)
	}

	// NULL clears; the CHECK refuses anything but the three modes.
	if err := q.SetOrganizationPermissionMode(ctx, sqlc.SetOrganizationPermissionModeParams{OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetInstallPermissionMode(ctx, pgtype.Text{}); err != nil {
		t.Fatal(err)
	}
	if d := defaults(); d.OrganizationMode.Valid || d.InstallMode.Valid {
		t.Fatalf("defaults = %+v, want both cleared", d)
	}
	if err := q.SetOrganizationPermissionMode(ctx, sqlc.SetOrganizationPermissionModeParams{OrganizationID: org, Mode: modeText("yolo")}); err == nil {
		t.Fatal("an organization mode of yolo was stored")
	}
	if err := q.SetInstallPermissionMode(ctx, modeText("yolo")); err == nil {
		t.Fatal("an install mode of yolo was stored")
	}
	// The update path (the rows exist now) writes the mode too, not only the insert.
	if err := q.SetOrganizationPermissionMode(ctx, sqlc.SetOrganizationPermissionModeParams{OrganizationID: org, Mode: modeText("auto")}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetInstallPermissionMode(ctx, modeText("auto")); err != nil {
		t.Fatal(err)
	}
	if d := defaults(); d.OrganizationMode != modeText("auto") || d.InstallMode != modeText("auto") {
		t.Fatalf("defaults = %+v, want both auto after an update of existing rows", d)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM install_settings`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("install_settings holds %d rows, %v, want the singleton", rows, err)
	}
}

// TestDeleteProjectPermissionMode: clearing removes the row and writes one
// audit row naming what it replaced; clearing again is no rows and audits
// nothing; and a project that is set again after a clear is a new row, so
// SetProjectPermissionMode audits it from inherit even when the mode is ask.
func TestDeleteProjectPermissionMode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "a5000000-0000-4000-8000-0000000000a5")
	if _, err := q.CreateProject(ctx, projectIn(t, DefaultOrganizationID, "a5000000-0000-4000-8000-0000000000a5", "clear")); err != nil {
		t.Fatal(err)
	}
	audits := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT actor || '|' || action || '|' || subject FROM project_audit_events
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
	if _, err := q.DeleteProjectPermissionMode(ctx, sqlc.DeleteProjectPermissionModeParams{ProjectID: project, SetBy: "u9", AuditID: testUUID(t, "a5100000-0000-4000-8000-0000000000d0")}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("clearing a project with no default: %v, want no rows", err)
	}
	if got := audits(); len(got) != 0 {
		t.Fatalf("a clear of nothing wrote audit rows: %v", got)
	}
	set := func(mode, id string) sqlc.SetProjectPermissionModeRow {
		t.Helper()
		r, err := q.SetProjectPermissionMode(ctx, sqlc.SetProjectPermissionModeParams{ProjectID: project, Mode: mode, SetBy: "u1", AuditID: testUUID(t, id)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// The first write of an ask row is a change (the project inherited
	// something else before), so it is audited.
	if r := set("ask", "a5100000-0000-4000-8000-0000000000e1"); !r.Inserted {
		t.Fatalf("first write = %+v, want inserted", r)
	}
	if r := set("ask", "a5100000-0000-4000-8000-0000000000e2"); r.Inserted {
		t.Fatalf("repeat = %+v, want not inserted", r)
	}
	prev, err := q.DeleteProjectPermissionMode(ctx, sqlc.DeleteProjectPermissionModeParams{ProjectID: project, SetBy: "u9", AuditID: testUUID(t, "a5100000-0000-4000-8000-0000000000d1")})
	if err != nil || prev != "ask" {
		t.Fatalf("clear = %q, %v, want ask", prev, err)
	}
	if _, err := q.GetProjectPermissionMode(ctx, project); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the row survived a clear: %v", err)
	}
	want := []string{"u1|set|project default: inherit -> ask", "u9|delete|project default: ask -> inherit"}
	if got := audits(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("audit rows = %v, want %v (a repeat writes none)", got, want)
	}
}

// TestPermissionModeAuditKindsAboveTheProject: the organization's audit and
// the instance's take kind permission_mode and refuse a kind that is not one
// (migration 000076).
func TestPermissionModeAuditKindsAboveTheProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	if err := q.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{
		ID: testUUID(t, "a6000000-0000-4000-8000-0000000000a1"), OrganizationID: DefaultOrganization(), Actor: "u1", Kind: "permission_mode", Action: "set", Subject: "organization default: inherit -> auto"}); err != nil {
		t.Fatalf("organization audit refused permission_mode: %v", err)
	}
	if err := q.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{
		ID: testUUID(t, "a6000000-0000-4000-8000-0000000000a2"), Actor: "u1", Kind: "permission_mode", Action: "patch", Subject: "install default: inherit -> auto"}); err != nil {
		t.Fatalf("instance audit refused permission_mode: %v", err)
	}
	if err := q.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{
		ID: testUUID(t, "a6000000-0000-4000-8000-0000000000a3"), OrganizationID: DefaultOrganization(), Actor: "u1", Kind: "nonsense", Action: "set", Subject: "x"}); err == nil {
		t.Fatal("organization audit took an unknown kind")
	}
}
