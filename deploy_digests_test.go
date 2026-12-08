package huddle

import (
	"encoding/json"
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

// IMM-2444: no pull request's pipeline may change what dev or prod runs.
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
	// digestP is a catalog type's digest in the last recorded dev deploy.
	digestP = "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	// typeList is a type=reference list as deploy-dev records it (IMM-3053).
	typeList = "coding=registry.example.com:30500/huddle-go-harness-coding@" + digestT + ",ops=registry.example.com:30500/huddle-go-harness-ops@" + digestT
	// devTypeList is what deploy-dev resolves from the fake registry when
	// every catalog type's :main answers with digestT (IMM-3091).
	devTypeList = "browser=registry.example.com:30500/huddle-go-harness-browser@" + digestT +
		",coding=registry.example.com:30500/huddle-go-harness-coding@" + digestT +
		",media=registry.example.com:30500/huddle-go-harness-media@" + digestT +
		",ops=registry.example.com:30500/huddle-go-harness-ops@" + digestT
	commit1 = "0123456789abcdef0123456789abcdef01234567"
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
	"huddle_go_deployer_token":            {"deploy-dev", []map[string]string{{"event": "push", "branch": "main"}}},
	"huddle_go_files_deployer_token":      {"deploy-dev", []map[string]string{{"event": "push", "branch": "main"}}},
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
// metadata, validated) and leave it in the workspace for deploy-dev, which
// depends on all three. The same shape build-files already has.
func TestBuildStepsRecordTheirDigests(t *testing.T) {
	deps := pipelineStepNamed(t, "deploy-dev").DependsOn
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
			t.Errorf("deploy-dev does not depend on %s", step)
		}
	}
}

// TestDeploysNameNoTag: neither deploy step renders an image by tag. A tag
// in the unauthenticated registry can be re-pushed by any pipeline.
func TestDeploysNameNoTag(t *testing.T) {
	for _, name := range []string{"deploy-dev", "deploy-prod"} {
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

// fakeRegistry stages a fake curl on a new PATH directory that answers
// deploy-dev's manifest requests (IMM-3091) as the registry would: for
// huddle-go-harness-<type>, the digest FAKE_TYPES gives the type
// (space-separated type=digest), else 404. FAKE_NO_HEAD_DIGEST=yes makes a
// HEAD answer 200 with no digest header, so the step must fall back to a
// GET. Every call is logged to CURL_CALLS as "HEAD|GET <url> <accept>".
//
// It also stages a fake kubectl for deploy-dev's read of the recorded
// `types` (the fallback for a type whose :main does not resolve): it prints
// FAKE_PREV_TYPES, or fails like a missing ConfigMap when
// FAKE_KUBECTL_FAIL=yes, and logs its arguments to CURL_CALLS.kubectl.
func fakeRegistry(t *testing.T) (bin, calls string) {
	t.Helper()
	bin = t.TempDir()
	calls = filepath.Join(bin, "curl-calls")
	writeFile(t, filepath.Join(bin, "kubectl"), `#!/bin/sh
echo "kubectl $*" >> "$CURL_CALLS.kubectl"
if [ "${FAKE_KUBECTL_FAIL:-}" = yes ]; then
  echo 'Error from server (NotFound): configmaps "huddle-go-image-digests" not found' >&2; exit 1
fi
printf '%s' "${FAKE_PREV_TYPES:-}"
`, 0o755)
	writeFile(t, filepath.Join(bin, "curl"), `#!/bin/sh
D=; URL=; M=GET; ACC=
while [ $# -gt 0 ]; do
  case "$1" in
    -D) D=$2; shift ;;
    -H) ACC=$2; shift ;;
    -I) M=HEAD ;;
    http://*) URL=$1 ;;
  esac
  shift
done
echo "$M $URL $ACC" >> "$CURL_CALLS"
T=${URL#*/v2/huddle-go-harness-}
T=${T%%/*}
V=
for P in $FAKE_TYPES; do
  case "$P" in "$T="*) V=${P#*=} ;; esac
done
if [ -z "$V" ]; then
  printf 'HTTP/1.1 404 Not Found\r\n\r\n' > "$D"; printf 404; exit 0
fi
if [ "$M" = HEAD ] && [ "${FAKE_NO_HEAD_DIGEST:-}" = yes ]; then
  printf 'HTTP/1.1 200 OK\r\n\r\n' > "$D"; printf 200; exit 0
fi
printf 'HTTP/1.1 200 OK\r\ndocker-content-digest: %s\r\n\r\n' "$V" > "$D"
printf 200
`, 0o755)
	return bin, calls
}

// allTypesAt is FAKE_TYPES with every catalog type at digest d.
func allTypesAt(d string) string {
	return "browser=" + d + " coding=" + d + " media=" + d + " ops=" + d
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

// TestDeployDevRendersTheBuiltDigests runs deploy-dev's digest read and
// render against a checkout and the three digest files the build steps
// leave: the applied copies name the digests, never a tag or a placeholder,
// and any missing or malformed digest stops the step before anything is
// applied.
func TestDeployDevRendersTheBuiltDigests(t *testing.T) {
	script := stepScript(t, "deploy-dev", `TAG="$${CI_COMMIT_SHA}"`, `kubectl -n "$${NAMESPACE}" apply -f "$${OUT}/api.yaml"`) + "\necho OUT=$OUT\n"
	type sc struct {
		name           string
		api, ui, har   string // file bodies; "-" means the file is absent
		cli            string // the harness CLI digest file body (IMM-3086), same convention
		wantExit       int
		wantErrContain string
	}
	good := func(n string, a, u, h string, exit int, msg string) sc { return sc{n, a, u, h, digestC, exit, msg} }
	for _, c := range []sc{
		good("all three present", digestA, digestU, digestH, 0, ""),
		good("api digest missing", "-", digestU, digestH, 1, "build step left no valid image digest"),
		good("ui digest missing", digestA, "-", digestH, 1, "build step left no valid image digest"),
		good("harness digest missing", digestA, digestU, "-", 1, "build step left no valid image digest"),
		{"cli digest missing", digestA, digestU, digestH, "-", 1, "build step left no valid image digest"},
		{"cli digest a tag", digestA, digestU, digestH, "latest", 1, "build step left no valid image digest"},
		{"cli digest an injected line", digestA, digestU, digestH, digestC + "\n" + digestC, 1, "build step left no valid image digest"},
		// IMM-3091: the catalog images get the harness injected (IMM-3112), so an empty or
		// short CLI digest must stop the deploy too.
		{"cli digest empty", digestA, digestU, digestH, "", 1, "build step left no valid image digest (empty)"},
		{"cli digest short", digestA, digestU, digestH, "sha256:" + strings.Repeat("e", 63), 1, "build step left no valid image digest"},
		{"cli digest upper-case hex", digestA, digestU, digestH, "sha256:" + strings.Repeat("E", 64), 1, "build step left no valid image digest"},
		good("a tag, not a digest", "latest", digestU, digestH, 1, "build step left no valid image digest"),
		good("a short digest", "sha256:abc", digestU, digestH, 1, "build step left no valid image digest"),
		good("uppercase hex", "sha256:"+strings.Repeat("A", 64), digestU, digestH, 1, "build step left no valid image digest"),
		good("an injected line", digestA+"\nsha256:"+strings.Repeat("d", 64), digestU, digestH, 1, "build step left no valid image digest"),
	} {
		t.Run(c.name, func(t *testing.T) {
			work := t.TempDir()
			for _, f := range []string{"api.yaml", "ui.yaml", "ingress.yaml"} {
				writeFile(t, filepath.Join(work, "deploy/dev", f), mustRead(t, "deploy/dev/"+f), 0o644)
			}
			for file, body := range map[string]string{".api-image-digest": c.api, ".ui-image-digest": c.ui, ".harness-image-digest": c.har, ".harness-cli-image-digest": c.cli} {
				if body != "-" {
					writeFile(t, filepath.Join(work, file), body+"\n", 0o644)
				}
			}
			bin, calls := fakeRegistry(t)
			env := append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "CI_COMMIT_SHA=" + commit1, "REGISTRY=registry.example.com:30500", "NAMESPACE=huddle-go-dev",
				"CURL_CALLS=" + calls, "FAKE_TYPES=" + allTypesAt(digestT)}, stageRenderer(t, work)...)
			out, code := runSh(t, work, env, script)
			if code != c.wantExit || !strings.Contains(out, c.wantErrContain) {
				t.Fatalf("exit %d, want %d, output containing %q:\n%s", code, c.wantExit, c.wantErrContain, out)
			}
			if c.wantExit != 0 {
				if strings.Contains(out, "OUT=") {
					t.Errorf("the script went on to the apply after failing:\n%s", out)
				}
				return
			}
			dir := renderedOut(out)
			api := mustRead(t, filepath.Join(dir, "api.yaml"))
			ui := mustRead(t, filepath.Join(dir, "ui.yaml"))
			for _, w := range []string{
				"image: registry.example.com:30500/huddle-go-api@" + digestA,
				`"registry.example.com:30500/huddle-go-harness-claude@` + digestH + `"`,
				`HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE, value: "registry.example.com:30500/huddle-go-harness-cli@` + digestC + `"`,
				`HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES, value: "` + devTypeList + `"`,
			} {
				if !strings.Contains(api, w) {
					t.Errorf("rendered api.yaml lacks %q", w)
				}
			}
			if !strings.Contains(ui, "image: registry.example.com:30500/huddle-go-ui@"+digestU) {
				t.Errorf("rendered ui.yaml lacks the ui digest")
			}
			for _, f := range []string{api, ui} {
				if strings.Contains(f, "set-by-pipeline") || strings.Contains(f, commit1) {
					t.Errorf("a rendered manifest still holds a placeholder or the commit tag")
				}
			}
		})
	}
}

// TestDeployDevRendersTheTypeImages (IMM-3053, IMM-3091): deploy-dev asks
// the registry for each catalog type's huddle-go-harness-<type>:main, by HEAD
// on the v2 manifest with the OCI and Docker manifest Accept types, and
// renders the Docker-Content-Digest it answers as a type=reference list into
// api.yaml. Any type that does not resolve to sha256 plus 64 hex stops the
// step before anything is applied.
func TestDeployDevRendersTheTypeImages(t *testing.T) {
	script := stepScript(t, "deploy-dev", `TAG="$${CI_COMMIT_SHA}"`, `kubectl -n "$${NAMESPACE}" apply -f "$${OUT}/api.yaml"`) + "\necho OUT=$OUT\n"
	only := func(drop string) string {
		var ps []string
		for _, ty := range []string{"browser", "coding", "media", "ops"} {
			if ty != drop {
				ps = append(ps, ty+"="+digestT)
			}
		}
		return strings.Join(ps, " ")
	}
	const reg = "registry.example.com:30500/huddle-go-harness-"
	// prev is a recorded `types` value (the fallback) with media at digestP.
	prev := "coding=" + reg + "coding@" + digestT + ",media=" + reg + "media@" + digestP + ",ops=" + reg + "ops@" + digestT
	withMediaAt := func(ref string) string {
		return "browser=" + reg + "browser@" + digestT + ",coding=" + reg + "coding@" + digestT + ",media=" + ref + ",ops=" + reg + "ops@" + digestT
	}
	for name, c := range map[string]struct {
		types    string // FAKE_TYPES
		noHead   bool   // HEAD answers without a digest
		prev     string // FAKE_PREV_TYPES, the recorded types
		noRecord bool   // kubectl cannot read the record
		ok       bool
		want     string // the rendered list; devTypeList when empty
		wantWarn string // a warning the output must carry
		wantFail string // the type named in the failure
	}{
		"every type resolves":                     {types: allTypesAt(digestT), prev: prev, ok: true},
		"HEAD has no digest, GET has":             {types: allTypesAt(digestT), noHead: true, ok: true},
		"every type resolves, no record readable": {types: allTypesAt(digestT), noRecord: true, ok: true},
		"one type is missing, recorded entry kept": {types: only("media"), prev: prev, ok: true,
			want: withMediaAt(reg + "media@" + digestP), wantWarn: "warning: registry.example.com:30500/huddle-go-harness-media:main did not resolve"},
		"one type is a short digest, recorded entry kept": {types: only("media") + " media=sha256:abc", prev: prev, ok: true,
			want: withMediaAt(reg + "media@" + digestP), wantWarn: "keeping the last recorded media="},
		"one type is missing, no record":          {types: only("media"), wantFail: "huddle-go-harness-media:main did not resolve"},
		"one type is missing, record unreadable":  {types: only("media"), noRecord: true, wantFail: "no valid entry for media"},
		"one type is missing, not in the record":  {types: only("browser"), prev: prev, wantFail: "no valid entry for browser"},
		"recorded entry has a short digest":       {types: only("media"), prev: "media=" + reg + "media@sha256:abc", wantFail: "no valid entry for media"},
		"recorded entry names another repository": {types: only("media"), prev: "media=" + reg + "ops@" + digestP, wantFail: "no valid entry for media"},
		"recorded entry names another registry":   {types: only("media"), prev: "media=evil.example.com/huddle-go-harness-media@" + digestP, wantFail: "no valid entry for media"},
		"no type is pushed":                       {types: "", wantFail: "huddle-go-harness-browser:main did not resolve"},
		"no type is pushed, all recorded":         {types: "", prev: "browser=" + reg + "browser@" + digestT + "," + prev, ok: true, want: withMediaAt(reg + "media@" + digestP)},
		"a short digest":                          {types: only("ops") + " ops=sha256:abc", wantFail: "huddle-go-harness-ops:main did not resolve"},
		"upper-case hex":                          {types: only("ops") + " ops=sha256:" + strings.Repeat("D", 64), wantFail: "huddle-go-harness-ops:main did not resolve"},
		"another algorithm":                       {types: only("ops") + " ops=sha512:" + strings.Repeat("d", 64), wantFail: "huddle-go-harness-ops:main did not resolve"},
	} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			for _, f := range []string{"api.yaml", "ui.yaml", "ingress.yaml"} {
				writeFile(t, filepath.Join(work, "deploy/dev", f), mustRead(t, "deploy/dev/"+f), 0o644)
			}
			for file, body := range map[string]string{".api-image-digest": digestA, ".ui-image-digest": digestU, ".harness-image-digest": digestH, ".harness-cli-image-digest": digestC} {
				writeFile(t, filepath.Join(work, file), body+"\n", 0o644)
			}
			bin, calls := fakeRegistry(t)
			noHead := ""
			if c.noHead {
				noHead = "yes"
			}
			env := append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "CI_COMMIT_SHA=" + commit1, "REGISTRY=registry.example.com:30500", "NAMESPACE=huddle-go-dev",
				"CURL_CALLS=" + calls, "FAKE_TYPES=" + c.types, "FAKE_NO_HEAD_DIGEST=" + noHead, "FAKE_PREV_TYPES=" + c.prev}, stageRenderer(t, work)...)
			if c.noRecord {
				env = append(env, "FAKE_KUBECTL_FAIL=yes")
			}
			out, code := runSh(t, work, env, script)
			if !strings.Contains(out, c.wantWarn) {
				t.Errorf("output lacks the warning %q:\n%s", c.wantWarn, out)
			}
			if kc := mustRead(t, calls+".kubectl"); !strings.Contains(kc, "kubectl -n huddle-go-dev get configmap huddle-go-image-digests -o jsonpath={.data.types}") {
				t.Errorf("deploy-dev did not read the recorded types: %q", kc)
			}
			if !c.ok {
				if code != 1 || !strings.Contains(out, c.wantFail) || strings.Contains(out, "OUT=") {
					t.Fatalf("exit %d, want 1 with %q and no apply:\n%s", code, c.wantFail, out)
				}
				return
			}
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			want := c.want
			if want == "" {
				want = devTypeList
			}
			if api := mustRead(t, filepath.Join(renderedOut(out), "api.yaml")); !strings.Contains(api, `HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES, value: "`+want+`"`) || strings.Contains(api, "types-set-by-pipeline") {
				t.Errorf("rendered api.yaml does not carry the list:\n%s", api)
			}
			log := mustRead(t, calls)
			for _, ty := range []string{"browser", "coding", "media", "ops"} {
				if !strings.Contains(log, "HEAD http://registry.example.com:30500/v2/huddle-go-harness-"+ty+"/manifests/main ") {
					t.Errorf("no HEAD of %s:main:\n%s", ty, log)
				}
				// A GET only when HEAD gives no digest: the fake has none on
				// HEAD with noHead, and none at all for a type it does not hold.
				wantGet := c.noHead || !strings.Contains(" "+c.types, " "+ty+"=")
				if got := strings.Contains(log, "GET http://registry.example.com:30500/v2/huddle-go-harness-"+ty+"/manifests/main "); got != wantGet {
					t.Errorf("GET of %s:main = %v, want %v (only when HEAD gives no digest):\n%s", ty, got, wantGet, log)
				}
			}
			for _, a := range []string{"application/vnd.oci.image.index.v1+json", "application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json", "application/vnd.docker.distribution.manifest.v2+json"} {
				if strings.Count(log, a) != strings.Count(log, "\n") {
					t.Errorf("not every manifest request accepts %s:\n%s", a, log)
				}
			}
		})
	}
}

// TestDeployDevRecordsTheDigests runs the record line against a fake
// kubectl: one merge patch of exactly the ConfigMap prod reads, the JSON of
// which parses to the commit and the three digests, after (never before) the
// smoke checks.
func TestDeployDevRecordsTheDigests(t *testing.T) {
	cmds := strings.Join(pipelineStepNamed(t, "deploy-dev").Commands, "\n")
	if s, r := strings.Index(cmds, `"smoke: GET`), strings.Index(cmds, "patch configmap huddle-go-image-digests"); s < 0 || r < s {
		t.Errorf("the record at %d must come after the smoke checks at %d", r, s)
	}
	script := stepScript(t, "deploy-dev", `kubectl -n "$${NAMESPACE}" patch configmap`, `# The files broker (IMM-2423)`)
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	writeFile(t, filepath.Join(bin, "kubectl"), "#!/bin/sh\nfor a; do printf '%s\\n' \"$a\"; done > \"$CALLS\"\n", 0o755)
	out, code := runSh(t, t.TempDir(), []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"), "CALLS=" + calls, "NAMESPACE=huddle-go-dev", "TAG=" + commit1,
		"API_DIGEST=" + digestA, "UI_DIGEST=" + digestU, "HARNESS_DIGEST=" + digestH, "CLI_DIGEST=" + digestC, "TYPE_IMAGES=" + typeList,
	}, script)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	args := strings.Split(strings.TrimSpace(mustRead(t, calls)), "\n")
	want := []string{"-n", "huddle-go-dev", "patch", "configmap", "huddle-go-image-digests", "--type", "merge", "-p"}
	if len(args) != len(want)+1 || !reflect.DeepEqual(args[:len(want)], want) {
		t.Fatalf("kubectl args = %q, want %q then the patch", args, want)
	}
	var patch struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(args[len(want)]), &patch); err != nil {
		t.Fatalf("the patch is not JSON: %v\n%s", err, args[len(want)])
	}
	if w := map[string]string{"commit": commit1, "api": digestA, "ui": digestU, "harness": digestH, "cli": digestC, "types": typeList}; !reflect.DeepEqual(patch.Data, w) {
		t.Errorf("patch data = %v, want %v", patch.Data, w)
	}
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

// TestDevDigestRecordRBAC pins deploy/dev/image-digests.yaml: the empty
// ConfigMap (no data committed), a Role letting the dev deployer get and
// patch only it, and a Role letting only the prod deployer get only it. No
// create, no delete, no other object.
func TestDevDigestRecordRBAC(t *testing.T) {
	type obj struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
		Data    map[string]any `yaml:"data"`
		Rules   []rbacRule     `yaml:"rules"`
		RoleRef struct {
			Kind string `yaml:"kind"`
			Name string `yaml:"name"`
		} `yaml:"roleRef"`
		Subjects []struct {
			Kind      string `yaml:"kind"`
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"subjects"`
	}
	var docs []obj
	for _, d := range decodeAll(t, "deploy/dev/image-digests.yaml") {
		b, _ := yaml.Marshal(d)
		var o obj
		if err := yaml.Unmarshal(b, &o); err != nil {
			t.Fatal(err)
		}
		docs = append(docs, o)
	}
	var kinds []string
	for _, d := range docs {
		kinds = append(kinds, d.Kind)
		if d.Metadata.Namespace != "huddle-go-dev" {
			t.Errorf("%s %s is in %q, want huddle-go-dev", d.Kind, d.Metadata.Name, d.Metadata.Namespace)
		}
	}
	if want := []string{"ConfigMap", "Role", "RoleBinding", "Role", "RoleBinding"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	if docs[0].Metadata.Name != "huddle-go-image-digests" || len(docs[0].Data) != 0 {
		t.Errorf("ConfigMap = %+v, want huddle-go-image-digests with no committed data", docs[0])
	}
	for i, c := range []struct {
		role      string
		verbs     []string
		subject   string
		subjectNS string
	}{
		{"huddle-go-image-digests-writer", []string{"get", "patch"}, "huddle-go-deployer", "huddle-go-dev"},
		{"huddle-go-image-digests-reader", []string{"get"}, "huddle-go-prod-deployer", "huddle-go-prod"},
	} {
		role, bind := docs[1+2*i], docs[2+2*i]
		wantRules := []rbacRule{{APIGroups: []string{""}, Resources: []string{"configmaps"}, ResourceNames: []string{"huddle-go-image-digests"}, Verbs: c.verbs}}
		if role.Metadata.Name != c.role || !reflect.DeepEqual(role.Rules, wantRules) {
			t.Errorf("Role %s rules = %+v, want exactly %+v", role.Metadata.Name, role.Rules, wantRules)
		}
		if bind.Metadata.Name != c.role || bind.RoleRef.Kind != "Role" || bind.RoleRef.Name != c.role || len(bind.Subjects) != 1 ||
			bind.Subjects[0].Kind != "ServiceAccount" || bind.Subjects[0].Name != c.subject || bind.Subjects[0].Namespace != c.subjectNS {
			t.Errorf("RoleBinding %s = %+v, want Role %s for ServiceAccount %s/%s only", bind.Metadata.Name, bind, c.role, c.subjectNS, c.subject)
		}
	}
}

// TestOldNameableDeployerIsGone: no manifest binds a ServiceAccount in
// `woodpecker` named huddle-go-deployer, the account a pull request's step
// could name. (The cluster object is deleted by the runbook; the guard
// policy refuses its pods meanwhile.)
func TestOldNameableDeployerIsGone(t *testing.T) {
	files, err := filepath.Glob("deploy/*/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob: %v, %d files", err, len(files))
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "-sealed.yaml") {
			continue
		}
		for _, d := range decodeAll(t, f) {
			m, _ := d.(map[string]any)
			checked++
			md, _ := m["metadata"].(map[string]any)
			if m["kind"] == "ServiceAccount" && md["namespace"] == "woodpecker" {
				t.Errorf("%s defines ServiceAccount %v in woodpecker, which any step can name", f, md["name"])
			}
			subs, _ := m["subjects"].([]any)
			for _, s := range subs {
				if sm, _ := s.(map[string]any); sm["namespace"] == "woodpecker" && sm["kind"] == "ServiceAccount" {
					t.Errorf("%s binds woodpecker/%v, which any step can name", f, sm["name"])
				}
			}
		}
	}
	if checked < 20 {
		t.Fatalf("scanned only %d documents; the scan is vacuous", checked)
	}
}
