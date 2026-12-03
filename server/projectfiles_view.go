package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
)

// The view route (IMM-2685, epic IMM-2684). Project files are untrusted: an
// agent, or anyone who can write to the project, authors them. On the app's
// own origin an HTML file's script would act as the viewer. So the file is
// served at /view/{token}/{path...} with a CSP `sandbox` directive (without
// allow-same-origin), which gives the document an opaque origin: its script
// cannot read the app's cookies or storage, and its requests to the API are
// cross-site, so the SameSite=Lax session cookie is not sent.
//
// The capability is in the path, not in a cookie. {token} is a short-lived,
// HMAC-signed view token bound to a user, a project and a directory subtree,
// so relative URLs in the page (style.css, img/a.png) resolve under the same
// /view/{token}/ prefix and load without any credential. Every request
// checks again that the token's user still holds ProjectFiles: Read in the
// project. The route never reads the session cookie and never sets a cookie.
//
// The stable link people copy is GET /files/{project}/{path}?view=1, which is
// cookie-authenticated and redirects (302) to a freshly minted /view/ URL.

const (
	// ViewPrefix is the first path segment of a view URL. "view" is a
	// reserved slug for that reason (reservedSlugs).
	ViewPrefix = "/view"
	// ViewTokenParam names the token in ViewPath.
	ViewTokenParam = "token"
	// ViewPath is the chi pattern of the route; the path is the wildcard.
	ViewPath = ViewPrefix + "/{" + ViewTokenParam + "}/*"

	// ViewTokenTTL is how long a view token lives (owner question 3: 1
	// hour). Each open through ?view=1 mints a fresh one.
	ViewTokenTTL = time.Hour
	// viewTokenVersion is the token's format version. A token with another
	// version is refused, so a change of format or of the signed fields
	// invalidates every token minted before it.
	viewTokenVersion = 1

	// ViewSandboxFlags are the sandbox directive's flags (owner question 1:
	// scripts run; question 2: links open in a new tab). allow-same-origin
	// is never among them: it would give the page the app's origin back.
	// TestViewSandboxNeverAllowsSameOrigin pins that.
	ViewSandboxFlags = "allow-scripts allow-popups"

	// viewKeyContext separates the view key from every other use of the
	// credentials key it is derived from.
	viewKeyContext = "huddle-go view token v1"
)

// ViewCSP is the Content-Security-Policy of every /view/ response, errors
// included. sandbox is the isolation; the rest keeps a page to its own
// folder's files (default-src 'self') and inline script and style, which a
// single-file HTML report needs.
var ViewCSP = "sandbox " + ViewSandboxFlags + "; default-src 'self' data: blob:; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; frame-ancestors 'self'"

// ViewAccess answers whether a user may read a project's files now. The
// Access has it (CanReadProjectFiles); the view route asks it on every
// request, so a membership removed after a token was minted is refused at
// once.
type ViewAccess interface {
	CanReadProjectFiles(ctx context.Context, sub, project string) (bool, error)
}

// CanReadProjectFiles reports whether sub holds ProjectFiles: Read in the
// project (a canonical id) as the Guard would decide it for a signed-in
// request: in the project's domain with its organization, and a blocked user
// holds nothing. An error is a denial for the caller to log.
func (a *Access) CanReadProjectFiles(ctx context.Context, sub, project string) (bool, error) {
	g := a.g
	if g.authorizer == nil || sub == "" {
		return false, nil
	}
	if g.blocked != nil && g.blocked.IsBlocked(sub) {
		return false, nil
	}
	domain := projectDomain(project)
	if domain == db.Global {
		return false, nil
	}
	p := InProject(Permission{Resource: ProjectFiles, Verb: Read})
	scope, err := g.scope(ctx, p, domain)
	if err != nil {
		return false, err
	}
	return g.authorizer.Authorize(sub, scope, string(ProjectFiles), string(Read))
}

// ViewKey derives the HMAC key of view tokens from the credentials key
// (HUDDLE_CREDENTIALS_KEY, base64), by an HMAC under a context string, so
// the two uses never share key material and no new Secret is needed.
// Rotating the credentials key invalidates the live view tokens, which
// last an hour and are minted again on the next open.
func ViewKey(credentialsKey string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(credentialsKey))
	if err != nil || len(raw) < 32 {
		return nil, errors.New("view key: the credentials key is not a base64 key of at least 32 bytes")
	}
	m := hmac.New(sha256.New, raw)
	m.Write([]byte(viewKeyContext))
	return m.Sum(nil), nil
}

// viewClaims is what a view token carries. Short names keep the URL short.
type viewClaims struct {
	V       int    `json:"v"`
	User    string `json:"u"`
	Project string `json:"p"`
	Dir     string `json:"d"` // the subtree, relative to the project root; "" is the whole project
	Expires int64  `json:"e"` // unix seconds
}

var (
	errViewToken   = errors.New("the view link is not valid")
	errViewExpired = errors.New("the view link has expired")
)

// signViewToken encodes c as base64url(payload) "." base64url(mac), one URL
// path segment.
func signViewToken(key []byte, c viewClaims) string {
	payload, _ := json.Marshal(c)
	body := base64.RawURLEncoding.EncodeToString(payload)
	return body + "." + viewMAC(key, body)
}

func viewMAC(key []byte, body string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// parseViewToken verifies token against key and now. It returns errViewToken
// for anything malformed, forged or of another version, errViewExpired for a
// genuine token past its expiry.
func parseViewToken(key []byte, token string, now time.Time) (viewClaims, error) {
	var c viewClaims
	body, mac, _ := strings.Cut(token, ".")
	if !hmac.Equal([]byte(mac), []byte(viewMAC(key, body))) {
		return c, errViewToken
	}
	payload, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || json.Unmarshal(payload, &c) != nil {
		return viewClaims{}, errViewToken
	}
	if c.V != viewTokenVersion || c.User == "" || c.Project == "" {
		return viewClaims{}, errViewToken
	}
	if !now.Before(time.Unix(c.Expires, 0)) {
		return viewClaims{}, errViewExpired
	}
	return c, nil
}

// cleanViewPath checks a file path from a URL (already percent-decoded once)
// and returns it unchanged, or false. It refuses what could climb out of a
// folder or name something other than a plain relative path: an empty
// segment (which is also an empty path, a leading slash, a trailing slash and
// "//"), a segment that is "." or ".." or holds a slash or a backslash once
// percent-decoded a second time (so %252e%252e and %255c are refused too),
// and a NUL or other control character. The broker confines paths to the
// project's folder again; this is the first of two checks.
func cleanViewPath(p string) (string, bool) {
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	for _, seg := range strings.Split(p, "/") {
		un, err := url.PathUnescape(seg)
		if err != nil {
			un = seg
		}
		if seg == "" || un == "." || un == ".." || strings.ContainsAny(un, "/\\") {
			return "", false
		}
	}
	return p, true
}

// inViewDir reports whether file path p is inside directory dir ("" is the
// whole project). The match is on whole segments: dir "a" holds "a/b" and
// not "ab/c".
func inViewDir(dir, p string) bool {
	return dir == "" || strings.HasPrefix(p, dir+"/")
}

// viewTypes is the allow-list: the media types /view/ serves, each with the
// Content-Type it is sent as. Anything else is refused with 415, never sent
// as an attachment or as a guess. Markdown is plain text until IMM-2686
// renders it.
var viewTypes = map[string]string{
	"text/html":                     "text/html; charset=utf-8",
	"text/css":                      "text/css; charset=utf-8",
	"text/javascript":               "text/javascript; charset=utf-8",
	"application/javascript":        "text/javascript; charset=utf-8",
	"application/json":              "application/json",
	"text/plain":                    "text/plain; charset=utf-8",
	"text/markdown":                 "text/plain; charset=utf-8",
	"image/png":                     "image/png",
	"image/jpeg":                    "image/jpeg",
	"image/gif":                     "image/gif",
	"image/webp":                    "image/webp",
	"image/avif":                    "image/avif",
	"image/svg+xml":                 "image/svg+xml",
	"image/x-icon":                  "image/x-icon",
	"image/vnd.microsoft.icon":      "image/x-icon",
	"font/woff":                     "font/woff",
	"font/woff2":                    "font/woff2",
	"font/ttf":                      "font/ttf",
	"font/otf":                      "font/otf",
	"application/font-woff":         "font/woff",
	"application/x-font-ttf":        "font/ttf",
	"application/vnd.ms-fontobject": "application/vnd.ms-fontobject",
}

// viewTextApplicationTypes are the textual application/* types shown as plain
// text. Any text/* type is too (see viewIsTextType); html, css and
// javascript are matched earlier, in viewTypes, and keep their own type.
var viewTextApplicationTypes = map[string]bool{
	"application/xml": true, "application/yaml": true, "application/x-yaml": true,
	"application/toml": true, "application/x-toml": true, "application/x-sh": true,
	"application/x-shellscript": true, "application/x-ndjson": true, "application/x-httpd-php": true,
	"application/sql": true, "application/x-sql": true, "application/x-tex": true,
}

// viewIsTextType reports whether media type mt (already parsed, lower case) is
// one /view/ sends as text/plain: every text/*, the textual application types
// above, and any +json or +xml structured suffix. They are plain text, never
// rendered, and the CSP sandbox and nosniff stay on the response.
func viewIsTextType(mt string) bool {
	return strings.HasPrefix(mt, "text/") || viewTextApplicationTypes[mt] ||
		(strings.HasPrefix(mt, "application/") && (strings.HasSuffix(mt, "+json") || strings.HasSuffix(mt, "+xml")))
}

// viewExtTypes name the types the broker may not know from its host's mime
// table (Go's built-in one has neither Markdown nor fonts), by extension. They
// apply only when the broker's own type is not on the allow-list.
var viewExtTypes = map[string]string{
	".md": "text/markdown", ".markdown": "text/markdown",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
}

// viewContentType is the Content-Type to send for a file the broker typed as
// brokerType, or "" when the type is not allowed.
func viewContentType(p, brokerType string) string {
	mt, _, _ := mime.ParseMediaType(brokerType)
	if ct, ok := viewTypes[mt]; ok {
		return ct
	}
	if viewIsTextType(mt) {
		return "text/plain; charset=utf-8"
	}
	if ext, ok := viewExtTypes[strings.ToLower(path.Ext(p))]; ok {
		return viewTypes[ext]
	}
	return ""
}

// viewHeaders sets the headers every /view/ response carries, errors and
// redirects too. It never sets a cookie.
func viewHeaders(h http.Header) {
	h.Set("Content-Security-Policy", ViewCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "private, no-store")
}

// WithView turns the view route and the ?view=1 link on: key signs the
// tokens (ViewKey) and access decides ProjectFiles: Read on each request.
// Without it both answer 503.
func (a *ProjectFilesAPI) WithView(key []byte, access ViewAccess) *ProjectFilesAPI {
	a.viewKey, a.viewAccess = key, access
	return a
}

// withViewClock replaces the clock, for tests.
func (a *ProjectFilesAPI) withViewClock(now func() time.Time) *ProjectFilesAPI {
	a.viewNow = now
	return a
}

func (a *ProjectFilesAPI) viewTime() time.Time {
	if a.viewNow != nil {
		return a.viewNow()
	}
	return time.Now()
}

func (a *ProjectFilesAPI) viewReady() bool { return len(a.viewKey) > 0 && a.viewAccess != nil }

// MintViewToken returns a view token for sub to read below dir in project (a
// canonical id). It is the one place tokens are made and it requires
// ProjectFiles: Read for sub in the project, so no caller can hold a token
// for a project it cannot read.
func (a *ProjectFilesAPI) MintViewToken(ctx context.Context, sub, project, dir string) (string, error) {
	if !a.viewReady() {
		return "", huma.Error503ServiceUnavailable("viewing files is not set up on this server")
	}
	ok, err := a.viewAccess.CanReadProjectFiles(ctx, sub, project)
	if err != nil {
		a.log.Warn("view token: permission check failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return "", huma.Error503ServiceUnavailable("the permission store is unavailable; try again")
	}
	if !ok {
		return "", huma.Error403Forbidden("you do not have " + Permission{Resource: ProjectFiles, Verb: Read}.String())
	}
	return signViewToken(a.viewKey, viewClaims{
		V: viewTokenVersion, User: sub, Project: project, Dir: dir,
		Expires: a.viewTime().Add(ViewTokenTTL).Unix(),
	}), nil
}

// viewRedirect answers GET /files/{project}/{path}?view=1: it mints a token
// for the caller and the file's own folder and redirects to the /view/ URL.
// The guard has run, so the caller holds ProjectFiles: Read (MintViewToken
// asks again). A project token is not a person and gets no view link.
func (a *ProjectFilesAPI) viewRedirect(w http.ResponseWriter, r *http.Request, project, p string) {
	ctx := r.Context()
	viewHeaders(w.Header())
	s, ok := SessionFromContext(ctx)
	if !ok {
		writeProblem(w, http.StatusForbidden, "a view link needs a signed-in user")
		return
	}
	p, ok = cleanViewPath(p)
	if !ok {
		writeProblem(w, http.StatusBadRequest, "path must name a file")
		return
	}
	dir := ""
	if i := strings.LastIndex(p, "/"); i >= 0 {
		dir = p[:i]
	}
	token, err := a.MintViewToken(ctx, s.UserID, project, dir)
	if err != nil {
		writeHumaError(w, err)
		return
	}
	u := url.URL{Path: ViewPrefix + "/" + token + "/" + p}
	w.Header().Set("Location", u.EscapedPath())
	w.WriteHeader(http.StatusFound)
}

// copyBody streams the opened file to w. The status is already sent, so a
// failure leaves the client a short body; one from a client that went away
// is not worth a line.
func (a *ProjectFilesAPI) copyBody(ctx context.Context, w io.Writer, f *openedFile) {
	if _, err := io.Copy(w, f.c.Body); err != nil && ctx.Err() == nil {
		a.log.Warn("stream project file failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	}
}

func writeHumaError(w http.ResponseWriter, err error) {
	status, detail := http.StatusInternalServerError, "the request failed"
	if se, ok := err.(huma.StatusError); ok {
		status, detail = se.GetStatus(), se.Error()
	}
	writeProblem(w, status, detail)
}

// ViewHandler serves GET /view/{token}/{path...}. It is registered Public:
// the token is the credential, so the session cookie is neither needed nor
// read here (core's session middleware still resolves one if the browser
// sends it, and nothing below looks at that result).
func (a *ProjectFilesAPI) ViewHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		// viewTokenRedaction already sets these for every /view/ path. They
		// are set again here so the handler is safe on its own, mounted
		// without that middleware: the sandbox must not depend on wiring.
		viewHeaders(w.Header())
		if !a.viewReady() {
			writeProblem(w, http.StatusServiceUnavailable, "viewing files is not set up on this server")
			return
		}
		// The token was moved into the context and out of the path by
		// viewTokenRedaction, so it is not logged. The path is cut from the
		// decoded URL path, as the link route does: the wildcard is the raw
		// path when the client escaped anything.
		token := viewTokenOf(ctx)
		_, p, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, ViewPrefix+"/"), "/")
		claims, err := parseViewToken(a.viewKey, token, a.viewTime())
		switch {
		case errors.Is(err, errViewExpired):
			writeProblem(w, http.StatusGone, err.Error())
			return
		case err != nil:
			writeProblem(w, http.StatusForbidden, err.Error())
			return
		}
		p, ok := cleanViewPath(p)
		if !ok {
			writeProblem(w, http.StatusBadRequest, "the path is not valid")
			return
		}
		if !inViewDir(claims.Dir, p) {
			writeProblem(w, http.StatusForbidden, "the path is outside the folder this link was made for")
			return
		}
		allowed, err := a.viewAccess.CanReadProjectFiles(ctx, claims.User, claims.Project)
		if err != nil {
			a.log.Warn("view: permission check failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
			writeProblem(w, http.StatusServiceUnavailable, "the permission store is unavailable; try again")
			return
		}
		if !allowed {
			writeProblem(w, http.StatusForbidden, "you do not have "+Permission{Resource: ProjectFiles, Verb: Read}.String())
			return
		}
		// Markdown is rendered whole, so it is read without a Range. ?raw=1
		// asks for the source, which goes the ordinary way.
		render := isViewMarkdown(p) && r.URL.Query().Get("raw") != "1"
		rng, ifRange := r.Header.Get("Range"), r.Header.Get("If-Range")
		if render {
			rng, ifRange = "", ""
		}
		f, err := a.openFile(ctx, claims.Project, p, rng, ifRange, false)
		if err != nil {
			writeHumaError(w, err)
			return
		}
		defer f.c.Body.Close()
		ct := viewContentType(p, f.c.MediaType)
		if ct == "" {
			writeProblem(w, http.StatusUnsupportedMediaType, "this type of file is not shown here; download it instead")
			return
		}
		if render {
			a.serveMarkdown(ctx, w, f, p)
			return
		}
		h := w.Header()
		h.Set("Content-Type", ct)
		h.Set("Content-Disposition", "inline")
		for _, k := range []string{"Accept-Ranges", "Content-Range", "Last-Modified"} {
			if v := f.c.Header.Get(k); v != "" {
				h.Set(k, v)
			}
		}
		if f.c.Size >= 0 {
			h.Set("Content-Length", strconv.FormatInt(f.c.Size, 10))
		}
		w.WriteHeader(f.c.Status)
		a.copyBody(ctx, w, f)
	})
}
