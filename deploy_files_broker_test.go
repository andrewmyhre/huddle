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
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

// These tests pin the files broker's manifests (IMM-2423, IMM-2424) in both
// environments: the Deployment CI patches (files-broker.yaml), the objects an
// admin applies once (files-broker-infra.yaml, files-broker-rbac.yaml) and the
// deploy step's behaviour around them. The admission policy that admits the
// pod is evaluated against the real Deployment in deploy_agents_cel_test.go.

// projectClaim is the name shape of a project's claims (volumes/).
var projectClaim = regexp.MustCompile(`^project-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}-(files|sessions)$`)

// brokerDocs decodes every document of a manifest into its typed object.
func brokerDocs(t *testing.T, path string) []any {
	t.Helper()
	data, err := readManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []any
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	for {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			if errors.Is(err, io.EOF) {
				return out
			}
			t.Fatalf("%s: %v", path, err)
		}
		if len(m) == 0 {
			continue
		}
		var obj any
		switch kind, _ := m["kind"].(string); kind {
		case "Deployment":
			obj = &appsv1.Deployment{}
		case "PersistentVolume":
			obj = &corev1.PersistentVolume{}
		case "PersistentVolumeClaim":
			obj = &corev1.PersistentVolumeClaim{}
		case "Service":
			obj = &corev1.Service{}
		case "NetworkPolicy":
			obj = &networkingv1.NetworkPolicy{}
		case "Role":
			obj = &rbacv1.Role{}
		case "RoleBinding":
			obj = &rbacv1.RoleBinding{}
		case "ServiceAccount":
			obj = &corev1.ServiceAccount{}
		case "Secret":
			obj = &corev1.Secret{}
		default:
			t.Fatalf("%s: unexpected kind %q", path, kind)
		}
		if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructuredWithValidation(m, obj, true); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		out = append(out, obj)
	}
}

func brokerDeployment(t *testing.T, dir string) *appsv1.Deployment {
	t.Helper()
	docs := brokerDocs(t, dir+"/files-broker.yaml")
	if len(docs) != 1 {
		t.Fatalf("%s/files-broker.yaml holds %d objects, want 1 Deployment", dir, len(docs))
	}
	d, ok := docs[0].(*appsv1.Deployment)
	if !ok {
		t.Fatalf("%s/files-broker.yaml holds a %T, want a Deployment", dir, docs[0])
	}
	return d
}

func brokerContainer(t *testing.T, dir string) corev1.Container {
	t.Helper()
	cs := brokerDeployment(t, dir).Spec.Template.Spec.Containers
	if len(cs) != 1 {
		t.Fatalf("broker has %d containers, want 1", len(cs))
	}
	return cs[0]
}

// brokerPod is the pod the Deployment controller makes from the template,
// with the server's defaults, as the admission policy sees it.
func brokerPod(t *testing.T, dir string) *corev1.Pod {
	t.Helper()
	d := brokerDeployment(t, dir)
	p := &corev1.Pod{}
	p.Namespace = d.Namespace
	p.Labels = map[string]string{}
	for k, v := range d.Spec.Template.Labels {
		p.Labels[k] = v
	}
	p.Spec = *d.Spec.Template.Spec.DeepCopy()
	for i := range p.Spec.Containers {
		p.Spec.Containers[i].Image = strings.ReplaceAll(p.Spec.Containers[i].Image, "sha256:set-by-pipeline", testDigest)
	}
	return defaulted(p)
}

func TestFilesBrokerDeployment(t *testing.T) { forEachEnv(t, checkFilesBrokerDeployment) }

func checkFilesBrokerDeployment(t *testing.T, e deployEnv) {
	d := brokerDeployment(t, e.dir)
	if d.Name != "huddle-files" || d.Namespace != e.agentsNS {
		t.Errorf("Deployment is %s/%s, want %s/huddle-files", d.Namespace, d.Name, e.agentsNS)
	}
	if d.Spec.Replicas == nil || *d.Spec.Replicas != 1 {
		t.Errorf("replicas = %v, want 1", d.Spec.Replicas)
	}
	if d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Errorf("strategy = %q, want Recreate (the quota holds exactly one broker pod)", d.Spec.Strategy.Type)
	}
	ps := d.Spec.Template.Spec
	c := brokerContainer(t, e.dir)
	if c.Image != "registry.example.com:30500/huddle-go-files@sha256:set-by-pipeline" {
		t.Errorf("image = %q, want huddle-go-files by digest with the pipeline placeholder", c.Image)
	}
	if n := strings.Count(mustReadManifest(t, e.dir+"/files-broker.yaml"), "image: registry.example.com:30500/huddle-go-files@sha256:set-by-pipeline"); n != 1 {
		t.Errorf("files-broker.yaml holds the placeholder %d times, want 1", n)
	}
	// Non-root 10001 (the image's user), read-only root, no capability, no
	// token, seccomp: the same hardening the admission policy demands.
	psc := ps.SecurityContext
	if psc == nil || psc.RunAsNonRoot == nil || !*psc.RunAsNonRoot || psc.RunAsUser == nil || *psc.RunAsUser != 10001 ||
		psc.RunAsGroup == nil || *psc.RunAsGroup != 10001 || psc.SeccompProfile == nil || psc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("pod securityContext = %+v, want non-root 10001:10001 with seccomp RuntimeDefault", psc)
	}
	if ps.AutomountServiceAccountToken == nil || *ps.AutomountServiceAccountToken {
		t.Error("automountServiceAccountToken is not false")
	}
	sc := c.SecurityContext
	if sc == nil || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation || sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem ||
		sc.Capabilities == nil || !reflect.DeepEqual(sc.Capabilities.Drop, []corev1.Capability{"ALL"}) {
		t.Errorf("container securityContext = %+v", sc)
	}
	res := c.Resources
	for k, want := range map[string]string{"requests.cpu": "50m", "requests.memory": "64Mi", "limits.cpu": "500m", "limits.memory": "256Mi"} {
		list, name := res.Requests, corev1.ResourceName(strings.TrimPrefix(k, "requests."))
		if strings.HasPrefix(k, "limits.") {
			list, name = res.Limits, corev1.ResourceName(strings.TrimPrefix(k, "limits."))
		}
		if q := list[name]; q.String() != want {
			t.Errorf("%s = %s, want %s", k, q.String(), want)
		}
	}
	// Probes on /healthz at the named port, which is the broker's 8081.
	for what, p := range map[string]*corev1.Probe{"readiness": c.ReadinessProbe, "liveness": c.LivenessProbe} {
		if p == nil || p.HTTPGet == nil || p.HTTPGet.Path != "/healthz" || p.HTTPGet.Port.String() != "http" {
			t.Errorf("%s probe = %+v, want httpGet /healthz on port http", what, p)
		}
	}
	if len(c.Ports) != 1 || c.Ports[0].Name != "http" || c.Ports[0].ContainerPort != 8081 {
		t.Errorf("ports = %+v, want http 8081", c.Ports)
	}
	env := map[string]corev1.EnvVar{}
	for _, v := range c.Env {
		env[v.Name] = v
	}
	if env["HUDDLE_FILES_ROOT"].Value != "/data" {
		t.Errorf("env = %+v, want ROOT=/data", c.Env)
	}
	if _, ok := env["HUDDLE_FILES_ADDR"]; ok {
		t.Errorf("HUDDLE_FILES_ADDR is set: the listen port stays the default 8081 the Service and NetworkPolicy use (and the guard refuses it)")
	}
	tok := env["HUDDLE_FILES_TOKEN"]
	if tok.Value != "" || tok.ValueFrom == nil || tok.ValueFrom.SecretKeyRef == nil ||
		tok.ValueFrom.SecretKeyRef.Name != "huddle-files-token" || tok.ValueFrom.SecretKeyRef.Key != "token" ||
		(tok.ValueFrom.SecretKeyRef.Optional != nil && *tok.ValueFrom.SecretKeyRef.Optional) {
		t.Errorf("HUDDLE_FILES_TOKEN = %+v, want required Secret huddle-files-token key token", tok)
	}
	// Exactly one mount: the root claim at the broker's ROOT.
	if len(ps.Volumes) != 1 || ps.Volumes[0].PersistentVolumeClaim == nil || ps.Volumes[0].PersistentVolumeClaim.ClaimName != "huddle-files-root" ||
		len(c.VolumeMounts) != 1 || c.VolumeMounts[0].Name != ps.Volumes[0].Name || c.VolumeMounts[0].MountPath != "/data" || c.VolumeMounts[0].ReadOnly {
		t.Errorf("volumes %+v mounts %+v, want huddle-files-root writable at /data", ps.Volumes, c.VolumeMounts)
	}
	// The selector matches the pod, and the NetworkPolicy and Service select it.
	if got := d.Spec.Selector.MatchLabels; !reflect.DeepEqual(got, map[string]string{"app.kubernetes.io/name": "huddle-files"}) {
		t.Errorf("selector = %v", got)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFilesBrokerInfra(t *testing.T) { forEachEnv(t, checkFilesBrokerInfra) }

func checkFilesBrokerInfra(t *testing.T, e deployEnv) {
	docs := brokerDocs(t, e.dir+"/files-broker-infra.yaml")
	var kinds []string
	for _, d := range docs {
		kinds = append(kinds, reflect.TypeOf(d).Elem().Name())
	}
	if want := []string{"PersistentVolume", "PersistentVolumeClaim", "Service", "NetworkPolicy"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	pv, pvc := docs[0].(*corev1.PersistentVolume), docs[1].(*corev1.PersistentVolumeClaim)
	svc, np := docs[2].(*corev1.Service), docs[3].(*networkingv1.NetworkPolicy)

	// The folder the nfs StorageClass gives this namespace's claims
	// (homelab csi-driver-nfs: share /data/k8s-nfs, subDir <ns>/<claim>).
	if pv.Spec.NFS == nil || pv.Spec.NFS.Server != "192.168.77.10" || pv.Spec.NFS.Path != "/data/k8s-nfs/"+e.agentsNS || pv.Spec.NFS.ReadOnly {
		t.Errorf("PV nfs = %+v, want 192.168.77.10:/data/k8s-nfs/%s, writable", pv.Spec.NFS, e.agentsNS)
	}
	if !reflect.DeepEqual(pv.Spec.AccessModes, []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}) ||
		pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimRetain || pv.Spec.StorageClassName != "" {
		t.Errorf("PV = %+v, want RWX, Retain, class \"\"", pv.Spec)
	}
	if !slices.Contains(pv.Spec.MountOptions, "nfsvers=4.2") {
		t.Errorf("PV mountOptions = %v, want nfsvers=4.2", pv.Spec.MountOptions)
	}
	// Pinned both ways, so nothing else binds either.
	if pv.Spec.ClaimRef == nil || pv.Spec.ClaimRef.Namespace != e.agentsNS || pv.Spec.ClaimRef.Name != "huddle-files-root" {
		t.Errorf("PV claimRef = %+v, want %s/huddle-files-root", pv.Spec.ClaimRef, e.agentsNS)
	}
	if pvc.Namespace != e.agentsNS || pvc.Name != "huddle-files-root" || pvc.Spec.VolumeName != pv.Name ||
		pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "" ||
		!reflect.DeepEqual(pvc.Spec.AccessModes, []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}) {
		t.Errorf("PVC = %s/%s %+v", pvc.Namespace, pvc.Name, pvc.Spec)
	}
	// The root claim is not a project claim, so the API's claim policy (and
	// the Role's resource limits by name) keep the API away from it.
	if projectClaim.MatchString(pvc.Name) {
		t.Errorf("claim %q looks like a project claim", pvc.Name)
	}

	if svc.Namespace != e.agentsNS || svc.Name != "huddle-files" || svc.Spec.Type != "" && svc.Spec.Type != corev1.ServiceTypeClusterIP ||
		!reflect.DeepEqual(svc.Spec.Selector, map[string]string{"app.kubernetes.io/name": "huddle-files"}) ||
		len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != 80 || svc.Spec.Ports[0].TargetPort.String() != "http" {
		t.Errorf("Service = %s/%s %+v", svc.Namespace, svc.Name, svc.Spec)
	}

	// Ingress from the API's pods only, on the broker port; no egress.
	if np.Namespace != e.agentsNS || !reflect.DeepEqual(np.Spec.PodSelector.MatchLabels, map[string]string{"app.kubernetes.io/name": "huddle-files"}) {
		t.Errorf("NetworkPolicy selects %s %v", np.Namespace, np.Spec.PodSelector)
	}
	if !reflect.DeepEqual(np.Spec.PolicyTypes, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}) {
		t.Errorf("policyTypes = %v, want Ingress and Egress", np.Spec.PolicyTypes)
	}
	if len(np.Spec.Egress) != 0 {
		t.Errorf("egress = %+v, want none", np.Spec.Egress)
	}
	if len(np.Spec.Ingress) != 1 || len(np.Spec.Ingress[0].From) != 1 || len(np.Spec.Ingress[0].Ports) != 1 {
		t.Fatalf("ingress = %+v, want one rule with one peer and one port", np.Spec.Ingress)
	}
	peer, port := np.Spec.Ingress[0].From[0], np.Spec.Ingress[0].Ports[0]
	if peer.IPBlock != nil || peer.NamespaceSelector == nil || peer.PodSelector == nil ||
		!reflect.DeepEqual(peer.NamespaceSelector.MatchLabels, map[string]string{"kubernetes.io/metadata.name": e.ns}) ||
		!reflect.DeepEqual(peer.PodSelector.MatchLabels, map[string]string{"app.kubernetes.io/name": "huddle-go-api"}) ||
		len(peer.NamespaceSelector.MatchExpressions)+len(peer.PodSelector.MatchExpressions) != 0 {
		t.Errorf("ingress peer = %+v, want the API's pods in %s", peer, e.ns)
	}
	if port.Protocol == nil || *port.Protocol != corev1.ProtocolTCP || port.Port == nil || port.Port.IntValue() != 8081 {
		t.Errorf("ingress port = %+v, want TCP 8081", port)
	}
	// The broker's port is the Deployment's, and the selector is its pod's.
	if got := brokerContainer(t, e.dir).Ports[0].ContainerPort; int(got) != port.Port.IntValue() {
		t.Errorf("NetworkPolicy port %d != container port %d", port.Port.IntValue(), got)
	}
}

// TestFilesBrokerDeployerRole pins the broker deployer's whole reach: its own
// ServiceAccount in the agents namespace (out of any step's reach), the
// service-account token Secret for it, and a Role of get and patch on the one
// Deployment, bound to that account and nothing else. No create, list, watch,
// pods or Secrets.
func TestFilesBrokerDeployerRole(t *testing.T) { forEachEnv(t, checkFilesBrokerDeployerRole) }

func checkFilesBrokerDeployerRole(t *testing.T, e deployEnv) {
	docs := brokerDocs(t, e.dir+"/files-broker-rbac.yaml")
	if len(docs) != 4 {
		t.Fatalf("%d objects, want a ServiceAccount, its token Secret, a Role and a RoleBinding", len(docs))
	}
	sa, ok0 := docs[0].(*corev1.ServiceAccount)
	tok, ok1 := docs[1].(*corev1.Secret)
	role, ok2 := docs[2].(*rbacv1.Role)
	bind, ok3 := docs[3].(*rbacv1.RoleBinding)
	if !ok0 || !ok1 || !ok2 || !ok3 {
		t.Fatalf("objects are %T, %T, %T and %T", docs[0], docs[1], docs[2], docs[3])
	}
	if sa.Name != "huddle-files-deployer" || sa.Namespace != e.agentsNS {
		t.Errorf("ServiceAccount is %s/%s, want %s/huddle-files-deployer: in the agents namespace, where no step can name it", sa.Namespace, sa.Name, e.agentsNS)
	}
	if tok.Namespace != e.agentsNS || tok.Type != corev1.SecretTypeServiceAccountToken || tok.Annotations["kubernetes.io/service-account.name"] != sa.Name || len(tok.Data)+len(tok.StringData) != 0 {
		t.Errorf("token Secret = %s/%s type %s %v, want an empty service-account-token Secret for %s", tok.Namespace, tok.Name, tok.Type, tok.Annotations, sa.Name)
	}
	if role.Namespace != e.agentsNS || bind.Namespace != e.agentsNS {
		t.Errorf("Role %q and RoleBinding %q are not in %s", role.Namespace, bind.Namespace, e.agentsNS)
	}
	want := []rbacv1.PolicyRule{{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, ResourceNames: []string{"huddle-files"}, Verbs: []string{"get", "patch"}}}
	if !reflect.DeepEqual(role.Rules, want) {
		t.Errorf("rules = %+v, want exactly %+v", role.Rules, want)
	}
	if bind.RoleRef.Kind != "Role" || bind.RoleRef.Name != role.Name {
		t.Errorf("roleRef = %+v, want Role %s", bind.RoleRef, role.Name)
	}
	if want := []rbacv1.Subject{{Kind: "ServiceAccount", Name: sa.Name, Namespace: e.agentsNS}}; !reflect.DeepEqual(bind.Subjects, want) {
		t.Errorf("subjects = %+v, want %+v (not the deployer any pipeline can name)", bind.Subjects, want)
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
		path := filepath.Join(e.dir, file)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		docs := decodeAll(t, path)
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

const testDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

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
	manifest := mustRead(t, e.dir+"/files-broker.yaml")
	write(filepath.Join(work, e.dir, "files-broker.yaml"), manifest, 0o644)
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

// TestBuildFilesRecordsTheDigest pins what makes dev's digest trustworthy: it
// is measured by the main-push build step that pushed the image, taken from
// buildkit's own metadata and validated, and left in the workspace for
// deploy-dev (which depends on that step).
func TestBuildFilesRecordsTheDigest(t *testing.T) {
	step := pipelineStepNamed(t, "build-files")
	cmds := strings.Join(step.Commands, "\n")
	for _, w := range []string{
		"--metadata-file /tmp/files-image.json",
		`"containerimage.digest"`,
		`grep -Eq '^sha256:[0-9a-f]{64}$'`,
		`> .files-image-digest`,
	} {
		if !strings.Contains(cmds, w) {
			t.Errorf("build-files commands are missing %q", w)
		}
	}
	if !slices.Contains(pipelineStepNamed(t, "deploy-dev").DependsOn, "build-files") {
		t.Error("deploy-dev does not depend on build-files")
	}
	// The sed that reads the digest out of buildkit's metadata, run on a
	// sample of its format.
	sample := `{"containerimage.digest": "` + testDigest + `", "image.name": "x"}`
	out, err := exec.Command("sh", "-c", `printf '%s' "$1" | sed -n 's/.*"containerimage.digest": *"\(sha256:[0-9a-f]*\)".*/\1/p'`, "sh", sample).Output()
	if err != nil || strings.TrimSpace(string(out)) != testDigest {
		t.Errorf("digest extraction = %q, %v", out, err)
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

// TestOldDeployerHasNoRightInTheAgentsNamespace: the deployer any pipeline can
// name (rbac.yaml) must hold no binding in the agents namespace, in any
// manifest of the environment. This is the grant that was removed.
func TestOldDeployerHasNoRightInTheAgentsNamespace(t *testing.T) {
	forEachEnv(t, checkNoOldDeployerGrant)
}

func checkNoOldDeployerGrant(t *testing.T, e deployEnv) {
	files, err := filepath.Glob(e.dir + "/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "-sealed.yaml") {
			continue
		}
		data := mustRead(t, f)
		// Every RoleBinding or ClusterRoleBinding, decoded generically.
		for _, d := range decodeAll(t, f) {
			m, _ := d.(map[string]any)
			kind, _ := m["kind"].(string)
			if kind != "RoleBinding" && kind != "ClusterRoleBinding" {
				continue
			}
			checked++
			md, _ := m["metadata"].(map[string]any)
			ns, _ := md["namespace"].(string)
			subs, _ := m["subjects"].([]any)
			for _, s := range subs {
				sm, _ := s.(map[string]any)
				if sm["name"] == e.deployer && (kind == "ClusterRoleBinding" || ns == e.agentsNS) {
					t.Errorf("%s: %s %v binds %s, which any pipeline can name, in %s", f, kind, md["name"], e.deployer, e.agentsNS)
				}
			}
		}
		_ = data
	}
	if checked == 0 {
		t.Fatal("found no RoleBinding at all; the scan is vacuous")
	}
}
