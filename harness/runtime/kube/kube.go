// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Package kube is the Kubernetes RuntimeDriver: one pod per launch in the
// agents namespace, with a per-launch Secret holding spec.Env and the hub
// token, and a per-launch NetworkPolicy that allows egress only to the hub,
// the configured provider endpoints and cluster DNS. The Secret and the
// NetworkPolicy carry an owner reference to the pod, so the garbage
// collector removes them with it; Stop and a pod's exit also delete them
// explicitly. Cleanup deletes every harness object left behind, by label.
//
// The pod mounts the project's files claim at /workspace and its sessions
// claim at /sessions (volumes.FilesClaim, volumes.SessionsClaim), which must
// be in the same namespace as the pod: Kubernetes cannot mount a claim
// across namespaces. Start re-provisions them first, idempotently. A
// scratch launch (runtime.Spec.Scratch) provisions nothing and mounts
// size-limited emptyDirs of the same names at the same paths instead.
//
// The pod runs as a fixed non-root uid with a read-only root filesystem
// (writable: the two claims and an in-memory /tmp), every capability
// dropped, no privilege escalation, seccomp RuntimeDefault, no
// automounted ServiceAccount token (it runs as its project's ServiceAccount
// with one explicit one-hour token volume, IMM-2763) and bounded resources. charts/huddle-platform/templates/agents-policy.yaml
// enforces the same at admission, so a bug here cannot widen it.
package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"

	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/volumes"
)

// Labels and annotations on every object the driver makes.
const (
	PartOfLabel    = volumes.PartOfLabel // app.kubernetes.io/part-of
	PartOfValue    = volumes.PartOfValue // huddle-go
	ComponentLabel = "app.kubernetes.io/component"
	ComponentValue = "harness"
	// LaunchLabel is the launch's object name suffix, a hash of the launch
	// id (a launch id may hold characters a label value may not).
	LaunchLabel = "huddle-go/launch"
	// ProjectLabel is the project id.
	ProjectLabel = volumes.ProjectLabel
	// SessionLabel is runtime.Spec.SessionID, on the pod of a launch that
	// has one (IMM-2129), so LiveHarnesses can list a session's pods.
	SessionLabel = "huddle-go/session"
	// TypeLabel and TypeAgent mark every harness pod as an agent (IMM-3203),
	// for cluster-wide filtering. Only pods carry them (the login pod is
	// TypeLogin); no selector in the driver uses them.
	TypeLabel = "huddle-go/type"
	TypeAgent = "agent"
	// TypeLogin marks the pod of a claude-login launch instead (never
	// TypeAgent, so deleting agents by label spares a sign-in).
	TypeLogin = "login"
	// EnvLabel is the install (dev, prod) that launched the pod, from
	// Options.Env; absent when that is empty.
	EnvLabel = "huddle-go/env"
	// LaunchIDAnnotation is the launch id itself.
	LaunchIDAnnotation = "huddle-go/launch-id"
)

// Fixed pod settings. The planned harness image runs as UID and expects
// these paths.
const (
	UID           int64 = 10001
	WorkDir             = "/workspace"
	SessionsDir         = "/sessions"
	HomeDir             = "/sessions/home"
	TmpDir              = "/tmp"
	ContainerName       = "harness"
	// TmpSize bounds the in-memory /tmp.
	TmpSize = "256Mi"
	// HarnessCLIContainerName is the init container of an injected launch
	// (IMM-3087). Not "harness": a pod's container names are unique across its
	// init and regular containers, and ContainerName is that.
	HarnessCLIContainerName = "harness-cli"
	// HarnessVolume is the emptyDir the init container fills and the agent
	// container mounts, read-only, at HarnessDir.
	HarnessVolume = "harness"
	// HarnessDir is where the agent container sees the injected harness, and
	// where the CLI image holds it (docs/design/harness-cli.md).
	HarnessDir = "/harness"
	// harnessCopyDir is where the init container mounts the emptyDir.
	harnessCopyDir = "/mnt/harness"
	// HarnessCLIPath is the Claude Code binary inside HarnessDir
	// (HUDDLE_CLAUDE_CLI, which the harness requires to be under /harness/).
	HarnessCLIPath = HarnessDir + "/claude"
	// HarnessCLIEnv names the variable that carries HarnessCLIPath.
	HarnessCLIEnv = "HUDDLE_CLAUDE_CLI"
	// HarnessVolumeSize bounds the harness emptyDir; the packaged harness is
	// about 470MiB (docs/design/harness-cli.md).
	HarnessVolumeSize = "1Gi"
	// ScratchFilesSize and ScratchSessionsSize bound a scratch launch's
	// /workspace and /sessions emptyDirs.
	ScratchFilesSize    = "1Gi"
	ScratchSessionsSize = "256Mi"
	// gracePeriod is how long a stopped harness gets to exit.
	gracePeriod int64 = 5
)

// HarnessCommand is the agent container's command in an injected launch: the
// packaged node and bundle, exec form with no shell (docs/design/harness-cli.md).
var HarnessCommand = []string{HarnessDir + "/bin/node", HarnessDir + "/lib/main.mjs"}

// harnessCopyCommand is the init container's command: copy the CLI image's
// /harness into the emptyDir. The one place that names the copy tool the CLI
// image provides (IMM-3086), so it is easy to change. -R, not -a: the CLI
// image's cp is busybox and the copy runs as uid 10001, so -a, which also
// tries to keep the root ownership, fails; -R keeps the mode bits.
var harnessCopyCommand = []string{"cp", "-R", HarnessDir + "/.", harnessCopyDir + "/"}

// Defaults for Options left zero.
const (
	DefaultCPURequest    = "250m"
	DefaultMemoryRequest = "512Mi"
	DefaultCPULimit      = "2"
	DefaultMemoryLimit   = runtime.DefaultMemoryLimit
	DefaultPollInterval  = 2 * time.Second
	// DefaultStartDeadline is how long a pod may stay short of Running
	// before the driver reports it failed and deletes it.
	DefaultStartDeadline = 2 * time.Minute
	// DefaultCallTimeout bounds each API call the status loop makes.
	DefaultCallTimeout = 10 * time.Second
)

// ErrStartDeadline is wrapped by the exit status of a pod that did not
// reach Running within the start deadline.
var ErrStartDeadline = errors.New("kube: harness pod did not start in time")

// selector picks every object the driver made, for Cleanup.
var selector = PartOfLabel + "=" + PartOfValue + "," + ComponentLabel + "=" + ComponentValue

// HubPeer is where the hub runs, for the NetworkPolicy: pods labelled
// PodLabels in Namespace, on TCP Port.
type HubPeer struct {
	Namespace string
	PodLabels map[string]string
	Port      int32
}

// Endpoint is one provider endpoint the harness may reach: an IP block and a
// TCP port. A NetworkPolicy cannot name a host, so a provider is allowed by
// address. Providers are external only: an ipBlock does not match pods
// under Cilium, so an in-cluster provider would need a pod/namespace
// selector rule, which the driver does not build. New refuses a block that
// is private, loopback, link-local or wider than /16 (IPv4) or /32 (IPv6),
// as charts/huddle-platform/templates/agents-policy.yaml does at admission.
type Endpoint struct {
	CIDR string
	Port int32
}

// Options configures a Driver.
type Options struct {
	// Client is the Kubernetes API. Required.
	Client kubernetes.Interface
	// Namespace is where harness pods run. Required.
	Namespace string
	// ImageRepo is the only repository a harness image may come from, e.g.
	// 192.168.77.10:30500/huddle-go-harness; Spec.Image must be it plus a
	// :tag or @digest. Required.
	ImageRepo string
	// ImagePrefix, when set, also admits catalog images (IMM-2482): the
	// prefix, one repository name component and an @sha256: digest, never a
	// tag (runtime.CheckCatalogImage), the rule agents-policy.yaml's
	// variables.prefix admits. Empty admits only ImageRepo.
	ImagePrefix string
	// Volumes re-provisions the project's claims before each launch. It
	// must create them in Namespace. Nil skips it, and a missing claim
	// leaves the pod Pending.
	Volumes volumes.Provisioner
	// Hub is the NetworkPolicy's hub peer. Required.
	Hub HubPeer
	// Providers are the egress endpoints besides the hub and DNS.
	Providers []Endpoint
	// PrivateProviders are egress endpoints on the LAN, e.g. a local model
	// gateway (llama-swap): one private host each (PrivateHostCIDR). The
	// agents admission policy admits only the exact entries it names.
	PrivateProviders []Endpoint
	// APIServer is the kube-apiserver endpoint (one private host and its TCP
	// port, e.g. 192.168.77.10/32:6443) every launch may reach (IMM-2763), so a
	// project's ServiceAccount token can be used. Zero means none is
	// configured: launches go without the rule and the token is unusable. The
	// agents admission policy admits only the exact endpoint it names.
	APIServer Endpoint
	// EgressFloorCIDRs are the cluster's own IPv4 ranges (pod pool, Service
	// range, every node address including docker bridges, as 192.168.77.10/32 and 172.16.0.0/12), which a project's
	// custom CIDR rule (IMM-2762) may never open; see egress.CIDRFloor. With
	// none the driver refuses every custom CIDR rule.
	EgressFloorCIDRs []string
	// Env is the huddle-go/env label value on every harness pod (IMM-3203),
	// for example dev or prod. It must be a valid label value. Empty leaves
	// the label off.
	Env string
	// Resources are the container's requests and limits; a zero value
	// takes the Default* sizes.
	Resources corev1.ResourceRequirements
	// MemoryRequest, when set (IMM-3205), is the memory request of every
	// harness container: the default, and a floor under an image's own
	// request (an image that asks for less gets this; one that asks for more
	// keeps it). Capped at each container's memory limit, so a pod on the
	// 2Gi default limit asks for 2Gi. A quantity;
	// empty leaves Resources and the images as they are.
	MemoryRequest string
	// PreferredNodes are preferred (never required) node affinity terms for
	// harness and login pods (IMM-3205), in the form ParsePreferredNodes
	// reads, for example "node.example/class NotIn laptop". Empty sets no
	// affinity.
	PreferredNodes string
	// PollInterval is how often a handle reads its pod's phase.
	PollInterval time.Duration
	// StartDeadline is how long a pod may stay short of Running before it
	// is reported failed, with the reason, and deleted with its Secret.
	// Zero is DefaultStartDeadline.
	StartDeadline time.Duration
	// CallTimeout bounds each API call of a handle's status loop. Zero is
	// DefaultCallTimeout.
	CallTimeout time.Duration
	// Logger receives diagnostics. It never receives Env values or tokens.
	Logger *zap.Logger
}

// Driver runs harnesses as Kubernetes pods.
type Driver struct {
	// logins maps a login pod's name to the launch id of the login this
	// process started and has not seen end (IMM-2961, login.go): a login
	// pod that is not here is an orphan Start may reclaim.
	logins    sync.Map
	client    kubernetes.Interface
	ns        string
	repo      string
	prefix    string
	vols      volumes.Provisioner
	hub       HubPeer
	providers []Endpoint
	priv      []Endpoint
	apiserver Endpoint
	floor     egress.CIDRFloor
	env       string
	resources corev1.ResourceRequirements
	// memFloor is Options.MemoryRequest, zero when unset.
	memFloor resource.Quantity
	// affinity is Options.PreferredNodes, nil when unset.
	affinity *corev1.Affinity
	poll     time.Duration
	deadline time.Duration
	timeout  time.Duration
	log      *zap.Logger
	// policyUpdates is set by CheckPolicyAccess when the API may get and
	// update NetworkPolicies here (IMM-2771); false until then.
	policyUpdates atomic.Bool
}

// New validates opts and returns a Driver.
func New(opts Options) (*Driver, error) {
	if opts.Client == nil {
		return nil, errors.New("kube: no client")
	}
	if opts.Namespace == "" {
		return nil, errors.New("kube: no namespace")
	}
	repo := strings.TrimSpace(opts.ImageRepo)
	if repo == "" || strings.ContainsAny(repo, "@ ") || strings.HasSuffix(repo, "/") {
		return nil, fmt.Errorf("kube: image repo %q is not a repository", opts.ImageRepo)
	}
	prefix := strings.TrimSpace(opts.ImagePrefix)
	if prefix != "" {
		if err := runtime.CheckImagePrefix(prefix); err != nil {
			return nil, fmt.Errorf("kube: %w", err)
		}
	}
	if opts.Hub.Namespace == "" || len(opts.Hub.PodLabels) == 0 || opts.Hub.Port <= 0 || opts.Hub.Port > 65535 {
		return nil, errors.New("kube: hub peer needs a namespace, pod labels and a port")
	}
	for _, e := range opts.Providers {
		if err := externalCIDR(e.CIDR); err != nil {
			return nil, fmt.Errorf("kube: provider endpoint %q: %w", e.CIDR, err)
		}
		if e.Port <= 0 || e.Port > 65535 {
			return nil, fmt.Errorf("kube: provider endpoint %s port %d", e.CIDR, e.Port)
		}
	}
	for _, e := range opts.PrivateProviders {
		if err := PrivateHostCIDR(e.CIDR); err != nil {
			return nil, fmt.Errorf("kube: private provider endpoint %q: %w", e.CIDR, err)
		}
		if e.Port <= 0 || e.Port > 65535 {
			return nil, fmt.Errorf("kube: private provider endpoint %s port %d", e.CIDR, e.Port)
		}
	}
	if opts.APIServer != (Endpoint{}) {
		if err := PrivateHostCIDR(opts.APIServer.CIDR); err != nil {
			return nil, fmt.Errorf("kube: apiserver endpoint %q: %w", opts.APIServer.CIDR, err)
		}
		if opts.APIServer.Port <= 0 || opts.APIServer.Port > 65535 {
			return nil, fmt.Errorf("kube: apiserver endpoint %s port %d", opts.APIServer.CIDR, opts.APIServer.Port)
		}
	}
	env := strings.TrimSpace(opts.Env)
	if errs := validation.IsValidLabelValue(env); len(errs) > 0 {
		return nil, fmt.Errorf("kube: env %q is not a label value: %s", env, strings.Join(errs, "; "))
	}
	floor, err := egress.NewCIDRFloor(opts.EgressFloorCIDRs)
	if err != nil {
		return nil, fmt.Errorf("kube: %w", err)
	}
	res := opts.Resources
	if res.Requests == nil && res.Limits == nil {
		res = corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse(DefaultCPURequest),
				corev1.ResourceMemory: resource.MustParse(DefaultMemoryRequest),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse(DefaultCPULimit),
				corev1.ResourceMemory: resource.MustParse(DefaultMemoryLimit),
			},
		}
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = DefaultPollInterval
	}
	deadline := opts.StartDeadline
	if deadline <= 0 {
		deadline = DefaultStartDeadline
	}
	timeout := opts.CallTimeout
	if timeout <= 0 {
		timeout = DefaultCallTimeout
	}
	log := opts.Logger
	if log == nil {
		log = zap.NewNop()
	}
	var memFloor resource.Quantity
	if q := strings.TrimSpace(opts.MemoryRequest); q != "" {
		memFloor, err = resource.ParseQuantity(q)
		if err != nil || memFloor.Sign() <= 0 {
			return nil, fmt.Errorf("kube: memory request %q is not a positive quantity", q)
		}
	}
	affinity, err := ParsePreferredNodes(opts.PreferredNodes)
	if err != nil {
		return nil, fmt.Errorf("kube: %w", err)
	}
	return &Driver{
		memFloor: memFloor, affinity: affinity,
		client: opts.Client, ns: opts.Namespace, repo: repo, prefix: prefix, vols: opts.Volumes,
		hub: opts.Hub, providers: opts.Providers, priv: opts.PrivateProviders, apiserver: opts.APIServer, floor: floor, env: env, resources: res, poll: poll,
		deadline: deadline, timeout: timeout, log: log,
	}, nil
}

// resourcesFor is the container's requests and limits for a launch whose
// image overrides r (IMM-2619): the driver's own for every field r leaves
// empty. A memory limit set below the default request lowers the request to
// match, so the pod is never asked for more than it may use.
func (d *Driver) resourcesFor(r runtime.Resources) corev1.ResourceRequirements {
	return d.resourcesWith(r, true)
}

// resourcesWith is resourcesFor with the configured memory request (IMM-3205)
// applied or not: a login pod is a short sign-in and keeps the driver's own
// request.
func (d *Driver) resourcesWith(r runtime.Resources, floor bool) corev1.ResourceRequirements {
	out := corev1.ResourceRequirements{Requests: corev1.ResourceList{}, Limits: corev1.ResourceList{}}
	for k, v := range d.resources.Requests {
		out.Requests[k] = v.DeepCopy()
	}
	for k, v := range d.resources.Limits {
		out.Limits[k] = v.DeepCopy()
	}
	if r.MemoryLimit != "" {
		lim := resource.MustParse(strings.TrimSpace(r.MemoryLimit))
		out.Limits[corev1.ResourceMemory] = lim
		if req, ok := out.Requests[corev1.ResourceMemory]; ok && req.Cmp(lim) > 0 {
			out.Requests[corev1.ResourceMemory] = lim.DeepCopy()
		}
	}
	if r.MemoryRequest != "" {
		out.Requests[corev1.ResourceMemory] = resource.MustParse(strings.TrimSpace(r.MemoryRequest))
	}
	// The configured request is the default and a floor under an image's own
	// (IMM-3205), but never lifts a request above the limit: a pod on the
	// driver's 2Gi default limit asks for 2Gi, one whose image raises the limit
	// asks for the full floor.
	if floor && !d.memFloor.IsZero() {
		req, lim := out.Requests[corev1.ResourceMemory], out.Limits[corev1.ResourceMemory]
		if req.Cmp(d.memFloor) < 0 {
			req = d.memFloor.DeepCopy()
			if !lim.IsZero() && req.Cmp(lim) > 0 {
				req = lim.DeepCopy()
			}
			out.Requests[corev1.ResourceMemory] = req
		}
	}
	if r.CPULimit != "" {
		lim := resource.MustParse(strings.TrimSpace(r.CPULimit))
		out.Limits[corev1.ResourceCPU] = lim
		if req, ok := out.Requests[corev1.ResourceCPU]; ok && req.Cmp(lim) > 0 {
			out.Requests[corev1.ResourceCPU] = lim.DeepCopy()
		}
	}
	return out
}

// externalCIDR checks a provider block is one admission accepts: at least
// /16 for IPv4 or /32 for IPv6, and not private, loopback, link-local or
// unspecified (an in-cluster or LAN address is never a provider here).
func externalCIDR(cidr string) error {
	ip, n, err := net.ParseCIDR(cidr)
	if err != nil {
		return err
	}
	ones, bits := n.Mask.Size()
	if min := map[int]int{32: 16, 128: 32}[bits]; ones < min {
		return fmt.Errorf("block is wider than /%d", min)
	}
	// An IPv6 block must be global unicast (2000::/3), as admission requires
	// (variables.providerGlobalV6): any IPv4-mapped or IPv4-compatible
	// spelling is outside it. Checked on the text's family, not on To4, which
	// folds a mapped address into IPv4.
	if bits == 128 && !globalUnicastV6.Contains(n.IP) {
		return errors.New("block is not global unicast IPv6 (an IPv4-mapped address is never a provider)")
	}
	// 6to4 and Teredo embed an IPv4 address a relay may reach (admission's
	// variables.providerRefusedV6).
	if bits == 128 && (sixToFour.Contains(n.IP) || teredo.Contains(n.IP)) {
		return errors.New("block is 6to4 or Teredo, which embed an IPv4 address")
	}
	if ip4 := n.IP.To4(); bits == 32 && ip4 != nil {
		for _, p := range nonExternalV4 {
			if p.Contains(netip.AddrFrom4([4]byte(ip4))) {
				return errors.New("block is not external")
			}
		}
	}
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() ||
		n.IP.IsPrivate() || n.IP.IsLoopback() || n.IP.IsLinkLocalUnicast() || n.IP.IsUnspecified() {
		return errors.New("block is not external (providers inside the cluster or LAN are not supported)")
	}
	return nil
}

// globalUnicastV6 is the only IPv6 range a provider block may sit in.
var globalUnicastV6 = mustNet("2000::/3")

var (
	sixToFour = mustNet("2002::/16")
	teredo    = mustNet("2001::/32")
)

func mustNet(c string) *net.IPNet {
	_, n, err := net.ParseCIDR(c)
	if err != nil {
		panic(err)
	}
	return n
}

// nonExternalV4 are the IPv4 ranges besides private, loopback and link-local
// that admission's variables.internal also refuses for a provider block: the
// internet rule's except list less what IsPrivate covers (IMM-2487).
var nonExternalV4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("224.0.0.0/3"),
}

// PrivateHostCIDR checks a private-provider block: one RFC 1918 or ULA host
// (an IPv4 /32 or IPv6 /128) written canonically, e.g. 192.168.77.11/32. It
// is the mirror of externalCIDR: an external provider belongs in Providers,
// a wider block would open the LAN or the cluster, and loopback, link-local
// (169.254.169.254 is the metadata endpoint) and "this network" are never a
// provider. Admission (charts/huddle-platform/templates/agents-policy.yaml) is narrower still: it
// admits only the literal entries it names.
func PrivateHostCIDR(cidr string) error {
	ip, n, err := net.ParseCIDR(cidr)
	if err != nil {
		return err
	}
	ones, bits := n.Mask.Size()
	if ones != bits {
		return fmt.Errorf("block %s is not a single host", cidr)
	}
	if !ip.IsPrivate() {
		return errors.New("block is not an RFC 1918 or ULA host")
	}
	if n.String() != cidr {
		return fmt.Errorf("block %s is not written canonically (%s)", cidr, n)
	}
	return nil
}

// envName is what a container env var name may be here: a C identifier, so
// every shell and SDK sees it.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// imageRef is what may follow the repository in an image: a :tag or an
// @sha256: digest, the same two forms agents-policy.yaml admits.
var imageRef = regexp.MustCompile(`^(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}|@sha256:[a-f0-9]{64})$`)

// imageAllowed reports whether the driver runs image: the stock repository
// plus a :tag or @sha256: digest, or a catalog image under the prefix
// (digest only; an empty prefix allows none, runtime.CheckImagePrefix).
func (d *Driver) imageAllowed(image string) bool {
	if rest, ok := strings.CutPrefix(image, d.repo); ok && imageRef.MatchString(rest) {
		return true
	}
	return runtime.CheckCatalogImage(d.prefix, image) == nil
}

// reserved are the env names the driver sets itself; spec.Env cannot set
// them.
var reserved = map[string]bool{
	"HUDDLE_HUB_ADDR": true, "HUDDLE_HUB_TOKEN": true, "HUDDLE_LAUNCH_ID": true,
	"CLAUDE_CONFIG_DIR": true, "HOME": true,
	// The packaged harness's Claude Code binary (IMM-3087): only the driver
	// sets it, for an injected launch.
	HarnessCLIEnv: true,
	// The CLI's secure storage (IMM-2961): only the driver points it at a
	// subscription's auth volume, so a project's env cannot redirect a
	// session's credential store.
	"CLAUDE_SECURESTORAGE_CONFIG_DIR": true,
	// The harness's login mode and action (IMM-2961): only the driver's
	// claude-login launch sets them, so a project's env cannot turn a
	// session's harness into a sign-in.
	LoginModeEnv: true, LoginActionEnv: true,
}

// quotaRefusal is the API's refusal of a pod for the namespace's quota, which
// matches runtime.ErrQuotaExceeded and keeps the API's message and error.
type quotaRefusal struct{ error }

func (q quotaRefusal) Is(target error) bool { return target == runtime.ErrQuotaExceeded }
func (q quotaRefusal) Unwrap() error        { return q.error }

// ObjectName is the name of a launch's pod, Secret and NetworkPolicy:
// harness- and the first 20 hex digits of the launch id's sha256.
func ObjectName(launchID string) string {
	sum := sha256.Sum256([]byte(launchID))
	return "harness-" + hex.EncodeToString(sum[:])[:20]
}

// validate checks a launch before anything is created. Errors name keys and
// the image, never Env values.
func (d *Driver) validate(launchID string, spec runtime.Spec) error {
	if launchID == "" {
		return errors.New("kube: empty launch id")
	}
	if !volumes.ValidProjectID(spec.ProjectID) {
		return errors.New("kube: project id is not a canonical lowercase uuid")
	}
	if spec.SessionID != "" && !volumes.ValidProjectID(spec.SessionID) {
		return errors.New("kube: session id is not a canonical lowercase uuid")
	}
	if !d.imageAllowed(spec.Image) {
		if d.prefix != "" {
			return fmt.Errorf("kube: image %q is not in %s, nor a catalog image %s<name>@sha256:<digest>", spec.Image, d.repo, d.prefix)
		}
		return fmt.Errorf("kube: image %q is not in %s", spec.Image, d.repo)
	}
	if spec.HarnessCLIImage != "" {
		if err := runtime.CheckCatalogImage(d.prefix, spec.HarnessCLIImage); err != nil {
			return fmt.Errorf("kube: harness CLI image: %w", err)
		}
	}
	for k := range spec.Env {
		if !envName.MatchString(k) {
			return fmt.Errorf("kube: env name %q is not a valid identifier", k)
		}
	}
	if spec.SubscriptionID != "" {
		if !volumes.ValidProjectID(spec.SubscriptionID) {
			return errors.New("kube: subscription id is not a canonical lowercase uuid")
		}
		for k := range spec.Env {
			if runtime.SubscriptionEnvWithheld(k) {
				// No fallback to an API key, ever (IMM-2958): refused here as
				// well as dropped from the Secret, so a caller that sets one
				// learns of it rather than running on the wrong credential.
				return fmt.Errorf("kube: a subscription launch may not set %s", k)
			}
		}
	}
	if err := validateMounts(spec); err != nil {
		return err
	}
	if err := validateRepoWorkspace(spec); err != nil {
		return err
	}
	if err := spec.Resources.Check(d.resources.Limits.Memory().String()); err != nil {
		return fmt.Errorf("kube: image resources: %w", err)
	}
	if err := d.validateLaunchEgress(spec.ProviderEgress); err != nil {
		return err
	}
	return d.validateServiceEgress(spec.ServiceEgress)
}

// MountPathPrefix is where a session's extra volumes appear: /mnt/<name>.
const MountPathPrefix = "/mnt/"

// RepoWorkspaceVolume is the pod volume of a session's repository workspace.
const RepoWorkspaceVolume = "repos"

// MountVolumePrefix prefixes a mounted volume's name in the pod so it cannot
// collide with the pod's own volumes (files, sessions, tmp, auth, ...).
const MountVolumePrefix = "vol-"

// validateMounts holds every session mount to the project's own claims
// (IMM-3028): a mount whose claim is not volumes.ExtraClaim(project, name),
// whose path is not /mnt/<name>, whose name is not a volume name or repeats,
// or any mount on a scratch launch, is refused before a pod is built.
func validateMounts(spec runtime.Spec) error {
	if len(spec.Mounts) == 0 {
		return nil
	}
	if spec.Scratch {
		return errors.New("kube: a scratch launch has no project volumes to mount")
	}
	seen := make(map[string]bool, len(spec.Mounts))
	for _, m := range spec.Mounts {
		if !volumes.ValidVolumeName(m.Name) {
			return fmt.Errorf("kube: mount name %q is not a volume name", m.Name)
		}
		if seen[m.Name] {
			return fmt.Errorf("kube: mount %q is listed twice", m.Name)
		}
		seen[m.Name] = true
		if m.ClaimName != volumes.ExtraClaim(spec.ProjectID, m.Name) {
			return fmt.Errorf("kube: mount %q claim %q is not this project's claim for it", m.Name, m.ClaimName)
		}
		if m.Path != MountPathPrefix+m.Name {
			return fmt.Errorf("kube: mount %q path %q is not %s%s", m.Name, m.Path, MountPathPrefix, m.Name)
		}
	}
	return nil
}

// validateRepoWorkspace holds a session's repository workspace (IMM-3041) to
// its own session: it needs a canonical session id, which names the claim, and
// a scratch launch has none.
func validateRepoWorkspace(spec runtime.Spec) error {
	if spec.RepoWorkspace == nil {
		return nil
	}
	if spec.Scratch {
		return errors.New("kube: a scratch launch has no repository workspace")
	}
	if !volumes.ValidProjectID(spec.SessionID) {
		return errors.New("kube: a repository workspace needs the session's canonical uuid")
	}
	return nil
}

// MaxServiceEgress is how many in-cluster Service rules one launch may carry
// (IMM-2464, ADR 0002 3.1): egress.MaxRules, which the API resolves to.
const MaxServiceEgress = egress.MaxRules

// validateServiceEgress checks a launch's in-cluster Service rules: at most
// MaxServiceEgress, each in a namespace named validly and outside the hard
// floor, with a non-empty selector of valid labels, on a TCP port. The API
// builds them from its allow-list; this is the driver's own floor check,
// beside admission's.
func (d *Driver) validateServiceEgress(eps []runtime.ServiceEndpoint) error {
	if len(eps) > MaxServiceEgress {
		return fmt.Errorf("kube: %d service egress rules for one launch, the limit is %d", len(eps), MaxServiceEgress)
	}
	for _, e := range eps {
		if e.CIDR != "" {
			if err := d.validateCIDREgress(e); err != nil {
				return err
			}
			continue
		}
		if e.Cluster {
			if err := validateClusterEgress(e); err != nil {
				return err
			}
			continue
		}
		if errs := validation.IsDNS1123Label(e.Namespace); len(errs) > 0 {
			return fmt.Errorf("kube: service egress namespace %q: %s", e.Namespace, strings.Join(errs, "; "))
		}
		// The core is never reachable. The rest of the floor only by a floor
		// grant (IMM-2914), which is built like any other rule, and a grant
		// names the floor and nothing else.
		switch {
		case egress.InCore(e.Namespace):
			return fmt.Errorf("kube: service egress namespace %s is in the core of the hard floor, which is never grantable", e.Namespace)
		case egress.InFloor(e.Namespace) && !e.Floor:
			return fmt.Errorf("kube: service egress namespace %s is in the hard floor and the rule is not a floor grant", e.Namespace)
		case e.Floor && !egress.InFloor(e.Namespace):
			return fmt.Errorf("kube: floor grant for %s, which is not in the hard floor", e.Namespace)
		}
		if e.Whole {
			// A whole-namespace rule names no pods and no port.
			if len(e.Selector) != 0 || e.Port != 0 || len(e.Except) != 0 {
				return fmt.Errorf("kube: whole-namespace egress rule in %s carries a selector, port or except list", e.Namespace)
			}
			continue
		}
		if len(e.Except) != 0 {
			return fmt.Errorf("kube: service egress rule in %s carries an except list", e.Namespace)
		}
		if len(e.Selector) == 0 {
			return fmt.Errorf("kube: service egress rule in %s has an empty selector", e.Namespace)
		}
		for k, v := range e.Selector {
			if errs := append(validation.IsQualifiedName(k), validation.IsValidLabelValue(v)...); len(errs) > 0 {
				return fmt.Errorf("kube: service egress selector in %s: %s", e.Namespace, strings.Join(errs, "; "))
			}
		}
		if e.Port < 1 || e.Port > 65535 {
			return fmt.Errorf("kube: service egress rule in %s port %d", e.Namespace, e.Port)
		}
	}
	return nil
}

// validateCIDREgress checks a custom CIDR rule (IMM-2762) by building it
// again from its CIDR, protocol and ports with the driver's own floor, and
// requiring the API's rule to equal it: the floor refusal, and an except
// list that is exactly the floor blocks the CIDR contains, are the driver's
// to enforce, beside admission's.
func (d *Driver) validateCIDREgress(e runtime.ServiceEndpoint) error {
	if e.Namespace != "" || e.Whole || e.Cluster || len(e.Selector) != 0 || e.Port != 0 {
		return fmt.Errorf("kube: custom CIDR egress rule %s carries a namespace, selector or port", e.CIDR)
	}
	want, err := d.floor.BuildCIDR(e.CIDR, e.Protocol, e.Ports)
	if err != nil {
		return fmt.Errorf("kube: custom CIDR egress rule %s: %w", e.CIDR, err)
	}
	if want.CIDR != e.CIDR || want.Protocol != e.Protocol || !slices.Equal(want.Ports, e.Ports) || !slices.Equal(want.Except, e.Except) {
		return fmt.Errorf("kube: custom CIDR egress rule %s is not canonical or its except list is not the floor blocks it contains (want %v)", e.CIDR, want.Except)
	}
	return nil
}

// validateClusterEgress checks a whole-network rule (IMM-3114): it is the
// flag alone, with no namespace, selector, port, except list, CIDR or floor
// grant, since it is built as one allow-all rule that carries none of them.
func validateClusterEgress(e runtime.ServiceEndpoint) error {
	if e.Namespace != "" || e.Whole || e.Floor || len(e.Selector) != 0 || e.Port != 0 || len(e.Except) != 0 ||
		e.Protocol != "" || len(e.Ports) != 0 {
		return fmt.Errorf("kube: whole-network egress rule carries a namespace, selector, port, except list, protocol or floor grant")
	}
	return nil
}

// MaxLaunchEgress is how many per-launch provider endpoints one launch may
// carry (IMM-2260).
const MaxLaunchEgress = 16

// validateLaunchEgress checks a launch's own provider endpoints. Each is one
// host. A public one must pass the external rule New applies to operator
// blocks. A private one is refused unless the operator's private list names
// the same endpoint, so a launch can never open the LAN beyond it.
func (d *Driver) validateLaunchEgress(eps []runtime.Endpoint) error {
	if len(eps) > MaxLaunchEgress {
		return fmt.Errorf("kube: %d provider endpoints for one launch, the limit is %d", len(eps), MaxLaunchEgress)
	}
	for _, e := range eps {
		if e.Port < 1 || e.Port > 65535 {
			return fmt.Errorf("kube: provider endpoint %s port %d", e.CIDR, e.Port)
		}
		_, n, err := net.ParseCIDR(e.CIDR)
		if err != nil {
			return fmt.Errorf("kube: provider endpoint %q: %w", e.CIDR, err)
		}
		if ones, bits := n.Mask.Size(); ones != bits || n.String() != e.CIDR {
			return fmt.Errorf("kube: provider endpoint %q is not one host written canonically", e.CIDR)
		}
		if n.IP.IsPrivate() {
			if !containsEndpoint(d.priv, e.CIDR, e.Port) {
				return fmt.Errorf("kube: provider endpoint %s:%d is private and not in the private provider list", e.CIDR, e.Port)
			}
			continue
		}
		if err := externalCIDR(e.CIDR); err != nil {
			return fmt.Errorf("kube: provider endpoint %s: %w", e.CIDR, err)
		}
	}
	return nil
}

func containsEndpoint(list []Endpoint, cidr string, port int32) bool {
	for _, e := range list {
		if e.CIDR == cidr && e.Port == port {
			return true
		}
	}
	return false
}

// provisionRepoWorkspace makes the session's repository workspace claim when
// it is absent (IMM-3041). A resume finds it and mounts it as it is.
//
// The workspace never fails a launch: when the claim cannot be made (admission
// has not been told about the claim shape yet, the quota is spent, the
// provisioner cannot make one) it is logged and the pod starts without it, and
// the harness reports each repository as failed because /repos is not
// mounted. The one refusal is a session deleted while the launch was under
// way: the claim just made is deleted again (the delete's own sweep may have
// run before it existed) and the launch stops.
func (d *Driver) provisionRepoWorkspace(ctx context.Context, spec runtime.Spec) (mounted bool, err error) {
	if spec.RepoWorkspace == nil {
		return false, nil
	}
	p, ok := d.vols.(volumes.SessionRepoProvisioner)
	if !ok {
		d.log.Warn("kube: the volume provisioner cannot make repository workspaces; launching without one", zap.String("session", spec.SessionID))
		return false, nil
	}
	if _, perr := p.ProvisionSessionRepos(ctx, spec.ProjectID, spec.SessionID, volumes.SessionRepos{Size: spec.RepoWorkspace.Size, Class: spec.RepoWorkspace.Class}); perr != nil {
		d.log.Warn("kube: the session's repository workspace could not be made; launching without one",
			zap.String("session", spec.SessionID), zap.String("project", spec.ProjectID), zap.Error(perr))
		if spec.RepoWorkspace.Result != nil {
			spec.RepoWorkspace.Result(false, perr)
		}
		return false, nil
	}
	if w := spec.RepoWorkspace.StillWanted; w != nil && !w(ctx) {
		if rerr := p.RemoveSessionRepos(context.WithoutCancel(ctx), []string{spec.SessionID}); rerr != nil {
			d.log.Warn("kube: delete the repository workspace of a session deleted during launch failed",
				zap.String("claim", volumes.SessionReposClaim(spec.SessionID)), zap.Error(rerr))
		}
		return false, errors.New("kube: the session was deleted while it was launching")
	}
	if spec.RepoWorkspace.Result != nil {
		spec.RepoWorkspace.Result(true, nil)
	}
	return true, nil
}

// Start implements runtime.RuntimeDriver: it re-provisions the project's
// claims, then creates the pod, its NetworkPolicy and its Secret, in that
// order. The pod cannot start its container until the Secret exists, so the
// NetworkPolicy is in place before the harness runs. On a failure it deletes
// what it made. Cancelling ctx stops the harness, as with the local driver.
func (d *Driver) Start(ctx context.Context, launchID string, spec runtime.Spec, dial runtime.DialInfo) (runtime.Handle, error) {
	if spec.LaunchKind != "" {
		// A claude-login launch (IMM-2961) has a pod of its own: login.go.
		return d.startLogin(ctx, launchID, spec, dial)
	}
	if err := d.validate(launchID, spec); err != nil {
		return nil, err
	}
	if d.vols != nil && !spec.Scratch {
		if err := d.vols.Provision(ctx, spec.ProjectID); err != nil {
			return nil, fmt.Errorf("kube: provision project volumes: %w", err)
		}
		mounted, err := d.provisionRepoWorkspace(ctx, spec)
		if err != nil {
			return nil, err
		}
		if !mounted {
			spec.RepoWorkspace = nil
		}
	}
	// Every pod runs as its project's ServiceAccount (IMM-2763), which must
	// exist when the pod is admitted. Made here, not at project create, so a
	// project that predates this and one whose account was deleted both work.
	if err := d.EnsureServiceAccount(ctx, spec.ProjectID); err != nil {
		return nil, err
	}
	name := ObjectName(launchID)
	pod, err := d.client.CoreV1().Pods(d.ns).Create(ctx, d.Pod(launchID, spec, dial), metav1.CreateOptions{})
	if err != nil {
		if ctx.Err() != nil {
			// Cancelled mid-flight (a stop or a bound during the launch): the
			// API server may have made the pod before the answer was lost, so
			// reap it by name rather than leave a pod no one owns.
			d.deleteAll(context.WithoutCancel(ctx), name)
		}
		if apierrors.IsForbidden(err) && strings.Contains(err.Error(), "exceeded quota") {
			// A quota refusal passes when a pod ends (IMM-2438): marked, so
			// the caller waits and retries; the message is the API's own.
			err = quotaRefusal{err}
		}
		return nil, fmt.Errorf("kube: create pod %s: %w", name, err)
	}
	owner := ownerRef(pod)
	np := d.NetworkPolicy(launchID, spec)
	np.OwnerReferences = []metav1.OwnerReference{owner}
	if _, err := d.client.NetworkingV1().NetworkPolicies(d.ns).Create(ctx, np, metav1.CreateOptions{}); err != nil {
		d.deleteAll(context.WithoutCancel(ctx), name)
		return nil, fmt.Errorf("kube: create network policy %s: %w", name, err)
	}
	sec := d.Secret(launchID, spec, dial)
	sec.OwnerReferences = []metav1.OwnerReference{owner}
	if _, err := d.client.CoreV1().Secrets(d.ns).Create(ctx, sec, metav1.CreateOptions{}); err != nil {
		d.deleteAll(context.WithoutCancel(ctx), name)
		// The API error names the Secret, never its data.
		return nil, fmt.Errorf("kube: create secret %s: %w", name, err)
	}
	return d.handle(ctx, launchID, name), nil
}

// handle watches the started pod name and stops it when ctx ends.
func (d *Driver) handle(ctx context.Context, launchID, name string) *Handle {
	return d.handleOwning(ctx, launchID, name, "")
}

// handleOwning is handle for the pod of uid (empty: whichever pod has the
// name).
func (d *Driver) handleOwning(ctx context.Context, launchID, name string, uid types.UID) *Handle {
	h := &Handle{d: d, name: name, uid: uid, exited: make(chan error, 1), done: make(chan struct{}), stopCh: make(chan struct{})}
	go h.watch()
	go func() {
		select {
		case <-ctx.Done():
			_ = h.Stop(context.Background())
		case <-h.done:
		}
	}()
	d.log.Info("kube: harness pod created", zap.String("launch", launchID), zap.String("pod", name), zap.String("namespace", d.ns))
	return h
}

// CheckPolicyAccess asks the API server, with a SelfSubjectAccessReview per
// verb, whether this identity may get and update NetworkPolicies in the
// agents namespace (UpdatePolicy reads before it replaces), and records the
// answer for PolicyUpdatesEnabled (IMM-2771). It is run once at startup, so
// the answer is the RBAC's and never a guess from a failed update: a
// Forbidden from an Update can also be admission refusing a bad policy, and
// must not read as "unsupported". A review that cannot be made is an error and
// leaves updates off. It returns the verbs that were denied.
func (d *Driver) CheckPolicyAccess(ctx context.Context) (denied []string, err error) {
	d.policyUpdates.Store(false)
	for _, verb := range []string{"get", "update"} {
		rev := &authzv1.SelfSubjectAccessReview{Spec: authzv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authzv1.ResourceAttributes{Namespace: d.ns, Verb: verb, Group: "networking.k8s.io", Resource: "networkpolicies"},
		}}
		got, err := d.client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, rev, metav1.CreateOptions{})
		if err != nil {
			return nil, fmt.Errorf("kube: check %s on networkpolicies: %w", verb, err)
		}
		if !got.Status.Allowed {
			denied = append(denied, verb)
		}
	}
	if len(denied) == 0 {
		d.policyUpdates.Store(true)
	}
	return denied, nil
}

// PolicyUpdatesEnabled reports whether CheckPolicyAccess found the API
// allowed to get and update NetworkPolicies. The hub reads it before it hands
// the driver an update.
func (d *Driver) PolicyUpdatesEnabled() bool { return d.policyUpdates.Load() }

// UpdatePolicy implements runtime.PolicyUpdater (IMM-2771): it replaces the
// launch's NetworkPolicy rules with those spec gives, in place. The rules are
// built by NetworkPolicy, the builder Start uses, after the same egress checks
// (validateLaunchEgress, validateServiceEgress), so an update carries the
// same floor and the same bounds as a launch and is never wider than one.
// Only the policy's spec is replaced: its name, labels, annotation and owner
// reference stay as Start made them, so the policy still goes with its pod.
// A policy that does not exist (the pod's launch ended) is an error. On any
// error the existing policy is untouched.
func (d *Driver) UpdatePolicy(ctx context.Context, launchID string, spec runtime.Spec) error {
	if launchID == "" {
		return errors.New("kube: empty launch id")
	}
	if spec.LaunchKind != "" {
		// A login launch's policy is fixed (login.go).
		return fmt.Errorf("kube: a %s launch has no policy to update", spec.LaunchKind)
	}
	if !volumes.ValidProjectID(spec.ProjectID) {
		return errors.New("kube: project id is not a canonical lowercase uuid")
	}
	if err := d.validateLaunchEgress(spec.ProviderEgress); err != nil {
		return err
	}
	if err := d.validateServiceEgress(spec.ServiceEgress); err != nil {
		return err
	}
	name := ObjectName(launchID)
	want := d.NetworkPolicy(launchID, spec)
	api := d.client.NetworkingV1().NetworkPolicies(d.ns)
	have, err := api.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("kube: network policy %s: %w", name, runtime.ErrHarnessGone)
	}
	if err != nil {
		return fmt.Errorf("kube: read network policy %s: %w", name, err)
	}
	// A policy for another launch or project must never be rewritten.
	if have.Annotations[LaunchIDAnnotation] != launchID || have.Labels[ProjectLabel] != spec.ProjectID {
		return fmt.Errorf("kube: network policy %s is not this launch's", name)
	}
	have.Spec = want.Spec
	if _, err := api.Update(ctx, have, metav1.UpdateOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("kube: network policy %s: %w", name, runtime.ErrHarnessGone)
		}
		return fmt.Errorf("kube: update network policy %s: %w", name, err)
	}
	return nil
}

func ownerRef(pod *corev1.Pod) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID}
}

func (d *Driver) labels(launchID, projectID string) map[string]string {
	return map[string]string{
		PartOfLabel:    PartOfValue,
		ComponentLabel: ComponentValue,
		LaunchLabel:    strings.TrimPrefix(ObjectName(launchID), "harness-"),
		ProjectLabel:   projectID,
	}
}

// podMeta is meta for a pod: it adds the type and env labels (IMM-3203).
func (d *Driver) podMeta(launchID, projectID string) metav1.ObjectMeta {
	m := d.meta(launchID, projectID)
	d.markAgent(m.Labels)
	return m
}

// markAgent adds huddle-go/type=agent, and huddle-go/env when configured.
func (d *Driver) markAgent(l map[string]string) {
	l[TypeLabel] = TypeAgent
	d.markEnv(l)
}

// markEnv adds huddle-go/env when configured.
func (d *Driver) markEnv(l map[string]string) {
	if d.env != "" {
		l[EnvLabel] = d.env
	}
}

func (d *Driver) meta(launchID, projectID string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:        ObjectName(launchID),
		Namespace:   d.ns,
		Labels:      d.labels(launchID, projectID),
		Annotations: map[string]string{LaunchIDAnnotation: launchID},
	}
}

func ptr[T any](v T) *T { return &v }

// Pod builds the launch's pod. Exported so its tests can assert every
// security field.
func (d *Driver) Pod(launchID string, spec runtime.Spec, dial runtime.DialInfo) *corev1.Pod {
	if spec.LaunchKind == runtime.LaunchKindClaudeLogin && spec.Login != nil {
		return d.loginPod(launchID, spec, dial)
	}
	name := ObjectName(launchID)
	tmp := resource.MustParse(TmpSize)
	files := corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: volumes.FilesClaim(spec.ProjectID)}}
	sessions := corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: volumes.SessionsClaim(spec.ProjectID)}}
	if spec.Scratch {
		fs, ss := resource.MustParse(ScratchFilesSize), resource.MustParse(ScratchSessionsSize)
		files = corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &fs}}
		sessions = corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &ss}}
	}
	meta := d.podMeta(launchID, spec.ProjectID)
	if spec.SessionID != "" {
		meta.Labels[SessionLabel] = spec.SessionID
	}
	if spec.SubscriptionID != "" {
		// The label admission keys the auth claim's mount on (IMM-2965):
		// claude-auth-<uuid> only under huddle-go/subscription=<uuid>.
		meta.Labels[LoginLabel] = spec.SubscriptionID
	}
	pod := &corev1.Pod{
		ObjectMeta: meta,
		Spec: corev1.PodSpec{
			Affinity:                      d.affinity.DeepCopy(),
			RestartPolicy:                 corev1.RestartPolicyNever,
			AutomountServiceAccountToken:  ptr(false),
			EnableServiceLinks:            ptr(false),
			TerminationGracePeriodSeconds: ptr(gracePeriod),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: ptr(true),
				RunAsUser:    ptr(UID),
				RunAsGroup:   ptr(UID),
				FSGroup:      ptr(UID),
				// Without this the kubelet recursively chowns the whole
				// project volume on every launch, which on a large project
				// outlasts DefaultStartDeadline. The broker and the Samba
				// shares write as 10001:10001 too, so the root check holds.
				FSGroupChangePolicy: ptr(corev1.FSGroupChangeOnRootMismatch),
				SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name:            ContainerName,
				Image:           spec.Image,
				ImagePullPolicy: corev1.PullIfNotPresent,
				WorkingDir:      WorkDir,
				EnvFrom:         []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}},
				// Explicit env wins over envFrom, and the Secret holds none
				// of these names anyway.
				Env: []corev1.EnvVar{
					{Name: "HUDDLE_HUB_ADDR", Value: dial.Addr},
					{Name: "HUDDLE_LAUNCH_ID", Value: launchID},
					{Name: "CLAUDE_CONFIG_DIR", Value: SessionsDir},
					{Name: "HOME", Value: HomeDir},
				},
				Resources: d.resourcesFor(spec.Resources),
				SecurityContext: &corev1.SecurityContext{
					RunAsNonRoot:             ptr(true),
					RunAsUser:                ptr(UID),
					RunAsGroup:               ptr(UID),
					Privileged:               ptr(false),
					AllowPrivilegeEscalation: ptr(false),
					ReadOnlyRootFilesystem:   ptr(true),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
					SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
				},
				VolumeMounts: []corev1.VolumeMount{
					{Name: "files", MountPath: WorkDir},
					{Name: "sessions", MountPath: SessionsDir},
					{Name: "tmp", MountPath: TmpDir},
				},
			}},
			Volumes: []corev1.Volume{
				{Name: "files", VolumeSource: files},
				{Name: "sessions", VolumeSource: sessions},
				{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &tmp}}},
			},
		},
	}
	if spec.SubscriptionID != "" {
		// A session on a Claude subscription (IMM-2958): the subscription's
		// auth volume is the CLI's secure storage, read and refreshed by the
		// CLI itself as the same uid that wrote it (the login pod's). Set here,
		// not through spec.Env, because the name is reserved.
		c := &pod.Spec.Containers[0]
		c.Env = append(c.Env, corev1.EnvVar{Name: "CLAUDE_SECURESTORAGE_CONFIG_DIR", Value: runtime.AuthMountPath})
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: "auth", MountPath: runtime.AuthMountPath})
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: "auth", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: volumes.ClaudeAuthVolumeName(spec.SubscriptionID)}}})
	}
	for _, m := range spec.Mounts {
		// Validated by validateMounts. The pod volume is prefixed so a name
		// such as "files" cannot collide with the pod's own volumes.
		c := &pod.Spec.Containers[0]
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: MountVolumePrefix + m.Name, MountPath: m.Path, ReadOnly: m.ReadOnly})
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: MountVolumePrefix + m.Name, VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: m.ClaimName, ReadOnly: m.ReadOnly}}})
	}
	if spec.RepoWorkspace != nil {
		// Validated by validateRepoWorkspace: the claim is the session's own.
		c := &pod.Spec.Containers[0]
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: RepoWorkspaceVolume, MountPath: volumes.SessionReposPath})
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: RepoWorkspaceVolume, VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: volumes.SessionReposClaim(spec.SessionID)}}})
	}
	if spec.HarnessCLIImage != "" {
		injectHarness(pod, spec.HarnessCLIImage)
	}
	// Every pod runs as its project's ServiceAccount with the driver's own
	// token volume (IMM-2763). The account holds no permission until the owner
	// binds a role to it.
	kubeAccessPod(pod, spec.ProjectID)
	return pod
}

// harnessInitResources are the init container's fixed requests and limits: it
// only copies files. The memory limit covers the page cache the copy fills,
// which the kernel charges to the container: at 128Mi the copy of the CLI
// image's /harness (about 209MB) was OOMKilled whenever writeback fell behind
// (IMM-3142), so every launch failed. The pod's quota charge is the larger of
// this and the agent container's limit, so raising it costs no quota.
func harnessInitResources() corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse(HarnessInitMemoryLimit)},
	}
}

// HarnessInitMemoryLimit is the harness-cli init container's memory limit.
const HarnessInitMemoryLimit = "512Mi"

// injectHarness turns pod, built for a stock launch, into an injected one
// (IMM-3087): the image runs as a toolbox. An init container runs the CLI
// image, digest-pinned, and copies its /harness into an emptyDir; the agent
// container mounts that read-only at /harness and starts the harness from it.
// Both containers keep the pod's security contexts (uid 10001, read-only root
// filesystem, no capabilities); the init container gets no Secret and no
// project volume.
func injectHarness(pod *corev1.Pod, cliImage string) {
	size := resource.MustParse(HarnessVolumeSize)
	c := &pod.Spec.Containers[0]
	pod.Spec.InitContainers = append(pod.Spec.InitContainers, corev1.Container{
		Name:            HarnessCLIContainerName,
		Image:           cliImage,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         append([]string(nil), harnessCopyCommand...),
		Resources:       harnessInitResources(),
		SecurityContext: c.SecurityContext.DeepCopy(),
		VolumeMounts:    []corev1.VolumeMount{{Name: HarnessVolume, MountPath: harnessCopyDir}},
	})
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: HarnessVolume, VolumeSource: corev1.VolumeSource{
		EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &size}}})
	c.Command = append([]string(nil), HarnessCommand...)
	c.Env = append(c.Env,
		corev1.EnvVar{Name: HarnessCLIEnv, Value: HarnessCLIPath},
		corev1.EnvVar{Name: "NODE_ENV", Value: "production"},
	)
	c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: HarnessVolume, MountPath: HarnessDir, ReadOnly: true})
}

// Secret builds the launch's Secret: spec.Env minus the reserved names,
// plus HUDDLE_HUB_TOKEN.
func (d *Driver) Secret(launchID string, spec runtime.Spec, dial runtime.DialInfo) *corev1.Secret {
	if spec.LaunchKind == runtime.LaunchKindClaudeLogin && spec.Login != nil {
		return d.loginSecret(launchID, spec, dial)
	}
	data := make(map[string][]byte, len(spec.Env)+1)
	for k, v := range spec.Env {
		if !reserved[k] && !(spec.SubscriptionID != "" && runtime.SubscriptionEnvWithheld(k)) {
			data[k] = []byte(v)
		}
	}
	data["HUDDLE_HUB_TOKEN"] = []byte(dial.Token)
	return &corev1.Secret{
		ObjectMeta: d.meta(launchID, spec.ProjectID),
		Type:       corev1.SecretTypeOpaque,
		Immutable:  ptr(true),
		Data:       data,
	}
}

// NetworkPolicy builds the launch's policy: no ingress, and egress only to
// cluster DNS, the hub, the provider endpoints, the private providers and
// the project's in-cluster Services.
func (d *Driver) NetworkPolicy(launchID string, spec runtime.Spec) *networkingv1.NetworkPolicy {
	if spec.LaunchKind == runtime.LaunchKindClaudeLogin && spec.Login != nil {
		return d.loginNetworkPolicy(launchID, spec)
	}
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(p corev1.Protocol, n int32) networkingv1.NetworkPolicyPort {
		return networkingv1.NetworkPolicyPort{Protocol: &p, Port: ptr(intstr.FromInt32(n))}
	}
	egress := []networkingv1.NetworkPolicyEgressRule{
		{
			To: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}},
			}},
			Ports: []networkingv1.NetworkPolicyPort{port(udp, 53), port(tcp, 53)},
		},
		{
			To: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": d.hub.Namespace}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: copyMap(d.hub.PodLabels)},
			}},
			Ports: []networkingv1.NetworkPolicyPort{port(tcp, d.hub.Port)},
		},
	}
	for _, e := range d.providers {
		egress = append(egress, networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: e.CIDR}}},
			Ports: []networkingv1.NetworkPolicyPort{port(tcp, e.Port)},
		})
	}
	for _, e := range d.priv {
		egress = append(egress, networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: e.CIDR}}},
			Ports: []networkingv1.NetworkPolicyPort{port(tcp, e.Port)},
		})
	}
	// The launch's own provider addresses (IMM-2260), besides the
	// operator's; one the operator lists already is not repeated.
	for _, e := range spec.ProviderEgress {
		if containsEndpoint(d.providers, e.CIDR, e.Port) || containsEndpoint(d.priv, e.CIDR, e.Port) {
			continue
		}
		egress = append(egress, networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: e.CIDR}}},
			Ports: []networkingv1.NetworkPolicyPort{port(tcp, e.Port)},
		})
	}
	// The kube-apiserver (IMM-2763): the one configured endpoint, on its port,
	// for every launch. Left out when none is configured.
	if d.apiserver != (Endpoint{}) {
		egress = append(egress, networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: d.apiserver.CIDR}}},
			Ports: []networkingv1.NetworkPolicyPort{port(tcp, d.apiserver.Port)},
		})
	}
	// The project's in-cluster Services (IMM-2464): one rule each, the
	// pods by selector in their namespace named exactly, on the target
	// port. The ClusterIP never appears: under Cilium it matches nothing.
	for _, e := range spec.ServiceEgress {
		nsLabel := "kubernetes.io/metadata.name"
		switch {
		case e.CIDR != "":
			// A custom CIDR (IMM-2762): an ipBlock less the floor blocks it
			// contains. No port list means every port (and, with no protocol,
			// every protocol).
			rule := networkingv1.NetworkPolicyEgressRule{
				To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: e.CIDR, Except: slices.Clone(e.Except)}}},
			}
			proto := corev1.ProtocolTCP
			if e.Protocol == "udp" {
				proto = corev1.ProtocolUDP
			}
			switch {
			case len(e.Ports) > 0:
				for _, n := range e.Ports {
					rule.Ports = append(rule.Ports, port(proto, n))
				}
			case e.Protocol != "":
				rule.Ports = []networkingv1.NetworkPolicyPort{{Protocol: &proto}}
			}
			egress = append(egress, rule)
		case e.Cluster:
			// The whole network (IMM-3114, ADR 0002 3.1 amended 2026-12-08):
			// one rule with no `to` and no `ports`, which NetworkPolicy
			// defines as every destination on every port. Cilium turns a rule
			// with no peers into a wildcard that matches every identity,
			// reserved ones (world, host, remote-node, kube-apiserver)
			// included, so it is not a namespace selector's "pods only".
			// Admission admits exactly this empty rule.
			egress = append(egress, networkingv1.NetworkPolicyEgressRule{})
		case e.Whole:
			// Every pod in the namespace on every port (IMM-2761).
			egress = append(egress, networkingv1.NetworkPolicyEgressRule{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{nsLabel: e.Namespace}},
				}},
			})
		default:
			egress = append(egress, networkingv1.NetworkPolicyEgressRule{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{nsLabel: e.Namespace}},
					PodSelector:       &metav1.LabelSelector{MatchLabels: copyMap(e.Selector)},
				}},
				Ports: []networkingv1.NetworkPolicyPort{port(tcp, e.Port)},
			})
		}
	}
	// The project's internet egress (IMM-2486): every IPv4 address less
	// the private, loopback, link-local, CGNAT, multicast, reserved and
	// cluster blocks, on TCP 80 and 443; no IPv6. Admission admits
	// exactly this shape. Under Cilium an ipBlock never matches a pod or a
	// node anyway (policy-cidr-match-mode unset); the excepts are what keep
	// the LAN, the Service range and anything the cluster does not manage
	// out.
	if spec.InternetEgress {
		egress = append(egress, InternetRules()...)
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: d.meta(launchID, spec.ProjectID),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{
				LaunchLabel: strings.TrimPrefix(ObjectName(launchID), "harness-"),
			}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Egress:      egress,
		},
	}
}

// InternetRules are the egress rules a launch with internet egress gets
// (IMM-2486): one, an ipBlock of 0.0.0.0/0 with egress.InternetExceptV4 as
// its except list, on TCP 80 then 443. No ::/0 rule: IPv6 internet egress
// is deliberately not offered (egress/internet.go), and admission refuses
// one.
func InternetRules() []networkingv1.NetworkPolicyEgressRule {
	tcp := corev1.ProtocolTCP
	var ports []networkingv1.NetworkPolicyPort
	for _, n := range egress.InternetPorts() {
		ports = append(ports, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: ptr(intstr.FromInt32(n))})
	}
	return []networkingv1.NetworkPolicyEgressRule{{
		To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: egress.InternetCIDRV4, Except: egress.InternetExceptV4()}}},
		Ports: ports,
	}}
}

func copyMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// deleteAll deletes a launch's pod, NetworkPolicy and Secret, ignoring any
// already gone, and returns every other failure. Each call gets its own
// CallTimeout under ctx, so one hung call cannot starve the others.
func (d *Driver) deleteAll(ctx context.Context, name string) error {
	var errs []error
	call := func(f func(context.Context) error) error {
		c, cancel := context.WithTimeout(ctx, d.timeout)
		defer cancel()
		return f(c)
	}
	opts := metav1.DeleteOptions{GracePeriodSeconds: ptr(gracePeriod)}
	if err := call(func(c context.Context) error { return d.client.CoreV1().Pods(d.ns).Delete(c, name, opts) }); err != nil && !apierrors.IsNotFound(err) {
		errs = append(errs, fmt.Errorf("delete pod %s: %w", name, err))
	}
	if err := call(func(c context.Context) error {
		return d.client.NetworkingV1().NetworkPolicies(d.ns).Delete(c, name, metav1.DeleteOptions{})
	}); err != nil && !apierrors.IsNotFound(err) {
		errs = append(errs, fmt.Errorf("delete network policy %s: %w", name, err))
	}
	if err := call(func(c context.Context) error {
		return d.client.CoreV1().Secrets(d.ns).Delete(c, name, metav1.DeleteOptions{})
	}); err != nil && !apierrors.IsNotFound(err) {
		errs = append(errs, fmt.Errorf("delete secret %s: %w", name, err))
	}
	return errors.Join(errs...)
}

// Cleanup implements runtime.Cleaner: it deletes every harness pod in the
// namespace, by label, with the Secret and NetworkPolicy of the same name.
// It lists pods only: a Secret or NetworkPolicy whose pod is already gone
// is removed by the garbage collector through its owner reference, so the
// driver needs no list rights on Secrets. The hub calls it at startup, when
// no launch of this process exists yet.
func (d *Driver) Cleanup(ctx context.Context) error {
	pods, err := d.client.CoreV1().Pods(d.ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return fmt.Errorf("kube: list pods: %w", err)
	}
	var errs []error
	for _, p := range pods.Items {
		if err := d.deleteAll(ctx, p.Name); err != nil {
			errs = append(errs, err)
		}
	}
	if len(pods.Items) > 0 {
		d.log.Info("kube: removed leftover harnesses", zap.Int("pods", len(pods.Items)))
	}
	return errors.Join(errs...)
}

// LiveHarnesses implements runtime.HarnessLister: it names the harness
// pods in the namespace labelled with sessionID whose phase is not
// Succeeded or Failed, whichever process created them. A pod being deleted
// (Terminating) still counts, since its container may still run. It lists
// pods only, which Cleanup already may.
func (d *Driver) LiveHarnesses(ctx context.Context, sessionID string) ([]string, error) {
	if !volumes.ValidProjectID(sessionID) {
		return nil, errors.New("kube: session id is not a canonical lowercase uuid")
	}
	c, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	pods, err := d.client.CoreV1().Pods(d.ns).List(c, metav1.ListOptions{LabelSelector: selector + "," + SessionLabel + "=" + sessionID})
	if err != nil {
		return nil, fmt.Errorf("kube: list pods: %w", err)
	}
	var names []string
	for _, p := range pods.Items {
		if p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
			names = append(names, p.Name)
		}
	}
	return names, nil
}

// LiveHarnessSessions implements runtime.SessionHarnessLister: one list of
// the namespace's harness pods that carry a session label, grouped by
// session, with the same rule as LiveHarnesses (not Succeeded or Failed; a
// Terminating pod counts).
func (d *Driver) LiveHarnessSessions(ctx context.Context) (map[string][]string, error) {
	c, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	pods, err := d.client.CoreV1().Pods(d.ns).List(c, metav1.ListOptions{LabelSelector: selector + "," + SessionLabel})
	if err != nil {
		return nil, fmt.Errorf("kube: list pods: %w", err)
	}
	out := map[string][]string{}
	for _, p := range pods.Items {
		sid := p.Labels[SessionLabel]
		if sid == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		out[sid] = append(out[sid], p.Name)
	}
	return out, nil
}

// Status is a harness pod's phase and, once it has terminated, why.
type Status struct {
	Phase  corev1.PodPhase
	Reason string
	// Infra is true when the cluster, not the agent, ended the pod
	// (IMM-3202): evicted, OOMKilled, exit 137, or a node that was lost.
	Infra bool
}

// Handle is one harness pod.
type Handle struct {
	d    *Driver
	name string
	// uid, set for a login handle (IMM-2961), is the pod this handle owns.
	// Login pods share one name per subscription, so a later login's pod
	// can take the name: a pod with another uid reads as this one gone, and
	// the handle deletes only objects of its uid or owned by it.
	uid    types.UID
	exited chan error
	done   chan struct{}
	stopCh chan struct{}

	stopOnce sync.Once
	// stopDeleted is set once a Stop's delete has returned, whatever it
	// returned; from then on the watch deletes a pod that is still not being
	// deleted again (IMM-2129).
	stopDeleted atomic.Bool
}

// Name is the pod's name.
func (h *Handle) Name() string { return h.name }

// Exited implements runtime.Handle: nil when the pod succeeded, an error
// when it failed, was stopped or disappeared. It yields once and closes.
func (h *Handle) Exited() <-chan error { return h.exited }

// Status reads the pod's phase. A pod that is gone reads Phase "" and
// Reason "deleted".
func (h *Handle) Status(ctx context.Context) (Status, error) {
	pod, err := h.get(ctx)
	if err != nil {
		return Status{}, err
	}
	return statusOf(pod), nil
}

// get reads the pod; a pod that is gone is nil with no error.
func (h *Handle) get(ctx context.Context) (*corev1.Pod, error) {
	pod, err := h.d.client.CoreV1().Pods(h.d.ns).Get(ctx, h.name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err == nil && h.uid != "" && pod.UID != h.uid {
		// Another login's pod under the same name: this one is gone.
		return nil, nil
	}
	return pod, err
}

// deleteOwn deletes the handle's objects: by name, or for a login handle
// only the pod of its uid and the Secret and NetworkPolicy that pod owns.
func (h *Handle) deleteOwn(ctx context.Context) error {
	if h.uid == "" {
		return h.d.deleteAll(ctx, h.name)
	}
	return h.d.deleteOwned(ctx, h.name, h.uid)
}

// deleteOwned deletes the pod name if its uid is uid, and the Secret and
// NetworkPolicy name if that pod owns them, each with a uid precondition so
// an object that changed in between is left alone.
func (d *Driver) deleteOwned(ctx context.Context, name string, uid types.UID) error {
	call := func(f func(context.Context) error) error {
		c, cancel := context.WithTimeout(ctx, d.timeout)
		defer cancel()
		err := f(c)
		if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
			return nil
		}
		return err
	}
	owned := func(refs []metav1.OwnerReference) bool {
		for _, r := range refs {
			if r.UID == uid {
				return true
			}
		}
		return false
	}
	var errs []error
	if err := call(func(c context.Context) error {
		p, err := d.client.CoreV1().Pods(d.ns).Get(c, name, metav1.GetOptions{})
		if err != nil || p.UID != uid {
			return err
		}
		return d.client.CoreV1().Pods(d.ns).Delete(c, name, metav1.DeleteOptions{GracePeriodSeconds: ptr(gracePeriod), Preconditions: &metav1.Preconditions{UID: &uid}})
	}); err != nil {
		errs = append(errs, fmt.Errorf("delete pod %s: %w", name, err))
	}
	if err := call(func(c context.Context) error {
		np, err := d.client.NetworkingV1().NetworkPolicies(d.ns).Get(c, name, metav1.GetOptions{})
		if err != nil || !owned(np.OwnerReferences) {
			return err
		}
		return d.client.NetworkingV1().NetworkPolicies(d.ns).Delete(c, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &np.UID}})
	}); err != nil {
		errs = append(errs, fmt.Errorf("delete network policy %s: %w", name, err))
	}
	if err := call(func(c context.Context) error {
		sec, err := d.client.CoreV1().Secrets(d.ns).Get(c, name, metav1.GetOptions{})
		if err != nil || !owned(sec.OwnerReferences) {
			return err
		}
		return d.client.CoreV1().Secrets(d.ns).Delete(c, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &sec.UID}})
	}); err != nil {
		errs = append(errs, fmt.Errorf("delete secret %s: %w", name, err))
	}
	return errors.Join(errs...)
}

func statusOf(pod *corev1.Pod) Status {
	if pod == nil {
		return Status{Reason: "deleted"}
	}
	st := Status{Phase: pod.Status.Phase, Reason: terminatedReason(pod), Infra: infraKilled(pod)}
	if r := pod.Status.Reason; st.Infra && r != "" && !strings.Contains(st.Reason, r) {
		// An eviction's containers read "Error exit 137": name the eviction.
		st.Reason = r + ": " + st.Reason
	}
	return st
}

// infraKilled reports whether a pod that has ended was ended by the cluster
// (IMM-3202): the pod's own reason is Evicted, NodeLost or a node shutdown
// (an eviction's containers usually read "Error exit 137", so the pod's
// reason is the only place that names it), or the agent container was
// OOMKilled or SIGKILLed (exit 137). A harness that exits on its own with any
// other status is a crash, and an init container's death is a launch failure.
// A stop Huddle asked for is told apart by the caller (ErrStopped).
func infraKilled(pod *corev1.Pod) bool {
	switch pod.Status.Reason {
	case "Evicted", "NodeLost", "Shutdown", "NodeShutdown":
		return true
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if t := cs.State.Terminated; t != nil {
			return t.Reason == "OOMKilled" || t.ExitCode == 137
		}
	}
	return false
}

// pendingReason says why a pod is not Running yet: an image that will not
// pull, a claim that is missing or unbound, no node that fits, or a
// container that cannot be created (its Secret missing, say).
func pendingReason(pod *corev1.Pod) string {
	join := func(kind, reason, msg string) string {
		s := kind
		for _, p := range []string{reason, msg} {
			if p = strings.TrimSpace(p); p != "" {
				s += ": " + p
			}
		}
		return s
	}
	for _, cs := range pod.Status.ContainerStatuses {
		w := cs.State.Waiting
		if w == nil || w.Reason == "" || w.Reason == "ContainerCreating" {
			continue
		}
		switch w.Reason {
		case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull":
			return join("image pull", w.Reason, w.Message)
		}
		return join("container waiting", w.Reason, w.Message)
	}
	for _, c := range pod.Status.Conditions {
		if c.Type != corev1.PodScheduled || c.Status != corev1.ConditionFalse {
			continue
		}
		if strings.Contains(strings.ToLower(c.Message), "persistentvolumeclaim") {
			return join("unbound claim", c.Reason, c.Message)
		}
		return join("unschedulable", c.Reason, c.Message)
	}
	return join("pending", string(pod.Status.Phase), pod.Status.Message)
}

// terminatedReason names why a pod ended: the agent container's termination,
// else a failed init container's (IMM-3142: an OOMKilled harness-cli left the
// agent container waiting, so the reason used to be empty), else the pod's.
func terminatedReason(pod *corev1.Pod) string {
	for _, cs := range pod.Status.ContainerStatuses {
		if t := cs.State.Terminated; t != nil {
			return t.Reason + " exit " + strconv.Itoa(int(t.ExitCode))
		}
	}
	for _, cs := range pod.Status.InitContainerStatuses {
		if t := cs.State.Terminated; t != nil && t.ExitCode != 0 {
			return "init " + cs.Name + ": " + t.Reason + " exit " + strconv.Itoa(int(t.ExitCode))
		}
	}
	return pod.Status.Reason
}

// ErrStopped is the exit status of a harness ended by Stop.
var ErrStopped = errors.New("kube: harness stopped")

// exitOf maps a pod status to its exit status; terminal is false while the
// pod may still run.
func exitOf(st Status) (exit error, terminal bool) {
	switch {
	case st.Phase == "" && st.Reason == "deleted":
		// Not one Stop asked for (the watch swaps that for ErrStopped): the
		// pod was deleted under the harness, by an eviction API call or an
		// operator (IMM-3202).
		return fmt.Errorf("%w: kube: harness pod deleted", runtime.ErrInfraKilled), true
	case st.Phase == corev1.PodSucceeded:
		return nil, true
	case st.Phase == corev1.PodFailed:
		if st.Infra {
			return fmt.Errorf("%w: kube: harness pod failed: %s", runtime.ErrInfraKilled, st.Reason), true
		}
		return fmt.Errorf("kube: harness pod failed: %s", st.Reason), true
	}
	return nil, false
}

// read is one bounded Get, for the status loop.
func (h *Handle) read() (*corev1.Pod, error) {
	ctx, cancel := context.WithTimeout(context.Background(), h.d.timeout)
	defer cancel()
	return h.get(ctx)
}

// watch polls the pod until it terminates or disappears, or until it has
// failed to reach Running within the start deadline, then deletes the
// launch's objects (so a token never outlives its harness) and reports.
// Every API call it makes has a CallTimeout.
func (h *Handle) watch() {
	t := time.NewTicker(h.d.poll)
	defer t.Stop()
	started := time.Now()
	running := false
	var exit error
	stop := h.stopCh
	for {
		pod, err := h.read()
		if err != nil {
			h.d.log.Warn("kube: read harness pod", zap.String("pod", h.name), zap.Error(err))
		} else if e, terminal := exitOf(statusOf(pod)); terminal {
			exit = e
			break
		} else if running = running || pod.Status.Phase == corev1.PodRunning; !running && stop != nil && time.Since(started) >= h.d.deadline {
			exit = fmt.Errorf("%w: not running after %s: %s", ErrStartDeadline, h.d.deadline, pendingReason(pod))
			h.d.log.Warn("kube: harness pod did not start", zap.String("pod", h.name), zap.Error(exit))
			break
		} else if stop == nil && h.stopDeleted.Load() && pod != nil && pod.DeletionTimestamp == nil {
			// Stopped, and Stop's delete has returned, but the pod is not
			// being deleted: that delete failed (IMM-2129). Delete again on
			// every poll until it takes, so a failed delete cannot leave an
			// orphan harness running.
			if err := h.deleteOwn(context.Background()); err != nil {
				h.d.log.Warn("kube: delete stopped harness again", zap.String("pod", h.name), zap.Error(err))
			}
		}
		select {
		case <-t.C:
		case <-stop:
			// Stop deleted the pod; read once now, then poll until it is
			// gone at the end of its grace period.
			stop = nil
		}
	}
	select {
	case <-h.stopCh:
		exit = ErrStopped
	default:
	}
	if err := h.deleteOwn(context.Background()); err != nil {
		h.d.log.Warn("kube: delete exited harness", zap.String("pod", h.name), zap.Error(err))
	}
	h.exited <- exit
	close(h.exited)
	close(h.done)
}

// Stop implements runtime.Handle: it deletes the pod, its Secret and its
// NetworkPolicy, then waits, up to ctx, for the pod to be gone. It is
// idempotent, and a Stop whose delete failed (the API was briefly
// unreachable) can be retried: each call deletes again.
func (h *Handle) Stop(ctx context.Context) error {
	select {
	case <-h.done:
		return nil
	default:
	}
	// Mark it stopped before deleting, so the watch never reads the
	// deletion as the harness vanishing on its own.
	h.stopOnce.Do(func() { close(h.stopCh) })
	err := h.deleteOwn(ctx)
	h.stopDeleted.Store(true)
	if err != nil {
		return err
	}
	select {
	case <-h.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ParseLabels parses "k=v,k=v" into a map, for configuration.
func ParseLabels(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("kube: label %q is not key=value", part)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

// ParseEndpoints parses "cidr:port,cidr:port" (the port after the last
// colon, so IPv6 works), for configuration.
func ParseEndpoints(s string) ([]Endpoint, error) {
	var out []Endpoint
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		i := strings.LastIndex(part, ":")
		if i < 0 {
			return nil, fmt.Errorf("kube: endpoint %q is not cidr:port", part)
		}
		p, err := strconv.ParseInt(part[i+1:], 10, 32)
		if err != nil || p <= 0 || p > 65535 {
			return nil, fmt.Errorf("kube: endpoint %q has no valid port", part)
		}
		cidr := part[:i]
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return nil, fmt.Errorf("kube: endpoint %q: %w", part, err)
		}
		out = append(out, Endpoint{CIDR: cidr, Port: int32(p)})
	}
	return out, nil
}
