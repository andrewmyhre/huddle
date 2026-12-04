package server

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

type githubRepositoryLinkQueries interface {
	ListGitHubRepositoryLinkProjects(ctx context.Context, arg sqlc.ListGitHubRepositoryLinkProjectsParams) ([]pgtype.UUID, error)
	RenameGitHubRepositoryLinks(ctx context.Context, arg sqlc.RenameGitHubRepositoryLinksParams) (int64, error)
	CountGitHubRepositoryLinksNotNamed(ctx context.Context, arg sqlc.CountGitHubRepositoryLinksNotNamedParams) (int64, error)
}

// GitHubRepositoryLinks answers the GitHub webhook's question, which projects
// of an organization follow a repository (IMM-2983), over
// project_integration_links. It implements github.RepositoryLinks and
// github.RepositoryRenamer. Only the organization's own enabled GitHub
// integration routes, so another organization's link to the same repository
// name is never a match.
type GitHubRepositoryLinks struct {
	q   githubRepositoryLinkQueries
	log *zap.Logger
}

// WithLogger sets the logger the skipped renames are reported to.
func (l *GitHubRepositoryLinks) WithLogger(log *zap.Logger) *GitHubRepositoryLinks {
	l.log = log
	return l
}

// NewGitHubRepositoryLinks returns the lookup over pool.
func NewGitHubRepositoryLinks(pool *pgxpool.Pool) *GitHubRepositoryLinks {
	return &GitHubRepositoryLinks{q: sqlc.New(pool), log: zap.NewNop()}
}

func orgUUID(s string) (pgtype.UUID, error) {
	var o pgtype.UUID
	if err := o.Scan(s); err != nil || !o.Valid {
		return o, errors.New("github repository links: organization id is not a uuid")
	}
	return o, nil
}

// ProjectsForRepository lists the project ids that linked repository
// ("owner/name", lowercased) with GitHub's numeric id (0: the event had none, so
// the name alone decides). An integration that is turned off routes nothing.
func (l *GitHubRepositoryLinks) ProjectsForRepository(ctx context.Context, organizationID, repository string, repositoryID int64) ([]string, error) {
	o, err := orgUUID(organizationID)
	if err != nil {
		return nil, err
	}
	ids, err := l.q.ListGitHubRepositoryLinkProjects(ctx, sqlc.ListGitHubRepositoryLinkProjectsParams{OrganizationID: o, ResourceID: repository, ExternalID: externalID(repositoryID)})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, uuidString(id))
	}
	return out, nil
}

func externalID(id int64) string {
	if id < 1 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

// RenameRepository gives every link that holds the numeric repository id the
// new name, and reports whether any changed.
func (l *GitHubRepositoryLinks) RenameRepository(ctx context.Context, organizationID string, repositoryID int64, newFullName string) (bool, error) {
	o, err := orgUUID(organizationID)
	if err != nil {
		return false, err
	}
	params := sqlc.RenameGitHubRepositoryLinksParams{OrganizationID: o, ExternalID: strconv.FormatInt(repositoryID, 10), NewName: newFullName, NewLabel: newFullName}
	n, err := l.q.RenameGitHubRepositoryLinks(ctx, params)
	if err != nil {
		return false, err
	}
	// A link still holding the id under another name was skipped: the new name
	// was already linked in its project, or the repository moved to an owner
	// that is not the installation's account. The link keeps routing nothing.
	skipped, err := l.q.CountGitHubRepositoryLinksNotNamed(ctx, sqlc.CountGitHubRepositoryLinksNotNamedParams{OrganizationID: o, ExternalID: params.ExternalID, NewName: newFullName})
	if err == nil && skipped > 0 {
		l.log.Warn("github repository rename skipped for linked projects: the new name is already linked or its owner is not the installation's account",
			zap.String("organization", organizationID), zap.Int64("repository_id", repositoryID), zap.Int64("skipped", skipped))
	}
	return n > 0, nil
}
