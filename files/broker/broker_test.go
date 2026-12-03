package broker_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/volumes"
)

const (
	tok = "s3cret-token-s3cret-token-s3cret-token"
	P1  = "11111111-1111-4111-8111-111111111111"
	P2  = "22222222-2222-4222-8222-222222222222"
)

type env struct {
	root   string
	ts     *httptest.Server
	st     *broker.Store
	srv    *broker.Server
	client *http.Client
}

func (e *env) writeBig(t *testing.T, project, rel string, size int64) {
	t.Helper()
	e.write(t, project, rel, "")
	if err := os.Truncate(filepath.Join(e.root, broker.ProjectFolder(project), rel), size); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) *env { return setupWith(t, nil) }

func setupWith(t *testing.T, tweak func(*broker.Server)) *env {
	t.Helper()
	root := t.TempDir()
	st, err := broker.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv, err := broker.NewServer(st, tok, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tweak != nil {
		tweak(srv)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.CloseClientConnections)
	t.Cleanup(ts.Close)
	return &env{root, ts, st, srv, http.DefaultClient}
}

func (e *env) write(t *testing.T, project, rel, body string) {
	t.Helper()
	p := filepath.Join(e.root, broker.ProjectFolder(project), rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *env) get(t *testing.T, route, project, rel string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	u := e.ts.URL + "/v1/projects/" + project + "/" + route + "?path=" + url.QueryEscape(rel)
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Errorf("%s: %v", route, err)
		return nil, ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestFolderNameMatchesVolumes(t *testing.T) {
	if broker.ProjectFolder("abc") != volumes.FilesClaim("abc") {
		t.Fatal("folder name drifted from volumes.FilesClaim")
	}
}

func TestListSortedAndKinds(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "b.txt", "bb")
	e.write(t, P1, "a.md", "# hi")
	e.write(t, P1, "sub/c.txt", "c")
	resp, body := e.get(t, "list", P1, "", nil)
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode, body)
	}
	var lr broker.ListResponse
	json.Unmarshal([]byte(body), &lr)
	got := []string{}
	for _, en := range lr.Entries {
		got = append(got, en.Name+":"+string(en.Kind))
	}
	if strings.Join(got, ",") != "a.md:file,b.txt:file,sub:dir" || lr.Truncated {
		t.Fatalf("got %v truncated=%v", got, lr.Truncated)
	}
	if lr.Entries[1].Size != 2 {
		t.Fatalf("size %d", lr.Entries[1].Size)
	}
	_, body = e.get(t, "list", P1, "sub", nil)
	if !strings.Contains(body, `"c.txt"`) {
		t.Fatal(body)
	}
}

func TestListTruncates(t *testing.T) {
	e := setup(t)
	e.st.MaxEntries = 3
	for i := 0; i < 5; i++ {
		e.write(t, P1, fmt.Sprintf("f%d", i), "x")
	}
	_, body := e.get(t, "list", P1, "", nil)
	var lr broker.ListResponse
	json.Unmarshal([]byte(body), &lr)
	// Truncated listings are the first N the filesystem returned, sorted:
	// not necessarily the first N by name.
	if !lr.Truncated || len(lr.Entries) != 3 || lr.Entries[0].Name >= lr.Entries[1].Name || lr.Entries[1].Name >= lr.Entries[2].Name {
		t.Fatalf("%+v", lr)
	}
}

func TestListOnFileIs422(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "a.txt", "x")
	if r, _ := e.get(t, "list", P1, "a.txt", nil); r.StatusCode != 422 {
		t.Fatal(r.StatusCode)
	}
}

func TestStat(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "n.png", "\x89PNG\r\n\x1a\n....")
	e.write(t, P1, "noext", "<html><body>hi</body></html>")
	_, body := e.get(t, "stat", P1, "n.png", nil)
	var en broker.Entry
	json.Unmarshal([]byte(body), &en)
	if en.Kind != "file" || en.MediaType != "image/png" || en.Size != 12 {
		t.Fatalf("%+v", en)
	}
	_, body = e.get(t, "stat", P1, "noext", nil)
	json.Unmarshal([]byte(body), &en)
	if !strings.HasPrefix(en.MediaType, "text/html") {
		t.Fatalf("sniffed %q", en.MediaType)
	}
	_, body = e.get(t, "stat", P1, "", nil)
	json.Unmarshal([]byte(body), &en)
	if en.Kind != "dir" || en.Name != "." {
		t.Fatalf("%+v", en)
	}
	if r, _ := e.get(t, "stat", P1, "missing", nil); r.StatusCode != 404 {
		t.Fatal(r.StatusCode)
	}
}

func TestContentAndRange(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "d.txt", "0123456789")
	r, body := e.get(t, "content", P1, "d.txt", nil)
	if r.StatusCode != 200 || body != "0123456789" || r.Header.Get("Content-Length") != "10" {
		t.Fatal(r.StatusCode, body, r.Header)
	}
	if r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get(broker.MediaTypeHeader) != "text/plain; charset=utf-8" ||
		r.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatal(r.Header)
	}
	r, body = e.get(t, "content", P1, "d.txt", map[string]string{"Range": "bytes=2-5"})
	if r.StatusCode != 206 || body != "2345" || r.Header.Get("Content-Range") != "bytes 2-5/10" {
		t.Fatal(r.StatusCode, body, r.Header)
	}
	r, body = e.get(t, "content", P1, "d.txt", map[string]string{"Range": "bytes=-3"})
	if r.StatusCode != 206 || body != "789" {
		t.Fatal(r.StatusCode, body)
	}
	r, _ = e.get(t, "content", P1, "d.txt", map[string]string{"Range": "bytes=50-60"})
	if r.StatusCode != 416 {
		t.Fatal(r.StatusCode)
	}
	r, _ = e.get(t, "download", P1, "d.txt", nil)
	if r.Header.Get("Content-Disposition") != "attachment" {
		t.Fatal(r.Header)
	}
	e.write(t, P1, "noext", strings.Repeat("<p>hello</p>", 100))
	if r, body = e.get(t, "content", P1, "noext", nil); len(body) != 1200 || !strings.HasPrefix(r.Header.Get(broker.MediaTypeHeader), "text/html") {
		t.Fatal("sniffed file body offset", len(body), r.Header)
	}
	if r, _ = e.get(t, "content", P1, "", nil); r.StatusCode != 422 {
		t.Fatal("dir content", r.StatusCode)
	}
}

func TestReadsFileOverWriteCap(t *testing.T) {
	e := setup(t)
	big := strings.Repeat("a", int(broker.MaxFileBytes)+10)
	e.write(t, P1, "big.bin", big)
	r, body := e.get(t, "content", P1, "big.bin", map[string]string{"Range": fmt.Sprintf("bytes=%d-", broker.MaxFileBytes)})
	if r.StatusCode != 206 || len(body) != 10 {
		t.Fatal(r.StatusCode, len(body))
	}
	r, body = e.get(t, "content", P1, "big.bin", nil)
	if r.StatusCode != 200 || len(body) != len(big) {
		t.Fatal(r.StatusCode, len(body))
	}
}

func TestBadPaths(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "a.txt", "x")
	e.write(t, P2, "secret.txt", "other")
	for _, bad := range []string{
		"../" + broker.ProjectFolder(P2) + "/secret.txt", "..", "a/../../x", "/etc/passwd", "a\\b", "a\x00b", "a//b", "a/./../..", "a/", "./a", "a/./b", ".", "//", "a/..",
		strings.Repeat("a/", broker.MaxPathBytes),
	} {
		for _, route := range []string{"list", "stat", "content"} {
			r, body := e.get(t, route, P1, bad, nil)
			if r.StatusCode != 400 {
				t.Errorf("%s %q: %d %s", route, bad[:min(len(bad), 20)], r.StatusCode, body)
			}
		}
	}
	for _, id := range []string{"a%2Fb", "p1", "-x", strings.Repeat("a", 65), "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA", "AAAAAAAA-aaaa-4aaa-8aaa-aaaaaaaaaaaa", P1 + "0", "11111111111141118111111111111111"} {
		if r, _ := e.get(t, "list", id, "", nil); r.StatusCode != 400 {
			t.Errorf("project %q: %d", id, r.StatusCode)
		}
	}
}

func TestSymlinkEscapes(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "ok.txt", "inside")
	e.write(t, P2, "secret.txt", "other-project")
	e.write(t, P1, "sub/real.txt", "real")
	p1 := filepath.Join(e.root, broker.ProjectFolder(P1))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink("../"+broker.ProjectFolder(P2), filepath.Join(p1, "other")))
	must(os.Symlink("/etc", filepath.Join(p1, "etc")))
	must(os.Symlink("/etc/passwd", filepath.Join(p1, "pw")))
	must(os.Symlink("../"+broker.ProjectFolder(P2)+"/secret.txt", filepath.Join(p1, "s.txt")))
	must(os.Symlink("sub", filepath.Join(p1, "inner")))
	must(os.Symlink("ok.txt", filepath.Join(p1, "alias.txt")))
	for _, c := range []struct{ route, rel string }{
		{"list", "other"}, {"list", "etc"}, {"stat", "pw"}, {"content", "pw"},
		{"content", "other/secret.txt"}, {"content", "etc/passwd"}, {"content", "s.txt"}, {"stat", "s.txt"},
	} {
		r, body := e.get(t, c.route, P1, c.rel, nil)
		if r.StatusCode != 404 || strings.Contains(body, "other-project") || strings.Contains(body, "root:") {
			t.Errorf("%s %s: %d %s", c.route, c.rel, r.StatusCode, body)
		}
	}
	// Symlinks that stay inside still work.
	if _, b := e.get(t, "content", P1, "alias.txt", nil); b != "inside" {
		t.Errorf("inner file link: %q", b)
	}
	if _, b := e.get(t, "content", P1, "inner/real.txt", nil); b != "real" {
		t.Errorf("inner dir link: %q", b)
	}
	// The listing shows a symlink as one without following it.
	_, body := e.get(t, "list", P1, "", nil)
	if !strings.Contains(body, `"name":"etc","kind":"symlink"`) {
		t.Errorf("list: %s", body)
	}
}

func TestProjectFolderSymlinkOutOfRoot(t *testing.T) {
	e := setup(t)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "x.txt"), []byte("outside"), 0o644)
	if err := os.Symlink(outside, filepath.Join(e.root, broker.ProjectFolder(P2))); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.get(t, "content", P2, "x.txt", nil); r.StatusCode != 404 {
		t.Fatal(r.StatusCode)
	}
}

func TestMissingProjectIs404AndNotCreated(t *testing.T) {
	e := setup(t)
	for _, route := range []string{"list", "stat", "content", "download"} {
		if r, _ := e.get(t, route, P2, "", nil); r.StatusCode != 404 && r.StatusCode != 422 {
			t.Errorf("%s %d", route, r.StatusCode)
		}
	}
	if r, _ := e.get(t, "list", P2, "", nil); r.StatusCode != 404 {
		t.Fatal(r.StatusCode)
	}
	ents, _ := os.ReadDir(e.root)
	if len(ents) != 0 {
		t.Fatalf("root was written to: %v", ents)
	}
}

func TestFIFOsAreRefusedNotBlocked(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "x", "x")
	dir := filepath.Join(e.root, broker.ProjectFolder(P1))
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink("pipe", filepath.Join(dir, "pipelink")); err != nil {
		t.Fatal(err)
	}
	e.client = &http.Client{Timeout: 3 * time.Second}
	// If a handler ever blocks in open(2) on a FIFO, release it at cleanup
	// so a regression fails by assertion instead of hanging ts.Close.
	t.Cleanup(func() {
		for i := 0; i < 20; i++ {
			for _, n := range []string{"pipe"} {
				if f, err := os.OpenFile(filepath.Join(dir, n), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					f.Close()
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	cases := []struct {
		route, rel string
		want       int
	}{
		{"list", "pipe", 422}, {"list", "pipelink", 422},
		{"content", "pipe", 422}, {"content", "pipelink", 422},
		{"download", "pipe", 422}, {"download", "pipelink", 422},
		{"stat", "pipe", 200}, {"stat", "pipelink", 200},
		{"list", "x/y", 404},
	}
	for _, c := range cases {
		r, body := e.get(t, c.route, P1, c.rel, nil)
		if r == nil || r.StatusCode != c.want {
			t.Errorf("%s %s: want %d got %v %s", c.route, c.rel, c.want, r, body)
		}
	}
	// Stat of a FIFO reports its kind and no media type.
	_, body := e.get(t, "stat", P1, "pipe", nil)
	if !strings.Contains(body, `"kind":"other"`) || strings.Contains(body, "mediaType") {
		t.Errorf("stat fifo: %s", body)
	}
	if e.srv.InFlight() != 0 {
		// handlers finished, nothing leaked
		deadline := time.Now().Add(2 * time.Second)
		for e.srv.InFlight() != 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if e.srv.InFlight() != 0 {
			t.Errorf("in flight: %d", e.srv.InFlight())
		}
	}
}

func TestStatSniffDoesNotBlockOnSwappedFIFO(t *testing.T) {
	// The TOCTOU: stat sees a regular file, the sniff re-opens by path.
	// Exercised directly: after the swap, Stat of the FIFO path must return.
	e := setup(t)
	dir := filepath.Join(e.root, broker.ProjectFolder(P1))
	os.MkdirAll(dir, 0o755)
	syscall.Mkfifo(filepath.Join(dir, "noext"), 0o644)
	done := make(chan struct{})
	go func() { e.st.Stat(P1, "noext"); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Stat blocked on a FIFO")
	}
}

func TestListBatchesAndTruncatesWithoutReadingAll(t *testing.T) {
	e := setup(t)
	e.st.MaxEntries = 300
	for i := 0; i < 700; i++ {
		e.write(t, P1, fmt.Sprintf("f%04d", i), "")
	}
	_, body := e.get(t, "list", P1, "", nil)
	var lr broker.ListResponse
	json.Unmarshal([]byte(body), &lr)
	if len(lr.Entries) != 300 || !lr.Truncated {
		t.Fatalf("%d truncated=%v", len(lr.Entries), lr.Truncated)
	}
	for i := 1; i < len(lr.Entries); i++ {
		if lr.Entries[i-1].Name >= lr.Entries[i].Name {
			t.Fatal("returned entries not sorted")
		}
	}
	e.st.MaxEntries = 700
	_, body = e.get(t, "list", P1, "", nil)
	json.Unmarshal([]byte(body), &lr)
	if len(lr.Entries) != 700 || lr.Truncated {
		t.Fatalf("exact fit: %d truncated=%v", len(lr.Entries), lr.Truncated)
	}
}

func TestBusyWhenInFlightFull(t *testing.T) {
	e := setupWith(t, func(s *broker.Server) { s.MaxInFlight = 1; s.ProgressTimeout = 30 * time.Second })
	e.writeBig(t, P1, "big.bin", 64<<20)
	// Open a download and do not read it: it holds the only slot.
	req, _ := http.NewRequest("GET", e.ts.URL+"/v1/projects/"+P1+"/content?path=big.bin", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r, _ := e.get(t, "stat", P1, "big.bin", nil)
	if r.StatusCode != 503 || r.Header.Get("Retry-After") == "" {
		t.Fatalf("want 503, got %d", r.StatusCode)
	}
	resp.Body.Close()
	waitInFlight(t, e.srv, 0)
	if r, _ := e.get(t, "stat", P1, "big.bin", nil); r.StatusCode != 200 {
		t.Fatalf("slot not released: %d", r.StatusCode)
	}
}

func TestSlowReaderIsCutOff(t *testing.T) {
	e := setupWith(t, func(s *broker.Server) { s.ProgressTimeout = 300 * time.Millisecond })
	e.writeBig(t, P1, "big.bin", 256<<20)
	req, _ := http.NewRequest("GET", e.ts.URL+"/v1/projects/"+P1+"/content?path=big.bin", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() // never read: the client is a stalled reader
	if e.srv.InFlight() != 1 {
		t.Fatalf("in flight %d", e.srv.InFlight())
	}
	waitInFlight(t, e.srv, 0) // fd released by the write deadline, not by the client
}

func TestProgressingReaderIsNotCut(t *testing.T) {
	e := setupWith(t, func(s *broker.Server) { s.ProgressTimeout = 400 * time.Millisecond })
	e.writeBig(t, P1, "big.bin", 48<<20)
	req, _ := http.NewRequest("GET", e.ts.URL+"/v1/projects/"+P1+"/content?path=big.bin", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 2<<20)
	total, start := 0, time.Now()
	for {
		n, err := resp.Body.Read(buf)
		total += n
		if err != nil {
			break
		}
		time.Sleep(100 * time.Millisecond) // slow but steady: well inside the per-write timeout
	}
	if total != 48<<20 {
		t.Fatalf("cut off after %d bytes in %v", total, time.Since(start))
	}
	if time.Since(start) < 800*time.Millisecond {
		t.Fatalf("finished in %v: the test did not outlast one timeout", time.Since(start))
	}
}

func waitInFlight(t *testing.T, s *broker.Server, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.InFlight() != want {
		if time.Now().After(deadline) {
			t.Fatalf("in flight stuck at %d, want %d", s.InFlight(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestErrnoTableOverEveryRoute(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "a.txt", "x")
	cases := []struct {
		errno syscall.Errno
		want  int
	}{
		{syscall.ENOENT, 404}, {syscall.ENOTDIR, 404}, {syscall.ELOOP, 404},
		{syscall.EACCES, 404}, {syscall.EPERM, 404},
		{syscall.ENXIO, 422},
		{syscall.ENAMETOOLONG, 400}, {syscall.EINVAL, 400},
		{syscall.EIO, 500}, {syscall.ESTALE, 500}, {syscall.EMFILE, 500}, {syscall.ENFILE, 500}, {syscall.ENOSPC, 500},
	}
	routes := map[string][]string{"list": {"project", "list", "readdir"}, "stat": {"project", "stat"}, "content": {"project", "open"}, "download": {"project", "open"}}
	for _, c := range cases {
		for route, ops := range routes {
			for _, op := range ops {
				e.st.Fault = func(o string) error {
					if o == op {
						return &os.PathError{Op: "x", Path: "y", Err: c.errno}
					}
					return nil
				}
				rel := "a.txt"
				if route == "list" {
					rel = ""
				}
				r, body := e.get(t, route, P1, rel, nil)
				want := c.want
				// A directory has no file to refuse: ENXIO on list's open still reads 422.
				if r.StatusCode != want {
					t.Errorf("%v on %s/%s: %d %s, want %d", c.errno, route, op, r.StatusCode, body, want)
				}
				if strings.Contains(body, "x:") || strings.Contains(body, "/") {
					t.Errorf("%v on %s/%s leaks detail: %s", c.errno, route, op, body)
				}
			}
		}
	}
	e.st.Fault = nil
}

func TestSocketAndLongNameAreClientErrors(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "x", "x")
	dir := filepath.Join(e.root, broker.ProjectFolder(P1))
	l, err := net.Listen("unix", filepath.Join(dir, "s.sock"))
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	for _, route := range []string{"content", "download"} {
		if r, body := e.get(t, route, P1, "s.sock", nil); r.StatusCode != 422 {
			t.Errorf("%s socket: %d %s", route, r.StatusCode, body)
		}
	}
	if r, _ := e.get(t, "stat", P1, "s.sock", nil); r.StatusCode != 200 {
		t.Errorf("stat socket: %d", r.StatusCode)
	}
	long := strings.Repeat("n", 300)
	for _, route := range []string{"list", "stat", "content", "download"} {
		if r, body := e.get(t, route, P1, long, nil); r.StatusCode != 400 {
			t.Errorf("%s 300-byte name: %d %s", route, r.StatusCode, body)
		}
	}
}

func TestLargeDirectoryTruncatesPromptly(t *testing.T) {
	e := setup(t)
	e.st.MaxEntries = 3
	dir := filepath.Join(e.root, broker.ProjectFolder(P1))
	os.MkdirAll(dir, 0o755)
	for i := 0; i < 1000; i++ {
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%04d", i)), nil, 0o644)
	}
	type res struct {
		lr  *broker.ListResponse
		err error
	}
	ch := make(chan res, 1)
	go func() { lr, err := e.st.List(P1, ""); ch <- res{lr, err} }()
	select {
	case r := <-ch:
		if r.err != nil || !r.lr.Truncated || len(r.lr.Entries) != 3 {
			t.Fatalf("%+v %v", r.lr, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("List did not return")
	}
}

func TestAuth(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "a.txt", "x")
	for name, h := range map[string]string{
		"missing": "", "wrong": "Bearer nope", "prefix": "Bearer " + tok[:5], "longer": "Bearer " + tok + "x",
		"basic": "Basic " + tok, "bare": tok,
	} {
		for _, route := range []string{"list", "stat", "content", "download"} {
			r, _ := e.get(t, route, P1, "a.txt", map[string]string{"Authorization": h})
			if r.StatusCode != 401 {
				t.Errorf("%s %s: %d", name, route, r.StatusCode)
			}
		}
	}
	// Unknown routes are 401 too, not a route oracle.
	req, _ := http.NewRequest("GET", e.ts.URL+"/v1/other", nil)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Error("unknown route unauthenticated")
	}
	resp, _ := http.Get(e.ts.URL + "/healthz")
	if resp.StatusCode != 200 {
		t.Error("healthz needs no auth")
	}
}

func TestNewServerTokenRules(t *testing.T) {
	e := setup(t)
	for _, bad := range []string{"", "short", strings.Repeat("a", 31), "  " + strings.Repeat("a", 31) + "  "} {
		if _, err := broker.NewServer(e.st, bad, nil); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := broker.NewServer(e.st, strings.Repeat("a", 32), nil); err != nil {
		t.Error(err)
	}
	// Whitespace is trimmed, so a padded token works with the trimmed header.
	srv, err := broker.NewServer(e.st, "\n"+tok+" \n", nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	req, _ := http.NewRequest("GET", ts.URL+"/v1/projects/"+P1+"/list", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode == 401 {
		t.Error("padded token was not trimmed")
	}
}

func TestOpenStoreMissingRoot(t *testing.T) {
	if _, err := broker.OpenStore(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("missing root accepted")
	}
}

func TestOpenFileLeavesOffsetAtStart(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "noext", strings.Repeat("<p>hello</p>", 100))
	f, err := e.st.OpenFile(P1, "noext")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	if len(b) != 1200 {
		t.Fatalf("read %d, offset was left after the sniff", len(b))
	}
}

func TestSymlinkLoopAndThroughFileAre404(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "f.txt", "x")
	dir := filepath.Join(e.root, broker.ProjectFolder(P1))
	os.Symlink("b", filepath.Join(dir, "a"))
	os.Symlink("a", filepath.Join(dir, "b"))
	for _, c := range []struct{ route, rel string }{
		{"stat", "a"}, {"content", "a"}, {"list", "a"}, {"stat", "f.txt/y"}, {"content", "f.txt/y"}, {"list", "f.txt/y"}, {"stat", "gone"},
	} {
		if r, body := e.get(t, c.route, P1, c.rel, nil); r.StatusCode != 404 {
			t.Errorf("%s %s: %d %s", c.route, c.rel, r.StatusCode, body)
		}
	}
}

func TestOnlyFaultsLogAtError(t *testing.T) {
	root := t.TempDir()
	st, _ := broker.OpenStore(root)
	defer st.Close()
	os.MkdirAll(filepath.Join(root, broker.ProjectFolder(P1)), 0o755)
	var buf strings.Builder
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv, _ := broker.NewServer(st, tok, log)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	hit := func(errno syscall.Errno) {
		st.Fault = func(op string) error { return errno }
		req, _ := http.NewRequest("GET", ts.URL+"/v1/projects/"+P1+"/stat?path=a", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, _ := http.DefaultClient.Do(req)
		resp.Body.Close()
	}
	for _, en := range []syscall.Errno{syscall.EACCES, syscall.ENXIO, syscall.ENAMETOOLONG, syscall.ENOENT} {
		hit(en)
	}
	if strings.Contains(buf.String(), "level=ERROR") || !strings.Contains(buf.String(), "level=DEBUG") {
		t.Fatalf("client-class errors must log at debug only:\n%s", buf.String())
	}
	hit(syscall.EIO)
	if !strings.Contains(buf.String(), "level=ERROR") {
		t.Fatal("EIO must log at ERROR")
	}
}
