package server

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/egress"
)

// Egress discovery (IMM-2462, ADR 0002 section 3.1): the picker of the
// project's Network tab. It lists every namespace and Service the cluster
// has outside the hard floor and not hidden, one row per Service port, each
// marked selectable or not with the reason. It grants nothing: a project
// reaches only what an Organization Admin puts on its allow-list
// (IMM-2464). The route is project-scoped because its permission,
// ProjectEgress: Create, is held where the allow-list is edited.

// EgressDiscoverySource is what the route reads: egress.Discovery, or a
// test's fake.
type EgressDiscoverySource interface {
	Namespaces() ([]egress.Namespace, error)
}

// errEgressDiscoveryOff is offSource's answer.
var errEgressDiscoveryOff = errors.New("egress discovery is off")

// offSource is the source while discovery is off: every read is
// errEgressDiscoveryOff, which the route answers 503.
type offSource struct{}

func (offSource) Namespaces() ([]egress.Namespace, error) { return nil, errEgressDiscoveryOff }

// DiscoveredPort is one port of a discovered Service.
type DiscoveredPort struct {
	Name       string `json:"name" doc:"The Service port's name; empty for a single unnamed port."`
	Port       int32  `json:"port" doc:"The Service's own port."`
	Protocol   string `json:"protocol" enum:"TCP,UDP,SCTP"`
	TargetPort int32  `json:"target_port" doc:"The backends' numeric port, the one a rule carries; 0 when it is not resolved."`
	Selectable bool   `json:"selectable" doc:"Whether a project could be allowed to reach this port."`
	Reason     string `json:"reason,omitempty" enum:"no_selector,not_tcp,target_port_unresolved,host_network" doc:"Why the port is not selectable; absent when it is."`
	ReasonText string `json:"reason_text,omitempty" doc:"The reason in words, for the picker."`
}

// DiscoveredService is one discovered Service.
type DiscoveredService struct {
	Name  string           `json:"name"`
	Type  string           `json:"type" doc:"spec.type: ClusterIP, NodePort, LoadBalancer or ExternalName."`
	Ports []DiscoveredPort `json:"ports" nullable:"false" doc:"By port number."`
}

// DiscoveredNamespace is one discovered namespace. Every listed namespace
// may be put on an allow-list; doing so allows its selectable Service ports.
type DiscoveredNamespace struct {
	Name     string              `json:"name"`
	Services []DiscoveredService `json:"services" nullable:"false" doc:"By name; empty for a namespace with no visible Service."`
}

// EgressDiscoveredInput is the request of GET .../egress/discovered.
type EgressDiscoveredInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// EgressDiscoveredOutput is the response of GET .../egress/discovered.
type EgressDiscoveredOutput struct {
	Body struct {
		Namespaces []DiscoveredNamespace `json:"namespaces" nullable:"false" doc:"By name. Never a namespace in the hard floor, nor one or a Service labelled huddle-go/hidden=true."`
	}
}

// egressProjects is what the route reads of the database.
type egressProjects interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
}

// EgressDiscoveryAPI serves the discovery route.
type EgressDiscoveryAPI struct {
	projects egressProjects
	// source is offSource when discovery is off
	// (HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY), and the route answers
	// 503.
	source EgressDiscoverySource
	log    *zap.Logger
}

// NewEgressDiscoveryAPI returns the discovery handler. pool is used only
// when the handler runs, so the OpenAPI command passes nil; a nil source
// means discovery is off.
func NewEgressDiscoveryAPI(pool *pgxpool.Pool, source EgressDiscoverySource, log *zap.Logger) *EgressDiscoveryAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &EgressDiscoveryAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.projects = sqlc.New(pool)
	}
	a.source = source
	if source == nil {
		a.source = offSource{}
	}
	return a
}

// Discovered is GET /api/v1/projects/{projectID}/egress/discovered. 503
// while discovery is off or has not finished reading the cluster.
func (a *EgressDiscoveryAPI) Discovered(ctx context.Context, in *EgressDiscoveredInput) (*EgressDiscoveredOutput, error) {
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if _, err := a.projects.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		a.log.Warn("read project failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error500InternalServerError("the project could not be read; try again")
	}
	nss, err := a.source.Namespaces()
	if errors.Is(err, errEgressDiscoveryOff) {
		return nil, huma.Error503ServiceUnavailable("egress discovery is off on this server (HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY)")
	} else if errors.Is(err, egress.ErrNotSynced) {
		return nil, huma.Error503ServiceUnavailable("egress discovery is still reading the cluster; try again shortly")
	} else if err != nil {
		a.log.Warn("egress discovery failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error500InternalServerError("egress discovery failed; try again")
	}
	out := &EgressDiscoveredOutput{}
	out.Body.Namespaces = make([]DiscoveredNamespace, 0, len(nss))
	for _, n := range nss {
		if egress.InFloor(n.Name) {
			continue // discovery leaves the floor out; this keeps it out whatever the source
		}
		dn := DiscoveredNamespace{Name: n.Name, Services: make([]DiscoveredService, 0, len(n.Services))}
		for _, s := range n.Services {
			ds := DiscoveredService{Name: s.Name, Type: s.Type, Ports: make([]DiscoveredPort, 0, len(s.Ports))}
			for _, p := range s.Ports {
				ds.Ports = append(ds.Ports, DiscoveredPort{Name: p.Name, Port: p.Port, Protocol: p.Protocol, TargetPort: p.TargetPort,
					Selectable: p.Selectable(), Reason: string(p.Reason), ReasonText: p.Reason.Text()})
			}
			dn.Services = append(dn.Services, ds)
		}
		out.Body.Namespaces = append(out.Body.Namespaces, dn)
	}
	return out, nil
}
