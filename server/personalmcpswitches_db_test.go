package server

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The SQL of the allow_personal_mcp switches (IMM-2749) over the real test
// Postgres: the default of each organization kind, an explicit choice winning
// over it, the upserts, the install row hidden, and the cascade. Runs only
// where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestPersonalMCPSwitchQueriesOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	const owner = "600000000000000000001"
	if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: owner, Name: "Alice", Email: owner + "@example.com"}); err != nil {
		t.Fatal(err)
	}
	team, _ := newUUID()
	personal, _ := newUUID()
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'sw-team', 'Team', $2)`, team, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by, personal_owner) VALUES ($1, 'u-aaaaaaaaaaaa', 'Personal', $2, $2)`, personal, owner); err != nil {
		t.Fatal(err)
	}
	mkProject := func(org pgtype.UUID, slug string) pgtype.UUID {
		t.Helper()
		id, _ := newUUID()
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: id, Slug: slug, Name: slug, CreatedBy: owner, OrganizationID: org}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	teamProject := mkProject(team, "sw-team-p")
	personalProject := mkProject(personal, "sw-personal-p")
	allowed := func(p pgtype.UUID) bool {
		t.Helper()
		r, err := q.GetProjectPersonalMCPSwitches(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return personalMCPSwitchOn(r.OrganizationExplicit, r.IsPersonal) && personalMCPSwitchOn(r.ProjectExplicit, r.IsPersonal)
	}

	// Defaults by kind: no row anywhere.
	if allowed(teamProject) {
		t.Error("a team project with no choice allows personal servers")
	}
	if !allowed(personalProject) {
		t.Error("a personal project with no choice does not allow them")
	}
	if r, err := q.GetOrganizationPersonalMCPSwitch(ctx, personal); err != nil || !r.IsPersonal || r.Explicit.Valid {
		t.Errorf("personal organization row = %+v, %v", r, err)
	}
	if r, err := q.GetOrganizationPersonalMCPSwitch(ctx, team); err != nil || r.IsPersonal || r.Explicit.Valid {
		t.Errorf("team organization row = %+v, %v", r, err)
	}

	// A team project needs both on; either one off is enough to stop it.
	if err := q.SetProjectPersonalMCPSwitch(ctx, sqlc.SetProjectPersonalMCPSwitchParams{ProjectID: teamProject, AllowPersonalMcp: true, UpdatedBy: owner}); err != nil {
		t.Fatal(err)
	}
	if allowed(teamProject) {
		t.Error("a team project on under a team organization with no choice allows")
	}
	if err := q.SetOrganizationPersonalMCPSwitch(ctx, sqlc.SetOrganizationPersonalMCPSwitchParams{OrganizationID: team, AllowPersonalMcp: true, UpdatedBy: owner}); err != nil {
		t.Fatal(err)
	}
	if !allowed(teamProject) {
		t.Error("both on does not allow")
	}
	if err := q.SetOrganizationPersonalMCPSwitch(ctx, sqlc.SetOrganizationPersonalMCPSwitchParams{OrganizationID: team, AllowPersonalMcp: false, UpdatedBy: owner}); err != nil {
		t.Fatal(err)
	}
	if allowed(teamProject) {
		t.Error("the organization turned off and the project on still allows")
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_mcp_settings WHERE organization_id = $1`, team).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d organization rows after two sets, want 1 (upsert), %v", n, err)
	}

	// A personal project can be turned off, and the organization's off wins.
	if err := q.SetProjectPersonalMCPSwitch(ctx, sqlc.SetProjectPersonalMCPSwitchParams{ProjectID: personalProject, AllowPersonalMcp: false, UpdatedBy: owner}); err != nil {
		t.Fatal(err)
	}
	if allowed(personalProject) {
		t.Error("a personal project turned off still allows")
	}

	// The install row has no switch.
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by, is_install) VALUES ($1, 'install-sw', 'Install', 'system', true) ON CONFLICT DO NOTHING`, db.InstallOrganizationID); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetOrganizationPersonalMCPSwitch(ctx, mustParseUUID(t, db.InstallOrganizationID)); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the install organization's switch err = %v, want no rows", err)
	}
	if _, err := q.GetProjectPersonalMCPSwitches(ctx, team); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a missing project's switches err = %v, want no rows", err)
	}

	// Deleting the project and the organization takes their rows.
	if _, err := pool.Exec(ctx, `DELETE FROM projects WHERE id = $1`, teamProject); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM organizations WHERE id = $1`, team); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM project_mcp_settings WHERE project_id = $1) + (SELECT count(*) FROM organization_mcp_settings WHERE organization_id = $2)`, teamProject, team).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows survive their project and organization, %v", n, err)
	}
}
