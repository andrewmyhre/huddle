package github

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/integrations"
)

// The scoped installation token a session's pod holds for git (IMM-3004, ADR
// 0004 section 8.2 option B). It is minted at every launch and resume, narrowed
// to the project's linked repositories, and never stored.

// SessionPermissions is the whole permission set of a session token: push and
// open pull requests, read metadata. Never "workflows" (a token that can edit
// workflow files can run code with the repository's secrets) and never
// administration. A permission the App was not granted is refused by GitHub,
// so the mint fails rather than widening.
var SessionPermissions = map[string]string{"contents": "write", "pull_requests": "write", "metadata": "read"}

// ErrSuspended is a session token asked of a suspended installation.
var ErrSuspended = errors.New("github: the installation is suspended")

// ErrNotInstalled is a session token asked of an organization with no
// installation, or a deployment with no App.
var ErrNotInstalled = errors.New("github: GitHub is not installed")

// SessionRepo is one linked repository: its lowercased "owner/name" and
// GitHub's numeric id as the link stored it ("" when the link has none).
type SessionRepo struct {
	FullName   string
	ExternalID string
}

// SessionToken mints the token for repos, narrowed to exactly them. It
// narrows by numeric id when every repository has one (a rename cannot widen
// or break it) and by name otherwise. With no repository it mints nothing:
// an unnarrowed token would reach every repository of the installation.
func (g *GitHub) SessionToken(ctx context.Context, h integrations.Host, cfg integrations.Config, repos []SessionRepo) (Token, error) {
	if len(repos) == 0 {
		return Token{}, errors.New("github: no linked repositories")
	}
	app, ok := g.App()
	if !ok {
		return Token{}, ErrNotInstalled
	}
	id, ok := InstallationID(cfg.Public)
	if !ok {
		return Token{}, ErrNotInstalled
	}
	if s, _ := cfg.Public["suspended"].(bool); s {
		return Token{}, ErrSuspended
	}
	opts := TokenOptions{Permissions: SessionPermissions}
	var ids []int64
	for _, r := range repos {
		if _, _, ok := splitRepo(r.FullName); !ok {
			return Token{}, errors.New("github: a linked repository has an invalid name")
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(r.ExternalID), 10, 64); err == nil && n > 0 {
			ids = append(ids, n)
		}
	}
	if len(ids) == len(repos) {
		opts.RepositoryIDs = ids
	} else {
		// By name only the name half is sent, so a link whose owner is not the
		// installation's account could name another repository of the same
		// name that the installation also holds. Skip it, with a warning.
		login, _ := cfg.Public["account_login"].(string)
		_, _, _, log := g.seams()
		for _, r := range repos {
			owner, name, _ := splitRepo(r.FullName)
			if login != "" && !strings.EqualFold(owner, login) {
				log.Warn("github: a linked repository was left out of the session token: its owner is not the installation's account",
					zap.String("repository", r.FullName))
				continue
			}
			opts.Repositories = append(opts.Repositories, name)
		}
		if len(opts.Repositories) == 0 {
			return Token{}, errors.New("github: no linked repository belongs to the installation's account")
		}
	}
	return NewClient(app, h.HTTP()).InstallationToken(ctx, id, opts)
}
