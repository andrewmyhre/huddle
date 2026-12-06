package server

import (
	"context"
	"strings"

	"go.uber.org/zap"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// The per-call check of personal MCP servers (IMM-2782).
//
// A personal server is its owner's own account, and what a tool returns is
// stored as a session event that the session's participants read. So a call
// to a personal server (`my_*`) goes through only when the person who asked
// for the current turn owns that connection. Who else is in the session does
// not matter, and nothing is attached or detached when someone joins or
// leaves: the servers stay in the session's list (subject to the
// allow_personal_mcp switches and the unattended rule) and each call is
// judged on its own.
//
// Who the requester is:
//
//   - A turn a person's message started: that person. The steps the agent
//     takes within that turn have the same requester. A message folded into a
//     turn already running joins it when the agent takes it in, so from then
//     on the turn has both authors.
//   - A turn that combines messages from several people: refused, unless every
//     author is the owner (which is one person).
//   - A message from a project token: the token's creator, when that is a
//     person. Otherwise nobody.
//   - A turn the harness started by itself (a background sub-agent finished,
//     which no message asked for): the author of the latest message given to the
//     harness, whose work it continues. A session with no message has nobody.
//   - A child session: the requester of the parent's turn that dispatched it,
//     fixed when it launched (mcpRequester.fixed). A child that is resumed has
//     nobody, since the requester is not stored. An unattended session has
//     no MCP server at all, so it never has a requester to check.
//
// The check is made where the proxy resolves a call (mcpCheck), so it holds
// for a harness that never learns the list changed.

// mcpRequester is who a turn's personal-server calls act for.
type mcpRequester struct {
	// who is the one person every author of the turn resolves to; empty when
	// refuse says why there is none.
	who string
	// refuse says, in words the agent can relay, why no one person asked.
	refuse string
	// fixed is set on a child's requester: the parent's, taken at dispatch,
	// which the child's own message does not change.
	fixed bool
}

const (
	requesterNobody  = "nobody who can own a personal server asked for this turn"
	requesterSeveral = "several people asked for this turn"
	requesterUnknown = "who asked for this turn could not be read"
)

// mcpTokenOwners reads the person who created a project token. It is an
// optional part of the MCP store: one without it resolves a token's message
// to nobody, the safe side.
type mcpTokenOwners interface {
	// ProjectTokenCreator is the created_by of the token named name in the
	// project, and false when there is none.
	ProjectTokenCreator(ctx context.Context, projectID, name string) (string, bool, error)
}

// turnAuthorsLocked is the authors of the messages the current turn has taken
// in: sent to the harness, not finished, and (from a harness that says so)
// consumed by the agent. A message the agent has not read yet is not part of
// the turn, so it asks nothing of it. A turn no message started (one the
// harness began itself) has no author and so no requester. r.mu must be held.
func (r *sessionRun) turnAuthorsLocked() []string {
	var authors []string
	for i := range r.prompts {
		p := &r.prompts[i]
		if p.done || !p.sent {
			continue
		}
		if r.consumedCapable && p.consumedAt.IsZero() {
			continue
		}
		authors = append(authors, p.author)
	}
	return authors
}

// mcpTurn is who asked for the turn at the moment an MCP request arrived: the
// run's fixed requester (a child's), or the authors then. The request is served
// on its own goroutine, possibly after the next message was taken in, and it
// must be judged by the turn that made it (IMM-2782).
type mcpTurn struct {
	fixed   mcpRequester
	authors []string
}

type mcpTurnKey struct{}

func withMCPTurn(ctx context.Context, t mcpTurn) context.Context {
	return context.WithValue(ctx, mcpTurnKey{}, t)
}

// captureTurn reads the turn now, under mu and without a database read.
func (r *sessionRun) captureTurn() mcpTurn {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mcpRequester.fixed {
		return mcpTurn{fixed: r.mcpRequester}
	}
	return mcpTurn{authors: r.turnAuthorsLocked()}
}

// requesterNow is who asked for the turn: the one captured when the request
// arrived when ctx carries it, else the turn the run is in now.
func (r *sessionRun) requesterNow(ctx context.Context) mcpRequester {
	t, ok := ctx.Value(mcpTurnKey{}).(mcpTurn)
	if !ok {
		t = r.captureTurn()
	}
	if t.fixed.fixed {
		return t.fixed
	}
	return r.resolveRequester(ctx, t.authors)
}

// resolveRequester turns the authors of a turn into the one person who asked
// for it, or the reason there is none.
func (r *sessionRun) resolveRequester(ctx context.Context, authors []string) mcpRequester {
	if len(authors) == 0 {
		return mcpRequester{refuse: requesterNobody}
	}
	who := ""
	for _, a := range authors {
		if strings.HasPrefix(a, subagentSubjectPrefix) {
			// A sub-agent's result started the turn (IMM-3096): no person asked.
			return mcpRequester{refuse: requesterNobody}
		}
		person := a
		if strings.HasPrefix(a, "token:") {
			var ok bool
			var err error
			person, ok, err = r.tokenCreator(ctx, strings.TrimPrefix(a, "token:"))
			if err != nil {
				r.log.Warn("session: read a project token's creator for an MCP call failed", zap.Error(err))
				return mcpRequester{refuse: requesterUnknown}
			}
			if !ok {
				return mcpRequester{refuse: requesterNobody}
			}
		}
		if person == "" || strings.HasPrefix(person, "token:") {
			return mcpRequester{refuse: requesterNobody}
		}
		if who != "" && who != person {
			return mcpRequester{refuse: requesterSeveral}
		}
		who = person
	}
	return mcpRequester{who: who}
}

func (r *sessionRun) tokenCreator(ctx context.Context, name string) (string, bool, error) {
	p := r.c.mcp
	if p == nil {
		return "", false, nil
	}
	t, ok := p.servers.(mcpTokenOwners)
	if !ok {
		return "", false, nil
	}
	return t.ProjectTokenCreator(ctx, r.projectID, name)
}

// resumedChildRequester is the requester of a child launched again from its
// row: nobody, because the parent's turn that dispatched it is not stored, and
// the row's own author is the starter, not who asked.
func resumedChildRequester() mcpRequester {
	return mcpRequester{refuse: requesterNobody, fixed: true}
}

// personalCallRefusal is the words for the agent when the turn's requester
// does not own the personal server name, or "" when the call may go on.
func (r *sessionRun) personalCallRefusal(ctx context.Context, name string) string {
	owner := r.mcpOwnerNow()
	q := r.requesterNow(ctx)
	if q.who != "" && q.who == owner {
		return ""
	}
	owned := "its owner"
	if r.c.names != nil && owner != "" {
		if us, err := r.c.names(ctx, []string{owner}); err == nil && len(us) == 1 {
			if n := senderLabel(us[0]); n != "" {
				owned = r.scrub.text(n)
			}
		}
	}
	base := "the MCP server " + quoteName(name) + " belongs to " + owned
	if q.who == "" {
		return base + ", and it cannot be used now: " + q.refuse + ". Ask " + owned + " to send this request."
	}
	return base + ", who did not ask for this turn. Ask " + owned + " to send this request."
}

// personalNotConfigured is the refusal mcpCheck returns for a personal call
// the requester does not own.
func (r *sessionRun) personalNotConfigured(ctx context.Context, name string) (harnessv1.McpErrorKind, string, bool) {
	if msg := r.personalCallRefusal(ctx, name); msg != "" {
		return harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED, msg, true
	}
	return 0, "", false
}
