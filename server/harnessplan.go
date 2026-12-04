package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/agentdocs"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/skills"
)

// HarnessPlanner checks a harness, provider and model choice and builds the
// env a launch needs. Sessions plan every launch through it (the harness
// lab, its first user, was removed by IMM-2560).
type HarnessPlanner struct {
	pool      *pgxpool.Pool
	providers *ProviderAPI
	harnesses map[string]LabHarness
	log       *zap.Logger
	// slots enforce each provider's concurrency limit on turns (IMM-2017),
	// shared with the provider and session APIs.
	slots *providerSlots
	// windows caches local models' context windows (withContextWindow,
	// IMM-2828); propsClient and now replace the /props client and the
	// clock in tests.
	windows     contextWindowCache
	propsClient *http.Client
	now         func() time.Time
}

// NewHarnessPlanner returns a planner. harnesses says how each harness kind
// is started. pool and providers are used only when a check runs, so the
// OpenAPI command passes nil.
func NewHarnessPlanner(pool *pgxpool.Pool, providers *ProviderAPI, harnesses map[string]LabHarness, log *zap.Logger) *HarnessPlanner {
	if log == nil {
		log = zap.NewNop()
	}
	return &HarnessPlanner{pool: pool, providers: providers, harnesses: harnesses, log: log, slots: providerSlotsOf(providers)}
}

// labPlan is one validated configuration, ready to start.
type labPlan struct {
	cfg      LabConfig
	provider sqlc.Provider
	env      map[string]string
	secret   []byte
	harness  LabHarness
	// egress is the provider's resolved addresses (runtime.Spec.ProviderEgress).
	egress []runtime.Endpoint
	// projectEnv is the project's secrets, opened, for a session's
	// launch only (IMM-2461, SessionAPI.withProjectSecrets); a lab run
	// has none. A name env also sets is the server's (launchSession).
	projectEnv map[string]string
	// instructions is the agent instructions composed for a session's
	// launch (AgentInstructionsEnv, IMM-2566, SessionAPI.withInstructions);
	// a lab run has none.
	instructions string
	// serviceEgress is the project's egress allow-list resolved for this
	// launch (runtime.Spec.ServiceEgress), and egressNotices what the
	// session is told about the entries it could not apply (IMM-2464,
	// SessionAPI.withProjectEgress); a lab run has neither.
	serviceEgress []runtime.ServiceEndpoint
	egressNotices []SessionNotice
	// egressServices are the Services the allow-list reaches, from the
	// discovery snapshot that built serviceEgress (IMM-2911), for session.md.
	egressServices []agentdocs.ServiceFact
	// internetEgress is the project's internet egress toggle read for this
	// launch (runtime.Spec.InternetEgress, IMM-2486,
	// SessionAPI.withProjectEgress); a lab run never has it.
	internetEgress bool
	// resources is the launch's catalog image's pod resources
	// (runtime.Spec.Resources, IMM-2619, SessionAPI.withImageResources);
	// zero for the driver's defaults, and for a lab run.
	resources runtime.Resources
	// mcpServers are the names of the project's enabled MCP servers this
	// launch lists in MCPServersEnv (IMM-2675); the session's launch
	// config. Empty for a lab run and an unattended session.
	mcpServers []string
	// mcpTools are the project's tool selections by server name, for the
	// servers it restricts (MCPToolsEnv, IMM-2870).
	mcpTools map[string][]string
	// skills are the project's resolved skills this launch lists in SkillsEnv
	// (IMM-2878, SessionAPI.withSkills); empty for a lab run, an unattended
	// session and a project with none.
	skills []skills.Launched
	// profile is the launch profile a dispatched child runs under (IMM-2883,
	// ProfileEnv), as resolved at its dispatch (IMM-2892); the zero value for
	// the default launch and for every root session.
	profile launchProfile
	// projectName is the project's name, for session.md (IMM-2766).
	projectName string
	// projectSlug and orgSlug are the project's slug and its organization's,
	// for session.md's "Link to files" line (IMM-2779).
	projectSlug, orgSlug string
	// mounts are the volumes the session's pod mounts (IMM-3030), from
	// SessionAPI.withMounts; runtime.Spec.Mounts.
	mounts []integrations.Mount
	// github is the launch's scoped GitHub token and githubNotices what the
	// session is told when it could not have one (IMM-3004,
	// SessionAPI.withGitHubAccess); never stored, and it redacts itself.
	github        gitHubLaunch
	githubNotices []SessionNotice
	// integrations are the integrations the launch has, for session.md
	// (IMM-3054, SessionAPI.withIntegrations).
	integrations []integrations.Integration
	// integrationsUnreadable: the list could not be read at this launch.
	integrationsUnreadable bool
	// kubeAccess is the Kubernetes access this launch has, as the
	// ServiceAccount subject; session.md renders it (IMM-2766), set at launch
	// by SessionAPI.withProjectEgress under the Kubernetes runtime (IMM-2763). Custom network rules are not a
	// field: they are the CIDR entries of serviceEgress, so the file reads what the pod gets.
	kubeAccess string
	// kubeBindings, kubeBindingsUnknown and kubeAPIServer are the roles the
	// ServiceAccount held at launch, whether they could not be read, and
	// whether the API server egress rule is configured (IMM-2963).
	kubeBindings        []agentdocs.KubeBinding
	kubeBindingsUnknown bool
	kubeAPIServer       bool
	// mcpNotices are the notices of the personal MCP servers this launch
	// attached or withheld (IMM-2747), stored first like egressNotices.
	mcpNotices []SessionNotice
	// mcpOwner is the person whose personal servers this launch attached,
	// empty when it attached none (IMM-2747). The run resolves personal
	// servers for this owner, whoever sent the message that launched it.
	mcpOwner string
	// mcpRequester is set on a child's plan: the requester of the parent's
	// turn that dispatched it (mcprequester.go).
	mcpRequester mcpRequester
	// mcpLaunch is who the launch was for, kept on the run so a later
	// change of the MCP servers is worked out under the same rules (IMM-2774).
	mcpLaunch mcpLaunch
	// subscription is the Claude subscription this launch runs on, empty for
	// a provider launch (IMM-2958); subscriptionOwner is its owner. Such a
	// plan has a synthetic provider (no id) and no credential.
	subscription, subscriptionOwner string
}

// plan checks one configuration: a harness this server can start, a stored
// provider of organization org or of the install (IMM-2728; one of another
// organization is no provider), a model it allows, and the env the harness runs with. None of
// its errors quote the credential (LabEnv's never do).
func (l *HarnessPlanner) plan(ctx context.Context, org pgtype.UUID, c LabConfig) (labPlan, error) {
	h, ok := l.harnesses[c.Harness]
	if !ok || (h.Image == "" && len(h.Command) == 0) {
		return labPlan{}, huma.Error422UnprocessableEntity("harness " + c.Harness + " is not set up on this server")
	}
	id, err := parseUUID(c.ProviderID)
	if err != nil {
		return labPlan{}, errNoSuchProvider()
	}
	row, err := sqlc.New(l.pool).GetProviderForProject(ctx, sqlc.GetProviderForProjectParams{ID: id, OrganizationID: org})
	if errors.Is(err, pgx.ErrNoRows) {
		return labPlan{}, errNoSuchProvider()
	}
	if err != nil {
		return labPlan{}, l.internal(ctx, "read provider", err)
	}
	secret, err := l.providers.Credential(ctx, c.ProviderID)
	if err != nil {
		return labPlan{}, l.internal(ctx, "open credential", err)
	}
	c.Model = strings.TrimSpace(c.Model)
	env, err := LabEnv(row, secret, c.Model)
	if err != nil {
		return labPlan{}, labEnvError(err)
	}
	return labPlan{cfg: c, provider: row, env: env, secret: secret, harness: h}, nil
}

// withEgress fills p.egress when per-launch egress is on (IMM-2260). A
// provider whose address cannot be allowed refuses the launch with a 422,
// never a fallback.
func (l *HarnessPlanner) withEgress(ctx context.Context, p labPlan) (labPlan, error) {
	var egress []runtime.Endpoint
	var err error
	if p.subscription != "" {
		// The Anthropic hosts the CLI reaches (SubscriptionHosts), resolved
		// per launch under the same caps as a provider's address.
		egress, err = l.providers.LaunchEgressForHosts(ctx, SubscriptionHosts)
	} else {
		egress, err = l.providers.LaunchEgressFor(ctx, p.provider)
	}
	if err != nil {
		return labPlan{}, huma.Error422UnprocessableEntity(err.Error())
	}
	p.egress = egress
	return p, nil
}

// refusedChoice marks a client error that says the provider or model may
// not be used (none such, or not allowed), as against one about how this
// server or the provider is set up. Its text and status are its error's.
type refusedChoice struct{ error }

func (r refusedChoice) Unwrap() error { return r.error }

// isRefusedChoice reports whether err is marked refusedChoice.
func isRefusedChoice(err error) bool {
	var r refusedChoice
	return errors.As(err, &r)
}

// labEnvError is the 422 for a LabEnv error, marked refusedChoice when the
// provider does not allow the model.
func labEnvError(err error) error {
	e := huma.Error422UnprocessableEntity(err.Error())
	if errors.Is(err, ErrLabModelNotAllowed) {
		return refusedChoice{e}
	}
	return e
}

// prefixError puts prefix in front of a client error's message, keeping its
// status; any other error is returned as is.
func prefixError(prefix string, err error) error {
	var m *huma.ErrorModel
	if errors.As(err, &m) && m.Status < 500 {
		m.Detail = prefix + m.Detail
		return m
	}
	return err
}

// internal logs err and returns a generic 500. pgx errors do not quote
// parameters, so no credential reaches the log.
func (l *HarnessPlanner) internal(ctx context.Context, what string, err error) error {
	l.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the harness check failed; try again")
}

// The defaults of the session runner's bounds.
const (
	defaultLabStopTimeout = 15 * time.Second
	defaultLabFlushEvery  = 250 * time.Millisecond
	labWriteTimeout       = 10 * time.Second
)

func realTimer(d time.Duration) (<-chan time.Time, func() bool) {
	t := time.NewTimer(d)
	return t.C, t.Stop
}
