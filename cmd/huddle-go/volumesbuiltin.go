package main

import (
	"context"
	"sync/atomic"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
	intvolumes "github.com/andrewmyhre/huddle/integrations/volumes"
	"github.com/andrewmyhre/huddle/server"
	"github.com/andrewmyhre/huddle/settings"
	"github.com/andrewmyhre/huddle/volumes"
)

// The built-in volume settings (IMM-3151). The provisioners are built before
// the integration kinds exist, so they ask this indirection, which the kinds
// fill in once they are built. Until then (and where the Volumes kind is not
// registered) they use the configuration they were built with.
var builtinResolver atomic.Pointer[volumes.BuiltinResolver]

func resolveBuiltin() (volumes.Builtin, bool) {
	if r := builtinResolver.Load(); r != nil {
		return (*r)()
	}
	return volumes.Builtin{}, false
}

// builtinSetter is a provisioner that takes the built-in settings.
type builtinSetter interface{ SetBuiltin(volumes.BuiltinResolver) }

// deploymentBuiltin is the deployment's own values for the built-in volumes: the
// HUDDLE_VOLUMES_SESSIONS_* and HUDDLE_REPO_WORKSPACE_* settings, and, for the
// repository workspace, the GitHub integration's repo_workspace_* keys, which
// win as they always did (gh.RepoWorkspace folds them over the same defaults).
func deploymentBuiltin(cfg settings.Config, gh *github.GitHub) volumes.Builtin {
	size, class := cfg.RepoWorkspaceSize, cfg.RepoWorkspaceClass
	if gh != nil {
		size, class = gh.RepoWorkspace()
	}
	return volumes.Builtin{
		Sessions: volumes.Volume{StorageClass: cfg.SessionsStorageClass, AccessMode: cfg.SessionsAccessMode, Size: cfg.SessionsSize},
		Repos:    volumes.SessionRepos{Size: size, Class: class},
	}
}

// startBuiltinVolumes makes the Volumes kind the source of the sessions and
// repository workspace settings, then seeds its global `builtin` when it has
// none. It runs after the stored global config is loaded and the GitHub kind
// has its defaults.
func startBuiltinVolumes(ctx context.Context, cfg settings.Config, kinds *integrations.Registry, store *server.InstallIntegrationsAPI, log *zap.Logger) {
	vk, err := kinds.Get(intvolumes.Kind)
	if err != nil {
		return
	}
	k, ok := vk.(*intvolumes.Integration)
	if !ok {
		return
	}
	var gh *github.GitHub
	if i, err := kinds.Get(integrations.KindGitHub); err == nil {
		gh, _ = i.(*github.GitHub)
	}
	seed := deploymentBuiltin(cfg, gh)
	k.SetBuiltinFallback(seed)
	var r volumes.BuiltinResolver = k.Builtin
	builtinResolver.Store(&r)

	outcome, err := store.SeedVolumesBuiltin(ctx, intvolumes.BuiltinPublic(seed))
	switch {
	case err != nil:
		log.Warn("the built-in volume settings were not seeded; the environment's values stay in use", zap.Error(err))
	case outcome == server.SeedWritten:
		log.Info("built-in volume settings seeded from the environment; edit them in Settings, Integrations, Volumes (the HUDDLE_VOLUMES_SESSIONS_* and HUDDLE_REPO_WORKSPACE_* values are now seed only)")
	case outcome == server.SeedPresent:
		log.Info("built-in volume settings come from Settings, Integrations, Volumes; the HUDDLE_VOLUMES_SESSIONS_* and HUDDLE_REPO_WORKSPACE_* values are ignored")
	case outcome == server.SeedSetByDeployment:
		log.Warn("the deployment supplies the Volumes global config, so the built-in volume settings cannot be stored: the environment's values stay in use (a builtin in HUDDLE_INTEGRATION_VOLUMES_CONFIG wins)")
	}
}
