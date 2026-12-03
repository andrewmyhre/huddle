package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	idA = "11111111-1111-4111-8111-111111111111"
	idB = "22222222-2222-4222-8222-222222222222"
	ns  = "huddle-go-agents"
	exp = "/data/k8s-nfs"
)

func tgt(id string) string { return exp + "/" + ns + "/project-" + id + "-files" }

func TestDesiredNamesFolderAndSkipsUnsafe(t *testing.T) {
	want, skipped := Desired([]Project{
		{ID: idA, Slug: "site", OrganizationSlug: "acme"},
		{ID: idB, Slug: "../evil", OrganizationSlug: "acme"},
		{ID: idB, Slug: "x", OrganizationSlug: "A/B"},
		{ID: "not-a-uuid", Slug: "y", OrganizationSlug: "acme"},
	}, exp, ns)
	if !reflect.DeepEqual(want, map[string]string{"acme/site": tgt(idA)}) {
		t.Fatalf("want = %v", want)
	}
	if len(skipped) != 3 {
		t.Fatalf("skipped = %v", skipped)
	}
}

func TestPlan(t *testing.T) {
	want := map[string]string{"a/new": tgt(idA), "a/same": tgt(idA), "a/moved": tgt(idB)}
	have := map[string]string{"a/same": tgt(idA), "a/moved": tgt(idA), "a/gone": tgt(idB)}
	got := Plan(want, have)
	exp := []Action{
		{"prune", "a/gone", tgt(idB)},
		{"repoint", "a/moved", tgt(idB)},
		{"create", "a/new", tgt(idA)},
		{"keep", "a/same", tgt(idA)},
	}
	if !reflect.DeepEqual(got, exp) {
		t.Fatalf("got %v", got)
	}
}

func list(t *testing.T, base string) string {
	t.Helper()
	var out []string
	filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err == nil && p != base {
			r, _ := filepath.Rel(base, p)
			if d.Type()&os.ModeSymlink != 0 {
				l, _ := os.Readlink(p)
				r += " -> " + l
			}
			out = append(out, r)
		}
		return nil
	})
	return strings.Join(out, "\n")
}

func TestRunConvergesAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	pj := filepath.Join(t.TempDir(), "p.json")
	write := func(s string) {
		if err := os.WriteFile(pj, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"-env", "dev", "-agents-ns", ns, "-export-root", exp, "-links-root", home, "-projects-json", pj}
	run1 := func(extra ...string) string {
		var o, e bytes.Buffer
		if err := run(append(args, extra...), &o, &e); err != nil {
			t.Fatal(err, e.String())
		}
		return o.String()
	}

	write(`{"projects":[{"id":"` + idA + `","slug":"site","organization_slug":"acme"},{"id":"` + idB + `","slug":"api","organization_slug":"acme"}]}`)
	// An unmanaged symlink and a real folder next to ours must survive.
	os.MkdirAll(filepath.Join(home, "dev", "acme"), 0o755)
	os.Symlink("/etc", filepath.Join(home, "dev", "acme", "mine"))
	os.MkdirAll(filepath.Join(home, "dev", "acme", "realdir"), 0o755)

	if out := run1("-dry-run"); !strings.Contains(out, "would create") {
		t.Fatalf("dry run said %q", out)
	}
	if strings.Contains(list(t, filepath.Join(home, "dev")), "site") {
		t.Fatal("dry run changed the tree")
	}

	run1()
	first := list(t, filepath.Join(home, "dev"))
	for _, w := range []string{"acme/site -> " + tgt(idA), "acme/api -> " + tgt(idB), "acme/mine -> /etc", "acme/realdir"} {
		if !strings.Contains(first, w) {
			t.Fatalf("missing %q in\n%s", w, first)
		}
	}
	if out := run1(); out != "" {
		t.Fatalf("second run changed things: %q", out)
	}

	// api is deleted and site is renamed into another org; acme/site goes,
	// and an org folder left empty is removed.
	write(`{"projects":[{"id":"` + idA + `","slug":"site","organization_slug":"zed"}]}`)
	out := run1()
	if !strings.Contains(out, "pruned") {
		t.Fatalf("out %q", out)
	}
	got := list(t, filepath.Join(home, "dev"))
	if strings.Contains(got, "acme/site") || strings.Contains(got, "acme/api") || !strings.Contains(got, "zed/site -> "+tgt(idA)) {
		t.Fatalf("after prune:\n%s", got)
	}
	if !strings.Contains(got, "acme/mine -> /etc") {
		t.Fatalf("unmanaged link lost:\n%s", got)
	}
}

func TestRunFetchesWithCookieAndBearer(t *testing.T) {
	var gotCookie, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/projects" {
			http.NotFound(w, r)
			return
		}
		gotCookie, gotAuth = r.Header.Get("Cookie"), r.Header.Get("Authorization")
		w.Write([]byte(`{"projects":[{"id":"` + idA + `","slug":"site","organization_slug":"acme"}]}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	secret := filepath.Join(dir, "s")
	os.WriteFile(secret, []byte("sid=abc\n"), 0o600)
	var o, e bytes.Buffer
	base := []string{"-env", "dev", "-agents-ns", ns, "-links-root", filepath.Join(dir, "h"), "-api", srv.URL, "-dry-run"}
	if err := run(append(base, "-cookie-file", secret), &o, &e); err != nil || gotCookie != "sid=abc" {
		t.Fatal(err, gotCookie)
	}
	if err := run(append(base, "-token-file", secret), &o, &e); err != nil || gotAuth != "Bearer sid=abc" {
		t.Fatal(err, gotAuth)
	}
	if err := run(base, &o, &e); err == nil {
		t.Fatal("no credential file was accepted")
	}
}

func TestPruneRemovesAnEmptiedOrgFolder(t *testing.T) {
	home := t.TempDir()
	base := filepath.Join(home, "dev")
	os.MkdirAll(filepath.Join(base, "acme"), 0o755)
	os.Symlink(tgt(idA), filepath.Join(base, "acme", "site"))
	var o bytes.Buffer
	if err := Apply(base, []Action{{"prune", "acme/site", tgt(idA)}}, false, &o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(base, "acme")); !os.IsNotExist(err) {
		t.Fatalf("empty org folder kept: %v", err)
	}
}

func TestExistingDoesNotFollowASymlinkedOrgFolder(t *testing.T) {
	base := filepath.Join(t.TempDir(), "dev")
	outside := t.TempDir()
	os.Symlink(tgt(idA), filepath.Join(outside, "site"))
	os.MkdirAll(base, 0o755)
	os.Symlink(outside, filepath.Join(base, "evil"))
	got, err := Existing(base, exp, ns)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestExistingIgnoresOtherNamespacesAndPlainFiles(t *testing.T) {
	base := filepath.Join(t.TempDir(), "dev")
	os.MkdirAll(filepath.Join(base, "acme"), 0o755)
	os.Symlink(exp+"/other-ns/project-"+idA+"-files", filepath.Join(base, "acme", "x"))
	os.WriteFile(filepath.Join(base, "acme", "file"), nil, 0o644)
	os.Symlink(tgt(idA), filepath.Join(base, "acme", "ok"))
	got, _ := Existing(base, exp, ns)
	if !reflect.DeepEqual(got, map[string]string{"acme/ok": tgt(idA)}) {
		t.Fatalf("got %v", got)
	}
}

func TestApplySkipsAStrayAndKeepsGoing(t *testing.T) {
	base := filepath.Join(t.TempDir(), "dev")
	os.MkdirAll(filepath.Join(base, "acme"), 0o755)
	os.WriteFile(filepath.Join(base, "acme", "a"), []byte("mine"), 0o644)
	os.Symlink("/etc", filepath.Join(base, "acme", "b")) // the owner's own link
	var o bytes.Buffer
	err := Apply(base, []Action{
		{"create", "acme/a", tgt(idA)},
		{"create", "acme/b", tgt(idA)},
		{"create", "acme/c", tgt(idB)},
	}, false, &o)
	if err == nil || !strings.Contains(err.Error(), "skipped 2") {
		t.Fatalf("err = %v", err)
	}
	if l, e := os.Readlink(filepath.Join(base, "acme", "c")); e != nil || l != tgt(idB) {
		t.Fatalf("later action did not run: %v %q", e, l)
	}
	if b, _ := os.ReadFile(filepath.Join(base, "acme", "a")); string(b) != "mine" {
		t.Fatal("stray file was touched")
	}
	if l, _ := os.Readlink(filepath.Join(base, "acme", "b")); l != "/etc" {
		t.Fatal("owner's link was touched")
	}
}

// parseShares is a minimal smb.conf reader: section name -> key -> value.
func parseShares(t *testing.T, conf string) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	var cur map[string]string
	for _, l := range strings.Split(conf, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "" || strings.HasPrefix(l, "#"):
		case strings.HasPrefix(l, "["):
			if !strings.HasSuffix(l, "]") || strings.Count(l, "]") != 1 {
				t.Fatalf("bad section %q", l)
			}
			cur = map[string]string{}
			out[l[1:len(l)-1]] = cur
		default:
			k, v, ok := strings.Cut(l, " = ")
			if !ok || cur == nil {
				t.Fatalf("bad line %q", l)
			}
			cur[k] = v
		}
	}
	return out
}

func TestSambaIncludeOneConfinedShareEach(t *testing.T) {
	want := map[string]string{"acme/site": tgt(idA), "acme/api": tgt(idB)}
	conf, skipped, err := SambaInclude("dev", "alice", "huddle-files", want)
	if err != nil || len(skipped) != 0 {
		t.Fatal(err, skipped)
	}
	sh := parseShares(t, conf)
	if len(sh) != 2 {
		t.Fatalf("shares = %v", sh)
	}
	s := sh["huddle-dev-acme-site"]
	for k, v := range map[string]string{"path": tgt(idA), "wide links": "no", "follow symlinks": "yes",
		"force user": "huddle-files", "force group": "huddle-files", "valid users": "alice", "read only": "no"} {
		if s[k] != v {
			t.Errorf("%s = %q, want %q", k, s[k], v)
		}
	}
	if strings.Contains(conf, "wide links = yes") || strings.Contains(conf, "unix extensions") || strings.Contains(conf, "insecure") {
		t.Fatalf("weakening setting in\n%s", conf)
	}
}

func TestSambaIncludeRefusesUnsafeValuesAndCollisions(t *testing.T) {
	for _, owner := range []string{"a\nb", "a b", "", "A", "a]", "a=b"} {
		if _, _, err := SambaInclude("dev", owner, "huddle-files", nil); err == nil {
			t.Errorf("owner %q accepted", owner)
		}
	}
	if _, _, err := SambaInclude("dev\n[x]", "alice", "huddle-files", nil); err == nil {
		t.Error("env with a newline accepted")
	}
	long := strings.Repeat("a", 70)
	conf, skipped, err := SambaInclude("dev", "alice", "huddle-files", map[string]string{
		"a-b/c": tgt(idA), "a/b-c": tgt(idB), long + "/" + long: tgt(idB),
	})
	if err != nil {
		t.Fatal(err)
	}
	sh := parseShares(t, conf)
	if len(sh) != 1 || sh["huddle-dev-a-b-c"]["path"] != tgt(idA) || len(skipped) != 2 {
		t.Fatalf("shares %v skipped %v", sh, skipped)
	}
}

func TestSambaIncludeParsesWithTestparm(t *testing.T) {
	tp, err := exec.LookPath("testparm")
	if err != nil {
		t.Skip("testparm not installed; parseShares covers the shape")
	}
	dir := t.TempDir()
	conf, _, _ := SambaInclude("dev", "alice", "huddle-files", map[string]string{"acme/site": tgt(idA)})
	inc := filepath.Join(dir, "shares.conf")
	os.WriteFile(inc, []byte(conf), 0o644)
	main := filepath.Join(dir, "smb.conf")
	os.WriteFile(main, []byte("[global]\n\tworkgroup = X\n\tinclude = "+inc+"\n"), 0o644)
	out, err := exec.Command(tp, "-s", main).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "[huddle-dev-acme-site]") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestRunWritesAndPrunesSharesAndSurvivesExpiry(t *testing.T) {
	dir := t.TempDir()
	links, inc, pj := filepath.Join(dir, "h"), filepath.Join(dir, "shares.conf"), filepath.Join(dir, "p.json")
	args := []string{"-env", "dev", "-agents-ns", ns, "-export-root", exp, "-links-root", links, "-projects-json", pj, "-samba-include", inc}
	two := `{"projects":[{"id":"` + idA + `","slug":"site","organization_slug":"acme"},{"id":"` + idB + `","slug":"api","organization_slug":"acme"}]}`
	os.WriteFile(pj, []byte(two), 0o600)
	var o, e bytes.Buffer
	if err := run(append(args, "-dry-run"), &o, &e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(inc); err == nil || !strings.Contains(o.String(), "would write") {
		t.Fatalf("dry run wrote the include file or stayed silent: %v %q", err, o.String())
	}
	if err := run(args, &o, &e); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(inc)
	if len(parseShares(t, string(b))) != 2 {
		t.Fatalf("shares:\n%s", b)
	}
	o.Reset()
	if err := run(args, &o, &e); err != nil || strings.Contains(o.String(), "wrote") {
		t.Fatalf("rewrote an unchanged file: %v %q", err, o.String())
	}
	os.WriteFile(pj, []byte(`{"projects":[{"id":"`+idA+`","slug":"site","organization_slug":"acme"}]}`), 0o600)
	if err := run(args, &o, &e); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(inc)
	sh := parseShares(t, string(b))
	if _, ok := sh["huddle-dev-acme-api"]; ok || len(sh) != 1 {
		t.Fatalf("deleted project's share kept: %v", sh)
	}

	// An expired session: the API answers 401, nothing changes.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", 401) }))
	defer srv.Close()
	cookie := filepath.Join(dir, "c")
	os.WriteFile(cookie, []byte("sid=x"), 0o600)
	before := list(t, links)
	err := run([]string{"-env", "dev", "-agents-ns", ns, "-export-root", exp, "-links-root", links, "-api", srv.URL, "-cookie-file", cookie, "-samba-include", inc}, &o, &e)
	if err == nil || !strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("err = %v", err)
	}
	if list(t, links) != before {
		t.Fatal("an expired session changed the links")
	}
	if b2, _ := os.ReadFile(inc); string(b2) != string(b) {
		t.Fatal("an expired session changed the include file")
	}
}
