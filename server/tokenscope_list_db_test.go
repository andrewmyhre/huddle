package server

import (
	"context"
	"sort"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestOrganizationTokenListsItsOrganizationsProjects (IMM-2838): the project
// list answers an organization token every project of its organization and
// none of another, without created_by; the optional organization filter can
// only narrow it, so naming another organization gives an empty list; a
// project token still gets its own project only, and an install token (which
// the guard never admits here) gets nothing.
func TestOrganizationTokenListsItsOrganizationsProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testDBPool(t)
	q := sqlc.New(pool)
	const orgBID = "bb000000-0000-4000-8000-0000000000bb"
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: mustUUID(t, orgBID), Slug: "other-team", Name: "Other", CreatedBy: subAdmin}); err != nil {
		t.Fatal(err)
	}
	def := uuidString(db.DefaultOrganization())
	mk := func(id, slug, org string) {
		t.Helper()
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: mustUUID(t, id), Slug: slug, Name: slug, CreatedBy: subAdmin, OrganizationID: mustUUID(t, org)}); err != nil {
			t.Fatal(err)
		}
	}
	const a1, a2, b1 = "a1a1a1a1-0000-4000-8000-0000000000a1", "a2a2a2a2-0000-4000-8000-0000000000a2", "b1b1b1b1-0000-4000-8000-0000000000b1"
	mk(a1, "alpha-one", def)
	mk(a2, "alpha-two", def)
	mk(b1, "beta-one", orgBID)
	api := NewProjectAPI(pool, nil, nil, nil)
	list := func(tok *Token, org string) []string {
		t.Helper()
		out, err := api.List(noteRequestToken(ctx, tok), &ListProjectsInput{Organization: org})
		if err != nil {
			t.Fatal(err)
		}
		var slugs []string
		for _, p := range out.Body.Projects {
			if p.CreatedBy != "" {
				t.Errorf("project %s carries created_by %q to a token", p.Slug, p.CreatedBy)
			}
			slugs = append(slugs, p.Slug)
		}
		sort.Strings(slugs)
		return slugs
	}
	eq := func(what string, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s = %v, want %v", what, got, want)
			return
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%s = %v, want %v", what, got, want)
			}
		}
	}
	orgTok := func(org string) *Token {
		return &Token{ID: "t", Scope: db.TokenScopeOrganization, OrganizationID: org, Name: "ci", Role: db.AgentClientRole}
	}
	eq("default organization's token", list(orgTok(def), ""), []string{"alpha-one", "alpha-two"})
	eq("other organization's token", list(orgTok(orgBID), ""), []string{"beta-one"})
	eq("a token of an organization with no projects", list(orgTok("cc000000-0000-4000-8000-0000000000cc"), ""), nil)
	eq("the default token filtered to another organization", list(orgTok(def), orgBID), nil)
	eq("the default token filtered to its own organization", list(orgTok(def), def), []string{"alpha-one", "alpha-two"})
	eq("a project token", list(&Token{ID: "t", Scope: db.TokenScopeProject, ProjectID: a1, Name: "p", Role: db.AgentClientRole}, ""), []string{"alpha-one"})
	eq("an install token", list(&Token{ID: "t", Scope: db.TokenScopeInstall, Name: "i"}, ""), nil)
	eq("an organization token with no organization", list(&Token{ID: "t", Scope: db.TokenScopeOrganization, Name: "o"}, ""), nil)
}

// GET /projects/{id} shows a token no created_by, as the list does, and a
// caller that is no token still sees it.
func TestProjectGetHidesCreatedByFromTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testDBPool(t)
	q := sqlc.New(pool)
	const id = "a1a1a1a1-0000-4000-8000-0000000000c1"
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: mustUUID(t, id), Slug: "gamma", Name: "gamma", CreatedBy: subAdmin, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	api := NewProjectAPI(pool, nil, nil, nil)
	for kind, tok := range map[string]*Token{
		"project":      {Scope: db.TokenScopeProject, ProjectID: id, Name: "p"},
		"organization": {Scope: db.TokenScopeOrganization, OrganizationID: uuidString(db.DefaultOrganization()), Name: "o"},
	} {
		out, err := api.Get(noteRequestToken(ctx, tok), &GetProjectInput{ProjectID: id})
		if err != nil || out.Body.CreatedBy != "" {
			t.Errorf("%s token: Get = %+v, %v, want no created_by", kind, out, err)
		}
	}
	out, err := api.Get(ctx, &GetProjectInput{ProjectID: id})
	if err != nil || out.Body.CreatedBy != subAdmin {
		t.Errorf("no token: Get created_by = %+v, %v, want %q", out, err, subAdmin)
	}
}
