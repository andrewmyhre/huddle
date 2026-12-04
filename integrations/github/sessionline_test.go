package github

import (
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

// IMM-3054. Kills: dropping a repository or its path, describing the token as
// set when it is not (and the reverse), claiming the tools without the server
// attached, printing a token value.
func TestSessionLine(t *testing.T) {
	t.Parallel()
	g := New()
	repos := []integrations.SessionRepository{{Name: "acme/api", Path: "/repos/api"}, {Name: "acme/web", Path: "/repos/web"}}

	line, ok := g.SessionLine(integrations.SessionLaunch{Repositories: repos, GitHubToken: true, MCPServers: []string{"docs", "huddle_github"}})
	if !ok {
		t.Fatal("no line")
	}
	for _, want := range []string{"acme/api (/repos/api)", "acme/web (/repos/web)", "before your first turn", "GH_TOKEN is set", "git and gh", "mcp__huddle_github__* tools (pull requests, issues, checks) are attached"} {
		if !strings.Contains(line, want) {
			t.Errorf("line lacks %q: %s", want, line)
		}
	}

	line, _ = g.SessionLine(integrations.SessionLaunch{Repositories: repos})
	if !strings.Contains(line, "GH_TOKEN is not set") || !strings.Contains(line, "tools are not attached") || strings.Contains(line, "GH_TOKEN is set") {
		t.Errorf("without a token or tools: %s", line)
	}

	line, ok = g.SessionLine(integrations.SessionLaunch{})
	if !ok || !strings.Contains(line, "no repository is linked") {
		t.Errorf("no links: %q %v", line, ok)
	}
}
