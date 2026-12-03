package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Authorizer decides whether a signed-in subject (the Google account ID)
// may act on object with action in scope: a project's domain, its
// organization's, and global (db.Scope). Every error is a denial.
type Authorizer interface {
	Authorize(sub string, scope db.Scope, object, action string) (bool, error)
}

// CasbinAuthorizer is the Authorizer over the Casbin enforcer in db.
//
// Personal is how the invite-only gate tells a personal organization's
// bindings from invited ones (IMM-2735). Production wiring must set it. A
// nil Personal refuses every gate read (db.ErrNoPersonalDomains); a test rig
// with no database sets db.NoPersonalDomains{}.
type CasbinAuthorizer struct {
	Enforcer *db.Enforcer
	Personal db.PersonalDomainFinder
}

// Authorize implements Authorizer with db.AuthorizeIn.
func (a CasbinAuthorizer) Authorize(sub string, scope db.Scope, object, action string) (bool, error) {
	return db.AuthorizeIn(a.Enforcer, sub, scope, object, action)
}

// RoleBindings reports whether a subject is bound to any role in any
// domain. Sign-in asks it before minting a session: a subject with no
// binding is refused. An error is a refusal.
type RoleBindings interface {
	HasRoleBinding(sub string) (bool, error)
}

// HasRoleBinding implements RoleBindings with HasInvitedBinding: the sign-in
// gate ignores a personal organization's bindings (IMM-2735).
func (a CasbinAuthorizer) HasRoleBinding(sub string) (bool, error) {
	return a.HasInvitedBinding(sub)
}

// invitedTimeout bounds the read of the personal domains.
const invitedTimeout = 5 * time.Second

// HasInvitedBinding is the one rule of the invite-only gate: sub holds a
// binding someone granted, so a binding in a personal organization or in a
// project inside one does not count (db.HasInvitedBinding). Sign-in, POST
// /api/v1/orgs and the personal organization ensure route all ask it.
func (a CasbinAuthorizer) HasInvitedBinding(sub string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), invitedTimeout)
	defer cancel()
	return db.HasInvitedBinding(ctx, a.Enforcer, a.Personal, sub)
}

// RoleReader lists the roles a subject is bound to, in every domain. GET
// /api/v1/me reads it so the account view shows the roles the user really holds.
type RoleReader interface {
	RoleBindingsOf(sub string) ([]db.Binding, error)
}

// RoleBindingsOf implements RoleReader with db.RoleBindingsOf.
func (a CasbinAuthorizer) RoleBindingsOf(sub string) ([]db.Binding, error) {
	return db.RoleBindingsOf(a.Enforcer, sub)
}

// ProjectBindings removes the role bindings made in a deleted project's
// domain. An error leaves them in place; project ids are never reused, so a
// leftover binding grants nothing in any live project.
type ProjectBindings interface {
	RemoveProjectBindings(projectID string) error
	// LeaveProject removes the caller's own bindings in one project, and
	// only those (db.LeaveProject): the roles removed.
	LeaveProject(sub, projectID string) ([]string, error)
	// Atomically runs fn under the binding lock, as
	// OrganizationBindings.Atomically does, so a project's delete and the
	// removal of its bindings never interleave with a Bind into it.
	Atomically(fn func() error) error
}

// RemoveProjectBindings implements ProjectBindings with
// db.RemoveProjectBindings.
func (a CasbinAuthorizer) RemoveProjectBindings(projectID string) error {
	return db.RemoveProjectBindings(a.Enforcer, projectID)
}

// LeaveProject implements ProjectBindings with db.LeaveProject.
func (a CasbinAuthorizer) LeaveProject(sub, projectID string) ([]string, error) {
	return db.LeaveProject(a.Enforcer, sub, projectID)
}

// authenticatedObject is the object an rbac line names for an
// Authenticated route, which needs a session but no role.
const authenticatedObject = "authenticated"

// guard is the authorization check every route runs before its handler.
// It logs one rbac-scope line for every route that is not Public, allow or
// deny, so a refused request is always visible in Loki.
type guard struct {
	authorizer Authorizer
	// roles decides a project token's permissions from its role; nil
	// refuses every token.
	roles RoleAuthorizer
	// slugs resolves a {projectID} that is a slug; nil resolves none, so
	// only an id names a project.
	slugs ProjectSlugs
	// orgs reads the organization of the project a route names, so a
	// binding in that organization's domain applies there; nil reads none,
	// so only project and global bindings apply.
	orgs ProjectOrganizations
	// orgSlugs resolves an {orgID} that is a slug; nil resolves none, so
	// only an id names an organization.
	orgSlugs OrganizationSlugs
	// blocked refuses a live session whose user is blocked (IMM-2256); nil
	// refuses none.
	blocked BlockedChecker
	log     *zap.Logger
}

var _ coreserver.Guard = (*guard)(nil)

// Check implements core's Guard: it reads what core knows of the request,
// runs check, and answers with the context carrying what the guard resolved
// (the project, the auth scope, OwnOnly) and the canonical ids that replace
// a slug in the path before the handler runs. It answers 401, 403, 404 or
// 503 itself.
func (g *guard) Check(ctx context.Context, req coreserver.GuardRequest) coreserver.GuardResult {
	ref := routeRef{
		project:   req.Param(ProjectIDParam),
		org:       req.Param(OrganizationIDParam),
		orgHeader: req.Header(OrganizationHeader),
		orgQuery:  req.Query(OrganizationParam),
	}
	// A personal token (IMM-2871) is narrowed first, by route and scope, and
	// then decided as its user: every route not listed for it is refused.
	pt, personal := PersonalTokenFromContext(ctx)
	if personal && !req.Permission.IsPublic() {
		if status, detail := g.personalGate(ctx, req, pt); status != 0 {
			return coreserver.GuardResult{Status: status, Detail: detail}
		}
	}
	ctx, status, detail := g.check(ctx, req.Permission, ref, req.SessionLookupFailed, signedInOrTokenRoutes[req.Method+" "+req.Path])
	if status != 0 {
		return coreserver.GuardResult{Status: status, Detail: detail}
	}
	if personal && !req.Permission.IsPublic() {
		g.logPersonalUse(ctx, req, pt)
	}
	res := coreserver.GuardResult{Ctx: ctx}
	if id, ok := resolvedProject(ctx); ok {
		res.Params = map[string]string{ProjectIDParam: id}
	}
	if id, ok := resolvedOrganization(ctx); ok {
		if res.Params == nil {
			res.Params = map[string]string{}
		}
		res.Params[OrganizationIDParam] = id
	}
	return res
}

// OrganizationSlugs looks an organization up by its slug (sqlc's
// GetOrganizationBySlug), answering pgx.ErrNoRows for a slug no
// organization has (organization slugs are unique across the instance),
// and lists the organizations and the projects, which is how the guard
// finds the one organization a signed-in caller can reach (implicitOrganization).
type OrganizationSlugs interface {
	GetOrganizationBySlug(ctx context.Context, slug string) (sqlc.Organization, error)
	ListOrganizations(ctx context.Context) ([]sqlc.Organization, error)
	ListProjects(ctx context.Context) ([]sqlc.Project, error)
}

// OrganizationHeader is the request header that names the organization a
// project slug in the path is resolved in, by the organization's id or
// slug. The organization query parameter does the same.
const OrganizationHeader = "Huddle-Organization"

// OrganizationParam is the query parameter that names the organization a
// project slug in the path is resolved in (see OrganizationHeader).
const OrganizationParam = "organization"

// routeRef is the raw values a route names its scope with: {projectID} and
// {orgID}, each "" for a route without it, and the organization context a
// project route's slug is resolved in, from the Huddle-Organization header
// and the organization query parameter, each "" when not sent.
type routeRef struct {
	project, org        string
	orgHeader, orgQuery string
}

// ProjectOrganizations reads a project's organization (sqlc's
// GetProjectOrganizationID), answering pgx.ErrNoRows for an id no project
// has.
type ProjectOrganizations interface {
	GetProjectOrganizationID(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
}

// ProjectSlugs looks a project up by its slug within one organization
// (sqlc's GetProjectIDBySlug), answering pgx.ErrNoRows for a slug no
// project of that organization has. A project slug is unique within its
// organization only, so it is never looked up across organizations
// (IMM-2184).
type ProjectSlugs interface {
	GetProjectIDBySlug(ctx context.Context, arg sqlc.GetProjectIDBySlugParams) (pgtype.UUID, error)
}

// check returns 0 to let the request through, or the status and detail to
// refuse it with:
//
//   - Public: always through, no rbac line.
//   - the session or token store failed: 503, so an outage never reads as
//     signed out.
//   - no session and no project token: 401, and an rbac deny line with an
//     empty subject. That includes a request whose bearer token was refused
//     (malformed, unknown, revoked or expired), whose cookie was never read.
//   - the slug lookup failed: 503 (projectRef).
//   - a project route whose organization context cannot be settled: 400,
//     when the Huddle-Organization header and the organization parameter
//     name different organizations, or when a signed-in caller names a
//     project by slug without naming an organization and neither the
//     instance nor the caller has exactly one (projectRef).
//   - a project named by id outside the organization the request names:
//     as for a project that does not exist: 403 (no global role holds a
//     project permission since IMM-2254, so there is no 404 for anyone).
//   - the organization slug lookup failed: 503 (organizationRef).
//   - a project token: checkToken decides.
//   - Authenticated: through, with an rbac allow line.
//   - the organization lookup failed: 503 (projectOrganization).
//   - a role permission: the authorizer decides in the global domain, or,
//     for a project-scoped one, in the domain of the project the route's
//     {projectID} names, then its organization's, then global
//     (db.AuthorizeIn), or, for an organization-scoped one, in the domain
//     of the organization the route's {orgID} names, then global. A denial
//     or an error is 403. A project token never draws on an organization:
//     it is bound to its project alone, so it passes no
//     organization-scoped route.
//
// ref.project is the raw {projectID} path value ("" for a route without
// one): a project's id or its slug (IMM-2179). projectRef resolves it.
// ref.org is the raw {orgID}, an organization's id or slug, which
// organizationRef resolves the same way, with the same rules on existence. The only
// thing existence changes is the domain the check is made in, never the
// answer's shape: a caller without the permission gets the same 403 for a
// project that exists and one that does not, a slug included, so existence
// does not leak. A caller who passes may then get a 404 from the handler.
// A caller who passes in a project has the path value rewritten to that
// project's canonical id (GuardResult.Params, which core applies before the
// handler in withPermission and setPermission), so every handler
// sees the id whichever form was sent.
//
// A permission with an Own variant (ownVariant: AgentConversations Read,
// AgentMessages Read and Create) that the caller lacks is checked again as
// that variant (ReadOwn, CreateOwn). A caller who passes only that way gets
// a context marked OwnOnly, and the handler then limits it to sessions
// whose created_by is the caller (SessionAPI.session, List).
//
// check returns ctx, marked OwnOnly when that is how the caller passed, and
// carrying the resolved project id (resolvedProject) when the route names a
// project that resolved, or the resolved organization id
// (resolvedOrganization) when the route names an organization that did.
func (g *guard) check(ctx context.Context, p Permission, ref routeRef, sessionFailed bool, route tokenRoute) (context.Context, int, string) {
	if p.IsPublic() {
		return ctx, 0, ""
	}
	// A request that carries an Authorization header is authenticated by
	// it alone (CSRF, token.go): core's session middleware ran first and
	// may have resolved, or failed to resolve, the cookie of such a
	// request, so a session outage is not this request's outage.
	if (sessionFailed && !bearerPresented(ctx)) || tokenLookupFailed(ctx) {
		return ctx, http.StatusServiceUnavailable, "the auth store is unavailable; try again"
	}
	object, action := string(p.Resource), string(p.Verb)
	if p.IsAuthenticated() {
		object, action = authenticatedObject, ""
	}
	domain := db.Global
	if IsProjectScoped(p) {
		domain = projectDomain(ref.project)
	}
	if IsOrganizationScoped(p) {
		domain = organizationDomainOf(projectDomain(ref.org))
	}
	decision := logging.RBACDecision{
		Domain:    domain,
		Object:    object,
		Action:    action,
		Decision:  logging.Deny,
		RequestID: RequestIDFromContext(ctx),
	}
	rbac := logging.New(g.log)

	t, isToken := TokenFromContext(ctx)
	s, isSession := SessionFromContext(ctx)
	if !isToken && !isSession {
		rbac.Check(decision)
		if bearerRefused(ctx) {
			return ctx, http.StatusUnauthorized, "the token is not valid"
		}
		return ctx, http.StatusUnauthorized, "not signed in"
	}
	if !isToken && !p.IsAuthenticated() && g.authorizer == nil {
		// A role route and nothing to decide it. The old router refused to
		// build; with core's Guard nothing does, so fail closed here.
		g.log.Error("no authorizer is configured; refusing a role route", zap.String("request_id", decision.RequestID), zap.String("permission", p.String()))
		rbac.Check(decision)
		return ctx, http.StatusServiceUnavailable, "authorization is not configured"
	}
	hidden := false
	if IsProjectScoped(p) {
		resolved, status, detail, err := g.projectRef(ctx, ref, t, s)
		if err != nil {
			g.log.Warn("project slug lookup failed", zap.String("request_id", decision.RequestID), zap.Error(err))
			return ctx, http.StatusServiceUnavailable, "the project store is unavailable; try again"
		}
		if status != 0 {
			rbac.Check(decision)
			return ctx, status, detail
		}
		hidden = resolved == hiddenProject
		if hidden {
			resolved = db.Global
		}
		domain, decision.Domain = resolved, resolved
		if resolved != db.Global {
			ctx = noteResolvedProject(ctx, resolved)
		}
	}
	if IsOrganizationScoped(p) {
		id, err := g.organizationRef(ctx, ref.org)
		if err != nil {
			g.log.Warn("organization slug lookup failed", zap.String("request_id", decision.RequestID), zap.Error(err))
			return ctx, http.StatusServiceUnavailable, "the organization store is unavailable; try again"
		}
		// The install organization is no organization to any caller: every
		// /orgs/{orgID}/... route answers 404 for its id before any role is
		// asked, so the Admin reaches none of providers, invitations, audit,
		// instructions or email through it (IMM-2726). Its providers are
		// managed by the install-provider routes (IMM-2727).
		if id == db.InstallOrganizationID {
			rbac.Check(decision)
			return ctx, http.StatusNotFound, "no such organization"
		}
		domain = organizationDomainOf(id)
		decision.Domain = domain
		if id != "" {
			ctx = noteResolvedOrganization(ctx, id)
		}
	}
	if isToken {
		return g.checkToken(ctx, t, p, decision, route)
	}
	decision.Subject = s.UserID
	// A blocked user's session is still in Redis and cannot be found by user
	// to delete, so every route refuses it here, Authenticated ones too
	// (IMM-2256).
	if g.blocked != nil && g.blocked.IsBlocked(s.UserID) {
		rbac.Check(decision)
		return ctx, http.StatusForbidden, "this account is blocked"
	}
	if p.IsAuthenticated() {
		decision.Decision = logging.Allow
		rbac.Check(decision)
		return ctx, 0, ""
	}
	scope, err := g.scope(ctx, p, domain)
	if err != nil {
		g.log.Warn("project organization lookup failed", zap.String("request_id", decision.RequestID), zap.Error(err))
		return ctx, http.StatusServiceUnavailable, "the project store is unavailable; try again"
	}
	allowed, own := g.decide(p, &decision, func(action string) (bool, error) {
		return g.authorizer.Authorize(s.UserID, scope, object, action)
	})
	if !allowed {
		rbac.Check(decision)
		return ctx, http.StatusForbidden, "you do not have " + p.String()
	}
	if hidden {
		// Passed globally, so the caller could read a project that does
		// not exist too: the same 404 the handler gives one.
		rbac.Check(decision)
		return ctx, http.StatusNotFound, "no such project"
	}
	decision.Decision = logging.Allow
	rbac.Check(decision)
	ctx = noteAuthScope(ctx, scope)
	if own {
		ctx = noteOwnOnly(ctx)
	}
	return ctx, 0, ""
}

// scope is the db.Scope a signed-in caller is checked in, for a route whose
// domain is domain: an organization-scoped route's organization alone (or
// global when the {orgID} named none), or a project's domain with the
// organization the store says it is in (projectOrganization). err is the
// store's failure.
func (g *guard) scope(ctx context.Context, p Permission, domain string) (db.Scope, error) {
	if IsOrganizationScoped(p) {
		if domain == db.Global {
			return db.Scope{}, nil
		}
		return db.Scope{Organization: domain}, nil
	}
	org, err := g.projectOrganization(ctx, domain)
	if err != nil {
		return db.Scope{}, err
	}
	return db.Scope{Project: domain, Organization: org}, nil
}

// organizationRef is the canonical id of the organization a raw {orgID}
// names, or "" when it names none. Like projectRef, a value that parses as
// a uuid is an id and is never looked up; only one that does not is tried
// as a slug (organization create refuses a slug that would parse as a
// uuid). A slug no organization has, a value that is neither, and any
// value while the guard has no organization slug store name none. err is
// the store's failure.
func (g *guard) organizationRef(ctx context.Context, raw string) (string, error) {
	if d := projectDomain(raw); d != db.Global {
		return d, nil
	}
	if g.orgSlugs == nil || !isProjectSlug(raw) {
		return "", nil
	}
	org, err := g.orgSlugs.GetOrganizationBySlug(ctx, raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return uuidString(org.ID), nil
}

// organizationDomainOf is the Casbin domain of the organization with the
// canonical id id, or db.Global for "" (or db.Global itself, which
// projectDomain gives for a value that is not an id), which names none.
func organizationDomainOf(id string) string {
	var u pgtype.UUID
	if err := u.Scan(id); err != nil || !u.Valid {
		return db.Global
	}
	return db.OrganizationDomain(u)
}

// hiddenProject is projectRef's answer for a project named by id that is
// not in the organization the request names: check treats it as a project
// that does not exist.
const hiddenProject = "\x00hidden"

// projectRef is the Casbin domain of the project a project route names,
// which is that project's canonical id, or db.Global when it names none,
// in the request's organization context (IMM-2184):
//
//   - an explicit organization, from the Huddle-Organization header or the
//     organization parameter (explicitOrganization), wins;
//   - otherwise a project token's own project's organization;
//   - otherwise, for a signed-in caller, the instance's only organization,
//     or the only one the caller can reach (implicitOrganization); with
//     more than one, a slug is 400 asking for the organization.
//
// A {projectID} that parses as a uuid is an id, never looked up as a slug,
// and is valid in any organization context; but if the request names an
// organization and the project is in another (or none has the id), the
// answer is hiddenProject. A slug is looked up only in the one
// organization, never across the instance, so another organization's
// project with the same slug changes nothing. A slug no project of that
// organization has, an organization that names none (one that does not
// exist, or that the caller cannot reach answers the same: the slug finds
// nothing the caller may see), a value that is neither id nor slug, and any
// value while the guard has no slug store name no project. status and
// detail are a 400; err is a store's failure (503).
func (g *guard) projectRef(ctx context.Context, ref routeRef, t *Token, s *Session) (string, int, string, error) {
	explicit, named, status, detail, err := g.explicitOrganization(ctx, ref)
	if err != nil || status != 0 {
		return db.Global, status, detail, err
	}
	if d := projectDomain(ref.project); d != db.Global {
		if !named {
			return d, 0, "", nil
		}
		org, err := g.projectOrganization(ctx, d)
		if err != nil {
			return db.Global, 0, "", err
		}
		if explicit == "" || org != organizationDomainOf(explicit) {
			return hiddenProject, 0, "", nil
		}
		return d, 0, "", nil
	}
	if g.slugs == nil || !isProjectSlug(ref.project) {
		return db.Global, 0, "", nil
	}
	org := explicit
	if !named {
		if t != nil {
			org, err = g.tokenOrganization(ctx, t)
		} else {
			org, status, detail, err = g.implicitOrganization(ctx, s.UserID)
		}
		if err != nil {
			return db.Global, status, detail, err
		}
		if status != 0 {
			// Several shared organizations to choose from: a slug that is a
			// project of the caller's personal organization is still
			// unambiguous.
			if t == nil {
				if id, found, perr := g.personalProject(ctx, s.UserID, ref.project); perr != nil {
					return db.Global, 0, "", perr
				} else if found {
					return id, 0, "", nil
				}
			}
			return db.Global, status, detail, nil
		}
	}
	var orgID pgtype.UUID
	if err := orgID.Scan(org); err != nil || !orgID.Valid {
		return db.Global, 0, "", nil
	}
	id, err := g.slugs.GetProjectIDBySlug(ctx, sqlc.GetProjectIDBySlugParams{OrganizationID: orgID, Slug: ref.project})
	if errors.Is(err, pgx.ErrNoRows) {
		if !named && t == nil {
			// Not in the shared organization the slug resolves to: the
			// caller's personal organization is the only other place it
			// can be (IMM-2736).
			pid, found, perr := g.personalProject(ctx, s.UserID, ref.project)
			if perr != nil {
				return db.Global, 0, "", perr
			}
			if found {
				return pid, 0, "", nil
			}
		}
		return db.Global, 0, "", nil
	}
	if err != nil {
		return db.Global, 0, "", err
	}
	return uuidString(id), 0, "", nil
}

// explicitOrganization is the organization a request names for its
// project slug, by the Huddle-Organization header or the organization
// parameter (id or slug, organizationRef): its canonical id, "" when the
// value names none, and named reporting whether either was sent. Both sent
// and naming different organizations is a 400. err is the store's failure.
func (g *guard) explicitOrganization(ctx context.Context, ref routeRef) (id string, named bool, status int, detail string, err error) {
	h, q := ref.orgHeader, ref.orgQuery
	if h == "" && q == "" {
		return "", false, 0, "", nil
	}
	if h == "" || q == "" {
		id, err := g.organizationRef(ctx, h+q)
		return id, true, 0, "", err
	}
	hid, err := g.organizationRef(ctx, h)
	if err != nil {
		return "", true, 0, "", err
	}
	qid, err := g.organizationRef(ctx, q)
	if err != nil {
		return "", true, 0, "", err
	}
	if hid != qid || (hid == "" && h != q) {
		return "", true, http.StatusBadRequest, "the " + OrganizationHeader + " header and the " + OrganizationParam + " parameter name different organizations", nil
	}
	return hid, true, 0, "", nil
}

// tokenOrganization is the canonical id of the organization of project
// token t's own project, the implicit organization of every slug it sends.
// A guard with no project organization store is a single-organization
// instance: the default organization.
func (g *guard) tokenOrganization(ctx context.Context, t *Token) (string, error) {
	switch t.Scope {
	case db.TokenScopeOrganization:
		// Its own organization, whatever the project store holds.
		return t.OrganizationID, nil
	case db.TokenScopeInstall:
		// None: a slug resolves nowhere, so the route settles on the global
		// domain, which no install token passes on a project route.
		return "", nil
	}
	if g.orgs == nil {
		return db.DefaultOrganizationID, nil
	}
	d, err := g.projectOrganization(ctx, t.ProjectID)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(d, "org:"), nil
}

// implicitOrganization is the organization a signed-in caller's project
// slug is resolved in when the request names none: the instance's only
// organization, or else the only one sub can reach (Projects: Read in the
// organization or in one of its projects, as GET /api/v1/orgs lists). Any
// other count is a 400 asking for the organization, never a guess. A guard
// with no organization store is a single-organization instance: the
// default organization. err is the store's failure or the authorizer's.
func (g *guard) implicitOrganization(ctx context.Context, sub string) (string, int, string, error) {
	if g.orgSlugs == nil {
		return db.DefaultOrganizationID, 0, "", nil
	}
	all, err := g.orgSlugs.ListOrganizations(ctx)
	if err != nil {
		return "", 0, "", err
	}
	// Personal organizations are left out of the count and of the reach: a
	// user in default and in a personal organization still resolves a bare
	// slug in default, and the instance count does not move when a second
	// user signs in (IMM-2736). A slug that is in a personal organization is
	// found by personalProject instead.
	orgs := make([]sqlc.Organization, 0, len(all))
	for _, o := range all {
		if !o.PersonalOwner.Valid {
			orgs = append(orgs, o)
		}
	}
	own, hasOwn := ownPersonalOrganization(all, sub)
	if len(orgs) == 1 && (!hasOwn || g.authorizer == nil) {
		return uuidString(orgs[0].ID), 0, "", nil
	}
	projects, err := g.orgSlugs.ListProjects(ctx)
	if err != nil {
		return "", 0, "", err
	}
	// An authorizer error is a failure to decide, not a "no": it fails the
	// request (503) rather than leaving the organization out of reach.
	can := func(scope db.Scope) (bool, error) {
		return g.authorizer.Authorize(sub, scope, string(Projects), string(Read))
	}
	var reach []string
	for _, o := range orgs {
		domain := db.OrganizationDomain(o.ID)
		ok, err := can(db.Scope{Organization: domain})
		if err != nil {
			return "", 0, "", err
		}
		for _, p := range projects {
			if ok {
				break
			}
			if p.OrganizationID != o.ID {
				continue
			}
			if ok, err = can(db.Scope{Project: uuidString(p.ID), Organization: domain}); err != nil {
				return "", 0, "", err
			}
		}
		if ok {
			reach = append(reach, uuidString(o.ID))
		}
	}
	if len(reach) == 1 {
		return reach[0], 0, "", nil
	}
	// The instance's one shared organization the caller cannot reach: a bare
	// slug is theirs in their own personal organization, not a 403 from a
	// project of the shared one that they cannot see (IMM-2736).
	if len(orgs) == 1 && len(reach) == 0 && hasOwn {
		return uuidString(own.ID), 0, "", nil
	}
	return "", http.StatusBadRequest, "name the organization: a project slug is resolved within one organization, so send the " + OrganizationHeader + " header or the " + OrganizationParam + " parameter (its id or slug), or name the project by its id", nil
}

// ownPersonalOrganization is the personal organization owned by sub, if the
// store lists one (IMM-2736).
func ownPersonalOrganization(all []sqlc.Organization, sub string) (sqlc.Organization, bool) {
	for _, o := range all {
		if o.PersonalOwner.Valid && o.PersonalOwner.String == sub {
			return o, true
		}
	}
	return sqlc.Organization{}, false
}

// personalProject looks slug up in sub's OWN personal organization only
// (personal_owner = sub) and answers the canonical id of the project. It is
// how a bare slug finds a personal project when the shared organizations do
// not have it (IMM-2736). Another user's personal organization is never
// searched, even one sub holds a project binding in: its owner can bind
// anyone to a project there without their consent, and a bare slug must not
// start resolving into it (nor make sub's own "general" ambiguous).
func (g *guard) personalProject(ctx context.Context, sub, slug string) (string, bool, error) {
	if g.orgSlugs == nil || g.slugs == nil {
		return "", false, nil
	}
	all, err := g.orgSlugs.ListOrganizations(ctx)
	if err != nil {
		return "", false, err
	}
	o, ok := ownPersonalOrganization(all, sub)
	if !ok {
		return "", false, nil
	}
	id, err := g.slugs.GetProjectIDBySlug(ctx, sqlc.GetProjectIDBySlugParams{OrganizationID: o.ID, Slug: slug})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return uuidString(id), true, nil
}

// projectOrganization is the Casbin domain of the organization project
// (a canonical project id) belongs to, or "" when the guard has no
// organization store, project is not an id (db.Global, for a global route
// or a path that names no project, which never reaches the store), or no
// project has that id. err is the store's failure; an unknown project is
// not one.
func (g *guard) projectOrganization(ctx context.Context, project string) (string, error) {
	if g.orgs == nil {
		return "", nil
	}
	var id pgtype.UUID
	if err := id.Scan(project); err != nil || !id.Valid {
		return "", nil
	}
	org, err := g.orgs.GetProjectOrganizationID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return db.OrganizationDomain(org), nil
}

// decide asks authorize for p's verb and, failing that, for its Own
// variant. It reports whether the caller passed and whether only as the
// Own variant, in which case decision names that action. An error is a
// denial, and is logged.
func (g *guard) decide(p Permission, decision *logging.RBACDecision, authorize func(action string) (bool, error)) (allowed, own bool) {
	ask := func(action string) bool {
		ok, err := authorize(action)
		if err != nil {
			g.log.Warn("rbac check failed", zap.String("request_id", decision.RequestID), zap.Error(err))
			return false
		}
		return ok
	}
	if ask(decision.Action) {
		return true, false
	}
	if v, ok := ownVariant(p); ok && ask(string(v)) {
		decision.Action = string(v)
		return true, true
	}
	return false, false
}

// checkToken decides a request authenticated with token t. A permission
// passes only when the route's domain is one the token's scope reaches
// (tokenReaches), and only if the token's role or set grants it:
//
//   - project: its own project's domain, and nothing else.
//   - organization: its organization's domain, or a project that
//     organization owns (the store says which). Another organization's
//     domain and projects, and the global domain, are refused.
//   - install: the global domain of a plain role route only. Never a
//     project's or an organization's domain, an Authenticated route, or the
//     route open to any token: the six operator reads its set can hold
//     (db.GrantableTokenPermissionsFor) are all global, and an
//     organization-scoped Organizations: Read would otherwise reach any
//     organization's instructions.
//   - any other value (the column is NOT NULL, so this is a corrupt row):
//     nothing.
//
// A route in signedInOrTokenRoutes (GET /api/v1/projects, whose handler
// answers a token only its own project, or its organization's; GET
// /api/v1/orgs and /api/v1/activity, for an organization token) lets a token
// of a listed scope through with an allow line before the domain test, and
// refuses every other scope. Every refusal is 403 with one text per kind of token, the
// same for a target that exists and one that does not. decision is the rbac
// line so far.
func (g *guard) checkToken(ctx context.Context, t *Token, p Permission, decision logging.RBACDecision, route tokenRoute) (context.Context, int, string) {
	rbac := logging.New(g.log)
	decision.Subject = t.Subject()
	refuse := func() (context.Context, int, string) {
		rbac.Check(decision)
		detail := tokenArticle(t) + " does not have " + p.String() + " here"
		if IsProjectScoped(p) {
			if t.Scope == db.TokenScopeOrganization {
				detail += orgTokenRefusalHint
			} else {
				detail += tokenRefusalHint
			}
		}
		return ctx, http.StatusForbidden, detail
	}
	// A token made by a blocked user stops working with its creator, on every
	// route it could reach (IMM-2256); unblocking the creator restores it.
	if g.blocked != nil && t.CreatedBy != "" && g.blocked.IsBlocked(t.CreatedBy) {
		rbac.Check(decision)
		return ctx, http.StatusForbidden, "the user who created this " + tokenKindName(t) + " is blocked"
	}
	if len(route.scopes) > 0 {
		// An Authenticated route that lists a scope is open to a token of
		// that scope and to no other (decision 1 of IMM-2836: an install
		// token is operator reads only, not the project list either).
		if !slices.Contains(route.scopes, t.Scope) {
			return refuse()
		}
		if route.needs != nil {
			ok, err := t.Allows(g.roles, string(route.needs.Resource), string(route.needs.Verb))
			if err != nil || !ok {
				// The refusal names the permission the route needs, not
				// "authenticated".
				decision.Object, decision.Action = string(route.needs.Resource), string(route.needs.Verb)
				rbac.Check(decision)
				return ctx, http.StatusForbidden, tokenArticle(t) + " does not have " + route.needs.String() + " here"
			}
		}
		decision.Decision = logging.Allow
		rbac.Check(decision)
		return ctx, 0, ""
	}
	reaches, err := g.tokenReaches(ctx, t, p, decision.Domain)
	if err != nil {
		g.log.Warn("project organization lookup failed", zap.String("request_id", decision.RequestID), zap.Error(err))
		return ctx, http.StatusServiceUnavailable, "the project store is unavailable; try again"
	}
	if !reaches {
		return refuse()
	}
	allowed, own := g.decide(p, &decision, func(action string) (bool, error) {
		return t.Allows(g.roles, decision.Object, action)
	})
	if !allowed {
		return refuse()
	}
	decision.Decision = logging.Allow
	rbac.Check(decision)
	if own {
		ctx = noteOwnOnly(ctx)
	}
	return ctx, 0, ""
}

// tokenKindName is how a refusal names t: "project token", "organization
// token" or "install token". A token of a scope that is none of them is named
// as a project's, and reaches nothing.
func tokenKindName(t *Token) string {
	switch t.Scope {
	case db.TokenScopeOrganization:
		return "organization token"
	case db.TokenScopeInstall:
		return "install token"
	}
	return "project token"
}

// tokenArticle is tokenKindName with its article: "a project token", "an
// organization token".
func tokenArticle(t *Token) string {
	if n := tokenKindName(t); strings.HasPrefix(n, "organization") || strings.HasPrefix(n, "install") {
		return "an " + n
	}
	return "a " + tokenKindName(t)
}

// tokenReaches reports whether a route checked in domain is within token
// t's scope, which is the first half of a token's decision (the second is
// its role or set, Token.Allows). domain is the one check settled: a
// project's canonical id, an organization's domain, or db.Global, which is
// also what a path that names nothing or names a project the caller cannot
// see (hiddenProject) settles on, so all of those are refused alike. err is
// the project organization store's failure.
func (g *guard) tokenReaches(ctx context.Context, t *Token, p Permission, domain string) (bool, error) {
	switch t.Scope {
	case db.TokenScopeProject:
		return domain == t.ProjectID, nil
	case db.TokenScopeOrganization:
		own := organizationDomainOf(t.OrganizationID)
		// organizationDomainOf answers db.Global for an empty or unreadable
		// id, which must never match the global domain of a route.
		if own == db.Global {
			return false, nil
		}
		if IsOrganizationScoped(p) {
			return domain == own, nil
		}
		// A global route, or a project route whose path settled on no project
		// (domain db.Global), never reaches the store.
		if !IsProjectScoped(p) {
			return false, nil
		}
		org, err := g.projectOrganization(ctx, domain)
		if err != nil {
			return false, err
		}
		// "" (a project no store knows, or no store at all, or domain
		// db.Global) is not own, which the guard above made non-empty.
		return org == own, nil
	case db.TokenScopeInstall:
		// A route that is none of those is checked in the global domain, and
		// a project or organization route whose path names nothing settles
		// on it too, which is why both scopes are excluded by name.
		return !p.IsAuthenticated() && !IsProjectScoped(p) && !IsOrganizationScoped(p), nil
	}
	return false, nil
}

// tokenRefusalHint ends every token refusal on a project route (a global
// or Authenticated route names no project, so it gets none). It says what the path must
// hold, the same words whether or not the project exists, so a caller who
// sent a value that names no project (a display name, a typo) learns what
// to send instead without learning whether that project exists.
const tokenRefusalHint = " (a path names a project by its id or slug, and a token reaches only its own project)"

// orgTokenRefusalHint is tokenRefusalHint for an organization token.
const orgTokenRefusalHint = " (a path names a project by its id or slug, and an organization token reaches only its own organization's projects)"

// writeProblem writes an RFC 9457 problem body, the shape Huma uses for
// its own errors, for routes that are not Huma operations.
func writeProblem(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Title  string `json:"title"`
		Status int    `json:"status"`
		Detail string `json:"detail"`
	}{http.StatusText(status), status, detail})
}

// projectDomain is the Casbin domain of a raw {projectID} that is an id:
// the id in canonical (lowercase) uuid form, which is how bindings name it.
// A value that is not a uuid gives db.Global, and the guard then tries it
// as a slug (projectRef); one that names no project has no domain of its
// own, so only a global binding can pass and the handler answers 404. This
// also keeps a path such as /projects/global from naming the global domain
// as if it were a project.
func projectDomain(raw string) string {
	var u pgtype.UUID
	if err := u.Scan(raw); err != nil || !u.Valid {
		return db.Global
	}
	return uuidString(u)
}

// projectSlugPattern is a project slug: the create route's pattern, and the
// projects table's CHECK.
var projectSlugPattern = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)

// isProjectSlug reports whether s has a slug's shape. A lowercase uuid can
// have it too (it may start with a letter), which is why projectRef asks
// projectDomain first and create refuses a slug that parses as a uuid.
func isProjectSlug(s string) bool { return projectSlugPattern.MatchString(s) }

// SubjectLister lists who is bound to any role where a request in a scope is
// checked (the project, its organization, global). *CasbinAuthorizer has it;
// the project's members route needs it (IMM-2607).
type SubjectLister interface {
	SubjectsIn(scope db.Scope) ([]string, error)
}

// The production authorizer must stay a SubjectLister: a wrapper that hides the method would turn the members
// route into a 500 at run time, so let it fail to compile instead.
var _ SubjectLister = CasbinAuthorizer{}

// SubjectsIn implements SubjectLister with db.SubjectsIn.
func (a CasbinAuthorizer) SubjectsIn(scope db.Scope) ([]string, error) {
	return db.SubjectsIn(a.Enforcer, scope)
}
