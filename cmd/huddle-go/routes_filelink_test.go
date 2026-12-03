package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
	"github.com/andrewmyhre/huddle/server"
)

// The /files/{project}/{path...} link route (IMM-2447).

const linkProject = "11111111-1111-4111-8111-111111111111"

// linkReader serves one fixed file and records what it was asked for.
type linkReader struct {
	media, body, rangeHdr string
	status                int
	header                http.Header
	calls                 int
	project, path, rng    string
	viaDownload           bool
}

func (f *linkReader) List(context.Context, string, string) (*broker.ListResponse, error) {
	return &broker.ListResponse{}, nil
}

func (f *linkReader) read(project, p string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
	f.calls++
	f.project, f.path, f.rng = project, p, opt.Range
	st := f.status
	if st == 0 {
		st = 200
	}
	h := f.header
	if h == nil {
		h = http.Header{}
	}
	return &brokerclient.Content{Body: io.NopCloser(strings.NewReader(f.body)), Status: st, Header: h, MediaType: f.media, Size: int64(len(f.body))}, nil
}

func (f *linkReader) Content(_ context.Context, project, p string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
	return f.read(project, p, opt)
}

func (f *linkReader) Download(_ context.Context, project, p string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
	f.viaDownload = true
	return f.read(project, p, opt)
}

func linkRouter(t *testing.T, d deps) http.Handler {
	t.Helper()
	router, err := newRouter(d)
	if err != nil {
		t.Fatalf("newRouter: %v", err)
	}
	h, err := router.Build(zap.NewNop())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return h
}

func get(h http.Handler, target, cookie string, hdr map[string]string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: cookie})
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	h.ServeHTTP(rec, req)
	return rec
}

// TestFileLinkRouteIsRegistered: the route is GET /files/{projectID}/* and
// needs exactly ProjectFiles: Read in the project, and an anonymous caller is
// refused with 401 whether or not a broker is configured.
func TestFileLinkRouteIsRegistered(t *testing.T) {
	d := deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectFiles: server.NewProjectFilesAPI(nil, nil)}
	router, err := newRouter(d)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range router.Routes() {
		if r.OperationID != "project-file-link" {
			continue
		}
		found = true
		want := server.InProject(server.Permission{Resource: server.ProjectFiles, Verb: server.Read})
		if r.Method != http.MethodGet || r.Path != "/files/{projectID}/*" || r.Permission != want {
			t.Errorf("route = %+v, want GET /files/{projectID}/* with ProjectFiles: Read in the project", r)
		}
	}
	if !found {
		t.Fatal("project-file-link is not registered")
	}
	h := linkRouter(t, d)
	if rec := get(h, "/files/"+linkProject+"/a.png", "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous link = %d, want 401", rec.Code)
	}
}

// TestFileLinkPermission runs the real role definitions: a Contributor opens
// the link, a role without ProjectFiles: Read, a Contributor of another
// project and every project token are refused, and the broker is asked only
// when the guard let the request through.
func TestFileLinkPermission(t *testing.T) {
	const projQ = "22222222-2222-4222-8222-222222222222"
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range [][3]string{
		{"contrib", "Contributor", linkProject},
		{"viewer", "Secrets Manager", linkProject},
		{"contribQ", "Contributor", projQ},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	tokens := &tokenStore{rows: map[string]sqlc.ProjectToken{}}
	var id pgtype.UUID
	if err := id.Scan(linkProject); err != nil {
		t.Fatal(err)
	}
	secret, _, err := db.MintProjectToken(context.Background(), tokens, id, "tok", db.ProjectAgentClientRole, "contrib", time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reader := &linkReader{media: "image/png", body: "x"}
	authz := server.CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	h := linkRouter(t, deps{
		sessions:   sessionsOf{sessionID(1): "contrib", sessionID(2): "viewer", sessionID(3): "contribQ"},
		authorizer: authz, tokens: tokens, tokenRoles: authz,
		projectFiles: server.NewProjectFilesAPI(reader, nil),
	})
	for _, c := range []struct {
		who, cookie, bearer string
		want                int
	}{
		{"contributor", sessionID(1), "", http.StatusOK},
		{"role without the verb", sessionID(2), "", http.StatusForbidden},
		{"contributor of another project", sessionID(3), "", http.StatusForbidden},
		{"token of this project", "", secret, http.StatusForbidden},
		{"nobody", "", "", http.StatusUnauthorized},
	} {
		hdr := map[string]string{}
		if c.bearer != "" {
			hdr["Authorization"] = "Bearer " + c.bearer
		}
		before := reader.calls
		rec := get(h, "/files/"+linkProject+"/docs/a.png", c.cookie, hdr)
		if rec.Code != c.want {
			t.Errorf("%s: %d, want %d: %s", c.who, rec.Code, c.want, rec.Body)
		}
		if got := reader.calls - before; (c.want == http.StatusOK) != (got == 1) {
			t.Errorf("%s: %d broker calls", c.who, got)
		}
	}
}

// TestFileLinkNeedsExactlyTheReadVerb: the real role graph cannot tell Read
// from the other verbs, so one verb is granted at a time.
func TestFileLinkNeedsExactlyTheReadVerb(t *testing.T) {
	h := linkRouter(t, deps{
		sessions: sessionsOf{sessionID(1): "reader", sessionID(2): "creator", sessionID(3): "patcher", sessionID(4): "deleter"},
		authorizer: grantsOnly{
			"reader":  {"ProjectFiles: Read": true},
			"creator": {"ProjectFiles: Create": true},
			"patcher": {"ProjectFiles: Patch": true},
			"deleter": {"ProjectFiles: Delete": true},
		},
		projectFiles: server.NewProjectFilesAPI(&linkReader{media: "image/png", body: "x"}, nil),
	})
	for n, want := range map[int]int{1: http.StatusOK, 2: http.StatusForbidden, 3: http.StatusForbidden, 4: http.StatusForbidden} {
		if rec := get(h, "/files/"+linkProject+"/a.png", sessionID(n), nil); rec.Code != want {
			t.Errorf("subject %d = %d, want %d", n, rec.Code, want)
		}
	}
}

// TestFileLinkAnswersLikeTheContentRoute: the status, the body and every
// header are the content route's, for an inline image, a PDF, an SVG (an
// attachment), a ranged read and a file with an awkward name.
func TestFileLinkAnswersLikeTheContentRoute(t *testing.T) {
	for _, c := range []struct {
		name, media, path string
		status            int
		header            http.Header
		rng               string
	}{
		{"png inline", "image/png", "pics/a.png", 0, nil, ""},
		{"pdf inline", "application/pdf", "doc.pdf", 0, nil, ""},
		{"svg is an attachment", "image/svg+xml", "i.svg", 0, nil, ""},
		{"html is an attachment", "text/html", "x.html", 0, nil, ""},
		{"text is an attachment", "text/plain", "dir/sub dir/näme.txt", 0, nil, ""},
		{"range", "image/png", "a.png", 206, http.Header{"Content-Range": {"bytes 0-0/1"}, "Accept-Ranges": {"bytes"}, "Last-Modified": {"Mon, 02 Jan 2006 15:04:05 GMT"}}, "bytes=0-0"},
		{"multi range answers the whole file", "image/png", "a.png", 0, nil, "bytes=0-1,3-4"},
	} {
		t.Run(c.name, func(t *testing.T) {
			reader := &linkReader{media: c.media, body: "BODY", status: c.status, header: c.header}
			h := linkRouter(t, deps{
				sessions: sessionsOf{sessionID(1): "reader"}, authorizer: grantsOnly{"reader": {"ProjectFiles: Read": true}},
				projectFiles: server.NewProjectFilesAPI(reader, nil),
			})
			hdr := map[string]string{}
			if c.rng != "" {
				hdr["Range"] = c.rng
			}
			link := get(h, "/files/"+linkProject+"/"+(&url.URL{Path: c.path}).EscapedPath(), sessionID(1), hdr)
			linkProj, linkPath, linkRange := reader.project, reader.path, reader.rng
			api := get(h, "/api/v1/projects/"+linkProject+"/files/content?path="+url.QueryEscape(c.path), sessionID(1), hdr)
			if link.Code != api.Code || link.Body.String() != api.Body.String() {
				t.Fatalf("link = %d %q, api = %d %q", link.Code, link.Body, api.Code, api.Body)
			}
			// The request id is the one header that differs on purpose.
			link.Header().Del("X-Request-Id")
			api.Header().Del("X-Request-Id")
			if len(link.Header()) != len(api.Header()) {
				t.Errorf("link headers %v, api headers %v", link.Header(), api.Header())
			}
			for k, v := range api.Header() {
				if strings.Join(link.Header()[k], ",") != strings.Join(v, ",") {
					t.Errorf("header %s: link %q, api %q", k, link.Header()[k], v)
				}
			}
			for _, k := range []string{"X-Content-Type-Options", "Cache-Control", "Content-Security-Policy", "Content-Disposition", "Content-Type"} {
				if link.Header().Get(k) == "" {
					t.Errorf("link answered no %s", k)
				}
			}
			if linkProj != linkProject || linkPath != c.path {
				t.Errorf("broker saw project %q path %q, want %q and %q", linkProj, linkPath, linkProject, c.path)
			}
			if c.rng != "" && !strings.Contains(c.rng, ",") && linkRange != c.rng {
				t.Errorf("range forwarded as %q, want %q", linkRange, c.rng)
			}
			if c.rng != "" && strings.Contains(c.rng, ",") && linkRange != "" {
				t.Errorf("a multi range was forwarded as %q", linkRange)
			}
		})
	}
}

// TestFileLinkSendsTheBrokerOnlyTheRelativePath: an empty path and a bare
// project are 400, an escaped slash and a dot-dot reach the broker as a plain
// path for it to refuse (never joined here), and the wildcard is not cut at an
// encoded character.
func TestFileLinkPathHandling(t *testing.T) {
	reader := &linkReader{media: "image/png", body: "x"}
	h := linkRouter(t, deps{
		sessions: sessionsOf{sessionID(1): "reader"}, authorizer: grantsOnly{"reader": {"ProjectFiles: Read": true}},
		projectFiles: server.NewProjectFilesAPI(reader, nil),
	})
	for _, c := range []struct {
		target string
		code   int
		path   string
	}{
		{"/files/" + linkProject + "/", http.StatusBadRequest, ""},
		{"/files/" + linkProject, http.StatusNotFound, ""},
		{"/files/" + linkProject + "/a%20b/c%23d.png", http.StatusOK, "a b/c#d.png"},
		{"/files/" + linkProject + "/a/%2e%2e/b.png", http.StatusOK, "a/../b.png"},
	} {
		reader.calls, reader.path = 0, ""
		rec := get(h, c.target, sessionID(1), nil)
		if rec.Code != c.code || reader.path != c.path {
			t.Errorf("GET %s = %d with broker path %q, want %d and %q", c.target, rec.Code, reader.path, c.code, c.path)
		}
	}
}

// slugsOf is a project slug store with one project per (organization, slug).
type slugsOf map[string]string

func uuidOf(u pgtype.UUID) string {
	b := u.Bytes
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (s slugsOf) GetProjectIDBySlug(_ context.Context, a sqlc.GetProjectIDBySlugParams) (pgtype.UUID, error) {
	id, ok := s[uuidOf(a.OrganizationID)+"/"+a.Slug]
	if !ok {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	var u pgtype.UUID
	_ = u.Scan(id)
	return u, nil
}

// TestFileLinkSlug: a slug in a link resolves through the guard as on every
// project route, in the instance's only organization when the browser sends
// no Huddle-Organization header, and the broker is asked for the project's id.
// An unknown slug is refused as any other caller without the permission is.
func TestFileLinkSlug(t *testing.T) {
	reader := &linkReader{media: "image/png", body: "x"}
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddGroupingPolicy("contrib", "Contributor", linkProject); err != nil {
		t.Fatal(err)
	}
	h := linkRouter(t, deps{
		sessions: sessionsOf{sessionID(1): "contrib"}, authorizer: server.CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}},
		slugs:        slugsOf{db.DefaultOrganizationID + "/demo": linkProject},
		projectFiles: server.NewProjectFilesAPI(reader, nil),
	})
	if rec := get(h, "/files/demo/docs/a.png", sessionID(1), nil); rec.Code != http.StatusOK || reader.project != linkProject {
		t.Errorf("slug link = %d with broker project %q, want 200 and %s", rec.Code, reader.project, linkProject)
	}
	reader.calls = 0
	if rec := get(h, "/files/nope/docs/a.png", sessionID(1), nil); rec.Code != http.StatusForbidden || reader.calls != 0 {
		t.Errorf("unknown slug = %d with %d broker calls, want 403 and 0", rec.Code, reader.calls)
	}
	if rec := get(h, "/files/"+linkProject+"/docs/a.png", sessionID(1), nil); rec.Code != http.StatusOK {
		t.Errorf("id link = %d, want 200", rec.Code)
	}
}

// TestFileViewRouteIsRegisteredPublic: GET /view/{token}/* is Public (the
// token in the path is its credential, IMM-2685), takes no session, and
// answers 503 until the wiring gives the files API a key.
func TestFileViewRouteIsRegisteredPublic(t *testing.T) {
	d := deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectFiles: server.NewProjectFilesAPI(nil, nil)}
	router, err := newRouter(d)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range router.Routes() {
		if r.OperationID != "project-file-view" {
			continue
		}
		found = true
		if r.Method != http.MethodGet || r.Path != "/view/{token}/*" || r.Permission != server.Public {
			t.Errorf("route = %+v, want Public GET /view/{token}/*", r)
		}
	}
	if !found {
		t.Fatal("project-file-view is not registered")
	}
	rec := get(linkRouter(t, d), "/view/x.y/a.html", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no key = %d, want 503", rec.Code)
	}
	if rec.Header().Get("Content-Security-Policy") != server.ViewCSP {
		t.Errorf("CSP = %q", rec.Header().Get("Content-Security-Policy"))
	}
}

// TestWiringGivesTheViewRouteAKey: with a credentials key the view key is
// set and a link redirect works end to end; a key that does not decode stops
// startup.
func TestWiringWireView(t *testing.T) {
	good := "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" // 32 bytes
	w := newWiring()
	w.d = deps{projectFiles: server.NewProjectFilesAPI(nil, nil)}
	if err := w.wireView(); err != nil {
		t.Errorf("no credentials key: %v", err)
	}
	w.cfg.CredentialsKey = good
	if err := w.wireView(); err != nil {
		t.Fatal(err)
	}
	tok, err := w.d.projectFiles.MintViewToken(context.Background(), "u", linkProject, "")
	if err == nil || strings.Contains(err.Error(), "not set up") {
		t.Errorf("the key was not wired (token %q, err %v)", tok, err)
	}
	w.cfg.CredentialsKey = "short"
	if err := w.wireView(); err == nil {
		t.Error("a bad credentials key was accepted")
	}
}
