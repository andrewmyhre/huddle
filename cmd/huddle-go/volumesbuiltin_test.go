package main

import (
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
	"github.com/andrewmyhre/huddle/settings"
)

// IMM-3151: the seed is today's environment, and the GitHub integration's
// repo_workspace_* keys still win for the repository workspace, as they did.
func TestDeploymentBuiltinIsTheEnvironmentWithGitHubWinning(t *testing.T) {
	cfg := settings.Default()
	cfg.SessionsStorageClass, cfg.SessionsAccessMode, cfg.SessionsSize = "nfs", "ReadWriteOnce", "4Gi"
	cfg.RepoWorkspaceClass, cfg.RepoWorkspaceSize = "longhorn", "12Gi"

	b := deploymentBuiltin(cfg, nil)
	if b.Sessions.StorageClass != "nfs" || b.Sessions.AccessMode != "ReadWriteOnce" || b.Sessions.Size != "4Gi" || b.Repos.Class != "longhorn" || b.Repos.Size != "12Gi" {
		t.Fatalf("without GitHub: %+v", b)
	}

	gh := github.New()
	gh.SetRepoWorkspaceDefaults(cfg.RepoWorkspaceSize, cfg.RepoWorkspaceClass)
	gh.SetGlobal(func() (integrations.Config, bool) {
		return integrations.Config{Public: map[string]any{"repo_workspace_size": "30Gi", "repo_workspace_class": "nfs"}}, true
	})
	b = deploymentBuiltin(cfg, gh)
	if b.Repos.Class != "nfs" || b.Repos.Size != "30Gi" {
		t.Errorf("GitHub's keys must win: %+v", b.Repos)
	}
	if b.Sessions.Size != "4Gi" {
		t.Errorf("sessions must stay the environment's: %+v", b.Sessions)
	}
}
