package huddle

import "testing"

// The deploy tests read what `helm template` renders from the charts
// (chart_render_test.go), with these made-up deploy-time values as the chart
// values: 192.168.77.x is the documentation range this repository uses and the
// subject is not an account. The fixture is the one place the tests name an
// address.
var deployFixture = map[string]string{
	"HUDDLE_REGISTRY":           "registry.example.com:30500",
	"HUDDLE_HOST_IP":            "192.168.77.10",
	"HUDDLE_NODE_CIDRS":         "192.168.77.10/32,192.168.77.67/32,192.168.77.68/32,192.168.77.69/32",
	"HUDDLE_PROVIDER_IP":        "192.168.77.11",
	"HUDDLE_ADMIN_SUB":          "100000000000000000001",
	"HUDDLE_ATTACHMENT_ORIGINS": "http://minio.attachments.svc.cluster.local:9000",
}

// deployFixtureEnv is the fixture as KEY=VALUE pairs.
func deployFixtureEnv() []string {
	var env []string
	for k, v := range deployFixture {
		env = append(env, k+"="+v)
	}
	return env
}

// wantDeploySecret fails unless the step's env var is exactly one from_secret.
func wantDeploySecret(t *testing.T, name string, step pipelineStep, env, secret string) {
	t.Helper()
	m, _ := step.Environment[env].(map[string]any)
	if len(m) != 1 || m["from_secret"] != secret {
		t.Errorf("%s %s = %v, want from_secret %s (no value in the file)", name, env, step.Environment[env], secret)
	}
}
