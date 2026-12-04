package server

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

type githubRepositoryLinkQueries interface {
	ListGitHubRepositoryLinkProjects(ctx context.Context, arg sqlc.ListGitHubRepositoryLinkProjectsParams) ([]pgtype.UUID, error)
	RenameGitHubRepositoryLinks(ctx context.Context, arg sqlc.RenameGitHubRepositoryLinksParams) (int64, error)
}

// GitHubRepositoryLinks answers the GitHub webhook's question, which projects
// of an organization follow a repository (IMM-2983), over
// project_integration_links. It implements github.RepositoryLinks and
// github.RepositoryRenamer. Only the organization's own enabled GitHub
// integration routes, so another organization's link to the same repository
// name is never a match.
type GitHubRepositoryLinks struct {
	q githubRepositoryLinkQueries
}

// NewGitHubRepositoryLinks returns the lookup over pool.
func NewGitHubRepositoryLinks(pool *pgxpool.Pool) *GitHubRepositoryLinks {
	return &GitHubRepositoryLinks{q: sqlc.New(pool)}
}

func orgUUID(s string) (pgtype.UUID, error) {
	var o pgtype.UUID
	if err := o.Scan(s); err != nil || !o.Valid {
		return o, errors.New("github repository links: organization id is not a uuid")
	}
	return o, nil
}

// ProjectsForRepository lists the project ids that linked repository
// ("owner/name", lowercased).
func (l *GitHubRepositoryLinks) ProjectsForRepository(ctx context.Context, organizationID, repository string) ([]string, error) {
	o, err := orgUUID(organizationID)
	if err != nil {
		return nil, err
	}
	ids, err := l.q.ListGitHubRepositoryLinkProjects(ctx, sqlc.ListGitHubRepositoryLinkProjectsParams{OrganizationID: o, ResourceID: repository})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, uuidString(id))
	}
	return out, nil
}

// RenameRepository gives every link that holds the numeric repository id the
// new name, and reports whether any changed.
func (l *GitHubRepositoryLinks) RenameRepository(ctx context.Context, organizationID string, repositoryID int64, newFullName string) (bool, error) {
	o, err := orgUUID(organizationID)
	if err != nil {
		return false, err
	}
	n, err := l.q.RenameGitHubRepositoryLinks(ctx, sqlc.RenameGitHubRepositoryLinksParams{OrganizationID: o, ExternalID: strconv.FormatInt(repositoryID, 10), NewName: newFullName, NewLabel: newFullName})
	return n > 0, err
}
