package github

import (
	"context"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

// IMM-3041: the install-level settings of a session's repository workspace.

func TestRepoWorkspaceDefaultsAndSettings(t *testing.T) {
	g := New()
	if size, class := g.RepoWorkspace(); size != "10Gi" || class != "" {
		t.Errorf("no global config: %q %q, want 10Gi and the cluster default", size, class)
	}
	cfg := globalCfg(t, "")
	g.SetGlobal(func() (integrations.Config, bool) { return cfg, true })
	if size, class := g.RepoWorkspace(); size != DefaultRepoWorkspaceSize || class != "" {
		t.Errorf("unset: %q %q", size, class)
	}
	cfg.Public["repo_workspace_size"] = "40Gi"
	cfg.Public["repo_workspace_class"] = "fast"
	if size, class := g.RepoWorkspace(); size != "40Gi" || class != "fast" {
		t.Errorf("set: %q %q, want 40Gi and fast", size, class)
	}
	// A value that cannot be used never stops a launch.
	cfg.Public["repo_workspace_size"] = "lots"
	if size, _ := g.RepoWorkspace(); size != "10Gi" {
		t.Errorf("bad size = %q, want the default", size)
	}
}

// IMM-3134: the install default (from the environment) applies when the
// global config sets nothing; the global config wins when it does.
func TestRepoWorkspaceInstallDefaultAndPrecedence(t *testing.T) {
	g := New()
	g.SetRepoWorkspaceDefaults("20Gi", "longhorn")
	if size, class := g.RepoWorkspace(); size != "20Gi" || class != "longhorn" {
		t.Errorf("no global config: %q %q, want 20Gi longhorn", size, class)
	}
	cfg := globalCfg(t, "")
	g.SetGlobal(func() (integrations.Config, bool) { return cfg, true })
	if size, class := g.RepoWorkspace(); size != "20Gi" || class != "longhorn" {
		t.Errorf("global unset: %q %q, want the install default", size, class)
	}
	cfg.Public["repo_workspace_class"] = "fast"
	cfg.Public["repo_workspace_size"] = "40Gi"
	if size, class := g.RepoWorkspace(); size != "40Gi" || class != "fast" {
		t.Errorf("global set: %q %q, want 40Gi fast", size, class)
	}
	g.SetRepoWorkspaceDefaults("lots", "")
	cfg.Public["repo_workspace_size"] = ""
	if size, _ := g.RepoWorkspace(); size != DefaultRepoWorkspaceSize {
		t.Errorf("bad default size = %q, want %s", size, DefaultRepoWorkspaceSize)
	}
}

// The settings are optional properties of the global schema and are checked
// on save.
func TestRepoWorkspaceSettingsAreCheckedOnSave(t *testing.T) {
	sch, err := integrations.CompileSchema(New().Schema(integrations.LevelGlobal))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"repo_workspace_size", "repo_workspace_class"} {
		if !sch.Has(name) || sch.IsRequired(name) || sch.IsSecret(name) {
			t.Errorf("%s: has %v, required %v, secret %v; want an optional public property", name, sch.Has(name), sch.IsRequired(name), sch.IsSecret(name))
		}
	}
	for size, ok := range map[string]bool{"10Gi": true, "512Mi": true, "1Ti": true, "0Gi": false, "ten": false, "10": false, "-1Gi": false} {
		if size == "" {
			continue
		}
		err := sch.Validate(map[string]any{"app_id": "1", "app_slug": "x", "private_key": "k", "webhook_secret": strings.Repeat("s", 16), "repo_workspace_size": size})
		if (err == nil) != ok {
			t.Errorf("schema, size %q: err = %v, want accepted = %v", size, err, ok)
		}
	}
	good := globalCfg(t, "")
	good.Public["repo_workspace_size"] = "2Ti"
	err = New().Validate(context.Background(), integrations.LevelGlobal, good)
	if err == nil || !strings.Contains(err.Error(), "1Ti") {
		t.Errorf("2Ti: err = %v, want it refused (the cluster policy caps a workspace at 1Ti)", err)
	}
	good.Public["repo_workspace_size"] = "1Ti"
	if err := New().Validate(context.Background(), integrations.LevelGlobal, good); err != nil {
		t.Errorf("1Ti refused: %v", err)
	}
}
