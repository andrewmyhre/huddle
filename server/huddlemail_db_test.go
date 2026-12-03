package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The SQL Huddle Mail's guards rest on, over the real test Postgres (IMM-2754):
// who counts as a mailable user, the opt-in row and its cascade, and the
// window counts the rate limits read. Runs only where HUDDLE_TEST_DATABASE_URL
// is set (CI).
func TestHuddleMailQueriesOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)

	// Recipients: a verified address matches, case aside; an unverified
	// sign-in (empty email) and a blocked user do not.
	for _, u := range []sqlc.UpsertUserParams{
		{Subject: "ok", Name: "Ok", Email: "Ok@Acme.test"},
		{Subject: "unverified", Name: "Un", Email: ""},
		{Subject: "blocked", Name: "Bl", Email: "blocked@acme.test"},
		{Subject: "twin-b", Name: "B", Email: "twin@acme.test"},
		{Subject: "twin-a", Name: "A", Email: "twin@acme.test"},
	} {
		if err := q.UpsertUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := q.BlockUser(ctx, sqlc.BlockUserParams{Subject: "blocked", BlockedBy: pgtype.Text{String: "admin", Valid: true}}); err != nil {
		t.Fatal(err)
	}
	got, err := q.GetHuddleMailRecipient(ctx, "ok@ACME.test")
	if err != nil || got.Subject != "ok" || got.Email != "Ok@Acme.test" {
		t.Fatalf("verified user = %+v, %v", got, err)
	}
	for _, addr := range []string{"", "blocked@acme.test", "nobody@acme.test"} {
		if _, err := q.GetHuddleMailRecipient(ctx, addr); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("GetHuddleMailRecipient(%q) = %v, want no rows", addr, err)
		}
	}
	if twin, err := q.GetHuddleMailRecipient(ctx, "twin@acme.test"); err != nil || twin.Subject != "twin-a" {
		t.Errorf("shared address = %+v, %v, want the first subject", twin, err)
	}

	// The opt-in and its cascade, and the audit rows with their windows.
	org, _ := newUUID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "mail-org", Name: "Mail Org", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	project, _ := newUUID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "mail-proj", Name: "Mail", CreatedBy: testSub, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	if on, err := q.IsProjectHuddleMailEnabled(ctx, project); err != nil || on {
		t.Fatalf("a new project is opted in: %v, %v", on, err)
	}
	for i := 0; i < 2; i++ {
		if err := q.EnableProjectHuddleMail(ctx, sqlc.EnableProjectHuddleMailParams{ProjectID: project, EnabledBy: testSub}); err != nil {
			t.Fatal(err)
		}
	}
	if on, err := q.IsProjectHuddleMailEnabled(ctx, project); err != nil || !on {
		t.Fatalf("after opting in: %v, %v", on, err)
	}
	session, _ := newUUID()
	other, _ := newUUID()
	for _, s := range []pgtype.UUID{session, session, other} {
		id, _ := newUUID()
		if err := q.InsertHuddleMailSend(ctx, sqlc.InsertHuddleMailSendParams{ID: id, ProjectID: project, ProjectName: "Mail", OrganizationID: org, SessionID: s, SentBy: testSub, Recipients: []string{"ok@acme.test"}, Subject: "s"}); err != nil {
			t.Fatal(err)
		}
		if err := q.SettleHuddleMailSend(ctx, sqlc.SettleHuddleMailSendParams{ID: id, Status: "sent", MessageID: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	past := pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true}
	future := pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}
	if n, err := q.CountHuddleMailSendsBySession(ctx, sqlc.CountHuddleMailSendsBySessionParams{SessionID: session, Since: past}); err != nil || n != 2 {
		t.Errorf("session count = %d, %v, want 2", n, err)
	}
	if n, err := q.CountHuddleMailSendsByOrganization(ctx, sqlc.CountHuddleMailSendsByOrganizationParams{OrganizationID: org, Since: past}); err != nil || n != 3 {
		t.Errorf("organization count = %d, %v, want 3", n, err)
	}
	if n, _ := q.CountHuddleMailSendsBySession(ctx, sqlc.CountHuddleMailSendsBySessionParams{SessionID: session, Since: future}); n != 0 {
		t.Errorf("a window that starts after every row counted %d", n)
	}
	if n, err := q.DisableProjectHuddleMail(ctx, project); err != nil || n != 1 {
		t.Fatalf("disable = %d, %v", n, err)
	}
	if on, _ := q.IsProjectHuddleMailEnabled(ctx, project); on {
		t.Error("still opted in after disabling")
	}
	// Deleting the project keeps its audit rows, with no project and its name.
	if _, err := pool.Exec(ctx, `DELETE FROM projects WHERE id = $1`, project); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.CountHuddleMailSendsByOrganization(ctx, sqlc.CountHuddleMailSendsByOrganizationParams{OrganizationID: org, Since: past}); n != 3 {
		t.Errorf("%d audit rows survived the project, want 3", n)
	}
	var nullProject, named int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE project_id IS NULL), count(*) FILTER (WHERE project_name = 'Mail') FROM huddle_mail_sends WHERE organization_id = $1`, org).Scan(&nullProject, &named); err != nil || nullProject != 3 || named != 3 {
		t.Errorf("after the project was deleted: %d rows with no project, %d with its name, %v", nullProject, named, err)
	}
	// An unknown status is allowed; an invented one is not.
	var id pgtype.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM huddle_mail_sends WHERE organization_id = $1 LIMIT 1`, org).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := q.SettleHuddleMailSend(ctx, sqlc.SettleHuddleMailSendParams{ID: id, Status: "unknown"}); err != nil {
		t.Errorf("settle unknown: %v", err)
	}
	if err := q.SettleHuddleMailSend(ctx, sqlc.SettleHuddleMailSendParams{ID: id, Status: "maybe"}); err == nil {
		t.Error("settle with an invented status succeeded")
	}
}
