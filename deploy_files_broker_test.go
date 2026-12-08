package huddle

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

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
	data, err := chartManifest(path)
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
	if n := strings.Count(mustChartManifest(t, e.dir+"/files-broker.yaml"), "image: registry.example.com:30500/huddle-go-files@sha256:set-by-pipeline"); n != 1 {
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
// Role of get and patch on the one Deployment, bound to that account and
// nothing else. No create, list, watch, pods or Secrets. (The account's
// service-account token Secret is in neither chart: it is pipeline-only, and
// its check lives in deploy_raw_test.go until IMM-3126.)
func TestFilesBrokerDeployerRole(t *testing.T) { forEachEnv(t, checkFilesBrokerDeployerRole) }

func checkFilesBrokerDeployerRole(t *testing.T, e deployEnv) {
	docs := brokerDocs(t, e.dir+"/files-broker-rbac.yaml")
	if len(docs) != 3 {
		t.Fatalf("%d objects, want a ServiceAccount, a Role and a RoleBinding", len(docs))
	}
	sa, ok0 := docs[0].(*corev1.ServiceAccount)
	role, ok1 := docs[1].(*rbacv1.Role)
	bind, ok2 := docs[2].(*rbacv1.RoleBinding)
	if !ok0 || !ok1 || !ok2 {
		t.Fatalf("objects are %T, %T and %T", docs[0], docs[1], docs[2])
	}
	if sa.Name != "huddle-files-deployer" || sa.Namespace != e.agentsNS {
		t.Errorf("ServiceAccount is %s/%s, want %s/huddle-files-deployer: in the agents namespace, where no step can name it", sa.Namespace, sa.Name, e.agentsNS)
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

const testDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// TestBuildFilesRecordsTheDigest pins what makes the chart's files digest trustworthy: it
// is measured by the main-push build step that pushed the image, taken from
// buildkit's own metadata and validated, and left in the workspace for
// publish-charts (which depends on that step).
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
	if !slices.Contains(pipelineStepNamed(t, "publish-charts").DependsOn, "build-files") {
		t.Error("publish-charts does not depend on build-files")
	}
	// The sed that reads the digest out of buildkit's metadata, run on a
	// sample of its format.
	sample := `{"containerimage.digest": "` + testDigest + `", "image.name": "x"}`
	out, err := exec.Command("sh", "-c", `printf '%s' "$1" | sed -n 's/.*"containerimage.digest": *"\(sha256:[0-9a-f]*\)".*/\1/p'`, "sh", sample).Output()
	if err != nil || strings.TrimSpace(string(out)) != testDigest {
		t.Errorf("digest extraction = %q, %v", out, err)
	}
}

// TestOldDeployerHasNoRightInTheAgentsNamespace: the deployer any pipeline can
// name (rbac.yaml) must hold no binding in the agents namespace, in any
// object either chart renders for the environment. This is the grant that was removed.
func TestOldDeployerHasNoRightInTheAgentsNamespace(t *testing.T) {
	forEachEnv(t, checkNoOldDeployerGrant)
}

func checkNoOldDeployerGrant(t *testing.T, e deployEnv) {
	objs, err := envObjects(e.name)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, m := range objs {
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
				t.Errorf("%s: %s %v binds %s, which any pipeline can name, in %s", e.name, kind, md["name"], e.deployer, e.agentsNS)
			}
		}
	}
	if checked == 0 {
		t.Fatal("found no RoleBinding at all; the scan is vacuous")
	}
}
