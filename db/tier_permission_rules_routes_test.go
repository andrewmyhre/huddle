package db

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The queries of IMM-2906 on top of IMM-2905's, and migration 000068. Runs
// only where HUDDLE_TEST_DATABASE_URL is set (CI).

type viewKey struct {
	tier        string
	switchedOff bool
}

// view is the project's list, rule text to tier and switch state.
func (f *tierRuleFixture) view(proj string) map[string]viewKey {
	f.t.Helper()
	rows, err := f.q.ListProjectPermissionRuleView(context.Background(), testUUID(f.t, proj))
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]viewKey{}
	for _, r := range rows {
		k := r.ToolName + "(" + r.RuleContent + ")"
		if _, dup := out[k]; dup {
			f.t.Fatalf("the view holds %s twice: %+v", k, rows)
		}
		out[k] = viewKey{r.Tier, r.SwitchedOff}
	}
	return out
}

func wantView(t *testing.T, got map[string]viewKey, want map[string]viewKey) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("view = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Fatalf("view = %v, want %v", got, want)
		}
	}
}

// TestProjectPermissionRuleView: the same winners as the effective list, but
// a switched-off inherited rule is kept and flagged instead of dropped, and a
// project's own rule is never flagged.
func TestProjectPermissionRuleView(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newTierRuleFixture(t)
	f.project("Bash", "git status:*", "u1", tierRuleProjA)
	orgRule := f.org(tierRuleOrgA, "WebSearch", "", "u1")
	instRule := f.install("Grep", "", "u1")
	f.org(tierRuleOrgB, "Glob", "", "u1")
	projA := testUUID(t, tierRuleProjA)

	wantView(t, f.view(tierRuleProjA), map[string]viewKey{
		"Bash(git status:*)": {"project", false}, "WebSearch()": {"organization", false}, "Grep()": {"install", false},
	})
	if _, err := f.q.PutOrgPermissionRuleOverride(ctx, sqlc.PutOrgPermissionRuleOverrideParams{ProjectID: projA, RuleID: orgRule.ID, CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.PutInstallPermissionRuleOverride(ctx, sqlc.PutInstallPermissionRuleOverrideParams{ProjectID: projA, RuleID: instRule.ID, CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	wantView(t, f.view(tierRuleProjA), map[string]viewKey{
		"Bash(git status:*)": {"project", false}, "WebSearch()": {"organization", true}, "Grep()": {"install", true},
	})
	// The effective list drops what the view flags, and nothing else.
	wantKeys(t, f.effective(tierRuleProjA), "project:Bash(git status:*)")
	// Another project of the organization is unaffected, and another
	// organization's rules are not in it.
	wantView(t, f.view(tierRuleProjB), map[string]viewKey{"WebSearch()": {"organization", false}, "Grep()": {"install", false}})
	wantView(t, f.view(tierRuleProjC), map[string]viewKey{"Glob()": {"organization", false}, "Grep()": {"install", false}})
	wantView(t, f.view("d9000000-0000-4000-8000-000000000000"), map[string]viewKey{})

	// The winner is picked before switch-offs: the organization copy of a rule
	// the install also holds is the one shown, and switching IT off removes the
	// rule (flagged), where switching off the install copy changes nothing shown.
	orgEdit := f.org(tierRuleOrgA, "Edit", "", "u1")
	instEdit := f.install("Edit", "", "u1")
	if _, err := f.q.PutInstallPermissionRuleOverride(ctx, sqlc.PutInstallPermissionRuleOverrideParams{ProjectID: projA, RuleID: instEdit.ID, CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	if got := f.view(tierRuleProjA)["Edit()"]; got != (viewKey{"organization", false}) {
		t.Fatalf("Edit() = %v, want the organization copy, on", got)
	}
	if _, err := f.q.PutOrgPermissionRuleOverride(ctx, sqlc.PutOrgPermissionRuleOverrideParams{ProjectID: projA, RuleID: orgEdit.ID, CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	if got := f.view(tierRuleProjA)["Edit()"]; got != (viewKey{"organization", true}) {
		t.Fatalf("Edit() = %v, want the organization copy, off", got)
	}
}

// TestTierPermissionRuleGets: a rule is read by id in its own tier and
// organization only, which is what a delete audits.
func TestTierPermissionRuleGets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newTierRuleFixture(t)
	orgRule := f.org(tierRuleOrgA, "Bash", "make", "u1")
	instRule := f.install("Grep", "", "u1")
	got, err := f.q.GetOrgPermissionRule(ctx, sqlc.GetOrgPermissionRuleParams{ID: orgRule.ID, OrganizationID: testUUID(t, tierRuleOrgA)})
	if err != nil || got.ToolName != "Bash" || got.RuleContent != "make" {
		t.Fatalf("GetOrgPermissionRule = %+v, %v", got, err)
	}
	if _, err := f.q.GetOrgPermissionRule(ctx, sqlc.GetOrgPermissionRuleParams{ID: orgRule.ID, OrganizationID: testUUID(t, tierRuleOrgB)}); err != pgx.ErrNoRows {
		t.Errorf("another organization's read = %v, want no rows", err)
	}
	if _, err := f.q.GetOrgPermissionRule(ctx, sqlc.GetOrgPermissionRuleParams{ID: instRule.ID, OrganizationID: testUUID(t, tierRuleOrgA)}); err != pgx.ErrNoRows {
		t.Errorf("the install rule's id through the organization = %v, want no rows", err)
	}
	ig, err := f.q.GetInstallPermissionRule(ctx, instRule.ID)
	if err != nil || ig.ToolName != "Grep" {
		t.Fatalf("GetInstallPermissionRule = %+v, %v", ig, err)
	}
	if _, err := f.q.GetInstallPermissionRule(ctx, orgRule.ID); err != pgx.ErrNoRows {
		t.Errorf("the organization rule's id through the install tier = %v, want no rows", err)
	}
}

// TestDeletePermissionRulesByToolPrefix: the tiers' rules for an MCP server's
// tools go with the server. An organization's server going takes that
// organization's rules; the install's going takes the install's and every
// organization's, except an organization with a server of the same name.
func TestDeletePermissionRulesByToolPrefix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newTierRuleFixture(t)
	f.org(tierRuleOrgA, "mcp__wiki__read", "", "u1")
	f.org(tierRuleOrgA, "mcp__notes__read", "", "u1")
	f.org(tierRuleOrgA, "Read", "", "u1")
	f.org(tierRuleOrgB, "mcp__wiki__read", "", "u1")
	f.install("mcp__wiki__read", "", "u1")
	f.install("mcp__wikis__read", "", "u1") // another server whose name starts the same
	f.install("Grep", "", "u1")
	orgA := testUUID(t, tierRuleOrgA)

	count := func(org string) (n int) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM org_permission_rules WHERE organization_id = $1`, org).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	n, err := f.q.DeleteOrgPermissionRulesByToolPrefix(ctx, sqlc.DeleteOrgPermissionRulesByToolPrefixParams{OrganizationID: orgA, Prefix: "mcp__wiki__", Name: "wiki"})
	if err != nil || n != 1 {
		t.Fatalf("org A's server going dropped %d, %v, want 1", n, err)
	}
	if got := count(tierRuleOrgA); got != 2 {
		t.Errorf("org A has %d rules left, want 2 (notes and Read)", got)
	}
	if got := count(tierRuleOrgB); got != 1 {
		t.Errorf("org B has %d rules, want 1: it was not touched", got)
	}

	// The install's server going, with org B holding a server named wiki of
	// its own: org B keeps its rule.
	if _, err := f.pool.Exec(ctx, `INSERT INTO project_mcp_servers (id, organization_id, name, url, transport, auth_kind, oauth_callback, enabled, status, created_by, updated_by)
		VALUES ($1, $2, 'wiki', 'https://wiki.example.com/mcp', 'http', 'none', 'web', true, 'connected', 'u1', 'u1')`, f.id(), testUUID(t, tierRuleOrgB)); err != nil {
		t.Fatalf("seed org B's server: %v", err)
	}
	f.org(tierRuleOrgA, "mcp__wiki__read", "", "u1") // relies on the install's
	n, err = f.q.DeleteOrgPermissionRulesByToolPrefix(ctx, sqlc.DeleteOrgPermissionRulesByToolPrefixParams{Prefix: "mcp__wiki__", Name: "wiki"})
	if err != nil || n != 1 {
		t.Fatalf("the install's server going dropped %d organization rules, %v, want 1 (org A's)", n, err)
	}
	if got := count(tierRuleOrgB); got != 1 {
		t.Errorf("org B has %d rules, want 1: it has a wiki server of its own", got)
	}
	in, err := f.q.DeleteInstallPermissionRulesByToolPrefix(ctx, "mcp__wiki__")
	if err != nil || in != 1 {
		t.Fatalf("install prefix drop = %d, %v, want 1 (mcp__wikis__ and Grep stay)", in, err)
	}
	left, err := f.q.ListInstallPermissionRules(ctx)
	if err != nil || len(left) != 2 {
		t.Fatalf("install rules left = %v, %v, want 2", left, err)
	}
}

// TestPermissionRuleAuditKind: migration 000068 lets each tier's audit table
// take kind permission_rule with the actions the routes write, and still
// refuses an unknown kind.
func TestPermissionRuleAuditKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newTierRuleFixture(t)
	q := f.q
	if err := q.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: f.id(), ProjectID: testUUID(t, tierRuleProjA), Actor: "u1", Kind: "permission_rule", Action: "disable", Subject: "Bash"}); err != nil {
		t.Errorf("project audit: %v", err)
	}
	if err := q.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: f.id(), ProjectID: testUUID(t, tierRuleProjA), Actor: "u1", Kind: "permission_rule", Action: "enable", Subject: "Bash"}); err != nil {
		t.Errorf("project audit enable: %v", err)
	}
	for _, a := range []string{"create", "delete"} {
		if err := q.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: f.id(), OrganizationID: testUUID(t, tierRuleOrgA), Actor: "u1", Kind: "permission_rule", Action: a, Subject: "Bash"}); err != nil {
			t.Errorf("organization audit %s: %v", a, err)
		}
		if err := q.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: f.id(), Actor: "u1", Kind: "permission_rule", Action: a, Subject: "Bash"}); err != nil {
			t.Errorf("instance audit %s: %v", a, err)
		}
	}
	if err := q.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: f.id(), Actor: "u1", Kind: "permission_rules", Action: "create", Subject: "Bash"}); err == nil {
		t.Error("an unknown audit kind was accepted")
	}
}
