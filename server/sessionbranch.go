package server

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// maxBranchBytes is the longest branch a session keeps (the column's check
// says the same). Git allows longer names; a name over this is cut at a rune
// boundary rather than refused, since it is shown, never resolved.
const maxBranchBytes = 255

// cleanBranch is a reported branch as it is stored: scrubbed of the
// session's credentials (the text came from a pod), trimmed, cut to
// maxBranchBytes, and empty when it holds a control character, which no git
// branch name can (git check-ref-format), a Unicode format character or a line or paragraph separator (unsafeBranchRune), so it is not a branch. Empty means
// "no branch".
func cleanBranch(raw string, scrub func(string) string) string {
	b := strings.TrimSpace(raw)
	if b == "" || strings.IndexFunc(b, unsafeBranchRune) >= 0 {
		return ""
	}
	if scrub != nil {
		b = scrub(b)
	}
	if len(b) > maxBranchBytes {
		b = b[:maxBranchBytes]
		for !utf8.ValidString(b) {
			b = b[:len(b)-1]
		}
	}
	return b
}

// unsafeBranchRune is a rune a branch name cannot hold and a reader should not
// be shown: a control character (git check-ref-format refuses them), a Unicode
// format character (category Cf: the bidi overrides and isolates, zero-width
// space, joiner and non-joiner, the BOM, which can make a name read as another
// one or as nothing) and the line and paragraph separators U+2028 and U+2029.
func unsafeBranchRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
}

// recordBranch stores the git branch the harness reports (IMM-2952). An
// empty branch is stored too: the workspace has none now (a detached HEAD, a
// repository left), and the earlier one must stop showing. A failed write is
// logged, not fatal: the next report writes again, and the session does not
// depend on it. The write is fenced on the run's generation, so a
// superseded run cannot overwrite its successor's branch.
func (r *sessionRun) recordBranch(b *harnessv1.BranchReport) {
	branch := cleanBranch(b.GetBranch(), r.scrub.text)
	if _, err := r.c.store.SetSessionBranch(r.ctx, sqlc.SetSessionBranchParams{SessionID: r.id, Generation: r.gen, Branch: branch}); err != nil {
		r.log.Warn("session: store the reported branch failed", zap.String("scope", logging.ScopeAPI), zap.Error(err))
	}
}

// branchesOf is the branch of each of ids that has one, by session id: one
// read for a page. The ids are rows the caller was already allowed to read
// (the project listing's, the read's, the Activity listing's readable set),
// so it scopes nothing itself.
func (a *SessionAPI) branchesOf(ctx context.Context, ids []pgtype.UUID) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := a.q.ListSessionBranches(ctx, ids)
	if err != nil {
		return nil, a.internal(ctx, "list session branches", err)
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[uuidString(r.SessionID)] = r.Branch
	}
	return out, nil
}

// fillBranches sets Branch on each of a project listing's sessions.
func (a *SessionAPI) fillBranches(ctx context.Context, cs []Conversation) error {
	ids := make([]pgtype.UUID, 0, len(cs))
	for i := range cs {
		if id, err := parseUUID(cs[i].ID); err == nil {
			ids = append(ids, id)
		}
	}
	branches, err := a.branchesOf(ctx, ids)
	if err != nil {
		return err
	}
	for i := range cs {
		cs[i].Branch = branches[cs[i].ID]
	}
	return nil
}
