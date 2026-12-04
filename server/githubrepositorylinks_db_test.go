package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
	"github.com/andrewmyhre/huddle/secretbox"
)

// fakeGitHubForLinks is GitHub for two installations: 777 (org A, account
// acme) and 888 (org B, account other). A token names its installation, and a
// token narrowed to a repository the installation does not hold is a 422, as
// on GitHub.
type fakeGitHubForLinks struct {
	mu    sync.Mutex
	repos map[string][][2]string // installation -> {full name, "id|private|branch"}
	calls []string
}

func (f *fakeGitHubForLinks) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	inst := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer tok-")
	find := func(inst, name string) (string, bool) {
		for _, p := range f.repos[inst] {
			if strings.EqualFold(p[0], name) {
				return p[1], true
			}
		}
		return "", false
	}
	repoJSON := func(name, meta string) string {
		var id, pr, br string
		parts := strings.Split(meta, "|")
		id, pr, br = parts[0], parts[1], parts[2]
		return fmt.Sprintf(`{"id":%s,"full_name":%q,"private":%s,"default_branch":%q,"archived":false}`, id, name, pr, br)
	}
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		inst := strings.Split(r.URL.Path, "/")[3]
		var body struct {
			Repositories []string `json:"repositories"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, n := range body.Repositories {
			held := false
			for _, p := range f.repos[inst] {
				if strings.HasSuffix(strings.ToLower(p[0]), "/"+strings.ToLower(n)) {
					held = true
				}
			}
			if !held {
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprint(w, `{"message":"repository not accessible"}`)
				return
			}
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"tok-%s","expires_at":"2030-01-01T00:00:00Z"}`, inst)
	case r.URL.Path == "/installation/repositories":
		var out []string
		for _, p := range f.repos[inst] {
			out = append(out, repoJSON(p[0], p[1]))
		}
		fmt.Fprintf(w, `{"total_count":%d,"repositories":[%s]}`, len(out), strings.Join(out, ","))
	case strings.HasPrefix(r.URL.Path, "/repos/") && strings.Count(r.URL.Path, "/") == 3:
		name := strings.TrimPrefix(r.URL.Path, "/repos/")
		if meta, ok := find(inst, name); ok {
			fmt.Fprint(w, repoJSON(name, meta))
			return
		}
		http.NotFound(w, r)
	case strings.Contains(r.URL.Path, "/protection"):
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Branch not protected"}`)
	case strings.Contains(r.URL.Path, "/rules/branches/"):
		fmt.Fprint(w, `[]`)
	default:
		http.NotFound(w, r)
	}
}

type sinkStub struct {
	mu  sync.Mutex
	got []github.RepoEvent
}

func (s *sinkStub) RecordRepoEvent(_ context.Context, ev github.RepoEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, ev)
	return nil
}

func (s *sinkStub) take() []github.RepoEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.got
	s.got = nil
	return g
}

type noHost struct{}

func (noHost) Open([]byte) (map[string]string, error) { return nil, nil }
func (noHost) Audit(string, string) error             { return nil }
func (noHost) HTTP() *http.Client                     { return nil }

// IMM-2983 end to end over Postgres: the real GitHub kind, the real link
// routes' handlers and the real webhook handler, against a fake GitHub.
func TestGitHubRepositoryLinksOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	orgA, _ := newUUID()
	orgB, _ := newUUID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: orgA, Slug: "ghl-a", Name: "A", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: orgB, Slug: "ghl-b", Name: "B", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	mk := func(slug string, org pgtype.UUID) string {
		id, _ := newUUID()
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: id, Slug: slug, Name: slug, CreatedBy: testSub, OrganizationID: org}); err != nil {
			t.Fatal(err)
		}
		return uuidString(id)
	}
	projA, projA2, projB := mk("ghl-pa", orgA), mk("ghl-pa2", orgA), mk("ghl-pb", orgB)
	for _, c := range []struct {
		org  string
		inst int
		acct string
	}{{uuidString(orgA), 777, "acme"}, {uuidString(orgB), 888, "other"}} {
		if _, err := pool.Exec(ctx, `INSERT INTO organization_integrations (id, organization_id, kind, config, updated_by) VALUES (gen_random_uuid(), $1, 'github', $2::jsonb, 'x')`,
			c.org, fmt.Sprintf(`{"installation_id":%d,"account_login":%q}`, c.inst, c.acct)); err != nil {
			t.Fatal(err)
		}
	}

	fake := &fakeGitHubForLinks{repos: map[string][][2]string{
		"777": {{"Acme/API", "11|false|main"}, {"Acme/Web", "12|true|trunk"}},
		"888": {{"other/x", "21|false|main"}},
	}}
	srv := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer srv.Close()
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	gcfg := integrations.Config{Public: map[string]any{"app_id": "12345", "app_slug": "huddle-test", "api_base_url": srv.URL},
		Secrets: map[string]string{"private_key": pemText, "webhook_secret": "whsec-0123456789abcdef"}}
	gh := github.New()
	gh.SetGlobal(func() (integrations.Config, bool) { return gcfg, true })
	sink := &sinkStub{}
	gh.WithRepositoryLinks(NewGitHubRepositoryLinks(pool)).WithEventSink(sink)
	reg := integrations.NewRegistry()
	if err := reg.Register(gh); err != nil {
		t.Fatal(err)
	}
	box, _ := secretbox.New(make([]byte, 32))
	api := NewProjectIntegrationsAPI(pool, box, reg, nil).WithHTTPClient(srv.Client())
	sctx := noteRequestSession(ctx, &Session{UserID: testSub, Email: "me@example.com"})

	cands := func(project string) (*ProjectIntegrationCandidatesOutput, error) {
		return api.Candidates(sctx, &ProjectIntegrationCandidatesInput{ProjectID: project, Kind: "github"})
	}
	link := func(project, id string) (*ProjectIntegrationLinkOutput, error) {
		in := &CreateProjectIntegrationLinkInput{ProjectID: project}
		in.Body.Kind, in.Body.ResourceKind, in.Body.ResourceID = "github", "repository", id
		return api.Create(sctx, in)
	}
	status := func(err error) int {
		if err == nil {
			return 0
		}
		return err.(huma.StatusError).GetStatus()
	}
	eventID := func(org, repo string, id int) []github.RepoEvent {
		body := fmt.Sprintf(`{"action":"opened","repository":{"id":%d,"full_name":%q},"pull_request":{"number":7,"state":"open","head":{"ref":"b","sha":"s"}}}`, id, repo)
		if err := gh.Handle(ctx, noHost{}, integrations.Event{Kind: "github", Type: "pull_request", Org: org, ReplayKey: "d1", Payload: []byte(body)}); err != nil {
			t.Fatal(err)
		}
		return sink.take()
	}
	// event uses the repository's real GitHub id: 11 acme/api, 12 acme/web.
	event := func(org, repo string) []github.RepoEvent {
		id := 11
		if strings.Contains(strings.ToLower(repo), "web") {
			id = 12
		}
		return eventID(org, repo, id)
	}
	rename := func(org, action string, id int, name, delivery string) {
		body := fmt.Sprintf(`{"action":%q,"repository":{"id":%d,"full_name":%q}}`, action, id, name)
		if err := gh.Handle(ctx, noHost{}, integrations.Event{Kind: "github", Type: "repository", Org: org, ReplayKey: delivery, Payload: []byte(body)}); err != nil {
			t.Fatal(err)
		}
	}
	setEnabled := func(org pgtype.UUID, on bool) {
		if _, err := pool.Exec(ctx, `UPDATE organization_integrations SET enabled = $2 WHERE organization_id = $1 AND kind = 'github'`, org, on); err != nil {
			t.Fatal(err)
		}
	}

	// Candidates are the installation's repositories and no others.
	out, err := cands(projA)
	if err != nil || len(out.Body.Resources) != 2 {
		t.Fatalf("candidates = %+v, %v", out, err)
	}
	for _, r := range out.Body.Resources {
		if strings.Contains(r.ResourceID, "other") || r.ResourceID != strings.ToLower(r.ResourceID) {
			t.Errorf("candidate %+v is another installation's or not lowercased", r)
		}
	}
	if r := out.Body.Resources[1]; r.ResourceLabel != "Acme/Web" || r.Attributes["visibility"] != "private" || r.Attributes["default_branch"] != "trunk" {
		t.Errorf("candidate detail = %+v", r)
	}

	// Link, with the branch protection warning and the numeric id stored.
	made, err := link(projA, "acme/api")
	if err != nil || made.Body.ResourceLabel != "Acme/API" || made.Body.Check == nil || made.Body.Check.Status != github.CheckNotProtected {
		t.Fatalf("link = %+v, %v", made, err)
	}
	var ext string
	if err := pool.QueryRow(ctx, `SELECT resource_external_id FROM project_integration_links WHERE id = $1`, made.Body.ID).Scan(&ext); err != nil || ext != "11" {
		t.Errorf("stored repository id = %q (%v), want 11", ext, err)
	}
	// Refused: another installation's repository, a name that was never
	// offered (mixed case is not the id), and org B through its own
	// installation naming org A's repository.
	for name, c := range map[string]struct{ project, id string }{
		"other installation": {projA, "other/x"},
		"not offered case":   {projA, "Acme/Web"},
		"org B, A's repo":    {projB, "acme/api"},
	} {
		if _, err := link(c.project, c.id); status(err) != http.StatusUnprocessableEntity {
			t.Errorf("%s: link = %v, want 422", name, err)
		}
	}
	if _, err := link(projA, "acme/api"); status(err) != http.StatusConflict {
		t.Errorf("a duplicate = %v, want 409", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_audit_events WHERE organization_id = $1 AND kind = 'integration' AND action = 'set' AND subject = 'github link repository:acme/api'`, orgA).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d link audit rows, want 1 (%v)", n, err)
	}

	// Routing: the linked project only; an unlinked repository and another
	// organization are dropped.
	if got := event(uuidString(orgA), "Acme/API"); len(got) != 1 || got[0].ProjectID != projA || got[0].Repository != "acme/api" {
		t.Errorf("linked repository event = %+v, want one for %s", got, projA)
	}
	if got := event(uuidString(orgA), "Acme/Web"); len(got) != 0 {
		t.Errorf("an unlinked repository reached the sink: %+v", got)
	}
	// Another project of the organization links a different repository: each
	// event reaches only the project that linked its repository.
	if _, err := link(projA2, "acme/web"); err != nil {
		t.Fatalf("link a second project: %v", err)
	}
	if got := event(uuidString(orgA), "Acme/API"); len(got) != 1 || got[0].ProjectID != projA {
		t.Errorf("event for acme/api = %+v, want only project %s", got, projA)
	}
	if got := event(uuidString(orgA), "Acme/Web"); len(got) != 1 || got[0].ProjectID != projA2 {
		t.Errorf("event for acme/web = %+v, want only project %s", got, projA2)
	}
	if got := event(uuidString(orgB), "Acme/API"); len(got) != 0 {
		t.Errorf("org B's delivery reached org A's link: %+v", got)
	}

	// Routing is by GitHub's id: a repository deleted and recreated under the
	// same name has another id and does not reach the old link.
	if got := eventID(uuidString(orgA), "Acme/API", 999); len(got) != 0 {
		t.Errorf("a recreated repository (new id) reached the old link: %+v", got)
	}
	// A turned-off integration routes nothing, and comes back when turned on.
	setEnabled(orgA, false)
	if got := event(uuidString(orgA), "Acme/API"); len(got) != 0 {
		t.Errorf("a disabled integration still routes: %+v", got)
	}
	// A rename applies even while it is off, so the link is right on return.
	rename(uuidString(orgA), "renamed", 11, "Acme/API-2", "d2")
	setEnabled(orgA, true)
	if got := event(uuidString(orgA), "acme/api"); len(got) != 0 {
		t.Errorf("the old name still routes: %+v", got)
	}
	if got := event(uuidString(orgA), "acme/api-2"); len(got) != 1 || got[0].ProjectID != projA {
		t.Errorf("the new name = %+v, want project %s", got, projA)
	}
	// Another organization's rename event for the same id changes nothing.
	if err := gh.Handle(ctx, noHost{}, integrations.Event{Kind: "github", Type: "repository", Org: uuidString(orgB), ReplayKey: "d3",
		Payload: []byte(`{"action":"renamed","repository":{"id":11,"full_name":"evil/stolen"}}`)}); err != nil {
		t.Fatal(err)
	}
	if got := event(uuidString(orgA), "acme/api-2"); len(got) != 1 {
		t.Errorf("another organization's rename moved the link: %+v", got)
	}

	// A transfer to an owner that is not the installation's account renames
	// nothing: the link keeps the old name and stops matching the repository.
	rename(uuidString(orgA), "transferred", 11, "evil/api-2", "d4")
	if got := event(uuidString(orgA), "evil/api-2"); len(got) != 0 {
		t.Errorf("a transfer out of the account moved the link: %+v", got)
	}
	if got := event(uuidString(orgA), "acme/api-2"); len(got) != 1 {
		t.Errorf("a transfer out of the account removed the link: %+v", got)
	}
	// A transfer between owners the same account matches (case) is a rename.
	rename(uuidString(orgA), "transferred", 11, "ACME/api-3", "d5")
	if got := event(uuidString(orgA), "acme/api-3"); len(got) != 1 {
		t.Errorf("a transfer inside the account did not rename: %+v", got)
	}
	// A rename onto a name the project already links is skipped, not a conflict.
	if _, err := link(projA, "acme/web"); err != nil {
		t.Fatal(err)
	}
	rename(uuidString(orgA), "renamed", 11, "acme/web", "d6")
	if got := event(uuidString(orgA), "acme/api-3"); len(got) != 1 {
		t.Errorf("a colliding rename moved the link: %+v", got)
	}

	// Unlink removes routing.
	if _, err := api.Delete(sctx, &ProjectIntegrationLinkInput{ProjectID: projA, LinkID: made.Body.ID}); err != nil {
		t.Fatal(err)
	}
	if got := event(uuidString(orgA), "acme/api-3"); len(got) != 0 {
		t.Errorf("an unlinked repository still routes: %+v", got)
	}

	// A suspended installation is refused.
	if _, err := pool.Exec(ctx, `UPDATE organization_integrations SET config = config || '{"suspended":true}'::jsonb WHERE organization_id = $1`, orgA); err != nil {
		t.Fatal(err)
	}
	if _, err := cands(projA); status(err) != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "suspended") {
		t.Errorf("suspended candidates = %v, want a 422 naming it", err)
	}
	if _, err := link(projA2, "acme/api"); status(err) != http.StatusUnprocessableEntity {
		t.Errorf("suspended link = %v, want 422", err)
	}
}
