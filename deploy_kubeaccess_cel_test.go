package huddle

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/runtime/kube"
	"github.com/andrewmyhre/huddle/settings"
)

// Kubernetes API access (IMM-2763), evaluated against the manifests with
// cel-go as deploy_agents_cel_test.go does: the objects the driver builds
// must be admitted, and each mutant refused by a validation returning false.

func celKubeSpec() runtime.Spec { return celSpec() }

// kubeTokenVolume is the projected volume the driver writes (kubeAccessPod): a
// one-hour default-audience token, the cluster CA and the namespace.
func kubeTokenVolume() corev1.Volume {
	exp := int64(3600)
	mode := int32(0o644)
	return corev1.Volume{Name: "kube-api-access", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: &mode,
		Sources: []corev1.VolumeProjection{
			{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{ExpirationSeconds: &exp, Path: "token"}},
			{ConfigMap: &corev1.ConfigMapProjection{
				LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"},
				Items:                []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}},
			}},
			{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{
				{Path: "namespace", FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.namespace"}},
			}}},
		},
	}}}
}

// kubePodAsAdmitted is the project-account pod as a validating policy sees it: the
// built-in defaulting, but with the project's ServiceAccount kept.
func kubePodAsAdmitted(t *testing.T, e deployEnv) *corev1.Pod {
	t.Helper()
	p := defaulted(celDriverFor(t, e).Pod(celLaunch, celKubeSpec(), runtime.DialInfo{Addr: "hub:8080", Token: "t"}))
	p.Spec.ServiceAccountName = kube.ServiceAccountName(celProject)
	p.Spec.DeprecatedServiceAccount = p.Spec.ServiceAccountName
	return p
}

func kubeSA(t *testing.T) *corev1.ServiceAccount {
	t.Helper()
	cs := fake.NewClientset()
	d, err := kube.New(kube.Options{Client: cs, Namespace: celAgentsNS, ImageRepo: settings.DefaultKubeImageRepo,
		Hub: kube.HubPeer{Namespace: "huddle-go-dev", PodLabels: map[string]string{"a": "b"}, Port: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.EnsureServiceAccount(t.Context(), celProject); err != nil {
		t.Fatal(err)
	}
	sa, err := cs.CoreV1().ServiceAccounts(celAgentsNS).Get(t.Context(), kube.ServiceAccountName(celProject), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return sa
}

func TestAgentsPolicyAdmitsTheKubeAccessObjects(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		ps := loadPolicies(t, e.dir+"/agents-policy.yaml")
		pods, nps, sas := ps[e.policy+"harness-pods"], ps[e.policy+"harness-netpols"], ps[e.policy+"agents-serviceaccounts"]
		d := celDriverFor(t, e)
		mustAllow(t, "the driver's pod", pods.eval(t, "CREATE", e.apiUser(), kubePodAsAdmitted(t, e), nil))
		mustAllow(t, "the driver's network policy", nps.eval(t, "CREATE", e.apiUser(), d.NetworkPolicy(celLaunch, celKubeSpec()), nil))
		sa := kubeSA(t)
		mustAllow(t, "create the account", sas.eval(t, "CREATE", e.apiUser(), sa, nil))
		mustAllow(t, "delete the account", sas.eval(t, "DELETE", e.apiUser(), nil, sa))
		// Not the API: not this policy's business.
		if v := sas.eval(t, "CREATE", "system:serviceaccount:default:other", sa, nil); v.matched {
			t.Error("the ServiceAccount policy matched someone other than the API")
		}
	})
}

func TestAgentsPolicyRefusesKubeAccessPodMutants(t *testing.T) {
	pods := policies(t)["huddle-go-api-harness-pods"]
	tr := true
	other := kube.ServiceAccountName(celOther)
	setSA := func(name string) func(*corev1.Pod) {
		return func(p *corev1.Pod) { p.Spec.ServiceAccountName, p.Spec.DeprecatedServiceAccount = name, name }
	}
	tokenVol := func(p *corev1.Pod) *corev1.ProjectedVolumeSource {
		return p.Spec.Volumes[len(p.Spec.Volumes)-1].Projected
	}
	for name, mut := range map[string]func(*corev1.Pod){
		"another project's account":                          setSA(other),
		"the default account":                                setSA("default"),
		"an admin account":                                   setSA("huddle-go-api"),
		"account without the prefix":                         setSA(celProject),
		"account with a suffix":                              setSA(kube.ServiceAccountName(celProject) + "x"),
		"no account name":                                    func(p *corev1.Pod) { p.Spec.ServiceAccountName = "" },
		"deprecated field differs":                           func(p *corev1.Pod) { p.Spec.DeprecatedServiceAccount = other },
		"automount true with account":                        func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = &tr },
		"automount unset":                                    func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = nil },
		"project label other (account is the old project's)": func(p *corev1.Pod) { p.Labels[kube.ProjectLabel] = celOther },
		"token for a year": func(p *corev1.Pod) {
			y := int64(31536000)
			tokenVol(p).Sources[0].ServiceAccountToken.ExpirationSeconds = &y
		},
		"token with no expiry":  func(p *corev1.Pod) { tokenVol(p).Sources[0].ServiceAccountToken.ExpirationSeconds = nil },
		"token at another path": func(p *corev1.Pod) { tokenVol(p).Sources[0].ServiceAccountToken.Path = "t" },
		"a second token source": func(p *corev1.Pod) {
			tokenVol(p).Sources = append(tokenVol(p).Sources, tokenVol(p).Sources[0])
		},
		"no namespace source": func(p *corev1.Pod) { tokenVol(p).Sources = tokenVol(p).Sources[:2] },
		"downward API of another field": func(p *corev1.Pod) {
			tokenVol(p).Sources[2].DownwardAPI.Items[0].FieldRef.FieldPath = "metadata.name"
		},
		"token with an audience": func(p *corev1.Pod) {
			tokenVol(p).Sources[0].ServiceAccountToken.Audience = "https://vault.example"
		},
		"projected secret": func(p *corev1.Pod) {
			tokenVol(p).Sources = append(tokenVol(p).Sources, corev1.VolumeProjection{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "huddle-files-token"}}})
		},
		"projected other configMap": func(p *corev1.Pod) {
			tokenVol(p).Sources[1].ConfigMap.Name = "cluster-secrets"
		},
		"projected cluster trust bundle": func(p *corev1.Pod) {
			tokenVol(p).Sources = append(tokenVol(p).Sources, corev1.VolumeProjection{ClusterTrustBundle: &corev1.ClusterTrustBundleProjection{Path: "b"}})
		},
		"token volume under another name":      func(p *corev1.Pod) { p.Spec.Volumes[len(p.Spec.Volumes)-1].Name = "tok" },
		"the admission plugin's injected name": func(p *corev1.Pod) { p.Spec.Volumes[len(p.Spec.Volumes)-1].Name = "kube-api-access-x7k2p" },
		"a secret volume": func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "s", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "x"}}})
		},
	} {
		p := kubePodAsAdmitted(t, devEnv)
		mut(p)
		mustRefuse(t, name, pods.eval(t, "CREATE", celAPIUser, p, nil))
	}
	_ = tr
	// The token volume is required of every pod, whoever it runs as.
	novol := kubePodAsAdmitted(t, devEnv)
	novol.Spec.Volumes = novol.Spec.Volumes[:len(novol.Spec.Volumes)-1]
	mustRefuse(t, "no token volume", pods.eval(t, "CREATE", celAPIUser, novol, nil))
	// The two shapes of the rollout (IMM-2763): the old pod, the default account
	// and no token volume, is admitted for one release; so is the new one. Mixed
	// or forged shapes are not.
	old := defaulted(celDriver(t).Pod(celLaunch, celSpec(), runtime.DialInfo{Addr: "hub:8080", Token: "t"}))
	old.Spec.ServiceAccountName, old.Spec.DeprecatedServiceAccount = "default", "default"
	old.Spec.Volumes = old.Spec.Volumes[:len(old.Spec.Volumes)-1]
	old.Spec.Containers[0].VolumeMounts = old.Spec.Containers[0].VolumeMounts[:len(old.Spec.Containers[0].VolumeMounts)-1]
	mustAllow(t, "the old shape: default account, no token volume", pods.eval(t, "CREATE", celAPIUser, old, nil))
	unset := old.DeepCopy()
	unset.Spec.ServiceAccountName, unset.Spec.DeprecatedServiceAccount = "", ""
	mustAllow(t, "the old shape with the account unset", pods.eval(t, "CREATE", celAPIUser, unset, nil))
	for name, mut := range map[string]func(*corev1.Pod){
		"the old shape with the token volume": func(p *corev1.Pod) { p.Spec.Volumes = append(p.Spec.Volumes, kubeTokenVolume()) },
		"the old shape with automount true":   func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = &tr },
		"the old shape with another account":  setSA(other),
		"the old shape with another account, deprecated field default": func(p *corev1.Pod) {
			p.Spec.ServiceAccountName = other
		},
		"the old shape with an admin account, deprecated field default": func(p *corev1.Pod) {
			p.Spec.ServiceAccountName = "huddle-go-api"
		},
		"the old shape with an admin account":                      setSA("huddle-go-api"),
		"the old shape, deprecated field forged":                   func(p *corev1.Pod) { p.Spec.DeprecatedServiceAccount = other },
		"the old shape, account default, deprecated the project's": func(p *corev1.Pod) { p.Spec.DeprecatedServiceAccount = kube.ServiceAccountName(celProject) },
		"the old shape with an injected volume": func(p *corev1.Pod) {
			v := kubeTokenVolume()
			v.Name = "kube-api-access-x7k2p"
			p.Spec.Volumes = append(p.Spec.Volumes, v)
		},
	} {
		p := old.DeepCopy()
		mut(p)
		mustRefuse(t, name, pods.eval(t, "CREATE", celAPIUser, p, nil))
	}
	// The new shape: the project account's own volume, and nothing else under it.
	fresh := kubePodAsAdmitted(t, devEnv)
	mustAllow(t, "the new shape", pods.eval(t, "CREATE", celAPIUser, fresh, nil))
	mixed := fresh.DeepCopy()
	mixed.Spec.ServiceAccountName, mixed.Spec.DeprecatedServiceAccount = "default", "default"
	mustRefuse(t, "the token volume under the default account", pods.eval(t, "CREATE", celAPIUser, mixed, nil))
	mixed2 := fresh.DeepCopy()
	mixed2.Spec.ServiceAccountName, mixed2.Spec.DeprecatedServiceAccount = "", ""
	mustRefuse(t, "the token volume with the account unset", pods.eval(t, "CREATE", celAPIUser, mixed2, nil))
	// A pod with another project's account is refused although that project
	// does exist: the pairing is the pod's own label.
	plain3 := kubePodAsAdmitted(t, devEnv)
	plain3.Spec.ServiceAccountName, plain3.Spec.DeprecatedServiceAccount = other, other
	plain3.Labels[kube.ProjectLabel] = celOther
	plain3.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "project-" + celOther + "-files"
	plain3.Spec.Volumes[1].PersistentVolumeClaim.ClaimName = "project-" + celOther + "-sessions"
	mustAllow(t, "the other project's own pod (the pairing, not the project, is what is pinned)", pods.eval(t, "CREATE", celAPIUser, plain3, nil))
}

func TestNetpolRefusesAPIServerRuleMutants(t *testing.T) {
	nps := policies(t)["huddle-go-api-harness-netpols"]
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(p corev1.Protocol, n int32) networkingv1.NetworkPolicyPort {
		v := intstr.FromInt32(n)
		return networkingv1.NetworkPolicyPort{Protocol: &p, Port: &v}
	}
	// The apiserver rule is the last one the driver adds for a launch
	// with no internet egress.
	last := func(n *networkingv1.NetworkPolicy) *networkingv1.NetworkPolicyEgressRule {
		return &n.Spec.Egress[len(n.Spec.Egress)-1]
	}
	for name, mut := range map[string]func(*networkingv1.NetworkPolicy){
		"another LAN host":      func(n *networkingv1.NetworkPolicy) { last(n).To[0].IPBlock.CIDR = "192.168.77.67/32" },
		"a /31 around the host": func(n *networkingv1.NetworkPolicy) { last(n).To[0].IPBlock.CIDR = "192.168.77.10/31" },
		"the whole LAN":         func(n *networkingv1.NetworkPolicy) { last(n).To[0].IPBlock.CIDR = "192.168.0.0/16" },
		"the Service address":   func(n *networkingv1.NetworkPolicy) { last(n).To[0].IPBlock.CIDR = "10.96.0.1/32" },
		"port 443":              func(n *networkingv1.NetworkPolicy) { last(n).Ports[0] = port(tcp, 443) },
		"port 22":               func(n *networkingv1.NetworkPolicy) { last(n).Ports[0] = port(tcp, 22) },
		"the kubelet port":      func(n *networkingv1.NetworkPolicy) { last(n).Ports[0] = port(tcp, 10250) },
		"UDP":                   func(n *networkingv1.NetworkPolicy) { last(n).Ports[0] = port(udp, 6443) },
		"two ports":             func(n *networkingv1.NetworkPolicy) { last(n).Ports = append(last(n).Ports, port(tcp, 22)) },
		"no ports":              func(n *networkingv1.NetworkPolicy) { last(n).Ports = nil },
		"an except list":        func(n *networkingv1.NetworkPolicy) { last(n).To[0].IPBlock.Except = []string{"192.168.77.10/32"} },
		"a pod selector alongside": func(n *networkingv1.NetworkPolicy) {
			last(n).To[0].PodSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}
		},
		"a namespace selector too": func(n *networkingv1.NetworkPolicy) {
			last(n).To[0].NamespaceSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}}
		},
		"two peers": func(n *networkingv1.NetworkPolicy) { last(n).To = append(last(n).To, last(n).To[0]) },
	} {
		np := celDriverFor(t, devEnv).NetworkPolicy(celLaunch, celKubeSpec())
		mut(np)
		mustRefuse(t, name, nps.eval(t, "CREATE", celAPIUser, np, nil))
	}
	// The same rule with the right address and port, as a baseline, is
	// admitted (so the mutants above fail on their one change).
	np := celDriverFor(t, devEnv).NetworkPolicy(celLaunch, celKubeSpec())
	mustAllow(t, "baseline", nps.eval(t, "CREATE", celAPIUser, np, nil))
}

func TestServiceAccountPolicyRefusesMutants(t *testing.T) {
	sas := policies(t)["huddle-go-api-agents-serviceaccounts"]
	if sas == nil {
		t.Skip("no ServiceAccount policy in HUDDLE_AGENTS_POLICY_FILE")
	}
	for name, mut := range map[string]func(*corev1.ServiceAccount){
		"the default account":   func(s *corev1.ServiceAccount) { s.Name = "default" },
		"a name without a uuid": func(s *corev1.ServiceAccount) { s.Name = "proj-media" },
		"an upper-case uuid":    func(s *corev1.ServiceAccount) { s.Name = "proj-" + "0B6C2A1E-6C8F-4A52-9A43-3F1D2E7C9B10" },
		"no prefix":             func(s *corev1.ServiceAccount) { s.Name = celProject },
		// The name rule on its own: the label agrees with the name, so only
		// the name regex can refuse these.
		"name and label both just media": func(s *corev1.ServiceAccount) {
			s.Name, s.Labels[kube.ProjectLabel] = "proj-media", "media"
		},
		"uuid with a suffix, label agreeing": func(s *corev1.ServiceAccount) {
			s.Name, s.Labels[kube.ProjectLabel] = "proj-"+celProject+"-x", celProject+"-x"
		},
		"text before the uuid, label agreeing": func(s *corev1.ServiceAccount) {
			s.Name, s.Labels[kube.ProjectLabel] = "proj-x"+celProject, "x"+celProject
		},
		"upper-case uuid, label agreeing": func(s *corev1.ServiceAccount) {
			s.Name, s.Labels[kube.ProjectLabel] = "proj-0B6C2A1E-6C8F-4A52-9A43-3F1D2E7C9B10", "0B6C2A1E-6C8F-4A52-9A43-3F1D2E7C9B10"
		},
		"a suffix":                func(s *corev1.ServiceAccount) { s.Name += "-x" },
		"label names another":     func(s *corev1.ServiceAccount) { s.Labels[kube.ProjectLabel] = celOther },
		"no project label":        func(s *corev1.ServiceAccount) { delete(s.Labels, kube.ProjectLabel) },
		"no labels":               func(s *corev1.ServiceAccount) { s.Labels = nil },
		"not part of huddle-go":   func(s *corev1.ServiceAccount) { s.Labels[kube.PartOfLabel] = "other" },
		"names a secret":          func(s *corev1.ServiceAccount) { s.Secrets = []corev1.ObjectReference{{Name: "x"}} },
		"names an image pull one": func(s *corev1.ServiceAccount) { s.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "x"}} },
	} {
		sa := kubeSA(t)
		mut(sa)
		mustRefuse(t, name, sas.eval(t, "CREATE", celAPIUser, sa, nil))
	}
	// A delete is limited by name alone: another account in the namespace
	// (the default one, the files broker's) cannot be deleted.
	for _, n := range []string{"default", "huddle-files", "proj-media", "xproj-" + celProject, "proj-" + celProject + "x", "proj-" + celProject + "-x"} {
		sa := kubeSA(t)
		sa.Name = n
		mustRefuse(t, "delete "+n, sas.eval(t, "DELETE", celAPIUser, nil, sa))
	}
}

func TestAPICannotMakeAServiceAccountTokenSecret(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		sec := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"agents-secrets"]
		if sec == nil {
			t.Fatal("no agents-secrets policy")
		}
		opaque := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "harness-0123456789abcdef0123"}, Type: corev1.SecretTypeOpaque}
		mustAllow(t, "the launch's Opaque Secret", sec.eval(t, "CREATE", e.apiUser(), opaque, nil))
		untyped := opaque.DeepCopy()
		untyped.Type = ""
		mustAllow(t, "a Secret with no type", sec.eval(t, "CREATE", e.apiUser(), untyped, nil))
		tok := opaque.DeepCopy()
		tok.Type = corev1.SecretTypeServiceAccountToken
		tok.Annotations = map[string]string{"kubernetes.io/service-account.name": kube.ServiceAccountName(celProject)}
		mustRefuse(t, "a service-account-token Secret", sec.eval(t, "CREATE", e.apiUser(), tok, nil))
		if v := sec.eval(t, "CREATE", "system:serviceaccount:default:other", tok, nil); v.matched {
			t.Error("the Secret policy matched someone other than the API")
		}
	})
}

// TestNetpolAdmitsTheAPIServerRuleBesideCustomCIDRRules (IMM-2763 with IMM-2762):
// a launch carries the apiserver rule, a custom CIDR rule that contains the
// apiserver's node (so its except list names it), a Service rule and the
// internet rule, and every one is admitted; and a custom rule cannot open the
// apiserver's address itself, which the floor names.
func TestNetpolAdmitsTheAPIServerRuleBesideCustomCIDRRules(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		f := cidrFloorFor(t, e)
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		d := celDriverFor(t, e)
		s := celSpec()
		s.InternetEgress = true
		s.ServiceEgress = []runtime.ServiceEndpoint{
			customRule(t, f, "192.168.77.0/24", "tcp", 8123),
			{Namespace: "media", Selector: map[string]string{"app.kubernetes.io/name": "tv"}, Port: 8989},
		}
		np := d.NetworkPolicy(celLaunch, s)
		apiserverRules := 0
		for _, r := range np.Spec.Egress {
			if len(r.To) == 1 && r.To[0].IPBlock != nil && r.To[0].IPBlock.CIDR == "192.168.77.10/32" {
				apiserverRules++
			}
		}
		if apiserverRules != 1 {
			t.Fatalf("%d apiserver rules in the launch, want 1", apiserverRules)
		}
		mustAllow(t, "apiserver, custom, service and internet rules together", nps.eval(t, "CREATE", e.apiUser(), np, nil))
		if _, err := f.BuildCIDR("192.168.77.10/32", "tcp", []int32{6443}); err == nil {
			t.Error("the floor lets a custom rule open the apiserver's address")
		}
	})
}
