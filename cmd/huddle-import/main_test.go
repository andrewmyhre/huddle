package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAPI is an in-memory stand-in for the huddle-go routes this tool uses.
type fakeAPI struct {
	bound        string // the slug a token is bound to (default media)
	extraProject string // a second project in the list, which a token never sees
	mu           sync.Mutex
	projects     map[string]string // slug -> name
	files        map[string][]byte
	dirs         map[string]bool
	reqs         []string
	hdr          []http.Header
	creates      int
	instr        string // the project's instructions
	instrDeny    bool   // answer 403 on the instructions routes
	instrMax     int    // refuse a PUT over this many bytes with 422 (0: no limit)
	busy         int    // 503s to answer on file POSTs first
	srv          *httptest.Server
}

func newFake(t *testing.T) *fakeAPI {
	f := &fakeAPI{projects: map[string]string{}, files: map[string][]byte{}, dirs: map[string]bool{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, r.Method+" "+r.URL.Path)
	f.hdr = append(f.hdr, r.Header.Clone())
	js := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/instructions"):
		if f.instrDeny {
			js(403, map[string]string{"title": "Forbidden"})
			return
		}
		if r.Method == "PUT" {
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			if f.instrMax > 0 && len(b["body"]) > f.instrMax {
				js(422, map[string]string{"title": "too long"})
				return
			}
			f.instr = b["body"]
		}
		js(200, map[string]string{"body": f.instr})
	case r.Method == "POST" && strings.HasPrefix(p, "/api/v1/orgs/acme/projects"):
		var b map[string]string
		json.NewDecoder(r.Body).Decode(&b)
		if _, ok := f.projects[b["slug"]]; ok {
			js(409, map[string]string{"title": "Conflict"})
			return
		}
		f.creates++
		f.projects[b["slug"]] = b["name"]
		js(201, ProjectInfo{ID: "id-" + b["slug"], Slug: b["slug"], Name: b["name"]})
	case strings.HasSuffix(p, "/files/mkdir"):
		d := r.URL.Query().Get("path")
		// Like the server: an existing directory is success; a file at the
		// path or at a parent is a 409.
		if f.fileBlocks(d, true) {
			js(409, map[string]string{"title": "a file is in the way"})
			return
		}
		for _, sub := range parentsOf(d) {
			f.dirs[sub] = true
		}
		f.dirs[d] = true
		js(200, map[string]string{"name": d})
	case r.Method == "GET" && strings.HasSuffix(p, "/files"):
		dir := r.URL.Query().Get("path")
		if _, isFile := f.files[dir]; isFile {
			js(422, map[string]string{"title": "not a directory"})
			return
		}
		type ent struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		}
		var es []ent
		pre := ""
		if dir != "" {
			pre = dir + "/"
		}
		for k := range f.files {
			if strings.HasPrefix(k, pre) && !strings.Contains(k[len(pre):], "/") {
				es = append(es, ent{k[len(pre):], "file"})
			}
		}
		for k := range f.dirs {
			if strings.HasPrefix(k, pre) && k != dir && !strings.Contains(k[len(pre):], "/") {
				es = append(es, ent{k[len(pre):], "dir"})
			}
		}
		js(200, map[string]any{"path": dir, "entries": es, "truncated": false})
	case strings.HasSuffix(p, "/files/content"):
		rel := r.URL.Query().Get("path")
		if r.Method == "POST" && f.busy > 0 {
			f.busy--
			w.Header().Set("Retry-After", "0")
			js(503, map[string]string{"title": "busy"})
			return
		}
		if r.URL.Query().Get("parents") != "true" && r.Method == "POST" {
			js(404, map[string]string{"title": "missing parent"})
			return
		}
		b, _ := io.ReadAll(r.Body)
		_, exists := f.files[rel]
		if f.dirs[rel] || f.fileBlocks(rel, false) {
			js(409, map[string]string{"title": "conflict"})
			return
		}
		switch {
		case r.Method == "POST" && exists:
			js(409, map[string]string{"title": "exists"})
		case r.Method == "POST":
			for _, sub := range parentsOf(rel) {
				f.dirs[sub] = true
			}
			f.files[rel] = b
			js(201, map[string]string{"name": rel})
		case r.Method == "PUT" && r.URL.Query().Get("overwrite") == "true":
			f.files[rel] = b
			js(200, map[string]string{"name": rel})
		default:
			js(422, map[string]string{"title": "bad"})
		}
	case p == "/api/v1/projects" && r.Method == "GET":
		// A project token's list holds its own project only.
		bound := f.bound
		if bound == "" {
			bound = "media"
		}
		list := []ProjectInfo{{ID: "id-" + bound, Slug: bound, Name: bound}}
		if f.extraProject != "" {
			list = append(list, ProjectInfo{ID: "id-" + f.extraProject, Slug: f.extraProject})
		}
		js(200, map[string]any{"projects": list})
	case strings.HasPrefix(p, "/api/v1/projects/"):
		slug := strings.TrimPrefix(p, "/api/v1/projects/")
		name, ok := f.projects[slug]
		switch {
		case !ok:
			js(404, map[string]string{"title": "not found"})
		case r.Method == "PATCH":
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			f.projects[slug] = b["name"]
			js(200, ProjectInfo{Slug: slug, Name: b["name"]})
		default:
			js(200, ProjectInfo{ID: "id-" + slug, Slug: slug, Name: name})
		}
	default:
		js(404, nil)
	}
}

func parentsOf(p string) []string {
	var out []string
	for i := 0; i < len(p); i++ {
		if p[i] == '/' {
			out = append(out, p[:i])
		}
	}
	return out
}

// fileBlocks is true when a regular file sits at a parent of p (or at p
// itself when self is set).
func (f *fakeAPI) fileBlocks(p string, self bool) bool {
	ps := parentsOf(p)
	if self {
		ps = append(ps, p)
	}
	for _, x := range ps {
		if _, ok := f.files[x]; ok {
			return true
		}
	}
	return false
}

func (f *fakeAPI) api(cookie bool) *API {
	a := &API{Base: f.srv.URL, Org: "acme", HTTP: f.srv.Client(), Sleep: func(time.Duration) {}}
	if cookie {
		a.Cookie = "session=SECRETCOOKIE"
	} else {
		a.Token = "SECRETTOKEN"
	}
	return a
}

func tree(t *testing.T, files map[string]string) string {
	root := filepath.Join(t.TempDir(), "media")
	for rel, c := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

var sample = map[string]string{
	"CLAUDE.md":               "# media\n",
	"tools/build.py":          "print(1)\n",
	"tools/__pycache__/x.pyc": "x",
	"collection/a/b.txt":      "bee",
	".git/HEAD":               "ref",
	"node_modules/p/i.js":     "js",
	"tmp/scratch.txt":         "t",
	"config.env":              "KEY=1",
	"prod.env":                "KEY=2",
	".env.local":              "KEY=3",
	"secrets/k.txt":           "k",
	"tools/server.pem":        "pem",
	"tools/api_token.txt":     "tok",
	".cache/c":                "c",
}

var wantFiles = []string{"CLAUDE.md", "collection/a/b.txt", "tools/build.py"}

func opts(dir string) Options {
	return Options{Dir: dir, Slug: "media", Name: "media"}
}

func TestIgnoreReason(t *testing.T) {
	ign := []string{
		".git", ".git/config", "node_modules/a/b.js", "a/node_modules", ".cache/x", ".local/share/x", ".kube/config",
		"tmp/a", "x/tmp/a", "config.env", "a/CONFIG.ENV", "prod.env", ".env", ".env.local", "secrets/a.txt",
		"s/Secrets/a.txt", "k.pem", "id_rsa", "id_ed25519", "kubeconfig", "my_credentials.json", "api_token.txt", "password.txt", "tools/server.key", "my_secret.txt", "Credentials.json",
	}
	for _, p := range ign {
		if IgnoreReason(p, strings.HasSuffix(p, "node_modules") || p == ".git", nil) == "" {
			t.Errorf("%q not ignored", p)
		}
	}
	more := []string{"kubeconfig", "kubeconfig-prod", "kubeconfig.yaml", ".pgpass", ".netrc", ".npmrc", ".pypirc", "infra/x.tfstate", "infra/x.tfstate.backup",
		"infra/prod.tfvars", "cookies.txt", "Cookie.jar", ".claude/settings.local.json", "my_secret.txt"}
	for _, p := range more {
		if IgnoreReason(p, false, nil) == "" {
			t.Errorf("%q not ignored", p)
		}
	}
	if IgnoreReason("a/Old.BAK", false, []string{"*.bak"}) == "" || IgnoreReason("Docs/Old.bak", false, []string{"docs/*.BAK"}) == "" {
		t.Error("-ignore is not case-insensitive")
	}
	ok := []string{"CLAUDE.md", "tools/build.py", "collection/a.mkv", "envelope.txt", "README", "notes/tmp.md", "tools/environment.md", ".gitignore"}
	for _, p := range ok {
		if r := IgnoreReason(p, false, nil); r != "" {
			t.Errorf("%q ignored: %s", p, r)
		}
	}
	if IgnoreReason("a/draft.bak", false, []string{"*.bak"}) == "" {
		t.Error("extra glob not applied")
	}
	// Credential words and suffixes apply to directory names too.
	for _, d := range []string{"a/tokenizer", "credentials", "x/my.key", ".config", ".state", "kubeconfig-prod"} {
		if IgnoreReason(d, true, nil) == "" {
			t.Errorf("dir %q not ignored", d)
		}
	}
	if IgnoreReason("credentials/prod.yaml", false, nil) == "" {
		t.Error("file under credentials/ not ignored")
	}
	if IgnoreReason("docs/old.bak", false, []string{"docs/*.bak"}) == "" || IgnoreReason("x/old.bak", false, []string{"docs/*.bak"}) != "" {
		t.Error("extra glob on the full path wrong")
	}
	// A directory called tmp is skipped; a file called tmp is not.
	if IgnoreReason("tmp", false, nil) != "" {
		t.Error("file named tmp should copy")
	}
}

func TestSlugify(t *testing.T) {
	cases := map[string]string{"media": "media", "My Project_2": "my-project-2", "123abc": "abc", "---": "", "A": "a"}
	for in, want := range cases {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWalkSizesAndCap(t *testing.T) {
	root := tree(t, sample)
	big := filepath.Join(root, "collection", "huge.bin")
	f, _ := os.Create(big)
	f.Truncate(MaxUploadBytes + 1)
	f.Close()
	exact := filepath.Join(root, "collection", "exact.bin")
	f, _ = os.Create(exact)
	f.Truncate(MaxUploadBytes)
	f.Close()
	os.Symlink("/etc/passwd", filepath.Join(root, "link"))
	items, err := Walk(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Item{}
	for _, it := range items {
		by[it.Rel] = it
	}
	if !by["collection/huge.bin"].Large || by["collection/exact.bin"].Skip != "" {
		t.Errorf("cap boundary wrong: %+v %+v", by["collection/huge.bin"], by["collection/exact.bin"])
	}
	if by["link"].Skip != "symlink" {
		t.Errorf("symlink = %+v", by["link"])
	}
	if _, in := by[".git/HEAD"]; in {
		t.Error("walked into .git")
	}
	if by["CLAUDE.md"].Size != 8 {
		t.Errorf("size = %d", by["CLAUDE.md"].Size)
	}
}

func TestDryRunSendsNothing(t *testing.T) {
	f := newFake(t)
	root := tree(t, sample)
	o := opts(root)
	o.Dry = true
	var out bytes.Buffer
	if err := Run(context.Background(), o, f.api(false), &out); err != nil {
		t.Fatal(err)
	}
	if len(f.reqs) != 0 {
		t.Fatalf("dry run sent %v", f.reqs)
	}
	s := out.String()
	for _, want := range []string{`copy   "CLAUDE.md" (8 bytes)`, "would create 3 directories and copy 3 files", `skip   "config.env"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
}

func TestRealRunCopiesAndNeverSendsIgnored(t *testing.T) {
	f := newFake(t)
	root := tree(t, sample)
	var out bytes.Buffer
	if err := Run(context.Background(), o2(root), f.api(true), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	var got []string
	for k := range f.files {
		got = append(got, k)
	}
	if len(got) != len(wantFiles) {
		t.Fatalf("server files = %v", got)
	}
	for _, w := range wantFiles {
		if _, ok := f.files[w]; !ok {
			t.Errorf("%s missing", w)
		}
	}
	if string(f.files["collection/a/b.txt"]) != "bee" {
		t.Error("content wrong")
	}
	if f.creates != 1 || f.projects["media"] != "media" {
		t.Errorf("creates=%d projects=%v", f.creates, f.projects)
	}
	for _, d := range f.dirs {
		_ = d
	}
	if f.dirs[".git"] || f.dirs["node_modules"] || f.dirs["secrets"] {
		t.Error("ignored dir created")
	}
	if strings.Contains(out.String(), "SECRETCOOKIE") {
		t.Error("credential printed")
	}
}

func o2(root string) Options { o := opts(root); o.Verbose = true; return o }

func TestRerunIsIdempotent(t *testing.T) {
	f := newFake(t)
	root := tree(t, sample)
	for i := 0; i < 2; i++ {
		var out bytes.Buffer
		if err := Run(context.Background(), opts(root), f.api(true), &out); err != nil {
			t.Fatalf("run %d: %v\n%s", i, err, out.String())
		}
		if i == 1 && !strings.Contains(out.String(), "3 already there") {
			t.Errorf("second run output:\n%s", out.String())
		}
	}
	if f.creates != 1 || len(f.projects) != 1 || len(f.files) != 3 {
		t.Fatalf("creates=%d projects=%v files=%d", f.creates, f.projects, len(f.files))
	}
	for _, r := range f.reqs {
		if (strings.HasPrefix(r, "PUT") && !strings.HasSuffix(r, "/instructions")) || strings.HasPrefix(r, "PATCH") {
			t.Errorf("unexpected %s without -overwrite or -name", r)
		}
	}
	if putCount(f) != 1 {
		t.Errorf("instructions PUT %d times over two runs, want 1 (re-import keeps them)", putCount(f))
	}
	// A kept file keeps the server's content: the local edit is not sent.
	os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte("changed"), 0o644)
	if err := Run(context.Background(), opts(root), f.api(true), io.Discard); err != nil {
		t.Fatal(err)
	}
	if string(f.files["CLAUDE.md"]) != "# media\n" {
		t.Error("existing file replaced without -overwrite")
	}
	o := opts(root)
	o.Overwrite = true
	var out bytes.Buffer
	if err := Run(context.Background(), o, f.api(true), &out); err != nil {
		t.Fatal(err)
	}
	if string(f.files["CLAUDE.md"]) != "changed" || !strings.Contains(out.String(), "3 replaced") {
		t.Errorf("overwrite: %q\n%s", f.files["CLAUDE.md"], out.String())
	}
}

func TestRenameOnlyWhenNameGiven(t *testing.T) {
	f := newFake(t)
	f.projects["media"] = "Renamed in the UI"
	root := tree(t, map[string]string{"a.txt": "a"})
	if err := Run(context.Background(), opts(root), f.api(true), io.Discard); err != nil {
		t.Fatal(err)
	}
	if f.projects["media"] != "Renamed in the UI" || f.creates != 0 {
		t.Fatalf("project touched: %v creates=%d", f.projects, f.creates)
	}
	o := opts(root)
	o.NameSet, o.Name = true, "Media"
	if err := Run(context.Background(), o, f.api(true), io.Discard); err != nil {
		t.Fatal(err)
	}
	if f.projects["media"] != "Media" {
		t.Fatalf("not renamed: %v", f.projects)
	}
}

func TestOverCapFileIsListedNotSentAndFailsRun(t *testing.T) {
	f := newFake(t)
	root := tree(t, map[string]string{"ok.txt": "ok"})
	fh, _ := os.Create(filepath.Join(root, "big.iso"))
	fh.Truncate(MaxUploadBytes + 1)
	fh.Close()
	var out bytes.Buffer
	err := Run(context.Background(), opts(root), f.api(true), &out)
	if err == nil {
		t.Fatal("want an error for the over-cap file")
	}
	if _, sent := f.files["big.iso"]; sent {
		t.Error("over-cap file sent")
	}
	if f.files["ok.txt"] == nil {
		t.Error("other files should still copy")
	}
	if !strings.Contains(out.String(), `skip   "big.iso" (over the 25 MiB upload cap)`) {
		t.Errorf("not listed:\n%s", out.String())
	}
}

func TestBusyBrokerIsRetried(t *testing.T) {
	f := newFake(t)
	f.busy = 2
	root := tree(t, map[string]string{"a.txt": "a"})
	if err := Run(context.Background(), opts(root), f.api(true), io.Discard); err != nil {
		t.Fatal(err)
	}
	if string(f.files["a.txt"]) != "a" {
		t.Error("not copied after 503s")
	}
	f2 := newFake(t)
	f2.busy = 99
	if err := Run(context.Background(), opts(root), f2.api(true), io.Discard); err == nil {
		t.Error("persistent 503 should fail the run")
	}
}

func TestCreateRaceIsNotAnError(t *testing.T) {
	f := newFake(t)
	// GET says missing, POST says taken: simulate by pre-creating after the GET.
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/projects/media") && len(f.projects) == 0 {
			f.mu.Lock()
			f.projects["media"] = "media"
			f.mu.Unlock()
			w.WriteHeader(404)
			return
		}
		f.serve(w, r)
	})
	root := tree(t, map[string]string{"a.txt": "a"})
	if err := Run(context.Background(), opts(root), f.api(true), io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestAuthHeaders(t *testing.T) {
	f := newFake(t)
	root := tree(t, map[string]string{"a.txt": "a"})
	f.projects["media"] = "media"
	if err := Run(context.Background(), opts(root), f.api(false), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, h := range f.hdr {
		if h.Get("Authorization") != "Bearer SECRETTOKEN" || h.Get("Huddle-Organization") != "" || h.Get("Cookie") != "" {
			t.Errorf("token headers wrong: %v", h)
		}
	}
	f.hdr = nil
	if err := Run(context.Background(), opts(root), f.api(true), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, h := range f.hdr {
		if h.Get("Cookie") != "session=SECRETCOOKIE" || h.Get("Huddle-Organization") != "acme" || h.Get("Authorization") != "" {
			t.Errorf("cookie headers wrong: %v", h)
		}
	}
}

func TestRunFlags(t *testing.T) {
	root := tree(t, map[string]string{"a.txt": "abc"})
	var out, errb bytes.Buffer
	if err := run([]string{"-dir", root, "-dry-run"}, &out, &errb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `project "media"`) || !strings.Contains(out.String(), `copy   "a.txt" (3 bytes)`) {
		t.Errorf("out: %s", out.String())
	}
	for _, bad := range [][]string{
		{}, {"-dir", root}, {"-dir", root, "-api", "http://x", "-org", "o"},
		{"-dir", root, "-api", "http://x", "-org", "o", "-token-file", "a", "-cookie-file", "b"},
		{"-dir", root, "-dry-run", "-slug", "Bad_Slug"},
	} {
		if err := run(bad, io.Discard, io.Discard); err == nil {
			t.Errorf("run(%v) should fail", bad)
		}
	}
	tf := filepath.Join(t.TempDir(), "tok")
	os.WriteFile(tf, []byte("tok\n"), 0o600)
	if err := run([]string{"-dir", root, "-api", "http://127.0.0.1:1", "-org", "o", "-token-file", tf}, io.Discard, io.Discard); err == nil {
		t.Error("unreachable API should fail")
	}
}

func TestGitignoreHonoured(t *testing.T) {
	root := tree(t, map[string]string{
		".gitignore":        "*.log\nbuild/\n!keep.log\n/only-root.txt\n",
		"a.log":             "x",
		"keep.log":          "x",
		"build/out.bin":     "x",
		"only-root.txt":     "x",
		"sub/only-root.txt": "x",
		"sub/.gitignore":    "local/\n*.tmpx\n",
		"sub/local/x":       "x",
		"sub/a.tmpx":        "x",
		"sub/b.txt":         "x",
		"other/local/x":     "x",
		"docs/build":        "a file called build is not a build/ directory",
	})
	items, err := Walk(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	skipped := map[string]string{}
	copied := map[string]bool{}
	for _, it := range items {
		if it.Skip != "" {
			skipped[it.Rel] = it.Skip
		} else if !it.Dir {
			copied[it.Rel] = true
		}
	}
	for _, p := range []string{"a.log", "build", "only-root.txt", "sub/local", "sub/a.tmpx"} {
		if !strings.HasPrefix(skipped[p], "gitignore ") {
			t.Errorf("%q should be gitignored, skip = %q", p, skipped[p])
		}
	}
	for _, p := range []string{"keep.log", "sub/only-root.txt", "sub/b.txt", "other/local/x", "docs/build", ".gitignore", "sub/.gitignore"} {
		if !copied[p] {
			t.Errorf("%q should be copied (skipped: %q)", p, skipped[p])
		}
	}
	if !strings.Contains(skipped["sub/local"], "sub/.gitignore") {
		t.Errorf("reason does not name the nested file: %q", skipped["sub/local"])
	}
}

func TestReviewListInDryRun(t *testing.T) {
	root := tree(t, map[string]string{"jellyfin-sync-journal.jsonl": "{}", "token-log.jsonl": "{}", "a.txt": "a"})
	o := opts(root)
	o.Dry = true
	var out bytes.Buffer
	if err := Run(context.Background(), o, &API{}, &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "review these") || !strings.Contains(s, `"jellyfin-sync-journal.jsonl" (2 bytes)`) {
		t.Errorf("no review list:\n%s", s)
	}
	if strings.Contains(s, `"token-log.jsonl" (2 bytes): journal`) || !strings.Contains(s, `skip   "token-log.jsonl"`) {
		t.Errorf("credential-named journal should be skipped, not reviewed:\n%s", s)
	}
}

func TestMkdirConflictIsAFailure(t *testing.T) {
	f := newFake(t)
	f.projects["media"] = "media"
	f.files["tools"] = []byte("a file where a directory should go")
	root := tree(t, map[string]string{"tools/build.py": "x"})
	var out bytes.Buffer
	err := Run(context.Background(), opts(root), f.api(true), &out)
	if err == nil || !strings.Contains(out.String(), `FAILED mkdir "tools"`) {
		t.Fatalf("err=%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), `FAILED "tools/build.py"`) {
		t.Errorf("parent-is-a-file upload 409 must fail:\n%s", out.String())
	}
}

func TestUploadConflictWithDirectoryIsNotKept(t *testing.T) {
	f := newFake(t)
	f.projects["media"] = "media"
	f.dirs["notes"] = true
	f.files["notes/x"] = []byte("x")
	root := tree(t, map[string]string{"notes": "a local file where the server has a directory"})
	var out bytes.Buffer
	err := Run(context.Background(), opts(root), f.api(true), &out)
	if err == nil || !strings.Contains(out.String(), `FAILED "notes"`) || strings.Contains(out.String(), "1 already there") {
		t.Fatalf("err=%v\n%s", err, out.String())
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var hit bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/x", http.StatusFound)
	}))
	defer srv.Close()
	a := &API{Base: srv.URL, Org: "acme", Cookie: "c=1", HTTP: &http.Client{}}
	root := tree(t, map[string]string{"a.txt": "a"})
	err := Run(context.Background(), opts(root), a, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not followed") {
		t.Fatalf("err = %v", err)
	}
	if hit {
		t.Error("redirect was followed")
	}
}

func TestRetriesReportedAndPermWarning(t *testing.T) {
	f := newFake(t)
	f.busy = 2
	root := tree(t, map[string]string{"a.txt": "a"})
	a := f.api(true)
	var out bytes.Buffer
	if err := Run(context.Background(), opts(root), a, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "2 busy retries") {
		t.Errorf("retries not reported:\n%s", out.String())
	}
	p := filepath.Join(t.TempDir(), "tok")
	os.WriteFile(p, []byte("x"), 0o644)
	var w bytes.Buffer
	if _, err := readSecret(p, &w); err != nil || !strings.Contains(w.String(), "readable by group or others") {
		t.Errorf("no warning for 0644: %q", w.String())
	}
	os.Chmod(p, 0o600)
	w.Reset()
	readSecret(p, &w)
	if w.Len() != 0 {
		t.Errorf("warning for 0600: %q", w.String())
	}
}

// TestTokenModeNeverTouchesTheProject: a Project Files Writer token holds no
// Projects permission, so with a token the tool sends no GET, POST or PATCH
// on the project itself (IMM-2457), even for a missing project, and ignores
// -name.
func TestTokenModeNeverTouchesTheProject(t *testing.T) {
	f := newFake(t) // no project "media": a cookie run would create it
	root := tree(t, map[string]string{"a.txt": "a"})
	o := opts(root)
	o.Name, o.NameSet = "renamed", true
	var out bytes.Buffer
	if err := Run(context.Background(), o, f.api(false), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if f.creates != 0 {
		t.Errorf("%d project creates with a token", f.creates)
	}
	for _, r := range f.reqs {
		if r == "GET /api/v1/projects/media" || strings.HasPrefix(r, "PATCH") || strings.HasPrefix(r, "POST /api/v1/orgs") {
			t.Errorf("token run sent %q", r)
		}
	}
	if !strings.Contains(out.String(), "-name is ignored") || !strings.Contains(out.String(), "token mode") {
		t.Errorf("no token-mode notice:\n%s", out.String())
	}
}

// TestTokenModeAbortsOnAnotherProject: a token bound to a different project
// than -slug aborts with one clear error before any write (IMM-2457); the
// bound project's slug or id is accepted.
func TestTokenModeAbortsOnAnotherProject(t *testing.T) {
	root := tree(t, map[string]string{"a.txt": "a", "d/b.txt": "b"})
	f := newFake(t)
	f.bound = "other"
	var out bytes.Buffer
	err := Run(context.Background(), opts(root), f.api(false), &out)
	if err == nil || !strings.Contains(err.Error(), `bound to project "other", not "media"`) {
		t.Fatalf("err = %v", err)
	}
	for _, r := range f.reqs {
		if r != "GET /api/v1/projects" {
			t.Errorf("request %q sent before the check passed", r)
		}
	}
	if len(f.files) != 0 {
		t.Errorf("files written: %v", f.files)
	}
	// A list of more than one project is not a token's list: abort.
	f3 := newFake(t)
	f3.extraProject = "other"
	if err := Run(context.Background(), opts(root), f3.api(false), io.Discard); err == nil || len(f3.files) != 0 {
		t.Errorf("two projects listed: err = %v, files %v", err, f3.files)
	}
	// By id: the token's project is named by its id.
	f2 := newFake(t)
	o := opts(root)
	o.Slug = "id-media"
	if err := Run(context.Background(), o, f2.api(false), io.Discard); err != nil {
		t.Errorf("by id: %v", err)
	}
}
