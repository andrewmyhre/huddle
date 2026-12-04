package server

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5/pgtype"
)

// SessionPullRequest is the pull request shown on a session (IMM-2954).
type SessionPullRequest struct {
	Number     int    `json:"number" doc:"The pull request number."`
	URL        string `json:"url" doc:"https://github.com/<owner>/<name>/pull/<number>."`
	Repository string `json:"repository" doc:"owner/name, lowercased."`
	State      string `json:"state,omitempty" required:"false" enum:"open,closed,merged" doc:"Absent when Huddle has had no webhook for the pull request (an agent reported its URL, but nothing has arrived)."`
	Draft      bool   `json:"draft,omitempty" required:"false" doc:"Absent unless true."`
	Checks     string `json:"checks,omitempty" required:"false" enum:"none,pending,success,failure" doc:"The checks of the pull request's head commit: failure when any failed, else pending when any is not finished, else success; none when none was seen. Absent when state is."`
	Reported   bool   `json:"reported,omitempty" required:"false" doc:"Absent unless true: the pull request is the one the agent reported rather than the one found by branch."`
}

// pullRequestsOf is the pull request of each of ids that has one, by session
// id: one read for a page of rows the caller was already allowed to read.
func (a *SessionAPI) pullRequestsOf(ctx context.Context, ids []pgtype.UUID) (map[string]*SessionPullRequest, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := a.q.ListSessionPullRequests(ctx, ids)
	if err != nil {
		return nil, a.internal(ctx, "list session pull requests", err)
	}
	out := make(map[string]*SessionPullRequest, len(rows))
	for _, r := range rows {
		out[uuidString(r.SessionID)] = &SessionPullRequest{
			Number: int(r.Number), Repository: r.Repository,
			URL:   "https://github.com/" + r.Repository + "/pull/" + strconv.Itoa(int(r.Number)),
			State: r.State, Draft: r.Draft, Checks: r.Checks, Reported: r.Reported,
		}
	}
	return out, nil
}

// fillPullRequests sets PullRequest on each of a project listing's sessions.
func (a *SessionAPI) fillPullRequests(ctx context.Context, cs []Conversation) error {
	ids := make([]pgtype.UUID, 0, len(cs))
	for i := range cs {
		if id, err := parseUUID(cs[i].ID); err == nil {
			ids = append(ids, id)
		}
	}
	prs, err := a.pullRequestsOf(ctx, ids)
	if err != nil {
		return err
	}
	for i := range cs {
		cs[i].PullRequest = prs[cs[i].ID]
	}
	return nil
}
