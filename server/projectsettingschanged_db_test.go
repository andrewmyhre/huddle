package server

import (
	"context"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// ProjectSettingsChangedAt over the real test Postgres (IMM-2641): which
// project audit kinds raise the Restart hint. The launch reads secrets and
// instructions, so each of those counts; a kind the launch does not read
// (the permission mode) does not, while network rules (egress) count even
// though a running session's NetworkPolicy follows them live (IMM-2909). Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI); the unit tests use a fake DB.
func TestProjectSettingsChangedAtKindsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	// Its own organization: other tests write audit rows to the default one,
	// and this one reads the organization's newest.
	orgID, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: orgID, Slug: "settings-at-org", Name: "settings at", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "settings-at", Name: "p", CreatedBy: testSub, OrganizationID: orgID}); err != nil {
		t.Fatal(err)
	}
	changedAt := func() (time.Time, bool) {
		t.Helper()
		at, err := q.ProjectSettingsChangedAt(ctx, sqlc.ProjectSettingsChangedAtParams{ProjectID: project, OrganizationID: orgID})
		if err != nil {
			t.Fatal(err)
		}
		return at.Time, at.Valid
	}
	if _, ok := changedAt(); ok {
		t.Fatal("a project with no audit rows reports a change")
	}
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	for i, c := range []struct{ kind, action string }{
		{"permission_mode", "set"}, // the launch does not read it: never counts
	} {
		id, _ := newUUID()
		if _, err := pool.Exec(ctx, `INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject, at)
			VALUES ($1, $2, 'a', $3, $4, 's', $5)`, id, project, c.kind, c.action, base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := changedAt(); ok {
		t.Error("a permission mode change raised the hint")
	}
	// A network rule counts whether or not a live update reached the session
	// (IMM-2909): a restart is a fresh launch on the current rules.
	for i, c := range []struct{ kind, action string }{
		{"egress", "enable"}, {"secret", "set"}, {"instructions", "set"},
	} {
		id, _ := newUUID()
		at := base.Add(time.Duration(i+1) * time.Minute)
		if _, err := pool.Exec(ctx, `INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject, at)
			VALUES ($1, $2, 'a', $3, $4, 's', $5)`, id, project, c.kind, c.action, at); err != nil {
			t.Fatal(err)
		}
		got, ok := changedAt()
		if !ok || !got.Equal(at) {
			t.Errorf("after a %s row at %s the change time is %s (valid %v)", c.kind, at, got, ok)
		}
	}
	// The organization's audit rows count only for instructions: an email
	// backend change (IMM-2753) is not read at a launch, so it never moves
	// the time, however new it is.
	before, _ := changedAt()
	org := orgID
	insertOrg := func(kind, action string, at time.Time) {
		t.Helper()
		id, _ := newUUID()
		if _, err := pool.Exec(ctx, `INSERT INTO organization_audit_events (id, organization_id, actor, kind, action, subject, at)
			VALUES ($1, $2, 'a', $3, $4, 's', $5)`, id, org, kind, action, at); err != nil {
			t.Fatal(err)
		}
	}
	insertOrg("email", "set", time.Now().UTC().Add(-time.Minute))
	if got, _ := changedAt(); !got.Equal(before) {
		t.Errorf("an organization email change moved the change time from %s to %s", before, got)
	}
	instrAt := time.Now().UTC().Add(-30 * time.Second).Truncate(time.Second)
	insertOrg("instructions", "set", instrAt)
	if got, ok := changedAt(); !ok || !got.Equal(instrAt) {
		t.Errorf("an organization instructions change at %s gives %s (valid %v)", instrAt, got, ok)
	}
}
