package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// The headers of every kind of /view/ response (IMM-2688). assertViewHeaders
// compares with the ViewCSP variable, so a change to the variable passes it;
// this test pins the policy as literal text, once, and then walks every kind
// of answer the route gives and requires the same four headers on each.

const viewWantCSP = "sandbox allow-scripts allow-popups; default-src 'self' data: blob:; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; frame-ancestors 'self'"

func TestViewEveryResponseKindCarriesTheLiteralHeaders(t *testing.T) {
	viewHeaderKindsChecked = 0
	rig := newViewRig(t)
	rig.files["docs/big.md"] = "text/markdown"
	rig.bodies = map[string]string{"docs/read.md": "# Title\n\n[a](n.txt)\n", "docs/big.md": strings.Repeat("x", viewMarkdownMaxBytes+1)}
	inner := rig.reader.content
	rig.reader.content = func(project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
		c, err := inner(project, path, opt)
		if err == nil && opt.Range != "" {
			c.Status = http.StatusPartialContent
			c.Header.Set("Content-Range", "bytes 0-1/4")
		}
		return c, err
	}
	tok := rig.mint(t, "docs")
	bad := tok[:len(tok)-1] + lastOther(tok)
	expired := func() string { // a token the clock has passed
		rig.now = rig.now.Add(2 * ViewTokenTTL)
		return tok
	}

	type kind struct {
		name   string
		target string
		method string
		hdr    map[string]string
		want   int
	}
	kinds := []kind{
		{"html", "/view/" + tok + "/docs/index.html", "GET", nil, 200},
		{"css", "/view/" + tok + "/docs/style.css", "GET", nil, 200},
		{"js", "/view/" + tok + "/docs/app.js", "GET", nil, 200},
		{"json", "/view/" + tok + "/docs/data.json", "GET", nil, 200},
		{"image", "/view/" + tok + "/docs/a.png", "GET", nil, 200},
		{"svg", "/view/" + tok + "/docs/i.svg", "GET", nil, 200},
		{"font", "/view/" + tok + "/docs/f.woff2", "GET", nil, 200},
		{"text", "/view/" + tok + "/docs/n.txt", "GET", nil, 200},
		{"text that is not text/plain", "/view/" + tok + "/docs/d.xml", "GET", nil, 200},
		{"markdown rendered", "/view/" + tok + "/docs/read.md", "GET", nil, 200},
		{"markdown raw", "/view/" + tok + "/docs/read.md?raw=1", "GET", nil, 200},
		{"markdown shown as text (too big)", "/view/" + tok + "/docs/big.md", "GET", nil, 200},
		{"ranged read", "/view/" + tok + "/docs/a.png", "GET", map[string]string{"Range": "bytes=0-1"}, 206},
		{"refused type", "/view/" + tok + "/docs/x.pdf", "GET", nil, 415},
		{"missing file", "/view/" + tok + "/docs/nope.html", "GET", nil, 404},
		{"outside the token's folder", "/view/" + tok + "/other/secret.html", "GET", nil, 403},
		{"climbing out", "/view/" + tok + "/docs/../other/secret.html", "GET", nil, 400},
		{"forged token", "/view/" + bad + "/docs/index.html", "GET", nil, 403},
		{"garbage token", "/view/x/docs/index.html", "GET", nil, 403},
		{"no path", "/view/" + tok + "/", "GET", nil, 400},
		{"POST", "/view/" + tok + "/docs/index.html", "POST", nil, 405},
		{"link redirect", "/files/" + readProject + "/docs/index.html?view=1", "GET", map[string]string{"Cookie": SessionCookie + "=" + testSessionID}, 302},
		{"link refused without a session", "/files/" + readProject + "/docs/index.html?view=1", "GET", nil, 401},
	}
	for _, k := range kinds {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(k.method, k.target, nil)
		for h, v := range k.hdr {
			req.Header.Set(h, v)
		}
		rig.h.ServeHTTP(rec, req)
		if rec.Code != k.want {
			t.Errorf("%s: status %d, want %d", k.name, rec.Code, k.want)
		}
		checkLiteralViewHeaders(t, k.name, rec)
	}
	// The cases that change the rig come after the table, the expired one
	// last because it moves the clock.
	rig.authz.set(nil) // membership revoked: a valid token, no ProjectFiles: Read
	rec := rig.view(tok, "docs/index.html")
	if rec.Code != http.StatusForbidden {
		t.Errorf("revoked: status %d, want 403", rec.Code)
	}
	checkLiteralViewHeaders(t, "revoked", rec)
	rig.authz.set(grantsIn(readProject, filesRead))
	rig.api.viewAccess = failingView{} // the permission store is down
	rec = rig.view(tok, "docs/index.html")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("failing store: status %d, want 503", rec.Code)
	}
	checkLiteralViewHeaders(t, "failing store", rec)
	rec = rig.view(expired(), "docs/index.html")
	if rec.Code != http.StatusGone {
		t.Errorf("expired token: status %d, want 410", rec.Code)
	}
	checkLiteralViewHeaders(t, "expired", rec)
	if viewHeaderKindsChecked != viewHeaderKindsWant {
		t.Errorf("checked %d kinds of answer, the doc says %d", viewHeaderKindsChecked, viewHeaderKindsWant)
	}
}

// viewHeaderKindsWant is the number of answers the test above pins: the
// table's rows except the guard's 401, plus revoked, failing store and
// expired. docs/files.md quotes it.
const viewHeaderKindsWant = 25

var viewHeaderKindsChecked int

func checkLiteralViewHeaders(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	// The link refusal for a missing session is the guard's answer, before
	// the handler: it is a JSON problem, not a view response, and needs only
	// to be refused. Every other answer is the view route's.
	if what == "link refused without a session" {
		return
	}
	viewHeaderKindsChecked++
	h := rec.Header()
	if got := h.Get("Content-Security-Policy"); got != viewWantCSP {
		t.Errorf("%s: CSP = %q", what, got)
	}
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("%s: X-Content-Type-Options = %q", what, got)
	}
	if got := h.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("%s: Referrer-Policy = %q", what, got)
	}
	if got := h.Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("%s: Cache-Control = %q", what, got)
	}
	if got := h.Values("Content-Security-Policy"); len(got) != 1 {
		t.Errorf("%s: %d CSP headers, want exactly one", what, len(got))
	}
	if c := h.Values("Set-Cookie"); len(c) != 0 {
		t.Errorf("%s: Set-Cookie %q", what, c)
	}
	if strings.Contains(h.Get("Content-Security-Policy"), "allow-same-origin") {
		t.Errorf("%s: the sandbox allows same-origin", what)
	}
}
