package huddle

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-3210: CI pulls its Docker Hub images from mirrors listed in
// ci/mirror-images.txt (docs/ci-fork-prs.md, "CI images and their mirrors").

const mirrorListPath = "ci/mirror-images.txt"

const (
	ghcrMirrorPrefix    = "ghcr.io/andrewmyhre/ci-mirror/"
	clusterMirrorPrefix = "registry.registry.svc.cluster.local:5000/ci-mirror/"
)

// mirrorEntry is one line of ci/mirror-images.txt.
type mirrorEntry struct {
	Source string // docker.io/<path>:<tag>
	Tag    string
	Digest string // sha256:<64 hex>
	Repo   string // the mirror repository, without tag
}

// Ref is how CI names the mirror: repository, tag and the pinned digest.
func (e mirrorEntry) Ref() string { return e.Repo + ":" + e.Tag + "@" + e.Digest }

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func loadMirrorList(t *testing.T) []mirrorEntry {
	t.Helper()
	data, err := os.ReadFile(mirrorListPath)
	if err != nil {
		t.Fatalf("read %s: %v", mirrorListPath, err)
	}
	var out []mirrorEntry
	for n, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 {
			t.Errorf("%s line %d: %d fields, want <source>:<tag> <digest> <mirror repository>", mirrorListPath, n+1, len(f))
			continue
		}
		hub, ok := dockerHubRef(f[0])
		if !ok || hub.Digest != "" || hub.Tag == "" || hub.String() != f[0] {
			t.Errorf("%s line %d: source %q is not a Docker Hub docker.io/<path>:<tag> with no digest", mirrorListPath, n+1, f[0])
			continue
		}
		out = append(out, mirrorEntry{Source: f[0], Tag: hub.Tag, Digest: f[1], Repo: f[2]})
	}
	if len(out) == 0 {
		t.Fatalf("%s lists no images", mirrorListPath)
	}
	return out
}

// imageRef is a parsed image reference.
type imageRef struct {
	Registry, Path, Tag, Digest string
}

func (r imageRef) String() string {
	s := r.Registry + "/" + r.Path
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// parseImageRef splits ref the way Docker does: a first path component with a
// dot or a colon (or localhost) is the registry, else it is Docker Hub, where
// a one-component name lives under library/.
func parseImageRef(ref string) imageRef {
	var r imageRef
	ref, r.Digest, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref, r.Tag = ref[:i], ref[i+1:]
	}
	first, rest, hasSlash := strings.Cut(ref, "/")
	if hasSlash && (strings.ContainsAny(first, ".:") || first == "localhost") {
		r.Registry, r.Path = first, rest
	} else {
		r.Registry, r.Path = "docker.io", ref
	}
	if r.Registry == "index.docker.io" || r.Registry == "registry-1.docker.io" {
		r.Registry = "docker.io"
	}
	if r.Registry == "docker.io" && !strings.Contains(r.Path, "/") {
		r.Path = "library/" + r.Path
	}
	return r
}

// dockerHubRef parses ref and reports whether it is pulled from Docker Hub.
func dockerHubRef(ref string) (imageRef, bool) {
	r := parseImageRef(ref)
	return r, r.Registry == "docker.io"
}

// ciImageUse is one image a CI file pulls.
type ciImageUse struct {
	File, Ref string
}

// ciFiles are the files whose images CI pulls: the Woodpecker pipeline, every
// GitHub workflow and the CI scripts.
func ciFiles(t *testing.T) []string {
	t.Helper()
	files := []string{".woodpecker.yml"}
	for _, g := range []string{".github/workflows/*.yml", ".github/workflows/*.yaml", "scripts/ci-*.sh"} {
		m, err := filepath.Glob(g)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	return files
}

// ciImageUses lists every image the CI files pull: the image and node_image
// keys at any depth of the YAML files, and the image of each docker run,
// create or pull in the scripts and in the workflows' run blocks.
func ciImageUses(t *testing.T) []ciImageUse {
	t.Helper()
	var out []ciImageUse
	for _, f := range ciFiles(t) {
		raw := mustRead(t, f)
		var texts []string
		if strings.HasSuffix(f, ".sh") {
			texts = append(texts, raw)
		} else {
			var doc any
			if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
				t.Fatalf("parse %s: %v", f, err)
			}
			walkYAML(doc, func(key, val string) {
				switch key {
				case "image", "node_image":
					out = append(out, ciImageUse{f, val})
				case "run":
					texts = append(texts, val)
				}
			})
		}
		for _, s := range texts {
			for _, ref := range dockerRunImages(s) {
				out = append(out, ciImageUse{f, ref})
			}
		}
	}
	return out
}

func walkYAML(n any, fn func(key, val string)) {
	switch v := n.(type) {
	case map[string]any:
		for k, c := range v {
			if s, ok := c.(string); ok {
				fn(k, s)
			}
			walkYAML(c, fn)
		}
	case []any:
		for _, c := range v {
			walkYAML(c, fn)
		}
	}
}

// dockerValueFlags are the docker run options that take a separate value.
var dockerValueFlags = map[string]bool{
	"--name": true, "-p": true, "--publish": true, "-e": true, "--env": true,
	"-v": true, "--volume": true, "--network": true, "--entrypoint": true,
	"-w": true, "--workdir": true, "-u": true, "--user": true, "--platform": true,
}

// dockerRunImages returns the image of each docker run, create or pull in a
// shell text, with backslash continuations joined.
func dockerRunImages(s string) []string {
	s = strings.ReplaceAll(s, "\\\n", " ")
	var out []string
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		for i := 0; i+1 < len(f); i++ {
			if f[i] != "docker" || (f[i+1] != "run" && f[i+1] != "create" && f[i+1] != "pull") {
				continue
			}
			for j := i + 2; j < len(f); j++ {
				if strings.HasPrefix(f[j], "-") {
					if dockerValueFlags[f[j]] {
						j++
					}
					continue
				}
				out = append(out, f[j])
				break
			}
		}
	}
	return out
}

// TestCIMirrorList pins the shape of ci/mirror-images.txt: Docker Hub sources
// pinned by digest, mirrors under the two known prefixes named after the
// image, and no mirror name and tag claimed twice.
func TestCIMirrorList(t *testing.T) {
	seen := map[string]string{}
	prefixes := map[string]int{}
	for _, e := range loadMirrorList(t) {
		if !digestRe.MatchString(e.Digest) {
			t.Errorf("%s: digest %q is not sha256:<64 hex>", e.Source, e.Digest)
		}
		var p string
		for _, pre := range []string{ghcrMirrorPrefix, clusterMirrorPrefix} {
			if strings.HasPrefix(e.Repo, pre) {
				p = pre
			}
		}
		if p == "" {
			t.Errorf("%s: mirror %q is under neither %s nor %s", e.Source, e.Repo, ghcrMirrorPrefix, clusterMirrorPrefix)
			continue
		}
		prefixes[p]++
		name := strings.TrimPrefix(e.Repo, p)
		if !regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`).MatchString(name) {
			t.Errorf("%s: mirror name %q must be one lowercase path component", e.Source, name)
		}
		if other, dup := seen[e.Repo+":"+e.Tag]; dup {
			t.Errorf("%s:%s is the mirror of both %s and %s", e.Repo, e.Tag, other, e.Source)
		}
		seen[e.Repo+":"+e.Tag] = e.Source
	}
	if prefixes[ghcrMirrorPrefix] == 0 || prefixes[clusterMirrorPrefix] == 0 {
		t.Errorf("mirror lines per prefix = %v, want some for both", prefixes)
	}
}

// TestCIDockerHubImagesAreMirrored pins that no CI file pulls a Docker Hub
// image the list does not mirror, and that every mirror reference names a
// listed mirror by its tag and pinned digest.
func TestCIDockerHubImagesAreMirrored(t *testing.T) {
	list := loadMirrorList(t)
	uses := ciImageUses(t)
	if !slices.ContainsFunc(uses, func(u ciImageUse) bool { return u.File == "scripts/ci-actions-services.sh" }) {
		t.Fatalf("found no docker run image in scripts/ci-actions-services.sh; the scan ran over nothing there")
	}
	for _, u := range uses {
		if strings.Contains(u.Ref, "$") {
			t.Errorf("%s: image %q is not a literal; the mirror check cannot read it", u.File, u.Ref)
			continue
		}
		if hub, ok := dockerHubRef(u.Ref); ok {
			bare := hub
			bare.Digest = ""
			i := slices.IndexFunc(list, func(e mirrorEntry) bool { return e.Source == bare.String() })
			switch {
			case i < 0:
				t.Errorf("%s pulls Docker Hub image %s, which %s does not mirror", u.File, u.Ref, mirrorListPath)
			case hub.Digest != "" && hub.Digest != list[i].Digest:
				t.Errorf("%s pins %s, but %s lists %s", u.File, u.Ref, mirrorListPath, list[i].Digest)
			}
			continue
		}
		if strings.HasPrefix(u.Ref, ghcrMirrorPrefix) || strings.HasPrefix(u.Ref, clusterMirrorPrefix) {
			if !slices.ContainsFunc(list, func(e mirrorEntry) bool { return e.Ref() == u.Ref }) {
				t.Errorf("%s pulls %s, which is not <mirror>:<tag>@<digest> of a line in %s", u.File, u.Ref, mirrorListPath)
			}
		}
	}
}

// TestCIMirrorScript pins that both mirrors run the one script over the list
// and that it copies by digest and checks the digest it pushed.
func TestCIMirrorScript(t *testing.T) {
	s := mustRead(t, "scripts/ci-mirror-images.sh")
	for _, want := range []string{"ci/mirror-images.txt", `crane copy $INSECURE "$src@$digest" "$dst"`, `got=$(crane digest $INSECURE "$dst")`, `if [ "$got" != "$digest" ]; then`} {
		if !strings.Contains(s, want) {
			t.Errorf("scripts/ci-mirror-images.sh is missing %q", want)
		}
	}
	if w := mustRead(t, ".github/workflows/ci-mirror.yml"); !strings.Contains(w, "sh scripts/ci-mirror-images.sh "+ghcrMirrorPrefix+"\n") {
		t.Errorf("ci-mirror.yml does not run the script for %s", ghcrMirrorPrefix)
	}
	m := pipelineStepNamed(t, "mirror-ci-images")
	if !slices.ContainsFunc(m.Commands, func(c string) bool {
		return strings.HasSuffix(c, "sh scripts/ci-mirror-images.sh "+clusterMirrorPrefix+" --insecure")
	}) {
		t.Errorf("mirror-ci-images commands = %v, want the script for %s with --insecure", m.Commands, clusterMirrorPrefix)
	}
	wantPath := []any{mirrorListPath, "scripts/ci-mirror-images.sh"}
	if len(m.When) != 1 || m.When[0]["event"] != "push" || m.When[0]["branch"] != "main" || !reflect.DeepEqual(m.When[0]["path"], wantPath) {
		t.Errorf("mirror-ci-images when = %v, want a push to main that changes one of %v", m.When, wantPath)
	}
	// A failed mirror (Docker Hub down, say) must not skip the later stages,
	// publish-charts included.
	if m.Failure != "ignore" {
		t.Errorf("mirror-ci-images failure = %q, want ignore so a failed mirror blocks nothing", m.Failure)
	}
	if !m.HasDependsOn || len(m.DependsOn) != 0 {
		t.Errorf("mirror-ci-images depends_on = %v, want an explicit []", m.DependsOn)
	}
	if slices.Contains(pipelineStepNamed(t, "publish-charts").DependsOn, "mirror-ci-images") {
		t.Errorf("publish-charts waits for mirror-ci-images; the mirror must not change what is published")
	}
}

// mirrorStepImage is the image of the Woodpecker mirror step: straight from
// Docker Hub by digest, never from the mirror it fills, so the first run on
// an empty registry works.
func mirrorStepImage(t *testing.T) string {
	t.Helper()
	var doc struct {
		Steps []struct {
			Name  string `yaml:"name"`
			Image string `yaml:"image"`
		} `yaml:"steps"`
	}
	if err := yaml.Unmarshal([]byte(mustRead(t, ".woodpecker.yml")), &doc); err != nil {
		t.Fatal(err)
	}
	for _, s := range doc.Steps {
		if s.Name == "mirror-ci-images" {
			return s.Image
		}
	}
	t.Fatal("no mirror-ci-images step")
	return ""
}

// TestCIMirrorStepBootstraps pins that the mirror step's own image is a
// Docker Hub image pinned by the listed digest, not a mirror.
func TestCIMirrorStepBootstraps(t *testing.T) {
	img := mirrorStepImage(t)
	hub, ok := dockerHubRef(img)
	if !ok || hub.Digest == "" || !strings.HasPrefix(img, "docker.io/") {
		t.Errorf("mirror-ci-images image = %q, want docker.io/<path>:<tag>@<digest>, never the mirror it fills", img)
	}
}

// ciMirrorWorkflow is the part of .github/workflows/ci-mirror.yml the
// security test reads.
type ciMirrorWorkflow struct {
	On          map[string]any `yaml:"on"`
	Permissions map[string]any `yaml:"permissions"`
	Jobs        map[string]struct {
		If    string         `yaml:"if"`
		Perms map[string]any `yaml:"permissions"`
		Steps []struct {
			Uses string         `yaml:"uses"`
			Run  string         `yaml:"run"`
			With map[string]any `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

const ciMirrorWorkflowPath = ".github/workflows/ci-mirror.yml"

// TestCIMirrorWorkflowSecurity pins the mirror workflow, the only one with a
// write token: it never runs on a pull request (only manual, schedule and a
// push to main), the top level grants nothing and its one job only contents:
// read and packages: write, no secret is referenced, every action is pinned to
// a commit SHA with a version comment, no expression sits in a run block, and
// the job runs only in the owner's repository, never a fork.
func TestCIMirrorWorkflowSecurity(t *testing.T) {
	raw := mustRead(t, ciMirrorWorkflowPath)
	var w ciMirrorWorkflow
	if err := yaml.Unmarshal([]byte(raw), &w); err != nil {
		t.Fatalf("parse %s: %v", ciMirrorWorkflowPath, err)
	}
	var trig []string
	for k := range w.On {
		trig = append(trig, k)
	}
	slices.Sort(trig)
	if want := []string{"push", "schedule", "workflow_dispatch"}; !slices.Equal(trig, want) {
		t.Errorf("triggers = %v, want exactly %v", trig, want)
	}
	if strings.Contains(raw, "pull_request") {
		t.Errorf("%s names pull_request; it holds a write token and must never run on one", ciMirrorWorkflowPath)
	}
	if push, _ := w.On["push"].(map[string]any); push == nil || !slices.Equal(anyStrings(push["branches"]), []string{"main"}) {
		t.Errorf("push trigger = %v, want branches [main] only", w.On["push"])
	}
	if len(w.Permissions) != 0 {
		t.Errorf("top-level permissions = %v, want {}", w.Permissions)
	}
	if len(w.Jobs) != 1 {
		t.Fatalf("%d jobs, want 1", len(w.Jobs))
	}
	if regexp.MustCompile(`(?i)secrets\.|secrets:\s*inherit`).MatchString(raw) {
		t.Errorf("%s references secrets; the built-in token is all it needs", ciMirrorWorkflowPath)
	}
	pin := regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+@[0-9a-f]{40}$`)
	for name, j := range w.Jobs {
		if len(j.Perms) != 2 || j.Perms["contents"] != "read" || j.Perms["packages"] != "write" {
			t.Errorf("job %s permissions = %v, want exactly {contents: read, packages: write}", name, j.Perms)
		}
		if strings.TrimSpace(j.If) != "github.repository_owner == 'andrewmyhre'" {
			t.Errorf("job %s if = %q, want the owner gate", name, j.If)
		}
		for _, s := range j.Steps {
			if s.Uses != "" && !pin.MatchString(s.Uses) {
				t.Errorf("job %s: uses %q is not owner/repo@<40-hex commit SHA>", name, s.Uses)
			}
			if strings.HasPrefix(s.Uses, "actions/checkout@") {
				if v, ok := s.With["persist-credentials"].(bool); !ok || v {
					t.Errorf("job %s: actions/checkout needs persist-credentials: false", name)
				}
			}
			if strings.Contains(s.Run, "${{") {
				t.Errorf("job %s: run block contains ${{; pass it through env: instead: %q", name, s.Run)
			}
		}
	}
	for _, line := range strings.Split(raw, "\n") {
		if strings.Contains(line, "uses:") && !regexp.MustCompile(`@[0-9a-f]{40} # v\d`).MatchString(line) {
			t.Errorf("uses line without a version comment: %q", strings.TrimSpace(line))
		}
	}
}

func anyStrings(v any) []string {
	l, _ := v.([]any)
	var out []string
	for _, x := range l {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// TestCIWorkflowSet pins the GitHub workflows: pr.yml (the read-only PR
// checks, TestPRWorkflowSecurity) and ci-mirror.yml (the mirror,
// TestCIMirrorWorkflowSecurity). A new workflow needs its own security test,
// and none may use pull_request_target.
func TestCIWorkflowSet(t *testing.T) {
	var got []string
	for _, g := range []string{".github/workflows/*.yml", ".github/workflows/*.yaml"} {
		m, _ := filepath.Glob(g)
		got = append(got, m...)
	}
	slices.Sort(got)
	if want := []string{ciMirrorWorkflowPath, prWorkflowPath}; !slices.Equal(got, want) {
		t.Errorf("workflows = %v, want %v", got, want)
	}
	for _, f := range got {
		if strings.Contains(mustRead(t, f), "pull_request_target") {
			t.Errorf("%s names pull_request_target", f)
		}
	}
}

// TestPRChecksPullOnlyGHCRMirrors pins that the PR checks (pr.yml and
// scripts/ci-actions-services.sh) pull only the GHCR mirrors, each by its
// listed tag and digest, so a Docker Hub outage cannot fail them.
func TestPRChecksPullOnlyGHCRMirrors(t *testing.T) {
	list := loadMirrorList(t)
	n := 0
	for _, u := range ciImageUses(t) {
		if u.File != prWorkflowPath && u.File != "scripts/ci-actions-services.sh" {
			continue
		}
		n++
		if !strings.HasPrefix(u.Ref, ghcrMirrorPrefix) || !slices.ContainsFunc(list, func(e mirrorEntry) bool { return e.Ref() == u.Ref }) {
			t.Errorf("%s pulls %s; want a %s<name>:<tag>@<digest> line of %s", u.File, u.Ref, ghcrMirrorPrefix, mirrorListPath)
		}
	}
	if n < 3 {
		t.Errorf("found %d images in the PR checks, want at least postgres, redis and the kind node", n)
	}
}

// TestWoodpeckerPullsTheClusterMirrors pins that every Woodpecker step image
// is a cluster registry mirror pinned by digest, except the two that must
// come from Docker Hub: the clone (a trusted clone plugin, see
// TestCloneKeepsHistoryForManual) and mirror-ci-images (it fills the mirror).
func TestWoodpeckerPullsTheClusterMirrors(t *testing.T) {
	list := loadMirrorList(t)
	allowed := map[string]bool{
		"docker.io/woodpeckerci/plugin-git:2.12.1": true,
		mirrorStepImage(t):                         true,
	}
	n := 0
	for _, u := range ciImageUses(t) {
		if u.File != ".woodpecker.yml" || allowed[u.Ref] {
			continue
		}
		n++
		if !strings.HasPrefix(u.Ref, clusterMirrorPrefix) || !slices.ContainsFunc(list, func(e mirrorEntry) bool { return e.Ref() == u.Ref }) {
			t.Errorf(".woodpecker.yml pulls %s; want a %s<name>:<tag>@<digest> line of %s", u.Ref, clusterMirrorPrefix, mirrorListPath)
		}
	}
	if n == 0 {
		t.Error("found no mirrored step image in .woodpecker.yml")
	}
}
