package github

import (
	"fmt"
	"strings"

	"github.com/andrewmyhre/huddle/integrations"
)

var _ integrations.SessionDescriber = (*GitHub)(nil)

// huddleGitHubServer is the built-in MCP server name of the agent tools
// (server.HuddleGitHubServer).
const huddleGitHubServer = "huddle_github"

// SessionLine is GitHub's line in session.md (IMM-3054): the linked
// repositories and where they are cloned, that GH_TOKEN is set (the name, never
// the value) and whether the huddle_github tools are attached. The harness
// appends the clone outcomes of each repository itself.
func (*GitHub) SessionLine(in integrations.SessionLaunch) (string, bool) {
	if len(in.Repositories) == 0 {
		return "enabled for the organization, but no repository is linked to this project, so you have no git access through it.", true
	}
	parts := make([]string, len(in.Repositories))
	for i, r := range in.Repositories {
		parts[i] = integrations.CodeSpan(r.Name) + " (" + integrations.CodeSpan(r.Path) + ")"
	}
	s := fmt.Sprintf("linked repositories: %s. The harness clones them before your first turn; the Repositories section below says what happened.", strings.Join(parts, ", "))
	if in.GitHubToken {
		s += " `GH_TOKEN` is set, scoped to those repositories, and works for git and gh."
	} else {
		s += " `GH_TOKEN` is not set, so you have no git or gh access to them this session."
	}
	for _, m := range in.MCPServers {
		if m == huddleGitHubServer {
			return s + " The `mcp__" + huddleGitHubServer + "__*` tools (pull requests, issues, checks) are attached.", true
		}
	}
	return s + " The `mcp__" + huddleGitHubServer + "__*` tools are not attached.", true
}
