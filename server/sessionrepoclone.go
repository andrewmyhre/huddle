package server

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.uber.org/zap"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/volumes"
)

// The repo_clone session event (IMM-3041): one per linked repository per
// launch, stored like a notice so it survives a reload and reads at the start
// of the session view. The harness reports it; the text came from a pod, so it
// is scrubbed of the session's credentials and bounded here as well.

// repoCloneEventKind is the stored kind of a repository clone report.
const repoCloneEventKind = "repo_clone"

// The statuses of a clone report.
const (
	// RepoCloning is progress, not an outcome (IMM-3043): the harness sends it
	// as a repository's clone starts, and its final status replaces it in the
	// session view.
	RepoCloning = "cloning"
	RepoCloned  = "cloned"
	RepoUpdated = "updated"
	RepoFailed  = "failed"
)

const (
	maxRepoCloneReason = 300
	maxRepoCloneName   = 200
	// maxRepoCloneEvents bounds the reports one run stores: a harness sends
	// two per linked repository (cloning, then the outcome), so a flood is a
	// bug or an attack.
	maxRepoCloneEvents = 200
)

// RepoCloneEvent is the stored event body, {"repo_clone": {...}}.
type RepoCloneEvent struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
	Status     string `json:"status"`
	Reason     string `json:"reason,omitempty"`
}

func cleanRepoCloneText(s string, max int, scrub func(string) string) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == ' ' || r == ' ' {
			return ' '
		}
		return r
	}, s)
	if scrub != nil {
		s = scrub(s)
	}
	if len(s) > max {
		s = s[:max]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// recordRepoClone stores one report as an event. A report with an unknown
// status, no repository, or a path outside the session's repository workspace
// is dropped with a warning, not stored.
func (r *sessionRun) recordRepoClone(c *harnessv1.RepoCloneReport) {
	ev := RepoCloneEvent{
		Repository: cleanRepoCloneText(c.GetRepository(), maxRepoCloneName, r.scrub.text),
		Path:       cleanRepoCloneText(c.GetPath(), maxRepoCloneName, r.scrub.text),
		Status:     c.GetStatus(),
	}
	// A reason rides a failure, and a clone that replaced the leftover of an
	// interrupted one (IMM-3044).
	if ev.Status == RepoFailed || ev.Status == RepoCloned {
		ev.Reason = cleanRepoCloneText(c.GetReason(), maxRepoCloneReason, r.scrub.text)
	}
	switch {
	case ev.Status != RepoCloning && ev.Status != RepoCloned && ev.Status != RepoUpdated && ev.Status != RepoFailed,
		ev.Repository == "", !strings.HasPrefix(ev.Path, volumes.SessionReposPath+"/"), strings.Contains(ev.Path, ".."):
		r.log.Warn("session: a malformed repository clone report was dropped")
		return
	}
	body, err := json.Marshal(map[string]RepoCloneEvent{"repo_clone": ev})
	if err != nil {
		return
	}
	now := r.c.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.repoClones >= maxRepoCloneEvents {
		return
	}
	r.repoClones++
	r.seq++
	r.pending = append(r.pending, sessionEvent{seq: r.seq, receivedAt: now, kind: repoCloneEventKind, event: body})
	if ev.Status == RepoFailed {
		r.log.Warn("session: a linked repository could not be cloned", zap.String("repository", ev.Repository), zap.String("reason", ev.Reason))
	}
}
