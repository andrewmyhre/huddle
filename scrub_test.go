package huddle

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The repository is meant to be exportable as a single public commit
// (docs/public-export.md, IMM-2819). This test fails if a value that was
// scrubbed from the tree comes back: the home LAN addresses, local paths, a
// personal email, the owner's Google subject, the private registry, node and
// project names and home service names. Since IMM-2829 the deploy files name
// none of them either: the registry, the node and provider addresses, the
// admin subject, the attachment origin and the project namespaces are
// deploy-time placeholders (scripts/render-deploy.sh), so no rule has an
// exemption by file.
//
// private/ holds the maintainers' own notes and is not exported, so it is
// skipped here too.

type scrubRule struct {
	name string
	re   *regexp.Regexp
	// exempt lists the files (path.Match globs) where a match is
	// acceptable, with the reason. A rule with no entry has no exemption, and
	// none has one today.
	exempt []scrubExemption
	// ok reports a match that is acceptable anywhere (nil: none).
	ok func(match string) bool
}

type scrubExemption struct {
	glob, why string
	// only, when set, limits the exemption to exactly these matches.
	only []string
}

// The values are built from fragments so that this file does not itself hold
// what it forbids: the export scan then finds nothing here, with no exemption
// for the file.
var (
	fHome   = "/ho" + "me/and" + "rew"
	fDash   = "-ho" + "me-and" + "rew"
	fMail   = "and" + "rew.myh" + "re@"
	fSub    = "11578" + "78139" + "3394515032"
	fHost   = "prim" + "era.ro" + "deo"
	fLAN    = "192.168." + "0."
	fRouter = "192.168." + "1."
)

var scrubRules = []scrubRule{
	{
		name: "home LAN address (192.168.0.x)",
		re:   regexp.MustCompile(regexp.QuoteMeta(fLAN) + `\d+(?::\d+)?(?:/\d+)?`),
		// The whole private block is generic, the home subnet is not.
		ok: func(m string) bool { return m == "192.168.0.0/16" },
	},
	{name: "home router subnet (192.168.1.x)", re: regexp.MustCompile(regexp.QuoteMeta(fRouter) + `\d+`)},
	{name: "local home path", re: regexp.MustCompile(regexp.QuoteMeta(fHome))},
	{name: "local home path, dash form", re: regexp.MustCompile(regexp.QuoteMeta(fDash))},
	{name: "personal email", re: regexp.MustCompile(regexp.QuoteMeta(fMail))},
	{name: "owner's Google subject", re: regexp.MustCompile(regexp.QuoteMeta(fSub))},
	{name: "private hostname", re: regexp.MustCompile(regexp.QuoteMeta(fHost))},
	{name: "home service name", re: regexp.MustCompile(`(?i)son` + `arr|rad` + `arr`)},
	{name: "private project or node name", re: regexp.MustCompile(`(?i)ro` + `le-up|sleep` + `er-service`)},
	{name: "private project namespace", re: regexp.MustCompile(`proj-(?:do` + `nk|ai-ser` + `vices|ro` + `le-up)\b`)},
}

// The lock file holds integrity hashes that can contain any text.
var scrubSelf = []string{"ui/pnpm-lock.yaml"}

func scrubFiles(t *testing.T) []string {
	t.Helper()
	if out, err := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output(); err == nil && len(out) > 0 {
		var files []string
		for _, f := range strings.Split(string(out), "\x00") {
			if f != "" {
				files = append(files, f)
			}
		}
		return files
	}
	// No git (an exported tarball): walk the tree.
	var files []string
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", ".svelte-kit", "build":
				return filepath.SkipDir
			}
			return nil
		}
		files = append(files, filepath.ToSlash(p))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func exemptFor(rule scrubRule, file, match string) bool {
	if rule.ok != nil && rule.ok(match) {
		return true
	}
	for _, e := range rule.exempt {
		if ok, _ := path.Match(e.glob, file); !ok {
			continue
		}
		if len(e.only) == 0 {
			return true
		}
		for _, o := range e.only {
			if match == o {
				return true
			}
		}
	}
	return false
}

// scrubHits returns the offending matches of every rule in a file's data.
func scrubHits(file string, data []byte) []string {
	for _, g := range scrubSelf {
		if file == g {
			return nil
		}
	}
	var hits []string
	for _, r := range scrubRules {
		for _, m := range r.re.FindAll(data, -1) {
			if !exemptFor(r, file, string(m)) {
				hits = append(hits, r.name+": "+string(m))
			}
		}
	}
	return hits
}

func TestScrubbedValuesDoNotReappear(t *testing.T) {
	checked := 0
	for _, f := range scrubFiles(t) {
		if strings.HasPrefix(f, "private/") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			continue // missing (deleted in the tree) or binary
		}
		checked++
		for _, h := range scrubHits(f, data) {
			t.Errorf("%s: %s (scrubbed value; use a placeholder, or exempt it for this rule in scrub_test.go with a reason)", f, h)
		}
	}
	if checked < 200 {
		t.Fatalf("only %d files were checked: the file list is broken, so a clean result means nothing", checked)
	}
}

// TestScrubRulesCatchWhatTheyAreFor is the positive control: every rule fires
// on a sample of what it exists to catch, in an ordinary file and in a file
// that is exempt for some other rule, and stays quiet on the generic forms the
// tree keeps, so an empty result above cannot come from a dead pattern or an
// exemption that is too wide.
func TestScrubRulesCatchWhatTheyAreFor(t *testing.T) {
	bad := []string{
		"registry " + fLAN + "10:30500",
		"cidr " + fLAN + "0/24",
		"router " + fRouter + "1",
		"kubeconfig " + fHome + "/admin.conf",
		"projects/" + fDash + "-projects--x",
		"mail " + fMail + "example.org",
		"sub " + fSub,
		"https://woodpecker." + fHost,
		"http://Son" + "arr.media.svc",
		"namespace proj-ro" + "le-up",
		"namespace proj-do" + "nk",
		"node sleep" + "er-service",
	}
	// No file is exempt: the deploy files, the pipeline, the build script and
	// the settings flag every sample too (IMM-2829).
	for _, f := range []string{"docs/x.md", "deploy_agents_cel_test.go", "deploy/dev/api.yaml", ".woodpecker.yml", "docker/build.sh", "settings/settings.go", ".copier-answers.yml"} {
		for _, sample := range bad {
			if len(scrubHits(f, []byte(sample))) == 0 {
				t.Errorf("%s: %q was not flagged", f, sample)
			}
		}
	}
	good := []string{
		"192.168.0.0/16 is the private block",
		"192.168.77.10:30500 is the documentation LAN",
		"/home/user/admin.conf",
		"100000000000000000001",
	}
	for _, s := range good {
		if h := scrubHits("docs/x.md", []byte(s)); len(h) != 0 {
			t.Errorf("%q was flagged: %v", s, h)
		}
	}
	// Every exemption glob must still match a file, so a renamed file does
	// not leave a stale blanket exemption behind.
	files := scrubFiles(t)
	for _, r := range scrubRules {
		for _, e := range r.exempt {
			found := false
			for _, f := range files {
				if ok, _ := path.Match(e.glob, f); ok {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("rule %q: exemption %q (%s) matches no file", r.name, e.glob, e.why)
			}
		}
	}
}
