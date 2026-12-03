package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

const (
	readProject  = "11111111-1111-4111-8111-111111111111"
	otherProject = "22222222-2222-4222-8222-222222222222"
)

var filesRead = Permission{Resource: ProjectFiles, Verb: Read}

// fakeReadFiles is a ProjectFileReader that records what it was asked.
type fakeReadFiles struct {
	list     func(project, path string) (*broker.ListResponse, error)
	content  func(project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error)
	download func(project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error)
	calls    []string
	opts     brokerclient.ReadOptions
}

func (f *fakeReadFiles) List(_ context.Context, project, path string) (*broker.ListResponse, error) {
	f.calls = append(f.calls, "list "+project+" "+path)
	return f.list(project, path)
}

func (f *fakeReadFiles) Content(_ context.Context, project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
	f.calls, f.opts = append(f.calls, "content "+project+" "+path), opt
	return f.content(project, path, opt)
}

func (f *fakeReadFiles) Download(_ context.Context, project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
	f.calls, f.opts = append(f.calls, "download "+project+" "+path), opt
	return f.download(project, path, opt)
}

func brokerErr(kind *brokerclient.Kind, status int) error {
	return &brokerclient.Error{Kind: kind, Status: status, Message: "secret broker text"}
}

func contentOf(mediaType, body string) *brokerclient.Content {
	h := http.Header{}
	h.Set("Accept-Ranges", "bytes")
	h.Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
	return &brokerclient.Content{Body: io.NopCloser(strings.NewReader(body)), Status: 200, Header: h, MediaType: mediaType, Size: int64(len(body))}
}

// filesRouter serves the read routes for a caller granted grants in
// readProject only.
func filesRouter(t *testing.T, reader ProjectFileReader, grants ...Permission) http.Handler {
	t.Helper()
	authz := &domainGrants{}
	authz.set(grantsIn(readProject, grants...))
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz)
	api := NewProjectFilesAPI(reader, nil)
	for _, err := range []error{
		Register(r, Operation{OperationID: "list", Method: http.MethodGet, Path: ProjectFilesPath, Permission: InProject(filesRead)}, api.ListFiles),
		Register(r, Operation{OperationID: "view", Method: http.MethodGet, Path: ProjectFileContentPath, Permission: InProject(filesRead)}, api.ViewFile),
		Register(r, Operation{OperationID: "download", Method: http.MethodGet, Path: ProjectFileDownloadPath, Permission: InProject(filesRead)}, api.DownloadFile),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return mustBuild(t, r, nil)
}

func filesPath(project, route, query string) string {
	return "/api/v1/projects/" + project + "/files" + route + query
}

func TestFilesRoutesNeedProjectFilesRead(t *testing.T) {
	t.Parallel()
	f := &fakeReadFiles{}
	for _, c := range []struct {
		name    string
		grants  []Permission
		project string
		want    int
	}{
		{"no permission", nil, readProject, http.StatusForbidden},
		{"another permission", []Permission{{Resource: ProjectFiles, Verb: Create}}, readProject, http.StatusForbidden},
		{"permission in another project", []Permission{filesRead}, otherProject, http.StatusForbidden},
	} {
		for _, route := range []string{"", "/content?path=a", "/download?path=a"} {
			rec := serve(t, filesRouter(t, f, c.grants...), http.MethodGet, filesPath(c.project, route, ""))
			if rec.Code != c.want {
				t.Errorf("%s: GET files%s = %d, want %d", c.name, route, rec.Code, c.want)
			}
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("the broker was called for a caller without the permission: %v", f.calls)
	}
}

func TestListFiles(t *testing.T) {
	t.Parallel()
	mod := time.Date(2026, 11, 19, 1, 2, 3, 0, time.UTC)
	f := &fakeReadFiles{list: func(project, path string) (*broker.ListResponse, error) {
		return &broker.ListResponse{Path: path, Truncated: true, Entries: []broker.Entry{{Name: "a.txt", Kind: broker.KindFile, Size: 5, ModTime: mod}}}, nil
	}}
	rec := serve(t, filesRouter(t, f, filesRead), http.MethodGet, filesPath(readProject, "", "?path=docs"))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, want := range []string{`"path":"docs"`, `"name":"a.txt"`, `"kind":"file"`, `"size":5`, `"mod_time":"2026-11-19T01:02:03Z"`, `"truncated":true`} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
	if len(f.calls) != 1 || f.calls[0] != "list "+readProject+" docs" {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestListFilesEmptyRootWhenNotProvisioned(t *testing.T) {
	t.Parallel()
	f := &fakeReadFiles{list: func(string, string) (*broker.ListResponse, error) {
		return nil, brokerErr(brokerclient.ErrNotFound, 404)
	}}
	h := filesRouter(t, f, filesRead)
	rec := serve(t, h, http.MethodGet, filesPath(readProject, "", ""))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"entries":[]`) || !strings.Contains(rec.Body.String(), `"truncated":false`) {
		t.Fatalf("root 404 = %d %s, want 200 with an empty listing", rec.Code, rec.Body)
	}
	// Below the root the same 404 is real.
	rec = serve(t, h, http.MethodGet, filesPath(readProject, "", "?path=sub"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("sub 404 = %d, want 404", rec.Code)
	}
}

// TestBrokerErrorMapping pins the status of every broker error kind, on
// every route, and that the broker's own text is never shown.
func TestBrokerErrorMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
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
		{brokerclient.ErrTooLarge, 413, 502},
		{brokerclient.ErrRangeNotSatisfiable, 416, 416},
		{brokerclient.ErrUnprocessable, 422, 422},
		{brokerclient.ErrBusy, 503, 503},
		{brokerclient.ErrInternal, 500, 502},
		{brokerclient.ErrUnavailable, 0, 503},
	}
	for _, c := range cases {
		err := brokerErr(c.kind, c.status)
		f := &fakeReadFiles{
			list:     func(string, string) (*broker.ListResponse, error) { return nil, err },
			content:  func(string, string, brokerclient.ReadOptions) (*brokerclient.Content, error) { return nil, err },
			download: func(string, string, brokerclient.ReadOptions) (*brokerclient.Content, error) { return nil, err },
		}
		h := filesRouter(t, f, filesRead)
		// "" is the root listing, where only a 404 is not an error.
		for _, route := range []string{"", "?path=x", "/content?path=x", "/download?path=x"} {
			suffix, query, _ := strings.Cut(route, "?")
			if query != "" {
				query = "?" + query
			}
			rec := serve(t, h, http.MethodGet, filesPath(readProject, suffix, query))
			want := c.want
			if route == "" && c.kind == brokerclient.ErrNotFound {
				want = http.StatusOK
			}
			if rec.Code != want {
				t.Errorf("%v on %q = %d, want %d", c.kind, route, rec.Code, want)
			}
			if strings.Contains(rec.Body.String(), "secret broker text") {
				t.Errorf("%v on %q leaks the broker's text: %s", c.kind, route, rec.Body)
			}
		}
	}
}

func TestFilesDisabledBroker(t *testing.T) {
	t.Parallel()
	for _, reader := range []ProjectFileReader{nil, ProjectFileReader(nil)} {
		h := filesRouter(t, reader, filesRead)
		for _, route := range []string{"", "/content?path=a", "/download?path=a"} {
			rec := serve(t, h, http.MethodGet, filesPath(readProject, route, ""))
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("disabled GET files%s = %d, want 503", route, rec.Code)
			}
		}
	}
	// A nil API (never wired) answers the same and does not panic.
	var api *ProjectFilesAPI
	if _, err := api.ListFiles(context.Background(), &ListProjectFilesInput{}); err == nil {
		t.Fatal("nil API answered without an error")
	}
}

func TestViewFileHeaders(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, mediaType, route string
		inline                 bool
	}{
		{"png inline", "image/png", "/content", true},
		{"jpeg with parameters", "image/jpeg; charset=binary", "/content", true},
		{"pdf inline", "application/pdf", "/content", true},
		{"svg attachment", "image/svg+xml", "/content", false},
		{"html attachment", "text/html; charset=utf-8", "/content", false},
		{"text attachment", "text/plain; charset=utf-8", "/content", false},
		{"unknown attachment", "", "/content", false},
		{"download of a png is an attachment", "image/png", "/download", false},
		{"download of a pdf is an attachment", "application/pdf", "/download", false},
	} {
		mk := func(string, string, brokerclient.ReadOptions) (*brokerclient.Content, error) {
			return contentOf(c.mediaType, "BODY"), nil
		}
		f := &fakeReadFiles{content: mk, download: mk}
		rec := serve(t, filesRouter(t, f, filesRead), http.MethodGet, filesPath(readProject, c.route, "?path=dir/na%22me%0Ax.png"))
		if rec.Code != 200 || rec.Body.String() != "BODY" {
			t.Fatalf("%s: %d %q", c.name, rec.Code, rec.Body)
		}
		if want := strings.TrimPrefix(c.route, "/") + " "; len(f.calls) != 1 || !strings.HasPrefix(f.calls[0], want) {
			t.Errorf("%s: broker calls %v, want one %q call", c.name, f.calls, want)
		}
		h := rec.Header()
		if h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", c.name)
		}
		csp := h.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'self'") {
			t.Errorf("%s: csp %q", c.name, csp)
		}
		if got, want := strings.Contains(csp, "sandbox"), c.mediaType != "application/pdf" || !c.inline; got != want {
			t.Errorf("%s: sandbox in csp = %v, want %v (%q)", c.name, got, want, csp)
		}
		if c.inline {
			if h.Get("Content-Disposition") != "inline" || !strings.HasPrefix(h.Get("Content-Type"), strings.SplitN(c.mediaType, ";", 2)[0]) {
				t.Errorf("%s: disposition %q type %q", c.name, h.Get("Content-Disposition"), h.Get("Content-Type"))
			}
		} else {
			if !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || h.Get("Content-Type") != "application/octet-stream" {
				t.Errorf("%s: disposition %q type %q", c.name, h.Get("Content-Disposition"), h.Get("Content-Type"))
			}
			if strings.ContainsAny(h.Get("Content-Disposition"), "\n\r") || !strings.Contains(h.Get("Content-Disposition"), "name") {
				t.Errorf("%s: disposition %q", c.name, h.Get("Content-Disposition"))
			}
		}
		if h.Get("Content-Length") != "4" || h.Get("Accept-Ranges") != "bytes" || h.Get("Last-Modified") == "" {
			t.Errorf("%s: length %q ranges %q modified %q", c.name, h.Get("Content-Length"), h.Get("Accept-Ranges"), h.Get("Last-Modified"))
		}
	}
}

func TestViewFileFilenameIsSafe(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"a/b/report.txt": "report.txt", "x\"y\n.txt": "xy.txt", "..": "..", "": "download", "a\\b": "ab"} {
		if got := safeFilename(in); got != want {
			t.Errorf("safeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestViewFileForwardsRange(t *testing.T) {
	t.Parallel()
	f := &fakeReadFiles{content: func(_, _ string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
		c := contentOf("application/pdf", "23")
		c.Status = 206
		c.Header.Set("Content-Range", "bytes 2-3/10")
		return c, nil
	}}
	req := httptest.NewRequest(http.MethodGet, filesPath(readProject, "/content", "?path=a.pdf"), nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	req.Header.Set("Range", "bytes=2-3")
	req.Header.Set("If-Range", "Mon, 02 Jan 2006 15:04:05 GMT")
	rec := httptest.NewRecorder()
	filesRouter(t, f, filesRead).ServeHTTP(rec, req)
	if rec.Code != 206 || rec.Header().Get("Content-Range") != "bytes 2-3/10" || rec.Body.String() != "23" {
		t.Fatalf("%d %q %q", rec.Code, rec.Header().Get("Content-Range"), rec.Body)
	}
	if f.opts.Range != "bytes=2-3" || f.opts.IfRange != "Mon, 02 Jan 2006 15:04:05 GMT" {
		t.Fatalf("broker got %+v", f.opts)
	}
}

func TestViewFileNeedsAPath(t *testing.T) {
	t.Parallel()
	f := &fakeReadFiles{}
	for _, route := range []string{"/content", "/download", "/content?path="} {
		rec := serve(t, filesRouter(t, f, filesRead), http.MethodGet, filesPath(readProject, route, ""))
		if rec.Code != 400 && rec.Code != 422 {
			t.Errorf("GET files%s = %d, want 400 or 422", route, rec.Code)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("broker called: %v", f.calls)
	}
}

// slowBody hands out its first chunk, then waits on release, and records
// that it was closed.
type slowBody struct {
	first   *strings.Reader
	release chan struct{}
	closed  chan struct{}
}

func (b *slowBody) Read(p []byte) (int, error) {
	if b.first.Len() > 0 {
		return b.first.Read(p)
	}
	<-b.release
	return 0, io.EOF
}

func (b *slowBody) Close() error { close(b.closed); return nil }

// TestViewFileStreamsWithoutBuffering: the first chunk reaches the client
// while the broker's body is still open, and the body is closed at the end.
func TestViewFileStreamsWithoutBuffering(t *testing.T) {
	t.Parallel()
	// The first chunk is larger than net/http's 4 KiB write buffer, which
	// would otherwise hold a small one until the handler returns.
	body := &slowBody{first: strings.NewReader(strings.Repeat("h", 64<<10)), release: make(chan struct{}), closed: make(chan struct{})}
	var once sync.Once
	releaseBody := func() { once.Do(func() { close(body.release) }) }
	f := &fakeReadFiles{content: func(string, string, brokerclient.ReadOptions) (*brokerclient.Content, error) {
		return &brokerclient.Content{Body: body, Status: 200, Header: http.Header{}, MediaType: "image/png", Size: -1}, nil
	}}
	srv := httptest.NewServer(filesRouter(t, f, filesRead))
	defer func() { releaseBody(); srv.Close() }()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+filesPath(readProject, "/content", "?path=a.png"), nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.ContentLength != -1 || resp.Header.Get("Content-Length") != "" {
		t.Fatalf("unknown size sent Content-Length %q (%d)", resp.Header.Get("Content-Length"), resp.ContentLength)
	}
	got := make([]byte, 64<<10)
	done := make(chan error, 1)
	go func() { _, err := io.ReadFull(resp.Body, got); done <- err }()
	select {
	case err := <-done:
		if err != nil || string(got) != strings.Repeat("h", 64<<10) {
			t.Fatalf("first chunk wrong (%d bytes), %v", len(got), err)
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the first chunk did not arrive while the broker body was open: the response is buffered")
	}
	select {
	case <-body.closed:
		t.Fatal("body closed before the end")
	default:
	}
	releaseBody()
	rest, _ := io.ReadAll(resp.Body)
	if len(rest) != 0 {
		t.Fatalf("rest %q", rest)
	}
	select {
	case <-body.closed:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the broker body was never closed")
	}
}

func TestErrorKindsAreAllMapped(t *testing.T) {
	t.Parallel()
	// A kind this API has not heard of is a 502, not a 200 or a panic.
	a := NewProjectFilesAPI(nil, nil)
	err := a.brokerError(context.Background(), "x", errors.New("unrelated"))
	if err == nil || !strings.Contains(err.Error(), "files service failed") {
		t.Fatalf("got %v", err)
	}
}

// TestBrokerErrorOfACancelledRequest: a client that went away is answered
// 503 whatever the broker said, and not logged as a broker fault.
func TestBrokerErrorOfACancelledRequest(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := NewProjectFilesAPI(nil, nil).brokerError(ctx, "x", brokerErr(brokerclient.ErrNotFound, 404))
	var se interface{ GetStatus() int }
	if !errors.As(err, &se) || se.GetStatus() != http.StatusServiceUnavailable {
		t.Fatalf("got %v, want a 503", err)
	}
}

// TestViewFileMultiRangeAnswersTheWholeFile: several ranges are never
// forwarded (the broker would answer multipart/byteranges, which this route
// would label as one type), nor is the If-Range that goes with them; one
// range still is.
func TestViewFileMultiRangeAnswersTheWholeFile(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		rng       string
		forwarded bool
	}{
		{"bytes=0-1,4-5", false},
		{"bytes=0-1, 4-5", false},
		{"bytes=0-1", true},
		{"bytes=-5", true},
	} {
		f := &fakeReadFiles{content: func(string, string, brokerclient.ReadOptions) (*brokerclient.Content, error) {
			return contentOf("image/png", "WHOLE"), nil
		}}
		req := httptest.NewRequest(http.MethodGet, filesPath(readProject, "/content", "?path=a.png"), nil)
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
		req.Header.Set("Range", c.rng)
		req.Header.Set("If-Range", "Mon, 02 Jan 2006 15:04:05 GMT")
		rec := httptest.NewRecorder()
		filesRouter(t, f, filesRead).ServeHTTP(rec, req)
		if rec.Code != 200 || rec.Body.String() != "WHOLE" {
			t.Fatalf("%q: %d %q", c.rng, rec.Code, rec.Body)
		}
		want := brokerclient.ReadOptions{}
		if c.forwarded {
			want = brokerclient.ReadOptions{Range: c.rng, IfRange: "Mon, 02 Jan 2006 15:04:05 GMT"}
		}
		if f.opts != want {
			t.Errorf("%q: broker got %+v, want %+v", c.rng, f.opts, want)
		}
	}
}
