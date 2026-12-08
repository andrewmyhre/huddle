package huddle

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-3125: every test in this file guards the RAW path, the manifests under
// deploy/<env>/, scripts/render-deploy.sh, or what the pipeline's deploy steps
// do with them. The charts replace all of that at the cutover (IMM-3123), so
// IMM-3126 deletes this file with the raw files. A test about an object moved to
// chart_render_test.go's loader and reads `helm template` output instead.
//
// Two groups are not "deleted with the raw files" in the same way and are
// listed in the PR: the sealed-secret tests (SealedSecrets are in neither
// chart, so their files stay until homelab owns them).

// rawDir is the environment's raw manifest directory.
func (e deployEnv) rawDir() string { return "deploy/" + e.name }

// decodeRaw is decodeAll for a raw file: render-deploy.sh with the fixture,
// then every document.
func decodeRaw(t *testing.T, path string) []any {
	t.Helper()
	data, err := readManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	var docs []any
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var d any
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		docs = append(docs, d)
	}
	return docs
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// appManifests is every file deploy-dev applies, and the only ones it may:
// the namespace, RBAC, data stores and sealed secrets stay one-time admin
// applies (deploy/dev/README.md).
var appManifests = []string{"api.yaml", "ui.yaml", "ingress.yaml"}

// TestDeployDevAppliesOnlyTheAppManifests pins the apply: deploy-dev renders
// exactly the app manifests and applies exactly those rendered copies, never
// deploy/dev itself (which would apply the placeholder tag, the RBAC and the
// secrets) and never `set image` alone, which would leave env and spec
// changes off the cluster.
func TestDeployDevAppliesOnlyTheAppManifests(t *testing.T) {
	forEachEnv(t, checkDeployAppliesOnlyTheAppManifests)
}

func checkDeployAppliesOnlyTheAppManifests(t *testing.T, e deployEnv) {
	cmds := strings.Join(pipelineStepNamed(t, e.step).Commands, "\n")

	// The render (IMM-2444): each app manifest is read from the checkout
	// and written to its own temporary copy, which is what gets applied.
	// IMM-2829: the checkout's copy goes through scripts/render-deploy.sh
	// (the deploy-time placeholders) into $${SRCD}, and the digest sed reads
	// that copy into $${OUT}.
	if !strings.Contains(cmds, "render-deploy.sh") || !strings.Contains(cmds, `for F in api ui ingress; do`) ||
		!strings.Contains(cmds, `"`+e.rawDir()+`/$${F}.yaml" "$${SRCD}/$${F}.yaml"`) {
		t.Errorf("%s does not render the app manifests from %s with render-deploy.sh", e.step, e.rawDir())
	}
	for _, f := range appManifests {
		if !strings.Contains(cmds, `"$${OUT}/`+f+`"`) || !strings.Contains(cmds, `"$${SRCD}/`+f+`"`) {
			t.Errorf("%s does not take %s from the rendered copy into $${OUT}", e.step, f)
		}
	}
	var applies []string
	for _, line := range strings.Split(cmds, "\n") {
		if strings.Contains(line, "kubectl") && strings.Contains(line, " apply ") {
			applies = append(applies, strings.TrimSpace(line))
		}
	}
	// The three app manifests, the upload Ingress (IMM-2427, guarded by a
	// get; see TestDeployUploadIngressStep), then the files broker's
	// Deployment alone, in the agents namespace under the broker deployer's
	// own kubeconfig (IMM-2423): the pod's deployer has no reach there.
	want := []string{
		`kubectl -n "$${NAMESPACE}" apply -f "$${OUT}/api.yaml" -f "$${OUT}/ui.yaml" -f "$${OUT}/ingress.yaml"`,
		`kubectl -n "$${NAMESPACE}" apply -f ` + e.rawDir() + `/ingress-upload.yaml`,
		`KUBECONFIG="$${FKC}" kubectl -n "$${AGENTS_NAMESPACE}" apply -f "$${OUT}/files-broker.yaml"`,
	}
	if !reflect.DeepEqual(applies, want) {
		t.Errorf("%s apply lines = %q, want exactly %q", e.step, applies, want)
	}
	for _, never := range []string{"set image", "rbac", "policy", "namespace.yaml", "sealed", "postgres.yaml", "redis.yaml", "infra.yaml", "create deployment"} {
		if strings.Contains(cmds, never) {
			t.Errorf("%s commands contain %q", e.step, never)
		}
	}
}

// uploadIngressBlock is the part of the deploy step that handles the upload
// Ingress, from its UPLOAD= line to the fi that closes it, with Woodpecker's
// $$ escapes undone so a shell can run it.
func uploadIngressBlock(t *testing.T, e deployEnv) string {
	t.Helper()
	cmds := strings.Join(pipelineStepNamed(t, e.step).Commands, "\n")
	i := strings.Index(cmds, "UPLOAD=huddle-go-files-upload")
	if i < 0 {
		t.Fatalf("%s has no upload ingress block", e.step)
	}
	rest := cmds[i:]
	end := strings.Index(rest, "\nfi\n")
	if end < 0 {
		t.Fatalf("%s upload ingress block has no closing fi", e.step)
	}
	return strings.ReplaceAll(rest[:end+len("\nfi")], "$$", "$")
}

// TestDeployUploadIngressStep runs the step's upload Ingress block against a
// fake kubectl: an existing object is applied, a NotFound is skipped with a
// message and exit 0, and any other error fails the step. The deployer cannot
// create the object, so a deploy before the admin's one-time create must
// still pass, and a forbidden or a broken API must not be mistaken for it.
func TestDeployUploadIngressStep(t *testing.T) { forEachEnv(t, checkDeployUploadIngressStep) }

func checkDeployUploadIngressStep(t *testing.T, e deployEnv) {
	block := uploadIngressBlock(t, e)
	for _, c := range []struct {
		name     string
		getOut   string
		getExit  string
		wantExit int
		wantOut  string
		applied  bool
	}{
		{"exists", "ingress.networking.k8s.io/huddle-go-files-upload", "0", 0, "", true},
		{"not found", `Error from server (NotFound): ingresses.networking.k8s.io "huddle-go-files-upload" not found`, "1", 0, "does not exist yet, skipped", false},
		{"forbidden", `Error from server (Forbidden): ingresses.networking.k8s.io is forbidden`, "1", 1, "Forbidden", false},
		{"unreachable", `Unable to connect to the server: dial tcp: i/o timeout`, "1", 1, "Unable to connect", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			callLog := dir + "/calls"
			fake := "#!/bin/sh\necho \"$*\" >> " + callLog + "\ncase \"$*\" in\n*\" get \"*) echo '" + c.getOut + "' >&2; exit " + c.getExit + " ;;\nesac\nexit 0\n"
			if err := os.WriteFile(dir+"/kubectl", []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "-c", "set -eu\n"+block+"\n")
			cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "NAMESPACE=" + e.ns}
			out, err := cmd.CombinedOutput()
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			calls, _ := os.ReadFile(callLog)
			applied := strings.Contains(string(calls), "apply -f "+e.rawDir()+"/ingress-upload.yaml")
			if code != c.wantExit || applied != c.applied || !strings.Contains(string(out), c.wantOut) {
				t.Errorf("exit %d applied %v out %q; want exit %d applied %v out containing %q (calls %q)", code, applied, out, c.wantExit, c.applied, c.wantOut, calls)
			}
		})
	}
}

// brokerBlock returns the deploy step's files broker commands (from
// BROKER=apply to the final echo), with Woodpecker's $$ escape undone so a
// shell can run them.
func brokerBlock(t *testing.T, e deployEnv) string {
	t.Helper()
	cmds := strings.Join(pipelineStepNamed(t, e.step).Commands, "\n")
	i := strings.Index(cmds, "BROKER=apply")
	j := strings.LastIndex(cmds, "echo \"Deployed ")
	if i < 0 || j < i {
		t.Fatalf("%s has no files broker block (%d, %d)", e.step, i, j)
	}
	return strings.ReplaceAll(cmds[i:j], "$$", "$")
}

// brokerScenario is one run of the broker block against a fake kubectl and
// curl. The zero value is a healthy run: a token, the right identity, the
// Deployment readable, a pinned digest present in the registry, a rollout
// that finishes.
type brokerScenario struct {
	noToken     bool
	tokenValue  string // the secret's value when set; "" means a real-looking token
	emptyToken  bool   // the secret is in the run with an empty value
	who         string // what `kubectl auth whoami` says; "" means the right account
	getErr      string // stderr of `get deployment huddle-files -o name`, exit 1 when set
	status      string // the jsonpath get; "" means a finished rollout
	applyFails  bool
	registry    string // curl's http code; "" means 200
	digest      string // the digest to hand over; "" means a valid one
	noDigest    bool   // dev: no .files-image-digest; prod: no digest line pinned
	badDigest   string // a malformed digest in the same place
	stalledPoll bool
}

// brokerRun is the outcome.
type brokerRun struct {
	exit   int
	out    string // stdout and stderr
	calls  string // one line per kubectl call, with the KUBECONFIG it ran under
	secret string // the token as it appears in the output, if it leaked
	render string // the rendered files-broker.yaml, if one was applied
	modes  string // the modes of the token file and the kubeconfig, one per line
}

// runBroker executes the block with sh in a scratch working directory that
// holds what the step would find in its checkout and workspace.
func runBroker(t *testing.T, e deployEnv, sc brokerScenario) brokerRun {
	t.Helper()
	bin := t.TempDir()
	work := t.TempDir()
	calls := filepath.Join(bin, "calls")
	write := func(path, body string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	// A fake kubectl: it records its arguments and the KUBECONFIG it was
	// given, and answers the four calls the block makes.
	write(filepath.Join(bin, "kubectl"), `#!/bin/sh
echo "KUBECONFIG=${KUBECONFIG:-unset} kubectl $*" >> "$CALLS"
case "$*" in
  *"auth whoami"*)
    f=$(sed -n 's/.*tokenFile: //p' "$KUBECONFIG")
    { stat -c %a "$f"; stat -c %a "$KUBECONFIG"; } > "$CALLS.modes"
    printf '%s' "$FAKE_WHO" ;;
  *"-o name"*) if [ -n "$GET_ERR" ]; then echo "$GET_ERR" >&2; exit 1; fi; echo deployment.apps/huddle-files ;;
  *" apply "*) [ "$APPLY_FAILS" = yes ] && exit 1; for last; do :; done; cp "$last" "$CALLS.rendered"; echo applied ;;
  *jsonpath*) printf '%s' "$STATUS" ;;
  *) exit 2 ;;
esac
`, 0o755)
	write(filepath.Join(bin, "sleep"), "#!/bin/sh\nexit 0\n", 0o755)
	write(filepath.Join(bin, "curl"), "#!/bin/sh\nprintf '%s' \"$REGISTRY_CODE\"\n", 0o755)

	// The checkout and workspace.
	manifest := mustRead(t, e.rawDir()+"/files-broker.yaml")
	write(filepath.Join(work, e.rawDir(), "files-broker.yaml"), manifest, 0o644)
	digest := sc.digest
	if digest == "" {
		digest = testDigest
	}
	if sc.badDigest != "" {
		digest = sc.badDigest
	}
	if !sc.noDigest {
		if e.name == "dev" {
			write(filepath.Join(work, ".files-image-digest"), digest+"\n", 0o644)
		} else {
			write(filepath.Join(work, "deploy/prod/files-broker.digest"), "# pin\n"+digest+"\n", 0o644)
		}
	} else if e.name == "prod" {
		write(filepath.Join(work, "deploy/prod/files-broker.digest"), "# no pin yet\n", 0o644)
	}

	who := sc.who
	if who == "" {
		who = "system:serviceaccount:" + e.agentsNS + ":huddle-files-deployer"
	}
	token := "TOKEN-VALUE-must-never-be-printed"
	registry := sc.registry
	if registry == "" {
		registry = "200"
	}
	status := sc.status
	if status == "" {
		status = "3,3,1,1,1"
	}
	yn := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	env := []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"), "CALLS=" + calls, "OUT=" + t.TempDir(),
		"TAG=abc123", "REGISTRY=registry.example.com:30500", "AGENTS_NAMESPACE=" + e.agentsNS,
		"FILES_DEPLOYER=system:serviceaccount:" + e.agentsNS + ":huddle-files-deployer",
		"FAKE_WHO=" + who, "GET_ERR=" + sc.getErr, "APPLY_FAILS=" + yn(sc.applyFails), "STATUS=" + status, "REGISTRY_CODE=" + registry,
	}
	switch {
	case sc.noToken:
	case sc.emptyToken:
		env = append(env, "FILES_DEPLOYER_TOKEN=")
	case sc.tokenValue != "":
		env = append(env, "FILES_DEPLOYER_TOKEN="+sc.tokenValue)
	default:
		env = append(env, "FILES_DEPLOYER_TOKEN="+token)
	}
	env = append(env, stageRenderer(t, work)...)
	script := brokerBlock(t, e)
	cmd := exec.Command("sh", "-eu", "-c", script)
	cmd.Dir = work
	cmd.Env = env
	b, err := cmd.CombinedOutput()
	r := brokerRun{out: string(b)}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		r.exit = ee.ExitCode()
	default:
		t.Fatal(err)
	}
	if c, err := os.ReadFile(calls); err == nil {
		r.calls = string(c)
	}
	if c, err := os.ReadFile(calls + ".rendered"); err == nil {
		r.render = string(c)
	}
	if c, err := os.ReadFile(calls + ".modes"); err == nil {
		r.modes = string(c)
	}
	if strings.Contains(r.out, token) || strings.Contains(r.calls, token) {
		r.secret = token
	}
	return r
}

func TestFilesBrokerDeployStep(t *testing.T) { forEachEnv(t, checkFilesBrokerDeployStep) }

func checkFilesBrokerDeployStep(t *testing.T, e deployEnv) {
	step := pipelineStepNamed(t, e.step)
	wantSecret := map[string]string{"dev": "huddle_go_files_deployer_token", "prod": "huddle_go_prod_files_deployer_token"}[e.name]
	if got := step.Environment["AGENTS_NAMESPACE"]; got != e.agentsNS {
		t.Errorf("%s AGENTS_NAMESPACE = %q, want %q", e.step, got, e.agentsNS)
	}
	if got := step.Environment["FILES_DEPLOYER"]; got != "system:serviceaccount:"+e.agentsNS+":huddle-files-deployer" {
		t.Errorf("%s FILES_DEPLOYER = %v", e.step, got)
	}
	if got, _ := step.Environment["FILES_DEPLOYER_TOKEN"].(map[string]any); got["from_secret"] != wantSecret {
		t.Errorf("%s FILES_DEPLOYER_TOKEN = %v, want from_secret %s", e.step, step.Environment["FILES_DEPLOYER_TOKEN"], wantSecret)
	}
	apply := "kubectl -n " + e.agentsNS + " apply -f"

	ok := func(t *testing.T, r brokerRun) {
		t.Helper()
		if r.exit != 0 || !strings.Contains(r.calls, apply) || !strings.Contains(r.out, "rolled out") || strings.Contains(r.out, "WARNING") {
			t.Errorf("exit %d, calls %q, out %q: want an apply and a rolled out line", r.exit, r.calls, r.out)
		}
	}
	skipped := func(t *testing.T, r brokerRun, why string) {
		t.Helper()
		if r.exit != 0 || strings.Contains(r.calls, " apply ") || !strings.Contains(r.out, why) {
			t.Errorf("exit %d, calls %q, out %q: want exit 0, no apply and %q", r.exit, r.calls, r.out, why)
		}
	}
	failed := func(t *testing.T, r brokerRun) {
		t.Helper()
		if r.exit == 0 || strings.Contains(r.calls, " apply ") {
			t.Errorf("exit %d, calls %q, out %q: want a failure before any apply", r.exit, r.calls, r.out)
		}
	}

	t.Run("healthy", func(t *testing.T) {
		r := runBroker(t, e, brokerScenario{})
		ok(t, r)
		// Rendered by digest, never by tag, and no placeholder left.
		if !strings.Contains(r.render, "image: registry.example.com:30500/huddle-go-files@"+testDigest) || strings.Contains(r.render, "set-by-pipeline") || strings.Contains(r.render, "huddle-go-files:") {
			t.Errorf("rendered Deployment image is not the digest: %q", r.render)
		}
	})
	t.Run("every broker kubectl call uses the broker identity", func(t *testing.T) {
		r := runBroker(t, e, brokerScenario{})
		for _, line := range strings.Split(strings.TrimSpace(r.calls), "\n") {
			if !strings.HasPrefix(line, "KUBECONFIG=") || strings.HasPrefix(line, "KUBECONFIG=unset") {
				t.Errorf("a kubectl call ran under the pod's own identity: %q", line)
			}
		}
		if r.secret != "" {
			t.Error("the token reached the output or a command line")
		}
	})
	t.Run("the token file and kubeconfig are private", func(t *testing.T) {
		r := runBroker(t, e, brokerScenario{})
		if r.modes != "600\n600\n" {
			t.Errorf("token file and kubeconfig modes = %q, want 600 and 600", r.modes)
		}
	})
	t.Run("no token secret skips with exit 0", func(t *testing.T) {
		r := runBroker(t, e, brokerScenario{noToken: true})
		skipped(t, r, "secret in this run; skipping")
		if r.calls != "" {
			t.Errorf("kubectl was called without a token: %q", r.calls)
		}
	})
	// The owner created the secret with the placeholder value unset so that
	// Woodpecker can compile the pipeline before the runbook has run: that
	// value skips before any kubeconfig or kubectl call. Exact match after
	// trimming only; anything else is taken as a token and goes on to the
	// identity check, which a wrong value fails.
	t.Run("the placeholder unset skips before any kubectl call", func(t *testing.T) {
		for _, v := range []string{"unset", " unset", "unset\n", "\tunset \r\n", "\n unset\n\n"} {
			r := runBroker(t, e, brokerScenario{tokenValue: v})
			skipped(t, r, "is still the placeholder unset")
			if r.calls != "" || r.modes != "" {
				t.Errorf("value %q: kubectl was called or a kubeconfig built: calls %q, modes %q", v, r.calls, r.modes)
			}
		}
	})
	t.Run("an empty value is the no-secret skip, not the placeholder", func(t *testing.T) {
		r := runBroker(t, e, brokerScenario{emptyToken: true})
		skipped(t, r, "secret in this run; skipping")
		if strings.Contains(r.out, "placeholder") || r.calls != "" {
			t.Errorf("out %q, calls %q: want only the no-secret line and no kubectl", r.out, r.calls)
		}
	})
	t.Run("a value that is not exactly unset is a token", func(t *testing.T) {
		for _, v := range []string{"unsetx", "xunset", "UNSET", "Unset", "un set", "unset unset", "'unset'"} {
			r := runBroker(t, e, brokerScenario{tokenValue: v})
			if strings.Contains(r.out, "placeholder") || !strings.Contains(r.calls, "auth whoami") {
				t.Errorf("value %q: out %q, calls %q: want it used as a token", v, r.out, r.calls)
			}
			if r.exit != 0 || !strings.Contains(r.out, "rolled out") {
				t.Errorf("value %q: exit %d, out %q: the fake cluster accepts any token, want a rollout", v, r.exit, r.out)
			}
		}
	})
	t.Run("the wrong identity fails", func(t *testing.T) {
		for _, who := range []string{"system:serviceaccount:woodpecker:huddle-go-deployer", "system:anonymous", "system:serviceaccount:" + e.agentsNS + ":huddle-files-deployer2"} {
			r := runBroker(t, e, brokerScenario{who: who})
			failed(t, r)
		}
		failed(t, runBroker(t, e, brokerScenario{who: "nobody"}))
	})
	t.Run("deployment absent (NotFound) skips with exit 0", func(t *testing.T) {
		for _, msg := range []string{`Error from server (NotFound): deployments.apps "huddle-files" not found`, "Error: deployments.apps not found"} {
			skipped(t, runBroker(t, e, brokerScenario{getErr: msg}), "does not exist yet; skipping")
		}
	})
	t.Run("identity not installed (Forbidden) skips with exit 0, worded as such", func(t *testing.T) {
		skipped(t, runBroker(t, e, brokerScenario{getErr: `Error from server (Forbidden): deployments.apps "huddle-files" is forbidden`}), "RBAC is not installed yet; skipping")
	})
	t.Run("any other error fails the step", func(t *testing.T) {
		for _, msg := range []string{"Unable to connect to the server: dial tcp: connection refused", "error: You must be logged in to the server (Unauthorized)", "Error from server (InternalError): boom", "the server was unable to return a response in the time allotted"} {
			r := runBroker(t, e, brokerScenario{getErr: msg})
			failed(t, r)
			if !strings.Contains(r.out, "get deployment huddle-files failed") {
				t.Errorf("error %q: out %q", msg, r.out)
			}
		}
	})
	// IMM-2425 merged the API's broker client, so once the deployer is set up
	// (every earlier state skips) a rollout that does not finish fails.
	t.Run("rollout never finishes fails the step", func(t *testing.T) {
		for _, status := range []string{",,,,", "3,2,1,1,1", "3,3,1,0,1", "3,3,0,0,0", "3,3,1,1,2"} {
			r := runBroker(t, e, brokerScenario{status: status})
			if r.exit == 0 || !strings.Contains(r.calls, apply) || !strings.Contains(r.out, "did not finish rolling out in 120s") || strings.Contains(r.out, "rolled out\n") {
				t.Errorf("status %q: exit %d, out %q: want a failure after the apply", status, r.exit, r.out)
			}
		}
	})
	t.Run("a failed apply fails the step", func(t *testing.T) {
		if r := runBroker(t, e, brokerScenario{applyFails: true}); r.exit == 0 {
			t.Errorf("exit 0 with a failing apply, out %q", r.out)
		}
	})
	t.Run("a malformed digest is refused", func(t *testing.T) {
		for _, bad := range []string{"sha256:abc", "latest", "sha256:" + strings.Repeat("G", 64), "sha256:" + strings.Repeat("a", 65), "md5:" + strings.Repeat("a", 32)} {
			r := runBroker(t, e, brokerScenario{badDigest: bad})
			if e.name == "dev" {
				failed(t, r) // build-files should never leave one
			} else {
				skipped(t, r, "no digest pinned") // prod: only well-formed lines count as a pin
			}
		}
	})
	if e.name == "dev" {
		t.Run("dev needs the digest build-files left", func(t *testing.T) {
			r := runBroker(t, e, brokerScenario{noDigest: true})
			// With no file at all the block cannot know what to run.
			if r.exit == 0 || strings.Contains(r.calls, " apply ") {
				t.Errorf("exit %d, calls %q, out %q: want failure", r.exit, r.calls, r.out)
			}
		})
	}
	if e.name == "prod" {
		t.Run("no pinned digest skips", func(t *testing.T) {
			skipped(t, runBroker(t, e, brokerScenario{noDigest: true}), "no digest pinned in deploy/prod/files-broker.digest; skipping")
		})
		t.Run("a pinned digest missing in the registry skips", func(t *testing.T) {
			skipped(t, runBroker(t, e, brokerScenario{registry: "404"}), "leaving the broker as it is")
		})
	}
}

// TestProdDigestPin pins the file prod renders its broker image from: only
// comment lines and at most one well-formed digest.
func TestProdDigestPin(t *testing.T) {
	digests := 0
	for _, line := range strings.Split(mustRead(t, "deploy/prod/files-broker.digest"), "\n") {
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(line):
			digests++
		default:
			t.Errorf("deploy/prod/files-broker.digest holds %q: only comments and one sha256 digest are allowed", line)
		}
	}
	if digests > 1 {
		t.Errorf("%d digests pinned, want at most 1", digests)
	}
	if strings.Contains(strings.Join(pipelineStepNamed(t, "deploy-prod").Commands, "\n"), "files-broker.digest") == false {
		t.Error("deploy-prod does not read the pin")
	}
}

// TestFilesTokenSealedSecrets checks the sealed token Secrets once an admin
// has added them (README.md, "Files broker"): files-token-agents-sealed.yaml
// in the agents namespace and files-token-api-sealed.yaml in the app's, both
// named huddle-files-token with the one key `token`. Absent files pass: they
// cannot exist before the admin seals them.
func TestFilesTokenSealedSecrets(t *testing.T) { forEachEnv(t, checkFilesTokenSealedSecrets) }

func checkFilesTokenSealedSecrets(t *testing.T, e deployEnv) {
	for file, ns := range map[string]string{"files-token-agents-sealed.yaml": e.agentsNS, "files-token-api-sealed.yaml": e.ns} {
		path := filepath.Join(e.rawDir(), file)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		docs := decodeRaw(t, path)
		if len(docs) != 1 {
			t.Errorf("%s holds %d objects, want 1", path, len(docs))
			continue
		}
		b, _ := yaml.Marshal(docs[0])
		var s struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
			Spec struct {
				EncryptedData map[string]string `yaml:"encryptedData"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		if s.Kind != "SealedSecret" || s.Metadata.Name != "huddle-files-token" || s.Metadata.Namespace != ns || len(s.Spec.EncryptedData) != 1 {
			t.Errorf("%s = %s %s/%s %v, want SealedSecret %s/huddle-files-token with one key", path, s.Kind, s.Metadata.Namespace, s.Metadata.Name, s.Spec.EncryptedData, ns)
		}
		if v, ok := s.Spec.EncryptedData["token"]; !ok || !strings.HasPrefix(v, "Ag") {
			t.Errorf("%s key token is missing or not a sealed value", path)
		}
	}
}

// TestProdSealedSecrets pins the prod sealed secrets to the prod namespace
// and the keys api.yaml, postgres.yaml and redis.yaml read, the Google
// OAuth client's included (sealed for the prod client, README.md).
func TestProdSealedSecrets(t *testing.T) {
	type sealed struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
		Spec struct {
			EncryptedData map[string]string `yaml:"encryptedData"`
		} `yaml:"spec"`
	}
	for file, want := range map[string]struct {
		name string
		keys []string
	}{
		"prod-services-sealed.yaml":   {"prod-services", []string{"postgres-password", "redis-password"}},
		"credentials-key-sealed.yaml": {"huddle-go-credentials-key", []string{"key"}},
		"google-oauth-sealed.yaml":    {"huddle-go-google-oauth", []string{"client-id", "client-secret"}},
	} {
		docs := decodeRaw(t, filepath.Join(prodEnv.rawDir(), file))
		if len(docs) != 1 {
			t.Errorf("%s holds %d objects, want 1", file, len(docs))
			continue
		}
		b, _ := yaml.Marshal(docs[0])
		var s sealed
		if err := yaml.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		var keys []string
		for k, v := range s.Spec.EncryptedData {
			keys = append(keys, k)
			if !strings.HasPrefix(v, "Ag") {
				t.Errorf("%s key %s is not a sealed value", file, k)
			}
		}
		sort.Strings(keys)
		if s.Kind != "SealedSecret" || s.Metadata.Name != want.name || s.Metadata.Namespace != "huddle-go-prod" || !reflect.DeepEqual(keys, want.keys) {
			t.Errorf("%s = %s %s/%s keys %v, want SealedSecret huddle-go-prod/%s keys %v",
				file, s.Kind, s.Metadata.Namespace, s.Metadata.Name, keys, want.name, want.keys)
		}
	}
}

// TestDeployProdStep pins the prod rollout (IMM-2226): manual event on main
// only, never push or pull_request (IMM-2984: nothing runs on pull_request); no depends_on (no other step runs on a
// manual event); the prod deployer and namespace; a registry check for all
// three images of the commit before anything is applied; then the same
// render, rollouts and smoke checks as deploy-dev.
func TestDeployProdStep(t *testing.T) {
	step := pipelineStepNamed(t, "deploy-prod")

	want := []map[string]string{{"event": "manual", "branch": "main"}}
	if !reflect.DeepEqual(step.When, want) {
		t.Errorf("deploy-prod when = %v, want exactly %v (manual on main only)", step.When, want)
	}
	if !step.HasDependsOn || len(step.DependsOn) != 0 {
		t.Errorf("deploy-prod depends_on = %v (key present %v), want an explicit []", step.DependsOn, step.HasDependsOn)
	}
	// No ServiceAccount: any step may name one in woodpecker, so the step
	// authenticates with the deployer's token instead (IMM-2226 review).
	if got := step.Backend.Kubernetes.ServiceAccountName; got != "" {
		t.Errorf("deploy-prod serviceAccountName = %q, want none (it uses the deployer's token)", got)
	}
	tok, _ := step.Environment["PROD_DEPLOYER_TOKEN"].(map[string]any)
	if len(tok) != 1 || tok["from_secret"] != "huddle_go_prod_deployer_token" {
		t.Errorf("deploy-prod PROD_DEPLOYER_TOKEN = %v, want from_secret huddle_go_prod_deployer_token", step.Environment["PROD_DEPLOYER_TOKEN"])
	}
	if got := step.Environment["DEPLOYER"]; got != "system:serviceaccount:huddle-go-prod:huddle-go-prod-deployer" {
		t.Errorf("deploy-prod DEPLOYER = %v", got)
	}
	wantDeploySecret(t, "deploy-prod", step, "REGISTRY", "huddle_go_registry")
	wantDeployConfigSecrets(t, "deploy-prod", step)
	if got := step.Environment["NAMESPACE"]; got != "huddle-go-prod" {
		t.Errorf("deploy-prod NAMESPACE = %q, want huddle-go-prod", got)
	}

	cmds := strings.Join(step.Commands, "\n")
	for _, w := range []string{
		"set +x",
		"set -eu",
		"umask 077",
		`printf '%s' "$${PROD_DEPLOYER_TOKEN}" > "$${KDIR}/token"`,
		"unset PROD_DEPLOYER_TOKEN",
		"tokenFile: $${KDIR}/token",
		"certificate-authority: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt",
		`export KUBECONFIG="$${KDIR}/config"`,
		"kubectl auth whoami",
		`if [ "$${WHO}" != "$${DEPLOYER}" ]; then`,
		`TRIGGER="$${CI_COMMIT_SHA}"`,
		"for IMG in huddle-go-api huddle-go-ui huddle-go-harness-claude huddle-go-harness-cli; do",
		`"http://$${REGISTRY}/v2/$${IMG}/manifests/$${D}"`,
		`get configmap huddle-go-image-digests`,
		// IMM-2827: the latest build that reached dev, its commit checked
		// out before any manifest is read (TestDeployProdReadsTheRecordedDigests).
		`sh scripts/prod-select-build.sh "$${TRIGGER}" "$${REC_COMMIT}"`,
		`git checkout -q --detach "$${REC_COMMIT}"`,
		`TAG="$${REC_COMMIT}"`,
		// What prod runs, read before the apply and written after the smoke
		// checks (the order is pinned below).
		`get deployment huddle-go-api -o jsonpath='{.metadata.annotations.huddle-go/commit}'`,
		`DEPLOY_COMMIT="$${DEPLOY_COMMIT:-}" sh scripts/prod-select-build.sh "$${TRIGGER}" "$${REC_COMMIT}" "$${DEPLOYED}"`,
		`annotate deployment huddle-go-api --overwrite "huddle-go/commit=$${TAG}"`,
		`s#huddle-go-api@sha256:set-by-pipeline#huddle-go-api@$${API_DIGEST}#`,
		`s#huddle-go-ui@sha256:set-by-pipeline#huddle-go-ui@$${UI_DIGEST}#`,
		`s#huddle-go-harness-claude@sha256:set-by-pipeline#huddle-go-harness-claude@$${HARNESS_DIGEST}#`,
		`grep -q "image: $${REGISTRY}/huddle-go-api@$${API_DIGEST}"`,
		`grep -q "image: $${REGISTRY}/huddle-go-ui@$${UI_DIGEST}"`,
		"rollout status deployment/huddle-go-api --timeout=",
		"rollout status deployment/huddle-go-ui --timeout=",
		"huddle-go-api.$${NAMESPACE}.svc.cluster.local/health",
		"huddle-go-ui.$${NAMESPACE}.svc.cluster.local/",
		`!= "200"`,
		"exit 1",
		"BROKER=apply",
		`get deployment huddle-files -o name`,
		`deploy/prod/files-broker.yaml "$${SRCD}/files-broker.yaml"`,
		`huddle-go-files@$${DIGEST}`,
		`/v2/huddle-go-files/manifests/$${DIGEST}`,
		"files broker: huddle-files did not finish rolling out in 120s",
		"is still the placeholder unset",
	} {
		if !strings.Contains(cmds, w) {
			t.Errorf("deploy-prod commands are missing %q", w)
		}
	}
	// The deployed commit is recorded only once the new images answer the
	// smoke checks, so a failed deploy never moves the backwards check.
	if smoke, ann := strings.Index(cmds, `echo "smoke: GET $${URL} returned 200"`), strings.Index(cmds, "annotate deployment huddle-go-api"); smoke < 0 || ann < smoke {
		t.Errorf("deploy-prod writes huddle-go/commit at %d, before the smoke checks at %d", ann, smoke)
	}
	// The token is read in exactly two places, the emptiness check and the
	// write to its 0600 file, and never echoed or put on a command line.
	var uses []string
	for _, line := range strings.Split(cmds, "\n") {
		if strings.Contains(line, "{PROD_DEPLOYER_TOKEN") {
			uses = append(uses, strings.TrimSpace(line))
		}
	}
	if want := []string{
		`if [ -z "$${PROD_DEPLOYER_TOKEN:-}" ]; then`,
		`printf '%s' "$${PROD_DEPLOYER_TOKEN}" > "$${KDIR}/token"`,
	}; !reflect.DeepEqual(uses, want) {
		t.Errorf("deploy-prod reads the token at %q, want exactly %q", uses, want)
	}
	if strings.Contains(cmds, "--token") || strings.Contains(cmds, "set -x") || strings.Contains(cmds, "set -eux") {
		t.Error("deploy-prod passes the token as an argument or traces its commands")
	}
	// Authentication comes before anything that reaches the cluster.
	if w, a := strings.Index(cmds, "auth whoami"), strings.Index(cmds, " apply "); w < 0 || w > a {
		t.Errorf("deploy-prod checks its identity at %d and applies at %d, want the check first", w, a)
	}
	// The registry check comes before the apply.
	if r, a := strings.Index(cmds, "/v2/"), strings.Index(cmds, " apply "); r < 0 || a < 0 || r > a {
		t.Errorf("deploy-prod checks the registry at %d and applies at %d, want the check first", r, a)
	}
	for _, never := range []string{"deploy/dev", "huddle-go-dev", "buildctl"} {
		if strings.Contains(cmds, never) {
			t.Errorf("deploy-prod commands contain %q", never)
		}
	}
	// Nothing else in the pipeline may deploy to prod.
	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Steps []pipelineStep `yaml:"steps"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	for _, s := range doc.Steps {
		if s.Name == "deploy-prod" {
			continue
		}
		if strings.Contains(s.Backend.Kubernetes.ServiceAccountName, "prod") || strings.Contains(strings.Join(s.Commands, "\n"), "huddle-go-prod") {
			t.Errorf("step %s touches prod", s.Name)
		}
	}
}

// TestProdDeployerToken pins deploy/prod/deployer-token.yaml: a
// service-account-token Secret for the prod deployer, in huddle-go-prod
// (never woodpecker, where other accounts may read Secrets), carrying no
// data of its own.
func TestProdDeployerToken(t *testing.T) { checkDeployerToken(t, prodEnv) }

// TestDevDeployerToken pins deploy/dev/deployer-token.yaml (IMM-2444): the
// same, for the dev deployer, in huddle-go-dev.
func TestDevDeployerToken(t *testing.T) { checkDeployerToken(t, devEnv) }

func checkDeployerToken(t *testing.T, e deployEnv) {
	docs := decodeRaw(t, e.rawDir()+"/deployer-token.yaml")
	if len(docs) != 1 {
		t.Fatalf("deployer-token.yaml holds %d objects, want 1", len(docs))
	}
	b, _ := yaml.Marshal(docs[0])
	var s struct {
		Kind     string `yaml:"kind"`
		Type     string `yaml:"type"`
		Metadata struct {
			Name        string            `yaml:"name"`
			Namespace   string            `yaml:"namespace"`
			Annotations map[string]string `yaml:"annotations"`
		} `yaml:"metadata"`
		Data       map[string]any `yaml:"data"`
		StringData map[string]any `yaml:"stringData"`
	}
	if err := yaml.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if s.Kind != "Secret" || s.Type != "kubernetes.io/service-account-token" || s.Metadata.Name != e.deployer+"-token" ||
		s.Metadata.Namespace != e.deployNS || s.Metadata.Annotations["kubernetes.io/service-account.name"] != e.deployer {
		t.Errorf("deployer-token.yaml = %+v, want a service-account-token Secret for %s in %s", s, e.deployer, e.deployNS)
	}
	if len(s.Data) != 0 || len(s.StringData) != 0 {
		t.Error("deployer-token.yaml carries data; the token controller fills it, nothing may be committed")
	}
}

// TestFilesBrokerDeployerTokenSecret pins the files broker deployer's
// service-account token Secret (files-broker-rbac.yaml): an empty
// service-account-token Secret for huddle-files-deployer in the agents
// namespace. The Secret is in neither chart (the deployer goes with the
// pipeline's kubectl steps), so only the raw file has it.
func TestFilesBrokerDeployerTokenSecret(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		var found int
		for _, d := range decodeRaw(t, e.rawDir()+"/files-broker-rbac.yaml") {
			m, _ := d.(map[string]any)
			if m["kind"] != "Secret" {
				continue
			}
			found++
			md, _ := m["metadata"].(map[string]any)
			ann, _ := md["annotations"].(map[string]any)
			if md["namespace"] != e.agentsNS || m["type"] != "kubernetes.io/service-account-token" || ann["kubernetes.io/service-account.name"] != "huddle-files-deployer" || m["data"] != nil || m["stringData"] != nil {
				t.Errorf("token Secret = %v, want an empty service-account-token Secret for huddle-files-deployer in %s", m, e.agentsNS)
			}
		}
		if found != 1 {
			t.Errorf("%d token Secrets, want 1", found)
		}
	})
}

// TestDeployDevStep pins the dev rollout: deploy-dev must run only on a push
// to main (the filter keeps every other branch and event from deploying), wait for build-api and build-ui
// so the images it rolls out exist, run as the narrow huddle-go-deployer
// ServiceAccount rather than the namespace default, render the commit's tag
// into the app manifests and apply them, wait for both rollouts, and fail
// the pipeline (exit non-zero) unless the smoke checks return 200.
// TestDeployDevAppliesOnlyTheAppManifests pins the apply itself.
func TestDeployDevStep(t *testing.T) {
	step := pipelineStepNamed(t, "deploy-dev")

	want := []map[string]string{{"event": "push", "branch": "main"}}
	if !reflect.DeepEqual(step.When, want) {
		t.Errorf("deploy-dev when = %v, want exactly %v (push to main only)", step.When, want)
	}

	// IMM-2531: the builds run beside the checks, so deploy-dev is the one
	// step that waits for both. A red check must still block the deploy.
	for _, d := range []string{"test", "test-db-1", "test-db-2", "test-server-1", "test-server-2", "test-race", "lint", "sqlc-drift", "ui-test-1", "ui-test-2", "ui-check", "harness-claude", "build-api", "build-ui", "build-harness-claude", "build-harness-cli", "build-files"} {
		if !slices.Contains(step.DependsOn, d) {
			t.Errorf("deploy-dev depends_on = %v, missing %q", step.DependsOn, d)
		}
	}

	// No ServiceAccount (IMM-2444): any step may name one in woodpecker, so
	// the step authenticates with the deployer's token, which a pull request
	// is never given (TestDeployerTokensNeverReachAPullRequest).
	if got := step.Backend.Kubernetes.ServiceAccountName; got != "" {
		t.Errorf("deploy-dev serviceAccountName = %q, want none (it uses the deployer's token)", got)
	}
	tok, _ := step.Environment["DEV_DEPLOYER_TOKEN"].(map[string]any)
	if len(tok) != 1 || tok["from_secret"] != "huddle_go_deployer_token" {
		t.Errorf("deploy-dev DEV_DEPLOYER_TOKEN = %v, want from_secret huddle_go_deployer_token", step.Environment["DEV_DEPLOYER_TOKEN"])
	}
	if got := step.Environment["DEPLOYER"]; got != "system:serviceaccount:huddle-go-dev:huddle-go-deployer" {
		t.Errorf("deploy-dev DEPLOYER = %v", got)
	}

	wantDeploySecret(t, "deploy-dev", step, "REGISTRY", "huddle_go_registry")
	wantDeployConfigSecrets(t, "deploy-dev", step)
	if got := step.Environment["NAMESPACE"]; got != "huddle-go-dev" {
		t.Errorf("deploy-dev NAMESPACE = %q, want huddle-go-dev", got)
	}
	if got := step.Environment["AGENTS_NAMESPACE"]; got != "huddle-go-agents" {
		t.Errorf("deploy-dev AGENTS_NAMESPACE = %q, want huddle-go-agents", got)
	}

	cmds := strings.Join(step.Commands, "\n")
	for _, w := range []string{
		"set -eu",
		`TAG="$${CI_COMMIT_SHA}"`,
		"set +x",
		"umask 077",
		`printf '%s' "$${DEV_DEPLOYER_TOKEN}" > "$${KDIR}/token"`,
		"unset DEV_DEPLOYER_TOKEN",
		"tokenFile: $${KDIR}/token",
		`export KUBECONFIG="$${KDIR}/config"`,
		"kubectl auth whoami",
		`if [ "$${WHO}" != "$${DEPLOYER}" ]; then`,
		`API_DIGEST=$(cat .api-image-digest || true)`,
		`UI_DIGEST=$(cat .ui-image-digest || true)`,
		`HARNESS_DIGEST=$(cat .harness-image-digest || true)`,
		`CLI_DIGEST=$(cat .harness-cli-image-digest || true)`,
		`s#huddle-go-harness-cli@sha256:set-by-pipeline#huddle-go-harness-cli@$${CLI_DIGEST}#`,
		`HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE, value: \"$${REGISTRY}/huddle-go-harness-cli@$${CLI_DIGEST}\"`,
		`s#huddle-go-api@sha256:set-by-pipeline#huddle-go-api@$${API_DIGEST}#`,
		`s#huddle-go-ui@sha256:set-by-pipeline#huddle-go-ui@$${UI_DIGEST}#`,
		`s#huddle-go-harness-claude@sha256:set-by-pipeline#huddle-go-harness-claude@$${HARNESS_DIGEST}#`,
		`grep -q "image: $${REGISTRY}/huddle-go-api@$${API_DIGEST}"`,
		`grep -q "image: $${REGISTRY}/huddle-go-ui@$${UI_DIGEST}"`,
		"patch configmap huddle-go-image-digests --type merge",
		"rollout status deployment/huddle-go-api --timeout=",
		"rollout status deployment/huddle-go-ui --timeout=",
		"huddle-go-api.$${NAMESPACE}.svc.cluster.local/health",
		"huddle-go-ui.$${NAMESPACE}.svc.cluster.local/",
		`!= "200"`,
		"exit 1",
		"BROKER=apply",
		`get deployment huddle-files -o name`,
		`deploy/dev/files-broker.yaml "$${SRCD}/files-broker.yaml"`,
		`cat .files-image-digest`,
		`huddle-go-files@$${DIGEST}`,
		"files broker: huddle-files did not finish rolling out in 120s",
		"is still the placeholder unset",
		"IMM-2425",
	} {
		if !strings.Contains(cmds, w) {
			t.Errorf("deploy-dev commands are missing %q", w)
		}
	}
}

// TestTypeImagesPlaceholderInEveryApiManifest: both api manifests carry the
// placeholder the pipelines render, once.
func TestTypeImagesPlaceholderInEveryApiManifest(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		b, err := os.ReadFile("deploy/" + env + "/api.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), `HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES, value: "types-set-by-pipeline"`); n != 1 {
			t.Errorf("deploy/%s/api.yaml carries the type images placeholder %d times, want 1", env, n)
		}
	}
}
