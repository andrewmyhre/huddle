package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// The view route and the ?view=1 link (IMM-2685).

var viewTestKey = []byte("0123456789abcdef0123456789abcdef")

// viewRig is a router with the link route and the view route over a fake
// broker, a movable clock and a revocable grant.
type viewRig struct {
	h      http.Handler
	reader *fakeReadFiles
	authz  *domainGrants
	store  *memStore
	api    *ProjectFilesAPI
	now    time.Time
	// files maps a path to its media type; every file's body is "BODY".
	files map[string]string
	// blocked, when set, is what the Access asks about blocked users.
	blocked *BlockedUsers
	// bodies maps a path to its body, where "BODY" is not wanted.
	bodies map[string]string
	// log is what the access log wrote.
	log bytes.Buffer
}

func newViewRig(t *testing.T) *viewRig {
	t.Helper()
	rig := &viewRig{
		now:   time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC),
		authz: &domainGrants{},
		store: newMemStore(),
		files: map[string]string{
			"docs/index.html": "text/html; charset=utf-8", "docs/style.css": "text/css; charset=utf-8",
			"docs/app.js": "text/javascript; charset=utf-8", "docs/data.json": "application/json",
			"docs/n.txt": "text/plain; charset=utf-8", "docs/read.md": "text/markdown",
			"docs/sub/deep.html": "text/html; charset=utf-8",
			"docs/a.png":         "image/png", "docs/p.jpg": "image/jpeg", "docs/i.svg": "image/svg+xml",
			"docs/f.woff2": "font/woff2", "docs/g.ttf": "application/octet-stream",
			"docs/bin.dat": "application/octet-stream", "docs/x.pdf": "application/pdf",
			"docs/z.zip": "application/zip", "docs/odd.wasm": "application/wasm",
			"other/secret.html": "text/html; charset=utf-8", "docsx/leak.html": "text/html; charset=utf-8",
			"top.html":   "text/html; charset=utf-8",
			"docs/d.xml": "text/xml; charset=utf-8", "docs/t.csv": "text/csv; charset=utf-8",
			"docs/c.yaml": "application/yaml", "docs/u.weird": "text/x-unknown",
		},
	}
	rig.authz.set(grantsIn(readProject, filesRead))
	rig.reader = &fakeReadFiles{content: func(project, path string, _ brokerclient.ReadOptions) (*brokerclient.Content, error) {
		mt, ok := rig.files[path]
		if !ok {
			return nil, brokerErr(brokerclient.ErrNotFound, 404)
		}
		if b, ok := rig.bodies[path]; ok {
			return contentOf(mt, b), nil
		}
		return contentOf(mt, "BODY"), nil
	}}
	r := NewRouter("t", "0").WithAuth(rig.store, rig.authz)
	rig.api = NewProjectFilesAPI(rig.reader, nil).WithView(viewTestKey, r.Access).withViewClock(func() time.Time { return rig.now })
	if err := RegisterHandler(r, Operation{OperationID: "link", Method: http.MethodGet, Path: ProjectFileLinkPath, Permission: InProject(filesRead)}, rig.api.LinkHandler()); err != nil {
		t.Fatal(err)
	}
	if err := RegisterHandler(r, Operation{OperationID: "view", Method: http.MethodGet, Path: ViewPath, Permission: Public}, rig.api.ViewHandler()); err != nil {
		t.Fatal(err)
	}
	rig.h = mustBuild(t, r, bufferLogger(&rig.log))
	return rig
}

// mint returns a token for the test user over dir in readProject.
func (r *viewRig) mint(t *testing.T, dir string) string {
	t.Helper()
	tok, err := r.api.MintViewToken(context.Background(), testSub, readProject, dir)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// get sends a GET; cookie is the session id to send, or "" for none.
func (r *viewRig) get(target, cookie string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	}
	r.h.ServeHTTP(rec, req)
	return rec
}

func (r *viewRig) view(tok, path string) *httptest.ResponseRecorder {
	return r.get("/view/"+tok+"/"+path, "")
}

// assertViewHeaders pins what every /view/ response carries, any status.
func assertViewHeaders(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	for k, want := range map[string]string{
		"Content-Security-Policy": ViewCSP,
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"Cache-Control":           "private, no-store",
	} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s: %s = %q, want %q", what, k, got, want)
		}
	}
	if c := rec.Header().Values("Set-Cookie"); len(c) != 0 {
		t.Errorf("%s: Set-Cookie %q", what, c)
	}
}

func TestViewServesAFileWithItsRealTypeInASandbox(t *testing.T) {
	rig := newViewRig(t)
	tok := rig.mint(t, "docs")
	for _, c := range []struct{ path, ct string }{
		{"docs/index.html", "text/html; charset=utf-8"},
		{"docs/style.css", "text/css; charset=utf-8"},
		{"docs/app.js", "text/javascript; charset=utf-8"},
		{"docs/data.json", "application/json"},
		{"docs/n.txt", "text/plain; charset=utf-8"},
		{"docs/a.png", "image/png"},
		{"docs/p.jpg", "image/jpeg"},
		{"docs/i.svg", "image/svg+xml"},
		{"docs/f.woff2", "font/woff2"},
		{"docs/g.ttf", "font/ttf"}, // typed by extension: the broker's host may not know fonts
		// Text types off the original list are plain text, not a 415 (IMM-2687).
		{"docs/d.xml", "text/plain; charset=utf-8"},
		{"docs/t.csv", "text/plain; charset=utf-8"},
		{"docs/c.yaml", "text/plain; charset=utf-8"},
		{"docs/u.weird", "text/plain; charset=utf-8"},
		{"docs/sub/deep.html", "text/html; charset=utf-8"},
	} {
		rec := rig.view(tok, c.path)
		if rec.Code != http.StatusOK || rec.Body.String() != "BODY" {
			t.Errorf("%s: %d %q", c.path, rec.Code, rec.Body)
			continue
		}
		assertViewHeaders(t, c.path, rec)
		if got := rec.Header().Get("Content-Type"); got != c.ct {
			t.Errorf("%s: Content-Type = %q, want %q", c.path, got, c.ct)
		}
		if got := rec.Header().Get("Content-Disposition"); got != "inline" {
			t.Errorf("%s: Content-Disposition = %q", c.path, got)
		}
		if got := rec.Header().Get("Content-Length"); got != "4" {
			t.Errorf("%s: Content-Length = %q", c.path, got)
		}
	}
	// The broker is asked for the token's project and the exact path.
	last := rig.reader.calls[len(rig.reader.calls)-1]
	if last != "content "+readProject+" docs/sub/deep.html" {
		t.Errorf("broker call %q", last)
	}
}

func TestViewTypesOffTheAllowListAreRefused(t *testing.T) {
	rig := newViewRig(t)
	tok := rig.mint(t, "docs")
	for _, p := range []string{"docs/bin.dat", "docs/x.pdf", "docs/z.zip", "docs/odd.wasm"} {
		rec := rig.view(tok, p)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s = %d, want 415", p, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "BODY") {
			t.Errorf("%s: the file's bytes were sent", p)
		}
		assertViewHeaders(t, p, rec)
	}
}

func TestViewSandboxNeverAllowsSameOrigin(t *testing.T) {
	if strings.Contains(ViewSandboxFlags, "allow-same-origin") || strings.Contains(ViewCSP, "allow-same-origin") {
		t.Fatalf("the sandbox gives the page the app's origin back: %q", ViewCSP)
	}
	want := "sandbox allow-scripts allow-popups; default-src 'self' data: blob:; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; frame-ancestors 'self'"
	if ViewCSP != want {
		t.Errorf("ViewCSP = %q, want %q", ViewCSP, want)
	}
}

// Every refusal carries the headers too, so an error page cannot be framed
// or sniffed either.
func TestViewRefusals(t *testing.T) {
	rig := newViewRig(t)
	tok := rig.mint(t, "docs")
	body, mac, _ := strings.Cut(tok, ".")

	flip := func(s string) string {
		b := []byte(s)
		if b[0] == 'A' {
			b[0] = 'B'
		} else {
			b[0] = 'A'
		}
		return string(b)
	}
	// A payload naming another project, with the real token's mac.
	var c viewClaims
	raw, _ := base64.RawURLEncoding.DecodeString(body)
	_ = json.Unmarshal(raw, &c)
	c.Project = otherProject
	swapped, _ := json.Marshal(c)
	swappedBody := base64.RawURLEncoding.EncodeToString(swapped)
	// A well-signed token under a key that is not ours.
	foreign := signViewToken([]byte("a different key, also 32 bytes!!"), viewClaims{V: viewTokenVersion, User: testSub, Project: readProject, Dir: "docs", Expires: rig.now.Add(time.Hour).Unix()})
	// A well-signed token of another version, and one with no user.
	v2 := signViewToken(viewTestKey, viewClaims{V: viewTokenVersion + 1, User: testSub, Project: readProject, Dir: "docs", Expires: rig.now.Add(time.Hour).Unix()})
	nouser := signViewToken(viewTestKey, viewClaims{V: viewTokenVersion, Project: readProject, Dir: "docs", Expires: rig.now.Add(time.Hour).Unix()})
	noproj := signViewToken(viewTestKey, viewClaims{V: viewTokenVersion, User: testSub, Dir: "docs", Expires: rig.now.Add(time.Hour).Unix()})

	for _, c := range []struct {
		name, tok, path string
		want            int
	}{
		{"forged mac", body + "." + flip(mac), "docs/index.html", 403},
		{"forged payload", flip(body) + "." + mac, "docs/index.html", 403},
		{"last character of the payload changed", body[:len(body)-1] + lastOther(body) + "." + mac, "docs/index.html", 403},
		{"another project with the old mac", swappedBody + "." + mac, "docs/index.html", 403},
		{"signed with another key", foreign, "docs/index.html", 403},
		{"another version", v2, "docs/index.html", 403},
		{"no user", nouser, "docs/index.html", 403},
		{"no project", noproj, "docs/index.html", 403},
		{"no mac", body, "docs/index.html", 403},
		{"empty mac", body + ".", "docs/index.html", 403},
		{"garbage", "x", "docs/index.html", 403},
		{"outside the folder", tok, "top.html", 403},
		{"a sibling with the folder's name as a prefix", tok, "docsx/leak.html", 403},
		{"a sibling folder", tok, "other/secret.html", 403},
		{"dot dot", tok, "docs/../other/secret.html", 400},
		{"dot dot at the start", tok, "../docs/index.html", 400},
		{"encoded dot dot", tok, "docs/%2e%2e/other/secret.html", 400},
		{"encoded dot dot and slash", tok, "docs%2f%2e%2e%2fother%2fsecret.html", 400},
		{"double encoded dot dot", tok, "docs/%252e%252e/other/secret.html", 400},
		{"single dot", tok, "docs/./index.html", 400},
		{"empty segment", tok, "docs//index.html", 400},
		{"absolute path", tok, "/etc/passwd", 400},
		{"backslash", tok, "docs%5c..%5cother%5csecret.html", 400},
		{"NUL", tok, "docs/index.html%00.png", 400},
		{"newline", tok, "docs/a%0ab.html", 400},
		{"a folder, not a file", tok, "docs/", 400},
		{"no path", tok, "", 400},
	} {
		before := len(rig.reader.calls)
		rec := rig.view(c.tok, c.path)
		if rec.Code != c.want {
			t.Errorf("%s: %d, want %d: %s", c.name, rec.Code, c.want, rec.Body)
		}
		assertViewHeaders(t, c.name, rec)
		if len(rig.reader.calls) != before {
			t.Errorf("%s: the broker was asked: %v", c.name, rig.reader.calls[before:])
		}
	}
}

// A token minted for a folder serves nothing above it, and a token for the
// whole project serves any path.
func TestViewDirectoryScope(t *testing.T) {
	rig := newViewRig(t)
	if rec := rig.view(rig.mint(t, ""), "other/secret.html"); rec.Code != 200 {
		t.Errorf("project-wide token = %d", rec.Code)
	}
	if rec := rig.view(rig.mint(t, "docs/sub"), "docs/index.html"); rec.Code != 403 {
		t.Errorf("a deeper folder's token reached its parent: %d", rec.Code)
	}
	if rec := rig.view(rig.mint(t, "docs/sub"), "docs/sub/deep.html"); rec.Code != 200 {
		t.Errorf("a deeper folder's token = %d", rec.Code)
	}
}

func TestViewExpiry(t *testing.T) {
	rig := newViewRig(t)
	tok := rig.mint(t, "docs")
	rig.now = rig.now.Add(ViewTokenTTL - time.Second)
	if rec := rig.view(tok, "docs/index.html"); rec.Code != 200 {
		t.Fatalf("just before expiry = %d", rec.Code)
	}
	rig.now = rig.now.Add(time.Second)
	rec := rig.view(tok, "docs/index.html")
	if rec.Code != http.StatusGone {
		t.Errorf("at expiry = %d, want 410", rec.Code)
	}
	assertViewHeaders(t, "expired", rec)
	if ViewTokenTTL != time.Hour {
		t.Errorf("ViewTokenTTL = %v, the owner's answer is 1 hour", ViewTokenTTL)
	}
}

// The permission is asked on every request, for the token's user in the
// token's project: not the cookie's user and not a project the token was not
// minted for.
func TestViewRechecksMembershipOnEveryRequest(t *testing.T) {
	rig := newViewRig(t)
	tok := rig.mint(t, "docs")
	if rec := rig.view(tok, "docs/index.html"); rec.Code != 200 {
		t.Fatalf("before revocation = %d", rec.Code)
	}
	rig.authz.set(nil) // membership revoked
	rec := rig.view(tok, "docs/index.html")
	if rec.Code != http.StatusForbidden {
		t.Errorf("after revocation = %d, want 403", rec.Code)
	}
	assertViewHeaders(t, "revoked", rec)
	rig.authz.set(grantsIn(readProject, filesRead))
	if rec := rig.view(tok, "docs/index.html"); rec.Code != 200 {
		t.Errorf("after the grant returns = %d", rec.Code)
	}
}

func TestViewIsPerProject(t *testing.T) {
	rig := newViewRig(t)
	// Read in another project only: no token for readProject.
	rig.authz.set(grantsIn(otherProject, filesRead))
	if _, err := rig.api.MintViewToken(context.Background(), testSub, readProject, "docs"); err == nil {
		t.Error("a token was minted without Read in the project")
	}
	// A token for the project it holds is refused once that grant is gone,
	// even though the user holds Read elsewhere.
	rig.authz.set(grantsIn(readProject, filesRead))
	tok := rig.mint(t, "docs")
	rig.authz.set(grantsIn(otherProject, filesRead))
	if rec := rig.view(tok, "docs/index.html"); rec.Code != 403 {
		t.Errorf("Read in another project let the token through: %d", rec.Code)
	}
	// The broker is only ever asked for the token's own project.
	rig.authz.set(grantsIn(readProject, filesRead))
	_ = rig.view(tok, "docs/index.html")
	for _, c := range rig.reader.calls {
		if !strings.HasPrefix(c, "content "+readProject+" ") {
			t.Errorf("broker call %q is not for the token's project", c)
		}
	}
}

func TestViewRefusesABlockedUser(t *testing.T) {
	// The real Access: a blocked user holds nothing.
	a := NewAccess().WithAuth(allowAll{}).WithBlocked(blockedSet{testSub: true})
	if ok, _ := a.CanReadProjectFiles(context.Background(), testSub, readProject); ok {
		t.Error("a blocked user may read")
	}
	if ok, _ := a.CanReadProjectFiles(context.Background(), "someone", readProject); !ok {
		t.Error("an unblocked user may not read")
	}
	if ok, _ := a.CanReadProjectFiles(context.Background(), "someone", "not-an-id"); ok {
		t.Error("a path that names no project may be read")
	}
	if ok, _ := a.CanReadProjectFiles(context.Background(), "", readProject); ok {
		t.Error("no subject may read")
	}
	if ok, _ := NewAccess().CanReadProjectFiles(context.Background(), "someone", readProject); ok {
		t.Error("an Access with no authorizer allowed a read")
	}
}

type blockedSet map[string]bool

func (b blockedSet) IsBlocked(sub string) bool { return b[sub] }

func TestViewAnAuthorizerFailureIsNotAGrant(t *testing.T) {
	a := NewAccess().WithAuth(failingAuthz{})
	if ok, err := a.CanReadProjectFiles(context.Background(), "u", readProject); ok || err == nil {
		t.Errorf("ok=%v err=%v", ok, err)
	}
	rig := newViewRig(t)
	tok := rig.mint(t, "docs")
	rig.api.viewAccess = failingView{}
	if rec := rig.view(tok, "docs/index.html"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a failing permission store = %d, want 503", rec.Code)
	}
	if _, err := rig.api.MintViewToken(context.Background(), testSub, readProject, "docs"); err == nil {
		t.Error("a token was minted while the permission store failed")
	}
}

type failingAuthz struct{}

func (failingAuthz) Authorize(string, db.Scope, string, string) (bool, error) {
	return false, errors.New("store down")
}

type failingView struct{}

func (failingView) CanReadProjectFiles(context.Context, string, string) (bool, error) {
	return false, errors.New("store down")
}

// The view route never reads the cookie: a valid session of a user with
// access does not open a token that is missing or bad, a token whose user
// has lost access is refused whatever session is presented, and no response
// sets a cookie. (Core's session middleware still resolves a cookie that is
// sent; the handler ignores the result.)
func TestViewIgnoresTheSessionCookie(t *testing.T) {
	rig := newViewRig(t)
	rig.authz.setFor("someone-else", nil)
	tok := rig.mint(t, "docs")

	// The cookie's user has access; the bad token still fails.
	rec := rig.get("/view/not-a-token/docs/index.html", testSessionID)
	if rec.Code != http.StatusForbidden {
		t.Errorf("a bad token with a good cookie = %d", rec.Code)
	}
	assertViewHeaders(t, "bad token with cookie", rec)

	// The token's user loses access while the cookie's user is that same
	// user: the cookie being valid changes nothing.
	rig.authz.set(nil)
	rec = rig.get("/view/"+tok+"/docs/index.html", testSessionID)
	if rec.Code != http.StatusForbidden {
		t.Errorf("a revoked token with a good cookie = %d", rec.Code)
	}

	// A good token needs no cookie at all, and sets none whatever it gets.
	rig.authz.set(grantsIn(readProject, filesRead))
	for _, cookie := range []string{"", testSessionID, "garbage"} {
		rec = rig.get("/view/"+tok+"/docs/index.html", cookie)
		if rec.Code != 200 {
			t.Errorf("cookie %q: %d", cookie, rec.Code)
		}
		assertViewHeaders(t, "cookie "+cookie, rec)
	}
}

// The token's user, not the cookie's, is the one checked.
func TestViewChecksTheTokensUserNotTheCookies(t *testing.T) {
	rig := newViewRig(t)
	rig.authz.setFor(testSub, grantsIn(readProject, filesRead))
	tok := rig.mint(t, "docs")
	rig.authz.setFor(testSub, nil)
	rig.authz.setFor("another-user", grantsIn(readProject, filesRead))
	if rec := rig.get("/view/"+tok+"/docs/index.html", testSessionID); rec.Code != 403 {
		t.Errorf("the token's user lost access but the view was served: %d", rec.Code)
	}
}

func TestViewWithoutAKeyAnswers503(t *testing.T) {
	api := NewProjectFilesAPI(&fakeReadFiles{}, nil)
	rec := httptest.NewRecorder()
	api.ViewHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/view/x.y/a.html", nil))
	if rec.Code != 503 {
		t.Errorf("= %d", rec.Code)
	}
	assertViewHeaders(t, "no key", rec)
	if _, err := api.MintViewToken(context.Background(), "u", readProject, ""); err == nil {
		t.Error("minted without a key")
	}
	// A key with no access check is not ready either.
	if api.WithView(viewTestKey, nil).viewReady() {
		t.Error("ready without an access check")
	}
}

func TestViewForwardsRangeAndBrokerErrors(t *testing.T) {
	rig := newViewRig(t)
	tok := rig.mint(t, "docs")
	inner := rig.reader.content
	rig.reader.content = func(project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
		c, err := inner(project, path, opt)
		if err == nil && opt.Range != "" {
			c.Status = http.StatusPartialContent
			c.Header.Set("Content-Range", "bytes 0-1/4")
		}
		return c, err
	}
	req := httptest.NewRequest(http.MethodGet, "/view/"+tok+"/docs/a.png", nil)
	req.Header.Set("Range", "bytes=0-1")
	rec := httptest.NewRecorder()
	rig.h.ServeHTTP(rec, req)
	if rig.reader.opts.Range != "bytes=0-1" {
		t.Errorf("range forwarded as %q", rig.reader.opts.Range)
	}
	if rec.Header().Get("Accept-Ranges") != "bytes" || rec.Header().Get("Last-Modified") == "" || rec.Header().Get("Content-Range") != "bytes 0-1/4" {
		t.Errorf("headers %v", rec.Header())
	}
	if rec.Code != http.StatusPartialContent {
		t.Errorf("a ranged read = %d, want 206", rec.Code)
	}
	rec = rig.view(tok, "docs/missing.html")
	if rec.Code != 404 {
		t.Errorf("a missing file = %d", rec.Code)
	}
	assertViewHeaders(t, "missing", rec)
}

// The stable link: GET /files/{project}/{path}?view=1, with the cookie.
func TestViewLinkRedirects(t *testing.T) {
	rig := newViewRig(t)
	rec := rig.get("/files/"+readProject+"/docs/sub/deep.html?view=1", testSessionID)
	if rec.Code != http.StatusFound {
		t.Fatalf("= %d: %s", rec.Code, rec.Body)
	}
	assertViewHeaders(t, "redirect", rec)
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/view/") || !strings.HasSuffix(loc, "/docs/sub/deep.html") {
		t.Fatalf("Location = %q", loc)
	}
	// The token is for the file's own folder and the cookie's user.
	tok := strings.Split(loc, "/")[2]
	c, err := parseViewToken(viewTestKey, tok, rig.now)
	if err != nil {
		t.Fatal(err)
	}
	if c.User != testSub || c.Project != readProject || c.Dir != "docs/sub" {
		t.Errorf("claims = %+v", c)
	}
	if want := rig.now.Add(ViewTokenTTL).Unix(); c.Expires != want {
		t.Errorf("expires = %d, want %d", c.Expires, want)
	}
	// Following it with no cookie works.
	if got := rig.get(loc, ""); got.Code != 200 || got.Body.String() != "BODY" {
		t.Errorf("following the link = %d %q", got.Code, got.Body)
	}
	// A file in the project root has the whole project as its folder.
	rec = rig.get("/files/"+readProject+"/top.html?view=1", testSessionID)
	c, _ = parseViewToken(viewTestKey, strings.Split(rec.Header().Get("Location"), "/")[2], rig.now)
	if rec.Code != 302 || c.Dir != "" {
		t.Errorf("root file: %d, dir %q", rec.Code, c.Dir)
	}
	// An awkward name stays one escaped path.
	rig.files["docs/a b#c.html"] = "text/html"
	rec = rig.get("/files/"+readProject+"/docs/a%20b%23c.html?view=1", testSessionID)
	if got := rec.Header().Get("Location"); !strings.HasSuffix(got, "/docs/a%20b%23c.html") {
		t.Errorf("Location = %q", got)
	}
	u, _ := url.Parse(rec.Header().Get("Location"))
	if got := rig.get(u.String(), ""); got.Code != 200 {
		t.Errorf("following an escaped link = %d", got.Code)
	}
}

func TestViewLinkRefusals(t *testing.T) {
	rig := newViewRig(t)
	// Not signed in: the guard says 401 before the handler runs.
	if rec := rig.get("/files/"+readProject+"/docs/index.html?view=1", ""); rec.Code != 401 {
		t.Errorf("anonymous = %d", rec.Code)
	}
	// Without the verb: 403, no token.
	rig.authz.set(nil)
	if rec := rig.get("/files/"+readProject+"/docs/index.html?view=1", testSessionID); rec.Code != 403 || rec.Header().Get("Location") != "" {
		t.Errorf("no Read = %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	rig.authz.set(grantsIn(readProject, filesRead))
	// A path that climbs, or names no file, gets no token.
	for _, p := range []string{"docs/%2e%2e/x.html", "docs//a.html", "docs/"} {
		rec := rig.get("/files/"+readProject+"/"+p+"?view=1", testSessionID)
		if rec.Code != 400 || rec.Header().Get("Location") != "" {
			t.Errorf("%s = %d, Location %q", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	// Only view=1 redirects: other values and no value serve the file as before.
	for _, q := range []string{"", "?view=0", "?view=true", "?view="} {
		rec := rig.get("/files/"+readProject+"/docs/index.html"+q, testSessionID)
		if rec.Code != 200 || rec.Header().Get("Location") != "" {
			t.Errorf("%q = %d, Location %q", q, rec.Code, rec.Header().Get("Location"))
		}
	}
	// A server with no key answers 503 rather than an unsigned redirect.
	rig.api.viewKey = nil
	if rec := rig.get("/files/"+readProject+"/docs/index.html?view=1", testSessionID); rec.Code != 503 {
		t.Errorf("no key = %d", rec.Code)
	}
}

func TestViewKeyDerivation(t *testing.T) {
	good := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	k, err := ViewKey(good)
	if err != nil || len(k) != 32 {
		t.Fatalf("ViewKey = %x, %v", k, err)
	}
	if string(k) == strings.Repeat("k", 32) {
		t.Error("the view key is the credentials key itself")
	}
	k2, _ := ViewKey(" " + good + "\n")
	if string(k) != string(k2) {
		t.Error("whitespace changed the key")
	}
	other, _ := ViewKey(base64.StdEncoding.EncodeToString([]byte(strings.Repeat("j", 32))))
	if string(k) == string(other) {
		t.Error("two credentials keys gave one view key")
	}
	for _, bad := range []string{"", "not base64!!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := ViewKey(bad); err == nil {
			t.Errorf("ViewKey(%q) accepted", bad)
		}
	}
}

func TestCleanViewPath(t *testing.T) {
	for _, ok := range []string{"a", "a/b.html", "dir/sub dir/näme.txt", "a/.hidden", "a/b..c", "100%.html", "a/..b", "a/b.."} {
		if got, good := cleanViewPath(ok); !good || got != ok {
			t.Errorf("cleanViewPath(%q) = %q, %v", ok, got, good)
		}
	}
	for _, bad := range []string{"", "/", "/a", "a/", "a//b", "a/./b", "a/../b", "..", ".", "a/..", "./a", "a\\b", "a\x00b", "a\nb", "a\x7fb", "a/%2e%2e/b", "a/%2E%2E/b", "a/%2e/b", "a/%2f/b", "a/%5c/b", "a\\%zz/b"} {
		if _, good := cleanViewPath(bad); good {
			t.Errorf("cleanViewPath(%q) accepted", bad)
		}
	}
}

func TestInViewDir(t *testing.T) {
	for _, c := range []struct {
		dir, p string
		want   bool
	}{
		{"", "a", true}, {"", "a/b", true},
		{"a", "a/b", true}, {"a", "a/b/c", true}, {"a/b", "a/b/c", true},
		{"a", "a", false}, {"a", "ab/c", false}, {"a/b", "a/c", false}, {"a/b", "a/bc/d", false}, {"a", "b/a/c", false},
	} {
		if got := inViewDir(c.dir, c.p); got != c.want {
			t.Errorf("inViewDir(%q, %q) = %v", c.dir, c.p, got)
		}
	}
}

func TestViewContentType(t *testing.T) {
	for _, c := range []struct{ p, broker, want string }{
		{"a.html", "text/html; charset=utf-8", "text/html; charset=utf-8"},
		{"a.html", "TEXT/HTML", "text/html; charset=utf-8"},
		{"README", "text/plain; charset=utf-8", "text/plain; charset=utf-8"},
		{"a.md", "application/octet-stream", "text/plain; charset=utf-8"},
		{"A.MARKDOWN", "application/octet-stream", "text/plain; charset=utf-8"},
		{"a.woff", "application/octet-stream", "font/woff"},
		{"a.otf", "application/octet-stream", "font/otf"},
		{"a.xml", "text/xml; charset=utf-8", "text/plain; charset=utf-8"},
		{"a.csv", "text/csv", "text/plain; charset=utf-8"},
		{"a.yaml", "application/yaml", "text/plain; charset=utf-8"},
		{"a.yml", "application/x-yaml", "text/plain; charset=utf-8"},
		{"a.toml", "application/toml", "text/plain; charset=utf-8"},
		{"a.sh", "application/x-sh", "text/plain; charset=utf-8"},
		{"a.xml", "application/xml", "text/plain; charset=utf-8"},
		{"a.geojson", "application/geo+json", "text/plain; charset=utf-8"},
		{"a.atom", "application/atom+xml", "text/plain; charset=utf-8"},
		{"a.weird", "text/x-unknown", "text/plain; charset=utf-8"},
		{"a.rtf", "TEXT/RTF", "text/plain; charset=utf-8"},
		{"a.svg", "image/svg+xml", "image/svg+xml"},
		{"a.bin", "application/octet-stream", ""},
		{"a.exe", "application/x-msdownload", ""},
		{"a.pdf", "application/pdf", ""},
		{"a.zip", "application/zip", ""},
		{"a.x", "image/x-thing+xml", ""},
		{"a.x", "video/x+json", ""},
		{"a.json5", "application/x-notjson", ""},
		{"a.html", "", ""},
		{"a", "not a type", ""},
	} {
		if got := viewContentType(c.p, c.broker); got != c.want {
			t.Errorf("viewContentType(%q, %q) = %q, want %q", c.p, c.broker, got, c.want)
		}
	}
}

// Only a token this server signed for the same claims verifies.
func TestViewTokenRoundTrip(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	c := viewClaims{V: viewTokenVersion, User: "u", Project: readProject, Dir: "a/b", Expires: now.Add(time.Minute).Unix()}
	tok := signViewToken(viewTestKey, c)
	if strings.ContainsAny(tok, "/?#% ") {
		t.Errorf("token %q is not one plain path segment", tok)
	}
	got, err := parseViewToken(viewTestKey, tok, now)
	if err != nil || got != c {
		t.Errorf("= %+v, %v", got, err)
	}
	if _, err := parseViewToken([]byte("0123456789abcdef0123456789abcdeg"), tok, now); !errors.Is(err, errViewToken) {
		t.Errorf("wrong key: %v", err)
	}
	if _, err := parseViewToken(viewTestKey, tok, now.Add(time.Minute)); !errors.Is(err, errViewExpired) {
		t.Errorf("expired: %v", err)
	}
	// A token with no user or no project is not valid even when signed.
	for _, bad := range []viewClaims{
		{V: viewTokenVersion, Project: readProject, Expires: now.Add(time.Minute).Unix()},
		{V: viewTokenVersion, User: "u", Expires: now.Add(time.Minute).Unix()},
		{V: viewTokenVersion + 1, User: "u", Project: readProject, Expires: now.Add(time.Minute).Unix()},
	} {
		if _, err := parseViewToken(viewTestKey, signViewToken(viewTestKey, bad), now); !errors.Is(err, errViewToken) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	// A bad mac is reported as forged even when the token is also expired, so
	// an expiry cannot be used to probe for a valid payload.
	body, _, _ := strings.Cut(tok, ".")
	if _, err := parseViewToken(viewTestKey, body+".AAAA", now.Add(time.Hour)); !errors.Is(err, errViewToken) {
		t.Errorf("forged and expired: %v", err)
	}
}

// The token is a credential and is not logged: core's access log shows the
// path the middleware left, with the token replaced.
func TestViewTokenIsNotLogged(t *testing.T) {
	rig := newViewRig(t)
	tok := rig.mint(t, "docs")
	for _, target := range []string{"docs/index.html", "docs/%2e%2e/x.html", "docs/a%20b.html"} {
		if rec := rig.view(tok, target); rec.Code == 0 {
			t.Fatal("no answer")
		}
	}
	logged := rig.log.String()
	if !strings.Contains(logged, `"path":"/view/-/docs/index.html"`) {
		t.Errorf("the access log has no redacted view line:\n%s", logged)
	}
	if strings.Contains(logged, tok) || strings.Contains(logged, strings.Split(tok, ".")[0]) {
		t.Errorf("the token is in the log:\n%s", logged)
	}
	// The mac alone is not logged either, nor the whole URL.
	if strings.Contains(logged, strings.Split(tok, ".")[1]) {
		t.Errorf("the token's mac is in the log")
	}
}

func TestSplitViewPath(t *testing.T) {
	for _, c := range []struct {
		in, token, out string
		ok             bool
	}{
		{"/view/abc.def/docs/a.html", "abc.def", "/view/-/docs/a.html", true},
		{"/view/abc.def/", "abc.def", "/view/-/", true},
		{"/view/abc.def", "abc.def", "/view/-", true},
		{"/view/-/a", "", "", false},
		{"/view//a", "", "", false},
		{"/view/", "", "", false},
		{"/viewer/abc/a", "", "", false},
		{"/files/p/a", "", "", false},
		{"", "", "", false},
	} {
		token, out, ok := splitViewPath(c.in)
		if token != c.token || out != c.out || ok != c.ok {
			t.Errorf("splitViewPath(%q) = %q, %q, %v", c.in, token, out, ok)
		}
	}
}

// A bearer (project token) request is not a person: it gets no view link,
// and a failing permission store is a 503, not a refusal.
func TestViewRedirectNeedsAPersonAndAWorkingStore(t *testing.T) {
	rig := newViewRig(t)
	rec := httptest.NewRecorder()
	// No session in the context, as for a bearer request.
	rig.api.viewRedirect(rec, httptest.NewRequest(http.MethodGet, "/files/"+readProject+"/docs/a.html?view=1", nil), readProject, "docs/a.html")
	if rec.Code != http.StatusForbidden || rec.Header().Get("Location") != "" {
		t.Errorf("no session = %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	assertViewHeaders(t, "no session", rec)

	_, err := (&ProjectFilesAPI{viewKey: viewTestKey, viewAccess: failingView{}, log: zap.NewNop()}).MintViewToken(context.Background(), "u", readProject, "")
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != http.StatusServiceUnavailable {
		t.Errorf("a failing store: %v, want a 503", err)
	}
	_, err = (&ProjectFilesAPI{viewKey: viewTestKey, viewAccess: denyView{}, log: zap.NewNop()}).MintViewToken(context.Background(), "u", readProject, "")
	if !errors.As(err, &se) || se.GetStatus() != http.StatusForbidden {
		t.Errorf("a denial: %v, want a 403", err)
	}
}

type denyView struct{}

func (denyView) CanReadProjectFiles(context.Context, string, string) (bool, error) { return false, nil }

func lastOther(s string) string {
	if s[len(s)-1] == 'A' {
		return "B"
	}
	return "A"
}

// The router's own answers under /view carry the sandbox headers too.
func TestViewRouterAnswersCarryTheHeaders(t *testing.T) {
	rig := newViewRig(t)
	tok := rig.mint(t, "docs")
	for _, c := range []struct {
		name, method, target string
		want                 int
	}{
		{"no trailing slash", http.MethodGet, "/view/" + tok, 404},
		{"HEAD", http.MethodHead, "/view/" + tok + "/docs/index.html", 405},
		{"POST", http.MethodPost, "/view/" + tok + "/docs/index.html", 405},
	} {
		rec := httptest.NewRecorder()
		rig.h.ServeHTTP(rec, httptest.NewRequest(c.method, c.target, nil))
		if rec.Code != c.want {
			t.Errorf("%s = %d, want %d", c.name, rec.Code, c.want)
		}
		assertViewHeaders(t, c.name, rec)
	}
}

// With an escape in the path, URL.RawPath is set and must not keep the token.
func TestViewRawPathIsRedacted(t *testing.T) {
	var seen *http.Request
	h := viewTokenRedaction()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r }))
	req := httptest.NewRequest(http.MethodGet, "/view/abc.def/docs/a%2eb%20c.html", nil)
	if req.URL.RawPath == "" {
		t.Fatal("RawPath is not set; the test does not exercise it")
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got := seen.URL.EscapedPath(); strings.Contains(got, "abc") || got != "/view/-/docs/a%2eb%20c.html" {
		t.Errorf("EscapedPath = %q", got)
	}
	if seen.URL.Path != "/view/-/docs/a.b c.html" {
		t.Errorf("Path = %q", seen.URL.Path)
	}
}

// A change to the payload's last character is refused whatever the change
// is, including one that only touches base64's unused bits and so decodes to
// the same claims: the MAC covers the whole encoded payload. Three folder
// names give payload lengths of every residue modulo 3.
func TestViewTokenLastCharacterIsSigned(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	for _, dir := range []string{"d", "dd", "ddd"} {
		tok := signViewToken(viewTestKey, viewClaims{V: viewTokenVersion, User: "u", Project: readProject, Dir: dir, Expires: now.Add(time.Minute).Unix()})
		body, mac, _ := strings.Cut(tok, ".")
		for _, c := range alphabet {
			if byte(c) == body[len(body)-1] {
				continue
			}
			if _, err := parseViewToken(viewTestKey, body[:len(body)-1]+string(c)+"."+mac, now); err == nil {
				t.Errorf("dir %q: last character %q accepted", dir, c)
			}
		}
	}
}
