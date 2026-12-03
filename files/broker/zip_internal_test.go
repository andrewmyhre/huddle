package broker

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

const zipTestProject = "11111111-1111-4111-8111-111111111111"

// The walk asks for no more raw entries of a directory than its scan budget
// leaves (plus one, to notice the budget crossed), however big the
// directory is, so a preflight over a huge directory is bounded.
func TestZipReadsNoMoreOfADirectoryThanItsBudget(t *testing.T) {
	root := t.TempDir()
	st, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := filepath.Join(root, ProjectFolder(zipTestProject), "d")
	os.MkdirAll(dir, 0o755)
	for i := 0; i < 50; i++ {
		os.WriteFile(filepath.Join(dir, string(rune('a'+i%26))+string(rune('a'+i/26))), []byte("x"), 0o644)
	}
	st.MaxZipEntries = 2
	pr, err := st.project(zipTestProject)
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	var limits []int
	w := &walker{ctx: context.Background(), pr: pr, s: st, seen: map[string]struct{}{}, plan: &ZipPlan{}}
	w.plan.MaxBytes, w.plan.MaxEntries = st.zipCaps()
	w.scanCap = w.plan.MaxEntries * ZipScanFactor
	w.readDir = func(d dirReader, limit int) ([]fs.DirEntry, error) {
		limits = append(limits, limit)
		return readEntries(d, limit)
	}
	if err := w.descend("d", 0, st.fixedModForTest()); err != nil && !errors.Is(err, errStopWalk) {
		t.Fatal(err)
	}
	// The scan budget is 10 times the 2-entry cap, so the read asks for 21.
	if len(limits) != 1 || limits[0] != 2*ZipScanFactor+1 {
		t.Fatalf("read limits %v, want [21]", limits)
	}
	if !w.plan.Exceeded {
		t.Fatalf("%+v", w.plan)
	}
}

// WriteZip re-checks every name it writes, whatever the plan holds.
func TestZipWriterRefusesAnUnsafeNameInAPlan(t *testing.T) {
	root := t.TempDir()
	st, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	os.MkdirAll(filepath.Join(root, ProjectFolder(zipTestProject)), 0o755)
	for _, bad := range []string{"../x", "/etc/passwd", "a\\b"} {
		plan := &ZipPlan{items: []zipItem{{rel: bad}}}
		var out bytes.Buffer
		if err := st.WriteZip(context.Background(), &out, zipTestProject, plan); !errors.Is(err, ErrBadPath) || out.Len() != 0 {
			t.Errorf("%q: err %v, %d bytes written", bad, err, out.Len())
		}
	}
}

// add reports a crossed cap at the first item past it, for each cap alone;
// a cap met exactly is not crossed.
func TestZipAddReportsTheFirstItemPastEachCap(t *testing.T) {
	w := &walker{seen: map[string]struct{}{}, plan: &ZipPlan{}}
	w.plan.MaxBytes, w.plan.MaxEntries = 100, 3
	for i, c := range []struct {
		it   zipItem
		over bool
	}{
		{zipItem{rel: "a", size: 50}, false},
		{zipItem{rel: "b", dir: true}, false},
		{zipItem{rel: "c", size: 50}, false}, // 100 bytes, 3 entries: both met exactly
		{zipItem{rel: "d", dir: true}, true}, // a fourth entry
	} {
		if got := w.add(c.it); got != c.over {
			t.Errorf("item %d: add = %v, want %v", i, got, c.over)
		}
	}
	if !w.plan.Exceeded {
		t.Error("Exceeded not set")
	}
	w = &walker{seen: map[string]struct{}{}, plan: &ZipPlan{}}
	w.plan.MaxBytes, w.plan.MaxEntries = 100, 50
	w.add(zipItem{rel: "a", size: 100})
	if w.plan.Exceeded || !w.add(zipItem{rel: "b", size: 1}) || !w.plan.Exceeded {
		t.Errorf("byte cap: %+v", w.plan)
	}
}
