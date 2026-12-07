package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
	"github.com/andrewmyhre/huddle/volumes"
)

// A scoped GitHub installation token at session launch and resume (IMM-3004,
// ADR 0004 section 8.2 option B). Every launch path (create, a dispatched
// child, resume and restart) asks GitHubSessionAccess for one through
// SessionAPI.withGitHubAccess, so a launch has a token as fresh as the launch
// and a link removed since applies from the next one.
//
// The token is never stored. It lives in the launch's plan (labPlan.github, a
// redacting type), is copied into the harness's env at launchSession, and is
// carried to the pod the way every project secret is (the per-launch Secret
// the driver builds from spec.Env). It is not in a table, an event, a log
// line or the stored session row, and its value is added to the run's
// scrubber and to the names the harness redacts.
//
// Expiry: an installation token lasts one hour (GitHub's rule; the response's
// expires_at is exported as GitHubTokenExpiresEnv). A session that outlives it
// has a pod whose pushes fail with 401 until its next launch: a resume or
// restart mints a new one. There is no refresh inside a running pod (ADR 0004
// 8.2 option C is deferred): a credential helper that could refresh would hand
// the token to a prompt-injected agent no more safely than the env does.

const (
	// GitHubTokenEnv is the token for gh and, through the git config below,
	// git itself.
	GitHubTokenEnv = "GH_TOKEN"
	// GitHubTokenExpiresEnv is when the token stops working (RFC 3339), so an
	// agent can tell an expired token from a refused one.
	GitHubTokenExpiresEnv = "HUDDLE_GITHUB_TOKEN_EXPIRES_AT"
	// GitHubRepositoriesEnv lists the repositories the token reaches.
	GitHubRepositoriesEnv = "HUDDLE_GITHUB_REPOSITORIES"
	// RepoClonesEnv is what the harness clones before the agent's first turn
	// (IMM-3041): a JSON list of {repository, path}, path being where the
	// repository lives in the session's repository workspace (/repos/<folder>).
	// It names no credential; the token is GH_TOKEN and the git config above.
	RepoClonesEnv = "HUDDLE_REPO_CLONES"
)

// RepoClone is one linked repository and where it is cloned.
type RepoClone struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
}

// repoClones gives each repository its folder in the workspace: its name,
// lowercased, and "<owner>-<name>" when that is taken by another repository
// (or the name is not a plain folder name), with a numeric suffix as the last
// resort. The input is in link order, so the choice is the same at every
// launch of a session and a resume finds each clone where it left it.
func repoClones(repos []string) []RepoClone {
	taken := map[string]bool{}
	out := make([]RepoClone, 0, len(repos))
	for _, full := range repos {
		owner, name, ok := strings.Cut(strings.ToLower(full), "/")
		if !ok {
			continue
		}
		folder := name
		if folder == "" || strings.HasPrefix(folder, ".") || strings.ContainsAny(folder, "/\\ ") || taken[folder] {
			folder = owner + "-" + name
		}
		base := folder
		for i := 2; taken[folder] || strings.HasPrefix(folder, "."); i++ {
			folder = base + "-" + strconv.Itoa(i)
		}
		taken[folder] = true
		out = append(out, RepoClone{Repository: full, Path: volumes.SessionReposPath + "/" + folder})
	}
	return out
}

// The notice codes of a launch's GitHub access.
const (
	// NoticeGitHubUnavailable: the token could not be minted, so the session
	// runs without git access to the linked repositories.
	NoticeGitHubUnavailable = "github_unavailable"
	// NoticeGitHubSuspended: the installation is suspended on GitHub.
	NoticeGitHubSuspended = "github_suspended"
	// NoticeGitHubOff: the project has linked repositories but the
	// organization's GitHub integration is missing or disabled (IMM-3052).
	NoticeGitHubOff = "github_off"
	// NoticeRepoClonesUnsupported: the session's image does not clone
	// repositories (IMM-3052).
	NoticeRepoClonesUnsupported = "repo_clones_unsupported"
)

// gitHubLaunch is a launch's token. It redacts itself everywhere it could be
// formatted or encoded; only apply reads the value.
type gitHubLaunch struct {
	token   string
	expires time.Time
	repos   []string
	// clones and workspace are the launch's repository workspace (IMM-3041):
	// set whenever the project has linked repositories, token or not, so a
	// session whose mint failed still has its workspace (and the harness
	// reports each clone it could not make).
	clones    []RepoClone
	workspace *runtime.RepoWorkspace
}

func (gitHubLaunch) String() string               { return "[redacted github launch token]" }
func (gitHubLaunch) GoString() string             { return "server.gitHubLaunch{[redacted]}" }
func (gitHubLaunch) MarshalJSON() ([]byte, error) { return []byte(`"[redacted]"`), nil }
func (g gitHubLaunch) set() bool                  { return g.token != "" }

// apply puts the token in env: GH_TOKEN for gh, and an http.extraheader for
// github.com over GIT_CONFIG_* for git (what flow_git does for one process,
// here for the pod, since option B delivers it as env). It returns the names
// the harness must redact and the values the run must scrub. The git config
// is skipped when env already carries a GIT_CONFIG_COUNT, which it would
// clobber. The server's values win over a project secret of the same name.
func (g gitHubLaunch) apply(env map[string]string) (names []string, values [][]byte) {
	if len(g.clones) > 0 {
		if b, err := json.Marshal(g.clones); err == nil {
			env[RepoClonesEnv] = string(b)
		}
	}
	if !g.set() {
		return nil, nil
	}
	env[GitHubTokenEnv] = g.token
	names = []string{GitHubTokenEnv}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.token))
	values = [][]byte{[]byte(g.token), []byte(basic)}
	if _, taken := env["GIT_CONFIG_COUNT"]; !taken {
		header := "Authorization: basic " + basic
		env["GIT_CONFIG_COUNT"] = "1"
		env["GIT_CONFIG_KEY_0"] = "http.https://github.com/.extraheader"
		env["GIT_CONFIG_VALUE_0"] = header
		names = append(names, "GIT_CONFIG_VALUE_0")
		values = append(values, []byte(header))
	}
	if !g.expires.IsZero() {
		env[GitHubTokenExpiresEnv] = g.expires.UTC().Format(time.RFC3339)
	}
	if len(g.repos) > 0 {
		env[GitHubRepositoriesEnv] = strings.Join(g.repos, ",")
	}
	return names, values
}

// githubSessionQueries are the reads the minter makes.
type githubSessionQueries interface {
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	ListGitHubSessionRepositories(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListGitHubSessionRepositoriesRow, error)
}

// GitHubSessionAccess mints a launch's token. Build it with
// NewGitHubSessionAccess.
type GitHubSessionAccess struct {
	q    githubSessionQueries
	gh   *github.GitHub
	host integrations.Host
	log  *zap.Logger
}

// NewGitHubSessionAccess returns the minter over pool. Every GitHub call goes
// through the public-address client (newProviderClient with no private
// ranges): a private address is refused after DNS, no proxy, no redirect.
func NewGitHubSessionAccess(pool *pgxpool.Pool, gh *github.GitHub, log *zap.Logger) *GitHubSessionAccess {
	return newGitHubSessionAccess(sqlc.New(pool), gh, newProviderClient(nil), log)
}

// newGitHubSessionAccess is NewGitHubSessionAccess with the queries and the
// client given; a nil client refuses every call.
func newGitHubSessionAccess(q githubSessionQueries, gh *github.GitHub, client *http.Client, log *zap.Logger) *GitHubSessionAccess {
	if log == nil {
		log = zap.NewNop()
	}
	return &GitHubSessionAccess{q: q, gh: gh, host: linkHost{client: client}, log: log}
}

// access is the launch's token and notices for project. No notice and no
// token: the project has no linked repository, or no enabled GitHub
// integration. A failure never refuses the launch it is a
// notice the session shows.
func (a *GitHubSessionAccess) access(ctx context.Context, project sqlc.Project) (gitHubLaunch, []SessionNotice) {
	row, err := a.q.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: project.OrganizationID, Kind: integrations.KindGitHub})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !row.Enabled) {
		// Linked repositories nobody can clone: say so (IMM-3052). The read is
		// only to decide the notice, and its failure stays silent: the launch
		// never fails on it.
		if links, lerr := a.q.ListGitHubSessionRepositories(ctx, project.ID); lerr == nil && len(links) > 0 {
			return gitHubLaunch{}, []SessionNotice{{Code: NoticeGitHubOff, Text: "This project has linked repositories, but the GitHub integration is off for the organization, so they were not cloned."}}
		}
		return gitHubLaunch{}, nil
	}
	if err != nil {
		return gitHubLaunch{}, a.failed(ctx, project, "read the GitHub integration", err)
	}
	links, err := a.q.ListGitHubSessionRepositories(ctx, project.ID)
	if err != nil {
		return gitHubLaunch{}, a.failed(ctx, project, "read the project's repository links", err)
	}
	if len(links) == 0 {
		return gitHubLaunch{}, nil
	}
	repos := make([]github.SessionRepo, 0, len(links))
	names := make([]string, 0, len(links))
	for _, l := range links {
		repos = append(repos, github.SessionRepo{FullName: l.ResourceID, ExternalID: l.ResourceExternalID})
		names = append(names, l.ResourceID)
	}
	// The repository workspace (IMM-3041): the install setting, and where each
	// linked repository goes.
	size, class := a.gh.RepoWorkspace()
	launch := gitHubLaunch{clones: repoClones(names), workspace: &runtime.RepoWorkspace{Size: size, Class: class}}
	cfg := map[string]any{}
	if len(row.Config) > 0 {
		if err := json.Unmarshal(row.Config, &cfg); err != nil {
			return launch, a.failed(ctx, project, "read the stored GitHub config", err)
		}
	}
	mctx, cancel := context.WithTimeout(ctx, linkerTimeout)
	defer cancel()
	tok, err := a.gh.SessionToken(mctx, a.host, integrations.Config{Public: cfg}, repos)
	switch {
	case errors.Is(err, github.ErrSuspended):
		return launch, []SessionNotice{{Code: NoticeGitHubSuspended, Text: "The organization's GitHub installation is suspended, so this session has no git access to the project's linked repositories. Resume the installation on GitHub and start a new turn."}}
	case err != nil:
		return launch, a.failed(ctx, project, "mint the GitHub session token", err)
	}
	launch.token, launch.expires, launch.repos = tok.Reveal(), tok.ExpiresAt, names
	return launch, nil
}

// failed logs err (its text carries no token: APIError messages are cut and
// hold GitHub's own words only) and returns the notice. The launch goes ahead
// without GitHub access rather than being refused: the failure is GitHub's or
// the App's configuration, not the project's data, and most sessions do not
// need git; a refusal would stop every conversation of a project whenever
// GitHub is down. It is never silent: the notice is the first event of the
// session and the log line names the project.
func (a *GitHubSessionAccess) failed(ctx context.Context, project sqlc.Project, what string, err error) []SessionNotice {
	a.log.Warn("session: GitHub access could not be prepared", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project_id", uuidString(project.ID)), zap.String("step", what), zap.Error(err))
	return []SessionNotice{{Code: NoticeGitHubUnavailable, Text: "GitHub access for the project's linked repositories could not be prepared (" + what + " failed), so this session has no git access to them. A new turn tries again."}}
}

// repoClonesUnsupportedNotice is the notice for a harness whose Hello does not
// say repo_clones while the launch has clones to make (IMM-3052); nil when
// there is nothing to clone or the harness says it clones.
func repoClonesUnsupportedNotice(clones []RepoClone, h *harnessv1.Hello) *SessionNotice {
	if len(clones) == 0 || h.GetCapabilities().GetRepoClones() {
		return nil
	}
	const shown = 5
	names := make([]string, 0, shown+1)
	for i, c := range clones {
		if i == shown {
			names = append(names, "and "+strconv.Itoa(len(clones)-shown)+" more")
			break
		}
		names = append(names, c.Repository)
	}
	return &SessionNotice{Code: NoticeRepoClonesUnsupported, Text: "This session's image does not clone repositories: " + strings.Join(names, ", ") + " was not cloned. Rebuild the image on the current harness (huddle-containers)."}
}

// WithGitHubAccess has every session launch and resume ask m for the
// project's scoped GitHub token (IMM-3004); nil launches with none.
func (a *SessionAPI) WithGitHubAccess(m *GitHubSessionAccess) *SessionAPI {
	a.githubAccess = m
	return a
}

// withGitHubAccess is p with the project's scoped token and any notice, for a
// path that is about to launch. The three launch paths call it beside
// withMounts.
func (a *SessionAPI) withGitHubAccess(ctx context.Context, project sqlc.Project, p labPlan) labPlan {
	if a.githubAccess == nil {
		return p
	}
	p.github, p.githubNotices = a.githubAccess.access(ctx, project)
	return p
}
