package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/agentdocs"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// baseInstructions is what a launch with no organization or project text
// hands the harness: the fixed line, then the Huddle context.
const baseInstructions = senderPrefixNote + "\n\n" + agentdocs.Context

// Every launch carries the Huddle context, whatever text the organization
// and project add, and they cannot remove it.
func TestComposeAlwaysCarriesTheHuddleContext(t *testing.T) {
	t.Parallel()
	for _, c := range [][2]string{{"", ""}, {"o", ""}, {"", "p"}, {"o", "p"}} {
		got := composeAgentInstructions(c[0], c[1])
		if !strings.Contains(got, agentdocs.Context) {
			t.Errorf("composeAgentInstructions(%q, %q) lacks the context", c[0], c[1])
		}
		if i, j := strings.Index(got, agentdocs.Context), strings.Index(got, "# Organization instructions"); j >= 0 && i > j {
			t.Error("the context comes after the organization's text")
		}
	}
}

// sessionEnv is the session.md the n-th launch of the rig was handed.
func sessionEnv(t *testing.T, rig *convAPIRig, n int) string {
	t.Helper()
	s := rig.launcher.all()
	if len(s) <= n {
		t.Fatalf("only %d launches", len(s))
	}
	return s[n].spec.Env[SessionContextEnv]
}

// TestSessionLaunchGetsSessionContext: session.md says what the launch
// listed (MCP names, egress rules, internet switch, secret names), taken from
// the same plan values as the pod's spec, and a resume renders it again from
// what is stored then.
func TestSessionLaunchGetsSessionContext(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	names := []string{"docs", "Bad Name", "monarch"}
	rig.api.WithMCPServers(func(context.Context, pgtype.UUID) ([]string, error) { return names, nil })
	res := &egressResolver{rules: []runtime.ServiceEndpoint{tvEndpoint(), {Namespace: "media", Whole: true}}}
	rig.api.WithProjectEgress(res.resolve)
	rig.api.WithInternetEgress((&internetReader{on: true}).read)
	rig.api.WithProjectSecrets((&secretOpener{env: map[string]string{"TV_URL": secretValue, "MOVIES_KEY": "movies-0123456789"}}).open)

	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	got := sessionEnv(t, rig, 0)
	for _, want := range []string{
		"- Project: P0. Session id: " + c.ID + ".",
		"mcp__docs__*, mcp__monarch__*",
		"- Internet: on",
		"namespace media (all ports)",
		"service app.kubernetes.io/name=tv in namespace media port 8989",
		"MOVIES_KEY, TV_URL",
		"Kubernetes access: none.",
		"Custom network rules: none.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("session.md lacks %q:\n%s", want, got)
		}
	}
	// It agrees with the pod: the MCP names it lists are the launch's env.
	if env := rig.launcher.all()[0].spec.Env[MCPServersEnv]; env != "docs,monarch" {
		t.Errorf("launch MCP env = %q", env)
	}
	if strings.Contains(got, "Bad Name") {
		t.Error("session.md lists a server the launch dropped")
	}

	// Stored state changes; a resume renders the new state.
	rig.endIdle(t, c.ID, 0)
	names = []string{"docs"}
	res.set([]runtime.ServiceEndpoint{{Cluster: true, Except: []string{"kube-system"}}}, nil, nil)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d", rec.Code)
	}
	rig.waitTurns(t, c.ID, 2)
	got = sessionEnv(t, rig, 1)
	if strings.Contains(got, "monarch") || !strings.Contains(got, "whole cluster except 1 protected namespaces") || strings.Contains(got, "tv") {
		t.Errorf("a resume did not re-render:\n%s", got)
	}
}

// The file holds names, never values: no project secret value and no
// provider credential in the env the launch built appears in it.
func TestSessionContextHoldsNoSecretValue(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithProjectSecrets((&secretOpener{env: map[string]string{"TV_URL": secretValue, "MOVIES_KEY": "movies-0123456789"}}).open)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	got := sessionEnv(t, rig, 0)
	if !strings.Contains(got, "TV_URL") {
		t.Fatalf("control: the name is missing:\n%s", got)
	}
	for k, v := range rig.launcher.all()[0].spec.Env {
		if k == SessionContextEnv || k == SessionIDEnv || len(v) < 8 {
			continue
		}
		if strings.Contains(got, v) {
			t.Errorf("session.md carries the value of %s", k)
		}
	}
}

// A launch that withholds MCP (an unattended session lists none) says none.
func TestSessionContextUnattendedWithholdsMCP(t *testing.T) {
	t.Parallel()
	f := sessionFacts(labPlan{projectName: "P"}, "id1", true, nil, nil)
	got := agentdocs.RenderSession(f)
	for _, want := range []string{"MCP servers attached: none. Personal servers: not attached.", "unattended", "Internet: off", "Secrets as env vars (names only): none"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

// Two sessions of two projects get different files: nothing is shared.
func TestSessionContextIsPerSession(t *testing.T) {
	t.Parallel()
	a := agentdocs.RenderSession(sessionFacts(labPlan{projectName: "A"}, "s1", false, []string{"docs"}, []string{"K1"}))
	b := agentdocs.RenderSession(sessionFacts(labPlan{projectName: "B"}, "s2", false, nil, nil))
	if a == b || strings.Contains(b, "docs") || strings.Contains(b, "K1") || strings.Contains(b, "s1") {
		t.Errorf("one session's file leaks into another's:\n%s\n---\n%s", a, b)
	}
}

// The Kubernetes and custom network lines come from the plan, not from fixed
// text: what the plan holds is what session.md says.
func TestSessionContextRendersPlanKubeAndNetworkRules(t *testing.T) {
	t.Parallel()
	p := labPlan{projectName: "P", kubeAccess: "system:serviceaccount:agents:proj-1",
		serviceEgress: []runtime.ServiceEndpoint{{CIDR: "192.168.77.20/32", Protocol: "tcp", Ports: []int32{445, 139}}, tvEndpoint()}}
	got := agentdocs.RenderSession(sessionFacts(p, "id1", false, nil, nil))
	for _, want := range []string{"Kubernetes access: you run in a pod as system:serviceaccount:agents:proj-1.", "Custom network rules: 192.168.77.20/32 tcp port 445,139.", "service app.kubernetes.io/name=tv in namespace media port 8989"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

// launchSession passes the session row's unattended flag to session.md: an
// unattended row says so, an attended one does not.
func TestLaunchSessionContextCarriesRowUnattended(t *testing.T) {
	t.Parallel()
	for _, unattended := range []bool{true, false} {
		rig := newConvRig(t, &sessionPlan{})
		rig.launcher.caps = unattendedCaps()
		rig.startUnattended(t, unattended, "hello", nil)
		rig.waitCompleted(t, 1)
		got := rig.launcher.sessions[0].spec.Env[SessionContextEnv]
		if got == "" {
			t.Fatalf("unattended=%v: no session.md in the env", unattended)
		}
		if has := strings.Contains(got, "Approvals: unattended"); has != unattended {
			t.Errorf("unattended=%v but session.md says:\n%s", unattended, got)
		}
	}
}

// Personal servers show in session.md only when the launch attached them
// (mcpOwner set), and a my_ name without an owner is not called personal.
func TestSessionContextPersonalMCP(t *testing.T) {
	t.Parallel()
	mcp := []string{"docs", "my_gmail"}
	got := agentdocs.RenderSession(sessionFacts(labPlan{projectName: "P", mcpOwner: "u1"}, "id1", false, mcp, nil))
	if !strings.Contains(got, "Personal servers: my_gmail.") {
		t.Errorf("attached personal server missing:\n%s", got)
	}
	got = agentdocs.RenderSession(sessionFacts(labPlan{projectName: "P"}, "id1", false, []string{"docs"}, nil))
	if !strings.Contains(got, "Personal servers: not attached.") {
		t.Errorf("want not attached:\n%s", got)
	}
}

// session.md's link line names the launch's project slug and organization
// slug, the same values the project page resolves (IMM-2779).
func TestSessionContextLinksFiles(t *testing.T) {
	t.Parallel()
	got := agentdocs.RenderSession(sessionFacts(labPlan{projectName: "Research", projectSlug: "research", orgSlug: "acme"}, "id1", false, nil, nil))
	if !strings.Contains(got, "- Link to files: /projects/research?tab=files&org=acme. ") {
		t.Errorf("session.md lacks the link to files:\n%s", got)
	}
	if strings.Contains(got, "/projects/Research") {
		t.Error("the link uses the project name, not its slug")
	}
}

// The launch reads the project's slug and its organization's slug from the
// store, so the link in a real session's session.md is the one the page serves.
func TestSessionContextLinksFilesFromTheStore(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	orgID, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.db.orgs = map[pgtype.UUID]sqlc.Organization{orgID: {ID: orgID, Slug: "acme"}}
	for id, p := range rig.db.projects {
		if uuidString(id) == rig.project {
			p.Slug, p.OrganizationID = "research", orgID
			rig.db.projects[id] = p
		}
	}
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	const link = "- Link to files: /projects/research?tab=files&org=acme. "
	got := sessionEnv(t, rig, 0)
	if !strings.Contains(got, link) {
		t.Errorf("session.md lacks the stored slugs:\n%s", got)
	}
	// A resume renders the same link from the stored rows.
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d", rec.Code)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := sessionEnv(t, rig, 1); !strings.Contains(got, link) {
		t.Errorf("a resume lacks the link to files:\n%s", got)
	}
}

// A launch that clones repositories tells the agent its /repos is its own
// (IMM-3099); one with no clones says nothing about isolation.
// Kills: not copying p.github.clones into the facts.
func TestSessionFactsCarryTheClonedRepositories(t *testing.T) {
	t.Parallel()
	f := sessionFacts(labPlan{projectName: "P", github: gitHubLaunch{clones: repoClones([]string{"acme/api"})}}, "id1", false, nil, nil)
	if len(f.Repos) != 1 || f.Repos[0] != "/repos/api" {
		t.Fatalf("Repos = %v, want [/repos/api]", f.Repos)
	}
	if !strings.Contains(agentdocs.RenderSession(f), "## Isolation") {
		t.Error("session.md has no Isolation section for a launch that clones")
	}
	if f := sessionFacts(labPlan{projectName: "P"}, "id1", false, nil, nil); len(f.Repos) != 0 {
		t.Errorf("Repos = %v with no clones", f.Repos)
	}
}
