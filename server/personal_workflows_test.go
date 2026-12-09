package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db"
)

// IMM-3079: the two workflow scopes. The scope-to-route map is pinned in
// personal_test.go (TestPersonalTokenReachFollowsItsScopes) and over the real
// router in cmd/huddle-go (token-reach.golden). These tests pin the other two
// halves: the user's own role still decides, and the handlers' own token
// refusals let a personal token through while a project, organization or
// install token stays refused.

func persCall(rig *persRig, secret, method, pattern string) int {
	return serveJSON(rig.h, method, persPath(pattern, persProjA), "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }).Code
}

// A token with the scope reaches a workflow route when its user holds the
// role (the Owner of org A), is 403 without the scope, and is 403 when the
// user lacks the role even though the token has the scope. An Organization
// Manager reads workflows but cannot create one, and is bound to no project
// run permission it was not given.
// Kills: a gate that skipped the user's own check for the workflow scopes
// (assertion: the unbound user's 200), a scope that opens the other scope's
// routes (assertion: the 403s).
func TestPersonalWorkflowScopesAreDecidedByTheUsersRole(t *testing.T) {
	t.Parallel()
	rig := newPersRig(t)
	const manager = "org-manager"
	if _, err := rig.e.AddGroupingPolicy(manager, db.OrganizationManagerRole, orgDomain(t, persOrgA)); err != nil {
		t.Fatal(err)
	}
	owner := rig.mint(t, persUser, "owner-manage", []string{db.PersonalScopeManageWorkflows}, time.Hour)
	ownerRun := rig.mint(t, persUser, "owner-run", []string{db.PersonalScopeRunWorkflows}, time.Hour)
	ownerRead := rig.mint(t, persUser, "owner-read", []string{db.PersonalScopeReadSessions}, time.Hour)
	mgr := rig.mint(t, manager, "mgr-manage", []string{db.PersonalScopeManageWorkflows}, time.Hour)
	stranger := rig.mint(t, persOther, "stranger", db.PersonalTokenScopes(), time.Hour)

	for _, c := range []struct {
		name           string
		secret, method string
		path           string
		want           int
	}{
		{"owner with manage lists workflows", owner, http.MethodGet, OrganizationWorkflowsPath, http.StatusOK},
		{"owner with manage creates a workflow", owner, http.MethodPost, OrganizationWorkflowsPath, http.StatusOK},
		{"owner with manage deletes a workflow", owner, http.MethodDelete, OrganizationWorkflowPath, http.StatusOK},
		{"owner with manage reads the step options", owner, http.MethodGet, WorkflowStepOptionsPath, http.StatusOK},
		{"owner with run lists project workflows", ownerRun, http.MethodGet, ProjectWorkflowsPath, http.StatusOK},
		{"owner with run starts a run", ownerRun, http.MethodPost, ProjectWorkflowRunsPath, http.StatusOK},
		{"owner with run cancels a run", ownerRun, http.MethodPost, ProjectWorkflowRunCancelPath, http.StatusOK},
		{"owner with run reads a run", ownerRun, http.MethodGet, ProjectWorkflowRunPath, http.StatusOK},
		// No scope: 403 although the user holds every role.
		{"owner without any workflow scope lists workflows", ownerRead, http.MethodGet, OrganizationWorkflowsPath, http.StatusForbidden},
		{"owner without any workflow scope starts a run", ownerRead, http.MethodPost, ProjectWorkflowRunsPath, http.StatusForbidden},
		{"manage does not open runs", owner, http.MethodPost, ProjectWorkflowRunsPath, http.StatusForbidden},
		{"run does not open workflow writes", ownerRun, http.MethodPost, OrganizationWorkflowsPath, http.StatusForbidden},
		{"run does not open workflow reads", ownerRun, http.MethodGet, OrganizationWorkflowsPath, http.StatusForbidden},
		// The scope without the role.
		{"org manager with manage may read workflows", mgr, http.MethodGet, OrganizationWorkflowsPath, http.StatusOK},
		{"org manager with manage may not create one", mgr, http.MethodPost, OrganizationWorkflowsPath, http.StatusForbidden},
		{"org manager with manage may not delete one", mgr, http.MethodDelete, OrganizationWorkflowPath, http.StatusForbidden},
		{"unbound user with every scope may not list workflows", stranger, http.MethodGet, OrganizationWorkflowsPath, http.StatusForbidden},
		{"unbound user with every scope may not start a run", stranger, http.MethodPost, ProjectWorkflowRunsPath, http.StatusForbidden},
	} {
		if got := persCall(rig, c.secret, c.method, c.path); got != c.want {
			t.Errorf("%s: %s %s = %d, want %d", c.name, c.method, c.path, got, c.want)
		}
	}
}

// The handlers' refusals: a project, organization or install token is 403
// from every workflow and run handler, and a personal token is not (it gets
// past the refusal, to the work or to a store error). The run is the user's.
// Kills: a refuseToken that also refused a personal token (assertion: 403),
// one that stopped refusing a token (assertion: 200 or 500).
func TestWorkflowHandlersLetAPersonalTokenPastTheTokenRefusal(t *testing.T) {
	t.Parallel()
	api := NewWorkflowRunAPI(nil, nil)
	api.store = brokenRunStore{}
	const proj = "a0000000-0000-4000-8000-000000000001"
	user := &Session{UserID: testSub}
	personal := noteRequestSession(context.WithValue(context.Background(), personalTokenKey{}, &PersonalToken{ID: "p1", Name: "agent", User: testSub, Scopes: []string{db.PersonalScopeRunWorkflows}}), user)
	tokens := map[string]context.Context{}
	for name, tok := range map[string]*Token{
		"project":      {ID: "t1", Name: "bot", ProjectID: "p1"},
		"organization": {ID: "t2", Name: "bot", OrganizationID: "o1"},
		"install":      {ID: "t3", Name: "bot"},
	} {
		tokens[name] = noteRequestSession(context.WithValue(context.Background(), tokenKey{}, tok), user)
	}
	calls := map[string]func(ctx context.Context) error{
		"list": func(ctx context.Context) error {
			_, err := api.List(ctx, &WorkflowRunsInput{ProjectID: proj})
			return err
		},
		"get": func(ctx context.Context) error {
			_, err := api.Get(ctx, &WorkflowRunInput{ProjectID: proj, RunID: proj})
			return err
		},
		"list workflows": func(ctx context.Context) error {
			_, err := api.ListWorkflows(ctx, &ListProjectWorkflowsInput{ProjectID: proj})
			return err
		},
		"start": func(ctx context.Context) error {
			in := &StartWorkflowRunInput{ProjectID: proj}
			in.Body.WorkflowID = proj
			_, err := api.Start(ctx, in)
			return err
		},
		"cancel": func(ctx context.Context) error {
			_, err := api.Cancel(ctx, &WorkflowRunInput{ProjectID: proj, RunID: proj})
			return err
		},
	}
	for name, call := range calls {
		if got := wrStatus(call(personal)); got == http.StatusForbidden {
			t.Errorf("%s with a personal token was refused (403)", name)
		}
		for kind, ctx := range tokens {
			if got := wrStatus(call(ctx)); got != http.StatusForbidden {
				t.Errorf("%s with a %s token = %d, want 403", name, kind, got)
			}
		}
	}
	// Organization workflow routes: the actor helper that every write goes
	// through names the user for a personal token and refuses the others.
	if actor, err := workflowActor(personal, "create workflows"); err != nil || actor != testSub {
		t.Errorf("workflowActor(personal) = %q, %v, want %q", actor, err, testSub)
	}
	for kind, ctx := range tokens {
		if _, err := workflowActor(ctx, "create workflows"); wrStatus(err) != http.StatusForbidden {
			t.Errorf("workflowActor(%s token) = %v, want 403", kind, err)
		}
		if err := refuseToken(ctx, "read workflows"); wrStatus(err) != http.StatusForbidden {
			t.Errorf("refuseToken(%s token) = %v, want 403", kind, err)
		}
	}
	if err := refuseToken(personal, "read workflows"); err != nil {
		t.Errorf("refuseToken(personal) = %v, want nil", err)
	}
}
