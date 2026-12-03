package broker_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
)

// zipGet is GET .../zip or .../zip/preflight with the repeated path
// parameter.
func (e *env) zipGet(t *testing.T, route, project string, paths []string, auth bool) (*http.Response, []byte, error) {
	t.Helper()
	q := url.Values{"path": paths}
	req, _ := http.NewRequest("GET", e.ts.URL+"/v1/projects/"+project+"/"+route+"?"+q.Encode(), nil)
	if auth {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, b, err
}

func (e *env) preflight(t *testing.T, paths ...string) broker.ZipPreflight {
	t.Helper()
	resp, b, err := e.zipGet(t, "zip/preflight", P1, paths, true)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("preflight %v: %v %v %s", paths, resp, err, b)
	}
	var pf broker.ZipPreflight
	if err := json.Unmarshal(b, &pf); err != nil {
		t.Fatal(err, string(b))
	}
	return pf
}

func zipNames(t *testing.T, b []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		c, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name] = string(c)
	}
	return out
}

func (e *env) tree(t *testing.T) {
	e.write(t, P1, "a.txt", "aaa")
	e.write(t, P1, "d/b.txt", "bbbbb")
	e.write(t, P1, "d/e/c.txt", "ccccccc")
	if err := os.MkdirAll(filepath.Join(e.root, broker.ProjectFolder(P1), "d", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestZipPreflightCounts(t *testing.T) {
	e := setup(t)
	e.tree(t)
	pf := e.preflight(t, "a.txt", "d")
	if pf.Files != 3 || pf.Dirs != 3 || pf.Bytes != 15 || pf.Skipped != 0 || pf.Exceeded {
		t.Fatalf("%+v", pf)
	}
	if pf.MaxBytes != broker.DefaultMaxZipBytes || pf.MaxEntries != broker.DefaultMaxZipEntries {
		t.Fatalf("caps %+v", pf)
	}
	// The whole project is the empty path; naming a file twice, or inside a
	// directory also named, counts it once.
	if pf := e.preflight(t, ""); pf.Files != 3 || pf.Dirs != 3 || pf.Bytes != 15 {
		t.Fatalf("root %+v", pf)
	}
	if pf := e.preflight(t, "d", "d/b.txt", "d/b.txt", "d"); pf.Files != 2 || pf.Dirs != 3 || pf.Bytes != 12 {
		t.Fatalf("dedup %+v", pf)
	}
}

func TestZipSkipsWhatItCannotSafelyHold(t *testing.T) {
	e := setup(t)
	e.tree(t)
	base := filepath.Join(e.root, broker.ProjectFolder(P1))
	os.Symlink("../a.txt", filepath.Join(base, "d", "link-file"))
	os.Symlink("e", filepath.Join(base, "d", "link-dir"))
	os.Symlink("/etc/passwd", filepath.Join(base, "d", "link-out"))
	if err := syscall.Mkfifo(filepath.Join(base, "d", "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.write(t, P1, "d/.huddle-upload-0123456789abcdef.tmp", "partial")
	e.write(t, P1, "d/back\\slash", "x")
	e.write(t, P1, "d/ctl\x01name", "x")
	e.write(t, P1, "d/bad\xffutf8", "x")
	pf := e.preflight(t, "d")
	if pf.Files != 2 || pf.Dirs != 3 || pf.Bytes != 12 || pf.Skipped != 8 {
		t.Fatalf("%+v", pf)
	}
	resp, b, err := e.zipGet(t, "zip", P1, []string{"d"}, true)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(resp, err, string(b))
	}
	if resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Errorf("X-Accel-Buffering = %q", resp.Header.Get("X-Accel-Buffering"))
	}
	names := zipNames(t, b)
	got := []string{}
	for n := range names {
		got = append(got, n)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != "d/,d/b.txt,d/e/,d/e/c.txt,d/empty/" {
		t.Fatalf("entries %v", got)
	}
}

func TestZipNamedSymlinkAndRefusals(t *testing.T) {
	e := setup(t)
	e.tree(t)
	base := filepath.Join(e.root, broker.ProjectFolder(P1))
	os.Symlink("a.txt", filepath.Join(base, "inside"))
	os.Symlink("../../etc", filepath.Join(base, "outside"))
	os.Symlink("/etc/hostname", filepath.Join(base, "abs"))
	syscall.Mkfifo(filepath.Join(base, "fifo"), 0o644)
	// A named symlink that stays in the project is followed, under its own name.
	resp, b, _ := e.zipGet(t, "zip", P1, []string{"inside"}, true)
	if resp.StatusCode != 200 || zipNames(t, b)["inside"] != "aaa" {
		t.Fatal(resp.StatusCode, string(b))
	}
	for _, c := range []struct {
		paths []string
		want  int
	}{
		{[]string{"outside"}, 404},
		{[]string{"abs"}, 404},
		{[]string{"missing"}, 404},
		{[]string{"a.txt", "missing"}, 404},
		{[]string{"fifo"}, 422},
		{[]string{"../x"}, 400},
		{[]string{"/etc"}, 400},
		{[]string{"a//b"}, 400},
		{[]string{"d/"}, 400},
		{[]string{"a\\b"}, 400},
		{nil, 400},
	} {
		for _, route := range []string{"zip", "zip/preflight"} {
			resp, b, err := e.zipGet(t, route, P1, c.paths, true)
			if err != nil || resp.StatusCode != c.want {
				t.Errorf("%s %v = %v %v, want %d: %s", route, c.paths, resp, err, c.want, b)
			}
		}
	}
	many := make([]string, broker.MaxZipPaths+1)
	for i := range many {
		many[i] = "a.txt"
	}
	if resp, _, _ := e.zipGet(t, "zip", P1, many, true); resp.StatusCode != 400 {
		t.Errorf("101 paths = %d", resp.StatusCode)
	}
	if resp, _, _ := e.zipGet(t, "zip", P1, many[:broker.MaxZipPaths], true); resp.StatusCode != 200 {
		t.Errorf("100 paths = %d", resp.StatusCode)
	}
	// A project with no folder, and a bad project id.
	if resp, _, _ := e.zipGet(t, "zip", P2, []string{""}, true); resp.StatusCode != 404 {
		t.Errorf("no folder = %d", resp.StatusCode)
	}
	if resp, _, _ := e.zipGet(t, "zip", "nope", []string{""}, true); resp.StatusCode != 400 {
		t.Errorf("bad project = %d", resp.StatusCode)
	}
}

func TestZipNeedsTheBearerToken(t *testing.T) {
	e := setup(t)
	e.tree(t)
	for _, route := range []string{"zip", "zip/preflight"} {
		resp, _, _ := e.zipGet(t, route, P1, []string{"a.txt"}, false)
		if resp.StatusCode != 401 {
			t.Errorf("%s without token = %d", route, resp.StatusCode)
		}
	}
}

// The cap is inclusive: a selection of exactly MaxZipBytes is allowed, one
// byte more is refused, by the preflight (exceeded) and by the zip (413
// before the first byte).
func TestZipByteCapAtAndOver(t *testing.T) {
	e := setup(t)
	e.tree(t) // 15 bytes
	e.st.MaxZipBytes = 15
	if pf := e.preflight(t, "", "a.txt"); pf.Exceeded || pf.Bytes != 15 {
		t.Fatalf("at cap: %+v", pf)
	}
	resp, b, _ := e.zipGet(t, "zip", P1, []string{""}, true)
	if resp.StatusCode != 200 || len(zipNames(t, b)) != 6 {
		t.Fatalf("at cap zip: %d", resp.StatusCode)
	}
	e.st.MaxZipBytes = 14
	if pf := e.preflight(t, ""); !pf.Exceeded || pf.MaxBytes != 14 {
		t.Fatalf("over cap: %+v", pf)
	}
	resp, b, _ = e.zipGet(t, "zip", P1, []string{""}, true)
	if resp.StatusCode != 413 || resp.Header.Get("Content-Disposition") != "" || bytes.HasPrefix(b, []byte("PK")) {
		t.Fatalf("over cap zip: %d %q", resp.StatusCode, b)
	}
}

func TestZipEntryCapAtAndOver(t *testing.T) {
	e := setup(t)
	e.tree(t) // 3 files + 3 dirs = 6 entries
	e.st.MaxZipEntries = 6
	if pf := e.preflight(t, ""); pf.Exceeded {
		t.Fatalf("at cap: %+v", pf)
	}
	e.st.MaxZipEntries = 5
	if pf := e.preflight(t, ""); !pf.Exceeded {
		t.Fatalf("over cap: %+v", pf)
	}
	if resp, _, _ := e.zipGet(t, "zip", P1, []string{""}, true); resp.StatusCode != 413 {
		t.Fatalf("over cap zip: %d", resp.StatusCode)
	}
	// A directory with more entries than the budget is not read whole.
	for i := 0; i < 30; i++ {
		e.write(t, P1, "wide/f"+string(rune('a'+i%26))+string(rune('a'+i/26)), "x")
	}
	e.st.MaxZipEntries = 10
	pf := e.preflight(t, "wide")
	if !pf.Exceeded || pf.Files+pf.Dirs > 11 {
		t.Fatalf("wide: %+v", pf)
	}
}

// Overlapping selections count once, so they cannot push a selection over
// the cap on their own.
func TestZipDuplicatesDoNotCountTwice(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "f", "12345")
	e.st.MaxZipBytes = 5
	if pf := e.preflight(t, "f", "f", ""); pf.Exceeded || pf.Bytes != 5 {
		t.Fatalf("%+v", pf)
	}
}

func TestZipDepthLimit(t *testing.T) {
	e := setup(t)
	deep := strings.Repeat("x/", broker.MaxZipDepth+2) + "f"
	e.write(t, P1, deep, "1")
	e.write(t, P1, "top", "1")
	pf := e.preflight(t, "")
	if pf.Skipped < 1 || pf.Files != 1 {
		t.Fatalf("%+v", pf)
	}
}

func TestZipEntryNameSafe(t *testing.T) {
	e := setup(t)
	e.tree(t)
	for _, name := range []string{"x/../a", "/a", "a/../../b", "a\\b", "", "./a", "a/", "a//b", "C:/x", "a/z:b", "a:b", "a/b:", "..", ".", "a/..", "a/./b", "a\x00b", "a\x7fb", "bad\xff"} {
		if broker.ZipEntryName(name) {
			t.Errorf("%q accepted", name)
		}
	}
	long := strings.Repeat("a/", 2047) + "aa" // 4096 bytes
	if !broker.ZipEntryName(long) || broker.ZipEntryName(long+"a") {
		t.Errorf("the name length limit is not 4096 bytes")
	}
	for _, name := range []string{"a", "a/b.txt", "d/e/c.txt", "..hidden", "a b/ü.txt", "1:x", "ab:c", "a/b-c:"} {
		if !broker.ZipEntryName(name) {
			t.Errorf("%q refused", name)
		}
	}
	resp, b, _ := e.zipGet(t, "zip", P1, []string{"", "a.txt", "d/e"}, true)
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	for n := range zipNames(t, b) {
		if !broker.ZipEntryName(strings.TrimSuffix(n, "/")) {
			t.Errorf("entry %q is not a safe name", n)
		}
	}
}

// countWriter fails after limit bytes: a client that read a little and went.
type countWriter struct {
	n, limit int
}

var errGone = errors.New("client gone")

func (c *countWriter) Write(b []byte) (int, error) {
	c.n += len(b)
	if c.n > c.limit {
		return 0, errGone
	}
	return len(b), nil
}

// A zip is written as it is read: a client that goes after 1 MiB of a 16 MiB
// incompressible file has caused about that much to be read and written,
// not the whole file, and nothing is held for the rest.
func TestZipStreamsWithoutBufferingTheFile(t *testing.T) {
	e := setup(t)
	buf := make([]byte, 16<<20)
	rand.Read(buf)
	e.write(t, P1, "big.bin", string(buf))
	plan, err := e.st.PlanZip(context.Background(), P1, []string{"big.bin"})
	if err != nil {
		t.Fatal(err)
	}
	w := &countWriter{limit: 1 << 20}
	err = e.st.WriteZip(context.Background(), w, P1, plan)
	if !errors.Is(err, errGone) {
		t.Fatalf("err %v", err)
	}
	if w.n > 2<<20 {
		t.Fatalf("wrote %d bytes before the writer failed; the zip is being buffered", w.n)
	}
}

// A file that grew after the plan is counted as it is read.
func TestZipRechecksCapWhileStreaming(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "g", "12345")
	e.st.MaxZipBytes = 10
	plan, err := e.st.PlanZip(context.Background(), P1, []string{"g"})
	if err != nil || plan.Exceeded {
		t.Fatal(plan, err)
	}
	e.write(t, P1, "g", strings.Repeat("x", 1000))
	var out bytes.Buffer
	err = e.st.WriteZip(context.Background(), &out, P1, plan)
	if !errors.Is(err, broker.ErrZipTooLarge) || !errors.Is(err, broker.ErrTooLarge) {
		t.Fatalf("err %v", err)
	}
	if out.Len() > 4096 {
		t.Fatalf("wrote %d bytes of a file over the cap", out.Len())
	}
	// A big growing file is refused without being read to its end.
	huge := make([]byte, 4<<20)
	rand.Read(huge)
	e.write(t, P1, "g", string(huge))
	out.Reset()
	if err := e.st.WriteZip(context.Background(), &out, P1, plan); !errors.Is(err, broker.ErrZipTooLarge) || out.Len() > 64<<10 {
		t.Fatalf("err %v after writing %d bytes of a 4 MiB file over a 10 byte cap", err, out.Len())
	}
	// Grown to exactly the cap is still fine.
	e.write(t, P1, "g", strings.Repeat("x", 10))
	out.Reset()
	if err := e.st.WriteZip(context.Background(), &out, P1, plan); err != nil {
		t.Fatal(err)
	}
	// The cap is across files, not per file.
	e.write(t, P1, "g", "123456")
	e.write(t, P1, "h", "123456")
	e.st.MaxZipBytes = 12
	plan2, err := e.st.PlanZip(context.Background(), P1, []string{"g", "h"})
	if err != nil || plan2.Exceeded {
		t.Fatal(plan2, err)
	}
	e.st.MaxZipBytes = 10
	out.Reset()
	if err := e.st.WriteZip(context.Background(), &out, P1, plan2); !errors.Is(err, broker.ErrZipTooLarge) {
		t.Fatalf("two files over the cap together: %v", err)
	}
}

func TestZipStopsWhenItsContextEnds(t *testing.T) {
	e := setup(t)
	e.tree(t)
	plan, _ := e.st.PlanZip(context.Background(), P1, []string{""})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.st.WriteZip(ctx, io.Discard, P1, plan); !errors.Is(err, context.Canceled) {
		t.Fatalf("write: %v", err)
	}
	if _, err := e.st.PlanZip(ctx, P1, []string{""}); !errors.Is(err, context.Canceled) {
		t.Fatalf("plan: %v", err)
	}
}

// A stream that fails after the headers are sent must not look finished:
// the connection is cut, and the in-flight slot is freed.
func TestZipFailureMidStreamCutsTheConnectionAndFreesTheSlot(t *testing.T) {
	e := setup(t)
	e.tree(t)
	big := make([]byte, 200<<10)
	rand.Read(big)
	e.write(t, P1, "a.txt", string(big))
	n := 0
	e.st.Fault = func(op string) error {
		if op == "zipfile" {
			n++
			if n == 2 {
				return syscall.EIO
			}
		}
		return nil
	}
	resp, b, err := e.zipGet(t, "zip", P1, []string{""}, true)
	if err == nil {
		t.Fatalf("read of a failed stream ended cleanly: %v %d bytes", resp.StatusCode, len(b))
	}
	if resp == nil || resp.StatusCode != 200 {
		t.Fatalf("resp %v", resp)
	}
	waitFor(t, func() bool { return e.srv.InFlight() == 0 })
}

func TestZipHoldsASlotWhileStreamingOnly(t *testing.T) {
	e := setupWith(t, func(s *broker.Server) { s.MaxInFlight = 1 })
	e.tree(t)
	buf := make([]byte, 8<<20)
	rand.Read(buf)
	e.write(t, P1, "big.bin", string(buf))
	req, _ := http.NewRequest("GET", e.ts.URL+"/v1/projects/"+P1+"/zip?path=big.bin", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	// The client reads nothing, so the broker is parked on its write: it
	// holds the one slot, and another request is turned away at once.
	waitFor(t, func() bool { return e.srv.InFlight() == 1 })
	r2, _, _ := e.zipGet(t, "zip/preflight", P1, []string{"a.txt"}, true)
	if r2.StatusCode != 503 || r2.Header.Get("Retry-After") == "" {
		t.Fatalf("second request: %d", r2.StatusCode)
	}
	resp.Body.Close()
	e.ts.CloseClientConnections()
	waitFor(t, func() bool { return e.srv.InFlight() == 0 })
}

// A slow but steady reader beats the stall cut-off (ProgressTimeout) for
// ever, so the total time cap is what ends the stream: the connection is cut
// and the slot freed.
func TestZipTotalTimeCapEndsASteadySlowReader(t *testing.T) {
	e := setupWith(t, func(s *broker.Server) {
		s.MaxInFlight = 1
		s.MaxZipDuration = 300 * time.Millisecond
	})
	buf := make([]byte, 32<<20)
	rand.Read(buf)
	e.write(t, P1, "big.bin", string(buf))
	req, _ := http.NewRequest("GET", e.ts.URL+"/v1/projects/"+P1+"/zip?path=big.bin", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	start := time.Now()
	chunk := make([]byte, 256<<10)
	var readErr error
	total := 0
	for readErr == nil && time.Since(start) < 20*time.Second {
		var n int
		n, readErr = resp.Body.Read(chunk)
		total += n
		time.Sleep(40 * time.Millisecond)
	}
	if readErr == nil || readErr == io.EOF {
		t.Fatalf("stream ended cleanly (%v) after %d bytes in %v", readErr, total, time.Since(start))
	}
	if total >= len(buf)/2 {
		t.Fatalf("read %d bytes: the cap did not end the stream", total)
	}
	waitFor(t, func() bool { return e.srv.InFlight() == 0 })
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not reached in 5s")
}

// Skipped entries do not count against the entry cap, so a directory of
// symlinks is not refused for them; the walk's raw-read budget (10 times the
// cap) still stops it from spinning on a huge one.
func TestZipSkippedEntriesAreNotKeptEntriesButTheScanIsBounded(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "t", "x")
	base := filepath.Join(e.root, broker.ProjectFolder(P1))
	mk := func(dir string, n int) {
		os.MkdirAll(filepath.Join(base, dir), 0o755)
		for i := 0; i < n; i++ {
			os.Symlink("../t", filepath.Join(base, dir, fmt.Sprintf("l%03d", i)))
		}
	}
	mk("few", 40)
	mk("many", 60)
	e.st.MaxZipEntries = 5 // scan budget 50
	if pf := e.preflight(t, "few"); pf.Exceeded || pf.Files != 0 || pf.Skipped != 40 {
		t.Fatalf("40 symlinks over a 5-entry cap: %+v", pf)
	}
	if resp, _, _ := e.zipGet(t, "zip", P1, []string{"few"}, true); resp.StatusCode != 200 {
		t.Fatalf("zip of 40 symlinks = %d", resp.StatusCode)
	}
	if pf := e.preflight(t, "many"); !pf.Exceeded {
		t.Fatalf("60 symlinks over a 50-read budget: %+v", pf)
	}
	// The budget is for the whole walk, not per directory: 11 kept
	// directories (under the cap of 12) holding 130 symlinks between them
	// is over the 120 raw reads, though no one directory is.
	e.st.MaxZipEntries = 12
	for i := 0; i < 10; i++ {
		mk(fmt.Sprintf("spread/d%d", i), 13)
	}
	if pf := e.preflight(t, "spread"); !pf.Exceeded || pf.Dirs > 12 {
		t.Fatalf("130 symlinks in 10 directories over a 120-read budget: %+v", pf)
	}
}

// A named path that cannot be an entry name is refused before any byte, file
// or directory, by the preflight too.
func TestZipRefusesAnUnsafeNamedPath(t *testing.T) {
	e := setup(t)
	e.write(t, P1, "bad\nname/f", "x")
	e.write(t, P1, "ok/bad\x01file", "x")
	e.write(t, P1, "fine", "x")
	for _, p := range []string{"bad\nname", "bad\nname/f", "ok/bad\x01file"} {
		for _, route := range []string{"zip", "zip/preflight"} {
			resp, b, err := e.zipGet(t, route, P1, []string{"fine", p}, true)
			if err != nil || resp.StatusCode != 400 || bytes.HasPrefix(b, []byte("PK")) {
				t.Errorf("%s %q = %v %v %q, want 400 and no zip", route, p, resp, err, b)
			}
		}
	}
}

// A walk that outlasts the write deadline set when the request began still
// answers: the deadline is refreshed before the first write.
func TestZipSlowWalkStillAnswers(t *testing.T) {
	e := setupWith(t, func(s *broker.Server) { s.ProgressTimeout = 300 * time.Millisecond })
	e.tree(t)
	e.st.Fault = func(op string) error {
		if op == "zipdir" {
			time.Sleep(200 * time.Millisecond)
		}
		return nil
	}
	// The tree has 3 directories walked: about 600ms, twice the deadline.
	start := time.Now()
	if pf := e.preflight(t, ""); pf.Files != 3 {
		t.Fatalf("%+v", pf)
	}
	resp, b, err := e.zipGet(t, "zip", P1, []string{""}, true)
	if err != nil || resp.StatusCode != 200 || len(zipNames(t, b)) != 6 {
		t.Fatalf("zip after a slow walk: %v %v", resp, err)
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Fatalf("walk was not slow (%v)", time.Since(start))
	}
}

func TestZipConcurrencyCapIsApartFromTheSharedSlots(t *testing.T) {
	e := setupWith(t, func(s *broker.Server) { s.MaxConcurrentZips = 2 })
	e.tree(t)
	buf := make([]byte, 8<<20)
	rand.Read(buf)
	e.write(t, P1, "big.bin", string(buf))
	var held []*http.Response
	for i := 0; i < 2; i++ { // at the cap: both admitted
		req, _ := http.NewRequest("GET", e.ts.URL+"/v1/projects/"+P1+"/zip?path=big.bin", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := e.client.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("zip %d: %v %v", i, resp, err)
		}
		held = append(held, resp)
	}
	waitFor(t, func() bool { return e.srv.InFlight() == 2 })
	resp, _, _ := e.zipGet(t, "zip", P1, []string{"a.txt"}, true)
	if resp.StatusCode != 503 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("zip over the cap = %d", resp.StatusCode)
	}
	if pf := e.preflight(t, "a.txt"); pf.Files != 1 { // preflight is not counted
		t.Fatalf("%+v", pf)
	}
	if resp, _, _ := e.zipGet(t, "list", P1, nil, true); resp.StatusCode == 503 {
		t.Fatal("other routes are held up by the zip cap")
	}
	held[0].Body.Close()
	e.ts.CloseClientConnections()
	for _, h := range held {
		h.Body.Close()
	}
	waitFor(t, func() bool { return e.srv.InFlight() == 0 })
	if resp, _, _ := e.zipGet(t, "zip", P1, []string{"a.txt"}, true); resp.StatusCode != 200 {
		t.Fatalf("zip after the others went = %d", resp.StatusCode)
	}
}

func TestZipWriteStopsOnCancelledContextEvenWithNoFiles(t *testing.T) {
	e := setup(t)
	os.MkdirAll(filepath.Join(e.root, broker.ProjectFolder(P1), "x", "y"), 0o755)
	plan, err := e.st.PlanZip(context.Background(), P1, []string{"x"})
	if err != nil || plan.Files != 0 || plan.Dirs != 2 {
		t.Fatal(plan, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := e.st.WriteZip(ctx, &out, P1, plan); !errors.Is(err, context.Canceled) || out.Len() != 0 {
		t.Fatalf("err %v, %d bytes written", err, out.Len())
	}
}
