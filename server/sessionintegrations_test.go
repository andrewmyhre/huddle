package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/agentdocs"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
)

// IMM-3054: session.md lists every integration the launch has.

type fakeIntegrationQueries struct {
	mu      sync.Mutex
	orgs    []sqlc.OrganizationIntegration
	configs []string // kinds with a project config
	links   []string // kinds with a project link
	calls   int
}

func (q *fakeIntegrationQueries) ListOrganizationIntegrations(context.Context, pgtype.UUID) ([]sqlc.OrganizationIntegration, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.calls++
	return q.orgs, nil
}

func (q *fakeIntegrationQueries) ListProjectIntegrationConfigs(context.Context, pgtype.UUID) ([]sqlc.ListProjectIntegrationConfigsRow, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []sqlc.ListProjectIntegrationConfigsRow
	for _, k := range q.configs {
		out = append(out, sqlc.ListProjectIntegrationConfigsRow{IntegrationKind: k})
	}
	return out, nil
}

func (q *fakeIntegrationQueries) ListProjectIntegrationLinks(context.Context, pgtype.UUID) ([]sqlc.ListProjectIntegrationLinksRow, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []sqlc.ListProjectIntegrationLinksRow
	for _, k := range q.links {
		out = append(out, sqlc.ListProjectIntegrationLinksRow{IntegrationKind: k})
	}
	return out, nil
}

func orgRow(kind string, enabled bool) sqlc.OrganizationIntegration {
	return sqlc.OrganizationIntegration{Kind: kind, Enabled: enabled}
}

// projectKind is a kind with a project level and no describer.
type projectKind struct{ mounterStub }

func (*projectKind) Kind() string                  { return integrations.KindGoogle }
func (*projectKind) Display() integrations.Display { return integrations.Display{Name: "Google"} }
func (*projectKind) Levels() []integrations.Level {
	return []integrations.Level{integrations.LevelProject}
}
func (*projectKind) Schema(integrations.Level) json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}

func sessionIntegrationEnv(t *testing.T, rig *convAPIRig, n int) string {
	t.Helper()
	return sessionEnv(t, rig, n)
}

// An organization-enabled GitHub with linked repositories gets its line at
// create and again at resume; a disabled one gets none; no token value is in
// the file.
// Kills: skipping withIntegrations in create or resume (assertion on the
// section), ignoring Enabled (the disabled rig), the line lacking a repository
// or the clone path, a token value reaching the file.
func TestLaunchListsEnabledGitHubWithItsRepositories(t *testing.T) {
	t.Parallel()
	a := newAccessRig(t)
	iq := &fakeIntegrationQueries{orgs: []sqlc.OrganizationIntegration{orgRow(integrations.KindGitHub, true)}}
	rig := newConvAPIRig(t, nil)
	rig.api.WithGitHubAccess(a.acc)
	rig.api.WithSessionIntegrations(NewSessionIntegrations(registryOf(t, github.New()), iq, nil))
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d", rec.Code)
	}
	rig.waitTurns(t, c.ID, 2)
	for i := 0; i < 2; i++ {
		got := sessionIntegrationEnv(t, rig, i)
		for _, want := range []string{"\n## Integrations\n- GitHub: linked repositories: acme/api (/repos/api), acme/web (/repos/web).", "GH_TOKEN is set", "tools are not attached"} {
			if !strings.Contains(got, want) {
				t.Errorf("launch %d session.md lacks %q:\n%s", i, want, got)
			}
		}
		if tok := ghEnv(rig.launcher.all()[i]); tok == "" || strings.Contains(got, tok) {
			t.Errorf("launch %d: token %q missing from env, or its value is in session.md", i, tok)
		}
	}

	// Disabled for the organization: no section, though the repositories are linked.
	b := newAccessRig(t)
	off := &fakeIntegrationQueries{orgs: []sqlc.OrganizationIntegration{orgRow(integrations.KindGitHub, false)}}
	rig2 := newConvAPIRig(t, nil)
	rig2.api.WithGitHubAccess(b.acc)
	rig2.api.WithSessionIntegrations(NewSessionIntegrations(registryOf(t, github.New()), off, nil))
	c2 := rig2.create(t, "hi")
	rig2.waitTurns(t, c2.ID, 1)
	if got := sessionIntegrationEnv(t, rig2, 0); strings.Contains(got, "Integrations") {
		t.Errorf("a disabled integration is listed:\n%s", got)
	}
}

// A project-level kind counts only when the project configured or linked it,
// and a kind with no describer is listed as enabled; the mounts of a describer
// come from the launch.
// Kills: ignoring the project gate (not-configured case), reading only configs
// or only links, the generic fallback line changing.
func TestProjectLevelKindsNeedTheProjectsSetup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		configs, link []string
		want          bool
	}{
		{"neither", nil, nil, false},
		{"config", []string{integrations.KindGoogle}, nil, true},
		{"link", nil, []string{integrations.KindGoogle}, true},
		{"another kind's config", []string{integrations.KindSlack}, nil, false},
	} {
		iq := &fakeIntegrationQueries{orgs: []sqlc.OrganizationIntegration{orgRow(integrations.KindGoogle, true)}, configs: tc.configs, links: tc.link}
		s := NewSessionIntegrations(registryOf(t, &projectKind{}), iq, nil)
		got := integrationInputs{kinds: s.kinds(context.Background(), sqlc.Project{})}.facts(nil)
		if tc.want {
			if len(got) != 1 || got[0] != (agentdocs.IntegrationFact{Kind: "google", Name: "Google", Line: "enabled"}) {
				t.Errorf("%s: facts = %+v, want Google enabled", tc.name, got)
			}
		} else if len(got) != 0 {
			t.Errorf("%s: facts = %+v, want none", tc.name, got)
		}
	}
}

// A live MCP change keeps the section and updates the GitHub tools line.
// Kills: refresh dropping Integrations, not recomputing them from the new MCP
// list (the tools stay "not attached").
func TestRefreshKeepsTheIntegrationsSection(t *testing.T) {
	t.Parallel()
	s := &ctxSession{}
	in := integrationInputsOf(labPlan{integrations: []integrations.Integration{github.New()}})
	in.launch.Repositories = []integrations.SessionRepository{{Name: "acme/api", Path: "/repos/api"}}
	f := agentdocs.SessionFacts{Project: "P", SessionID: "s1", Integrations: in.facts(nil)}
	r := &sessionRun{session: s, facts: f, factsDoc: agentdocs.RenderSession(f), integ: in}
	if err := r.setSessionMCP(context.Background(), []string{"huddle_github"}); err != nil {
		t.Fatal(err)
	}
	if len(s.docs) != 1 {
		t.Fatalf("sent %d documents", len(s.docs))
	}
	got := s.docs[0]
	if !strings.Contains(got, "## Integrations\n- GitHub: linked repositories: acme/api (/repos/api)") || !strings.Contains(got, "mcp__huddle_github__* tools (pull requests, issues, checks) are attached") {
		t.Errorf("refreshed session.md:\n%s", got)
	}
	// An unrelated refresh keeps it too.
	if err := r.setSessionNetwork(context.Background(), nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.docs[1], "## Integrations") {
		t.Errorf("a network refresh dropped the section:\n%s", s.docs[1])
	}
}

// The launch's volume mounts reach a describer, and the token's value never
// does: the inputs hold its presence only.
// Kills: not copying p.mounts, putting the token in the inputs.
func TestIntegrationInputsCarryMountsAndTokenPresenceOnly(t *testing.T) {
	t.Parallel()
	p := labPlan{mounts: mountsOf("data"), github: gitHubLaunch{token: "ghs_secretvalue", clones: repoClones([]string{"acme/api"})}}
	in := integrationInputsOf(p)
	if len(in.launch.Mounts) != 1 || in.launch.Mounts[0].Path != "/mnt/data" || !in.launch.GitHubToken {
		t.Errorf("inputs = %+v", in.launch)
	}
	if b, _ := json.Marshal(in.launch); strings.Contains(string(b), "ghs_secretvalue") {
		t.Error("the inputs carry the token value")
	}
}
