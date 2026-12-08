// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Package runtime defines the interface between the hub and the thing that
// actually starts a harness (a local process, a Kubernetes pod). The hub owns
// the protocol and the state; a driver only owns the harness's lifecycle and
// hands the hub the dial information the harness needs to connect back.
package runtime

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/andrewmyhre/huddle/integrations"
)

// Spec describes one harness to start.
type Spec struct {
	// HarnessKind selects the harness, e.g. "claude-agent-sdk"; a driver
	// maps it to an image or command.
	HarnessKind string
	// Command is the argv to run; the local driver uses it, the k8s driver
	// ignores it.
	Command []string
	// Env is provider config, model and secrets. Never log its values.
	Env map[string]string
	// WorkDir is the project files directory for the local driver.
	WorkDir string
	// SessionDir is the SDK session directory for the local driver.
	SessionDir string
	// ProjectID is the project the harness works on, a canonical lowercase
	// uuid. The Kubernetes driver mounts that project's files and sessions
	// claims; the local driver ignores it.
	ProjectID string
	// Image is the container image to run. The Kubernetes driver requires
	// it and refuses one outside its configured repository; the local
	// driver ignores it.
	Image string
	// HarnessCLIImage, when set, is the harness CLI image to inject
	// (IMM-3087, epic IMM-3084): a digest-pinned catalog image holding the
	// harness under /harness. The Kubernetes driver then runs Image as a
	// toolbox, with an init container that copies /harness out of this image
	// into a read-only emptyDir the agent container mounts, and starts the
	// harness from there. Empty runs Image as it is, with the harness baked in.
	// The driver refuses one that is not a catalog image; the local driver
	// ignores it.
	HarnessCLIImage string
	// Scratch marks a launch with no project, such as a one-off harness run:
	// its workspace and sessions are throwaway. The Kubernetes driver
	// provisions no claims and mounts size-limited emptyDirs instead, still
	// requiring ProjectID (a scratch run passes its own uuid) for the project
	// label admission checks; the local driver uses temporary directories it
	// removes when the process exits, ignoring WorkDir.
	Scratch bool
	// SessionID is the session the harness runs, a canonical lowercase uuid,
	// or empty. A project session passes its id (IMM-2129). The
	// Kubernetes driver labels the pod with it, so the harnesses of one
	// session can be listed (HarnessLister); the local driver ignores it.
	SessionID string
	// ProviderEgress are the provider's own resolved addresses, one entry
	// per address (a /32 or /128 CIDR and a TCP port), which the
	// Kubernetes driver adds to the launch's NetworkPolicy besides its
	// operator-set endpoints (IMM-2260). Empty when per-launch egress is
	// off. The driver refuses a private address its own private list does
	// not name; the local driver ignores it.
	ProviderEgress []Endpoint
	// ServiceEgress are the in-cluster Service ports the project's egress
	// allow-list gives this launch (IMM-2464, ADR 0002 3.1), already
	// resolved: the Kubernetes driver adds one rule per entry, in one of
	// four shapes (ServiceEndpoint). Empty when the project allows none.
	// The driver refuses a floor namespace unless the rule is a floor grant
	// (ServiceEndpoint.Floor), the core always, an empty selector, a
	// whole-network rule that carries anything but its flag, and more
	// than its limit; the local driver ignores it.
	ServiceEgress []ServiceEndpoint
	// InternetEgress is the project's internet egress toggle (IMM-2486,
	// ADR 0002 section 10): when true the Kubernetes driver adds its
	// internet rule, every public IPv4 address (0.0.0.0/0 less the blocks
	// egress.InternetExceptV4 names) on TCP 80 and 443; IPv6 is not
	// offered. The local driver ignores it.
	InternetEgress bool
	// Resources are the image's own memory and CPU overrides (IMM-2619),
	// zero for the driver's defaults. The Kubernetes driver refuses ones
	// that fail Resources.Check; the local driver ignores them.
	Resources Resources
	// SubscriptionID, when set, runs the session on that Claude subscription
	// (IMM-2958): a canonical lowercase uuid. The Kubernetes driver mounts
	// the subscription's auth volume (claude-auth-<id>) at AuthMountPath,
	// labels the pod huddle-go/subscription=<id> (the label admission keys the
	// mount on), points CLAUDE_SECURESTORAGE_CONFIG_DIR there and drops every
	// variable that would take precedence over the login from the pod's
	// Secret (SubscriptionEnvWithheld). The local driver ignores it.
	SubscriptionID string
	// Mounts are extra volumes mounted into the session (IMM-3028), from an
	// integrations.SessionMounter. The Kubernetes driver mounts each at
	// /mnt/<name> and refuses a claim that is not the project's own or any
	// mount on a Scratch launch; the local driver ignores them.
	Mounts []integrations.Mount
	// RepoWorkspace, when set, gives the session its own repository workspace
	// (IMM-3041): a claim named for SessionID, made at the first launch and
	// kept across a resume and a restart, mounted at /repos. Size and Class
	// are used only when the claim is made. It needs SessionID, and a scratch
	// launch refuses it; the local driver ignores it.
	RepoWorkspace *RepoWorkspace
	// LaunchKind is what the launch runs: empty for an agent session, or
	// LaunchKindClaudeLogin for a login relay (IMM-2961), which has its own
	// pod shape and ignores the project fields above.
	LaunchKind string
	// Login is the claude-login launch's subscription; set exactly when
	// LaunchKind is LaunchKindClaudeLogin.
	Login *LoginSpec
}

// RepoWorkspace is the storage of a session's repository workspace. An empty
// Size is the driver's default (10Gi) and an empty Class the cluster's
// default class.
type RepoWorkspace struct {
	Size  string
	Class string
	// StillWanted, when set, is asked after the claim is made: false means the
	// session (or its project) was deleted while the launch was under way, and
	// the driver deletes the claim it just made and refuses the launch, so a
	// delete that raced the launch cannot leave a claim behind.
	StillWanted func(context.Context) bool
	// Result, when set, is told what the driver made of the claim (IMM-3136):
	// mounted true when the claim exists and is mounted (made now or found), or
	// false with the error that stopped it being made. The launch goes on
	// either way; the caller uses it to say why /repos is missing.
	Result func(mounted bool, err error)
}

// LaunchKindClaudeLogin is a login relay (IMM-2961): the harness image in its
// login mode, running Claude Code's own `claude auth login --claudeai` (or
// `auth logout`) against one subscription's auth volume, with no agent, no
// project and no provider credential. The Kubernetes driver mounts the volume
// at AuthMountPath, gives the CLI a throwaway config directory, caps the pod
// at LoginTimeout and runs at most one per subscription.
const LaunchKindClaudeLogin = "claude-login"

// The login actions a claude-login launch runs.
const (
	LoginActionLogin  = "login"
	LoginActionLogout = "logout"
)

// LoginTimeout caps a claude-login launch: the pod is ended (and deleted)
// after this, signed in or not.
const LoginTimeout = 10 * time.Minute

// AuthMountPath is where a launch mounts a subscription's auth volume, and
// what CLAUDE_SECURESTORAGE_CONFIG_DIR names (spike IMM-2962: the CLI keeps
// .credentials.json and its refresh locks there).
const AuthMountPath = "/huddle/auth/claude"

// SubscriptionEnvWithheld reports whether an env name must never reach a
// session running on a subscription (IMM-2958): each would take precedence over
// the login, or send the CLI somewhere else entirely, and the rule is no
// fallback to an API key, ever. By pattern, so a variable a later CLI adds in
// these families is caught too: ANTHROPIC_*, CLAUDE_CODE_USE_* (Bedrock,
// Vertex, Foundry and whatever follows), CLAUDE_CODE_SKIP_*_AUTH,
// CLAUDE_CODE_OAUTH_* (the token and its refresh variants) and
// AWS_BEARER_TOKEN_BEDROCK. CLAUDE_SECURESTORAGE_CONFIG_DIR, the login's own
// store, matches none. The harness has the same list in
// harnesses/claude/src/subscription.ts; both read
// harness/runtime/testdata/subscription-env.json in their tests.
func SubscriptionEnvWithheld(name string) bool {
	switch {
	case strings.HasPrefix(name, "ANTHROPIC_"),
		strings.HasPrefix(name, "CLAUDE_CODE_USE_"),
		strings.HasPrefix(name, "CLAUDE_CODE_OAUTH_"),
		strings.HasPrefix(name, "CLAUDE_CODE_SKIP_") && strings.HasSuffix(name, "_AUTH"),
		name == "AWS_BEARER_TOKEN_BEDROCK":
		return true
	}
	return false
}

// ErrLoginBusy is wrapped by Start for a claude-login launch while another
// login or logout of the same subscription is still running.
var ErrLoginBusy = errors.New("runtime: a sign-in for this subscription is already running")

// LoginSpec is a claude-login launch's subscription.
type LoginSpec struct {
	// SubscriptionID is the subscription, a canonical lowercase uuid.
	SubscriptionID string
	// AuthClaim is the subscription's auth volume claim,
	// claude-auth-<SubscriptionID> (volumes.ClaudeAuthVolumeName).
	AuthClaim string
	// Action is LoginActionLogin or LoginActionLogout.
	Action string
}

// ServiceEndpoint is one egress target of the project's allow-list, in one
// of four shapes:
//
//   - the pods Selector names in Namespace, on TCP Port, the backends' own
//     port (not the Service's);
//   - Whole (IMM-2761): every pod in Namespace on every port, with no
//     Selector and no Port;
//   - Cluster (IMM-2761, IMM-3114): the whole network, one egress rule
//     with no peers and no ports (allow all), with no Namespace, Selector,
//     Port, Except or Floor.
//   - CIDR (IMM-2762): an ipBlock of CIDR less Except, on Protocol and
//     Ports ("tcp", "udp" or empty for any; no Ports means every port),
//     with no Namespace, Selector, Port, Whole or Cluster. Except must hold
//     every floor block the CIDR strictly contains, and CIDR may not be
//     inside one (egress.CIDRFloor).
type ServiceEndpoint struct {
	Namespace string
	Selector  map[string]string
	Port      int32
	Whole     bool
	Cluster   bool
	Except    []string
	CIDR      string
	Protocol  string
	Ports     []int32
	// Floor marks a Service or whole-namespace rule as a floor grant
	// (IMM-2914): the global Admin granted the project this namespace of the
	// protected floor. The rule is built exactly as any other; the flag only
	// lets the driver accept a floor namespace that is not in the core, which
	// it refuses without it. The core (huddle-go*, proj-*, cilium-secrets,
	// common-secrets) is refused whatever the flag says.
	Floor bool
}

// Endpoint is one address and TCP port a harness may reach: CIDR is a
// single host written canonically (203.0.113.7/32).
type Endpoint struct {
	CIDR string
	Port int32
}

// DialInfo is what the harness needs to connect back to the hub; a driver
// passes it to the harness as HUDDLE_HUB_ADDR, HUDDLE_HUB_TOKEN and
// HUDDLE_LAUNCH_ID.
type DialInfo struct {
	// Addr is the hub's address to dial.
	Addr string
	// Token authenticates this one launch; bound to one launch id.
	Token string
}

// Handle is the lifecycle of one started harness.
type Handle interface {
	// Stop terminates the harness. It is idempotent.
	Stop(ctx context.Context) error
	// Exited closes when the harness process has terminated; the value is
	// its exit status.
	Exited() <-chan error
}

// RuntimeDriver starts and stops harnesses.
type RuntimeDriver interface {
	// Start launches one harness for launchID with the spec, giving it the
	// dial information. The returned handle owns the harness until Stop or
	// process exit.
	Start(ctx context.Context, launchID string, spec Spec, dial DialInfo) (Handle, error)
}

// Cleaner is implemented by a driver that can leave harnesses behind across
// a restart of the process that launched them (a Kubernetes pod outlives
// the API). Cleanup removes every harness the driver started that is still
// there; the hub calls it once at startup, before any Launch.
type Cleaner interface {
	Cleanup(ctx context.Context) error
}

// HarnessLister is implemented by a driver whose harnesses can outlive the
// launcher's view of them: a pod whose delete failed, one still
// Terminating, or one another process launched (an old API during a
// rollout). LiveHarnesses names the harnesses launched with
// Spec.SessionID sessionID that have not terminated, whoever launched them
// (for the Kubernetes driver, their pod names), so an operator can remove a
// stuck one.
type HarnessLister interface {
	LiveHarnesses(ctx context.Context, sessionID string) ([]string, error)
}

// SessionHarnessLister is implemented by a driver that can list every
// session's live harnesses in one call: LiveHarnessSessions maps each
// Spec.SessionID with a harness that has not terminated to those harnesses'
// names, as LiveHarnesses names one session's. A bulk delete of
// sessions (IMM-2449) asks it once rather than once per session.
type SessionHarnessLister interface {
	LiveHarnessSessions(ctx context.Context) (map[string][]string, error)
}

// PolicyUpdater is implemented by a driver that can change a started
// launch's network policy in place (IMM-2771; the Kubernetes driver replaces
// the launch's NetworkPolicy, which the cluster enforces at once). spec is the
// whole spec the launch would get now, built as a fresh launch's is: the
// driver checks it as Start does, so an update is never wider than a launch
// could be, and a refused one changes nothing. A driver without it has no
// network policy to change; its launches ignore egress.
type PolicyUpdater interface {
	UpdatePolicy(ctx context.Context, launchID string, spec Spec) error
}

// ErrPolicyUpdatesUnavailable is what a live network update answers when the
// driver cannot make one: it has no network policy to change, or it found at
// startup that it is not allowed to (kube.Driver.CheckPolicyAccess). It is
// never derived from a failed update: a refusal of an update can also be
// admission judging a bad policy.
var ErrPolicyUpdatesUnavailable = errors.New("runtime: live network policy updates are not available")

// ErrHarnessGone is wrapped by an UpdatePolicy whose launch no longer has its
// policy: the harness has ended.
var ErrHarnessGone = errors.New("runtime: the launch's network policy is gone")

// PolicyUpdatesChecker is implemented by a PolicyUpdater that can say whether
// it may update at all (checked once at startup). A PolicyUpdater without it
// is always taken to.
type PolicyUpdatesChecker interface {
	PolicyUpdatesEnabled() bool
}
