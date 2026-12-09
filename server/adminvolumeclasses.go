package server

import (
	"context"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"
)

// The cluster's StorageClasses for the volumes settings pickers (IMM-3146):
// GET /api/v1/admin/integrations/volumes/storage-classes. Every class the
// cluster has, not only those the global config allows, each marked admitted
// or not by the platform's claim admission policy, so an admin sees a class
// that would be accepted on save and then refused at claim create.

// StorageClassCatalog is the cluster side of the route.
type StorageClassCatalog interface {
	// StorageClasses returns every class, sorted by name, with its admission.
	StorageClasses(ctx context.Context) ([]AdminStorageClass, error)
}

// AdminStorageClass is one cluster StorageClass.
type AdminStorageClass struct {
	Name          string `json:"name"`
	Provisioner   string `json:"provisioner" doc:"The storage driver behind the class, such as driver.longhorn.io."`
	ReclaimPolicy string `json:"reclaim_policy" doc:"Delete or Retain: what happens to the data when a claim is deleted."`
	BindingMode   string `json:"binding_mode" doc:"Immediate or WaitForFirstConsumer."`
	Default       bool   `json:"default" doc:"Whether it is the cluster's default class."`
	Admitted      bool   `json:"admitted" doc:"Whether the platform's admission policy accepts a project volume claim of this class."`
	Reason        string `json:"reason" doc:"Why the class is not admitted; empty when it is."`
}

// AdminStorageClassesOutput is the answer of the route.
type AdminStorageClassesOutput struct {
	Body struct {
		Classes []AdminStorageClass `json:"classes" doc:"Every StorageClass of the cluster, by name."`
	}
}

// AdminVolumeClassesAPI serves the route.
type AdminVolumeClassesAPI struct {
	catalog StorageClassCatalog
	log     *zap.Logger
}

// NewAdminVolumeClassesAPI returns the handler. The OpenAPI command passes nil.
func NewAdminVolumeClassesAPI(c StorageClassCatalog, log *zap.Logger) *AdminVolumeClassesAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &AdminVolumeClassesAPI{catalog: c, log: log}
}

// List is GET /api/v1/admin/integrations/volumes/storage-classes.
func (a *AdminVolumeClassesAPI) List(ctx context.Context, _ *struct{}) (*AdminStorageClassesOutput, error) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	classes, err := a.catalog.StorageClasses(cctx)
	if err != nil {
		a.log.Warn("list cluster storage classes failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error502BadGateway("the cluster's storage classes could not be listed; try again")
	}
	out := &AdminStorageClassesOutput{}
	out.Body.Classes = classes
	if out.Body.Classes == nil {
		out.Body.Classes = []AdminStorageClass{}
	}
	return out, nil
}
