package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/runtime/kube"
	"github.com/andrewmyhre/huddle/harness/runtime/local"
	"github.com/andrewmyhre/huddle/settings"
	"github.com/andrewmyhre/huddle/volumes"
)

// newRuntimeDriver builds the harness runtime driver HUDDLE_RUNTIME_DRIVER
// selects: local (a child process) or kubernetes (a pod per launch, through
// the pod's ServiceAccount). Switched to kubernetes outside a cluster, or
// with an incomplete setting, it fails naming HUDDLE_RUNTIME_DRIVER, so
// startup stops rather than the first launch.
func newRuntimeDriver(cfg settings.Config, log *zap.Logger) (runtime.RuntimeDriver, error) {
	switch cfg.RuntimeDriver {
	case settings.RuntimeLocal, "":
		return local.New(log), nil
	case settings.RuntimeKubernetes:
		client, own, err := inCluster()
		if err != nil {
			return nil, fmt.Errorf("HUDDLE_RUNTIME_DRIVER is kubernetes: %w", err)
		}
		d, err := kubeDriver(client, own, cfg, log)
		if err != nil {
			return nil, fmt.Errorf("HUDDLE_RUNTIME_DRIVER is kubernetes: %w", err)
		}
		return d, nil
	}
	return nil, fmt.Errorf("HUDDLE_RUNTIME_DRIVER %q is not local or kubernetes", cfg.RuntimeDriver)
}

// inCluster is the pod's own client and namespace. A variable so a test can
// stand in for a cluster.
var inCluster = func() (kubernetes.Interface, string, error) {
	rc, err := rest.InClusterConfig()
	if err != nil {
		return nil, "", fmt.Errorf("in-cluster config: %w", err)
	}
	own, err := volumes.OwnNamespace()
	if err != nil {
		return nil, "", err
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, "", fmt.Errorf("client: %w", err)
	}
	return client, own, nil
}

// kubeDriver builds the kubernetes driver from cfg. Pods run in
// HUDDLE_AGENTS_NAMESPACE (default own), and the claims it re-provisions are
// made there too, with the same storage settings project create uses.
func kubeDriver(client kubernetes.Interface, own string, cfg settings.Config, log *zap.Logger) (*kube.Driver, error) {
	ns := cfg.AgentsNamespace
	if ns == "" {
		ns = own
	}
	hubNS := cfg.KubeHubNamespace
	if hubNS == "" {
		hubNS = own
	}
	if cfg.KubeImageRepo == "" {
		return nil, errors.New("HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO is not set")
	}
	labels, err := kube.ParseLabels(cfg.KubeHubPodLabels)
	if err != nil {
		return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_HUB_POD_LABELS: %w", err)
	}
	if len(labels) == 0 {
		return nil, errors.New("HUDDLE_RUNTIME_KUBERNETES_HUB_POD_LABELS is not set")
	}
	if errs := validation.IsValidLabelValue(cfg.KubeEnv); len(errs) > 0 {
		return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_ENV %q is not a label value: %s", cfg.KubeEnv, strings.Join(errs, "; "))
	}
	if _, err := kube.ParsePreferredNodes(cfg.KubePreferredNodes); err != nil {
		return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_PREFERRED_NODES: %w", err)
	}
	if q := cfg.KubeMemoryRequest; q != "" {
		if v, err := resource.ParseQuantity(q); err != nil || v.Sign() <= 0 {
			return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_MEMORY_REQUEST %q is not a positive quantity such as 3Gi", q)
		}
	}
	if cfg.KubeHubPort <= 0 || cfg.KubeHubPort > 65535 {
		return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_HUB_PORT %d is not a port", cfg.KubeHubPort)
	}
	providers, err := kube.ParseEndpoints(cfg.KubeProviderEgress)
	if err != nil {
		return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_PROVIDER_EGRESS: %w", err)
	}
	priv, err := kube.ParseEndpoints(cfg.KubePrivateProviderEgress)
	if err != nil {
		return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_PRIVATE_PROVIDER_EGRESS: %w", err)
	}
	for _, e := range priv {
		if err := kube.PrivateHostCIDR(e.CIDR); err != nil {
			return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_PRIVATE_PROVIDER_EGRESS %s: %w", e.CIDR, err)
		}
	}
	var apiserver kube.Endpoint
	if strings.TrimSpace(cfg.KubeAPIServerEgress) != "" {
		eps, err := kube.ParseEndpoints(cfg.KubeAPIServerEgress)
		if err != nil || len(eps) != 1 {
			return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS %q: want exactly one cidr:port: %v", cfg.KubeAPIServerEgress, err)
		}
		if err := kube.PrivateHostCIDR(eps[0].CIDR); err != nil {
			return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS %s: %w", eps[0].CIDR, err)
		}
		apiserver = eps[0]
	}
	floor := splitList(cfg.KubeEgressFloorCIDRs)
	vols, err := volumes.New(client, ns, volumes.Config{
		Files:               volumes.Volume{StorageClass: cfg.FilesStorageClass, Size: cfg.FilesSize, AccessMode: cfg.FilesAccessMode},
		Sessions:            volumes.Volume{StorageClass: cfg.SessionsStorageClass, Size: cfg.SessionsSize, AccessMode: cfg.SessionsAccessMode},
		ClaudeAuth:          volumes.Volume{StorageClass: cfg.ClaudeAuthStorageClass},
		ExtraStorageClasses: splitList(cfg.ExtraStorageClasses),
	})
	if err != nil {
		return nil, err
	}
	vols.SetBuiltin(resolveBuiltin)
	d, err := kube.New(kube.Options{
		Client:           client,
		Namespace:        ns,
		ImageRepo:        cfg.KubeImageRepo,
		ImagePrefix:      cfg.KubeImagePrefix,
		Volumes:          vols,
		Env:              cfg.KubeEnv,
		MemoryRequest:    cfg.KubeMemoryRequest,
		PreferredNodes:   cfg.KubePreferredNodes,
		Hub:              kube.HubPeer{Namespace: hubNS, PodLabels: labels, Port: int32(cfg.KubeHubPort)},
		Providers:        providers,
		PrivateProviders: priv,
		APIServer:        apiserver,
		EgressFloorCIDRs: floor,
		StartDeadline:    cfg.KubeStartDeadline,
		Logger:           log,
	})
	if err != nil {
		return nil, err
	}
	// Live egress changes (IMM-2771) need get and update on NetworkPolicies:
	// asked of RBAC once, here. Without them a change applies at the next
	// launch, as before, and the session is told to restart.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	denied, err := d.CheckPolicyAccess(ctx)
	switch {
	case err != nil:
		log.Warn("live egress changes are off: the API's access to NetworkPolicies could not be checked", zap.Error(err))
	case len(denied) > 0:
		log.Warn("live egress changes are off: the API may not use these verbs on NetworkPolicies in the agents namespace (IMM-2770)", zap.Strings("denied", denied))
	default:
		log.Info("live egress changes are on")
	}
	return d, nil
}

// splitList splits a comma list, dropping blanks.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
