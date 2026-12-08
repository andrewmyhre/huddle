package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/agentdocs"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// A project's egress allow-list (IMM-2464, ADR 0002 3.1, D6 and D7). Nothing
// in the cluster is reachable from a project's harness pods until an
// Organization Admin adds it here: a whole namespace (one rule, every pod on
// every port, IMM-2761), the whole network with no restriction at all (one
// allow-all rule, IMM-2761 and IMM-3114), a custom CIDR with optional ports (one ipBlock rule, IMM-2762)
// or one Service (every selectable port of it, or one). Every member reads the list
// (ProjectEgress: Read); only an Organization Admin or Owner adds or
// removes (ProjectEgress: Create, Delete).
//
// An entry is checked when it is added: the hard floor always, and through
// discovery that the target exists, is not hidden and is selectable. At each
// launch (SessionAPI.withProjectEgress, on a create and every resume,
// the paths project secrets use) the list is resolved again from
// discovery's cache into the launch's NetworkPolicy rules
// (runtime.Spec.ServiceEgress); an entry whose target has vanished, become
// unselectable or hidden, or fallen into the floor is left out, and the
// session gets a notice saying which and why.
//
// Every change writes a project_audit_events row (kind egress, action
// enable or disable, the entry as its subject) in the same transaction, and
// a log line in the api scope.

// maxProjectEgress is the most entries a project's allow-list may hold. A
// launch carries at most egress.MaxRules rules; one entry can give several
// (a namespace, a Service with many ports), so the two are separate limits
// that happen to be equal.
const maxProjectEgress = 64

// The entry kinds, as stored.
const (
	egressKindNamespace = "namespace"
	egressKindService   = "service"
	// egressKindCluster is the whole-network entry (IMM-2761, made a true
	// allow-all by IMM-3114): every destination, Huddle's own namespaces,
	// other projects', the system namespaces, the nodes, the LAN and the
	// internet. It has no namespace. The stored name is kept from when it
	// meant the whole cluster less the floor.
	egressKindCluster = "cluster"
	// egressKindCIDR is a custom CIDR rule (IMM-2762, ADR 0002 3.2): one
	// ipBlock, with an optional protocol and port list. It needs no
	// discovery; the CIDR floor is its only check.
	egressKindCIDR = "cidr"
)

// EgressTargets is what the allow-list reads of discovery: egress.Discovery,
// offSource while discovery is off, or a test's fake.
type EgressTargets interface {
	Check(e egress.Entry) (egress.Reason, error)
	Resolve(entries []egress.Entry) (egress.Resolution, error)
}

func (offSource) Check(egress.Entry) (egress.Reason, error) { return "", errEgressDiscoveryOff }
func (offSource) Resolve([]egress.Entry) (egress.Resolution, error) {
	return egress.Resolution{}, errEgressDiscoveryOff
}

// projectEgressStore is what the allow-list API reads and writes through.
type projectEgressStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	// ListAllProjects is the Admin's project picker (IMM-2930).
	ListAllProjects(ctx context.Context) ([]sqlc.ListAllProjectsRow, error)
	ListProjectEgress(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ProjectEgress, error)
	// GetProjectInternetEgress is the project's internet toggle (IMM-2486);
	// no rows means off.
	GetProjectInternetEgress(ctx context.Context, projectID pgtype.UUID) (sqlc.ProjectInternetEgress, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(projectEgressTx) error) error
}

// projectEgressTx is a write's transaction.
type projectEgressTx interface {
	LockProjectForEgress(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	CountProjectEgress(ctx context.Context, projectID pgtype.UUID) (int64, error)
	InsertProjectEgress(ctx context.Context, arg sqlc.InsertProjectEgressParams) (sqlc.ProjectEgress, error)
	DeleteProjectEgress(ctx context.Context, arg sqlc.DeleteProjectEgressParams) (sqlc.ProjectEgress, error)
	// GetProjectEgress, DeleteProjectEgressGrant and InsertInstanceAuditEvent
	// are the floor grants' (IMM-2914, egressgrants.go).
	GetProjectEgress(ctx context.Context, arg sqlc.GetProjectEgressParams) (sqlc.ProjectEgress, error)
	DeleteProjectEgressGrant(ctx context.Context, arg sqlc.DeleteProjectEgressGrantParams) (sqlc.ProjectEgress, error)
	InsertInstanceAuditEvent(ctx context.Context, arg sqlc.InsertInstanceAuditEventParams) error
	InsertProjectAuditEvent(ctx context.Context, arg sqlc.InsertProjectAuditEventParams) error
	GetProjectInternetEgress(ctx context.Context, projectID pgtype.UUID) (sqlc.ProjectInternetEgress, error)
	EnableProjectInternetEgress(ctx context.Context, arg sqlc.EnableProjectInternetEgressParams) (sqlc.ProjectInternetEgress, error)
	DisableProjectInternetEgress(ctx context.Context, projectID pgtype.UUID) (sqlc.ProjectInternetEgress, error)
}

// pgEgressStore is projectEgressStore over a pool.
type pgEgressStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgEgressStore) inTx(ctx context.Context, fn func(projectEgressTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// ProjectEgressEntry is one entry of a project's allow-list.
type ProjectEgressEntry struct {
	ID        string    `json:"id" format:"uuid"`
	Kind      string    `json:"kind" enum:"namespace,service,cluster,cidr" doc:"namespace: every pod on every port in the namespace, one rule. service: the Service's selectable ports, or one. cluster: the whole network with no restrictions, one allow-all rule (every namespace, Huddle's own and other projects' included, the nodes and control plane, the LAN and the internet); no namespace. Only an Organization Admin or Owner adds it. cidr: one ipBlock rule to a CIDR outside the cluster, less the cluster's own ranges."`
	Namespace string    `json:"namespace" doc:"Empty for a cluster entry."`
	Service   string    `json:"service,omitempty" doc:"The Service's name; absent for a namespace or cluster entry."`
	Port      int32     `json:"port,omitempty" doc:"The Service's own port number (not the target port); absent for every selectable port of the Service, and for a namespace entry."`
	Floor     bool      `json:"floor,omitempty" doc:"True for a floor grant (IMM-2914): a namespace or Service of the protected floor (the system and infrastructure namespaces \"Whole cluster\" leaves out) that the global Admin granted this project. Only the global Admin adds or removes one, under /api/v1/admin/projects/{projectID}/egress-grants; absent for every other entry."`
	CIDR      string    `json:"cidr,omitempty" doc:"A cidr entry's block, written canonically; absent for every other kind."`
	Protocol  string    `json:"protocol,omitempty" enum:"tcp,udp" doc:"A cidr entry's protocol; absent for any."`
	Ports     []int32   `json:"ports,omitempty" doc:"A cidr entry's ports, sorted; absent for every port."`
	CreatedBy string    `json:"created_by" doc:"The OIDC subject of the person who added it."`
	CreatedAt time.Time `json:"created_at"`
}

// ProjectEgressInput names a project's allow-list.
type ProjectEgressInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ListProjectEgressOutput is the response of GET .../egress.
type ListProjectEgressOutput struct {
	Body struct {
		Entries []ProjectEgressEntry `json:"entries" nullable:"false" doc:"By namespace, then Service, then port."`
	}
}

// AddProjectEgressInput is the request of POST .../egress.
type AddProjectEgressInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		Kind      string  `json:"kind" enum:"namespace,service,cluster,cidr"`
		Namespace string  `json:"namespace,omitempty" maxLength:"63" doc:"A namespace outside the hard floor; must be absent for kind cluster."`
		Service   string  `json:"service,omitempty" maxLength:"63" doc:"The Service, for kind service; must be absent for kind namespace."`
		Port      int32   `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"For kind service, one Service port by its own number; absent or 0 for every selectable port. Must be absent for kind namespace."`
		CIDR      string  `json:"cidr,omitempty" maxLength:"64" doc:"For kind cidr: an IPv4 or IPv6 block, or one address. It may not lie inside the cluster's own ranges; a block that contains them is built without them. Must be absent for every other kind."`
		Protocol  string  `json:"protocol,omitempty" enum:"tcp,udp," doc:"For kind cidr: tcp or udp; absent for any. Required when ports are named."`
		Ports     []int32 `json:"ports,omitempty" maxItems:"16" doc:"For kind cidr: the ports to allow, 1 to 65535; absent for every port."`
	}
}

// AddProjectEgressOutput is the response of POST .../egress.
type AddProjectEgressOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Entry ProjectEgressEntry `json:"entry"`
	}
}

// ProjectEgressEntryInput names one entry of a project's allow-list.
type ProjectEgressEntryInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	EntryID   string `path:"entryID" format:"uuid" doc:"The entry's id."`
}

// ProjectEgressAPI serves the allow-list routes and resolves the list at
// each launch.
type ProjectEgressAPI struct {
	store projectEgressStore
	// targets is offSource while discovery is off.
	targets EgressTargets
	// floor is the custom CIDR floor (IMM-2762); the zero value is off.
	floor egress.CIDRFloor
	// nodeIPs reads the cluster's node addresses (discovery's). A launch
	// builds a project's custom CIDR rules only if every one lies inside the
	// floor; nil means they cannot be read.
	nodeIPs func() ([]string, error)
	// floorSource lists the floor's live namespaces for the Admin's grant
	// picker (IMM-2914); nil while discovery is off.
	floorSource EgressFloorSource
	log         *zap.Logger
	// egressChanged tells the project's running sessions that its network
	// rules changed (SessionAPI.EgressChanged, IMM-2771); nil tells none.
	egressChanged func(ctx context.Context, project pgtype.UUID)
}

// WithEgressChanged sets the hook run after the allow-list or the internet
// toggle changes (SessionAPI.EgressChanged, IMM-2771).
func (a *ProjectEgressAPI) WithEgressChanged(fn func(ctx context.Context, project pgtype.UUID)) *ProjectEgressAPI {
	a.egressChanged = fn
	return a
}

// changed runs the hook after a committed write.
func (a *ProjectEgressAPI) changed(ctx context.Context, project pgtype.UUID) {
	if a.egressChanged != nil {
		a.egressChanged(ctx, project)
	}
}

// WithNodeIPs sets the reader of the cluster's node addresses (IMM-2762),
// normally egress.Discovery.NodeIPs. Without one, or while it fails, a launch
// builds no custom CIDR rule: the floor cannot be shown to cover the nodes.
func (a *ProjectEgressAPI) WithNodeIPs(f func() ([]string, error)) *ProjectEgressAPI {
	a.nodeIPs = f
	return a
}

// floorStale says why the custom CIDR rules cannot be built for this launch,
// or "" when every node address lies inside the floor. It fails closed: a
// node added without its address in the floor would otherwise be opened by
// any CIDR that contains it, since the floor is configuration.
func (a *ProjectEgressAPI) floorStale(project pgtype.UUID) string {
	if a.nodeIPs == nil {
		return "the cluster's node addresses are not available to check the floor against (egress discovery is off)"
	}
	ips, err := a.nodeIPs()
	if err != nil {
		a.log.Error("custom CIDR egress skipped: node addresses unreadable", zap.String("project", uuidString(project)), zap.Error(err))
		return "the cluster's node addresses cannot be read to check the floor against (" + err.Error() + ")"
	}
	if out := a.floor.Uncovered(ips); len(out) > 0 {
		a.log.Error("custom CIDR egress skipped: node addresses outside the floor; add them to HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS and variables.floorCIDRs",
			zap.String("project", uuidString(project)), zap.Strings("addresses", out))
		return "node addresses " + strings.Join(out, ", ") + " are outside the CIDR floor, so a CIDR containing them would open them"
	}
	return ""
}

// WithCIDRFloor sets the cluster ranges a custom CIDR rule may never open
// (egress.NewCIDRFloor). Without it every custom CIDR is refused.
func (a *ProjectEgressAPI) WithCIDRFloor(f egress.CIDRFloor) *ProjectEgressAPI {
	a.floor = f
	return a
}

// NewProjectEgressAPI returns the allow-list handlers. pool is used only
// when a handler runs, so the OpenAPI command passes nil; a nil targets
// means discovery is off: adding answers 503 and a launch gets a notice
// instead of the project's rules.
func NewProjectEgressAPI(pool *pgxpool.Pool, targets EgressTargets, log *zap.Logger) *ProjectEgressAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &ProjectEgressAPI{targets: targets, log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgEgressStore{Queries: sqlc.New(pool), pool: pool}
	}
	if targets == nil {
		a.targets = offSource{}
	}
	return a
}

func errEgressCaller() error {
	return huma.Error403Forbidden("only a signed-in user can change a project's egress allow-list")
}

func errNoSuchEgressEntry() error { return huma.Error404NotFound("no such egress allow-list entry") }

// egressEntryOf is a stored row as discovery's entry.
func egressEntryOf(r sqlc.ProjectEgress) egress.Entry {
	return egress.Entry{Cluster: r.Kind == egressKindCluster, Namespace: r.Namespace, Service: r.Service, Port: r.Port, Floor: r.FloorGrant}
}

// egressEntryAnswer is a stored row as the API shows it.
func egressEntryAnswer(r sqlc.ProjectEgress) ProjectEgressEntry {
	return ProjectEgressEntry{ID: uuidString(r.ID), Kind: r.Kind, Namespace: r.Namespace, Service: r.Service, Port: r.Port,
		Floor: r.FloorGrant, CIDR: r.Cidr, Protocol: r.Protocol, Ports: r.Ports, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt.Time}
}

// egressSubject is a row as the audit and the notices name it.
func egressSubject(r sqlc.ProjectEgress) string {
	if r.Kind == egressKindCIDR {
		return egress.CIDRText(r.Cidr, r.Protocol, r.Ports)
	}
	return egressEntryOf(r).String()
}

// List is GET /api/v1/projects/{projectID}/egress.
func (a *ProjectEgressAPI) List(ctx context.Context, in *ProjectEgressInput) (*ListProjectEgressOutput, error) {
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
	out := &ListProjectEgressOutput{}
	out.Body.Entries = make([]ProjectEgressEntry, 0, len(rows))
	for _, r := range rows {
		out.Body.Entries = append(out.Body.Entries, egressEntryAnswer(r))
	}
	return out, nil
}

// checkEgressShape is why an entry's fields cannot make an entry, or nil:
// the kind's fields, and names Kubernetes could hold.
func checkEgressShape(kind string, e egress.Entry) error {
	switch kind {
	case egressKindCIDR:
		if e.Namespace != "" || e.Service != "" || e.Port != 0 {
			return huma.Error422UnprocessableEntity("a cidr entry names no namespace, service or port")
		}
		return nil
	case egressKindCluster:
		if e.Namespace != "" || e.Service != "" || e.Port != 0 {
			return huma.Error422UnprocessableEntity("a cluster entry names no namespace, service or port")
		}
		return nil
	case egressKindNamespace:
		if e.Service != "" || e.Port != 0 {
			return huma.Error422UnprocessableEntity("a namespace entry names no service or port")
		}
	case egressKindService:
		if e.Service == "" {
			return huma.Error422UnprocessableEntity("a service entry needs its service")
		}
		if errs := validation.IsDNS1035Label(e.Service); len(errs) > 0 {
			return huma.Error422UnprocessableEntity("service " + e.Service + " is not a Service name: " + strings.Join(errs, "; "))
		}
	default:
		return huma.Error422UnprocessableEntity("kind must be namespace, service, cluster or cidr")
	}
	if errs := validation.IsDNS1123Label(e.Namespace); len(errs) > 0 {
		return huma.Error422UnprocessableEntity("namespace " + e.Namespace + " is not a namespace name: " + strings.Join(errs, "; "))
	}
	if e.Port < 0 || e.Port > 65535 {
		return huma.Error422UnprocessableEntity("port must be 0 to 65535")
	}
	return nil
}

// errEgressRefused is an entry refused for reason, a 422 that says why in
// its detail and carries the reason's code as its one error's message.
func errEgressRefused(e egress.Entry, reason egress.Reason) error {
	return huma.Error422UnprocessableEntity(e.String()+" cannot be allowed: it "+reason.EntryText(),
		&huma.ErrorDetail{Location: "body", Message: string(reason)})
}

// Add is POST /api/v1/projects/{projectID}/egress: it puts a namespace or a
// Service on the allow-list and writes the audit row in the same
// transaction. 422 for a floor, hidden, missing or unselectable target
// (with the reason) or a 65th entry, 409 for one the list has, 503 while
// discovery cannot check the target.
func (a *ProjectEgressAPI) Add(ctx context.Context, in *AddProjectEgressInput) (*AddProjectEgressOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errEgressCaller()
	}
	e := egress.Entry{Cluster: in.Body.Kind == egressKindCluster, Namespace: in.Body.Namespace, Service: in.Body.Service, Port: in.Body.Port}
	if err := checkEgressShape(in.Body.Kind, e); err != nil {
		return nil, err
	}
	if in.Body.Kind != egressKindCIDR && (in.Body.CIDR != "" || in.Body.Protocol != "" || len(in.Body.Ports) != 0) {
		return nil, huma.Error422UnprocessableEntity("only a cidr entry names a cidr, protocol or ports")
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	// ports is NOT NULL: the empty list, never nil, for every other kind.
	cidr := egress.CIDRRule{Ports: []int32{}}
	if in.Body.Kind == egressKindCIDR {
		// A custom CIDR needs no discovery: the floor is its whole check, and
		// it is the same check the driver and admission make again.
		cidr, err = a.floor.BuildCIDR(in.Body.CIDR, in.Body.Protocol, in.Body.Ports)
		var refused *egress.CIDRError
		switch {
		case errors.Is(err, egress.ErrCIDRDisabled):
			return nil, huma.Error503ServiceUnavailable(err.Error())
		case errors.As(err, &refused) && refused.Floor:
			return nil, huma.Error422UnprocessableEntity(refused.Msg, &huma.ErrorDetail{Location: "body.cidr", Message: string(egress.ReasonFloor)})
		case err != nil:
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
	}
	// The floor needs no cluster read, so it is refused whether or not
	// discovery is on.
	if why := egress.FloorWhy(e); why != "" {
		return nil, errEgressRefused(e, why)
	}
	var why egress.Reason
	if in.Body.Kind != egressKindCIDR {
		why, err = a.targets.Check(e)
	}
	switch {
	case errors.Is(err, errEgressDiscoveryOff):
		return nil, huma.Error503ServiceUnavailable("egress discovery is off on this server (HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY), so a target cannot be checked or allowed")
	case errors.Is(err, egress.ErrNotSynced):
		return nil, huma.Error503ServiceUnavailable("egress discovery is still reading the cluster; try again shortly")
	case err != nil:
		a.log.Warn("egress check failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error500InternalServerError("egress discovery failed; try again")
	case why != "":
		return nil, errEgressRefused(e, why)
	}
	subject := e.String()
	if in.Body.Kind == egressKindCIDR {
		subject = cidr.Text()
	}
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
		row, err = tx.InsertProjectEgress(ctx, sqlc.InsertProjectEgressParams{ID: id, ProjectID: project, Kind: in.Body.Kind,
			Namespace: e.Namespace, Service: e.Service, Port: e.Port, CreatedBy: s.UserID,
			Cidr: cidr.CIDR, Protocol: cidr.Protocol, Ports: cidr.Ports})
		if errors.Is(err, pgx.ErrNoRows) {
			return huma.Error409Conflict(subject + " is already on the project's allow-list")
		} else if err != nil {
			return a.internal(ctx, "store project egress", err)
		}
		return a.audit(ctx, tx, project, s.UserID, "enable", subject)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project egress enabled", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("target", subject), zap.String("by", s.UserID))
	a.changed(ctx, project)
	out := &AddProjectEgressOutput{}
	out.Body.Entry = egressEntryAnswer(row)
	return out, nil
}

// Delete is DELETE /api/v1/projects/{projectID}/egress/{entryID}: it takes
// the entry off the allow-list and writes the audit row in the same
// transaction. It needs no discovery, so an entry can always be removed. A
// running session's policy follows (IMM-2771).
func (a *ProjectEgressAPI) Delete(ctx context.Context, in *ProjectEgressEntryInput) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errEgressCaller()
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
		// A floor grant is the global Admin's to remove (IMM-2914), and the
		// delete below would not touch it, so say why rather than 404.
		if have, err := tx.GetProjectEgress(ctx, sqlc.GetProjectEgressParams{ID: entry, ProjectID: project}); err == nil && have.FloorGrant {
			return huma.Error403Forbidden("a floor grant can be removed only by the global Admin, at DELETE /api/v1/admin/projects/{projectID}/egress-grants/{entryID}")
		}
		row, err = tx.DeleteProjectEgress(ctx, sqlc.DeleteProjectEgressParams{ID: entry, ProjectID: project})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchEgressEntry()
		} else if err != nil {
			return a.internal(ctx, "delete project egress", err)
		}
		return a.audit(ctx, tx, project, s.UserID, "disable", egressSubject(row))
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project egress disabled", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("target", egressSubject(row)), zap.String("by", s.UserID))
	a.changed(ctx, project)
	return nil, nil
}

// audit writes the change's row in tx.
func (a *ProjectEgressAPI) audit(ctx context.Context, tx projectEgressTx, project pgtype.UUID, actor, action, subject string) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := tx.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: project, Actor: actor,
		Kind: "egress", Action: action, Subject: subject}); err != nil {
		return a.internal(ctx, "write project audit event", err)
	}
	return nil
}

// internal logs err and returns a generic 500.
func (a *ProjectEgressAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the project egress store failed; try again")
}

// SessionNotice is a message the server itself adds to a
// session's events, stored as kind "notice" with the event
// {"notice": {"code", "text"}}: something about the launch the people in
// the session should know, such as egress it could not apply.
type SessionNotice struct {
	Code string `json:"code"`
	Text string `json:"text"`
	// Action, Actor and Detail are set by the goal notices (IMM-3071) and
	// left out of every other: what happened (set, changed, cleared, approved,
	// rejected, proposed, met, blocked), the subject of the person who did it
	// (empty for the agent) and the criteria or evidence behind the text.
	Action string `json:"action,omitempty"`
	Actor  string `json:"actor,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Workflow is set by the workflow notices (IMM-3093) only.
	Workflow *WorkflowNotice `json:"workflow,omitempty"`
}

// The notice codes of a launch's egress.
const (
	// NoticeEgressUnavailable: discovery is off or could not be read, so
	// the launch has none of the project's allow-list.
	NoticeEgressUnavailable = "egress_unavailable"
	// NoticeEgressSkipped: some entries gave the launch no rule.
	NoticeEgressSkipped = "egress_skipped"
	// NoticeEgressOverCap: the list resolved to more rules than one launch
	// carries.
	NoticeEgressOverCap = "egress_over_cap"
)

// maxNoticeTargets is the most targets one notice names; the rest are
// counted.
const maxNoticeTargets = 10

// LaunchServiceEgress resolves the project's allow-list for one launch: the rules
// for runtime.Spec.ServiceEgress and the notices the session gets. A
// discovery outage does not refuse the launch: it goes ahead with none of
// the project's rules and a notice saying so (the ADR's skip-and-warn
// extended to the whole list, since one cluster read failing should not stop
// every session of every project). Only a failure to read the list
// itself, from the API's own database, is an error, and the launch is then
// refused, as a secret that cannot be read refuses it: the list is the
// API's own state, and a launch without it would be the silent failure.
func (a *ProjectEgressAPI) LaunchServiceEgress(ctx context.Context, project pgtype.UUID) ([]runtime.ServiceEndpoint, []SessionNotice, error) {
	l, err := a.LaunchEgress(ctx, project)
	return l.Rules, l.Notices, err
}

// EgressLaunch is what a project's allow-list gives one launch: the rules
// and notices LaunchServiceEgress returns, and the Services those rules reach
// (IMM-2911), for session.md.
type EgressLaunch struct {
	Rules    []runtime.ServiceEndpoint
	Notices  []SessionNotice
	Services []agentdocs.ServiceFact
}

// LaunchEgress is LaunchServiceEgress with the reachable Services, which come
// from the very Resolution the rules do (one snapshot), after the same cap, so
// the list names only what the NetworkPolicy lets through. CIDR rules reach no
// Service. Empty when discovery was unavailable.
func (a *ProjectEgressAPI) LaunchEgress(ctx context.Context, project pgtype.UUID) (EgressLaunch, error) {
	if a.store == nil {
		return EgressLaunch{}, nil
	}
	rows, err := a.store.ListProjectEgress(ctx, project)
	if err != nil {
		return EgressLaunch{}, err
	}
	if len(rows) == 0 {
		return EgressLaunch{}, nil
	}
	// The whole-network row (IMM-3114) is one rule that allows everything,
	// so it needs no discovery and covers every other row: built first and
	// alone, it neither waits on discovery nor gives way to the cap.
	for _, r := range rows {
		if r.Kind == egressKindCluster {
			return EgressLaunch{Rules: []runtime.ServiceEndpoint{{Cluster: true}}}, nil
		}
	}
	// Custom CIDR rows (IMM-2762) need no discovery, so they are built even
	// while it is off, and first: each is one rule against the cap, and they
	// are the project's own explicit addresses.
	var cidrs []runtime.ServiceEndpoint
	var cidrSkipped []string
	entries := make([]egress.Entry, 0, len(rows))
	staleWhy, staleChecked := "", false
	for _, r := range rows {
		if r.Kind != egressKindCIDR {
			entries = append(entries, egressEntryOf(r))
			continue
		}
		if !staleChecked {
			staleWhy, staleChecked = a.floorStale(project), true
		}
		if staleWhy != "" {
			cidrSkipped = append(cidrSkipped, egressSubject(r)+" "+staleWhy)
			continue
		}
		// Built again with the floor as it is now, so a floor that grew since
		// the row was added still holds.
		rule, err := a.floor.BuildCIDR(r.Cidr, r.Protocol, r.Ports)
		if err != nil {
			cidrSkipped = append(cidrSkipped, egressSubject(r)+" "+err.Error())
			continue
		}
		cidrs = append(cidrs, runtime.ServiceEndpoint{CIDR: rule.CIDR, Except: rule.Except, Protocol: rule.Protocol, Ports: rule.Ports})
	}
	var notices []SessionNotice
	if len(cidrSkipped) > 0 {
		notices = append(notices, SessionNotice{Code: NoticeEgressSkipped, Text: fmt.Sprintf(
			"%d custom CIDR egress allow-list %s gave this session no rule: %s.",
			len(cidrSkipped), plural(len(cidrSkipped), "entry", "entries"), listed(cidrSkipped))})
	}
	if len(entries) == 0 {
		return EgressLaunch{Rules: cidrs, Notices: notices}, nil
	}
	res, err := a.targets.Resolve(entries)
	if err != nil {
		var why string
		switch {
		case errors.Is(err, errEgressDiscoveryOff):
			why = "egress discovery is off on this server (HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY)"
		case errors.Is(err, egress.ErrNotSynced):
			why = "egress discovery is still reading the cluster"
		default:
			why = "egress discovery could not be read"
			a.log.Warn("egress resolve failed", zap.String("project", uuidString(project)), zap.Error(err))
		}
		return EgressLaunch{Rules: cidrs, Notices: append(notices, SessionNotice{Code: NoticeEgressUnavailable, Text: fmt.Sprintf(
			"This session has none of the project's %d egress allow-list %s: %s, so the agent cannot reach them until the session is restarted with discovery working.",
			len(entries), plural(len(entries), "entry", "entries"), why)})}, nil
	}
	// The cap counts every rule: the CIDR rules came first, so the cluster
	// rules give way.
	room := max(egress.MaxRules-len(cidrs), 0)
	if len(res.Rules) > room {
		res.OverCap = append(slices.Clone(res.Rules[room:]), res.OverCap...)
		res.Rules = res.Rules[:room]
	}
	if len(res.Skipped) > 0 {
		parts := make([]string, 0, len(res.Skipped))
		for _, s := range res.Skipped {
			parts = append(parts, s.Entry.String()+" "+s.Reason.EntryText())
		}
		notices = append(notices, SessionNotice{Code: NoticeEgressSkipped, Text: fmt.Sprintf(
			"%d egress allow-list %s gave this session no rule, so the agent cannot reach %s: %s.",
			len(res.Skipped), plural(len(res.Skipped), "entry", "entries"), plural(len(res.Skipped), "it", "them"), listed(parts))})
	}
	if len(res.OverCap) > 0 {
		parts := make([]string, 0, len(res.OverCap))
		for _, r := range res.OverCap {
			switch {
			case r.Cluster:
				parts = append(parts, "the whole network")
			case r.Whole:
				parts = append(parts, floorLabel(r.Floor)+"namespace "+r.Namespace)
			default:
				parts = append(parts, fmt.Sprintf("%s%s/%s:%d", floorLabel(r.Floor), r.Namespace, r.Service, r.ServicePort))
			}
		}
		notices = append(notices, SessionNotice{Code: NoticeEgressOverCap, Text: fmt.Sprintf(
			"The project's egress allow-list resolves to %d rules, more than the %d one launch may carry; the agent cannot reach these %d: %s.",
			len(cidrs)+len(res.Rules)+len(res.OverCap), egress.MaxRules, len(res.OverCap), listed(parts))})
	}
	out := cidrs
	for _, r := range res.Rules {
		out = append(out, runtime.ServiceEndpoint{Namespace: r.Namespace, Selector: r.Selector, Port: r.Port,
			Whole: r.Whole, Cluster: r.Cluster, Floor: r.Floor})
	}
	return EgressLaunch{Rules: out, Notices: notices, Services: serviceFacts(res.Services(len(res.Rules)))}, nil
}

// serviceFacts is discovery's Services as session.md's facts.
func serviceFacts(svcs []egress.Service) []agentdocs.ServiceFact {
	out := make([]agentdocs.ServiceFact, 0, len(svcs))
	for _, s := range svcs {
		f := agentdocs.ServiceFact{Namespace: s.Namespace, Name: s.Name}
		for _, p := range s.Ports {
			f.Ports = append(f.Ports, agentdocs.PortFact{Name: p.Name, Port: p.Port, Protocol: p.Protocol})
		}
		out = append(out, f)
	}
	return out
}

// floorLabel is "floor " before a floor grant's name in a notice.
func floorLabel(floor bool) string {
	if floor {
		return "floor "
	}
	return ""
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// listed joins parts with "; ", naming at most maxNoticeTargets and
// counting the rest.
func listed(parts []string) string {
	if len(parts) <= maxNoticeTargets {
		return strings.Join(parts, "; ")
	}
	return strings.Join(parts[:maxNoticeTargets], "; ") + fmt.Sprintf("; and %d more", len(parts)-maxNoticeTargets)
}
