package server

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// githubWebhookActor is the audit actor and updated_by of a change GitHub's
// own installation webhook makes.
const githubWebhookActor = "github-webhook"

type githubInstallationQueries interface {
	ClearGitHubInstallation(ctx context.Context, arg sqlc.ClearGitHubInstallationParams) (int64, error)
	SetGitHubInstallationSuspended(ctx context.Context, arg sqlc.SetGitHubInstallationSuspendedParams) (int64, error)
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
}

// GitHubInstallations changes an organization's GitHub installation when
// GitHub says it was deleted or (un)suspended (IMM-2982). It is the server-set
// path: only the signed webhook, never a request, reaches it. It implements
// github.InstallationStore. Each change and its audit row are one transaction,
// and a statement that matches no row (a repeat, or an installation the
// organization no longer holds) writes nothing.
type GitHubInstallations struct {
	pool *pgxpool.Pool
	// tx runs fn in a transaction; replaced in tests.
	tx func(ctx context.Context, fn func(githubInstallationQueries) error) error
}

// NewGitHubInstallations returns the store over pool.
func NewGitHubInstallations(pool *pgxpool.Pool) *GitHubInstallations {
	g := &GitHubInstallations{pool: pool}
	g.tx = func(ctx context.Context, fn func(githubInstallationQueries) error) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
	}
	return g
}

func (g *GitHubInstallations) change(ctx context.Context, org, installation, action, subject string, run func(q githubInstallationQueries, o pgtype.UUID) (int64, error)) (bool, error) {
	var o pgtype.UUID
	if err := o.Scan(org); err != nil || !o.Valid {
		return false, errors.New("github installation: organization id is not a uuid")
	}
	var changed bool
	err := g.tx(ctx, func(q githubInstallationQueries) error {
		n, err := run(q, o)
		if err != nil || n == 0 {
			return err
		}
		id, err := newUUID()
		if err != nil {
			return err
		}
		changed = true
		return q.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: o, Actor: githubWebhookActor,
			Kind: "integration", Action: action, Subject: subject})
	})
	return changed, err
}

// ClearInstallation unbinds the installation from the organization's GitHub
// integration, which stays installed and enabled but routes nothing.
func (g *GitHubInstallations) ClearInstallation(ctx context.Context, org, installation string) (bool, error) {
	return g.change(ctx, org, installation, "delete", "github installation removed by GitHub", func(q githubInstallationQueries, o pgtype.UUID) (int64, error) {
		return q.ClearGitHubInstallation(ctx, sqlc.ClearGitHubInstallationParams{UpdatedBy: githubWebhookActor, OrganizationID: o, InstallationID: installation})
	})
}

// SetSuspended flags or unflags the installation as suspended.
func (g *GitHubInstallations) SetSuspended(ctx context.Context, org, installation string, suspended bool) (bool, error) {
	subject := "github installation resumed by GitHub"
	if suspended {
		subject = "github installation suspended by GitHub"
	}
	return g.change(ctx, org, installation, "set", subject, func(q githubInstallationQueries, o pgtype.UUID) (int64, error) {
		return q.SetGitHubInstallationSuspended(ctx, sqlc.SetGitHubInstallationSuspendedParams{Suspended: suspended, UpdatedBy: githubWebhookActor, OrganizationID: o, InstallationID: installation})
	})
}
