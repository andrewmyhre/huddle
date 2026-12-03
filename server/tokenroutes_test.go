package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db"
)

// These tests cover the routes IMM-2841 opens to organization and install
// tokens (epic IMM-2836), over the real guard and the real role definitions.
// The guard-level table runs a stub handler; the handler tests below run the
// real Activity handlers over the in-memory session store.

const activityRefusal = " does not have AgentConversations: Read here"

// customOrg is a Custom organization token set.
func customOrg(perms ...string) []string { return perms }

// GET /orgs is the organization token's own organization and nothing more:
// every preset and a Custom set reach it; a project token and an install
// token, whatever it holds, are refused with the text naming its kind.
func TestOrganizationsListScopes(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	allowed := map[string]string{
		"agent client":         rig.mintOrg(t, scopeOrgA, "o-ac", db.AgentClientRole, nil, scopeCreator),
		"project agent client": rig.mintOrg(t, scopeOrgA, "o-pac", db.ProjectAgentClientRole, nil, scopeCreator),
		"files writer":         rig.mintOrg(t, scopeOrgA, "o-fw", db.ProjectFilesWriterRole, nil, scopeCreator),
		"custom":               rig.mintOrg(t, scopeOrgA, "o-cu", "", customOrg("Projects: Read"), scopeCreator),
	}
	for name, tok := range allowed {
		if code, body := rig.get(tok, http.MethodGet, OrganizationsPath); code != http.StatusOK {
			t.Errorf("%s organization token on GET /orgs = %d, want 200: %s", name, code, body)
		}
	}
	refused := map[string]struct{ tok, kind string }{
		"project token":  {rig.mintProject(t, scopeA1, "p-ac", db.AgentClientRole), "a project token"},
		"project (pac)":  {rig.mintProject(t, scopeA1, "p-pac", db.ProjectAgentClientRole), "a project token"},
		"install, reads": {rig.mintInstall(t, "i-all", installReads, scopeCreator), "an install token"},
	}
	for name, c := range refused {
		code, body := rig.get(c.tok, http.MethodGet, OrganizationsPath)
		if code != http.StatusForbidden || !strings.Contains(body, c.kind+" does not have") {
			t.Errorf("%s on GET /orgs = %d %s, want 403 naming %q", name, code, body, c.kind)
		}
	}
}

// GET /activity admits an organization token holding AgentConversations: Read
// and no one else: the Agent Client preset holds only ReadOwn, so is refused
// in words naming the permission; a project token and an install token are
// refused by scope whatever they hold.
func TestActivityListScopes(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	for name, tok := range map[string]string{
		"project agent client": rig.mintOrg(t, scopeOrgA, "a-pac", db.ProjectAgentClientRole, nil, scopeCreator),
		"custom with read":     rig.mintOrg(t, scopeOrgA, "a-cu", "", customOrg("AgentConversations: Read"), scopeCreator),
	} {
		if code, body := rig.get(tok, http.MethodGet, ActivityPath); code != http.StatusOK {
			t.Errorf("%s on GET /activity = %d, want 200: %s", name, code, body)
		}
	}
	var texts []string
	for name, tok := range map[string]string{
		"agent client (ReadOwn only)": rig.mintOrg(t, scopeOrgA, "a-ac", db.AgentClientRole, nil, scopeCreator),
		"files writer":                rig.mintOrg(t, scopeOrgA, "a-fw", db.ProjectFilesWriterRole, nil, scopeCreator),
		"custom without read":         rig.mintOrg(t, scopeOrgA, "a-cu2", "", customOrg("AgentConversations: ReadOwn", "Projects: Read"), scopeCreator),
		"custom with only create":     rig.mintOrg(t, scopeOrgA, "a-cu3", "", customOrg("AgentConversations: Create"), scopeCreator),
	} {
		code, body := rig.get(tok, http.MethodGet, ActivityPath)
		if code != http.StatusForbidden || !strings.Contains(body, "an organization token"+activityRefusal) {
			t.Errorf("%s on GET /activity = %d %s, want 403 naming AgentConversations: Read", name, code, body)
		}
		texts = append(texts, body)
	}
	for _, b := range texts[1:] {
		if b != texts[0] {
			t.Errorf("refusal texts differ:\n%s\n%s", texts[0], b)
		}
	}
	for name, c := range map[string]struct{ tok, kind string }{
		"project token (pac)": {rig.mintProject(t, scopeA1, "ap-pac", db.ProjectAgentClientRole), "a project token"},
		"project token (ac)":  {rig.mintProject(t, scopeA1, "ap-ac", db.AgentClientRole), "a project token"},
		"install, all reads":  {rig.mintInstall(t, "ai-all", installReads, scopeCreator), "an install token"},
	} {
		code, body := rig.get(c.tok, http.MethodGet, ActivityPath)
		if code != http.StatusForbidden || !strings.Contains(body, c.kind+" does not have") {
			t.Errorf("%s on GET /activity = %d %s, want 403 naming %q", name, code, body, c.kind)
		}
	}
}

// POST /orgs/{orgID}/projects, as the guard decides it: a Custom organization
// token with Projects: Create passes in its own organization; a preset, a
// Custom set without it, another organization's token (the refusal reads the
// same whether the organization exists or not), a project token and an
// install token do not.
func TestOrganizationProjectCreateScopes(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	path := func(org string) string { return "/api/v1/orgs/" + org + "/probe/org-projects-create" }
	creator := rig.mintOrg(t, scopeOrgA, "c-ok", "", customOrg("Projects: Create", "Projects: Read"), scopeCreator)
	if code, body := rig.get(creator, http.MethodPost, path(scopeOrgA)); code != http.StatusOK {
		t.Fatalf("custom token with Projects: Create in its own organization = %d: %s", code, body)
	}
	var refusals []string
	for name, c := range map[string]struct{ tok, org string }{
		"custom of org B in org A":    {rig.mintOrg(t, scopeOrgB, "c-b", "", customOrg("Projects: Create"), scopeCreator), scopeOrgA},
		"custom of org A in org B":    {creator, scopeOrgB},
		"custom of org A in no org":   {creator, scopeGhost},
		"custom without create":       {rig.mintOrg(t, scopeOrgA, "c-rd", "", customOrg("Projects: Read"), scopeCreator), scopeOrgA},
		"project agent client preset": {rig.mintOrg(t, scopeOrgA, "c-pac", db.ProjectAgentClientRole, nil, scopeCreator), scopeOrgA},
		"project token":               {rig.mintProject(t, scopeA1, "c-p", db.AgentClientRole), scopeOrgA},
		"install token, all reads":    {rig.mintInstall(t, "c-i", installReads, scopeCreator), scopeOrgA},
	} {
		code, body := rig.get(c.tok, http.MethodPost, path(c.org))
		if code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403: %s", name, code, body)
			continue
		}
		if strings.HasPrefix(name, "custom of org") {
			refusals = append(refusals, body)
		}
	}
	for _, b := range refusals[1:] {
		if b != refusals[0] {
			t.Errorf("another organization's, and a missing organization's, refusals differ:\n%s\n%s", refusals[0], b)
		}
	}
}

// mintOrgToken mints an organization token into the activity rig's store.
func (rig *activityRig) mintOrgToken(t *testing.T, org, name, role string, perms []string) string {
	t.Helper()
	secret, _, err := db.MintTokenWith(context.Background(), rig.tokens, db.OrganizationTokenTarget(mustUUID(t, org)), name, role, perms, testSub, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

func (rig *activityRig) mintInstallToken(t *testing.T, name string, perms []string) string {
	t.Helper()
	now := time.Now()
	secret, _, err := db.MintTokenWith(context.Background(), rig.tokens, db.InstallTokenTarget(), name, "", perms, testSub, now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// An organization token lists the live sessions of its own organization's
// projects and no other's, whatever organization_id, project_id or
// session_id it asks for, and the query it runs carries its organization and
// no wider scope.
func TestActivityForAnOrganizationToken(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	mine := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	theirs := rig.stored(t, rig.other, SessionRunning, "m", activityT0.Add(time.Minute))
	tok := rig.mintOrgToken(t, rig.orgA, "dash", db.ProjectAgentClientRole, nil)

	get := func(query string) []ActivitySession {
		t.Helper()
		rec := rig.doBearer(t, "Bearer "+tok, false, http.MethodGet, ActivityPath+query, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s%s = %d: %s", ActivityPath, query, rec.Code, rec.Body)
		}
		var out ListActivityOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		return out.Body.Sessions
	}
	if got := sessionIDs(get("")); len(got) != 1 || got[0] != mine {
		t.Fatalf("sessions = %v, want only %s (the other organization's %s is not its)", got, mine, theirs)
	}
	params := rig.db.lastActivity(t)
	if params.AllProjects || len(params.ReadableProjectIds) != 0 || len(params.ReadableOrganizationIds) != 1 || uuidString(params.ReadableOrganizationIds[0]) != rig.orgA {
		t.Errorf("query scope = all %v orgs %v projects %v, want only organization %s", params.AllProjects, params.ReadableOrganizationIds, params.ReadableProjectIds, rig.orgA)
	}
	if want := "token:org:" + rig.orgA + ":dash"; params.Viewer != want {
		t.Errorf("viewer = %q, want the token's actor %q", params.Viewer, want)
	}
	// Asking for the other organization, or its project or session, narrows
	// to nothing; it never widens.
	for _, q := range []string{"?organization_id=" + rig.orgB, "?project_id=" + rig.other, "?session_id=" + theirs} {
		if got := get(q); len(got) != 0 {
			t.Errorf("GET %s lists %v, want nothing", q, sessionIDs(got))
		}
	}
	// The token reads the same listing as the user does in its organization.
	if got := sessionIDs(rig.list(t, "?organization_id="+rig.orgA)); len(got) != 1 || got[0] != mine {
		t.Errorf("control: user lists %v in organization A, want %s", got, mine)
	}
}

// An install token reads the Activity counts as the Admin does: every
// organization, with no organization read in full. It is refused the session
// listing, and an organization token (which reaches no global route) and a
// project token are refused the counts.
func TestActivityCountsForAnInstallToken(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	rig.stored(t, rig.other, SessionRunning, "m", activityT0)
	rig.grantCounts(t, false)
	install := rig.mintInstallToken(t, "ops", []string{"ActivityCounts: Read"})
	rec := rig.doBearer(t, "Bearer "+install, false, http.MethodGet, ActivityCountsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("install token on the counts = %d: %s", rec.Code, rec.Body)
	}
	var out ActivityCountsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	counts := byOrg(out)
	if len(counts) != 2 || counts["org-a"].Running != 1 || counts["org-b"].Running != 1 {
		t.Errorf("counts = %v, want org-a and org-b with one running each", counts)
	}
	rig.db.mu.Lock()
	last := rig.db.counted[len(rig.db.counted)-1]
	rig.db.mu.Unlock()
	if last.AllProjects || len(last.ReadableOrganizationIds) != 0 || len(last.ReadableProjectIds) != 0 {
		t.Errorf("counts query scope = %+v, want nothing read in full", last)
	}
	// Control: the same set in an organization token is refused (no global
	// route), as are the listing and a project token.
	for name, c := range map[string]struct{ path, secret string }{
		"install token, session listing":   {ActivityPath, install},
		"organization token, counts":       {ActivityCountsPath, rig.mintOrgToken(t, rig.orgA, "o", db.ProjectAgentClientRole, nil)},
		"project token, counts":            {ActivityCountsPath, rig.mintRole(t, rig.project, "p", db.ProjectAgentClientRole)},
		"install token without the counts": {ActivityCountsPath, rig.mintInstallToken(t, "users-only", []string{"Users: Read"})},
	} {
		if rec := rig.doBearer(t, "Bearer "+c.secret, false, http.MethodGet, c.path, ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403: %s", name, rec.Code, rec.Body)
		}
	}
}
