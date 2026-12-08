package server

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/egress"
)

// Floor grants (IMM-2914, epic IMM-2913; ADR 0002 D1 and 3.2, amended by the
// owner on 2026-11-30): the global Admin can let one project reach one
// namespace or Service of the hard floor (kube-system, the old huddle
// namespaces, the registry and so on), which no allow-list entry can name.
// The core stays never grantable: every namespace starting huddle-go or
// proj-, ingress-nginx, cilium-secrets and common-secrets (egress.InCore).
//
// A grant is a project_egress row with floor_grant true, a namespace or a
// Service row otherwise like any other, built into the launch as an ordinary
// namespace or Service rule (beside the whole-network rule, which already
// allows everything, IMM-3114, a grant adds nothing and is not built). Only the global Admin sets or
// removes one, with InstallEgressGrants (held by no one else, and no token),
// and each change is audited in the instance's audit (kind egress_grant) and
// the project's (kind egress, action enable or disable), in one transaction.

// EgressFloorSource is what the floor listing reads: egress.Discovery, or a
// test's fake. Nil means discovery is off.
type EgressFloorSource interface {
	FloorNamespaces() ([]egress.FloorNamespace, error)
}

// offFloor is the source while discovery is off.
type offFloor struct{}

func (offFloor) FloorNamespaces() ([]egress.FloorNamespace, error) {
	return nil, errEgressDiscoveryOff
}

// WithFloorSource sets what the grant routes read of the cluster (normally
// egress.Discovery). Without one, listing the floor answers 503.
func (a *ProjectEgressAPI) WithFloorSource(s EgressFloorSource) *ProjectEgressAPI {
	a.floorSource = s
	return a
}

// floorWarning is shown beside every grantable floor namespace.
const floorWarning = "This namespace is part of the protected floor. A project granted it reaches whatever runs there; grant it only to a project you trust with that."

// FloorNamespaceView is one live namespace of the floor.
type FloorNamespaceView struct {
	Name      string              `json:"name"`
	Core      bool                `json:"core" doc:"True for the core (a namespace starting huddle-go or proj-, ingress-nginx, cilium-secrets, common-secrets): never grantable, by anyone."`
	Grantable bool                `json:"grantable" doc:"Whether the global Admin may grant a project this namespace or one of its Services; always false for the core."`
	Warning   string              `json:"warning,omitempty" doc:"What to tell the Admin before granting; absent for the core."`
	Services  []DiscoveredService `json:"services" nullable:"false" doc:"The grantable namespace's Services that are not hidden, by name; empty for the core."`
}

// ListEgressFloorOutput is the response of GET /api/v1/admin/egress/floor.
type ListEgressFloorOutput struct {
	Body struct {
		Namespaces []FloorNamespaceView `json:"namespaces" nullable:"false" doc:"Every live namespace in the floor, by name, not hidden (huddle-go/hidden=true leaves one out)."`
	}
}

// EgressGrantsInput names a project's floor grants.
type EgressGrantsInput struct {
	ProjectID string `path:"targetProjectID" format:"uuid" doc:"The project's id (not its slug)."`
}

// EgressGrantInput names one floor grant.
type EgressGrantInput struct {
	ProjectID string `path:"targetProjectID" format:"uuid" doc:"The project's id (not its slug)."`
	EntryID   string `path:"entryID" format:"uuid" doc:"The grant's id."`
}

// AddEgressGrantInput is the request of POST .../egress-grants.
type AddEgressGrantInput struct {
	ProjectID string `path:"targetProjectID" format:"uuid" doc:"The project's id (not its slug)."`
	Body      struct {
		Namespace string `json:"namespace" minLength:"1" maxLength:"63" doc:"A grantable floor namespace: in the floor and not in the core."`
		Service   string `json:"service,omitempty" maxLength:"63" doc:"A Service in it, for a Service grant; absent for the whole namespace."`
		Port      int32  `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"For a Service grant, one Service port by its own number; absent or 0 for every selectable port. Must be absent for a namespace grant."`
	}
}

// ListEgressGrantsOutput is the response of GET .../egress-grants.
type ListEgressGrantsOutput struct {
	Body struct {
		Entries []ProjectEgressEntry `json:"entries" nullable:"false" doc:"The project's floor grants only, by namespace, Service and port. Each has floor true."`
	}
}

// AdminProjectView is one project of the Admin's picker (IMM-2930).
type AdminProjectView struct {
	ID               string `json:"id" format:"uuid" doc:"The project's id."`
	Name             string `json:"name" doc:"The project's name."`
	OrganizationID   string `json:"organizationId" format:"uuid" doc:"The id of the organization the project belongs to."`
	OrganizationName string `json:"organizationName" doc:"The name of that organization."`
}

// ListAdminProjectsOutput is the response of GET /api/v1/admin/projects.
type ListAdminProjectsOutput struct {
	Body struct {
		Projects []AdminProjectView `json:"projects" nullable:"false" doc:"Every project of every organization, by organization name, then organization id, then project name."`
	}
}

// ListProjects is GET /api/v1/admin/projects (IMM-2930): every project of
// every organization, for the global Admin's project picker. Read-only, with
// no secrets; the same permission as the floor grants it feeds.
func (a *ProjectEgressAPI) ListProjects(ctx context.Context, _ *struct{}) (*ListAdminProjectsOutput, error) {
	if _, err := grantActor(ctx, "list every project"); err != nil {
		return nil, err
	}
	rows, err := a.store.ListAllProjects(ctx)
	if err != nil {
		return nil, a.internal(ctx, "list all projects", err)
	}
	out := &ListAdminProjectsOutput{}
	out.Body.Projects = make([]AdminProjectView, 0, len(rows))
	for _, r := range rows {
		out.Body.Projects = append(out.Body.Projects, AdminProjectView{
			ID: uuidString(r.ID), Name: r.Name, OrganizationID: uuidString(r.OrganizationID), OrganizationName: r.OrganizationName,
		})
	}
	// The query orders too; sorting here keeps the answer's order the route's
	// own contract rather than a store's.
	sort.SliceStable(out.Body.Projects, func(i, j int) bool {
		x, y := out.Body.Projects[i], out.Body.Projects[j]
		if x.OrganizationName != y.OrganizationName {
			return x.OrganizationName < y.OrganizationName
		}
		if x.OrganizationID != y.OrganizationID {
			return x.OrganizationID < y.OrganizationID
		}
		if x.Name != y.Name {
			return x.Name < y.Name
		}
		return x.ID < y.ID
	})
	return out, nil
}

// FloorList is GET /api/v1/admin/egress/floor.
func (a *ProjectEgressAPI) FloorList(ctx context.Context, _ *struct{}) (*ListEgressFloorOutput, error) {
	if _, err := grantActor(ctx, "list the protected floor"); err != nil {
		return nil, err
	}
	src := a.floorSource
	if src == nil {
		src = offFloor{}
	}
	list, err := src.FloorNamespaces()
	switch {
	case errors.Is(err, errEgressDiscoveryOff):
		return nil, huma.Error503ServiceUnavailable("egress discovery is off on this server (HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY)")
	case errors.Is(err, egress.ErrNotSynced):
		return nil, huma.Error503ServiceUnavailable("egress discovery is still reading the cluster; try again shortly")
	case err != nil:
		a.log.Warn("egress floor listing failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error500InternalServerError("egress discovery failed; try again")
	}
	out := &ListEgressFloorOutput{}
	out.Body.Namespaces = make([]FloorNamespaceView, 0, len(list))
	for _, n := range list {
		// The core is marked from the API's own rule, whatever the source
		// said, so a source that forgot cannot make it grantable.
		core := n.Core || egress.InCore(n.Name)
		v := FloorNamespaceView{Name: n.Name, Core: core, Grantable: !core, Services: []DiscoveredService{}}
		if core {
			out.Body.Namespaces = append(out.Body.Namespaces, v)
			continue
		}
		v.Warning = floorWarning
		for _, s := range n.Services {
			ds := DiscoveredService{Name: s.Name, Type: s.Type, Ports: make([]DiscoveredPort, 0, len(s.Ports))}
			for _, p := range s.Ports {
				ds.Ports = append(ds.Ports, DiscoveredPort{Name: p.Name, Port: p.Port, Protocol: p.Protocol, TargetPort: p.TargetPort,
					Selectable: p.Selectable(), Reason: string(p.Reason), ReasonText: p.Reason.Text()})
			}
			v.Services = append(v.Services, ds)
		}
		out.Body.Namespaces = append(out.Body.Namespaces, v)
	}
	return out, nil
}

// grantActor is the signed-in person, or the refusal. A token is refused
// first: no allow-list holds InstallEgressGrants, so the guard cannot let one
// through, and this keeps it that way if one ever does.
func grantActor(ctx context.Context, what string) (string, error) {
	if err := refuseToken(ctx, what); err != nil {
		return "", err
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return "", huma.Error403Forbidden("only a signed-in user can " + what)
	}
	return s.UserID, nil
}

// ListGrants is GET /api/v1/admin/projects/{targetProjectID}/egress-grants.
func (a *ProjectEgressAPI) ListGrants(ctx context.Context, in *EgressGrantsInput) (*ListEgressGrantsOutput, error) {
	if _, err := grantActor(ctx, "list a project's floor grants"); err != nil {
		return nil, err
	}
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if _, err := a.store.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	rows, err := a.store.ListProjectEgress(ctx, id)
	if err != nil {
		return nil, a.internal(ctx, "list project egress", err)
	}
	out := &ListEgressGrantsOutput{}
	out.Body.Entries = []ProjectEgressEntry{}
	for _, r := range rows {
		if r.FloorGrant {
			out.Body.Entries = append(out.Body.Entries, egressEntryAnswer(r))
		}
	}
	return out, nil
}

// AddGrant is POST /api/v1/admin/projects/{targetProjectID}/egress-grants: it
// grants the project a floor namespace or Service and writes both audit rows
// in the same transaction. 422 for the core (code core), a namespace outside
// the floor (not_floor), a missing, hidden or unselectable target or a 65th
// entry; 409 for a grant the project has; 503 while discovery cannot check
// the target.
func (a *ProjectEgressAPI) AddGrant(ctx context.Context, in *AddEgressGrantInput) (*AddProjectEgressOutput, error) {
	by, err := grantActor(ctx, "grant a project the protected floor")
	if err != nil {
		return nil, err
	}
	kind := egressKindNamespace
	if in.Body.Service != "" {
		kind = egressKindService
	}
	e := egress.Entry{Namespace: in.Body.Namespace, Service: in.Body.Service, Port: in.Body.Port, Floor: true}
	if err := checkEgressShape(kind, e); err != nil {
		return nil, err
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	// The core and the not-floor refusals need no cluster read, so they hold
	// whether or not discovery is on.
	if why := egress.FloorWhy(e); why != "" {
		return nil, errEgressRefused(e, why)
	}
	if _, err := a.store.GetProject(ctx, project); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	why, err := a.targets.Check(e)
	switch {
	case errors.Is(err, errEgressDiscoveryOff):
		return nil, huma.Error503ServiceUnavailable("egress discovery is off on this server (HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY), so a target cannot be checked or granted")
	case errors.Is(err, egress.ErrNotSynced):
		return nil, huma.Error503ServiceUnavailable("egress discovery is still reading the cluster; try again shortly")
	case err != nil:
		a.log.Warn("egress grant check failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error500InternalServerError("egress discovery failed; try again")
	case why != "":
		return nil, errEgressRefused(e, why)
	}
	subject := e.String()
	var row sqlc.ProjectEgress
	err = a.store.inTx(ctx, func(tx projectEgressTx) error {
		if _, err := tx.LockProjectForEgress(ctx, project); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchProject()
		} else if err != nil {
			return a.internal(ctx, "lock project", err)
		}
		n, err := tx.CountProjectEgress(ctx, project)
		if err != nil {
			return a.internal(ctx, "count project egress", err)
		}
		if n >= maxProjectEgress {
			return huma.Error422UnprocessableEntity(fmt.Sprintf("the project's allow-list already has %d entries, the most it may hold", maxProjectEgress))
		}
		id, err := newUUID()
		if err != nil {
			return a.internal(ctx, "mint egress id", err)
		}
		row, err = tx.InsertProjectEgress(ctx, sqlc.InsertProjectEgressParams{ID: id, ProjectID: project, Kind: kind,
			Namespace: e.Namespace, Service: e.Service, Port: e.Port, CreatedBy: by, Ports: []int32{}, FloorGrant: true})
		if errors.Is(err, pgx.ErrNoRows) {
			return huma.Error409Conflict(subject + " is already granted to the project")
		} else if err != nil {
			return a.internal(ctx, "store floor grant", err)
		}
		return a.auditGrant(ctx, tx, project, by, "enable", "create", subject)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project floor grant created", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("target", subject), zap.String("by", by))
	a.changed(ctx, project)
	out := &AddProjectEgressOutput{}
	out.Body.Entry = egressEntryAnswer(row)
	return out, nil
}

// DeleteGrant is DELETE /api/v1/admin/projects/{targetProjectID}/egress-grants/{entryID}:
// it removes the grant and writes both audit rows in the same transaction. It
// needs no discovery, and an ordinary entry of the project is not found here.
// A running session's policy follows (IMM-2771).
func (a *ProjectEgressAPI) DeleteGrant(ctx context.Context, in *EgressGrantInput) (*struct{}, error) {
	by, err := grantActor(ctx, "remove a project's floor grant")
	if err != nil {
		return nil, err
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var entry pgtype.UUID
	if err := entry.Scan(in.EntryID); err != nil || !entry.Valid {
		return nil, errNoSuchEgressEntry()
	}
	var row sqlc.ProjectEgress
	err = a.store.inTx(ctx, func(tx projectEgressTx) error {
		if _, err := tx.LockProjectForEgress(ctx, project); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchProject()
		} else if err != nil {
			return a.internal(ctx, "lock project", err)
		}
		row, err = tx.DeleteProjectEgressGrant(ctx, sqlc.DeleteProjectEgressGrantParams{ID: entry, ProjectID: project})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchEgressEntry()
		} else if err != nil {
			return a.internal(ctx, "delete floor grant", err)
		}
		return a.auditGrant(ctx, tx, project, by, "disable", "delete", egressSubject(row))
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project floor grant removed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("target", egressSubject(row)), zap.String("by", by))
	a.changed(ctx, project)
	return nil, nil
}

// auditGrant writes a grant's two rows in tx: the project's (kind egress,
// projectAction) and the instance's (kind egress_grant, instanceAction, the
// project's id and the target as subject).
func (a *ProjectEgressAPI) auditGrant(ctx context.Context, tx projectEgressTx, project pgtype.UUID, actor, projectAction, instanceAction, subject string) error {
	if err := a.audit(ctx, tx, project, actor, projectAction, subject); err != nil {
		return err
	}
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := tx.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: actor, Kind: "egress_grant",
		Action: instanceAction, Subject: strings.Join([]string{"project " + uuidString(project), subject}, ": ")}); err != nil {
		return a.internal(ctx, "write instance audit event", err)
	}
	return nil
}
