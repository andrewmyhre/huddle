package broker_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
)

func (e *env) do(t *testing.T, method, route, project string, q url.Values, body io.Reader) (*http.Response, string) {
	t.Helper()
	u := e.ts.URL + "/v1/projects/" + project
	if route != "" {
		u += "/" + route
	}
	if q != nil {
		u += "?" + q.Encode()
	}
	req, _ := http.NewRequest(method, u, body)
	req.Header.Set("Authorization", "Bearer "+tok)
	c := &http.Client{Timeout: 20 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, route, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func q(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func (e *env) put(t *testing.T, rel, body string, kv ...string) (*http.Response, string) {
	return e.do(t, "PUT", "content", P1, q(append([]string{"path", rel}, kv...)...), strings.NewReader(body))
}

func (e *env) mkProject(t *testing.T, id string) string {
	t.Helper()
	d := filepath.Join(e.root, broker.ProjectFolder(id))
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func (e *env) read(t *testing.T, project, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.root, broker.ProjectFolder(project), rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (e *env) exists(project, rel string) bool {
	_, err := os.Lstat(filepath.Join(e.root, broker.ProjectFolder(project), rel))
	return err == nil
}

func TestUploadCreatesAndReturnsStat(t *testing.T) {
	e := setup(t)
	e.mkProject(t, P1)
	resp, body := e.put(t, "a.txt", "hello")
	if resp.StatusCode != 201 {
		t.Fatal(resp.StatusCode, body)
	}
	var en broker.Entry
	json.Unmarshal([]byte(body), &en)
	if en.Size != 5 || en.SHA256 != sum("hello") || en.Name != "a.txt" || en.Kind != broker.KindFile || time.Since(en.ModTime) > time.Minute {
		t.Fatalf("%+v", en)
	}
	if e.read(t, P1, "a.txt") != "hello" {
		t.Fatal("content")
	}
	fi, _ := os.Stat(filepath.Join(e.root, broker.ProjectFolder(P1), "a.txt"))
	if fi.Mode().Perm() != broker.FileMode {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestUploadRefusesOverwriteUnlessAsked(t *testing.T) {
	e := setup(t)
	e.mkProject(t, P1)
	e.put(t, "a.txt", "one")
	if r, b := e.put(t, "a.txt", "two"); r.StatusCode != 409 {
		t.Fatal(r.StatusCode, b)
	}
	if e.read(t, P1, "a.txt") != "one" {
		t.Fatal("overwritten")
	}
	if r, b := e.put(t, "a.txt", "two", "overwrite", "true"); r.StatusCode != 200 {
		t.Fatal(r.StatusCode, b)
	}
	if e.read(t, P1, "a.txt") != "two" {
		t.Fatal("not replaced")
	}
	if r, _ := e.put(t, "a.txt", "x", "overwrite", "yes"); r.StatusCode != 400 {
		t.Fatal(r.StatusCode)
	}
}

func TestUploadHashGuard(t *testing.T) {
	e := setup(t)
	e.mkProject(t, P1)
	e.put(t, "a.txt", "one")
	if r, b := e.put(t, "a.txt", "two", "expectedSha256", sum("zzz")); r.StatusCode != 409 {
		t.Fatal(r.StatusCode, b)
	}
	if e.read(t, P1, "a.txt") != "one" {
		t.Fatal("overwritten on mismatch")
	}
	// A matching hash replaces without overwrite=true.
	if r, b := e.put(t, "a.txt", "two", "expectedSha256", strings.ToUpper(sum("one"))); r.StatusCode != 200 {
		t.Fatal(r.StatusCode, b)
	}
	// Hash given, overwrite=true, mismatch: the hash still guards.
	if r, _ := e.put(t, "a.txt", "three", "overwrite", "true", "expectedSha256", sum("one")); r.StatusCode != 409 {
		t.Fatal(r.StatusCode)
	}
	// Hash for a file that is not there.
	if r, _ := e.put(t, "new.txt", "x", "expectedSha256", sum("x")); r.StatusCode != 409 {
		t.Fatal(r.StatusCode)
	}
	if e.exists(P1, "new.txt") {
		t.Fatal("created")
	}
	if r, _ := e.put(t, "a.txt", "x", "expectedSha256", "nothex"); r.StatusCode != 400 {
		t.Fatal(r.StatusCode)
	}
}

func TestUploadOntoDirectoryIs409(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	os.Mkdir(filepath.Join(d, "dir"), 0o755)
	if r, _ := e.put(t, "dir", "x", "overwrite", "true"); r.StatusCode != 409 {
		t.Fatal(r.StatusCode)
	}
}

func TestUploadParents(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	if r, _ := e.put(t, "x/y/a.txt", "1"); r.StatusCode != 404 {
		t.Fatal(r.StatusCode)
	}
	if r, b := e.put(t, "x/y/a.txt", "1", "parents", "true"); r.StatusCode != 201 {
		t.Fatal(r.StatusCode, b)
	}
	for _, p := range []string{"x", "x/y"} {
		fi, _ := os.Stat(filepath.Join(d, p))
		if fi.Mode().Perm() != broker.DirMode.Perm() {
			t.Fatalf("%s mode %v", p, fi.Mode().Perm())
		}
		// setgid must survive: it keeps the folder's group on the export.
		if fi.Mode()&os.ModeSetgid == 0 {
			t.Fatalf("%s lost setgid: %v", p, fi.Mode())
		}
	}
	os.WriteFile(filepath.Join(d, "f"), nil, 0o644)
	if r, _ := e.put(t, "f/z.txt", "1", "parents", "true"); r.StatusCode != 409 {
		t.Fatal(r.StatusCode)
	}
}

func TestUploadRootAndBadPath(t *testing.T) {
	e := setup(t)
	e.mkProject(t, P1)
	for _, p := range []string{"", "../x", "a//b"} {
		if r, _ := e.put(t, p, "x"); r.StatusCode != 400 {
			t.Errorf("%q: %d", p, r.StatusCode)
		}
	}
	if r, _ := e.do(t, "PUT", "content", "nope", q("path", "a"), strings.NewReader("x")); r.StatusCode != 400 {
		t.Fatal(r.StatusCode)
	}
	if r, _ := e.put(t, "a", "x"); r.StatusCode != 201 {
		t.Fatal(r.StatusCode)
	}
	if r, _ := e.do(t, "PUT", "content", P2, q("path", "a"), strings.NewReader("x")); r.StatusCode != 404 {
		t.Fatal("missing project", r.StatusCode)
	}
	if e.exists(P2, "a") {
		t.Fatal("created project")
	}
}

// slowThenFail yields some bytes then an error, like an aborted client.
type abortReader struct{ n int }

func (a *abortReader) Read(b []byte) (int, error) {
	if a.n == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	a.n--
	return copy(b, "abc"), nil
}

func TestFailedUploadLeavesNoDebrisAndKeepsOldFile(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	e.put(t, "a.txt", "old")
	_, _, err := e.st.Write(P1, "a.txt", &abortReader{2}, broker.WriteOpts{Overwrite: true})
	if err == nil || !strings.Contains(err.Error(), "request body") {
		t.Fatalf("err %v", err)
	}
	if e.read(t, P1, "a.txt") != "old" {
		t.Fatal("old file damaged")
	}
	ents, _ := os.ReadDir(d)
	if len(ents) != 1 {
		t.Fatalf("debris: %v", ents)
	}
}

func TestAtomicWriteReaderNeverSeesPartial(t *testing.T) {
	e := setup(t)
	e.mkProject(t, P1)
	a, b := strings.Repeat("A", 1<<20), strings.Repeat("B", 1<<20)
	e.put(t, "f", a)
	stop := make(chan struct{})
	bad := make(chan string, 1)
	go func() {
		defer close(bad)
		for {
			select {
			case <-stop:
				return
			default:
			}
			got, err := os.ReadFile(filepath.Join(e.root, broker.ProjectFolder(P1), "f"))
			if err == nil && string(got) != a && string(got) != b {
				bad <- "partial read"
				return
			}
		}
	}()
	for i := 0; i < 15; i++ {
		body := a
		if i%2 == 0 {
			body = b
		}
		if r, s := e.put(t, "f", body, "overwrite", "true"); r.StatusCode != 200 {
			t.Fatal(r.StatusCode, s)
		}
	}
	close(stop)
	if m := <-bad; m != "" {
		t.Fatal(m)
	}
}

func TestTempNameLeftBehindIsSweptOnlyWhenStale(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	os.MkdirAll(filepath.Join(d, "sub"), 0o755)
	old := time.Now().Add(-2 * time.Hour)
	mk := func(rel string, mt time.Time) {
		p := filepath.Join(d, rel)
		os.WriteFile(p, []byte("x"), 0o644)
		os.Chtimes(p, mt, mt)
	}
	mk(".huddle-upload-0123456789abcdef.tmp", old)
	mk("sub/.huddle-upload-0123456789abcdef.tmp", old)
	mk(".huddle-upload-ffffffffffffffff.tmp", time.Now())
	mk(".huddle-upload-short.tmp", old)
	mk("keep.tmp", old)
	// A symlink dir to a sibling project holding stale debris is not entered.
	d2 := e.mkProject(t, P2)
	os.WriteFile(filepath.Join(d2, ".huddle-upload-0123456789abcdef.tmp"), nil, 0o644)
	os.Symlink(d2, filepath.Join(d, "link"))
	os.Symlink("sub/.huddle-upload-0123456789abcdef.tmp", filepath.Join(d, ".huddle-upload-aaaaaaaaaaaaaaaa.tmp"))
	os.Chtimes(filepath.Join(d2, ".huddle-upload-0123456789abcdef.tmp"), old, old)
	n, err := e.st.SweepTemp(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// P1 two stale + P2's own debris swept in its own folder.
	if n != 3 {
		t.Fatalf("removed %d", n)
	}
	for _, p := range []string{".huddle-upload-ffffffffffffffff.tmp", ".huddle-upload-short.tmp", "keep.tmp"} {
		if !e.exists(P1, p) {
			t.Errorf("%s removed", p)
		}
	}
	if e.exists(P1, ".huddle-upload-0123456789abcdef.tmp") || e.exists(P1, "sub/.huddle-upload-0123456789abcdef.tmp") {
		t.Fatal("stale survived")
	}
	if !e.exists(P1, ".huddle-upload-aaaaaaaaaaaaaaaa.tmp") {
		t.Fatal("symlink named like a temp file was removed")
	}
}

var _ = bytes.NewReader

// TestModesAreGroupWritable pins the constants the owner's SMB and SSH access
// relies on (IMM-2463): files 0664, folders 0775 with setgid.
func TestModesAreGroupWritable(t *testing.T) {
	if broker.FileMode != 0o664 {
		t.Fatalf("FileMode %v", broker.FileMode)
	}
	if broker.DirMode.Perm() != 0o775 || broker.DirMode&os.ModeSetgid == 0 {
		t.Fatalf("DirMode %v", broker.DirMode)
	}
}
