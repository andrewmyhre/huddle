package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// roleReader is a RoleReader over a fixed list of bindings per subject. It
// returns err when that is set.
type roleReader struct {
	bound map[string][]db.Binding
	err   error
	calls []string
}

func (r *roleReader) RoleBindingsOf(sub string) ([]db.Binding, error) {
	r.calls = append(r.calls, sub)
	if r.err != nil {
		return nil, r.err
	}
	return r.bound[sub], nil
}

func meHandler(t *testing.T, roles RoleReader) http.Handler {
	t.Helper()
	r := NewRouter("t", "0").WithAuth(newMemStore(), nil)
	if err := Register(r, op(http.MethodGet, MePath, Authenticated), NewMe(roles, nil, nil)); err != nil {
		t.Fatal(err)
	}
	return mustBuild(t, r, nil)
}

// TestMeReportsRolesFromTheReader: /api/v1/me lists every binding the reader
// returns for the signed-in subject, in its order, and asks for no one
// else's.
func TestMeReportsRolesFromTheReader(t *testing.T) {
	t.Parallel()
	rr := &roleReader{bound: map[string][]db.Binding{
		testSub: {{Role: "Admin", Domain: db.Global}, {Role: "Contributor", Domain: "proj-a"}},
	}}
	rec := request(meHandler(t, rr), http.MethodGet, MePath, testSessionID)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/me = %d: %s", rec.Code, rec.Body)
	}
	want := `{"id":"` + testSub + `","name":"Test User","email":"test@example.com","avatar":"https://example.com/a.png",` +
		`"roles":[{"role":"Admin","domain":"global"},{"role":"Contributor","domain":"proj-a"}],"multiple_organizations":false}`
	if got := string(bytes.TrimSpace(rec.Body.Bytes())); got != want {
		t.Fatalf("GET /api/v1/me = %s, want %s", got, want)
	}
	if len(rr.calls) != 1 || rr.calls[0] != testSub {
		t.Fatalf("reader asked for %v, want [%s]", rr.calls, testSub)
	}
}

// TestMeWithNoBindingsIsAnEmptyList: a subject the reader knows nothing
// about gets "roles": [], never null.
func TestMeWithNoBindingsIsAnEmptyList(t *testing.T) {
	t.Parallel()
	rec := request(meHandler(t, &roleReader{}), http.MethodGet, MePath, testSessionID)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"roles":[]`)) {
		t.Fatalf("GET /api/v1/me = %d %s, want 200 with \"roles\":[]", rec.Code, rec.Body)
	}
}

// TestMeRoleReadFailureIs503: a failure to read the bindings is a 503, so
// an outage never shows the user as holding no roles.
func TestMeRoleReadFailureIs503(t *testing.T) {
	t.Parallel()
	rec := request(meHandler(t, &roleReader{err: errors.New("db down")}), http.MethodGet, MePath, testSessionID)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/v1/me with the reader failing = %d %s, want 503", rec.Code, rec.Body)
	}
}

// orgLister is an OrganizationLister over n organizations, or err.
type orgLister struct {
	n   int
	err error
}

func (o orgLister) ListOrganizations(context.Context) ([]sqlc.Organization, error) {
	if o.err != nil {
		return nil, o.err
	}
	return make([]sqlc.Organization, o.n), nil
}

// TestMeReportsMultipleOrganizations (IMM-2185): multiple_organizations is
// true exactly when the instance has more than one organization, counted
// over every organization rather than the caller's bindings, so the UI's
// project paths are the same for every user. A failure to count is a 503,
// never a guess that would send the UI to the wrong path form.
func TestMeReportsMultipleOrganizations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		n    int
		want string
	}{{0, `"multiple_organizations":false`}, {1, `"multiple_organizations":false`}, {2, `"multiple_organizations":true`}, {3, `"multiple_organizations":true`}} {
		r := NewRouter("t", "0").WithAuth(newMemStore(), nil)
		// A user bound nowhere: the answer must not depend on the caller's bindings.
		if err := Register(r, op(http.MethodGet, MePath, Authenticated), NewMe(&roleReader{}, orgLister{n: tc.n}, nil)); err != nil {
			t.Fatal(err)
		}
		rec := request(mustBuild(t, r, nil), http.MethodGet, MePath, testSessionID)
		if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(tc.want)) {
			t.Errorf("GET /api/v1/me with %d organizations = %d %s, want 200 with %s", tc.n, rec.Code, rec.Body, tc.want)
		}
	}
	r := NewRouter("t", "0").WithAuth(newMemStore(), nil)
	if err := Register(r, op(http.MethodGet, MePath, Authenticated), NewMe(&roleReader{}, orgLister{err: errors.New("db down")}, nil)); err != nil {
		t.Fatal(err)
	}
	if rec := request(mustBuild(t, r, nil), http.MethodGet, MePath, testSessionID); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("GET /api/v1/me with the organization count failing = %d %s, want 503", rec.Code, rec.Body)
	}
}

// listOrgs is an OrganizationLister over a fixed list.
type listOrgs []sqlc.Organization

func (l listOrgs) ListOrganizations(context.Context) ([]sqlc.Organization, error) { return l, nil }

// TestMeCountExcludesPersonalOrganizations (IMM-2736): a personal
// organization is one user's own space, so it never counts toward
// multiple_organizations. One shared organization plus any number of
// personal ones keeps the /{project} paths; two shared ones still flip it.
func TestMeCountExcludesPersonalOrganizations(t *testing.T) {
	t.Parallel()
	shared := sqlc.Organization{}
	personal := sqlc.Organization{PersonalOwner: pgtype.Text{String: "sub", Valid: true}}
	for _, tc := range []struct {
		name string
		orgs listOrgs
		want string
	}{
		{"one shared, two personal", listOrgs{shared, personal, personal}, `"multiple_organizations":false`},
		{"only personal", listOrgs{personal, personal}, `"multiple_organizations":false`},
		{"two shared, one personal", listOrgs{shared, shared, personal}, `"multiple_organizations":true`},
	} {
		r := NewRouter("t", "0").WithAuth(newMemStore(), nil)
		if err := Register(r, op(http.MethodGet, MePath, Authenticated), NewMe(&roleReader{}, tc.orgs, nil)); err != nil {
			t.Fatal(err)
		}
		rec := request(mustBuild(t, r, nil), http.MethodGet, MePath, testSessionID)
		if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(tc.want)) {
			t.Errorf("%s: GET /api/v1/me = %d %s, want 200 with %s", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
}
