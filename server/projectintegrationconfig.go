package server

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
)

// A project's own config for an organization integration (IMM-3025, ADR 0004
// section 3.3 as amended): for a kind that lists the project level, one
// project_integration_configs row per project and kind, validated on write
// against the kind's project-level JSON Schema. Reading is every member's
// (ProjectIntegrations: Read) and shows the public values and which secrets
// are set, never a secret; writing is ProjectIntegrations: Create and removing
// is Delete (a Project Manager), the same rights as linking, because nobody
// holds a Patch. The integration is looked up in the project's own
// organization, so a manager cannot reach another organization's, and it must
// be installed and enabled there. A save keeps a secret it leaves out. Each
// save and removal writes the organization's audit row in the same transaction,
// under the same organization lock as the links.

// ProjectIntegrationConfig is one project-level config as read. No secret is
// in it.
type ProjectIntegrationConfig struct {
	Kind       string         `json:"kind"`
	Configured bool           `json:"configured" doc:"Whether the project has saved config for the kind. False: config is empty and no secret is set."`
	Config     map[string]any `json:"config" doc:"The public properties."`
	SecretsSet []string       `json:"secrets_set" doc:"The names of the secret properties that have a stored value. A secret is never returned."`
	// SecretsError is set only in the project list.
	SecretsError bool       `json:"secrets_error,omitempty" doc:"True when the stored secrets could not be opened (for example after a key change): secrets_set is then empty and the secrets must be entered again."`
	UpdatedBy    string     `json:"updated_by,omitempty"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
}

// ProjectIntegrationConfigOutput is the answer of GET and PUT.
type ProjectIntegrationConfigOutput struct {
	Body ProjectIntegrationConfig
}

// ProjectIntegrationConfigInput names one project-level config.
type ProjectIntegrationConfigInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Kind      string `path:"kind" doc:"The integration kind."`
}

// SetProjectIntegrationConfigInput is the request of PUT .../config/{kind}.
type SetProjectIntegrationConfigInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Kind      string `path:"kind" doc:"The integration kind."`
	Body      struct {
		Config  map[string]any    `json:"config,omitempty" doc:"The public properties of the kind's project-level schema, by name. Replaces the stored config, except the properties the server sets (readOnly)."`
		Secrets map[string]string `json:"secrets,omitempty" doc:"The secret (writeOnly) properties of the project-level schema, by name. Write-only. A property left out or empty keeps its stored value."`
		// ExpectedUpdatedAt is optimistic concurrency (IMM-3031): the updated_at
		// the caller last read.
		ExpectedUpdatedAt *time.Time `json:"expected_updated_at,omitempty" doc:"Optional. The updated_at the caller last read, or the zero time (0001-01-01T00:00:00Z) to say none was saved. When it is given and the stored config has changed since (or exists, for the zero time), nothing is written and the answer is 409. Left out, the save replaces whatever is stored."`
	}
}

// ProjectConfigurableIntegration is an enabled organization integration whose
// kind lists the project level, with its schema and the project's config.
type ProjectConfigurableIntegration struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Schema      map[string]any `json:"schema" doc:"The kind's project-level JSON Schema. writeOnly properties are secrets; readOnly ones are set by the server."`
	ProjectIntegrationConfig
}

// configTarget is the organization's installed, enabled integration of a kind
// that lists the project level, for a project.
type configTarget struct {
	org   pgtype.UUID
	row   sqlc.OrganizationIntegration
	integ integrations.Integration
	sc    *integrations.Schema
}

func (a *ProjectIntegrationsAPI) configTarget(ctx context.Context, project pgtype.UUID, kind string) (*configTarget, error) {
	p, err := a.store.GetProject(ctx, project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	integ, err := a.reg.Get(kind)
	if err != nil {
		return nil, huma.Error404NotFound("there is no integration of kind " + quoteKind(kind))
	}
	sc, ok := a.reg.Schema(kind, integrations.LevelProject)
	if !ok {
		return nil, errIntegration(quoteKind(kind) + " has no project-level config")
	}
	row, err := a.store.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: p.OrganizationID, Kind: kind})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error404NotFound("this project's organization has not installed " + quoteKind(kind))
	} else if err != nil {
		return nil, a.internal(ctx, "read the organization integration", err)
	}
	if !row.Enabled {
		return nil, errIntegration(quoteKind(kind) + " is turned off for this organization")
	}
	return &configTarget{org: p.OrganizationID, row: row, integ: integ, sc: sc}, nil
}

func (a *ProjectIntegrationsAPI) configAnswer(kind string, r *sqlc.ProjectIntegrationConfig, lenient bool) (ProjectIntegrationConfig, error) {
	out := ProjectIntegrationConfig{Kind: kind, Config: map[string]any{}, SecretsSet: []string{}}
	if r == nil {
		return out, nil
	}
	cfg, err := publicOf(r.Config)
	if err != nil {
		return out, err
	}
	at := r.UpdatedAt.Time
	out.Configured, out.Config, out.UpdatedBy, out.UpdatedAt = true, cfg, r.UpdatedBy, &at
	secrets, err := a.openConfigSecrets(r)
	switch {
	case err != nil && lenient:
		// The list must not fail for one row whose box does not open.
		a.log.Warn("open the stored project secrets failed", zap.String("kind", kind), zap.String("config", uuidString(r.ID)), zap.Error(err))
		out.SecretsError = true
	case err != nil:
		return out, err
	default:
		out.SecretsSet = setNames(secrets)
	}
	return out, nil
}

func (a *ProjectIntegrationsAPI) openConfigSecrets(r *sqlc.ProjectIntegrationConfig) (map[string]string, error) {
	return openMap(a.box, projectIntegrationAAD(r.ID, projectIntegrationColSecrets), r.SecretsCiphertext)
}

// configuredFor builds the List entries for the enabled integrations of the
// organization that list the project level.
func (a *ProjectIntegrationsAPI) configurable(ctx context.Context, project pgtype.UUID, rows []sqlc.OrganizationIntegration) ([]ProjectConfigurableIntegration, error) {
	out := []ProjectConfigurableIntegration{}
	var saved map[string]sqlc.ProjectIntegrationConfig
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		integ, err := a.reg.Get(r.Kind)
		if err != nil {
			continue
		}
		sc, ok := a.reg.Schema(r.Kind, integrations.LevelProject)
		if !ok {
			continue
		}
		if saved == nil {
			cfgs, err := a.store.ListProjectIntegrationConfigs(ctx, project)
			if err != nil {
				return nil, a.internal(ctx, "list the project integration configs", err)
			}
			saved = map[string]sqlc.ProjectIntegrationConfig{}
			for _, c := range cfgs {
				saved[c.IntegrationKind] = sqlc.ProjectIntegrationConfig{ID: c.ID, ProjectID: c.ProjectID, IntegrationID: c.IntegrationID, Config: c.Config,
					SecretsCiphertext: c.SecretsCiphertext, SecretsVersion: c.SecretsVersion, UpdatedBy: c.UpdatedBy, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
			}
		}
		var cur *sqlc.ProjectIntegrationConfig
		if c, ok := saved[r.Kind]; ok {
			cur = &c
		}
		ans, err := a.configAnswer(r.Kind, cur, true)
		if err != nil {
			return nil, a.internal(ctx, "read a project integration config", err)
		}
		var doc map[string]any
		if err := json.Unmarshal(sc.Raw(), &doc); err != nil {
			return nil, a.internal(ctx, "read an integration schema", err)
		}
		d := integ.Display()
		name := d.Name
		if name == "" {
			name = r.Kind
		}
		out = append(out, ProjectConfigurableIntegration{Name: name, Description: d.Description, Schema: doc, ProjectIntegrationConfig: ans})
	}
	return out, nil
}

// GetConfig is GET /api/v1/projects/{projectID}/integrations/config/{kind}.
func (a *ProjectIntegrationsAPI) GetConfig(ctx context.Context, in *ProjectIntegrationConfigInput) (*ProjectIntegrationConfigOutput, error) {
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	t, err := a.configTarget(ctx, project, in.Kind)
	if err != nil {
		return nil, err
	}
	row, err := a.store.GetProjectIntegrationConfig(ctx, sqlc.GetProjectIntegrationConfigParams{ProjectID: project, IntegrationID: t.row.ID})
	var cur *sqlc.ProjectIntegrationConfig
	switch {
	case err == nil:
		cur = &row
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, a.internal(ctx, "read the project integration config", err)
	}
	ans, err := a.configAnswer(in.Kind, cur, false)
	if err != nil {
		return nil, a.internal(ctx, "read the project integration config", err)
	}
	return &ProjectIntegrationConfigOutput{Body: ans}, nil
}

// errConfigChanged is the fixed 409 text of a save made from a stale read.
const errConfigChanged = "this config changed since it was read; reload it and try again"

// sameConfigVersion compares the caller's expected updated_at with the stored
// row (to the microsecond, which is what the database keeps). The zero time
// means "nothing was saved".
func sameConfigVersion(want *time.Time, prev sqlc.ProjectIntegrationConfig, had bool) bool {
	if want.IsZero() {
		return !had
	}
	return had && want.Truncate(time.Microsecond).Equal(prev.UpdatedAt.Time.Truncate(time.Microsecond))
}

// SetConfig is PUT /api/v1/projects/{projectID}/integrations/config/{kind}.
func (a *ProjectIntegrationsAPI) SetConfig(ctx context.Context, in *SetProjectIntegrationConfigInput) (*ProjectIntegrationConfigOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can change a project's integration config")
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	t, err := a.configTarget(ctx, project, in.Kind)
	if err != nil {
		return nil, err
	}
	var out *ProjectIntegrationConfigOutput
	err = a.store.inTx(ctx, func(tx projectIntegrationTx) error {
		if _, err := tx.LockOrganizationForIntegrations(ctx, t.org); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchOrganization()
		} else if err != nil {
			return a.internal(ctx, "lock organization", err)
		}
		// Hold the project row against a concurrent delete, so a guard that
		// provisions claims cannot do it for a project that vanishes.
		if pr, err := tx.LockProjectForShare(ctx, project); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchProject()
		} else if err != nil {
			return a.internal(ctx, "lock project", err)
		} else if pr.OrganizationID != t.org {
			return errIntegration("the project changed organization while saving; try again")
		}
		// The integration may have been removed or turned off since the lookup.
		cur, err := tx.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: t.org, Kind: in.Kind})
		if errors.Is(err, pgx.ErrNoRows) {
			return huma.Error404NotFound("this project's organization has not installed " + quoteKind(in.Kind))
		} else if err != nil {
			return a.internal(ctx, "read the organization integration", err)
		}
		if cur.ID != t.row.ID || !cur.Enabled {
			return errIntegration(quoteKind(in.Kind) + " changed while saving; try again")
		}
		prev, err := tx.GetProjectIntegrationConfig(ctx, sqlc.GetProjectIntegrationConfigParams{ProjectID: project, IntegrationID: cur.ID})
		had := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return a.internal(ctx, "read the project integration config", err)
		}
		// Checked under the organization lock, before any hook acts on the outside world.
		if want := in.Body.ExpectedUpdatedAt; want != nil {
			if !sameConfigVersion(want, prev, had) {
				return huma.Error409Conflict(errConfigChanged)
			}
		}
		id := prev.ID
		var old map[string]any
		var stored map[string]string
		if had {
			if old, err = publicOf(prev.Config); err != nil {
				return a.internal(ctx, "read the stored config", err)
			}
			if stored, err = a.openConfigSecrets(&prev); err != nil {
				return a.internal(ctx, "open the stored project secrets", err)
			}
		} else if id, err = newUUID(); err != nil {
			return a.internal(ctx, "mint config id", err)
		}
		doc, err := resolveLevel(ctx, t.integ, integrations.LevelProject, t.sc, levelRequest{Config: in.Body.Config, Secrets: in.Body.Secrets}, old, stored)
		if err != nil {
			return err
		}
		if g, ok := t.integ.(integrations.ProjectConfigGuard); ok {
			in, err := a.guardInput(ctx, tx, t.org, project, cur.ID, old, doc.Public)
			if err != nil {
				return err
			}
			pub, err := g.GuardProjectConfig(ctx, in)
			if err != nil {
				return a.guardError(ctx, in.ProjectID, err)
			}
			doc.Public = pub
		}
		raw, err := json.Marshal(doc.Public)
		if err != nil || len(raw) > maxIntegrationConfig {
			return errIntegration("config is not valid JSON or is too large")
		}
		arg := sqlc.UpsertProjectIntegrationConfigParams{ID: id, ProjectID: project, IntegrationID: cur.ID, Config: raw,
			SecretsVersion: integrationSecretsVersion, UpdatedBy: s.UserID}
		if arg.SecretsCiphertext, err = sealMap(a.box, projectIntegrationAAD(id, projectIntegrationColSecrets), doc.Secrets); err != nil {
			return a.internal(ctx, "seal the project secrets", err)
		}
		row, err := tx.UpsertProjectIntegrationConfig(ctx, arg)
		if err != nil {
			return a.internal(ctx, "store the project integration config", err)
		}
		if err := a.auditConfig(ctx, tx, t.org, s.UserID, "set", in.Kind, project); err != nil {
			return err
		}
		ans, err := a.configAnswer(in.Kind, &row, false)
		if err != nil {
			return a.internal(ctx, "read the project integration config", err)
		}
		out = &ProjectIntegrationConfigOutput{Body: ans}
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project integration config changed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("kind", in.Kind), zap.String("by", s.UserID))
	return out, nil
}

// DeleteConfig is DELETE /api/v1/projects/{projectID}/integrations/config/{kind}:
// it removes the project's saved config and the sealed secrets with it.
func (a *ProjectIntegrationsAPI) DeleteConfig(ctx context.Context, in *ProjectIntegrationConfigInput) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can remove a project's integration config")
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	p, err := a.store.GetProject(ctx, project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	err = a.store.inTx(ctx, func(tx projectIntegrationTx) error {
		if _, err := tx.LockOrganizationForIntegrations(ctx, p.OrganizationID); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchOrganization()
		} else if err != nil {
			return a.internal(ctx, "lock organization", err)
		}
		cur, err := tx.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: p.OrganizationID, Kind: in.Kind})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchConfig()
		} else if err != nil {
			return a.internal(ctx, "read the organization integration", err)
		}
		if g, ok := a.regKind(in.Kind).(integrations.ProjectConfigGuard); ok {
			prev, err := tx.GetProjectIntegrationConfig(ctx, sqlc.GetProjectIntegrationConfigParams{ProjectID: project, IntegrationID: cur.ID})
			if err == nil {
				old, err := publicOf(prev.Config)
				if err != nil {
					return a.internal(ctx, "read the stored config", err)
				}
				if err := g.GuardProjectConfigRemove(ctx, integrations.ProjectConfigSave{OrganizationID: uuidString(p.OrganizationID), ProjectID: uuidString(project), Old: old}); err != nil {
					return a.guardError(ctx, uuidString(project), err)
				}
			}
		}
		n, err := tx.DeleteProjectIntegrationConfig(ctx, sqlc.DeleteProjectIntegrationConfigParams{ProjectID: project, IntegrationID: cur.ID})
		if err != nil {
			return a.internal(ctx, "delete the project integration config", err)
		}
		if n == 0 {
			return errNoSuchConfig()
		}
		return a.auditConfig(ctx, tx, p.OrganizationID, s.UserID, "delete", in.Kind, project)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project integration config removed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("kind", in.Kind), zap.String("by", s.UserID))
	return &struct{}{}, nil
}

func errNoSuchConfig() error {
	return huma.Error404NotFound("this project has saved no config for that integration")
}

// auditConfig writes the organization's audit row for a project config save
// or removal. The subject names the kind and the project, never a value.
func (a *ProjectIntegrationsAPI) auditConfig(ctx context.Context, tx projectIntegrationTx, org pgtype.UUID, actor, action, kind string, project pgtype.UUID) error {
	auditID, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := tx.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: auditID, OrganizationID: org, Actor: actor,
		Kind: "integration", Action: action, Subject: truncateRunes(kind+" project config "+uuidString(project), 200)}); err != nil {
		return a.internal(ctx, "write organization audit event", err)
	}
	return nil
}

// regKind is the registered integration of kind, or nil.
func (a *ProjectIntegrationsAPI) regKind(kind string) integrations.Integration {
	i, err := a.reg.Get(kind)
	if err != nil {
		return nil
	}
	return i
}

// guardInput gathers what a ProjectConfigGuard sees: the other projects'
// stored configs of the kind, read under the organization lock the save holds.
func (a *ProjectIntegrationsAPI) guardInput(ctx context.Context, tx projectIntegrationTx, org, project, integration pgtype.UUID,
	old, next map[string]any) (integrations.ProjectConfigSave, error) {
	in := integrations.ProjectConfigSave{OrganizationID: uuidString(org), ProjectID: uuidString(project), Old: old, New: next}
	rows, err := tx.ListOtherProjectIntegrationConfigs(ctx, sqlc.ListOtherProjectIntegrationConfigsParams{IntegrationID: integration, ProjectID: project})
	if err != nil {
		return in, a.internal(ctx, "list the organization's project configs", err)
	}
	for _, r := range rows {
		pub, err := publicOf(r.Config)
		if err != nil {
			return in, a.internal(ctx, "read a stored config", err)
		}
		in.Others = append(in.Others, integrations.StoredProjectConfig{ProjectID: uuidString(r.ProjectID), Public: pub})
	}
	return in, nil
}

// guardError answers a guard's error: a Refusal is the user's (422), anything
// else is the kind's backend failing (502), logged and not detailed.
func (a *ProjectIntegrationsAPI) guardError(ctx context.Context, project string, err error) error {
	var r integrations.Refusal
	if errors.As(err, &r) {
		return errIntegration(string(r))
	}
	if a.log != nil {
		a.log.Error("project integration config guard failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", project), zap.Error(err))
	}
	return huma.Error502BadGateway("the change was not saved: the storage could not be set up; try again")
}
