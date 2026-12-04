package github

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/integrations"
)

// RepositoryRenamer is an optional capability of the RepositoryLinks that
// WithRepositoryLinks installs: a repository was renamed or transferred, so
// every link that holds its numeric id takes the new name (IMM-2983 decision:
// a link follows the repository by GitHub's id, never by its name). The App
// must subscribe to the Repository event for this to arrive; without it a
// renamed repository's events are dropped until it is linked again.
type RepositoryRenamer interface {
	RenameRepository(ctx context.Context, organizationID string, repositoryID int64, newFullName string) (bool, error)
}

func (g *GitHub) handleRepository(ctx context.Context, ev integrations.Event) error {
	links, _, _, log := g.seams()
	var p struct {
		Action     string `json:"action"`
		Repository struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return nil
	}
	if p.Action != "renamed" && p.Action != "transferred" {
		return nil
	}
	rn, ok := links.(RepositoryRenamer)
	if !ok || p.Repository.ID < 1 || !repoRe.MatchString(p.Repository.FullName) {
		return nil
	}
	changed, err := rn.RenameRepository(ctx, ev.Org, p.Repository.ID, strings.ToLower(p.Repository.FullName))
	if err != nil {
		return err
	}
	log.Info("github repository renamed", zap.String("organization", ev.Org), zap.String("repository_id", strconv.FormatInt(p.Repository.ID, 10)), zap.Bool("changed", changed))
	return nil
}
