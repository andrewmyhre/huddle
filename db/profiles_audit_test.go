package db

import (
	"context"
	"strings"
	"testing"
)

// Migration 000071 (IMM-2891): kind profile is accepted by the project's,
// the organization's and the instance's audit, and any other kind is still
// refused (the control: the constraint was replaced, not dropped). Runs only
// where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestProfileAuditKind(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t)
	ctx := context.Background()
	const (
		id1 = "eeeeeeee-eeee-4eee-8eee-eeeeeeee7101"
		id2 = "eeeeeeee-eeee-4eee-8eee-eeeeeeee7102"
		id3 = "eeeeeeee-eeee-4eee-8eee-eeeeeeee7103"
		id4 = "eeeeeeee-eeee-4eee-8eee-eeeeeeee7104"
	)
	for _, tc := range []struct{ name, ok, bad string }{
		{"project", `INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject) VALUES ('` + id1 + `', '` + prProjA + `', 'u', 'profile', 'create', 'coder')`,
			`INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject) VALUES ('` + id4 + `', '` + prProjA + `', 'u', 'nonsense', 'create', 'coder')`},
		{"organization", `INSERT INTO organization_audit_events (id, organization_id, actor, kind, action, subject) VALUES ('` + id2 + `', '` + prOrgA + `', 'u', 'profile', 'set', 'coder')`,
			`INSERT INTO organization_audit_events (id, organization_id, actor, kind, action, subject) VALUES ('` + id4 + `', '` + prOrgA + `', 'u', 'nonsense', 'set', 'coder')`},
		{"instance", `INSERT INTO instance_audit_events (id, actor, kind, action, subject) VALUES ('` + id3 + `', 'u', 'profile', 'patch', 'coder')`,
			`INSERT INTO instance_audit_events (id, actor, kind, action, subject) VALUES ('` + id4 + `', 'u', 'nonsense', 'patch', 'coder')`},
	} {
		if _, err := r.pool.Exec(ctx, tc.ok); err != nil {
			t.Errorf("%s: kind profile refused: %v", tc.name, err)
		}
		if _, err := r.pool.Exec(ctx, tc.bad); err == nil || !strings.Contains(err.Error(), "kind_check") {
			t.Errorf("%s: kind nonsense = %v, want a kind_check violation", tc.name, err)
		}
	}
}
