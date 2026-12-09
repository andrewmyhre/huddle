package server

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	kv "github.com/andrewmyhre/huddle/volumes"
)

// The storage view (IMM-3153, epic IMM-3148): what claims a project and a
// session have, as the cluster reports them.
//
//	GET /api/v1/projects/{projectID}/storage
//	GET /api/v1/projects/{projectID}/sessions/{sessionID}/storage
//
// Both are read-only. They answer from the cluster at request time (claims,
// pods and the bound volumes' node affinity) and store nothing. The session
// route lists the session's repository claim first, then the project's.

// storageTimeout bounds the cluster calls of one request.
const storageTimeout = 15 * time.Second

// StorageMount is a pod that mounts a claim.
type StorageMount struct {
	Pod       string `json:"pod" doc:"The pod's name."`
	SessionID string `json:"session_id" doc:"The session the pod serves, from its huddle-go/session label; empty when it has none."`
	Phase     string `json:"phase" doc:"The pod's phase: Pending, Running, Succeeded, Failed or Unknown."`
	Node      string `json:"node" doc:"The node the pod runs on; empty while it is not scheduled."`
}

// StorageClaim is one claim in the storage view.
type StorageClaim struct {
	Name          string         `json:"name" doc:"The claim's name in the agents namespace."`
	Role          string         `json:"role" enum:"files,sessions,repos,volume" doc:"What the claim is for: the project's files (/workspace), its sessions (SDK state), a session's repositories (/repos) or an extra volume (/mnt/<name>)."`
	StorageClass  string         `json:"storage_class" doc:"The claim's storage class; empty when it asked for none."`
	AccessModes   []string       `json:"access_modes" doc:"The claim's access modes, such as ReadWriteMany."`
	RequestedSize string         `json:"requested_size" doc:"The size the claim asked for, such as 5Gi."`
	Phase         string         `json:"phase" enum:"Pending,Bound,Lost" doc:"The claim's phase."`
	NodePin       []string       `json:"node_pin" doc:"The nodes the bound volume is pinned to, from its node affinity. Empty when the volume is not node-local or node_pin_known is false."`
	NodePinKnown  bool           `json:"node_pin_known" doc:"False when the claim is bound but the API cannot read its volume, so the pin is unknown rather than absent."`
	MountedBy     []StorageMount `json:"mounted_by" doc:"The pods that mount the claim now."`
	// DiffersFromSettings is reserved for the migration work (IMM-3151,
	// IMM-3154): true when the claim's class, access mode or size no longer
	// matches the configured volume settings, so a migration is pending. It is
	// absent until that work fills it, which means "not compared", not "equal".
	DiffersFromSettings *bool `json:"differs_from_settings,omitempty" doc:"Whether the claim differs from the configured settings (a migration is pending). Absent while the server does not compare them."`
}

// StorageOutput is the answer of both storage routes.
type StorageOutput struct {
	Body struct {
		Claims []StorageClaim `json:"claims" doc:"The claims, the session's repositories first, then files, sessions and extra volumes."`
	}
}

// ProjectStorageInput names a project.
type ProjectStorageInput struct {
	ProjectID string `path:"projectID" doc:"The project's id."`
}

// SessionStorageInput names a session of a project.
type SessionStorageInput struct {
	ProjectID string `path:"projectID" doc:"The project's id."`
	SessionID string `path:"sessionID" doc:"The session's id."`
}

type storageSessions interface {
	GetSession(ctx context.Context, id pgtype.UUID) (sqlc.Session, error)
}

// StorageAPI serves the storage view.
type StorageAPI struct {
	inspect  kv.StorageInspector
	sessions storageSessions
	log      *zap.Logger
}

// NewStorageAPI returns the handler. The OpenAPI command passes nils.
func NewStorageAPI(i kv.StorageInspector, sessions storageSessions, log *zap.Logger) *StorageAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &StorageAPI{inspect: i, sessions: sessions, log: log}
}

// Project is GET /api/v1/projects/{projectID}/storage.
func (a *StorageAPI) Project(ctx context.Context, in *ProjectStorageInput) (*StorageOutput, error) {
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	claims, err := a.inspect.ProjectStorage(cctx, uuidString(project))
	return a.answer(ctx, claims, err)
}

// Session is GET /api/v1/projects/{projectID}/sessions/{sessionID}/storage.
func (a *StorageAPI) Session(ctx context.Context, in *SessionStorageInput) (*StorageOutput, error) {
	var project, id pgtype.UUID
	if err := project.Scan(in.ProjectID); err != nil || !project.Valid {
		return nil, errNoSuchSession()
	}
	if err := id.Scan(in.SessionID); err != nil || !id.Valid {
		return nil, errNoSuchSession()
	}
	row, err := a.sessions.GetSession(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.ProjectID != project) {
		return nil, errNoSuchSession()
	}
	if err != nil {
		a.log.Warn("read session failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error500InternalServerError("the session store failed; try again")
	}
	// A caller that holds only the own variant of the read sees only the
	// sessions it created, as for the session itself.
	if OwnOnly(ctx) {
		if by, ok := actorFromContext(ctx); !ok || by != row.CreatedBy {
			return nil, errNoSuchSession()
		}
	}
	cctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	claims, err := a.inspect.SessionStorage(cctx, uuidString(project), uuidString(id))
	return a.answer(ctx, claims, err)
}

func (a *StorageAPI) answer(ctx context.Context, claims []kv.ClaimInfo, err error) (*StorageOutput, error) {
	if err != nil {
		a.log.Warn("read storage failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error502BadGateway("the cluster's storage could not be read; try again")
	}
	out := &StorageOutput{}
	out.Body.Claims = make([]StorageClaim, 0, len(claims))
	for _, c := range claims {
		sc := StorageClaim{
			Name: c.Name, Role: c.Role, StorageClass: c.StorageClass, AccessModes: nonNilStrings(c.AccessModes),
			RequestedSize: c.RequestedSize, Phase: c.Phase, NodePin: nonNilStrings(c.PinnedNodes), NodePinKnown: c.PinKnown,
			MountedBy: make([]StorageMount, 0, len(c.Mounts)),
		}
		for _, m := range c.Mounts {
			sc.MountedBy = append(sc.MountedBy, StorageMount{Pod: m.Pod, SessionID: m.SessionID, Phase: m.Phase, Node: m.Node})
		}
		out.Body.Claims = append(out.Body.Claims, sc)
	}
	return out, nil
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
