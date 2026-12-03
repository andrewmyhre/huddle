package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

const tierBody = `{"name":"wiki","url":"https://api.example.com/mcp"}`

func decodeServer(t *testing.T, body string) ProjectMCPServer {
	t.Helper()
	var out struct {
		Server ProjectMCPServer `json:"server"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out.Server
}

func TestTieredRegistryCRUD(t *testing.T) {
	for _, tc := range []struct{ tier, list string }{{MCPTierOrganization, ""}, {MCPTierInstall, AdminMCPServersPath}} {
		t.Run(tc.tier, func(t *testing.T) {
			rig := newTieredRig(t)
			base := AdminMCPServersPath
			if tc.tier == MCPTierOrganization {
				base = rig.orgPath(rig.orgA, "")
			}
			rec := rig.do(http.MethodPost, base, tierBody)
			if rec.Code != http.StatusCreated {
				t.Fatalf("create %d %s", rec.Code, rec.Body)
			}
			s := decodeServer(t, rec.Body.String())
			if s.Tier != tc.tier || s.Status != MCPStatusNeedsAuth || s.AuthKind != "oauth" || !s.Enabled || s.CreatedBy != testSub {
				t.Fatalf("created %+v", s)
			}
			if rec := rig.do(http.MethodGet, base, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"wiki"`) {
				t.Fatalf("list %d %s", rec.Code, rec.Body)
			}
			if rec := rig.do(http.MethodGet, base+"/"+s.ID, ""); rec.Code != 200 {
				t.Fatalf("get %d %s", rec.Code, rec.Body)
			}
			rec = rig.do(http.MethodPatch, base+"/"+s.ID, `{"enabled":false,"transport":"sse"}`)
			if rec.Code != 200 || decodeServer(t, rec.Body.String()).Enabled || decodeServer(t, rec.Body.String()).Transport != "sse" {
				t.Fatalf("patch %d %s", rec.Code, rec.Body)
			}
			if rec := rig.do(http.MethodDelete, base+"/"+s.ID, ""); rec.Code != http.StatusNoContent && rec.Code != 200 {
				t.Fatalf("delete %d %s", rec.Code, rec.Body)
			}
			if rec := rig.do(http.MethodGet, base+"/"+s.ID, ""); rec.Code != http.StatusNotFound {
				t.Fatalf("get after delete %d", rec.Code)
			}
			// The audit: the organization's set, set, delete; the instance's create, patch, delete.
			var got []string
			if tc.tier == MCPTierOrganization {
				for _, e := range rig.store.orgAudit {
					got = append(got, e.Kind+" "+e.Action+" "+e.Subject)
					if e.OrganizationID != rig.orgA {
						t.Errorf("audit in %v", e.OrganizationID)
					}
				}
				if len(rig.store.instAud) != 0 {
					t.Errorf("instance audit %v", rig.store.instAud)
				}
			} else {
				for _, e := range rig.store.instAud {
					got = append(got, e.Kind+" "+e.Action+" "+e.Subject)
				}
				if len(rig.store.orgAudit) != 0 {
					t.Errorf("organization audit %v", rig.store.orgAudit)
				}
			}
			want := []string{"mcp_server set wiki", "mcp_server set wiki", "mcp_server delete wiki"}
			if tc.tier == MCPTierInstall {
				want = []string{"mcp_server create wiki", "mcp_server patch wiki", "mcp_server delete wiki"}
			}
			if strings.Join(got, ";") != strings.Join(want, ";") {
				t.Errorf("audit %v, want %v", got, want)
			}
		})
	}
}

// One tier's rows are invisible and immutable through another's routes.
func TestTieredRegistryRealmsAreIsolated(t *testing.T) {
	rig := newTieredRig(t)
	create := func(path string) string {
		rec := rig.do(http.MethodPost, path, tierBody)
		if rec.Code != 201 {
			t.Fatalf("create %d %s", rec.Code, rec.Body)
		}
		return decodeServer(t, rec.Body.String()).ID
	}
	// The same name in two tiers is fine: the nearer one shadows.
	orgSrv := create(rig.orgPath(rig.orgA, ""))
	instSrv := create(AdminMCPServersPath)
	projSrv, _ := newUUID()
	rig.store.rows = append(rig.store.rows, sqlc.ProjectMcpServer{ID: projSrv, ProjectID: rig.projA, Name: "wiki", Url: "https://api.example.com/mcp", Transport: "http", AuthKind: "oauth", Enabled: true})
	otherOrgSrv, _ := newUUID()
	rig.store.rows = append(rig.store.rows, sqlc.ProjectMcpServer{ID: otherOrgSrv, OrganizationID: rig.orgB, Name: "wiki", Url: "https://api.example.com/mcp", Transport: "http", AuthKind: "oauth", Enabled: true})
	personal, _ := newUUID()
	rig.store.rows = append(rig.store.rows, sqlc.ProjectMcpServer{ID: personal, OwnerUserID: pgtype.Text{String: testSub, Valid: true}, Name: "my_wiki", Url: "https://api.example.com/mcp", Transport: "http", AuthKind: "oauth", Enabled: true})
	rig.authz.setScoped(rig.grants(uuidString(rig.orgA), orgMCPRead, orgMCPPatch, orgMCPDelete, instMCPRead, instMCPPatch, instMCPDelete))
	for _, id := range []string{uuidString(projSrv), uuidString(otherOrgSrv), uuidString(personal), instSrv} {
		for _, m := range []struct{ method, body string }{{http.MethodGet, ""}, {http.MethodPatch, `{"enabled":false}`}, {http.MethodDelete, ""}} {
			if rec := rig.do(m.method, rig.orgPath(rig.orgA, "/"+id), m.body); rec.Code != http.StatusNotFound {
				t.Errorf("%s org route of %s: %d %s, want 404", m.method, id, rec.Code, rec.Body)
			}
		}
	}
	for _, id := range []string{uuidString(projSrv), uuidString(otherOrgSrv), uuidString(personal), orgSrv} {
		for _, m := range []struct{ method, body string }{{http.MethodGet, ""}, {http.MethodPatch, `{"enabled":false}`}, {http.MethodDelete, ""}} {
			if rec := rig.do(m.method, AdminMCPServersPath+"/"+id, m.body); rec.Code != http.StatusNotFound {
				t.Errorf("%s install route of %s: %d %s, want 404", m.method, id, rec.Code, rec.Body)
			}
		}
	}
	if len(rig.store.rows) != 5 {
		t.Errorf("%d rows left, want 5: a cross-realm delete removed one", len(rig.store.rows))
	}
	for _, r := range rig.store.rows {
		if !r.Enabled && (r.ID == projSrv || r.ID == otherOrgSrv || r.ID == personal) {
			t.Errorf("a cross-realm patch changed %s", r.Name)
		}
	}
	// Lists show only their own realm.
	var list struct{ Servers []ProjectMCPServer }
	rec := rig.do(http.MethodGet, rig.orgPath(rig.orgA, ""), "")
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Servers) != 1 || list.Servers[0].ID != orgSrv || list.Servers[0].Tier != "organization" {
		t.Errorf("organization list %s", rec.Body)
	}
	rec = rig.do(http.MethodGet, AdminMCPServersPath, "")
	list.Servers = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Servers) != 1 || list.Servers[0].ID != instSrv || list.Servers[0].Tier != "install" {
		t.Errorf("install list %s", rec.Body)
	}
}

func TestTieredRegistryRefusals(t *testing.T) {
	rig := newTieredRig(t)
	for _, base := range []string{rig.orgPath(rig.orgA, ""), AdminMCPServersPath} {
		for name, body := range map[string]string{
			"personal prefix": `{"name":"my_wiki","url":"https://api.example.com/mcp"}`,
			"reserved":        `{"name":"huddle","url":"https://api.example.com/mcp"}`,
			"bad name":        `{"name":"Wiki","url":"https://api.example.com/mcp"}`,
			"private url":     `{"name":"wiki","url":"https://rebind.example.com/mcp"}`,
			"http url":        `{"name":"wiki","url":"http://api.example.com/mcp"}`,
			"header auth":     `{"name":"wiki","url":"https://api.example.com/mcp","auth_kind":"header"}`,
			"header fields":   `{"name":"wiki","url":"https://api.example.com/mcp","header_name":"X-Key"}`,
			"loopback none":   `{"name":"wiki","url":"https://api.example.com/mcp","auth_kind":"none","oauth_callback":"loopback"}`,
		} {
			if rec := rig.do(http.MethodPost, base, body); rec.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s at %s: %d %s, want 422", name, base, rec.Code, rec.Body)
			}
		}
		if rec := rig.do(http.MethodPost, base, tierBody); rec.Code != 201 {
			t.Fatalf("create %d", rec.Code)
		}
		if rec := rig.do(http.MethodPost, base, tierBody); rec.Code != http.StatusConflict {
			t.Errorf("duplicate at %s: %d, want 409", base, rec.Code)
		}
	}
	if n := len(rig.store.rows); n != 2 {
		t.Errorf("%d rows, want 2", n)
	}
	// A patch cannot turn a server into a header server without its header
	// and its value (tieredmcpserverheader_test.go has the rest).
	id := rig.store.rows[0].ID
	if rec := rig.do(http.MethodPatch, rig.orgPath(rig.orgA, "/"+uuidString(id)), `{"auth_kind":"header"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("patch to header: %d %s", rec.Code, rec.Body)
	}
	// The install organization is no organization to the handlers either.
	if rec := rig.do(http.MethodPost, "/api/v1/orgs/"+db.InstallOrganizationID+"/mcp-servers", tierBody); rec.Code != http.StatusNotFound {
		t.Errorf("install organization: %d, want 404", rec.Code)
	}
	const ghost = "00000000-0000-4000-8000-0000000000aa"
	rig.authz.setScoped(rig.grants(ghost, orgMCPRead))
	if rec := rig.do(http.MethodGet, "/api/v1/orgs/"+ghost+"/mcp-servers", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown organization: %d, want 404", rec.Code)
	}
}

// Who holds which permission: each route needs its own tier's verb.
func TestTieredRegistryPermissions(t *testing.T) {
	rig := newTieredRig(t)
	rig.grantAll()
	rec := rig.do(http.MethodPost, rig.orgPath(rig.orgA, ""), tierBody)
	orgID := decodeServer(t, rec.Body.String()).ID
	rec = rig.do(http.MethodPost, AdminMCPServersPath, tierBody)
	instID := decodeServer(t, rec.Body.String()).ID
	type call struct{ method, path, body string }
	orgCalls := map[Permission]call{
		orgMCPRead:   {http.MethodGet, rig.orgPath(rig.orgA, ""), ""},
		orgMCPCreate: {http.MethodPost, rig.orgPath(rig.orgA, ""), `{"name":"x","url":"https://api.example.com/mcp"}`},
		orgMCPPatch:  {http.MethodPatch, rig.orgPath(rig.orgA, "/"+orgID), `{"enabled":false}`},
		orgMCPDelete: {http.MethodDelete, rig.orgPath(rig.orgA, "/"+orgID), ""},
	}
	instCalls := map[Permission]call{
		instMCPRead:   {http.MethodGet, AdminMCPServersPath, ""},
		instMCPCreate: {http.MethodPost, AdminMCPServersPath, `{"name":"x","url":"https://api.example.com/mcp"}`},
		instMCPPatch:  {http.MethodPatch, AdminMCPServersPath + "/" + instID, `{"enabled":false}`},
		instMCPDelete: {http.MethodDelete, AdminMCPServersPath + "/" + instID, ""},
	}
	all := []Permission{orgMCPRead, orgMCPCreate, orgMCPPatch, orgMCPDelete, instMCPRead, instMCPCreate, instMCPPatch, instMCPDelete}
	for _, calls := range []map[Permission]call{orgCalls, instCalls} {
		for need, c := range calls {
			// Everything but this one permission: 403.
			var rest []Permission
			for _, p := range all {
				if p != need {
					rest = append(rest, p)
				}
			}
			rig.authz.setScoped(rig.grants(uuidString(rig.orgA), rest...))
			if rec := rig.do(c.method, c.path, c.body); rec.Code != http.StatusForbidden {
				t.Errorf("without %s: %s %s = %d, want 403", need.Resource+": "+Resource(need.Verb), c.method, c.path, rec.Code)
			}
			// Only this one: allowed.
			rig.authz.setScoped(rig.grants(uuidString(rig.orgA), need))
			if rec := rig.do(c.method, c.path, c.body); rec.Code >= 400 {
				t.Errorf("with only %s: %s %s = %d %s", need.Resource+": "+Resource(need.Verb), c.method, c.path, rec.Code, rec.Body)
			}
			rig.grantAll()
			if need.Verb == Delete { // put the deleted row back for the next call
				rig.store.rows = append(rig.store.rows, sqlc.ProjectMcpServer{ID: mustUUID(t, map[bool]string{true: orgID, false: instID}[strings.Contains(c.path, "/orgs/")]),
					OrganizationID: map[bool]pgtype.UUID{true: rig.orgA, false: {}}[strings.Contains(c.path, "/orgs/")], Name: "wiki", Url: "https://api.example.com/mcp", Transport: "http", AuthKind: "oauth", Enabled: true})
			}
		}
	}
	// Another organization's grant opens nothing in this one.
	rig.authz.setScoped(rig.grants(uuidString(rig.orgB), orgMCPRead, orgMCPCreate, orgMCPPatch, orgMCPDelete))
	for _, c := range orgCalls {
		if rec := rig.do(c.method, c.path, c.body); rec.Code != http.StatusForbidden {
			t.Errorf("another organization's grant: %s %s = %d, want 403", c.method, c.path, rec.Code)
		}
	}
	// Project permissions open neither tier.
	rig.authz.setScoped(map[string]bool{"|" + organizationDomainOf(uuidString(rig.orgA)) + "|ProjectMCPServers|Patch": true})
	for _, c := range append(valuesOf(orgCalls), valuesOf(instCalls)...) {
		if rec := rig.do(c.method, c.path, c.body); rec.Code != http.StatusForbidden {
			t.Errorf("a project permission: %s %s = %d, want 403", c.method, c.path, rec.Code)
		}
	}
}

func valuesOf[K comparable, V any](m map[K]V) []V {
	var out []V
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// A new url drops the connection and the always-allow rules of every project
// that used the server, but not of one with a nearer server of the same name;
// an unrelated patch drops nothing.
func TestTieredPatchAndDeleteDropRulesAcrossProjects(t *testing.T) {
	for _, tier := range []string{MCPTierOrganization, MCPTierInstall} {
		t.Run(tier, func(t *testing.T) {
			rig := newTieredRig(t)
			base := AdminMCPServersPath
			if tier == MCPTierOrganization {
				base = rig.orgPath(rig.orgA, "")
			}
			id := decodeServer(t, rig.do(http.MethodPost, base, tierBody).Body.String()).ID
			srv := mustUUID(t, id)
			// A second project of orgA, with its own server of the name.
			projA2, _ := newUUID()
			rig.store.projects[projA2] = rig.orgA
			own, _ := newUUID()
			rig.store.rows = append(rig.store.rows, sqlc.ProjectMcpServer{ID: own, ProjectID: projA2, Name: "wiki", Enabled: true})
			rule := func(p pgtype.UUID, tool string) sqlc.ProjectPermissionRule {
				return sqlc.ProjectPermissionRule{ProjectID: p, ToolName: tool}
			}
			rig.store.rules = []sqlc.ProjectPermissionRule{
				rule(rig.projA, "mcp__wiki__read"), rule(rig.projA, "mcp__wiki2__read"), rule(rig.projA, "mcp__other__read"),
				rule(rig.projB, "mcp__wiki__read"), rule(projA2, "mcp__wiki__read"),
			}
			rig.store.oauth[srv] = true
			// Enabled alone drops nothing.
			if rec := rig.do(http.MethodPatch, base+"/"+id, `{"enabled":false}`); rec.Code != 200 || len(rig.store.rules) != 5 || !rig.store.oauth[srv] || len(rig.revoked) != 0 {
				t.Fatalf("enabled patch %d: rules %d oauth %v revoked %d", rec.Code, len(rig.store.rules), rig.store.oauth[srv], len(rig.revoked))
			}
			// A new url drops the connection and the rules.
			rec := rig.do(http.MethodPatch, base+"/"+id, `{"url":"https://mcp.example.org/mcp"}`)
			if rec.Code != 200 {
				t.Fatalf("patch %d %s", rec.Code, rec.Body)
			}
			if rig.store.oauth[srv] || len(rig.revoked) != 1 || rig.revoked[0] != srv {
				t.Errorf("connection kept: oauth %v revoked %v", rig.store.oauth[srv], rig.revoked)
			}
			s := decodeServer(t, rec.Body.String())
			if s.Status != MCPStatusNeedsAuth || s.URL != "https://mcp.example.org/mcp" {
				t.Errorf("server %+v", s)
			}
			var left []string
			for _, r := range rig.store.rules {
				left = append(left, uuidString(r.ProjectID)[:4]+r.ToolName)
			}
			wantLeft := 4 // orgA: wiki dropped in projA; the other tier's projects below
			if tier == MCPTierInstall {
				wantLeft = 3 // projB's wiki rule goes too
			}
			if len(rig.store.rules) != wantLeft {
				t.Errorf("rules left %v, want %d", left, wantLeft)
			}
			for _, r := range rig.store.rules {
				if r.ProjectID == projA2 && r.ToolName == "mcp__wiki__read" {
					continue // kept: projA2 has its own wiki
				}
				if r.ToolName == "mcp__wiki__read" && r.ProjectID == rig.projB && tier == MCPTierOrganization {
					continue // kept: not orgA's project
				}
				if r.ToolName == "mcp__wiki__read" {
					t.Errorf("a wiki rule of %v survived", r.ProjectID)
				}
			}
			if len(rig.rules) == 0 {
				t.Error("no project was told its rules changed")
			}
			// Delete drops the rest, and the audit notes the count.
			rig.store.rules = append(rig.store.rules, rule(rig.projA, "mcp__wiki__x"))
			if rec := rig.do(http.MethodDelete, base+"/"+id, ""); rec.Code >= 300 {
				t.Fatalf("delete %d", rec.Code)
			}
			for _, r := range rig.store.rules {
				if r.ProjectID == rig.projA && strings.HasPrefix(r.ToolName, "mcp__wiki__") {
					t.Errorf("rule %s survived the delete", r.ToolName)
				}
			}
			if before := len(rig.rules); before < 2 {
				t.Errorf("only %d notices of changed rules after a patch and a delete", before)
			}
			if len(rig.revoked) != 2 {
				t.Errorf("delete revoked %d, want 2 in all", len(rig.revoked))
			}
			var subj string
			if tier == MCPTierOrganization {
				subj = rig.store.orgAudit[len(rig.store.orgAudit)-1].Subject
			} else {
				subj = rig.store.instAud[len(rig.store.instAud)-1].Subject
			}
			if !strings.Contains(subj, "dropped") {
				t.Errorf("delete audit subject %q does not note the dropped rules", subj)
			}
		})
	}
}

func TestMCPTierOf(t *testing.T) {
	id, _ := newUUID()
	for want, row := range map[string]sqlc.ProjectMcpServer{
		MCPTierProject:      {ProjectID: id},
		MCPTierOrganization: {OrganizationID: id},
		MCPTierPersonal:     {OwnerUserID: pgtype.Text{String: "u", Valid: true}},
		MCPTierInstall:      {},
	} {
		if got := mcpTierOf(row); got != want {
			t.Errorf("tier %s, want %s", got, want)
		}
	}
}

func TestMCPRealmPermissionAndScope(t *testing.T) {
	org, _ := newUUID()
	if p := organizationMCPRealm(org).permission(); p.Resource != OrganizationMCPServers || p.Verb != Patch {
		t.Errorf("%v", p)
	}
	if p := installMCPRealm().permission(); p.Resource != InstallMCPServers {
		t.Errorf("%v", p)
	}
	if p := projectMCPRealm(org).permission(); p.Resource != ProjectMCPServers {
		t.Errorf("%v", p)
	}
}

// The handler refuses a header server with no header or value whatever the
// schema let through, and the install organization's id as an organization.
func TestTieredHandlersRefuseWhatTheSchemaMightNot(t *testing.T) {
	rig := newTieredRig(t)
	ctx := noteRequestSession(t.Context(), &Session{UserID: testSub})
	in := &CreateInstallMCPServerInput{}
	in.Body.Name, in.Body.URL, in.Body.AuthKind = "wiki", "https://api.example.com/mcp", "header"
	if _, err := rig.api.CreateInstall(ctx, in); err == nil || !strings.Contains(err.Error(), "needs header_name") {
		t.Errorf("header create: %v", err)
	}
	if _, err := rig.api.CreateInstall(ctx, &CreateInstallMCPServerInput{Body: TieredMCPServerFields{Name: "wiki", URL: "https://api.example.com/mcp"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.PatchInstall(ctx, &PatchInstallMCPServerInput{ServerID: uuidString(rig.store.rows[0].ID), Body: TieredMCPServerPatch{AuthKind: ptr("header")}}); err == nil || !strings.Contains(err.Error(), "needs header_name") {
		t.Errorf("header patch: %v", err)
	}
	rig.store.orgs[mustUUID(t, db.InstallOrganizationID)] = true
	if _, err := rig.api.ListOrganization(ctx, &OrganizationMCPServersInput{OrgID: db.InstallOrganizationID}); err == nil {
		t.Error("the install organization listed as an organization")
	}
}

// An organization server that shadows the install's takes over its name: the
// always-allow rules of the organization's projects for the install server are
// dropped and those projects told; another organization's are not (IMM-2742).
func TestTieredCreateThatShadowsDropsTheFartherServersRules(t *testing.T) {
	rig := newTieredRig(t)
	if rec := rig.do(http.MethodPost, AdminMCPServersPath, tierBody); rec.Code != 201 {
		t.Fatalf("install create %d", rec.Code)
	}
	rule := func(p pgtype.UUID, tool string) sqlc.ProjectPermissionRule {
		return sqlc.ProjectPermissionRule{ProjectID: p, ToolName: tool}
	}
	rig.store.rules = []sqlc.ProjectPermissionRule{rule(rig.projA, "mcp__wiki__read"), rule(rig.projA, "mcp__notes__read"), rule(rig.projB, "mcp__wiki__read")}
	if rec := rig.do(http.MethodPost, rig.orgPath(rig.orgA, ""), tierBody); rec.Code != 201 {
		t.Fatalf("org create %d %s", rec.Code, rec.Body)
	}
	if len(rig.store.rules) != 2 || len(rig.rules) != 1 || rig.rules[0] != rig.projA {
		t.Errorf("rules %v told %v", rig.store.rules, rig.rules)
	}
	for _, r := range rig.store.rules {
		if r.ProjectID == rig.projA && r.ToolName == "mcp__wiki__read" {
			t.Error("the shadowed rule survived")
		}
	}
	if last := rig.store.orgAudit[len(rig.store.orgAudit)-1].Subject; !strings.Contains(last, "dropped 1") {
		t.Errorf("audit subject %q", last)
	}
	// Control: orgB has no install server of the name above it to shadow
	// unless the install one exists; with none, nothing is dropped.
	rig2 := newTieredRig(t)
	rig2.store.rules = []sqlc.ProjectPermissionRule{rule(rig2.projA, "mcp__wiki__read")}
	if rec := rig2.do(http.MethodPost, rig2.orgPath(rig2.orgA, ""), tierBody); rec.Code != 201 {
		t.Fatalf("create %d", rec.Code)
	}
	if len(rig2.store.rules) != 1 || len(rig2.rules) != 0 {
		t.Errorf("nothing shadowed, yet rules %v told %v", rig2.store.rules, rig2.rules)
	}
}

// The tiers' own always-allow rules for a server's tools go with the server
// (IMM-2906): an organization server that shadows the install's takes the
// organization's rules for the name, and the install's server going takes the
// install's rules and those of every organization without a server of that
// name of its own.
func TestTieredServerChangesDropTierPermissionRules(t *testing.T) {
	rig := newTieredRig(t)
	if rec := rig.do(http.MethodPost, AdminMCPServersPath, tierBody); rec.Code != 201 {
		t.Fatalf("install create %d", rec.Code)
	}
	var instID string
	for _, r := range rig.store.rows {
		instID = uuidString(r.ID)
	}
	org := func(o pgtype.UUID, tool string) sqlc.OrgPermissionRule {
		id, _ := newUUID()
		return sqlc.OrgPermissionRule{ID: id, OrganizationID: o, ToolName: tool, CreatedBy: "u"}
	}
	inst := func(tool string) sqlc.InstallPermissionRule {
		id, _ := newUUID()
		return sqlc.InstallPermissionRule{ID: id, ToolName: tool, CreatedBy: "u"}
	}
	rig.store.orgRules = []sqlc.OrgPermissionRule{org(rig.orgA, "mcp__wiki__read"), org(rig.orgA, "Read"), org(rig.orgB, "mcp__wiki__read")}
	rig.store.instRules = []sqlc.InstallPermissionRule{inst("mcp__wiki__read"), inst("mcp__notes__read")}
	left := func() (out []string) {
		for _, r := range rig.store.orgRules {
			out = append(out, uuidString(r.OrganizationID)[:4]+":"+r.ToolName)
		}
		for _, r := range rig.store.instRules {
			out = append(out, "install:"+r.ToolName)
		}
		return out
	}
	// Organization A registers its own wiki, shadowing the install's: its
	// rule for wiki tools went with the name; org B's and the install's stay.
	if rec := rig.do(http.MethodPost, rig.orgPath(rig.orgA, ""), tierBody); rec.Code != 201 {
		t.Fatalf("org create %d %s", rec.Code, rec.Body)
	}
	for _, r := range rig.store.orgRules {
		if r.OrganizationID == rig.orgA && r.ToolName == "mcp__wiki__read" {
			t.Errorf("org A's rule survived the shadowing server: %v", left())
		}
	}
	if len(rig.store.orgRules) != 2 || len(rig.store.instRules) != 2 {
		t.Fatalf("after shadowing: %v", left())
	}
	// The install's wiki goes: its rule, and org B's (which relied on it).
	rig.store.orgRules = append(rig.store.orgRules, org(rig.orgA, "mcp__wiki__read")) // org A has its own wiki: kept
	if rec := rig.do(http.MethodDelete, AdminMCPServersPath+"/"+instID, ""); rec.Code != 204 && rec.Code != 200 {
		t.Fatalf("install delete %d %s", rec.Code, rec.Body)
	}
	if got := strings.Join(left(), " "); strings.Contains(got, "install:mcp__wiki__read") || strings.Contains(got, uuidString(rig.orgB)[:4]+":mcp__wiki__read") {
		t.Errorf("rules for the deleted install server survived: %v", left())
	}
	var keptA, keptNotes bool
	for _, r := range rig.store.orgRules {
		keptA = keptA || (r.OrganizationID == rig.orgA && r.ToolName == "mcp__wiki__read")
	}
	for _, r := range rig.store.instRules {
		keptNotes = keptNotes || r.ToolName == "mcp__notes__read"
	}
	if !keptA || !keptNotes {
		t.Errorf("a rule that should stay was dropped: %v", left())
	}
	// Deleting org A's own wiki now takes org A's rule.
	var orgSrv string
	for _, r := range rig.store.rows {
		orgSrv = uuidString(r.ID)
	}
	if rec := rig.do(http.MethodDelete, rig.orgPath(rig.orgA, "/"+orgSrv), ""); rec.Code != 204 && rec.Code != 200 {
		t.Fatalf("org delete %d %s", rec.Code, rec.Body)
	}
	for _, r := range rig.store.orgRules {
		if r.ToolName == "mcp__wiki__read" {
			t.Errorf("org rule survived its server: %v", left())
		}
	}
}
