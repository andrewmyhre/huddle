package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	intvolumes "github.com/andrewmyhre/huddle/integrations/volumes"
)

// volumesConfigReader reads a project's stored volumes config for the kind's
// SessionMounts (IMM-3029). An organization that has not installed the kind,
// or has turned it off, reads as no config, so its sessions get no mounts.
type volumesConfigReader struct{ q *sqlc.Queries }

var _ intvolumes.ConfigReader = volumesConfigReader{}

func (r volumesConfigReader) ProjectConfig(ctx context.Context, organizationID, projectID string) (map[string]any, error) {
	var org, project pgtype.UUID
	if err := org.Scan(organizationID); err != nil {
		return nil, err
	}
	if err := project.Scan(projectID); err != nil {
		return nil, err
	}
	integ, err := r.q.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: intvolumes.Kind})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !integ.Enabled) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	row, err := r.q.GetProjectIntegrationConfig(ctx, sqlc.GetProjectIntegrationConfigParams{ProjectID: project, IntegrationID: integ.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if err := json.Unmarshal(row.Config, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// registerVolumesKind registers the volumes kind when the cluster
// provisioner can make extra claims. It is registered whether or not the
// operator turned it on, so the kinds list reports its global status ("not
// present") and an operator can see why it is off; the kind itself refuses
// every save and mounts nothing until its global config says enabled. The
// global config is loaded after registration, hence the function.
func registerVolumesKind(reg *integrations.Registry, prov any, global func() *integrations.GlobalConfig, q *sqlc.Queries) error {
	p, ok := prov.(intvolumes.Provisioner)
	if !ok {
		return nil
	}
	return reg.Register(intvolumes.New(p, func() (integrations.Config, bool) { return global().Config(intvolumes.Kind) }, volumesConfigReader{q: q}))
}
