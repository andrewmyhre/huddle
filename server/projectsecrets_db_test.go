package server

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The project secrets API over the real test Postgres (IMM-2461): the
// migration's tables and checks, the transaction, the row binding and the
// cascade. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestProjectSecretsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "media", Name: "media", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	a := NewProjectSecretAPI(pool, testBox(t), allowAll{}, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	pid := uuidString(project)

	set := func(name, value string) *SetProjectSecretOutput {
		t.Helper()
		in := &SetProjectSecretInput{ProjectID: pid, Name: name}
		in.Body.Value = value
		out, err := a.Set(sctx, in)
		if err != nil {
			t.Fatalf("set %s: %v", name, err)
		}
		return out
	}
	if out := set("TV_URL", secretValue); !out.Body.Created || out.Body.Secret.CreatedAt.IsZero() {
		t.Errorf("first set = %+v", out.Body)
	}
	if out := set("TV_URL", secretValue+"-2"); out.Body.Created {
		t.Error("the second set of a name was not a replace")
	}
	set("MOVIES_URL", secretValue+"-movies")

	// The stored bytes are not the value.
	var raw []byte
	if err := pool.QueryRow(ctx, "SELECT value_ciphertext FROM project_secrets WHERE project_id = $1 AND name = 'TV_URL'", project).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(secretValue)) {
		t.Error("value_ciphertext holds the plain value")
	}
	env, err := a.LaunchEnv(ctx, project)
	if err != nil || env["TV_URL"] != secretValue+"-2" || env["MOVIES_URL"] != secretValue+"-movies" {
		t.Fatalf("launch env = %v, %v", keysOf(env), err)
	}

	// The audit rows, newest first, with names only.
	ev, err := a.AuditEvents(ctx, &ProjectAuditEventsInput{ProjectID: pid, Kind: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ev.Body.Events {
		got = append(got, e.Action+" "+e.Subject+" "+e.Actor)
	}
	want := []string{"set MOVIES_URL " + testSub, "replace TV_URL " + testSub, "set TV_URL " + testSub}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("audit = %q, want %q", got, want)
	}

	// The migration's own name check, beneath the API's.
	if _, err := pool.Exec(ctx, "INSERT INTO project_secrets (id, project_id, name, value_ciphertext, created_by, updated_by) VALUES (gen_random_uuid(), $1, 'lower', '\\x00', 'x', 'x')", project); err == nil {
		t.Error("the table took a lower-case name")
	}
	if _, err := pool.Exec(ctx, "INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject) VALUES (gen_random_uuid(), $1, 'x', 'other', 'set', 'X')", project); err == nil {
		t.Error("the audit table took an unknown kind")
	}

	// A ciphertext moved onto another row does not open there.
	if _, err := pool.Exec(ctx, "UPDATE project_secrets SET value_ciphertext = $2 WHERE project_id = $1 AND name = 'MOVIES_URL'", project, raw); err != nil {
		t.Fatal(err)
	}
	var bad errSecretUnopenable
	if _, err := a.LaunchEnv(ctx, project); !errors.As(err, &bad) || bad.name != "MOVIES_URL" {
		t.Errorf("launch env with a moved ciphertext = %v", err)
	}

	// Delete, then a second delete is 404.
	if _, err := a.Delete(sctx, &ProjectSecretInput{ProjectID: pid, Name: "MOVIES_URL"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Delete(sctx, &ProjectSecretInput{ProjectID: pid, Name: "MOVIES_URL"}); err == nil {
		t.Error("deleting a deleted secret succeeded")
	}

	// The rows go with the project.
	if _, err := q.DeleteProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"project_secrets", "project_audit_events"} {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE project_id = $1", project).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s keeps %d rows of a deleted project", table, n)
		}
	}
	in := &SetProjectSecretInput{ProjectID: pid, Name: "X_URL"}
	in.Body.Value = secretValue
	if _, err := a.Set(sctx, in); err == nil {
		t.Error("set in a deleted project succeeded")
	}
}
