package broker

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestEscapeTextPinned pins escapeText against a real os.Root escape. If a
// Go upgrade rewords the error, this fails here instead of escapes turning
// into 500s in production.
func TestEscapeTextPinned(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "in"), 0o755)
	os.Symlink("../..", filepath.Join(dir, "in", "out"))
	r, err := os.OpenRoot(filepath.Join(dir, "in"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = r.Open("out")
	if err == nil || !strings.Contains(err.Error(), escapeText) {
		t.Fatalf("os.Root escape error is now %v; update escapeText", err)
	}
	if mapErr(err) == nil || !isKind(mapErr(err), ErrNotFound) {
		t.Fatalf("escape not mapped to not found: %v", mapErr(err))
	}
}

func isKind(err, kind error) bool { c, ok := err.(*causeErr); return ok && c.kind == kind }

// fakeDir serves n entries and records every batch size asked for.
type fakeDir struct {
	n, served int
	asked     []int
}

type fakeEntry struct{ name string }

func (f fakeEntry) Name() string               { return f.name }
func (f fakeEntry) IsDir() bool                { return false }
func (f fakeEntry) Type() fs.FileMode          { return 0 }
func (f fakeEntry) Info() (fs.FileInfo, error) { return nil, fs.ErrNotExist }

func (d *fakeDir) ReadDir(n int) ([]fs.DirEntry, error) {
	d.asked = append(d.asked, n)
	if n <= 0 {
		n = d.n - d.served
	}
	var out []fs.DirEntry
	for len(out) < n && d.served < d.n {
		out = append(out, fakeEntry{"e"})
		d.served++
	}
	if len(out) == 0 {
		return nil, io.EOF
	}
	return out, nil
}

func TestReadEntriesAsksForNoMoreThanItNeeds(t *testing.T) {
	d := &fakeDir{n: 100000}
	got, err := readEntries(d, 4)
	if err != nil || len(got) != 4 || d.served != 4 {
		t.Fatalf("got %d served %d err %v", len(got), d.served, err)
	}
	d = &fakeDir{n: 100000}
	got, _ = readEntries(d, 1000)
	if len(got) != 1000 || d.served != 1000 {
		t.Fatalf("got %d served %d", len(got), d.served)
	}
	for _, n := range d.asked {
		if n < 1 || n > listBatch {
			t.Fatalf("batch size %d outside 1..%d", n, listBatch)
		}
	}
	d = &fakeDir{n: 3}
	if got, _ = readEntries(d, 100); len(got) != 3 {
		t.Fatalf("short dir: %d", len(got))
	}
}

func TestMapErrTable(t *testing.T) {
	// The mapping itself, independent of HTTP.
	if mapErr(nil) != nil {
		t.Fatal("nil")
	}
	if err := io.ErrUnexpectedEOF; mapErr(err) != err {
		t.Fatal("unexpected errors must pass through unchanged")
	}
}

type emptyForever struct{}

func (emptyForever) ReadDir(int) ([]fs.DirEntry, error) { return nil, nil }

func TestReadEntriesStopsOnEmptyBatch(t *testing.T) {
	done := make(chan int, 1)
	go func() { got, _ := readEntries(emptyForever{}, 10); done <- len(got) }()
	select {
	case n := <-done:
		if n != 0 {
			t.Fatal(n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("readEntries looped on an empty batch")
	}
}
