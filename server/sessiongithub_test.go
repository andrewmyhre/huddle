package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
)

// IMM-3004: a scoped installation token at create, a dispatched child's
// launch, resume and restart; never stored, logged or evented.

// mintFake is GitHub's token endpoint: every mint answers a new token
// "ghs_<n>" and records its body.
type mintFake struct {
	mu     sync.Mutex
	bodies []map[string]any
	status int
	srv    *httptest.Server
}

func newMintFake(t *testing.T) *mintFake {
	f := &mintFake{status: http.StatusCreated}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		n, st := len(f.bodies), f.status
		f.mu.Unlock()
		w.WriteHeader(st)
		if st != http.StatusCreated {
			fmt.Fprint(w, `{"message":"GitHub is down"}`)
			return
		}
		fmt.Fprintf(w, `{"token":"ghs_secret%d","expires_at":"2030-01-01T00:00:00Z"}`, n)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *mintFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

func (f *mintFake) gh(t *testing.T) *github.GitHub { return f.ghWith(t, nil) }

// ghWith is gh with extra public global properties (the install settings).
func (f *mintFake) ghWith(t *testing.T, extra map[string]any) *github.GitHub {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	cfg := integrations.Config{Public: map[string]any{"app_id": "12345", "app_slug": "huddle-test", "api_base_url": f.srv.URL},
		Secrets: map[string]string{"private_key": pemText, "webhook_secret": "whsec-0123456789abcdef"}}
	for k, v := range extra {
		cfg.Public[k] = v
	}
	g := github.New()
	g.SetGlobal(func() (integrations.Config, bool) { return cfg, true })
	return g
}

// fakeSessionQueries is the minter's reads.
type fakeSessionQueries struct {
	mu       sync.Mutex
	row      *sqlc.OrganizationIntegration
	links    []sqlc.ListGitHubSessionRepositoriesRow
	linksErr error
}

func (q *fakeSessionQueries) GetOrganizationIntegration(context.Context, sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.row == nil {
		return sqlc.OrganizationIntegration{}, pgx.ErrNoRows
	}
	return *q.row, nil
}

func (q *fakeSessionQueries) ListGitHubSessionRepositories(context.Context, pgtype.UUID) ([]sqlc.ListGitHubSessionRepositoriesRow, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.links, q.linksErr
}

func installedRow(suspended bool) *sqlc.OrganizationIntegration {
	return &sqlc.OrganizationIntegration{Enabled: true, Config: []byte(fmt.Sprintf(`{"installation_id":777,"account_login":"acme","suspended":%v}`, suspended))}
}

func twoLinks() []sqlc.ListGitHubSessionRepositoriesRow {
	return []sqlc.ListGitHubSessionRepositoriesRow{{ResourceID: "acme/api", ResourceExternalID: "11"}, {ResourceID: "acme/web", ResourceExternalID: "12"}}
}

type accessRig struct {
	fake *mintFake
	q    *fakeSessionQueries
	logs *observer.ObservedLogs
	acc  *GitHubSessionAccess
}

func newAccessRig(t *testing.T) *accessRig {
	f := newMintFake(t)
	core, logs := observer.New(zapcore.DebugLevel)
	q := &fakeSessionQueries{row: installedRow(false), links: twoLinks()}
	return &accessRig{fake: f, q: q, logs: logs, acc: newGitHubSessionAccess(q, f.gh(t), f.srv.Client(), zap.New(core))}
}

func ghEnv(s *fakeLabSession) string { return s.spec.Env[GitHubTokenEnv] }

// Create, resume and a dispatched child each mint one token narrowed to the
// linked repositories, and each launch gets its own.
// Kills: skipping withGitHubAccess in resume (the second spec has no token);
// in createPlan (the child's spec has none); widening the mint (body has no
// repository_ids); adding workflows (permissions equality).
func TestLaunchPathsGetAScopedGitHubToken(t *testing.T) {
	t.Parallel()
	a := newAccessRig(t)
	rig := newConvAPIRig(t, nil)
	rig.api.WithGitHubAccess(a.acc)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)

	s := rig.launcher.all()
	if len(s) != 2 {
		t.Fatalf("launched %d harnesses, want 2", len(s))
	}
	if ghEnv(s[0]) != "ghs_secret1" || ghEnv(s[1]) != "ghs_secret2" {
		t.Errorf("tokens = %q then %q, want a fresh one per launch", ghEnv(s[0]), ghEnv(s[1]))
	}
	for i, sp := range s {
		env := sp.spec.Env
		wantHeader := "Authorization: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+ghEnv(sp)))
		if env["GIT_CONFIG_COUNT"] != "1" || env["GIT_CONFIG_KEY_0"] != "http.https://github.com/.extraheader" || env["GIT_CONFIG_VALUE_0"] != wantHeader {
			t.Errorf("launch %d git config env = %v", i, env)
		}
		if env[GitHubTokenExpiresEnv] != "2030-01-01T00:00:00Z" || env[GitHubRepositoriesEnv] != "acme/api,acme/web" {
			t.Errorf("launch %d expiry/repositories env = %q / %q", i, env[GitHubTokenExpiresEnv], env[GitHubRepositoriesEnv])
		}
		if names := strings.Split(env[ProjectSecretNamesEnv], ","); !contains(names, GitHubTokenEnv) || !contains(names, "GIT_CONFIG_VALUE_0") {
			t.Errorf("launch %d redaction names = %v", i, names)
		}
	}
	if a.fake.count() != 2 {
		t.Fatalf("%d mints for create and resume, want 2", a.fake.count())
	}
	for i, b := range a.fake.bodies {
		if !reflect.DeepEqual(b["repository_ids"], []any{float64(11), float64(12)}) {
			t.Errorf("mint %d repository_ids = %v, want [11 12]", i, b["repository_ids"])
		}
		want := map[string]any{"contents": "write", "pull_requests": "write", "metadata": "read"}
		if !reflect.DeepEqual(b["permissions"], want) {
			t.Errorf("mint %d permissions = %v, want exactly %v", i, b["permissions"], want)
		}
	}
	// Never stored, logged or evented.
	all := rig.db.everything() + rig.logs.String() + a.logsText()
	rows, _ := json.Marshal(rig.db.convs)
	all += string(rows)
	for _, secret := range []string{"ghs_secret1", "ghs_secret2", base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_secret1"))} {
		if strings.Contains(all, secret) {
			t.Errorf("%q reached storage or logs", secret)
		}
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (a *accessRig) logsText() string {
	var b strings.Builder
	for _, e := range a.logs.All() {
		b.WriteString(e.Message)
		for _, f := range e.Context {
			fmt.Fprintf(&b, " %v %v %v", f.Key, f.String, f.Interface)
		}
	}
	return b.String()
}

func TestSubAgentGetsAScopedGitHubToken(t *testing.T) {
	t.Parallel()
	a := newAccessRig(t)
	rig := newDispatchAPIRig(t, nil)
	rig.api.WithGitHubAccess(a.acc)
	sendDispatch(rig.ps, "d1", "work")
	rig.ps.waitResult(t, "d1")
	rig.child(t)
	waitUntil(t, "the child's launch", func() bool { return len(rig.launcher.all()) == 2 })
	if got := ghEnv(rig.launcher.all()[1]); got == "" {
		t.Error("the sub-agent has no GitHub token")
	}
	if a.fake.count() != 1 {
		t.Errorf("%d mints, want 1 for the child's launch", a.fake.count())
	}
}

// No links, no integration, a disabled one: no mint, no env, and no notice
// unless links exist (TestGitHubOffWithLinkedRepositoriesIsANotice). A
// suspended installation mints nothing and says so.
func TestNoGitHubTokenWithoutLinksOrAnEnabledIntegration(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(q *fakeSessionQueries){
		"no links":   func(q *fakeSessionQueries) { q.links = nil },
		"no row":     func(q *fakeSessionQueries) { q.row, q.links = nil, nil },
		"turned off": func(q *fakeSessionQueries) { q.row.Enabled, q.links = false, nil },
	} {
		a := newAccessRig(t)
		set(a.q)
		p, notes := a.acc.access(context.Background(), sqlc.Project{})
		if p.set() || len(notes) != 0 || a.fake.count() != 0 {
			t.Errorf("%s: token %v, notices %v, %d mints; want none", name, p.set(), notes, a.fake.count())
		}
	}
	a := newAccessRig(t)
	a.q.row = installedRow(true)
	p, notes := a.acc.access(context.Background(), sqlc.Project{})
	if p.set() || len(notes) != 1 || notes[0].Code != NoticeGitHubSuspended || a.fake.count() != 0 {
		t.Errorf("suspended: token %v, notices %v, %d mints", p.set(), notes, a.fake.count())
	}
	// And a launch without any of it has no GitHub env.
	rig := newConvAPIRig(t, nil)
	rig.api.WithGitHubAccess(a.acc)
	a.q.links = nil
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	for _, k := range []string{GitHubTokenEnv, "GIT_CONFIG_COUNT", GitHubTokenExpiresEnv} {
		if v, has := rig.launcher.all()[0].spec.Env[k]; has {
			t.Errorf("%s = %q on a launch with no links", k, v)
		}
	}
}

// A mint failure does not stop the launch and is not silent: the session's
// first event is a notice, and the log line carries no token.
// Kills: ignoring the error with no notice (assertion on the stored notice);
// refusing the launch (assertion on the launch).
func TestGitHubMintFailureLaunchesWithANotice(t *testing.T) {
	t.Parallel()
	a := newAccessRig(t)
	a.fake.status = http.StatusBadGateway
	rig := newConvAPIRig(t, nil)
	rig.api.WithGitHubAccess(a.acc)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	if ghEnv(rig.launcher.all()[0]) != "" {
		t.Error("a failed mint left a token")
	}
	waitUntil(t, "the notice to be stored", func() bool { return strings.Contains(rig.db.everything(), NoticeGitHubUnavailable) })
	if a.fake.count() != 1 {
		t.Errorf("%d mints, want 1", a.fake.count())
	}
	warned := false
	for _, e := range a.logs.FilterMessageSnippet("GitHub access could not be prepared").All() {
		warned = e.Level == zapcore.WarnLevel
	}
	if !warned {
		t.Error("no warning was logged")
	}
}

// A links read that fails is also a notice, not a refusal or a silent skip.
func TestGitHubLinksReadFailureIsANotice(t *testing.T) {
	t.Parallel()
	a := newAccessRig(t)
	a.q.linksErr = errors.New("db down")
	p, notes := a.acc.access(context.Background(), sqlc.Project{})
	if p.set() || len(notes) != 1 || notes[0].Code != NoticeGitHubUnavailable {
		t.Errorf("token %v, notices %v", p.set(), notes)
	}
}

// The plan's token redacts itself everywhere it is formatted or encoded.
func TestGitHubLaunchRedacts(t *testing.T) {
	g := gitHubLaunch{token: "ghs_secret"}
	b, _ := json.Marshal(g)
	for _, s := range []string{fmt.Sprint(g), fmt.Sprintf("%v %+v %#v %s", g, g, g, g), string(b)} {
		if strings.Contains(s, "ghs_secret") {
			t.Errorf("%q leaks the token", s)
		}
	}
}

// Over Postgres: the real links query returns only the project's own links
// under its organization's enabled GitHub integration, the mint is narrowed to
// them, and no table holds the token afterwards.
// Kills: the query dropping the enabled or organization join (assertions on
// the repositories and the mint count).
func TestGitHubSessionAccessOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	orgA, _ := newUUID()
	orgB, _ := newUUID()
	for _, o := range []struct {
		id   pgtype.UUID
		slug string
	}{{orgA, "gsa-a"}, {orgB, "gsa-b"}} {
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: o.id, Slug: o.slug, Name: o.slug, CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
	}
	mk := func(slug string, org pgtype.UUID) sqlc.Project {
		id, _ := newUUID()
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: id, Slug: slug, Name: slug, CreatedBy: testSub, OrganizationID: org}); err != nil {
			t.Fatal(err)
		}
		return sqlc.Project{ID: id, OrganizationID: org}
	}
	pa, pa2, pb := mk("gsa-pa", orgA), mk("gsa-pa2", orgA), mk("gsa-pb", orgB)
	integ := func(org pgtype.UUID, inst int) string {
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO organization_integrations (id, organization_id, kind, config, updated_by) VALUES (gen_random_uuid(), $1, 'github', $2::jsonb, 'x') RETURNING id::text`,
			org, fmt.Sprintf(`{"installation_id":%d,"account_login":"acme"}`, inst)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	ia, ib := integ(orgA, 4001), integ(orgB, 4002)
	link := func(project pgtype.UUID, integration, repo, ext string) {
		if _, err := pool.Exec(ctx, `INSERT INTO project_integration_links (id, project_id, integration_id, resource_kind, resource_id, resource_label, resource_external_id, created_by)
			VALUES (gen_random_uuid(), $1, $2, 'repository', $3, $3, $4, 'x')`, project, integration, repo, ext); err != nil {
			t.Fatal(err)
		}
	}
	link(pa.ID, ia, "acme/api", "11")
	link(pa.ID, ia, "acme/web", "12")
	link(pa2.ID, ia, "acme/other", "13")
	link(pb.ID, ib, "bee/x", "21")

	f := newMintFake(t)
	acc := newGitHubSessionAccess(q, f.gh(t), f.srv.Client(), nil)
	p, notes := acc.access(ctx, pa)
	if !p.set() || len(notes) != 0 || !reflect.DeepEqual(p.repos, []string{"acme/api", "acme/web"}) {
		t.Fatalf("access = %v %v %v", p.set(), p.repos, notes)
	}
	if !reflect.DeepEqual(f.bodies[0]["repository_ids"], []any{float64(11), float64(12)}) {
		t.Errorf("mint body = %v, want only the project's two repositories", f.bodies[0])
	}
	// Another organization's project mints for its own repository only.
	if _, notes := acc.access(ctx, pb); len(notes) != 0 || !reflect.DeepEqual(f.bodies[1]["repository_ids"], []any{float64(21)}) {
		t.Errorf("org B mint = %v, %v", f.bodies[1], notes)
	}
	// A turned-off integration: no mint at all.
	if _, err := pool.Exec(ctx, `UPDATE organization_integrations SET enabled = false WHERE id = $1`, ia); err != nil {
		t.Fatal(err)
	}
	if p, _ := acc.access(ctx, pa); p.set() || f.count() != 2 {
		t.Errorf("a disabled integration minted (%d mints)", f.count())
	}
	// The token is in no row of any table.
	rows, err := pool.Query(ctx, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public' AND c.relkind = 'r'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	if len(tables) < 20 {
		t.Fatalf("only %d tables listed; the scan would be vacuous", len(tables))
	}
	for _, tb := range tables {
		var n int
		if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %q x WHERE x::text LIKE '%%ghs_secret%%'`, tb)).Scan(&n); err != nil || n != 0 {
			t.Errorf("table %s holds the token in %d rows (%v)", tb, n, err)
		}
	}
}

// Every form of the credential that can reach the harness is scrubbed, and the
// harness is told to redact the two env values that carry it.
// Kills: dropping the base64 form, the extraheader or the raw token from
// apply's scrub values (assertion on the scrubbed text).
func TestGitHubLaunchScrubsEveryForm(t *testing.T) {
	g := gitHubLaunch{token: "ghs_secretTOKEN123"}
	env := map[string]string{}
	names, values := g.apply(env)
	b64 := base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_secretTOKEN123"))
	for _, n := range []string{GitHubTokenEnv, "GIT_CONFIG_VALUE_0"} {
		if !contains(names, n) {
			t.Errorf("redaction names %v lack %s", names, n)
		}
	}
	scrub := newLabScrubber(values...)
	for what, form := range map[string]string{"header": "Authorization: basic " + b64, "base64": b64, "raw token": "ghs_secretTOKEN123"} {
		got := scrub.text("before " + form + " after")
		if strings.Contains(got, b64) || strings.Contains(got, "ghs_secretTOKEN123") || !strings.HasPrefix(got, "before ") {
			t.Errorf("%s survived the scrubber: %q", what, got)
		}
	}
	if got := scrub.text("Authorization: basic " + b64); strings.Contains(got, "Authorization: basic "+b64) {
		t.Errorf("the whole header survived: %q", got)
	}
}

// A harness whose Hello does not say repo_clones ignores HUDDLE_REPO_CLONES
// (IMM-3052), so the session says its repositories were not cloned: once per
// run (a resume is a run), never when the harness says it clones, never when
// there is nothing to clone.
// Kills: dropping the capability test (the capable harness gets the notice);
// dropping the empty-clones test (a project with no links gets it); posting
// at every Hello rather than the first (a reconnect repeats it, covered by
// the unit test below); naming no repository (text assertion).
func TestSessionSaysWhenItsImageDoesNotCloneRepositories(t *testing.T) {
	t.Parallel()
	a := newAccessRig(t)
	rig := newConvAPIRig(t, nil)
	rig.api.WithGitHubAccess(a.acc)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	waitUntil(t, "the notice to be stored", func() bool { return strings.Contains(rig.db.everything(), NoticeRepoClonesUnsupported) })
	all := rig.db.everything()
	if n := strings.Count(all, NoticeRepoClonesUnsupported); n != 1 {
		t.Errorf("%d notices after the first run, want 1", n)
	}
	for _, want := range []string{"acme/api, acme/web was not cloned", "huddle-containers"} {
		if !strings.Contains(all, want) {
			t.Errorf("notice text lacks %q", want)
		}
	}
	// A resume is a new run with its own Hello.
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	waitUntil(t, "the resume's notice", func() bool { return strings.Count(rig.db.everything(), NoticeRepoClonesUnsupported) == 2 })

	// A harness that clones says nothing.
	capable := newAccessRig(t)
	rig2 := newConvAPIRig(t, nil)
	rig2.launcher.caps = &harnessv1.Capabilities{RepoClones: true}
	rig2.api.WithGitHubAccess(capable.acc)
	c2 := rig2.create(t, "hi")
	rig2.waitTurns(t, c2.ID, 1)
	// A project without links has nothing to say, whatever the image.
	none := newAccessRig(t)
	none.q.links = nil
	rig3 := newConvAPIRig(t, nil)
	rig3.api.WithGitHubAccess(none.acc)
	c3 := rig3.create(t, "hi")
	rig3.waitTurns(t, c3.ID, 1)
	for name, db := range map[string]string{"capable harness": rig2.db.everything(), "no links": rig3.db.everything()} {
		if strings.Contains(db, NoticeRepoClonesUnsupported) {
			t.Errorf("%s: got the notice", name)
		}
	}
}

// Kills: notifying at a later Hello of the same run is prevented by the run's
// helloed flag; this pins the predicate itself.
func TestRepoClonesUnsupportedNoticePredicate(t *testing.T) {
	t.Parallel()
	one := []RepoClone{{Repository: "acme/api"}}
	if n := repoClonesUnsupportedNotice(nil, &harnessv1.Hello{}); n != nil {
		t.Errorf("no clones: %v", n)
	}
	if n := repoClonesUnsupportedNotice(one, &harnessv1.Hello{Capabilities: &harnessv1.Capabilities{RepoClones: true}}); n != nil {
		t.Errorf("capable: %v", n)
	}
	var many []RepoClone
	for i := 1; i <= 7; i++ {
		many = append(many, RepoClone{Repository: "acme/r" + strconv.Itoa(i)})
	}
	if m := repoClonesUnsupportedNotice(many, &harnessv1.Hello{}); m == nil || !strings.Contains(m.Text, "acme/r5, and 2 more was not cloned") || strings.Contains(m.Text, "acme/r6") {
		t.Fatalf("seven clones: want five names and 2 more, got %+v", m)
	}
	n := repoClonesUnsupportedNotice(one, &harnessv1.Hello{})
	if n == nil || n.Code != NoticeRepoClonesUnsupported || !strings.Contains(n.Text, "acme/api was not cloned") {
		t.Errorf("old harness: %+v", n)
	}
}

// Linked repositories under an organization whose GitHub integration is
// missing or off get a notice and still launch; none linked, none said.
// Kills: returning no notice on the early path (assertion); reading links
// after the integration check only (the no-integration case would be silent);
// notifying with no links (the empty case).
func TestGitHubOffWithLinkedRepositoriesIsANotice(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(q *fakeSessionQueries){
		"no row":     func(q *fakeSessionQueries) { q.row = nil },
		"turned off": func(q *fakeSessionQueries) { q.row.Enabled = false },
	} {
		a := newAccessRig(t)
		set(a.q)
		p, notes := a.acc.access(context.Background(), sqlc.Project{})
		if p.set() || len(p.clones) != 0 || len(notes) != 1 || notes[0].Code != NoticeGitHubOff || !strings.Contains(notes[0].Text, "GitHub integration is off") || a.fake.count() != 0 {
			t.Errorf("%s: token %v, clones %v, notices %v", name, p.set(), p.clones, notes)
		}
		a.q.links = nil
		if _, notes := a.acc.access(context.Background(), sqlc.Project{}); len(notes) != 0 {
			t.Errorf("%s without links: notices %v", name, notes)
		}
		a.q.links, a.q.linksErr = twoLinks(), errors.New("db down")
		if _, notes := a.acc.access(context.Background(), sqlc.Project{}); len(notes) != 0 {
			t.Errorf("%s with a failing links read: notices %v", name, notes)
		}
	}
	// End to end: the session launches and its first events carry the notice.
	a := newAccessRig(t)
	a.q.row = nil
	rig := newConvAPIRig(t, nil)
	rig.api.WithGitHubAccess(a.acc)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	waitUntil(t, "the notice to be stored", func() bool { return strings.Contains(rig.db.everything(), NoticeGitHubOff) })
}
