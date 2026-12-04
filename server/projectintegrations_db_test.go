package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/secretbox"
)

// A project's integration links over the real test Postgres (IMM-2999): the
// queries behind the handlers, the audit row the check constraints accept, a
// link of another project that cannot be read or removed, and the cascade when
// the integration is removed. Runs only where HUDDLE_TEST_DATABASE_URL is set
// (CI).
func TestProjectIntegrationsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	orgA, _ := newUUID()
	orgB, _ := newUUID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: orgA, Slug: "plink-a", Name: "A", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: orgB, Slug: "plink-b", Name: "B", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	projA, _ := newUUID()
	projA2, _ := newUUID()
	projB, _ := newUUID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: projA, Slug: "plink-pa", Name: "pa", CreatedBy: testSub, OrganizationID: orgA}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: projA2, Slug: "plink-pa2", Name: "pa2", CreatedBy: testSub, OrganizationID: orgA}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: projB, Slug: "plink-pb", Name: "pb", CreatedBy: testSub, OrganizationID: orgB}); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	reg := integrations.NewRegistry()
	linker := &linkerIntegration{fakeIntegration: &fakeIntegration{kind: integrations.KindSlack},
		offered: []integrations.Resource{{Kind: "channel", ID: "C1", Label: "#general"}, {Kind: "channel", ID: strings.Repeat("x", 190), Label: "long"}}}
	if err := reg.Register(linker); err != nil {
		t.Fatal(err)
	}
	orgAPI := NewOrganizationIntegrationsAPI(pool, box, reg, nil)
	api := NewProjectIntegrationsAPI(pool, box, reg, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub, Email: "me@example.com"})
	sctx = noteAuthScope(sctx, db.Scope{Organization: db.OrganizationDomain(orgA)})
	put := &SetOrganizationIntegrationInput{OrgID: uuidString(orgA), Kind: integrations.KindSlack}
	put.Body.Config = map[string]any{"workspace": "acme"}
	put.Body.Secrets = map[string]string{"bot_token": fakeToken}
	if _, err := orgAPI.Set(sctx, put); err != nil {
		t.Fatalf("install: %v", err)
	}
	link := func(project string, resID string) (*ProjectIntegrationLinkOutput, error) {
		in := &CreateProjectIntegrationLinkInput{ProjectID: project}
		in.Body.Kind, in.Body.ResourceKind, in.Body.ResourceID = integrations.KindSlack, "channel", resID
		return api.Create(sctx, in)
	}
	made, err := link(uuidString(projA), "C1")
	if err != nil || made.Body.ResourceLabel != "#general" || made.Body.Kind != "slack" {
		t.Fatalf("link = %+v, %v", made, err)
	}
	// A long resource id (the audit subject is cut to its 200 characters).
	if _, err := link(uuidString(projA), strings.Repeat("x", 190)); err != nil {
		t.Fatalf("link a long id: %v", err)
	}
	if _, err := link(uuidString(projA), "C1"); err == nil || err.(huma.StatusError).GetStatus() != http.StatusConflict {
		t.Errorf("a duplicate link = %v, want 409", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_audit_events WHERE organization_id = $1 AND kind = 'integration' AND action = 'set' AND subject LIKE 'slack link channel:%'`, orgA).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d link audit rows, want 2 (%v)", n, err)
	}
	// The list is the project's own; the other project of the organization
	// and the other organization's project see none.
	list := func(project string) []ProjectIntegrationLink {
		out, err := api.List(sctx, &ProjectIntegrationsInput{ProjectID: project})
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Links
	}
	if got := list(uuidString(projA)); len(got) != 2 {
		t.Errorf("project A lists %d links, want 2", len(got))
	}
	if got := list(uuidString(projA2)); len(got) != 0 {
		t.Errorf("project A2 lists %d links, want 0", len(got))
	}
	if got := list(uuidString(projB)); len(got) != 0 {
		t.Errorf("project B lists %d links, want 0", len(got))
	}
	// Another project, even of the same organization, cannot remove the link.
	if _, err := api.Delete(sctx, &ProjectIntegrationLinkInput{ProjectID: uuidString(projA2), LinkID: made.Body.ID}); err == nil || err.(huma.StatusError).GetStatus() != http.StatusNotFound {
		t.Errorf("unlink through another project = %v, want 404", err)
	}
	if got := list(uuidString(projA)); len(got) != 2 {
		t.Errorf("the link went through another project: %d left", len(got))
	}
	if _, err := api.Delete(sctx, &ProjectIntegrationLinkInput{ProjectID: uuidString(projA), LinkID: made.Body.ID}); err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_audit_events WHERE organization_id = $1 AND kind = 'integration' AND action = 'delete' AND subject = 'slack link channel:C1'`, orgA).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d unlink audit rows, want 1 (%v)", n, err)
	}
	// Removing the integration takes its links with it.
	if _, err := orgAPI.Delete(sctx, &OrganizationIntegrationInput{OrgID: uuidString(orgA), Kind: integrations.KindSlack}); err != nil {
		t.Fatal(err)
	}
	if got := list(uuidString(projA)); len(got) != 0 {
		t.Errorf("%d links survive the integration", len(got))
	}
}
