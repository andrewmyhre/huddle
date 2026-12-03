package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The Admin's directory handlers (IMM-2931). The SQL itself is pinned in
// db/directory_test.go; here the store is an in-memory one that honours the
// keyset parameters the way the SQL does, so a handler that drops part of a
// cursor, a filter or the audit write is caught.

func dirPerm() Permission { return Permission{Resource: InstallDirectory, Verb: Read} }

func dirID(kind, n int) pgtype.UUID {
	var u pgtype.UUID
	u.Bytes[0], u.Bytes[15] = byte(kind), byte(n)
	u.Bytes[6], u.Bytes[8] = 0x40, 0x80
	u.Valid = true
	return u
}

type memDirStore struct {
	mu       sync.Mutex
	orgs     []sqlc.ListDirectoryOrganizationsRow
	projects []sqlc.ListDirectoryProjectsRow
	sessions []sqlc.ListDirectorySessionsRow
	members  map[string][]sqlc.ListDirectoryMembersRow // by domain
	parts    map[pgtype.UUID][]sqlc.ListDirectoryParticipantsRow
	audit    []sqlc.InsertInstanceAuditEventParams
	auditErr error
	calls    int
	lastProj sqlc.ListDirectoryProjectsParams
	lastSess sqlc.ListDirectorySessionsParams
	lastDom  string
}

func (m *memDirStore) ListDirectoryOrganizations(_ context.Context, a sqlc.ListDirectoryOrganizationsParams) ([]sqlc.ListDirectoryOrganizationsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	var out []sqlc.ListDirectoryOrganizationsRow
	for _, r := range m.orgs {
		if r.Slug > a.AfterSlug && len(out) < int(a.PageSize) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memDirStore) ListDirectoryProjects(_ context.Context, a sqlc.ListDirectoryProjectsParams) ([]sqlc.ListDirectoryProjectsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.lastProj = a
	var out []sqlc.ListDirectoryProjectsRow
	for _, r := range m.projects {
		if a.OrganizationID.Valid && r.OrganizationID != a.OrganizationID {
			continue
		}
		if a.HasAfter && !(r.OrganizationName > a.AfterOrgName ||
			r.OrganizationName == a.AfterOrgName && (uuidString(r.OrganizationID) > uuidString(a.AfterOrgID) ||
				r.OrganizationID == a.AfterOrgID && (r.Name > a.AfterName || r.Name == a.AfterName && uuidString(r.ID) > uuidString(a.AfterID)))) {
			continue
		}
		if len(out) < int(a.PageSize) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memDirStore) ListDirectorySessions(_ context.Context, a sqlc.ListDirectorySessionsParams) ([]sqlc.ListDirectorySessionsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.lastSess = a
	var out []sqlc.ListDirectorySessionsRow
	for _, r := range m.sessions {
		if a.ProjectID.Valid && r.ProjectID != a.ProjectID || a.OrganizationID.Valid && r.OrganizationID != a.OrganizationID || a.Status.Valid && r.Status != a.Status.String {
			continue
		}
		if a.HasAfter {
			at, rt := a.AfterUpdatedAt.Time.UnixMicro(), r.UpdatedAt.Time.UnixMicro()
			if !(rt < at || rt == at && uuidString(r.ID) < uuidString(a.AfterID)) {
				continue
			}
		}
		if len(out) < int(a.PageSize) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memDirStore) ListDirectoryMembers(_ context.Context, a sqlc.ListDirectoryMembersParams) ([]sqlc.ListDirectoryMembersRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.lastDom = a.Domain
	var out []sqlc.ListDirectoryMembersRow
	for _, r := range m.members[a.Domain] {
		if a.HasAfter && !(r.Subject > a.AfterSubject || r.Subject == a.AfterSubject && r.Role > a.AfterRole) {
			continue
		}
		if len(out) < int(a.PageSize) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memDirStore) ListDirectoryParticipants(_ context.Context, a sqlc.ListDirectoryParticipantsParams) ([]sqlc.ListDirectoryParticipantsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	var out []sqlc.ListDirectoryParticipantsRow
	for _, r := range m.parts[a.SessionID] {
		if r.UserID > a.AfterUser && len(out) < int(a.PageSize) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memDirStore) DirectoryOrganizationExists(_ context.Context, id pgtype.UUID) (bool, error) {
	for _, o := range m.orgs {
		if o.ID == id {
			return true, nil
		}
	}
	return false, nil
}

func (m *memDirStore) DirectoryProjectExists(_ context.Context, id pgtype.UUID) (bool, error) {
	for _, p := range m.projects {
		if p.ID == id {
			return true, nil
		}
	}
	return false, nil
}

func (m *memDirStore) DirectorySessionExists(_ context.Context, id pgtype.UUID) (bool, error) {
	for _, s := range m.sessions {
		if s.ID == id {
			return true, nil
		}
	}
	return false, nil
}

func (m *memDirStore) InsertInstanceAuditEvent(_ context.Context, a sqlc.InsertInstanceAuditEventParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.auditErr != nil {
		return m.auditErr
	}
	m.audit = append(m.audit, a)
	return nil
}

func (m *memDirStore) auditLines() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, a := range m.audit {
		out = append(out, strings.Join([]string{a.Actor, a.Kind, a.Action, a.Subject, a.Detail}, "|"))
	}
	return out
}

type dirRig struct {
	store *memDirStore
	api   *DirectoryAPI
	authz *domainGrants
	h     http.Handler
}

// Two organizations that share a name (the personal-organization case), each
// with two projects that share a name, three sessions, members and
// participants.
func newDirRig(t *testing.T) *dirRig {
	t.Helper()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	st := &memDirStore{members: map[string][]sqlc.ListDirectoryMembersRow{}, parts: map[pgtype.UUID][]sqlc.ListDirectoryParticipantsRow{}}
	for i := 1; i <= 2; i++ {
		o := dirID(1, i)
		st.orgs = append(st.orgs, sqlc.ListDirectoryOrganizationsRow{ID: o, Slug: fmt.Sprintf("org-%d", i), Name: "Personal", CreatedAt: pgtype.Timestamptz{Time: at, Valid: true}, ProjectCount: 2, MemberCount: int64(i)})
		for j := 1; j <= 2; j++ {
			st.projects = append(st.projects, sqlc.ListDirectoryProjectsRow{ID: dirID(2, i*10+j), Name: "Notes", OrganizationID: o, OrganizationName: "Personal", OrganizationSlug: fmt.Sprintf("org-%d", i), CreatedAt: pgtype.Timestamptz{Time: at, Valid: true}, MemberCount: 1, SessionCount: 1})
		}
	}
	for i := 1; i <= 3; i++ {
		proj := st.projects[(i-1)%4]
		st.sessions = append(st.sessions, sqlc.ListDirectorySessionsRow{
			ID: dirID(3, i), Title: fmt.Sprintf("s%d", i), Status: "idle", CreatedBy: "alice", CreatedByName: "Alice",
			CreatedAt: pgtype.Timestamptz{Time: at, Valid: true}, UpdatedAt: pgtype.Timestamptz{Time: at, Valid: true}, // one shared time: the id breaks the tie
			ProjectID: proj.ID, ProjectName: proj.Name, OrganizationID: proj.OrganizationID, OrganizationName: proj.OrganizationName, OrganizationSlug: proj.OrganizationSlug,
		})
	}
	sort.Slice(st.sessions, func(i, j int) bool { return uuidString(st.sessions[i].ID) > uuidString(st.sessions[j].ID) })
	for _, r := range []string{"alice", "bob", "carol"} {
		st.members[db.OrganizationDomain(st.orgs[0].ID)] = append(st.members[db.OrganizationDomain(st.orgs[0].ID)], sqlc.ListDirectoryMembersRow{Subject: r, Role: "Organization Admin", Name: strings.ToUpper(r)})
		st.members[uuidString(st.projects[0].ID)] = append(st.members[uuidString(st.projects[0].ID)], sqlc.ListDirectoryMembersRow{Subject: r, Role: "Contributor"})
		st.parts[st.sessions[0].ID] = append(st.parts[st.sessions[0].ID], sqlc.ListDirectoryParticipantsRow{UserID: r, Role: "participant", State: "joined"})
	}
	rig := &dirRig{store: st, authz: &domainGrants{}}
	rig.api = NewDirectoryAPI(st, zap.NewNop())
	rig.authz.set(grantsIn(db.Global, dirPerm()))
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(zap.NewNop())
	for _, err := range []error{
		Register(r, op(http.MethodGet, AdminDirectoryOrganizationsPath, dirPerm()), rig.api.ListOrganizations),
		Register(r, op(http.MethodGet, AdminDirectoryOrgMembersPath, dirPerm()), rig.api.ListOrganizationMembers),
		Register(r, op(http.MethodGet, AdminDirectoryProjectsPath, dirPerm()), rig.api.ListProjects),
		Register(r, op(http.MethodGet, AdminDirectoryProjectMembersPath, dirPerm()), rig.api.ListProjectMembers),
		Register(r, op(http.MethodGet, AdminDirectorySessionsPath, dirPerm()), rig.api.ListSessions),
		Register(r, op(http.MethodGet, AdminDirectorySessionParticipantsPath, dirPerm()), rig.api.ListSessionParticipants),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, zap.NewNop())
	return rig
}

func (rig *dirRig) get(path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *dirRig) paths() map[string]string {
	st := rig.store
	return map[string]string{
		"organizations":        AdminDirectoryOrganizationsPath,
		"organization members": strings.Replace(AdminDirectoryOrgMembersPath, "{targetOrganizationID}", uuidString(st.orgs[0].ID), 1),
		"projects":             AdminDirectoryProjectsPath,
		"project members":      strings.Replace(AdminDirectoryProjectMembersPath, "{targetProjectID}", uuidString(st.projects[0].ID), 1),
		"sessions":             AdminDirectorySessionsPath,
		"participants":         strings.Replace(AdminDirectorySessionParticipantsPath, "{targetSessionID}", uuidString(st.sessions[0].ID), 1),
	}
}

// Every route is the Admin's alone: an Organization Admin (who holds the
// permission, if at all, only inside its organization, and the project's own
// permissions), a user with nothing, and a token all get 403 and no row, and
// the store is never read nor the audit written.
func TestDirectoryRoutesAreAdminOnly(t *testing.T) {
	t.Parallel()
	rig := newDirRig(t)
	paths := rig.paths()
	if len(paths) != 6 {
		t.Fatalf("%d routes, want 6: the control is broken", len(paths))
	}
	for name, p := range paths {
		if rec := rig.get(p); rec.Code != http.StatusOK {
			t.Fatalf("%s as the Admin = %d: %s (the control is broken)", name, rec.Code, rec.Body)
		}
	}
	for _, who := range []struct {
		name   string
		grants map[string]bool
	}{
		{"an organization admin", func() map[string]bool {
			m := grantsIn(db.OrganizationDomain(dirID(1, 1)), dirPerm(), Permission{Resource: Organizations, Verb: Read})
			for k := range grantsIn(uuidString(dirID(2, 11)), Permission{Resource: Projects, Verb: Read}) {
				m[k] = true
			}
			return m
		}()},
		{"a user with nothing", map[string]bool{}},
		{"the floor grants' holder", grantsIn(db.Global, Permission{Resource: InstallEgressGrants, Verb: Read})},
	} {
		rig.authz.set(who.grants)
		before := rig.store.calls
		nAudit := len(rig.store.auditLines())
		for name, p := range paths {
			rec := rig.get(p)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s on %s = %d, want 403: %s", who.name, name, rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "Personal") || strings.Contains(rec.Body.String(), "alice") {
				t.Errorf("%s on %s: the refusal carries directory data: %s", who.name, name, rec.Body)
			}
		}
		if rig.store.calls != before || len(rig.store.auditLines()) != nAudit {
			t.Errorf("%s: a refused list read the store or wrote the audit", who.name)
		}
	}
}

// A token is refused by the handler itself, even if the guard let it through
// (an organization token holding a read passes some guards).
func TestDirectoryHandlersRefuseTokens(t *testing.T) {
	t.Parallel()
	rig := newDirRig(t)
	ctx := noteRequestToken(noteRequestSession(context.Background(), &Session{UserID: testSub}), &Token{ID: "t", Scope: db.TokenScopeInstall, Name: "t", Role: db.CustomTokenRole})
	st := rig.store
	calls := []func() error{
		func() error { _, e := rig.api.ListOrganizations(ctx, &ListDirectoryOrganizationsInput{}); return e },
		func() error {
			_, e := rig.api.ListOrganizationMembers(ctx, &DirectoryOrganizationInput{ID: uuidString(st.orgs[0].ID)})
			return e
		},
		func() error { _, e := rig.api.ListProjects(ctx, &ListDirectoryProjectsInput{}); return e },
		func() error {
			_, e := rig.api.ListProjectMembers(ctx, &DirectoryProjectInput{ID: uuidString(st.projects[0].ID)})
			return e
		},
		func() error { _, e := rig.api.ListSessions(ctx, &ListDirectorySessionsInput{}); return e },
		func() error {
			_, e := rig.api.ListSessionParticipants(ctx, &DirectorySessionInput{ID: uuidString(st.sessions[0].ID)})
			return e
		},
	}
	for i, c := range calls {
		err := c()
		var se huma.StatusError
		if !errors.As(err, &se) || se.GetStatus() != http.StatusForbidden || !strings.Contains(err.Error(), "cannot") {
			t.Errorf("call %d by a token = %v, want a 403 refusal", i, err)
		}
	}
	// No session at all is refused too.
	if _, err := rig.api.ListProjects(context.Background(), &ListDirectoryProjectsInput{}); err == nil {
		t.Error("a request with no signed-in user was answered")
	}
	if st.calls != 0 || len(st.auditLines()) != 0 {
		t.Errorf("a refused call read the store (%d) or wrote the audit (%v)", st.calls, st.auditLines())
	}
}

// The lists span organizations: both organizations' rows appear, including
// the two with the same name, and a project and a session of each.
func TestDirectoryListsSpanOrganizations(t *testing.T) {
	t.Parallel()
	rig := newDirRig(t)
	var orgs ListDirectoryOrganizationsOutput
	decodeInto(t, rig.get(AdminDirectoryOrganizationsPath), &orgs.Body)
	if len(orgs.Body.Organizations) != 2 || orgs.Body.Organizations[0].ID == orgs.Body.Organizations[1].ID || orgs.Body.Organizations[1].MemberCount != 2 || orgs.Body.Organizations[0].ProjectCount != 2 {
		t.Errorf("organizations = %+v", orgs.Body.Organizations)
	}
	var projs ListDirectoryProjectsOutput
	decodeInto(t, rig.get(AdminDirectoryProjectsPath), &projs.Body)
	seen := map[string]bool{}
	for _, p := range projs.Body.Projects {
		seen[p.OrganizationID] = true
	}
	if len(projs.Body.Projects) != 4 || len(seen) != 2 {
		t.Errorf("projects = %+v, want 4 across 2 organizations", projs.Body.Projects)
	}
	var sess ListDirectorySessionsOutput
	decodeInto(t, rig.get(AdminDirectorySessionsPath), &sess.Body)
	orgsOfSessions := map[string]bool{}
	for _, s := range sess.Body.Sessions {
		orgsOfSessions[s.OrganizationID] = true
	}
	if len(sess.Body.Sessions) != 3 || len(orgsOfSessions) != 2 || sess.Body.Sessions[0].OrganizationSlug == "" || projs.Body.Projects[0].OrganizationSlug != "org-1" {
		t.Errorf("sessions = %+v, want 3 across 2 organizations", sess.Body.Sessions)
	}
	var mem DirectoryMembersOutput
	decodeInto(t, rig.get(rig.paths()["organization members"]), &mem.Body)
	if len(mem.Body.Members) != 3 || mem.Body.Members[0].User != "alice" || mem.Body.Members[0].Name != "ALICE" {
		t.Errorf("organization members = %+v", mem.Body.Members)
	}
	if rig.store.lastDom != db.OrganizationDomain(rig.store.orgs[0].ID) {
		t.Errorf("organization members read domain %q", rig.store.lastDom)
	}
	decodeInto(t, rig.get(rig.paths()["project members"]), &mem.Body)
	if rig.store.lastDom != uuidString(rig.store.projects[0].ID) || len(mem.Body.Members) != 3 || mem.Body.Members[0].Role != "Contributor" {
		t.Errorf("project members = %+v (domain %q)", mem.Body.Members, rig.store.lastDom)
	}
	var parts DirectoryParticipantsOutput
	decodeInto(t, rig.get(rig.paths()["participants"]), &parts.Body)
	if len(parts.Body.Participants) != 3 || parts.Body.Participants[0].State != "joined" {
		t.Errorf("participants = %+v", parts.Body.Participants)
	}
}

func decodeInto(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatal(err)
	}
}

// pageAll follows nextCursor with limit 1 and returns every row's key.
func pageAll[T any](t *testing.T, rig *dirRig, base string, key func(T) string, rows func(map[string]json.RawMessage) []T) []string {
	t.Helper()
	var keys []string
	cursor := ""
	for i := 0; ; i++ {
		if i > 30 {
			t.Fatal("paging does not end")
		}
		p := base
		sep := "?"
		if strings.Contains(p, "?") {
			sep = "&"
		}
		p += sep + "limit=1"
		if cursor != "" {
			p += "&cursor=" + url.QueryEscape(cursor)
		}
		rec := rig.get(p)
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d = %d: %s", i, rec.Code, rec.Body)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		rs := rows(body)
		if len(rs) > 1 {
			t.Fatalf("limit 1 returned %d rows", len(rs))
		}
		for _, r := range rs {
			keys = append(keys, key(r))
		}
		cursor = ""
		if c, ok := body["nextCursor"]; ok {
			_ = json.Unmarshal(c, &cursor)
		}
		if cursor == "" {
			return keys
		}
	}
}

func rowsOf[T any](field string) func(map[string]json.RawMessage) []T {
	return func(b map[string]json.RawMessage) []T {
		var out []T
		_ = json.Unmarshal(b[field], &out)
		return out
	}
}

// Paging by one visits every row exactly once, in the full list's order, with
// no duplicate and no gap: across two organizations of one name and two
// projects of one name, and across sessions sharing one time.
func TestDirectoryPaginationHasNoDuplicatesOrGaps(t *testing.T) {
	t.Parallel()
	rig := newDirRig(t)
	st := rig.store

	var wantOrgs []string
	for _, o := range st.orgs {
		wantOrgs = append(wantOrgs, uuidString(o.ID))
	}
	if got := pageAll(t, rig, AdminDirectoryOrganizationsPath, func(o DirectoryOrganization) string { return o.ID }, rowsOf[DirectoryOrganization]("organizations")); !reflect.DeepEqual(got, wantOrgs) {
		t.Errorf("organizations paged = %v, want %v", got, wantOrgs)
	}
	var wantProjs []string
	for _, p := range st.projects {
		wantProjs = append(wantProjs, uuidString(p.ID))
	}
	if got := pageAll(t, rig, AdminDirectoryProjectsPath, func(p DirectoryProject) string { return p.ID }, rowsOf[DirectoryProject]("projects")); !reflect.DeepEqual(got, wantProjs) {
		t.Errorf("projects paged = %v, want %v", got, wantProjs)
	}
	var wantSess []string
	for _, s := range st.sessions {
		wantSess = append(wantSess, uuidString(s.ID))
	}
	if got := pageAll(t, rig, AdminDirectorySessionsPath, func(s DirectorySession) string { return s.ID }, rowsOf[DirectorySession]("sessions")); !reflect.DeepEqual(got, wantSess) {
		t.Errorf("sessions paged = %v, want %v", got, wantSess)
	}
	if got := pageAll(t, rig, rig.paths()["organization members"], func(m DirectoryMember) string { return m.User }, rowsOf[DirectoryMember]("members")); !reflect.DeepEqual(got, []string{"alice", "bob", "carol"}) {
		t.Errorf("members paged = %v", got)
	}
	if got := pageAll(t, rig, rig.paths()["participants"], func(m DirectoryParticipant) string { return m.User }, rowsOf[DirectoryParticipant]("participants")); !reflect.DeepEqual(got, []string{"alice", "bob", "carol"}) {
		t.Errorf("participants paged = %v", got)
	}

	// An exact-fit page has no cursor, a page with one more row has one, for every list.
	for name, c := range map[string]struct {
		path  string
		total int
	}{
		"organizations": {AdminDirectoryOrganizationsPath, 2},
		"projects":      {AdminDirectoryProjectsPath, 4},
		"sessions":      {AdminDirectorySessionsPath, 3},
		"members":       {rig.paths()["organization members"], 3},
		"participants":  {rig.paths()["participants"], 3},
	} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal(rig.get(fmt.Sprintf("%s?limit=%d", c.path, c.total)).Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if _, ok := body["nextCursor"]; ok {
			t.Errorf("%s: an exact-fit page carries a cursor: %s", name, body["nextCursor"])
		}
		body = nil
		if err := json.Unmarshal(rig.get(fmt.Sprintf("%s?limit=%d", c.path, c.total-1)).Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if _, ok := body["nextCursor"]; !ok {
			t.Errorf("%s: a page with more rows has no cursor", name)
		}
	}
}

// Filters reach the store, and a cursor that is not ours is a 422, not a
// first page.
func TestDirectoryFiltersAndCursors(t *testing.T) {
	t.Parallel()
	rig := newDirRig(t)
	st := rig.store
	org2 := uuidString(st.orgs[1].ID)
	var projs ListDirectoryProjectsOutput
	decodeInto(t, rig.get(AdminDirectoryProjectsPath+"?organizationId="+org2), &projs.Body)
	if len(projs.Body.Projects) != 2 || projs.Body.Projects[0].OrganizationID != org2 {
		t.Errorf("organization filter = %+v", projs.Body.Projects)
	}
	var sess ListDirectorySessionsOutput
	decodeInto(t, rig.get(AdminDirectorySessionsPath+"?state=running"), &sess.Body)
	if len(sess.Body.Sessions) != 0 || st.lastSess.Status.String != "running" {
		t.Errorf("state filter = %+v (store saw %+v)", sess.Body.Sessions, st.lastSess)
	}
	decodeInto(t, rig.get(AdminDirectorySessionsPath+"?projectId="+uuidString(st.projects[0].ID)+"&organizationId="+uuidString(st.orgs[0].ID)), &sess.Body)
	if st.lastSess.ProjectID != st.projects[0].ID || st.lastSess.OrganizationID != st.orgs[0].ID {
		t.Errorf("store saw %+v", st.lastSess)
	}
	for _, p := range []string{
		AdminDirectoryProjectsPath + "?cursor=not-a-cursor",
		AdminDirectoryProjectsPath + "?cursor=" + encodeCursor(dirCursor{S: []string{"a"}}),
		AdminDirectorySessionsPath + "?cursor=" + encodeCursor(dirCursor{S: []string{uuidString(st.sessions[0].ID)}}), // no time
		AdminDirectoryOrganizationsPath + "?cursor=" + encodeCursor(dirCursor{S: []string{"a", "b"}}),
		AdminDirectoryProjectsPath + "?cursor=" + encodeCursor(dirCursor{S: []string{"n", "not-a-uuid", "n", "not-a-uuid"}}),
		AdminDirectoryProjectsPath + "?organizationId=nope",
		AdminDirectorySessionsPath + "?state=bogus",
		AdminDirectoryProjectsPath + "?limit=0",
		AdminDirectoryProjectsPath + "?limit=201",
	} {
		if rec := rig.get(p); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET %s = %d, want 422: %s", p, rec.Code, rec.Body)
		}
	}
	for _, p := range []string{
		strings.Replace(AdminDirectoryOrgMembersPath, "{targetOrganizationID}", uuidString(dirID(9, 9)), 1),
		strings.Replace(AdminDirectoryProjectMembersPath, "{targetProjectID}", uuidString(dirID(9, 9)), 1),
		strings.Replace(AdminDirectorySessionParticipantsPath, "{targetSessionID}", uuidString(dirID(9, 9)), 1),
	} {
		if rec := rig.get(p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
	if n := len(st.auditLines()); n != 3 {
		t.Errorf("%d audit rows after the filter reads, want 3 (a 404 and a 422 audit nothing): %v", n, st.auditLines())
	}
}

// Metadata only: every row carries exactly these keys, so a field that
// carries content cannot be added unnoticed.
func TestDirectoryRowsCarryNoContentFields(t *testing.T) {
	t.Parallel()
	rig := newDirRig(t)
	want := map[string]struct {
		field string
		keys  []string
	}{
		"organizations":        {"organizations", []string{"createdAt", "id", "memberCount", "name", "projectCount", "slug"}},
		"organization members": {"members", []string{"name", "role", "user"}},
		"projects":             {"projects", []string{"createdAt", "id", "memberCount", "name", "organizationId", "organizationName", "organizationSlug", "sessionCount"}},
		"project members":      {"members", []string{"role", "user"}},
		"sessions":             {"sessions", []string{"createdAt", "createdBy", "createdByName", "id", "lastActivityAt", "organizationId", "organizationName", "organizationSlug", "projectId", "projectName", "state", "title"}},
		"participants":         {"participants", []string{"role", "state", "user"}},
	}
	for name, p := range rig.paths() {
		w := want[name]
		var body map[string]json.RawMessage
		if err := json.Unmarshal(rig.get(p).Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		top := dirKeysOf(body)
		if !reflect.DeepEqual(top, []string{w.field}) && !reflect.DeepEqual(top, []string{w.field, "nextCursor"}) {
			t.Errorf("%s: top-level keys %v", name, top)
		}
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(body[w.field], &rows); err != nil || len(rows) == 0 {
			t.Fatalf("%s: no rows (%v): the control is broken", name, err)
		}
		if got := dirKeysOf(rows[0]); !reflect.DeepEqual(got, w.keys) {
			t.Errorf("%s: row keys %v, want exactly %v", name, got, w.keys)
		}
	}
}

func dirKeysOf(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Every list is audited: who listed what, with the filters and the number of
// rows, and not a row's content. A list whose audit cannot be written is not
// answered.
func TestDirectoryListsAreAudited(t *testing.T) {
	t.Parallel()
	rig := newDirRig(t)
	st := rig.store
	for _, p := range []string{
		AdminDirectoryOrganizationsPath + "?limit=1",
		AdminDirectoryProjectsPath + "?organizationId=" + uuidString(st.orgs[0].ID),
		AdminDirectorySessionsPath + "?state=idle",
		rig.paths()["organization members"],
		rig.paths()["project members"],
		rig.paths()["participants"],
	} {
		if rec := rig.get(p); rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", p, rec.Code, rec.Body)
		}
	}
	want := []string{
		testSub + "|directory|list|organizations|returned 1 (more)",
		testSub + "|directory|list|projects|returned 2; organization " + uuidString(st.orgs[0].ID),
		testSub + "|directory|list|sessions|returned 3; state idle",
		testSub + "|directory|list|organization " + uuidString(st.orgs[0].ID) + " members|returned 3",
		testSub + "|directory|list|project " + uuidString(st.projects[0].ID) + " members|returned 3",
		testSub + "|directory|list|session " + uuidString(st.sessions[0].ID) + " participants|returned 3",
	}
	if got := st.auditLines(); !reflect.DeepEqual(got, want) {
		t.Errorf("audit =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	st.auditErr = fmt.Errorf("db down")
	for name, p := range rig.paths() {
		rec := rig.get(p)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s with the audit down = %d, want 500", name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "alice") || strings.Contains(rec.Body.String(), "Personal") {
			t.Errorf("%s answered rows although the audit failed: %s", name, rec.Body)
		}
	}
}
