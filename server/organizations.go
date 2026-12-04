package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The organizations API (IMM-2184): organizations, and the role bindings
// made in an organization and its projects. Paths are flat
// (/api/v1/orgs/...), and an organization is named by its id or its slug.

// Organization is an organization as the API shows it.
type Organization struct {
	ID   string `json:"id" format:"uuid" doc:"Organization id. Generated, never chosen; it names the organization's RBAC domain (org: and the id)."`
	Slug string `json:"slug" doc:"DNS label, unique across the instance, fixed at creation."`
	Name string `json:"name" doc:"Display name."`
	// CreatedBy is blanked, and so left out, in GET /api/v1/orgs for a
	// caller without Organizations: Read in the organization (List).
	CreatedBy string    `json:"created_by,omitempty" doc:"The Google account id (sub) of whoever created the organization, or system for the default organization. Left out of GET /api/v1/orgs for a caller without Organizations: Read in the organization, who sees it only because it can read a project there; always sent for a personal organization (personal: true), whose owner a project member's switcher names."`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Personal is set from personal_owner, so the UI never infers it from
	// the name (docs/personal-organization.md).
	Personal bool `json:"personal" required:"false" doc:"True for a user's personal organization, which is that user's alone: the UI labels it Personal whatever its name.  Always sent; optional in the schema so existing clients and fixtures keep compiling."`
}

// OrganizationStore is the organizations API's storage (db.OrganizationStore
// over the pool in production).
type OrganizationStore interface {
	ListOrganizations(ctx context.Context) ([]sqlc.Organization, error)
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	UpdateOrganization(ctx context.Context, arg sqlc.UpdateOrganizationParams) (sqlc.Organization, error)
	CreateOrganizationWithOwner(ctx context.Context, arg sqlc.CreateOrganizationParams, owner string) (sqlc.Organization, error)
	DeleteOrganizationWithBindings(ctx context.Context, id pgtype.UUID) (int64, error)
	ListProjects(ctx context.Context) ([]sqlc.Project, error)
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	GetProjectIDBySlug(ctx context.Context, arg sqlc.GetProjectIDBySlugParams) (pgtype.UUID, error)
}

// OrganizationBindings lists, writes and removes the role bindings of an
// organization and its projects, and drops a deleted organization's.
// CasbinAuthorizer implements it with db.BindingsIn, db.Bind, db.Unbind,
// db.RemoveOrganizationBindings and db.Revoke, and Atomically with the
// enforcer's binding lock (db.Enforcer.Atomically).
type OrganizationBindings interface {
	BindingsIn(domains []string) ([]db.DomainBinding, error)
	Bind(granter string, scope db.Scope, grantee, role string) (bool, error)
	Unbind(remover string, scope db.Scope, grantee, role string) (bool, error)
	RemoveOrganizationBindings(org string) error
	Revoke(grantee, role, domain string) error
	// HasBinding reports whether sub holds a binding someone granted, anywhere
	// but a personal organization (db.HasInvitedBinding): the invite-only
	// gate on creating an organization and on ensuring a personal one.
	HasBinding(sub string) (bool, error)
	// Reload reloads the in-memory bindings from the store, after a binding
	// was committed with another row (db.ReloadBindings).
	Reload() error
	// AddInMemory adds a binding already committed to the store to the
	// in-memory policy only (db.AddBindingInMemory), for when Reload fails.
	AddInMemory(grantee, role, domain string) error
	// Atomically runs fn so that no other compound binding change runs
	// meanwhile: Bind with its re-read and revoke, Unbind, and Delete with
	// its removal of the organization's bindings never interleave.
	Atomically(fn func() error) error
}

// BindingsIn implements OrganizationBindings with db.BindingsIn.
func (a CasbinAuthorizer) BindingsIn(domains []string) ([]db.DomainBinding, error) {
	return db.BindingsIn(a.Enforcer, domains)
}

// Bind implements OrganizationBindings with db.Bind.
func (a CasbinAuthorizer) Bind(granter string, scope db.Scope, grantee, role string) (bool, error) {
	return db.Bind(a.Enforcer, granter, scope, grantee, role)
}

// Unbind implements OrganizationBindings with db.Unbind.
func (a CasbinAuthorizer) Unbind(remover string, scope db.Scope, grantee, role string) (bool, error) {
	return db.Unbind(a.Enforcer, remover, scope, grantee, role)
}

// RemoveOrganizationBindings implements OrganizationBindings with
// db.RemoveOrganizationBindings.
func (a CasbinAuthorizer) RemoveOrganizationBindings(org string) error {
	return db.RemoveOrganizationBindings(a.Enforcer, org)
}

// Revoke implements OrganizationBindings with db.Revoke.
func (a CasbinAuthorizer) Revoke(grantee, role, domain string) error {
	return db.Revoke(a.Enforcer, grantee, role, domain)
}

// HasBinding implements OrganizationBindings with HasInvitedBinding.
func (a CasbinAuthorizer) HasBinding(sub string) (bool, error) {
	return a.HasInvitedBinding(sub)
}

// Reload implements OrganizationBindings with db.ReloadBindings.
func (a CasbinAuthorizer) Reload() error {
	return db.ReloadBindings(a.Enforcer)
}

// AddInMemory implements OrganizationBindings with db.AddBindingInMemory.
func (a CasbinAuthorizer) AddInMemory(grantee, role, domain string) error {
	return db.AddBindingInMemory(a.Enforcer, grantee, role, domain)
}

// Atomically implements OrganizationBindings with db.Enforcer.Atomically.
func (a CasbinAuthorizer) Atomically(fn func() error) error {
	return a.Enforcer.Atomically(fn)
}

// OrganizationAPI serves the organizations API. authorizer filters the
// list; bindings holds the role bindings.
type OrganizationAPI struct {
	// listings wakes every listing stream (WithListingWake): a rename, a delete or a grant changes what lists show (IMM-2831).
	listings   func()
	store      OrganizationStore
	authorizer Authorizer
	bindings   OrganizationBindings
	log        *zap.Logger
	// signup is the sign-up switch: settings.SignupOpen, or anything else for
	// invite-only, the fail-closed reading (WithSignup).
	signup string
	// projects deletes a project through the project delete path, for the
	// Admin's cascade delete (WithProjectDeleter); nil refuses cascade.
	projects ProjectDeleter
	// personalStore and volumes serve the ensure route (personalorganization.go).
	personalStore PersonalOrganizations
	volumes       ProjectVolumes
	extras        ProjectExtraVolumes
}

// ProjectDeleter is the project delete path (ProjectAPI.Delete): the
// project's volume claims, its row and its role bindings.
type ProjectDeleter interface {
	Delete(ctx context.Context, in *DeleteProjectInput) (*struct{}, error)
}

// WithProjectDeleter sets what the Admin's cascade delete (DELETE
// /api/v1/orgs/{orgID}?cascade=true) removes each project with.
func (o *OrganizationAPI) WithProjectDeleter(p ProjectDeleter) *OrganizationAPI {
	o.projects = p
	return o
}

// WithSignup sets the sign-up switch: settings.SignupOpen lets a signed-in
// user with no binding create an organization; any other value reads as
// invite-only, which requires a binding somewhere.
func (o *OrganizationAPI) WithSignup(mode string) *OrganizationAPI {
	o.signup = mode
	return o
}

// NewOrganizationAPI returns the organization handlers. Every argument is
// used only when a handler runs, so the OpenAPI command passes nil.
func NewOrganizationAPI(store OrganizationStore, authorizer Authorizer, bindings OrganizationBindings, log *zap.Logger) *OrganizationAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &OrganizationAPI{store: store, authorizer: authorizer, bindings: bindings, log: log}
}

// ListOrganizationsOutput is the response of GET /api/v1/orgs.
type ListOrganizationsOutput struct {
	Body struct {
		Organizations []Organization `json:"organizations" nullable:"false" doc:"The organizations the caller is bound in, sorted by slug, except that the caller's own personal organization comes first: those it holds Projects: Read, Providers: Read or Organizations: Read in (the global Admin holds the last, so it lists every organization), and those it can read a project of."`
	}
}

// OrganizationOutput is a response carrying one organization.
type OrganizationOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   Organization
}

// DeleteOrganizationInput is the request of DELETE /api/v1/orgs/{orgID}.
type DeleteOrganizationInput struct {
	OrganizationRef
	Cascade bool `query:"cascade" required:"false" doc:"Delete every project of the organization first, each through the project delete path, then the organization. Only the global Admin may ask (403 for anyone else, an Owner included, whether or not the organization has projects). Without it an organization that still has a project is refused with 409."`
}

// OrganizationRef is the {orgID} of an organization route.
type OrganizationRef struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// CreateOrganizationInput is the request of POST /api/v1/orgs.
type CreateOrganizationInput struct {
	Body struct {
		// The slug pattern is the organizations table's CHECK.
		Slug string `json:"slug" minLength:"1" maxLength:"40" pattern:"^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$" doc:"DNS label, unique across the instance: lowercase letters, digits and hyphens, starting with a letter and not ending with a hyphen. Not global, not shaped like an id and not starting with u- (the personal organizations' prefix). Fixed once created."`
		Name string `json:"name" minLength:"1" maxLength:"100" doc:"Display name."`
	}
}

// PatchOrganizationInput is the request of PATCH /api/v1/orgs/{orgID}. The
// slug cannot change.
type PatchOrganizationInput struct {
	OrganizationRef
	Body struct {
		Name Omittable[string] `json:"name,omitempty" required:"false" minLength:"1" maxLength:"100" doc:"Omit to keep. Not null."`
	}
}

// RoleBinding is one role binding in an organization or one of its
// projects.
type RoleBinding struct {
	Subject string `json:"subject" doc:"The bound user's Google account id (sub)."`
	Role    string `json:"role" doc:"The role, as docs/roles.md names it."`
	// ProjectID is nil for a binding in the organization itself.
	ProjectID *string `json:"project_id" format:"uuid" doc:"The project the binding is made in, or null for one in the organization itself, which applies in every project of it."`
}

// ListRoleBindingsOutput is the response of GET .../bindings.
type ListRoleBindingsOutput struct {
	Body struct {
		Bindings []RoleBinding `json:"bindings" nullable:"false" doc:"Every binding in the organization and in its projects, sorted by project (the organization's own first), then subject, then role. Global bindings, which apply here too, are not listed."`
	}
}

// RoleBindingOutput is a response carrying one binding.
type RoleBindingOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   RoleBinding
}

// BindInput is the request of POST .../bindings.
type BindInput struct {
	OrganizationRef
	Body struct {
		Subject string `json:"subject" minLength:"1" maxLength:"255" doc:"The user to bind: their Google account id (sub). Not a role name and not a project token."`
		Role    string `json:"role" minLength:"1" maxLength:"100" doc:"The role. The caller must hold RoleBindings: Create and every permission the role grants where the binding is made, and the role's scope must allow that place: an organization role only in the organization, Admin, the only global role, never here, and no other role is ever bound globally."`
		Project string `json:"project,omitempty" required:"false" maxLength:"100" doc:"Bind in this project of the organization, by id or slug. Left out, the binding is made in the organization and applies in every project of it."`
	}
}

// UnbindInput is the request of DELETE .../bindings.
type UnbindInput struct {
	OrganizationRef
	Subject string `query:"subject" required:"true" minLength:"1" maxLength:"255" doc:"The bound user's Google account id (sub)."`
	Role    string `query:"role" required:"true" minLength:"1" maxLength:"100" doc:"The role of the binding to remove."`
	Project string `query:"project" required:"false" maxLength:"100" doc:"The project of the organization the binding is in, by id or slug. Left out, the binding in the organization itself."`
}

// List is GET /api/v1/orgs. Its route needs only a signed-in user; the
// list holds the organizations the caller is bound in, by the permission
// every role grants: Projects: Read, or Providers: Read (a Provider Manager,
// IMM-2242), or Organizations: Read (the global Admin, which lists every
// organization and reads no project in it, IMM-2254), in the organization
// (the Admin's global binding counts) or in one of its projects. An
// authorizer error hides that organization. created_by is shown only to a
// caller holding Organizations: Read in the organization: a project reader
// learns the organization exists, not who made it. A personal organization
// is the exception (IMM-2737): its owner is always shown.
func (o *OrganizationAPI) List(ctx context.Context, _ *struct{}) (*ListOrganizationsOutput, error) {
	if t, ok := TokenFromContext(ctx); ok {
		return o.listForToken(ctx, t)
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	orgs, err := o.store.ListOrganizations(ctx)
	if err != nil {
		return nil, o.internal(ctx, "list organizations", err)
	}
	projects, err := o.store.ListProjects(ctx)
	if err != nil {
		return nil, o.internal(ctx, "list projects", err)
	}
	out := &ListOrganizationsOutput{}
	out.Body.Organizations = []Organization{}
	for _, org := range orgs {
		if !o.visible(ctx, s.UserID, org, projects) {
			continue
		}
		shown := organizationFromRow(org)
		// A personal organization's owner stays shown to whoever sees it: a project member's switcher names it
		// "<owner>'s projects" (IMM-2737), and the owner invited them, so nothing is learned that the invitation
		// did not already say.
		if !shown.Personal && !o.can(ctx, s.UserID, db.Scope{Organization: db.OrganizationDomain(org.ID)}, Organizations, Read) {
			shown.CreatedBy = ""
		}
		out.Body.Organizations = append(out.Body.Organizations, shown)
	}
	personalFirst(out.Body.Organizations, s.UserID, orgs)
	return out, nil
}

// listForToken is List for an organization token (IMM-2841): its own
// organization and no other, with created_by left out, as a token is not
// shown a person's account id. The guard lets only an organization token
// here; any other scope, which it never admits, gets an empty list.
func (o *OrganizationAPI) listForToken(ctx context.Context, t *Token) (*ListOrganizationsOutput, error) {
	out := &ListOrganizationsOutput{}
	out.Body.Organizations = []Organization{}
	if t.Scope != db.TokenScopeOrganization {
		return out, nil
	}
	id, err := parseUUID(t.OrganizationID)
	if err != nil {
		return out, nil
	}
	org, err := o.store.GetOrganization(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, o.internal(ctx, "read organization", err)
	}
	shown := organizationFromRow(org)
	shown.CreatedBy = ""
	out.Body.Organizations = append(out.Body.Organizations, shown)
	return out, nil
}

// visible reports whether sub is bound in org (see List).
func (o *OrganizationAPI) visible(ctx context.Context, sub string, org sqlc.Organization, projects []sqlc.Project) bool {
	domain := db.OrganizationDomain(org.ID)
	// Providers: Read too, so a Provider Manager finds the organization whose
	// providers it manages (IMM-2242); nothing else of it becomes readable.
	// Organizations: Read too, so the global Admin lists every organization
	// to operate on it (IMM-2254): that is the organization's metadata only.
	if o.can(ctx, sub, db.Scope{Organization: domain}, Projects, Read) || o.can(ctx, sub, db.Scope{Organization: domain}, Providers, Read) ||
		o.can(ctx, sub, db.Scope{Organization: domain}, Organizations, Read) {
		return true
	}
	for _, p := range projects {
		if p.OrganizationID == org.ID && o.can(ctx, sub, db.Scope{Project: uuidString(p.ID), Organization: domain}, Projects, Read) {
			return true
		}
	}
	return false
}

// can reports whether sub holds resource: verb in scope; an error is no.
func (o *OrganizationAPI) can(ctx context.Context, sub string, scope db.Scope, resource Resource, verb Verb) bool {
	ok, err := o.authorizer.Authorize(sub, scope, string(resource), string(verb))
	if err != nil {
		o.log.Warn("rbac check failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("organization", scope.Organization), zap.Error(err))
		return false
	}
	return ok
}

// Get is GET /api/v1/orgs/{orgID}.
func (o *OrganizationAPI) Get(ctx context.Context, in *OrganizationRef) (*OrganizationOutput, error) {
	org, err := o.organization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return &OrganizationOutput{Body: organizationFromRow(org)}, nil
}

// Create is POST /api/v1/orgs. The creator's Google sub is recorded, and
// the creator becomes the organization's Owner, in the same transaction as
// the create (db.OrganizationStore.CreateOrganizationWithOwner). Any
// signed-in user may create one in open mode; in invite-only mode the
// caller must also hold a binding somewhere, so a user whose last binding
// was removed while their session lived cannot make themselves an Owner. It
// does not go through CanGrant: the creator holds nothing in the new
// organization, and that is the point.
func (o *OrganizationAPI) Create(ctx context.Context, in *CreateOrganizationInput) (*OrganizationOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	if err := o.requireSignupBinding(ctx, s.UserID, "creating an organization needs an invitation to one"); err != nil {
		return nil, err
	}
	if err := checkName(in.Body.Name); err != nil {
		return nil, err
	}
	// The guard takes an {orgID} that parses as a uuid as an id, so an
	// organization with such a slug could never be reached by it.
	if projectDomain(in.Body.Slug) != db.Global {
		return nil, huma.Error422UnprocessableEntity("slug may not have the shape of an organization id")
	}
	// With several organizations a project is at /{org}/{project}/... in the UI.
	if err := checkReservedSlug(in.Body.Slug); err != nil {
		return nil, err
	}
	// The install organization's slug is refused for everyone, whether or not
	// the row exists yet, so a 409 never tells a user it does (IMM-2726).
	if in.Body.Slug == db.InstallOrganizationSlug {
		return nil, huma.Error422UnprocessableEntity("slug \"" + in.Body.Slug + "\" is reserved")
	}
	// The u- prefix is the personal organizations' (db.PersonalOrganizationSlugPrefix):
	// the UI and the bare-slug rule recognise a personal organization by it
	// (IMM-2736), so no ordinary organization may take it.
	if strings.HasPrefix(in.Body.Slug, db.PersonalOrganizationSlugPrefix) {
		return nil, huma.Error422UnprocessableEntity("slug \"" + in.Body.Slug + "\" is reserved: the \"" + db.PersonalOrganizationSlugPrefix + "\" prefix belongs to personal organizations")
	}
	id, err := newUUID()
	if err != nil {
		return nil, o.internal(ctx, "mint organization id", err)
	}
	var row sqlc.Organization
	// The binding lock keeps the create and the reload from interleaving
	// with a delete or another binding change.
	err = o.bindings.Atomically(func() error {
		var err error
		row, err = o.store.CreateOrganizationWithOwner(ctx, sqlc.CreateOrganizationParams{ID: id, Slug: in.Body.Slug, Name: in.Body.Name, CreatedBy: s.UserID}, s.UserID)
		if err != nil {
			return o.writeError(ctx, "create organization", err)
		}
		// The organization and its Owner row are committed. Load the row into
		// the enforcer: reload once more on failure, then add it to the
		// in-memory policy directly, so the creator is never left without a
		// binding the store already holds (a retry would be a slug 409).
		if err := o.bindings.Reload(); err != nil {
			o.log.Warn("reload after create failed; retrying", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
			if err := o.bindings.Reload(); err != nil {
				if err := o.bindings.AddInMemory(s.UserID, db.OrganizationOwnerRole, db.OrganizationDomain(row.ID)); err != nil {
					return o.internal(ctx, "load the creator's Owner binding", err)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &OrganizationOutput{Body: organizationFromRow(row)}, nil
}

// Patch is PATCH /api/v1/orgs/{orgID}: the name only, which is also all a
// personal organization allows (its slug and owner are not in the body, so
// there is nothing further to refuse there).
func (o *OrganizationAPI) Patch(ctx context.Context, in *PatchOrganizationInput) (*OrganizationOutput, error) {
	defer o.listingsChanged()
	if in.Body.Name.Null {
		return nil, huma.Error422UnprocessableEntity("name may be left out but not null")
	}
	org, err := o.organization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	if !in.Body.Name.Sent {
		return &OrganizationOutput{Body: organizationFromRow(org)}, nil
	}
	if err := checkName(in.Body.Name.Value); err != nil {
		return nil, err
	}
	row, err := o.store.UpdateOrganization(ctx, sqlc.UpdateOrganizationParams{ID: org.ID, Name: in.Body.Name.Value})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchOrganization()
	}
	if err != nil {
		return nil, o.writeError(ctx, "update organization", err)
	}
	return &OrganizationOutput{Body: organizationFromRow(row)}, nil
}

// Delete is DELETE /api/v1/orgs/{orgID}. It answers 204, 404 for an
// organization that does not exist, and 409 while the organization still
// has a project (the projects reference is ON DELETE RESTRICT, SQLSTATE
// 23001). The default organization is an ordinary one and may be deleted
// once empty (IMM-2247). Its providers and their credentials
// go with it, by the ON DELETE CASCADE references of migration 000028.
//
// The organization and the role bindings stored in its domain are deleted
// in one transaction (db.OrganizationStore.DeleteOrganizationWithBindings),
// so a refused delete strips nothing and a deleted organization leaves no
// stored binding. The enforcer's in-memory copy is then updated
// (RemoveOrganizationBindings), which also deletes from the store any
// binding a concurrent Bind wrote after the commit; if that fails the
// answer is 500, never 204. Both run under the binding lock
// (OrganizationBindings.Atomically), so a Bind runs wholly before them or
// wholly after.
func (o *OrganizationAPI) Delete(ctx context.Context, in *DeleteOrganizationInput) (*struct{}, error) {
	defer o.listingsChanged()
	id, err := parseUUID(in.OrgID)
	if err != nil {
		return nil, errNoSuchOrganization()
	}
	if err := o.refusePersonalDelete(ctx, id); err != nil {
		return nil, err
	}
	if in.Cascade {
		if err := o.cascadeProjects(ctx, id); err != nil {
			return nil, err
		}
	}
	err = o.bindings.Atomically(func() error {
		n, err := o.store.DeleteOrganizationWithBindings(ctx, id)
		if err != nil {
			return o.writeError(ctx, "delete organization", err)
		}
		if n == 0 {
			return errNoSuchOrganization()
		}
		if err := o.bindings.RemoveOrganizationBindings(db.OrganizationDomain(id)); err != nil {
			return o.internal(ctx, "remove the deleted organization's bindings", err)
		}
		return nil
	})
	return nil, err
}

// cascadeProjects is the first half of the Admin's cascade delete: it
// deletes each project of the organization through the project delete path,
// which removes the project's volume claims, its row and its role bindings.
// Only a caller holding Organizations: Delete globally (the Admin) may ask
// for it: an Owner holds the permission in its organization alone, so it
// gets 403 and deletes an empty organization only. A project that fails to
// delete stops the cascade with that project's own error (a volume failure
// is 503) and leaves the organization and the projects not yet reached, so
// a retry finishes the job. A project already gone (404) is skipped. A
// project created after the list is read makes the organization delete
// that follows 409, as without cascade.
func (o *OrganizationAPI) cascadeProjects(ctx context.Context, id pgtype.UUID) error {
	s, ok := SessionFromContext(ctx)
	if !ok || !o.can(ctx, s.UserID, db.Scope{}, Organizations, Delete) {
		return huma.Error403Forbidden("deleting an organization together with its projects needs the global Admin")
	}
	if o.projects == nil {
		return huma.Error501NotImplemented("deleting an organization together with its projects is not available")
	}
	if _, err := o.store.GetOrganization(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return errNoSuchOrganization()
	} else if err != nil {
		return o.internal(ctx, "read organization", err)
	}
	projects, err := o.store.ListProjects(ctx)
	if err != nil {
		return o.internal(ctx, "list projects", err)
	}
	for _, p := range projects {
		if p.OrganizationID != id {
			continue
		}
		if _, err := o.projects.Delete(ctx, &DeleteProjectInput{ProjectID: uuidString(p.ID)}); err != nil {
			var se huma.StatusError
			if errors.As(err, &se) && se.GetStatus() == http.StatusNotFound {
				continue
			}
			return err
		}
	}
	return nil
}

// ListBindings is GET /api/v1/orgs/{orgID}/bindings: every binding in the
// organization's domain and in each of its projects'.
func (o *OrganizationAPI) ListBindings(ctx context.Context, in *OrganizationRef) (*ListRoleBindingsOutput, error) {
	org, err := o.organization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	projects, err := o.store.ListProjects(ctx)
	if err != nil {
		return nil, o.internal(ctx, "list projects", err)
	}
	domains := []string{db.OrganizationDomain(org.ID)}
	for _, p := range projects {
		if p.OrganizationID == org.ID {
			domains = append(domains, uuidString(p.ID))
		}
	}
	rows, err := o.bindings.BindingsIn(domains)
	if err != nil {
		return nil, o.internal(ctx, "list bindings", err)
	}
	out := &ListRoleBindingsOutput{}
	out.Body.Bindings = make([]RoleBinding, 0, len(rows))
	// The organization's own bindings first, then each project's in the
	// order BindingsIn sorts them.
	for _, own := range []bool{true, false} {
		for _, r := range rows {
			if db.IsOrganizationDomain(r.Domain) == own {
				out.Body.Bindings = append(out.Body.Bindings, bindingFromRow(r))
			}
		}
	}
	return out, nil
}

// Bind is POST /api/v1/orgs/{orgID}/bindings. The guard has checked
// RoleBindings: Create in the organization; db.Bind then asks CanGrant in
// the exact place the binding is made, with the Scope the guard resolved
// (never one built from the request), narrowed to a project of the
// organization when the body names one (bindingScope). It answers 201 with
// the binding, also when it already existed.
func (o *OrganizationAPI) Bind(ctx context.Context, in *BindInput) (*RoleBindingOutput, error) {
	defer o.listingsChanged()
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	scope, org, err := o.bindingScope(ctx, in.OrgID, in.Body.Project)
	if err != nil {
		return nil, err
	}
	if err := refusePersonalOrgLevelBinding(org, scope); err != nil {
		return nil, err
	}
	// The write, the re-read and any revoke run under the binding lock, so
	// a Delete of the organization runs wholly before them (and the re-read
	// sees it) or wholly after (and its sweep removes the binding).
	err = o.bindings.Atomically(func() error {
		added, err := o.bindings.Bind(s.UserID, scope, in.Body.Subject, in.Body.Role)
		if err != nil {
			return o.bindError(ctx, in.Body.Role, err)
		}
		if added {
			return o.stillThere(ctx, org, scope, in.Body.Subject, in.Body.Role)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &RoleBindingOutput{Body: bindingFromRow(db.DomainBinding{Subject: in.Body.Subject, Role: in.Body.Role, Domain: db.GrantDomain(scope)})}, nil
}

// Unbind is DELETE /api/v1/orgs/{orgID}/bindings. The guard has checked
// RoleBindings: Delete in the organization, and db.Unbind checks it again
// in the exact place, together with CanGrant on the role: nobody removes a
// role they could not grant. It removes only a binding in the organization's
// own domain or one of its projects', never a global binding or another
// organization's, whatever the query names. It answers 204, 404 when
// there is no such binding there, and 409 for the organization's last
// Organization Owner binding, whoever the caller is.
func (o *OrganizationAPI) Unbind(ctx context.Context, in *UnbindInput) (*struct{}, error) {
	defer o.listingsChanged()
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	scope, org, err := o.bindingScope(ctx, in.OrgID, in.Project)
	if err != nil {
		return nil, err
	}
	if err := refusePersonalOwnerUnbind(org, scope, in.Subject, in.Role); err != nil {
		return nil, err
	}
	removed, err := o.bindings.Unbind(s.UserID, scope, in.Subject, in.Role)
	if err != nil {
		return nil, o.bindError(ctx, in.Role, err)
	}
	if !removed {
		return nil, huma.Error404NotFound("no such binding")
	}
	return nil, nil
}

// bindingScope is the Scope a binding change in organization ref (the
// guard's resolved {orgID}) is made in. It starts from the Scope the guard
// authorized in (AuthScopeFromContext), which names the organization the
// database resolved, and never from request input. With project, it is
// that project's scope, read from the project's own row (its id and
// organization_id together), and the row must be in the guard's
// organization: a project of another organization is 404, as is one that
// does not exist, so an Organization Admin can never pair its organization
// with another's project. The organization must exist (404); a path the
// guard resolved to no organization never parses as one, and db.Bind and
// db.Unbind refuse a Scope without one anyway.
func (o *OrganizationAPI) bindingScope(ctx context.Context, ref, project string) (db.Scope, sqlc.Organization, error) {
	scope, _ := AuthScopeFromContext(ctx)
	org, err := o.organization(ctx, ref)
	if err != nil {
		return db.Scope{}, org, err
	}
	// The guard resolved the same path, so they agree; checked anyway, so a
	// change to either cannot pair one organization's row with another's
	// scope.
	if db.OrganizationDomain(org.ID) != scope.Organization {
		return db.Scope{}, org, errNoSuchOrganization()
	}
	if project == "" {
		return scope, org, nil
	}
	var id pgtype.UUID
	if u, perr := parseUUID(project); perr == nil {
		id = u
	} else {
		id, err = o.store.GetProjectIDBySlug(ctx, sqlc.GetProjectIDBySlugParams{OrganizationID: org.ID, Slug: project})
		if errors.Is(err, pgx.ErrNoRows) {
			return db.Scope{}, org, errNoSuchOrganizationProject()
		}
		if err != nil {
			return db.Scope{}, org, o.internal(ctx, "read project", err)
		}
	}
	row, err := o.store.GetProject(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Scope{}, org, errNoSuchOrganizationProject()
	}
	if err != nil {
		return db.Scope{}, org, o.internal(ctx, "read project", err)
	}
	if db.OrganizationDomain(row.OrganizationID) != scope.Organization {
		return db.Scope{}, org, errNoSuchOrganizationProject()
	}
	return db.Scope{Project: uuidString(row.ID), Organization: db.OrganizationDomain(row.OrganizationID)}, org, nil
}

// stillThere closes the race between Bind and a concurrent Delete of the
// organization, or of the project a project-scoped binding is made in: the
// organization and the project were read before the binding lock was
// taken, so either may have been deleted (with its bindings) in between,
// and the new binding would be left behind. Reading them again after the
// write, under the same lock, settles it: if one is gone, or cannot be
// read, the binding this request made is revoked (404, or 503 to retry).
// A Delete that has not run yet removes its bindings under the same lock
// after this one is released, and its sweep removes the binding. So a
// binding outlives its organization or its project only when the revoke
// itself fails, and that is answered 500 and logged, never 201.
func (o *OrganizationAPI) stillThere(ctx context.Context, org sqlc.Organization, scope db.Scope, grantee, role string) error {
	domain := db.GrantDomain(scope)
	gone := errNoSuchOrganization
	_, err := o.store.GetOrganization(ctx, org.ID)
	if err == nil && scope.Project != "" && scope.Project != db.Global {
		gone = errNoSuchOrganizationProject
		var id pgtype.UUID
		if id, err = parseUUID(scope.Project); err == nil {
			_, err = o.store.GetProject(ctx, id)
		}
	}
	if err == nil {
		return nil
	}
	if rerr := o.bindings.Revoke(grantee, role, domain); rerr != nil {
		return o.internal(ctx, "revoke a binding made where the organization or project could not be re-read", errors.Join(err, rerr))
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return gone()
	}
	o.log.Warn("re-read organization or project after bind failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error503ServiceUnavailable("the organization store is unavailable; try again")
}

// bindError maps a db.Bind or db.Unbind refusal: a bad grantee or a role
// that cannot be bound there is 422, a caller who may not is 403, a
// policy write that failed is 500, and any other error is a refusal too
// (403), logged.
func (o *OrganizationAPI) bindError(ctx context.Context, role string, err error) error {
	switch {
	case errors.Is(err, db.ErrEmptySubject), errors.Is(err, db.ErrSubjectIsRole), errors.Is(err, db.ErrTokenSubject), errors.Is(err, db.ErrBadGrantee):
		return huma.Error422UnprocessableEntity("subject must be a user's Google account id, not a role or a project token")
	case errors.Is(err, db.ErrNotGrantable):
		return huma.Error422UnprocessableEntity("role " + role + " is not a role a user can be bound to")
	case errors.Is(err, db.ErrScopeTooNarrow):
		return huma.Error422UnprocessableEntity("role " + role + " cannot be bound here: " + scopeAdvice)
	case errors.Is(err, db.ErrLastOrganizationOwner):
		return huma.Error409Conflict("this is the organization's last Organization Owner binding, and nobody can remove it; bind another Owner first, or delete the organization")
	case errors.Is(err, db.ErrNotPermitted):
		return huma.Error403Forbidden("you may not change a " + role + " binding here")
	case errors.Is(err, db.ErrPolicyWrite):
		return o.internal(ctx, "write a role binding", err)
	}
	o.log.Warn("role binding refused", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error403Forbidden("you may not change a " + role + " binding here")
}

// scopeAdvice says where each kind of role may be bound.
const scopeAdvice = "an organization role is bound in the organization, a project role in the organization or one of its projects, and a global role only globally"

func errNoSuchOrganizationProject() error {
	return huma.Error404NotFound("no such project in this organization")
}

// organization is the organization the guard's resolved {orgID} names, or
// 404. ref is the canonical id once the guard resolved it; a slug it did
// not resolve does not parse, and is 404 too.
func (o *OrganizationAPI) organization(ctx context.Context, ref string) (sqlc.Organization, error) {
	id, err := parseUUID(ref)
	if err != nil {
		return sqlc.Organization{}, errNoSuchOrganization()
	}
	org, err := o.store.GetOrganization(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return org, errNoSuchOrganization()
	}
	if err != nil {
		return org, o.internal(ctx, "read organization", err)
	}
	return org, nil
}

func organizationFromRow(r sqlc.Organization) Organization {
	return Organization{
		ID: uuidString(r.ID), Slug: r.Slug, Name: r.Name, CreatedBy: r.CreatedBy,
		CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time,
		Personal: r.PersonalOwner.Valid,
	}
}

func bindingFromRow(r db.DomainBinding) RoleBinding {
	out := RoleBinding{Subject: r.Subject, Role: r.Role}
	if !db.IsOrganizationDomain(r.Domain) {
		project := r.Domain
		out.ProjectID = &project
	}
	return out
}

// writeError maps a duplicate slug to 409, a slug or name the CHECK
// constraints refuse (including "global") to 422, a delete refused because
// the organization still has projects (23001, restrict_violation) to 409,
// and anything else to internal.
func (o *OrganizationAPI) writeError(ctx context.Context, what string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "slug"):
			return huma.Error409Conflict("an organization with that slug already exists")
		case pgErr.Code == "23514":
			return huma.Error422UnprocessableEntity("slug or name is not valid")
		case pgErr.Code == "23001":
			return huma.Error409Conflict("the organization still has projects; delete them first")
		}
	}
	return o.internal(ctx, what, err)
}

// internal logs err and returns a generic 500.
func (o *OrganizationAPI) internal(ctx context.Context, what string, err error) error {
	o.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the organization store failed; try again")
}

// WithListingWake sets what wakes the listing streams after a write that changes what a list shows (IMM-2831).
func (o *OrganizationAPI) WithListingWake(wake func()) *OrganizationAPI {
	o.listings = wake
	return o
}

// listingsChanged wakes the listing streams, all of them: the readers of a renamed or deleted project or
// organization, and anyone whose access a grant changed, are not known here.
func (o *OrganizationAPI) listingsChanged() {
	if o.listings != nil {
		o.listings()
	}
}
