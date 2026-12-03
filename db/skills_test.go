package db

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/skills"
)

// Migration 000063 and the skills store (IMM-2876): a skill at exactly one of
// three tiers, names unique per tier, one bundle that a re-upload replaces,
// and the cascades. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).

const (
	skOrgA  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaab1"
	skOrgB  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaab2"
	skProjA = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbc1" // in org A
	skProjB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbc2" // in org B
)

type skillRig struct {
	t                 *testing.T
	pool              *pgxpool.Pool
	st                *skills.Store
	q                 *sqlc.Queries
	install, orgA     skills.Realm
	orgB, projA, proB skills.Realm
	exec              func(sql string, args ...any)
}

func newSkillRig(t *testing.T) *skillRig {
	t.Helper()
	pool := conversationPool(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'org-a', 'A', 'u1'), ($2, 'org-b', 'B', 'u1')`, skOrgA, skOrgB)
	exec(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'pa', 'P', 'u1', false, $2), ($3, 'pb', 'P', 'u1', false, $4)`, skProjA, skOrgA, skProjB, skOrgB)
	u := func(s string) pgtype.UUID { return testUUID(t, s) }
	return &skillRig{
		t: t, pool: pool, st: skills.NewStore(pool), q: sqlc.New(pool), exec: exec,
		install: skills.Realm{},
		orgA:    skills.Realm{OrganizationID: u(skOrgA)}, orgB: skills.Realm{OrganizationID: u(skOrgB)},
		projA: skills.Realm{ProjectID: u(skProjA)}, proB: skills.Realm{ProjectID: u(skProjB)},
	}
}

func skillZip(t *testing.T, name, extra string) *skills.Bundle {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range [][2]string{{"SKILL.md", "---\nname: " + name + "\ndescription: does " + name + "\n---\n" + extra}, {"ref/notes.txt", extra}} {
		w, err := zw.Create(f[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := skills.Parse(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newSkillID(t *testing.T, n int) pgtype.UUID {
	t.Helper()
	return testUUID(t, "dddddddd-dddd-4ddd-8ddd-dddddddddd"+string(rune('0'+n/10))+string(rune('0'+n%10)))
}

func TestSkillsStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newSkillRig(t)

	// One name at every tier: the narrowest-wins rule is resolved later, so
	// the tables must let all three coexist.
	inst, err := r.st.Create(ctx, r.install, newSkillID(t, 1), skillZip(t, "pdf", "v1"), "admin")
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	org, err := r.st.Create(ctx, r.orgA, newSkillID(t, 2), skillZip(t, "pdf", "v1"), "u1")
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	proj, err := r.st.Create(ctx, r.projA, newSkillID(t, 3), skillZip(t, "pdf", "v1"), "u1")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	if inst.ProjectID.Valid || inst.OrganizationID.Valid || !org.OrganizationID.Valid || org.ProjectID.Valid || !proj.ProjectID.Valid || proj.OrganizationID.Valid {
		t.Errorf("tier columns wrong: %+v %+v %+v", inst, org, proj)
	}

	// Names are unique per tier, at each tier.
	for name, realm := range map[string]skills.Realm{"install": r.install, "org": r.orgA, "project": r.projA} {
		if _, err := r.st.Create(ctx, realm, newSkillID(t, 10), skillZip(t, "pdf", "v2"), "u1"); !errors.Is(err, skills.ErrNameTaken) {
			t.Errorf("%s: a second 'pdf' = %v, want ErrNameTaken", name, err)
		}
	}
	// ...but another organization and another project may reuse the name.
	if _, err := r.st.Create(ctx, r.orgB, newSkillID(t, 11), skillZip(t, "pdf", "v1"), "u1"); err != nil {
		t.Errorf("org B: %v", err)
	}
	if _, err := r.st.Create(ctx, r.proB, newSkillID(t, 12), skillZip(t, "pdf", "v1"), "u1"); err != nil {
		t.Errorf("project B: %v", err)
	}

	// A realm sees only its own skills.
	for name, c := range map[string]struct {
		realm skills.Realm
		want  int
	}{"install": {r.install, 1}, "org A": {r.orgA, 1}, "project A": {r.projA, 1}} {
		got, err := r.st.List(ctx, c.realm)
		if err != nil || len(got) != c.want {
			t.Errorf("%s list = %d, %v; want %d", name, len(got), err, c.want)
		}
	}
	// ...and cannot read, replace, fetch the bundle of or delete another's.
	if _, err := r.st.Get(ctx, r.orgB, org.ID); !errors.Is(err, skills.ErrNotFound) {
		t.Errorf("Get across orgs = %v", err)
	}
	if _, err := r.st.Get(ctx, r.install, org.ID); !errors.Is(err, skills.ErrNotFound) {
		t.Errorf("Get org skill at install = %v", err)
	}
	if _, err := r.st.Replace(ctx, r.install, org.ID, skillZip(t, "pdf", "evil"), "x", false); !errors.Is(err, skills.ErrNotFound) {
		t.Errorf("Replace across tiers = %v", err)
	}
	if _, err := r.st.Bundle(ctx, r.projA, org.ID); !errors.Is(err, skills.ErrNotFound) {
		t.Errorf("Bundle across tiers = %v", err)
	}
	if err := r.st.Delete(ctx, r.install, org.ID); !errors.Is(err, skills.ErrNotFound) {
		t.Errorf("Delete across tiers = %v", err)
	}
	if _, err := r.st.Get(ctx, r.orgA, org.ID); err != nil {
		t.Errorf("the skill was touched: %v", err)
	}

	// A re-upload replaces the bundle: one row, one bundle, no history.
	v2 := skillZip(t, "pdf", "second upload")
	got, err := r.st.Replace(ctx, r.orgA, org.ID, v2, "u2", false)
	if err != nil {
		t.Fatal(err)
	}
	if got.UpdatedBy != "u2" || got.CreatedBy != "u1" || !bytes.Equal(got.Sha256, v2.SHA256[:]) {
		t.Errorf("replaced row = %+v", got)
	}
	stored, err := r.st.Bundle(ctx, r.orgA, org.ID)
	if err != nil || !bytes.Equal(stored, v2.Zip) {
		t.Errorf("stored bundle is not the replacement: %v", err)
	}
	var skillRows, bundleRows int
	if err := r.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM skills WHERE organization_id = $1), (SELECT count(*) FROM skill_bundles WHERE skill_id = $2)`, skOrgA, org.ID).Scan(&skillRows, &bundleRows); err != nil {
		t.Fatal(err)
	}
	if skillRows != 1 || bundleRows != 1 {
		t.Errorf("rows after a re-upload: %d skills, %d bundles; want 1, 1", skillRows, bundleRows)
	}

	// A re-upload under another name renames; onto a taken name it is refused
	// and leaves the old bundle alone.
	if _, err := r.st.Create(ctx, r.orgA, newSkillID(t, 4), skillZip(t, "docx", "d"), "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Replace(ctx, r.orgA, org.ID, skillZip(t, "docx", "clash"), "u2", true); !errors.Is(err, skills.ErrNameTaken) {
		t.Errorf("rename onto a taken name = %v", err)
	}
	// Without the explicit flag a different name is refused, taken or not,
	// and nothing changes.
	for _, name := range []string{"docx", "free-name"} {
		if _, err := r.st.Replace(ctx, r.orgA, org.ID, skillZip(t, name, "x"), "u2", false); !errors.Is(err, skills.ErrNameChanged) {
			t.Errorf("rename to %q without allowRename = %v, want ErrNameChanged", name, err)
		}
	}
	if cur, err := r.st.Get(ctx, r.orgA, org.ID); err != nil || cur.Name != "pdf" {
		t.Errorf("a refused rename changed the skill: %+v, %v", cur, err)
	}
	if again, _ := r.st.Bundle(ctx, r.orgA, org.ID); !bytes.Equal(again, v2.Zip) {
		t.Error("a refused replace changed the bundle")
	}
	if renamed, err := r.st.Replace(ctx, r.orgA, org.ID, skillZip(t, "pdf-ocr", "r"), "u2", true); err != nil || renamed.Name != "pdf-ocr" {
		t.Errorf("rename = %+v, %v", renamed, err)
	}
	if _, err := r.st.Replace(ctx, r.orgA, newSkillID(t, 99), v2, "u2", true); !errors.Is(err, skills.ErrNotFound) {
		t.Errorf("Replace of a missing skill = %v", err)
	}

	// Delete removes the bundle with it.
	if err := r.st.Delete(ctx, r.projA, proj.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM skill_bundles WHERE skill_id = $1`, proj.ID).Scan(&bundleRows); err != nil || bundleRows != 0 {
		t.Errorf("bundle rows after delete = %d, %v", bundleRows, err)
	}
	if err := r.st.Delete(ctx, r.projA, proj.ID); !errors.Is(err, skills.ErrNotFound) {
		t.Errorf("second delete = %v", err)
	}
}

func TestSkillsRealmWithBothSetIsRefused(t *testing.T) {
	t.Parallel()
	r := newSkillRig(t)
	both := skills.Realm{ProjectID: r.projA.ProjectID, OrganizationID: r.orgA.OrganizationID}
	if _, err := r.st.Create(context.Background(), both, newSkillID(t, 1), skillZip(t, "x", ""), "u"); err == nil {
		t.Error("a realm with a project and an organization was accepted")
	}
	if _, err := r.st.List(context.Background(), both); err == nil {
		t.Error("List took a realm with both set")
	}
}

// The table's own checks, reached around the store.
func TestSkillsTableChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newSkillRig(t)
	sha := make([]byte, 32)
	ins := func(project, org any, name, desc string, files int, size int64, shaB []byte, by string) error {
		_, err := r.pool.Exec(ctx, `INSERT INTO skills (id, project_id, organization_id, name, description, file_count, size_bytes, sha256, created_by, updated_by)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $7, $8, $8)`, project, org, name, desc, files, size, shaB, by)
		return err
	}
	if err := ins(nil, nil, "ok", "d", 1, 1, sha, "u"); err != nil {
		t.Fatalf("control insert: %v", err)
	}
	cases := []struct {
		name string
		err  error
	}{
		{"both tiers", ins(skProjA, skOrgA, "both", "d", 1, 1, sha, "u")},
		{"uppercase name", ins(nil, nil, "Bad", "d", 1, 1, sha, "u")},
		{"double hyphen", ins(nil, nil, "a--b", "d", 1, 1, sha, "u")},
		{"trailing hyphen", ins(nil, nil, "a-", "d", 1, 1, sha, "u")},
		{"name over 64", ins(nil, nil, strings.Repeat("a", 65), "d", 1, 1, sha, "u")},
		{"empty description", ins(nil, nil, "e", "", 1, 1, sha, "u")},
		{"description over 1024", ins(nil, nil, "f", strings.Repeat("d", 1025), 1, 1, sha, "u")},
		{"zero files", ins(nil, nil, "g", "d", 0, 1, sha, "u")},
		{"201 files", ins(nil, nil, "h", "d", 201, 1, sha, "u")},
		{"size over the cap", ins(nil, nil, "i", "d", 1, 8388609, sha, "u")},
		{"short digest", ins(nil, nil, "j", "d", 1, 1, sha[:31], "u")},
		{"empty actor", ins(nil, nil, "k", "d", 1, 1, sha, "")},
	}
	for _, c := range cases {
		if sqlState(c.err) != "23514" {
			t.Errorf("%s: %v, want a check violation (23514)", c.name, c.err)
		}
	}
	if _, err := r.pool.Exec(ctx, `INSERT INTO skills (id, name, description, file_count, size_bytes, sha256, created_by, updated_by) VALUES (gen_random_uuid(), 'l', 'd', 1, 1, $1, 'u', '')`, sha); sqlState(err) != "23514" {
		t.Errorf("empty updated_by: %v, want a check violation (23514)", err)
	}
	// The boundaries themselves are accepted.
	if err := ins(nil, nil, strings.Repeat("a", 64), strings.Repeat("d", 1024), 200, 8388608, sha, "u"); err != nil {
		t.Errorf("the caps themselves: %v", err)
	}
}

func TestSkillsCascade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newSkillRig(t)
	const orgC = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaab3"
	r.exec(`INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'org-c', 'C', 'u1')`, orgC)
	byProject, err := r.st.Create(ctx, r.projA, newSkillID(t, 1), skillZip(t, "a", ""), "u")
	if err != nil {
		t.Fatal(err)
	}
	byOrg, err := r.st.Create(ctx, skills.Realm{OrganizationID: testUUID(t, orgC)}, newSkillID(t, 2), skillZip(t, "a", ""), "u")
	if err != nil {
		t.Fatal(err)
	}
	rows := func(id pgtype.UUID) int {
		var n int
		if err := r.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM skills WHERE id = $1) + (SELECT count(*) FROM skill_bundles WHERE skill_id = $1)`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if rows(byProject.ID) != 2 || rows(byOrg.ID) != 2 {
		t.Fatal("control: each skill should have a row and a bundle")
	}
	r.exec(`DELETE FROM projects WHERE id = $1`, skProjA)
	if n := rows(byProject.ID); n != 0 {
		t.Errorf("deleting the project left %d rows of its skill", n)
	}
	r.exec(`DELETE FROM organizations WHERE id = $1`, orgC)
	if n := rows(byOrg.ID); n != 0 {
		t.Errorf("deleting the organization left %d rows of its skill", n)
	}
}
