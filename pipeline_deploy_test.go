package huddle

import (
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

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
		!strings.Contains(cmds, `"`+e.dir+`/$${F}.yaml" "$${SRCD}/$${F}.yaml"`) {
		t.Errorf("%s does not render the app manifests from %s with render-deploy.sh", e.step, e.dir)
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
		`kubectl -n "$${NAMESPACE}" apply -f ` + e.dir + `/ingress-upload.yaml`,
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

// TestDevAppManifestsCarryThePlaceholder pins the other side of the render:
// each Deployment deploy-dev applies names its image, once, with the
// set-by-pipeline placeholder the sed replaces. Without it the render would
// be a no-op and the step's own grep would fail every deploy.
func TestDevAppManifestsCarryThePlaceholder(t *testing.T) {
	forEachEnv(t, checkAppManifestsCarryThePlaceholder)
}

func checkAppManifestsCarryThePlaceholder(t *testing.T, e deployEnv) {
	// By digest (IMM-2444): a tag in the unauthenticated registry can be
	// re-pushed by any pipeline, a digest names one content.
	for file, images := range map[string][]string{
		"api.yaml": {
			"image: registry.example.com:30500/huddle-go-api@sha256:set-by-pipeline",
			`"registry.example.com:30500/huddle-go-harness-claude@sha256:set-by-pipeline"`,
		},
		"ui.yaml": {"image: registry.example.com:30500/huddle-go-ui@sha256:set-by-pipeline"},
	} {
		data, err := readManifest(e.dir + "/" + file)
		if err != nil {
			t.Fatal(err)
		}
		for _, image := range images {
			if n := strings.Count(string(data), image); n != 1 {
				t.Errorf("%s/%s holds %q %d times, want 1", e.dir, file, image, n)
			}
		}
		// No tag-form placeholder survives anywhere in the file.
		if strings.Contains(strings.ReplaceAll(string(data), "sha256:set-by-pipeline", ""), ":set-by-pipeline") {
			t.Errorf("%s/%s still holds a :set-by-pipeline tag placeholder", e.dir, file)
		}
	}
}

// TestUIStep pins the UI checks that run on every push to main (IMM-2543):
// ui-test-1 and ui-test-2 run the two halves of the vitest suite and ui-check
// runs the committed-client check, svelte-check and the build, side by side.
// Each installs from the lockfile into its own private copy of ui/ and
// proto/ and agentdocs/ (never the shared workspace: see the comment in .woodpecker.yml),
// and none depends on another step, so none waits for a stage to finish.
// Together they cover what the single ui step did. The `when:` of each
// admits pushes but not the manual event (IMM-2226).
func TestUIStep(t *testing.T) {
	head := []string{
		"sh scripts/ci-cache-guard.sh",
		"mkdir -p /tmp/ui-work && cp -a ui proto agentdocs /tmp/ui-work/ && cd /tmp/ui-work/ui",
		"corepack enable",
		"pnpm install --frozen-lockfile",
	}
	want := map[string][]string{
		"ui-test-1": {"pnpm run test --shard=1/2 --maxWorkers=2"},
		"ui-test-2": {"pnpm run test --shard=2/2 --maxWorkers=2"},
		"ui-check":  {"pnpm run check:client", "pnpm check", "pnpm build"},
	}
	for name, tail := range want {
		step := pipelineStepNamed(t, name)
		if w := []map[string]string{{"event": "push"}}; !reflect.DeepEqual(step.When, w) {
			t.Errorf("%s when = %v, want %v (pushes only, not manual)", name, step.When, w)
		}
		if cmds := append(slices.Clone(head), tail...); !reflect.DeepEqual(step.Commands, cmds) {
			t.Errorf("%s commands = %q, want %q", name, step.Commands, cmds)
		}
		// A step with depends_on starts only after the whole stage before
		// it ends (measured: 1000s late), so every ui step is a root.
		if !step.HasDependsOn || len(step.DependsOn) != 0 {
			t.Errorf("%s depends_on = %v (key present %v), want an explicit []", name, step.DependsOn, step.HasDependsOn)
		}
	}
}

// TestBuildUIStep pins the UI image build the way TestBuildAPIStep pins the
// API's: main only, after every check including ui, and pushed with the
// commit's tag from deploy/ui.Dockerfile.
func TestBuildUIStep(t *testing.T) {
	step := pipelineStepNamed(t, "build-ui")

	want := []map[string]string{{"event": "push", "branch": "main"}}
	if !reflect.DeepEqual(step.When, want) {
		t.Errorf("build-ui when = %v, want exactly %v (push to main only)", step.When, want)
	}
	wantDeploySecret(t, "build-ui", step, "REGISTRY", "huddle_go_registry")
	cmds := strings.Join(step.Commands, "\n")
	for _, w := range []string{
		"/huddle-go-ui:$${CI_COMMIT_SHA}",
		"push=true",
		"filename=ui.Dockerfile",
	} {
		if !strings.Contains(cmds, w) {
			t.Errorf("build-ui commands are missing %q", w)
		}
	}
}

// rbacRule is one rule of a Role.
type rbacRule struct {
	APIGroups     []string `yaml:"apiGroups"`
	Resources     []string `yaml:"resources"`
	ResourceNames []string `yaml:"resourceNames"`
	Verbs         []string `yaml:"verbs"`
}

// TestDeployerRole pins deploy/dev/rbac.yaml's Role to exactly what
// deploy-dev needs: read and create on Deployments, Services and Ingresses,
// patch only on the named app objects (create cannot take resourceNames),
// read on ReplicaSets and Pods, and nothing else (no Secrets, PVCs, Roles,
// RoleBindings or Namespaces, no delete, no wildcard).
func TestDeployerRole(t *testing.T) { forEachEnv(t, checkDeployerRole) }

func checkDeployerRole(t *testing.T, e deployEnv) {
	data, err := readManifest(e.dir + "/rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var rules []rbacRule
	roles := 0
	type ref struct {
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	}
	var kinds []string
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var doc struct {
			Kind     string     `yaml:"kind"`
			Metadata ref        `yaml:"metadata"`
			Rules    []rbacRule `yaml:"rules"`
			RoleRef  ref        `yaml:"roleRef"`
			Subjects []ref      `yaml:"subjects"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		kinds = append(kinds, doc.Kind)
		// The account where it lives; its Role and binding in the app's
		// namespace only, so it has no rights in woodpecker or anywhere else.
		wantNS := e.ns
		if doc.Kind == "ServiceAccount" {
			wantNS = e.deployNS
		}
		if doc.Metadata.Name != e.deployer || doc.Metadata.Namespace != wantNS {
			t.Errorf("%s is %s/%s, want %s/%s", doc.Kind, doc.Metadata.Namespace, doc.Metadata.Name, wantNS, e.deployer)
		}
		switch doc.Kind {
		case "Role":
			roles++
			rules = doc.Rules
		case "RoleBinding":
			if want := []ref{{Kind: "ServiceAccount", Name: e.deployer, Namespace: e.deployNS}}; !reflect.DeepEqual(doc.Subjects, want) {
				t.Errorf("RoleBinding subjects = %+v, want %+v", doc.Subjects, want)
			}
			if doc.RoleRef.Kind != "Role" || doc.RoleRef.Name != e.deployer {
				t.Errorf("RoleBinding roleRef = %+v, want Role %s", doc.RoleRef, e.deployer)
			}
		}
	}
	if want := []string{"ServiceAccount", "Role", "RoleBinding"}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("%s/rbac.yaml kinds = %v, want %v (no ClusterRole or ClusterRoleBinding)", e.dir, kinds, want)
	}
	if roles != 1 {
		t.Fatalf("%s/rbac.yaml has %d Roles, want 1", e.dir, roles)
	}

	// group/resource -> verb -> names ("" for any name).
	got := map[string]map[string][]string{}
	for _, r := range rules {
		for _, g := range r.APIGroups {
			for _, res := range r.Resources {
				k := g + "/" + res
				if got[k] == nil {
					got[k] = map[string][]string{}
				}
				for _, v := range r.Verbs {
					if len(r.ResourceNames) == 0 {
						got[k][v] = append(got[k][v], "")
					} else {
						got[k][v] = append(got[k][v], r.ResourceNames...)
					}
				}
			}
		}
	}
	read := []string{"get", "list", "watch"}
	want := map[string]map[string][]string{}
	for k, patch := range map[string][]string{
		"apps/deployments":            {"huddle-go-api", "huddle-go-ui"},
		"/services":                   {"huddle-go-api", "huddle-go-ui"},
		"networking.k8s.io/ingresses": {"huddle-go", "huddle-go-files-upload"},
	} {
		want[k] = map[string][]string{"create": {""}, "patch": patch}
		for _, v := range read {
			want[k][v] = []string{""}
		}
	}
	for _, k := range []string{"apps/replicasets", "/pods"} {
		want[k] = map[string][]string{}
		for _, v := range read {
			want[k][v] = []string{""}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("deployer Role grants\n  %v\nwant exactly\n  %v", got, want)
	}
}

// TestAPIRole pins deploy/dev/api-rbac.yaml: a ServiceAccount huddle-go-api
// in huddle-go-dev, bound by a RoleBinding to a Role granting create, get,
// list and delete on persistentvolumeclaims and nothing else; and api.yaml
// running as that ServiceAccount with its token mounted, which in-cluster
// config needs.
func TestAPIRole(t *testing.T) { forEachEnv(t, checkAPIRole) }

func checkAPIRole(t *testing.T, e deployEnv) {
	data, err := readManifest(e.dir + "/api-rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type ref struct {
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	}
	var (
		rules    []rbacRule
		kinds    []string
		roleRef  ref
		subjects []ref
	)
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var doc struct {
			Kind     string     `yaml:"kind"`
			Metadata ref        `yaml:"metadata"`
			Rules    []rbacRule `yaml:"rules"`
			RoleRef  ref        `yaml:"roleRef"`
			Subjects []ref      `yaml:"subjects"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		if doc.Metadata.Name != "huddle-go-api" || doc.Metadata.Namespace != e.ns {
			t.Errorf("%s is %s/%s, want %s/huddle-go-api", doc.Kind, doc.Metadata.Namespace, doc.Metadata.Name, e.ns)
		}
		kinds = append(kinds, doc.Kind)
		switch doc.Kind {
		case "Role":
			rules = doc.Rules
		case "RoleBinding":
			roleRef, subjects = doc.RoleRef, doc.Subjects
		}
	}
	if want := []string{"ServiceAccount", "Role", "RoleBinding"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("api-rbac.yaml kinds = %v, want %v", kinds, want)
	}
	wantRules := []rbacRule{{APIGroups: []string{""}, Resources: []string{"persistentvolumeclaims"}, Verbs: []string{"create", "get", "list", "delete"}}}
	if !reflect.DeepEqual(rules, wantRules) {
		t.Errorf("API Role rules = %+v, want exactly %+v", rules, wantRules)
	}
	if roleRef.Kind != "Role" || roleRef.Name != "huddle-go-api" {
		t.Errorf("RoleBinding roleRef = %+v, want Role huddle-go-api", roleRef)
	}
	if want := []ref{{Kind: "ServiceAccount", Name: "huddle-go-api", Namespace: e.ns}}; !reflect.DeepEqual(subjects, want) {
		t.Errorf("RoleBinding subjects = %+v, want %+v", subjects, want)
	}

	api, err := readManifest(e.dir + "/api.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var deployment struct {
		Spec struct {
			Template struct {
				Spec struct {
					ServiceAccountName           string `yaml:"serviceAccountName"`
					AutomountServiceAccountToken *bool  `yaml:"automountServiceAccountToken"`
					Containers                   []struct {
						Env []struct {
							Name  string `yaml:"name"`
							Value string `yaml:"value"`
						} `yaml:"env"`
					} `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.NewDecoder(strings.NewReader(string(api))).Decode(&deployment); err != nil {
		t.Fatal(err)
	}
	pod := deployment.Spec.Template.Spec
	if pod.ServiceAccountName != "huddle-go-api" {
		t.Errorf("api.yaml serviceAccountName = %q, want huddle-go-api", pod.ServiceAccountName)
	}
	if pod.AutomountServiceAccountToken == nil || !*pod.AutomountServiceAccountToken {
		t.Error("api.yaml does not mount the ServiceAccount token, so in-cluster config fails")
	}
	env := map[string]string{}
	for _, c := range pod.Containers {
		for _, e := range c.Env {
			env[e.Name] = e.Value
		}
	}
	// Both environments' files claims are on the shared nfs class and
	// ReadWriteMany so the files broker sees them (IMM-2437).
	filesClass, filesMode := "nfs", "ReadWriteMany"
	for k, v := range map[string]string{
		"HUDDLE_VOLUMES_ENABLED":                "true",
		"HUDDLE_VOLUMES_FILES_STORAGE_CLASS":    filesClass,
		"HUDDLE_VOLUMES_FILES_ACCESS_MODE":      filesMode,
		"HUDDLE_VOLUMES_FILES_SIZE":             "5Gi",
		"HUDDLE_VOLUMES_SESSIONS_STORAGE_CLASS": "fast",
		"HUDDLE_VOLUMES_SESSIONS_SIZE":          "1Gi",
	} {
		if env[k] != v {
			t.Errorf("api.yaml %s = %q, want %q", k, env[k], v)
		}
	}
}

// TestAPIEgressDiscoveryRole pins deploy/dev/api-egress-discovery-rbac.yaml
// (IMM-2462, ADR 0002 3.1): a ClusterRole granting exactly list and watch on
// namespaces, services, endpointslices and nodes, and no other verb,
// resource or resource name, bound by a ClusterRoleBinding to the API's
// ServiceAccount and nothing else. Both cluster-scoped, so the name carries
// the environment's policy prefix and the two environments do not collide.
func TestAPIEgressDiscoveryRole(t *testing.T) { forEachEnv(t, checkAPIEgressDiscoveryRole) }

func checkAPIEgressDiscoveryRole(t *testing.T, e deployEnv) {
	data, err := readManifest(e.dir + "/api-egress-discovery-rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type ref struct {
		APIGroup  string `yaml:"apiGroup"`
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	}
	name := e.policy + "egress-discovery"
	var (
		kinds    []string
		grants   = map[string][]string{} // "group/resource" -> verbs
		roleRef  ref
		subjects []ref
	)
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var doc struct {
			Kind     string     `yaml:"kind"`
			Metadata ref        `yaml:"metadata"`
			Rules    []rbacRule `yaml:"rules"`
			RoleRef  ref        `yaml:"roleRef"`
			Subjects []ref      `yaml:"subjects"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		kinds = append(kinds, doc.Kind)
		if doc.Metadata.Name != name || doc.Metadata.Namespace != "" {
			t.Errorf("%s is %q in %q, want cluster-scoped %s", doc.Kind, doc.Metadata.Name, doc.Metadata.Namespace, name)
		}
		for _, r := range doc.Rules {
			if len(r.ResourceNames) != 0 {
				t.Errorf("rule %+v names resources", r)
			}
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					grants[g+"/"+res] = append(grants[g+"/"+res], r.Verbs...)
				}
			}
		}
		if doc.Kind == "ClusterRoleBinding" {
			roleRef, subjects = doc.RoleRef, doc.Subjects
		}
	}
	if want := []string{"ClusterRole", "ClusterRoleBinding"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("api-egress-discovery-rbac.yaml kinds = %v, want %v", kinds, want)
	}
	lw := []string{"list", "watch"}
	want := map[string][]string{"/namespaces": lw, "/services": lw, "/nodes": lw, "discovery.k8s.io/endpointslices": lw}
	if !reflect.DeepEqual(grants, want) {
		t.Errorf("egress discovery ClusterRole grants %v, want exactly %v", grants, want)
	}
	if want := (ref{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: name}); roleRef != want {
		t.Errorf("ClusterRoleBinding roleRef = %+v, want %+v", roleRef, want)
	}
	if want := []ref{{Kind: "ServiceAccount", Name: "huddle-go-api", Namespace: e.ns}}; !reflect.DeepEqual(subjects, want) {
		t.Errorf("ClusterRoleBinding subjects = %+v, want %+v", subjects, want)
	}
}

// TestAPIKubeBindingsRole pins deploy/<env>/api-kubebindings-rbac.yaml
// (IMM-2963): a ClusterRole granting exactly list on rolebindings and
// clusterrolebindings (no role, secret, get, watch or write verb), bound to
// the API's ServiceAccount and nothing else.
func TestAPIKubeBindingsRole(t *testing.T) { forEachEnv(t, checkAPIKubeBindingsRole) }

func checkAPIKubeBindingsRole(t *testing.T, e deployEnv) {
	data, err := os.ReadFile(e.dir + "/api-kubebindings-rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type ref struct {
		APIGroup  string `yaml:"apiGroup"`
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	}
	name := e.policy + "kube-bindings"
	var (
		kinds    []string
		grants   = map[string][]string{}
		roleRef  ref
		subjects []ref
	)
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var doc struct {
			Kind     string     `yaml:"kind"`
			Metadata ref        `yaml:"metadata"`
			Rules    []rbacRule `yaml:"rules"`
			RoleRef  ref        `yaml:"roleRef"`
			Subjects []ref      `yaml:"subjects"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		kinds = append(kinds, doc.Kind)
		if doc.Metadata.Name != name || doc.Metadata.Namespace != "" {
			t.Errorf("%s is %q in %q, want cluster-scoped %s", doc.Kind, doc.Metadata.Name, doc.Metadata.Namespace, name)
		}
		for _, r := range doc.Rules {
			if len(r.ResourceNames) != 0 {
				t.Errorf("rule %+v names resources", r)
			}
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					grants[g+"/"+res] = append(grants[g+"/"+res], r.Verbs...)
				}
			}
		}
		if doc.Kind == "ClusterRoleBinding" {
			roleRef, subjects = doc.RoleRef, doc.Subjects
		}
	}
	if want := []string{"ClusterRole", "ClusterRoleBinding"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("api-kubebindings-rbac.yaml kinds = %v, want %v", kinds, want)
	}
	l := []string{"list"}
	want := map[string][]string{"rbac.authorization.k8s.io/rolebindings": l, "rbac.authorization.k8s.io/clusterrolebindings": l}
	if !reflect.DeepEqual(grants, want) {
		t.Errorf("kube bindings ClusterRole grants %v, want exactly %v", grants, want)
	}
	if want := (ref{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: name}); roleRef != want {
		t.Errorf("ClusterRoleBinding roleRef = %+v, want %+v", roleRef, want)
	}
	if want := []ref{{Kind: "ServiceAccount", Name: "huddle-go-api", Namespace: e.ns}}; !reflect.DeepEqual(subjects, want) {
		t.Errorf("ClusterRoleBinding subjects = %+v, want %+v", subjects, want)
	}
}

// TestAPIClaimPolicy pins deploy/dev/api-pvc-policy.yaml: a
// ValidatingAdmissionPolicy matching claim CREATE and DELETE in
// huddle-go-dev by the API's ServiceAccount only, checking the name pattern
// and the project label, bound with Deny. Its CEL is checked by a server
// dry-run (README.md), not here.
func TestAPIClaimPolicy(t *testing.T) { forEachEnv(t, checkAPIClaimPolicy) }

func checkAPIClaimPolicy(t *testing.T, e deployEnv) {
	data, err := readManifest(e.dir + "/api-pvc-policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type doc struct {
		Kind string `yaml:"kind"`
		Spec struct {
			FailurePolicy     string   `yaml:"failurePolicy"`
			PolicyName        string   `yaml:"policyName"`
			ValidationActions []string `yaml:"validationActions"`
			MatchConstraints  struct {
				NamespaceSelector struct {
					MatchLabels map[string]string `yaml:"matchLabels"`
				} `yaml:"namespaceSelector"`
				ResourceRules []struct {
					APIGroups  []string `yaml:"apiGroups"`
					Operations []string `yaml:"operations"`
					Resources  []string `yaml:"resources"`
				} `yaml:"resourceRules"`
			} `yaml:"matchConstraints"`
			MatchConditions []struct {
				Expression string `yaml:"expression"`
			} `yaml:"matchConditions"`
			Variables []struct {
				Expression string `yaml:"expression"`
			} `yaml:"variables"`
			Validations []struct {
				Expression string `yaml:"expression"`
			} `yaml:"validations"`
		} `yaml:"spec"`
	}
	var docs []doc
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var d doc
		if err := dec.Decode(&d); err != nil {
			break
		}
		docs = append(docs, d)
	}
	if len(docs) != 2 || docs[0].Kind != "ValidatingAdmissionPolicy" || docs[1].Kind != "ValidatingAdmissionPolicyBinding" {
		t.Fatalf("api-pvc-policy.yaml holds %d documents, want a policy then its binding", len(docs))
	}
	pol, bind := docs[0].Spec, docs[1].Spec
	if pol.FailurePolicy != "Fail" {
		t.Errorf("failurePolicy = %q, want Fail", pol.FailurePolicy)
	}
	mc := pol.MatchConstraints
	if mc.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != e.ns {
		t.Errorf("namespaceSelector = %v, want %s only", mc.NamespaceSelector.MatchLabels, e.ns)
	}
	if len(mc.ResourceRules) != 1 || !reflect.DeepEqual(mc.ResourceRules[0].Resources, []string{"persistentvolumeclaims"}) ||
		!reflect.DeepEqual(mc.ResourceRules[0].Operations, []string{"CREATE", "DELETE"}) {
		t.Errorf("resourceRules = %+v, want persistentvolumeclaims CREATE and DELETE", mc.ResourceRules)
	}
	if len(pol.MatchConditions) != 1 || pol.MatchConditions[0].Expression != "request.userInfo.username == '"+e.apiUser()+"'" {
		t.Errorf("matchConditions = %+v, want the huddle-go-api ServiceAccount only", pol.MatchConditions)
	}
	if len(pol.Variables) != 2 || pol.Variables[0].Expression != "request.operation == 'DELETE' ? oldObject : object" ||
		pol.Variables[1].Expression != "['longhorn']" {
		t.Errorf("variables = %+v, want the stored claim on DELETE, then the allowed volume classes", pol.Variables)
	}
	if len(pol.Validations) != 2 {
		t.Fatalf("validations = %d, want 2", len(pol.Validations))
	}
	if cv := pol.Validations[1].Expression; !strings.Contains(cv, "object.spec.storageClassName in variables.allowedVolumeClasses") {
		t.Errorf("second validation does not check the volume class allow-list: %s", cv)
	}
	v := pol.Validations[0].Expression
	for _, w := range []string{
		"'^project-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}-(files|sessions|vol-[a-z0-9]([a-z0-9-]{0,12}[a-z0-9])?)$'",
		"variables.claim.metadata.labels['huddle-go/project'] == variables.claim.metadata.name.substring(8, 44)",
	} {
		if !strings.Contains(v, w) {
			t.Errorf("validation is missing %s", w)
		}
	}
	if bind.PolicyName != e.policy+"project-claims" || !reflect.DeepEqual(bind.ValidationActions, []string{"Deny"}) {
		t.Errorf("binding = %+v, want policy %sproject-claims with [Deny]", bind, e.policy)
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
			applied := strings.Contains(string(calls), "apply -f "+e.dir+"/ingress-upload.yaml")
			if code != c.wantExit || applied != c.applied || !strings.Contains(string(out), c.wantOut) {
				t.Errorf("exit %d applied %v out %q; want exit %d applied %v out containing %q (calls %q)", code, applied, out, c.wantExit, c.applied, c.wantOut, calls)
			}
		})
	}
}

type ingressDoc struct {
	Metadata struct {
		Name        string            `yaml:"name"`
		Namespace   string            `yaml:"namespace"`
		Annotations map[string]string `yaml:"annotations"`
	} `yaml:"metadata"`
	Spec struct {
		IngressClassName string `yaml:"ingressClassName"`
		TLS              []any  `yaml:"tls"`
		Rules            []struct {
			Host string `yaml:"host"`
			HTTP struct {
				Paths []struct {
					Path     string `yaml:"path"`
					PathType string `yaml:"pathType"`
					Backend  struct {
						Service struct {
							Name string `yaml:"name"`
							Port struct {
								Name string `yaml:"name"`
							} `yaml:"port"`
						} `yaml:"service"`
					} `yaml:"backend"`
				} `yaml:"paths"`
			} `yaml:"http"`
		} `yaml:"rules"`
	} `yaml:"spec"`
}

func readIngress(t *testing.T, file string) ingressDoc {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var d ingressDoc
	if err := yaml.Unmarshal(data, &d); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return d
}

// TestUploadIngress pins the upload Ingress (IMM-2427): same host and backend
// as the main Ingress, one regex path for the upload routes only, the limits
// the 25 MiB / 430s upload needs, and no TLS block (TLS ends at Cloudflare).
// It also pins the consequence of use-regex, which ingress-nginx applies to
// every path of the host: none of the main Ingress's paths may hold a regex
// metacharacter, or they would change meaning.
func TestUploadIngress(t *testing.T) { forEachEnv(t, checkUploadIngress) }

func checkUploadIngress(t *testing.T, e deployEnv) {
	main := readIngress(t, e.dir+"/ingress.yaml")
	up := readIngress(t, e.dir+"/ingress-upload.yaml")
	if up.Metadata.Name != "huddle-go-files-upload" || up.Metadata.Namespace != e.ns {
		t.Errorf("upload ingress is %s/%s", up.Metadata.Namespace, up.Metadata.Name)
	}
	wantAnn := map[string]string{
		"nginx.ingress.kubernetes.io/use-regex":               "true",
		"nginx.ingress.kubernetes.io/proxy-body-size":         "26m",
		"nginx.ingress.kubernetes.io/proxy-request-buffering": "off",
		"nginx.ingress.kubernetes.io/proxy-read-timeout":      "450",
		"nginx.ingress.kubernetes.io/proxy-send-timeout":      "450",
	}
	if !reflect.DeepEqual(up.Metadata.Annotations, wantAnn) {
		t.Errorf("upload ingress annotations = %v, want %v", up.Metadata.Annotations, wantAnn)
	}
	// The main Ingress keeps the defaults: none of these annotations on it.
	for k := range wantAnn {
		if _, ok := main.Metadata.Annotations[k]; ok {
			t.Errorf("main ingress carries %s; the upload limits belong on the upload ingress only", k)
		}
	}
	if up.Spec.IngressClassName != main.Spec.IngressClassName || len(up.Spec.TLS) != len(main.Spec.TLS) {
		t.Errorf("upload ingress class or tls differ from the main ingress")
	}
	if len(up.Spec.Rules) != 1 || len(main.Spec.Rules) != 1 || up.Spec.Rules[0].Host != main.Spec.Rules[0].Host {
		t.Fatalf("upload ingress host differs from the main ingress")
	}
	paths := up.Spec.Rules[0].HTTP.Paths
	wantPaths := []string{"/api/v1/projects/[^/]+/files/content", "/api/v1/projects/[^/]+/files/zip"}
	if len(paths) != len(wantPaths) {
		t.Fatalf("upload ingress paths = %+v, want %v", paths, wantPaths)
	}
	for i, want := range wantPaths {
		if paths[i].Path != want || paths[i].PathType != "ImplementationSpecific" ||
			paths[i].Backend.Service.Name != "huddle-go-api" || paths[i].Backend.Service.Port.Name != "http" {
			t.Errorf("upload ingress path %d = %+v, want %s", i, paths[i], want)
		}
	}
	for _, p := range main.Spec.Rules[0].HTTP.Paths {
		if strings.ContainsAny(p.Path, `\^$.|?*+()[]{}`) {
			t.Errorf("main ingress path %q holds a regex metacharacter, which use-regex on the upload ingress would act on", p.Path)
		}
	}
}

// TestMainIngressRoutesFileLinks pins the /files/ path of the main Ingress
// (IMM-2447): a Prefix path to the API, with the trailing slash that keeps it
// from matching /filesystem... once use-regex (set by the upload Ingress)
// makes every Prefix path of the host a regex prefix. It sits before "/" so
// the UI does not take it, and it is on the Ingress the deployer can patch.
func TestMainIngressRoutesFileLinks(t *testing.T) { forEachEnv(t, checkMainIngressRoutesFileLinks) }

func checkMainIngressRoutesFileLinks(t *testing.T, e deployEnv) {
	main := readIngress(t, e.dir+"/ingress.yaml")
	if main.Metadata.Name != "huddle-go" {
		t.Fatalf("main ingress is %s, want huddle-go (the one the deployer may patch)", main.Metadata.Name)
	}
	paths := main.Spec.Rules[0].HTTP.Paths
	files, root := -1, -1
	for i, p := range paths {
		switch p.Path {
		case "/files/":
			files = i
			if p.PathType != "Prefix" || p.Backend.Service.Name != "huddle-go-api" || p.Backend.Service.Port.Name != "http" {
				t.Errorf("/files/ path = %+v, want a Prefix to huddle-go-api:http", p)
			}
		case "/":
			root = i
		case "/files":
			t.Errorf("path /files without the slash would match /filesystem under use-regex")
		}
	}
	if files < 0 {
		t.Fatalf("main ingress has no /files/ path: %+v", paths)
	}
	if root >= 0 && files > root {
		t.Errorf("/files/ (%d) is listed after / (%d)", files, root)
	}
}
