package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// MaxProjectProviders bounds a project's allowed_providers list.
const MaxProjectProviders = 100

// Project is a project as the API shows it.
type Project struct {
	ID   string `json:"id" format:"uuid" doc:"Project id. Generated, never chosen; it names the project's RBAC domain."`
	Slug string `json:"slug" doc:"DNS label, unique within the project's organization (two organizations may each have a project with the same slug), fixed at creation. A path naming the project by slug is resolved in one organization: the Huddle-Organization header or organization parameter, else a project token's own, else the signed-in caller's only one (400 when there is more than one); the id works anywhere."`
	Name string `json:"name" doc:"Display name."`
	// OrganizationID and OrganizationSlug name the project's organization
	// (IMM-2184).
	OrganizationID   string `json:"organization_id" format:"uuid" doc:"The id of the organization the project belongs to."`
	OrganizationSlug string `json:"organization_slug" doc:"The slug of the organization the project belongs to."`
	// CreatedBy is blanked, and so left out, for a project token (List):
	// a token is not shown who created its project.
	CreatedBy string `json:"created_by,omitempty" doc:"The Google account id (sub) of whoever created the project. Always present for a signed-in user; left out of a project token's list, which never shows who created the project."`
	// AllowedProviders is nil for every provider.
	AllowedProviders *[]ProjectProvider `json:"allowed_providers" doc:"The providers the project may use. null means every provider; a list means only those, and an empty list none (the project is valid but cannot send agent requests). A provider's own allowed_models always applies as well. Deleting a provider takes it off the list."`
	// Default is nil when the project has none.
	Default   *ProjectDefault `json:"default" doc:"The provider and model a conversation created without provider_id and model uses (IMM-2180). null when the project has none."`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// ProjectDefault is a project's default provider and model as stored. It
// was allowed when it was set; whether it still is, the project's providers
// list (GET .../providers) says.
type ProjectDefault struct {
	// ProviderID is nil once the provider has been deleted.
	ProviderID *string `json:"provider_id" format:"uuid" doc:"The default provider's id. null once that provider has been deleted: the model is kept so a create can say so, and the default must be set again or cleared."`
	Model      string  `json:"model" doc:"The default model."`
}

// projectDefaultFields is ProjectDefault without its Schema method, so
// that method can describe the fields without calling itself.
type projectDefaultFields ProjectDefault

// Schema implements huma.SchemaProvider: ProjectDefault is inlined and
// nullable wherever it appears, because it is only ever sent as a value or
// null and Huma cannot mark a referenced object nullable.
func (ProjectDefault) Schema(r huma.Registry) *huma.Schema {
	s := *r.Schema(reflect.TypeFor[projectDefaultFields](), false, "ProjectDefault")
	s.Nullable = true
	return &s
}

// ProjectDefaultPatch is PATCH's default: omitted, null, or a
// ProjectDefaultInput.
type ProjectDefaultPatch struct {
	OmittableNullable[ProjectDefaultInput]
}

// Schema implements huma.SchemaProvider. Huma refuses a nullable reference
// to an object schema, so the object is inlined here, which it allows.
func (ProjectDefaultPatch) Schema(r huma.Registry) *huma.Schema {
	s := *r.Schema(reflect.TypeFor[ProjectDefaultInput](), false, "")
	s.Nullable = true
	return &s
}

// ProjectDefaultInput sets a project's default provider and model, both
// together.
type ProjectDefaultInput struct {
	ProviderID string `json:"provider_id" minLength:"1" maxLength:"200" doc:"The provider's id or its name. It must be one the project may use: a provider that does not exist and one outside the project's allowed_providers are refused with the same answer."`
	Model      string `json:"model" minLength:"1" maxLength:"200" doc:"Trimmed. Must be allowed by the provider and by the project's allowed_providers."`
}

// ProjectProvider is one provider a project may use.
type ProjectProvider struct {
	ProviderID string `json:"provider_id" format:"uuid" doc:"Provider id."`
	// Models is nil for every model the provider allows.
	Models *[]string `json:"models" doc:"null means every model the provider allows; otherwise only these, each of which the provider allows."`
}

// ProjectProviderInput is one entry of allowed_providers in a request.
// models omitted or null is every model the provider allows.
type ProjectProviderInput struct {
	ProviderID string    `json:"provider_id" format:"uuid" doc:"Provider id. The provider must exist."`
	Models     *[]string `json:"models,omitempty" required:"false" doc:"Omitted or null for every model the provider allows, or a non-empty list of model ids. When the provider's own allowed_models is not empty each id must be in it; when it is empty (every model) any id may be named. Trimmed, duplicates dropped."`
}

// ListProjectsInput is the request of GET /api/v1/projects.
type ListProjectsInput struct {
	Organization string `query:"organization" required:"false" maxLength:"100" doc:"Only the projects of this organization, named by its id or its slug. An organization that does not exist gives an empty list. Left out, every organization."`
}

// ListProjectsOutput is the response of GET /api/v1/projects.
type ListProjectsOutput struct {
	Body struct {
		Projects []Project `json:"projects" nullable:"false" doc:"The projects the caller may read, sorted by slug. For a project token, its own project only."`
	}
}

// ProjectOutput is a response carrying one project.
type ProjectOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   Project
}

// CreateOrganizationProjectInput is the request of POST
// /api/v1/orgs/{orgID}/projects: a project create in the organization the
// path names, which the guard authorized Projects: Create in.
type CreateOrganizationProjectInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  struct {
		Slug             string                                    `json:"slug" minLength:"1" maxLength:"40" pattern:"^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$" doc:"DNS label, unique within the organization: lowercase letters, digits and hyphens, starting with a letter and not ending with a hyphen. Fixed once created."`
		Name             string                                    `json:"name" minLength:"1" maxLength:"100" doc:"Display name."`
		AllowedProviders OmittableNullable[[]ProjectProviderInput] `json:"allowed_providers,omitempty" required:"false" doc:"Omitted or null allows every provider; a list allows only those (empty: none). At most 100. Sending it at all, even null, also needs Providers: Read in the project's organization."`
	}
}

// GetProjectInput is the request of GET /api/v1/projects/{projectID}.
type GetProjectInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// PatchProjectInput is the request of PATCH /api/v1/projects/{projectID}. A
// field left out is kept. The slug cannot change.
type PatchProjectInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		Name             Omittable[string]                         `json:"name,omitempty" required:"false" minLength:"1" maxLength:"100" doc:"Omit to keep. Not null."`
		AllowedProviders OmittableNullable[[]ProjectProviderInput] `json:"allowed_providers,omitempty" required:"false" doc:"Omit to keep, null to allow every provider, a list to allow only those (empty: none). Validated as on create. Sending it at all, even null, also needs Providers: Read in the project's organization."`
		Default          ProjectDefaultPatch                       `json:"default,omitempty" required:"false" doc:"Omit to keep, null to clear, or the provider and model a conversation created without them uses. When a request sends default or allowed_providers, the default it leaves (one whose provider has been deleted aside) must be one the project may use, so narrowing allowed_providers past the default is refused until the default changes too."`
	}
}

// DeleteProjectInput is the request of DELETE /api/v1/projects/{projectID}.
type DeleteProjectInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// LeaveProjectInput is the request of DELETE .../bindings/me.
type LeaveProjectInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ProjectAPI serves the project CRUD API over Postgres. authorizer filters
// the list; bindings, when set, drops a deleted project's role bindings;
// volumes, when set, provisions and removes each project's claims.
type ProjectAPI struct {
	// listings wakes every listing stream (WithListingWake): a rename, a delete or a grant changes what lists show (IMM-2831).
	listings   func()
	pool       *pgxpool.Pool
	authorizer Authorizer
	bindings   ProjectBindings
	volumes    ProjectVolumes
	extras     ProjectExtraVolumes
	files      ProjectFolders
	runs       ProjectRuns
	accounts   KubeAccessAccounts
	log        *zap.Logger
	// listModels is a provider's upstream model list
	// (ProviderAPI.ListedModels), which a new default on a provider that
	// neither level limits must be in (checkListedModel).
	listModels func(ctx context.Context, id pgtype.UUID) []string
}

// ProjectVolumes provisions and removes a project's storage (the files and
// sessions claims, volumes/). Both are idempotent, and projectID is always
// the canonical lowercase uuid.
type ProjectVolumes interface {
	Provision(ctx context.Context, projectID string) error
	Remove(ctx context.Context, projectID string) error
}

// ProjectExtraVolumes removes a project's extra volume claims (the volumes
// integration's, IMM-3030): every claim of the project selected by label,
// the ones mounted now and the ones taken out and kept. None left is success.
// It is separate from ProjectVolumes because those two claims go before the
// project's row and these go after it (see Delete). volumes.Kube implements it.
type ProjectExtraVolumes interface {
	RemoveExtras(ctx context.Context, projectID string) error
}

// ProjectFolders removes a project's folder on the files broker
// (files/brokerclient, IMM-2425). Remove is idempotent, and project is always
// the canonical lowercase uuid. Create does not call the broker: the folder
// is made by the NFS provisioner with the files claim.
type ProjectFolders interface {
	Remove(ctx context.Context, project string) error
}

// ProjectRuns stops the sessions running in a project and returns once
// none is left in flight on this server, or ctx ends (IMM-2425).
type ProjectRuns interface {
	StopProject(ctx context.Context, project string) error
	// EndProjectDelete ends the "deleting" mark StopProject sets, when the
	// delete ends, on success or failure (IMM-2446).
	EndProjectDelete(project string, deleted bool)
}

// stopTimeout bounds stopping a project's running sessions on delete.
const stopTimeout = 30 * time.Second

// filesTimeout bounds each Ensure or Remove, like volumeTimeout.
const filesTimeout = 20 * time.Second

// volumeTimeout bounds each Provision or Remove. Create calls Provision
// inside its transaction, so this is also the longest that transaction
// waits on the cluster.
const volumeTimeout = 20 * time.Second

// NewProjectAPI returns the project handlers. pool, authorizer and bindings
// are used only when a handler runs, so the OpenAPI command passes nil.
func NewProjectAPI(pool *pgxpool.Pool, authorizer Authorizer, bindings ProjectBindings, log *zap.Logger) *ProjectAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &ProjectAPI{pool: pool, authorizer: authorizer, bindings: bindings, log: log}
}

// WithListedModels sets where a new default's model is checked against a
// provider's upstream list (ProviderAPI.ListedModels). Without it a default
// on a provider that neither level limits is refused with a 503.
func (p *ProjectAPI) WithListedModels(list func(ctx context.Context, id pgtype.UUID) []string) *ProjectAPI {
	p.listModels = list
	return p
}

// WithVolumes makes create provision and delete remove each project's
// volumes. Without it projects have no storage, and create and delete touch
// only the database.
func (p *ProjectAPI) WithVolumes(v ProjectVolumes) *ProjectAPI {
	p.volumes = v
	return p
}

// WithExtraVolumes makes delete, and a create that is rolled back, remove the
// project's extra volume claims (IMM-3030). Without it none are touched.
func (p *ProjectAPI) WithExtraVolumes(v ProjectExtraVolumes) *ProjectAPI {
	p.extras = v
	return p
}

// WithKubeAccounts makes delete remove the project's Kubernetes
// ServiceAccount (IMM-2763), which kills the tokens already issued from it.
// Without it (the runtime is not Kubernetes) delete touches none.
func (p *ProjectAPI) WithKubeAccounts(a KubeAccessAccounts) *ProjectAPI {
	p.accounts = a
	return p
}

// WithFiles makes delete remove each project's folder on
// the files broker. Without it (the broker is not configured) delete does not
// touch the broker.
func (p *ProjectAPI) WithFiles(f ProjectFolders) *ProjectAPI {
	p.files = f
	return p
}

// WithRuns makes delete stop the project's running sessions before it
// removes any of its storage.
func (p *ProjectAPI) WithRuns(r ProjectRuns) *ProjectAPI {
	p.runs = r
	return p
}

// List is GET /api/v1/projects. Its route needs only a signed-in user or a
// project token (SignedInOrToken). A token gets its own project only
// (IMM-2179), so a client holding nothing but a token can learn its
// project's slug and allowed providers; a user gets the projects they hold
// Projects: Read in, globally or in that project's own domain. A global binding is asked once and sees
// every project; otherwise each project is asked in turn. That is one
// enforcer call per project, fine at this scale (a few dozen projects
// against an in-memory policy). An authorizer error hides that project.
//
// organization, when given, keeps only that organization's projects (by id
// or slug); one no organization has gives an empty list, so it says no
// more than the list itself would.
func (p *ProjectAPI) List(ctx context.Context, in *ListProjectsInput) (*ListProjectsOutput, error) {
	if t, ok := TokenFromContext(ctx); ok {
		return p.listForToken(ctx, t, in.Organization)
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	q := sqlc.New(p.pool)
	rows, err := q.ListProjects(ctx)
	if err != nil {
		return nil, p.internal(ctx, "list projects", err)
	}
	orgs, err := p.organizations(ctx, q)
	if err != nil {
		return nil, err
	}
	all := p.canRead(ctx, s.UserID, db.Scope{Project: db.Global})
	var visible []sqlc.Project
	for _, r := range rows {
		if !inOrganization(orgs, r.OrganizationID, in.Organization) {
			continue
		}
		if all || p.canRead(ctx, s.UserID, db.Scope{Project: uuidString(r.ID), Organization: db.OrganizationDomain(r.OrganizationID)}) {
			visible = append(visible, r)
		}
	}
	out := &ListProjectsOutput{}
	out.Body.Projects = make([]Project, 0, len(visible))
	if len(visible) == 0 {
		return out, nil
	}
	providers, err := q.ListProjectProviders(ctx)
	if err != nil {
		return nil, p.internal(ctx, "list project providers", err)
	}
	for _, r := range visible {
		out.Body.Projects = append(out.Body.Projects, withOrganization(projectFromRows(r, providers), orgs))
	}
	return out, nil
}

// organizations is every organization by id, for the organization slug
// each project row carries.
func (p *ProjectAPI) organizations(ctx context.Context, q *sqlc.Queries) (map[pgtype.UUID]sqlc.Organization, error) {
	rows, err := q.ListOrganizations(ctx)
	if err != nil {
		return nil, p.internal(ctx, "list organizations", err)
	}
	out := make(map[pgtype.UUID]sqlc.Organization, len(rows))
	for _, o := range rows {
		out[o.ID] = o
	}
	return out, nil
}

// inOrganization reports whether a project in organization org passes the
// list's organization filter ref: "" passes every project, otherwise ref
// must be org's id (any case) or its slug.
func inOrganization(orgs map[pgtype.UUID]sqlc.Organization, org pgtype.UUID, ref string) bool {
	if ref == "" {
		return true
	}
	o, ok := orgs[org]
	if !ok {
		return false
	}
	return o.Slug == ref || projectDomain(ref) == uuidString(o.ID)
}

// withOrganization fills project's organization slug from orgs.
func withOrganization(project Project, orgs map[pgtype.UUID]sqlc.Organization) Project {
	if id, err := parseUUID(project.OrganizationID); err == nil {
		project.OrganizationSlug = orgs[id].Slug
	}
	return project
}

// organizationOf is project with its organization's slug, read from q.
func (p *ProjectAPI) organizationOf(ctx context.Context, q *sqlc.Queries, project Project, org pgtype.UUID) (Project, error) {
	o, err := q.GetOrganization(ctx, org)
	if err != nil {
		return project, p.internal(ctx, "read organization", err)
	}
	project.OrganizationSlug = o.Slug
	return project, nil
}

// listForToken is List for token t: a project token's own project, or an
// organization token's every project of its organization, each without
// created_by (id, slug, name, allowed_providers and the times). A project
// token whose project is gone gets an empty list (a token is deleted with its
// project, so that is only a race with the delete). The guard lets only a
// project or organization token here; any other scope, which it never
// admits, gets an empty list rather than a guess.
func (p *ProjectAPI) listForToken(ctx context.Context, t *Token, organization string) (*ListProjectsOutput, error) {
	out := &ListProjectsOutput{}
	out.Body.Projects = []Project{}
	q := sqlc.New(p.pool)
	var rows []sqlc.Project
	switch t.Scope {
	case db.TokenScopeProject:
		id, err := parseProjectID(t.ProjectID)
		if err != nil {
			return out, nil
		}
		row, err := q.GetProject(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return out, nil
		}
		if err != nil {
			return nil, p.internal(ctx, "read project", err)
		}
		rows = []sqlc.Project{row}
	case db.TokenScopeOrganization:
		var org pgtype.UUID
		if err := org.Scan(t.OrganizationID); err != nil || !org.Valid {
			return out, nil
		}
		all, err := q.ListProjects(ctx)
		if err != nil {
			return nil, p.internal(ctx, "list projects", err)
		}
		for _, r := range all {
			if r.OrganizationID == org {
				rows = append(rows, r)
			}
		}
	default:
		return out, nil
	}
	orgs, err := p.organizations(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !inOrganization(orgs, row.OrganizationID, organization) {
			continue
		}
		providers, err := q.ListProvidersOfProject(ctx, row.ID)
		if err != nil {
			return nil, p.internal(ctx, "read project providers", err)
		}
		project := withOrganization(projectFromRows(row, providers), orgs)
		// A token is not shown who created its project: an Agent Client
		// token would otherwise learn a person's Google sub it has no other
		// way to see.
		project.CreatedBy = ""
		out.Body.Projects = append(out.Body.Projects, project)
	}
	return out, nil
}

// canRead reports whether sub holds Projects: Read in scope.
func (p *ProjectAPI) canRead(ctx context.Context, sub string, scope db.Scope) bool {
	ok, err := p.authorizer.Authorize(sub, scope, string(Projects), string(Read))
	if err != nil {
		p.log.Warn("rbac check failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("domain", scope.Project), zap.String("organization", scope.Organization), zap.Error(err))
		return false
	}
	return ok
}

// Get is GET /api/v1/projects/{projectID}.
func (p *ProjectAPI) Get(ctx context.Context, in *GetProjectInput) (*ProjectOutput, error) {
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	q := sqlc.New(p.pool)
	row, err := q.GetProject(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	}
	if err != nil {
		return nil, p.internal(ctx, "read project", err)
	}
	providers, err := q.ListProvidersOfProject(ctx, id)
	if err != nil {
		return nil, p.internal(ctx, "read project providers", err)
	}
	project, err := p.organizationOf(ctx, q, projectFromRows(row, providers), row.OrganizationID)
	if err != nil {
		return nil, err
	}
	// A token is not shown who created the project (as in listForToken).
	if _, viaToken := TokenFromContext(ctx); viaToken {
		project.CreatedBy = ""
	}
	return &ProjectOutput{Body: project}, nil
}

// CreateInOrganization is POST /api/v1/orgs/{orgID}/projects (IMM-2184):
// Create in the organization the path names. The guard authorized
// Projects: Create in that organization's domain, which is how an
// Organization Manager creates a project in its own organization and in no
// other. An organization that does not exist is 404 (only a caller with
// the global permission gets that far). The creator's Google sub is
// recorded.
//
// With volumes, both claims are provisioned after the row is inserted and
// before the transaction commits. So nobody can see, or delete, a project
// whose claims are still being made, and a failed provision needs no delete
// of the row: the claims made are removed, the transaction rolls back, and
// the answer is 503. The transaction holds locks only on the new row (which
// nobody else can see), its slug, and FOR SHARE on the providers it names,
// for at most volumeTimeout, and rolls back before the cleanup's own
// cluster calls. If the commit then fails, the claims are removed too.
//
// The project's files folder is not made here: csi-driver-nfs creates
// project-<id>-files itself when it provisions the files claim, so the folder
// exists once the claim is provisioned (IMM-2425). A project whose folder the
// broker does not have yet (404) is an empty project to the files routes.
func (p *ProjectAPI) CreateInOrganization(ctx context.Context, in *CreateOrganizationProjectInput) (*ProjectOutput, error) {
	// The creator is recorded as who made the project: the caller's Google
	// sub, or for an organization token its actor, token:org:<organization
	// id>:<name> (IMM-2841). The guard let only an organization token holding
	// Projects: Create in this organization this far (a project or install
	// token is refused there, a preset role never holds it), so no scope
	// check is repeated here.
	creator := ""
	if t, ok := TokenFromContext(ctx); ok {
		creator = t.Actor()
	} else if s, ok := SessionFromContext(ctx); ok {
		creator = s.UserID
	} else {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	id, err := parseUUID(in.OrgID)
	if err != nil {
		return nil, errNoSuchOrganization()
	}
	org, err := sqlc.New(p.pool).GetOrganization(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchOrganization()
	}
	if err != nil {
		return nil, p.internal(ctx, "read organization", err)
	}
	b := in.Body
	return p.create(ctx, creator, org, newProject{b.Slug, b.Name, b.AllowedProviders})
}

// newProject is what a create asks for, whichever route it came by.
type newProject struct {
	Slug             string
	Name             string
	AllowedProviders OmittableNullable[[]ProjectProviderInput]
}

// create is both creates' shared body: project b in org.
//
// creator is the Google sub of the signed-in caller, or an organization
// token's actor. A token never holds Providers: Read (no token allow-list
// has it), so sending allowed_providers, even null, is the same 403 it would
// be for a person without it.
func (p *ProjectAPI) create(ctx context.Context, creator string, org sqlc.Organization, b newProject) (*ProjectOutput, error) {
	if b.AllowedProviders.Sent {
		if _, isToken := TokenFromContext(ctx); isToken {
			return nil, huma.Error403Forbidden(providersReadNeeded)
		}
		if err := p.checkProvidersRead(ctx, creator, db.OrganizationDomain(org.ID)); err != nil {
			return nil, err
		}
	}
	if err := checkName(b.Name); err != nil {
		return nil, err
	}
	if err := checkSlug(b.Slug); err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, p.internal(ctx, "mint project id", err)
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, p.internal(ctx, "begin project create", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)
	// The organization's project limit (IMM-2849), checked before anything
	// is inserted or provisioned, under an advisory lock on the organization that
	// holds until this transaction ends: a second create in the same
	// organization waits here, then counts with this one's project visible.
	if err := p.checkProjectLimit(ctx, q, org.ID); err != nil {
		return nil, err
	}
	restrict := b.AllowedProviders.Sent && !b.AllowedProviders.Null
	var entries []projectProviderEntry
	if restrict {
		if entries, err = p.checkProjectProviders(ctx, q, org.ID, b.AllowedProviders.Value); err != nil {
			return nil, err
		}
	}
	row, err := q.CreateProject(ctx, sqlc.CreateProjectParams{
		ID:                id,
		Slug:              b.Slug,
		Name:              b.Name,
		CreatedBy:         creator,
		RestrictProviders: restrict,
		OrganizationID:    org.ID,
	})
	if err != nil {
		return nil, p.writeError(ctx, "create project", err)
	}
	// A project a token made is recorded in the organization's audit, in this
	// transaction: no project without its row, no row without its project.
	if t, isToken := TokenFromContext(ctx); isToken {
		if err := auditTokenProject(ctx, q, org.ID, creator, b.Slug, t.Name); err != nil {
			return nil, p.internal(ctx, "write organization audit event", err)
		}
	}
	stored, err := p.storeProviders(ctx, q, id, org.ID, entries)
	if err != nil {
		return nil, err
	}
	project := uuidString(id)
	if p.volumes != nil {
		pctx, cancel := context.WithTimeout(ctx, volumeTimeout)
		err := p.volumes.Provision(pctx, project)
		cancel()
		if err != nil {
			p.log.Warn("provision project volumes failed",
				zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", project), zap.Error(err))
			// Roll back before the cleanup, so the connection, the slug and
			// the providers' FOR SHARE locks are not held through more
			// cluster calls. The deferred Rollback is then a no-op.
			_ = tx.Rollback(context.WithoutCancel(ctx))
			p.removeVolumes(ctx, project)
			return nil, errVolumes()
		}
	}
	if err := tx.Commit(ctx); err != nil {
		if p.volumes != nil {
			p.removeVolumes(ctx, project)
		}
		return nil, p.writeError(ctx, "commit project create", err)
	}
	created := projectFromRows(sqlc.Project(row), stored)
	created.OrganizationSlug = org.Slug
	if _, isToken := TokenFromContext(ctx); isToken {
		// The row records the token's actor; a token is not shown created_by
		// on any route, as the list and the read do not.
		created.CreatedBy = ""
	}
	return &ProjectOutput{Body: created}, nil
}

// errProjectLimit is the answer to a create past the organization's limit
// (IMM-2849): 409, naming the limit and who can change it. Nothing has been
// inserted or provisioned.
func errProjectLimit(slug string, limit int32) error {
	return huma.Error409Conflict(fmt.Sprintf("organization %s is at its limit of %d projects; delete a project, or ask the install Admin to raise the limit", slug, limit))
}

// checkProjectLimit refuses a create when org already holds its limit of
// projects. It takes an advisory lock keyed by the organization
// (LockProjectCreates), reads the limit and counts under it, in the create's own transaction, so two creates
// racing at limit-1 take turns and the second is refused. An organization
// over its limit (the Admin lowered it, or it predates the limit) is refused
// too and nothing is deleted. An organization that is gone is 404.
func (p *ProjectAPI) checkProjectLimit(ctx context.Context, q *sqlc.Queries, org pgtype.UUID) error {
	if err := q.LockProjectCreates(ctx, uuidString(org)); err != nil {
		return p.internal(ctx, "lock project creates", err)
	}
	locked, err := q.ReadOrganizationForProjectCreate(ctx, sqlc.ReadOrganizationForProjectCreateParams{ID: org, DefaultLimit: db.DefaultProjectLimit})
	if errors.Is(err, pgx.ErrNoRows) {
		return errNoSuchOrganization()
	}
	if err != nil {
		return p.internal(ctx, "read organization for project create", err)
	}
	n, err := q.CountOrganizationProjects(ctx, org)
	if err != nil {
		return p.internal(ctx, "count organization projects", err)
	}
	if n >= int64(locked.ProjectLimit) {
		return errProjectLimit(locked.Slug, locked.ProjectLimit)
	}
	return nil
}

// Patch is PATCH /api/v1/projects/{projectID}. It reads, merges and writes in
// one transaction holding the row lock.
func (p *ProjectAPI) Patch(ctx context.Context, in *PatchProjectInput) (*ProjectOutput, error) {
	defer p.listingsChanged()
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	if b.AllowedProviders.Sent {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, huma.Error401Unauthorized("not signed in")
		}
		// The organization the guard resolved from the project's own row.
		scope, _ := AuthScopeFromContext(ctx)
		if err := p.checkProvidersRead(ctx, s.UserID, scope.Organization); err != nil {
			return nil, err
		}
	}
	if b.Name.Null {
		return nil, huma.Error422UnprocessableEntity("name may be left out but not null")
	}
	if b.Name.Sent {
		if err := checkName(b.Name.Value); err != nil {
			return nil, err
		}
	}
	// A new default's upstream model list is read before the transaction,
	// so a slow upstream never holds the project's row lock.
	var listed *listedPrefetch
	if b.Default.Sent && !b.Default.Null {
		// The project's organization scopes which providers the default may
		// name; a project's organization never changes, so reading it
		// outside the transaction is safe.
		pre, err := sqlc.New(p.pool).GetProject(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errNoSuchProject()
		}
		if err != nil {
			return nil, p.internal(ctx, "read project", err)
		}
		if listed, err = p.prefetchListed(ctx, pre.OrganizationID, b.Default.Value.ProviderID); err != nil {
			return nil, err
		}
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, p.internal(ctx, "begin project patch", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)
	row, err := q.GetProjectForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	}
	if err != nil {
		return nil, p.internal(ctx, "read project", err)
	}
	params := sqlc.UpdateProjectParams{
		ID: id, Name: row.Name, RestrictProviders: row.RestrictProviders,
		DefaultProviderID: row.DefaultProviderID, DefaultModel: row.DefaultModel,
	}
	if b.Name.Sent {
		params.Name = b.Name.Value
	}
	var stored []sqlc.ProjectProvider
	// before is the access the project had, which a request that changes
	// allowed_providers but not the default is checked against.
	var before *db.ProjectAccess
	if b.AllowedProviders.Sent {
		var entries []projectProviderEntry
		if !b.AllowedProviders.Null {
			if entries, err = p.checkProjectProviders(ctx, q, row.OrganizationID, b.AllowedProviders.Value); err != nil {
				return nil, err
			}
		}
		if !b.Default.Sent {
			old, err := q.ListProvidersOfProject(ctx, id)
			if err != nil {
				return nil, p.internal(ctx, "read project providers", err)
			}
			access := db.ProjectAccessFromRows(row, old)
			before = &access
		}
		params.RestrictProviders = !b.AllowedProviders.Null
		if err := q.DeleteProvidersOfProject(ctx, id); err != nil {
			return nil, p.internal(ctx, "clear project providers", err)
		}
		if stored, err = p.storeProviders(ctx, q, id, row.OrganizationID, entries); err != nil {
			return nil, err
		}
	} else if stored, err = q.ListProvidersOfProject(ctx, id); err != nil {
		return nil, p.internal(ctx, "read project providers", err)
	}
	if b.Default.Sent {
		params.DefaultProviderID, params.DefaultModel = pgtype.UUID{}, pgtype.Text{}
		if !b.Default.Null {
			provider, err := p.defaultProviderRef(ctx, q, row.OrganizationID, b.Default.Value.ProviderID)
			if err != nil {
				return nil, err
			}
			model := strings.TrimSpace(b.Default.Value.Model)
			if model == "" {
				return nil, huma.Error422UnprocessableEntity("default.model must not be blank")
			}
			params.DefaultProviderID = provider
			params.DefaultModel = pgtype.Text{String: model, Valid: true}
		}
	}
	if b.Default.Sent || b.AllowedProviders.Sent {
		access := db.ProjectAccessFromRows(sqlc.Project{ID: id, RestrictProviders: params.RestrictProviders}, stored)
		if err := p.checkDefault(ctx, q, row.OrganizationID, access, before, params.DefaultProviderID, params.DefaultModel, listed); err != nil {
			return nil, err
		}
	}
	updated, err := q.UpdateProject(ctx, params)
	if err != nil {
		return nil, p.writeError(ctx, "update project", err)
	}
	project, err := p.organizationOf(ctx, q, projectFromRows(updated, stored), updated.OrganizationID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, p.writeError(ctx, "commit project patch", err)
	}
	return &ProjectOutput{Body: project}, nil
}

// Delete is DELETE /api/v1/projects/{projectID}. It answers 204, or 404 for an
// id that is not stored. With volumes, the project's claims are removed
// first, holding no lock; if that fails the row is kept and the answer is
// 503, so a retry finishes the job (Remove is idempotent). The project's
// role bindings are removed after the row, both under the binding lock
// (ProjectBindings.Atomically); if the removal fails it is logged, not
// reported, because the project is already gone and its id will never be
// reused. With a runner the project's running sessions are stopped first
// (ProjectRuns), then the claims are removed, then the folder via the broker;
// a broker that fails keeps the row and answers 503 (409 for a conflict).
func (p *ProjectAPI) Delete(ctx context.Context, in *DeleteProjectInput) (*struct{}, error) {
	defer p.listingsChanged()
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	q := sqlc.New(p.pool)
	if p.volumes != nil || p.files != nil || p.runs != nil || p.accounts != nil {
		if _, err := q.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return nil, errNoSuchProject()
		} else if err != nil {
			return nil, p.internal(ctx, "read project", err)
		}
	}
	// Nothing is deleted under a live pod: the running sessions stop
	// first, then the claims, then the folder. Each step is idempotent and a
	// failure keeps the row and answers an error, so a retry converges.
	deleted := false
	if p.runs != nil {
		// StopProject marks the project as deleting, so nothing launches in
		// it until this delete ends, whatever way it ends.
		defer func() { p.runs.EndProjectDelete(uuidString(id), deleted) }()
		sctx, cancel := context.WithTimeout(ctx, stopTimeout)
		err := p.runs.StopProject(sctx, uuidString(id))
		cancel()
		if err != nil {
			p.log.Warn("stop project sessions failed; project kept",
				zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(id)), zap.Error(err))
			return nil, huma.Error503ServiceUnavailable("the project's running conversations could not be stopped; try again")
		}
	}
	if p.volumes != nil {
		rctx, cancel := context.WithTimeout(ctx, volumeTimeout)
		err := p.volumes.Remove(rctx, uuidString(id))
		cancel()
		if err != nil {
			p.log.Warn("remove project volumes failed; project kept",
				zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(id)), zap.Error(err))
			return nil, errVolumes()
		}
	}
	if p.accounts != nil {
		// After the sessions have stopped, so nothing runs as it; before the
		// row goes, so a failure keeps the project and a retry converges.
		actx, cancel := context.WithTimeout(ctx, volumeTimeout)
		err := p.accounts.RemoveServiceAccount(actx, uuidString(id))
		cancel()
		if err != nil {
			p.log.Warn("remove project service account failed; project kept",
				zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(id)), zap.Error(err))
			return nil, errKubeAccount()
		}
	}
	if p.files != nil {
		fctx, cancel := context.WithTimeout(ctx, filesTimeout)
		err := p.files.Remove(fctx, uuidString(id))
		cancel()
		if err != nil {
			p.log.Warn("remove project files folder failed; project kept",
				zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(id)), zap.Error(err))
			return nil, filesRemoveError(err)
		}
	}
	del := func() error {
		n, err := q.DeleteProject(ctx, id)
		if err != nil {
			return p.internal(ctx, "delete project", err)
		}
		if n == 0 {
			return errNoSuchProject()
		}
		deleted = true
		if p.bindings != nil {
			if err := p.bindings.RemoveProjectBindings(uuidString(id)); err != nil { // canonical, as bindings name it
				p.log.Warn("remove deleted project's bindings failed",
					zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(id)), zap.Error(err))
			}
		}
		return nil
	}
	var derr error
	if p.bindings == nil {
		derr = del()
	} else {
		// Under the binding lock, so a Bind into this project runs wholly
		// before the row and its bindings go (and the sweep removes the new
		// binding) or wholly after (and its re-read of the project revokes it).
		derr = p.bindings.Atomically(del)
	}
	if deleted {
		// The extra claims hold users' data, so they go only once the row is
		// gone: a failed delete keeps the project with its data. A failure
		// here cannot be retried through the API (the project no longer
		// exists), so it is logged for deleting by hand, as a rolled-back
		// create's is.
		removeExtraClaims(ctx, p.log, p.extras, uuidString(id), "remove the extra volumes of a deleted project failed; delete its claims by hand")
	}
	return nil, derr
}

// removeExtraClaims removes a project's extra claims, whatever happens to ctx
// (a cancelled client is one cause of the failures it cleans up after). A
// failure is logged at error level naming the selector; nothing else can be
// done with it. ex nil removes nothing.
func removeExtraClaims(ctx context.Context, log *zap.Logger, ex ProjectExtraVolumes, project, msg string) {
	if ex == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), volumeTimeout)
	defer cancel()
	if err := ex.RemoveExtras(rctx, project); err != nil {
		log.Error(msg, zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", project),
			zap.String("selector", "huddle-go/project="+project), zap.Error(err))
	}
}

// Leave is DELETE /api/v1/projects/{projectID}/bindings/me (IMM-2764): the
// caller removes their own bindings in this project, and nothing else. The
// guard has checked Projects: Read in the project, which every role a
// person is bound to in a project carries except Secrets Manager. It needs
// a session (a project token is 403: it is no person, and holds no binding),
// and db.LeaveProject reads and removes only the caller's bindings in the
// project's own domain, so an organization-level binding, a global one and
// another person's are never touched, in a personal organization or a team
// one. 204 on success; 404 when the caller holds no binding in the project
// itself (an Organization Manager reaches the project by an organization
// binding, which is not this route's to remove). The only Project Manager may
// leave: an organization role still manages the project.
func (p *ProjectAPI) Leave(ctx context.Context, in *LeaveProjectInput) (*struct{}, error) {
	defer p.listingsChanged()
	if _, viaToken := TokenFromContext(ctx); viaToken {
		return nil, huma.Error403Forbidden("a project token cannot leave a project")
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if p.bindings == nil {
		return nil, huma.Error503ServiceUnavailable("role bindings are not available; try again")
	}
	left, err := p.bindings.LeaveProject(s.UserID, uuidString(id))
	if err != nil {
		return nil, p.internal(ctx, "leave project", err)
	}
	if len(left) == 0 {
		return nil, huma.Error404NotFound("you have no binding in this project")
	}
	return nil, nil
}

// checkProvidersRead is the second check on any write of allowed_providers
// (create or PATCH, any value, null included): besides the route's own
// permission the caller needs Providers: Read in the project's organization
// (organization is its domain, "" when the route has none, which leaves only
// the global grant), because choosing a project's providers means knowing
// them. It runs before
// anything reads a provider, so a refused caller learns nothing about which
// provider ids exist. It logs an rbac line like the guard.
func (p *ProjectAPI) checkProvidersRead(ctx context.Context, sub, organization string) error {
	decision := logging.RBACDecision{
		Subject:   sub,
		Domain:    organizationOrGlobal(organization),
		Object:    string(Providers),
		Action:    string(Read),
		Decision:  logging.Deny,
		RequestID: RequestIDFromContext(ctx),
	}
	allowed, err := p.authorizer.Authorize(sub, db.Scope{Project: db.Global, Organization: organization}, string(Providers), string(Read))
	if err != nil {
		p.log.Warn("rbac check failed", zap.String("request_id", decision.RequestID), zap.Error(err))
	}
	if err != nil || !allowed {
		logging.New(p.log).Check(decision)
		return huma.Error403Forbidden(providersReadNeeded)
	}
	decision.Decision = logging.Allow
	logging.New(p.log).Check(decision)
	return nil
}

// providersReadNeeded is the 403 text for a change of allowed_providers by a
// caller without Providers: Read.
const providersReadNeeded = "changing allowed_providers also needs Providers: Read"

// organizationOrGlobal is the domain name to log for an organization scope.
func organizationOrGlobal(organization string) string {
	if organization == "" {
		return db.Global
	}
	return organization
}

// defaultProviderRef is the provider id a default's provider_id names: the
// value as an id when it parses as a uuid, else the id of the provider with
// that name in the project's organization org. A name no provider has is the zero UUID, which checkDefault
// refuses exactly as it refuses an id that names no provider.
func (p *ProjectAPI) defaultProviderRef(ctx context.Context, q *sqlc.Queries, org pgtype.UUID, raw string) (pgtype.UUID, error) {
	raw = strings.TrimSpace(raw)
	if u, err := parseUUID(raw); err == nil {
		return u, nil
	}
	id, err := providerIDByName(ctx, q, org, raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.UUID{}, nil
	}
	if err != nil {
		return pgtype.UUID{}, p.internal(ctx, "read provider", err)
	}
	return id, nil
}

// listedPrefetch is a provider's upstream model list read before a PATCH's
// transaction: models is nil when it could not be listed.
type listedPrefetch struct {
	id     pgtype.UUID
	models []string
}

// prefetchListed reads, outside any transaction, the upstream model list
// of the provider a new default names (by id or name), when that provider
// has no allowed_models of its own and so may need it. It is nil when
// nothing was read: no lister, no such provider, or one with its own list
// (whose upstream is then never asked). It reads every such provider's
// list even where the project narrows it, since the narrowing may change
// in the same PATCH; the list is cached and shared (ListedModels).
func (p *ProjectAPI) prefetchListed(ctx context.Context, org pgtype.UUID, raw string) (*listedPrefetch, error) {
	if p.listModels == nil {
		return nil, nil
	}
	q := sqlc.New(p.pool)
	id, err := p.defaultProviderRef(ctx, q, org, raw)
	if err != nil || !id.Valid {
		return nil, err
	}
	row, err := q.GetProviderForProject(ctx, sqlc.GetProviderForProjectParams{ID: id, OrganizationID: org})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, p.internal(ctx, "read provider", err)
	}
	var own []string
	if row.AllowedModels != nil {
		if err := json.Unmarshal(row.AllowedModels, &own); err != nil || len(own) > 0 {
			return nil, nil
		}
	}
	return &listedPrefetch{id: id, models: p.listModels(ctx, id)}, nil
}

// checkDefault refuses a PATCH that would leave a default the project may
// not use. before is nil when the request sets the default, which is then
// checked against access (defaultUsable). Otherwise the request changes
// only allowed_providers, from before to access, and is refused only when
// it is what leaves the default unusable (defaultStranded). With no
// provider id there are two cases. When setting, provider_id named no
// provider (defaultProviderRef), and that is refused. When not, the stored
// default's provider has been deleted; that state is the provider delete's,
// a change to allowed_providers cannot make it worse, and only a new
// default or a null clears it, so it is let through. The default's provider
// is read FOR SHARE, as checkProjectProviders reads the listed ones.
//
// listed is the new default's provider's upstream list, read before the
// transaction (prefetchListed). Should the provider the transaction reads
// need that list and it was read for another provider, or not read at all
// (the name now names another provider, or its allowed_models were
// cleared, in between), the PATCH is refused with a 409 rather than asking
// the upstream under the row lock. A change of the provider's base_url or
// credential in that window is not detected, the same window as the
// listed-models cache.
func (p *ProjectAPI) checkDefault(ctx context.Context, q *sqlc.Queries, org pgtype.UUID, access db.ProjectAccess, before *db.ProjectAccess, providerID pgtype.UUID, model pgtype.Text, listed *listedPrefetch) error {
	if !model.Valid {
		return nil
	}
	if !providerID.Valid {
		if before == nil {
			return errDefaultProvider()
		}
		return nil
	}
	rows, err := q.GetProvidersForShare(ctx, sqlc.GetProvidersForShareParams{Ids: []pgtype.UUID{providerID}, OrganizationID: org})
	if err != nil {
		return p.internal(ctx, "read providers", err)
	}
	var provider *sqlc.Provider
	if len(rows) == 1 {
		provider = &rows[0]
	}
	if before == nil {
		if err := defaultUsable(access, provider, model.String); err != nil {
			return err
		}
		// A new default picks a model, so where nothing else limits it it
		// must be one the upstream lists. A change of allowed_providers
		// alone picks none and does not ask.
		var list func(context.Context, pgtype.UUID) []string
		changed := false
		if p.listModels != nil {
			list = func(_ context.Context, id pgtype.UUID) []string {
				if listed != nil && listed.id == id {
					return listed.models
				}
				changed = true
				return nil
			}
		}
		if err := checkListedModel(ctx, list, access, *provider, model.String); err != nil {
			if changed {
				return huma.Error409Conflict("the default's provider was renamed, or its allowed_models changed, while the default was being set; try again")
			}
			if isRefusedChoice(err) {
				return huma.Error422UnprocessableEntity("default.model " + model.String + " is not one the provider lists")
			}
			return err
		}
		return nil
	}
	return defaultStranded(*before, access, provider, model.String)
}

// defaultUsable answers nil when a project with access may use provider
// (nil: it does not exist) and model as its default, and otherwise the 422
// to give. A provider that does not exist and one outside allowed_providers
// get the same answer (errDefaultProvider), as session create gives
// for each (errNoSuchProvider), so a caller cannot tell them apart; only a
// provider the project may use reaches the model check.
func defaultUsable(access db.ProjectAccess, provider *sqlc.Provider, model string) error {
	if provider == nil || !(access.AllProviders || accessLists(access, uuidString(provider.ID))) {
		return errDefaultProvider()
	}
	if !db.ProjectModelAllowed(access, *provider, model) {
		return huma.Error422UnprocessableEntity("default.model " + model + " is not allowed on that provider for this project")
	}
	return nil
}

// defaultStranded answers errDefaultLeftOut when a change of the project's
// access from before to after is what leaves its default unusable: usable
// under before and not under after. A default already unusable under
// before (its provider's own allowed_models narrowed since, say) is not
// this request's doing, so a widening, or a change that leaves it as it
// was, goes through.
func defaultStranded(before, after db.ProjectAccess, provider *sqlc.Provider, model string) error {
	if defaultUsable(before, provider, model) == nil && defaultUsable(after, provider, model) != nil {
		return errDefaultLeftOut()
	}
	return nil
}

// accessLists reports whether access lists provider id.
func accessLists(access db.ProjectAccess, id string) bool {
	for _, a := range access.Providers {
		if a.ProviderID == id {
			return true
		}
	}
	return false
}

func errDefaultProvider() error {
	return huma.Error422UnprocessableEntity("default.provider_id names no provider this project may use")
}

func errDefaultLeftOut() error {
	return huma.Error422UnprocessableEntity("allowed_providers would no longer allow the project's default provider and model; change or clear default in the same request")
}

// projectProviderEntry is one validated allowed_providers entry; models nil
// means every model the provider allows.
type projectProviderEntry struct {
	providerID pgtype.UUID
	models     []string
}

// checkProjectProviders validates an allowed_providers list: at most
// MaxProjectProviders, no provider twice, every provider existing, and each
// listed model trimmed, de-duplicated and allowed by that provider
// (db.ProviderModelAllowed: in its allowed_models, or anything when that
// list is empty), so a project can only narrow what a provider allows. The providers are read FOR SHARE, so neither a
// delete nor a PATCH of their allowed_models can land before the caller's
// transaction commits.
func (p *ProjectAPI) checkProjectProviders(ctx context.Context, q *sqlc.Queries, org pgtype.UUID, in []ProjectProviderInput) ([]projectProviderEntry, error) {
	if len(in) > MaxProjectProviders {
		return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("allowed_providers may list at most %d providers", MaxProjectProviders))
	}
	entries := make([]projectProviderEntry, 0, len(in))
	ids := make([]pgtype.UUID, 0, len(in))
	seen := make(map[pgtype.UUID]bool, len(in))
	for _, e := range in {
		var id pgtype.UUID
		if err := id.Scan(e.ProviderID); err != nil || !id.Valid {
			return nil, huma.Error422UnprocessableEntity("allowed_providers has a provider_id that is not a uuid")
		}
		if seen[id] {
			return nil, huma.Error422UnprocessableEntity("allowed_providers lists provider " + uuidString(id) + " more than once")
		}
		seen[id] = true
		entry := projectProviderEntry{providerID: id}
		if e.Models != nil {
			models, err := checkAllowedModels(*e.Models)
			if err != nil {
				return nil, err
			}
			if len(models) == 0 {
				return nil, huma.Error422UnprocessableEntity("allowed_providers has an empty models list for provider " +
					uuidString(id) + "; send null for every model the provider allows, or leave the provider out")
			}
			entry.models = models
		}
		entries = append(entries, entry)
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return entries, nil
	}
	rows, err := q.GetProvidersForShare(ctx, sqlc.GetProvidersForShareParams{Ids: ids, OrganizationID: org})
	if err != nil {
		return nil, p.internal(ctx, "read providers", err)
	}
	byID := make(map[pgtype.UUID]sqlc.Provider, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	for _, e := range entries {
		provider, ok := byID[e.providerID]
		if !ok {
			return nil, p.missingProviderEntry(ctx, q, e.providerID)
		}
		for _, m := range e.models {
			if !db.ProviderModelAllowed(provider, m) {
				return nil, errProviderEntry(e.providerID)
			}
		}
	}
	return entries, nil
}

// storeProviders writes a project's validated entries and returns them as
// stored rows.
func (p *ProjectAPI) storeProviders(ctx context.Context, q *sqlc.Queries, project, org pgtype.UUID, entries []projectProviderEntry) ([]sqlc.ProjectProvider, error) {
	out := make([]sqlc.ProjectProvider, 0, len(entries))
	for _, e := range entries {
		var models []byte
		if e.models != nil {
			enc, err := json.Marshal(e.models)
			if err != nil {
				return nil, p.internal(ctx, "encode project models", err)
			}
			models = enc
		}
		row := sqlc.AddProjectProviderParams{ProjectID: project, ProviderID: e.providerID, Models: models, OrganizationID: org}
		if err := q.AddProjectProvider(ctx, row); err != nil {
			return nil, p.writeError(ctx, "add project provider", err)
		}
		out = append(out, sqlc.ProjectProvider{ProjectID: row.ProjectID, ProviderID: row.ProviderID, Models: row.Models, OrganizationID: org})
	}
	return out, nil
}

// projectFromRows renders a project and its provider rows (rows of other
// projects are skipped), through db.ProjectAccessFromRows so the API shows
// exactly what db.ProjectModelAllowed decides from.
func projectFromRows(r sqlc.Project, providers []sqlc.ProjectProvider) Project {
	out := Project{
		ID:             uuidString(r.ID),
		Slug:           r.Slug,
		Name:           r.Name,
		OrganizationID: uuidString(r.OrganizationID),
		CreatedBy:      r.CreatedBy,
		CreatedAt:      r.CreatedAt.Time,
		UpdatedAt:      r.UpdatedAt.Time,
	}
	if r.DefaultModel.Valid {
		d := &ProjectDefault{Model: r.DefaultModel.String}
		if r.DefaultProviderID.Valid {
			pid := uuidString(r.DefaultProviderID)
			d.ProviderID = &pid
		}
		out.Default = d
	}
	access := db.ProjectAccessFromRows(r, providers)
	if access.AllProviders {
		return out
	}
	list := make([]ProjectProvider, 0, len(access.Providers))
	for _, a := range access.Providers {
		entry := ProjectProvider{ProviderID: a.ProviderID}
		if !a.AllModels {
			models := a.Models
			if models == nil {
				models = []string{}
			}
			entry.Models = &models
		}
		list = append(list, entry)
	}
	out.AllowedProviders = &list
	return out
}

// missingProviderEntry is the 422 for an allowed_providers entry whose
// provider the project's organization has no row for. When the provider
// exists in another organization the answer says so (IMM-2239, from the
// review of IMM-2238), instead of the generic "does not exist" that the
// composite-key violation would otherwise suggest. A failed read of the other
// organization's row is not worth a 500 here: the generic answer stands.
func (p *ProjectAPI) missingProviderEntry(ctx context.Context, q *sqlc.Queries, id pgtype.UUID) error {
	if _, err := q.GetProviderByIDInternal(ctx, id); err == nil {
		return errProviderOtherOrganization(id)
	}
	return errProviderEntry(id)
}

// errProviderOtherOrganization refuses an allowed_providers entry whose
// provider belongs to another organization than the project.
func errProviderOtherOrganization(id pgtype.UUID) error {
	return huma.Error422UnprocessableEntity("allowed_providers entry for provider " + uuidString(id) +
		" is not valid: the provider belongs to another organization than the project")
}

// errProviderEntry refuses one allowed_providers entry. It names only the
// provider id the caller sent, never the provider's name, and gives the same
// text whether the provider is missing or does not allow a listed model, so
// it reveals nothing the caller did not send.
func errProviderEntry(id pgtype.UUID) error {
	return huma.Error422UnprocessableEntity("allowed_providers entry for provider " + uuidString(id) +
		" is not valid: the provider does not exist, or it does not allow every listed model")
}

func errNoSuchProject() error { return huma.Error404NotFound("no such project") }

func errNoSuchOrganization() error { return huma.Error404NotFound("no such organization") }

func errVolumes() error {
	return huma.Error503ServiceUnavailable("the project's storage could not be changed; try again")
}

func errFiles() error {
	return huma.Error503ServiceUnavailable("the project's files could not be changed; try again")
}

// filesRemoveError is the answer to a failed folder removal. A 409 from the
// broker means the export holds something at the folder's name that is not a
// directory (a symlink or a file): a retry will not change that, so it is a
// clear 409 naming the conflict, not a retryable 503. Anything else is a 503.
func filesRemoveError(err error) error {
	if errors.Is(err, brokerclient.ErrConflict) {
		return huma.Error409Conflict("the project's files folder cannot be removed: the files export holds something other than a directory at its name; it needs clearing by hand")
	}
	return errFiles()
}

// removeVolumes undoes a create's Provision. It runs even if the request
// was cancelled, since a cancelled client is one cause of the failure it
// cleans up after. A failure is logged at error level, naming the claims
// left behind: their project row is gone and its id is never reused, so
// they hold no data anyone can reach, but they still need deleting by hand.
func (p *ProjectAPI) removeVolumes(ctx context.Context, project string) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), volumeTimeout)
	defer cancel()
	if err := p.volumes.Remove(rctx, project); err != nil {
		p.log.Error("remove volumes of a project that was not created failed; delete its claims by hand",
			zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", project),
			zap.String("selector", "huddle-go/project="+project), zap.Error(err))
	}
	removeExtraClaims(ctx, p.log, p.extras, project, "remove the extra volumes of a project that was not created failed; delete its claims by hand")
}

// checkSlug refuses a slug that would parse as a project id. A path names a
// project by id or slug, and a value that parses as a uuid is always taken
// as an id (guard.projectRef), so a project with such a slug could never be
// reached by it. The pattern alone allows some: a lowercase uuid may start
// with a letter. It also refuses a reserved slug (checkReservedSlug).
func checkSlug(slug string) error {
	if projectDomain(slug) != db.Global {
		return huma.Error422UnprocessableEntity("slug may not have the shape of a project id")
	}
	return checkReservedSlug(slug)
}

func parseProjectID(s string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(s); err != nil || !u.Valid {
		return u, errNoSuchProject()
	}
	return u, nil
}

// internal logs err and returns a generic 500.
func (p *ProjectAPI) internal(ctx context.Context, what string, err error) error {
	p.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the project store failed; try again")
}

// providerForeignKeys are the foreign keys from a project write to
// providers, by the names migration 000028 (IMM-2238) chose for them: the
// composite keys on project_providers (provider_id, provider_organization_id)
// and on projects (default_provider_id, provider_organization_id). Migration
// 000037 (IMM-2725) moved both keys from the project's organization to the
// provider's, which a CHECK holds to the project's own or the install's, and
// kept the names so this map still matches them. A violation of one is a
// provider deleted under the write. Any other foreign key, such as
// projects.organization_id (000015) or project_providers_project_org_fkey
// (a project deleted under the write), is not, and is internal: a create
// reads its organization first, so only a delete racing it reaches that.
// A provider of another organization never reaches these keys: the reads
// are scoped by the project's organization (IMM-2239), so it is refused
// earlier, as errProviderOtherOrganization.
var providerForeignKeys = map[string]bool{
	"project_providers_provider_org_fkey": true,
	"projects_default_provider_org_fkey":  true,
}

// providerOrganizationChecks are the CHECKs migration 000037 (IMM-2725) put
// on provider_organization_id: the project's own organization or the
// install's. No project write sets that column yet (a BEFORE INSERT trigger
// fills in the project's organization), so a violation is a programming
// error, internal, and not the "slug or name is not valid" every other CHECK
// on a project write means.
var providerOrganizationChecks = map[string]bool{
	"project_providers_provider_organization": true,
	"projects_provider_organization":          true,
}

// writeError maps a unique-slug violation to 409, a slug or name the CHECK
// constraints refuse to 422, a provider deleted under the write to 422, and
// anything else to internal.
func (p *ProjectAPI) writeError(ctx context.Context, what string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "slug"):
			return huma.Error409Conflict("a project with that slug already exists")
		case pgErr.Code == "23514" && providerOrganizationChecks[pgErr.ConstraintName]:
			return p.internal(ctx, what, err)
		case pgErr.Code == "23514":
			return huma.Error422UnprocessableEntity("slug or name is not valid")
		case pgErr.Code == "23503" && providerForeignKeys[pgErr.ConstraintName]:
			return huma.Error422UnprocessableEntity("allowed_providers names a provider that does not exist")
		}
	}
	return p.internal(ctx, what, err)
}

// WithListingWake sets what wakes the listing streams after a write that changes what a list shows (IMM-2831).
func (p *ProjectAPI) WithListingWake(wake func()) *ProjectAPI {
	p.listings = wake
	return p
}

// listingsChanged wakes the listing streams, all of them: the readers of a renamed or deleted project or
// organization, and anyone whose access a grant changed, are not known here.
func (p *ProjectAPI) listingsChanged() {
	if p.listings != nil {
		p.listings()
	}
}

// auditTokenProject writes the organization audit row for a project an
// organization token created (IMM-2839, owner decision 2026-11-27): kind
// project, action create, actor the token's actor, subject
// `<slug> (by token <name>)`. A person's create is not audited.
func auditTokenProject(ctx context.Context, sink organizationAuditSink, org pgtype.UUID, actor, slug, token string) error {
	id, err := newUUID()
	if err != nil {
		return err
	}
	return sink.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: org, Actor: actor,
		Kind: "project", Action: "create", Subject: slug + " (by token " + token + ")"})
}
