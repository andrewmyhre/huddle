package server

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// The install's resource ceiling (IMM-3094): the most a profile or a workflow
// step may raise a pod's memory limit, memory request and cpu limit to. Only
// the global Admin sets it (HarnessImages: Patch, as the image resources it
// bounds), because a Project Manager, an Org Admin or a Workflow Manager sets
// profiles and steps, and any Contributor's dispatch or run launches them, on
// a quota every tenant shares. An unset field has no ceiling: an override may
// not go above the launch image's own value for it.

// resourceCeilingStore is what the routes read and write through.
type resourceCeilingStore interface {
	GetInstallResourceCeiling(ctx context.Context) (sqlc.GetInstallResourceCeilingRow, error)
	SetInstallResourceCeiling(ctx context.Context, arg sqlc.SetInstallResourceCeilingParams) error
}

// ResourceCeilingAPI serves the ceiling routes and answers the launch and the
// profile and step saves what it is.
type ResourceCeilingAPI struct {
	store resourceCeilingStore
	// image reads a catalog image's pod resources (HarnessImageAPI.ImageResources):
	// the stock image's, what a save is held to when there is no ceiling.
	image func(ctx context.Context, imageID string) (runtime.Resources, error)
	log   *zap.Logger
}

// NewResourceCeilingAPI returns the handlers. pool is used only when a handler
// runs, so the OpenAPI command passes nil.
func NewResourceCeilingAPI(pool *pgxpool.Pool, log *zap.Logger) *ResourceCeilingAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &ResourceCeilingAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = sqlc.New(pool)
	}
	return a
}

// WithImageResources has a save read the stock image's resources with read
// (HarnessImageAPI.ImageResources); nil holds it to the driver's defaults.
func (a *ResourceCeilingAPI) WithImageResources(read func(ctx context.Context, imageID string) (runtime.Resources, error)) *ResourceCeilingAPI {
	a.image = read
	return a
}

// Ceiling is the install's ceiling as it is now: the zero Resources (no
// ceiling in any field) when none is set.
func (a *ResourceCeilingAPI) Ceiling(ctx context.Context) (runtime.Resources, error) {
	row, err := a.store.GetInstallResourceCeiling(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return runtime.Resources{}, nil
	}
	if err != nil {
		return runtime.Resources{}, err
	}
	return resourcesOf(row.MemoryLimit, row.MemoryRequest, row.CpuLimit), nil
}

// Bounds is what a profile or step save is held to: the stock image's
// resources and the ceiling, as resourceBounds combines them.
func (a *ResourceCeilingAPI) Bounds(ctx context.Context) (image, ceiling runtime.Resources, err error) {
	if ceiling, err = a.Ceiling(ctx); err != nil {
		return runtime.Resources{}, runtime.Resources{}, err
	}
	if a.image != nil {
		if image, err = a.image(ctx, StockImageID); err != nil {
			return runtime.Resources{}, runtime.Resources{}, err
		}
	}
	return image, ceiling, nil
}

// ResourceCeilingBody is the ceiling's fields.
type ResourceCeilingBody struct {
	MemoryLimit   string `json:"memory_limit" doc:"The most memory limit a profile or step may set, a Kubernetes quantity such as 6Gi, at most 8Gi. Empty: no ceiling, so it may not go above the image's own."`
	MemoryRequest string `json:"memory_request" doc:"The most memory request a profile or step may set. Empty: no ceiling, so it may not go above the image's own."`
	CPULimit      string `json:"cpu_limit" doc:"The most cpu limit a profile or step may set, a Kubernetes quantity such as 2 or 1500m, at most 4. Empty: no ceiling, so it may not go above the image's own."`
}

// ResourceCeilingOutput is the ceiling.
type ResourceCeilingOutput struct {
	Body ResourceCeilingBody
}

// SetResourceCeilingInput is the request of PUT /api/v1/admin/resource-ceiling.
type SetResourceCeilingInput struct {
	Body struct {
		MemoryLimit   string `json:"memory_limit,omitempty" required:"false" maxLength:"32" doc:"Omitted or empty clears the ceiling for memory limit."`
		MemoryRequest string `json:"memory_request,omitempty" required:"false" maxLength:"32" doc:"Omitted or empty clears the ceiling for memory request."`
		CPULimit      string `json:"cpu_limit,omitempty" required:"false" maxLength:"32" doc:"Omitted or empty clears the ceiling for cpu limit."`
	}
}

func ceilingOutput(res runtime.Resources) *ResourceCeilingOutput {
	return &ResourceCeilingOutput{Body: ResourceCeilingBody{MemoryLimit: res.MemoryLimit, MemoryRequest: res.MemoryRequest, CPULimit: res.CPULimit}}
}

func (a *ResourceCeilingAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Error(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError(what + " failed")
}

// Get is GET /api/v1/admin/resource-ceiling.
func (a *ResourceCeilingAPI) Get(ctx context.Context, _ *struct{}) (*ResourceCeilingOutput, error) {
	res, err := a.Ceiling(ctx)
	if err != nil {
		return nil, a.internal(ctx, "read the resource ceiling", err)
	}
	return ceilingOutput(res), nil
}

// Set is PUT /api/v1/admin/resource-ceiling. It replaces all three fields; an
// empty one clears its ceiling. The quantities are checked as an image's are.
func (a *ResourceCeilingAPI) Set(ctx context.Context, in *SetResourceCeilingInput) (*ResourceCeilingOutput, error) {
	res, err := cleanResources("the ceiling's", in.Body.MemoryLimit, in.Body.MemoryRequest, in.Body.CPULimit)
	if err != nil {
		return nil, err
	}
	ml, mr, cl := resourceText(res)
	if err := a.store.SetInstallResourceCeiling(ctx, sqlc.SetInstallResourceCeilingParams{MemoryLimit: ml, MemoryRequest: mr, CpuLimit: cl}); err != nil {
		return nil, a.internal(ctx, "set the resource ceiling", err)
	}
	a.log.Info("resource ceiling set", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("memory_limit", res.MemoryLimit),
		zap.String("memory_request", res.MemoryRequest), zap.String("cpu_limit", res.CPULimit))
	return ceilingOutput(res), nil
}
