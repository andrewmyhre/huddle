package settings

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andrewmyhre/go-web-base/core/app"
	"github.com/andrewmyhre/huddle/roles"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// serveCmd builds core's command tree over huddle-go's roles and these
// settings, exactly as cmd/huddle-go does, and returns serve and the Set.
func serveCmd(t *testing.T) (*cobra.Command, *Set) {
	t.Helper()
	set := &Set{}
	root := app.NewRootCmd(app.Options{
		Name: "huddle-go", EnvPrefix: EnvPrefix, CookiePrefix: "huddle",
		Roles: roles.Roles(), Resources: roles.Resources(), Settings: set.Declare,
	})
	serve, _, err := root.Find([]string{"serve"})
	if err != nil || serve.Name() != "serve" {
		t.Fatalf("no serve command: %v", err)
	}
	return serve, set
}

// load resolves the settings with the given flags on the command line, as
// core does before it runs serve.
func load(t *testing.T, flags ...string) (Config, error) {
	t.Helper()
	serve, set := serveCmd(t)
	if err := serve.ParseFlags(flags); err != nil {
		t.Fatalf("parse flags %v: %v", flags, err)
	}
	return set.Load()
}

func mustLoad(t *testing.T, flags ...string) Config {
	t.Helper()
	cfg, err := load(t, flags...)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func clearEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		t.Setenv(Env(k), "")
	}
}

// TestLoadWithoutDeclareRefuses: a Set that core never ran Declare on has
// no settings to read, and says so rather than answering with zeros.
func TestLoadWithoutDeclareRefuses(t *testing.T) {
	if _, err := (&Set{}).Load(); err == nil {
		t.Fatal("Load on an undeclared Set succeeded")
	}
}

// TestDefaultsWhenEnvironmentIsEmpty: every setting's default is what the
// old loader's was, and loading them is valid.
func TestDefaultsWhenEnvironmentIsEmpty(t *testing.T) {
	clearEnv(t, AppKeys...)
	if got, want := mustLoad(t), Default(); got != want {
		t.Errorf("defaults = %+v, want %+v", got, want)
	}
	d := Default()
	if d.Signup != SignupInviteOnly || d.RuntimeDriver != RuntimeLocal || d.FilesSize != "5Gi" || d.SessionsSize != "1Gi" ||
		d.KubeImageRepo != DefaultKubeImageRepo || d.KubeStartDeadline != 2*time.Minute ||
		d.PermissionTimeout != 10*time.Minute || d.SessionsChildRetention != time.Hour || d.HubListenAddr != ":9090" {
		t.Errorf("Default() = %+v", d)
	}
}

// TestEveryKeyIsDeclaredOnce: the flags of serve and the secrets are exactly
// core's keys plus AppKeys, with no flag for a secret, so the list the
// deploy manifests are checked against cannot drift from what is declared.
func TestEveryKeyIsDeclaredOnce(t *testing.T) {
	serve, _ := serveCmd(t)
	want := map[string]bool{}
	for _, k := range slices.Concat(CoreKeys, AppKeys) {
		if want[k] {
			t.Errorf("key %q is listed twice", k)
		}
		want[k] = true
	}
	// 34 settings before the files access mode (IMM-2422); a new key is a
	// deliberate change here and in the deploy manifests' checks.
	if len(want) != 62 {
		t.Errorf("%d keys, want the 62 settings (35, runtime_kubernetes_memory_request and runtime_kubernetes_preferred_nodes, IMM-3205, runtime_kubernetes_env, IMM-3203, sessions_access_mode, IMM-3134, sessions_child_retention, IMM-3115, sessions_repos_retention, IMM-3136, repo_workspace_class and repo_workspace_size, IMM-3134, runtime_kubernetes_harness_cli_image, IMM-3087, runtime_kubernetes_type_images, IMM-3053, volumes_extra_storage_classes, IMM-3026, claude_auth_storage_class, IMM-2956, public_url, invite_email_from and the three ses_* keys, IMM-2690, runtime_kubernetes_image_registry_scheme, IMM-2924, runtime_kubernetes_apiserver_egress, IMM-2763, files_broker_url and files_token, IMM-2425, runtime_kubernetes_egress_discovery, IMM-2462, and runtime_kubernetes_image_prefix, IMM-2482, and mcp_oauth_callback_url, IMM-2674, and org_provider_private_cidrs, IMM-2732, and runtime_kubernetes_egress_floor_cidrs, IMM-2762)", len(want))
	}
	for k := range want {
		flag := strings.ReplaceAll(k, "_", "-")
		has := serve.Flags().Lookup(flag) != nil
		if secret := slices.Contains(Secrets, k); secret == has {
			t.Errorf("key %q: secret=%v but flag --%s exists=%v; a secret has no flag and every other key has one", k, secret, flag, has)
		}
	}
	serve.Flags().VisitAll(func(f *pflag.Flag) {
		key := strings.ReplaceAll(f.Name, "-", "_")
		if !want[key] {
			t.Errorf("serve has --%s, which is no setting", f.Name)
		}
	})
}

func TestRuntimeConfig(t *testing.T) {
	clearEnv(t, AppKeys...)
	cfg := mustLoad(t)
	if cfg.RuntimeDriver != RuntimeLocal || cfg.AgentsNamespace != "" || cfg.KubeHubPort != 0 {
		t.Errorf("default runtime config = %+v, want local and nothing else", cfg)
	}
	if cfg.HubListenAddr != ":9090" || cfg.HubAdvertiseAddr != "" || cfg.KubePrivateProviderEgress != "" || cfg.KubeAPIServerEgress != "" {
		t.Errorf("default hub addrs = %q/%q, private egress %q; want :9090, empty, empty",
			cfg.HubListenAddr, cfg.HubAdvertiseAddr, cfg.KubePrivateProviderEgress)
	}

	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_START_DEADLINE", "45s")
	t.Setenv("HUDDLE_RUNTIME_DRIVER", " Kubernetes ")
	t.Setenv("HUDDLE_AGENTS_NAMESPACE", " huddle-go-agents ")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO", "192.168.77.10:30500/huddle-go-harness")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_HUB_NAMESPACE", "huddle-go-dev")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_HUB_POD_LABELS", "app.kubernetes.io/name=huddle-go-api")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_HUB_PORT", "9090")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_ENV", " dev ")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_MEMORY_REQUEST", " 3Gi ")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_PREFERRED_NODES", " a/b NotIn laptop ")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_PROVIDER_EGRESS", "160.79.104.0/23:443")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_PRIVATE_PROVIDER_EGRESS", " 192.168.77.11/32:9100 ")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS", " 192.168.77.10/32:6443 ")
	t.Setenv("HUDDLE_HUB_LISTEN_ADDR", " 0.0.0.0:9091 ")
	t.Setenv("HUDDLE_HUB_ADVERTISE_ADDR", " huddle-go-api.huddle-go-dev.svc.cluster.local:9090 ")
	cfg = mustLoad(t)
	if cfg.RuntimeDriver != RuntimeKubernetes || cfg.AgentsNamespace != "huddle-go-agents" ||
		cfg.KubeImageRepo != "192.168.77.10:30500/huddle-go-harness" || cfg.KubeHubNamespace != "huddle-go-dev" ||
		cfg.KubeHubPodLabels != "app.kubernetes.io/name=huddle-go-api" || cfg.KubeHubPort != 9090 || cfg.KubeEnv != "dev" || cfg.KubeMemoryRequest != "3Gi" || cfg.KubePreferredNodes != "a/b NotIn laptop" ||
		cfg.KubeProviderEgress != "160.79.104.0/23:443" || cfg.KubeStartDeadline != 45*time.Second ||
		cfg.KubePrivateProviderEgress != "192.168.77.11/32:9100" || cfg.KubeAPIServerEgress != "192.168.77.10/32:6443" ||
		cfg.HubListenAddr != "0.0.0.0:9091" || cfg.HubAdvertiseAddr != "huddle-go-api.huddle-go-dev.svc.cluster.local:9090" {
		t.Errorf("runtime config from the environment = %+v", cfg)
	}

	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_START_DEADLINE", "-1s")
	if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_RUNTIME_KUBERNETES_START_DEADLINE") {
		t.Errorf("Load with a negative start deadline = %v, want a refusal naming the setting", err)
	}
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_START_DEADLINE", "0s")
	if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_RUNTIME_KUBERNETES_START_DEADLINE") {
		t.Errorf("Load with a zero start deadline = %v, want a refusal naming the setting", err)
	}
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_START_DEADLINE", "45s")

	t.Setenv("HUDDLE_RUNTIME_DRIVER", "docker")
	if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_RUNTIME_DRIVER") {
		t.Errorf("Load with an unknown driver = %v, want a refusal naming HUDDLE_RUNTIME_DRIVER", err)
	}
	t.Setenv("HUDDLE_RUNTIME_DRIVER", "kubernetes")
	t.Setenv("HUDDLE_HUB_ADVERTISE_ADDR", "")
	if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_HUB_ADVERTISE_ADDR") {
		t.Errorf("Load with kubernetes and no advertise addr = %v, want a refusal naming HUDDLE_HUB_ADVERTISE_ADDR", err)
	}
	t.Setenv("HUDDLE_HUB_ADVERTISE_ADDR", "huddle-go-api.huddle-go-dev.svc.cluster.local")
	if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_HUB_ADVERTISE_ADDR") {
		t.Errorf("Load with an advertise addr without a port = %v, want a refusal naming the setting", err)
	}

	t.Setenv("HUDDLE_RUNTIME_DRIVER", "")
	t.Setenv("HUDDLE_HUB_ADVERTISE_ADDR", "")
	if cfg := mustLoad(t); cfg.HubAdvertiseAddr != "" {
		t.Errorf("local driver advertise addr = %q, want empty (startHub uses 127.0.0.1)", cfg.HubAdvertiseAddr)
	}
	// An empty variable is unset, so a blank one is the way to reach the
	// check on the trimmed value.
	t.Setenv("HUDDLE_HUB_LISTEN_ADDR", "   ")
	if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_HUB_LISTEN_ADDR") {
		t.Errorf("Load with an empty hub listen addr = %v, want a refusal naming the setting", err)
	}
}

// TestEgressDiscoveryConfig: off by default, on with the kubernetes driver,
// and refused without it, naming both settings.
func TestEgressDiscoveryConfig(t *testing.T) {
	clearEnv(t, AppKeys...)
	if mustLoad(t).KubeEgressDiscovery {
		t.Fatal("egress discovery is on by default")
	}
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY", "true")
	if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY") || !strings.Contains(err.Error(), "HUDDLE_RUNTIME_DRIVER") {
		t.Errorf("Load with discovery and the local driver = %v, want a refusal naming both settings", err)
	}
	t.Setenv("HUDDLE_RUNTIME_DRIVER", "kubernetes")
	t.Setenv("HUDDLE_HUB_ADVERTISE_ADDR", "huddle-go-api.huddle-go-dev.svc.cluster.local:9090")
	if !mustLoad(t).KubeEgressDiscovery {
		t.Error("egress discovery is off with HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY=true")
	}
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY", "false")
	if mustLoad(t).KubeEgressDiscovery {
		t.Error("egress discovery is on with HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY=false")
	}
}

// TestPersonalOrgBackfillIsOffByDefault (IMM-2740): merging the job must not
// trigger it; an environment switches it on after the path-form fix is out.
func TestPersonalOrgBackfillIsOffByDefault(t *testing.T) {
	clearEnv(t, AppKeys...)
	cfg, err := load(t)
	if err != nil || cfg.PersonalOrgBackfill {
		t.Fatalf("default: PersonalOrgBackfill = %v, %v; want false", cfg.PersonalOrgBackfill, err)
	}
	t.Setenv(Env(PersonalOrgBackfillKey), "true")
	if cfg, err = load(t); err != nil || !cfg.PersonalOrgBackfill {
		t.Errorf("HUDDLE_PERSONAL_ORG_BACKFILL=true: PersonalOrgBackfill = %v, %v; want true", cfg.PersonalOrgBackfill, err)
	}
}

// TestGarbageIsRefusedNotZeroed: a boolean, number or duration that does not
// parse stops startup naming the setting. Core's own readers would give
// false, 0 and an error-less zero, quietly turning a typo into a disabled
// feature.
func TestGarbageIsRefusedNotZeroed(t *testing.T) {
	for _, key := range []string{VolumesEnabledKey, KubeLaunchEgressKey, PersonalOrgBackfillKey, KubeEgressDiscoveryKey, KubeHubPortKey, KubeStartDeadlineKey, PermissionTimeoutKey} {
		clearEnv(t, AppKeys...)
		t.Setenv(Env(key), "maybe")
		if _, err := load(t); err == nil || !strings.Contains(err.Error(), Env(key)) {
			t.Errorf("Load with %s=maybe = %v, want a refusal naming it", Env(key), err)
		}
	}
	clearEnv(t, AppKeys...)
	t.Setenv("HUDDLE_PERMISSION_TIMEOUT", "300")
	if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_PERMISSION_TIMEOUT") {
		t.Errorf("Load with a duration without a unit = %v, want a refusal", err)
	}
}

// TestPermissionTimeoutConfig (IMM-2012): the prompt timeout defaults to ten
// minutes, is read from HUDDLE_PERMISSION_TIMEOUT, and must be from 10
// seconds up to, not including, MaxPermissionTimeout (2h).
func TestPermissionTimeoutConfig(t *testing.T) {
	t.Setenv("HUDDLE_PERMISSION_TIMEOUT", "")
	if got := mustLoad(t).PermissionTimeout; got != 10*time.Minute {
		t.Errorf("default permission timeout = %s, want 10m", got)
	}
	t.Setenv("HUDDLE_PERMISSION_TIMEOUT", "90s")
	if got := mustLoad(t).PermissionTimeout; got != 90*time.Second {
		t.Errorf("permission timeout from the environment = %s, want 1m30s", got)
	}
	for _, ok := range []string{"10s", "1h59m59s"} {
		t.Setenv("HUDDLE_PERMISSION_TIMEOUT", ok)
		if _, err := load(t); err != nil {
			t.Errorf("Load with permission timeout %s = %v, want it accepted", ok, err)
		}
	}
	// Below 10s denies before anyone can answer; at or above the 2h bound an
	// ignored prompt holds its provider slot too long.
	for _, bad := range []string{"0s", "-1m", "1ns", "9.999s", "2h", "999999h"} {
		t.Setenv("HUDDLE_PERMISSION_TIMEOUT", bad)
		if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_PERMISSION_TIMEOUT") {
			t.Errorf("Load with permission timeout %s = %v, want a refusal naming the setting", bad, err)
		}
	}
}

// HUDDLE_CREDENTIALS_KEY, trimmed, defaults to empty, and has no flag, so
// it never shows in process args.
func TestCredentialsKeyFromEnvOnly(t *testing.T) {
	if Default().CredentialsKey != "" {
		t.Errorf("CredentialsKey default = %q, want empty", Default().CredentialsKey)
	}
	t.Setenv("HUDDLE_CREDENTIALS_KEY", " a2V5LW1hdGVyaWFs \n")
	if cfg := mustLoad(t); cfg.CredentialsKey != "a2V5LW1hdGVyaWFs" {
		t.Errorf("CredentialsKey = %q, want the trimmed env value", cfg.CredentialsKey)
	}
	serve, _ := serveCmd(t)
	if serve.Flags().Lookup("credentials-key") != nil {
		t.Error("--credentials-key exists; the key must come from HUDDLE_CREDENTIALS_KEY only")
	}
}

func TestVolumesConfig(t *testing.T) {
	clearEnv(t, RepoWorkspaceClassKey, RepoWorkspaceSizeKey, VolumesEnabledKey, FilesStorageClassKey, FilesAccessModeKey, SessionsAccessModeKey, SessionsStorageClassKey, FilesSizeKey, SessionsSizeKey, ClaudeAuthStorageClassKey, ExtraStorageClassesKey)
	cfg := mustLoad(t)
	if cfg.ClaudeAuthStorageClass != "longhorn" {
		t.Errorf("default Claude auth storage class = %q, want longhorn (reclaim policy Delete)", cfg.ClaudeAuthStorageClass)
	}
	if cfg.VolumesEnabled || cfg.FilesStorageClass != "nfs" || cfg.FilesAccessMode != "ReadWriteMany" || cfg.SessionsStorageClass != "longhorn" || cfg.FilesSize != "5Gi" || cfg.SessionsSize != "1Gi" {
		t.Errorf("default volumes config = %+v, want off, nfs files class, ReadWriteMany files mode, longhorn sessions class, 5Gi and 1Gi", cfg)
	}

	if cfg.SessionsAccessMode != "ReadWriteMany" {
		t.Errorf("default sessions access mode = %q, want ReadWriteMany (IMM-3134)", cfg.SessionsAccessMode)
	}
	t.Setenv("HUDDLE_VOLUMES_SESSIONS_ACCESS_MODE", "ReadWriteOnce")
	if got := mustLoad(t).SessionsAccessMode; got != "ReadWriteOnce" {
		t.Errorf("sessions access mode from the environment = %q, want ReadWriteOnce", got)
	}
	t.Setenv("HUDDLE_VOLUMES_SESSIONS_ACCESS_MODE", "")
	if cfg.RepoWorkspaceClass != "longhorn" || cfg.RepoWorkspaceSize != "10Gi" {
		t.Errorf("default repo workspace = %q %q, want longhorn 10Gi", cfg.RepoWorkspaceClass, cfg.RepoWorkspaceSize)
	}
	t.Setenv("HUDDLE_REPO_WORKSPACE_CLASS", " slow ")
	t.Setenv("HUDDLE_REPO_WORKSPACE_SIZE", "30Gi")
	if c := mustLoad(t); c.RepoWorkspaceClass != "slow" || c.RepoWorkspaceSize != "30Gi" {
		t.Errorf("repo workspace from the environment = %q %q", c.RepoWorkspaceClass, c.RepoWorkspaceSize)
	}
	t.Setenv("HUDDLE_VOLUMES_ENABLED", "true")
	t.Setenv("HUDDLE_VOLUMES_FILES_STORAGE_CLASS", "fast")
	t.Setenv("HUDDLE_VOLUMES_SESSIONS_STORAGE_CLASS", " slow ")
	t.Setenv("HUDDLE_VOLUMES_FILES_SIZE", "20Gi")
	t.Setenv("HUDDLE_VOLUMES_SESSIONS_SIZE", "2Gi")
	t.Setenv("HUDDLE_CLAUDE_AUTH_STORAGE_CLASS", " other ")
	cfg = mustLoad(t)
	if cfg.ClaudeAuthStorageClass != "other" {
		t.Errorf("Claude auth storage class from the environment = %q, want other", cfg.ClaudeAuthStorageClass)
	}
	if cfg.ExtraStorageClasses != "" {
		t.Errorf("default extra storage class allow-list = %q, want empty", cfg.ExtraStorageClasses)
	}
	t.Setenv("HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES", " longhorn, nfs ")
	if got := mustLoad(t).ExtraStorageClasses; got != "longhorn, nfs" {
		t.Errorf("extra storage classes from the environment = %q", got)
	}
	if !cfg.VolumesEnabled || cfg.FilesStorageClass != "fast" || cfg.SessionsStorageClass != "slow" || cfg.FilesSize != "20Gi" || cfg.SessionsSize != "2Gi" {
		t.Errorf("volumes config from the environment = %+v", cfg)
	}
}

// TestSignup: the sign-up switch defaults to invite-only, takes open (in
// any case), and an invalid value fails startup (IMM-2246).
func TestSignup(t *testing.T) {
	for _, tc := range []struct {
		env, want string
		fail      bool
	}{
		{"", SignupInviteOnly, false},
		{"invite-only", SignupInviteOnly, false},
		{"open", SignupOpen, false},
		{" OPEN ", SignupOpen, false},
		{"closed", "", true},
		{"invite_only", "", true},
		{"true", "", true},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv("HUDDLE_SIGNUP", tc.env)
			cfg, err := load(t)
			if tc.fail {
				if err == nil || !strings.Contains(err.Error(), "HUDDLE_SIGNUP") {
					t.Fatalf("Load(%q) err = %v, want one naming HUDDLE_SIGNUP", tc.env, err)
				}
				return
			}
			if err != nil || cfg.Signup != tc.want {
				t.Fatalf("Load(%q) = %q, %v; want %q", tc.env, cfg.Signup, err, tc.want)
			}
		})
	}
}

// TestSignupFlag: --signup is bound, and wins over the environment.
func TestSignupFlag(t *testing.T) {
	t.Setenv("HUDDLE_SIGNUP", "open")
	cfg, err := load(t, "--signup", "invite-only")
	if err != nil || cfg.Signup != SignupInviteOnly {
		t.Fatalf("Load = %q, %v; want invite-only from the flag", cfg.Signup, err)
	}
	if _, err := load(t, "--signup", "bogus"); err == nil {
		t.Fatal("Load accepted --signup bogus")
	}
}

func TestLabConfig(t *testing.T) {
	clearEnv(t, LabClaudeImageKey, LabClaudeCommandKey)
	cfg := mustLoad(t)
	if cfg.LabClaudeImage != "" || cfg.LabClaudeCommand != "" {
		t.Errorf("default lab config = %q / %q, want both empty", cfg.LabClaudeImage, cfg.LabClaudeCommand)
	}
	t.Setenv("HUDDLE_LAB_CLAUDE_IMAGE", " 192.168.77.10:30500/huddle-go-harness-claude:abc ")
	t.Setenv("HUDDLE_LAB_CLAUDE_COMMAND", " node dist/main.js ")
	cfg = mustLoad(t)
	if cfg.LabClaudeImage != "192.168.77.10:30500/huddle-go-harness-claude:abc" || cfg.LabClaudeCommand != "node dist/main.js" {
		t.Errorf("lab config = %q / %q, want them read from the environment, trimmed", cfg.LabClaudeImage, cfg.LabClaudeCommand)
	}
}

// TestImageConfig (IMM-2220): the image attachment origins and private
// networks default to empty and are read, trimmed, from
// HUDDLE_ATTACHMENT_ORIGINS and HUDDLE_ATTACHMENT_PRIVATE_CIDRS.
func TestImageConfig(t *testing.T) {
	clearEnv(t, AttachmentOriginsKey, AttachmentPrivateCIDRsKey)
	if cfg := mustLoad(t); cfg.AttachmentOrigins != "" || cfg.AttachmentPrivateCIDRs != "" {
		t.Errorf("defaults = %q, %q, want both empty", cfg.AttachmentOrigins, cfg.AttachmentPrivateCIDRs)
	}
	t.Setenv("HUDDLE_ATTACHMENT_ORIGINS", " https://minio.example.com,http://store.ns.svc:9000 ")
	t.Setenv("HUDDLE_ATTACHMENT_PRIVATE_CIDRS", " 10.96.0.0/12 ")
	cfg := mustLoad(t)
	if cfg.AttachmentOrigins != "https://minio.example.com,http://store.ns.svc:9000" {
		t.Errorf("AttachmentOrigins = %q", cfg.AttachmentOrigins)
	}
	if cfg.AttachmentPrivateCIDRs != "10.96.0.0/12" {
		t.Errorf("AttachmentPrivateCIDRs = %q", cfg.AttachmentPrivateCIDRs)
	}
}

// TestProviderPrivateCIDRs (IMM-2259): the networks provider base URLs may
// point into default to empty and are read, trimmed, from
// HUDDLE_PROVIDER_PRIVATE_CIDRS.
func TestProviderPrivateCIDRs(t *testing.T) {
	clearEnv(t, ProviderPrivateCIDRsKey)
	if cfg := mustLoad(t); cfg.ProviderPrivateCIDRs != "" {
		t.Errorf("default = %q, want empty", cfg.ProviderPrivateCIDRs)
	}
	t.Setenv("HUDDLE_PROVIDER_PRIVATE_CIDRS", " 192.168.77.11/32 ")
	if cfg := mustLoad(t); cfg.ProviderPrivateCIDRs != "192.168.77.11/32" {
		t.Errorf("ProviderPrivateCIDRs = %q", cfg.ProviderPrivateCIDRs)
	}
}

// TestFilesAccessMode: the files claim's access mode defaults to
// ReadWriteMany, takes ReadWriteOnce (the mode the existing claims were made
// in), and any other value fails startup naming the setting.
func TestFilesAccessMode(t *testing.T) {
	clearEnv(t, FilesAccessModeKey)
	if got := mustLoad(t).FilesAccessMode; got != "ReadWriteMany" {
		t.Errorf("default files access mode = %q, want ReadWriteMany", got)
	}
	for _, v := range []string{"ReadWriteMany", "ReadWriteOnce", " ReadWriteOnce "} {
		t.Setenv("HUDDLE_VOLUMES_FILES_ACCESS_MODE", v)
		want := strings.TrimSpace(v)
		if got := mustLoad(t).FilesAccessMode; got != want {
			t.Errorf("files access mode %q loaded as %q, want %q", v, got, want)
		}
	}
	for _, v := range []string{"ReadWriteOncePod", "readwritemany", "ReadOnlyMany", "RWX"} {
		t.Setenv("HUDDLE_VOLUMES_FILES_ACCESS_MODE", v)
		_, err := load(t)
		if err == nil || !strings.Contains(err.Error(), "HUDDLE_VOLUMES_FILES_ACCESS_MODE") {
			t.Errorf("files access mode %q: Load = %v, want an error naming HUDDLE_VOLUMES_FILES_ACCESS_MODE", v, err)
		}
	}
}

// TestFilesAccessModeDefaults: the default is ReadWriteMany in Default()
// itself, and validate fills a blank mode with it (the path a Config built
// without Default takes).
func TestFilesAccessModeDefaults(t *testing.T) {
	if got := Default().FilesAccessMode; got != FilesAccessModeRWX {
		t.Errorf("Default().FilesAccessMode = %q, want %s", got, FilesAccessModeRWX)
	}
	cfg := Default()
	cfg.FilesAccessMode = ""
	if err := cfg.validate(); err != nil {
		t.Fatalf("validate of a blank mode: %v", err)
	}
	if cfg.FilesAccessMode != FilesAccessModeRWX {
		t.Errorf("blank mode validated to %q, want %s", cfg.FilesAccessMode, FilesAccessModeRWX)
	}
}

// TestFilesBrokerConfig (IMM-2425): the broker is off by default; with a URL
// a present token must be at least 32 bytes after trimming (none is allowed); the URL must be http or
// https with a host; the token is environment only.
func TestFilesBrokerConfig(t *testing.T) {
	clearEnv(t, FilesBrokerURLKey, FilesTokenKey)
	cfg := mustLoad(t)
	if cfg.FilesBrokerURL != "" || cfg.FilesToken != "" {
		t.Errorf("default = %+v, want the broker disabled", cfg)
	}
	// A token without a URL is harmless (and short ones are not checked).
	t.Setenv("HUDDLE_FILES_TOKEN", "short")
	mustLoad(t)

	long := strings.Repeat("t", MinFilesTokenBytes)
	t.Setenv("HUDDLE_FILES_BROKER_URL", "http://huddle-files.huddle-go-dev.svc:8081")
	t.Setenv("HUDDLE_FILES_TOKEN", "  "+long+"\n")
	cfg = mustLoad(t)
	if cfg.FilesBrokerURL != "http://huddle-files.huddle-go-dev.svc:8081" || cfg.FilesToken != long {
		t.Errorf("config = %+v, want the URL and the trimmed token", cfg)
	}

	t.Setenv("HUDDLE_FILES_TOKEN", long[:MinFilesTokenBytes-1])
	if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_FILES_TOKEN") {
		t.Errorf("31-byte token: err = %v, want a refusal naming HUDDLE_FILES_TOKEN", err)
	}
	// A blank or missing token (the optional Secret is not there yet) loads
	// with an empty token; the wiring then leaves the broker disabled.
	for _, blank := range []string{"   ", ""} {
		t.Setenv("HUDDLE_FILES_TOKEN", blank)
		cfg, err := load(t)
		if err != nil || cfg.FilesToken != "" || cfg.FilesBrokerURL == "" {
			t.Errorf("URL with token %q: cfg = %+v, err = %v; want the URL and an empty token", blank, cfg, err)
		}
	}
	t.Setenv("HUDDLE_FILES_TOKEN", long)
	for _, bad := range []string{"ftp://x:8081", "huddle-files:8081", "http://", "/relative", "http://u:p@h:1", "http://h:1?x=1", "http://h:1#f", "://x"} {
		t.Setenv("HUDDLE_FILES_BROKER_URL", bad)
		if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_FILES_BROKER_URL") {
			t.Errorf("URL %q: err = %v, want a refusal naming HUDDLE_FILES_BROKER_URL", bad, err)
		}
	}
	t.Setenv("HUDDLE_FILES_BROKER_URL", "https://files.example.com")
	mustLoad(t)

	// The token has no flag, so it never shows in process args.
	serve, _ := serveCmd(t)
	if serve.Flags().Lookup("files-token") != nil {
		t.Error("--files-token exists; the token is environment only")
	}
	if serve.Flags().Lookup("files-broker-url") == nil {
		t.Error("--files-broker-url is missing")
	}
}

// TestMCPOAuthCallbackURL (IMM-2674): unset means connecting MCP servers is
// off; a set value must be an http(s) url with a host, no user, no query.
func TestMCPOAuthCallbackURL(t *testing.T) {
	clearEnv(t, MCPOAuthCallbackURLKey)
	if cfg := mustLoad(t); cfg.MCPOAuthCallbackURL != "" {
		t.Errorf("default = %q, want empty", cfg.MCPOAuthCallbackURL)
	}
	const good = "https://huddle.example/api/v1/mcp/oauth/callback"
	t.Setenv("HUDDLE_MCP_OAUTH_CALLBACK_URL", good)
	if cfg := mustLoad(t); cfg.MCPOAuthCallbackURL != good {
		t.Errorf("loaded = %q", cfg.MCPOAuthCallbackURL)
	}
	for _, bad := range []string{"huddle.example/cb", "ftp://huddle.example/cb", "https:///cb", "https://u:p@huddle.example/cb", "https://huddle.example/cb?x=1", "https://huddle.example/cb#f"} {
		t.Setenv("HUDDLE_MCP_OAUTH_CALLBACK_URL", bad)
		if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_MCP_OAUTH_CALLBACK_URL") {
			t.Errorf("URL %q: err = %v, want a refusal naming HUDDLE_MCP_OAUTH_CALLBACK_URL", bad, err)
		}
	}
}

// TestOrgProviderPrivateCIDRs (IMM-2732): the organization tier's list is its
// own setting, empty by default, and does not read the install list.
func TestOrgProviderPrivateCIDRs(t *testing.T) {
	clearEnv(t, ProviderPrivateCIDRsKey, OrgProviderPrivateCIDRsKey)
	if cfg := mustLoad(t); cfg.OrgProviderPrivateCIDRs != "" {
		t.Errorf("default = %q, want empty", cfg.OrgProviderPrivateCIDRs)
	}
	t.Setenv("HUDDLE_PROVIDER_PRIVATE_CIDRS", "192.168.77.11/32")
	if cfg := mustLoad(t); cfg.OrgProviderPrivateCIDRs != "" || cfg.ProviderPrivateCIDRs != "192.168.77.11/32" {
		t.Errorf("install list leaked: %q / %q", cfg.OrgProviderPrivateCIDRs, cfg.ProviderPrivateCIDRs)
	}
	t.Setenv("HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS", " 10.1.0.0/16 ")
	if cfg := mustLoad(t); cfg.OrgProviderPrivateCIDRs != "10.1.0.0/16" {
		t.Errorf("OrgProviderPrivateCIDRs = %q", cfg.OrgProviderPrivateCIDRs)
	}
}

// TestImageRegistrySchemeConfig (IMM-2924): http by default, https when
// set, and anything else refused naming the setting.
func TestImageRegistrySchemeConfig(t *testing.T) {
	clearEnv(t, AppKeys...)
	if got := mustLoad(t).KubeImageRegistryScheme; got != "http" {
		t.Errorf("default scheme = %q, want http", got)
	}
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_IMAGE_REGISTRY_SCHEME", "https")
	if got := mustLoad(t).KubeImageRegistryScheme; got != "https" {
		t.Errorf("scheme = %q, want https", got)
	}
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_IMAGE_REGISTRY_SCHEME", "ftp")
	if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_RUNTIME_KUBERNETES_IMAGE_REGISTRY_SCHEME") {
		t.Errorf("Load with scheme ftp = %v, want a refusal naming the setting", err)
	}
}

// TestInviteEmailConfig (IMM-2690): the sender is off by default with the
// default From address; values are trimmed; the public URL must be http(s)
// with a host and loses a trailing slash; the SES credential is environment
// only.
func TestInviteEmailConfig(t *testing.T) {
	clearEnv(t, PublicURLKey, InviteEmailFromKey, SESRegionKey, SESAccessKeyIDKey, SESSecretAccessKeyKey)
	cfg := mustLoad(t)
	if cfg.PublicURL != "" || cfg.SESRegion != "" || cfg.SESAccessKeyID != "" || cfg.SESSecretAccessKey != "" {
		t.Errorf("default = %+v, want invitation email off", cfg)
	}
	if cfg.InviteEmailFrom != "rik@immutablesoftware.dev" {
		t.Errorf("default From = %q", cfg.InviteEmailFrom)
	}
	t.Setenv("HUDDLE_PUBLIC_URL", " https://huddle.example/ ")
	t.Setenv("HUDDLE_INVITE_EMAIL_FROM", " ops@example.com ")
	t.Setenv("HUDDLE_SES_REGION", " us-east-1 ")
	t.Setenv("HUDDLE_SES_ACCESS_KEY_ID", " AKIDX\n")
	t.Setenv("HUDDLE_SES_SECRET_ACCESS_KEY", " s3cret\n")
	cfg = mustLoad(t)
	if cfg.PublicURL != "https://huddle.example" || cfg.InviteEmailFrom != "ops@example.com" || cfg.SESRegion != "us-east-1" ||
		cfg.SESAccessKeyID != "AKIDX" || cfg.SESSecretAccessKey != "s3cret" {
		t.Errorf("config = %+v, want every value trimmed and no trailing slash", cfg)
	}
	for _, bad := range []string{"huddle.example", "ftp://huddle.example", "https://", "https://u:p@huddle.example", "https://huddle.example/?x=1", "https://huddle.example/#f"} {
		t.Setenv("HUDDLE_PUBLIC_URL", bad)
		if _, err := load(t); err == nil || !strings.Contains(err.Error(), "HUDDLE_PUBLIC_URL") {
			t.Errorf("URL %q: err = %v, want a refusal naming HUDDLE_PUBLIC_URL", bad, err)
		}
	}
	serve, _ := serveCmd(t)
	for _, f := range []string{"ses-access-key-id", "ses-secret-access-key"} {
		if serve.Flags().Lookup(f) != nil {
			t.Errorf("--%s exists; the SES credential must be environment only", f)
		}
	}
	for _, f := range []string{"public-url", "invite-email-from", "ses-region"} {
		if serve.Flags().Lookup(f) == nil {
			t.Errorf("--%s is missing", f)
		}
	}
}

// TestTypeImagesConfig (IMM-3053): none by default, type=reference pairs
// parsed with spaces trimmed, and a malformed or repeated entry dropped and
// named, never refused: a bad deploy value must not stop startup.
func TestTypeImagesConfig(t *testing.T) {
	clearEnv(t, AppKeys...)
	if got := mustLoad(t).KubeTypeImages; got != "" {
		t.Errorf("default types = %q, want none", got)
	}
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES", " coding=r/huddle-go-harness-coding@sha256:aa , ops=r/huddle-go-harness-ops@sha256:bb ")
	got, problems := ParseTypeImages(mustLoad(t).KubeTypeImages)
	if len(problems) != 0 || len(got) != 2 || got["coding"] != "r/huddle-go-harness-coding@sha256:aa" || got["ops"] != "r/huddle-go-harness-ops@sha256:bb" {
		t.Errorf("types = %v, problems %v", got, problems)
	}
	for _, bad := range []string{"coding", "coding=", "Coding=r/x", "a/b=r/x", "ops=r/x,ops=r/y", "ops=r/x,,media=r/y"} {
		t.Setenv("HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES", bad)
		cfg, err := load(t)
		if err != nil {
			t.Errorf("Load with %q = %v, want startup to go on", bad, err)
			continue
		}
		kept, problems := ParseTypeImages(cfg.KubeTypeImages)
		if len(problems) == 0 {
			t.Errorf("%q reported no problem", bad)
		}
		if strings.HasPrefix(bad, "ops=r/x") && kept["ops"] != "r/x" {
			t.Errorf("%q kept %v, want the good ops entry", bad, kept)
		}
	}
}

// TestHarnessCLIImageConfig (IMM-3087): the harness CLI image is empty by
// default, and a set one must be digest-pinned under the image prefix.
func TestHarnessCLIImageConfig(t *testing.T) {
	clearEnv(t, AppKeys...)
	if got := mustLoad(t).KubeHarnessCLIImage; got != "" {
		t.Errorf("default = %q, want none", got)
	}
	const prefix = "192.168.77.10:30500/huddle-go-harness-"
	digest := "@sha256:" + strings.Repeat("a", 64)
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX", prefix)
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE", " "+prefix+"cli"+digest+" ")
	if got := mustLoad(t).KubeHarnessCLIImage; got != prefix+"cli"+digest {
		t.Errorf("KubeHarnessCLIImage = %q", got)
	}
	for _, bad := range []string{
		prefix + "cli:latest",
		prefix + "cli",
		prefix + "cli@sha256:abc",
		"other.example/huddle-go-harness-cli" + digest,
		prefix + "a/b" + digest,
	} {
		t.Setenv("HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE", bad)
		if _, err := load(t); err == nil {
			t.Errorf("Load with %q succeeded, want a refusal", bad)
		}
	}
	// With no prefix there is nothing to be under.
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX", "")
	t.Setenv("HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE", prefix+"cli"+digest)
	if _, err := load(t); err == nil {
		t.Error("Load with no image prefix succeeded, want a refusal")
	}
}

// TestSessionsChildRetention (IMM-3115): HUDDLE_SESSIONS_CHILD_RETENTION is a
// Go duration, an hour by default; 0 is allowed and switches the sweep off; a
// negative one or one that is not a duration is refused.
func TestSessionsChildRetention(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want time.Duration
		ok   bool
	}{
		{"", time.Hour, true},
		{"30m", 30 * time.Minute, true},
		{"0", 0, true},
		{"0s", 0, true},
		{"-1m", 0, false},
		{"soon", 0, false},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			clearEnv(t, AppKeys...)
			if tc.raw != "" {
				t.Setenv("HUDDLE_SESSIONS_CHILD_RETENTION", tc.raw)
			}
			cfg, err := load(t)
			if tc.ok != (err == nil) {
				t.Fatalf("load(%q) err = %v, want ok %v", tc.raw, err, tc.ok)
			}
			if tc.ok && cfg.SessionsChildRetention != tc.want {
				t.Errorf("load(%q) = %s, want %s", tc.raw, cfg.SessionsChildRetention, tc.want)
			}
		})
	}
}

// TestSessionsReposRetention (IMM-3136): HUDDLE_SESSIONS_REPOS_RETENTION is a
// Go duration, a day by default; 0 is allowed and switches the sweep off; a
// negative one or one that is not a duration is refused.
func TestSessionsReposRetention(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want time.Duration
		ok   bool
	}{
		{"", 24 * time.Hour, true},
		{"6h", 6 * time.Hour, true},
		{"0", 0, true},
		{"-1m", 0, false},
		{"soon", 0, false},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			clearEnv(t, AppKeys...)
			if tc.raw != "" {
				t.Setenv("HUDDLE_SESSIONS_REPOS_RETENTION", tc.raw)
			}
			cfg, err := load(t)
			if (err == nil) != tc.ok {
				t.Fatalf("Load = %v, want ok=%v", err, tc.ok)
			}
			if tc.ok && cfg.SessionsReposRetention != tc.want {
				t.Errorf("retention = %s, want %s", cfg.SessionsReposRetention, tc.want)
			}
		})
	}
}

// IMM-3152: the platform cap refuses a claim with no class, so an empty
// sessions or repository workspace class is refused at startup (volumes on).
func TestEmptySessionsOrRepoClassIsRefused(t *testing.T) {
	for _, key := range []string{SessionsStorageClassKey, RepoWorkspaceClassKey} {
		clearEnv(t, VolumesEnabledKey, SessionsStorageClassKey, RepoWorkspaceClassKey)
		flag := "--" + strings.ReplaceAll(key, "_", "-") + "="
		_, err := load(t, "--volumes-enabled=true", flag)
		if err == nil || !strings.Contains(err.Error(), Env(key)) || !strings.Contains(err.Error(), "admittedStorageClasses") {
			t.Errorf("%s empty with volumes on: err = %v, want a refusal naming the setting and admittedStorageClasses", key, err)
		}
		if _, err := load(t, "--volumes-enabled=false", flag); err != nil {
			t.Errorf("%s empty with volumes off: %v, want accepted", key, err)
		}
	}
}
