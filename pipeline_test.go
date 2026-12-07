package huddle

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// TestWoodpeckerPipeline pins the check pipeline in .woodpecker.yml:
// it must exist at the repository root and keep a test step that runs the
// Go tests and a lint step that runs gofmt and go vet. Its `when:` runs it on
// pushes to main (IMM-2984: pull requests run on GitHub Actions only).
func TestWoodpeckerPipeline(t *testing.T) {
	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatalf("read .woodpecker.yml: %v", err)
	}

	s := string(data)
	for _, want := range []string{
		"steps:",
		"- event: push",
		"- event: manual",
		"branch: main",
		"name: test",
		"name: lint",
		"name: test-db-1",
		"name: test-db-2",
		"name: test-server-1",
		"name: test-server-2",
		"sh scripts/ci-go-shard.sh ./db 1 2 -timeout 20m -parallel 8",
		"sh scripts/ci-go-shard.sh ./db 2 2 -timeout 20m -parallel 8",
		"sh scripts/ci-go-shard.sh ./server 1 2 -timeout 20m -parallel 8",
		"sh scripts/ci-go-shard.sh ./server 2 2 -timeout 20m -parallel 8",
		"name: test-race",
		"go test -race -count=1 -timeout 300s -run 'TestEnforcerConcurrentUse|TestUnbindPeersAtOnce' ./db",
		"go test -timeout 20m $(go list ./... | grep -v -e '/db$' -e '/server$')",
		"go test -race -count=1 -timeout 300s -run 'TestEnforcerConcurrentUse|TestUnbindPeersAtOnce' ./db",
		"from_secret: HUDDLE_TEST_DATABASE_URL",
		"from_secret: HUDDLE_TEST_REDIS_ADDR",
		"from_secret: HUDDLE_TEST_REDIS_PASSWORD",
		"gofmt -l .",
		"go vet ./...",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("pipeline is missing %q", want)
		}
	}
}

// pipelineStep is the part of a Woodpecker step the image pin reads.
type pipelineStep struct {
	Name      string   `yaml:"name"`
	DependsOn []string `yaml:"depends_on"`
	// HasDependsOn is set by UnmarshalYAML when the step has a depends_on
	// key at all, so `depends_on: []` is told apart from no key.
	HasDependsOn bool                `yaml:"-"`
	When         []map[string]string `yaml:"when"`
	Environment  map[string]any      `yaml:"environment"`
	Volumes      []string            `yaml:"volumes"`
	Commands     []string            `yaml:"commands"`
	Backend      struct {
		Kubernetes struct {
			ServiceAccountName string `yaml:"serviceAccountName"`
			Resources          struct {
				Requests map[string]string `yaml:"requests"`
				Limits   map[string]string `yaml:"limits"`
			} `yaml:"resources"`
		} `yaml:"kubernetes"`
	} `yaml:"backend_options"`
}

// pipelineStepNamed parses .woodpecker.yml and returns the step called name,
// failing the test if there is none.
func pipelineStepNamed(t *testing.T, name string) pipelineStep {
	t.Helper()
	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatalf("read .woodpecker.yml: %v", err)
	}
	var doc struct {
		Steps []pipelineStep `yaml:"steps"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse .woodpecker.yml: %v", err)
	}
	for _, s := range doc.Steps {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("pipeline has no %s step", name)
	return pipelineStep{}
}

// TestCloneKeepsHistoryForManual pins IMM-2827's clone: deploy-prod checks
// out the recorded commit, an ancestor of the manual run's commit, so the
// manual clone must not be partial (plugin-git turns partial into depth 1).
// The push clone stays Woodpecker's default: the same
// trusted image with only `depth: 0`. Exactly one clone runs per event.
func TestCloneKeepsHistoryForManual(t *testing.T) {
	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Clone []struct {
			Name     string           `yaml:"name"`
			Image    string           `yaml:"image"`
			Settings map[string]any   `yaml:"settings"`
			When     []map[string]any `yaml:"when"`
			Commands []string         `yaml:"commands"`
		} `yaml:"clone"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]any{
		"push":   {"depth": 0},
		"manual": {"depth": 0, "partial": false},
	}
	seen := map[string]int{}
	for _, c := range doc.Clone {
		if c.Image != "docker.io/woodpeckerci/plugin-git:2.12.1" || len(c.Commands) != 0 {
			t.Errorf("clone %s: image %q, commands %v; want the trusted default plugin-git:2.12.1 as a plugin", c.Name, c.Image, c.Commands)
		}
		if len(c.When) != 1 {
			t.Fatalf("clone %s: when = %v, want one event filter", c.Name, c.When)
		}
		var events []string
		switch e := c.When[0]["event"].(type) {
		case string:
			events = []string{e}
		case []any:
			for _, v := range e {
				events = append(events, fmt.Sprint(v))
			}
		}
		for _, e := range events {
			seen[e]++
			if w, ok := want[e]; !ok || !reflect.DeepEqual(c.Settings, w) {
				t.Errorf("clone %s on %s: settings %v, want %v", c.Name, e, c.Settings, w)
			}
		}
	}
	for e := range want {
		if seen[e] != 1 {
			t.Errorf("%d clone steps run on %s, want exactly 1", seen[e], e)
		}
	}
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
	for _, d := range []string{"test", "test-db-1", "test-db-2", "test-server-1", "test-server-2", "test-race", "lint", "sqlc-drift", "ui-test-1", "ui-test-2", "ui-check", "harness-claude", "build-api", "build-ui", "build-harness-claude", "build-harness-cli", "build-catalog-images", "build-files"} {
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

// TestBuildAPIStep pins the image build: build-api must exist, wait for
// test and lint, push huddle-go-api to the cluster registry tagged with the
// commit, and carry a `when:` that matches a push to main and nothing else.
// The step filter, with the workflow `when:`, keeps every other branch and
// event from pushing an image.
func TestBuildAPIStep(t *testing.T) {
	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatalf("read .woodpecker.yml: %v", err)
	}
	var doc struct {
		Steps []pipelineStep `yaml:"steps"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse .woodpecker.yml: %v", err)
	}

	var step *pipelineStep
	for i := range doc.Steps {
		if doc.Steps[i].Name == "build-api" {
			step = &doc.Steps[i]
		}
	}
	if step == nil {
		t.Fatal("pipeline has no build-api step")
	}

	want := []map[string]string{{"event": "push", "branch": "main"}}
	if !reflect.DeepEqual(step.When, want) {
		t.Errorf("build-api when = %v, want exactly %v (push to main only)", step.When, want)
	}

	wantDeploySecret(t, "build-api", *step, "REGISTRY", "huddle_go_registry")

	cmds := strings.Join(step.Commands, "\n")
	for _, w := range []string{
		"/huddle-go-api:$${CI_COMMIT_SHA}",
		"push=true",
		"filename=api.Dockerfile",
	} {
		if !strings.Contains(cmds, w) {
			t.Errorf("build-api commands are missing %q", w)
		}
	}
}

// TestHarnessClaudeStep pins the Claude harness check that runs on every
// push to main: install from the lockfile, then type check, test and build
// dist/. Its `when:` admits pushes but not the manual
// event, which runs deploy-prod alone (IMM-2226).
func TestHarnessClaudeStep(t *testing.T) {
	step := pipelineStepNamed(t, "harness-claude")
	if w := []map[string]string{{"event": "push"}}; !reflect.DeepEqual(step.When, w) {
		t.Errorf("harness-claude when = %v, want %v (pushes only, not manual)", step.When, w)
	}
	want := []string{
		"sh scripts/ci-cache-guard.sh",
		"cd harnesses/claude",
		"corepack enable",
		"pnpm install --frozen-lockfile",
		"pnpm typecheck",
		"pnpm run test --maxWorkers=2",
		"pnpm build",
	}
	if !reflect.DeepEqual(step.Commands, want) {
		t.Errorf("harness-claude commands = %q, want %q", step.Commands, want)
	}
	// IMM-2543: wire.test.ts rewrites the tracked ts-*.bin fixtures unless
	// told to compare, and Go steps read them in parallel on the shared
	// workspace (a write truncates first).
	if got := step.Environment["WIRE_TS_MODE"]; got != "compare" {
		t.Errorf("harness-claude WIRE_TS_MODE = %v, want compare so pnpm test does not write the shared workspace", got)
	}
}

// TestSharedCICache pins the shared ci-cache volume (IMM-2160): test and
// lint point GOCACHE at it so compiled packages survive between runs, and
// ui and harness-claude point the pnpm store at it so
// `pnpm install --frozen-lockfile` reuses packages already fetched. The
// build-* steps are only buildctl clients for the shared BuildKit daemon and
// never run go or pnpm locally, so they must not mount the cache. GOMODCACHE
// is deliberately unset everywhere: module downloads go through the
// in-cluster Athens proxy.
func TestSharedCICache(t *testing.T) {
	const volume = "ci-cache:/ci-cache"
	for _, w := range []struct {
		name   string
		envKey string
		envVal string
	}{
		{"test-db-1", "GOCACHE", "/ci-cache/go-build"},
		{"test-db-2", "GOCACHE", "/ci-cache/go-build"},
		{"test-server-1", "GOCACHE", "/ci-cache/go-build"},
		{"test-server-2", "GOCACHE", "/ci-cache/go-build"},
		{"test", "GOCACHE", "/ci-cache/go-build"},
		{"test-race", "GOCACHE", "/ci-cache/go-build"},
		{"lint", "GOCACHE", "/ci-cache/go-build"},
		{"ui-test-1", "npm_config_store_dir", "/ci-cache/pnpm-store"},
		{"ui-test-2", "npm_config_store_dir", "/ci-cache/pnpm-store"},
		{"ui-check", "npm_config_store_dir", "/ci-cache/pnpm-store"},
		{"harness-claude", "npm_config_store_dir", "/ci-cache/pnpm-store"},
	} {
		s := pipelineStepNamed(t, w.name)
		if !slices.Contains(s.Volumes, volume) {
			t.Errorf("step %s volumes = %v, want to include %q", w.name, s.Volumes, volume)
		}
		if got := s.Environment[w.envKey]; got != w.envVal {
			t.Errorf("step %s %s = %v, want %q", w.name, w.envKey, got, w.envVal)
		}
	}
	// IMM-2543: the Go steps share one module cache on the volume instead of
	// downloading every module from Athens in every step.
	for _, name := range []string{"test-db-1", "test-db-2", "test-server-1", "test-server-2", "test", "test-race", "lint", "sqlc-drift"} {
		if got := pipelineStepNamed(t, name).Environment["GOMODCACHE"]; got != "/ci-cache/go-mod" {
			t.Errorf("step %s GOMODCACHE = %v, want /ci-cache/go-mod", name, got)
		}
	}
	for _, name := range []string{"build-api", "build-ui", "build-harness-claude", "build-harness-cli", "build-files"} {
		s := pipelineStepNamed(t, name)
		if slices.Contains(s.Volumes, volume) {
			t.Errorf("step %s volumes = %v, want no %q (buildctl client only)", name, s.Volumes, volume)
		}
	}
}

// TestBuildHarnessClaudeStep pins the Claude harness image build the way
// TestBuildAPIStep pins the API's: main only, after every check including
// harness-claude, and pushed with the commit's tag from
// deploy/harness-claude.Dockerfile.
func TestBuildHarnessClaudeStep(t *testing.T) {
	step := pipelineStepNamed(t, "build-harness-claude")

	want := []map[string]string{{"event": "push", "branch": "main"}}
	if !reflect.DeepEqual(step.When, want) {
		t.Errorf("build-harness-claude when = %v, want exactly %v (push to main only)", step.When, want)
	}
	wantDeploySecret(t, "build-harness-claude", step, "REGISTRY", "huddle_go_registry")
	cmds := strings.Join(step.Commands, "\n")
	for _, w := range []string{
		"/huddle-go-harness-claude:$${CI_COMMIT_SHA}",
		"filename=harness-claude.Dockerfile",
		"push=true",
	} {
		if !strings.Contains(cmds, w) {
			t.Errorf("build-harness-claude commands are missing %q", w)
		}
	}
}

// TestBuildHarnessCLIStep pins the harness CLI image build (IMM-3086): main
// only, after build-harness-claude, pushed as huddle-go-harness-cli with the
// commit's tag from deploy/harness-cli.Dockerfile, its digest recorded.
func TestBuildHarnessCLIStep(t *testing.T) {
	step := pipelineStepNamed(t, "build-harness-cli")
	want := []map[string]string{{"event": "push", "branch": "main"}}
	if !reflect.DeepEqual(step.When, want) {
		t.Errorf("build-harness-cli when = %v, want exactly %v (push to main only)", step.When, want)
	}
	if !reflect.DeepEqual(step.DependsOn, []string{"build-harness-claude"}) {
		t.Errorf("build-harness-cli depends_on = %v, want [build-harness-claude]", step.DependsOn)
	}
	wantDeploySecret(t, "build-harness-cli", step, "REGISTRY", "huddle_go_registry")
	cmds := strings.Join(step.Commands, "\n")
	for _, w := range []string{
		`IMAGE="$${REGISTRY}/huddle-go-harness-cli:$${CI_COMMIT_SHA}"`,
		"filename=harness-cli.Dockerfile",
		"push=true",
		"> .harness-cli-image-digest",
	} {
		if !strings.Contains(cmds, w) {
			t.Errorf("build-harness-cli commands are missing %q", w)
		}
	}
	if strings.Contains(cmds, "--opt target=") {
		t.Error("build-harness-cli must build the Dockerfile's final stage, not name a target")
	}
}

// TestHarnessCLIDockerfile pins deploy/harness-cli.Dockerfile (IMM-3086):
// every base image by digest, the Bun download checksummed, the /harness
// layout, root ownership, and no draft marker or credential left in it.
func TestHarnessCLIDockerfile(t *testing.T) {
	s := mustRead(t, "deploy/harness-cli.Dockerfile")
	if strings.Contains(s, "DRAFT") || strings.Contains(s, "TODO") {
		t.Error("deploy/harness-cli.Dockerfile still carries a DRAFT or TODO marker")
	}
	cred := regexp.MustCompile(`(?i)(api_key|token|secret)=`)
	for i, line := range strings.Split(s, "\n") {
		if cred.MatchString(line) {
			t.Errorf("dockerfile line %d looks like a baked-in credential: %q", i+1, line)
		}
	}
	froms := regexp.MustCompile(`(?m)^FROM (\S+)`).FindAllStringSubmatch(s, -1)
	if len(froms) != 2 {
		t.Fatalf("FROM lines = %v, want a build stage and the final stage", froms)
	}
	for _, f := range froms {
		if !regexp.MustCompile(`@sha256:[0-9a-f]{64}$`).MatchString(f[1]) {
			t.Errorf("base image %q is not pinned by digest", f[1])
		}
	}
	if !strings.Contains(froms[1][1], "busybox:1.37-glibc@") {
		t.Errorf("final stage = %q, want the glibc busybox (the init container needs cp)", froms[1][1])
	}
	if !regexp.MustCompile(`ARG BUN_SHA256=[0-9a-f]{64}\n`).MatchString(s) || !strings.Contains(s, "sha256sum -c -") {
		t.Error("the Bun download is not verified against a pinned sha256")
	}
	for _, w := range []string{
		"scripts/package-cli.sh tarball /harness",
		"COPY agentdocs/pages/ /harness/agent-docs/",
		"chown -R 0:0 /harness",
		"COPY --from=build --chown=0:0 /harness /harness",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("dockerfile is missing %q", w)
		}
	}
	if strings.Contains(s, "USER ") {
		t.Error("the image must stay root-owned and run nothing: no USER line")
	}
}

// TestHarnessClaudeDockerfile pins deploy/harness-claude.Dockerfile: the
// two pinned base images, the non-root harness user, the session dirs, the
// dist/main.js entrypoint, and no credential-shaped line anywhere.
func TestHarnessClaudeDockerfile(t *testing.T) {
	data, err := os.ReadFile("deploy/harness-claude.Dockerfile")
	if err != nil {
		t.Fatalf("read deploy/harness-claude.Dockerfile: %v", err)
	}
	s := string(data)
	cred := regexp.MustCompile(`(?i)(api_key|token|secret)=`)
	for i, line := range strings.Split(s, "\n") {
		if cred.MatchString(line) {
			t.Errorf("dockerfile line %d looks like a baked-in credential: %q", i+1, line)
		}
	}
	for _, want := range []string{
		"FROM node:22.23.4-bookworm AS build",
		"FROM node:22.23.4-bookworm-slim AS runtime",
		"USER 10001:10001",
		"CLAUDE_CONFIG_DIR=/sessions",
		`ENTRYPOINT ["node", "/app/dist/main.js"]`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("dockerfile is missing %q", want)
		}
	}
	// IMM-2656: git, for the worktree a dispatched child works in. IMM-2901:
	// curl, which agents reach for first. Nothing else. They are installed in
	// the runtime stage, with no recommended packages, the apt lists are
	// removed in the same layer, and curl runs once at build time so a
	// missing curl fails the build.
	installs := regexp.MustCompile(`apt-get install[^\n&\\]*`).FindAllString(s, -1)
	if len(installs) != 1 || !strings.HasSuffix(strings.TrimSpace(installs[0]), "git curl ca-certificates") ||
		!strings.Contains(installs[0], "--no-install-recommends") {
		t.Errorf("dockerfile apt installs = %q, want exactly one: --no-install-recommends git curl ca-certificates", installs)
	}
	if !strings.Contains(s, "&& curl --version") {
		t.Error("dockerfile does not run curl --version at build time")
	}
	if runtime := s[strings.Index(s, "AS runtime"):]; !strings.Contains(runtime, "apt-get install") ||
		!strings.Contains(runtime, "rm -rf /var/lib/apt/lists/*") {
		t.Error("dockerfile installs git outside the runtime stage, or leaves the apt lists in the layer")
	}
}

// TestBuildFilesStep pins the broker image build (IMM-2421) the way
// TestBuildAPIStep pins the API's: main only, after test and lint, pushed as
// huddle-go-files with the commit's tag from deploy/files.Dockerfile, and
// built to the runtime stage.
func TestBuildFilesStep(t *testing.T) {
	step := pipelineStepNamed(t, "build-files")

	want := []map[string]string{{"event": "push", "branch": "main"}}
	if !reflect.DeepEqual(step.When, want) {
		t.Errorf("build-files when = %v, want exactly %v (push to main only)", step.When, want)
	}
	wantDeploySecret(t, "build-files", step, "REGISTRY", "huddle_go_registry")
	cmds := strings.Join(step.Commands, "\n")
	for _, w := range []string{
		`IMAGE="$${REGISTRY}/huddle-go-files:$${CI_COMMIT_SHA}"`,
		"--opt filename=files.Dockerfile",
		"--opt target=runtime",
		"push=true",
	} {
		if !strings.Contains(cmds, w) {
			t.Errorf("build-files commands are missing %q", w)
		}
	}
}

// TestFilesDockerfile pins deploy/files.Dockerfile: a static build of
// ./cmd/huddle-files, a distroless runtime stage named runtime, the broker
// port exposed, the numeric non-root user 10001:10001, no shell in the
// runtime stage, and no credential-shaped line.
func TestFilesDockerfile(t *testing.T) {
	data, err := os.ReadFile("deploy/files.Dockerfile")
	if err != nil {
		t.Fatalf("read deploy/files.Dockerfile: %v", err)
	}
	s := string(data)
	cred := regexp.MustCompile(`(?i)(api_key|token|secret)=`)
	for i, line := range strings.Split(s, "\n") {
		if cred.MatchString(line) {
			t.Errorf("dockerfile line %d looks like a baked-in credential: %q", i+1, line)
		}
	}
	for _, want := range []string{
		"FROM golang:1.26 AS build",
		"CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags=\"-s -w\" -o /out/huddle-files ./cmd/huddle-files",
		"FROM gcr.io/distroless/static-debian12:nonroot AS runtime",
		"COPY --from=build /out/huddle-files /usr/local/bin/huddle-files",
		"EXPOSE 8081",
		`ENTRYPOINT ["/usr/local/bin/huddle-files"]`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("files.Dockerfile is missing %q", want)
		}
	}
	if !regexp.MustCompile(`(?m)^USER 10001:10001$`).MatchString(s) {
		t.Errorf("files.Dockerfile must set the line `USER 10001:10001`")
	}
	if _, after, ok := strings.Cut(s, "AS runtime"); !ok {
		t.Errorf("files.Dockerfile has no runtime stage")
	} else if strings.Contains(after, "RUN ") {
		t.Errorf("files.Dockerfile runtime stage runs a RUN step; distroless has no shell")
	}
	if _, err := os.Stat("cmd/huddle-files/main.go"); err != nil {
		t.Errorf("files.Dockerfile builds ./cmd/huddle-files, which has no main.go: %v", err)
	}
}

// TestDockerignoreHarnessClaude pins the harness's build outputs out of the
// image build context. The harness-claude step leaves node_modules and dist
// in the shared CI workspace before build-harness-claude runs, and
// COPY harnesses/claude/ would otherwise lay the unpruned tree over the
// build stage's own install.
func TestDockerignoreHarnessClaude(t *testing.T) {
	data, err := os.ReadFile(".dockerignore")
	if err != nil {
		t.Fatalf("read .dockerignore: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	for _, want := range []string{"harnesses/claude/node_modules", "harnesses/claude/dist"} {
		if !slices.Contains(lines, want) {
			t.Errorf(".dockerignore is missing %q", want)
		}
	}
}

// TestEveryStepSetsResources pins IMM-2144: every step sets its own CPU and
// memory requests and limits, so none falls back to the namespace defaults
// (which left a Go test pod with no CPU limit), the CPU request equals the
// limit so the scheduler counts what the step uses, and each vitest run
// caps its workers at the step's CPU limit, since vitest sizes its pool
// from the node's cores rather than the cgroup limit.
func TestEveryStepSetsResources(t *testing.T) {
	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatalf("read .woodpecker.yml: %v", err)
	}
	var doc struct {
		Steps []pipelineStep `yaml:"steps"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse .woodpecker.yml: %v", err)
	}
	if len(doc.Steps) == 0 {
		t.Fatal("pipeline has no steps")
	}
	for _, s := range doc.Steps {
		r := s.Backend.Kubernetes.Resources
		for _, kind := range []string{"cpu", "memory"} {
			if r.Requests[kind] == "" {
				t.Errorf("step %s sets no %s request", s.Name, kind)
			}
			if r.Limits[kind] == "" {
				t.Errorf("step %s sets no %s limit", s.Name, kind)
			}
		}
		if milliCPU(t, r.Requests["cpu"]) > milliCPU(t, r.Limits["cpu"]) {
			t.Errorf("step %s cpu request %q is above its limit %q", s.Name, r.Requests["cpu"], r.Limits["cpu"])
		}
	}
	// IMM-2162: the check steps run in parallel and all land on the node
	// holding the local-path workspace volume, so their requests together
	// must fit a small node with room to spare.
	total := 0
	for _, name := range []string{"test-db-1", "test-db-2", "test-server-1", "test-server-2", "test", "test-race", "lint", "ui-test-1", "ui-test-2", "ui-check", "harness-claude"} {
		total += milliCPU(t, pipelineStepNamed(t, name).Backend.Kubernetes.Resources.Requests["cpu"])
	}
	if total > 2500 {
		t.Errorf("check steps request %dm CPU together, want at most 2500m", total)
	}
	h := pipelineStepNamed(t, "harness-claude")
	if want := "pnpm run test --maxWorkers=" + h.Backend.Kubernetes.Resources.Limits["cpu"]; !slices.Contains(h.Commands, want) {
		t.Errorf("step harness-claude commands = %v, want %q", h.Commands, want)
	}
	for i, name := range []string{"ui-test-1", "ui-test-2"} {
		s := pipelineStepNamed(t, name)
		want := fmt.Sprintf("pnpm run test --shard=%d/2 --maxWorkers=%s", i+1, s.Backend.Kubernetes.Resources.Limits["cpu"])
		if !slices.Contains(s.Commands, want) {
			t.Errorf("step %s commands = %v, want %q", name, s.Commands, want)
		}
	}
}

// UnmarshalYAML decodes a step and records whether it has a depends_on key.
func (p *pipelineStep) UnmarshalYAML(n *yaml.Node) error {
	type plain pipelineStep
	if err := n.Decode((*plain)(p)); err != nil {
		return err
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == "depends_on" {
			p.HasDependsOn = true
		}
	}
	return nil
}

// TestBuildStepsDoNotWaitForTests pins IMM-2531: every build-* step carries an
// explicit `depends_on: []` and so starts beside the checks on a push. No
// build may depend on test, lint or any other check; deploy-dev (see
// TestDeployDevStep) is the only step that waits for them.
func TestBuildStepsDoNotWaitForTests(t *testing.T) {
	for _, name := range []string{"build-api", "build-ui", "build-harness-claude", "build-files"} {
		s := pipelineStepNamed(t, name)
		if !s.HasDependsOn || len(s.DependsOn) != 0 {
			t.Errorf("%s depends_on = %v (key present %v), want an explicit []", name, s.DependsOn, s.HasDependsOn)
		}
		if slices.Contains(s.DependsOn, "test") {
			t.Errorf("%s depends_on = %v, must not include test", name, s.DependsOn)
		}
	}
}

// TestCheckStepsRunInParallel pins that test-db, test-server, test, test-race,
// lint, ui-test-1, ui-test-2, ui-check and harness-claude
// carry an explicit `depends_on: []`. Woodpecker runs a workflow's steps one
// after another unless a step has depends_on; on a pull request the build
// and deploy steps that have one are filtered out, so without this the
// checks ran in sequence there.
func TestCheckStepsRunInParallel(t *testing.T) {
	for _, name := range []string{"test-db-1", "test-db-2", "test-server-1", "test-server-2", "test", "test-race", "lint", "ui-test-1", "ui-test-2", "ui-check", "harness-claude"} {
		s := pipelineStepNamed(t, name)
		if !s.HasDependsOn || len(s.DependsOn) != 0 {
			t.Errorf("step %s depends_on = %v (key present %v), want an explicit []", name, s.DependsOn, s.HasDependsOn)
		}
	}
}

// TestSqlcDriftStep pins IMM-2278: the sqlc-drift step regenerates db/sqlc
// with the pinned sqlc 1.31.1, fails on a diff against the committed files,
// and fails on an untracked generated file. It runs on pull requests and
// pushes, with an explicit `depends_on: []` so it starts with the checks.
func TestSqlcDriftStep(t *testing.T) {
	s := pipelineStepNamed(t, "sqlc-drift")
	if !s.HasDependsOn || len(s.DependsOn) != 0 {
		t.Errorf("sqlc-drift depends_on = %v (key present %v), want an explicit []", s.DependsOn, s.HasDependsOn)
	}
	if s.Backend.Kubernetes.Resources.Requests["cpu"] == "" {
		t.Error("sqlc-drift sets no cpu request")
	}
	// IMM-2543: the workspace is shared by every step, so a step that
	// regenerates db/sqlc in place lets a sibling compile ./db against a
	// half-written file (pipeline 1256). sqlc must run from a scratch copy
	// outside the workspace and the result be diffed against db/sqlc.
	gen, diff := -1, -1
	for i, c := range s.Commands {
		if strings.Contains(c, "ci-sqlc.sh") && strings.Contains(c, "generate") {
			gen = i
			if !strings.HasPrefix(c, `cd "$${T}" &&`) {
				t.Errorf("sqlc-drift generate command %q does not cd into the scratch copy first, it regenerates in place", c)
			}
		}
		if strings.HasPrefix(c, "diff -r db/sqlc ") {
			diff = i
		}
	}
	if gen < 0 {
		t.Errorf("sqlc-drift commands = %v, no ci-sqlc.sh generate", s.Commands)
	}
	if diff < 0 || diff < gen {
		t.Errorf("sqlc-drift does not diff db/sqlc against the scratch copy after generating (generate %d, diff %d)", gen, diff)
	}
}

// TestCISqlcScript pins IMM-2543: scripts/ci-sqlc.sh builds the pinned sqlc
// once, keeps it under a path that names the version, reuses it, and passes
// its arguments through, so the sqlc-drift step still regenerates on every
// run (the diff checks after it are what fail on drift). A stub `go` that
// writes a fake sqlc and counts its own calls stands in for the toolchain.
func TestCISqlcScript(t *testing.T) {
	script, err := filepath.Abs("scripts/ci-sqlc.sh")
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(script); err != nil {
		t.Fatalf("stat %s: %v", script, err)
	} else if info.Mode()&0o111 == 0 {
		t.Errorf("%s is not executable", script)
	}
	src, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "SQLC_VERSION=${SQLC_VERSION:-v1.31.1}") {
		t.Error("ci-sqlc.sh does not pin sqlc v1.31.1")
	}

	bin := t.TempDir()
	calls := filepath.Join(t.TempDir(), "go-calls")
	stub := `#!/bin/sh
echo "$@" >> "` + calls + `"
printf '#!/bin/sh\necho sqlc-ran "$@"\n' > "$GOBIN/sqlc"
chmod +x "$GOBIN/sqlc"
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(t.TempDir(), "tools")
	// Leaked build directories: one old, one fresh. Only the old goes.
	oldLeak := filepath.Join(tools, "sqlc-v1.31.1.build.OLD")
	freshLeak := filepath.Join(tools, "sqlc-v1.31.1.build.NEW")
	for _, d := range []string{oldLeak, freshLeak} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hourAgo := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldLeak, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	run := func() string {
		t.Helper()
		cmd := exec.Command("sh", script, "generate")
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "CI_TOOLS_DIR="+tools)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("ci-sqlc.sh: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := run(); got != "sqlc-ran generate" {
		t.Errorf("first run printed %q, want the built sqlc run with generate", got)
	}
	if _, err := os.Stat(filepath.Join(tools, "sqlc-v1.31.1", "sqlc")); err != nil {
		t.Errorf("binary not cached under a versioned path: %v", err)
	}
	if got := run(); got != "sqlc-ran generate" {
		t.Errorf("second run printed %q, want the cached sqlc run with generate", got)
	}
	if _, err := os.Stat(oldLeak); !os.IsNotExist(err) {
		t.Errorf("a build directory older than an hour survived the sweep: %v", err)
	}
	if _, err := os.Stat(freshLeak); err != nil {
		t.Errorf("a fresh build directory was swept: %v", err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\n"); n != 1 {
		t.Errorf("go was called %d times over two runs, want 1 (second run uses the cache): %q", n, data)
	}
	if !strings.Contains(string(data), "install github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1") {
		t.Errorf("go call = %q, want an install of sqlc@v1.31.1", data)
	}
}

// milliCPU parses a Kubernetes CPU quantity such as "2" or "500m".
func milliCPU(t *testing.T, q string) int {
	t.Helper()
	if strings.HasSuffix(q, "m") {
		n, err := strconv.Atoi(strings.TrimSuffix(q, "m"))
		if err != nil {
			t.Fatalf("cpu quantity %q: %v", q, err)
		}
		return n
	}
	n, err := strconv.Atoi(q)
	if err != nil {
		t.Fatalf("cpu quantity %q: %v", q, err)
	}
	return n * 1000
}

// TestAPIDockerfile pins deploy/api.Dockerfile (IMM-2290): it compiles the
// binary the repository actually has, ./cmd/huddle-go, copies that same
// binary into a distroless non-root runtime stage and runs `serve`. The
// stage is named runtime because build-api passes --opt target=runtime.
func TestAPIDockerfile(t *testing.T) {
	data, err := os.ReadFile("deploy/api.Dockerfile")
	if err != nil {
		t.Fatalf("read deploy/api.Dockerfile: %v", err)
	}
	s := string(data)
	for _, want := range []string{
		"FROM golang:1.26 AS build",
		"-o /out/huddle-go ./cmd/huddle-go",
		"FROM gcr.io/distroless/static-debian12:nonroot AS runtime",
		"COPY --from=build /out/huddle-go /usr/local/bin/huddle-go",
		"USER nonroot:nonroot",
		`ENTRYPOINT ["/usr/local/bin/huddle-go"]`,
		`CMD ["serve"]`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("api.Dockerfile is missing %q", want)
		}
	}
	if _, err := os.Stat("cmd/huddle-go/main.go"); err != nil {
		t.Errorf("api.Dockerfile builds ./cmd/huddle-go, which has no main.go: %v", err)
	}
}

// TestUIDockerfile pins deploy/ui.Dockerfile: install from the lockfile,
// build the static site, serve it from an unprivileged nginx with
// deploy/ui-nginx.conf, in a stage named runtime (build-ui's target).
func TestUIDockerfile(t *testing.T) {
	data, err := os.ReadFile("deploy/ui.Dockerfile")
	if err != nil {
		t.Fatalf("read deploy/ui.Dockerfile: %v", err)
	}
	s := string(data)
	for _, want := range []string{
		"FROM node:22.23.4-bookworm AS build",
		"pnpm install --frozen-lockfile",
		"RUN pnpm build",
		"AS runtime",
		"nginx-unprivileged",
		"COPY deploy/ui-nginx.conf /etc/nginx/conf.d/default.conf",
		"COPY --from=build /src/ui/build /usr/share/nginx/html",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("ui.Dockerfile is missing %q", want)
		}
	}
}

// TestDockerignoreKeepsWorkspaceOut pins that a local go.work never reaches
// the image build context, as in the template's .dockerignore.
func TestDockerignoreKeepsWorkspaceOut(t *testing.T) {
	data, err := os.ReadFile(".dockerignore")
	if err != nil {
		t.Fatalf("read .dockerignore: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	for _, want := range []string{"go.work", "go.work.sum"} {
		if !slices.Contains(lines, want) {
			t.Errorf(".dockerignore is missing %q", want)
		}
	}
}

// TestCICacheGuard pins the trim guard for the shared ci-cache volume
// (IMM-2411). Every step that mounts ci-cache runs scripts/ci-cache-guard.sh
// as its first command, before any go or pnpm work, so a step added later
// cannot fill the volume unguarded. The test finds those steps by their
// mount rather than by name. It then runs the script against a scratch
// GOCACHE: over the limit the cache is trimmed, under it the cache is kept,
// and a missing or unmeasurable cache never fails.
func TestCICacheGuard(t *testing.T) {
	const volume = "ci-cache:/ci-cache"
	const guard = "sh scripts/ci-cache-guard.sh"

	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatalf("read .woodpecker.yml: %v", err)
	}
	var doc struct {
		Steps []pipelineStep `yaml:"steps"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse .woodpecker.yml: %v", err)
	}
	mounted := 0
	for _, s := range doc.Steps {
		if !slices.Contains(s.Volumes, volume) {
			continue
		}
		mounted++
		if len(s.Commands) == 0 || s.Commands[0] != guard {
			first := ""
			if len(s.Commands) > 0 {
				first = s.Commands[0]
			}
			t.Errorf("step %s mounts ci-cache but its first command is %q, want %q", s.Name, first, guard)
		}
	}
	if mounted == 0 {
		t.Fatal("no step mounts ci-cache, so the guard test checked nothing")
	}

	script := "scripts/ci-cache-guard.sh"
	if info, err := os.Stat(script); err != nil {
		t.Fatalf("stat %s: %v", script, err)
	} else if info.Mode()&0o111 == 0 {
		t.Errorf("%s is not executable", script)
	}

	run := func(t *testing.T, env map[string]string) (string, error) {
		t.Helper()
		cmd := exec.Command("sh", script)
		cmd.Env = os.Environ()
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	cacheWithBytes := func(t *testing.T, mib int) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "go-build")
		if err := os.MkdirAll(filepath.Join(dir, "ab"), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(dir, "ab", "entry"))
		if err != nil {
			t.Fatal(err)
		}
		// Real bytes, not Truncate: du counts allocated blocks, and a sparse
		// file measures as zero.
		if _, err := f.Write(make([]byte, mib<<20)); err != nil {
			t.Fatal(err)
		}
		f.Close()
		return dir
	}

	t.Run("over the limit is trimmed", func(t *testing.T) {
		dir := cacheWithBytes(t, 3)
		out, err := run(t, map[string]string{"GOCACHE": dir, "CI_CACHE_GO_BUILD_MAX_MIB": "1"})
		if err != nil {
			t.Fatalf("guard failed: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "ab", "entry")); !os.IsNotExist(err) {
			t.Errorf("entry survived a trim over the limit: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "ab")); err != nil {
			t.Errorf("fan-out directory removed by the trim: %v", err)
		}
	})

	t.Run("under the limit is kept", func(t *testing.T) {
		dir := cacheWithBytes(t, 1)
		out, err := run(t, map[string]string{"GOCACHE": dir, "CI_CACHE_GO_BUILD_MAX_MIB": "5"})
		if err != nil {
			t.Fatalf("guard failed: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "ab", "entry")); err != nil {
			t.Errorf("entry removed under the limit: %v", err)
		}
	})

	t.Run("a second guard inside the interval skips the measurement", func(t *testing.T) {
		dir := cacheWithBytes(t, 3)
		env := map[string]string{"GOCACHE": dir, "CI_CACHE_GO_BUILD_MAX_MIB": "1"}
		// The first guard claims the lock and trims. Put an over-limit entry
		// back: the second guard, starting at once, must leave it alone.
		if out, err := run(t, env); err != nil {
			t.Fatalf("first guard failed: %v\n%s", err, out)
		}
		entry := filepath.Join(dir, "ab", "entry")
		if err := os.WriteFile(entry, make([]byte, 3<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := run(t, env)
		if err != nil {
			t.Fatalf("second guard failed: %v\n%s", err, out)
		}
		if _, err := os.Stat(entry); err != nil {
			t.Errorf("second guard trimmed inside the interval: %v\n%s", err, out)
		}
		if !strings.Contains(out, "skipping") {
			t.Errorf("second guard did not say it skipped: %s", out)
		}
	})

	t.Run("an expired lock is claimed again", func(t *testing.T) {
		dir := cacheWithBytes(t, 3)
		lock := filepath.Join(filepath.Dir(dir), ".ci-cache-guard.lock")
		if err := os.Mkdir(lock, 0o755); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(lock, old, old); err != nil {
			t.Fatal(err)
		}
		out, err := run(t, map[string]string{"GOCACHE": dir, "CI_CACHE_GO_BUILD_MAX_MIB": "1"})
		if err != nil {
			t.Fatalf("guard failed: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "ab", "entry")); !os.IsNotExist(err) {
			t.Errorf("guard did not trim past an expired lock: %v\n%s", err, out)
		}
	})

	// IMM-2545: past the limit the guard evicts the oldest files down to a
	// low-water mark instead of discarding the cache.
	t.Run("over the limit evicts the oldest files to the low-water mark", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "go-build")
		// Names are deliberately not in mtime order, so a sort by name or by
		// creation order cannot pass for a sort by mtime.
		names := []string{"0a/e07", "ff/e03", "3c/e11", "ff/e01", "0a/e09", "3c/e05", "3c/e02", "0a/e12", "ff/e08", "3c/e04", "0a/e06", "ff/e10"}
		base := time.Now().Add(-48 * time.Hour)
		// 12 files of 2 MiB = 24 MiB over a 10 MiB limit; low-water 70% = 7 MiB,
		// so 17 MiB must go: the 9 oldest, leaving the 3 newest (6 MiB).
		for i, n := range names {
			f := filepath.Join(dir, n)
			if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f, make([]byte, 2<<20), 0o644); err != nil {
				t.Fatal(err)
			}
			mt := base.Add(time.Duration(i) * time.Hour)
			if err := os.Chtimes(f, mt, mt); err != nil {
				t.Fatal(err)
			}
		}
		// Neighbours on the same volume must never be touched.
		for _, n := range []string{"go-mod/pkg", "pnpm-store/f", "tools/bin"} {
			f := filepath.Join(root, n)
			if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f, make([]byte, 1<<20), 0o644); err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-1000 * time.Hour)
			if err := os.Chtimes(f, old, old); err != nil {
				t.Fatal(err)
			}
		}
		out, err := run(t, map[string]string{"GOCACHE": dir, "CI_CACHE_GO_BUILD_MAX_MIB": "10"})
		if err != nil {
			t.Fatalf("guard failed: %v\n%s", err, out)
		}
		// names[i] has mtime base+i hours, so the oldest 9 are indexes 0-8.
		for i, n := range names {
			_, err := os.Stat(filepath.Join(dir, n))
			if i < 9 && !os.IsNotExist(err) {
				t.Errorf("old entry %s (age rank %d) survived: %v", n, i, err)
			}
			if i >= 9 && err != nil {
				t.Errorf("new entry %s (age rank %d) was evicted: %v", n, i, err)
			}
		}
		var left int64
		filepath.WalkDir(dir, func(_ string, d os.DirEntry, _ error) error {
			if d != nil && !d.IsDir() {
				fi, _ := d.Info()
				left += fi.Size()
			}
			return nil
		})
		if left > 7<<20 {
			t.Errorf("cache is %d bytes after the trim, want at most the 7 MiB low-water mark", left)
		}
		if left == 0 {
			t.Error("the whole cache was discarded, want the newest entries kept")
		}
		for _, n := range []string{"go-mod/pkg", "pnpm-store/f", "tools/bin"} {
			if _, err := os.Stat(filepath.Join(root, n)); err != nil {
				t.Errorf("neighbour %s was touched: %v", n, err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "0a")); err != nil {
			t.Errorf("fan-out directory removed: %v", err)
		}
		if !strings.Contains(out, "newer entries kept") {
			t.Errorf("log does not say warm entries were kept: %s", out)
		}
	})

	t.Run("a missing cache never fails", func(t *testing.T) {
		out, err := run(t, map[string]string{"GOCACHE": filepath.Join(t.TempDir(), "absent")})
		if err != nil {
			t.Fatalf("guard failed on a missing cache: %v\n%s", err, out)
		}
	})
}

// TestGoTestStepsSplitThePackages pins IMM-2525: the Go tests run as four
// parallel steps, and between them they name every package exactly once.
// test-db and test-server run the two slow Postgres packages with t.Parallel
// and a -parallel cap; test runs everything else, selected by excluding those
// two so a new package is covered without editing the pipeline, and then the
// -race enforcer run. Splitting one step in three must not lose a package
// (a dropped test-server would leave 900 tests unrun and every step green).
func TestGoTestStepsSplitThePackages(t *testing.T) {
	pkgCommand := func(step, want string) {
		t.Helper()
		if !slices.Contains(pipelineStepNamed(t, step).Commands, want) {
			t.Errorf("step %s commands = %v, want %q", step, pipelineStepNamed(t, step).Commands, want)
		}
	}
	// IMM-2543: db and server each run as two shards (scripts/ci-go-shard.sh,
	// pinned by TestCIGoShardScript to cover every test exactly once).
	for _, pkg := range []string{"db", "server"} {
		for i := 1; i <= 2; i++ {
			pkgCommand(fmt.Sprintf("test-%s-%d", pkg, i), fmt.Sprintf("sh scripts/ci-go-shard.sh ./%s %d 2 -timeout 20m -parallel 8", pkg, i))
		}
	}
	rest := "go test -timeout 20m $(go list ./... | grep -v -e '/db$' -e '/server$')"
	pkgCommand("test", rest)
	pkgCommand("test-race", "go test -race -count=1 -timeout 300s -run 'TestEnforcerConcurrentUse|TestUnbindPeersAtOnce' ./db")
	// The exclusions in the rest command are exactly the two packages the
	// other steps run.
	for _, pkg := range []string{"./db", "./server"} {
		if !strings.Contains(rest, "-e '/"+strings.TrimPrefix(pkg, "./")+"$'") {
			t.Errorf("the rest command does not exclude %s", pkg)
		}
	}
	// The textual checks above pin the commands; this pins what they mean:
	// resolved against `go list ./...`, test-db, test-server and test run
	// every package of the module exactly once between them (IMM-2544).
	all := goListPackages(t)
	ran := map[string]int{}
	for _, pkg := range packagesRunBy(t, []string{"test-db-1", "test-db-2", "test-server-1", "test-server-2", "test"}, all) {
		ran[pkg]++
	}
	for _, pkg := range all {
		if ran[pkg] != 1 {
			t.Errorf("package %s runs %d times across the test-db, test-server and test steps, want exactly once", pkg, ran[pkg])
		}
	}
	if len(ran) != len(all) {
		t.Errorf("the steps run %d distinct packages, go list ./... has %d", len(ran), len(all))
	}
	// Every step needs the test services, so each checks the secrets first.
	for _, name := range []string{"test-db-1", "test-db-2", "test-server-1", "test-server-2", "test", "test-race"} {
		if !slices.ContainsFunc(pipelineStepNamed(t, name).Commands, func(c string) bool {
			return strings.Contains(c, "HUDDLE_TEST_DATABASE_URL HUDDLE_TEST_REDIS_ADDR HUDDLE_TEST_REDIS_PASSWORD")
		}) {
			t.Errorf("step %s does not check the test service secrets", name)
		}
		for _, key := range []string{"HUDDLE_TEST_DATABASE_URL", "HUDDLE_TEST_REDIS_ADDR", "HUDDLE_TEST_REDIS_PASSWORD"} {
			if _, ok := pipelineStepNamed(t, name).Environment[key]; !ok {
				t.Errorf("step %s does not set %s", name, key)
			}
		}
	}
}

// TestCIGoShardScript pins IMM-2543: scripts/ci-go-shard.sh splits a
// package's tests so the two shards are disjoint and together run every test
// once. It runs the real script against a scratch module of seven tests, an
// example and a subtest, with -v, and compares the names that ran.
func TestCIGoShardScript(t *testing.T) {
	script, err := filepath.Abs("scripts/ci-go-shard.sh")
	if err != nil {
		t.Fatal(err)
	}
	mod := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(mod, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module shardprobe\n\ngo 1.22\n")
	var src strings.Builder
	src.WriteString("package shardprobe\n\nimport \"testing\"\n\n")
	want := map[string]bool{"Example": true}
	for i := 1; i <= 7; i++ {
		fmt.Fprintf(&src, "func TestProbe%d(t *testing.T) { t.Run(\"sub\", func(t *testing.T) {}) }\n", i)
		want[fmt.Sprintf("TestProbe%d", i)] = true
	}
	src.WriteString("\nfunc Example() {\n\t// Output:\n}\n")
	write("probe_test.go", src.String())

	ran := func(shard string) map[string]bool {
		t.Helper()
		cmd := exec.Command("sh", script, ".", shard, "2", "-v", "-count=1")
		cmd.Dir = mod
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("shard %s: %v\n%s", shard, err, out)
		}
		got := map[string]bool{}
		for _, line := range strings.Split(string(out), "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "--- PASS: "); ok {
				got[strings.Fields(rest)[0]] = true
			}
		}
		return got
	}
	one, two := ran("1"), ran("2")
	for name := range want {
		if one[name] == two[name] {
			t.Errorf("%s ran in shard 1 = %v and shard 2 = %v, want exactly one", name, one[name], two[name])
		}
	}
	if len(one) == 0 || len(two) == 0 {
		t.Errorf("a shard ran nothing: shard 1 %v, shard 2 %v", one, two)
	}
	if !one["TestProbe1/sub"] && !two["TestProbe1/sub"] {
		t.Error("a subtest did not run with its parent")
	}

	for _, args := range [][]string{{".", "0", "2"}, {".", "3", "2"}, {".", "x", "2"}, {"."}} {
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		cmd.Dir = mod
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("script %v succeeded, want a failure:\n%s", args, out)
		}
	}
	// A package with no tests must fail rather than run nothing.
	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, "go.mod"), []byte("module emptyprobe\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(empty, "x.go"), []byte("package emptyprobe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script, ".", "1", "2")
	cmd.Dir = empty
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("empty package succeeded, want a failure:\n%s", out)
	}
}

// goListPackages is `go list ./...` for the module under test.
func goListPackages(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("go", "list", "./...").Output()
	if err != nil {
		t.Fatalf("go list ./...: %v", err)
	}
	pkgs := strings.Fields(string(out))
	if len(pkgs) < 10 {
		t.Fatalf("go list ./... gave %d packages, want the whole module: %v", len(pkgs), pkgs)
	}
	return pkgs
}

// packagesRunBy resolves the `go test` command of a step to the packages it
// runs out of all (the import paths `go list ./...` gave). Two forms exist:
// explicit ./dir arguments, and the rest command, `$(go list ./... | grep -v
// -e PATTERN ...)`, which runs all but the packages matching a pattern.
func packagesRunBy(t *testing.T, steps []string, all []string) []string {
	t.Helper()
	module := goModulePath(t) + "/"
	var found []string
	// shards[pkg] is the set of shard numbers seen and of[pkg] the shard
	// count they claim (IMM-2543: `sh scripts/ci-go-shard.sh ./db 1 2 ...`).
	shards := map[string]map[int]bool{}
	of := map[string]int{}
	shardForm := regexp.MustCompile(`^sh scripts/ci-go-shard\.sh (\./\S+) (\d+) (\d+)( |$)`)
	for _, step := range steps {
		for _, c := range pipelineStepNamed(t, step).Commands {
			if m := shardForm.FindStringSubmatch(c); m != nil {
				pkg := module + strings.TrimPrefix(m[1], "./")
				i, _ := strconv.Atoi(m[2])
				n, _ := strconv.Atoi(m[3])
				if shards[pkg] == nil {
					shards[pkg] = map[int]bool{}
				}
				if of[pkg] != 0 && of[pkg] != n {
					t.Errorf("package %s is sharded %d and %d ways", pkg, of[pkg], n)
				}
				of[pkg] = n
				shards[pkg][i] = true
				continue
			}
			if !strings.HasPrefix(c, "go test ") || strings.Contains(c, "-race") {
				continue
			}
			if strings.Contains(c, "$(go list ./... | grep -v") {
				var skip []*regexp.Regexp
				for _, m := range regexp.MustCompile(`-e '([^']*)'`).FindAllStringSubmatch(c, -1) {
					skip = append(skip, regexp.MustCompile(m[1]))
				}
				for _, pkg := range all {
					if !slices.ContainsFunc(skip, func(re *regexp.Regexp) bool { return re.MatchString(pkg) }) {
						found = append(found, pkg)
					}
				}
				continue
			}
			for _, f := range strings.Fields(c) {
				if strings.HasPrefix(f, "./") {
					found = append(found, module+strings.TrimPrefix(f, "./"))
				}
			}
		}
	}
	// A sharded package counts once, and only if every shard 1..N is there.
	for pkg, seen := range shards {
		for i := 1; i <= of[pkg]; i++ {
			if !seen[i] {
				t.Errorf("package %s is split %d ways but shard %d is missing: its tests are not all run", pkg, of[pkg], i)
			}
		}
		found = append(found, pkg)
	}
	if len(found) == 0 {
		t.Fatalf("steps %v have no go test command naming packages", steps)
	}
	return found
}

// goModulePath is the module's import path.
func goModulePath(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "list", "-m").Output()
	if err != nil {
		t.Fatalf("go list -m: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// shardNames runs scripts/ci-go-shard.sh in print mode (no go test) over the
// names in list, with the costs file given, and returns the names of one
// shard, in the order the script printed them.
func shardNames(t *testing.T, pkg, shard, of, list, costs string) []string {
	t.Helper()
	script, err := filepath.Abs("scripts/ci-go-shard.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script, pkg, shard, of)
	cmd.Env = append(os.Environ(), "CI_GO_SHARD_PRINT=1", "CI_GO_SHARD_LIST_FILE="+list, "CI_GO_SHARD_COSTS="+costs)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("shard %s/%s of %s: %v", shard, of, pkg, err)
	}
	return strings.Fields(string(out))
}

// TestCIGoShardBalancesByCost pins IMM-2543: the shards are split by the
// seconds in the costs file, heaviest test first to the lightest shard, and
// not by position in the list. The list below is in an order a count split
// would put both heavy tests in shard 1 (positions 1 and 3).
func TestCIGoShardBalancesByCost(t *testing.T) {
	dir := t.TempDir()
	list := filepath.Join(dir, "list")
	costs := filepath.Join(dir, "costs")
	if err := os.WriteFile(list, []byte("TestHeavyA\nTestLightB\nTestHeavyC\nTestLightD\nTestNew\nTestLightE\nok  \tshardprobe\t0.1s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The costs file also holds a comment, another package's row and a
	// name the list does not have: none of them may matter.
	if err := os.WriteFile(costs, []byte("# a comment of three words\nprobe TestHeavyA 10\nprobe TestHeavyC 9\nprobe TestLightB 1\nprobe TestLightD 1\nprobe TestLightE 1\nother TestNew 500\nprobe TestGone 50\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	one := shardNames(t, "./probe", "1", "2", list, costs)
	two := shardNames(t, "./probe", "2", "2", list, costs)

	all := slices.Concat(one, two)
	slices.Sort(all)
	wantAll := []string{"TestHeavyA", "TestHeavyC", "TestLightB", "TestLightD", "TestLightE", "TestNew"}
	if !slices.Equal(all, wantAll) {
		t.Fatalf("shards 1 and 2 hold %v, want every test exactly once: %v", all, wantAll)
	}
	// On a tie (both shards empty) the lowest shard wins.
	if !slices.Contains(one, "TestHeavyA") {
		t.Errorf("the heaviest test is not in shard 1: shard 1 %v, shard 2 %v", one, two)
	}
	if slices.Contains(one, "TestHeavyA") == slices.Contains(one, "TestHeavyC") {
		t.Errorf("the two heavy tests share a shard: shard 1 %v, shard 2 %v", one, two)
	}
	// TestNew is not costed for package probe (the 500 row is for "other"),
	// so it weighs 0.1 and is still run, once.
	if slices.Contains(one, "TestNew") == slices.Contains(two, "TestNew") {
		t.Errorf("TestNew ran in shard 1 = %v and shard 2 = %v, want exactly one", slices.Contains(one, "TestNew"), slices.Contains(two, "TestNew"))
	}
	// Tests of equal weight keep the order the list gave, not name order.
	if err := os.WriteFile(list, []byte("TestZeta\nTestAlpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := shardNames(t, "./probe", "1", "2", list, costs); !slices.Equal(got, []string{"TestZeta"}) {
		t.Errorf("shard 1 of two equal tests listed Zeta, Alpha = %v, want [TestZeta]", got)
	}
	if err := os.WriteFile(list, []byte("TestHeavyA\nTestLightB\nTestHeavyC\nTestLightD\nTestNew\nTestLightE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A costs file that is missing must still run every test once.
	one = shardNames(t, "./probe", "1", "2", list, filepath.Join(dir, "absent"))
	two = shardNames(t, "./probe", "2", "2", list, filepath.Join(dir, "absent"))
	all = slices.Concat(one, two)
	slices.Sort(all)
	if !slices.Equal(all, wantAll) || len(one) == 0 || len(two) == 0 {
		t.Errorf("without a costs file shard 1 %v and shard 2 %v, want every test once and neither empty", one, two)
	}
}

// TestCIGoShardCosts pins IMM-2543: the committed scripts/ci-go-shard-costs.txt
// is well formed, covers every sharded package, and the split it gives is
// balanced (by its own numbers) and exact (each name in one shard). It does
// not check the numbers are current; a stale file only makes the split worse.
func TestCIGoShardCosts(t *testing.T) {
	data, err := os.ReadFile("scripts/ci-go-shard-costs.txt")
	if err != nil {
		t.Fatal(err)
	}
	cost := map[string]map[string]float64{}
	for i, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 {
			t.Fatalf("costs line %d %q: want <package> <test> <seconds>", i+1, line)
		}
		sec, err := strconv.ParseFloat(f[2], 64)
		if err != nil || sec <= 0 {
			t.Fatalf("costs line %d %q: seconds must be a positive number", i+1, line)
		}
		if !regexp.MustCompile(`^(Test|Example|Fuzz)\w*$`).MatchString(f[1]) {
			t.Errorf("costs line %d: %q is not a test name", i+1, f[1])
		}
		if cost[f[0]] == nil {
			cost[f[0]] = map[string]float64{}
		}
		if _, dup := cost[f[0]][f[1]]; dup {
			t.Errorf("costs line %d: %s %s is listed twice", i+1, f[0], f[1])
		}
		cost[f[0]][f[1]] = sec
	}

	for _, pkg := range []string{"db", "server"} {
		if len(cost[pkg]) < 50 {
			t.Fatalf("costs for %s hold %d tests, want the measured set", pkg, len(cost[pkg]))
		}
		var names []string
		for name := range cost[pkg] {
			names = append(names, name)
		}
		slices.Sort(names)
		// Unlisted tests (the many under 0.3s) are part of the real list.
		for i := 0; i < 300; i++ {
			names = append(names, fmt.Sprintf("TestTiny%03d", i))
		}
		slices.Sort(names)
		list := filepath.Join(t.TempDir(), "list")
		if err := os.WriteFile(list, []byte(strings.Join(names, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		const shards = 2
		var seen []string
		load := make([]float64, shards)
		for s := 1; s <= shards; s++ {
			for _, name := range shardNames(t, "./"+pkg, strconv.Itoa(s), strconv.Itoa(shards), list, "scripts/ci-go-shard-costs.txt") {
				seen = append(seen, name)
				if c, ok := cost[pkg][name]; ok {
					load[s-1] += c
				} else {
					load[s-1] += 0.1
				}
			}
		}
		slices.Sort(seen)
		if !slices.Equal(seen, names) {
			t.Errorf("%s: the shards hold %d names, want each of the %d once", pkg, len(seen), len(names))
		}
		lo, hi := slices.Min(load), slices.Max(load)
		if hi > lo*1.05 {
			t.Errorf("%s: shard loads %v differ by more than 5%%", pkg, load)
		}
	}
}

// TestNoWoodpeckerPullRequestTrigger is the regression guard for IMM-2984:
// pull request checks run on GitHub Actions only (docs/ci-fork-prs.md), so no
// part of .woodpecker.yml may name a pull request event. A fork PR ships its
// own .woodpecker.yml, so this file cannot restrict one; the point is that
// re-enabling PR events on the Woodpecker server would run nothing from this
// file, and so no step with secrets or the ci-cache volume. The workflow
// when:, every clone when: and every step when: are checked, with the event
// as a string or a list and by prefix (pull_request, pull_request_closed,
// pull_request_metadata), and a step with no when: is rejected because it
// would inherit the workflow's. The non-comment text is checked by prefix too.
func TestNoWoodpeckerPullRequestTrigger(t *testing.T) {
	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatalf("read .woodpecker.yml: %v", err)
	}
	type whenList []map[string]any
	var doc struct {
		When  whenList `yaml:"when"`
		Clone []struct {
			Name string   `yaml:"name"`
			When whenList `yaml:"when"`
		} `yaml:"clone"`
		Steps []struct {
			Name    string   `yaml:"name"`
			When    whenList `yaml:"when"`
			Volumes []string `yaml:"volumes"`
		} `yaml:"steps"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse .woodpecker.yml: %v", err)
	}
	isPR := func(ev any) bool {
		switch v := ev.(type) {
		case string:
			return strings.HasPrefix(v, "pull_request")
		case []any:
			for _, e := range v {
				if str, ok := e.(string); ok && strings.HasPrefix(str, "pull_request") {
					return true
				}
			}
		}
		return false
	}
	admits := func(when whenList) bool {
		for _, w := range when {
			if isPR(w["event"]) {
				return true
			}
		}
		return false
	}
	if admits(doc.When) {
		t.Errorf("workflow when %v admits a pull request event", doc.When)
	}
	for _, c := range doc.Clone {
		if admits(c.When) {
			t.Errorf("clone %s when %v admits a pull request event", c.Name, c.When)
		}
	}
	for _, s := range doc.Steps {
		if admits(s.When) {
			t.Errorf("step %s when %v admits a pull request event", s.Name, s.When)
		}
		if len(s.When) == 0 {
			t.Errorf("step %s has no when:; it would inherit the workflow when", s.Name)
		}
		isShip := strings.HasPrefix(s.Name, "build-") || strings.HasPrefix(s.Name, "deploy-")
		if isShip && slices.Contains(s.Volumes, "ci-cache:/ci-cache") {
			t.Errorf("step %s mounts ci-cache; build and deploy steps must not", s.Name)
		}
	}
	for n, line := range strings.Split(string(data), "\n") {
		code, _, _ := strings.Cut(line, "#")
		if strings.Contains(code, "pull_request") {
			t.Errorf(".woodpecker.yml line %d still spells a pull request event: %s", n+1, strings.TrimSpace(line))
		}
	}
}

// TestBuildCatalogImagesStep pins IMM-3053: every docker/<type> catalog image
// is rebuilt on the commit's stock harness digest in one sequential step that
// waits for build-harness-claude, pushes by digest, hands the type=reference
// list to deploy-dev and holds no credential but the registry.
func TestBuildCatalogImagesStep(t *testing.T) {
	step := pipelineStepNamed(t, "build-catalog-images")
	if want := []map[string]string{{"event": "push", "branch": "main"}}; !reflect.DeepEqual(step.When, want) {
		t.Errorf("build-catalog-images when = %v, want exactly %v (push to main only)", step.When, want)
	}
	if !reflect.DeepEqual(step.DependsOn, []string{"build-harness-claude"}) {
		t.Errorf("build-catalog-images depends_on = %v, want [build-harness-claude]: its base is that step's digest", step.DependsOn)
	}
	wantDeploySecret(t, "build-catalog-images", step, "REGISTRY", "huddle_go_registry")
	for k := range step.Environment {
		if k != "REGISTRY" && k != "BUILDKIT_HOST" {
			t.Errorf("build-catalog-images environment holds %q: it may hold the registry and buildkit address only", k)
		}
	}
	cmds := strings.Join(step.Commands, "\n")
	for _, w := range []string{
		"for DF in docker/*/Dockerfile; do",
		`--opt build-arg:HARNESS_IMAGE="$${BASE}"`,
		`BASE="$${REGISTRY}/huddle-go-harness-claude@$${HARNESS_DIGEST}"`,
		"/huddle-go-harness-$${1}:$${CI_COMMIT_SHA}",
		"push=true",
		"--metadata-file /tmp/image.json",
		`grep -Eq '^sha256:[0-9a-f]{64}$'`,
		"> .type-images",
		`FLOATING="$${REGISTRY}/huddle-go-harness-$${1}:main"`,
		`name=$${IMAGE},$${FLOATING}`,
	} {
		if !strings.Contains(cmds, w) {
			t.Errorf("build-catalog-images commands are missing %q", w)
		}
	}
	if strings.Contains(cmds, " & ") {
		t.Error("build-catalog-images backgrounds a build: the types must build one after another")
	}
	// deploy-dev renders the list into api.yaml and records it for prod;
	// deploy-prod renders what was recorded.
	dev := strings.Join(pipelineStepNamed(t, "deploy-dev").Commands, "\n")
	prod := strings.Join(pipelineStepNamed(t, "deploy-prod").Commands, "\n")
	for name, c := range map[string]string{"deploy-dev": dev, "deploy-prod": prod} {
		for _, w := range []string{"s#types-set-by-pipeline#$${TYPE_IMAGES}#", "HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES, value:"} {
			if !strings.Contains(c, w) {
				t.Errorf("%s commands are missing %q", name, w)
			}
		}
	}
	if !strings.Contains(dev, `\"types\":\"$${TYPE_IMAGES}\"`) || !strings.Contains(prod, "{.data.types}") {
		t.Error("deploy-dev must record the list in the digests ConfigMap and deploy-prod must read it back")
	}
	// Every docker/<type> folder with a Dockerfile is a valid type name, so
	// the step's own name check cannot fail a build on a folder name.
	dirs, err := filepath.Glob("docker/*/Dockerfile")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("docker/*/Dockerfile = %v, %v", dirs, err)
	}
	for _, d := range dirs {
		if typ := filepath.Base(filepath.Dir(d)); !regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`).MatchString(typ) {
			t.Errorf("%s: %q is not a valid catalog type name", d, typ)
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

// TestBuildCatalogImagesToleratesAFailedBuild (IMM-3053): a type whose build
// fails is logged loudly and left out of .type-images, and the step still
// exits 0, so one broken Dockerfile never blocks a deploy. A docker/claude
// folder is refused, because it would push over the stock image repository.
// The step's script runs against a fake buildctl.
func TestBuildCatalogImagesToleratesAFailedBuild(t *testing.T) {
	script := strings.ReplaceAll(strings.Join(pipelineStepNamed(t, "build-catalog-images").Commands, "\n"), "$$", "$")
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	for name, c := range map[string]struct {
		fail    string // types whose buildctl fails, space separated
		want    string // the .type-images content
		wantLog []string
	}{
		"all build": {"", "coding=r.example:5000/huddle-go-harness-coding@" + digest("d") + ",ops=r.example:5000/huddle-go-harness-ops@" + digest("d"), nil},
		"one fails": {"coding", "ops=r.example:5000/huddle-go-harness-ops@" + digest("d"), []string{"coding: catalog image build failed, its entries stay on their stored digest"}},
		"all fail":  {"coding ops", "", []string{"coding: catalog image build failed", "ops: catalog image build failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			work, bin := t.TempDir(), t.TempDir()
			for _, ty := range []string{"coding", "ops", "claude"} {
				writeFile(t, filepath.Join(work, "docker", ty, "Dockerfile"), "FROM scratch\n", 0o644)
			}
			writeFile(t, filepath.Join(work, ".harness-image-digest"), digest("c")+"\n", 0o644)
			writeFile(t, filepath.Join(bin, "buildctl"), `#!/bin/sh
for a; do
  case "$a" in
    context=docker/*) T=${a#context=docker/} ;;
  esac
done
META=
while [ $# -gt 0 ]; do [ "$1" = --metadata-file ] && META=$2; shift; done
case " $FAIL_TYPES " in *" $T "*) echo "buildctl: boom" >&2; exit 1 ;; esac
case "$T" in claude) echo "PUSHED CLAUDE" >> "$CALLS" ;; esac
printf '{"containerimage.digest": "%s"}' "$FAKE_DIGEST" > "$META"
`, 0o755)
			env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "REGISTRY=r.example:5000", "CI_COMMIT_SHA=" + commit1, "BUILDKIT_HOST=tcp://x:1",
				"FAIL_TYPES=" + c.fail, "FAKE_DIGEST=" + digest("d"), "CALLS=" + filepath.Join(work, "calls")}
			out, code := runSh(t, work, env, script)
			if code != 0 {
				t.Fatalf("exit %d, want 0 even with a failed build:\n%s", code, out)
			}
			got := strings.TrimSpace(mustRead(t, filepath.Join(work, ".type-images")))
			if got != c.want {
				t.Errorf(".type-images = %q, want %q", got, c.want)
			}
			for _, w := range append(c.wantLog, "docker/claude would overwrite the stock image repository") {
				if !strings.Contains(out, w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
			if _, err := os.Stat(filepath.Join(work, "calls")); err == nil {
				t.Error("docker/claude was built and pushed")
			}
		})
	}
}
