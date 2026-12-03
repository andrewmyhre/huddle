package huddle

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// The manifests carry deploy-time placeholders (IMM-2829): the repository
// names no real registry, address, admin subject or namespace.
// scripts/render-deploy.sh fills them, and every test that parses a manifest
// reads it through readManifest, which runs that same script with the
// fixture values below. So what the tests pin is the file the pipeline
// renders, and the fixture is the one place the tests name an address.
//
// The values are made up: 192.168.77.x is the documentation range this
// repository's READMEs use, the subject is not an account, and the
// namespaces are not real projects.
var deployFixture = map[string]string{
	"HUDDLE_REGISTRY":           "registry.example.com:30500",
	"HUDDLE_HOST_IP":            "192.168.77.10",
	"HUDDLE_NODE_CIDRS":         "192.168.77.10/32,192.168.77.67/32,192.168.77.68/32,192.168.77.69/32",
	"HUDDLE_PROVIDER_IP":        "192.168.77.11",
	"HUDDLE_ADMIN_SUB":          "100000000000000000001",
	"HUDDLE_ATTACHMENT_ORIGINS": "http://minio.attachments.svc.cluster.local:9000",
	"HUDDLE_PROJECT_NAMESPACES": "proj-example-a,proj-example-b",
}

// deployFixtureEnv is the fixture as KEY=VALUE pairs.
func deployFixtureEnv() []string {
	var env []string
	for k, v := range deployFixture {
		env = append(env, k+"="+v)
	}
	return env
}

var (
	renderMu    sync.Mutex
	renderCache = map[string][]byte{}
)

// readManifest returns a deploy file with the fixture values filled in, by
// running scripts/render-deploy.sh. A file with no placeholders comes back
// unchanged.
func readManifest(path string) ([]byte, error) {
	renderMu.Lock()
	defer renderMu.Unlock()
	if b, ok := renderCache[path]; ok {
		return b, nil
	}
	root, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("sh", filepath.Join(root, "scripts/render-deploy.sh"), filepath.Join(root, path))
	cmd.Env = append(os.Environ(), deployFixtureEnv()...)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	renderCache[path] = out
	return out, nil
}

// mustReadManifest is readManifest for a test body.
func mustReadManifest(t *testing.T, path string) string {
	t.Helper()
	b, err := readManifest(path)
	if err != nil {
		t.Fatalf("render %s: %v", path, err)
	}
	return string(b)
}

// deployConfigSecrets maps the deploy-time variables the deploy steps read to
// the Woodpecker repo secret that holds each (IMM-2829). The registry is
// also read by the build steps. Each secret must be limited to the push and
// manual events on the server (docs/deploy-config.md).
var deployConfigSecrets = map[string]string{
	"HUDDLE_HOST_IP":            "huddle_go_host_ip",
	"HUDDLE_NODE_CIDRS":         "huddle_go_node_cidrs",
	"HUDDLE_PROVIDER_IP":        "huddle_go_provider_ip",
	"HUDDLE_ADMIN_SUB":          "huddle_go_admin_sub",
	"HUDDLE_ATTACHMENT_ORIGINS": "huddle_go_attachment_origins",
}

// wantDeploySecret fails unless the step's env var is exactly one from_secret.
func wantDeploySecret(t *testing.T, name string, step pipelineStep, env, secret string) {
	t.Helper()
	m, _ := step.Environment[env].(map[string]any)
	if len(m) != 1 || m["from_secret"] != secret {
		t.Errorf("%s %s = %v, want from_secret %s (no value in the file)", name, env, step.Environment[env], secret)
	}
}

// wantDeployConfigSecrets checks every deploy-time variable of a deploy step.
func wantDeployConfigSecrets(t *testing.T, name string, step pipelineStep) {
	t.Helper()
	for env, secret := range deployConfigSecrets {
		wantDeploySecret(t, name, step, env, secret)
	}
}

// stageRenderer prepares what the deploy steps' shell needs to render the
// manifests (IMM-2829): scripts/render-deploy.sh in work (deploy-dev runs the
// checkout's copy), a copy of it in $KDIR (deploy-prod keeps one aside before
// it checks out the recorded commit), a scratch $SRCD, and the fixture values
// as the huddle_go_* secrets would supply them. It returns the env entries.
func stageRenderer(t *testing.T, work string) []string {
	t.Helper()
	script, err := os.ReadFile("scripts/render-deploy.sh")
	if err != nil {
		t.Fatal(err)
	}
	kdir := t.TempDir()
	for _, p := range []string{filepath.Join(work, "scripts", "render-deploy.sh"), filepath.Join(kdir, "render-deploy.sh")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, script, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return append(deployFixtureEnv(), "KDIR="+kdir, "SRCD="+t.TempDir())
}
