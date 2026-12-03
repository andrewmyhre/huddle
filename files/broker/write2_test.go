package broker_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
)

// zeros yields n zero bytes.
type zeros struct{ n int64 }

func (z *zeros) Read(b []byte) (int, error) {
	if z.n <= 0 {
		return 0, io.EOF
	}
	m := int64(len(b))
	if m > z.n {
		m = z.n
	}
	clear(b[:m])
	z.n -= m
	return int(m), nil
}

func TestUploadCap(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	// Exactly at the cap, with a Content-Length.
	r, b := e.do(t, "PUT", "content", P1, q("path", "max"), &zeros{broker.MaxFileBytes})
	if r.StatusCode != 201 {
		t.Fatal(r.StatusCode, b)
	}
	if fi, _ := os.Stat(filepath.Join(d, "max")); fi.Size() != broker.MaxFileBytes {
		t.Fatal(fi.Size())
	}
	// One over, unknown length (chunked): the streaming guard must stop it.
	r, b = e.do(t, "PUT", "content", P1, q("path", "big"), &zeros{broker.MaxFileBytes + 1})
	if r.StatusCode != 413 {
		t.Fatal(r.StatusCode, b)
	}
	if e.exists(P1, "big") {
		t.Fatal("partial file kept")
	}
	ents, _ := os.ReadDir(d)
	if len(ents) != 1 {
		t.Fatalf("debris %v", ents)
	}
	// Overwrite that is too large leaves the old file.
	r, _ = e.do(t, "PUT", "content", P1, q("path", "max", "overwrite", "true"), &zeros{broker.MaxFileBytes + 5})
	if r.StatusCode != 413 {
		t.Fatal(r.StatusCode)
	}
	if fi, _ := os.Stat(filepath.Join(d, "max")); fi.Size() != broker.MaxFileBytes {
		t.Fatal("old file damaged")
	}
}

func TestStoreWriteEnforcesCapItself(t *testing.T) {
	e := setup(t)
	e.mkProject(t, P1)
	_, _, err := e.st.Write(P1, "big", &zeros{broker.MaxFileBytes + 1}, broker.WriteOpts{})
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatal(err)
	}
	if e.exists(P1, "big") {
		t.Fatal("kept")
	}
}

func TestOversizeContentLengthRefusedBeforeBody(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	c, err := net.Dial("tcp", strings.TrimPrefix(e.ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "PUT /v1/projects/"+P1+"/content?path=x HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer "+tok+"\r\nContent-Length: 26214401\r\n\r\n")
	// A real client is sending the body already; the refusal must not wait for it.
	go func() { c.Write(make([]byte, 1<<20)) }()
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || !strings.Contains(line, "413") {
		t.Fatalf("%q %v", line, err)
	}
	if ents, _ := os.ReadDir(d); len(ents) != 0 {
		t.Fatalf("temp created: %v", ents)
	}
}

func TestMkdir(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	post := func(rel string, kv ...string) int {
		r, _ := e.do(t, "POST", "mkdir", P1, q(append([]string{"path", rel}, kv...)...), nil)
		return r.StatusCode
	}
	if c := post("a"); c != 200 {
		t.Fatal(c)
	}
	if fi, _ := os.Stat(filepath.Join(d, "a")); fi.Mode().Perm() != broker.DirMode.Perm() || fi.Mode()&os.ModeSetgid == 0 {
		t.Fatal(fi.Mode())
	}
	if c := post("x/y/z"); c != 404 {
		t.Fatal("no parents", c)
	}
	if c := post("x/y/z", "parents", "true"); c != 200 {
		t.Fatal(c)
	}
	for _, p := range []string{"x", "x/y", "x/y/z"} {
		if fi, _ := os.Stat(filepath.Join(d, p)); fi.Mode().Perm() != broker.DirMode.Perm() {
			t.Fatalf("%s %v", p, fi.Mode())
		}
	}
	if c := post("a"); c != 200 {
		t.Fatal("existing dir is idempotent", c)
	}
	os.WriteFile(filepath.Join(d, "f"), nil, 0o644)
	if c := post("f"); c != 409 {
		t.Fatal(c)
	}
	if c := post("f", "parents", "true"); c != 409 {
		t.Fatal(c)
	}
	if c := post("f/g", "parents", "true"); c != 409 {
		t.Fatal(c)
	}
	if c := post(""); c != 400 {
		t.Fatal(c)
	}
	if c := post("../q"); c != 400 {
		t.Fatal(c)
	}
	os.Symlink("a", filepath.Join(d, "lnk"))
	if c := post("lnk"); c != 409 {
		t.Fatal("symlink", c)
	}
	// Through a symlink that leaves the project.
	e.mkProject(t, P2)
	os.Symlink(filepath.Join(e.root, broker.ProjectFolder(P2)), filepath.Join(d, "out"))
	if c := post("out/evil"); c != 404 {
		t.Fatal("escape", c)
	}
	if c := post("out/evil", "parents", "true"); c != 404 {
		t.Fatal("escape parents", c)
	}
	if e.exists(P2, "evil") {
		t.Fatal("wrote outside")
	}
}

func TestUploadThroughEscapingSymlinkIsRefused(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	d2 := e.mkProject(t, P2)
	os.Symlink(d2, filepath.Join(d, "out"))
	os.WriteFile(filepath.Join(d2, "victim"), []byte("keep"), 0o644)
	os.Symlink(filepath.Join(d2, "victim"), filepath.Join(d, "vlink"))
	if r, _ := e.put(t, "out/new", "x", "parents", "true"); r.StatusCode != 404 {
		t.Fatal(r.StatusCode)
	}
	if r, _ := e.put(t, "out/victim", "x", "overwrite", "true"); r.StatusCode != 404 {
		t.Fatal(r.StatusCode)
	}
	if e.exists(P2, "new") || e.read(t, P2, "victim") != "keep" {
		t.Fatal("outside touched")
	}
	// Overwriting a symlink replaces the link, not what it points at.
	if r, b := e.put(t, "vlink", "mine", "overwrite", "true"); r.StatusCode != 200 {
		t.Fatal(r.StatusCode, b)
	}
	if e.read(t, P2, "victim") != "keep" {
		t.Fatal("wrote through the symlink")
	}
	if fi, _ := os.Lstat(filepath.Join(d, "vlink")); fi.Mode()&os.ModeSymlink != 0 || e.read(t, P1, "vlink") != "mine" {
		t.Fatal("link not replaced")
	}
}

func TestMove(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	d2 := e.mkProject(t, P2)
	mv := func(from, to string, kv ...string) int {
		r, _ := e.do(t, "POST", "move", P1, q(append([]string{"from", from, "to", to}, kv...)...), nil)
		return r.StatusCode
	}
	e.write(t, P1, "a.txt", "A")
	e.write(t, P1, "b.txt", "B")
	os.MkdirAll(filepath.Join(d, "dir/sub"), 0o755)
	e.write(t, P1, "dir/sub/f", "F")
	if c := mv("a.txt", "c.txt"); c != 200 || e.read(t, P1, "c.txt") != "A" || e.exists(P1, "a.txt") {
		t.Fatal("rename", c)
	}
	if c := mv("c.txt", "b.txt"); c != 409 || e.read(t, P1, "b.txt") != "B" {
		t.Fatal("replaced without overwrite", c)
	}
	if c := mv("c.txt", "b.txt", "overwrite", "true"); c != 200 || e.read(t, P1, "b.txt") != "A" {
		t.Fatal("overwrite", c)
	}
	if c := mv("b.txt", "dir"); c != 409 {
		t.Fatal("onto dir", c)
	}
	if c := mv("b.txt", "dir", "overwrite", "true"); c != 409 {
		t.Fatal("onto dir overwrite", c)
	}
	e.write(t, P1, "plain", "p")
	if c := mv("dir", "plain", "overwrite", "true"); c != 409 {
		t.Fatal("dir onto file", c)
	}
	if c := mv("dir", "dir/sub/inner"); c != 400 {
		t.Fatal("into itself", c)
	}
	if c := mv("dir", "dir"); c != 400 {
		t.Fatal("onto itself", c)
	}
	if c := mv("dir", "dirx"); c != 200 || e.read(t, P1, "dirx/sub/f") != "F" {
		t.Fatal("dir move", c)
	}
	if c := mv("nope", "z"); c != 404 {
		t.Fatal(c)
	}
	if c := mv("b.txt", "nodir/z"); c != 404 {
		t.Fatal(c)
	}
	if c := mv("", "z"); c != 400 {
		t.Fatal(c)
	}
	if c := mv("b.txt", ""); c != 400 {
		t.Fatal(c)
	}
	if c := mv("b.txt", "../x"); c != 400 {
		t.Fatal(c)
	}
	// Symlink to a directory elsewhere in the tree: the link moves, not the target.
	os.Symlink("dirx", filepath.Join(d, "lnk"))
	if c := mv("lnk", "lnk2"); c != 200 || !e.exists(P1, "dirx/sub/f") {
		t.Fatal("link move", c)
	}
	// Escapes: through a link out of the project, as source and as target.
	os.WriteFile(filepath.Join(d2, "victim"), []byte("keep"), 0o644)
	os.Symlink(d2, filepath.Join(d, "out"))
	if c := mv("out/victim", "stolen"); c != 404 {
		t.Fatal("source escape", c)
	}
	if c := mv("b.txt", "out/planted"); c != 404 {
		t.Fatal("target escape", c)
	}
	if e.exists(P2, "planted") || e.exists(P1, "stolen") || !e.exists(P2, "victim") || !e.exists(P1, "b.txt") {
		t.Fatal("escape effect")
	}
	// Never across projects: the project is the path's root, so a path in
	// another project cannot even be named.
	if c := mv("b.txt", "../"+broker.ProjectFolder(P2)+"/b"); c != 400 {
		t.Fatal(c)
	}
}

func TestMoveDirIntoItselfThroughSymlink(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	os.MkdirAll(filepath.Join(d, "a/b"), 0o755)
	os.Symlink("../a", filepath.Join(d, "a/b/up"))
	// to is lexically outside from, but resolves inside it: the kernel says EINVAL.
	r, _ := e.do(t, "POST", "move", P1, q("from", "a", "to", "a/b/up/x"), nil)
	if r.StatusCode != 400 {
		t.Fatal(r.StatusCode)
	}
	if !e.exists(P1, "a/b") {
		t.Fatal("tree damaged")
	}
}

func TestDelete(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	del := func(rel string, kv ...string) int {
		r, _ := e.do(t, "DELETE", "entry", P1, q(append([]string{"path", rel}, kv...)...), nil)
		return r.StatusCode
	}
	e.write(t, P1, "f", "x")
	if c := del("f"); c != 204 || e.exists(P1, "f") {
		t.Fatal(c)
	}
	if c := del("f"); c != 404 {
		t.Fatal(c)
	}
	os.MkdirAll(filepath.Join(d, "empty"), 0o755)
	os.MkdirAll(filepath.Join(d, "full/in"), 0o755)
	e.write(t, P1, "full/in/g", "x")
	if c := del("empty"); c != 409 || !e.exists(P1, "empty") {
		t.Fatal("dir without recursive", c)
	}
	if c := del("full"); c != 409 || !e.exists(P1, "full/in/g") {
		t.Fatal(c)
	}
	if c := del("full", "recursive", "true"); c != 204 || e.exists(P1, "full") {
		t.Fatal(c)
	}
	if c := del("empty", "recursive", "true"); c != 204 {
		t.Fatal(c)
	}
	if c := del(""); c != 400 {
		t.Fatal("root", c)
	}
	if c := del("../x"); c != 400 {
		t.Fatal(c)
	}
	if c := del("f", "recursive", "maybe"); c != 400 {
		t.Fatal(c)
	}
}

func TestDeleteSymlinkRemovesLinkNotTarget(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	d2 := e.mkProject(t, P2)
	os.WriteFile(filepath.Join(d2, "victim"), []byte("keep"), 0o644)
	os.Symlink(d2, filepath.Join(d, "dirlink"))
	os.Symlink(filepath.Join(d2, "victim"), filepath.Join(d, "filelink"))
	for _, l := range []string{"dirlink", "filelink"} {
		for _, rec := range []string{"", "true"} {
			os.Remove(filepath.Join(d, l))
			if l == "dirlink" {
				os.Symlink(d2, filepath.Join(d, l))
			} else {
				os.Symlink(filepath.Join(d2, "victim"), filepath.Join(d, l))
			}
			r, b := e.do(t, "DELETE", "entry", P1, q("path", l, "recursive", rec), nil)
			if r.StatusCode != 204 {
				t.Fatal(l, rec, r.StatusCode, b)
			}
			if e.exists(P1, l) || e.read(t, P2, "victim") != "keep" {
				t.Fatal(l, "effect")
			}
		}
	}
}

func TestRecursiveDeleteStaysInsideWithSymlinksInTree(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	d2 := e.mkProject(t, P2)
	os.MkdirAll(filepath.Join(d2, "deep"), 0o755)
	os.WriteFile(filepath.Join(d2, "deep/victim"), []byte("keep"), 0o644)
	os.MkdirAll(filepath.Join(d, "tree/a/b"), 0o755)
	e.write(t, P1, "tree/a/b/f", "x")
	os.Symlink(d2, filepath.Join(d, "tree/a/sibling"))
	os.Symlink(filepath.Join(d2, "deep"), filepath.Join(d, "tree/a/b/deeplink"))
	os.Symlink("../../..", filepath.Join(d, "tree/a/b/up"))
	os.Symlink("/etc", filepath.Join(d, "tree/etc"))
	os.Symlink("/proc/self/fd", filepath.Join(d, "tree/loop"))
	e.write(t, P1, "other", "stay")
	r, b := e.do(t, "DELETE", "entry", P1, q("path", "tree", "recursive", "true"), nil)
	if r.StatusCode != 204 {
		t.Fatal(r.StatusCode, b)
	}
	if e.exists(P1, "tree") {
		t.Fatal("tree survived")
	}
	if e.read(t, P2, "deep/victim") != "keep" || e.read(t, P1, "other") != "stay" {
		t.Fatal("outside or sibling entry touched")
	}
}

func TestFIFOInTargetPath(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	fifo := filepath.Join(d, "pipe")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip(err)
	}
	os.Mkdir(filepath.Join(d, "dir"), 0o755)
	cases := []struct {
		name string
		do   func() int
		want int
	}{
		{"upload no overwrite", func() int { r, _ := e.put(t, "pipe", "x"); return r.StatusCode }, 409},
		{"upload overwrite replaces", nil, 0},
		{"upload hash guard", func() int { r, _ := e.put(t, "pipe", "x", "expectedSha256", sum("")); return r.StatusCode }, 422},
		{"upload under fifo", func() int { r, _ := e.put(t, "pipe/x", "x", "parents", "true"); return r.StatusCode }, 409},
		{"mkdir over fifo", func() int { r, _ := e.do(t, "POST", "mkdir", P1, q("path", "pipe"), nil); return r.StatusCode }, 409},
		{"move fifo", func() int {
			r, _ := e.do(t, "POST", "move", P1, q("from", "pipe", "to", "pipe2"), nil)
			return r.StatusCode
		}, 200},
		{"delete fifo", func() int { r, _ := e.do(t, "DELETE", "entry", P1, q("path", "pipe2"), nil); return r.StatusCode }, 204},
	}
	for _, c := range cases {
		if c.do == nil {
			continue
		}
		done := make(chan int, 1)
		go func() { done <- c.do() }()
		select {
		case got := <-done:
			if got != c.want {
				t.Errorf("%s: %d want %d", c.name, got, c.want)
			}
		case <-time.After(8 * time.Second):
			t.Fatalf("%s hung", c.name)
		}
	}
	syscall.Mkfifo(fifo, 0o644)
	r, b := e.put(t, "pipe", "data", "overwrite", "true")
	if r.StatusCode != 200 || e.read(t, P1, "pipe") != "data" {
		t.Fatal(r.StatusCode, b)
	}
}

func TestProjectEnsureAndDelete(t *testing.T) {
	e := setup(t)
	r, b := e.do(t, "PUT", "", P1, nil, nil)
	if r.StatusCode != 201 || !strings.Contains(b, "true") {
		t.Fatal(r.StatusCode, b)
	}
	fi, err := os.Stat(filepath.Join(e.root, broker.ProjectFolder(P1)))
	if err != nil || fi.Mode().Perm() != broker.DirMode.Perm() || fi.Mode()&os.ModeSetgid == 0 {
		t.Fatal(err, fi.Mode())
	}
	e.write(t, P1, "keep", "x")
	r, b = e.do(t, "PUT", "", P1, nil, nil)
	if r.StatusCode != 200 || !strings.Contains(b, "false") || e.read(t, P1, "keep") != "x" {
		t.Fatal(r.StatusCode, b)
	}
	if r, _ := e.do(t, "PUT", "", "bad", nil, nil); r.StatusCode != 400 {
		t.Fatal(r.StatusCode)
	}
	// Name held by a file or a symlink.
	os.WriteFile(filepath.Join(e.root, broker.ProjectFolder(P2)), nil, 0o644)
	if r, _ := e.do(t, "PUT", "", P2, nil, nil); r.StatusCode != 409 {
		t.Fatal(r.StatusCode)
	}
	if r, _ := e.do(t, "DELETE", "", P2, nil, nil); r.StatusCode != 409 {
		t.Fatal(r.StatusCode)
	}
}

func TestProjectDeleteOnlyRemovesThatFolder(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	d2 := e.mkProject(t, P2)
	e.write(t, P1, "sub/f", "x")
	e.write(t, P2, "keep", "k")
	os.Symlink(d2, filepath.Join(d, "sib"))
	os.WriteFile(filepath.Join(e.root, "unrelated"), []byte("u"), 0o644)
	os.Mkdir(filepath.Join(e.root, "project-notauuid-files"), 0o755)
	r, _ := e.do(t, "DELETE", "", P1, nil, nil)
	if r.StatusCode != 204 {
		t.Fatal(r.StatusCode)
	}
	if _, err := os.Stat(d); err == nil {
		t.Fatal("folder survived")
	}
	if e.read(t, P2, "keep") != "k" {
		t.Fatal("sibling touched")
	}
	if _, err := os.Stat(filepath.Join(e.root, "unrelated")); err != nil {
		t.Fatal("root file removed")
	}
	if _, err := os.Stat(filepath.Join(e.root, "project-notauuid-files")); err != nil {
		t.Fatal("other folder removed")
	}
	if r, _ := e.do(t, "DELETE", "", P1, nil, nil); r.StatusCode != 204 {
		t.Fatal("not idempotent", r.StatusCode)
	}
	// A symlink at the folder name is refused, and its target untouched.
	os.Symlink(d2, filepath.Join(e.root, broker.ProjectFolder(P1)))
	if r, _ := e.do(t, "DELETE", "", P1, nil, nil); r.StatusCode != 409 || e.read(t, P2, "keep") != "k" {
		t.Fatal(r.StatusCode)
	}
	if r, _ := e.do(t, "PUT", "", P1, nil, nil); r.StatusCode != 409 {
		t.Fatal(r.StatusCode)
	}
}

func TestWritesNeedAuth(t *testing.T) {
	e := setup(t)
	e.mkProject(t, P1)
	for _, m := range [][2]string{{"PUT", "content"}, {"POST", "mkdir"}, {"POST", "move"}, {"DELETE", "entry"}, {"PUT", ""}, {"DELETE", ""}} {
		u := e.ts.URL + "/v1/projects/" + P1
		if m[1] != "" {
			u += "/" + m[1]
		}
		req, _ := newReq(m[0], u+"?path=a", "x")
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("%v: %d", m, resp.StatusCode)
		}
	}
	if e.exists(P1, "a") {
		t.Fatal("unauthenticated write landed")
	}
}

func newReq(method, u, body string) (*http.Request, error) {
	return http.NewRequest(method, u, strings.NewReader(body))
}

func TestWriteErrnoTable(t *testing.T) {
	e := setup(t)
	e.mkProject(t, P1)
	e.write(t, P1, "a.txt", "x")
	cases := []struct {
		errno syscall.Errno
		want  int
	}{
		{syscall.ENOENT, 404}, {syscall.EACCES, 403}, {syscall.EPERM, 403}, {syscall.ELOOP, 404},
		{syscall.ENOTEMPTY, 409}, {syscall.EEXIST, 409}, {syscall.EISDIR, 409},
		{syscall.ENAMETOOLONG, 400}, {syscall.EINVAL, 400},
		{syscall.EIO, 500}, {syscall.ENOSPC, 500}, {syscall.EROFS, 500}, {syscall.ESTALE, 500},
	}
	calls := map[string]func() *http.Response{
		"write": func() *http.Response { r, _ := e.put(t, "n.txt", "x"); return r },
		"mkdir": func() *http.Response { r, _ := e.do(t, "POST", "mkdir", P1, q("path", "d"), nil); return r },
		"move": func() *http.Response {
			r, _ := e.do(t, "POST", "move", P1, q("from", "a.txt", "to", "b"), nil)
			return r
		},
		"delete":         func() *http.Response { r, _ := e.do(t, "DELETE", "entry", P1, q("path", "a.txt"), nil); return r },
		"ensure":         func() *http.Response { r, _ := e.do(t, "PUT", "", P2, nil, nil); return r },
		"delete-project": func() *http.Response { r, _ := e.do(t, "DELETE", "", P1, nil, nil); return r },
	}
	for _, c := range cases {
		for op, call := range calls {
			e.st.Fault = func(o string) error {
				if o == op {
					return &os.PathError{Op: "x", Path: "y", Err: c.errno}
				}
				return nil
			}
			if r := call(); r.StatusCode != c.want {
				t.Errorf("%v on %s: %d want %d", c.errno, op, r.StatusCode, c.want)
			}
		}
	}
	e.st.Fault = nil
	// A permission error on a write says so; the same error on a read is still 404.
	e.st.Fault = func(o string) error { return &os.PathError{Op: "x", Path: "y", Err: syscall.EACCES} }
	if r, _ := e.get(t, "stat", P1, "a.txt", nil); r.StatusCode != 404 {
		t.Errorf("read EACCES: %d", r.StatusCode)
	}
	e.st.Fault = nil
	if !e.exists(P1, "a.txt") {
		t.Fatal("faulted call had effect")
	}
}

func TestMain(m *testing.M) {
	// A restrictive umask makes every explicit chmod in the broker necessary.
	syscall.Umask(0o077)
	os.Exit(m.Run())
}

func TestConflictIsReportedBeforeTheBodyIsRead(t *testing.T) {
	e := setup(t)
	e.mkProject(t, P1)
	e.put(t, "a.txt", "old")
	_, _, err := e.st.Write(P1, "a.txt", &abortReader{1}, broker.WriteOpts{})
	if err == nil || !strings.Contains(err.Error(), "target exists") {
		t.Fatalf("want conflict before reading, got %v", err)
	}
}

func TestStalledUploadIsCutOff(t *testing.T) {
	e := setupWith(t, func(s *broker.Server) { s.ProgressTimeout = 300 * time.Millisecond })
	d := e.mkProject(t, P1)
	pr, pw := io.Pipe()
	go func() {
		pw.Write([]byte("partial"))
		time.Sleep(1500 * time.Millisecond)
		pw.Write([]byte("rest"))
		pw.Close()
	}()
	req, _ := http.NewRequest("PUT", e.ts.URL+"/v1/projects/"+P1+"/content?path=slow", pr)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Fatalf("stalled upload accepted: %d", resp.StatusCode)
		}
	}
	time.Sleep(100 * time.Millisecond)
	ents, _ := os.ReadDir(d)
	if len(ents) != 0 {
		t.Fatalf("left %v", ents)
	}
}

func TestSteadySlowUploadIsNotCut(t *testing.T) {
	e := setupWith(t, func(s *broker.Server) { s.ProgressTimeout = 500 * time.Millisecond })
	e.mkProject(t, P1)
	pr, pw := io.Pipe()
	go func() {
		for i := 0; i < 5; i++ {
			pw.Write([]byte("chunk"))
			time.Sleep(250 * time.Millisecond)
		}
		pw.Close()
	}()
	req, _ := http.NewRequest("PUT", e.ts.URL+"/v1/projects/"+P1+"/content?path=slow", pr)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil || resp.StatusCode != 201 {
		t.Fatal(err, resp)
	}
	resp.Body.Close()
}

func TestSweepSkipsSymlinkNamedLikeTemp(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	l := filepath.Join(d, ".huddle-upload-aaaaaaaaaaaaaaaa.tmp")
	os.Symlink("nowhere", l)
	if out, err := exec.Command("touch", "-h", "-d", "3 hours ago", l).CombinedOutput(); err != nil {
		t.Skip(string(out))
	}
	os.Mkdir(filepath.Join(d, ".huddle-upload-bbbbbbbbbbbbbbbb.tmp"), 0o755)
	os.Chtimes(filepath.Join(d, ".huddle-upload-bbbbbbbbbbbbbbbb.tmp"), time.Now().Add(-3*time.Hour), time.Now().Add(-3*time.Hour))
	if n, _ := e.st.SweepTemp(t.Context(), time.Hour); n != 0 {
		t.Fatalf("removed %d", n)
	}
	if !e.exists(P1, ".huddle-upload-aaaaaaaaaaaaaaaa.tmp") || !e.exists(P1, ".huddle-upload-bbbbbbbbbbbbbbbb.tmp") {
		t.Fatal("non-regular entries removed")
	}
}

func TestDeleteOfUnwritableDirIs403AndSaysPartial(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	e := setup(t)
	d := e.mkProject(t, P1)
	os.MkdirAll(filepath.Join(d, "t/locked"), 0o755)
	e.write(t, P1, "t/a", "a")
	e.write(t, P1, "t/locked/b", "b")
	os.Chmod(filepath.Join(d, "t/locked"), 0o555)
	defer os.Chmod(filepath.Join(d, "t/locked"), 0o755)
	r, body := e.do(t, "DELETE", "entry", P1, q("path", "t", "recursive", "true"), nil)
	if r.StatusCode != 403 || !strings.Contains(body, "partly deleted") {
		t.Fatal(r.StatusCode, body)
	}
	if !e.exists(P1, "t/locked/b") {
		t.Fatal("locked file vanished")
	}
	// A plain file in an unwritable directory.
	r, body = e.do(t, "DELETE", "entry", P1, q("path", "t/locked/b"), nil)
	if r.StatusCode != 403 || strings.Contains(body, "partly") {
		t.Fatal(r.StatusCode, body)
	}
	r, _ = e.put(t, "t/locked/new", "x")
	if r.StatusCode != 403 {
		t.Fatal("upload into locked dir", r.StatusCode)
	}
	r, _ = e.do(t, "POST", "mkdir", P1, q("path", "t/locked/sub"), nil)
	if r.StatusCode != 403 {
		t.Fatal("mkdir in locked dir", r.StatusCode)
	}
	// Project delete reports it too.
	os.Chmod(filepath.Join(d, "t/locked"), 0o555)
	r, body = e.do(t, "DELETE", "", P1, nil, nil)
	if r.StatusCode != 403 || !strings.Contains(body, "partly deleted") {
		t.Fatal(r.StatusCode, body)
	}
}

func TestTrickleUploadHitsTotalTimeCapAndFreesSlot(t *testing.T) {
	e := setupWith(t, func(s *broker.Server) {
		s.ProgressTimeout = 2 * time.Second
		s.MaxUploadDuration = 700 * time.Millisecond
	})
	d := e.mkProject(t, P1)
	pr, pw := io.Pipe()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				pw.Close()
				return
			case <-time.After(150 * time.Millisecond):
				pw.Write([]byte("x"))
			}
		}
	}()
	done := make(chan *http.Response, 1)
	go func() {
		req, _ := http.NewRequest("PUT", e.ts.URL+"/v1/projects/"+P1+"/content?path=slow", pr)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			done <- nil
			return
		}
		done <- resp
	}()
	deadline := time.Now().Add(3 * time.Second)
	for e.srv.InFlight() != 1 { // the upload has been admitted
		if time.Now().After(deadline) {
			t.Fatal("upload never admitted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for e.srv.InFlight() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("slot still held by a trickling upload")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ents, _ := os.ReadDir(d); len(ents) != 0 {
		t.Fatalf("debris %v", ents)
	}
	if resp := <-done; resp != nil && resp.StatusCode != 408 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestHashGuardRefusesOversizeCurrentFile(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	e.write(t, P1, "big", "")
	os.Truncate(filepath.Join(d, "big"), broker.MaxFileBytes+1)
	h := sha256.New()
	io.Copy(h, &zeros{broker.MaxFileBytes + 1})
	want := hex.EncodeToString(h.Sum(nil))
	r, body := e.put(t, "big", "small", "expectedSha256", want)
	if r.StatusCode != 409 || !strings.Contains(body, "cap") {
		t.Fatal(r.StatusCode, body)
	}
	if fi, _ := os.Stat(filepath.Join(d, "big")); fi.Size() != broker.MaxFileBytes+1 {
		t.Fatal("replaced")
	}
	// A far larger sparse file must be refused without reading it all.
	os.Truncate(filepath.Join(d, "big"), 1<<38)
	if r, _ := e.put(t, "big", "small", "expectedSha256", sum("nope")); r.StatusCode != 409 {
		t.Fatal(r.StatusCode)
	}
	// At the cap exactly, the guard still works.
	os.Truncate(filepath.Join(d, "big"), broker.MaxFileBytes)
	h = sha256.New()
	io.Copy(h, &zeros{broker.MaxFileBytes})
	if r, b := e.put(t, "big", "small", "expectedSha256", hex.EncodeToString(h.Sum(nil))); r.StatusCode != 200 {
		t.Fatal(r.StatusCode, b)
	}
}

func TestMkdirUnderFileIs409(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	os.WriteFile(filepath.Join(d, "f"), nil, 0o644)
	for _, kv := range [][]string{nil, {"parents", "true"}} {
		r, _ := e.do(t, "POST", "mkdir", P1, q(append([]string{"path", "f/sub"}, kv...)...), nil)
		if r.StatusCode != 409 {
			t.Fatal(kv, r.StatusCode)
		}
	}
}

func TestSweepSkipsNodeModulesAndGit(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	old := time.Now().Add(-3 * time.Hour)
	for _, dir := range []string{"node_modules", "a/.git", "a/b"} {
		os.MkdirAll(filepath.Join(d, dir), 0o755)
		f := filepath.Join(d, dir, ".huddle-upload-0123456789abcdef.tmp")
		os.WriteFile(f, nil, 0o644)
		os.Chtimes(f, old, old)
	}
	n, err := e.st.SweepTemp(t.Context(), time.Hour)
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if !e.exists(P1, "node_modules/.huddle-upload-0123456789abcdef.tmp") || !e.exists(P1, "a/.git/.huddle-upload-0123456789abcdef.tmp") || e.exists(P1, "a/b/.huddle-upload-0123456789abcdef.tmp") {
		t.Fatal("wrong files swept")
	}
}

func TestSweepReadsBoundedEntriesPerDir(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	old := time.Now().Add(-3 * time.Hour)
	for i := 0; i < 20; i++ {
		f := filepath.Join(d, fmt.Sprintf(".huddle-upload-%016x.tmp", i))
		os.WriteFile(f, nil, 0o644)
		os.Chtimes(f, old, old)
	}
	e.st.SweepMaxEntries = 5
	if n, err := e.st.SweepTemp(t.Context(), time.Hour); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	e.st.SweepMaxEntries = 0 // default
	if n, _ := e.st.SweepTemp(t.Context(), time.Hour); n != 15 {
		t.Fatalf("rest %d", n)
	}
}

func TestSweepStopsAtBudget(t *testing.T) {
	e := setup(t)
	d := e.mkProject(t, P1)
	f := filepath.Join(d, ".huddle-upload-0123456789abcdef.tmp")
	os.WriteFile(f, nil, 0o644)
	old := time.Now().Add(-3 * time.Hour)
	os.Chtimes(f, old, old)
	e.st.SweepBudget = time.Nanosecond
	n, err := e.st.SweepTemp(t.Context(), time.Hour)
	if !errors.Is(err, broker.ErrSweepBudget) || n != 0 || !e.exists(P1, ".huddle-upload-0123456789abcdef.tmp") {
		t.Fatal(n, err)
	}
	e.st.SweepBudget = time.Minute
	if n, err := e.st.SweepTemp(t.Context(), time.Hour); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestServerDefaults(t *testing.T) {
	e := setup(t)
	if e.srv.MaxUploadDuration != 430*time.Second || broker.DefaultMaxUploadDuration != 430*time.Second {
		t.Fatal(e.srv.MaxUploadDuration)
	}
}
