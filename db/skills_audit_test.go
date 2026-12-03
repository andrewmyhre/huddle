package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/skills"
)

// Migration 000064 and the audited store methods (IMM-2877): a change and its
// audit event are one transaction, in the tier's own audit table; a rename
// needs allowRename. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestSkillsAuditedWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newSkillRig(t)
	// A random-ish subject so a parallel test's rows do not count.
	const actor = "skill-audit-user"
	next := 0
	freshID := func() pgtype.UUID {
		next++
		return testUUID(t, "eeeeeeee-eeee-4eee-8eee-eeeeeeeeee"+string(rune('0'+next/10))+string(rune('0'+next%10)))
	}
	count := func(table, subject string) int {
		t.Helper()
		var n int
		if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE kind = 'skill' AND subject = $1 AND actor = $2`, subject, actor).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	audit := func(table, action string, realm skills.Realm) skills.AuditFunc {
		return func(ctx context.Context, q skills.AuditTx, sk, _ sqlc.Skill) error {
			id := freshID()
			switch table {
			case "project_audit_events":
				return q.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: realm.ProjectID, Actor: actor, Kind: "skill", Action: action, Subject: sk.Name})
			case "organization_audit_events":
				return q.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: realm.OrganizationID, Actor: actor, Kind: "skill", Action: action, Subject: sk.Name})
			}
			return q.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: actor, Kind: "skill", Action: action, Subject: sk.Name})
		}
	}
	for _, tc := range []struct {
		table, create, replace string
		realm                  skills.Realm
	}{
		{"project_audit_events", "create", "replace", r.projA},
		{"organization_audit_events", "create", "set", r.orgA},
		{"instance_audit_events", "create", "patch", r.install},
	} {
		name := "audited-" + tc.table[:4]
		sk, err := r.st.CreateAudited(ctx, tc.realm, freshID(), skillZip(t, name, "v1"), actor, audit(tc.table, tc.create, tc.realm))
		if err != nil {
			t.Fatalf("%s create: %v", tc.table, err)
		}
		if n := count(tc.table, name); n != 1 {
			t.Errorf("%s: %d audit rows after create, want 1", tc.table, n)
		}
		// A replace with another name needs allowRename, and a refused one
		// writes neither the change nor an audit row.
		if _, err := r.st.ReplaceAudited(ctx, tc.realm, sk.ID, skillZip(t, name+"-2", "v2"), actor, false, audit(tc.table, tc.replace, tc.realm)); !errors.Is(err, skills.ErrNameChanged) {
			t.Errorf("%s: renaming replace = %v, want ErrRenameRefused", tc.table, err)
		}
		if got, _ := r.st.Get(ctx, tc.realm, sk.ID); got.Name != name || count(tc.table, name+"-2") != 0 {
			t.Errorf("%s: a refused rename changed the skill (%q) or audited", tc.table, got.Name)
		}
		// Same name: allowed, audited.
		if _, err := r.st.ReplaceAudited(ctx, tc.realm, sk.ID, skillZip(t, name, "v3"), actor, false, audit(tc.table, tc.replace, tc.realm)); err != nil {
			t.Fatalf("%s replace: %v", tc.table, err)
		}
		// With allowRename the new name is stored and audited under it.
		if _, err := r.st.ReplaceAudited(ctx, tc.realm, sk.ID, skillZip(t, name+"-2", "v4"), actor, true, audit(tc.table, tc.replace, tc.realm)); err != nil {
			t.Fatalf("%s rename: %v", tc.table, err)
		}
		if count(tc.table, name) != 2 || count(tc.table, name+"-2") != 1 {
			t.Errorf("%s: audit rows %d and %d, want 2 and 1", tc.table, count(tc.table, name), count(tc.table, name+"-2"))
		}
		// An audit failure rolls the write back.
		boom := errors.New("audit failed")
		if err := r.st.DeleteAudited(ctx, tc.realm, sk.ID, func(context.Context, skills.AuditTx, sqlc.Skill, sqlc.Skill) error { return boom }); !errors.Is(err, boom) {
			t.Fatalf("%s delete with a failing audit = %v", tc.table, err)
		}
		if _, err := r.st.Get(ctx, tc.realm, sk.ID); err != nil {
			t.Errorf("%s: the skill is gone after a rolled-back delete: %v", tc.table, err)
		}
		if err := r.st.DeleteAudited(ctx, tc.realm, sk.ID, audit(tc.table, "delete", tc.realm)); err != nil {
			t.Fatalf("%s delete: %v", tc.table, err)
		}
		if n := count(tc.table, name+"-2"); n != 2 {
			t.Errorf("%s: %d audit rows for the renamed skill, want 2 (rename, delete)", tc.table, n)
		}
		// A skill of another realm is not found, so nothing is audited.
		if err := r.st.DeleteAudited(ctx, tc.realm, sk.ID, audit(tc.table, "delete", tc.realm)); !errors.Is(err, skills.ErrNotFound) {
			t.Errorf("%s: deleting twice = %v, want ErrNotFound", tc.table, err)
		}
	}
	// A create whose audit fails stores nothing.
	skID := freshID()
	boom := errors.New("audit failed")
	if _, err := r.st.CreateAudited(ctx, r.projA, skID, skillZip(t, "no-trace", "v1"), actor, func(context.Context, skills.AuditTx, sqlc.Skill, sqlc.Skill) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("create with a failing audit = %v", err)
	}
	if _, err := r.st.Get(ctx, r.projA, skID); !errors.Is(err, skills.ErrNotFound) {
		t.Errorf("a rolled-back create left a skill: %v", err)
	}
}
