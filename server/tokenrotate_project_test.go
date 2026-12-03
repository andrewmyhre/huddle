package server

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Rotation of project tokens (IMM-2842), calling the handler over an
// in-memory transaction. Who may reach the route (Projects: Patch, the same
// as revoke) is the registration's, pinned in cmd/huddle-go; the scope, the
// grace, the audit row and the ceiling are the handler's.

type rotAuthz map[string]bool

func (a rotAuthz) Authorize(_ string, _ db.Scope, object, action string) (bool, error) {
	return a[object+"|"+action], nil
}

const (
	rotProjA = "a1a1a1a1-0000-4000-8000-000000000001"
	rotProjB = "b2b2b2b2-0000-4000-8000-000000000002"
)

func rotProjectRig(t *testing.T) (*ProjectTokenAPI, *memProjectTokenStore, context.Context) {
	api, store, ctx := newProjectTokenAuditRig()
	api.now = func() time.Time { return rotNow }
	api.getProject = func(context.Context, pgtype.UUID) (sqlc.Project, error) { return sqlc.Project{}, nil }
	return api, store, ctx
}

func (m *memProjectTokenStore) seed(t *testing.T, project, name, role string, perms []string, created, expires time.Time) sqlc.ProjectToken {
	_, row := seedToken(db.TokenScopeProject, mustUUID(t, project), pgtype.UUID{}, name, role, perms, created, expires)
	m.rows = append(m.rows, row)
	return row
}

func rotateProject(api *ProjectTokenAPI, ctx context.Context, project string, id pgtype.UUID) (*ProjectTokenRotatedOutput, error) {
	return api.Rotate(ctx, &RotateProjectTokenInput{ProjectID: project, TokenID: uuidString(id)})
}

func TestRotateProjectToken(t *testing.T) {
	t.Parallel()
	api, store, ctx := rotProjectRig(t)
	old := store.seed(t, rotProjA, "ci", db.ProjectFilesWriterRole, nil, rotNow.Add(-time.Hour), rotNow.Add(72*time.Hour))
	out, err := rotateProject(api, ctx, rotProjA, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Body.Token.Name != "ci-2" || out.Body.Token.Role != db.ProjectFilesWriterRole || !db.ValidProjectTokenShape(out.Body.Secret) {
		t.Errorf("replacement = %+v", out.Body.Token)
	}
	if want := rotNow.Add(24 * time.Hour); !out.Body.Previous.ExpiresAt.Equal(want) || !store.rows[0].ExpiresAt.Time.Equal(want) {
		t.Errorf("old expires %v / %v, want %v", out.Body.Previous.ExpiresAt, store.rows[0].ExpiresAt.Time, want)
	}
	if want := rotNow.Add(73 * time.Hour); !out.Body.Token.ExpiresAt.Equal(want) {
		t.Errorf("replacement expires %v, want %v", out.Body.Token.ExpiresAt, want)
	}
	if got, want := store.lines(), []string{rotProjA + "|" + testSub + "|token|rotate|ci (Project Files Writer) -> ci-2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("audit = %v, want %v", got, want)
	}
	stored := store.rows[len(store.rows)-1]
	if stored.Scope != "project" || uuidString(stored.ProjectID) != rotProjA || stored.OrganizationID.Valid {
		t.Errorf("stored replacement = %+v", stored)
	}
}

func TestRotateProjectTokenGraceNeverExtends(t *testing.T) {
	t.Parallel()
	api, store, ctx := rotProjectRig(t)
	soon := store.seed(t, rotProjA, "soon", db.AgentClientRole, nil, rotNow.Add(-time.Hour), rotNow.Add(3*time.Hour))
	never := store.seed(t, rotProjA, "never", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	for _, c := range []struct {
		id   pgtype.UUID
		want time.Time
	}{{soon.ID, rotNow.Add(3 * time.Hour)}, {never.ID, rotNow.Add(24 * time.Hour)}} {
		if _, err := rotateProject(api, ctx, rotProjA, c.id); err != nil {
			t.Fatal(err)
		}
		for _, r := range store.rows {
			if r.ID == c.id && !r.ExpiresAt.Time.Equal(c.want) {
				t.Errorf("%s expires %v, want %v", r.Name, r.ExpiresAt.Time, c.want)
			}
		}
	}
}

func TestRotateProjectTokenRefusals(t *testing.T) {
	t.Parallel()
	api, store, ctx := rotProjectRig(t)
	revoked := store.seed(t, rotProjA, "gone", db.AgentClientRole, nil, rotNow, time.Time{})
	store.rows[0].RevokedAt = pgtype.Timestamptz{Time: rotNow, Valid: true}
	theirs := store.seed(t, rotProjB, "theirs", db.AgentClientRole, nil, rotNow, time.Time{})
	_, org := seedToken(db.TokenScopeOrganization, pgtype.UUID{}, mustUUID(t, scopeOrgA), "org", db.AgentClientRole, nil, rotNow, time.Time{})
	_, inst := seedToken(db.TokenScopeInstall, pgtype.UUID{}, pgtype.UUID{}, "inst", db.CustomTokenRole, []string{"Users: Read"}, rotNow, rotNow.Add(time.Hour))
	store.rows = append(store.rows, org, inst)
	before := len(store.rows)
	for name, c := range map[string]struct {
		project string
		id      pgtype.UUID
		want    int
	}{
		"revoked":       {rotProjA, revoked.ID, http.StatusConflict},
		"other project": {rotProjA, theirs.ID, http.StatusNotFound},
		"org token":     {rotProjA, org.ID, http.StatusNotFound},
		"install token": {rotProjA, inst.ID, http.StatusNotFound},
		"missing":       {rotProjA, mustUUID(t, scopeNone), http.StatusNotFound},
	} {
		_, err := rotateProject(api, ctx, c.project, c.id)
		if got := itStatus(err); got != c.want {
			t.Errorf("%s: %v, want %d", name, err, c.want)
		}
	}
	if len(store.rows) != before || len(store.audit) != 0 {
		t.Errorf("a refused rotation changed the store: %d rows (was %d), %d audit rows", len(store.rows), before, len(store.audit))
	}
	for _, r := range store.rows {
		if r.Name != "inst" && r.ExpiresAt.Valid {
			t.Errorf("%s was given an expiry", r.Name)
		}
	}
	// A caller that is not a signed-in user, a token included, is refused.
	if _, err := rotateProject(api, context.Background(), rotProjA, theirs.ID); itStatus(err) != http.StatusForbidden || !strings.Contains(err.Error(), "signed-in") {
		t.Errorf("no session = %v, want 403", err)
	}
	if _, err := api.Rotate(ctx, &RotateProjectTokenInput{ProjectID: rotProjA, TokenID: "nope"}); itStatus(err) != http.StatusNotFound {
		t.Errorf("malformed token id = %v, want 404", err)
	}
	if _, err := api.Rotate(ctx, &RotateProjectTokenInput{ProjectID: "nope", TokenID: uuidString(theirs.ID)}); itStatus(err) != http.StatusNotFound {
		t.Errorf("malformed project id = %v, want 404", err)
	}
}

func TestRotateProjectTokenAuditFailureRollsBack(t *testing.T) {
	t.Parallel()
	api, store, ctx := rotProjectRig(t)
	old := store.seed(t, rotProjA, "ci", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	store.failAudit = true
	if _, err := rotateProject(api, ctx, rotProjA, old.ID); itStatus(err) != http.StatusInternalServerError {
		t.Errorf("rotate with a failing audit = %v, want 500", err)
	}
	if len(store.rows) != 1 || store.rows[0].ExpiresAt.Valid {
		t.Error("a failed audit write left a replacement or a shortened expiry")
	}
}

func TestRotateProjectCustomCeiling(t *testing.T) {
	t.Parallel()
	api, store, ctx := rotProjectRig(t)
	set := []string{"AgentConversations: Read", "ProjectFiles: Read"}
	old := store.seed(t, rotProjA, "custom", db.CustomTokenRole, set, rotNow.Add(-time.Hour), time.Time{})
	// No authorizer: fail closed.
	if _, err := rotateProject(api, ctx, rotProjA, old.ID); itStatus(err) != http.StatusForbidden {
		t.Errorf("no authorizer = %v, want 403", err)
	}
	api.WithAuthorizer(rotAuthz{"AgentConversations|Read": true})
	if _, err := rotateProject(api, ctx, rotProjA, old.ID); itStatus(err) != http.StatusForbidden || !strings.Contains(err.Error(), "ProjectFiles: Read") {
		t.Errorf("rotator missing one = %v, want 403 naming it", err)
	}
	if len(store.rows) != 1 || len(store.audit) != 0 || store.rows[0].ExpiresAt.Valid {
		t.Error("a refused ceiling changed the store")
	}
	api.WithAuthorizer(rotAuthz{"AgentConversations|Read": true, "ProjectFiles|Read": true})
	out, err := rotateProject(api, ctx, rotProjA, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Body.Token.Role != db.CustomTokenRole || !reflect.DeepEqual(out.Body.Token.Permissions, set) {
		t.Errorf("replacement = %+v, want Custom with %v", out.Body.Token, set)
	}
}

func TestRotateProjectTokenTwiceAndNameRace(t *testing.T) {
	t.Parallel()
	api, store, ctx := rotProjectRig(t)
	old := store.seed(t, rotProjA, "ci", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	out, err := rotateProject(api, ctx, rotProjA, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	rows, audit := len(store.rows), len(store.audit)
	if _, err := rotateProject(api, ctx, rotProjA, old.ID); itStatus(err) != http.StatusConflict {
		t.Errorf("second rotation = %v, want 409", err)
	}
	if len(store.rows) != rows || len(store.audit) != audit {
		t.Error("a refused second rotation stored or audited something")
	}
	if got, want := store.lines()[0], rotProjA+"|"+testSub+"|token|rotate|ci (Agent Client) -> "+out.Body.Token.Name; got != want {
		t.Errorf("audit = %q, want %q", got, want)
	}
	// A name taken after the check: 409.
	other := store.seed(t, rotProjA, "other", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	store.seed(t, rotProjA, "other-2", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	store.hideNames = true
	rows = len(store.rows)
	if _, err := rotateProject(api, ctx, rotProjA, other.ID); itStatus(err) != http.StatusConflict {
		t.Errorf("name race = %v, want 409", err)
	}
	if len(store.rows) != rows {
		t.Error("a lost name race left a row")
	}
}
