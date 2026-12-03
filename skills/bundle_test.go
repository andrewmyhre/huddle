package skills

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

const goodMD = "---\nname: pdf-tools\ndescription: Work with PDFs.\nlicense: MIT\n---\n# Body\n"

type ent struct {
	name string
	data string
	mode uint32 // unix mode bits when set
	raw  bool   // stored, not deflated
}

func mkzip(t *testing.T, es ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range es {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.raw {
			h.Method = zip.Store
		}
		if e.mode != 0 {
			h.SetMode(fsMode(e.mode))
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func wantInvalid(t *testing.T, up []byte, contains string) {
	t.Helper()
	_, err := Parse(up)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Fatalf("err = %q, want it to contain %q", err, contains)
	}
}

func TestParseGood(t *testing.T) {
	b, err := Parse(mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "scripts/run.sh", data: "echo hi"}))
	if err != nil {
		t.Fatal(err)
	}
	if b.Name != "pdf-tools" || b.Description != "Work with PDFs." || b.FileCount != 2 || b.Size != int64(len(goodMD)+len("echo hi")) {
		t.Fatalf("bundle = %+v", b)
	}
	if len(b.Zip) == 0 {
		t.Fatal("no zip")
	}
	if want := contentHash(map[string][]byte{"SKILL.md": []byte(goodMD), "scripts/run.sh": []byte("echo hi")}); b.SHA256 != want {
		t.Fatal("the digest is not the canonical content hash")
	}
}

func TestParseStripsWrappingFolderAndJunkAndIsDeterministic(t *testing.T) {
	flat, err := Parse(mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "a/b.txt", data: "x"}))
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := Parse(mkzip(t,
		ent{name: "pdf-tools/", data: ""},
		ent{name: "pdf-tools/b/", data: ""},
		ent{name: "pdf-tools/a/b.txt", data: "x"},
		ent{name: "pdf-tools/SKILL.md", data: goodMD},
		ent{name: "pdf-tools/.DS_Store", data: "junk"},
		ent{name: "__MACOSX/pdf-tools/._SKILL.md", data: "junk"}))
	if err == nil {
		// __MACOSX is a second top-level entry that Parse drops as junk, so
		// the wrapper is still the only top directory.
		if !bytes.Equal(flat.Zip, wrapped.Zip) || flat.SHA256 != wrapped.SHA256 || wrapped.FileCount != 2 {
			t.Fatalf("wrapped differs from flat: %d files", wrapped.FileCount)
		}
		return
	}
	t.Fatal(err)
}

func TestParseRefusals(t *testing.T) {
	big := strings.Repeat("a", MaxFileBytes+1)
	cases := []struct {
		name string
		up   []byte
		want string
	}{
		{"empty", nil, "empty"},
		{"not a zip", []byte("hello"), "not a zip"},
		{"no SKILL.md", mkzip(t, ent{name: "README.md", data: "x"}), "SKILL.md is missing"},
		{"SKILL.md only in a subfolder of two", mkzip(t, ent{name: "a/SKILL.md", data: goodMD}, ent{name: "b/x", data: "x"}), "SKILL.md is missing"},
		{"traversal", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "../evil", data: "x"}), "segment"},
		{"nested traversal", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "a/../../evil", data: "x"}), "segment"},
		{"absolute", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "/etc/passwd", data: "x"}), "absolute"},
		{"backslash", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: `a\b`, data: "x"}), "backslash"},
		{"symlink", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "link", data: "/etc/passwd", mode: 0o120777}), "not a regular file"},
		{"duplicate", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "a", data: "1"}, ent{name: "a", data: "2"}), "twice"},
		{"file too big", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "big", data: big}), "larger than"},
		{"SKILL.md too big", mkzip(t, ent{name: "SKILL.md", data: goodMD + strings.Repeat("a", MaxSkillMDBytes)}), "larger than"},
		{"file and directory", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "a", data: "1"}, ent{name: "a/b", data: "2"}), "both a file and a directory"},
		{"file and deeper directory", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "a/b", data: "1"}, ent{name: "a/b/c/d", data: "2"}), "both a file and a directory"},
		{"case duplicate", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "A.txt", data: "1"}, ent{name: "a.txt", data: "2"}), "differ only in case"},
		{"case duplicate of SKILL.md", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "skill.md", data: "2"}), "differ only in case"},
		{"path too long", mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: strings.Repeat("a", MaxPathBytes+1), data: "x"}), "longer than"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { wantInvalid(t, c.up, c.want) })
	}
}

func TestParseCaps(t *testing.T) {
	// File count: SKILL.md plus MaxFiles files is one over.
	es := []ent{{name: "SKILL.md", data: goodMD}}
	for i := 1; i < MaxFiles; i++ {
		es = append(es, ent{name: "f" + itoa(i), data: "x"})
	}
	if b, err := Parse(mkzip(t, es...)); err != nil || b.FileCount != MaxFiles {
		t.Fatalf("exactly MaxFiles: %v", err)
	}
	wantInvalid(t, mkzip(t, append(es, ent{name: "one-more", data: "x"})...), "more than")

	// Total size: four files of MaxFileBytes plus SKILL.md go over MaxBundleBytes.
	chunk := strings.Repeat("z", MaxFileBytes)
	over := []ent{{name: "SKILL.md", data: goodMD}}
	for i := 0; i < MaxBundleBytes/MaxFileBytes; i++ {
		over = append(over, ent{name: "c" + itoa(i), data: chunk})
	}
	wantInvalid(t, mkzip(t, over...), "total more than")
	if _, err := Parse(mkzip(t, over[:len(over)-1]...)); err != nil {
		t.Fatalf("just under the total: %v", err)
	}
}

func TestParseUploadCap(t *testing.T) {
	wantInvalid(t, make([]byte, MaxUploadBytes+1), "larger than")
}

func TestParseFrontmatter(t *testing.T) {
	long := strings.Repeat("d", MaxDescriptionLen)
	cases := []struct {
		name, md, want string // want "" means valid
	}{
		{"valid", goodMD, ""},
		{"CRLF", strings.ReplaceAll(goodMD, "\n", "\r\n"), ""},
		{"BOM", "\xef\xbb\xbf" + goodMD, ""},
		{"no body after the block", "---\nname: a\ndescription: d\n---", ""},
		{"description at the cap", "---\nname: a\ndescription: " + long + "\n---\n", ""},
		{"name at the cap", "---\nname: " + strings.Repeat("a", MaxNameLen) + "\ndescription: d\n---\n", ""},
		{"no frontmatter", "# hi\n", "must start with"},
		{"unclosed", "---\nname: a\ndescription: d\n", "no closing"},
		{"bad yaml", "---\nname: [\n---\n", "not valid YAML"},
		{"no name", "---\ndescription: d\n---\n", "needs a name"},
		{"numeric name", "---\nname: 12\ndescription: d\n---\n", "needs a name"},
		{"no description", "---\nname: a\n---\n", "needs a description"},
		{"blank description", "---\nname: a\ndescription: '  '\n---\n", "description is required"},
		{"description over the cap", "---\nname: a\ndescription: " + long + "d\n---\n", "at most"},
		{"name over the cap", "---\nname: " + strings.Repeat("a", MaxNameLen+1) + "\ndescription: d\n---\n", "1 to 64"},
		{"uppercase", "---\nname: Pdf\ndescription: d\n---\n", "lowercase"},
		{"underscore", "---\nname: a_b\ndescription: d\n---\n", "lowercase"},
		{"leading hyphen", "---\nname: -a\ndescription: d\n---\n", "lowercase"},
		{"trailing hyphen", "---\nname: a-\ndescription: d\n---\n", "lowercase"},
		{"double hyphen", "---\nname: a--b\ndescription: d\n---\n", "lowercase"},
		{"not utf-8", "---\nname: a\ndescription: \xff\n---\n", "UTF-8"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := ParseFrontmatter([]byte(c.md))
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want ErrInvalid containing %q", err, c.want)
			}
		})
	}
}

func TestFrontmatterDescriptionIsTrimmed(t *testing.T) {
	_, d, err := ParseFrontmatter([]byte("---\nname: a\ndescription: \"  padded  \"\n---\n"))
	if err != nil || d != "padded" {
		t.Fatalf("description = %q, %v", d, err)
	}
}

// An archive can claim a small size in its header and then inflate far past
// it. archive/zip itself refuses a read past the declared size (so the
// LimitReader in Parse is a second line, not the only one); this pins that the
// whole path refuses the bomb as an invalid bundle and not as a 500.
func TestParseCapsWhatIsReadNotWhatIsDeclared(t *testing.T) {
	var raw bytes.Buffer
	fw, _ := flate.NewWriter(&raw, flate.BestCompression)
	fw.Write(bytes.Repeat([]byte("a"), MaxFileBytes+10))
	fw.Close()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("SKILL.md")
	w.Write([]byte(goodMD))
	rw, err := zw.CreateRaw(&zip.FileHeader{Name: "bomb", Method: zip.Deflate, CompressedSize64: uint64(raw.Len()), UncompressedSize64: 10})
	if err != nil {
		t.Fatal(err)
	}
	rw.Write(raw.Bytes())
	zw.Close()
	wantInvalid(t, buf.Bytes(), `"bomb"`)
}

func TestParseAcceptsSharedPrefixesThatAreNotConflicts(t *testing.T) {
	// "a" and "ab/c" share a prefix as strings, and "a.txt" and "a/b.txt" a
	// stem, but neither pair is a file inside a file.
	_, err := Parse(mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "a", data: "1"}, ent{name: "ab/c", data: "2"}, ent{name: "a.txt", data: "3"}, ent{name: "d/a.txt", data: "4"}))
	if err != nil {
		t.Fatal(err)
	}
}

func TestHashIsOfContentNotOfTheZip(t *testing.T) {
	a, err := Parse(mkzip(t, ent{name: "SKILL.md", data: goodMD}, ent{name: "x/one", data: "1"}, ent{name: "two", data: strings.Repeat("2", 1000)}))
	if err != nil {
		t.Fatal(err)
	}
	// Other order, stored instead of deflated, wrapped in a folder.
	b, err := Parse(mkzip(t, ent{name: "f/two", data: strings.Repeat("2", 1000), raw: true}, ent{name: "f/x/one", data: "1", raw: true}, ent{name: "f/SKILL.md", data: goodMD, raw: true}))
	if err != nil {
		t.Fatal(err)
	}
	if a.SHA256 != b.SHA256 {
		t.Error("same files, different order and compression, different hash")
	}
	for name, es := range map[string][]ent{
		"changed content": {{name: "SKILL.md", data: goodMD}, {name: "x/one", data: "9"}, {name: "two", data: strings.Repeat("2", 1000)}},
		"renamed path":    {{name: "SKILL.md", data: goodMD}, {name: "x/uno", data: "1"}, {name: "two", data: strings.Repeat("2", 1000)}},
		// "x/one"+"1" then "two" must not equal "x/on"+"e1..." re-split.
		"moved boundary": {{name: "SKILL.md", data: goodMD}, {name: "x/on", data: "e1"}, {name: "two", data: strings.Repeat("2", 1000)}},
	} {
		c, err := Parse(mkzip(t, es...))
		if err != nil {
			t.Fatal(err)
		}
		if c.SHA256 == a.SHA256 {
			t.Errorf("%s: same hash", name)
		}
	}
}

// The digest format is stored in the database, so it is pinned: if this
// changes, every stored sha256 stops matching a re-computation. The value was
// computed once from the format in contentHash and is independent of the zip
// writer.
func TestContentHashGolden(t *testing.T) {
	got := contentHash(map[string][]byte{"SKILL.md": []byte("hi"), "a/b": []byte("xyz")})
	const want = "f0dedd0aaaa0a13eb34eaf2dab6f3eeed85c2191699861a5dff195075182d4bd"
	if h := hex.EncodeToString(got[:]); h != want {
		t.Fatalf("contentHash = %s, want %s", h, want)
	}
}
