package db

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2728 (plan item 1c of docs/personal-organization.md): install_settings
// (migration 000046) and the provider queries that treat install providers as
// in scope for a project. Runs only where HUDDLE_TEST_DATABASE_URL is set.

// TestInstallSettingsLiteralIsTheInstallID: the migration writes the install
// id as a literal twice (the pinned column and its default); it must be the
// Go constant.
func TestInstallSettingsLiteralIsTheInstallID(t *testing.T) {
	t.Parallel()
	up := migrationSection(t, "000046_install_settings.sql", true)
	if n := strings.Count(up, "'"+InstallOrganizationID+"'"); n != 2 {
		t.Errorf("the up migration names InstallOrganizationID %d times, want 2 (the default and the CHECK)", n)
	}
}

type installFixture struct {
	q                     *sqlc.Queries
	pool                  interface{ sqlc.DBTX }
	install, own, other   pgtype.UUID // providers: install's, default organization's, another organization's
	orgOther              pgtype.UUID
	project, otherProject pgtype.UUID
}

func newInstallFixture(t *testing.T) *installFixture {
	t.Helper()
	pool := seededPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	f := &installFixture{q: q, pool: pool}
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by, is_install) VALUES ($1, 'install-fx', 'Install', 'system', true)`, InstallOrganizationID); err != nil {
		t.Fatal(err)
	}
	f.orgOther = testUUID(t, "b0000000-0000-4000-8000-0000000000b0")
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: f.orgOther, Slug: "bee", Name: "Bee", CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	mk := func(org pgtype.UUID, id, name string) pgtype.UUID {
		t.Helper()
		p, err := q.CreateProvider(ctx, sqlc.CreateProviderParams{ID: testUUID(t, id), Name: name, Kind: "deepseek", BaseUrl: "https://api.example.com", OrganizationID: org})
		if err != nil {
			t.Fatalf("CreateProvider %s: %v", name, err)
		}
		return p.ID
	}
	f.install = mk(testUUID(t, InstallOrganizationID), "e1111111-1111-4111-8111-111111111111", "inst")
	f.own = mk(DefaultOrganization(), "e2222222-2222-4222-8222-222222222222", "own")
	f.other = mk(f.orgOther, "e3333333-3333-4333-8333-333333333333", "foreign")
	mkProject := func(org pgtype.UUID, id, slug string) pgtype.UUID {
		t.Helper()
		p, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: testUUID(t, id), Slug: slug, Name: slug, CreatedBy: "u1", OrganizationID: org})
		if err != nil {
			t.Fatalf("CreateProject %s: %v", slug, err)
		}
		return p.ID
	}
	f.project = mkProject(DefaultOrganization(), "d1111111-1111-4111-8111-111111111111", "fx-a")
	f.otherProject = mkProject(f.orgOther, "d2222222-2222-4222-8222-222222222222", "fx-b")
	return f
}

// ownByName is each listed provider's own flag (IMM-2731) by name.
func ownByName(rows []sqlc.ListProviderChoicesRow) map[string]bool {
	m := map[string]bool{}
	for _, r := range rows {
		m[r.Name] = r.Own
	}
	return m
}

func providerIDs(rows []sqlc.ListProviderChoicesRow) map[string]bool {
	m := map[string]bool{}
	for _, r := range rows {
		m[r.Name] = true
	}
	return m
}

// TestInstallSettings: no row is no default; a pair is stored and replaced
// in place (one row); the table refuses a model-less provider, a provider of
// an organization and a second row; deleting the provider nulls it and keeps
// the model, the signal createChoice reads as "the default was deleted".
func TestInstallSettings(t *testing.T) {
	t.Parallel()
	f := newInstallFixture(t)
	ctx := context.Background()
	if _, err := f.q.GetInstallSettings(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("GetInstallSettings with no row = %v, want ErrNoRows", err)
	}
	model := pgtype.Text{String: "m", Valid: true}
	set, err := f.q.SetInstallDefault(ctx, sqlc.SetInstallDefaultParams{DefaultProviderID: f.install, DefaultModel: model})
	if err != nil || set.DefaultProviderID != f.install || set.DefaultModel != model {
		t.Fatalf("SetInstallDefault = %+v, %v", set, err)
	}
	if _, err := f.q.SetInstallDefault(ctx, sqlc.SetInstallDefaultParams{DefaultProviderID: f.install, DefaultModel: pgtype.Text{String: "m2", Valid: true}}); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM install_settings`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("install_settings holds %d rows after two sets, %v, want 1", rows, err)
	}

	for name, tc := range map[string]struct {
		args       sqlc.SetInstallDefaultParams
		constraint string
	}{
		"provider without a model":   {sqlc.SetInstallDefaultParams{DefaultProviderID: f.install}, "install_settings_default_model_with_provider"},
		"an organization's provider": {sqlc.SetInstallDefaultParams{DefaultProviderID: f.own, DefaultModel: model}, "install_settings_default_provider_fkey"},
		"another organization's":     {sqlc.SetInstallDefaultParams{DefaultProviderID: f.other, DefaultModel: model}, "install_settings_default_provider_fkey"},
		"a provider that is not one": {sqlc.SetInstallDefaultParams{DefaultProviderID: testUUID(t, "e9999999-9999-4999-8999-999999999999"), DefaultModel: model}, "install_settings_default_provider_fkey"},
	} {
		_, err := f.q.SetInstallDefault(ctx, tc.args)
		if code, c := pgCode(err); code == "" || c != tc.constraint {
			t.Errorf("%s: SetInstallDefault = %v (%s %s), want constraint %s", name, err, code, c, tc.constraint)
		}
	}
	for name, stmt := range map[string]string{
		"a second row":                  `INSERT INTO install_settings (singleton) VALUES (false)`,
		"another provider organization": `UPDATE install_settings SET provider_organization_id = '` + DefaultOrganizationID + `'`,
	} {
		if _, err := f.pool.Exec(ctx, stmt); err == nil {
			t.Errorf("%s: install_settings accepted %s", name, stmt)
		}
	}

	if _, err := f.pool.Exec(ctx, `DELETE FROM providers WHERE id = $1`, f.install); err != nil {
		t.Fatal(err)
	}
	got, err := f.q.GetInstallSettings(ctx)
	if err != nil || got.DefaultProviderID.Valid || got.DefaultModel.String != "m2" || !got.DefaultModel.Valid {
		t.Errorf("after the provider is deleted = %+v, %v, want provider null and model m2", got, err)
	}
	cleared, err := f.q.SetInstallDefault(ctx, sqlc.SetInstallDefaultParams{})
	if err != nil || cleared.DefaultProviderID.Valid || cleared.DefaultModel.Valid {
		t.Errorf("clear = %+v, %v", cleared, err)
	}
}

// TestInstallProvidersAreInScopeForProjects: each query that decides what a
// project may name includes the install's providers and still excludes every
// other organization's.
func TestInstallProvidersAreInScopeForProjects(t *testing.T) {
	t.Parallel()
	f := newInstallFixture(t)
	ctx := context.Background()
	org := DefaultOrganization()

	t.Run("ListProviderChoices", func(t *testing.T) {
		rows, err := f.q.ListProviderChoices(ctx, org)
		if err != nil || len(rows) != 2 || !providerIDs(rows)["inst"] || !providerIDs(rows)["own"] {
			t.Errorf("ListProviderChoices = %v, %v, want inst and own", providerIDs(rows), err)
		}
		// The tier of each (IMM-2731): the organization's own row is own, the install's is not.
		if got := ownByName(rows); !got["own"] || got["inst"] {
			t.Errorf("own flags for the organization = %v, want own true and inst false", got)
		}
		rows, err = f.q.ListProviderChoices(ctx, f.orgOther)
		if err != nil || len(rows) != 2 || !providerIDs(rows)["inst"] || !providerIDs(rows)["foreign"] || providerIDs(rows)["own"] {
			t.Errorf("ListProviderChoices(other) = %v, %v, want inst and foreign", providerIDs(rows), err)
		}
		if got := ownByName(rows); !got["foreign"] || got["inst"] {
			t.Errorf("own flags for the other organization = %v, want foreign true and inst false", got)
		}
	})
	t.Run("GetProviderForProject", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			id   pgtype.UUID
			org  pgtype.UUID
			ok   bool
		}{
			{"own", f.own, org, true},
			{"install", f.install, org, true},
			{"install from another organization", f.install, f.orgOther, true},
			{"another organization's", f.other, org, false},
			{"own from another organization", f.own, f.orgOther, false},
		} {
			p, err := f.q.GetProviderForProject(ctx, sqlc.GetProviderForProjectParams{ID: tc.id, OrganizationID: tc.org})
			if tc.ok && (err != nil || p.ID != tc.id) {
				t.Errorf("%s: %v, %v, want the provider", tc.name, p.ID, err)
			}
			if !tc.ok && !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("%s: err = %v, want ErrNoRows", tc.name, err)
			}
		}
	})
	t.Run("GetProvidersForShare", func(t *testing.T) {
		rows, err := f.q.GetProvidersForShare(ctx, sqlc.GetProvidersForShareParams{Ids: []pgtype.UUID{f.own, f.install, f.other}, OrganizationID: org})
		if err != nil || len(rows) != 2 {
			t.Fatalf("GetProvidersForShare = %d rows, %v, want own and install", len(rows), err)
		}
		for _, r := range rows {
			if r.ID == f.other {
				t.Error("GetProvidersForShare returned another organization's provider")
			}
		}
	})
}

// TestProjectProviderOrganizationIsDerived: UpdateProject and
// AddProjectProvider set provider_organization_id from the provider, so it is
// never stale (the carry-forward of IMM-2725's review), and a provider of
// another organization is still refused by the key as before.
func TestProjectProviderOrganizationIsDerived(t *testing.T) {
	t.Parallel()
	f := newInstallFixture(t)
	ctx := context.Background()
	org, install := DefaultOrganization(), testUUID(t, InstallOrganizationID)
	update := func(provider pgtype.UUID) (sqlc.Project, error) {
		args := sqlc.UpdateProjectParams{ID: f.project, Name: "fx-a", DefaultProviderID: provider}
		if provider.Valid {
			args.DefaultModel = pgtype.Text{String: "m", Valid: true}
		}
		return f.q.UpdateProject(ctx, args)
	}
	for _, step := range []struct {
		name     string
		provider pgtype.UUID
		want     pgtype.UUID
	}{
		{"install", f.install, install},
		{"own after install", f.own, org},
		{"install after own", f.install, install},
		{"none after install", pgtype.UUID{}, org},
	} {
		p, err := update(step.provider)
		if err != nil || p.ProviderOrganizationID != step.want || p.DefaultProviderID != step.provider {
			t.Errorf("UpdateProject %s = org %v provider %v, %v, want org %v", step.name, p.ProviderOrganizationID, p.DefaultProviderID, err, step.want)
		}
	}
	// Another organization's provider: the key refuses, on the name the
	// API maps to a 422.
	_, err := update(f.other)
	if code, c := pgCode(err); code != "23503" || c != "projects_default_provider_org_fkey" {
		t.Errorf("UpdateProject with another organization's provider = %v (%s %s), want 23503 projects_default_provider_org_fkey", err, code, c)
	}

	// A deleted install default leaves the install id behind; the next own
	// default is accepted.
	if _, err := update(f.install); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM providers WHERE id = $1`, f.install); err != nil {
		t.Fatal(err)
	}
	if p, err := update(f.own); err != nil || p.ProviderOrganizationID != org {
		t.Errorf("own default after the install default was deleted = org %v, %v, want %v", p.ProviderOrganizationID, err, org)
	}

	// project_providers.
	inst2 := testUUID(t, "e4444444-4444-4444-8444-444444444444")
	if _, err := f.q.CreateProvider(ctx, sqlc.CreateProviderParams{ID: inst2, Name: "inst2", Kind: "deepseek", BaseUrl: "https://api.example.com", OrganizationID: install}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		provider pgtype.UUID
		want     string
	}{{f.own, DefaultOrganizationID}, {inst2, InstallOrganizationID}} {
		if err := f.q.AddProjectProvider(ctx, sqlc.AddProjectProviderParams{ProjectID: f.project, ProviderID: tc.provider, OrganizationID: org}); err != nil {
			t.Fatalf("AddProjectProvider %v: %v", tc.provider, err)
		}
		var got string
		if err := f.pool.QueryRow(ctx, `SELECT provider_organization_id::text FROM project_providers WHERE project_id = $1 AND provider_id = $2`, f.project, tc.provider).Scan(&got); err != nil || got != tc.want {
			t.Errorf("project_providers.provider_organization_id for %v = %s, %v, want %s", tc.provider, got, err, tc.want)
		}
	}
	err = f.q.AddProjectProvider(ctx, sqlc.AddProjectProviderParams{ProjectID: f.project, ProviderID: f.other, OrganizationID: org})
	if code, c := pgCode(err); code != "23503" || c != "project_providers_provider_org_fkey" {
		t.Errorf("AddProjectProvider with another organization's provider = %v (%s %s), want 23503 project_providers_provider_org_fkey", err, code, c)
	}
	// And a project of another organization takes the install provider the same way.
	if err := f.q.AddProjectProvider(ctx, sqlc.AddProjectProviderParams{ProjectID: f.otherProject, ProviderID: inst2, OrganizationID: f.orgOther}); err != nil {
		t.Errorf("another organization's project adding the install provider: %v", err)
	}
}
