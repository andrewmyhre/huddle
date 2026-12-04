package server

import (
	"context"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/integrations"
)

// The storage classes a project may pick for a volume (IMM-3031, epic
// IMM-3023): GET /api/v1/projects/{projectID}/integrations/volumes/classes.
// A thin read over the volumes kind's ClassLister, so the form offers only
// what the cluster has and the operator allows, never a name the client
// guessed. Every member reads it (ProjectIntegrations: Read): it names
// classes and size limits, no volume and no credential. The kind must be
// installed and turned on for the project's organization, the same as for its
// config.

// classesTimeout bounds the cluster call that lists the classes.
const classesTimeout = 15 * time.Second

// ProjectVolumeClass is one class a volume may use.
type ProjectVolumeClass struct {
	Name        string `json:"name"`
	Provisioner string `json:"provisioner" doc:"The storage driver behind the class, such as driver.longhorn.io."`
	Default     bool   `json:"default" doc:"Whether it is the cluster's default class."`
	Smallest    string `json:"smallest" doc:"The smallest volume of this class, a quantity such as 1Gi."`
	Largest     string `json:"largest" doc:"The largest volume of this class, a quantity such as 50Gi."`
}

// ProjectVolumeClassesOutput is the answer of the classes route.
type ProjectVolumeClassesOutput struct {
	Body struct {
		Classes []ProjectVolumeClass `json:"classes" doc:"The classes the cluster has and the global config allows, by name."`
	}
}

// VolumeClasses is GET /api/v1/projects/{projectID}/integrations/volumes/classes.
func (a *ProjectIntegrationsAPI) VolumeClasses(ctx context.Context, in *ProjectIntegrationsInput) (*ProjectVolumeClassesOutput, error) {
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	t, err := a.configTarget(ctx, project, integrations.KindVolumes)
	if err != nil {
		return nil, err
	}
	lister, ok := t.integ.(integrations.ClassLister)
	if !ok {
		return nil, errIntegration(quoteKind(integrations.KindVolumes) + " offers no storage classes")
	}
	cctx, cancel := context.WithTimeout(ctx, classesTimeout)
	defer cancel()
	offers, err := lister.OfferedClasses(cctx)
	if err != nil {
		a.log.Warn("list storage classes failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error502BadGateway("the cluster's storage classes could not be listed; try again")
	}
	out := &ProjectVolumeClassesOutput{}
	out.Body.Classes = make([]ProjectVolumeClass, 0, len(offers))
	for _, o := range offers {
		out.Body.Classes = append(out.Body.Classes, ProjectVolumeClass{Name: o.Name, Provisioner: o.Provisioner, Default: o.Default, Smallest: o.Smallest, Largest: o.Largest})
	}
	return out, nil
}
