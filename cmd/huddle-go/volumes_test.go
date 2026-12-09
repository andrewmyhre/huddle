package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/app"
	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/roles"
	"github.com/andrewmyhre/huddle/server"
	"github.com/andrewmyhre/huddle/volumes"
)

// validKey is a credentials key that decodes: 32 zero bytes of base64.
var validKey = base64.StdEncoding.EncodeToString(make([]byte, 32))

// TestBuildRefusesVolumesOutsideACluster: switched on with no in-cluster
// credentials, startup fails naming the setting, before a single store is
// built. The pool is a zero value that is never touched: building any store
// over it would panic, so the refusal has to come first.
func TestBuildRefusesVolumesOutsideACluster(t *testing.T) {
	w := buildWith(t, map[string]string{
		"HUDDLE_VOLUMES_ENABLED": "true", "HUDDLE_CREDENTIALS_KEY": validKey,
	}, app.Deps{Pool: new(pgxpool.Pool)})
	if w.buildErr == nil || !strings.Contains(w.buildErr.Error(), "HUDDLE_VOLUMES_ENABLED") {
		t.Fatalf("build = %v, want a refusal naming HUDDLE_VOLUMES_ENABLED", w.buildErr)
	}
}

func TestBuildRefusesVolumesWithoutDatabase(t *testing.T) {
	w := buildWith(t, map[string]string{"HUDDLE_VOLUMES_ENABLED": "true"}, app.Deps{})
	if w.buildErr == nil || !strings.Contains(w.buildErr.Error(), "HUDDLE_DATABASE_DSN") {
		t.Fatalf("build = %v, want a refusal naming HUDDLE_DATABASE_DSN", w.buildErr)
	}
}

// recordingVolumes records the projects Provision and Remove are called for.
type recordingVolumes struct {
	mu                  sync.Mutex
	provisions, removes []string
}

func (r *recordingVolumes) Provision(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.provisions = append(r.provisions, id)
	return nil
}

func (r *recordingVolumes) Remove(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removes = append(r.removes, id)
	return nil
}

// TestBuildWiresVolumesIntoProjects: with volumes on, the provisioner build
// makes, passed the configured storage, is the one project create and
// delete call. build runs over a fresh schema of the test Postgres, migrated
// and given its enforcer as core does it.
func TestBuildWiresVolumesIntoProjects(t *testing.T) {
	dsn := freshSchemaDSN(t)
	rec := &recordingVolumes{}
	var got volumes.Config
	old := newProvisioner
	newProvisioner = func(c volumes.Config) (server.ProjectVolumes, error) { got = c; return rec, nil }
	t.Cleanup(func() { newProvisioner = old })

	const admin = "100000000000000000001"
	w := declared(t, map[string]string{
		"HUDDLE_CREDENTIALS_KEY": validKey, "HUDDLE_VOLUMES_ENABLED": "true",
		"HUDDLE_VOLUMES_FILES_STORAGE_CLASS": "fast", "HUDDLE_VOLUMES_FILES_SIZE": "7Gi",
		"HUDDLE_VOLUMES_FILES_ACCESS_MODE":      "ReadWriteOnce",
		"HUDDLE_VOLUMES_SESSIONS_STORAGE_CLASS": "slow", "HUDDLE_VOLUMES_SESSIONS_SIZE": "3Gi",
	})
	w.adminSub = admin
	w.build(coreDeps(t, dsn, admin))
	if w.buildErr != nil {
		t.Fatal(w.buildErr)
	}
	d := w.d
	if d.projectHuddleMail == nil {
		t.Error("build did not wire the project Huddle Mail opt-in routes (IMM-2755)")
	}
	want := volumes.Config{Files: volumes.Volume{StorageClass: "fast", Size: "7Gi", AccessMode: "ReadWriteOnce"}, Sessions: volumes.Volume{StorageClass: "slow", Size: "3Gi", AccessMode: "ReadWriteMany"}, ClaudeAuth: volumes.Volume{StorageClass: "longhorn"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("provisioner config = %+v, want %+v", got, want)
	}
	d.sessions = sessionsOf{sessionID(1): admin}
	router, err := newRouter(d)
	if err != nil {
		t.Fatal(err)
	}
	h, err := router.Build(nil)
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: sessionID(1)})
		h.ServeHTTP(w, req)
		return w
	}
	// A new install has no organization (migration 000031): make one first.
	org := do(http.MethodPost, server.OrganizationsPath, `{"slug":"acme","name":"Acme"}`)
	if org.Code != http.StatusCreated {
		t.Fatalf("POST /orgs = %d %s", org.Code, org.Body)
	}
	created := do(http.MethodPost, server.OrganizationsPath+"/acme/projects", `{"slug":"a","name":"A"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("POST = %d %s", created.Code, created.Body)
	}
	id := between(created.Body.String(), `"id":"`, `"`)
	if del := do(http.MethodDelete, server.ProjectsPath+"/"+id, ""); del.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", del.Code, del.Body)
	}
	rec.mu.Lock()
	if len(rec.provisions) != 1 || rec.provisions[0] != id || len(rec.removes) != 1 || rec.removes[0] != id {
		t.Errorf("Provision %v, Remove %v; want each once for %s", rec.provisions, rec.removes, id)
	}
	rec.mu.Unlock()

	// connect wires the organizations API (IMM-2184), the organization slug
	// store, and the project organization store (IMM-2183) the way
	// production runs them: the admin binds an Organization Manager in the
	// organization, named by slug, and that binding then reaches a
	// project of it and lets the manager create one there.
	const orgManager = "100000000000000000002"
	d.sessions = sessionsOf{sessionID(1): admin, sessionID(2): orgManager}
	router, err = newRouter(d)
	if err != nil {
		t.Fatal(err)
	}
	if h, err = router.Build(nil); err != nil {
		t.Fatal(err)
	}
	as := func(n int, method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: sessionID(n)})
		h.ServeHTTP(w, req)
		return w
	}
	b := do(http.MethodPost, server.OrganizationsPath+"/acme/projects", `{"slug":"b","name":"B"}`)
	if b.Code != http.StatusCreated {
		t.Fatalf("POST b = %d %s", b.Code, b.Body)
	}
	if w := do(http.MethodPost, server.OrganizationsPath+"/acme/bindings", `{"subject":"`+orgManager+`","role":"`+db.OrganizationManagerRole+`"}`); w.Code != http.StatusCreated {
		t.Fatalf("bind the organization manager = %d %s", w.Code, w.Body)
	}
	if w := as(2, http.MethodPatch, server.ProjectsPath+"/"+between(b.Body.String(), `"id":"`, `"`), `{"name":"B2"}`); w.Code != http.StatusOK {
		t.Errorf("organization manager PATCH b = %d %s, want 200", w.Code, w.Body)
	}
	if w := as(2, http.MethodPost, server.OrganizationsPath+"/acme/projects", `{"slug":"c","name":"C"}`); w.Code != http.StatusCreated {
		t.Errorf("organization manager POST /orgs/acme/projects = %d %s, want 201", w.Code, w.Body)
	}
	// An organization delete runs in a transaction over the pool connect
	// opened (db.OrganizationStore).
	if w := do(http.MethodPost, server.OrganizationsPath, `{"slug":"tmp","name":"Tmp"}`); w.Code != http.StatusCreated {
		t.Fatalf("POST /orgs tmp = %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodDelete, server.OrganizationsPath+"/"+between(do(http.MethodGet, server.OrganizationsPath+"/tmp", "").Body.String(), `"id":"`, `"`), ""); w.Code != http.StatusNoContent {
		t.Errorf("DELETE /orgs/tmp = %d %s, want 204", w.Code, w.Body)
	}
}

// freshSchemaDSN creates an empty schema in the test Postgres, dropped when
// the test ends, and returns a DSN whose search_path is that schema, so
// connect's own migrations land there.
func freshSchemaDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("HUDDLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("HUDDLE_TEST_DATABASE_URL is not set; see deploy/test-services/README.md")
	}
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	schema := "t_" + hex.EncodeToString(buf)
	ident := pgx.Identifier{schema}.Sanitize()
	exec := func(sql string) error {
		c, err := pgx.Connect(context.Background(), dsn)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close(context.Background()) }()
		_, err = c.Exec(context.Background(), sql)
		return err
	}
	if err := exec("CREATE SCHEMA " + ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := exec("DROP SCHEMA " + ident + " CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(errors.New("HUDDLE_TEST_DATABASE_URL is not a URL"))
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// coreDeps is what core hands Options.Guard under serve: the database
// migrated by the app's migrations, its pool, and the enforcer built from the
// role graph with admin bound, as core's own connect does.
func coreDeps(t *testing.T, dsn, admin string) app.Deps {
	t.Helper()
	ctx := t.Context()
	if err := db.Migrate(ctx, dsn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pool, err := db.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e, err := coredb.NewEnforcer(ctx, pool, admin, roles.Roles(), coredb.WithPolicyWriteTimeout(db.PolicyWriteTimeout))
	if err != nil {
		t.Fatal(err)
	}
	return app.Deps{Pool: pool, Enforcer: e, Log: zap.NewNop()}
}

// TestServeRefusesAnOldStyleDatabase: core migrates without calling
// db.Migrate, so serve itself runs the old-ledger guard before core connects.
// A database with the old 33 migrations' tables fails with the "drop and
// recreate" message, and nothing is created: no app ledger (which would defeat
// the guard on the next start) and no casbin_rule.
func TestServeRefusesAnOldStyleDatabase(t *testing.T) {
	dsn := freshSchemaDSN(t)
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for _, q := range []string{
		`CREATE TABLE goose_db_version (id serial PRIMARY KEY, version_id bigint NOT NULL, is_applied boolean NOT NULL, tstamp timestamp DEFAULT now())`,
		`INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, true), (33, true)`,
		`CREATE TABLE providers (id uuid PRIMARY KEY)`,
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	cleanEnv(t)
	t.Setenv("HUDDLE_DATABASE_DSN", dsn)
	t.Setenv("HUDDLE_CREDENTIALS_KEY", validKey)
	err = runServe(ctx)
	if err == nil || !strings.Contains(err.Error(), "drop and recreate") || !strings.Contains(err.Error(), "old 33 migrations") {
		t.Fatalf("serve over an old-style database = %v, want the drop and recreate refusal", err)
	}
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name IN ('goose_app_version', 'casbin_rule')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("serve created %d of goose_app_version and casbin_rule (%v), want nothing", n, err)
	}
}

// classChecking is a provisioner that also answers CheckClaudeAuthClass.
type classChecking struct {
	recordingVolumes
	err error
}

func (c *classChecking) CheckClaudeAuthClass(context.Context) error { return c.err }

// TestBuildRefusesAClaudeAuthClassThatRetains (IMM-2956): a storage class
// whose reclaim policy keeps volumes would leave a deleted subscription's
// credential on disk, so startup fails naming the setting. The pool is a zero
// value that is never touched, as in TestBuildRefusesVolumesOutsideACluster.
func TestBuildRefusesAClaudeAuthClassThatRetains(t *testing.T) {
	old := newProvisioner
	var got volumes.Config
	newProvisioner = func(c volumes.Config) (server.ProjectVolumes, error) {
		got = c
		return &classChecking{err: errors.Join(volumes.ErrReclaimRetain, errors.New("nfs"))}, nil
	}
	t.Cleanup(func() { newProvisioner = old })
	w := buildWith(t, map[string]string{
		"HUDDLE_VOLUMES_ENABLED": "true", "HUDDLE_CREDENTIALS_KEY": validKey, "HUDDLE_CLAUDE_AUTH_STORAGE_CLASS": "nfs",
	}, app.Deps{Pool: new(pgxpool.Pool)})
	if w.buildErr == nil || !strings.Contains(w.buildErr.Error(), "HUDDLE_CLAUDE_AUTH_STORAGE_CLASS") || !errors.Is(w.buildErr, volumes.ErrReclaimRetain) {
		t.Fatalf("build = %v, want a refusal naming HUDDLE_CLAUDE_AUTH_STORAGE_CLASS", w.buildErr)
	}
	if got.ClaudeAuth.StorageClass != "nfs" {
		t.Errorf("the configured class reached the provisioner as %q, want nfs", got.ClaudeAuth.StorageClass)
	}
}

// TestBuildWarnsButStartsWhenTheClaudeAuthClassCannotBeRead: with no permission
// to read StorageClasses the policy is unknown, which is a warning, not a
// refusal, and subscriptions get their volumes.
func TestBuildWarnsButStartsWhenTheClaudeAuthClassCannotBeRead(t *testing.T) {
	dsn := freshSchemaDSN(t)
	old := newProvisioner
	newProvisioner = func(volumes.Config) (server.ProjectVolumes, error) {
		return &classChecking{err: errors.Join(volumes.ErrClassUnverified, errors.New("forbidden"))}, nil
	}
	t.Cleanup(func() { newProvisioner = old })
	const admin = "100000000000000000001"
	w := declared(t, map[string]string{"HUDDLE_CREDENTIALS_KEY": validKey, "HUDDLE_VOLUMES_ENABLED": "true"})
	w.adminSub = admin
	w.build(coreDeps(t, dsn, admin))
	if w.buildErr != nil {
		t.Fatalf("build = %v, want a warning only", w.buildErr)
	}
	if w.d.subscriptions == nil {
		t.Fatal("the subscriptions API was not wired")
	}
}

// TestBuildPassesTheExtraStorageClassAllowList: HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES
// reaches the provisioner's config as a trimmed list (IMM-3026).
func TestBuildPassesTheExtraStorageClassAllowList(t *testing.T) {
	old := newProvisioner
	var got volumes.Config
	newProvisioner = func(c volumes.Config) (server.ProjectVolumes, error) {
		got = c
		return nil, errors.New("stop here")
	}
	t.Cleanup(func() { newProvisioner = old })
	buildWith(t, map[string]string{
		"HUDDLE_VOLUMES_ENABLED": "true", "HUDDLE_CREDENTIALS_KEY": validKey,
		"HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES": " longhorn, nfs ,",
	}, app.Deps{Pool: new(pgxpool.Pool)})
	if want := []string{"longhorn", "nfs"}; !slices.Equal(got.ExtraStorageClasses, want) {
		t.Errorf("allow-list = %q, want %q", got.ExtraStorageClasses, want)
	}
}
