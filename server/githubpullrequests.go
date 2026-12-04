package server

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations/github"
)

// Pull request state for a session's branch (IMM-2954, ADR 0004 section 8).
// The webhook (IMM-2982) hands each pull_request, check_suite and check_run
// event for a linked repository to GitHubPullRequests, which keeps the state;
// the session API reads it back by branch, or by the pull request an agent
// reported. Nothing here calls GitHub, and nothing is backfilled for a pull
// request opened before its repository was linked.

type githubPullRequestStore interface {
	ClaimGitHubEventDelivery(ctx context.Context, arg sqlc.ClaimGitHubEventDeliveryParams) (int64, error)
	UpsertGitHubPullRequest(ctx context.Context, arg sqlc.UpsertGitHubPullRequestParams) (int64, error)
	UpsertGitHubCheckOutcome(ctx context.Context, arg sqlc.UpsertGitHubCheckOutcomeParams) error
	RefreshGitHubPullRequestChecks(ctx context.Context, arg sqlc.RefreshGitHubPullRequestChecksParams) (int64, error)
}

// GitHubPullRequests implements github.EventSink over Postgres.
type GitHubPullRequests struct {
	pool *pgxpool.Pool
	log  *zap.Logger
	now  func() time.Time
	// within runs fn on a store inside one transaction.
	within func(ctx context.Context, fn func(githubPullRequestStore) error) error
}

var _ github.EventSink = (*GitHubPullRequests)(nil)

// NewGitHubPullRequests returns the sink over pool.
func NewGitHubPullRequests(pool *pgxpool.Pool, log *zap.Logger) *GitHubPullRequests {
	if log == nil {
		log = zap.NewNop()
	}
	g := &GitHubPullRequests{pool: pool, log: log, now: time.Now}
	g.within = func(ctx context.Context, fn func(githubPullRequestStore) error) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := fn(sqlc.New(tx)); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	return g
}

// checkOutcome reduces a check's status and conclusion to success, failure or
// pending. A completed check passes on success, neutral or skipped, and fails
// on anything else; one that is not completed is pending.
func checkOutcome(status, conclusion string) string {
	if status != "completed" {
		return "pending"
	}
	switch conclusion {
	case "success", "neutral", "skipped":
		return "success"
	}
	return "failure"
}

func checkKey(ev github.RepoEvent) string {
	if ev.Type == "check_run" {
		return "run:" + ev.CheckName
	}
	return "suite"
}

// RecordRepoEvent applies one event for one linked project. The delivery is
// claimed first, in the same transaction as the write, so a redelivery
// changes nothing and a failed write does not leave the delivery claimed.
func (g *GitHubPullRequests) RecordRepoEvent(ctx context.Context, ev github.RepoEvent) error {
	project, err := parseUUID(ev.ProjectID)
	if err != nil {
		return errors.New("github pull requests: project id is not a uuid")
	}
	if ev.RepositoryID < 1 || ev.Delivery == "" || ev.HeadSHA == "" {
		// Nothing to key it on: a repository with no numeric id cannot be told
		// apart from a recreated one, and a replay cannot be recognised.
		return nil
	}
	switch ev.Type {
	case "pull_request":
		if ev.PRNumber < 1 || (ev.State != "open" && ev.State != "closed" && ev.State != "merged") {
			return nil
		}
	case "check_suite", "check_run":
	default:
		return nil
	}
	return g.within(ctx, func(q githubPullRequestStore) error {
		n, err := q.ClaimGitHubEventDelivery(ctx, sqlc.ClaimGitHubEventDeliveryParams{Delivery: ev.Delivery, ProjectID: project, PrNumber: int32(ev.PRNumber)})
		if err != nil {
			return err
		}
		if n == 0 {
			return nil // applied before
		}
		if ev.Type == "pull_request" {
			at := ev.UpdatedAt
			if at.IsZero() {
				at = g.now()
			}
			if _, err := q.UpsertGitHubPullRequest(ctx, sqlc.UpsertGitHubPullRequestParams{
				ProjectID: project, RepositoryID: ev.RepositoryID, Number: int32(ev.PRNumber), Repository: ev.Repository,
				HeadBranch: ev.HeadBranch, HeadSha: ev.HeadSHA, HeadRepositoryID: ev.HeadRepositoryID, State: ev.State, Draft: ev.Draft,
				GithubUpdatedAt: pgtype.Timestamptz{Time: at, Valid: true},
			}); err != nil {
				return err
			}
		} else if err := q.UpsertGitHubCheckOutcome(ctx, sqlc.UpsertGitHubCheckOutcomeParams{
			ProjectID: project, RepositoryID: ev.RepositoryID, HeadSha: ev.HeadSHA, CheckKey: checkKey(ev), Outcome: checkOutcome(ev.State, ev.Conclusion),
		}); err != nil {
			return err
		}
		// Both kinds end the same way: the summary of every pull request whose
		// head is this commit is recomputed from the commit's checks.
		_, err = q.RefreshGitHubPullRequestChecks(ctx, sqlc.RefreshGitHubPullRequestChecksParams{ProjectID: project, RepositoryID: ev.RepositoryID, HeadSha: ev.HeadSHA})
		return err
	})
}

// prURLRe finds a GitHub pull request URL. Only github.com, only the
// owner/name/pull/<n> shape: the result is checked against the project's
// links before it is stored.
var prURLRe = regexp.MustCompile(`https://github\.com/([A-Za-z0-9._-]{1,100})/([A-Za-z0-9._-]{1,100})/pull/([1-9][0-9]{0,8})(?:[^0-9]|$)`)

// pullRequestFromOutput returns the last pull request URL in a tool's output
// as "owner/name" (lowercased) and number, or ok false. The last, because
// `gh pr create` prints the new URL at the end. An output is text a pod
// produced, so what it names is only ever displayed.
func pullRequestFromOutput(out string) (repository string, number int, ok bool) {
	ms := prURLRe.FindAllStringSubmatch(out, -1)
	for i := len(ms) - 1; i >= 0; i-- {
		owner, name := ms[i][1], ms[i][2]
		if owner == "." || owner == ".." || name == "." || name == ".." {
			continue
		}
		n, err := strconv.Atoi(ms[i][3])
		if err != nil || n < 1 {
			continue
		}
		return strings.ToLower(owner + "/" + name), n, true
	}
	return "", 0, false
}

// recordReportedPullRequest keeps the pull request URL in a finished tool's
// output as the session's reported pull request, when the project links that
// repository (the query checks). A failed write is logged, not fatal.
func (r *sessionRun) recordReportedPullRequest(output string) {
	repo, n, ok := pullRequestFromOutput(output)
	if !ok {
		return
	}
	if _, err := r.c.store.SetSessionPullRequest(r.ctx, sqlc.SetSessionPullRequestParams{SessionID: r.id, Generation: r.gen, Repository: repo, Number: int32(n)}); err != nil {
		r.log.Warn("session: store the reported pull request failed", zap.String("scope", logging.ScopeAPI), zap.Error(err))
	}
}
