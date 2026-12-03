package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// fakeZip is a ProjectFileZipper that records what it was asked.
type fakeZip struct {
	zip       func(project string, paths []string) (*brokerclient.Content, error)
	preflight func(project string, paths []string) (*broker.ZipPreflight, error)
	calls     []string
	paths     [][]string
}

func (f *fakeZip) Zip(_ context.Context, project string, paths []string) (*brokerclient.Content, error) {
	f.calls, f.paths = append(f.calls, "zip "+project), append(f.paths, paths)
	return f.zip(project, paths)
}

func (f *fakeZip) ZipPreflight(_ context.Context, project string, paths []string) (*broker.ZipPreflight, error) {
	f.calls, f.paths = append(f.calls, "preflight "+project), append(f.paths, paths)
	return f.preflight(project, paths)
}

func zipRouter(t *testing.T, z ProjectFileZipper, grants ...Permission) http.Handler {
	t.Helper()
	authz := &domainGrants{}
	authz.set(grantsIn(readProject, grants...))
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz)
	api := NewProjectFilesAPI(nil, nil).WithZip(z)
	for _, err := range []error{
		Register(r, Operation{OperationID: "zip", Method: http.MethodGet, Path: ProjectFileZipPath, Permission: InProject(filesRead)}, api.Zip),
		Register(r, Operation{OperationID: "zip-pre", Method: http.MethodGet, Path: ProjectFileZipPreflightPath, Permission: InProject(filesRead)}, api.ZipPreflight),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return mustBuild(t, r, nil)
}

func zipContent(body string) *brokerclient.Content {
	return &brokerclient.Content{Body: io.NopCloser(strings.NewReader(body)), Status: 200, Header: http.Header{}, Size: -1}
}

func okZip() *fakeZip {
	return &fakeZip{
		zip:       func(string, []string) (*brokerclient.Content, error) { return zipContent("PKzipbytes"), nil },
		preflight: func(string, []string) (*broker.ZipPreflight, error) { return &broker.ZipPreflight{Files: 1}, nil },
	}
}

func TestZipRoutesNeedProjectFilesRead(t *testing.T) {
	t.Parallel()
	f := okZip()
	for _, c := range []struct {
		name    string
		grants  []Permission
		project string
		want    int
	}{
		{"no permission", nil, readProject, http.StatusForbidden},
		{"another permission", []Permission{{Resource: ProjectFiles, Verb: Create}}, readProject, http.StatusForbidden},
		{"another verb", []Permission{{Resource: ProjectFiles, Verb: Delete}}, readProject, http.StatusForbidden},
		{"permission in another project", []Permission{filesRead}, otherProject, http.StatusForbidden},
		{"read", []Permission{filesRead}, readProject, http.StatusOK},
	} {
		for _, route := range []string{"/zip", "/zip/preflight"} {
			f.calls = nil
			rec := serve(t, zipRouter(t, f, c.grants...), http.MethodGet, filesPath(c.project, route, "?path=a"))
			if rec.Code != c.want {
				t.Errorf("%s: GET files%s = %d, want %d", c.name, route, rec.Code, c.want)
			}
			if (c.want == http.StatusOK) != (len(f.calls) == 1) {
				t.Errorf("%s: GET files%s made %v broker calls", c.name, route, f.calls)
			}
		}
	}
}

func TestZipForwardsEveryPathInOrder(t *testing.T) {
	t.Parallel()
	f := okZip()
	h := zipRouter(t, f, filesRead)
	q := url.Values{"path": {"b dir", "", ".", "a&x=1/é"}}.Encode()
	for _, route := range []string{"/zip", "/zip/preflight"} {
		rec := serve(t, h, http.MethodGet, filesPath(readProject, route, "?"+q))
		if rec.Code != 200 {
			t.Fatalf("%s = %d %s", route, rec.Code, rec.Body)
		}
	}
	for i, got := range f.paths {
		if strings.Join(got, "|") != "b dir|||a&x=1/é" {
			t.Errorf("call %d (%s) paths = %q", i, f.calls[i], got)
		}
		if f.calls[i] != []string{"zip " + readProject, "preflight " + readProject}[i] {
			t.Errorf("call %d = %s", i, f.calls[i])
		}
	}
}

func TestZipPathCount(t *testing.T) {
	t.Parallel()
	f := okZip()
	h := zipRouter(t, f, filesRead)
	many := func(n int) string { return "?" + strings.Repeat("path=a&", n)[:n*7-1] }
	for _, c := range []struct {
		query string
		want  int
	}{
		{"", 400}, {"?other=1", 400}, {many(1), 200}, {many(broker.MaxZipPaths), 200}, {many(broker.MaxZipPaths + 1), 400},
	} {
		for _, route := range []string{"/zip", "/zip/preflight"} {
			rec := serve(t, h, http.MethodGet, filesPath(readProject, route, c.query))
			if rec.Code != c.want {
				t.Errorf("%s with %.20q = %d, want %d", route, c.query, rec.Code, c.want)
			}
		}
	}
	if len(f.calls) != 2*2 {
		t.Errorf("a refused request reached the broker: %v", f.calls)
	}
}

func TestZipHeadersAndName(t *testing.T) {
	t.Parallel()
	f := okZip()
	h := zipRouter(t, f, filesRead)
	for _, c := range []struct{ query, name string }{
		{"?path=docs/my+files", `filename="my files.zip"`},
		{"?path=a&path=b", `filename=files.zip`},
		{"?path=.", `filename=files.zip`},
		{"?path=.&path=a", `filename=files.zip`},
		{"?path=x%22y%5Cz.txt", `filename=xyz.txt.zip`},
	} {
		rec := serve(t, h, http.MethodGet, filesPath(readProject, "/zip", c.query))
		if rec.Code != 200 || rec.Body.String() != "PKzipbytes" {
			t.Fatalf("%s = %d %q", c.query, rec.Code, rec.Body)
		}
		hd := rec.Header()
		if cd := hd.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, c.name) {
			t.Errorf("%s: Content-Disposition = %q, want %s", c.query, cd, c.name)
		}
		for k, v := range map[string]string{
			"Content-Type": "application/zip", "X-Content-Type-Options": "nosniff", "Cache-Control": "private, no-cache",
			"Content-Security-Policy": fileCSP, "X-Accel-Buffering": "no",
		} {
			if hd.Get(k) != v {
				t.Errorf("%s = %q, want %q", k, hd.Get(k), v)
			}
		}
	}
}

func TestZipPreflightBody(t *testing.T) {
	t.Parallel()
	f := okZip()
	f.preflight = func(string, []string) (*broker.ZipPreflight, error) {
		return &broker.ZipPreflight{Files: 3, Dirs: 2, Bytes: 15, Skipped: 4, MaxBytes: 100, MaxEntries: 50, Exceeded: true}, nil
	}
	rec := serve(t, zipRouter(t, f, filesRead), http.MethodGet, filesPath(readProject, "/zip/preflight", "?path=a"))
	if rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	for _, want := range []string{`"files":3`, `"dirs":2`, `"bytes":15`, `"skipped":4`, `"max_bytes":100`, `"max_entries":50`, `"exceeded":true`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("body lacks %s: %s", want, rec.Body)
		}
	}
}

func TestZipErrorMapping(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind   *brokerclient.Kind
		status int
		want   int
	}{
		{brokerclient.ErrBadRequest, 400, 400},
		{brokerclient.ErrUnauthorized, 401, 502},
		{brokerclient.ErrForbidden, 403, 502},
		{brokerclient.ErrNotFound, 404, 404},
		{brokerclient.ErrTimeout, 408, 504},
		{brokerclient.ErrConflict, 409, 409},
		{brokerclient.ErrTooLarge, 413, 413},
		{brokerclient.ErrUnprocessable, 422, 422},
		{brokerclient.ErrBusy, 503, 503},
		{brokerclient.ErrInternal, 500, 502},
		{brokerclient.ErrUnavailable, 0, 503},
	} {
		err := brokerErr(c.kind, c.status)
		f := &fakeZip{
			zip:       func(string, []string) (*brokerclient.Content, error) { return nil, err },
			preflight: func(string, []string) (*broker.ZipPreflight, error) { return nil, err },
		}
		for _, route := range []string{"/zip", "/zip/preflight"} {
			rec := serve(t, zipRouter(t, f, filesRead), http.MethodGet, filesPath(readProject, route, "?path=x"))
			if rec.Code != c.want {
				t.Errorf("%v on %s = %d, want %d", c.kind, route, rec.Code, c.want)
			}
			if strings.Contains(rec.Body.String(), "secret broker text") {
				t.Errorf("%v on %s leaks the broker's text: %s", c.kind, route, rec.Body)
			}
		}
	}
}

func TestZipDisabledBroker(t *testing.T) {
	t.Parallel()
	for _, z := range []ProjectFileZipper{nil, ProjectFileZipper(nil)} {
		h := zipRouter(t, z, filesRead)
		for _, route := range []string{"/zip", "/zip/preflight"} {
			if rec := serve(t, h, http.MethodGet, filesPath(readProject, route, "?path=a")); rec.Code != http.StatusServiceUnavailable {
				t.Errorf("disabled GET files%s = %d, want 503", route, rec.Code)
			}
		}
	}
	// An API built without WithZip is the same.
	if (&ProjectFilesAPI{}).zipper != nil {
		t.Fatal("zero API has a zipper")
	}
}

// genBody produces n chunks of 64 KiB, counting what was produced, and can
// fail after failAfter chunks (0 means never).
type genBody struct {
	produced  atomic.Int64
	n         int
	failAfter int
	closed    atomic.Bool
}

func (g *genBody) Read(b []byte) (int, error) {
	done := g.produced.Load()
	if g.failAfter > 0 && done >= int64(g.failAfter)<<16 {
		return 0, errors.New("broker cut the stream")
	}
	if done >= int64(g.n)<<16 {
		return 0, io.EOF
	}
	n := min(len(b), 1<<16)
	g.produced.Add(int64(n))
	return n, nil
}

func (g *genBody) Close() error { g.closed.Store(true); return nil }

func getReal(t *testing.T, h http.Handler, path string) (*http.Response, func()) {
	t.Helper()
	ts := httptest.NewServer(h)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	resp, err := ts.Client().Do(req)
	if err != nil {
		ts.Close()
		t.Fatal(err)
	}
	return resp, func() { resp.Body.Close(); ts.CloseClientConnections(); ts.Close() }
}

// The body is copied through as it is read: after the client has read one
// chunk of a 256 MiB zip the broker has produced a few MiB at most (socket
// buffers), not the zip; and closing the response closes the broker's body.
func TestZipStreamsWithoutBuffering(t *testing.T) {
	t.Parallel()
	g := &genBody{n: 4096} // 256 MiB
	f := okZip()
	f.zip = func(string, []string) (*brokerclient.Content, error) {
		return &brokerclient.Content{Body: g, Status: 200, Header: http.Header{}, Size: -1}, nil
	}
	resp, done := getReal(t, zipRouter(t, f, filesRead), filesPath(readProject, "/zip", "?path=a"))
	defer done()
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1<<16)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // let the copy run into the full socket
	if got := g.produced.Load(); got > 16<<20 {
		t.Fatalf("%d bytes produced after the client read 64 KiB: the zip is being buffered", got)
	}
	resp.Body.Close()
	deadline := time.Now().Add(loadFactor * 5 * time.Second)
	for !g.closed.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !g.closed.Load() {
		t.Fatal("the broker's body was not closed when the client went")
	}
}

// A stream the broker cuts after the headers must not end as a clean,
// shorter body: the client's read has to fail.
func TestZipCutStreamFailsTheDownload(t *testing.T) {
	t.Parallel()
	g := &genBody{n: 100, failAfter: 5}
	f := okZip()
	f.zip = func(string, []string) (*brokerclient.Content, error) {
		return &brokerclient.Content{Body: g, Status: 200, Header: http.Header{}, Size: -1}, nil
	}
	resp, done := getReal(t, zipRouter(t, f, filesRead), filesPath(readProject, "/zip", "?path=a"))
	defer done()
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	if err == nil {
		t.Fatalf("a cut stream read as complete (%d bytes)", n)
	}
	if !g.closed.Load() {
		t.Error("the broker's body was not closed")
	}
}

// A complete stream ends cleanly and closes the broker's body.
func TestZipCompleteStreamEndsCleanly(t *testing.T) {
	t.Parallel()
	g := &genBody{n: 10}
	f := okZip()
	f.zip = func(string, []string) (*brokerclient.Content, error) {
		return &brokerclient.Content{Body: g, Status: 200, Header: http.Header{}, Size: -1}, nil
	}
	resp, done := getReal(t, zipRouter(t, f, filesRead), filesPath(readProject, "/zip", "?path=a"))
	defer done()
	n, err := io.Copy(io.Discard, resp.Body)
	if err != nil || n != g.produced.Load() || n < 10<<16 || !g.closed.Load() {
		t.Fatalf("n=%d err=%v closed=%v", n, err, g.closed.Load())
	}
}
