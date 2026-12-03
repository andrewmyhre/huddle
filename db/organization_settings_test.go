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

// IMM-2730 (plan item 2a of docs/personal-organization.md):
// organization_settings (migration 000048), an organization's default
// provider and model. Runs only where HUDDLE_TEST_DATABASE_URL is set.

// TestOrganizationSettingsLiteralIsTheInstallID: the migration writes the
// install id once, in the CHECK; it must be the Go constant.
func TestOrganizationSettingsLiteralIsTheInstallID(t *testing.T) {
	t.Parallel()
	up := migrationSection(t, "000048_organization_provider_default.sql", true)
	if n := strings.Count(up, "'"+InstallOrganizationID+"'"); n != 1 {
		t.Errorf("the up migration names InstallOrganizationID %d times, want 1 (the CHECK)", n)
	}
}

// TestOrganizationSettings: no row is no default; a pair is stored and
// replaced in place (one row per organization) with provider_organization_id
// derived from the provider; the table refuses a model-less provider and a
// provider of another organization; deleting the provider nulls it and keeps
// the model, the signal createChoice reads as "the default was deleted"; the
// organization's deletion removes the row.
func TestOrganizationSettings(t *testing.T) {
	t.Parallel()
	f := newInstallFixture(t)
	ctx := context.Background()
	org := DefaultOrganization()
	install := testUUID(t, InstallOrganizationID)
	if _, err := f.q.GetOrganizationSettings(ctx, org); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("GetOrganizationSettings with no row = %v, want ErrNoRows", err)
	}
	model := pgtype.Text{String: "m", Valid: true}
	set := func(o, provider pgtype.UUID, m pgtype.Text) (sqlc.SetOrganizationDefaultRow, error) {
		return f.q.SetOrganizationDefault(ctx, sqlc.SetOrganizationDefaultParams{OrganizationID: o, DefaultProviderID: provider, DefaultModel: m})
	}
	derived := func(o pgtype.UUID) pgtype.UUID {
		t.Helper()
		var got pgtype.UUID
		if err := f.pool.QueryRow(ctx, `SELECT provider_organization_id FROM organization_settings WHERE organization_id = $1`, o).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// Its own provider, then the install's, then its own again: the
	// provider's organization follows every write.
	for _, step := range []struct {
		name     string
		provider pgtype.UUID
		want     pgtype.UUID
	}{{"own", f.own, org}, {"install", f.install, install}, {"own again", f.own, org}, {"install again", f.install, install}} {
		got, err := set(org, step.provider, model)
		if err != nil || got.DefaultProviderID != step.provider || got.DefaultModel != model {
			t.Fatalf("SetOrganizationDefault %s = %+v, %v", step.name, got, err)
		}
		if d := derived(org); d != step.want {
			t.Errorf("%s: provider_organization_id = %v, want %v", step.name, d, step.want)
		}
	}
	var rows int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM organization_settings`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("organization_settings holds %d rows after four sets, %v, want 1", rows, err)
	}
	if _, err := set(f.orgOther, f.install, model); err != nil {
		t.Errorf("another organization taking the install provider: %v", err)
	}

	for name, tc := range map[string]struct {
		o, provider pgtype.UUID
		model       pgtype.Text
		constraint  string
	}{
		"provider without a model":                      {org, f.own, pgtype.Text{}, "organization_settings_default_model_with_provider"},
		"another organization's provider":               {org, f.other, model, "organization_settings_default_provider_fkey"},
		"another organization taking this one's":        {f.orgOther, f.own, model, "organization_settings_default_provider_fkey"},
		"a provider that does not exist":                {org, testUUID(t, "e9999999-9999-4999-8999-999999999999"), model, "organization_settings_default_provider_fkey"},
		"another organization's provider, fresh insert": {testUUID(t, "b1111111-1111-4111-8111-1111111111b1"), f.own, model, "organization_settings_organization_id_fkey"},
	} {
		_, err := set(tc.o, tc.provider, tc.model)
		if code, c := pgCode(err); code == "" || c != tc.constraint {
			t.Errorf("%s: SetOrganizationDefault = %v (%s %s), want constraint %s", name, err, code, c, tc.constraint)
		}
	}
	// The CHECK holds against a writer that does not derive the column.
	if _, err := f.pool.Exec(ctx, `UPDATE organization_settings SET provider_organization_id = $1 WHERE organization_id = $2`, f.orgOther, org); err == nil {
		t.Error("organization_settings accepted a provider_organization_id that is neither the organization's nor the install's")
	} else if _, c := pgCode(err); c != "organization_settings_provider_organization" {
		t.Errorf("provider_organization_id = another organization: constraint %q, want organization_settings_provider_organization", c)
	}

	// Deleting the install provider nulls the provider and keeps the model.
	if _, err := set(org, f.install, model); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM providers WHERE id = $1`, f.install); err != nil {
		t.Fatal(err)
	}
	got, err := f.q.GetOrganizationSettings(ctx, org)
	if err != nil || got.DefaultProviderID.Valid || !got.DefaultModel.Valid || got.DefaultModel.String != "m" {
		t.Errorf("after the provider is deleted = %+v, %v, want provider null and model m", got, err)
	}
	// Same for the organization's own provider.
	if _, err := set(org, f.own, model); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM providers WHERE id = $1`, f.own); err != nil {
		t.Fatal(err)
	}
	got, err = f.q.GetOrganizationSettings(ctx, org)
	if err != nil || got.DefaultProviderID.Valid || got.DefaultModel.String != "m" {
		t.Errorf("after the own provider is deleted = %+v, %v, want provider null and model m", got, err)
	}
	cleared, err := set(org, pgtype.UUID{}, pgtype.Text{})
	if err != nil || cleared.DefaultProviderID.Valid || cleared.DefaultModel.Valid {
		t.Errorf("clear = %+v, %v", cleared, err)
	}

	// The row goes with its organization.
	if _, err := f.pool.Exec(ctx, `DELETE FROM providers WHERE organization_id = $1`, f.orgOther); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM projects WHERE organization_id = $1`, f.orgOther); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.DeleteOrganization(ctx, f.orgOther); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.GetOrganizationSettings(ctx, f.orgOther); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("settings of a deleted organization = %v, want ErrNoRows", err)
	}
}
