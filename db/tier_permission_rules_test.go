package db

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Migration 000067 and the queries of IMM-2905: allow rules at the
// organization and install tiers, a project's switch-off of an inherited one,
// and a project's effective list. Runs only where HUDDLE_TEST_DATABASE_URL is
// set (CI).

const (
	tierRuleOrgA  = "d1000000-0000-4000-8000-0000000000a1"
	tierRuleOrgB  = "d1000000-0000-4000-8000-0000000000b2"
	tierRuleProjA = "d2000000-0000-4000-8000-0000000000a1" // in org A
	tierRuleProjB = "d2000000-0000-4000-8000-0000000000a2" // in org A
	tierRuleProjC = "d2000000-0000-4000-8000-0000000000c3" // in org B
)

type tierRuleFixture struct {
	t    *testing.T
	q    *sqlc.Queries
	pool *pgxpool.Pool
	next int
}

func newTierRuleFixture(t *testing.T) *tierRuleFixture {
	t.Helper()
	f := newSeededTierRuleFixture(t)
	// Migration 000072 (IMM-2921) seeds the install tier with the browse
	// rules; these tests assume an empty one, so each starts without them.
	// TestBrowseInstallRulesSeedIsEffective pins the seed itself.
	if _, err := f.pool.Exec(context.Background(), `DELETE FROM install_permission_rules WHERE created_by = 'system'`); err != nil {
		t.Fatal(err)
	}
	return f
}

// newSeededTierRuleFixture is the fixture with the migration's seeded
// install rules still present.
func newSeededTierRuleFixture(t *testing.T) *tierRuleFixture {
	t.Helper()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	for _, o := range []struct{ id, slug string }{{tierRuleOrgA, "tr-org-a"}, {tierRuleOrgB, "tr-org-b"}} {
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, o.id), Slug: o.slug, Name: o.slug, CreatedBy: "u1"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []struct{ org, id, slug string }{
		{tierRuleOrgA, tierRuleProjA, "tr-proj-a"},
		{tierRuleOrgA, tierRuleProjB, "tr-proj-b"},
		{tierRuleOrgB, tierRuleProjC, "tr-proj-c"},
	} {
		if _, err := q.CreateProject(ctx, projectIn(t, p.org, p.id, p.slug)); err != nil {
			t.Fatal(err)
		}
	}
	return &tierRuleFixture{t: t, q: q, pool: pool}
}

func (f *tierRuleFixture) id() pgtype.UUID {
	f.next++
	return testUUID(f.t, "e1000000-0000-4000-8000-"+twelveDigits(f.next))
}

func twelveDigits(n int) string {
	const digits = "0123456789"
	out := []byte("000000000000")
	for i := len(out) - 1; i >= 0 && n > 0; i-- {
		out[i] = digits[n%10]
		n /= 10
	}
	return string(out)
}

func (f *tierRuleFixture) project(tool, content, by string, proj string) sqlc.ProjectPermissionRule {
	f.t.Helper()
	r, err := f.q.AddProjectPermissionRule(context.Background(), sqlc.AddProjectPermissionRuleParams{
		ID: f.id(), ProjectID: testUUID(f.t, proj), ToolName: tool, RuleContent: content, CreatedBy: by})
	if err != nil {
		f.t.Fatalf("add project rule %s(%s): %v", tool, content, err)
	}
	return r
}

func (f *tierRuleFixture) org(org, tool, content, by string) sqlc.OrgPermissionRule {
	f.t.Helper()
	r, err := f.q.AddOrgPermissionRule(context.Background(), sqlc.AddOrgPermissionRuleParams{
		ID: f.id(), OrganizationID: testUUID(f.t, org), ToolName: tool, RuleContent: content, CreatedBy: by})
	if err != nil {
		f.t.Fatalf("add org rule %s(%s): %v", tool, content, err)
	}
	return r
}

func (f *tierRuleFixture) install(tool, content, by string) sqlc.InstallPermissionRule {
	f.t.Helper()
	r, err := f.q.AddInstallPermissionRule(context.Background(), sqlc.AddInstallPermissionRuleParams{
		ID: f.id(), ToolName: tool, RuleContent: content, CreatedBy: by})
	if err != nil {
		f.t.Fatalf("add install rule %s(%s): %v", tool, content, err)
	}
	return r
}

// effective is the project's effective list keyed "tier:tool(content)" to the
// row's id, failing the test if one rule appears twice at any tier.
func (f *tierRuleFixture) effective(proj string) map[string]pgtype.UUID {
	f.t.Helper()
	rows, err := f.q.ListEffectivePermissionRules(context.Background(), testUUID(f.t, proj))
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]pgtype.UUID{}
	seen := map[string]bool{}
	for _, r := range rows {
		rule := r.ToolName + "(" + r.RuleContent + ")"
		if seen[rule] {
			f.t.Fatalf("effective list holds %s twice: %+v", rule, rows)
		}
		seen[rule] = true
		out[r.Tier+":"+rule] = r.ID
	}
	return out
}

func wantKeys(t *testing.T, got map[string]pgtype.UUID, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("effective rules = %v, want %v", keysOf(got), want)
	}
	for _, k := range want {
		if _, ok := got[k]; !ok {
			t.Fatalf("effective rules = %v, want %v", keysOf(got), want)
		}
	}
}

func keysOf(m map[string]pgtype.UUID) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestOrgPermissionRuleQueries: a rule is stored once per organization, tool
// and content (a second add returns the first, with its creator), the list is
// per organization and oldest first, a delete touches the organization's own
// rule only, and the table refuses an empty tool or creator.
func TestOrgPermissionRuleQueries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newTierRuleFixture(t)
	first := f.org(tierRuleOrgA, "Bash", "npm test", "u1")
	again := f.org(tierRuleOrgA, "Bash", "npm test", "u2")
	if again.ID != first.ID || again.CreatedBy != "u1" {
		t.Fatalf("a repeated add = %+v, want the first rule %+v", again, first)
	}
	whole := f.org(tierRuleOrgA, "WebSearch", "", "u1")
	other := f.org(tierRuleOrgB, "Bash", "npm test", "u3")
	if other.ID == first.ID {
		t.Fatal("the same rule in another organization is the same row")
	}

	rows, err := f.q.ListOrgPermissionRules(ctx, testUUID(t, tierRuleOrgA))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != first.ID || rows[1].ID != whole.ID {
		t.Fatalf("org a rules = %+v, want [Bash(npm test), WebSearch] oldest first", rows)
	}

	// A rule of another organization is not touched.
	if n, err := f.q.DeleteOrgPermissionRule(ctx, sqlc.DeleteOrgPermissionRuleParams{ID: other.ID, OrganizationID: testUUID(t, tierRuleOrgA)}); err != nil || n != 0 {
		t.Fatalf("delete of b's rule through a = %d, %v, want 0", n, err)
	}
	if n, err := f.q.DeleteOrgPermissionRule(ctx, sqlc.DeleteOrgPermissionRuleParams{ID: first.ID, OrganizationID: testUUID(t, tierRuleOrgA)}); err != nil || n != 1 {
		t.Fatalf("delete = %d, %v, want 1", n, err)
	}
	if rows, _ := f.q.ListOrgPermissionRules(ctx, testUUID(t, tierRuleOrgA)); len(rows) != 1 || rows[0].ID != whole.ID {
		t.Fatalf("after delete: %+v", rows)
	}
	if rows, _ := f.q.ListOrgPermissionRules(ctx, testUUID(t, tierRuleOrgB)); len(rows) != 1 {
		t.Fatalf("b's rules = %+v, want its one", rows)
	}

	for _, bad := range []sqlc.AddOrgPermissionRuleParams{
		{ID: f.id(), OrganizationID: testUUID(t, tierRuleOrgA), ToolName: "", CreatedBy: "u1"},
		{ID: f.id(), OrganizationID: testUUID(t, tierRuleOrgA), ToolName: "Bash", CreatedBy: ""},
	} {
		if _, err := f.q.AddOrgPermissionRule(ctx, bad); err == nil {
			t.Errorf("%+v stored", bad)
		}
	}
}

// TestInstallPermissionRuleQueries: the same for the install tier, which has
// no owner: one rule per tool and content for the whole install.
func TestInstallPermissionRuleQueries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newTierRuleFixture(t)
	first := f.install("Bash", "npm test", "u1")
	again := f.install("Bash", "npm test", "u2")
	if again.ID != first.ID || again.CreatedBy != "u1" {
		t.Fatalf("a repeated add = %+v, want the first rule %+v", again, first)
	}
	whole := f.install("Edit", "", "u1")

	rows, err := f.q.ListInstallPermissionRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != first.ID || rows[1].ID != whole.ID {
		t.Fatalf("install rules = %+v, want [Bash(npm test), Edit] oldest first", rows)
	}
	if n, err := f.q.DeleteInstallPermissionRule(ctx, first.ID); err != nil || n != 1 {
		t.Fatalf("delete = %d, %v, want 1", n, err)
	}
	if n, err := f.q.DeleteInstallPermissionRule(ctx, first.ID); err != nil || n != 0 {
		t.Fatalf("second delete = %d, %v, want 0", n, err)
	}
	if rows, _ := f.q.ListInstallPermissionRules(ctx); len(rows) != 1 || rows[0].ID != whole.ID {
		t.Fatalf("after delete: %+v", rows)
	}
	for _, bad := range []sqlc.AddInstallPermissionRuleParams{
		{ID: f.id(), ToolName: "", CreatedBy: "u1"},
		{ID: f.id(), ToolName: "Bash", CreatedBy: ""},
	} {
		if _, err := f.q.AddInstallPermissionRule(ctx, bad); err == nil {
			t.Errorf("%+v stored", bad)
		}
	}
}

// TestEffectivePermissionRules: a project sees its own, its organization's and
// the install's rules and no other organization's or project's; a rule at two
// tiers is listed once at the narrowest tier.
func TestEffectivePermissionRules(t *testing.T) {
	t.Parallel()
	f := newTierRuleFixture(t)
	own := f.project("Bash", "git status:*", "u1", tierRuleProjA)
	f.project("Read", "", "u1", tierRuleProjB) // another project's
	f.org(tierRuleOrgA, "WebSearch", "", "u1")
	f.org(tierRuleOrgB, "Glob", "", "u1") // another organization's
	f.install("Grep", "", "u1")

	got := f.effective(tierRuleProjA)
	wantKeys(t, got, "project:Bash(git status:*)", "organization:WebSearch()", "install:Grep()")
	if got["project:Bash(git status:*)"] != own.ID {
		t.Errorf("the project rule's id = %v, want %v", got["project:Bash(git status:*)"], own.ID)
	}
	wantKeys(t, f.effective(tierRuleProjC), "organization:Glob()", "install:Grep()")

	// The same whole-tool rule at all three tiers: once, at the project.
	f.project("Edit", "", "u1", tierRuleProjA)
	f.org(tierRuleOrgA, "Edit", "", "u1")
	f.install("Edit", "", "u1")
	wantKeys(t, f.effective(tierRuleProjA), "project:Bash(git status:*)", "organization:WebSearch()", "install:Grep()", "project:Edit()")
	// Project B has no Edit of its own: the organization's wins over the install's.
	wantKeys(t, f.effective(tierRuleProjB), "project:Read()", "organization:WebSearch()", "organization:Edit()", "install:Grep()")
	// Project C's organization has no Edit rule: the install's.
	wantKeys(t, f.effective(tierRuleProjC), "organization:Glob()", "install:Grep()", "install:Edit()")

	// Same tool, different content is a different rule.
	f.install("Bash", "npm test", "u1")
	f.org(tierRuleOrgA, "Bash", "npm run build", "u1")
	wantKeys(t, f.effective(tierRuleProjB), "project:Read()", "organization:WebSearch()", "organization:Edit()", "install:Grep()",
		"install:Bash(npm test)", "organization:Bash(npm run build)")

	// An unknown project has none.
	wantKeys(t, f.effective("d9000000-0000-4000-8000-000000000000"))
}

// TestPermissionRuleOverrides: switching an inherited rule off hides it for
// that project only, a project's own rule cannot be switched off, putting the
// override again changes nothing, clearing it brings the rule back, and a
// rule's deletion takes its overrides with it.
func TestPermissionRuleOverrides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newTierRuleFixture(t)
	orgRule := f.org(tierRuleOrgA, "WebSearch", "", "u1")
	instRule := f.install("Grep", "", "u1")
	projA, projB := testUUID(t, tierRuleProjA), testUUID(t, tierRuleProjB)

	putOrg := func(p pgtype.UUID, id pgtype.UUID) (int64, error) {
		return f.q.PutOrgPermissionRuleOverride(ctx, sqlc.PutOrgPermissionRuleOverrideParams{ProjectID: p, RuleID: id, CreatedBy: "u1"})
	}
	putInst := func(p pgtype.UUID, id pgtype.UUID) (int64, error) {
		return f.q.PutInstallPermissionRuleOverride(ctx, sqlc.PutInstallPermissionRuleOverrideParams{ProjectID: p, RuleID: id, CreatedBy: "u1"})
	}

	if n, err := putOrg(projA, orgRule.ID); err != nil || n != 1 {
		t.Fatalf("switch off the org rule = %d, %v, want 1", n, err)
	}
	if n, err := putOrg(projA, orgRule.ID); err != nil || n != 0 {
		t.Fatalf("switching it off again = %d, %v, want 0 (idempotent)", n, err)
	}
	wantKeys(t, f.effective(tierRuleProjA), "install:Grep()")
	wantKeys(t, f.effective(tierRuleProjB), "organization:WebSearch()", "install:Grep()") // not switched off here

	if n, err := putInst(projA, instRule.ID); err != nil || n != 1 {
		t.Fatalf("switch off the install rule = %d, %v, want 1", n, err)
	}
	wantKeys(t, f.effective(tierRuleProjA))
	wantKeys(t, f.effective(tierRuleProjB), "organization:WebSearch()", "install:Grep()")

	// Clearing brings the rule back, only for that tier.
	if n, err := f.q.DeleteOrgPermissionRuleOverride(ctx, sqlc.DeleteOrgPermissionRuleOverrideParams{ProjectID: projA, RuleID: orgRule.ID}); err != nil || n != 1 {
		t.Fatalf("clear = %d, %v, want 1", n, err)
	}
	if n, err := f.q.DeleteOrgPermissionRuleOverride(ctx, sqlc.DeleteOrgPermissionRuleOverrideParams{ProjectID: projA, RuleID: orgRule.ID}); err != nil || n != 0 {
		t.Fatalf("clearing again = %d, %v, want 0", n, err)
	}
	wantKeys(t, f.effective(tierRuleProjA), "organization:WebSearch()")
	if n, err := f.q.DeleteInstallPermissionRuleOverride(ctx, sqlc.DeleteInstallPermissionRuleOverrideParams{ProjectID: projA, RuleID: instRule.ID}); err != nil || n != 1 {
		t.Fatalf("clear install = %d, %v, want 1", n, err)
	}
	wantKeys(t, f.effective(tierRuleProjA), "organization:WebSearch()", "install:Grep()")

	// An organization rule is not inherited by a project of another
	// organization: the trigger refuses the switch-off.
	if _, err := putOrg(testUUID(t, tierRuleProjC), orgRule.ID); err == nil {
		t.Error("switched off an organization rule for a project of another organization")
	}

	// Deleting a rule takes its overrides with it, so a rule added again is on.
	if _, err := putOrg(projB, orgRule.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := putInst(projB, instRule.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := f.q.DeleteOrgPermissionRule(ctx, sqlc.DeleteOrgPermissionRuleParams{ID: orgRule.ID, OrganizationID: testUUID(t, tierRuleOrgA)}); err != nil || n != 1 {
		t.Fatalf("delete org rule = %d, %v", n, err)
	}
	if n, err := f.q.DeleteInstallPermissionRule(ctx, instRule.ID); err != nil || n != 1 {
		t.Fatalf("delete install rule = %d, %v", n, err)
	}
	f.org(tierRuleOrgA, "WebSearch", "", "u1")
	f.install("Grep", "", "u1")
	wantKeys(t, f.effective(tierRuleProjB), "organization:WebSearch()", "install:Grep()")
}

// TestPermissionRuleOverrideOfShadowedRule: a rule at two tiers is one rule,
// and the switch-off of the copy that is shown removes it; the lower-tier copy
// does not come back. A switch-off of a copy that is NOT shown has no effect.
func TestPermissionRuleOverrideOfShadowedRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newTierRuleFixture(t)
	orgRule := f.org(tierRuleOrgA, "Edit", "", "u1")
	instRule := f.install("Edit", "", "u1")
	projA := testUUID(t, tierRuleProjA)

	// Switching off the install copy while the organization copy is shown:
	// the shown rule stays.
	if _, err := f.q.PutInstallPermissionRuleOverride(ctx, sqlc.PutInstallPermissionRuleOverrideParams{ProjectID: projA, RuleID: instRule.ID, CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	wantKeys(t, f.effective(tierRuleProjA), "organization:Edit()")
	// Switching off the shown copy removes the rule altogether.
	if _, err := f.q.PutOrgPermissionRuleOverride(ctx, sqlc.PutOrgPermissionRuleOverrideParams{ProjectID: projA, RuleID: orgRule.ID, CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	wantKeys(t, f.effective(tierRuleProjA))
	// Another project still has it.
	wantKeys(t, f.effective(tierRuleProjB), "organization:Edit()")
}

// TestOrganizationDeleteCascadesPermissionRules: deleting an organization
// takes its rules and their switch-offs; the install's rules stay.
func TestOrganizationDeleteCascadesPermissionRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newTierRuleFixture(t)
	rule := f.org(tierRuleOrgB, "Bash", "make", "u1")
	f.org(tierRuleOrgA, "Bash", "make", "u1")
	f.install("Grep", "", "u1")
	// An organization with projects cannot be deleted: remove its project first,
	// which cascades its switch-offs too.
	if _, err := f.q.PutOrgPermissionRuleOverride(ctx, sqlc.PutOrgPermissionRuleOverrideParams{ProjectID: testUUID(t, tierRuleProjC), RuleID: rule.ID, CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.DeleteProject(ctx, testUUID(t, tierRuleProjC)); err != nil {
		t.Fatal(err)
	}
	if n, err := f.q.DeleteOrganization(ctx, testUUID(t, tierRuleOrgB)); err != nil || n != 1 {
		t.Fatalf("delete organization = %d, %v, want 1", n, err)
	}
	if rows, err := f.q.ListOrgPermissionRules(ctx, testUUID(t, tierRuleOrgB)); err != nil || len(rows) != 0 {
		t.Fatalf("the deleted organization's rules = %+v, %v, want none", rows, err)
	}
	if rows, _ := f.q.ListOrgPermissionRules(ctx, testUUID(t, tierRuleOrgA)); len(rows) != 1 {
		t.Fatalf("org a's rules = %+v, want its one", rows)
	}
	if rows, _ := f.q.ListInstallPermissionRules(ctx); len(rows) != 1 {
		t.Fatalf("install rules = %+v, want its one", rows)
	}
}

// The migration's browse rules are install-tier rules on a fresh migrate, and
// a project's effective list holds them, as the eight absolute-path rules.
func TestBrowseInstallRulesSeedIsEffective(t *testing.T) {
	t.Parallel()
	f := newSeededTierRuleFixture(t)
	got := f.effective(tierRuleProjA)
	wantKeys(t, got,
		"install:Bash(/opt/huddle-browser/browse open:*)",
		"install:Bash(/opt/huddle-browser/browse back)",
		"install:Bash(/opt/huddle-browser/browse scroll:*)",
		"install:Bash(/opt/huddle-browser/browse go:*)",
		"install:Bash(/opt/huddle-browser/browse search:*)",
		"install:Bash(/opt/huddle-browser/browse snapshot)",
		"install:Bash(/opt/huddle-browser/browse text)",
		"install:Bash(/opt/huddle-browser/browse screenshot:*)")
	// No press, fill or select rule.
	for k := range got {
		for _, verb := range []string{"press", "fill", "select"} {
			if strings.Contains(k, "browse "+verb) {
				t.Errorf("seeded %s", k)
			}
		}
	}
}
