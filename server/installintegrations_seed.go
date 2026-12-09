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

// BuiltinSeedActor is the actor of the audit row of a seed.
const BuiltinSeedActor = "system:seed"

// The outcomes of SeedVolumesBuiltin.
const (
	// SeedWritten: the global row had no builtin and now has the seed.
	SeedWritten = "written"
	// SeedPresent: the global row already has a builtin; nothing changed.
	SeedPresent = "present"
	// SeedSetByDeployment: the environment supplies the Volumes global config,
	// which cannot be written to; the seed stays the in-memory fallback.
	SeedSetByDeployment = "set_by_deployment"
)

// SeedVolumesBuiltin writes the first `builtin` of the Volumes kind's global
// config (IMM-3151, ADR 0004 section 3.3 part B). The seed is keyed on the
// absence of the `builtin` key, not of the row: a row the owner already filled
// with classes and org_cap gets its builtin added and nothing else changed; no
// row at all gets one holding only the builtin. A seed that does not pass the
// kind's own checks (a class the platform does not admit) writes nothing and is
// returned as an error, as a save of it would be refused.
//
// While the deployment supplies the kind's global config (HUDDLE_INTEGRATION_
// VOLUMES_CONFIG) it cannot be written, so nothing is stored and the caller
// keeps the seed as the kind's in-memory fallback: the claims are made as they
// always were. Writing is for the stored path only.
func (a *InstallIntegrationsAPI) SeedVolumesBuiltin(ctx context.Context, builtin map[string]any) (string, error) {
	if a.q == nil || a.global == nil {
		return "", errors.New("no install integration store")
	}
	const kind = integrations.KindVolumes
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.global.SetByDeployment(kind) {
		return SeedSetByDeployment, nil
	}
	var public map[string]any
	var outcome string
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		if _, err := q.LockInstallIntegration(ctx, kind); err != nil {
			return fmt.Errorf("lock the install integration: %w", err)
		}
		arg := sqlc.UpsertInstallIntegrationParams{Kind: kind, SecretsVersion: integrationSecretsVersion, UpdatedBy: BuiltinSeedActor}
		public = map[string]any{}
		prev, err := q.GetInstallIntegration(ctx, kind)
		switch {
		case err == nil:
			if public, err = publicOf(prev.Config); err != nil {
				return fmt.Errorf("read the stored config: %w", err)
			}
			if intvolumes.HasBuiltin(public) {
				outcome = SeedPresent
				return nil
			}
			arg.SecretsCiphertext, arg.SecretsVersion, arg.UpdatedBy = prev.SecretsCiphertext, prev.SecretsVersion, prev.UpdatedBy
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("read the install integration: %w", err)
		}
		public["builtin"] = builtin
		if err := integrations.Check(ctx, a.reg, kind, public, nil); err != nil {
			return fmt.Errorf("the seed is not a valid builtin: %w", err)
		}
		if arg.Config, err = json.Marshal(public); err != nil {
			return fmt.Errorf("encode the config: %w", err)
		}
		if _, err := q.UpsertInstallIntegration(ctx, arg); err != nil {
			return fmt.Errorf("store the install integration: %w", err)
		}
		outcome = SeedWritten
		return a.audit(ctx, q, BuiltinSeedActor, "patch", kind, "builtin from environment")
	})
	if err != nil {
		return "", err
	}
	if outcome == SeedWritten {
		if err := a.global.SetStored(ctx, a.reg, kind, public, nil); err != nil {
			a.log.Warn("seeded builtin volume settings stored but not applied", zap.Error(err))
		}
	}
	return outcome, nil
}
