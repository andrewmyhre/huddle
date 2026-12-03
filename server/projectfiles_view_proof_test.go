package server

import (
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// The browser proof of the view sandbox (IMM-2688). TestViewProofServer is
// not a test: unless HUDDLE_VIEW_PROOF_ADDRFILE is set it skips. When it is
// set, it serves the REAL router (the view route, the ?view=1 link, the
// session middleware, /api/v1/me) over a real listener, with the fixtures
// in testdata/view_proof as the project's files, and writes its address to
// that file. scripts/view-proof/check.mjs drives headless Chromium against
// it and stops it by creating "<addrfile>.stop". Everything is same-origin
// and plain HTTP on 127.0.0.1, as the app is behind its ingress.
//
// Besides the real routes it serves four stand-ins, all under paths the
// real app never uses so they cannot hide a real route:
//
//	/                 the app shell: sets the session cookie (HttpOnly,
//	                  SameSite=Lax) and a readable cookie and localStorage
//	                  value, sends frame-ancestors 'none' as the UI does
//	/frame?path=P     the file browser: an iframe with the UI's own sandbox
//	                  and its src, /files/{project}/P?view=1
//	/unsafe/P         a CONTROL: the same file served on the app origin with
//	                  no sandbox, which must leak, to show the check can fail
//	/__log, /__reset  what the server saw: path, cookie names, fetch headers
//
// The shell and /frame are not the SvelteKit UI: they carry the one thing
// under test, the iframe's attributes and URL, copied from FileViewer.svelte.

const viewProofSandbox = "allow-scripts allow-popups" // FRAME_SANDBOX in ui/src/lib/files.ts

func TestViewProofServer(t *testing.T) {
	addrFile := os.Getenv("HUDDLE_VIEW_PROOF_ADDRFILE")
	if addrFile == "" {
		t.Skip("set HUDDLE_VIEW_PROOF_ADDRFILE to serve the browser proof")
	}
	root, err := filepath.Abs("testdata/view_proof")
	if err != nil {
		t.Fatal(err)
	}
	rig := newViewRig(t)
	rig.reader.content = func(_, p string, _ brokerclient.ReadOptions) (*brokerclient.Content, error) {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			return nil, brokerErr(brokerclient.ErrNotFound, 404)
		}
		mt := mime.TypeByExtension(filepath.Ext(p))
		if mt == "" {
			mt = "application/octet-stream"
		}
		return contentOf(mt, string(b)), nil
	}
	// The router in newViewRig has no /me; build one with it, as the app has.
	r := NewRouter("t", "0").WithAuth(rig.store, rig.authz)
	if err := Register(r, Operation{OperationID: "me", Method: http.MethodGet, Path: MePath, Permission: Authenticated}, NewMe(nil, nil, nil)); err != nil {
		t.Fatal(err)
	}
	api := NewProjectFilesAPI(rig.reader, nil).WithView(viewTestKey, r.Access)
	for _, err := range []error{
		RegisterHandler(r, Operation{OperationID: "link", Method: http.MethodGet, Path: ProjectFileLinkPath, Permission: InProject(filesRead)}, api.LinkHandler()),
		RegisterHandler(r, Operation{OperationID: "view", Method: http.MethodGet, Path: ViewPath, Permission: Public}, api.ViewHandler()),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	inner := mustBuild(t, r, bufferLogger(&rig.log))

	var mu sync.Mutex
	var seen []map[string]string
	record := func(req *http.Request) int {
		var names []string
		for _, c := range req.Cookies() {
			names = append(names, c.Name)
		}
		p := req.URL.EscapedPath()
		if strings.HasPrefix(p, "/view/") { // keep the token out of the evidence
			parts := strings.SplitN(p, "/", 4)
			if len(parts) == 4 {
				p = "/view/-/" + parts[3]
			}
		}
		mu.Lock()
		seen = append(seen, map[string]string{
			"path": p, "cookies": strings.Join(names, ","),
			"origin": req.Header.Get("Origin"), "site": req.Header.Get("Sec-Fetch-Site"),
			"dest": req.Header.Get("Sec-Fetch-Dest"), "mode": req.Header.Get("Sec-Fetch-Mode"),
		})
		n := len(seen) - 1
		mu.Unlock()
		return n
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/__log", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(seen)
	})
	mux.HandleFunc("/__reset", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		seen = nil
		mu.Unlock()
	})
	appHeaders := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
	}
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: testSessionID, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
		http.SetCookie(w, &http.Cookie{Name: "app_marker", Value: "visible", Path: "/", SameSite: http.SameSiteLaxMode})
		appHeaders(w)
		_, _ = w.Write([]byte(`<!doctype html><title>app</title><h1 id="app">The app</h1><script>localStorage.setItem('app_secret','top-secret');sessionStorage.setItem('s','1')</script>`))
	})
	mux.HandleFunc("/frame", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		appHeaders(w)
		src := "/files/" + readProject + "/" + req.URL.Query().Get("path") + "?view=1"
		_, _ = w.Write([]byte(`<!doctype html><title>files</title><iframe id="viewer" sandbox="` + viewProofSandbox + `" referrerpolicy="no-referrer" src="` + src + `" style="width:900px;height:600px"></iframe>`))
	})
	mux.HandleFunc("/unsafe/", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		p := strings.TrimPrefix(req.URL.Path, "/unsafe/")
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", mime.TypeByExtension(filepath.Ext(p)))
		_, _ = w.Write(b)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		n := record(req)
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		inner.ServeHTTP(sw, req)
		mu.Lock()
		seen[n]["status"] = strconv.Itoa(sw.code)
		mu.Unlock()
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := os.WriteFile(addrFile, []byte(srv.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(addrFile + ".stop"); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the proof server was never stopped")
}

// statusWriter remembers the status the router answered, for the evidence log.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (s *statusWriter) WriteHeader(c int) {
	s.code = c
	s.ResponseWriter.WriteHeader(c)
}
