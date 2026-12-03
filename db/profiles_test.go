package db

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// Migration 000070 and its queries (IMM-2890): a profile at exactly one of
// three tiers, names unique per tier, the nearest tier winning a name, the
// per-project switch-off and the cascades. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).

const (
	prOrgA  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaac1"
	prOrgB  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaac2"
	prProjA = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbd1" // in org A
	prProjB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbd2" // in org B
	prProv  = "cccccccc-cccc-4ccc-8ccc-ccccccccccc1"
)

type profileRig struct {
	t            *testing.T
	pool         *pgxpool.Pool
	q            *sqlc.Queries
	orgA, orgB   pgtype.UUID
	projA, projB pgtype.UUID
	exec         func(sql string, args ...any)
	nextID       int
}

func newProfileRig(t *testing.T) *profileRig {
	t.Helper()
	pool := conversationPool(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// Migration 000073 seeds an install coder and reviewer; these tests build
	// their own install tier, so start it empty.
	exec(`DELETE FROM profiles WHERE created_by = 'system'`)
	exec(`INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'org-a', 'A', 'u1'), ($2, 'org-b', 'B', 'u1')`, prOrgA, prOrgB)
	exec(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'pa', 'P', 'u1', false, $2), ($3, 'pb', 'P', 'u1', false, $4)`, prProjA, prOrgA, prProjB, prOrgB)
	exec(`INSERT INTO providers (id, name, kind, base_url, organization_id) VALUES ($1, 'P', 'anthropic_api_key', 'https://api.anthropic.com', '00000000-0000-4000-8000-000000000001')`, prProv)
	return &profileRig{
		t: t, pool: pool, q: sqlc.New(pool), exec: exec,
		orgA: testUUID(t, prOrgA), orgB: testUUID(t, prOrgB),
		projA: testUUID(t, prProjA), projB: testUUID(t, prProjB),
	}
}

// add inserts a profile at a tier (project, org, or neither for the install).
func (r *profileRig) add(project, org pgtype.UUID, name string) (sqlc.Profile, error) {
	r.t.Helper()
	r.nextID++
	id := testUUID(r.t, "eeeeeeee-eeee-4eee-8eee-eeeeeeeeee"+string(rune('0'+r.nextID/10))+string(rune('0'+r.nextID%10)))
	return r.q.InsertProfile(context.Background(), sqlc.InsertProfileParams{
		ID: id, ProjectID: project, OrganizationID: org, Name: name, Description: "d",
		SystemPrompt: "p", CreatedBy: "u1",
	})
}

func (r *profileRig) mustAdd(project, org pgtype.UUID, name string) sqlc.Profile {
	r.t.Helper()
	p, err := r.add(project, org, name)
	if err != nil {
		r.t.Fatalf("add %s: %v", name, err)
	}
	return p
}

func TestProfilesCRUDPerTier(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newProfileRig(t)
	none := pgtype.UUID{}
	prov := testUUID(t, prProv)

	inst := r.mustAdd(none, none, "coder")
	org := r.mustAdd(none, r.orgA, "coder")
	proj := r.mustAdd(r.projA, none, "coder")

	// The same name at three tiers is fine; a second at one tier is a unique
	// violation, and so is the same name in another realm's own tier only once.
	for name, e := range map[string]error{
		"install": func() error { _, err := r.add(none, none, "coder"); return err }(),
		"org":     func() error { _, err := r.add(none, r.orgA, "coder"); return err }(),
		"project": func() error { _, err := r.add(r.projA, none, "coder"); return err }(),
	} {
		if sqlState(e) != "23505" {
			t.Errorf("duplicate at %s tier: %v, want a unique violation (23505)", name, e)
		}
	}
	r.mustAdd(none, r.orgB, "coder") // another org may reuse the name

	// List per tier returns only that realm's rows.
	for _, c := range []struct {
		name         string
		project, org pgtype.UUID
		want         pgtype.UUID
	}{{"install", none, none, inst.ID}, {"org", none, r.orgA, org.ID}, {"project", r.projA, none, proj.ID}} {
		got, err := r.q.ListProfilesInRealm(ctx, sqlc.ListProfilesInRealmParams{ProjectID: c.project, OrganizationID: c.org})
		if err != nil || len(got) != 1 || got[0].ID != c.want {
			t.Errorf("list %s = %v, %v; want only %v", c.name, got, err, c.want)
		}
	}

	// Get is realm-scoped: the project's profile is not found as the org's.
	if _, err := r.q.GetProfileInRealm(ctx, sqlc.GetProfileInRealmParams{ID: proj.ID, OrganizationID: r.orgA}); err == nil {
		t.Error("a project profile was found in an organization realm")
	}
	got, err := r.q.GetProfileInRealm(ctx, sqlc.GetProfileInRealmParams{ID: proj.ID, ProjectID: r.projA})
	if err != nil || got.Name != "coder" {
		t.Fatalf("get own realm: %v, %v", got, err)
	}

	// Update replaces every editable field and stamps the editor.
	model := pgtype.Text{String: "qwen38-27b-general", Valid: true}
	up, err := r.q.UpdateProfileInRealm(ctx, sqlc.UpdateProfileInRealmParams{
		ID: proj.ID, ProjectID: r.projA, Name: "builder", Description: "new", ProviderID: prov, Model: model,
		AllowedTools: []string{"Read", "Edit"}, SystemPrompt: "be brief", UpdatedBy: "u2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if up.Name != "builder" || up.Description != "new" || up.ProviderID != prov || !up.Model.Valid || up.Model != model ||
		len(up.AllowedTools) != 2 || up.SystemPrompt != "be brief" || up.UpdatedBy != "u2" || up.CreatedBy != "u1" {
		t.Errorf("updated row = %+v", up)
	}
	if !up.UpdatedAt.Time.After(up.CreatedAt.Time) && !up.UpdatedAt.Time.Equal(up.CreatedAt.Time) {
		t.Errorf("updated_at %v before created_at %v", up.UpdatedAt.Time, up.CreatedAt.Time)
	}
	// Updating from another realm finds nothing and changes nothing.
	if _, err := r.q.UpdateProfileInRealm(ctx, sqlc.UpdateProfileInRealmParams{ID: org.ID, ProjectID: r.projA, Name: "x", UpdatedBy: "u"}); err == nil {
		t.Error("update reached a profile of another realm")
	}
	// A nil tool list stores NULL (the launch default), distinct from empty.
	up, err = r.q.UpdateProfileInRealm(ctx, sqlc.UpdateProfileInRealmParams{ID: proj.ID, ProjectID: r.projA, Name: "builder", UpdatedBy: "u2"})
	if err != nil || up.AllowedTools != nil || up.Model.Valid {
		t.Errorf("clearing: %+v, %v", up, err)
	}
	up, err = r.q.UpdateProfileInRealm(ctx, sqlc.UpdateProfileInRealmParams{ID: proj.ID, ProjectID: r.projA, Name: "builder", AllowedTools: []string{}, UpdatedBy: "u2"})
	if err != nil || up.AllowedTools == nil || len(up.AllowedTools) != 0 {
		t.Errorf("empty tool list should stay empty, not NULL: %+v, %v", up, err)
	}
	// A rename onto a sibling's name is a unique violation.
	r.mustAdd(r.projA, none, "reviewer")
	if _, err := r.q.UpdateProfileInRealm(ctx, sqlc.UpdateProfileInRealmParams{ID: proj.ID, ProjectID: r.projA, Name: "reviewer", UpdatedBy: "u"}); sqlState(err) != "23505" {
		t.Errorf("rename clash: %v, want 23505", err)
	}

	// Delete is realm-scoped too.
	if _, err := r.q.DeleteProfileInRealm(ctx, sqlc.DeleteProfileInRealmParams{ID: proj.ID, OrganizationID: r.orgA}); err == nil {
		t.Error("delete reached a profile of another realm")
	}
	if id, err := r.q.DeleteProfileInRealm(ctx, sqlc.DeleteProfileInRealmParams{ID: proj.ID, ProjectID: r.projA}); err != nil || id != proj.ID {
		t.Errorf("delete own realm: %v, %v", id, err)
	}
	if _, err := r.q.GetProfileInRealm(ctx, sqlc.GetProfileInRealmParams{ID: proj.ID, ProjectID: r.projA}); err == nil {
		t.Error("deleted profile still found")
	}
}

func TestProfilesEffectiveNearestTierWins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newProfileRig(t)
	none := pgtype.UUID{}
	instCoder := r.mustAdd(none, none, "coder")
	orgCoder := r.mustAdd(none, r.orgA, "coder")
	projCoder := r.mustAdd(r.projA, none, "coder")
	r.mustAdd(none, none, "reviewer")
	orgDocs := r.mustAdd(none, r.orgA, "docs")
	r.mustAdd(none, r.orgB, "other")   // never visible to project A
	r.mustAdd(r.projB, none, "mine-b") // never visible to project A

	eff, err := r.q.ListEffectiveProfiles(ctx, r.projA)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]sqlc.ListEffectiveProfilesRow{}
	for _, e := range eff {
		got[e.Name] = e
	}
	if len(got) != 3 || len(eff) != 3 {
		t.Fatalf("effective = %d rows %v, want coder, docs, reviewer", len(eff), got)
	}
	if got["coder"].ID != projCoder.ID || got["coder"].Tier != "project" {
		t.Errorf("coder = %v at %s, want the project's", got["coder"].ID, got["coder"].Tier)
	}
	if got["docs"].Tier != "organization" || got["reviewer"].Tier != "install" {
		t.Errorf("tiers: docs %s, reviewer %s", got["docs"].Tier, got["reviewer"].Tier)
	}

	// Without the project's coder, the organization's wins over the install's.
	r.exec(`DELETE FROM profiles WHERE id = $1`, projCoder.ID)
	eff, _ = r.q.ListEffectiveProfiles(ctx, r.projA)
	for _, e := range eff {
		if e.Name == "coder" && (e.ID != orgCoder.ID || e.Tier != "organization") {
			t.Errorf("coder = %v at %s, want the organization's", e.ID, e.Tier)
		}
	}

	// A switch-off flags the winner and does NOT uncover the install's coder.
	if n, err := r.q.PutProfileOverride(ctx, sqlc.PutProfileOverrideParams{ProjectID: r.projA, ProfileID: orgCoder.ID, CreatedBy: "u1"}); err != nil || n != 1 {
		t.Fatalf("put override: %d, %v", n, err)
	}
	if n, err := r.q.PutProfileOverride(ctx, sqlc.PutProfileOverrideParams{ProjectID: r.projA, ProfileID: orgCoder.ID, CreatedBy: "u1"}); err != nil || n != 0 {
		t.Errorf("repeat put is not idempotent: %d, %v", n, err)
	}
	eff, _ = r.q.ListEffectiveProfiles(ctx, r.projA)
	for _, e := range eff {
		switch e.Name {
		case "coder":
			if e.ID != orgCoder.ID || !e.SwitchedOff {
				t.Errorf("coder = %v switched_off=%v, want the organization's, switched off", e.ID, e.SwitchedOff)
			}
		default:
			if e.SwitchedOff {
				t.Errorf("%s switched off without an override", e.Name)
			}
		}
	}
	_ = instCoder
	// The override is per project: project A's switch-off is invisible to a
	// second project of the same organization.
	r.exec(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ('bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbd3', 'pa2', 'P', 'u1', false, $1)`, prOrgA)
	eff, _ = r.q.ListEffectiveProfiles(ctx, testUUID(t, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbd3"))
	for _, e := range eff {
		if e.SwitchedOff {
			t.Errorf("%s is switched off in another project", e.Name)
		}
	}

	// Switching back on removes the flag; a second delete reports 0 rows.
	if n, err := r.q.DeleteProfileOverride(ctx, sqlc.DeleteProfileOverrideParams{ProjectID: r.projA, ProfileID: orgCoder.ID}); err != nil || n != 1 {
		t.Errorf("delete override: %d, %v", n, err)
	}
	if n, _ := r.q.DeleteProfileOverride(ctx, sqlc.DeleteProfileOverrideParams{ProjectID: r.projA, ProfileID: orgCoder.ID}); n != 0 {
		t.Errorf("second delete removed %d rows", n)
	}
	eff, _ = r.q.ListEffectiveProfiles(ctx, r.projA)
	for _, e := range eff {
		if e.SwitchedOff {
			t.Errorf("%s still switched off", e.Name)
		}
	}
	_ = orgDocs

	// An unknown project has none.
	eff, err = r.q.ListEffectiveProfiles(ctx, testUUID(t, "ffffffff-ffff-4fff-8fff-ffffffffffff"))
	if err != nil || len(eff) != 0 {
		t.Errorf("unknown project: %d rows, %v", len(eff), err)
	}
}

func TestProfileOverrideTrigger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newProfileRig(t)
	none := pgtype.UUID{}
	inst := r.mustAdd(none, none, "a")
	own := r.mustAdd(r.projA, none, "b")
	otherOrg := r.mustAdd(none, r.orgB, "c")
	orgA := r.mustAdd(none, r.orgA, "d")
	put := func(p pgtype.UUID, id pgtype.UUID) error {
		_, err := r.q.PutProfileOverride(ctx, sqlc.PutProfileOverrideParams{ProjectID: p, ProfileID: id, CreatedBy: "u1"})
		return err
	}
	// Control: inherited profiles can be switched off.
	if err := put(r.projA, inst.ID); err != nil {
		t.Fatalf("install profile: %v", err)
	}
	if err := put(r.projA, orgA.ID); err != nil {
		t.Fatalf("own org profile: %v", err)
	}
	for name, e := range map[string]error{
		"own project profile":    put(r.projA, own.ID),
		"another org's":          put(r.projA, otherOrg.ID),
		"another project's":      put(r.projB, own.ID),
		"org A's from project B": put(r.projB, orgA.ID),
	} {
		if sqlState(e) != "23514" {
			t.Errorf("%s: %v, want a check violation (23514)", name, e)
		}
	}
	if _, err := r.pool.Exec(ctx, `INSERT INTO profile_overrides (project_id, profile_id, created_by) VALUES ($1, $2, '')`, prProjA, inst.ID); sqlState(err) != "23514" {
		t.Errorf("empty actor: %v, want 23514", err)
	}
}

func TestProfilesTableChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newProfileRig(t)
	ins := func(project, org any, name, desc string, prov any, model any, tools []string, prompt, by string) error {
		_, err := r.pool.Exec(ctx, `INSERT INTO profiles (id, project_id, organization_id, name, description, provider_id, model, allowed_tools, system_prompt, created_by, updated_by)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $7, $8, $9, $9)`, project, org, name, desc, prov, model, tools, prompt, by)
		return err
	}
	if err := ins(nil, nil, "ok", "d", prProv, "m", []string{"Read"}, "p", "u"); err != nil {
		t.Fatalf("control insert: %v", err)
	}
	if err := ins(nil, nil, "bare", "", nil, nil, nil, "", "u"); err != nil {
		t.Fatalf("a profile with no provider, model or tools: %v", err)
	}
	cases := []struct {
		name string
		err  error
	}{
		{"both tiers", ins(prProjA, prOrgA, "both", "d", nil, nil, nil, "", "u")},
		{"uppercase name", ins(nil, nil, "Bad", "d", nil, nil, nil, "", "u")},
		{"double hyphen", ins(nil, nil, "a--b", "d", nil, nil, nil, "", "u")},
		{"name over 64", ins(nil, nil, strings.Repeat("a", 65), "d", nil, nil, nil, "", "u")},
		{"empty name", ins(nil, nil, "", "d", nil, nil, nil, "", "u")},
		{"description over 1024", ins(nil, nil, "f", strings.Repeat("d", 1025), nil, nil, nil, "", "u")},
		{"empty model", ins(nil, nil, "g", "d", nil, "", nil, "", "u")},
		{"model over 200", ins(nil, nil, "h", "d", nil, strings.Repeat("m", 201), nil, "", "u")},
		{"provider without model", ins(nil, nil, "i", "d", prProv, nil, nil, "", "u")},
		{"65 tools", ins(nil, nil, "j", "d", nil, nil, make([]string, 65), "", "u")},
		{"empty tool name", ins(nil, nil, "k", "d", nil, nil, []string{"Read", ""}, "", "u")},
		{"prompt over 32768", ins(nil, nil, "l", "d", nil, nil, nil, strings.Repeat("p", 32769), "u")},
		{"empty actor", ins(nil, nil, "m", "d", nil, nil, nil, "", "")},
	}
	for _, c := range cases {
		if sqlState(c.err) != "23514" {
			t.Errorf("%s: %v, want a check violation (23514)", c.name, c.err)
		}
	}
	// The boundaries themselves are accepted.
	tools := make([]string, 64)
	for i := range tools {
		tools[i] = "T"
	}
	if err := ins(nil, nil, strings.Repeat("a", 64), strings.Repeat("d", 1024), prProv, strings.Repeat("m", 200), tools, strings.Repeat("p", 32768), "u"); err != nil {
		t.Errorf("the caps themselves: %v", err)
	}
	// A NULL tool name is refused too (an array with a NULL element).
	if _, err := r.pool.Exec(ctx, `INSERT INTO profiles (id, name, allowed_tools, created_by, updated_by) VALUES (gen_random_uuid(), 'n', ARRAY['Read', NULL], 'u', 'u')`); sqlState(err) != "23514" {
		t.Errorf("NULL tool name: %v, want 23514", err)
	}
}

func TestProfilesCascade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newProfileRig(t)
	none := pgtype.UUID{}
	const orgC = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaac3"
	r.exec(`INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'org-c', 'C', 'u1')`, orgC)
	byProject := r.mustAdd(r.projA, none, "a")
	byOrg := r.mustAdd(none, testUUID(t, orgC), "a")
	inst := r.mustAdd(none, none, "i")
	if _, err := r.q.PutProfileOverride(ctx, sqlc.PutProfileOverrideParams{ProjectID: r.projA, ProfileID: inst.ID, CreatedBy: "u"}); err != nil {
		t.Fatal(err)
	}
	count := func(q string, id pgtype.UUID) int {
		var n int
		if err := r.pool.QueryRow(ctx, q, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	byID := `SELECT count(*) FROM profiles WHERE id = $1`
	if count(byID, byProject.ID) != 1 || count(byID, byOrg.ID) != 1 {
		t.Fatal("control: both profiles should exist")
	}
	r.exec(`DELETE FROM projects WHERE id = $1`, prProjA)
	if n := count(byID, byProject.ID); n != 0 {
		t.Errorf("deleting the project left its profile (%d)", n)
	}
	if n := count(`SELECT count(*) FROM profile_overrides WHERE profile_id = $1`, inst.ID); n != 0 {
		t.Errorf("deleting the project left its override (%d)", n)
	}
	r.exec(`DELETE FROM organizations WHERE id = $1`, orgC)
	if n := count(byID, byOrg.ID); n != 0 {
		t.Errorf("deleting the organization left its profile (%d)", n)
	}
	// Deleting a profile takes the overrides on it.
	r.exec(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'pa3', 'P', 'u1', false, $2)`, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbd4", prOrgA)
	if _, err := r.q.PutProfileOverride(ctx, sqlc.PutProfileOverrideParams{ProjectID: testUUID(t, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbd4"), ProfileID: inst.ID, CreatedBy: "u"}); err != nil {
		t.Fatal(err)
	}
	r.exec(`DELETE FROM profiles WHERE id = $1`, inst.ID)
	if n := count(`SELECT count(*) FROM profile_overrides WHERE profile_id = $1`, inst.ID); n != 0 {
		t.Errorf("deleting the profile left %d overrides", n)
	}
}

// Deleting a provider keeps the profile and nulls only its provider, as
// install_settings does, so the model stays and the pairing check holds.
func TestProfilesProviderDeleteNullsProvider(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newProfileRig(t)
	model := pgtype.Text{String: "m", Valid: true}
	p, err := r.q.InsertProfile(ctx, sqlc.InsertProfileParams{
		ID: testUUID(t, "eeeeeeee-eeee-4eee-8eee-eeeeeeeeee99"), Name: "x", Description: "", ProviderID: testUUID(t, prProv),
		Model: model, SystemPrompt: "", CreatedBy: "u",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !p.ProviderID.Valid {
		t.Fatal("control: provider not stored")
	}
	r.exec(`DELETE FROM providers WHERE id = $1`, prProv)
	got, err := r.q.GetProfileInRealm(ctx, sqlc.GetProfileInRealmParams{ID: p.ID})
	if err != nil {
		t.Fatalf("profile gone with its provider: %v", err)
	}
	if got.ProviderID.Valid || !got.Model.Valid || got.Model.String != "m" {
		t.Errorf("after provider delete: provider %v model %v, want NULL and m", got.ProviderID, got.Model)
	}
}

// Migration 000073 (IMM-2893): a fresh install ships install-tier `coder` and
// `reviewer`, any project resolves them, and the down migration removes only
// those two rows.
func TestBuiltinProfilesSeeded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newProfileRig(t) // empties the seeds; rebuild them from the migration's up section
	r.exec(`DELETE FROM profiles`)
	up := migrationSection(t, "000073_builtin_profiles.sql", true)
	down := migrationSection(t, "000073_builtin_profiles.sql", false)
	r.exec(up)

	eff, err := r.q.ListEffectiveProfiles(ctx, r.projA)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]sqlc.ListEffectiveProfilesRow{}
	for _, e := range eff {
		got[e.Name] = e
	}
	if len(eff) != 2 || got["coder"].Tier != "install" || got["reviewer"].Tier != "install" {
		t.Fatalf("effective = %+v, want install coder and reviewer", eff)
	}
	for _, e := range eff {
		if e.CreatedBy != "system" || e.ProviderID.Valid || e.Model.Valid {
			t.Errorf("%s: created_by %q provider %v model %v, want system and NULL", e.Name, e.CreatedBy, e.ProviderID, e.Model)
		}
	}
	if strings.Join(got["coder"].AllowedTools, ",") != "Read,Edit,Write,Bash,Grep,Glob" ||
		!strings.HasPrefix(got["coder"].SystemPrompt, "You are a coding agent working in a git repository.") {
		t.Errorf("coder = %v / %.40q", got["coder"].AllowedTools, got["coder"].SystemPrompt)
	}
	if strings.Join(got["reviewer"].AllowedTools, ",") != "Read,Grep,Glob,Bash" || got["reviewer"].SystemPrompt == "" {
		t.Errorf("reviewer = %v", got["reviewer"].AllowedTools)
	}

	// An admin's own install profile survives the down migration; only the
	// seeded two go.
	none := pgtype.UUID{}
	own := r.mustAdd(none, none, "mine")
	r.exec(down)
	rows, err := r.q.ListProfilesInRealm(ctx, sqlc.ListProfilesInRealmParams{})
	if err != nil || len(rows) != 1 || rows[0].ID != own.ID {
		t.Errorf("after down: %v, %v; want only the admin's own profile", rows, err)
	}
}

// The seed must not abort an install that already has an Admin-made
// install-tier coder or reviewer: the admin's row is kept and the other
// built-in is still added.
func TestBuiltinProfilesSeedKeepsAnAdminsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newProfileRig(t)
	r.exec(`DELETE FROM profiles`)
	none := pgtype.UUID{}
	own := r.mustAdd(none, none, "coder")
	r.exec(migrationSection(t, "000073_builtin_profiles.sql", true))

	rows, err := r.q.ListProfilesInRealm(ctx, sqlc.ListProfilesInRealmParams{})
	if err != nil || len(rows) != 2 {
		t.Fatalf("install profiles = %v, %v; want the admin's coder and a seeded reviewer", rows, err)
	}
	for _, p := range rows {
		switch p.Name {
		case "coder":
			if p.ID != own.ID || p.CreatedBy != "u1" || p.SystemPrompt != "p" {
				t.Errorf("the admin's coder was replaced: %+v", p)
			}
		case "reviewer":
			if p.CreatedBy != "system" {
				t.Errorf("reviewer = %+v, want the seeded one", p)
			}
		default:
			t.Errorf("unexpected profile %q", p.Name)
		}
	}
}
