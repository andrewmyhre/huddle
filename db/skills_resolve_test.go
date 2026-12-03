package db

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/skills"
)

// Migration 000064 and the resolver (IMM-2878): a project's effective skills
// across the three tiers, the narrowest winning a name, and a switch-off of an
// inherited skill. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).

func effNames(t *testing.T, eff []skills.Effective) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, e := range eff {
		m[e.Name] = e.Tier
	}
	return m
}

func TestSkillsResolveNarrowestWins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newSkillRig(t)
	rs := skills.NewResolver(r.pool)
	pa := testUUID(t, skProjA)

	// pdf at all three tiers, docx at org and install, csv at install only,
	// xls only in org B and project B (never visible to project A).
	mk := func(realm skills.Realm, n int, name string) {
		t.Helper()
		if _, err := r.st.Create(ctx, realm, newSkillID(t, n), skillZip(t, name, "x"), "u1"); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	mk(r.install, 1, "pdf")
	mk(r.orgA, 2, "pdf")
	mk(r.projA, 3, "pdf")
	mk(r.install, 4, "docx")
	mk(r.orgA, 5, "docx")
	mk(r.install, 6, "csv")
	mk(r.orgB, 7, "xls")
	mk(r.proB, 8, "xls")

	eff, err := rs.Effective(ctx, pa)
	if err != nil {
		t.Fatal(err)
	}
	got := effNames(t, eff)
	want := map[string]string{"pdf": "project", "docx": "organization", "csv": "install"}
	if len(got) != len(want) {
		t.Fatalf("effective = %v, want %v", got, want)
	}
	for n, tier := range want {
		if got[n] != tier {
			t.Errorf("%s resolved at %q, want %q (all: %v)", n, got[n], tier, got)
		}
	}
	// The winner is the project's own row, not just any row of the name.
	for _, e := range eff {
		if e.Name == "pdf" && e.ID != newSkillID(t, 3) {
			t.Errorf("pdf is %v, want the project's own", e.ID)
		}
	}
	// Project B sees its own xls and org B's shadowed, plus install's.
	eb, err := rs.Effective(ctx, testUUID(t, skProjB))
	if err != nil {
		t.Fatal(err)
	}
	if g := effNames(t, eb); g["xls"] != "project" || g["pdf"] != "organization" && g["pdf"] != "install" {
		t.Errorf("project B effective = %v", g)
	}
	// An unknown project has none.
	none, err := rs.Effective(ctx, testUUID(t, "cccccccc-cccc-4ccc-8ccc-cccccccccc99"))
	if err != nil || len(none) != 0 {
		t.Errorf("unknown project: %v, %v", none, err)
	}
}

func TestSkillsSwitchOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newSkillRig(t)
	rs := skills.NewResolver(r.pool)
	pa, pb := testUUID(t, skProjA), testUUID(t, skProjB)
	mk := func(realm skills.Realm, n int, name string) {
		t.Helper()
		if _, err := r.st.Create(ctx, realm, newSkillID(t, n), skillZip(t, name, "x"), "u1"); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	mk(r.install, 1, "pdf")
	mk(r.orgA, 2, "pdf")
	mk(r.install, 3, "csv")
	mk(r.projA, 4, "own")
	mk(r.orgB, 5, "other")
	launch := func(p pgtype.UUID) map[string]bool {
		t.Helper()
		l, err := rs.Launch(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, x := range l {
			m[x.Name] = true
		}
		return m
	}

	// Switch off the install csv: gone from the launch, listed as switched off.
	if err := rs.SwitchOff(ctx, pa, newSkillID(t, 3), "u1"); err != nil {
		t.Fatalf("switch off csv: %v", err)
	}
	if err := rs.SwitchOff(ctx, pa, newSkillID(t, 3), "u1"); err != nil {
		t.Fatalf("switch off again (idempotent): %v", err)
	}
	if l := launch(pa); l["csv"] || !l["pdf"] || !l["own"] {
		t.Errorf("launch = %v", l)
	}
	eff, _ := rs.Effective(ctx, pa)
	for _, e := range eff {
		if (e.Name == "csv") != e.SwitchedOff {
			t.Errorf("%s switched_off = %v", e.Name, e.SwitchedOff)
		}
	}
	// Another project of another organization is unaffected.
	if !launch(pb)["csv"] {
		t.Error("project B lost csv")
	}

	// A switched-off org pdf does NOT uncover the install pdf.
	if err := rs.SwitchOff(ctx, pa, newSkillID(t, 2), "u1"); err != nil {
		t.Fatalf("switch off org pdf: %v", err)
	}
	if l := launch(pa); l["pdf"] {
		t.Errorf("install pdf was uncovered: %v", l)
	}
	// The shadowed install pdf is not a skill the project can switch off.
	if err := rs.SwitchOff(ctx, pa, newSkillID(t, 1), "u1"); !errors.Is(err, skills.ErrNotInherited) {
		t.Errorf("switch off a shadowed skill = %v, want ErrNotInherited", err)
	}
	// Switching back on restores it.
	if err := rs.SwitchOn(ctx, pa, newSkillID(t, 2), "u1"); err != nil {
		t.Fatal(err)
	}
	if err := rs.SwitchOn(ctx, pa, newSkillID(t, 2), "u1"); err != nil {
		t.Fatalf("switch on again (idempotent): %v", err)
	}
	if !launch(pa)["pdf"] {
		t.Error("pdf not back")
	}

	// A project's own skill, another organization's skill and an unknown id
	// cannot be switched off.
	for name, id := range map[string]pgtype.UUID{"own": newSkillID(t, 4), "other org": newSkillID(t, 5), "unknown": newSkillID(t, 77)} {
		if err := rs.SwitchOff(ctx, pa, id, "u1"); !errors.Is(err, skills.ErrNotInherited) {
			t.Errorf("%s: switch off = %v, want ErrNotInherited", name, err)
		}
		if err := rs.SwitchOn(ctx, pa, id, "u1"); !errors.Is(err, skills.ErrNotInherited) {
			t.Errorf("%s: switch on = %v, want ErrNotInherited", name, err)
		}
	}

	// A waiting switch-off: org pdf switched off, then the project adds its
	// own pdf (which wins and is launched), then deletes it: the org pdf is
	// still off.
	if err := rs.SwitchOff(ctx, pa, newSkillID(t, 2), "u1"); err != nil {
		t.Fatal(err)
	}
	mk(r.projA, 6, "pdf")
	if l := launch(pa); !l["pdf"] {
		t.Error("the project's own pdf is not launched")
	}
	if err := r.st.Delete(ctx, r.projA, newSkillID(t, 6)); err != nil {
		t.Fatal(err)
	}
	if l := launch(pa); l["pdf"] {
		t.Error("the org pdf came back after the shadow went")
	}

	// Switching off and on is audited once per change, in the project's trail,
	// by the skill's name; a repeat that changed nothing is not.
	var acts []string
	rows, err := r.pool.Query(ctx, `SELECT action || ':' || subject || ':' || actor FROM project_audit_events WHERE project_id = $1 AND kind = 'skill' ORDER BY at`, skProjA)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		acts = append(acts, a)
	}
	rows.Close()
	want := "disable:csv:u1,disable:pdf:u1,enable:pdf:u1,disable:pdf:u1"
	if strings.Join(acts, ",") != want {
		t.Errorf("audit trail = %v, want %s", acts, want)
	}

	// The table's own backstop: a row for the project's own skill, or for
	// another organization's, is refused whatever the route does.
	for name, id := range map[string]string{"own": "dddddddd-dddd-4ddd-8ddd-dddddddddd04", "other org": "dddddddd-dddd-4ddd-8ddd-dddddddddd05"} {
		if _, err := r.pool.Exec(ctx, `INSERT INTO skill_overrides (project_id, skill_id, created_by) VALUES ($1, $2, 'u1')`, skProjA, id); err == nil {
			t.Errorf("%s: the trigger stored an override", name)
		}
	}
	// Deleting a skill or the project removes its overrides.
	if err := r.st.Delete(ctx, r.orgA, newSkillID(t, 2)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM skill_overrides WHERE skill_id = $1`, newSkillID(t, 2)).Scan(&n); err != nil || n != 0 {
		t.Errorf("overrides of a deleted skill: %d, %v", n, err)
	}
}

func TestSkillsBundleFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newSkillRig(t)
	rs := skills.NewResolver(r.pool)
	pa := testUUID(t, skProjA)
	mk := func(realm skills.Realm, n int, name string) *skills.Bundle {
		t.Helper()
		b := skillZip(t, name, "x")
		if _, err := r.st.Create(ctx, realm, newSkillID(t, n), b, "u1"); err != nil {
			t.Fatal(err)
		}
		return b
	}
	inst := mk(r.install, 1, "pdf")
	org := mk(r.orgA, 2, "docx")
	mk(r.orgB, 3, "other")
	mk(r.projA, 4, "own")
	mk(r.install, 5, "docx") // hidden by the organization's
	// The install's and the organization's skills are readable by the project.
	if name, f, err := rs.BundleFor(ctx, pa, newSkillID(t, 1)); err != nil || name != "pdf" || string(f.Bundle) != string(inst.Zip) {
		t.Errorf("install skill: %q, %v", name, err)
	}
	if _, f, err := rs.BundleFor(ctx, pa, newSkillID(t, 2)); err != nil || string(f.Bundle) != string(org.Zip) {
		t.Errorf("org skill: %v", err)
	}
	if _, _, err := rs.BundleFor(ctx, pa, newSkillID(t, 4)); err != nil {
		t.Errorf("own skill: %v", err)
	}
	// Another organization's, a hidden one and an unknown one are not.
	for name, id := range map[string]int{"other org": 3, "hidden": 5, "unknown": 77} {
		if _, _, err := rs.BundleFor(ctx, pa, newSkillID(t, id)); !errors.Is(err, skills.ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", name, err)
		}
	}
	// A switched-off one is not; switching it on again restores it.
	if err := rs.SwitchOff(ctx, pa, newSkillID(t, 1), "u1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rs.BundleFor(ctx, pa, newSkillID(t, 1)); !errors.Is(err, skills.ErrNotFound) {
		t.Errorf("switched off: %v", err)
	}
	if err := rs.SwitchOn(ctx, pa, newSkillID(t, 1), "u1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rs.BundleFor(ctx, pa, newSkillID(t, 1)); err != nil {
		t.Errorf("switched on again: %v", err)
	}
}

func TestSkillsFetchByID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newSkillRig(t)
	rs := skills.NewResolver(r.pool)
	b := skillZip(t, "pdf", "x")
	if _, err := r.st.Create(ctx, r.install, newSkillID(t, 1), b, "u1"); err != nil {
		t.Fatal(err)
	}
	f, err := rs.Fetch(ctx, newSkillID(t, 1))
	if err != nil || string(f.Bundle) != string(b.Zip) || string(f.SHA256) != string(b.SHA256[:]) {
		t.Fatalf("fetch = %v, %v", f, err)
	}
	// A re-upload replaces the bundle: the fetch serves the new one with the
	// new digest, and the effective list shows the same digest a launch lists.
	b2 := skillZip(t, "pdf", "changed")
	if _, err := r.st.Replace(ctx, r.install, newSkillID(t, 1), b2, "u1", false); err != nil {
		t.Fatal(err)
	}
	f2, err := rs.Fetch(ctx, newSkillID(t, 1))
	if err != nil || string(f2.Bundle) != string(b2.Zip) || string(f2.SHA256) != string(b2.SHA256[:]) || string(f2.SHA256) == string(b.SHA256[:]) {
		t.Fatalf("fetch after a re-upload = %v", err)
	}
	if l, err := rs.Launch(ctx, testUUID(t, skProjA)); err != nil || len(l) != 1 || l[0].SHA256 != hex.EncodeToString(b2.SHA256[:]) {
		t.Errorf("launch after a re-upload = %+v, %v", l, err)
	}
	if _, err := rs.Fetch(ctx, newSkillID(t, 2)); !errors.Is(err, skills.ErrNotFound) {
		t.Errorf("fetch of a missing skill = %v, want ErrNotFound", err)
	}
}
