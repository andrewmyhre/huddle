package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// Repository is one repository an installation can see.
type Repository struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	Archived      bool   `json:"archived"`
	DefaultBranch string `json:"default_branch"`
}

// maxRepositoryPages and repositoryPageSize bound a listing: 2000 repositories
// is far past what a project links, and a runaway answer must not loop.
const (
	maxRepositoryPages = 20
	repositoryPageSize = 100
)

// installGet is an authenticated GET with an installation token. It returns
// the status and the (bounded) body for any answer GitHub gave, and an error
// only when no answer came. The error never carries the URL or the token.
func (c *Client) installGet(ctx context.Context, tok Token, path string) (int, []byte, error) {
	if c.http == nil {
		return 0, nil, errors.New("github: no HTTP client")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.app.APIBase+path, nil)
	if err != nil {
		return 0, nil, errors.New("github: bad request")
	}
	req.Header.Set("Authorization", "Bearer "+tok.Reveal())
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "huddle-go")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, errors.New("github: request failed")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if len(raw) > maxResponse {
		return 0, nil, errors.New("github: response too large")
	}
	return resp.StatusCode, raw, nil
}

// InstallationRepositories lists GET /installation/repositories with an
// installation token, every page up to the cap.
// truncated is true when the cap was reached with a full last page, so more
// may remain.
func (c *Client) InstallationRepositories(ctx context.Context, tok Token) ([]Repository, bool, error) {
	var all []Repository
	for page := 1; page <= maxRepositoryPages; page++ {
		status, raw, err := c.installGet(ctx, tok, "/installation/repositories?per_page=100&page="+strconv.Itoa(page))
		if err != nil {
			return nil, false, err
		}
		if status/100 != 2 {
			return nil, false, errors.New("github: " + strconv.Itoa(status) + " listing the installation's repositories")
		}
		var r struct {
			Repositories []Repository `json:"repositories"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, false, errors.New("github: unreadable answer")
		}
		all = append(all, r.Repositories...)
		if len(r.Repositories) < repositoryPageSize {
			return all, false, nil
		}
	}
	return all, true, nil
}

// isNotProtected reports whether a 404 answer is what GitHub says for a branch with no classic
// protection rule.
func isNotProtected(raw []byte) bool {
	var e struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &e)
	return strings.Contains(strings.ToLower(e.Message), "branch not protected")
}
