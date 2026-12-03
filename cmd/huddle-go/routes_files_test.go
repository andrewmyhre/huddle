package main

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
	"github.com/andrewmyhre/huddle/server"
)

// TestProjectFilesReadRoutesAreRegistered: the three read routes exist
// whether or not the files broker does (a nil reader), and refuse an
// anonymous caller.
func TestProjectFilesReadRoutesAreRegistered(t *testing.T) {
	router, err := newRouter(deps{
		sessions:     sessionsOf{},
		authorizer:   grantsOnly{},
		projectFiles: server.NewProjectFilesAPI(nil, nil),
	})
	if err != nil {
		t.Fatalf("newRouter: %v", err)
	}
	h, err := router.Build(zap.NewNop())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	const p = "/api/v1/projects/00000000-0000-4000-8000-000000000000/files"
	for _, path := range []string{p, p + "/content?path=a", p + "/download?path=a", p + "/zip?path=a", p + "/zip/preflight?path=a"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s = %d, want 401", path, rec.Code)
		}
	}
}

type fakeFolders struct{}

func (fakeFolders) Remove(context.Context, string) error { return nil }

type fakeReaderFolders struct{ fakeFolders }

func (fakeReaderFolders) List(context.Context, string, string) (*broker.ListResponse, error) {
	return &broker.ListResponse{}, nil
}

func (fakeReaderFolders) Content(context.Context, string, string, brokerclient.ReadOptions) (*brokerclient.Content, error) {
	return nil, errors.New("unused")
}

func (fakeReaderFolders) Download(context.Context, string, string, brokerclient.ReadOptions) (*brokerclient.Content, error) {
	return nil, errors.New("unused")
}

func TestFileReaderOf(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	log := zap.New(core)
	if got := fileReaderOf(nil, log); got != nil || logs.Len() != 0 {
		t.Fatalf("disabled broker: reader %v, %d log lines, want nil and none", got, logs.Len())
	}
	if got := fileReaderOf(fakeReaderFolders{}, log); got == nil || logs.Len() != 0 {
		t.Fatalf("reading broker: reader %v, %d log lines, want a reader and none", got, logs.Len())
	}
	if got := fileReaderOf(fakeFolders{}, log); got != nil {
		t.Fatalf("broker that cannot read gave reader %v", got)
	}
	if entries := logs.FilterLevelExact(zapcore.ErrorLevel).All(); len(entries) != 1 {
		t.Fatalf("error log lines = %d, want 1", len(entries))
	}
}

// filesReader answers every read with a small file, so a route that gets
// past the guard answers 200.
type filesReader struct{ calls int }

func (f *filesReader) List(context.Context, string, string) (*broker.ListResponse, error) {
	f.calls++
	return &broker.ListResponse{Entries: []broker.Entry{}}, nil
}

func (f *filesReader) read() (*brokerclient.Content, error) {
	f.calls++
	return &brokerclient.Content{Body: io.NopCloser(strings.NewReader("x")), Status: 200, Header: http.Header{}, MediaType: "image/png", Size: 1}, nil
}

func (f *filesReader) Content(context.Context, string, string, brokerclient.ReadOptions) (*brokerclient.Content, error) {
	return f.read()
}

func (f *filesReader) Download(context.Context, string, string, brokerclient.ReadOptions) (*brokerclient.Content, error) {
	return f.read()
}

func (f *filesReader) Zip(context.Context, string, []string) (*brokerclient.Content, error) {
	f.calls++
	return &brokerclient.Content{Body: io.NopCloser(strings.NewReader("PK")), Status: 200, Header: http.Header{}, Size: 2}, nil
}

func (f *filesReader) ZipPreflight(context.Context, string, []string) (*broker.ZipPreflight, error) {
	f.calls++
	return &broker.ZipPreflight{Files: 1}, nil
}

// tokenStore is an in-memory server.TokenStore that db.MintProjectToken can
// write to.
type tokenStore struct{ rows map[string]sqlc.ProjectToken }

func (s *tokenStore) CreateProjectToken(_ context.Context, a sqlc.CreateProjectTokenParams) (sqlc.ProjectToken, error) {
	row := sqlc.ProjectToken{ID: a.ID, Scope: a.Scope, OrganizationID: a.OrganizationID, ProjectID: a.ProjectID, Name: a.Name, SecretSha256: a.SecretSha256, Role: a.Role, CreatedBy: a.CreatedBy, ExpiresAt: a.ExpiresAt}
	s.rows[hex.EncodeToString(a.SecretSha256)] = row
	return row, nil
}

func (s *tokenStore) GetProjectTokenBySecret(_ context.Context, sum []byte) (sqlc.ProjectToken, error) {
	row, ok := s.rows[hex.EncodeToString(sum)]
	if !ok {
		return sqlc.ProjectToken{}, pgx.ErrNoRows
	}
	return row, nil
}

func (s *tokenStore) TouchProjectToken(context.Context, pgtype.UUID) (int64, error) { return 1, nil }

// TestProjectFilesReadPermission runs the real router over the real role
// definitions (in memory, no Postgres): a Contributor reads, a role without
// ProjectFiles: Read (Secrets Manager) is refused, so is a Contributor of
// another project, and so is every project token, own project or not.
func TestProjectFilesReadPermission(t *testing.T) {
	const projP, projQ = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range [][3]string{
		{"contrib", "Contributor", projP},
		{"viewer", "Secrets Manager", projP},
		{"contribQ", "Contributor", projQ},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	tokens := &tokenStore{rows: map[string]sqlc.ProjectToken{}}
	secrets := map[string]string{}
	for name, project := range map[string]string{"p": projP, "q": projQ} {
		var id pgtype.UUID
		if err := id.Scan(project); err != nil {
			t.Fatal(err)
		}
		secret, _, err := db.MintProjectToken(context.Background(), tokens, id, "tok-"+name, db.ProjectAgentClientRole, "contrib", time.Time{}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		secrets[name] = secret
	}
	reader := &filesReader{}
	authz := server.CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	router, err := newRouter(deps{
		sessions:   sessionsOf{sessionID(1): "contrib", sessionID(2): "viewer", sessionID(3): "contribQ"},
		authorizer: authz, tokens: tokens, tokenRoles: authz,
		projectFiles: server.NewProjectFilesAPI(reader, nil).WithZip(reader),
	})
	if err != nil {
		t.Fatalf("newRouter: %v", err)
	}
	h, err := router.Build(zap.NewNop())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, c := range []struct {
		who, cookie, bearer string
		want                int
	}{
		{"contributor", sessionID(1), "", http.StatusOK},
		{"role without the verb", sessionID(2), "", http.StatusForbidden},
		{"contributor of another project", sessionID(3), "", http.StatusForbidden},
		{"token of this project", "", secrets["p"], http.StatusForbidden},
		{"token of another project", "", secrets["q"], http.StatusForbidden},
	} {
		for _, route := range []string{"", "/content?path=a.png", "/download?path=a.png", "/zip?path=a.png", "/zip/preflight?path=a.png"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+projP+"/files"+route, nil)
			if c.cookie != "" {
				req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: c.cookie})
			}
			if c.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+c.bearer)
			}
			before := reader.calls
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("%s: GET files%s = %d, want %d: %s", c.who, route, rec.Code, c.want, rec.Body)
			}
			if got := reader.calls - before; (c.want == http.StatusOK) != (got == 1) {
				t.Errorf("%s: GET files%s made %d broker calls", c.who, route, got)
			}
		}
	}
}

// TestProjectFilesReadNeedsExactlyTheReadVerb: the real role graph cannot
// tell Read from the other verbs (Contributor holds all four), so this
// grants one verb at a time.
func TestProjectFilesReadNeedsExactlyTheReadVerb(t *testing.T) {
	router, err := newRouter(deps{
		sessions: sessionsOf{sessionID(1): "reader", sessionID(2): "creator", sessionID(3): "patcher", sessionID(4): "deleter"},
		authorizer: grantsOnly{
			"reader":  {"ProjectFiles: Read": true},
			"creator": {"ProjectFiles: Create": true},
			"patcher": {"ProjectFiles: Patch": true},
			"deleter": {"ProjectFiles: Delete": true},
		},
		projectFiles: server.NewProjectFilesAPI(&filesReader{}, nil).WithZip(&filesReader{}),
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := router.Build(zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	const p = "/api/v1/projects/11111111-1111-4111-8111-111111111111/files"
	for n, want := range map[int]int{1: http.StatusOK, 2: http.StatusForbidden, 3: http.StatusForbidden, 4: http.StatusForbidden} {
		for _, route := range []string{"", "/content?path=a.png", "/download?path=a.png", "/zip?path=a.png", "/zip/preflight?path=a.png"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, p+route, nil)
			req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: sessionID(n)})
			h.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Errorf("subject %d GET files%s = %d, want %d", n, route, rec.Code, want)
			}
		}
	}
}

// TestFilesContentPathServesReadAndWrite: GET (view), POST (create) and PUT
// (replace) share .../files/content, and each is its own route (401 for an
// anonymous caller, not 405).
func TestFilesContentPathServesReadAndWrite(t *testing.T) {
	router, err := newRouter(deps{
		sessions: sessionsOf{}, authorizer: grantsOnly{},
		projectFiles: server.NewProjectFilesAPI(nil, nil),
		filesWrite:   server.NewFilesWriteAPI(nil, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := router.Build(zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(m, "/api/v1/projects/00000000-0000-4000-8000-000000000000/files/content?path=a", nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s files/content = %d, want 401", m, rec.Code)
		}
	}
}

// fakeFullFolders can read, zip and write; fakeReaderFolders only reads.
type fakeFullFolders struct {
	fakeReaderFolders
	server.ProjectFileZipper
	server.FilesWriter
}

func TestFileWriterAndZipperOf(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	log := zap.New(core)
	if fileWriterOf(nil, log) != nil || fileZipperOf(nil, log) != nil || logs.Len() != 0 {
		t.Fatalf("disabled broker: want nil and no log, got %d lines", logs.Len())
	}
	if fileWriterOf(fakeFullFolders{}, log) == nil || fileZipperOf(fakeFullFolders{}, log) == nil || logs.Len() != 0 {
		t.Fatalf("capable broker: want both and no log, got %d lines", logs.Len())
	}
	if fileWriterOf(fakeReaderFolders{}, log) != nil || fileZipperOf(fakeReaderFolders{}, log) != nil {
		t.Fatal("a broker that cannot write or zip gave one")
	}
	errs := logs.FilterLevelExact(zapcore.ErrorLevel).All()
	if len(errs) != 2 || !strings.Contains(errs[0].Message, "write") || !strings.Contains(errs[1].Message, "zip") {
		t.Fatalf("error lines = %v, want one about writing and one about zipping", errs)
	}
}

// TestFilesAPIsLogsEachMissingCapability: the one place the three routes
// are wired logs an error per capability a configured broker lacks, and a
// broker with all three logs nothing.
func TestFilesAPIsLogsEachMissingCapability(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	log := zap.New(core)
	if r, w := filesAPIs(nil, log); r == nil || w == nil || logs.Len() != 0 {
		t.Fatalf("disabled: %v %v %d", r, w, logs.Len())
	}
	if r, w := filesAPIs(fakeFullFolders{}, log); r == nil || w == nil || logs.Len() != 0 {
		t.Fatalf("full: %v %v %d", r, w, logs.Len())
	}
	filesAPIs(fakeFolders{}, log)
	if got := logs.FilterLevelExact(zapcore.ErrorLevel).Len(); got != 3 {
		t.Fatalf("error lines for a broker that can do nothing = %d, want 3 (read, zip, write)", got)
	}
}

// TestZipRoutePermissions (IMM-2428): both zip routes are registered at
// their paths and need exactly ProjectFiles: Read in the project, no more.
func TestZipRoutePermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectFiles: server.NewProjectFilesAPI(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	want := server.InProject(server.Permission{Resource: server.ProjectFiles, Verb: server.Read})
	for id, path := range map[string]string{"zip-project-files": server.ProjectFileZipPath, "zip-project-files-preflight": server.ProjectFileZipPreflightPath} {
		r, ok := got[id]
		if !ok || r.Method != http.MethodGet || r.Path != path || r.Permission != want {
			t.Errorf("route %s = %+v (registered %v), want GET %s with ProjectFiles: Read in the project", id, r, ok, path)
		}
	}
}
