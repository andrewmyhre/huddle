package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
)

// The built-in huddle_github MCP server (IMM-3003, ADR 0004 sections 7.2, 7A
// and 8): read tools for pull requests, issues and check state, and two write
// tools (a comment, a new issue). It is a BuiltinMCPServer like huddle_mail,
// registered by SetHuddleGitHub and listed at launch for a project that has
// the organization's GitHub installation and at least one linked repository.
//
// What it guarantees, each pinned by a test:
//
//   - A call reaches only a repository linked to the session's project. The
//     links are read from the project (the session's own, handed in by the
//     dispatch) on every call, never from tool input or from anything the
//     model has read, so unlinking stops a running session at its next call
//     and repository text cannot widen the set. An unlinked repository, one
//     that does not exist and one in another organization get the same words.
//   - The installation token is minted per call, narrowed to the one
//     repository and to the single permission set the tool needs (reads: read
//     only; writes: issues write), and the repository's GitHub id must equal
//     the link's stored id.
//   - Writes ask. The harness asks a person before any MCP tool runs and
//     stores no always-allow rule for a built-in server's tool
//     (validateMCPToolRule, and the harness's own refusal of such a stored
//     row), so every call to a write tool shows its whole input to a person
//     first. The server cannot see that approval, as with huddle_mail: the
//     refusals here run after it. A call whose arguments are over the size the
//     prompt shows is refused whole.
//   - Answers are bounded and carry no token or credentialed URL; a failure
//     the model sees is one of a few fixed texts.

// HuddleGitHubServer is the built-in server's name.
const HuddleGitHubServer = "huddle_github"

const (
	huddleGitHubMaxArgs     = 16 << 10
	huddleGitHubCallTimeout = 30 * time.Second
	huddleGitHubNotLinked   = "the repository is not linked to this project"
)

type huddleGitHubStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	ListProjectGitHubRepositoryLinks(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectGitHubRepositoryLinksRow, error)
}

// HuddleGitHub is the built-in server.
type HuddleGitHub struct {
	store huddleGitHubStore
	gh    *github.GitHub
	hc    *http.Client
	log   *zap.Logger
}

// NewHuddleGitHub returns the server. Every GitHub call goes through the
// public-address client (newProviderClient with no private networks);
// WithHTTP replaces it for a test server.
func NewHuddleGitHub(store huddleGitHubStore, gh *github.GitHub, log *zap.Logger) *HuddleGitHub {
	if log == nil {
		log = zap.NewNop()
	}
	return &HuddleGitHub{store: store, gh: gh, hc: newProviderClient(nil), log: log}
}

// WithHTTP sets the client used for GitHub, for a test server.
func (h *HuddleGitHub) WithHTTP(hc *http.Client) *HuddleGitHub { h.hc = hc; return h }

// huddleGitHubState is what a call stands on: the organization's installation
// config and the project's linked repositories.
type huddleGitHubState struct {
	cfg   map[string]any
	links []sqlc.ListProjectGitHubRepositoryLinksRow
}

// state reads the state, or ok false (with no error) when the project has no
// usable GitHub: no installation, turned off, suspended, App not configured,
// or no linked repository.
func (h *HuddleGitHub) state(ctx context.Context, project pgtype.UUID) (huddleGitHubState, bool, error) {
	p, err := h.store.GetProject(ctx, project)
	if errors.Is(err, pgx.ErrNoRows) {
		return huddleGitHubState{}, false, nil
	} else if err != nil {
		return huddleGitHubState{}, false, err
	}
	row, err := h.store.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: p.OrganizationID, Kind: integrations.KindGitHub})
	if errors.Is(err, pgx.ErrNoRows) {
		return huddleGitHubState{}, false, nil
	} else if err != nil {
		return huddleGitHubState{}, false, err
	}
	if !row.Enabled {
		return huddleGitHubState{}, false, nil
	}
	cfg := map[string]any{}
	if len(row.Config) > 0 && json.Unmarshal(row.Config, &cfg) != nil {
		return huddleGitHubState{}, false, errors.New("the stored GitHub config is unreadable")
	}
	if _, ok := github.InstallationID(cfg); !ok {
		return huddleGitHubState{}, false, nil
	}
	if s, _ := cfg["suspended"].(bool); s {
		return huddleGitHubState{}, false, nil
	}
	if _, ok := h.gh.App(); !ok {
		return huddleGitHubState{}, false, nil
	}
	links, err := h.store.ListProjectGitHubRepositoryLinks(ctx, project)
	if err != nil {
		return huddleGitHubState{}, false, err
	}
	return huddleGitHubState{cfg: cfg, links: links}, len(links) > 0, nil
}

// Enabled reports whether the project has the server on.
func (h *HuddleGitHub) Enabled(ctx context.Context, project pgtype.UUID) (bool, error) {
	_, ok, err := h.state(ctx, project)
	return ok, err
}

// List is the tools/list answer.
func (h *HuddleGitHub) List(ctx context.Context, project pgtype.UUID) (string, error) {
	if _, ok, err := h.state(ctx, project); err != nil {
		h.log.Warn("huddle github: read the project's state failed", zap.String("project_id", uuidString(project)), zap.Error(err))
		return "", errors.New("GitHub could not be checked; try again")
	} else if !ok {
		return "", errors.New("GitHub is not available for this project: an organization administrator installs it and a project manager links a repository")
	}
	type wire struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}
	defs := github.AgentToolDefs()
	out := make([]wire, 0, len(defs))
	for _, d := range defs {
		out = append(out, wire{d.Name, d.Description, json.RawMessage(d.Schema)})
	}
	b, err := json.Marshal(out)
	return string(b), err
}

func huddleGitHubRefusal(text string) BuiltinMCPResult {
	return BuiltinMCPResult{Text: text, IsError: true}
}

// linkedRepo finds the link for repo (lowercased owner/name) among the
// project's links. A link with no stored repository id is not honoured: a
// call confirms the id, so it could never pass.
func linkedRepo(links []sqlc.ListProjectGitHubRepositoryLinksRow, repo string) (github.RepoRef, bool) {
	for _, l := range links {
		if l.ResourceID != repo {
			continue
		}
		id, err := strconv.ParseInt(l.ResourceExternalID, 10, 64)
		if err != nil || id < 1 {
			return github.RepoRef{}, false
		}
		return github.RepoRef{FullName: l.ResourceID, ID: id}, true
	}
	return github.RepoRef{}, false
}

// Call runs one tool.
func (h *HuddleGitHub) Call(ctx context.Context, c BuiltinMCPCall) BuiltinMCPResult {
	ctx, cancel := context.WithTimeout(ctx, huddleGitHubCallTimeout)
	defer cancel()
	st, ok, err := h.state(ctx, c.Project)
	if err != nil {
		h.log.Warn("huddle github: read the project's state failed", zap.String("project_id", uuidString(c.Project)), zap.Error(err))
		return huddleGitHubRefusal("GitHub could not be checked; try again")
	}
	if !ok {
		return huddleGitHubRefusal("GitHub is not available for this project")
	}
	known := false
	for _, d := range github.AgentToolDefs() {
		known = known || d.Name == c.Tool
	}
	if !known {
		return huddleGitHubRefusal("the server has no tool " + quoteName(c.Tool))
	}
	if len(c.Args) > huddleGitHubMaxArgs {
		return huddleGitHubRefusal("the call's arguments are over 16 KiB: use less text")
	}
	// The repository is matched against the project's own links, read just
	// now. Its name is the only thing taken from the input.
	name := github.ParseRepoArg([]byte(c.Args))
	ref, found := linkedRepo(st.links, name)
	if name == "" || !found {
		return huddleGitHubRefusal(huddleGitHubNotLinked)
	}
	client, err := h.gh.NewAgentClient(h.hc, st.cfg)
	if err != nil {
		return huddleGitHubRefusal(github.ToolText(err))
	}
	text, err := client.Call(ctx, ref, uuidString(c.Session), c.Tool, []byte(c.Args))
	if err != nil {
		h.log.Info("huddle github: a tool call failed", zap.String("project_id", uuidString(c.Project)), zap.String("tool", c.Tool), zap.Error(err))
		return huddleGitHubRefusal(github.ToolText(err))
	}
	return BuiltinMCPResult{Text: text}
}

// SetHuddleGitHub makes the API serve the built-in huddle_github server to
// sessions that were launched with it. A nil h is a no-op; a second call is an
// error, because the name is taken.
func (a *SessionAPI) SetHuddleGitHub(h *HuddleGitHub) error {
	if h == nil {
		return nil
	}
	return a.builtinRegistry().register(HuddleGitHubServer, h)
}
