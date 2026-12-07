package huddle

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// deployEnv is one deployment of huddle-go: its manifest directory, the
// namespaces it uses, the identities in it and the prefix of its
// cluster-scoped admission policy names. The deploy tests run once per env.
type deployEnv struct {
	name     string
	dir      string // deploy/<name>
	ns       string // the app's namespace
	agentsNS string // where harness pods and project claims live
	deployer string // the deployer ServiceAccount
	deployNS string // the deployer's namespace: the app's, in both environments, so no step can name it (IMM-2444); each step uses its token
	step     string // the Woodpecker step that rolls the app out
	policy   string // admission policy name prefix
}

// apiUser is the API's ServiceAccount as admission sees it.
func (e deployEnv) apiUser() string { return "system:serviceaccount:" + e.ns + ":huddle-go-api" }

var (
	devEnv = deployEnv{
		name: "dev", dir: "deploy/dev", ns: "huddle-go-dev", agentsNS: "huddle-go-agents",
		deployer: "huddle-go-deployer", deployNS: "huddle-go-dev", step: "deploy-dev", policy: "huddle-go-api-",
	}
	prodEnv = deployEnv{
		name: "prod", dir: "deploy/prod", ns: "huddle-go-prod", agentsNS: "huddle-go-prod-agents",
		deployer: "huddle-go-prod-deployer", deployNS: "huddle-go-prod", step: "deploy-prod", policy: "huddle-go-prod-api-",
	}
	deployEnvs = []deployEnv{devEnv, prodEnv}
)

// forEachEnv runs f as a subtest per deployment.
func forEachEnv(t *testing.T, f func(t *testing.T, e deployEnv)) {
	for _, e := range deployEnvs {
		t.Run(e.name, func(t *testing.T) { f(t, e) })
	}
}

// prodFromDev is every difference between deploy/dev and deploy/prod
// outside comments and sealed secrets, as substring replacements applied to
// each string in dev's manifests. deploy/prod/README.md ("Differences from
// dev") lists the same table; a new difference goes in both.
var prodFromDev = []struct{ dev, prod string }{
	{"huddle-go-dev", "huddle-go-prod"},
	{"huddle-go-agents", "huddle-go-prod-agents"},
	{"huddle-go-deployer", "huddle-go-prod-deployer"},
	{"dev-services", "prod-services"},
	{"huddle-dev.immutablesoftware.dev", "huddle.immutablesoftware.dev"},
	{"huddle-go-api-project-claims", "huddle-go-prod-api-project-claims"},
	{"huddle-go-api-harness-pods", "huddle-go-prod-api-harness-pods"},
	{"huddle-go-api-agents-claims", "huddle-go-prod-api-agents-claims"},
	{"huddle-go-api-harness-netpols", "huddle-go-prod-api-harness-netpols"},
	{"huddle-go-api-agents-serviceaccounts", "huddle-go-prod-api-agents-serviceaccounts"},
	{"huddle-go-api-agents-secrets", "huddle-go-prod-api-agents-secrets"},
	{"huddle-go-api-egress-discovery", "huddle-go-prod-api-egress-discovery"},
	{"huddle-go-api-kube-bindings", "huddle-go-prod-api-kube-bindings"},
	{"huddle-go-api-storageclass-read", "huddle-go-prod-api-storageclass-read"},
	// The netpol policy's refusal message names the endpoint without "dev".
	{"and the dev llama-swap endpoint", "and the llama-swap endpoint"},
}

// prodValueOverrides are whole-value differences: a dev string equal to the
// key becomes the value in prod. HUDDLE_LOG_LEVEL debug is the only one.
var prodValueOverrides = map[string]string{"debug": "info"}

// prodFileSubstitutions are differences that hold in one file only. Empty
// since IMM-2444 moved dev's deployer out of woodpecker into huddle-go-dev,
// as prod's always was.
var prodFileSubstitutions = map[string][]struct{ dev, prod string }{}

// prodOnly are prod manifests dev has no counterpart for: the guard that
// no pod runs as the prod deployer (it also guards huddle-deployer, which
// is cluster-wide). Dev's own guard is devOnly.
var prodOnly = []string{"deployer-guard-policy.yaml"}

// devOnly are dev manifests prod has no counterpart for (IMM-2444): dev's
// deployer guard, and the digest record ConfigMap with the Roles that let
// the dev deployer write it and the prod deployer read it. Prod reads the
// record in huddle-go-dev; it keeps none of its own.
var devOnly = []string{"dev-deployer-guard-policy.yaml", "image-digests.yaml"}

// prodFileValueOverrides are whole-value differences that hold in one file
// only, so a dev value elsewhere is not touched. Since the prod files
// cutover (IMM-2437) put both environments on nfs and ReadWriteMany, its one
// entry is an identity: the netpol policy's hard floor (IMM-2462) is the
// same list in both environments, naming huddle-go-dev and huddle-go-agents
// in prod too, so the substitutions must leave it alone.
var prodFileValueOverrides = map[string]map[string]string{
	"agents-policy.yaml": {floorLiteral(): floorLiteral(), floorPrefixesLiteral(): floorPrefixesLiteral()},
}

// prodEnvOverrides names the container env vars whose prod value rightly
// differs from dev's, by variable name, so no other value is touched. Empty
// since 2026-11-19, when egress discovery was turned on in prod to match dev
// (IMM-2462; the owner applies prod's ClusterRole, ~/huddle-owner script 11).
var prodEnvOverrides = map[string]map[string]string{}

// setEnvValue sets value on every env entry {name: name} in v and returns how
// many it set.
func setEnvValue(v any, name, value string) int {
	n := 0
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			n += setEnvValue(e, name, value)
		}
	case map[string]any:
		if x["name"] == name {
			if _, ok := x["value"]; ok {
				x["value"] = value
				return 1
			}
		}
		for _, e := range x {
			n += setEnvValue(e, name, value)
		}
	}
	return n
}

// dropFloor blanks the floor literal, the one place prod rightly names dev's
// namespaces, for the checks that prod holds none of them.
func dropFloor(s string) string {
	if s == floorLiteral() || s == knownPrefixedLiteral() {
		return ""
	}
	return s
}

func toProdFile(file string) func(string) string {
	return func(s string) string {
		if v, ok := prodFileValueOverrides[file][s]; ok {
			return v
		}
		if _, ok := prodValueOverrides[s]; ok {
			return toProd(s)
		}
		// The list of namespaces matching a floor prefix names both
		// environments' own (huddle-go-dev and huddle-go-prod): the same
		// literal in dev and prod, so the substitutions must not touch it.
		if s == knownPrefixedLiteral() {
			return s
		}
		s = toProd(s)
		for _, r := range prodFileSubstitutions[file] {
			s = strings.ReplaceAll(s, r.dev, r.prod)
		}
		return s
	}
}

func toProd(s string) string {
	if v, ok := prodValueOverrides[s]; ok {
		return v
	}
	for _, r := range prodFromDev {
		s = strings.ReplaceAll(s, r.dev, r.prod)
	}
	return s
}

// mapStrings rewrites every string (keys included) in a decoded YAML value.
func mapStrings(v any, f func(string) string) any {
	switch x := v.(type) {
	case string:
		return f(x)
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = mapStrings(x[i], f)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			out[f(k)] = mapStrings(val, f)
		}
		return out
	default:
		return v
	}
}

func decodeAll(t *testing.T, path string) []any {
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

// manifestNames lists dir's .yaml files, split into sealed secrets and the rest.
func manifestNames(t *testing.T, dir string) (plain, sealed []string) {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range m {
		b := filepath.Base(p)
		if strings.HasSuffix(b, "-sealed.yaml") {
			sealed = append(sealed, b)
		} else {
			plain = append(plain, b)
		}
	}
	sort.Strings(plain)
	sort.Strings(sealed)
	return plain, sealed
}

// sealedPerEnvironment are SealedSecrets an admin seals in each environment
// separately, so their presence in one does not require the other.
var sealedPerEnvironment = []string{"files-token-agents-sealed.yaml", "files-token-api-sealed.yaml"}

// TestProdMirrorsDev pins deploy/prod as a mechanical copy of deploy/dev
// (IMM-2226): the same files, and each one, parsed, equal to dev's with
// only the prodFromDev and prodValueOverrides differences. So the dev tests
// that pin a validation, a resource size or a probe pin prod's too, and a
// change to one environment that is not made to the other fails here.
func TestProdMirrorsDev(t *testing.T) {
	devPlain, devSealed := manifestNames(t, devEnv.dir)
	devPlain = slices.DeleteFunc(devPlain, func(f string) bool { return slices.Contains(devOnly, f) })
	prodPlain, prodSealed := manifestNames(t, prodEnv.dir)
	prodPlain = slices.DeleteFunc(prodPlain, func(f string) bool { return slices.Contains(prodOnly, f) })
	if !reflect.DeepEqual(devPlain, prodPlain) {
		t.Errorf("deploy/prod manifests = %v, want dev's %v", prodPlain, devPlain)
	}
	// The broker token is sealed by hand, once per environment, by that
	// environment's runbook (README.md, "Files broker", step 5), so dev's can
	// exist before prod's. TestFilesTokenSealedSecrets checks each copy that
	// exists; this test only does not require prod to have one yet.
	perEnv := func(f string) bool { return slices.Contains(sealedPerEnvironment, f) }
	devSealed = slices.DeleteFunc(devSealed, perEnv)
	prodSealed = slices.DeleteFunc(prodSealed, perEnv)
	wantSealed := make([]string, 0, len(devSealed))
	for _, s := range devSealed {
		wantSealed = append(wantSealed, toProd(s))
	}
	sort.Strings(wantSealed)
	if !reflect.DeepEqual(prodSealed, wantSealed) {
		t.Errorf("deploy/prod sealed secrets = %v, want %v", prodSealed, wantSealed)
	}
	for _, f := range devPlain {
		if f == "namespace.yaml" {
			continue // dev's carries no difference worth a rule; pinned below
		}
		want := mapStrings(decodeAll(t, filepath.Join(devEnv.dir, f)), toProdFile(f))
		for name, val := range prodEnvOverrides[f] {
			if n := setEnvValue(want, name, val); n != 1 {
				t.Errorf("deploy/dev/%s: prod env override %s matched %d env entries, want exactly 1", f, name, n)
			}
		}
		got := decodeAll(t, filepath.Join(prodEnv.dir, f))
		if !reflect.DeepEqual(got, want) {
			gb, _ := yaml.Marshal(got)
			wb, _ := yaml.Marshal(want)
			t.Errorf("deploy/prod/%s differs from deploy/dev/%s beyond the prod substitutions\n--- got\n%s\n--- want\n%s", f, f, gb, wb)
		}
	}
	ns := decodeAll(t, filepath.Join(prodEnv.dir, "namespace.yaml"))
	if len(ns) != 1 || !reflect.DeepEqual(ns[0], mapStrings(decodeAll(t, filepath.Join(devEnv.dir, "namespace.yaml"))[0], toProd)) {
		t.Errorf("deploy/prod/namespace.yaml = %v, want dev's renamed to huddle-go-prod", ns)
	}
}

// TestProdSubstitutionsTakeHold guards the mirror test against a vacuous
// pass: if a substitution stopped matching dev, toProd would leave dev's
// value and a prod file that kept it would still compare equal. Each
// replacement must change something in dev, and prod must hold none of
// dev's names.
func TestProdSubstitutionsTakeHold(t *testing.T) {
	devPlain, _ := manifestNames(t, devEnv.dir)
	devPlain = slices.DeleteFunc(devPlain, func(f string) bool { return slices.Contains(devOnly, f) })
	var dev, prod strings.Builder
	for _, f := range devPlain {
		for _, d := range decodeAll(t, filepath.Join(devEnv.dir, f)) {
			b, _ := yaml.Marshal(mapStrings(d, dropFloor))
			dev.Write(b)
		}
		for _, d := range decodeAll(t, filepath.Join(prodEnv.dir, f)) {
			b, _ := yaml.Marshal(mapStrings(d, dropFloor))
			prod.Write(b)
		}
	}
	for _, r := range prodFromDev {
		if !strings.Contains(dev.String(), r.dev) {
			t.Errorf("substitution %q matches nothing in deploy/dev", r.dev)
		}
		if strings.Contains(prod.String(), r.dev) && !strings.Contains(r.prod, r.dev) {
			t.Errorf("deploy/prod still holds dev's %q", r.dev)
		}
	}
	for _, never := range []string{"huddle-dev.", "dev-services", "huddle-go-dev"} {
		if strings.Contains(prod.String(), never) {
			t.Errorf("deploy/prod manifests contain %q", never)
		}
	}
	env := apiEnv(t, prodEnv)
	for k, want := range map[string]string{
		"HUDDLE_VOLUMES_FILES_STORAGE_CLASS": "nfs",
		"HUDDLE_VOLUMES_FILES_ACCESS_MODE":   "ReadWriteMany",
	} {
		if env[k] != want {
			t.Errorf("prod %s = %q, want %q (IMM-2437 prod cutover)", k, env[k], want)
		}
	}
	if env["HUDDLE_LOG_LEVEL"] != "info" {
		t.Errorf("prod HUDDLE_LOG_LEVEL = %q, want info", env["HUDDLE_LOG_LEVEL"])
	}
	if env["HUDDLE_GOOGLE_REDIRECT_URI"] != "https://huddle.immutablesoftware.dev/auth/google/callback" {
		t.Errorf("prod HUDDLE_GOOGLE_REDIRECT_URI = %q", env["HUDDLE_GOOGLE_REDIRECT_URI"])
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
		docs := decodeAll(t, filepath.Join(prodEnv.dir, file))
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

// TestWorkflowWhen pins the workflow-level filter: pushes to main, and a
// manual event on main (IMM-2226) for deploy-prod. Nothing else (IMM-2984:
// pull requests run on GitHub Actions only).
func TestWorkflowWhen(t *testing.T) {
	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		When []map[string]string `yaml:"when"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	want := []map[string]string{
		{"event": "push", "branch": "main"},
		{"event": "manual", "branch": "main"},
	}
	if !reflect.DeepEqual(doc.When, want) {
		t.Errorf("workflow when = %v, want %v", doc.When, want)
	}
}

// TestOnlyDeployProdRunsOnManual pins that a manual run is deploy-prod
// alone: every other step has a `when:` and none of its entries is a manual
// event, and deploy-prod is the only step that names one. Without the check
// steps' filters a manual deploy would first re-run the whole suite.
func TestOnlyDeployProdRunsOnManual(t *testing.T) {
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
		manual := slices.ContainsFunc(s.When, func(w map[string]string) bool { return w["event"] == "manual" })
		if s.Name == "deploy-prod" {
			continue // TestDeployProdStep pins its filter exactly
		}
		if len(s.When) == 0 {
			t.Errorf("step %s has no when:, so it runs on a manual event too", s.Name)
		}
		if manual {
			t.Errorf("step %s when = %v, runs on a manual event", s.Name, s.When)
		}
	}
	checks := []map[string]string{{"event": "push"}}
	for _, name := range []string{"test-db-1", "test-db-2", "test-server-1", "test-server-2", "test", "test-race", "lint", "ui-test-1", "ui-test-2", "ui-check", "harness-claude"} {
		if s := pipelineStepNamed(t, name); !reflect.DeepEqual(s.When, checks) {
			t.Errorf("step %s when = %v, want %v", name, s.When, checks)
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

// TestProdAgentsPolicyAdmitsTheProdDriversObjects evaluates prod's admission
// policies against the objects the driver builds from prod's api.yaml,
// requested by prod's API: they must match and admit them. TestProdMirrorsDev
// makes every dev mutant test apply to prod's validations too; this proves
// the renamed hub namespace, agents namespace and ServiceAccount line up. Dev's
// API must not match prod's policies, nor prod's API dev's, since each
// environment's policies say nothing about the other's requests.
func TestProdAgentsPolicyAdmitsTheProdDriversObjects(t *testing.T) {
	prod := loadPolicies(t, prodEnv.dir+"/agents-policy.yaml")
	dev := loadPolicies(t, devEnv.dir+"/agents-policy.yaml")
	pods, nps := prod[prodEnv.policy+"harness-pods"], prod[prodEnv.policy+"harness-netpols"]
	claims := prod[prodEnv.policy+"agents-claims"]
	if pods == nil || nps == nil || claims == nil {
		t.Fatalf("prod policies = %v, want the three %s* policies", prod, prodEnv.policy)
	}
	d := celDriverFor(t, prodEnv)
	pod := d.Pod(celLaunch, celSpec(), runtime.DialInfo{Addr: "hub:8080", Token: "t"})
	np := d.NetworkPolicy(celLaunch, celSpec())
	if got := np.Spec.Egress[1].To[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"]; got != prodEnv.ns {
		t.Errorf("prod driver's hub rule selects namespace %q, want %s", got, prodEnv.ns)
	}
	mustAllow(t, "prod driver pod", pods.eval(t, "CREATE", prodEnv.apiUser(), defaulted(pod), nil))
	mustAllow(t, "prod driver network policy", nps.eval(t, "CREATE", prodEnv.apiUser(), np, nil))
	mustAllow(t, "delete prod driver network policy", nps.eval(t, "DELETE", prodEnv.apiUser(), nil, np))
	for _, c := range celClaims(t) {
		mustAllow(t, "create "+c.Name, claims.eval(t, "CREATE", prodEnv.apiUser(), &c, nil))
	}
	bad := pod.DeepCopy()
	bad.Spec.HostNetwork = true
	mustRefuse(t, "prod hostNetwork pod", pods.eval(t, "CREATE", prodEnv.apiUser(), bad, nil))

	// The dev driver's network policy points the hub at huddle-go-dev,
	// which prod's policy must refuse.
	mustRefuse(t, "dev hub peer under prod's policy", nps.eval(t, "CREATE", prodEnv.apiUser(), celNetpol(t), nil))

	if v := pods.eval(t, "CREATE", devEnv.apiUser(), bad, nil); v.matched {
		t.Error("prod pod policy matched dev's API")
	}
	if v := dev[devEnv.policy+"harness-pods"].eval(t, "CREATE", prodEnv.apiUser(), bad, nil); v.matched {
		t.Error("dev pod policy matched prod's API")
	}
	for name := range prod {
		if dev[name] != nil {
			t.Errorf("policy %s is in both environments; cluster-scoped names must differ", name)
		}
	}
}

// TestProdDeployerGuardPolicy pins deploy/prod/deployer-guard-policy.yaml
// (IMM-2226 reviews): two Fail policies on pod CREATE and UPDATE, for every
// requester (no matchConditions), each bound with Deny.
// huddle-go-prod-deployer-guard covers exactly woodpecker and huddle-go-prod
// and refuses huddle-go-prod-deployer; woodpecker-huddle-deployer-guard
// covers exactly woodpecker and refuses huddle-deployer. Evaluated with cel-go, each refuses its account by either
// field and admits every other pod.
func TestProdDeployerGuardPolicy(t *testing.T) {
	checkDeployerGuards(t, "deploy/prod/deployer-guard-policy.yaml", []deployerGuard{
		{"huddle-go-prod-deployer-guard", "huddle-go-prod-deployer", []string{"woodpecker", "huddle-go-prod"}},
		{"woodpecker-huddle-deployer-guard", "huddle-deployer", []string{"woodpecker"}},
	})
}

// TestDevDeployerGuardPolicy pins deploy/dev/dev-deployer-guard-policy.yaml
// (IMM-2444) the same way: a Fail policy on pod CREATE and UPDATE for every
// requester, covering exactly woodpecker and huddle-go-dev, refusing
// huddle-go-deployer by either field, so the account is unreachable even if
// the old woodpecker/huddle-go-deployer is never deleted.
func TestDevDeployerGuardPolicy(t *testing.T) {
	checkDeployerGuards(t, "deploy/dev/dev-deployer-guard-policy.yaml", []deployerGuard{
		{"huddle-go-dev-deployer-guard", "huddle-go-deployer", []string{"woodpecker", "huddle-go-dev"}},
	})
}

// deployerGuard is one guard policy: its name, the account it refuses, and
// the namespaces it must cover (exactly).
type deployerGuard struct {
	name, account string
	namespaces    []string
}

func checkDeployerGuards(t *testing.T, file string, guards []deployerGuard) {
	type doc struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name string `yaml:"name"`
		} `yaml:"metadata"`
		Spec struct {
			FailurePolicy     string   `yaml:"failurePolicy"`
			PolicyName        string   `yaml:"policyName"`
			ValidationActions []string `yaml:"validationActions"`
			MatchConstraints  struct {
				NamespaceSelector struct {
					MatchLabels      map[string]string `yaml:"matchLabels"`
					MatchExpressions []struct {
						Key      string   `yaml:"key"`
						Operator string   `yaml:"operator"`
						Values   []string `yaml:"values"`
					} `yaml:"matchExpressions"`
				} `yaml:"namespaceSelector"`
				ResourceRules []struct {
					APIGroups  []string `yaml:"apiGroups"`
					Operations []string `yaml:"operations"`
					Resources  []string `yaml:"resources"`
				} `yaml:"resourceRules"`
			} `yaml:"matchConstraints"`
			MatchConditions []any `yaml:"matchConditions"`
		} `yaml:"spec"`
	}
	var docs []doc
	for _, d := range decodeAll(t, file) {
		b, _ := yaml.Marshal(d)
		var x doc
		if err := yaml.Unmarshal(b, &x); err != nil {
			t.Fatal(err)
		}
		docs = append(docs, x)
	}
	if len(docs) != 2*len(guards) {
		t.Fatalf("%s holds %d documents, want %d policies each followed by its binding", file, len(docs), len(guards))
	}
	compiled := loadPolicies(t, file)
	pod := func(ns, sa, legacy string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "wp-step", Namespace: ns},
			Spec: corev1.PodSpec{
				ServiceAccountName: sa, DeprecatedServiceAccount: legacy,
				Containers: []corev1.Container{{Name: "step", Image: "alpine/k8s:1.37.1"}},
			},
		}
	}
	const (
		anyone     = "system:serviceaccount:woodpecker:woodpecker-agent"
		controller = "system:serviceaccount:kube-system:replicaset-controller"
	)
	for i, g := range guards {
		pol, bind := docs[2*i], docs[2*i+1]
		if pol.Kind != "ValidatingAdmissionPolicy" || bind.Kind != "ValidatingAdmissionPolicyBinding" {
			t.Fatalf("documents %d and %d are %s and %s, want a policy then its binding", 2*i, 2*i+1, pol.Kind, bind.Kind)
		}
		if pol.Metadata.Name != g.name || pol.Spec.FailurePolicy != "Fail" || len(pol.Spec.MatchConditions) != 0 {
			t.Errorf("policy %s failurePolicy %q matchConditions %v, want %s, Fail, none", pol.Metadata.Name, pol.Spec.FailurePolicy, pol.Spec.MatchConditions, g.name)
		}
		// The selector may be matchLabels for one namespace or one In
		// expression for several; either way it must name exactly these.
		ns := pol.Spec.MatchConstraints.NamespaceSelector
		var covered []string
		switch {
		case len(ns.MatchLabels) == 1 && len(ns.MatchExpressions) == 0:
			covered = []string{ns.MatchLabels["kubernetes.io/metadata.name"]}
		case len(ns.MatchLabels) == 0 && len(ns.MatchExpressions) == 1 &&
			ns.MatchExpressions[0].Key == "kubernetes.io/metadata.name" && ns.MatchExpressions[0].Operator == "In":
			covered = ns.MatchExpressions[0].Values
		}
		if !reflect.DeepEqual(covered, g.namespaces) {
			t.Errorf("%s namespaceSelector = %+v, want exactly %v", g.name, ns, g.namespaces)
		}
		rr := pol.Spec.MatchConstraints.ResourceRules
		if len(rr) != 1 || !reflect.DeepEqual(rr[0].APIGroups, []string{""}) || !reflect.DeepEqual(rr[0].Resources, []string{"pods"}) ||
			!reflect.DeepEqual(rr[0].Operations, []string{"CREATE", "UPDATE"}) {
			t.Errorf("%s resourceRules = %+v, want core pods CREATE and UPDATE", g.name, rr)
		}
		if bind.Metadata.Name != g.name || bind.Spec.PolicyName != g.name || !reflect.DeepEqual(bind.Spec.ValidationActions, []string{"Deny"}) {
			t.Errorf("binding = %+v, want %s with [Deny]", bind, g.name)
		}

		guard := compiled[g.name]
		if guard == nil {
			t.Fatalf("policy %s missing", g.name)
		}
		ns0 := g.namespaces[0]
		for _, other := range []string{"default", "huddle-go-deployer", "huddle-go-api", ""} {
			if other == g.account {
				continue
			}
			mustAllow(t, g.name+": pod as "+other, guard.eval(t, "CREATE", anyone, pod(ns0, other, ""), nil))
		}
		for _, o := range guards {
			if o.account != g.account {
				mustAllow(t, g.name+": pod as "+o.account+" (the other guard's)", guard.eval(t, "CREATE", anyone, pod(ns0, o.account, ""), nil))
			}
		}
		mustRefuse(t, g.name+": step pod as "+g.account, guard.eval(t, "CREATE", anyone, pod(ns0, g.account, ""), nil))
		mustRefuse(t, g.name+": controller pod as "+g.account, guard.eval(t, "CREATE", controller, pod(ns0, g.account, ""), nil))
		mustRefuse(t, g.name+": deprecated field "+g.account, guard.eval(t, "CREATE", anyone, pod(ns0, "", g.account), nil))
		mustRefuse(t, g.name+": update as "+g.account, guard.eval(t, "UPDATE", anyone, pod(ns0, g.account, ""), pod(ns0, g.account, "")))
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
	docs := decodeAll(t, e.dir+"/deployer-token.yaml")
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
