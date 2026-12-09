package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"go.uber.org/zap"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
	intvolumes "github.com/andrewmyhre/huddle/integrations/volumes"
	"github.com/andrewmyhre/huddle/secretbox"
	kv "github.com/andrewmyhre/huddle/volumes"
)

// IMM-3151: the Volumes global config gets its first `builtin` once, keyed on
// the key's absence, over the real test Postgres.

func newSeedRig(t *testing.T, env map[string]string) (*InstallIntegrationsAPI, *integrations.GlobalConfig, *sqlc.Queries) {
	t.Helper()
	pool := testDBPool(t)
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	prov, err := kv.New(fake.NewSimpleClientset(), "agents", kv.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var global *integrations.GlobalConfig
	k := intvolumes.New(prov, func() (integrations.Config, bool) { return global.Config(intvolumes.Kind) }, nil)
	reg := integrations.NewRegistry()
	if err := reg.Register(k); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(github.New()); err != nil {
		t.Fatal(err)
	}
	global = integrations.LoadGlobal(context.Background(), reg, func(k string) string { return env[k] }, func(string) ([]byte, error) { return nil, http.ErrMissingFile })
	api := NewInstallIntegrationsAPI(pool, box, reg, global, "", zap.NewNop())
	// Startup order: Load settles legacy rows and stores the environment's seeds first.
	api.Load(context.Background())
	return api, global, sqlc.New(pool)
}

var seedBuiltin = map[string]any{
	"sessions": map[string]any{"class": "longhorn", "access_mode": "ReadWriteMany", "size": "1Gi"},
	"repos":    map[string]any{"class": "longhorn", "size": "10Gi"},
}

func TestSeedVolumesBuiltinCreatesTheRowWhenThereIsNone(t *testing.T) {
	a, global, q := newSeedRig(t, nil)
	ctx := context.Background()
	got, err := a.SeedVolumesBuiltin(ctx, seedBuiltin)
	if err != nil || got != SeedWritten {
		t.Fatalf("outcome = %q, err = %v", got, err)
	}
	row, err := q.GetInstallIntegration(ctx, integrations.KindVolumes)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := publicOf(row.Config)
	if !intvolumes.HasBuiltin(pub) || row.UpdatedBy != systemSeedActor || row.Source != installSourceSeed {
		t.Errorf("row = %s by %q", row.Config, row.UpdatedBy)
	}
	if cfg, ok := global.Config(intvolumes.Kind); !ok || !intvolumes.HasBuiltin(cfg.Public) {
		t.Error("the seed was stored but is not the config in use")
	}
	// Once written, the row wins: a second seed changes nothing.
	other := map[string]any{"sessions": map[string]any{"size": "9Gi"}}
	if got, err := a.SeedVolumesBuiltin(ctx, other); err != nil || got != SeedPresent {
		t.Fatalf("second seed: outcome = %q, err = %v", got, err)
	}
	var again map[string]any
	row2, _ := q.GetInstallIntegration(ctx, integrations.KindVolumes)
	_ = json.Unmarshal(row2.Config, &again)
	if s := again["builtin"].(map[string]any)["sessions"].(map[string]any); s["size"] != "1Gi" {
		t.Errorf("sessions = %v, the first seed must stay", s)
	}
}

// A row the owner already filled (classes, org_cap) keeps everything and only
// gains the builtin.
func TestSeedVolumesBuiltinKeepsAnExistingRow(t *testing.T) {
	a, _, q := newSeedRig(t, nil)
	ctx := context.Background()
	existing := `{"enabled":true,"classes":[{"name":"longhorn","largest":"20Gi"}],"org_cap":"50Gi"}`
	if _, err := q.UpsertInstallIntegration(ctx, sqlc.UpsertInstallIntegrationParams{Kind: integrations.KindVolumes, Config: []byte(existing), SecretsVersion: integrationSecretsVersion, UpdatedBy: "admin", Source: installSourceUI}); err != nil {
		t.Fatal(err)
	}
	if got, err := a.SeedVolumesBuiltin(ctx, seedBuiltin); err != nil || got != SeedWritten {
		t.Fatalf("outcome = %q, err = %v", got, err)
	}
	row, _ := q.GetInstallIntegration(ctx, integrations.KindVolumes)
	var pub map[string]any
	_ = json.Unmarshal(row.Config, &pub)
	if pub["org_cap"] != "50Gi" || pub["enabled"] != true || !intvolumes.HasBuiltin(pub) {
		t.Errorf("config = %s", row.Config)
	}
	if row.UpdatedBy != "admin" || row.Source != installSourceUI {
		t.Errorf("updated_by = %q, source = %q, the seed must not take over an Admin's row", row.UpdatedBy, row.Source)
	}
}

// A seed that fails the kind's own checks writes nothing.
func TestSeedVolumesBuiltinRefusesAnInvalidSeed(t *testing.T) {
	a, _, q := newSeedRig(t, nil)
	ctx := context.Background()
	bad := map[string]any{"sessions": map[string]any{"size": "lots"}}
	if _, err := a.SeedVolumesBuiltin(ctx, bad); err == nil {
		t.Fatal("an invalid seed was accepted")
	}
	if _, err := q.GetInstallIntegration(ctx, integrations.KindVolumes); err == nil {
		t.Error("a refused seed wrote a row")
	}
}

// An environment value is stored as a seed row by Load first; the builtin is
// added to it and nothing else in it changes.
func TestSeedVolumesBuiltinAddsToTheEnvironmentsSeedRow(t *testing.T) {
	a, _, q := newSeedRig(t, map[string]string{integrations.EnvName(integrations.KindVolumes, "CONFIG"): `{"enabled":false}`})
	got, err := a.SeedVolumesBuiltin(context.Background(), seedBuiltin)
	if err != nil || got != SeedWritten {
		t.Fatalf("outcome = %q, err = %v", got, err)
	}
	row, _ := q.GetInstallIntegration(context.Background(), integrations.KindVolumes)
	var pub map[string]any
	_ = json.Unmarshal(row.Config, &pub)
	if pub["enabled"] != false || !intvolumes.HasBuiltin(pub) || row.Source != installSourceSeed {
		t.Errorf("config = %s, source = %s", row.Config, row.Source)
	}
}

// The GitHub row loses repo_workspace_* in the same seed, and keeps the rest.
func TestSeedVolumesBuiltinStripsTheGitHubKeys(t *testing.T) {
	a, _, q := newSeedRig(t, nil)
	ctx := context.Background()
	cfg := `{"app_id":"1","repo_workspace_size":"5Gi","repo_workspace_class":"nfs"}`
	if _, err := q.UpsertInstallIntegration(ctx, sqlc.UpsertInstallIntegrationParams{Kind: integrations.KindGitHub, Config: []byte(cfg), SecretsVersion: integrationSecretsVersion, UpdatedBy: "admin", Source: installSourceUI}); err != nil {
		t.Fatal(err)
	}
	if got, err := a.SeedVolumesBuiltin(ctx, seedBuiltin); err != nil || got != SeedWritten {
		t.Fatalf("outcome = %q, err = %v", got, err)
	}
	row, _ := q.GetInstallIntegration(ctx, integrations.KindGitHub)
	var pub map[string]any
	_ = json.Unmarshal(row.Config, &pub)
	if _, ok := pub["repo_workspace_size"]; ok || pub["app_id"] != "1" || row.UpdatedBy != "admin" {
		t.Errorf("github config = %s by %q", row.Config, row.UpdatedBy)
	}
	if _, ok := pub["repo_workspace_class"]; ok {
		t.Error("repo_workspace_class was not removed")
	}
}
