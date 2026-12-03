package db

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// The Admin's directory queries (IMM-2931, migration 000077) against
// Postgres: every list is keyset-paged on a total order ending in an id, so
// duplicate names (every personal organization is "Personal") neither
// interleave nor drop a row at a page boundary.

func dirUUID(kind, n int) string {
	return fmt.Sprintf("d%07d-0000-4000-8000-%012d", kind, n)
}

// seedDirectory makes three organizations that all share one name, each with
// two projects that share one name, so a name tie is everywhere.
func seedDirectory(t *testing.T) (*sqlc.Queries, *pgxpool.Pool, []string, []string, func(string) pgtype.UUID) {
	t.Helper()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	var orgs, projs []string
	for i := 1; i <= 3; i++ {
		id := dirUUID(1, i)
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, id), Slug: fmt.Sprintf("dir-org-%d", i), Name: "Personal", CreatedBy: "u1"}); err != nil {
			t.Fatal(err)
		}
		orgs = append(orgs, id)
		for j := 1; j <= 2; j++ {
			pid := dirUUID(2, i*10+j)
			p := projectIn(t, id, pid, fmt.Sprintf("dir-proj-%d-%d", i, j))
			p.Name = "Notes"
			if _, err := q.CreateProject(ctx, p); err != nil {
				t.Fatal(err)
			}
			projs = append(projs, pid)
		}
	}
	a := coredb.NewCasbinAdapter(pool)
	for _, r := range [][]string{
		{"alice", OrganizationOwnerRole, OrganizationDomain(testUUID(t, orgs[0]))},
		{"alice", OrganizationAdminRole, OrganizationDomain(testUUID(t, orgs[0]))}, // two roles: two member rows, one person
		{"bob", OrganizationAdminRole, OrganizationDomain(testUUID(t, orgs[0]))},
		{"token:ci", OrganizationAdminRole, OrganizationDomain(testUUID(t, orgs[0]))}, // never listed
		{"carol", "Contributor", projs[0]},
		{"dave", "Contributor", projs[0]},
		{"token:ci", "Contributor", projs[0]},
		{"erin", "Contributor", projs[1]},
		{"root", AdminRole, Global},
	} {
		if err := a.AddPolicy("g", "g", r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users (subject, name, email) VALUES ('alice', 'Alice A', 'a@example.test')`); err != nil {
		t.Fatal(err)
	}
	return q, pool, orgs, projs, func(s string) pgtype.UUID { return testUUID(t, s) }
}

// TestListDirectoryOrganizationsPages: paging one at a time returns the same
// rows as one big page, with no duplicate and no gap, and counts are exact.
func TestListDirectoryOrganizationsPages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q, _, orgs, _, u := seedDirectory(t)
	all, err := q.ListDirectoryOrganizations(ctx, sqlc.ListDirectoryOrganizationsParams{PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) < 3 {
		t.Fatalf("only %d organizations: the control is broken", len(all))
	}
	var paged []sqlc.ListDirectoryOrganizationsRow
	after := ""
	for i := 0; ; i++ {
		if i > 50 {
			t.Fatal("paging does not end")
		}
		rows, err := q.ListDirectoryOrganizations(ctx, sqlc.ListDirectoryOrganizationsParams{AfterSlug: after, PageSize: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			break
		}
		paged = append(paged, rows[0])
		after = rows[0].Slug
	}
	if !reflect.DeepEqual(paged, all) {
		t.Errorf("paged rows differ from the full list:\n paged %v\n full  %v", paged, all)
	}
	by := map[pgtype.UUID]sqlc.ListDirectoryOrganizationsRow{}
	for _, r := range all {
		if r.Slug == "" || r.ID == (pgtype.UUID{}) {
			t.Errorf("row without a slug or id: %+v", r)
		}
		by[r.ID] = r
	}
	first := by[u(orgs[0])]
	if first.ProjectCount != 2 || first.MemberCount != 2 || first.Name != "Personal" {
		t.Errorf("organization 1 = %+v, want 2 projects and 2 members (alice twice and a token are not 4)", first)
	}
	if second := by[u(orgs[1])]; second.ProjectCount != 2 || second.MemberCount != 0 {
		t.Errorf("organization 2 = %+v, want 2 projects and 0 members", second)
	}
}

// TestListDirectoryProjectsPagesAcrossDuplicateNames: three organizations
// with one name and two projects with one name each. Paging by one visits all
// six exactly once, in the full list's order, and the organization filter
// keeps one organization's.
func TestListDirectoryProjectsPagesAcrossDuplicateNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q, _, orgs, projs, u := seedDirectory(t)
	all, err := q.ListDirectoryProjects(ctx, sqlc.ListDirectoryProjectsParams{PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 6 {
		t.Fatalf("%d projects, want 6", len(all))
	}
	var paged []sqlc.ListDirectoryProjectsRow
	p := sqlc.ListDirectoryProjectsParams{PageSize: 1}
	for i := 0; ; i++ {
		if i > 20 {
			t.Fatal("paging does not end")
		}
		rows, err := q.ListDirectoryProjects(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			break
		}
		r := rows[0]
		paged = append(paged, r)
		p.HasAfter, p.AfterOrgName, p.AfterOrgID, p.AfterName, p.AfterID = true, r.OrganizationName, r.OrganizationID, r.Name, r.ID
	}
	if !reflect.DeepEqual(paged, all) {
		t.Errorf("paged rows differ from the full list:\n paged %v\n full  %v", paged, all)
	}
	seen := map[pgtype.UUID]bool{}
	for _, r := range all {
		if seen[r.ID] {
			t.Errorf("project %v listed twice", r.ID)
		}
		seen[r.ID] = true
	}
	for i := 1; i < len(all); i++ {
		a, b := all[i-1], all[i]
		if a.OrganizationName == b.OrganizationName && a.OrganizationID == b.OrganizationID {
			continue
		}
		// organizations of one name must not interleave: once we leave an
		// organization we never see it again.
		for _, later := range all[i:] {
			if later.OrganizationID == a.OrganizationID {
				t.Errorf("projects of organization %v interleave with another's", a.OrganizationID)
			}
		}
	}
	filtered, err := q.ListDirectoryProjects(ctx, sqlc.ListDirectoryProjectsParams{OrganizationID: u(orgs[1]), PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 2 || filtered[0].OrganizationID != u(orgs[1]) || filtered[1].OrganizationID != u(orgs[1]) {
		t.Errorf("organization filter = %+v, want exactly organization 2's two projects", filtered)
	}
	byID := map[pgtype.UUID]sqlc.ListDirectoryProjectsRow{}
	for _, r := range all {
		byID[r.ID] = r
	}
	if r := byID[u(projs[0])]; r.MemberCount != 2 || r.SessionCount != 0 || r.OrganizationName != "Personal" || r.OrganizationSlug != "dir-org-1" {
		t.Errorf("project 1 = %+v, want 2 members (a token is not one) and 0 sessions", r)
	}
}

// TestListDirectorySessions: filters by project, organization and status,
// newest activity first with ties broken by id, paging with no duplicate or
// gap across a tie, and the creator's name when they have one.
func TestListDirectorySessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q, pool, orgs, projs, u := seedDirectory(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	// Six sessions: 0-3 in project 1 (organization 1), 4-5 in project 3
	// (organization 2). 0-3 share one updated_at so the id is the tiebreak.
	for i := 0; i < 6; i++ {
		proj, status, by, at := projs[0], "idle", "alice", base
		if i >= 4 {
			proj, at = projs[2], base.Add(time.Duration(i)*time.Hour)
		}
		if i%2 == 1 {
			status = "running"
		}
		if i == 5 {
			by = "never-signed-in"
		}
		id := u(dirUUID(3, i+1))
		if _, err := q.CreateSession(ctx, sqlc.CreateSessionParams{ID: id, ProjectID: u(proj), CreatedBy: by, Title: fmt.Sprintf("s%d", i), HarnessKind: "h", ProviderName: "p", Model: "m", Status: status}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE sessions SET updated_at = $2 WHERE id = $1`, id, at); err != nil {
			t.Fatal(err)
		}
	}
	projRows, err := q.ListDirectoryProjects(ctx, sqlc.ListDirectoryProjectsParams{PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[pgtype.UUID]int64{}
	for _, r := range projRows {
		counts[r.ID] = r.SessionCount
	}
	if counts[u(projs[0])] != 4 || counts[u(projs[2])] != 2 || counts[u(projs[1])] != 0 {
		t.Errorf("project session counts = %v, want 4, 0 and 2 for projects 1, 2 and 3", counts)
	}
	list := func(p sqlc.ListDirectorySessionsParams) []string {
		t.Helper()
		p.PageSize = 1000
		rows, err := q.ListDirectorySessions(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		var titles []string
		for _, r := range rows {
			titles = append(titles, r.Title)
		}
		return titles
	}
	all := list(sqlc.ListDirectorySessionsParams{})
	// Newest first: s5 (+5h), s4 (+4h), then the tie by id descending: s3 s2 s1 s0.
	if want := []string{"s5", "s4", "s3", "s2", "s1", "s0"}; !reflect.DeepEqual(all, want) {
		t.Errorf("order = %v, want %v", all, want)
	}
	if got := list(sqlc.ListDirectorySessionsParams{ProjectID: u(projs[0])}); !reflect.DeepEqual(got, []string{"s3", "s2", "s1", "s0"}) {
		t.Errorf("project filter = %v", got)
	}
	if got := list(sqlc.ListDirectorySessionsParams{OrganizationID: u(orgs[1])}); !reflect.DeepEqual(got, []string{"s5", "s4"}) {
		t.Errorf("organization filter = %v", got)
	}
	if got := list(sqlc.ListDirectorySessionsParams{Status: pgtype.Text{String: "running", Valid: true}}); !reflect.DeepEqual(got, []string{"s5", "s3", "s1"}) {
		t.Errorf("state filter = %v", got)
	}
	if got := list(sqlc.ListDirectorySessionsParams{OrganizationID: u(orgs[0]), Status: pgtype.Text{String: "running", Valid: true}}); !reflect.DeepEqual(got, []string{"s3", "s1"}) {
		t.Errorf("organization and state filters = %v", got)
	}
	// Paging by one, across the tie, with the cursor the handler builds
	// (microsecond time and id).
	var paged []string
	p := sqlc.ListDirectorySessionsParams{PageSize: 1}
	for i := 0; ; i++ {
		if i > 20 {
			t.Fatal("paging does not end")
		}
		rows, err := q.ListDirectorySessions(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			break
		}
		r := rows[0]
		paged = append(paged, r.Title)
		p.HasAfter, p.AfterID = true, r.ID
		p.AfterUpdatedAt = pgtype.Timestamptz{Time: time.UnixMicro(r.UpdatedAt.Time.UnixMicro()).UTC(), Valid: true}
	}
	if !reflect.DeepEqual(paged, all) {
		t.Errorf("paged = %v, want %v", paged, all)
	}
	rows, _ := q.ListDirectorySessions(ctx, sqlc.ListDirectorySessionsParams{PageSize: 1000})
	names := map[string]string{}
	for _, r := range rows {
		names[r.Title] = r.CreatedByName
		if r.ProjectName != "Notes" || r.OrganizationName != "Personal" || !strings.HasPrefix(r.OrganizationSlug, "dir-org-") || r.Status == "" {
			t.Errorf("row = %+v", r)
		}
	}
	if names["s0"] != "Alice A" || names["s5"] != "" {
		t.Errorf("creator names = %v, want s0 Alice A and s5 empty", names)
	}
}

// TestListDirectoryMembersAndParticipants: members are the people bound in
// one domain, one row per role, never a token, never another domain's; the
// participants are the owner, joined and invited, never one who left.
func TestListDirectoryMembersAndParticipants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q, pool, orgs, projs, u := seedDirectory(t)
	members := func(domain string, after *[2]string) []string {
		t.Helper()
		p := sqlc.ListDirectoryMembersParams{Domain: domain, PageSize: 1000}
		if after != nil {
			p.HasAfter, p.AfterSubject, p.AfterRole = true, after[0], after[1]
		}
		rows, err := q.ListDirectoryMembers(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Subject+"/"+r.Role+"/"+r.Name)
		}
		return out
	}
	got := members(OrganizationDomain(u(orgs[0])), nil)
	want := []string{"alice/" + OrganizationAdminRole + "/Alice A", "alice/" + OrganizationOwnerRole + "/Alice A", "bob/" + OrganizationAdminRole + "/"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("organization members = %v, want %v", got, want)
	}
	if got := members(projs[0], nil); !reflect.DeepEqual(got, []string{"carol/Contributor/", "dave/Contributor/"}) {
		t.Errorf("project members = %v", got)
	}
	if got := members(projs[0], &[2]string{"carol", "Contributor"}); !reflect.DeepEqual(got, []string{"dave/Contributor/"}) {
		t.Errorf("members after carol = %v", got)
	}

	// Participants: the owner row comes from the trigger.
	sid := u(dirUUID(3, 1))
	if _, err := q.CreateSession(ctx, sqlc.CreateSessionParams{ID: sid, ProjectID: u(projs[0]), CreatedBy: "alice", HarnessKind: "h", ProviderName: "p", Model: "m", Status: "idle"}); err != nil {
		t.Fatal(err)
	}
	for _, r := range [][]string{{"zed", "invited"}, {"yan", "joined"}, {"xia", "left"}, {"wes", "dismissed"}} {
		joined := "NULL"
		if r[1] == "joined" || r[1] == "left" {
			joined = "now()"
		}
		if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO session_participants (session_id, user_id, role, state, joined_at) VALUES ($1, $2, 'participant', $3, %s)`, joined), sid, r[0], r[1]); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := q.DirectorySessionExists(ctx, sid); err != nil || !ok {
		t.Errorf("a session that exists = %v, %v", ok, err)
	}
	rows, err := q.ListDirectoryParticipants(ctx, sqlc.ListDirectoryParticipantsParams{SessionID: sid, PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var got2 []string
	for _, r := range rows {
		got2 = append(got2, r.UserID+"/"+r.Role+"/"+r.State+"/"+r.Name)
	}
	if want := []string{"alice/owner/joined/Alice A", "yan/participant/joined/", "zed/participant/invited/"}; !reflect.DeepEqual(got2, want) {
		t.Errorf("participants = %v, want %v", got2, want)
	}
	rows, _ = q.ListDirectoryParticipants(ctx, sqlc.ListDirectoryParticipantsParams{SessionID: sid, AfterUser: "alice", PageSize: 1000})
	if len(rows) != 2 || rows[0].UserID != "yan" {
		t.Errorf("participants after alice = %+v", rows)
	}
}

// TestDirectoryExistsAndAudit: the existence checks, the install
// organization is not listed, and the audit table takes kind directory with
// action list and no other new pair.
func TestDirectoryExistsAndAudit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q, pool, orgs, projs, u := seedDirectory(t)
	// The reserved install organization exists (as it does where providers are
	// installed) and is not the directory's to show.
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by, is_install) VALUES ($1, 'install-hidden', 'Install', 'system', true)`, InstallOrganizationID); err != nil {
		t.Fatal(err)
	}
	var installRows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organizations WHERE is_install`).Scan(&installRows); err != nil || installRows != 1 {
		t.Fatalf("install organization rows = %d, %v: the control is broken", installRows, err)
	}
	for name, c := range map[string]struct {
		got  func() (bool, error)
		want bool
	}{
		"organization":    {func() (bool, error) { return q.DirectoryOrganizationExists(ctx, u(orgs[0])) }, true},
		"no organization": {func() (bool, error) { return q.DirectoryOrganizationExists(ctx, u(dirUUID(8, 1))) }, false},
		"the install row": {func() (bool, error) { return q.DirectoryOrganizationExists(ctx, u(InstallOrganizationID)) }, false},
		"project":         {func() (bool, error) { return q.DirectoryProjectExists(ctx, u(projs[0])) }, true},
		"no project":      {func() (bool, error) { return q.DirectoryProjectExists(ctx, u(dirUUID(8, 2))) }, false},
		"no session":      {func() (bool, error) { return q.DirectorySessionExists(ctx, u(dirUUID(8, 3))) }, false},
	} {
		if got, err := c.got(); err != nil || got != c.want {
			t.Errorf("%s exists = %v, %v, want %v", name, got, err, c.want)
		}
	}
	orgRows, err := q.ListDirectoryOrganizations(ctx, sqlc.ListDirectoryOrganizationsParams{PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range orgRows {
		if r.ID == u(InstallOrganizationID) {
			t.Error("the install organization is listed")
		}
	}
	id1 := dirUUID(7, 1)
	if err := q.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: u(id1), Actor: "root", Kind: "directory", Action: "list", Subject: "projects", Detail: "returned 3"}); err != nil {
		t.Errorf("a directory list audit row: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO instance_audit_events (id, actor, kind, action, subject) VALUES ($1, 'root', 'nonsense', 'list', 'x')`, dirUUID(7, 3)); err == nil || !strings.Contains(err.Error(), "instance_audit_events_kind_check") {
		t.Errorf("an audit row of kind nonsense: %v, want instance_audit_events_kind_check", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO instance_audit_events (id, actor, kind, action, subject) VALUES ($1, 'root', 'directory', 'peek', 'x')`, dirUUID(7, 4)); err == nil || !strings.Contains(err.Error(), "instance_audit_events_action_check") {
		t.Errorf("an audit row of action peek: %v, want instance_audit_events_action_check", err)
	}
}
