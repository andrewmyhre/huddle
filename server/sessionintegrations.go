package server

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/agentdocs"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
)

// IMM-3054: session.md lists every integration the launch has, so the agent
// knows what it holds. A kind counts when it is enabled for the organization
// and, if it has a project level, is configured or linked on the project. The
// lines come from the kind itself (integrations.SessionDescriber) fed with
// what the launch already built (mounts, repository clones, token), so a kind
// costs no query of its own; the three reads here are one per launch.

// sessionIntegrationQueries are the reads of a launch's integration list.
type sessionIntegrationQueries interface {
	ListOrganizationIntegrations(ctx context.Context, organizationID pgtype.UUID) ([]sqlc.OrganizationIntegration, error)
	ListProjectIntegrationConfigs(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectIntegrationConfigsRow, error)
	ListProjectIntegrationLinks(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectIntegrationLinksRow, error)
}

// SessionIntegrations decides which integrations a launch lists.
type SessionIntegrations struct {
	reg *integrations.Registry
	q   sessionIntegrationQueries
	log *zap.Logger
	// global is the loaded global config; a kind that lists the global level
	// and is not valid there is not usable, so it is left out. nil checks none.
	global func() *integrations.GlobalConfig
}

// WithGlobal has the list leave out a kind whose install-level config is
// missing or refused.
func (s *SessionIntegrations) WithGlobal(g func() *integrations.GlobalConfig) *SessionIntegrations {
	s.global = g
	return s
}

// NewSessionIntegrations returns the reader over reg and q.
func NewSessionIntegrations(reg *integrations.Registry, q sessionIntegrationQueries, log *zap.Logger) *SessionIntegrations {
	if log == nil {
		log = zap.NewNop()
	}
	return &SessionIntegrations{reg: reg, q: q, log: log}
}

// kinds are the integrations project's launch has, in kind order. ok is false
// when any read failed: the launch is never refused for it, and session.md says
// the list could not be read rather than showing a partial one.
func (s *SessionIntegrations) kinds(ctx context.Context, project sqlc.Project) (out []integrations.Integration, ok bool) {
	rows, err := s.q.ListOrganizationIntegrations(ctx, project.OrganizationID)
	if err != nil {
		s.warn(ctx, project, "read the organization's integrations", err)
		return nil, false
	}
	enabled := map[string]bool{}
	for _, r := range rows {
		if r.Enabled {
			enabled[r.Kind] = true
		}
	}
	var global *integrations.GlobalConfig
	if s.global != nil {
		global = s.global()
	}
	// The project's own setup, read once and only when a kind needs it.
	var onProject map[string]bool
	failed := false
	projectSet := func(kind string) bool {
		if onProject == nil {
			onProject = map[string]bool{}
			if cs, err := s.q.ListProjectIntegrationConfigs(ctx, project.ID); err != nil {
				s.warn(ctx, project, "read the project's integration configs", err)
				failed = true
			} else {
				for _, c := range cs {
					onProject[c.IntegrationKind] = true
				}
			}
			if ls, err := s.q.ListProjectIntegrationLinks(ctx, project.ID); err != nil {
				s.warn(ctx, project, "read the project's integration links", err)
				failed = true
			} else {
				for _, l := range ls {
					onProject[l.IntegrationKind] = true
				}
			}
		}
		return onProject[kind]
	}
	for _, kind := range s.reg.Kinds() {
		if !enabled[kind] {
			continue
		}
		if s.global != nil && s.reg.HasLevel(kind, integrations.LevelGlobal) && !global.Status(kind).Valid {
			continue
		}
		if s.reg.HasLevel(kind, integrations.LevelProject) && !projectSet(kind) {
			continue
		}
		if i, err := s.reg.Get(kind); err == nil {
			out = append(out, i)
		}
	}
	if failed {
		return nil, false
	}
	return out, true
}

func (s *SessionIntegrations) warn(ctx context.Context, project sqlc.Project, what string, err error) {
	s.log.Warn("session: the integration list could not be read", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project_id", uuidString(project.ID)), zap.String("step", what), zap.Error(err))
}

// WithSessionIntegrations makes every launch and resume list the project's
// integrations in session.md (IMM-3054); nil lists none.
func (a *SessionAPI) WithSessionIntegrations(s *SessionIntegrations) *SessionAPI {
	a.sessionIntegrations = s
	return a
}

// withIntegrations is p with the integrations its launch has, for a path that
// is about to launch (create and resume, beside withMounts).
func (a *SessionAPI) withIntegrations(ctx context.Context, project sqlc.Project, p labPlan) labPlan {
	if a.sessionIntegrations == nil {
		return p
	}
	var ok bool
	p.integrations, ok = a.sessionIntegrations.kinds(ctx, project)
	p.integrationsUnreadable = !ok
	return p
}

// integrationInputs is what session.md says about the launch's integrations:
// the kinds, and the launch's own values each one describes itself from. The
// run keeps it, so a live MCP change re-renders the lines.
type integrationInputs struct {
	kinds  []integrations.Integration
	launch integrations.SessionLaunch
}

// integrationInputsOf is the inputs of p's launch. It copies names and paths
// only: the token's presence, never its value.
func integrationInputsOf(p labPlan) integrationInputs {
	in := integrationInputs{kinds: p.integrations}
	in.launch.Mounts = append([]integrations.Mount(nil), p.mounts...)
	for _, c := range p.github.clones {
		in.launch.Repositories = append(in.launch.Repositories, integrations.SessionRepository{Name: c.Repository, Path: c.Path})
	}
	in.launch.GitHubToken = p.github.set()
	return in
}

// facts is the section's rows for the MCP servers attached now. A kind that
// describes itself and says it has nothing is left out; a kind that does not
// describe itself is listed as enabled.
func (in integrationInputs) facts(mcp []string) []agentdocs.IntegrationFact {
	launch := in.launch
	launch.MCPServers = mcp
	var out []agentdocs.IntegrationFact
	for _, k := range in.kinds {
		name := k.Display().Name
		if name == "" {
			name = k.Kind()
		}
		line := "enabled for this organization"
		if d, ok := k.(integrations.SessionDescriber); ok {
			l, ok := d.SessionLine(launch)
			if !ok {
				continue
			}
			line = l
		}
		out = append(out, agentdocs.IntegrationFact{Kind: k.Kind(), Name: name, Line: line})
	}
	return out
}
