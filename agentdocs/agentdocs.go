// Package agentdocs is what a Huddle session's agent is told about its own
// environment (IMM-2766), from one source: the markdown under pages/.
//
//   - Context is the short always-on block every launch appends to the
//     agent's instructions (server.composeAgentInstructions). It is kept
//     small on purpose (MaxContextBytes, pinned by a test): every session
//     pays for it on every turn.
//   - pages/llms.txt and pages/llms/*.md are the progressive detail. The
//     harness image carries the tree at Dir (deploy/harness-claude.Dockerfile
//     copies pages/), because a session pod reaches only the hub and what its
//     Network tab allows, never the API's HTTP port, and its Read tool is the
//     one way it can open a document.
//   - RenderSession (session.go) is the per-launch half: the facts of THIS
//     session, rendered by the server from the launch plan and written by
//     the harness to SessionFile.
//
// The pages hold nothing about any project; session.md holds names, never values.
package agentdocs

import (
	"embed"
	"io/fs"
	"path"
)

//go:embed pages
var pages embed.FS

// Dir is where the harness image holds the pages: Dir+"/llms.txt" is the
// index, which links Dir+"/llms/<page>.md".
const Dir = "/usr/share/huddle/agent-docs"

// IndexName is the index's file name under pages and Dir.
const IndexName = "llms.txt"

// MaxContextBytes and MaxContextLines are the budget for Context.
const (
	MaxContextBytes = 2100
	MaxContextLines = 16
)

// Context is the always-on block. It names Dir and the index, never a
// secret, and is the same for every project.
const Context = `# Huddle context
You are an agent in a Huddle session: a pod in the Huddle agents namespace, working for the people in this chat. Everyone in the session sees your replies.
- Files: /workspace is the project's shared file folder: put results there (people see it in the Files tab). $HOME also persists for the project, so never store credentials there. You cannot mount SMB/NFS or install system packages.
- Network: deny by default. You reach the model provider and what the project's Network tab allows (named in-cluster services, public web on 80/443 if switched on). LAN hosts are reachable only if session.md lists a custom network rule; an Organization Admin adds one on the project's Network tab.
- Links: to point people at a file, link the base in session.md's "Link to files" plus &file=<URL-encoded path relative to /workspace>.
- Tools: a session may be unattended, with no tools (session.md says). Otherwise tools outside your set are held for a person to Allow or Deny in the chat. Project MCP servers appear as mcp__<name>__<tool>; the API holds their credentials.
- Secrets: project secrets are env vars by name. Never print them or write them to files. Do not print or send the provider credential either.
- Kubernetes: you run in a pod. If session.md lists Kubernetes access, its ServiceAccount token is mounted and kubectl or the API uses it directly, with no kubeconfig. Try the command, or ` + "`kubectl auth can-i`" + `, before saying you cannot. Never print the token. Missing access is requested by pull request: see llms/kubernetes.md.
- You cannot change your own network, secrets, MCP servers or roles. Say what is needed, where (Project settings tab) and who (Organization Admin, Project Manager), then wait.
- What THIS session has (MCP, network, secrets by name), MCP servers update live; other facts are as of its start, and a change to them needs a Restart: Read ` + SessionFile + `
- More, only when needed: Read ` + Dir + `/` + IndexName + `, an index of short pages. Read it before searching the repo or web for what Huddle is.`

// Index is the text of llms.txt.
func Index() string { return mustRead(IndexName) }

func mustRead(name string) string {
	b, err := fs.ReadFile(pages, path.Join("pages", name))
	if err != nil {
		panic("agentdocs: " + err.Error())
	}
	return string(b)
}
