package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	intvolumes "github.com/andrewmyhre/huddle/integrations/volumes"
)

// The outcomes of SeedVolumesBuiltin.
const (
	// SeedWritten: the Volumes global config had no builtin and now has the seed.
	SeedWritten = "written"
	// SeedPresent: it already has a builtin; nothing changed.
	SeedPresent = "present"
)

// The GitHub global properties that folded into the Volumes builtin.repos
// (IMM-3151). They stay in the GitHub schema, deprecated (an environment
// config or a stored row of another pod may still name them, and the schema
// refuses unknown properties), but the seed removes them from the stored row.
var githubRepoWorkspaceKeys = []string{"repo_workspace_size", "repo_workspace_class"}

// SeedVolumesBuiltin writes the first `builtin` of the Volumes kind's global
// config (IMM-3151, ADR 0004 section 3.3 part B). It runs at startup after
// Load, so a legacy row is already settled and an environment seed already
// stored. The seed is keyed on the absence of the `builtin` key, not of the
// row: a row that already has classes and org_cap keeps them (and its source
// and author), no row at all gets one with source 'seed'. In the same
// transaction, under the kinds' advisory locks (so two pods starting together
// write it once), the GitHub row loses its repo_workspace_* keys, which are
// what the seed took the repository workspace values from. The audit action is
// 'seed'. A seed that fails the kind's own checks (a class the platform does
// not admit) writes nothing and is returned as an error.
func (a *InstallIntegrationsAPI) SeedVolumesBuiltin(ctx context.Context, builtin map[string]any) (string, error) {
	if a.q == nil || a.global == nil {
		return "", errors.New("no install integration store")
	}
	const kind = integrations.KindVolumes
	a.mu.Lock()
	defer a.mu.Unlock()
	var row, ghRow sqlc.InstallIntegration
	var ghChanged bool
	var outcome string
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		if _, err := q.LockInstallIntegration(ctx, kind); err != nil {
			return fmt.Errorf("lock the install integration: %w", err)
		}
		arg := sqlc.UpsertInstallIntegrationParams{Kind: kind, SecretsVersion: integrationSecretsVersion, UpdatedBy: systemSeedActor, Source: installSourceSeed}
		public := map[string]any{}
		prev, err := q.GetInstallIntegration(ctx, kind)
		switch {
		case err == nil:
			if prev.Source == installSourceLegacy {
				return errors.New("the stored Volumes config is not settled yet")
			}
			if public, err = publicOf(prev.Config); err != nil {
				return fmt.Errorf("read the stored config: %w", err)
			}
			if intvolumes.HasBuiltin(public) {
				outcome = SeedPresent
				return nil
			}
			arg.SecretsCiphertext, arg.SecretsVersion, arg.UpdatedBy, arg.Source = prev.SecretsCiphertext, prev.SecretsVersion, prev.UpdatedBy, prev.Source
		case errors.Is(err, pgx.ErrNoRows):
			// No row: the environment's value, when it supplied one that was
			// not stored, stays the base, so the seed never shadows it.
			if env, ok := a.global.EnvSeed(kind); ok {
				public = env.Public
				if intvolumes.HasBuiltin(public) {
					outcome = SeedPresent
					return nil
				}
			}
		default:
			return fmt.Errorf("read the install integration: %w", err)
		}
		merged := make(map[string]any, len(public)+1)
		for k, v := range public {
			merged[k] = v
		}
		merged["builtin"] = builtin
		if err := integrations.Check(ctx, a.reg, kind, merged, nil); err != nil {
			return fmt.Errorf("the seed is not a valid builtin: %w", err)
		}
		if arg.Config, err = json.Marshal(merged); err != nil {
			return fmt.Errorf("encode the config: %w", err)
		}
		if row, err = q.UpsertInstallIntegration(ctx, arg); err != nil {
			return fmt.Errorf("store the install integration: %w", err)
		}
		// The GitHub row's repo_workspace_* keys fold into builtin.repos.
		if _, err := q.LockInstallIntegration(ctx, integrations.KindGitHub); err != nil {
			return fmt.Errorf("lock the github install integration: %w", err)
		}
		gh, err := q.GetInstallIntegration(ctx, integrations.KindGitHub)
		switch {
		case err == nil:
			cfg, err := publicOf(gh.Config)
			if err != nil {
				return fmt.Errorf("read the stored github config: %w", err)
			}
			for _, k := range githubRepoWorkspaceKeys {
				if _, ok := cfg[k]; ok {
					delete(cfg, k)
					ghChanged = true
				}
			}
			if ghChanged {
				raw, err := json.Marshal(cfg)
				if err != nil {
					return fmt.Errorf("encode the github config: %w", err)
				}
				if ghRow, err = q.UpsertInstallIntegration(ctx, sqlc.UpsertInstallIntegrationParams{Kind: gh.Kind, Config: raw, SecretsCiphertext: gh.SecretsCiphertext,
					SecretsVersion: gh.SecretsVersion, UpdatedBy: gh.UpdatedBy, Source: gh.Source}); err != nil {
					return fmt.Errorf("store the github install integration: %w", err)
				}
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("read the github install integration: %w", err)
		}
		outcome = SeedWritten
		detail := "builtin from environment"
		if ghChanged {
			detail += "; repo_workspace_* moved out of the github config"
		}
		return a.audit(ctx, q, systemSeedActor, "seed", kind, detail)
	})
	if err != nil {
		return "", err
	}
	if outcome == SeedWritten {
		a.loadRow(ctx, row)
		if ghChanged {
			a.loadRow(ctx, ghRow)
		}
		a.log.Info("builtin volume settings stored", zap.String("kind", integrations.KindVolumes), zap.Bool("github_keys_removed", ghChanged))
	}
	return outcome, nil
}
