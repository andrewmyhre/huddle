package huddle

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"go.yaml.in/yaml/v3"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/version"
	plugincel "k8s.io/apiserver/pkg/admission/plugin/cel"
	"k8s.io/apiserver/pkg/cel/environment"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/runtime/kube"
	"github.com/andrewmyhre/huddle/settings"
	"github.com/andrewmyhre/huddle/volumes"
)

// These tests evaluate deploy/dev/agents-policy.yaml's CEL with cel-go (the
// version k8s.io/apiserver v0.37 uses) against the objects the driver and
// volumes/ really build, which must pass, and a table of mutants, each of
// which must be refused by a validation evaluating to false (not by an
// evaluation error, which would also deny under failurePolicy Fail but
// would mean the rule is not doing the work).
//
// Fidelity limit: objects are bound as untyped maps (unstructured), where
// the API server binds schema-typed objects. Expressions here avoid the
// constructs whose meaning differs between the two (comparing an object to
// a map literal); the server dry-run checks the expressions compile.

const (
	celAPIUser   = "system:serviceaccount:huddle-go-dev:huddle-go-api"
	celProject   = "0b6c2a1e-6c8f-4a52-9a43-3f1d2e7c9b10"
	celOther     = "11111111-2222-4333-8444-555555555555"
	celLaunch    = "launch-1"
	celAgentsNS  = "huddle-go-agents"
	celDigestHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	celRootClaim = "huddle-files-root"
)

type celVariable struct {
	Name       string `yaml:"name"`
	Expression string `yaml:"expression"`
}

type celValidation struct {
	Expression string `yaml:"expression"`
	Message    string `yaml:"message"`
}

type celPolicy struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		MatchConditions []celVariable   `yaml:"matchConditions"`
		Variables       []celVariable   `yaml:"variables"`
		Validations     []celValidation `yaml:"validations"`
	} `yaml:"spec"`
}

// compiled is one policy, compiled.
type compiled struct {
	name        string
	conditions  []cel.Program
	varNames    []string
	vars        []cel.Program
	validations []cel.Program
	exprs       []string
}

// celEnv is the Kubernetes admission CEL environment, not a bare cel-go
// one: the API server's own base environment, built the way its
// ValidatingAdmissionPolicy plugin builds it, with the compatibility version
// the server itself defaults to (environment.DefaultCompatibilityVersion,
// which follows the k8s.io/apiserver dependency, and is one minor BEHIND the
// binary: 1.36 on a 1.37 server). An expression the API server would refuse
// (cel.bind was one: IMM-2783, `[1,2].includes(1)` is another) fails here.
//
// This env is the one the tests EVALUATE with, so object, oldObject, request
// and variables are dyn, which lets tests feed plain maps. It cannot catch a
// typo in a field of request or variables. checkAgainstAPIServer below
// compiles every expression a second time with the server's typed env, and
// that is what catches those.
func celEnv(t *testing.T) *cel.Env {
	t.Helper()
	base, err := environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion()).Extend(environment.VersionedOptions{
		IntroducedVersion: version.MajorMinor(1, 0),
		EnvOptions: []cel.EnvOption{
			cel.Variable("object", cel.DynType),
			cel.Variable("oldObject", cel.DynType),
			cel.Variable("request", cel.DynType),
			cel.Variable("variables", cel.MapType(cel.StringType, cel.DynType)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	env, err := base.Env(environment.NewExpressions)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// celExpr adapts one policy expression to the plugin compiler's accessor.
type celExpr struct {
	name, expr string
	ret        *cel.Type
}

func (c celExpr) GetExpression() string    { return c.expr }
func (c celExpr) ReturnTypes() []*cel.Type { return []*cel.Type{c.ret} }
func (c celExpr) GetName() string          { return c.name }

// checkAgainstAPIServer compiles a policy the way the API server's VAP
// plugin does: its composited compiler, typed request and namespaceObject,
// the policy's variables composed in order, authorizer declared, NewExpressions
// mode. It reports the first compile error as the server would phrase it.
func checkAgainstAPIServer(p celPolicy) error {
	comp, err := plugincel.NewCompositedCompiler(environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion()))
	if err != nil {
		return err
	}
	opts := plugincel.OptionalVariableDeclarations{HasAuthorizer: true}
	for i, m := range p.Spec.MatchConditions {
		r := comp.CompileCELExpression(celExpr{fmt.Sprintf("matchConditions[%d]", i), m.Expression, cel.BoolType}, opts, environment.NewExpressions)
		if r.Error != nil {
			return fmt.Errorf("matchConditions[%d]: %v", i, r.Error)
		}
	}
	for i, v := range p.Spec.Variables {
		r := comp.CompileAndStoreVariable(celExpr{v.Name, v.Expression, cel.AnyType}, opts, environment.NewExpressions)
		if r.Error != nil {
			return fmt.Errorf("variables[%d] %s: %v", i, v.Name, r.Error)
		}
	}
	for i, v := range p.Spec.Validations {
		r := comp.CompileCELExpression(celExpr{fmt.Sprintf("validations[%d]", i), v.Expression, cel.BoolType}, opts, environment.NewExpressions)
		if r.Error != nil {
			return fmt.Errorf("validations[%d]: %v", i, r.Error)
		}
	}
	return nil
}

func loadPolicies(t *testing.T, path string) map[string]*compiled {
	t.Helper()
	data, err := readManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	env := celEnv(t)
	prog := func(expr string) cel.Program {
		ast, iss := env.Compile(expr)
		if iss.Err() != nil {
			t.Fatalf("compile %q: %v", expr, iss.Err())
		}
		// Cost tracked, so a test can hold a validation to the API server's
		// per-expression runtime limit (verdict.cost).
		p, err := env.Program(ast, cel.CostTracking(nil))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	out := map[string]*compiled{}
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var p celPolicy
		if err := dec.Decode(&p); err != nil {
			break
		}
		if p.Kind != "ValidatingAdmissionPolicy" {
			continue
		}
		if err := checkAgainstAPIServer(p); err != nil {
			t.Fatalf("policy %s is refused by the API server's CEL environment: %v", p.Metadata.Name, err)
		}
		c := &compiled{name: p.Metadata.Name}
		for _, m := range p.Spec.MatchConditions {
			c.conditions = append(c.conditions, prog(m.Expression))
		}
		for _, v := range p.Spec.Variables {
			c.varNames = append(c.varNames, v.Name)
			c.vars = append(c.vars, prog(v.Expression))
		}
		for _, v := range p.Spec.Validations {
			c.validations = append(c.validations, prog(v.Expression))
			c.exprs = append(c.exprs, v.Expression)
		}
		out[p.Metadata.Name] = c
	}
	return out
}

// verdict is the outcome of one admission request.
type verdict struct {
	matched bool
	falses  []int    // validations that evaluated to false
	errs    []string // validations that failed to evaluate
	// cost is the highest actual cost of one validation, in cel-go's
	// default cost model (an approximation of the API server's).
	cost uint64
}

func (v verdict) allowed() bool { return !v.matched || (len(v.falses) == 0 && len(v.errs) == 0) }

func toMap(t *testing.T, obj any) map[string]any {
	t.Helper()
	if obj == nil {
		return nil
	}
	if r, ok := obj.(rawObject); ok {
		return r
	}
	m, err := k8sruntime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (c *compiled) eval(t *testing.T, op, user string, obj, old any) verdict {
	t.Helper()
	act := map[string]any{
		"object":    toMap(t, obj),
		"oldObject": toMap(t, old),
		"request":   map[string]any{"operation": op, "userInfo": map[string]any{"username": user}},
	}
	for _, p := range c.conditions {
		out, _, err := p.Eval(act)
		if err != nil {
			t.Fatalf("%s matchCondition: %v", c.name, err)
		}
		if out.Value() != true {
			return verdict{}
		}
	}
	vars := map[string]any{}
	act["variables"] = vars
	for i, p := range c.vars {
		out, _, err := p.Eval(act)
		if err != nil {
			t.Fatalf("%s variable %s: %v", c.name, c.varNames[i], err)
		}
		vars[c.varNames[i]] = out
	}
	v := verdict{matched: true}
	for i, p := range c.validations {
		out, det, err := p.Eval(act)
		if det != nil && det.ActualCost() != nil {
			v.cost = max(v.cost, *det.ActualCost())
		}
		switch {
		case err != nil:
			v.errs = append(v.errs, fmt.Sprintf("validation %d: %v", i, err))
		case out.Value() == false:
			v.falses = append(v.falses, i)
		case out.Value() != true:
			v.errs = append(v.errs, fmt.Sprintf("validation %d returned %v", i, out.Value()))
		}
	}
	return v
}

// celDriver is the driver as serve builds it from deploy/dev/api.yaml: its
// image repository, hub peer, provider and private provider egress, plus an
// IPv6 provider block so the IPv6 half of the provider rule is exercised.
// Building it from api.yaml means a value the API is deployed with but the
// policy refuses fails here, not on the first launch.
func celDriver(t *testing.T) *kube.Driver { t.Helper(); return celDriverFor(t, devEnv) }

// celDriverFor is celDriver for any env's api.yaml.
func celDriverFor(t *testing.T, e deployEnv) *kube.Driver {
	t.Helper()
	env := apiEnv(t, e)
	labels, err := kube.ParseLabels(env["HUDDLE_RUNTIME_KUBERNETES_HUB_POD_LABELS"])
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(env["HUDDLE_RUNTIME_KUBERNETES_HUB_PORT"])
	if err != nil {
		t.Fatal(err)
	}
	providers, err := kube.ParseEndpoints(env["HUDDLE_RUNTIME_KUBERNETES_PROVIDER_EGRESS"])
	if err != nil {
		t.Fatal(err)
	}
	private, err := kube.ParseEndpoints(env["HUDDLE_RUNTIME_KUBERNETES_PRIVATE_PROVIDER_EGRESS"])
	if err != nil {
		t.Fatal(err)
	}
	// The API server endpoint (IMM-2763), so the driver builds the rule the
	// deploy's own setting names and admission must admit it.
	apiserver, err := kube.ParseEndpoints(env["HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS"])
	if err != nil || len(apiserver) != 1 {
		t.Fatalf("%s HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS = %q: %v", e.name, env["HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS"], err)
	}
	d, err := kube.New(kube.Options{
		APIServer: apiserver[0],
		Client:    fake.NewClientset(), Namespace: env["HUDDLE_AGENTS_NAMESPACE"], ImageRepo: env["HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO"],
		ImagePrefix:      env["HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX"],
		Hub:              kube.HubPeer{Namespace: env["HUDDLE_RUNTIME_KUBERNETES_HUB_NAMESPACE"], PodLabels: labels, Port: int32(port)},
		Providers:        append(providers, kube.Endpoint{CIDR: "2607:6bc0::/48", Port: 443}),
		PrivateProviders: private,
		EgressFloorCIDRs: splitFloorList(env["HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS"]),
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func celSpec() runtime.Spec {
	return runtime.Spec{ProjectID: celProject, Image: settings.DefaultKubeImageRepo + ":abc123", Env: map[string]string{"K": "v"}}
}

func celPod(t *testing.T) *corev1.Pod {
	return celDriver(t).Pod(celLaunch, celSpec(), runtime.DialInfo{Addr: "hub:8080", Token: "t"})
}

func celNetpol(t *testing.T) *networkingv1.NetworkPolicy {
	return celDriver(t).NetworkPolicy(celLaunch, celSpec())
}

// defaulted is the pod as a validating policy sees it on the server: after
// defaulting and the built-in mutating admission (DefaultTolerationSeconds,
// Priority, ServiceAccount, LimitRanger).
func defaulted(p *corev1.Pod) *corev1.Pod {
	p = p.DeepCopy()
	p.Spec.SchedulerName = "default-scheduler"
	p.Spec.DNSPolicy = corev1.DNSClusterFirst
	if p.Spec.ServiceAccountName == "" {
		p.Spec.ServiceAccountName = "default"
	} else {
		// The driver names the project account: the server copies it to the
		// deprecated field.
		p.Spec.DeprecatedServiceAccount = p.Spec.ServiceAccountName
	}
	p.Spec.Priority = new(int32)
	pre := corev1.PreemptLowerPriority
	p.Spec.PreemptionPolicy = &pre
	secs := int64(300)
	p.Spec.Tolerations = []corev1.Toleration{
		{Key: "node.kubernetes.io/not-ready", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &secs},
		{Key: "node.kubernetes.io/unreachable", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &secs},
	}
	for i := range p.Spec.Containers {
		p.Spec.Containers[i].TerminationMessagePath = "/dev/termination-log"
		p.Spec.Containers[i].TerminationMessagePolicy = corev1.TerminationMessageReadFile
	}
	return p
}

func celClaims(t *testing.T) []corev1.PersistentVolumeClaim {
	t.Helper()
	cs := fake.NewClientset()
	v, err := volumes.New(cs, celAgentsNS, volumes.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Provision(context.Background(), celProject); err != nil {
		t.Fatal(err)
	}
	l, err := cs.CoreV1().PersistentVolumeClaims(celAgentsNS).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(l.Items) != 2 {
		t.Fatalf("provisioned %v claims, %v", len(l.Items), err)
	}
	return l.Items
}

func policies(t *testing.T) map[string]*compiled {
	t.Helper()
	path := os.Getenv("HUDDLE_AGENTS_POLICY_FILE") // for mutating a copy of the policy
	if path == "" {
		path = "deploy/dev/agents-policy.yaml"
	}
	ps := loadPolicies(t, path)
	for _, n := range []string{"huddle-go-api-harness-pods", "huddle-go-api-agents-claims", "huddle-go-api-harness-netpols", "huddle-go-agents-files-guard"} {
		if ps[n] == nil {
			t.Fatalf("policy %s missing", n)
		}
	}
	return ps
}

func mustAllow(t *testing.T, what string, v verdict) {
	t.Helper()
	if !v.matched {
		t.Errorf("%s: policy did not match the API's request", what)
		return
	}
	if !v.allowed() {
		t.Errorf("%s: refused; false validations %v, errors %v", what, v.falses, v.errs)
	}
}

func mustRefuse(t *testing.T, what string, v verdict) {
	t.Helper()
	if !v.matched {
		t.Errorf("%s: policy did not match the API's request", what)
		return
	}
	if len(v.errs) > 0 {
		t.Errorf("%s: refused by an evaluation error, not a false rule: %v", what, v.errs)
	}
	if len(v.falses) == 0 && len(v.errs) == 0 {
		t.Errorf("%s: admitted", what)
	}
}

func TestAgentsPolicyAdmitsTheDriversObjects(t *testing.T) {
	ps := policies(t)
	pods := ps["huddle-go-api-harness-pods"]
	mustAllow(t, "driver pod", pods.eval(t, "CREATE", celAPIUser, celPod(t), nil))
	mustAllow(t, "driver pod, server-defaulted", pods.eval(t, "CREATE", celAPIUser, defaulted(celPod(t)), nil))
	scratch := celSpec()
	scratch.Scratch = true
	scratchPod := celDriver(t).Pod(celLaunch, scratch, runtime.DialInfo{Addr: "hub:8080", Token: "t"})
	mustAllow(t, "scratch pod", pods.eval(t, "CREATE", celAPIUser, scratchPod, nil))
	mustAllow(t, "scratch pod, server-defaulted", pods.eval(t, "CREATE", celAPIUser, defaulted(scratchPod), nil))
	digest := celSpec()
	digest.Image = settings.DefaultKubeImageRepo + "@sha256:" + celDigestHex
	mustAllow(t, "driver pod by digest", pods.eval(t, "CREATE", celAPIUser, celDriver(t).Pod(celLaunch, digest, runtime.DialInfo{}), nil))

	claims := ps["huddle-go-api-agents-claims"]
	for _, c := range celClaims(t) {
		mustAllow(t, "create "+c.Name, claims.eval(t, "CREATE", celAPIUser, &c, nil))
		sc := "longhorn"
		c.Spec.StorageClassName = &sc
		mustAllow(t, "create "+c.Name+", server-defaulted", claims.eval(t, "CREATE", celAPIUser, &c, nil))
		bound := c.DeepCopy()
		bound.Spec.VolumeName = "pvc-1234"
		bound.Status.Phase = corev1.ClaimBound
		mustAllow(t, "delete bound "+c.Name, claims.eval(t, "DELETE", celAPIUser, nil, bound))
	}

	nps := ps["huddle-go-api-harness-netpols"]
	np := celNetpol(t)
	if r := llamaRule(np); r == nil {
		t.Fatalf("driver network policy has no 192.168.77.11/32 rule: %+v", np.Spec.Egress)
	} else if len(r.Ports) != 1 || r.Ports[0].Port.IntValue() != 9100 || *r.Ports[0].Protocol != corev1.ProtocolTCP {
		t.Errorf("llama-swap rule ports = %+v, want TCP 9100 only", r.Ports)
	}
	if hub := np.Spec.Egress[1]; hub.Ports[0].Port.IntValue() != 9090 {
		t.Errorf("hub rule port = %v, want 9090 (api.yaml's hub containerPort)", hub.Ports[0].Port)
	}
	mustAllow(t, "driver network policy", nps.eval(t, "CREATE", celAPIUser, np, nil))
	mustAllow(t, "delete driver network policy", nps.eval(t, "DELETE", celAPIUser, nil, celNetpol(t)))

	// A launch's own provider addresses (IMM-2260): one /32 and one /128 on
	// the provider's port, and the operator's own llama-swap host, pass
	// unchanged, so the policy needs no change to admit them.
	own := celSpec()
	own.ProviderEgress = []runtime.Endpoint{
		{CIDR: "203.0.113.7/32", Port: 443}, {CIDR: "2001:db8::7/128", Port: 8443}, {CIDR: "192.168.77.11/32", Port: 9100},
	}
	mustAllow(t, "per-launch provider egress", nps.eval(t, "CREATE", celAPIUser, celDriver(t).NetworkPolicy(celLaunch, own), nil))
}

func TestAgentsPolicyMatchesOnlyTheAPI(t *testing.T) {
	ps := policies(t)
	bad := celPod(t)
	bad.Spec.HostNetwork = true
	if v := ps["huddle-go-api-harness-pods"].eval(t, "CREATE", "system:serviceaccount:huddle-go-dev:other", bad, nil); v.matched {
		t.Error("pod policy matched another ServiceAccount")
	}
	if v := ps["huddle-go-api-harness-pods"].eval(t, "CREATE", celAPIUser, bad, nil); !v.matched {
		t.Error("pod policy did not match the API")
	}
}

func TestAgentsPolicyRefusesPodMutants(t *testing.T) {
	pods := policies(t)["huddle-go-api-harness-pods"]
	c0 := func(p *corev1.Pod) *corev1.Container { return &p.Spec.Containers[0] }
	sc := func(p *corev1.Pod) *corev1.SecurityContext { return c0(p).SecurityContext }
	img := func(s string) func(*corev1.Pod) { return func(p *corev1.Pod) { c0(p).Image = s } }
	repo := settings.DefaultKubeImageRepo
	claim := func(name string) func(*corev1.Pod) {
		return func(p *corev1.Pod) { p.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = name }
	}
	tr, fl := true, false
	root := int64(0)
	for name, mut := range map[string]func(*corev1.Pod){
		"no component label":       func(p *corev1.Pod) { delete(p.Labels, kube.ComponentLabel) },
		"component other":          func(p *corev1.Pod) { p.Labels[kube.ComponentLabel] = "api" },
		"no labels":                func(p *corev1.Pod) { p.Labels = nil },
		"no project label":         func(p *corev1.Pod) { delete(p.Labels, kube.ProjectLabel) },
		"project label not a uuid": func(p *corev1.Pod) { p.Labels[kube.ProjectLabel] = "x" },
		"project label other":      func(p *corev1.Pod) { p.Labels[kube.ProjectLabel] = celOther },
		"other project files":      claim(volumes.FilesClaim(celOther)),
		"other project sessions":   claim(volumes.SessionsClaim(celOther)),
		"postgres claim":           claim("postgres-data"),
		"claim suffix trick":       claim(volumes.FilesClaim(celProject) + "x"),
		"files broker root claim":  claim(celRootClaim),
		"hostPath volume": func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "h", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/"}}})
		},
		"projected volume": func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "s", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{}}})
		},
		"image other repo":         img("docker.io/library/busybox:1"),
		"image old repo":           img("registry.example.com:30500/huddle-go-harness:1"),
		"image repo prefix":        img(repo + "EVIL:1"),
		"image repo dash prefix":   img(repo + "-evil:1"),
		"image repo prefix no tag": img(repo + "EVIL"),
		"image host trick":         img(repo + ".evil.com/x:1"),
		"image path trick":         img(repo + "/x:1"),
		"image no tag":             img(repo),
		"image empty tag":          img(repo + ":"),
		"image tag with slash":     img(repo + ":x/y"),
		"image short digest":       img(repo + "@sha256:abc"),
		"image other digest":       img(repo + "@md5:" + celDigestHex[:32]),
		"image bare at":            img(repo + "@" + celDigestHex),
		"image tag and digest":     img(repo + ":1@sha256:" + celDigestHex),
		"image upper digest":       img(repo + "@sha256:" + strings.ToUpper(celDigestHex)),
		"sidecar other image": func(p *corev1.Pod) {
			s := c0(p).DeepCopy()
			s.Name, s.Image = "side", "docker.io/library/busybox:1"
			p.Spec.Containers = append(p.Spec.Containers, *s)
		},
		"init container":           func(p *corev1.Pod) { p.Spec.InitContainers = []corev1.Container{*c0(p).DeepCopy()} },
		"pod runAsNonRoot false":   func(p *corev1.Pod) { p.Spec.SecurityContext.RunAsNonRoot = &fl },
		"pod runAsNonRoot absent":  func(p *corev1.Pod) { p.Spec.SecurityContext.RunAsNonRoot = nil },
		"pod uid 0":                func(p *corev1.Pod) { p.Spec.SecurityContext.RunAsUser = &root },
		"pod seccomp unconfined":   func(p *corev1.Pod) { p.Spec.SecurityContext.SeccompProfile.Type = corev1.SeccompProfileTypeUnconfined },
		"pod no securityContext":   func(p *corev1.Pod) { p.Spec.SecurityContext = nil },
		"automount true":           func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = &tr },
		"automount absent":         func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = nil },
		"hostNetwork":              func(p *corev1.Pod) { p.Spec.HostNetwork = true },
		"hostPID":                  func(p *corev1.Pod) { p.Spec.HostPID = true },
		"hostIPC":                  func(p *corev1.Pod) { p.Spec.HostIPC = true },
		"privileged true":          func(p *corev1.Pod) { sc(p).Privileged = &tr },
		"escalation true":          func(p *corev1.Pod) { sc(p).AllowPrivilegeEscalation = &tr },
		"escalation absent":        func(p *corev1.Pod) { sc(p).AllowPrivilegeEscalation = nil },
		"readOnlyRoot false":       func(p *corev1.Pod) { sc(p).ReadOnlyRootFilesystem = &fl },
		"container uid 0":          func(p *corev1.Pod) { sc(p).RunAsUser = &root },
		"container nonroot false":  func(p *corev1.Pod) { sc(p).RunAsNonRoot = &fl },
		"container seccomp":        func(p *corev1.Pod) { sc(p).SeccompProfile.Type = corev1.SeccompProfileTypeUnconfined },
		"drop ALL removed":         func(p *corev1.Pod) { sc(p).Capabilities.Drop = []corev1.Capability{"NET_RAW"} },
		"cap added":                func(p *corev1.Pod) { sc(p).Capabilities.Add = []corev1.Capability{"NET_ADMIN"} },
		"container no securityCtx": func(p *corev1.Pod) { c0(p).SecurityContext = nil },
		"no limits":                func(p *corev1.Pod) { c0(p).Resources.Limits = nil },
		"no cpu limit":             func(p *corev1.Pod) { delete(c0(p).Resources.Limits, corev1.ResourceCPU) },
		"no memory limit":          func(p *corev1.Pod) { delete(c0(p).Resources.Limits, corev1.ResourceMemory) },
		"priority class":           func(p *corev1.Pod) { p.Spec.PriorityClassName = "huddle-critical" },
		"node name":                func(p *corev1.Pod) { p.Spec.NodeName = "node-a" },
		"node selector":            func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"kubernetes.io/hostname": "x"} },
		"affinity":                 func(p *corev1.Pod) { p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{}} },
		"runtime class":            func(p *corev1.Pod) { rc := "kata"; p.Spec.RuntimeClassName = &rc },
		"scheduler":                func(p *corev1.Pod) { p.Spec.SchedulerName = "my-scheduler" },
		"toleration custom taint": func(p *corev1.Pod) {
			p.Spec.Tolerations = append(p.Spec.Tolerations, corev1.Toleration{Key: "node-role.kubernetes.io/control-plane", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule})
		},
		"toleration everything": func(p *corev1.Pod) {
			p.Spec.Tolerations = append(p.Spec.Tolerations, corev1.Toleration{Operator: corev1.TolerationOpExists})
		},
		// IMM-2461 (ADR 0002 D5): a harness reads only its own launch's
		// Secret. huddle-files-token is the broker's, in the same namespace.
		"envFrom other secret":     func(p *corev1.Pod) { c0(p).EnvFrom[0].SecretRef.Name = celFilesToken },
		"envFrom another launch's": func(p *corev1.Pod) { c0(p).EnvFrom[0].SecretRef.Name = celOtherLaunch },
		"envFrom extra secret": func(p *corev1.Pod) {
			c0(p).EnvFrom = append(c0(p).EnvFrom, secretEnvFrom(celFilesToken))
		},
		"envFrom configMap": func(p *corev1.Pod) {
			c0(p).EnvFrom = append(c0(p).EnvFrom, corev1.EnvFromSource{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: p.Name}}})
		},
		"envFrom own secret and a configMap in one": func(p *corev1.Pod) {
			c0(p).EnvFrom[0].ConfigMapRef = &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"}}
		},
		"envFrom prefix": func(p *corev1.Pod) { c0(p).EnvFrom[0].Prefix = "X_" },
		"env secretKeyRef": func(p *corev1.Pod) {
			c0(p).Env = append(c0(p).Env, corev1.EnvVar{Name: "T", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: celFilesToken}, Key: "token"}}})
		},
		"env secretKeyRef own secret": func(p *corev1.Pod) {
			c0(p).Env = append(c0(p).Env, corev1.EnvVar{Name: "T", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: p.Name}, Key: "K"}}})
		},
		"env configMapKeyRef": func(p *corev1.Pod) {
			c0(p).Env = append(c0(p).Env, corev1.EnvVar{Name: "T", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"}, Key: "ca.crt"}}})
		},
		"env fieldRef": func(p *corev1.Pod) {
			c0(p).Env = append(c0(p).Env, corev1.EnvVar{Name: "T", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}})
		},
		"sidecar reads the files token": func(p *corev1.Pod) {
			s := c0(p).DeepCopy()
			s.Name, s.EnvFrom = "side", []corev1.EnvFromSource{secretEnvFrom(celFilesToken)}
			p.Spec.Containers = append(p.Spec.Containers, *s)
		},
		"sidecar secretKeyRef": func(p *corev1.Pod) {
			s := c0(p).DeepCopy()
			s.Name = "side"
			s.Env = append(s.Env, corev1.EnvVar{Name: "T", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: celFilesToken}, Key: "token"}}})
			p.Spec.Containers = append(p.Spec.Containers, *s)
		},
		// Renaming the pod after another Secret: the name must be the
		// launch's own (its label), so envFrom cannot follow it there.
		"pod named after the files token": func(p *corev1.Pod) {
			p.Name = celFilesToken
			c0(p).EnvFrom[0].SecretRef.Name = celFilesToken
		},
		"pod named after another launch": func(p *corev1.Pod) {
			p.Name = celOtherLaunch
			c0(p).EnvFrom[0].SecretRef.Name = celOtherLaunch
		},
		"pod and label of another launch, name upper case": func(p *corev1.Pod) {
			p.Name, p.Labels[kube.LaunchLabel] = strings.ToUpper(celOtherLaunch), strings.ToUpper(strings.TrimPrefix(celOtherLaunch, "harness-"))
			c0(p).EnvFrom[0].SecretRef.Name = p.Name
		},
		"no launch label": func(p *corev1.Pod) { delete(p.Labels, kube.LaunchLabel) },
		"launch label not a hash": func(p *corev1.Pod) {
			p.Name, p.Labels[kube.LaunchLabel] = "harness-files-token", "files-token"
			c0(p).EnvFrom[0].SecretRef.Name = p.Name
		},
		"envFrom empty source": func(p *corev1.Pod) { c0(p).EnvFrom = append(c0(p).EnvFrom, corev1.EnvFromSource{}) },
	} {
		t.Run(name, func(t *testing.T) {
			for _, base := range []*corev1.Pod{celPod(t), defaulted(celPod(t))} {
				mut(base)
				mustRefuse(t, name, pods.eval(t, "CREATE", celAPIUser, base, nil))
			}
		})
	}
}

// celFilesToken is the files broker's token Secret in the agents
// namespace (deploy/dev/files-token-agents-sealed.yaml), the Secret a
// harness pod most wants and must never read (ADR 0002 D5).
const celFilesToken = "huddle-files-token"

// celOtherLaunch is another launch's object name.
var celOtherLaunch = kube.ObjectName("another-launch")

func secretEnvFrom(name string) corev1.EnvFromSource {
	return corev1.EnvFromSource{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}
}

// TestAgentsPolicyAdmitsOnlyItsOwnSecret: the driver's pod reads exactly
// one Secret, named as the pod after its launch label, and admission
// admits a pod with project secrets in its env (they are in that one
// Secret, not in the pod) as it admits one without.
func TestAgentsPolicyAdmitsOnlyItsOwnSecret(t *testing.T) {
	pods := policies(t)["huddle-go-api-harness-pods"]
	spec := celSpec()
	spec.Env["TV_URL"] = "http://tv.media.svc:8989"
	spec.Env["HUDDLE_SECRET_NAMES"] = "TV_URL"
	p := celDriver(t).Pod(celLaunch, spec, runtime.DialInfo{Addr: "hub:8080", Token: "t"})
	if c := p.Spec.Containers[0]; len(c.EnvFrom) != 1 || c.EnvFrom[0].SecretRef == nil || c.EnvFrom[0].SecretRef.Name != p.Name ||
		p.Name != "harness-"+p.Labels[kube.LaunchLabel] {
		t.Fatalf("driver pod %s envFrom %+v, want its own Secret only", p.Name, c.EnvFrom)
	}
	for _, e := range p.Spec.Containers[0].Env {
		if e.ValueFrom != nil || e.Name == "TV_URL" {
			t.Errorf("driver pod env %s: a project secret or a valueFrom in the pod spec", e.Name)
		}
	}
	mustAllow(t, "driver pod with project secrets", pods.eval(t, "CREATE", celAPIUser, p, nil))
	mustAllow(t, "driver pod with project secrets, server-defaulted", pods.eval(t, "CREATE", celAPIUser, defaulted(p), nil))
	none := p.DeepCopy()
	none.Spec.Containers[0].EnvFrom = nil
	mustAllow(t, "pod with no envFrom", pods.eval(t, "CREATE", celAPIUser, none, nil))
}

func TestAgentsPolicyRefusesClaimMutants(t *testing.T) {
	claims := policies(t)["huddle-go-api-agents-claims"]
	base := celClaims(t)[0]
	for name, mut := range map[string]func(*corev1.PersistentVolumeClaim){
		"other name":    func(c *corev1.PersistentVolumeClaim) { c.Name = "postgres-data" },
		"name suffix":   func(c *corev1.PersistentVolumeClaim) { c.Name += "x" },
		"label other":   func(c *corev1.PersistentVolumeClaim) { c.Labels[volumes.ProjectLabel] = celOther },
		"label missing": func(c *corev1.PersistentVolumeClaim) { delete(c.Labels, volumes.ProjectLabel) },
		"no labels":     func(c *corev1.PersistentVolumeClaim) { c.Labels = nil },
		"volumeName":    func(c *corev1.PersistentVolumeClaim) { c.Spec.VolumeName = "pvc-postgres" },
		"selector": func(c *corev1.PersistentVolumeClaim) {
			c.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}
		},
		"dataSource": func(c *corev1.PersistentVolumeClaim) {
			c.Spec.DataSource = &corev1.TypedLocalObjectReference{Kind: "PersistentVolumeClaim", Name: "postgres-data"}
		},
		"dataSourceRef": func(c *corev1.PersistentVolumeClaim) {
			c.Spec.DataSourceRef = &corev1.TypedObjectReference{Kind: "PersistentVolumeClaim", Name: "postgres-data"}
		},
		"empty selector set": func(c *corev1.PersistentVolumeClaim) { c.Spec.Selector = &metav1.LabelSelector{} },
		"files broker root":  func(c *corev1.PersistentVolumeClaim) { c.Name = celRootClaim },
	} {
		t.Run(name, func(t *testing.T) {
			c := base.DeepCopy()
			mut(c)
			mustRefuse(t, name, claims.eval(t, "CREATE", celAPIUser, c, nil))
		})
	}
	other := base.DeepCopy()
	other.Name = "postgres-data"
	mustRefuse(t, "delete postgres-data", claims.eval(t, "DELETE", celAPIUser, nil, other))
	root := base.DeepCopy()
	root.Name = celRootClaim
	mustRefuse(t, "delete the files broker root claim", claims.eval(t, "DELETE", celAPIUser, nil, root))
}

func TestAgentsPolicyRefusesNetworkPolicyMutants(t *testing.T) {
	nps := policies(t)["huddle-go-api-harness-netpols"]
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(p corev1.Protocol, n int) networkingv1.NetworkPolicyPort {
		v := intstr.FromInt32(int32(n))
		return networkingv1.NetworkPolicyPort{Protocol: &p, Port: &v}
	}
	block := func(cidr string) networkingv1.NetworkPolicyEgressRule {
		return networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: cidr}}},
			Ports: []networkingv1.NetworkPolicyPort{port(tcp, 443)},
		}
	}
	addRule := func(r networkingv1.NetworkPolicyEgressRule) func(*networkingv1.NetworkPolicy) {
		return func(n *networkingv1.NetworkPolicy) { n.Spec.Egress = append(n.Spec.Egress, r) }
	}
	// Rules 0, 1, 2 are DNS, hub and the first provider (kube.NetworkPolicy).
	dns := func(n *networkingv1.NetworkPolicy) *networkingv1.NetworkPolicyEgressRule { return &n.Spec.Egress[0] }
	hubR := func(n *networkingv1.NetworkPolicy) *networkingv1.NetworkPolicyEgressRule { return &n.Spec.Egress[1] }
	prov := func(n *networkingv1.NetworkPolicy) *networkingv1.NetworkPolicyEgressRule { return &n.Spec.Egress[2] }
	// llama is the private provider rule (192.168.77.11/32 TCP 9100).
	llama := func(n *networkingv1.NetworkPolicy) *networkingv1.NetworkPolicyEgressRule {
		r := llamaRule(n)
		if r == nil {
			panic("no llama-swap rule")
		}
		return r
	}
	llamaCIDR := func(cidr string) func(*networkingv1.NetworkPolicy) {
		return func(n *networkingv1.NetworkPolicy) { llama(n).To[0].IPBlock.CIDR = cidr }
	}
	llamaPort := func(p corev1.Protocol, num int) func(*networkingv1.NetworkPolicy) {
		return func(n *networkingv1.NetworkPolicy) { llama(n).Ports = []networkingv1.NetworkPolicyPort{port(p, num)} }
	}
	private := func(cidr string, num int) networkingv1.NetworkPolicyEgressRule {
		r := block(cidr)
		r.Ports = []networkingv1.NetworkPolicyPort{port(tcp, num)}
		return r
	}
	// IMM-2762 (ADR 0002 3.2 amended): these were refused while the only
	// ipBlocks admitted were public providers and llama-swap. A custom CIDR
	// rule now admits any block outside the floor CIDRs (the cluster's own
	// ranges and special-use space, which keep their own mutants: "private
	// 10", "lan 192.168", "loopback", "metadata" and the rest below stay
	// refused) on any ports, so an Organization Admin can open a LAN host.
	// That is the feature, and it widens what a compromised API could send:
	// the LAN outside the nodes is no longer out of its reach. The cases here
	// are admitted on purpose, and TestNetpolCustomCIDRMutants pins the shape.
	nowCustomCIDR := map[string]bool{
		"cgnat low": true, "cgnat mid": true, "cgnat 70s": true, "cgnat 99": true, "cgnat high": true,
		"benchmarking 18": true, "benchmarking 19": true, "ietf assignments": true,
		"wide /15": true, "per-launch wide /8": true,
		"per-launch private host": true, "per-launch llama wrong port": true,
		"extra private .12:9100": true, "extra .11:11434": true, "extra .11:22": true,
		"llama host .12": true, "llama ollama port": true, "llama ssh": true, "llama udp": true, "llama two ports": true,
		"llama except": true, "rule all ports": true, "provider except": true, "provider udp": true, "provider two ports": true,
	}
	for name, mut := range map[string]func(*networkingv1.NetworkPolicy){
		"no component label": func(n *networkingv1.NetworkPolicy) { delete(n.Labels, kube.ComponentLabel) },
		"empty podSelector":  func(n *networkingv1.NetworkPolicy) { n.Spec.PodSelector = metav1.LabelSelector{} },
		"extra selector label": func(n *networkingv1.NetworkPolicy) {
			n.Spec.PodSelector.MatchLabels[kube.ComponentLabel] = kube.ComponentValue
		},
		"selector by component only": func(n *networkingv1.NetworkPolicy) {
			n.Spec.PodSelector.MatchLabels = map[string]string{kube.ComponentLabel: kube.ComponentValue}
		},
		"matchExpressions": func(n *networkingv1.NetworkPolicy) {
			n.Spec.PodSelector.MatchExpressions = []metav1.LabelSelectorRequirement{{Key: "x", Operator: metav1.LabelSelectorOpExists}}
		},
		"name not selector": func(n *networkingv1.NetworkPolicy) { n.Name = kube.ObjectName("other") },
		"launch not hex": func(n *networkingv1.NetworkPolicy) {
			n.Spec.PodSelector.MatchLabels[kube.LaunchLabel] = "x"
			n.Name = "harness-x"
		},
		"egress only type": func(n *networkingv1.NetworkPolicy) {
			n.Spec.PolicyTypes = []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}
		},
		"ingress allowed":  func(n *networkingv1.NetworkPolicy) { n.Spec.Ingress = []networkingv1.NetworkPolicyIngressRule{{}} },
		"no egress rules":  func(n *networkingv1.NetworkPolicy) { n.Spec.Egress = nil },
		"rule to anywhere": addRule(networkingv1.NetworkPolicyEgressRule{Ports: []networkingv1.NetworkPolicyPort{port(tcp, 443)}}),
		"rule all ports":   func(n *networkingv1.NetworkPolicy) { prov(n).Ports = nil },
		"world v4":         addRule(block("0.0.0.0/0")),
		"world v6":         addRule(block("::/0")),
		"wide /15":         addRule(block("160.78.0.0/15")),
		// A per-launch block is held to the same rule as an operator one
		// (IMM-2260): nothing wider than /16, and no private host but llama-swap.
		"per-launch wide /8":          addRule(block("203.0.0.0/8")),
		"per-launch private host":     addRule(private("192.168.77.99/32", 443)),
		"per-launch llama wrong port": addRule(private("192.168.77.11/32", 443)),
		"wide v6 /31":                 addRule(block("2607:6bc0::/31")),
		"private 10":                  addRule(block("10.0.0.0/16")),
		"private 172":                 addRule(block("172.16.0.0/16")),
		"private 172.31":              addRule(block("172.31.4.0/24")),
		"lan 192.168":                 addRule(block("192.168.77.10/32")),
		"loopback":                    addRule(block("127.0.0.1/32")),
		"metadata":                    addRule(block("169.254.169.254/32")),
		"this network":                addRule(block("0.1.0.0/16")),
		"v6 ula":                      addRule(block("fd00:1::/48")),
		"v6 ula upper":                addRule(block("FD00:1::/48")),
		"v6 link-local":               addRule(block("fe80::/64")),
		"v6 mapped":                   addRule(block("::ffff:10.0.0.1/128")),
		// IMM-2487: the provider branch refuses what the internet rule's
		// except list does, and IPv4-mapped IPv6 in any spelling. Probed on
		// 2026-11-19: each of these was admitted before the fix.
		"mapped expanded lan":    addRule(block("0:0:0:0:0:ffff:c0a8:a/128")),
		"mapped zero padded":     addRule(block("0000:0000:0000:0000:0000:ffff:c0a8:000a/128")),
		"mapped compressed hex":  addRule(block("::ffff:c0a8:a/128")),
		"mapped mixed lan":       addRule(block("0::ffff:192.168.77.10/128")),
		"mapped public":          addRule(block("::ffff:8.8.8.8/128")),
		"mapped public expanded": addRule(block("0:0:0:0:0:ffff:808:808/128")),
		"v4 compatible expanded": addRule(block("0:0:0:0:0:0:c0a8:a/128")),
		"6to4":                   addRule(block("2002::/32")),
		"6to4 lan":               addRule(block("2002:c0a8:a::/48")),
		"teredo compressed":      addRule(block("2001::/32")),
		"teredo one zero":        addRule(block("2001:0:4136::/48")),
		"teredo two zeros":       addRule(block("2001:00::/32")),
		"teredo three zeros":     addRule(block("2001:000:1::/48")),
		"teredo four zeros":      addRule(block("2001:0000::/32")),
		"v6 not global":          addRule(block("1000::/32")),
		"v6 4000":                addRule(block("4000::/32")),
		"cgnat low":              addRule(block("100.64.0.0/16")),
		"cgnat mid":              addRule(block("100.100.1.1/32")),
		"cgnat 70s":              addRule(block("100.70.1.1/32")),
		"cgnat 99":               addRule(block("100.99.1.1/32")),
		"mapped hex like global": addRule(block("0:0:0:0:0:ffff:2001:101/128")),
		"cgnat high":             addRule(block("100.127.255.1/32")),
		"benchmarking 18":        addRule(block("198.18.0.0/16")),
		"benchmarking 19":        addRule(block("198.19.4.0/24")),
		"ietf assignments":       addRule(block("192.0.0.0/24")),
		"multicast":              addRule(block("224.0.0.0/16")),
		"multicast high":         addRule(block("239.1.1.1/32")),
		"reserved":               addRule(block("240.0.0.0/16")),
		"broadcast":              addRule(block("255.255.255.255/32")),
		"provider except":        func(n *networkingv1.NetworkPolicy) { prov(n).To[0].IPBlock.Except = []string{"160.79.104.0/24"} },
		"provider udp":           func(n *networkingv1.NetworkPolicy) { prov(n).Ports = []networkingv1.NetworkPolicyPort{port(udp, 443)} },
		"provider two ports": func(n *networkingv1.NetworkPolicy) {
			prov(n).Ports = append(prov(n).Ports, port(tcp, 22))
		},
		"provider endPort": func(n *networkingv1.NetworkPolicy) { e := int32(65535); prov(n).Ports[0].EndPort = &e },
		"provider plus selector": func(n *networkingv1.NetworkPolicy) {
			prov(n).To[0].PodSelector = &metav1.LabelSelector{}
		},
		"two peers": func(n *networkingv1.NetworkPolicy) {
			prov(n).To = append(prov(n).To, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0"}})
		},
		"dns port 80":         func(n *networkingv1.NetworkPolicy) { dns(n).Ports = append(dns(n).Ports, port(tcp, 80)) },
		"dns all kube-system": func(n *networkingv1.NetworkPolicy) { dns(n).To[0].PodSelector = &metav1.LabelSelector{} },
		"dns no pod selector": func(n *networkingv1.NetworkPolicy) { dns(n).To[0].PodSelector = nil },
		"dns other namespace": func(n *networkingv1.NetworkPolicy) {
			dns(n).To[0].NamespaceSelector.MatchLabels = map[string]string{"kubernetes.io/metadata.name": "huddle-go-dev"}
		},
		"hub all namespaces": func(n *networkingv1.NetworkPolicy) { hubR(n).To[0].NamespaceSelector = &metav1.LabelSelector{} },
		// Not "huddle": since IMM-2462 a namespace outside the hard floor
		// is admitted by the in-cluster Service branch, so the hub's
		// pinning is shown with a floor namespace other than the hub's.
		"hub other namespace": func(n *networkingv1.NetworkPolicy) {
			hubR(n).To[0].NamespaceSelector.MatchLabels = map[string]string{"kubernetes.io/metadata.name": "huddle-go-prod"}
		},
		"hub all pods": func(n *networkingv1.NetworkPolicy) { hubR(n).To[0].PodSelector = &metav1.LabelSelector{} },
		"hub other pods": func(n *networkingv1.NetworkPolicy) {
			hubR(n).To[0].PodSelector.MatchLabels = map[string]string{"app": "postgres"}
		},
		"hub no ns selector": func(n *networkingv1.NetworkPolicy) { hubR(n).To[0].NamespaceSelector = nil },
		"hub two ports":      func(n *networkingv1.NetworkPolicy) { hubR(n).Ports = append(hubR(n).Ports, port(tcp, 5432)) },
		"hub udp":            func(n *networkingv1.NetworkPolicy) { hubR(n).Ports = []networkingv1.NetworkPolicyPort{port(udp, 8080)} },
		// The private provider rule admits exactly 192.168.77.11/32 on TCP
		// 9100 (IMM-2095). Each mutant is the dev rule changed one way.
		"llama host .12":          llamaCIDR("192.168.77.12/32"),
		"llama /24":               llamaCIDR("192.168.77.0/24"),
		"llama /31":               llamaCIDR("192.168.77.10/31"),
		"llama 10/8":              llamaCIDR("10.0.0.0/8"),
		"llama world":             llamaCIDR("0.0.0.0/0"),
		"llama v6 mapped":         llamaCIDR("::ffff:192.168.77.11/128"),
		"llama ollama port":       llamaPort(tcp, 11434),
		"llama ssh":               llamaPort(tcp, 22),
		"llama udp":               llamaPort(udp, 9100),
		"llama named port":        func(n *networkingv1.NetworkPolicy) { v := intstr.FromString("http"); llama(n).Ports[0].Port = &v },
		"llama string port":       func(n *networkingv1.NetworkPolicy) { v := intstr.FromString("9100"); llama(n).Ports[0].Port = &v },
		"llama two ports":         func(n *networkingv1.NetworkPolicy) { llama(n).Ports = append(llama(n).Ports, port(tcp, 22)) },
		"llama endPort":           func(n *networkingv1.NetworkPolicy) { e := int32(9200); llama(n).Ports[0].EndPort = &e },
		"llama except":            func(n *networkingv1.NetworkPolicy) { llama(n).To[0].IPBlock.Except = []string{"192.168.77.11/32"} },
		"llama plus pod selector": func(n *networkingv1.NetworkPolicy) { llama(n).To[0].PodSelector = &metav1.LabelSelector{} },
		"llama plus ns selector":  func(n *networkingv1.NetworkPolicy) { llama(n).To[0].NamespaceSelector = &metav1.LabelSelector{} },
		"llama two peers": func(n *networkingv1.NetworkPolicy) {
			llama(n).To = append(llama(n).To, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: "192.168.77.12/32"}})
		},
		"extra private .12:9100":  addRule(private("192.168.77.12/32", 9100)),
		"extra private 10/8:9100": addRule(private("10.0.0.0/8", 9100)),
		"extra .11:11434":         addRule(private("192.168.77.11/32", 11434)),
		"extra .11:22":            addRule(private("192.168.77.11/32", 22)),
		"hub selector exprs": func(n *networkingv1.NetworkPolicy) {
			hubR(n).To[0].PodSelector.MatchExpressions = []metav1.LabelSelectorRequirement{{Key: "x", Operator: metav1.LabelSelectorOpDoesNotExist}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			n := celNetpol(t)
			mut(n)
			if nowCustomCIDR[name] {
				mustAllow(t, name, nps.eval(t, "CREATE", celAPIUser, n, nil))
				return
			}
			mustRefuse(t, name, nps.eval(t, "CREATE", celAPIUser, n, nil))
			// IMM-2770: the same widening is refused as an UPDATE of a valid
			// policy, so an update is held to the floor branch by branch.
			mustRefuse(t, name+" (UPDATE)", nps.eval(t, "UPDATE", celAPIUser, n, celNetpol(t)))
		})
	}
	deny := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "default-deny", Namespace: celAgentsNS, Labels: map[string]string{"app.kubernetes.io/part-of": "huddle-go"}},
		Spec:       networkingv1.NetworkPolicySpec{PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}},
	}
	mustRefuse(t, "delete default-deny", nps.eval(t, "DELETE", celAPIUser, nil, deny))
}

// TestAgentsQuotaCapsStorage pins the storage totals of both
// agents-namespace.yaml manifests (IMM-3041): requests.storage covers the
// broker's static 1Ti root claim, the per-project, volume and repo claims and
// the headroom set out in the manifest header, and the claim count is capped.
// Dev and prod must match.
func TestAgentsQuotaCapsStorage(t *testing.T) {
	got := map[string]map[string]string{}
	for _, dir := range []string{"deploy/dev", "deploy/prod"} {
		data, err := readManifest(dir + "/agents-namespace.yaml")
		if err != nil {
			t.Fatal(err)
		}
		dec := yaml.NewDecoder(strings.NewReader(string(data)))
		for {
			var doc struct {
				Kind string `yaml:"kind"`
				Spec struct {
					Hard map[string]string `yaml:"hard"`
				} `yaml:"spec"`
			}
			if err := dec.Decode(&doc); err != nil {
				break
			}
			if doc.Kind == "ResourceQuota" {
				got[dir] = doc.Spec.Hard
			}
		}
		hard := got[dir]
		// 1Ti broker claim + 300Gi project claims + 500Gi volumes + 1000Gi
		// repo workspaces + about 2Gi auth claims, plus headroom: 3Ti.
		committed := resource.MustParse("2826Gi")
		storage, ok := hard["requests.storage"]
		if !ok {
			t.Errorf("%s: quota has no requests.storage", dir)
			continue
		}
		q := resource.MustParse(storage)
		if q.Cmp(resource.MustParse("3Ti")) != 0 {
			t.Errorf("%s: requests.storage = %s, want 3Ti", dir, storage)
		}
		if q.Cmp(committed) <= 0 {
			t.Errorf("%s: requests.storage %s leaves no headroom over the %s the header counts", dir, storage, committed.String())
		}
		// A repo claim at the 1Ti install maximum must fit beside the broker's
		// 1Ti, and the quota must still refuse a third.
		if q.Cmp(resource.MustParse("2Ti")) < 0 || q.Cmp(resource.MustParse("3Ti")) >= 1 {
			t.Errorf("%s: requests.storage %s outside the 2Ti-3Ti band", dir, storage)
		}
		if hard["persistentvolumeclaims"] != "400" {
			t.Errorf("%s: persistentvolumeclaims = %q, want 400", dir, hard["persistentvolumeclaims"])
		}
	}
	for _, key := range []string{"requests.storage", "persistentvolumeclaims"} {
		if got["deploy/dev"][key] != got["deploy/prod"][key] {
			t.Errorf("%s differs: dev %q, prod %q", key, got["deploy/dev"][key], got["deploy/prod"][key])
		}
	}
}

// quotaHarnessPods is how many harness pods the namespace's ResourceQuota
// admits at once (IMM-2651): one per sub-agent headroom slot, plus the broker
// is counted on top of it.
const quotaHarnessPods = 20

// TestAgentsQuotaFitsTheDriver pins both agents-namespace.yaml manifests to
// the driver's per-pod sizes (IMM-2651). The quota holds quotaHarnessPods
// harness pods plus the files broker, its requests are exactly those pods'
// requests plus the broker's, and it carries no limits totals. The LimitRange
// default memory is the driver's limit, and its max is the most an image may
// be given (runtime.MaxMemoryLimit, IMM-2619).
func TestAgentsQuotaFitsTheDriver(t *testing.T) {
	for _, dir := range []string{"deploy/dev", "deploy/prod"} {
		t.Run(dir, func(t *testing.T) { agentsQuotaFitsTheDriver(t, dir) })
	}
}

func agentsQuotaFitsTheDriver(t *testing.T, dir string) {
	data, err := readManifest(dir + "/agents-namespace.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var hard map[string]string
	var limits []struct {
		Type           string            `yaml:"type"`
		Default        map[string]string `yaml:"default"`
		DefaultRequest map[string]string `yaml:"defaultRequest"`
		Max            map[string]string `yaml:"max"`
	}
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var doc struct {
			Kind string `yaml:"kind"`
			Spec struct {
				Hard   map[string]string `yaml:"hard"`
				Limits []struct {
					Type           string            `yaml:"type"`
					Default        map[string]string `yaml:"default"`
					DefaultRequest map[string]string `yaml:"defaultRequest"`
					Max            map[string]string `yaml:"max"`
				} `yaml:"limits"`
			} `yaml:"spec"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		switch doc.Kind {
		case "ResourceQuota":
			hard = doc.Spec.Hard
		case "LimitRange":
			for _, l := range doc.Spec.Limits {
				limits = append(limits, l)
			}
		}
	}
	if hard == nil || len(limits) != 1 || limits[0].Type != "Container" {
		t.Fatalf("quota %v, limit ranges %+v", hard, limits)
	}
	// The quota holds quotaHarnessPods harness pods plus the one files broker
	// pod (IMM-2423): its requests are quotaHarnessPods x the driver's per-pod
	// requests plus the broker manifest's own.
	pods := resource.MustParse(hard["pods"])
	n := pods.Value() - 1
	if n != quotaHarnessPods {
		t.Fatalf("pods = %v, want %d (%d harness pods and the broker)", hard["pods"], quotaHarnessPods+1, quotaHarnessPods)
	}
	for _, key := range []string{"limits.cpu", "limits.memory"} {
		if v, ok := hard[key]; ok {
			t.Errorf("quota %s = %s, want no limits totals (IMM-2651)", key, v)
		}
	}
	broker := brokerContainer(t, dir).Resources
	times := func(s string, extra resource.Quantity) resource.Quantity {
		q := resource.MustParse(s)
		sum := resource.NewMilliQuantity(q.MilliValue()*n+extra.MilliValue(), q.Format)
		return *sum
	}
	for key, c := range map[string]struct {
		per   string
		extra resource.Quantity
	}{
		"requests.cpu":    {kube.DefaultCPURequest, *broker.Requests.Cpu()},
		"requests.memory": {kube.DefaultMemoryRequest, *broker.Requests.Memory()},
	} {
		got, want := resource.MustParse(hard[key]), times(c.per, c.extra)
		if got.Cmp(want) != 0 {
			t.Errorf("quota %s = %s, want %d x %s + the broker's %s = %s", key, hard[key], n, c.per, c.extra.String(), want.String())
		}
	}
	l := limits[0]
	// IMM-2655 (owner, 2026-11-23): one agent per pod, so the default memory
	// is back to 2Gi, with the 8Gi ceiling an image may ask for unchanged.
	// Pinned as literals as well as against the driver's constants, so a
	// change to both at once cannot slip by.
	if l.Default["memory"] != "2Gi" || kube.DefaultMemoryLimit != "2Gi" || l.Max["memory"] != "8Gi" {
		t.Errorf("limit range default memory = %s (driver %s), max %s; want 2Gi, 2Gi, 8Gi", l.Default["memory"], kube.DefaultMemoryLimit, l.Max["memory"])
	}
	for _, c := range []struct {
		m        map[string]string
		key, per string
	}{
		{l.Default, "cpu", kube.DefaultCPULimit}, {l.Default, "memory", kube.DefaultMemoryLimit},
		// The most an image may be given (IMM-2619): a bigger pod is refused
		// by the API first, and by this max if it ever got through.
		{l.Max, "cpu", runtime.MaxCPULimit}, {l.Max, "memory", runtime.MaxMemoryLimit},
		{l.DefaultRequest, "cpu", kube.DefaultCPURequest}, {l.DefaultRequest, "memory", kube.DefaultMemoryRequest},
	} {
		got, want := resource.MustParse(c.m[c.key]), resource.MustParse(c.per)
		if got.Cmp(want) != 0 {
			t.Errorf("limit range %s = %s, want %s", c.key, c.m[c.key], c.per)
		}
	}
}

// llamaRule is the egress rule to 192.168.77.11/32, or nil.
func llamaRule(n *networkingv1.NetworkPolicy) *networkingv1.NetworkPolicyEgressRule {
	for i, r := range n.Spec.Egress {
		if len(r.To) > 0 && r.To[0].IPBlock != nil && r.To[0].IPBlock.CIDR == "192.168.77.11/32" {
			return &n.Spec.Egress[i]
		}
	}
	return nil
}

// The files guard (IMM-2424) matches every requester but the API, and only
// pods that reach storage. celController is the requester of the broker's
// pod: the Deployment controller's ServiceAccount.
const celController = "system:serviceaccount:kube-system:replicaset-controller"

func guardPolicy(t *testing.T) *compiled { return policies(t)["huddle-go-agents-files-guard"] }

// mustGuardAllow and mustGuardRefuse are mustAllow and mustRefuse for the
// guard: matched is required, because a pod that falls outside the match is
// admitted unchecked, which is exactly the bypass these tests look for.
func guardAllows(t *testing.T, what string, p *corev1.Pod) {
	t.Helper()
	mustAllow(t, what, guardPolicy(t).eval(t, "CREATE", celController, p, nil))
}

func guardRefuses(t *testing.T, what string, p *corev1.Pod) {
	t.Helper()
	mustRefuse(t, what, guardPolicy(t).eval(t, "CREATE", celController, p, nil))
}

func TestFilesGuardAdmitsTheBrokerPod(t *testing.T) {
	for _, dir := range []string{"deploy/dev", "deploy/prod"} {
		p := brokerPod(t, dir)
		guardAllows(t, dir+" broker pod, server-defaulted", p)
		// Undefaulted, as the template reads in the manifest.
		d := brokerDeployment(t, dir)
		raw := &corev1.Pod{Spec: *d.Spec.Template.Spec.DeepCopy()}
		raw.Labels = d.Spec.Template.Labels
		raw.Spec.Containers[0].Image = strings.ReplaceAll(raw.Spec.Containers[0].Image, "sha256:set-by-pipeline", testDigest)
		guardAllows(t, dir+" broker pod, as written", raw)
	}
	// The broker image by digest, and a user other than the controller.
	p := brokerPod(t, "deploy/dev")
	p.Spec.Containers[0].Image = "registry.example.com:30500/huddle-go-files@sha256:" + celDigestHex
	guardAllows(t, "broker by digest", p)
	mustAllow(t, "broker pod made by an admin", guardPolicy(t).eval(t, "CREATE", "kubernetes-admin", brokerPod(t, "deploy/dev"), nil))
}

// What a patch to the Deployment may still change, stated so it is pinned:
// the image tag within the broker's repository, the four tuning variables,
// the cpu and memory numbers (the LimitRange max and the quota bound them),
// probe timing, port names and extra labels. None reaches storage or another
// Secret. If one of these starts failing, the policy got stricter and this
// list shrinks; if a pod outside it starts passing, the guard got weaker.
func TestFilesGuardAllowsOnlyBenignPatches(t *testing.T) {
	small := resource.MustParse("100m")
	for name, mut := range map[string]func(*corev1.Pod){
		"another digest": func(p *corev1.Pod) {
			p.Spec.Containers[0].Image = "registry.example.com:30500/huddle-go-files@sha256:" + strings.Repeat("ab", 32)
		},
		"log level": func(p *corev1.Pod) { setEnv(p, "HUDDLE_FILES_LOG_LEVEL", "debug") },
		"max list": func(p *corev1.Pod) {
			p.Spec.Containers[0].Env = append(p.Spec.Containers[0].Env, corev1.EnvVar{Name: "HUDDLE_FILES_MAX_LIST", Value: "10"})
		},
		"max upload time": func(p *corev1.Pod) {
			p.Spec.Containers[0].Env = append(p.Spec.Containers[0].Env, corev1.EnvVar{Name: "HUDDLE_FILES_MAX_UPLOAD_TIME", Value: "1m"})
		},
		"max inflight": func(p *corev1.Pod) {
			p.Spec.Containers[0].Env = append(p.Spec.Containers[0].Env, corev1.EnvVar{Name: "HUDDLE_FILES_MAX_INFLIGHT", Value: "8"})
		},
		"limits":       func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Limits[corev1.ResourceCPU] = small },
		"extra label":  func(p *corev1.Pod) { p.Labels["x"] = "y" },
		"an emptyDir":  func(p *corev1.Pod) { p.Spec.Volumes = append(p.Spec.Volumes, emptyDirVolume("tmp")) },
		"probe timing": func(p *corev1.Pod) { p.Spec.Containers[0].LivenessProbe.PeriodSeconds = 3 },
		"annotation":   func(p *corev1.Pod) { p.Annotations = map[string]string{"a": "b"} },
	} {
		t.Run(name, func(t *testing.T) {
			p := brokerPod(t, "deploy/dev")
			mut(p)
			guardAllows(t, name, p)
		})
	}
}

func setEnv(p *corev1.Pod, name, value string) {
	for i := range p.Spec.Containers[0].Env {
		if p.Spec.Containers[0].Env[i].Name == name {
			p.Spec.Containers[0].Env[i].Value = value
		}
	}
}

func emptyDirVolume(name string) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
}

// TestFilesGuardChecksEveryPodThatReachesStorage is the bypass table: pods
// that are NOT the broker, each reaching storage by a different volume kind,
// from any requester but the API. Every one must be matched (so the guard
// looks at it) and refused. The pods are a harness-shaped pod (valid for the
// API's policy, the shape most likely to be copied) with its volumes swapped.
func TestFilesGuardChecksEveryPodThatReachesStorage(t *testing.T) {
	vol := func(name string, src corev1.VolumeSource) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: src}
	}
	pvc := func(claim string) corev1.VolumeSource {
		return corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}
	}
	storage := map[string]corev1.VolumeSource{
		"inline nfs":           {NFS: &corev1.NFSVolumeSource{Server: "192.168.77.10", Path: "/data/k8s-nfs"}},
		"hostPath":             {HostPath: &corev1.HostPathVolumeSource{Path: "/"}},
		"csi ephemeral":        {CSI: &corev1.CSIVolumeSource{Driver: "nfs.csi.k8s.io"}},
		"iscsi":                {ISCSI: &corev1.ISCSIVolumeSource{TargetPortal: "1.2.3.4", IQN: "iqn", Lun: 0}},
		"generic ephemeral":    {Ephemeral: &corev1.EphemeralVolumeSource{VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{}}},
		"project files claim":  pvc(volumes.FilesClaim(celProject)),
		"project sessions":     pvc(volumes.SessionsClaim(celProject)),
		"another project":      pvc(volumes.FilesClaim(celOther)),
		"postgres claim":       pvc("postgres-data"),
		"root claim by name":   pvc(celRootClaim),
		"empty volume source":  {},
		"cephfs":               {CephFS: &corev1.CephFSVolumeSource{Monitors: []string{"m"}}},
		"local-ish flexVolume": {FlexVolume: &corev1.FlexVolumeSource{Driver: "x"}},
	}
	for name, src := range storage {
		t.Run("only "+name, func(t *testing.T) {
			// A harness pod whose only volume is this one.
			p := defaulted(celPod(t))
			p.Spec.Volumes = []corev1.Volume{vol("v", src)}
			guardRefuses(t, "harness-shaped pod with "+name, p)
			// The broker's own pod with its claim swapped for this one: the
			// labels and security context are right, the volume is not.
			b := brokerPod(t, "deploy/dev")
			b.Spec.Volumes = []corev1.Volume{vol("root", src)}
			if name != "root claim by name" {
				guardRefuses(t, "broker-shaped pod with "+name, b)
			}
		})
		if name == "root claim by name" {
			continue // the same claim twice; asserted allowed below
		}
		t.Run("added to the broker's pod: "+name, func(t *testing.T) {
			b := brokerPod(t, "deploy/dev")
			b.Spec.Volumes = append(b.Spec.Volumes, vol("extra", src))
			guardRefuses(t, "broker plus "+name, b)
		})
	}
	// A second PVC next to the root claim, and the root claim twice under
	// another volume name (still the one claim, so it stays allowed).
	b := brokerPod(t, "deploy/dev")
	b.Spec.Volumes = append(b.Spec.Volumes, vol("second", pvc(celRootClaim)))
	guardAllows(t, "the same claim mounted under two volume names", b)

	// Not storage: a pod with only these five kinds, or none, is not the
	// guard's business, so it is not matched at all.
	free := map[string]corev1.VolumeSource{
		"emptyDir":    {EmptyDir: &corev1.EmptyDirVolumeSource{}},
		"configMap":   {ConfigMap: &corev1.ConfigMapVolumeSource{}},
		"secret":      {Secret: &corev1.SecretVolumeSource{SecretName: "s"}},
		"projected":   {Projected: &corev1.ProjectedVolumeSource{}},
		"downwardAPI": {DownwardAPI: &corev1.DownwardAPIVolumeSource{}},
	}
	for name, src := range free {
		p := defaulted(celPod(t))
		p.Spec.Volumes = []corev1.Volume{vol("v", src)}
		if v := guardPolicy(t).eval(t, "CREATE", celController, p, nil); v.matched {
			t.Errorf("a pod with only a %s volume was matched by the files guard", name)
		}
	}
	none := defaulted(celPod(t))
	none.Spec.Volumes = nil
	if v := guardPolicy(t).eval(t, "CREATE", celController, none, nil); v.matched {
		t.Error("a pod with no volumes was matched by the files guard")
	}
	// One storage volume among free ones is enough to be checked.
	mix := defaulted(celPod(t))
	mix.Spec.Volumes = []corev1.Volume{emptyDirVolume("a"), vol("b", storage["hostPath"]), emptyDirVolume("c")}
	guardRefuses(t, "a hostPath hidden among emptyDirs", mix)

	// The API's own pods are the other policies' business, not this one's.
	if v := guardPolicy(t).eval(t, "CREATE", celAPIUser, defaulted(celPod(t)), nil); v.matched {
		t.Error("the files guard matched the API's ServiceAccount")
	}
}

// TestFilesGuardRefusesBrokerMutants gives every term of the guard its own
// mutant of the real broker pod.
func TestFilesGuardRefusesBrokerMutants(t *testing.T) {
	c0 := func(p *corev1.Pod) *corev1.Container { return &p.Spec.Containers[0] }
	sc := func(p *corev1.Pod) *corev1.SecurityContext { return c0(p).SecurityContext }
	img := func(s string) func(*corev1.Pod) { return func(p *corev1.Pod) { c0(p).Image = s } }
	repo := "registry.example.com:30500/huddle-go-files"
	tr, fl, zero := true, false, int64(0)
	token := func(p *corev1.Pod) *corev1.EnvVar {
		for i := range c0(p).Env {
			if c0(p).Env[i].Name == "HUDDLE_FILES_TOKEN" {
				return &c0(p).Env[i]
			}
		}
		panic("no token env")
	}
	addEnv := func(e corev1.EnvVar) func(*corev1.Pod) {
		return func(p *corev1.Pod) { c0(p).Env = append(c0(p).Env, e) }
	}
	for name, mut := range map[string]func(*corev1.Pod){
		// identity
		"no labels":              func(p *corev1.Pod) { p.Labels = nil },
		"name label absent":      func(p *corev1.Pod) { delete(p.Labels, "app.kubernetes.io/name") },
		"name label other":       func(p *corev1.Pod) { p.Labels["app.kubernetes.io/name"] = "huddle-files2" },
		"component label absent": func(p *corev1.Pod) { delete(p.Labels, "app.kubernetes.io/component") },
		"component harness":      func(p *corev1.Pod) { p.Labels["app.kubernetes.io/component"] = "harness" },
		"component other":        func(p *corev1.Pod) { p.Labels["app.kubernetes.io/component"] = "files-broker2" },
		// containers and image
		"second container": func(p *corev1.Pod) {
			s := c0(p).DeepCopy()
			s.Name = "side"
			p.Spec.Containers = append(p.Spec.Containers, *s)
		},
		"sidecar other image": func(p *corev1.Pod) {
			s := c0(p).DeepCopy()
			s.Name, s.Image = "side", "docker.io/library/busybox:1"
			p.Spec.Containers = append(p.Spec.Containers, *s)
		},
		"init container":    func(p *corev1.Pod) { p.Spec.InitContainers = []corev1.Container{*c0(p).DeepCopy()} },
		"image other repo":  img("docker.io/library/busybox:1"),
		"harness image":     img(settings.DefaultKubeImageRepo + ":1"),
		"image repo prefix": img(repo + "EVIL:1"),
		"image repo dash":   img(repo + "-evil:1"),
		"image host trick":  img(repo + ".evil.com/x:1"),
		"image path trick":  img(repo + "/x:1"),
		"image no tag":      img(repo),
		"image empty tag":   img(repo + ":"),
		"image tag slash":   img(repo + ":x/y"),
		// A tag is refused, however well formed: any pipeline can re-push it.
		"image by tag":             img(repo + ":abc123"),
		"image by latest":          img(repo + ":latest"),
		"image by full sha tag":    img(repo + ":" + strings.Repeat("a", 40)),
		"image digest placeholder": img(repo + "@sha256:set-by-pipeline"),
		"image digest hex only":    img(repo + "@" + celDigestHex),
		"image digest upper":       img(repo + "@sha256:" + strings.ToUpper(celDigestHex)),
		"image digest 63 hex":      img(repo + "@sha256:" + celDigestHex[:63]),
		"image digest 65 hex":      img(repo + "@sha256:" + celDigestHex + "a"),
		"image digest trailing":    img(repo + "@sha256:" + celDigestHex + "\n"),
		"image short digest":       img(repo + "@sha256:abc"),
		"image other digest":       img(repo + "@md5:" + celDigestHex[:32]),
		"image tag+digest":         img(repo + ":1@sha256:" + celDigestHex),
		// volumes
		"no root claim volume": func(p *corev1.Pod) { p.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "huddle-files-root2" },
		"root claim suffix":    func(p *corev1.Pod) { p.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = celRootClaim + "x" },
		"root claim prefix":    func(p *corev1.Pod) { p.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "x" + celRootClaim },
		"project claim instead": func(p *corev1.Pod) {
			p.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = volumes.FilesClaim(celProject)
		},
		"projected token volume": func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "t", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{}}})
		},
		"secret volume": func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "t", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "harness-token"}}})
		},
		"configMap volume": func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "t", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{}}})
		},
		// pod security
		"pod runAsNonRoot false":  func(p *corev1.Pod) { p.Spec.SecurityContext.RunAsNonRoot = &fl },
		"pod runAsNonRoot absent": func(p *corev1.Pod) { p.Spec.SecurityContext.RunAsNonRoot = nil },
		"pod uid 0":               func(p *corev1.Pod) { p.Spec.SecurityContext.RunAsUser = &zero },
		"pod seccomp unconfined":  func(p *corev1.Pod) { p.Spec.SecurityContext.SeccompProfile.Type = corev1.SeccompProfileTypeUnconfined },
		"pod seccomp absent":      func(p *corev1.Pod) { p.Spec.SecurityContext.SeccompProfile = nil },
		"pod no securityContext":  func(p *corev1.Pod) { p.Spec.SecurityContext = nil },
		"automount true":          func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = &tr },
		"automount absent":        func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = nil },
		"other service account":   func(p *corev1.Pod) { p.Spec.ServiceAccountName = "huddle-go-api" },
		"hostNetwork":             func(p *corev1.Pod) { p.Spec.HostNetwork = true },
		"hostPID":                 func(p *corev1.Pod) { p.Spec.HostPID = true },
		"hostIPC":                 func(p *corev1.Pod) { p.Spec.HostIPC = true },
		// container security
		"privileged true":         func(p *corev1.Pod) { sc(p).Privileged = &tr },
		"escalation true":         func(p *corev1.Pod) { sc(p).AllowPrivilegeEscalation = &tr },
		"escalation absent":       func(p *corev1.Pod) { sc(p).AllowPrivilegeEscalation = nil },
		"readOnlyRoot false":      func(p *corev1.Pod) { sc(p).ReadOnlyRootFilesystem = &fl },
		"readOnlyRoot absent":     func(p *corev1.Pod) { sc(p).ReadOnlyRootFilesystem = nil },
		"container uid 0":         func(p *corev1.Pod) { sc(p).RunAsUser = &zero },
		"container nonroot false": func(p *corev1.Pod) { sc(p).RunAsNonRoot = &fl },
		"container seccomp": func(p *corev1.Pod) {
			sc(p).SeccompProfile = &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined}
		},
		"drop ALL removed":         func(p *corev1.Pod) { sc(p).Capabilities.Drop = []corev1.Capability{"NET_RAW"} },
		"cap added":                func(p *corev1.Pod) { sc(p).Capabilities.Add = []corev1.Capability{"NET_ADMIN"} },
		"container no securityCtx": func(p *corev1.Pod) { c0(p).SecurityContext = nil },
		"no limits":                func(p *corev1.Pod) { c0(p).Resources.Limits = nil },
		"no cpu limit":             func(p *corev1.Pod) { delete(c0(p).Resources.Limits, corev1.ResourceCPU) },
		"no memory limit":          func(p *corev1.Pod) { delete(c0(p).Resources.Limits, corev1.ResourceMemory) },
		// what a patch could add to the container
		"command":      func(p *corev1.Pod) { c0(p).Command = []string{"/bin/sh"} },
		"args":         func(p *corev1.Pod) { c0(p).Args = []string{"--x"} },
		"envFrom":      func(p *corev1.Pod) { c0(p).EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{}}} },
		"lifecycle":    func(p *corev1.Pod) { c0(p).Lifecycle = &corev1.Lifecycle{} },
		"volumeDevice": func(p *corev1.Pod) { c0(p).VolumeDevices = []corev1.VolumeDevice{{Name: "root", DevicePath: "/dev/x"}} },
		"hostPort":     func(p *corev1.Pod) { c0(p).Ports[0].HostPort = 8081 },
		"exec liveness": func(p *corev1.Pod) {
			c0(p).LivenessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"id"}}}}
		},
		"exec readiness": func(p *corev1.Pod) {
			c0(p).ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"id"}}}}
		},
		"exec startup": func(p *corev1.Pod) {
			c0(p).StartupProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"id"}}}}
		},
		// the environment
		"unlisted env": addEnv(corev1.EnvVar{Name: "EVIL", Value: "1"}),
		// The listen address stays the default the Service and the
		// NetworkPolicy expect.
		"listen address": addEnv(corev1.EnvVar{Name: "HUDDLE_FILES_ADDR", Value: ":9999"}),
		"env near-miss":  addEnv(corev1.EnvVar{Name: "HUDDLE_FILES_ROOT2", Value: "/"}),
		"root elsewhere": func(p *corev1.Pod) { setEnv(p, "HUDDLE_FILES_ROOT", "/") },
		"root from a secret": func(p *corev1.Pod) {
			setEnvFrom(p, "HUDDLE_FILES_ROOT", &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}})
		},
		"log level from field": func(p *corev1.Pod) {
			setEnvFrom(p, "HUDDLE_FILES_LOG_LEVEL", &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}})
		},
		"token plain value":  func(p *corev1.Pod) { e := token(p); e.Value, e.ValueFrom = "x", nil },
		"token other secret": func(p *corev1.Pod) { token(p).ValueFrom.SecretKeyRef.Name = "harness-launch-1" },
		"token from configMap": func(p *corev1.Pod) {
			e := token(p)
			e.ValueFrom = &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "huddle-files-token"}, Key: "token"}}
		},
		"token value and secret": func(p *corev1.Pod) { token(p).Value = "x" },
		// scheduling
		"priority class": func(p *corev1.Pod) { p.Spec.PriorityClassName = "huddle-critical" },
		"node name":      func(p *corev1.Pod) { p.Spec.NodeName = "node-a" },
		"node selector":  func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"kubernetes.io/hostname": "x"} },
		"affinity":       func(p *corev1.Pod) { p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{}} },
		"runtime class":  func(p *corev1.Pod) { rc := "kata"; p.Spec.RuntimeClassName = &rc },
		"scheduler":      func(p *corev1.Pod) { p.Spec.SchedulerName = "my-scheduler" },
		"toleration custom taint": func(p *corev1.Pod) {
			p.Spec.Tolerations = append(p.Spec.Tolerations, corev1.Toleration{Key: "node-role.kubernetes.io/control-plane", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule})
		},
		"toleration everything": func(p *corev1.Pod) {
			p.Spec.Tolerations = append(p.Spec.Tolerations, corev1.Toleration{Operator: corev1.TolerationOpExists})
		},
		// One term each: an allowed key with the wrong effect, and a
		// refused key with the allowed effect.
		"toleration allowed key, wrong effect": func(p *corev1.Pod) {
			p.Spec.Tolerations = append(p.Spec.Tolerations, corev1.Toleration{Key: "node.kubernetes.io/not-ready", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule})
		},
		"toleration other key, allowed effect": func(p *corev1.Pod) {
			p.Spec.Tolerations = append(p.Spec.Tolerations, corev1.Toleration{Key: "node-role.kubernetes.io/control-plane", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute})
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := brokerPod(t, "deploy/dev")
			mut(p)
			guardRefuses(t, name, p)
		})
	}
}

func setEnvFrom(p *corev1.Pod, name string, src *corev1.EnvVarSource) {
	for i := range p.Spec.Containers[0].Env {
		if p.Spec.Containers[0].Env[i].Name == name {
			p.Spec.Containers[0].Env[i].Value = ""
			p.Spec.Containers[0].Env[i].ValueFrom = src
		}
	}
}

// The other three policies still refuse the API's ServiceAccount a pod that
// looks like the broker or mounts its claim: the API can not make one.
func TestAPICannotMakeABrokerPod(t *testing.T) {
	pods := policies(t)["huddle-go-api-harness-pods"]
	mustRefuse(t, "API creating the broker pod", pods.eval(t, "CREATE", celAPIUser, brokerPod(t, "deploy/dev"), nil))
	h := defaulted(celPod(t))
	h.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = celRootClaim
	mustRefuse(t, "API creating a harness pod on the root claim", pods.eval(t, "CREATE", celAPIUser, h, nil))
}

// floorLiteral is the egress package's hard floor written as the CEL list
// literal the netpol policy's variables.floorNamespaces holds (IMM-2462).
func floorLiteral() string {
	return "['" + strings.Join(egress.Floor(), "', '") + "']"
}

// floorPrefixesLiteral is egress.FloorPrefixes as variables.floorPrefixes
// holds it.
func floorPrefixesLiteral() string {
	return "['" + strings.Join(egress.FloorPrefixes(), "', '") + "']"
}

// coreLiteral and corePrefixesLiteral are egress.Core and egress.CorePrefixes
// as variables.coreNamespaces and variables.corePrefixes hold them (IMM-2914).
func coreLiteral() string { return "['" + strings.Join(egress.Core(), "', '") + "']" }

func corePrefixesLiteral() string { return "['" + strings.Join(egress.CorePrefixes(), "', '") + "']" }

// coreNamespacesSample is namespaces in the core by name and by prefix, and
// the "huddle-go-*" ones the owner named, for the refusals below.
var coreNamespacesSample = []string{
	"ingress-nginx", "cilium-secrets", "common-secrets",
	"huddle-go-dev", "huddle-go-prod", "huddle-go-agents", "huddle-go-prod-agents", "huddle-go-test", "huddle-go-new", "huddle-go",
	"proj-media", "proj-abc", "proj-",
}

// grantableFloorSample is namespaces in the floor but not the core, which the
// global Admin may grant: every exact floor name less the core, and the old
// huddle namespaces (the "huddle" prefix less huddle-go).
var grantableFloorSample = []string{
	"kube-system", "kube-public", "kube-node-lease", "registry", "woodpecker", "argocd",
	"longhorn-system", "crossplane-system", "pai", "huddle", "huddle-1812", "huddle-test",
}

// netpolVariable is the expression of the netpol policy's variable called
// name in e's agents-policy.yaml, or "".
func netpolVariable(t *testing.T, e deployEnv, name string) string {
	t.Helper()
	data, err := readManifest(e.dir + "/agents-policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var p celPolicy
		if err := dec.Decode(&p); err != nil {
			return ""
		}
		if p.Kind != "ValidatingAdmissionPolicy" || p.Metadata.Name != e.policy+"harness-netpols" {
			continue
		}
		for _, v := range p.Spec.Variables {
			if v.Name == name {
				return v.Expression
			}
		}
		return ""
	}
}

// TestNetpolFloorIsTheAPIs pins variables.floorNamespaces in both
// environments' netpol policy to egress.Floor, so the API and admission
// refuse the same namespaces.
func TestNetpolFloorIsTheAPIs(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		if got := netpolVariable(t, e, "floorNamespaces"); got != floorLiteral() {
			t.Errorf("%s floorNamespaces = %q, want egress.Floor as %q", e.dir, got, floorLiteral())
		}
		if got := netpolVariable(t, e, "floorPrefixes"); got != floorPrefixesLiteral() {
			t.Errorf("%s floorPrefixes = %q, want egress.FloorPrefixes as %q", e.dir, got, floorPrefixesLiteral())
		}
	})
}

// TestNetpolCoreIsTheAPIs pins variables.coreNamespaces and
// variables.corePrefixes in both environments to egress.Core and
// egress.CorePrefixes, so the API and admission refuse the same core, and
// checks the samples above against the API's own predicates.
func TestNetpolCoreIsTheAPIs(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		if got := netpolVariable(t, e, "coreNamespaces"); got != coreLiteral() {
			t.Errorf("%s coreNamespaces = %q, want egress.Core as %q", e.dir, got, coreLiteral())
		}
		if got := netpolVariable(t, e, "corePrefixes"); got != corePrefixesLiteral() {
			t.Errorf("%s corePrefixes = %q, want egress.CorePrefixes as %q", e.dir, got, corePrefixesLiteral())
		}
	})
	for _, n := range coreNamespacesSample {
		if !egress.InCore(n) || egress.Grantable(n) {
			t.Errorf("%s is in the sample of the core but is not in egress.InCore", n)
		}
	}
	for _, n := range grantableFloorSample {
		if !egress.Grantable(n) {
			t.Errorf("%s is in the sample of the grantable floor but egress.Grantable is false", n)
		}
	}
}

// serviceRule is the egress rule the API will build for an allowed Service
// port (ADR 0002 3.1): its pods by selector in its namespace named exactly,
// on the resolved target port, TCP.
func serviceRule(namespace string, sel map[string]string, target int32) networkingv1.NetworkPolicyEgressRule {
	tcp := corev1.ProtocolTCP
	p := intstr.FromInt32(target)
	return networkingv1.NetworkPolicyEgressRule{
		To: []networkingv1.NetworkPolicyPeer{{
			NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": namespace}},
			PodSelector:       &metav1.LabelSelector{MatchLabels: sel},
		}},
		Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &p}},
	}
}

// netpolWith is env e's driver network policy plus rules.
func netpolWith(t *testing.T, e deployEnv, rules ...networkingv1.NetworkPolicyEgressRule) *networkingv1.NetworkPolicy {
	t.Helper()
	n := celDriverFor(t, e).NetworkPolicy(celLaunch, celSpec())
	n.Spec.Egress = append(n.Spec.Egress, rules...)
	return n
}

func tv() networkingv1.NetworkPolicyEgressRule {
	return serviceRule("media", map[string]string{"app.kubernetes.io/name": "tv"}, 8989)
}

// wholeNamespaceRule is the egress rule the API builds for a namespace entry
// (IMM-2761): the namespace by name, every pod, every port.
func wholeNamespaceRule(namespace string) networkingv1.NetworkPolicyEgressRule {
	return networkingv1.NetworkPolicyEgressRule{To: []networkingv1.NetworkPolicyPeer{{
		NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": namespace}},
	}}}
}

// clusterRule is the egress rule the API builds for the whole-cluster entry
// (IMM-2761): every namespace except the list.
func clusterRule(except ...string) networkingv1.NetworkPolicyEgressRule {
	return networkingv1.NetworkPolicyEgressRule{To: []networkingv1.NetworkPolicyPeer{{
		NamespaceSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpNotIn, Values: except},
			{Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpExists},
		}},
	}}}
}

// knownPrefixedNamespaces are the live namespaces matching a floor prefix on
// 2026-11-24 (IMM-2761 review F2), the literal variables.floorKnownPrefixed
// holds: admission cannot match a prefix against a NotIn list, so a
// whole-cluster rule must name each of these, and a compromised API cannot
// submit just the exact floor names to reach them.
var knownPrefixedNamespaces = []string{
	"huddle", "huddle-1812", "huddle-test", "huddle-go-dev", "huddle-go-prod", "huddle-go-agents", "huddle-go-prod-agents", "huddle-go-test",
	"proj-example-a", "proj-example-b",
}

// knownPrefixedLiteral is knownPrefixedNamespaces as variables.floorKnownPrefixed holds it.
func knownPrefixedLiteral() string {
	return "['" + strings.Join(knownPrefixedNamespaces, "', '") + "']"
}

// clusterAdmitted is a whole-cluster except list admission takes: the exact
// floor, the known prefixed namespaces, and extra.
func clusterAdmitted(extra ...string) []string {
	return slices.Concat(egress.Floor(), knownPrefixedNamespaces, extra)
}

// TestNetpolKnownPrefixedIsPinned: variables.floorKnownPrefixed holds exactly
// knownPrefixedNamespaces in both environments, every entry is in the floor
// by prefix, and every namespace a deploy manifest creates that is in the
// floor by prefix is in the list, so adding a Huddle namespace without
// updating the literal fails here.
func TestNetpolKnownPrefixedIsPinned(t *testing.T) {
	want := knownPrefixedLiteral()
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		if got := netpolVariable(t, e, "floorKnownPrefixed"); got != want {
			t.Errorf("%s floorKnownPrefixed = %q, want %q", e.dir, got, want)
		}
	})
	for _, n := range knownPrefixedNamespaces {
		if !egress.InFloor(n) || slices.Contains(egress.Floor(), n) {
			t.Errorf("%s is not a prefix-matching floor namespace", n)
		}
	}
	for _, f := range []string{"deploy/dev/namespace.yaml", "deploy/dev/agents-namespace.yaml", "deploy/prod/namespace.yaml",
		"deploy/prod/agents-namespace.yaml", "deploy/test-services/namespace.yaml"} {
		for _, d := range decodeAll(t, f) {
			m, _ := d.(map[string]any)
			if m["kind"] != "Namespace" {
				continue
			}
			name, _ := m["metadata"].(map[string]any)["name"].(string)
			if egress.InFloor(name) && !slices.Contains(knownPrefixedNamespaces, name) && !slices.Contains(egress.Floor(), name) {
				t.Errorf("%s creates namespace %s, in the floor by prefix but not in floorKnownPrefixed", f, name)
			}
		}
	}
}

// TestNetpolAdmitsServiceRules: the in-cluster Service branch (IMM-2462)
// admits the shape the API builds, for any namespace outside the floor and
// any non-empty selector, in both environments.
func TestNetpolAdmitsServiceRules(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		for name, rules := range map[string][]networkingv1.NetworkPolicyEgressRule{
			"tv": {tv()},
			"the four media services": {tv(),
				serviceRule("media", map[string]string{"app.kubernetes.io/name": "movies"}, 7878),
				serviceRule("media", map[string]string{"app.kubernetes.io/name": "lidarr"}, 8686),
				serviceRule("media", map[string]string{"app.kubernetes.io/name": "seerr"}, 5055)},
			"two selector labels": {serviceRule("monitoring", map[string]string{"app": "grafana", "component": "ui"}, 3000)},
			// The grantable floor (IMM-2914): a Service peer in the floor but
			// not the core is admitted, whatever the selector, since a grant
			// builds exactly this shape.
			"grantable floor": slices.Collect(func(yield func(networkingv1.NetworkPolicyEgressRule) bool) {
				for _, ns := range grantableFloorSample {
					if !yield(serviceRule(ns, map[string]string{"app.kubernetes.io/name": "x"}, 8080)) {
						return
					}
				}
			}),
			"kube-system other pods": {serviceRule("kube-system", map[string]string{"k8s-app": "metrics-server"}, 443)},
			// Near misses of the floor: exact names match exactly, and a
			// prefix only as a prefix.
			"a floor-like name": {serviceRule("kube-systems", map[string]string{"a": "b"}, 1)},
			"near misses": {
				serviceRule("huddl", map[string]string{"a": "b"}, 1), serviceRule("my-huddle", map[string]string{"a": "b"}, 1),
				serviceRule("projx", map[string]string{"a": "b"}, 1), serviceRule("proj", map[string]string{"a": "b"}, 1),
				serviceRule("pai-media", map[string]string{"a": "b"}, 1), serviceRule("registry2", map[string]string{"a": "b"}, 1),
			},
		} {
			mustAllow(t, name, nps.eval(t, "CREATE", e.apiUser(), netpolWith(t, e, rules...), nil))
		}
	})
}

// TestNetpolRefusesServiceRuleMutants: each term of the branch refuses its
// mutant by a false validation, not an evaluation error, in both
// environments; each floor namespace is refused whatever the selector.
func TestNetpolRefusesServiceRuleMutants(t *testing.T) {
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	mut := func(f func(r *networkingv1.NetworkPolicyEgressRule)) networkingv1.NetworkPolicyEgressRule {
		r := tv()
		f(&r)
		return r
	}
	mutants := map[string]networkingv1.NetworkPolicyEgressRule{
		"two namespace labels": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchLabels["team"] = "media"
		}),
		"namespace by another label": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchLabels = map[string]string{"team": "media"}
		}),
		"every namespace": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector = &metav1.LabelSelector{}
		}),
		"no namespace selector": mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.To[0].NamespaceSelector = nil }),
		"namespace matchExpressions": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions = []metav1.LabelSelectorRequirement{{Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpNotIn, Values: []string{"kube-system"}}}
		}),
		"empty pod selector": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].PodSelector = &metav1.LabelSelector{MatchLabels: map[string]string{}}
		}),
		"pod selector with no labels": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].PodSelector = &metav1.LabelSelector{}
		}),
		"no pod selector": mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.To[0].PodSelector = nil }),
		"pod matchExpressions": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].PodSelector.MatchExpressions = []metav1.LabelSelectorRequirement{{Key: "x", Operator: metav1.LabelSelectorOpExists}}
		}),
		"two ports": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			p := intstr.FromInt32(22)
			r.Ports = append(r.Ports, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &p})
		}),
		"udp":  mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports[0].Protocol = &udp }),
		"sctp": mut(func(r *networkingv1.NetworkPolicyEgressRule) { s := corev1.ProtocolSCTP; r.Ports[0].Protocol = &s }),
		"named port": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			p := intstr.FromString("http")
			r.Ports[0].Port = &p
		}),
		"port as a numeric string": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			p := intstr.FromString("8989")
			r.Ports[0].Port = &p
		}),
		"endPort":        mut(func(r *networkingv1.NetworkPolicyEgressRule) { e := int32(9000); r.Ports[0].EndPort = &e }),
		"no port number": mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports[0].Port = nil }),
		"no ports":       mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports = nil }),
		"plus ipBlock": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].IPBlock = &networkingv1.IPBlock{CIDR: "0.0.0.0/0"}
		}),
		"two peers": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To = append(r.To, tv().To[0])
		}),
	}
	// The core is refused whatever the selector (IMM-2914, owner 2026-11-30):
	// every huddle-go* and proj-* namespace, cilium-secrets and common-secrets.
	for _, ns := range coreNamespacesSample {
		mutants["core "+ns] = serviceRule(ns, map[string]string{"app.kubernetes.io/name": "x"}, 8080)
	}
	// The hub's own namespace, with selectors that are not the hub's, falls
	// to the core too.
	mutants["huddle-go-dev postgres"] = serviceRule("huddle-go-dev", map[string]string{"app": "postgres"}, 5432)
	mutants["huddle-go-prod postgres"] = serviceRule("huddle-go-prod", map[string]string{"app": "postgres"}, 5432)
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		for name, r := range mutants {
			mustRefuse(t, name, nps.eval(t, "CREATE", e.apiUser(), netpolWith(t, e, r), nil))
		}
		// An explicit empty matchLabels. The converter drops an empty map
		// (omitempty), so it is written into the bound object by hand, as a
		// raw request could send it: present, so only the size term refuses.
		obj := toMap(t, netpolWith(t, e, tv()))
		egressRules := obj["spec"].(map[string]any)["egress"].([]any)
		peer := egressRules[len(egressRules)-1].(map[string]any)["to"].([]any)[0].(map[string]any)
		peer["podSelector"] = map[string]any{"matchLabels": map[string]any{}}
		mustRefuse(t, "explicit empty matchLabels", nps.eval(t, "CREATE", e.apiUser(), rawObject(obj), nil))
	})
}

// celPerCallLimit is the API server's runtime cost limit for one CEL
// expression (k8s.io/apiserver celconfig.PerCallLimit).
const celPerCallLimit = 1000000

// TestNetpolAdmitsTheDriversServiceEgress: the policy the kube driver
// really builds for a launch with the project's in-cluster Services
// (IMM-2464, runtime.Spec.ServiceEgress) is admitted in both environments,
// from one rule to the driver's limit, and each of its Service rules is the
// shape serviceRule pins above.
func TestNetpolAdmitsTheDriversServiceEgress(t *testing.T) {
	media := func(name string, port int32) runtime.ServiceEndpoint {
		return runtime.ServiceEndpoint{Namespace: "media", Selector: map[string]string{"app.kubernetes.io/name": name}, Port: port}
	}
	full := make([]runtime.ServiceEndpoint, kube.MaxServiceEgress)
	for i := range full {
		full[i] = runtime.ServiceEndpoint{Namespace: fmt.Sprintf("ns-%02d", i%7),
			Selector: map[string]string{"app": fmt.Sprintf("s%d", i), "tier": "web"}, Port: int32(1024 + i)}
	}
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		d := celDriverFor(t, e)
		base := len(d.NetworkPolicy(celLaunch, celSpec()).Spec.Egress)
		for name, eps := range map[string][]runtime.ServiceEndpoint{
			"the media services": {media("tv", 8989), media("movies", 7878), media("lidarr", 8686), media("seerr", 5055)},
			"the limit":          full,
		} {
			s := celSpec()
			s.ServiceEgress = eps
			np := d.NetworkPolicy(celLaunch, s)
			if got := len(np.Spec.Egress); got != base+len(eps) {
				t.Fatalf("%s: %d rules, want %d", name, got, base+len(eps))
			}
			for i, ep := range eps {
				if got, want := np.Spec.Egress[base+i], serviceRule(ep.Namespace, ep.Selector, ep.Port); !reflect.DeepEqual(got, want) {
					t.Errorf("%s: rule %d = %+v, want %+v", name, i, got, want)
				}
			}
			v := nps.eval(t, "CREATE", e.apiUser(), np, nil)
			mustAllow(t, name, v)
			// The API server stops a validation past 1,000,000 cost units
			// (celconfig.PerCallLimit); a full launch must stay well inside.
			if v.cost == 0 || v.cost > celPerCallLimit/10 {
				t.Errorf("%s: a validation cost %d, want 1 to %d", name, v.cost, celPerCallLimit/10)
			}
			t.Logf("%s: highest validation cost %d", name, v.cost)
			mustAllow(t, name+" delete", nps.eval(t, "DELETE", e.apiUser(), nil, np))
		}
		// And the driver's output for a core namespace, were the API to
		// send one past its own checks, is refused by admission, and for a
		// floor grant of a grantable one is admitted (IMM-2914).
		s := celSpec()
		for _, ns := range []string{"huddle-go-dev", "huddle-go-prod-agents", "proj-media", "cilium-secrets", "common-secrets"} {
			s.ServiceEgress = []runtime.ServiceEndpoint{{Namespace: ns, Selector: map[string]string{"k8s-app": "x"}, Port: 443}}
			mustRefuse(t, "driver output for the core "+ns, nps.eval(t, "CREATE", e.apiUser(), d.NetworkPolicy(celLaunch, s), nil))
		}
		for _, ns := range grantableFloorSample {
			s.ServiceEgress = []runtime.ServiceEndpoint{{Namespace: ns, Selector: map[string]string{"k8s-app": "x"}, Port: 443, Floor: true}}
			np := d.NetworkPolicy(celLaunch, s)
			if got, want := np.Spec.Egress[len(np.Spec.Egress)-1], serviceRule(ns, map[string]string{"k8s-app": "x"}, 443); !reflect.DeepEqual(got, want) {
				t.Errorf("floor grant rule in %s = %+v, want the ordinary %+v", ns, got, want)
			}
			mustAllow(t, "driver output for the floor grant "+ns, nps.eval(t, "CREATE", e.apiUser(), np, nil))
		}
	})
}

// rawObject is an already unstructured object, which eval binds as is.
type rawObject map[string]any

// podsVariable is the expression of the pod policy's variable called name
// in e's agents-policy.yaml, or "".
func podsVariable(t *testing.T, e deployEnv, name string) string {
	t.Helper()
	data, err := readManifest(e.dir + "/agents-policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var p celPolicy
		if err := dec.Decode(&p); err != nil {
			return ""
		}
		if p.Kind != "ValidatingAdmissionPolicy" || p.Metadata.Name != e.policy+"harness-pods" {
			continue
		}
		for _, v := range p.Spec.Variables {
			if v.Name == name {
				return v.Expression
			}
		}
		return ""
	}
}

// TestAgentsImagePrefixIsTheAPIs pins the pod policy's variables.prefix in
// both environments to api.yaml's HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX
// (IMM-2482), so the API, the driver and admission allow one prefix, and
// checks the prefix is one the API accepts.
func TestAgentsImagePrefixIsTheAPIs(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		prefix := apiEnv(t, e)["HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX"]
		if prefix != "registry.example.com:30500/huddle-go-harness-" {
			t.Errorf("%s HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX = %q, want the owner's registry.example.com:30500/huddle-go-harness-", e.dir, prefix)
		}
		if err := runtime.CheckImagePrefix(prefix); err != nil {
			t.Errorf("%s prefix: %v", e.dir, err)
		}
		if got, want := podsVariable(t, e, "prefix"), "'"+prefix+"'"; got != want {
			t.Errorf("%s pod policy variables.prefix = %q, want %q", e.dir, got, want)
		}
		if !strings.HasPrefix(apiEnv(t, e)["HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO"], prefix) {
			t.Errorf("%s: the stock repository is not under the prefix; a catalog image built FROM it would need another", e.dir)
		}
	})
}

// TestAgentsPolicyAdmitsCatalogImages (IMM-2482): in both environments the
// driver's own pod for a catalog image (the prefix, one name, a digest) is
// admitted, and every other image under or near the prefix is refused by a
// false rule, with the stock repository's tag form still admitted. Each
// image is also run through runtime.CheckCatalogImage, the API's and the
// driver's rule, which must agree with admission on every case.
func TestAgentsPolicyAdmitsCatalogImages(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		pods := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-pods"]
		if pods == nil {
			t.Fatalf("%s: pod policy missing", e.dir)
		}
		env := apiEnv(t, e)
		prefix := env["HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX"]
		user := e.apiUser()
		d := celDriverFor(t, e)
		pod := func(img string) *corev1.Pod {
			s := celSpec()
			s.Image = img
			return d.Pod(celLaunch, s, runtime.DialInfo{Addr: "hub:8080", Token: "t"})
		}
		digest := "@sha256:" + celDigestHex
		for _, img := range []string{prefix + "python" + digest, prefix + "go-1.23_x" + digest, prefix + "claude" + digest} {
			mustAllow(t, e.name+" catalog "+img, pods.eval(t, "CREATE", user, pod(img), nil))
			mustAllow(t, e.name+" catalog, server-defaulted "+img, pods.eval(t, "CREATE", user, defaulted(pod(img)), nil))
			if err := runtime.CheckCatalogImage(prefix, img); err != nil {
				t.Errorf("CheckCatalogImage refuses %s, which admission admits: %v", img, err)
			}
		}
		mustAllow(t, e.name+" stock tag", pods.eval(t, "CREATE", user, pod(env["HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO"]+":abc"), nil))
		for name, img := range map[string]string{
			"a tag under the prefix":     prefix + "python:latest",
			"a tag and a digest":         prefix + "python:1" + digest,
			"a path below the prefix":    prefix + "a/b" + digest,
			"no name":                    prefix + digest,
			"an upper case name":         prefix + "Python" + digest,
			"a short digest":             prefix + "python@sha256:" + celDigestHex[:63],
			"a long digest":              prefix + "python" + digest + "0",
			"an upper case digest":       prefix + "python@sha256:" + strings.ToUpper(celDigestHex),
			"another algorithm":          prefix + "python@sha512:" + celDigestHex,
			"a trailing newline":         prefix + "python" + digest + "\n",
			"the prefix's parent":        "registry.example.com:30500/huddle-go-harnes" + "python" + digest,
			"another registry":           "docker.io/huddle-go-harness-python" + digest,
			"the prefix under another":   "evil.example/" + prefix + "python" + digest,
			"a leading separator":        prefix + "-python" + digest,
			"the old stock repository":   "registry.example.com:30500/huddle-go-harness:1",
			"a stock repo sibling's tag": env["HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO"] + "-evil:1",
		} {
			mustRefuse(t, e.name+" "+name, pods.eval(t, "CREATE", user, pod(img), nil))
			if runtime.CheckCatalogImage(prefix, img) == nil {
				t.Errorf("CheckCatalogImage admits %s (%s), which admission refuses", name, img)
			}
		}
	})
}

// TestAgentImageTypesAreCatalogNames (IMM-2482): every agent image type in
// docker/ (docker/build.sh pushes it as huddle-go-harness-<type> and prints
// its @sha256: reference) gives a reference the catalog, the driver and
// admission accept, so a new folder whose name breaks the rule fails here
// rather than at the Admin's POST.
func TestAgentImageTypesAreCatalogNames(t *testing.T) {
	entries, err := os.ReadDir("docker")
	if err != nil {
		t.Fatal(err)
	}
	prefix := apiEnv(t, devEnv)["HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX"]
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat("docker/" + e.Name() + "/Dockerfile"); err != nil {
			continue
		}
		n++
		if err := runtime.CheckCatalogImage(prefix, prefix+e.Name()+"@sha256:"+celDigestHex); err != nil {
			t.Errorf("docker/%s: %v", e.Name(), err)
		}
	}
	if n == 0 {
		t.Fatal("no agent image types under docker/; the control is broken")
	}
}

// TestAgentsPolicyAdmitsProviderRangeEdges (IMM-2487): the neighbours of each
// range the provider branch now refuses stay admitted, so a refusal that is
// one octet too wide fails here.
func TestAgentsPolicyAdmitsProviderRangeEdges(t *testing.T) {
	nps := policies(t)["huddle-go-api-harness-netpols"]
	for _, cidr := range []string{
		"100.63.255.1/32", "100.128.0.1/32", // either side of 100.64.0.0/10
		"198.17.255.1/32", "198.20.0.1/32", // either side of 198.18.0.0/15
		"192.0.1.1/32", "191.255.255.1/32", // either side of 192.0.0.0/24
		"223.255.255.1/32", // below multicast
		"2001:db8::7/128", "2607:6bc0::/48", "3fff::1/128", "2000::1/128", "2A00:1450::/32", "2001:4860::/32", "2600:2002::/32", "2a00:2001::/32", "2003::/32", "2001:1::/32", "2001:100::/32", "2001:db8::/32", "2001:10::/32",
	} {
		spec := celSpec()
		spec.ProviderEgress = []runtime.Endpoint{{CIDR: cidr, Port: 443}}
		mustAllow(t, "provider "+cidr, nps.eval(t, "CREATE", celAPIUser, celDriver(t).NetworkPolicy(celLaunch, spec), nil))
	}
}

// existsFirst puts a cluster rule's Exists expression before its NotIn.
func existsFirst(r networkingv1.NetworkPolicyEgressRule) networkingv1.NetworkPolicyEgressRule {
	me := r.To[0].NamespaceSelector.MatchExpressions
	r.To[0].NamespaceSelector.MatchExpressions = []metav1.LabelSelectorRequirement{me[1], me[0]}
	return r
}

// TestNetpolAdmitsWholeNamespaceAndClusterRules (IMM-2761): both new shapes
// are admitted in both environments, and the cluster rule's list may hold
// more than the floor (the live prefix matches, hidden namespaces).
func TestNetpolAdmitsWholeNamespaceAndClusterRules(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		for name, rules := range map[string][]networkingv1.NetworkPolicyEgressRule{
			"a namespace":    {wholeNamespaceRule("media")},
			"two namespaces": {wholeNamespaceRule("media"), wholeNamespaceRule("monitoring")},
			"grantable floor": slices.Collect(func(yield func(networkingv1.NetworkPolicyEgressRule) bool) {
				for _, ns := range grantableFloorSample {
					if !yield(wholeNamespaceRule(ns)) {
						return
					}
				}
			}),
			"near misses":        {wholeNamespaceRule("huddl"), wholeNamespaceRule("my-huddle"), wholeNamespaceRule("proj"), wholeNamespaceRule("pai-media"), wholeNamespaceRule("kube-systems")},
			"the cluster":        {clusterRule(clusterAdmitted()...)},
			"the cluster, extra": {clusterRule(clusterAdmitted("proj-abc", "private")...)},
			"the cluster, order": {clusterRule(slices.Sorted(slices.Values(clusterAdmitted()))...)},
			"all shapes":         {tv(), wholeNamespaceRule("media"), clusterRule(clusterAdmitted()...)},
			"Exists first":       {existsFirst(clusterRule(clusterAdmitted()...))},
		} {
			mustAllow(t, name, nps.eval(t, "CREATE", e.apiUser(), netpolWith(t, e, rules...), nil))
		}
	})
}

// TestNetpolRefusesWholeNamespaceAndClusterMutants (IMM-2761): each term of
// both new branches refuses its mutant by a false validation, and anything
// that could reach the floor is refused.
func TestNetpolRefusesWholeNamespaceAndClusterMutants(t *testing.T) {
	tcp := corev1.ProtocolTCP
	port80 := intstr.FromInt32(80)
	withPorts := func(r networkingv1.NetworkPolicyEgressRule) networkingv1.NetworkPolicyEgressRule {
		r.Ports = []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &port80}}
		return r
	}
	podSel := &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}
	mutW := func(f func(r *networkingv1.NetworkPolicyEgressRule)) networkingv1.NetworkPolicyEgressRule {
		r := wholeNamespaceRule("media")
		f(&r)
		return r
	}
	mutC := func(f func(r *networkingv1.NetworkPolicyEgressRule)) networkingv1.NetworkPolicyEgressRule {
		r := clusterRule(clusterAdmitted()...)
		f(&r)
		return r
	}
	mutants := map[string]networkingv1.NetworkPolicyEgressRule{
		// The whole-namespace branch.
		"whole: with ports": withPorts(wholeNamespaceRule("media")),
		"whole: with an empty-selector pod selector": mutW(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].PodSelector = &metav1.LabelSelector{}
		}),
		"whole: every namespace": mutW(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector = &metav1.LabelSelector{}
		}),
		"whole: no namespace selector": mutW(func(r *networkingv1.NetworkPolicyEgressRule) { r.To[0].NamespaceSelector = nil }),
		"whole: two namespace labels": mutW(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchLabels["team"] = "media"
		}),
		"whole: another label": mutW(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchLabels = map[string]string{"team": "media"}
		}),
		"whole: plus matchExpressions": mutW(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions = []metav1.LabelSelectorRequirement{{Key: "x", Operator: metav1.LabelSelectorOpExists}}
		}),
		"whole: plus ipBlock": mutW(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].IPBlock = &networkingv1.IPBlock{CIDR: "0.0.0.0/0"}
		}),
		"whole: two peers": mutW(func(r *networkingv1.NetworkPolicyEgressRule) { r.To = append(r.To, r.To[0]) }),
		"whole: a port with no protocol": mutW(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.Ports = []networkingv1.NetworkPolicyPort{{Port: &port80}}
		}),
		// The whole-cluster branch.
		"cluster: with ports": withPorts(clusterRule(clusterAdmitted()...)),
		"cluster: no list":    clusterRule(),
		"cluster: In, not NotIn": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions[0].Operator = metav1.LabelSelectorOpIn
		}),
		"cluster: Exists": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions[0].Operator = metav1.LabelSelectorOpExists
			r.To[0].NamespaceSelector.MatchExpressions[0].Values = nil
		}),
		"cluster: DoesNotExist": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions[0].Operator = metav1.LabelSelectorOpDoesNotExist
			r.To[0].NamespaceSelector.MatchExpressions[0].Values = nil
		}),
		"cluster: another key": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions[0].Key = "team"
		}),
		// The Exists expression keeps the rule off identities with no namespace
		// (host, remote nodes, the kube-apiserver): Cilium adds its own only to
		// an empty selector. Exactly two expressions, nothing else.
		"cluster: no Exists (bare NotIn)": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions = r.To[0].NamespaceSelector.MatchExpressions[:1]
		}),
		"cluster: Exists only": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions = r.To[0].NamespaceSelector.MatchExpressions[1:]
		}),
		"cluster: Exists on another key": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions[1].Key = "team"
		}),
		"cluster: DoesNotExist in place of Exists": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions[1].Operator = metav1.LabelSelectorOpDoesNotExist
		}),
		"cluster: Exists with values": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions[1].Values = []string{"media"}
		}),
		"cluster: two NotIn, no Exists": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions[1] = r.To[0].NamespaceSelector.MatchExpressions[0]
		}),
		"cluster: In plus Exists": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions[0].Operator = metav1.LabelSelectorOpIn
		}),
		"cluster: three expressions": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions = append(r.To[0].NamespaceSelector.MatchExpressions,
				metav1.LabelSelectorRequirement{Key: "x", Operator: metav1.LabelSelectorOpExists})
		}),
		"cluster: three expressions, extra NotIn": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions = append(r.To[0].NamespaceSelector.MatchExpressions,
				metav1.LabelSelectorRequirement{Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpNotIn, Values: []string{"a"}})
		}),
		"cluster: two expressions": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchExpressions = append(r.To[0].NamespaceSelector.MatchExpressions,
				metav1.LabelSelectorRequirement{Key: "x", Operator: metav1.LabelSelectorOpExists})
		}),
		"cluster: plus matchLabels": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector.MatchLabels = map[string]string{"kubernetes.io/metadata.name": "media"}
		}),
		"cluster: plus pod selector": mutC(func(r *networkingv1.NetworkPolicyEgressRule) { r.To[0].PodSelector = podSel }),
		"cluster: plus ipBlock": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].IPBlock = &networkingv1.IPBlock{CIDR: "0.0.0.0/0"}
		}),
		"cluster: two peers": mutC(func(r *networkingv1.NetworkPolicyEgressRule) { r.To = append(r.To, r.To[0]) }),
		"cluster: no namespace selector": mutC(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector = nil
		}),
	}
	// The core is refused as a namespace-only peer, by name and by prefix.
	for _, ns := range coreNamespacesSample {
		mutants["whole: core "+ns] = wholeNamespaceRule(ns)
	}
	for _, ns := range egress.Floor() {
		// The list lacking exactly one floor name.
		mutants["cluster: without "+ns] = clusterRule(slices.DeleteFunc(clusterAdmitted(), func(n string) bool { return n == ns })...)
	}
	// The list lacking one known prefix-matching namespace (F2).
	for _, ns := range knownPrefixedNamespaces {
		mutants["cluster: without known "+ns] = clusterRule(slices.DeleteFunc(clusterAdmitted(), func(n string) bool { return n == ns })...)
	}
	mutants["cluster: exact floor names only"] = clusterRule(egress.Floor()...)
	// Prefix names alone do not cover the exact floor names, and a list of
	// almost the floor (a name's near miss in place of it) is not the floor.
	mutants["cluster: prefix names only"] = clusterRule("huddle-go-dev", "huddle-go-agents", "proj-abc")
	mutants["cluster: a near miss of kube-system"] = clusterRule(append(slices.DeleteFunc(clusterAdmitted(), func(n string) bool { return n == "kube-system" }), "kube-systems")...)
	mutants["cluster: In the list in a different case"] = clusterRule(slices.Collect(func(yield func(string) bool) {
		for _, n := range clusterAdmitted() {
			if !yield(strings.ToUpper(n)) {
				return
			}
		}
	})...)
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		for name, r := range mutants {
			mustRefuse(t, name, nps.eval(t, "CREATE", e.apiUser(), netpolWith(t, e, r), nil))
		}
		// An explicit empty ports list on each new rule, written into the
		// bound object by hand, as the whole-namespace one is above (the
		// converter drops an empty list).
		for name, r := range map[string]networkingv1.NetworkPolicyEgressRule{
			"cluster": clusterRule(clusterAdmitted()...), "whole": wholeNamespaceRule("media"),
		} {
			obj := toMap(t, netpolWith(t, e, r))
			egressRules := obj["spec"].(map[string]any)["egress"].([]any)
			egressRules[len(egressRules)-1].(map[string]any)["ports"] = []any{}
			mustRefuse(t, name+": explicit empty ports", nps.eval(t, "CREATE", e.apiUser(), rawObject(obj), nil))
		}
	})
}

// TestNetpolAdmitsTheDriversWholeNamespaceAndClusterEgress: the policy the
// kube driver really builds is admitted, one rule each against the limit,
// and the driver's output for a floor namespace is refused.
func TestNetpolAdmitsTheDriversWholeNamespaceAndClusterEgress(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		d := celDriverFor(t, e)
		full := make([]runtime.ServiceEndpoint, kube.MaxServiceEgress)
		for i := range full {
			full[i] = runtime.ServiceEndpoint{Namespace: fmt.Sprintf("ns-%02d", i), Whole: true}
		}
		full[0] = runtime.ServiceEndpoint{Cluster: true, Except: clusterAdmitted()}
		s := celSpec()
		s.ServiceEgress = full
		np := d.NetworkPolicy(celLaunch, s)
		base := len(np.Spec.Egress) - len(full)
		if got, want := np.Spec.Egress[base+1], wholeNamespaceRule("ns-01"); !reflect.DeepEqual(got, want) {
			t.Errorf("whole rule = %+v, want %+v", got, want)
		}
		v := nps.eval(t, "CREATE", e.apiUser(), np, nil)
		mustAllow(t, "the limit of new shapes", v)
		if v.cost == 0 || v.cost > celPerCallLimit/10 {
			t.Errorf("a validation cost %d, want 1 to %d", v.cost, celPerCallLimit/10)
		}
		// A cluster rule the driver would refuse is refused here as well, were
		// it to be sent past the driver's own check.
		s.ServiceEgress = []runtime.ServiceEndpoint{{Cluster: true, Except: []string{"huddle-go-dev"}}}
		mustRefuse(t, "driver output for a short cluster list", nps.eval(t, "CREATE", e.apiUser(), d.NetworkPolicy(celLaunch, s), nil))
		for _, ns := range []string{"huddle-go-dev", "huddle-go-prod-agents", "proj-media", "cilium-secrets"} {
			s.ServiceEgress = []runtime.ServiceEndpoint{{Namespace: ns, Whole: true}}
			mustRefuse(t, "driver output for the core "+ns, nps.eval(t, "CREATE", e.apiUser(), d.NetworkPolicy(celLaunch, s), nil))
		}
		for _, ns := range grantableFloorSample {
			s.ServiceEgress = []runtime.ServiceEndpoint{{Namespace: ns, Whole: true, Floor: true}}
			np := d.NetworkPolicy(celLaunch, s)
			if got, want := np.Spec.Egress[len(np.Spec.Egress)-1], wholeNamespaceRule(ns); !reflect.DeepEqual(got, want) {
				t.Errorf("floor grant rule in %s = %+v, want the ordinary %+v", ns, got, want)
			}
			mustAllow(t, "driver output for the floor grant "+ns, nps.eval(t, "CREATE", e.apiUser(), np, nil))
		}
		// A grant sits beside the whole-cluster rule, which keeps the whole
		// floor out: both are admitted together.
		s.ServiceEgress = []runtime.ServiceEndpoint{{Cluster: true, Except: clusterAdmitted()}, {Namespace: "kube-system", Whole: true, Floor: true}}
		mustAllow(t, "the cluster rule beside a grant", nps.eval(t, "CREATE", e.apiUser(), d.NetworkPolicy(celLaunch, s), nil))
	})
}

// TestAgentsPolicyNetworkPolicyUpdate pins IMM-2770: an UPDATE of a harness
// network policy is matched and judged on the NEW object exactly as a CREATE
// is, and oldObject can neither allow a bad object nor be a bad starting point.
// The per-branch widening refusals run as UPDATEs in
// TestAgentsPolicyRefusesNetworkPolicyMutants.
func TestAgentsPolicyNetworkPolicyUpdate(t *testing.T) {
	nps := policies(t)["huddle-go-api-harness-netpols"]

	// A valid update (a new provider block added by a live change) is admitted.
	tcp443, tcpProto := intstr.FromInt32(443), corev1.ProtocolTCP
	next := celNetpol(t)
	next.Spec.Egress = append(next.Spec.Egress, networkingv1.NetworkPolicyEgressRule{
		To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "203.0.113.7/32"}}},
		Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcpProto, Port: &tcp443}},
	})
	mustAllow(t, "valid update", nps.eval(t, "UPDATE", celAPIUser, next, celNetpol(t)))
	mustAllow(t, "no-op update", nps.eval(t, "UPDATE", celAPIUser, celNetpol(t), celNetpol(t)))

	// A widening object is refused whatever oldObject holds, including a
	// permissive old one: oldObject is not read to allow anything.
	wide := celNetpol(t)
	wide.Spec.Egress = append(wide.Spec.Egress, networkingv1.NetworkPolicyEgressRule{
		To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "10.0.0.0/8"}}},
	})
	mustRefuse(t, "widening update, valid old", nps.eval(t, "UPDATE", celAPIUser, wide, celNetpol(t)))
	mustRefuse(t, "widening update, same wide old", nps.eval(t, "UPDATE", celAPIUser, wide, wide))

	// The new object must stay a harness policy.
	unlabeled := celNetpol(t)
	delete(unlabeled.Labels, kube.ComponentLabel)
	mustRefuse(t, "update drops the harness label", nps.eval(t, "UPDATE", celAPIUser, unlabeled, celNetpol(t)))

	// The old object must be a harness policy: a valid-looking new object
	// cannot take over a policy that was never one (an admin's, say).
	other := celNetpol(t)
	other.Labels = map[string]string{"app.kubernetes.io/part-of": "huddle-go"}
	mustRefuse(t, "update of a non-harness policy", nps.eval(t, "UPDATE", celAPIUser, celNetpol(t), other))
	mustRefuse(t, "update with no old labels", nps.eval(t, "UPDATE", celAPIUser, celNetpol(t), &networkingv1.NetworkPolicy{}))

	// DELETE still reads only oldObject, and CREATE ignores a stray oldObject.
	mustAllow(t, "delete", nps.eval(t, "DELETE", celAPIUser, nil, celNetpol(t)))
	mustRefuse(t, "create wide with a good oldObject", nps.eval(t, "CREATE", celAPIUser, wide, celNetpol(t)))

	// Another requester is still not matched on UPDATE.
	if v := nps.eval(t, "UPDATE", "system:serviceaccount:huddle-go-dev:other", wide, celNetpol(t)); v.matched {
		t.Error("netpol policy matched another ServiceAccount on UPDATE")
	}
}

// injectedPod is a stock driver pod turned into an injected launch the way
// harness/runtime/kube injectHarness does (IMM-3087, PR 94): an init container
// harness-cli from a digest-pinned catalog image, the harness emptyDir (1Gi)
// mounted writable at /mnt/harness there and readOnly at /harness in the agent
// container, whose command is the packaged node. It is hand-written because
// the driver on this branch does not have HarnessCLIImage yet; when #94 is
// merged, build it with spec.HarnessCLIImage instead. The init container
// takes the agent's security context, as #94 does.
func injectedPod(t *testing.T) *corev1.Pod {
	t.Helper()
	prefix := apiEnv(t, devEnv)["HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX"]
	spec := celSpec()
	spec.Image = prefix + "debian@sha256:" + celDigestHex
	p := celDriver(t).Pod(celLaunch, spec, runtime.DialInfo{Addr: "hub:8080", Token: "t"})
	size := resource.MustParse("1Gi")
	c := &p.Spec.Containers[0]
	p.Spec.InitContainers = []corev1.Container{{
		Name:            "harness-cli",
		Image:           prefix + "cli@sha256:" + celDigestHex,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"cp", "-a", "/harness/.", "/mnt/harness/"},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
		},
		SecurityContext: c.SecurityContext.DeepCopy(),
		VolumeMounts:    []corev1.VolumeMount{{Name: "harness", MountPath: "/mnt/harness"}},
	}}
	p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "harness", VolumeSource: corev1.VolumeSource{
		EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &size}}})
	c.Command = []string{"/harness/bin/node", "/harness/lib/main.mjs"}
	c.Env = append(c.Env, corev1.EnvVar{Name: "HUDDLE_CLAUDE_CLI", Value: "/harness/claude"}, corev1.EnvVar{Name: "NODE_ENV", Value: "production"})
	c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: "harness", MountPath: "/harness", ReadOnly: true})
	return p
}

// TestAgentsPolicyInjectedHarness (IMM-3088): the pod #94 builds is admitted;
// the init container is held to the agent container's image and security
// rules, only harness-cli is allowed, and the harness mount is read-only.
func TestAgentsPolicyInjectedHarness(t *testing.T) {
	pods := policies(t)["huddle-go-api-harness-pods"]
	mustAllow(t, "stock pod", pods.eval(t, "CREATE", celAPIUser, celPod(t), nil))
	mustAllow(t, "injected pod", pods.eval(t, "CREATE", celAPIUser, injectedPod(t), nil))
	mustAllow(t, "injected pod, server-defaulted", pods.eval(t, "CREATE", celAPIUser, defaulted(injectedPod(t)), nil))
	prefix := apiEnv(t, devEnv)["HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX"]
	init := func(p *corev1.Pod) *corev1.Container { return &p.Spec.InitContainers[0] }
	agent := func(p *corev1.Pod) *corev1.Container { return &p.Spec.Containers[0] }
	tr := true
	root := int64(0)
	for name, mut := range map[string]func(*corev1.Pod){
		"init tag":              func(p *corev1.Pod) { init(p).Image = prefix + "cli:1" },
		"init tag and digest":   func(p *corev1.Pod) { init(p).Image = prefix + "cli:1@sha256:" + celDigestHex },
		"init short digest":     func(p *corev1.Pod) { init(p).Image = prefix + "cli@sha256:abc" },
		"init foreign prefix":   func(p *corev1.Pod) { init(p).Image = "docker.io/library/busybox@sha256:" + celDigestHex },
		"init prefix trick":     func(p *corev1.Pod) { init(p).Image = strings.TrimSuffix(prefix, "-") + "x/cli@sha256:" + celDigestHex },
		"init other name":       func(p *corev1.Pod) { init(p).Name = "setup" },
		"init named harness":    func(p *corev1.Pod) { init(p).Name = "harness" },
		"second init container": func(p *corev1.Pod) { p.Spec.InitContainers = append(p.Spec.InitContainers, *init(p).DeepCopy()) },
		"second init other name": func(p *corev1.Pod) {
			c := init(p).DeepCopy()
			c.Name = "extra"
			p.Spec.InitContainers = append(p.Spec.InitContainers, *c)
		},
		"init root":          func(p *corev1.Pod) { init(p).SecurityContext.RunAsUser = &root },
		"init not nonroot":   func(p *corev1.Pod) { f := false; init(p).SecurityContext.RunAsNonRoot = &f },
		"init privileged":    func(p *corev1.Pod) { init(p).SecurityContext.Privileged = &tr },
		"init escalation":    func(p *corev1.Pod) { init(p).SecurityContext.AllowPrivilegeEscalation = &tr },
		"init writable root": func(p *corev1.Pod) { f := false; init(p).SecurityContext.ReadOnlyRootFilesystem = &f },
		"init capability add": func(p *corev1.Pod) {
			init(p).SecurityContext.Capabilities.Add = []corev1.Capability{"NET_ADMIN"}
		},
		"init capabilities kept":   func(p *corev1.Pod) { init(p).SecurityContext.Capabilities.Drop = nil },
		"init no security context": func(p *corev1.Pod) { init(p).SecurityContext = nil },
		"init no limits":           func(p *corev1.Pod) { init(p).Resources.Limits = nil },
		"init mounts the project files": func(p *corev1.Pod) {
			init(p).VolumeMounts = append(init(p).VolumeMounts, corev1.VolumeMount{Name: p.Spec.Volumes[0].Name, MountPath: "/mnt/files"})
		},
		"init envFrom a secret": func(p *corev1.Pod) {
			init(p).EnvFrom = []corev1.EnvFromSource{secretEnvFrom("other")}
		},
		"agent writable harness mount": func(p *corev1.Pod) {
			m := agent(p).VolumeMounts
			m[len(m)-1].ReadOnly = false
		},
		"agent harness mount readOnly unset second path": func(p *corev1.Pod) {
			agent(p).VolumeMounts = append(agent(p).VolumeMounts, corev1.VolumeMount{Name: "harness", MountPath: "/also"})
		},
		"harness volume is a claim": func(p *corev1.Pod) {
			v := &p.Spec.Volumes[len(p.Spec.Volumes)-1]
			v.EmptyDir = nil
			v.PersistentVolumeClaim = &corev1.PersistentVolumeClaimVolumeSource{ClaimName: volumes.FilesClaim(celProject)}
		},
		"agent command other binary": func(p *corev1.Pod) { agent(p).Command = []string{"/bin/sh", "-c", "id"} },
		"agent command from tmp":     func(p *corev1.Pod) { agent(p).Command = []string{"/tmp/node"} },
		"agent command no init": func(p *corev1.Pod) {
			p.Spec.InitContainers = nil
		},
		"agent command without harness mount": func(p *corev1.Pod) {
			agent(p).VolumeMounts = agent(p).VolumeMounts[:len(agent(p).VolumeMounts)-1]
		},
	} {
		p := injectedPod(t)
		mut(p)
		mustRefuse(t, name, pods.eval(t, "CREATE", celAPIUser, p, nil))
	}
	// A stock pod may not set a command either, except the injected form.
	p := celPod(t)
	p.Spec.Containers[0].Command = []string{"/bin/sh"}
	mustRefuse(t, "stock pod with a command", pods.eval(t, "CREATE", celAPIUser, p, nil))
}
