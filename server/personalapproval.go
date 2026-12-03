package server

import (
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/state"
)

// Personal tools and approval (IMM-2748, epic IMM-2724). A personal server's
// tools are mcp__my_<name>__tool and act as the owner's own accounts, so two
// rules hold at every tier and are checked by the server, not the UI:
//
//   - only the session's owner may answer a prompt for one (a participant, a
//     Project Manager and a project token are refused), and
//   - no always-allow rule may name one: a project rule applies to every
//     member's session, and the owner's accounts must never be reached
//     prompt-free by someone else's session.
//
// A tool is personal by its server name starting my_ (mcpPersonalPrefix),
// which every non-personal tier reserves (validateMCPServerName). A shared
// server named my_x from before that reservation is grandfathered, and is
// treated as personal here too: it fails closed, owner-only and never ruled.
// The tool name arriving at the gate is the harness's, so the test is on the
// name alone and needs no lookup that could fail open.

// isPersonalMCPTool reports whether tool is mcp__my_<name>__<tool>: the
// server name, cut at the first "__" after "mcp__" (a server's name never
// holds "__"), starts my_. So a server named "my" is not personal, while its
// tool "mcp__my__read" is not mistaken for one.
func isPersonalMCPTool(tool string) bool {
	rest, ok := strings.CutPrefix(tool, mcpToolPrefix)
	if !ok {
		return false
	}
	server, _, _ := strings.Cut(rest, "__")
	return strings.HasPrefix(server, mcpPersonalPrefix)
}

// requirePersonalToolOwner is nil unless the prompt is not for a personal
// tool, or by is the person who started the session. A child session takes
// its parent's starter (childLauncher), so a child's request goes to the same
// owner as a root's. A token, even one that started the session, is refused:
// it is no person's own accounts.
func requirePersonalToolOwner(row sqlc.Session, req *state.PermissionRequest, by string) error {
	if req == nil || !isPersonalMCPTool(req.ToolName) {
		return nil
	}
	if by == "" || strings.HasPrefix(by, "token:") || row.CreatedBy != by {
		return huma.Error403Forbidden("only the owner of this session may answer a prompt for a personal tool: it acts as their own accounts")
	}
	return nil
}

// checkPersonalAnswer looks the pending request up in the live view, searching
// the whole tree (a child agent's request too), and applies
// requirePersonalToolOwner. personal reports whether the request is for a
// personal tool, so the caller can drop its session-scope suggestions. A
// request not found, or no live view, is a 409 as the decision's own refusal
// would be.
func (r *sessionRun) checkPersonalAnswer(row sqlc.Session, requestID, by string) (personal bool, err error) {
	view, ok := r.liveView()
	if !ok {
		return false, huma.Error409Conflict(errPermissionNoHarness.Error())
	}
	req := findPermissionRequest(view.Roots, requestID)
	if req == nil {
		return false, huma.Error409Conflict(errPermissionNotPending.Error())
	}
	return isPersonalMCPTool(req.ToolName), requirePersonalToolOwner(row, req, by)
}
