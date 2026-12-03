package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

func decodeRule(t *testing.T, body string) ProjectPermissionRule {
	t.Helper()
	var out struct {
		Rule ProjectPermissionRule `json:"rule"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out.Rule
}

func decodeRules(t *testing.T, body string) []ProjectPermissionRule {
	t.Helper()
	var out struct {
		Rules []ProjectPermissionRule `json:"rules"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out.Rules
}

func TestTierRulesCRUDAndAudit(t *testing.T) {
	for _, tier := range []string{"organization", "install"} {
		t.Run(tier, func(t *testing.T) {
			rig := newRuleRig(t)
			list := rig.orgPath()
			table, scope := "organization", " "+uuidString(rig.orgA)
			if tier == "install" {
				list, table, scope = AdminPermissionRulesPath, "instance", ""
			}
			rec := rig.send(http.MethodPost, list, `{"tool_name":"Bash","rule_content":"npm test:*"}`)
			if rec.Code != http.StatusCreated {
				t.Fatalf("create %d %s", rec.Code, rec.Body)
			}
			r := decodeRule(t, rec.Body.String())
			if r.Tier != tier || r.Rule != "Bash(npm test:*)" || r.CreatedBy != testSub || r.SwitchedOff {
				t.Fatalf("created %+v", r)
			}
			// A whole-tool rule for any tool is accepted (IMM-2904).
			if rec := rig.send(http.MethodPost, list, `{"tool_name":"WebSearch"}`); rec.Code != http.StatusCreated || decodeRule(t, rec.Body.String()).Rule != "WebSearch" {
				t.Fatalf("whole-tool create %d %s", rec.Code, rec.Body)
			}
			// The same rule again is returned as it was and audited once.
			rec = rig.send(http.MethodPost, list, `{"tool_name":"Bash","rule_content":"npm test:*"}`)
			if rec.Code != http.StatusCreated || decodeRule(t, rec.Body.String()).ID != r.ID {
				t.Fatalf("duplicate create %d %s", rec.Code, rec.Body)
			}
			if rules := decodeRules(t, rig.send(http.MethodGet, list, "").Body.String()); len(rules) != 2 || rules[0].ID != r.ID {
				t.Fatalf("list = %+v", rules)
			}
			if rec := rig.send(http.MethodDelete, list+"/"+r.ID, ""); rec.Code != http.StatusNoContent {
				t.Fatalf("delete %d %s", rec.Code, rec.Body)
			}
			if rec := rig.send(http.MethodDelete, list+"/"+r.ID, ""); rec.Code != http.StatusNotFound {
				t.Fatalf("second delete %d", rec.Code)
			}
			want := []string{
				table + " permission_rule create Bash(npm test:*) " + testSub + scope,
				table + " permission_rule create WebSearch " + testSub + scope,
				table + " permission_rule delete Bash(npm test:*) " + testSub + scope,
			}
			if strings.Join(rig.store.audit, "\n") != strings.Join(want, "\n") {
				t.Errorf("audit\n%s\nwant\n%s", strings.Join(rig.store.audit, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// Every create runs validateAlwaysAllow, at both tiers.
func TestTierRulesValidationIsTheProjectGate(t *testing.T) {
	rig := newRuleRig(t)
	for _, list := range []string{rig.orgPath(), AdminPermissionRulesPath} {
		for name, body := range map[string]string{
			"shell control":      `{"tool_name":"Bash","rule_content":"ls; rm -rf /"}`,
			"bare runner":        `{"tool_name":"Bash","rule_content":"bash:*"}`,
			"personal tool":      `{"tool_name":"mcp__my_notes__read"}`,
			"huddle mail":        `{"tool_name":"mcp__huddle_mail__send"}`,
			"question tool":      `{"tool_name":"AskUserQuestion"}`,
			"pattern in name":    `{"tool_name":"Bash(ls)"}`,
			"webfetch no domain": `{"tool_name":"WebFetch","rule_content":"https://x.com"}`,
			"wildcard mcp":       `{"tool_name":"mcp__wiki__*"}`,
			"content on Read":    `{"tool_name":"Read","rule_content":"x"}`,
		} {
			if rec := rig.send(http.MethodPost, list, body); rec.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s at %s: %d %s, want 422", name, list, rec.Code, rec.Body)
			}
		}
	}
	if len(rig.store.orgRules)+len(rig.store.instRules) != 0 || len(rig.store.audit) != 0 {
		t.Errorf("a refused rule stored %d rows and %d audit events", len(rig.store.orgRules)+len(rig.store.instRules), len(rig.store.audit))
	}
}

// An MCP rule must name a server the tier can see: the organization's or the
// install's for an organization rule, the install's alone for an install rule.
func TestTierRulesMCPServerCheck(t *testing.T) {
	rig := newRuleRig(t)
	srv := func(name string, org, proj pgtype.UUID) {
		id, _ := newUUID()
		rig.store.servers = append(rig.store.servers, sqlc.ProjectMcpServer{ID: id, Name: name, OrganizationID: org, ProjectID: proj})
	}
	srv("orgwiki", rig.orgA, pgtype.UUID{})
	srv("instwiki", pgtype.UUID{}, pgtype.UUID{})
	srv("projwiki", pgtype.UUID{}, rig.projA)
	srv("otherorg", rig.orgB, pgtype.UUID{})
	for _, tc := range []struct {
		list, tool string
		want       int
	}{
		{rig.orgPath(), "mcp__orgwiki__read", 201},
		{rig.orgPath(), "mcp__instwiki__read", 201},
		{rig.orgPath(), "mcp__projwiki__read", 422},
		{rig.orgPath(), "mcp__otherorg__read", 422},
		{rig.orgPath(), "mcp__nothing__read", 422},
		{AdminPermissionRulesPath, "mcp__instwiki__read", 201},
		{AdminPermissionRulesPath, "mcp__orgwiki__read", 422},
		{AdminPermissionRulesPath, "mcp__projwiki__read", 422},
	} {
		if rec := rig.send(http.MethodPost, tc.list, `{"tool_name":"`+tc.tool+`"}`); rec.Code != tc.want {
			t.Errorf("%s at %s: %d %s, want %d", tc.tool, tc.list, rec.Code, rec.Body, tc.want)
		}
	}
	// A non-MCP rule needs no server.
	if rec := rig.send(http.MethodPost, AdminPermissionRulesPath, `{"tool_name":"Edit"}`); rec.Code != 201 {
		t.Errorf("Edit: %d", rec.Code)
	}
}

func TestTierRulesRealmsAreIsolated(t *testing.T) {
	rig := newRuleRig(t)
	own := decodeRule(t, rig.send(http.MethodPost, rig.orgPath(), `{"tool_name":"Read"}`).Body.String())
	inst := decodeRule(t, rig.send(http.MethodPost, AdminPermissionRulesPath, `{"tool_name":"Glob"}`).Body.String())
	otherOrg, _ := newUUID()
	rig.store.orgs[otherOrg] = true
	rig.store.orgRules = append(rig.store.orgRules, sqlc.OrgPermissionRule{ID: otherOrg, OrganizationID: rig.orgB, ToolName: "Grep", CreatedBy: "x"})
	for _, id := range []string{inst.ID, uuidString(otherOrg)} {
		if rec := rig.send(http.MethodDelete, rig.orgPath()+"/"+id, ""); rec.Code != http.StatusNotFound {
			t.Errorf("org delete of %s: %d, want 404", id, rec.Code)
		}
	}
	for _, id := range []string{own.ID, uuidString(otherOrg)} {
		if rec := rig.send(http.MethodDelete, AdminPermissionRulesPath+"/"+id, ""); rec.Code != http.StatusNotFound {
			t.Errorf("install delete of %s: %d, want 404", id, rec.Code)
		}
	}
	if len(rig.store.orgRules) != 2 || len(rig.store.instRules) != 1 || len(rig.store.audit) != 2 {
		t.Errorf("a refused delete changed state: %d org, %d install rules, %d audit", len(rig.store.orgRules), len(rig.store.instRules), len(rig.store.audit))
	}
	// A listing shows its own organization only.
	if rules := decodeRules(t, rig.send(http.MethodGet, rig.orgPath(), "").Body.String()); len(rules) != 1 || rules[0].ID != own.ID {
		t.Errorf("org list = %+v", rules)
	}
	// A bad id is 404, an unknown organization is 404.
	if rec := rig.send(http.MethodDelete, rig.orgPath()+"/"+uuidString(mustUUID(t, "ffffffff-ffff-4fff-8fff-ffffffffffff")), ""); rec.Code != 404 {
		t.Errorf("unknown id %d", rec.Code)
	}
	ghost, _ := newUUID()
	if _, err := rig.api.orgRealm(context.Background(), uuidString(ghost)); err == nil || !strings.Contains(err.Error(), "no such organization") {
		t.Errorf("orgRealm(ghost) = %v", err)
	}
}

// The install organization is no organization: its id answers 404 on the
// organization routes.
func TestTierRuleOrgRouteRefusesTheInstallOrganization(t *testing.T) {
	rig := newRuleRig(t)
	rig.store.orgs[mustUUID(t, db.InstallOrganizationID)] = true
	_, err := rig.api.orgRealm(context.Background(), db.InstallOrganizationID)
	if err == nil || !strings.Contains(err.Error(), "no such organization") {
		t.Fatalf("orgRealm(install) = %v", err)
	}
}

// A token is refused by every handler even if the guard let it through, and
// so is a call with no signed-in user; nothing is written.
func TestTierRuleHandlersRefuseTokens(t *testing.T) {
	rig := newRuleRig(t)
	tok := noteRequestToken(context.Background(), &Token{Name: "t"})
	rid := uuidString(rig.orgA)
	calls := map[string]func(context.Context) error{
		"org create": func(c context.Context) error {
			_, e := rig.api.CreateOrganization(c, &CreateOrganizationPermissionRuleInput{OrgID: rid, Body: TierPermissionRuleFields{ToolName: "Read"}})
			return e
		},
		"org delete": func(c context.Context) error {
			_, e := rig.api.DeleteOrganization(c, &OrganizationPermissionRuleInput{OrgID: rid, RuleID: rid})
			return e
		},
		"install create": func(c context.Context) error {
			_, e := rig.api.CreateInstall(c, &CreateInstallPermissionRuleInput{Body: TierPermissionRuleFields{ToolName: "Read"}})
			return e
		},
		"install delete": func(c context.Context) error {
			_, e := rig.api.DeleteInstall(c, &InstallPermissionRuleInput{RuleID: rid})
			return e
		},
		"override put": func(c context.Context) error {
			_, e := rig.api.PutOverride(c, &ProjectPermissionRuleOverrideInput{ProjectID: uuidString(rig.projA), RuleID: rid})
			return e
		},
		"override delete": func(c context.Context) error {
			_, e := rig.api.DeleteOverride(c, &ProjectPermissionRuleOverrideInput{ProjectID: uuidString(rig.projA), RuleID: rid})
			return e
		},
	}
	for name, call := range calls {
		if err := call(tok); err == nil || !strings.Contains(err.Error(), "cannot") {
			t.Errorf("%s with a token = %v, want a refusal", name, err)
		}
		if err := call(context.Background()); err == nil || !strings.Contains(err.Error(), "signed-in") {
			t.Errorf("%s with no caller = %v, want a refusal", name, err)
		}
	}
	if len(rig.store.orgRules)+len(rig.store.instRules) != 0 || len(rig.store.audit) != 0 {
		t.Errorf("a refused call wrote state")
	}
}

// Each route needs its own permission, at its own scope.
func TestTierRuleRoutesNeedTheirPermission(t *testing.T) {
	rig := newRuleRig(t)
	o := decodeRule(t, rig.send(http.MethodPost, rig.orgPath(), `{"tool_name":"Read"}`).Body.String())
	i := decodeRule(t, rig.send(http.MethodPost, AdminPermissionRulesPath, `{"tool_name":"Glob"}`).Body.String())
	type route struct {
		method, path, body string
		res                Resource
		verb               Verb
	}
	routes := []route{
		{"GET", rig.orgPath(), "", OrganizationPermissionRules, Read},
		{"POST", rig.orgPath(), `{"tool_name":"Edit"}`, OrganizationPermissionRules, Create},
		{"DELETE", rig.orgPath() + "/" + o.ID, "", OrganizationPermissionRules, Delete},
		{"GET", AdminPermissionRulesPath, "", InstallPermissionRules, Read},
		{"POST", AdminPermissionRulesPath, `{"tool_name":"Edit"}`, InstallPermissionRules, Create},
		{"DELETE", AdminPermissionRulesPath + "/" + i.ID, "", InstallPermissionRules, Delete},
		{"PUT", rig.overridePath(rig.projA, mustUUID(t, o.ID)), "", PermissionRules, Delete},
		{"DELETE", rig.overridePath(rig.projA, mustUUID(t, o.ID)), "", PermissionRules, Delete},
	}
	for _, rt := range routes {
		var rest []Permission
		for _, p := range rig.allPerms() {
			if !(p.Resource == rt.res && p.Verb == rt.verb) {
				rest = append(rest, p)
			}
		}
		rig.authz.setScoped(rig.grants(rest...))
		if rec := rig.send(rt.method, rt.path, rt.body); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without %s: %d, want 403", rt.method, rt.path, rt.verb, rec.Code)
		}
	}
	// An organization grant elsewhere does not reach this organization, and the
	// project grant is for projA only.
	rig.authz.setScoped(map[string]bool{"|" + organizationDomainOf(uuidString(rig.orgB)) + "|OrganizationPermissionRules|Read": true})
	if rec := rig.send("GET", rig.orgPath(), ""); rec.Code != 403 {
		t.Errorf("grant in another organization: %d, want 403", rec.Code)
	}
	rig.grantAll()
	if rec := rig.send("PUT", rig.overridePath(rig.projB, mustUUID(t, o.ID)), ""); rec.Code != 403 {
		t.Errorf("override in a project without the grant: %d, want 403", rec.Code)
	}
	for _, rt := range routes[:6] {
		if rec := rig.send(rt.method, rt.path, rt.body); rec.Code >= 400 {
			t.Errorf("%s %s with every grant: %d %s", rt.method, rt.path, rec.Code, rec.Body)
		}
	}
}

func TestPermissionRuleOverrides(t *testing.T) {
	rig := newRuleRig(t)
	o := decodeRule(t, rig.send(http.MethodPost, rig.orgPath(), `{"tool_name":"WebSearch"}`).Body.String())
	i := decodeRule(t, rig.send(http.MethodPost, AdminPermissionRulesPath, `{"tool_name":"Grep"}`).Body.String())
	rig.store.audit = nil
	oid, iid := mustUUID(t, o.ID), mustUUID(t, i.ID)

	rec := rig.send(http.MethodPut, rig.overridePath(rig.projA, oid), "")
	if got := decodeRule(t, rec.Body.String()); rec.Code != 200 || !got.SwitchedOff || got.Tier != "organization" || got.ID != o.ID {
		t.Fatalf("switch off org rule %d %s", rec.Code, rec.Body)
	}
	if rec := rig.send(http.MethodPut, rig.overridePath(rig.projA, iid), ""); rec.Code != 200 || !decodeRule(t, rec.Body.String()).SwitchedOff {
		t.Fatalf("switch off install rule %d %s", rec.Code, rec.Body)
	}
	// Idempotent, and only a change is audited.
	if rec := rig.send(http.MethodPut, rig.overridePath(rig.projA, oid), ""); rec.Code != 200 {
		t.Fatalf("repeat %d", rec.Code)
	}
	// Another project of the organization is untouched.
	if st := rig.store.orgOff[[2]pgtype.UUID{rig.projB, oid}]; st {
		t.Error("projB was switched off too")
	}
	rec = rig.send(http.MethodDelete, rig.overridePath(rig.projA, oid), "")
	if got := decodeRule(t, rec.Body.String()); rec.Code != 200 || got.SwitchedOff {
		t.Fatalf("switch on %d %s", rec.Code, rec.Body)
	}
	if rec := rig.send(http.MethodDelete, rig.overridePath(rig.projA, oid), ""); rec.Code != 200 {
		t.Fatalf("repeat switch on %d", rec.Code)
	}
	p := " " + testSub + " " + uuidString(rig.projA)
	want := []string{"project permission_rule disable WebSearch" + p, "project permission_rule disable Grep" + p, "project permission_rule enable WebSearch" + p}
	if strings.Join(rig.store.audit, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit\n%s\nwant\n%s", strings.Join(rig.store.audit, "\n"), strings.Join(want, "\n"))
	}
	// The project's list shows the install rule off and the org rule on.
	rows, _ := rig.store.ListProjectPermissionRuleView(context.Background(), rig.projA)
	if len(rows) != 2 {
		t.Fatalf("view %+v", rows)
	}
	for _, r := range rows {
		if r.SwitchedOff != (r.Tier == MCPTierInstall) {
			t.Errorf("%s switched_off = %v", r.ToolName, r.SwitchedOff)
		}
	}
}

// What cannot be switched: a project's own rule, a rule another tier's copy
// hides, another organization's rule, an unknown id, an unknown project.
func TestPermissionRuleOverrideRefusals(t *testing.T) {
	rig := newRuleRig(t)
	own := sqlc.ProjectPermissionRule{ProjectID: rig.projA, ToolName: "Bash", RuleContent: "make", CreatedBy: "u"}
	own.ID, _ = newUUID()
	rig.store.projRules = append(rig.store.projRules, own)
	// Hidden: the install copy of a rule the organization also holds.
	decodeRule(t, rig.send(http.MethodPost, rig.orgPath(), `{"tool_name":"Edit"}`).Body.String())
	hidden := decodeRule(t, rig.send(http.MethodPost, AdminPermissionRulesPath, `{"tool_name":"Edit"}`).Body.String())
	// The project's own copy hides an org rule of the same text.
	hiddenByOwn := decodeRule(t, rig.send(http.MethodPost, rig.orgPath(), `{"tool_name":"Bash","rule_content":"make"}`).Body.String())
	// Another organization's rule.
	foreign := sqlc.OrgPermissionRule{ToolName: "Read", CreatedBy: "u", OrganizationID: rig.orgB}
	foreign.ID, _ = newUUID()
	rig.store.orgRules = append(rig.store.orgRules, foreign)
	ghost, _ := newUUID()
	for name, id := range map[string]pgtype.UUID{"own": own.ID, "hidden": mustUUID(t, hidden.ID), "hidden by own": mustUUID(t, hiddenByOwn.ID), "foreign": foreign.ID, "unknown": ghost} {
		for _, m := range []string{"PUT", "DELETE"} {
			if rec := rig.send(m, rig.overridePath(rig.projA, id), ""); rec.Code != http.StatusNotFound {
				t.Errorf("%s %s: %d %s, want 404", m, name, rec.Code, rec.Body)
			}
		}
	}
	ghost2, _ := newUUID()
	g := rig.grants(rig.allPerms()...)
	for _, p := range []pgtype.UUID{rig.projC, ghost2} {
		g[uuidString(p)+"||PermissionRules|Delete"] = true
	}
	rig.authz.setScoped(g)
	if rec := rig.send("PUT", rig.overridePath(rig.projC, mustUUID(t, hidden.ID)), ""); rec.Code != 200 {
		// projC (org B) does inherit the install copy.
		t.Errorf("projC switching the install rule: %d", rec.Code)
	}
	// The organization's rule is not inherited by a project of another organization.
	orgRule := mustUUID(t, decodeRule(t, rig.send(http.MethodPost, rig.orgPath(), `{"tool_name":"Glob"}`).Body.String()).ID)
	if rec := rig.send("PUT", rig.overridePath(rig.projC, orgRule), ""); rec.Code != http.StatusNotFound {
		t.Errorf("cross-organization switch-off: %d, want 404", rec.Code)
	}
	if rec := rig.send("PUT", rig.overridePath(ghost2, orgRule), ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown project: %d, want 404", rec.Code)
	}
	if len(rig.store.orgOff) != 0 {
		t.Errorf("a refused switch-off stored %v", rig.store.orgOff)
	}
	// The one audit row is projC's legitimate switch-off.
	n := 0
	for _, a := range rig.store.audit {
		if strings.HasPrefix(a, "project") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d project audit rows, want 1: %v", n, rig.store.audit)
	}
}

func TestRuleAuditSubjectIsCut(t *testing.T) {
	long := strings.Repeat("a", 300)
	got := ruleAuditSubject("Bash", long)
	if n := len([]rune(got)); n != 200 || !strings.HasSuffix(got, "...") {
		t.Errorf("subject has %d chars, %q", n, got[len(got)-5:])
	}
	if got := ruleAuditSubject("Bash", strings.Repeat("é", 250)); len([]rune(got)) != 200 || !strings.HasSuffix(got, "...") {
		t.Errorf("multibyte subject has %d chars", len([]rune(got)))
	}
	if got := ruleAuditSubject("Bash", "ls"); got != "Bash(ls)" {
		t.Errorf("short subject = %q", got)
	}
}

// recordedDelivery is a RuleDelivery that writes down each call.
type recordedDelivery struct{ calls []string }

func (d *recordedDelivery) ProjectRulesChanged(_ context.Context, p pgtype.UUID, revoke bool) {
	d.calls = append(d.calls, "project "+uuidString(p)+revokeWord(revoke))
}
func (d *recordedDelivery) OrganizationRulesChanged(_ context.Context, o pgtype.UUID, revoke bool) {
	d.calls = append(d.calls, "org "+uuidString(o)+revokeWord(revoke))
}
func (d *recordedDelivery) InstallRulesChanged(_ context.Context, revoke bool) {
	d.calls = append(d.calls, "install"+revokeWord(revoke))
}
func revokeWord(r bool) string {
	if r {
		return " revoke"
	}
	return " add"
}

// IMM-2907: a committed change tells the sessions it reaches, and only then.
// Kills: no delivery on any of the six paths (assertion: calls), delivering
// a deleted or switched-off rule as an add (assertion: revoke word), telling
// the wrong organization or project, delivering a duplicate create or an
// override that changed nothing (assertion: extra call), delivering a refused
// or failed write.
func TestTierRuleChangesAreDelivered(t *testing.T) {
	rig := newRuleRig(t)
	d := &recordedDelivery{}
	rig.api.delivery = d
	expect := func(what string, calls ...string) {
		t.Helper()
		if strings.Join(d.calls, "|") != strings.Join(calls, "|") {
			t.Errorf("%s: delivered %q, want %q", what, d.calls, calls)
		}
		d.calls = nil
	}
	org, inst := rig.orgPath(), AdminPermissionRulesPath
	rec := rig.send(http.MethodPost, org, `{"tool_name":"Bash","rule_content":"make"}`)
	oid := decodeRule(t, rec.Body.String()).ID
	expect("org create", "org "+uuidString(rig.orgA)+" add")
	rig.send(http.MethodPost, org, `{"tool_name":"Bash","rule_content":"make"}`)
	expect("org duplicate create")
	rig.send(http.MethodPost, org, `{"tool_name":"Bash","rule_content":"ls; rm"}`)
	expect("refused create")
	rec = rig.send(http.MethodPost, inst, `{"tool_name":"WebSearch"}`)
	iid := decodeRule(t, rec.Body.String()).ID
	expect("install create", "install add")
	rig.send(http.MethodPost, inst, `{"tool_name":"WebSearch"}`)
	expect("install duplicate create")

	rig.send(http.MethodPut, rig.overridePath(rig.projA, mustUUID(t, oid)), "")
	expect("switch off", "project "+uuidString(rig.projA)+" revoke")
	rig.send(http.MethodPut, rig.overridePath(rig.projA, mustUUID(t, oid)), "")
	expect("switch off again")
	rig.send(http.MethodDelete, rig.overridePath(rig.projA, mustUUID(t, oid)), "")
	expect("switch on", "project "+uuidString(rig.projA)+" add")
	rig.send(http.MethodDelete, rig.overridePath(rig.projA, mustUUID(t, oid)), "")
	expect("switch on again")

	rig.send(http.MethodDelete, org+"/"+oid, "")
	expect("org delete", "org "+uuidString(rig.orgA)+" revoke")
	rig.send(http.MethodDelete, org+"/"+oid, "")
	expect("org delete of a gone rule")
	rig.send(http.MethodDelete, inst+"/"+iid, "")
	expect("install delete", "install revoke")
}
