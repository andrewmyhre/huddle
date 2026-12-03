package server

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// A project's internet egress toggle (IMM-2486, ADR 0002 section 10, which
// replaces D2's per-hostname addresses). Off by default. When on, each
// launch's NetworkPolicy also allows every public address on TCP 80 and
// 443 (the kube driver's internet rule, egress.InternetExceptV4; no IPv6),
// never the LAN or the cluster's internal addresses. Every member reads it
// (ProjectEgress: Read); only an Organization Admin or Owner turns it on
// (ProjectEgress: Create) or off (ProjectEgress: Delete). Each change
// writes a project_audit_events row (kind egress, action enable or
// disable, subject internetAuditSubject) in the same transaction, and a log
// line. It applies to each running session at once (SessionAPI.EgressChanged,
// IMM-2771) and to every later launch, like the allow-list.

// internetAuditSubject is the audit row's subject for the toggle, beside
// the allow-list's "namespace media" and "service media/tv".
const internetAuditSubject = "internet (public addresses, TCP 80 and 443)"

// ProjectInternetEgress is a project's internet egress toggle.
type ProjectInternetEgress struct {
	Enabled   bool       `json:"enabled" doc:"Whether the project's conversations may reach public addresses on TCP 80 and 443. Never the LAN or the cluster's internal addresses."`
	EnabledBy string     `json:"enabled_by,omitempty" doc:"The OIDC subject of the person who turned it on; absent while off."`
	EnabledAt *time.Time `json:"enabled_at,omitempty" doc:"When it was turned on; absent while off."`
}

// ProjectInternetEgressOutput is the response of the internet egress
// routes.
type ProjectInternetEgressOutput struct {
	Body ProjectInternetEgress
}

func internetAnswer(r sqlc.ProjectInternetEgress) *ProjectInternetEgressOutput {
	at := r.EnabledAt.Time
	return &ProjectInternetEgressOutput{Body: ProjectInternetEgress{Enabled: true, EnabledBy: r.EnabledBy, EnabledAt: &at}}
}

// GetInternet is GET /api/v1/projects/{projectID}/egress/internet.
func (a *ProjectEgressAPI) GetInternet(ctx context.Context, in *ProjectEgressInput) (*ProjectInternetEgressOutput, error) {
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if _, err := a.store.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	row, err := a.store.GetProjectInternetEgress(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return &ProjectInternetEgressOutput{}, nil
	} else if err != nil {
		return nil, a.internal(ctx, "read project internet egress", err)
	}
	return internetAnswer(row), nil
}

// EnableInternet is POST /api/v1/projects/{projectID}/egress/internet. On
// already is not an error: it answers the stored state and writes no audit
// row, since nothing changed.
func (a *ProjectEgressAPI) EnableInternet(ctx context.Context, in *ProjectEgressInput) (*ProjectInternetEgressOutput, error) {
	return a.setInternet(ctx, in, true)
}

// DisableInternet is DELETE /api/v1/projects/{projectID}/egress/internet.
// Off already is not an error and writes no audit row. A running
// session's policy follows at once (IMM-2771).
func (a *ProjectEgressAPI) DisableInternet(ctx context.Context, in *ProjectEgressInput) (*ProjectInternetEgressOutput, error) {
	return a.setInternet(ctx, in, false)
}

func (a *ProjectEgressAPI) setInternet(ctx context.Context, in *ProjectEgressInput, on bool) (*ProjectInternetEgressOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errEgressCaller()
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	out := &ProjectInternetEgressOutput{}
	changed := false
	err = a.store.inTx(ctx, func(tx projectEgressTx) error {
		if _, err := tx.LockProjectForEgress(ctx, project); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchProject()
		} else if err != nil {
			return a.internal(ctx, "lock project", err)
		}
		if on {
			row, err := tx.EnableProjectInternetEgress(ctx, sqlc.EnableProjectInternetEgressParams{ProjectID: project, EnabledBy: s.UserID})
			if errors.Is(err, pgx.ErrNoRows) {
				// On already: answer what is stored.
				row, err = tx.GetProjectInternetEgress(ctx, project)
				if err != nil {
					return a.internal(ctx, "read project internet egress", err)
				}
				out = internetAnswer(row)
				return nil
			} else if err != nil {
				return a.internal(ctx, "store project internet egress", err)
			}
			out, changed = internetAnswer(row), true
			return a.auditInternet(ctx, tx, project, s.UserID, "enable")
		}
		if _, err := tx.DisableProjectInternetEgress(ctx, project); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return a.internal(ctx, "delete project internet egress", err)
		}
		changed = true
		return a.auditInternet(ctx, tx, project, s.UserID, "disable")
	})
	if err != nil {
		return nil, err
	}
	if changed {
		msg := "project internet egress disabled"
		if on {
			msg = "project internet egress enabled"
		}
		a.log.Info(msg,
			zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(project)), zap.String("by", s.UserID))
		a.changed(ctx, project)
	}
	return out, nil
}

func (a *ProjectEgressAPI) auditInternet(ctx context.Context, tx projectEgressTx, project pgtype.UUID, actor, action string) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := tx.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: project, Actor: actor,
		Kind: "egress", Action: action, Subject: internetAuditSubject}); err != nil {
		return a.internal(ctx, "write project audit event", err)
	}
	return nil
}

// LaunchInternetEgress is whether one launch gets the internet rules
// (runtime.Spec.InternetEgress): the project's toggle, read at the launch.
// A failure to read it refuses the launch, as an unreadable allow-list
// does: launching without it would silently drop egress the project was
// given (or, were it read as on, give egress it was not).
func (a *ProjectEgressAPI) LaunchInternetEgress(ctx context.Context, project pgtype.UUID) (bool, error) {
	if a.store == nil {
		return false, nil
	}
	_, err := a.store.GetProjectInternetEgress(ctx, project)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}
