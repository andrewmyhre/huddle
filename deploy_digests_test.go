package huddle

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-2444: no pull request's pipeline may change what dev or prod runs (dev
// now deploys through ArgoCD, IMM-3126; these tests keep the prod deploy step honest).
// The registry (registry.example.com:30500) is plain HTTP and takes a push from any
// pipeline, and any step may name any ServiceAccount in `woodpecker`. So the
// deploys name images by digest, recorded by the main-push build, and the
// deployers' tokens are Woodpecker secrets that only a push (dev) or manual
// (prod) event on main is given. These tests pin the repo's half; the
// secrets' event restrictions are the owner's (deploy/dev/README.md).

const (
	digestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestU = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	digestH = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	digestC = "sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	digestT = "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
)

// allSteps is every step of .woodpecker.yml, with its environment kept raw so
// a from_secret mapping is visible.
func allSteps(t *testing.T) []pipelineStep {
	t.Helper()
	var doc struct {
		Steps []pipelineStep `yaml:"steps"`
	}
	if err := yaml.Unmarshal([]byte(mustRead(t, ".woodpecker.yml")), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Steps) == 0 {
		t.Fatal("no steps parsed")
	}
	return doc.Steps
}

// TestNoStepNamesAServiceAccount: Woodpecker lets any step of any repo name
// any ServiceAccount in `woodpecker`, so a step that names one runs with
// that account's rights for whoever can add such a step, a pull request's
// pipeline included. No step may name one; deployers are reached by token.
func TestNoStepNamesAServiceAccount(t *testing.T) {
	for _, s := range allSteps(t) {
		if got := s.Backend.Kubernetes.ServiceAccountName; got != "" {
			t.Errorf("step %s names ServiceAccount %q; deployers are reached by token, never by name", s.Name, got)
		}
	}
	// The raw text too: the key may sit where the struct does not look.
	if re := regexp.MustCompile(`(?m)^\s*serviceAccountName:`); re.MatchString(mustRead(t, ".woodpecker.yml")) {
		t.Error(".woodpecker.yml still sets serviceAccountName somewhere")
	}
}

// deployerSecrets is each Woodpecker secret that holds a deployer's token,
// the one step that may read it and the exact `when:` that step must carry.
var deployerSecrets = map[string]struct {
	step string
	when []map[string]string
}{
	"huddle_go_prod_deployer_token":       {"deploy-prod", []map[string]string{{"event": "manual", "branch": "main"}}},
	"huddle_go_prod_files_deployer_token": {"deploy-prod", []map[string]string{{"event": "manual", "branch": "main"}}},
}

// TestDeployerTokensNeverReachAPullRequest pins that no step that can run on
// a pull_request event (or on any event but its own) reads a deployer's
// token, and that each token is read by exactly its one step. The repo's
// half of "no pull request can change what dev or prod runs": the secret's
// own event filter (push / manual) is the other half, set by the owner.
func TestDeployerTokensNeverReachAPullRequest(t *testing.T) {
	steps := allSteps(t)
	reads := map[string][]string{}
	for _, s := range steps {
		for name, v := range s.Environment {
			m, ok := v.(map[string]any)
			if !ok {
				continue
			}
			sec, _ := m["from_secret"].(string)
			if !strings.HasSuffix(sec, "deployer_token") {
				continue
			}
			reads[sec] = append(reads[sec], s.Name)
			want, known := deployerSecrets[sec]
			if !known {
				t.Errorf("step %s reads unknown deployer secret %s (env %s): add it to deployerSecrets with its exact when", s.Name, sec, name)
				continue
			}
			if s.Name != want.step || !reflect.DeepEqual(s.When, want.when) {
				t.Errorf("step %s (when %v) reads %s; only %s with when %v may", s.Name, s.When, sec, want.step, want.when)
			}
			// Belt and braces: no entry of its when may admit a pull request.
			if len(s.When) == 0 || slices.ContainsFunc(s.When, func(w map[string]string) bool { return w["event"] == "pull_request" || w["event"] == "" }) {
				t.Errorf("step %s reads %s but its when %v can admit a pull request", s.Name, sec, s.When)
			}
		}
	}
	for sec, want := range deployerSecrets {
		if !reflect.DeepEqual(reads[sec], []string{want.step}) {
			t.Errorf("secret %s is read by %v, want exactly [%s]", sec, reads[sec], want.step)
		}
	}
	// The legacy `secrets:` list and `from_secret` outside a step's
	// environment would bypass the check above.
	raw := mustRead(t, ".woodpecker.yml")
	if n, m := strings.Count(raw, "deployer_token"), len(regexp.MustCompile(`from_secret: \w*deployer_token`).FindAllString(raw, -1)); n < m {
		t.Errorf("miscount: %d mentions, %d from_secret reads", n, m)
	}
	if regexp.MustCompile(`(?m)^\s+secrets:`).MatchString(raw) {
		t.Error(".woodpecker.yml uses a legacy `secrets:` list; every secret must be a from_secret environment entry the check above can see")
	}
}

// TestBuildStepsRecordTheirDigests: build-api, build-ui and
// build-harness-claude each measure the digest buildkit pushed (from its own
// metadata, validated) and leave it in the workspace for publish-charts, which
// depends on all of them. The same shape build-files already has.
func TestBuildStepsRecordTheirDigests(t *testing.T) {
	deps := pipelineStepNamed(t, "publish-charts").DependsOn
	for step, file := range map[string]string{
		"build-api":            ".api-image-digest",
		"build-ui":             ".ui-image-digest",
		"build-harness-claude": ".harness-image-digest",
		"build-harness-cli":    ".harness-cli-image-digest",
	} {
		s := pipelineStepNamed(t, step)
		cmds := strings.Join(s.Commands, "\n")
		for _, w := range []string{
			"--metadata-file /tmp/image.json",
			`"containerimage.digest"`,
			`grep -Eq '^sha256:[0-9a-f]{64}$'`,
			"> " + file,
		} {
			if !strings.Contains(cmds, w) {
				t.Errorf("%s commands are missing %q", step, w)
			}
		}
		if !slices.Contains(deps, step) {
			t.Errorf("publish-charts does not depend on %s", step)
		}
	}
}

// TestDeploysNameNoTag: the deploy step renders no image by tag. A tag
// in the unauthenticated registry can be re-pushed by any pipeline.
func TestDeploysNameNoTag(t *testing.T) {
	for _, name := range []string{"deploy-prod"} {
		cmds := strings.Join(pipelineStepNamed(t, name).Commands, "\n")
		for _, never := range []string{`:$${TAG}`, `:$${CI_COMMIT_SHA}`, `s#:set-by-pipeline`, `manifests/$${TAG}`} {
			if strings.Contains(cmds, never) {
				t.Errorf("%s commands contain %q: an image named by tag", name, never)
			}
		}
	}
}

// stepScript returns the commands of a deploy step from `from` up to (not
// including) the first line that contains `until`, with Woodpecker's $$
// escape undone so sh can run it.
func stepScript(t *testing.T, step, from, until string) string {
	t.Helper()
	cmds := strings.Join(pipelineStepNamed(t, step).Commands, "\n")
	i := strings.Index(cmds, from)
	if i < 0 {
		t.Fatalf("%s has no %q", step, from)
	}
	j := strings.Index(cmds[i:], until)
	if j < 0 {
		t.Fatalf("%s has no %q after %q", step, until, from)
	}
	return strings.ReplaceAll(cmds[i:i+j], "$$", "$")
}

// runSh runs script with sh -eu in dir, with env, and returns the combined
// output and exit code.
func runSh(t *testing.T, dir string, env []string, script string) (string, int) {
	t.Helper()
	cmd := exec.Command("sh", "-eu", "-c", script)
	cmd.Dir = dir
	cmd.Env = env
	b, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return string(b), 0
	case errors.As(err, &ee):
		return string(b), ee.ExitCode()
	}
	t.Fatal(err)
	return "", 0
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// renderedOut finds the OUT directory a script printed as "OUT=<dir>".
func renderedOut(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if d, ok := strings.CutPrefix(l, "OUT="); ok {
			return d
		}
	}
	return ""
}

// TestDeployProdReadsTheRecordedDigests runs deploy-prod's read of the
// record, its build selection, its checkout, its registry check and its
// render against a fake kubectl and curl, in a scratch repository whose
// history is base, recorded (what dev runs) and newer (the run's commit,
// whose build has not reached dev). Prod deploys the recorded commit and
// digests (IMM-2827), renders that commit's manifests rather than the run's,
// checks the registry for the digests (not a tag), and refuses a record that
// is missing, not an ancestor of the run's commit, or malformed, before
// anything is applied. It also refuses a record older than prod's
// huddle-go/commit annotation unless DEPLOY_COMMIT names it, and a
// DEPLOY_COMMIT that is not the record.
func TestDeployProdReadsTheRecordedDigests(t *testing.T) {
	script := stepScript(t, "deploy-prod", `TRIGGER="$${CI_COMMIT_SHA}"`, `kubectl -n "$${NAMESPACE}" apply -f "$${OUT}/api.yaml"`) + "\necho OUT=$OUT\n"
	type sc struct {
		name       string
		rec        string // the recorded commit: "base", "recorded", "newer", "foreign" or a literal
		trigger    string // the run's commit, "newer" when empty
		digests    string // what follows the commit in the record; the three valid digests when empty
		registry   string // curl's code; "" means 200
		cmFails    bool
		deployed   string // prod's huddle-go/commit annotation: a commit name, a literal, "" (none), "notfound" or "error"
		deployWant string // the DEPLOY_COMMIT manual variable: a commit name, a literal or ""
		shallow    bool   // run in a depth-1 clone of the repository
		wantExit   int
		wantMsg    string
		wantMarker bool   // the rendered ui.yaml is the run's commit's, not an older one
		noTypes    bool   // the record is the four old fields: no catalog images
		cli        string // the record's cli field (IMM-3086): the valid digest when empty, "-" for none
	}
	all := digestA + " " + digestU + " " + digestH
	prodList := "ops=registry.example.com:30500/huddle-go-harness-ops@" + digestT
	for _, c := range []sc{
		{name: "the record is the run's commit", rec: "newer", wantMsg: "0 commits behind", wantMarker: true},
		{name: "the record is older than the run's commit", rec: "recorded", wantMsg: "1 commit(s) behind the run's commit"},
		// F1: prod never moves back to an older build unless DEPLOY_COMMIT asks.
		{name: "backwards from what prod runs is refused", rec: "recorded", deployed: "newer", wantExit: 1, wantMsg: "refusing to move prod backwards"},
		{name: "backwards two commits is refused", rec: "base", deployed: "newer", wantExit: 1, wantMsg: "2 commit(s) older than"},
		{name: "backwards is allowed with DEPLOY_COMMIT", rec: "recorded", deployed: "newer", deployWant: "recorded", wantMsg: "rolling prod back 1 commit(s)"},
		{name: "DEPLOY_COMMIT that is not the record is refused", rec: "recorded", deployWant: "newer", wantExit: 1, wantMsg: "DEPLOY_COMMIT is "},
		{name: "DEPLOY_COMMIT that is not a commit id is refused", rec: "recorded", deployWant: "main", wantExit: 1, wantMsg: "DEPLOY_COMMIT=main is not a full"},
		{name: "DEPLOY_COMMIT equal to a forward record deploys", rec: "newer", deployed: "recorded", deployWant: "newer", wantMsg: "0 commits behind", wantMarker: true},
		{name: "a missing annotation has no backwards check", rec: "recorded", deployed: "", wantMsg: "no backwards check"},
		{name: "no prod Deployment yet has no backwards check", rec: "recorded", deployed: "notfound", wantMsg: "no backwards check"},
		{name: "prod's deployed commit cannot be read", rec: "recorded", deployed: "error", wantExit: 1, wantMsg: "reading prod's deployed commit failed"},
		{name: "forward from what prod runs deploys", rec: "newer", deployed: "base", wantMsg: "0 commits behind", wantMarker: true},
		{name: "prod already runs the record", rec: "recorded", deployed: "recorded", wantMsg: "prod already runs"},
		{name: "a shallow clone is refused as shallow", rec: "recorded", shallow: true, wantExit: 1, wantMsg: "the clone is shallow"},
		{name: "the record is two commits behind", rec: "base", wantMsg: "2 commit(s) behind the run's commit"},
		{name: "nothing recorded yet", rec: "", digests: "  ", wantExit: 1, wantMsg: "no build has reached dev yet"},
		{name: "the record cannot be read", cmFails: true, wantExit: 1},
		{name: "the record is not an ancestor", rec: "foreign", wantExit: 1, wantMsg: "is not an ancestor of"},
		{name: "the record is newer than the run's commit", rec: "newer", trigger: "recorded", wantExit: 1, wantMsg: "is not an ancestor of"},
		{name: "the record names a commit the clone lacks", rec: strings.Repeat("e", 40), wantExit: 1, wantMsg: "is not in the history of"},
		{name: "the record names a tag", rec: "latest", wantExit: 1, wantMsg: "not a full commit id"},
		{name: "a missing digest", rec: "recorded", digests: digestA + " " + digestU, wantExit: 1, wantMsg: "invalid digest"},
		{name: "a tag in the record", rec: "recorded", digests: "latest " + digestU + " " + digestH, wantExit: 1, wantMsg: "invalid digest"},
		{name: "a record from before the harness cli image", rec: "recorded", cli: "-", wantMsg: "1 commit(s) behind"},
		{name: "a tag as the cli digest", rec: "recorded", cli: "latest", wantExit: 1, wantMsg: "invalid digest"},
		{name: "a valid cli digest followed by a newline and junk", rec: "recorded", cli: digestC + "\njunk", wantExit: 1, wantMsg: "invalid digest"},
		{name: "image gone from the registry", rec: "recorded", registry: "404", wantExit: 1, wantMsg: "returned 404"},
		// IMM-3053: the catalog images dev built ride in the record's fifth field.
		{name: "a record from before catalog images has none", rec: "newer", digests: all, wantMsg: "0 commits behind", wantMarker: true, noTypes: true},
		{name: "a malformed type list", rec: "recorded", digests: all + " ops=evil/x:latest", wantExit: 1, wantMsg: "the recorded list is malformed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			work, bin := t.TempDir(), t.TempDir()
			git := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = work
				cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
				b, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, b)
				}
				return strings.TrimSpace(string(b))
			}
			git("init", "-q", "-b", "main")
			for _, f := range []string{"api.yaml", "ui.yaml", "ingress.yaml"} {
				writeFile(t, filepath.Join(work, "deploy/prod", f), mustRead(t, "deploy/prod/"+f), 0o644)
			}
			writeFile(t, filepath.Join(work, "scripts/prod-select-build.sh"), mustRead(t, "scripts/prod-select-build.sh"), 0o755)
			git("add", "-A")
			git("commit", "-q", "-m", "base")
			commits := map[string]string{"base": git("rev-parse", "HEAD")}
			writeFile(t, filepath.Join(work, "README"), "recorded\n", 0o644)
			git("add", "-A")
			git("commit", "-q", "-m", "recorded build (#1)")
			commits["recorded"] = git("rev-parse", "HEAD")
			// The run's commit changes a prod manifest: a render from it
			// instead of the recorded commit carries the marker.
			ui := mustRead(t, "deploy/prod/ui.yaml")
			writeFile(t, filepath.Join(work, "deploy/prod/ui.yaml"), "# newer-commit-marker\n"+ui, 0o644)
			git("commit", "-q", "-am", "newer, still building (#2)")
			commits["newer"] = git("rev-parse", "HEAD")
			git("checkout", "-q", "-b", "side", commits["base"])
			writeFile(t, filepath.Join(work, "README"), "foreign\n", 0o644)
			git("add", "-A")
			git("commit", "-q", "-m", "foreign")
			commits["foreign"] = git("rev-parse", "HEAD")
			git("checkout", "-q", "main")

			rec := c.rec
			if sha, ok := commits[rec]; ok {
				rec = sha
			}
			trigger := commits["newer"]
			if c.trigger != "" {
				trigger = commits[c.trigger]
			}
			digests := c.digests
			if digests == "" {
				digests = all + " " + prodList
			}
			cli := c.cli
			if cli == "" {
				cli = digestC
			} else if cli == "-" {
				cli = ""
			}
			deployed := c.deployed
			if sha, ok := commits[deployed]; ok {
				deployed = sha
			}
			deployWant := c.deployWant
			if sha, ok := commits[deployWant]; ok {
				deployWant = sha
			}
			run := work
			if c.shallow {
				run = filepath.Join(t.TempDir(), "shallow")
				git("clone", "-q", "--depth", "1", "--branch", "main", "file://"+work, run)
			}
			writeFile(t, filepath.Join(bin, "kubectl"), `#!/bin/sh
echo "kubectl $*" >> "$CALLS"
case "$*" in
  *"get configmap huddle-go-image-digests -o jsonpath={.data.cli}"*) [ -n "$CM_FAILS" ] && exit 1; printf '%s' "$CLI" ;;
  *"get configmap huddle-go-image-digests"*) [ -n "$CM_FAILS" ] && exit 1; printf '%s' "$CM" ;;
  *"-n huddle-go-prod get deployment huddle-go-api -o jsonpath={.metadata.annotations.huddle-go/commit}"*)
    case "$DEPLOYED" in
      notfound) echo 'Error from server (NotFound): deployments.apps "huddle-go-api" not found' >&2; exit 1 ;;
      error) echo 'Error from server (Forbidden): deployments.apps "huddle-go-api" is forbidden' >&2; exit 1 ;;
      *) printf '%s' "$DEPLOYED" ;;
    esac ;;
  *) exit 2 ;;
esac
`, 0o755)
			writeFile(t, filepath.Join(bin, "curl"), "#!/bin/sh\nfor a; do last=$a; done\necho \"$last\" >> \"$CALLS.curl\"\nprintf '%s' \"$REGISTRY_CODE\"\n", 0o755)
			calls := filepath.Join(bin, "calls")
			reg := c.registry
			if reg == "" {
				reg = "200"
			}
			cmFails := ""
			if c.cmFails {
				cmFails = "yes"
			}
			env := []string{
				"PATH=" + bin + ":" + os.Getenv("PATH"), "CALLS=" + calls, "CI_COMMIT_SHA=" + trigger, "REGISTRY=registry.example.com:30500",
				"NAMESPACE=huddle-go-prod", "DIGESTS_NAMESPACE=huddle-go-dev", "CM=" + rec + " " + digests, "CM_FAILS=" + cmFails, "CLI=" + cli, "REGISTRY_CODE=" + reg,
				"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "DEPLOYED=" + deployed,
			}
			env = append(env, stageRenderer(t, t.TempDir())...)
			if deployWant != "" {
				env = append(env, "DEPLOY_COMMIT="+deployWant)
			}
			out, code := runSh(t, run, env, script)
			if code != c.wantExit || !strings.Contains(out, c.wantMsg) {
				t.Fatalf("exit %d, want %d, output containing %q:\n%s", code, c.wantExit, c.wantMsg, out)
			}
			if got := mustRead(t, calls); !strings.Contains(got, "kubectl -n huddle-go-dev get configmap huddle-go-image-digests") {
				t.Errorf("the record was not read from huddle-go-dev: %s", got)
			}
			if c.wantExit != 0 {
				if strings.Contains(out, "OUT=") {
					t.Errorf("the script went on to the apply after failing:\n%s", out)
				}
				return
			}
			if !strings.Contains(out, "build: deploying "+rec+" (") {
				t.Errorf("the log does not name the recorded commit %s:\n%s", rec, out)
			}
			if head := git("rev-parse", "HEAD"); head != rec {
				t.Errorf("the checkout is at %s, want the recorded %s", head, rec)
			}
			curls := mustRead(t, calls+".curl")
			if c.noTypes {
				if api := mustRead(t, filepath.Join(renderedOut(out), "api.yaml")); !strings.Contains(api, `HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES, value: ""`) {
					t.Errorf("a record with no catalog images must render an empty list:\n%s", api)
				}
			} else {
				if w := "/v2/huddle-go-harness-ops/manifests/" + digestT; !strings.Contains(curls, w) {
					t.Errorf("the registry was not asked about the catalog image %s:\n%s", w, curls)
				}
				if api := mustRead(t, filepath.Join(renderedOut(out), "api.yaml")); !strings.Contains(api, `HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES, value: "`+prodList+`"`) {
					t.Errorf("rendered api.yaml does not carry the recorded catalog images:\n%s", api)
				}
			}
			noCLI := c.cli == "-"
			wantImgs := []string{"/v2/huddle-go-api/manifests/" + digestA, "/v2/huddle-go-ui/manifests/" + digestU, "/v2/huddle-go-harness-claude/manifests/" + digestH}
			if !noCLI {
				wantImgs = append(wantImgs, "/v2/huddle-go-harness-cli/manifests/"+digestC)
			}
			for _, w := range wantImgs {
				if !strings.Contains(curls, w) {
					t.Errorf("the registry was not asked about %s:\n%s", w, curls)
				}
			}
			if noCLI && strings.Contains(curls, "huddle-go-harness-cli") {
				t.Errorf("a record with no cli image must not ask the registry about it:\n%s", curls)
			}
			if strings.Contains(curls, rec) || strings.Contains(curls, trigger) {
				t.Errorf("the registry was asked about a commit tag:\n%s", curls)
			}
			dir := renderedOut(out)
			api, ui := mustRead(t, filepath.Join(dir, "api.yaml")), mustRead(t, filepath.Join(dir, "ui.yaml"))
			if !strings.Contains(api, "huddle-go-api@"+digestA) || !strings.Contains(api, "huddle-go-harness-claude@"+digestH) || (!noCLI && !strings.Contains(api, "huddle-go-harness-cli@"+digestC)) || !strings.Contains(ui, "huddle-go-ui@"+digestU) {
				t.Errorf("rendered manifests do not name the recorded digests:\n%s\n%s", api, ui)
			}
			if strings.Contains(api+ui, "set-by-pipeline") {
				t.Error("a placeholder survived the render")
			}
			if noCLI && strings.Contains(api, "HARNESS_CLI_IMAGE") {
				t.Errorf("a record with no cli image must render no cli setting:\n%s", api)
			}
			if got := strings.Contains(ui, "newer-commit-marker"); got != c.wantMarker {
				t.Errorf("rendered ui.yaml has the run's commit's marker = %v, want %v: the manifests must come from the recorded commit", got, c.wantMarker)
			}
		})
	}
}
