package main

import (
	"context"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/app"
	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/runtime/kube"
	"github.com/andrewmyhre/huddle/harness/runtime/local"
	"github.com/andrewmyhre/huddle/settings"
)

func kubeCfg() settings.Config {
	cfg := settings.Default()
	cfg.RuntimeDriver = settings.RuntimeKubernetes
	cfg.KubeImageRepo = "192.168.77.10:30500/huddle-go-harness-claude"
	cfg.KubeHubPodLabels = "app.kubernetes.io/name=huddle-go-api"
	cfg.KubeHubPort = 9090
	cfg.KubeProviderEgress = "160.79.104.0/23:443"
	return cfg
}

func TestRuntimeDriverDefaultsToLocal(t *testing.T) {
	d, err := newRuntimeDriver(settings.Default(), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.(*local.Driver); !ok {
		t.Errorf("default driver is %T, want *local.Driver", d)
	}
}

// TestBuildRefusesKubernetesRuntimeOutsideACluster: switched to kubernetes
// with no in-cluster credentials, startup fails naming the setting rather
// than on the first launch.
func TestBuildRefusesKubernetesRuntimeOutsideACluster(t *testing.T) {
	w := buildWith(t, map[string]string{
		"HUDDLE_RUNTIME_DRIVER":                     "kubernetes",
		"HUDDLE_HUB_ADVERTISE_ADDR":                 "huddle-go-api.huddle-go-dev.svc.cluster.local:9090",
		"HUDDLE_RUNTIME_KUBERNETES_HUB_POD_LABELS":  "app.kubernetes.io/name=huddle-go-api",
		"HUDDLE_RUNTIME_KUBERNETES_HUB_PORT":        "9090",
		"HUDDLE_RUNTIME_KUBERNETES_PROVIDER_EGRESS": "160.79.104.0/23:443",
	}, app.Deps{})
	if w.buildErr == nil || !strings.Contains(w.buildErr.Error(), "HUDDLE_RUNTIME_DRIVER") {
		t.Fatalf("build = %v, want a refusal naming HUDDLE_RUNTIME_DRIVER", w.buildErr)
	}
	if w.d.runtime != nil {
		t.Error("build left a runtime driver beside its error")
	}
}

func TestRuntimeDriverRefusesUnknown(t *testing.T) {
	cfg := settings.Default()
	cfg.RuntimeDriver = "docker"
	if _, err := newRuntimeDriver(cfg, zap.NewNop()); err == nil {
		t.Error("accepted an unknown driver")
	}
}

// TestKubeDriverUsesTheAgentsNamespace: the pod and the claims it
// re-provisions land in HUDDLE_AGENTS_NAMESPACE, and the hub peer defaults
// to the API's own namespace.
func TestKubeDriverUsesTheAgentsNamespace(t *testing.T) {
	cs := fake.NewClientset()
	old := inCluster
	inCluster = func() (kubernetes.Interface, string, error) { return cs, "huddle-go-dev", nil }
	t.Cleanup(func() { inCluster = old })
	cfg := kubeCfg()
	cfg.AgentsNamespace = "huddle-go-agents"
	d, err := newRuntimeDriver(cfg, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	kd, ok := d.(*kube.Driver)
	if !ok {
		t.Fatalf("driver is %T, want *kube.Driver", d)
	}
	const project = "0b6c2a1e-6c8f-4a52-9a43-3f1d2e7c9b10"
	spec := runtime.Spec{ProjectID: project, Image: cfg.KubeImageRepo + ":t"}
	h, err := kd.Start(context.Background(), "l1", spec, runtime.DialInfo{Addr: "a:1", Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Stop(context.Background()) }()
	ctx := context.Background()
	if _, err := cs.CoreV1().Pods("huddle-go-agents").Get(ctx, kube.ObjectName("l1"), metav1.GetOptions{}); err != nil {
		t.Errorf("pod not in the agents namespace: %v", err)
	}
	pvcs, err := cs.CoreV1().PersistentVolumeClaims("huddle-go-agents").List(ctx, metav1.ListOptions{})
	if err != nil || len(pvcs.Items) != 2 {
		t.Errorf("claims in the agents namespace = %v, %v; want 2", pvcs, err)
	}
	np := kd.NetworkPolicy("l1", spec)
	hub := np.Spec.Egress[1].To[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"]
	if hub != "huddle-go-dev" {
		t.Errorf("hub namespace = %q, want the API's own", hub)
	}
}

func TestKubeDriverRefusesIncompleteSettings(t *testing.T) {
	cs := fake.NewClientset()
	const priv = "HUDDLE_RUNTIME_KUBERNETES_PRIVATE_PROVIDER_EGRESS"
	for name, c := range map[string]struct {
		setting string
		mut     func(*settings.Config)
	}{
		"image repo":      {"HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO", func(c *settings.Config) { c.KubeImageRepo = "" }},
		"pod labels":      {"HUDDLE_RUNTIME_KUBERNETES_HUB_POD_LABELS", func(c *settings.Config) { c.KubeHubPodLabels = "" }},
		"env label":       {"HUDDLE_RUNTIME_KUBERNETES_ENV", func(c *settings.Config) { c.KubeEnv = "not a label" }},
		"memory request":  {"HUDDLE_RUNTIME_KUBERNETES_MEMORY_REQUEST", func(c *settings.Config) { c.KubeMemoryRequest = "lots" }},
		"preferred nodes": {"HUDDLE_RUNTIME_KUBERNETES_PREFERRED_NODES", func(c *settings.Config) { c.KubePreferredNodes = "class Sideways laptop" }},
		"hub port":        {"HUDDLE_RUNTIME_KUBERNETES_HUB_PORT", func(c *settings.Config) { c.KubeHubPort = 0 }},
		"provider":        {"HUDDLE_RUNTIME_KUBERNETES_PROVIDER_EGRESS", func(c *settings.Config) { c.KubeProviderEgress = "api.anthropic.com:443" }},
		"private host":    {priv, func(c *settings.Config) { c.KubePrivateProviderEgress = "llama-swap:9100" }},
		"private /24":     {priv, func(c *settings.Config) { c.KubePrivateProviderEgress = "192.168.77.0/24:9100" }},
		"private 10/8":    {priv, func(c *settings.Config) { c.KubePrivateProviderEgress = "10.0.0.0/8:9100" }},
		"private ext":     {priv, func(c *settings.Config) { c.KubePrivateProviderEgress = "160.79.104.10/32:443" }},
		"apiserver two": {"HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS", func(c *settings.Config) {
			c.KubeAPIServerEgress = "192.168.77.10/32:6443,192.168.77.67/32:6443"
		}},
		"apiserver no port": {"HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS", func(c *settings.Config) { c.KubeAPIServerEgress = "192.168.77.10/32" }},
		"apiserver public":  {"HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS", func(c *settings.Config) { c.KubeAPIServerEgress = "160.79.104.10/32:6443" }},
		"private no port": {priv, func(c *settings.Config) {
			c.KubePrivateProviderEgress = "192.168.77.11/32"
		}},
	} {
		cfg := kubeCfg()
		c.mut(&cfg)
		if _, err := kubeDriver(cs, "huddle-go-dev", cfg, zap.NewNop()); err == nil || !strings.Contains(err.Error(), c.setting) {
			t.Errorf("%s: err = %v, want one naming %s", name, err, c.setting)
		}
	}
}

// TestKubeDriverAllowsTheLlamaSwapHost: the dev private provider becomes
// one egress rule on the launch's NetworkPolicy.
func TestKubeDriverAllowsTheLlamaSwapHost(t *testing.T) {
	cfg := kubeCfg()
	cfg.KubePrivateProviderEgress = "192.168.77.11/32:9100"
	d, err := kubeDriver(fake.NewClientset(), "huddle-go-dev", cfg, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	eg := d.NetworkPolicy("l1", runtime.Spec{ProjectID: "0b6c2a1e-6c8f-4a52-9a43-3f1d2e7c9b10"}).Spec.Egress
	last := eg[len(eg)-1]
	if len(eg) != 4 || last.To[0].IPBlock == nil || last.To[0].IPBlock.CIDR != "192.168.77.11/32" || last.Ports[0].Port.IntVal != 9100 {
		t.Errorf("egress = %+v, want DNS, hub, Anthropic and 192.168.77.11/32:9100", eg)
	}
}

// TestKubeDriverAllowsTheAPIServer (IMM-2763): the setting becomes the one
// apiserver rule of every launch's NetworkPolicy, and with it empty there is
// none (the launch goes ahead; only the egress is left out).
func TestKubeDriverAllowsTheAPIServer(t *testing.T) {
	spec := runtime.Spec{ProjectID: "0b6c2a1e-6c8f-4a52-9a43-3f1d2e7c9b10"}
	cfg := kubeCfg()
	none, err := kubeDriver(fake.NewClientset(), "huddle-go-dev", cfg, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	plain := none.NetworkPolicy("l1", spec).Spec.Egress
	cfg.KubeAPIServerEgress = " 192.168.77.10/32:6443 "
	d, err := kubeDriver(fake.NewClientset(), "huddle-go-dev", cfg, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	eg := d.NetworkPolicy("l1", spec).Spec.Egress
	last := eg[len(eg)-1]
	if len(eg) != len(plain)+1 || last.To[0].IPBlock == nil || last.To[0].IPBlock.CIDR != "192.168.77.10/32" || last.Ports[0].Port.IntVal != 6443 {
		t.Errorf("egress = %+v (without the setting %d rules), want one more: 192.168.77.10/32:6443", eg, len(plain))
	}
}

// TestKubeDriverChecksPolicyAccessAtStartup (IMM-2771): live egress changes
// are on only when RBAC allows get and update on NetworkPolicies.
// Kills: not calling CheckPolicyAccess (assertion on the allowed case),
// enabling by default (assertion on the denied case).
func TestKubeDriverChecksPolicyAccessAtStartup(t *testing.T) {
	build := func(allowed map[string]bool) *kube.Driver {
		cs := fake.NewClientset()
		cs.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			rev := a.(k8stesting.CreateAction).GetObject().(*authzv1.SelfSubjectAccessReview)
			rev.Status.Allowed = allowed[rev.Spec.ResourceAttributes.Verb]
			return true, rev, nil
		})
		d, err := kubeDriver(cs, "huddle-go-dev", kubeCfg(), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if !build(map[string]bool{"get": true, "update": true}).PolicyUpdatesEnabled() {
		t.Error("updates off though RBAC allows get and update")
	}
	if build(map[string]bool{"update": true}).PolicyUpdatesEnabled() {
		t.Error("updates on though get is denied")
	}
	if build(nil).PolicyUpdatesEnabled() {
		t.Error("updates on though both are denied")
	}
}
