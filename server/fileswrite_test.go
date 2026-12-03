package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

const (
	filesProj  = "0f0e0d0c-0b0a-4908-8706-050403020100"
	filesToken = "0123456789abcdef0123456789abcdef"
)

// fakeFiles records what the routes forward and answers with canned
// results.
type fakeFiles struct {
	mu    sync.Mutex
	calls []string
	opts  brokerclient.WriteOptions
	size  int64
	body  []byte
	// onUpload, when set, replaces the default upload (reads the body).
	onUpload func(body io.Reader) error
	err      error
	// statErr is what the root probe after a 404 answers; nil means the
	// project folder exists.
	statErr error
}

func (f *fakeFiles) Stat(_ context.Context, project, path string) (*broker.Entry, error) {
	f.note("stat " + project + " " + path)
	if f.statErr != nil {
		return nil, f.statErr
	}
	return &broker.Entry{Name: "", Kind: broker.KindDir}, nil
}

func (f *fakeFiles) note(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeFiles) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeFiles) Upload(_ context.Context, project, path string, body io.Reader, size int64, opt brokerclient.WriteOptions) (*broker.Entry, bool, error) {
	f.note("upload " + project + " " + path)
	f.opts, f.size = opt, size
	if f.onUpload != nil {
		if err := f.onUpload(body); err != nil {
			return nil, false, err
		}
	} else {
		f.body, _ = io.ReadAll(body)
	}
	if f.err != nil {
		return nil, false, f.err
	}
	return &broker.Entry{Name: path, Kind: broker.KindFile, Size: int64(len(f.body)), SHA256: "ab"}, !opt.Overwrite && opt.ExpectedSHA256 == "", nil
}

func (f *fakeFiles) Mkdir(_ context.Context, project, path string, parents bool) (*broker.Entry, error) {
	f.note("mkdir " + project + " " + path)
	if f.err != nil {
		return nil, f.err
	}
	return &broker.Entry{Name: path, Kind: broker.KindDir}, nil
}

func (f *fakeFiles) Move(_ context.Context, project, from, to string, overwrite bool) error {
	f.note("move " + project + " " + from + " " + to)
	return f.err
}

func (f *fakeFiles) DeleteEntry(_ context.Context, project, path string, recursive bool) error {
	f.note("delete " + project + " " + path)
	return f.err
}

// filesRig is a router with the five routes over files, allowing every
// permission, and its logs.
type filesRig struct {
	h    http.Handler
	logs *syncBuffer
	g    *grants
}

func newFilesRig(t *testing.T, files FilesWriter) *filesRig {
	t.Helper()
	return newFilesRigAuth(t, files, nil)
}

// newFilesRigAuth is newFilesRig with the authorizer g (nil allows all).
func newFilesRigAuth(t *testing.T, files FilesWriter, g *grants) *filesRig {
	t.Helper()
	rig := &filesRig{logs: &syncBuffer{}, g: g}
	log := bufferLogger(rig.logs)
	var authz Authorizer = allowAll{}
	if g != nil {
		authz = g
	}
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz).WithLog(log)
	a := NewFilesWriteAPI(files, log)
	create := InProject(Permission{Resource: ProjectFiles, Verb: Create})
	patch := InProject(Permission{Resource: ProjectFiles, Verb: Patch})
	del := InProject(Permission{Resource: ProjectFiles, Verb: Delete})
	for _, err := range []error{
		Register(r, Operation{OperationID: "up", Method: http.MethodPost, Path: FilesUploadPath, Permission: create, FileBody: true}, a.Upload),
		Register(r, Operation{OperationID: "rep", Method: http.MethodPut, Path: FilesUploadPath, Permission: patch, FileBody: true}, a.Replace),
		Register(r, Operation{OperationID: "mk", Method: http.MethodPost, Path: FilesMkdirPath, Permission: create}, a.Mkdir),
		Register(r, Operation{OperationID: "mv", Method: http.MethodPost, Path: FilesMovePath, Permission: patch, DefaultStatus: http.StatusNoContent}, a.Move),
		Register(r, Operation{OperationID: "rm", Method: http.MethodDelete, Path: FilesEntryPath, Permission: del, DefaultStatus: http.StatusNoContent}, a.DeleteEntry),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *filesRig) do(method, target string, body io.Reader, contentLength int64) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/api/v1/projects/"+filesProj+"/files/"+target, body)
	req.ContentLength = contentLength
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *filesRig) up(method, query string, data string) *httptest.ResponseRecorder {
	return rig.do(method, "content?"+query, strings.NewReader(data), int64(len(data)))
}

func bkErr(kind *brokerclient.Kind, status int, msg string) error {
	return &brokerclient.Error{Kind: kind, Status: status, Message: msg}
}

// TestFilesWriteStatusMapping: every brokerclient kind has a deliberate
// status, on a route that answers through Huma (mkdir) and on the upload
// stream, with Retry-After on a busy broker only.
func TestFilesWriteStatusMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		err        error
		want       int
		retryAfter string
		detail     string
	}{
		{"bad request", bkErr(brokerclient.ErrBadRequest, 400, "invalid path: dot segment"), 400, "", "invalid path: dot segment"},
		{"unauthorized", bkErr(brokerclient.ErrUnauthorized, 401, "unauthorized"), 502, "", "refused this server's credentials"},
		{"forbidden", bkErr(brokerclient.ErrForbidden, 403, "permission denied"), 403, "", "permission denied"},
		{"not found", bkErr(brokerclient.ErrNotFound, 404, "not found"), 404, "", "no such file or directory"},
		{"timeout", bkErr(brokerclient.ErrTimeout, 408, "upload too slow"), 408, "", "stalled"},
		{"conflict", bkErr(brokerclient.ErrConflict, 409, "conflict: exists"), 409, "", "conflict: exists"},
		{"too large", bkErr(brokerclient.ErrTooLarge, 413, "file too large"), 413, "", "at most"},
		{"unprocessable", bkErr(brokerclient.ErrUnprocessable, 422, "not a regular file"), 422, "", "not a regular file"},
		{"busy", &brokerclient.Error{Kind: brokerclient.ErrBusy, Status: 503, RetryAfter: 3 * time.Second}, 503, "3", "busy"},
		{"busy, fractional hint rounds up", &brokerclient.Error{Kind: brokerclient.ErrBusy, Status: 503, RetryAfter: 1500 * time.Millisecond}, 503, "2", "busy"},
		{"busy, no hint", &brokerclient.Error{Kind: brokerclient.ErrBusy, Status: 503}, 503, "1", "busy"},
		{"internal", bkErr(brokerclient.ErrInternal, 500, "boom /srv/secret"), 502, "", "failed"},
		{"unavailable", &brokerclient.Error{Kind: brokerclient.ErrUnavailable, Err: errors.New("dial tcp: refused")}, 503, "", "may or may not"},
		{"cancelled", context.Canceled, 499, "", "cancelled"},
		{"unknown", errors.New("surprise"), 502, "", "failed"},
	}
	for _, c := range cases {
		for _, route := range []struct{ name, method, target string }{
			{"mkdir", http.MethodPost, "mkdir?path=a"},
			{"move", http.MethodPost, "move?from=a&to=b"},
			{"delete", http.MethodDelete, "entry?path=a"},
			{"upload", http.MethodPost, "content?path=a"},
			{"replace", http.MethodPut, "content?path=a&overwrite=true"},
		} {
			t.Run(c.name+"/"+route.name, func(t *testing.T) {
				f := &fakeFiles{err: c.err}
				rig := newFilesRig(t, f)
				rec := rig.do(route.method, route.target, strings.NewReader("x"), 1)
				if rec.Code != c.want {
					t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, c.want)
				}
				if got := rec.Header().Get("Retry-After"); got != c.retryAfter {
					t.Errorf("Retry-After = %q, want %q", got, c.retryAfter)
				}
				if !strings.Contains(rec.Body.String(), c.detail) {
					t.Errorf("body %s lacks %q", rec.Body, c.detail)
				}
				if strings.Contains(rec.Body.String(), "/srv/secret") || strings.Contains(rec.Body.String(), "dial tcp") {
					t.Errorf("a broker-internal detail reached the caller: %s", rec.Body)
				}
			})
		}
	}
}

// TestFilesWriteStreamErrorsAreProblemJSON: a failure written by hand from
// the upload stream has the same shape Huma writes.
func TestFilesWriteStreamErrorsAreProblemJSON(t *testing.T) {
	t.Parallel()
	rig := newFilesRig(t, &fakeFiles{err: bkErr(brokerclient.ErrConflict, 409, "conflict: exists")})
	rec := rig.up(http.MethodPost, "path=a", "x")
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.Contains(rec.Body.String(), `"status":409`) || !strings.Contains(rec.Body.String(), `"title":"Conflict"`) {
		t.Errorf("body = %s", rec.Body)
	}
}

// TestFilesWriteDisabled: with no broker every route answers 503 with a clear
// message and reaches nothing, never a nil dereference.
func TestFilesWriteDisabled(t *testing.T) {
	t.Parallel()
	for _, mk := range []func() *FilesWriteAPI{
		func() *FilesWriteAPI { return NewFilesWriteAPI(nil, nil) },
		func() *FilesWriteAPI { return nil },
	} {
		rig := &filesRig{logs: &syncBuffer{}}
		r := NewRouter("t", "0").WithAuth(newMemStore(), allowAll{})
		a := mk()
		perm := InProject(Permission{Resource: ProjectFiles, Verb: Create})
		for _, err := range []error{
			Register(r, Operation{OperationID: "up", Method: http.MethodPost, Path: FilesUploadPath, Permission: perm, FileBody: true}, a.Upload),
			Register(r, Operation{OperationID: "rep", Method: http.MethodPut, Path: FilesUploadPath, Permission: perm, FileBody: true}, a.Replace),
			Register(r, Operation{OperationID: "mk", Method: http.MethodPost, Path: FilesMkdirPath, Permission: perm}, a.Mkdir),
			Register(r, Operation{OperationID: "mv", Method: http.MethodPost, Path: FilesMovePath, Permission: perm, DefaultStatus: 204}, a.Move),
			Register(r, Operation{OperationID: "rm", Method: http.MethodDelete, Path: FilesEntryPath, Permission: perm, DefaultStatus: 204}, a.DeleteEntry),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		rig.h = mustBuild(t, r, nil)
		for _, c := range []struct{ method, target string }{
			{http.MethodPost, "content?path=a"},
			{http.MethodPut, "content?path=a&overwrite=true"},
			{http.MethodPost, "mkdir?path=a"},
			{http.MethodPost, "move?from=a&to=b"},
			{http.MethodDelete, "entry?path=a"},
		} {
			rec := rig.do(c.method, c.target, strings.NewReader("x"), 1)
			if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "not configured") {
				t.Errorf("%s %s = %d %s, want a clear 503", c.method, c.target, rec.Code, rec.Body)
			}
		}
	}
}

// TestFilesWritePermissions: each route is refused for a subject that holds
// the other verbs but not its own, in the project's domain, and the broker
// is not reached. A viewer (Read only) can write nothing.
func TestFilesWritePermissions(t *testing.T) {
	t.Parallel()
	routes := []struct{ method, target, verb string }{
		{http.MethodPost, "content?path=a", "Create"},
		{http.MethodPut, "content?path=a&overwrite=true", "Patch"},
		{http.MethodPost, "mkdir?path=a", "Create"},
		{http.MethodPost, "move?from=a&to=b", "Patch"},
		{http.MethodDelete, "entry?path=a", "Delete"},
	}
	verbs := []string{"Read", "Create", "Patch", "Delete"}
	for _, r := range routes {
		for _, held := range verbs {
			t.Run(r.method+" "+r.target+" holding "+held, func(t *testing.T) {
				f := &fakeFiles{}
				g := &grants{allowed: map[string]bool{testSub + "|ProjectFiles|" + held: true}}
				rig := newFilesRigAuth(t, f, g)
				rec := rig.do(r.method, r.target, strings.NewReader("x"), 1)
				want := http.StatusForbidden
				if held == r.verb {
					want = http.StatusOK
					if rec.Code == http.StatusCreated || rec.Code == http.StatusNoContent {
						want = rec.Code
					}
				}
				if (want == http.StatusForbidden) != (rec.Code == http.StatusForbidden) {
					t.Fatalf("holding %s: %d %s, want refused=%v", held, rec.Code, rec.Body, want == http.StatusForbidden)
				}
				if (rec.Code == http.StatusForbidden) != (len(f.called()) == 0) {
					t.Errorf("status %d but the broker saw %v", rec.Code, f.called())
				}
				wantCall := testSub + "|" + filesProj + "|ProjectFiles|" + r.verb
				if len(g.calls) != 1 || g.calls[0] != wantCall {
					t.Errorf("authorizer calls = %v, want [%s]", g.calls, wantCall)
				}
			})
		}
	}
}

// TestFilesWriteRefusesAnonymous: no session, no broker call.
func TestFilesWriteRefusesAnonymous(t *testing.T) {
	t.Parallel()
	f := &fakeFiles{}
	rig := newFilesRig(t, f)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/"+filesProj+"/files/entry?path=a", nil)
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || len(f.called()) != 0 {
		t.Fatalf("anonymous = %d, calls %v", rec.Code, f.called())
	}
}

// failReader fails the test if it is read.
type failReader struct{ t *testing.T }

func (r failReader) Read([]byte) (int, error) {
	r.t.Error("the body was read")
	return 0, io.EOF
}

// TestFilesWriteSizeCap: a Content-Length over the cap is refused with 413
// before a byte is read or forwarded; exactly the cap goes through; an
// unknown length is forwarded as -1 for the broker to cut.
func TestFilesWriteSizeCap(t *testing.T) {
	t.Parallel()
	f := &fakeFiles{}
	rig := newFilesRig(t, f)
	rec := rig.do(http.MethodPost, "content?path=big", failReader{t}, broker.MaxFileBytes+1)
	if rec.Code != http.StatusRequestEntityTooLarge || len(f.called()) != 0 {
		t.Fatalf("over the cap = %d %s, calls %v", rec.Code, rec.Body, f.called())
	}
	// The same for a replace.
	rec = rig.do(http.MethodPut, "content?path=big&overwrite=true", failReader{t}, broker.MaxFileBytes+1)
	if rec.Code != http.StatusRequestEntityTooLarge || len(f.called()) != 0 {
		t.Fatalf("replace over the cap = %d, calls %v", rec.Code, f.called())
	}
	f.onUpload = func(io.Reader) error { return nil }
	rec = rig.do(http.MethodPost, "content?path=ok", strings.NewReader(""), broker.MaxFileBytes)
	if rec.Code != http.StatusCreated || f.size != broker.MaxFileBytes {
		t.Fatalf("exactly the cap = %d, size %d", rec.Code, f.size)
	}
	rec = rig.do(http.MethodPost, "content?path=chunked", strings.NewReader("abc"), -1)
	if rec.Code != http.StatusCreated || f.size != -1 {
		t.Fatalf("unknown length = %d, size %d, want 201 and -1", rec.Code, f.size)
	}
}

// TestFilesWriteOverwriteRules: what reaches the broker as flags. POST never
// overwrites whatever the query says; PUT needs a guard.
func TestFilesWriteOverwriteRules(t *testing.T) {
	t.Parallel()
	sum := strings.Repeat("a", 64)
	f := &fakeFiles{}
	rig := newFilesRig(t, f)

	rec := rig.up(http.MethodPost, "path=a&overwrite=true&expected_sha256="+sum, "x")
	if rec.Code != http.StatusCreated || f.opts.Overwrite || f.opts.ExpectedSHA256 != "" {
		t.Errorf("POST forwarded %+v (status %d), want no overwrite flags", f.opts, rec.Code)
	}
	rec = rig.up(http.MethodPost, "path=a/b&parents=true", "x")
	if rec.Code != http.StatusCreated || !f.opts.Parents {
		t.Errorf("POST parents=true forwarded %+v", f.opts)
	}
	rec = rig.up(http.MethodPost, "path=a", "x")
	if f.opts.Parents {
		t.Errorf("POST without parents forwarded %+v", f.opts)
	}

	before := len(f.called())
	if rec = rig.up(http.MethodPut, "path=a", "x"); rec.Code != http.StatusUnprocessableEntity || len(f.called()) != before {
		t.Errorf("PUT with no guard = %d, calls %d, want 422 and no call", rec.Code, len(f.called())-before)
	}
	if rec = rig.up(http.MethodPut, "path=a&overwrite=false", "x"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("PUT overwrite=false and no hash = %d, want 422", rec.Code)
	}
	for _, bad := range []string{"abc", strings.ToUpper(sum), sum + "0", strings.Repeat("g", 64)} {
		if rec = rig.up(http.MethodPut, "path=a&expected_sha256="+bad, "x"); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("PUT expected_sha256=%q = %d, want 422", bad, rec.Code)
		}
	}
	if len(f.called()) != before {
		t.Errorf("a refused PUT reached the broker: %v", f.called()[before:])
	}
	if rec = rig.up(http.MethodPut, "path=a&overwrite=true", "x"); rec.Code != http.StatusOK || !f.opts.Overwrite || f.opts.ExpectedSHA256 != "" {
		t.Errorf("PUT overwrite=true = %d, forwarded %+v", rec.Code, f.opts)
	}
	if rec = rig.up(http.MethodPut, "path=a&expected_sha256="+sum, "x"); rec.Code != http.StatusOK || f.opts.Overwrite || f.opts.ExpectedSHA256 != sum {
		t.Errorf("PUT expected_sha256 = %d, forwarded %+v", rec.Code, f.opts)
	}
	if rec = rig.up(http.MethodPut, "path=a&overwrite=true&expected_sha256="+sum, "x"); rec.Code != http.StatusOK || !f.opts.Overwrite || f.opts.ExpectedSHA256 != sum {
		t.Errorf("PUT both = %d, forwarded %+v, want both kept", rec.Code, f.opts)
	}
}

// TestFilesWriteForwardsArguments: project, paths and flags reach the broker,
// with the canonical project id.
func TestFilesWriteForwardsArguments(t *testing.T) {
	t.Parallel()
	f := &fakeFiles{}
	rig := newFilesRig(t, f)
	for _, c := range []struct{ method, target string }{
		{http.MethodPost, "mkdir?path=d/e&parents=true"},
		{http.MethodPost, "move?from=a%20b&to=c"},
		{http.MethodDelete, "entry?path=d&recursive=true"},
	} {
		if rec := rig.do(c.method, c.target, nil, 0); rec.Code >= 300 {
			t.Fatalf("%s %s = %d %s", c.method, c.target, rec.Code, rec.Body)
		}
	}
	want := []string{"mkdir " + filesProj + " d/e", "move " + filesProj + " a b c", "delete " + filesProj + " d"}
	got := f.called()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls = %v, want %v", got, want)
	}
	// Uppercase is canonicalised by the guard before the handler sees it.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/"+strings.ToUpper(filesProj)+"/files/entry?path=z", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	if last := f.called(); rec.Code != 204 || last[len(last)-1] != "delete "+filesProj+" z" {
		t.Errorf("uppercase id = %d, calls %v", rec.Code, last)
	}
	// flags: recursive and overwrite forwarded as given, not defaulted on.
	var gotRec, gotOver []bool
	fr := &flagFiles{rec: &gotRec, over: &gotOver}
	rig = newFilesRig(t, fr)
	rig.do(http.MethodDelete, "entry?path=a", nil, 0)
	rig.do(http.MethodDelete, "entry?path=a&recursive=true", nil, 0)
	rig.do(http.MethodPost, "move?from=a&to=b", nil, 0)
	rig.do(http.MethodPost, "move?from=a&to=b&overwrite=true", nil, 0)
	if len(gotRec) != 2 || gotRec[0] || !gotRec[1] || len(gotOver) != 2 || gotOver[0] || !gotOver[1] {
		t.Errorf("recursive %v overwrite %v, want [false true] each", gotRec, gotOver)
	}
}

type flagFiles struct {
	fakeFiles
	rec, over *[]bool
}

func (f *flagFiles) DeleteEntry(_ context.Context, _, _ string, recursive bool) error {
	*f.rec = append(*f.rec, recursive)
	return nil
}

func (f *flagFiles) Move(_ context.Context, _, _, _ string, overwrite bool) error {
	*f.over = append(*f.over, overwrite)
	return nil
}

// TestFilesWriteUploadStreams: the body reaches the broker as it arrives. The
// writer sends the second half only after the broker's side has read the
// first, which a handler that buffered the body first would never allow.
func TestFilesWriteUploadStreams(t *testing.T) {
	t.Parallel()
	first := make(chan struct{})
	f := &fakeFiles{}
	f.onUpload = func(body io.Reader) error {
		buf := make([]byte, 4)
		if _, err := io.ReadFull(body, buf); err != nil {
			return err
		}
		close(first)
		rest, err := io.ReadAll(body)
		f.body = append(buf, rest...)
		return err
	}
	rig := newFilesRig(t, f)
	pr, pw := io.Pipe()
	go func() {
		pw.Write([]byte("abcd"))
		select {
		case <-first:
			pw.Write([]byte("efgh"))
		case <-time.After(5 * time.Second):
		}
		pw.Close()
	}()
	rec := rig.do(http.MethodPost, "content?path=s", pr, -1)
	if rec.Code != http.StatusCreated || string(f.body) != "abcdefgh" {
		t.Fatalf("= %d %s, body %q; want 201 and the whole body (the second half is sent only after the first was consumed)", rec.Code, rec.Body, f.body)
	}
}

// TestFilesWriteUploadAnswers: the success answer carries the entry; 201 for
// a new file and 200 for a replace; the write is logged with its actor.
func TestFilesWriteUploadAnswers(t *testing.T) {
	t.Parallel()
	f := &fakeFiles{}
	rig := newFilesRig(t, f)
	rec := rig.up(http.MethodPost, "path=a.txt", "hello")
	if rec.Code != http.StatusCreated || rec.Header().Get("Content-Type") != "application/json" ||
		!strings.Contains(rec.Body.String(), `"name":"a.txt"`) || !strings.Contains(rec.Body.String(), `"sha256":"ab"`) {
		t.Errorf("POST = %d %s %q", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
	}
	if string(f.body) != "hello" || f.size != 5 {
		t.Errorf("broker saw %q size %d", f.body, f.size)
	}
	if rec = rig.up(http.MethodPut, "path=a.txt&overwrite=true", "hello"); rec.Code != http.StatusOK {
		t.Errorf("PUT = %d, want 200", rec.Code)
	}
	if rec = rig.do(http.MethodPost, "mkdir?path=d", nil, 0); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"kind":"dir"`) {
		t.Errorf("mkdir = %d %s", rec.Code, rec.Body)
	}
	if rec = rig.do(http.MethodPost, "move?from=a&to=b", nil, 0); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("move = %d %q", rec.Code, rec.Body)
	}
	if rec = rig.do(http.MethodDelete, "entry?path=a", nil, 0); rec.Code != http.StatusNoContent {
		t.Errorf("delete = %d", rec.Code)
	}
	logs := rig.logs.String()
	var audit map[string]any
	for _, e := range logEntries(t, rig.logs) {
		if e["msg"] == "project files write" && e["op"] == "upload" {
			audit = e
		}
	}
	if audit == nil || audit["level"] != "info" || audit["actor"] != testSub || audit["path"] != "a.txt" || audit["project"] != filesProj {
		t.Errorf("write not audited: %s", logs)
	}
}

// TestFilesWriteLogsServerFaultsAtError: a broker fault is logged at error
// and a caller's conflict is not.
func TestFilesWriteLogsServerFaultsAtError(t *testing.T) {
	t.Parallel()
	rig := newFilesRig(t, &fakeFiles{err: bkErr(brokerclient.ErrConflict, 409, "conflict")})
	rig.do(http.MethodPost, "mkdir?path=a", nil, 0)
	if strings.Contains(rig.logs.String(), `"level":"error"`) {
		t.Errorf("a conflict was logged at error: %s", rig.logs)
	}
	rig = newFilesRig(t, &fakeFiles{err: bkErr(brokerclient.ErrUnauthorized, 401, "unauthorized")})
	rig.do(http.MethodPost, "mkdir?path=a", nil, 0)
	if !strings.Contains(rig.logs.String(), `"level":"error"`) {
		t.Errorf("a refused broker token was not logged at error: %s", rig.logs)
	}
}

// brokerRig is the real broker on a temp dir behind the real client, under
// the routes.
type brokerRig struct {
	*filesRig
	root string
}

func newBrokerRig(t *testing.T) *brokerRig {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, broker.ProjectFolder(filesProj)), 0o770); err != nil {
		t.Fatal(err)
	}
	store, err := broker.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := broker.NewServer(store, filesToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	c, err := brokerclient.New(brokerclient.Config{BaseURL: ts.URL, Token: filesToken})
	if err != nil {
		t.Fatal(err)
	}
	return &brokerRig{filesRig: newFilesRig(t, c), root: root}
}

func (b *brokerRig) read(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(b.root, broker.ProjectFolder(filesProj), rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// TestFilesWriteAgainstTheBroker runs the routes over the real broker and
// client: the conflict rules, the hash guard and the path rules are the
// broker's, mapped to this API's statuses.
func TestFilesWriteAgainstTheBroker(t *testing.T) {
	t.Parallel()
	b := newBrokerRig(t)
	status := func(rec *httptest.ResponseRecorder, want int, what string) {
		t.Helper()
		if rec.Code != want {
			t.Fatalf("%s = %d %s, want %d", what, rec.Code, rec.Body, want)
		}
	}
	rec := b.up(http.MethodPost, "path=a.txt", "one")
	status(rec, 201, "upload")
	if !strings.Contains(rec.Body.String(), sha("one")) || b.read(t, "a.txt") != "one" {
		t.Errorf("stored %q, answer %s", b.read(t, "a.txt"), rec.Body)
	}
	status(b.up(http.MethodPost, "path=a.txt", "two"), 409, "upload over an existing file")
	status(b.up(http.MethodPost, "path=a.txt&overwrite=true", "two"), 409, "POST overwrite=true is not a thing")
	if b.read(t, "a.txt") != "one" {
		t.Errorf("a refused upload changed the file to %q", b.read(t, "a.txt"))
	}
	status(b.up(http.MethodPut, "path=a.txt", "two"), 422, "replace with no guard")
	status(b.up(http.MethodPut, "path=a.txt&expected_sha256="+sha("other"), "two"), 409, "hash mismatch")
	status(b.up(http.MethodPut, "path=missing.txt&expected_sha256="+sha("one"), "two"), 409, "hash on a missing file")
	status(b.up(http.MethodPut, "path=a.txt&expected_sha256="+sha("one"), "two"), 200, "hash match")
	if b.read(t, "a.txt") != "two" {
		t.Errorf("replaced content = %q", b.read(t, "a.txt"))
	}
	status(b.up(http.MethodPut, "path=a.txt&overwrite=true&expected_sha256="+sha("one"), "three"), 409, "hash holds with overwrite=true")
	status(b.up(http.MethodPut, "path=a.txt&overwrite=true", "three"), 200, "overwrite")
	status(b.up(http.MethodPost, "path=d/new.txt", "x"), 404, "missing parent")
	status(b.up(http.MethodPost, "path=d/new.txt&parents=true", "x"), 201, "parents")
	status(b.up(http.MethodPost, "path=../escape", "x"), 400, "dot dot")
	status(b.up(http.MethodPost, "path=/abs", "x"), 400, "absolute")
	status(b.up(http.MethodPost, "path=d", "x"), 409, "file onto a directory")

	status(b.do(http.MethodPost, "mkdir?path=m", nil, 0), 200, "mkdir")
	status(b.do(http.MethodPost, "mkdir?path=m", nil, 0), 200, "mkdir again")
	status(b.do(http.MethodPost, "mkdir?path=a.txt", nil, 0), 409, "mkdir over a file")
	status(b.do(http.MethodPost, "mkdir?path=x/y", nil, 0), 404, "mkdir missing parent")
	status(b.do(http.MethodPost, "mkdir?path=x/y&parents=true", nil, 0), 200, "mkdir parents")

	status(b.do(http.MethodPost, "move?from=a.txt&to=m/b.txt", nil, 0), 204, "move")
	if b.read(t, "m/b.txt") != "three" {
		t.Errorf("moved content = %q", b.read(t, "m/b.txt"))
	}
	status(b.up(http.MethodPost, "path=c.txt", "c"), 201, "second file")
	status(b.do(http.MethodPost, "move?from=c.txt&to=m/b.txt", nil, 0), 409, "move onto an existing file")
	status(b.do(http.MethodPost, "move?from=c.txt&to=m/b.txt&overwrite=true", nil, 0), 204, "move overwrite")
	status(b.do(http.MethodPost, "move?from=m&to=m/inside", nil, 0), 400, "move into itself")
	status(b.do(http.MethodPost, "move?from=nope&to=z", nil, 0), 404, "move missing")

	status(b.do(http.MethodDelete, "entry?path=m", nil, 0), 409, "delete a directory without recursive")
	status(b.do(http.MethodDelete, "entry?path=m&recursive=true", nil, 0), 204, "delete recursive")
	status(b.do(http.MethodDelete, "entry?path=m", nil, 0), 404, "delete again")
	status(b.do(http.MethodDelete, "entry?path=..", nil, 0), 400, "delete dot dot")
	status(b.do(http.MethodDelete, "entry?path=d/new.txt", nil, 0), 204, "delete a file")
}

// TestFilesWriteChunkedOverTheCapIsCutByTheBroker: with no Content-Length the
// API cannot refuse early, so the broker's 413 is what the caller gets, and
// no partial file is left.
func TestFilesWriteChunkedOverTheCapIsCutByTheBroker(t *testing.T) {
	t.Parallel()
	b := newBrokerRig(t)
	body := io.MultiReader(bytes.NewReader(make([]byte, broker.MaxFileBytes)), strings.NewReader("one byte over"))
	rec := b.do(http.MethodPost, "content?path=big.bin", body, -1)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked over the cap = %d %s, want 413", rec.Code, rec.Body)
	}
	entries, _ := os.ReadDir(filepath.Join(b.root, broker.ProjectFolder(filesProj)))
	if len(entries) != 0 {
		t.Errorf("the project folder holds %v after a refused upload", entries)
	}
}

// TestFilesWriteBrokerPermissionIs403: a directory an agent made read-only
// refuses a write with 403, not a 404 or a 500. Skipped as root, which
// ignores modes.
func TestFilesWriteBrokerPermissionIs403(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	b := newBrokerRig(t)
	dir := filepath.Join(b.root, broker.ProjectFolder(filesProj), "ro")
	if err := os.Mkdir(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if rec := b.up(http.MethodPost, "path=ro/x", "x"); rec.Code != http.StatusForbidden {
		t.Errorf("upload into a read-only directory = %d %s, want 403", rec.Code, rec.Body)
	}
}

// TestFilesWriteBrokerUnreachable: a broker that is down answers 503, not a
// 500 or a hang, and a broker that refuses the token answers 502.
func TestFilesWriteBrokerUnreachable(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.NotFoundHandler())
	url := ts.URL
	ts.Close()
	c, err := brokerclient.New(brokerclient.Config{BaseURL: url, Token: filesToken})
	if err != nil {
		t.Fatal(err)
	}
	rig := newFilesRig(t, c)
	if rec := rig.up(http.MethodPost, "path=a", "x"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("down broker upload = %d %s, want 503", rec.Code, rec.Body)
	}
	if rec := rig.do(http.MethodDelete, "entry?path=a", nil, 0); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("down broker delete = %d, want 503", rec.Code)
	}

	root := t.TempDir()
	store, _ := broker.OpenStore(root)
	srv, _ := broker.NewServer(store, filesToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts2 := httptest.NewServer(srv.Handler())
	defer ts2.Close()
	bad, _ := brokerclient.New(brokerclient.Config{BaseURL: ts2.URL, Token: strings.Repeat("z", 32)})
	if rec := newFilesRig(t, bad).do(http.MethodDelete, "entry?path=a", nil, 0); rec.Code != http.StatusBadGateway {
		t.Errorf("wrong broker token = %d, want 502", rec.Code)
	}
}

// TestFilesWriteUploadBoundsAreConsistent pins that the client gives up after the broker does. Core builds this API's HTTP server with a header timeout only, so no read or write deadline cuts an upload short (core v0.5.0, server/server.go). The client's UploadTimeout (450s) bounds the call.
func TestFilesWriteUploadBoundsAreConsistent(t *testing.T) {
	t.Parallel()
	if brokerclient.DefaultUploadTimeout <= broker.DefaultMaxUploadDuration {
		t.Errorf("client upload timeout %v must exceed the broker's cap %v so its 408 arrives first", brokerclient.DefaultUploadTimeout, broker.DefaultMaxUploadDuration)
	}
}

// TestFilesWriteSpecDocumentsTheUploadBody: Huma is given no body for the two
// upload operations, so the served document must carry the file body and the
// 201 and 200 answers itself, and the other write routes must not gain a body.
func TestFilesWriteSpecDocumentsTheUploadBody(t *testing.T) {
	t.Parallel()
	rig := newFilesRig(t, &fakeFiles{})
	_, spec := fetchSpec(t, rig.h)
	paths := spec["paths"].(map[string]any)
	for _, m := range []string{"post", "put"} {
		op := paths[FilesUploadPath].(map[string]any)[m].(map[string]any)
		body, _ := op["requestBody"].(map[string]any)
		content, _ := body["content"].(map[string]any)
		if _, ok := content["application/octet-stream"]; !ok || body["required"] != true {
			t.Errorf("%s upload requestBody = %v, want a required application/octet-stream body", m, body)
		}
		resp := op["responses"].(map[string]any)
		for _, code := range []string{"200", "201"} {
			c, _ := resp[code].(map[string]any)["content"].(map[string]any)
			if _, ok := c["application/json"]; !ok {
				t.Errorf("%s upload has no JSON schema on %s: %v", m, code, resp[code])
			}
		}
	}
	for _, c := range []struct{ path, method string }{{FilesMkdirPath, "post"}, {FilesMovePath, "post"}, {FilesEntryPath, "delete"}} {
		if op := paths[c.path].(map[string]any)[c.method].(map[string]any); op["requestBody"] != nil {
			t.Errorf("%s %s documents a request body", c.method, c.path)
		}
	}
}

// TestFilesWriteNotFoundNamesProvisioningOnlyForTheRoot: a 404 says the
// project's files are not provisioned only when the project folder itself is
// missing; a missing parent or target is a plain not-found. The probe is a
// stat of the root, and a probe that fails some other way leaves the plain
// text.
func TestFilesWriteNotFoundNamesProvisioningOnlyForTheRoot(t *testing.T) {
	t.Parallel()
	notFound := bkErr(brokerclient.ErrNotFound, 404, "not found")
	for _, c := range []struct {
		name    string
		statErr error
		want    string
		not     string
	}{
		{"folder exists", nil, "no such file or directory", "provisioned"},
		{"folder missing", notFound, "not provisioned yet", "no such file"},
		{"probe fails otherwise", bkErr(brokerclient.ErrInternal, 500, "boom"), "no such file or directory", "provisioned"},
	} {
		for _, route := range []struct{ method, target string }{
			{http.MethodPost, "mkdir?path=a/b"},
			{http.MethodDelete, "entry?path=a"},
			{http.MethodPost, "content?path=a/b"},
		} {
			t.Run(c.name+"/"+route.target, func(t *testing.T) {
				f := &fakeFiles{err: notFound, statErr: c.statErr}
				rig := newFilesRig(t, f)
				rec := rig.do(route.method, route.target, strings.NewReader("x"), 1)
				if rec.Code != 404 || !strings.Contains(rec.Body.String(), c.want) || strings.Contains(rec.Body.String(), c.not) {
					t.Errorf("= %d %s, want 404 saying %q and not %q", rec.Code, rec.Body, c.want, c.not)
				}
				if got := f.called(); !strings.HasPrefix(got[len(got)-1], "stat "+filesProj+" ") || !strings.HasSuffix(got[len(got)-1], " ") {
					t.Errorf("the probe was not a stat of the project root: %v", got)
				}
			})
		}
	}
	// A non-404 failure does not probe.
	f := &fakeFiles{err: bkErr(brokerclient.ErrConflict, 409, "conflict")}
	newFilesRig(t, f).do(http.MethodPost, "mkdir?path=a", nil, 0)
	for _, c := range f.called() {
		if strings.HasPrefix(c, "stat ") {
			t.Errorf("a 409 probed the root: %v", f.called())
		}
	}
}

// TestFilesWriteNotFoundAgainstTheBroker: the same, over the real broker.
func TestFilesWriteNotFoundAgainstTheBroker(t *testing.T) {
	t.Parallel()
	b := newBrokerRig(t)
	rec := b.do(http.MethodPost, "mkdir?path=nope/child", nil, 0)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "no such file or directory") || strings.Contains(rec.Body.String(), "provisioned") {
		t.Errorf("missing parent = %d %s", rec.Code, rec.Body)
	}
	if err := os.RemoveAll(filepath.Join(b.root, broker.ProjectFolder(filesProj))); err != nil {
		t.Fatal(err)
	}
	rec = b.do(http.MethodPost, "mkdir?path=a", nil, 0)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "not provisioned yet") {
		t.Errorf("missing project folder = %d %s", rec.Code, rec.Body)
	}
}

// brokenBody sends data and then fails with err, like a client that stops
// sending before its Content-Length.
type brokenBody struct {
	data []byte
	err  error
}

func (b *brokenBody) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		return 0, b.err
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

// TestFilesWriteBodyEndedEarlyIs400: a body that ends before its
// Content-Length, or breaks, is the client's failure: 400, nothing stored. A
// broker fault with a healthy body is still 503.
func TestFilesWriteBodyEndedEarlyIs400(t *testing.T) {
	t.Parallel()
	unavailable := &brokerclient.Error{Kind: brokerclient.ErrUnavailable, Err: errors.New("unexpected EOF")}
	for _, bodyErr := range []error{io.ErrUnexpectedEOF, errors.New("read tcp: connection reset by peer")} {
		f := &fakeFiles{err: unavailable, onUpload: func(body io.Reader) error {
			_, _ = io.Copy(io.Discard, body)
			return unavailable
		}}
		rig := newFilesRig(t, f)
		for _, method := range []string{http.MethodPost, http.MethodPut} {
			rec := rig.do(method, "content?path=a&overwrite=true", &brokenBody{data: []byte("abc"), err: bodyErr}, 10)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "the upload ended early; nothing was stored") {
				t.Errorf("%s body error %v = %d %s, want 400", method, bodyErr, rec.Code, rec.Body)
			}
		}
	}
	// The same failure with a body that read cleanly is the broker's: 503.
	f := &fakeFiles{err: unavailable}
	rec := newFilesRig(t, f).up(http.MethodPost, "path=a", "abc")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("broker fault with a healthy body = %d %s, want 503", rec.Code, rec.Body)
	}
}

// TestFilesWriteBodyEndedEarlyAgainstTheBroker: over the real client and
// broker a short body is a 400 and leaves no file and no temp file.
func TestFilesWriteBodyEndedEarlyAgainstTheBroker(t *testing.T) {
	t.Parallel()
	b := newBrokerRig(t)
	rec := b.do(http.MethodPost, "content?path=short.bin", &brokenBody{data: []byte("abc"), err: io.ErrUnexpectedEOF}, 1000)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("short body = %d %s, want 400", rec.Code, rec.Body)
	}
	// The broker removes its temp file when it notices the broken body,
	// which can be a moment after the API has answered.
	var entries []os.DirEntry
	for i := 0; i < 100; i++ {
		entries, _ = os.ReadDir(filepath.Join(b.root, broker.ProjectFolder(filesProj)))
		if len(entries) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("the project folder still holds %v two seconds after a short upload", entries)
}

// TestFilesWriteCancelBeatsEndedEarly: when the caller is gone the answer is
// the cancel, not a complaint about its body.
func TestFilesWriteCancelBeatsEndedEarly(t *testing.T) {
	t.Parallel()
	f := &fakeFiles{onUpload: func(body io.Reader) error {
		_, _ = io.Copy(io.Discard, body)
		return context.Canceled
	}}
	rec := newFilesRig(t, f).do(http.MethodPost, "content?path=a", &brokenBody{data: []byte("a"), err: io.ErrUnexpectedEOF}, 10)
	if rec.Code != 499 {
		t.Errorf("cancel with a broken body = %d %s, want 499", rec.Code, rec.Body)
	}
}
