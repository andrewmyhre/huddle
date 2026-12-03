package server

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The Admin's user routes (IMM-2256, docs/self-service-organizations.md 2.3
// and decision Q4): list the directory, and block or unblock a user. A block
// is the Admin's "delete user": the user is refused at sign-in and on every
// route a live session reaches (the guard, BlockedUsers), loses every role
// binding, and their invitations are voided; the row is kept so the user can
// be unblocked. Unblocking restores sign-in, not the bindings.
//
// The Admin sees every email here, as GET /api/v1/users already gives a
// global Admin (docs/users.md, "Who sees an email").

// DefaultAdminUsersPage and MaxAdminUsersPage are the page sizes of GET
// /api/v1/admin/users.
const (
	DefaultAdminUsersPage = 50
	MaxAdminUsersPage     = 200
)

// AdminUserStore is the Admin user routes' storage (*sqlc.Queries).
type AdminUserStore interface {
	ListUsersPage(ctx context.Context, arg sqlc.ListUsersPageParams) ([]sqlc.User, error)
	BlockUser(ctx context.Context, arg sqlc.BlockUserParams) (sqlc.User, error)
	UnblockUser(ctx context.Context, subject string) (sqlc.User, error)
	DeleteInvitationsByInviter(ctx context.Context, invitedBy string) (int64, error)
	ListOrganizations(ctx context.Context) ([]sqlc.Organization, error)
	ListProjects(ctx context.Context) ([]sqlc.Project, error)
}

// UserBindings is what blocking needs of the policy. CasbinAuthorizer
// implements it with db.IsGlobalAdmin, db.SoleOwnerOrganizations,
// db.RemoveBindingsOf and the enforcer's binding lock.
type UserBindings interface {
	Atomically(fn func() error) error
	IsGlobalAdmin(sub string) (bool, error)
	SoleOwnerOrganizations(sub string, ignore func(owner string) bool) ([]string, error)
	RemoveBindingsOf(sub string) (bool, error)
	RoleBindingsOf(sub string) ([]db.Binding, error)
}

// IsGlobalAdmin implements UserBindings with db.IsGlobalAdmin.
func (a CasbinAuthorizer) IsGlobalAdmin(sub string) (bool, error) {
	return db.IsGlobalAdmin(a.Enforcer, sub)
}

// SoleOwnerOrganizations implements UserBindings with
// db.SoleOwnerOrganizations.
func (a CasbinAuthorizer) SoleOwnerOrganizations(sub string, ignore func(owner string) bool) ([]string, error) {
	return db.SoleOwnerOrganizations(a.Enforcer, sub, ignore)
}

// RemoveBindingsOf implements UserBindings with db.RemoveBindingsOf.
func (a CasbinAuthorizer) RemoveBindingsOf(sub string) (bool, error) {
	return db.RemoveBindingsOf(a.Enforcer, sub)
}

// AdminUser is one user as the Admin sees them.
type AdminUser struct {
	Subject       string     `json:"subject" doc:"The OIDC subject."`
	Name          string     `json:"name" doc:"Display name from the last sign-in."`
	Email         string     `json:"email,omitempty" doc:"Verified email from the last sign-in; left out when there is none. The Admin sees everyone's."`
	FirstSeen     time.Time  `json:"first_seen"`
	LastSeen      time.Time  `json:"last_seen"`
	Admin         bool       `json:"admin" doc:"Whether the user is the global Admin, who cannot be blocked."`
	Organizations []string   `json:"organizations" nullable:"false" doc:"The slugs of the organizations the user holds a binding in, directly or in one of their projects, sorted."`
	Blocked       bool       `json:"blocked"`
	BlockedAt     *time.Time `json:"blocked_at,omitempty" doc:"When the user was blocked."`
	BlockedBy     string     `json:"blocked_by,omitempty" doc:"The subject of the Admin who blocked them."`
}

// ListAdminUsersInput is the request of GET /api/v1/admin/users.
type ListAdminUsersInput struct {
	Limit int    `query:"limit" minimum:"1" maximum:"200" default:"50" doc:"How many users to return, at most 200."`
	After string `query:"after" maxLength:"255" doc:"Return the users after this subject, in subject order: the next_after of the previous page. Left out for the first page."`
}

// ListAdminUsersOutput is the response of GET /api/v1/admin/users.
type ListAdminUsersOutput struct {
	Body struct {
		Users     []AdminUser `json:"users" nullable:"false" doc:"In subject order."`
		NextAfter string      `json:"next_after,omitempty" doc:"Pass it as after for the next page. Absent on the last page."`
	}
}

// AdminUserInput names a user in the path.
type AdminUserInput struct {
	Subject string `path:"subject" maxLength:"255" doc:"The user's OIDC subject."`
}

// AdminUserOutput is a response carrying one user.
type AdminUserOutput struct {
	Body AdminUser
}

// AdminUserAPI serves the Admin's user routes.
type AdminUserAPI struct {
	// listings wakes every listing stream (WithListingWake): a rename, a delete or a grant changes what lists show (IMM-2831).
	listings func()
	store    AdminUserStore
	bindings UserBindings
	blocked  *BlockedUsers
	log      *zap.Logger
}

// NewAdminUserAPI returns the handlers. blocked is the guard's set, updated
// at once on a block or an unblock. Every argument is used only when a
// handler runs, so the OpenAPI command passes nil.
func NewAdminUserAPI(store AdminUserStore, bindings UserBindings, blocked *BlockedUsers, log *zap.Logger) *AdminUserAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &AdminUserAPI{store: store, bindings: bindings, blocked: blocked, log: log}
}

// orgIndex maps organization and project domains to organization slugs, read
// once per request.
type orgIndex struct {
	slugByDomain map[string]string
	orgOfProject map[string]string
}

func (a *AdminUserAPI) orgIndex(ctx context.Context) (*orgIndex, error) {
	orgs, err := a.store.ListOrganizations(ctx)
	if err != nil {
		return nil, err
	}
	projects, err := a.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	ix := &orgIndex{slugByDomain: make(map[string]string, len(orgs)), orgOfProject: make(map[string]string, len(projects))}
	for _, o := range orgs {
		ix.slugByDomain[db.OrganizationDomain(o.ID)] = o.Slug
	}
	for _, p := range projects {
		ix.orgOfProject[uuidString(p.ID)] = db.OrganizationDomain(p.OrganizationID)
	}
	return ix, nil
}

// slugs is the sorted, distinct slugs of the organizations bs touch. A
// binding in a deleted organization or project names none.
func (ix *orgIndex) slugs(bs []db.Binding) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, b := range bs {
		domain := b.Domain
		if !db.IsOrganizationDomain(domain) {
			domain = ix.orgOfProject[domain]
		}
		slug, ok := ix.slugByDomain[domain]
		if !ok || seen[slug] {
			continue
		}
		seen[slug] = true
		out = append(out, slug)
	}
	sort.Strings(out)
	return out
}

func (a *AdminUserAPI) adminUser(u sqlc.User, ix *orgIndex) (AdminUser, error) {
	bs, err := a.bindings.RoleBindingsOf(u.Subject)
	if err != nil {
		return AdminUser{}, err
	}
	admin, err := a.bindings.IsGlobalAdmin(u.Subject)
	if err != nil {
		return AdminUser{}, err
	}
	out := AdminUser{
		Subject: u.Subject, Name: u.Name, Email: u.Email,
		FirstSeen: u.FirstSeen.Time, LastSeen: u.LastSeen.Time,
		Admin: admin, Organizations: ix.slugs(bs),
		Blocked: u.BlockedAt.Valid,
	}
	if u.BlockedAt.Valid {
		t := u.BlockedAt.Time
		out.BlockedAt = &t
		out.BlockedBy = u.BlockedBy.String
	}
	return out, nil
}

func (a *AdminUserAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Error("admin users: "+what, zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("could not " + what)
}

// List is GET /api/v1/admin/users.
func (a *AdminUserAPI) List(ctx context.Context, in *ListAdminUsersInput) (*ListAdminUsersOutput, error) {
	limit := in.Limit
	if limit < 1 || limit > MaxAdminUsersPage {
		limit = DefaultAdminUsersPage
	}
	rows, err := a.store.ListUsersPage(ctx, sqlc.ListUsersPageParams{After: in.After, PageSize: int32(limit) + 1})
	if err != nil {
		return nil, a.internal(ctx, "list users", err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	ix, err := a.orgIndex(ctx)
	if err != nil {
		return nil, a.internal(ctx, "list users", err)
	}
	out := &ListAdminUsersOutput{}
	out.Body.Users = make([]AdminUser, 0, len(rows))
	for _, r := range rows {
		u, err := a.adminUser(r, ix)
		if err != nil {
			return nil, a.internal(ctx, "list users", err)
		}
		out.Body.Users = append(out.Body.Users, u)
	}
	if more {
		out.Body.NextAfter = rows[len(rows)-1].Subject
	}
	return out, nil
}

// checkSubject refuses a path subject no user can have.
func checkSubject(sub string) error {
	if sub == "" || strings.TrimSpace(sub) != sub || utf8.RuneCountInString(sub) > MaxSubjectLength {
		return huma.Error404NotFound("no such user")
	}
	if db.CheckGrantee(sub) != nil {
		return huma.Error404NotFound("no such user")
	}
	return nil
}

// Block is POST /api/v1/admin/users/{subject}/block. It refuses, 409, the
// caller themselves, the global Admin, and a user who is the last Owner of
// an organization (naming them; a personal organization never counts). Otherwise it marks the user blocked, which
// refuses their next sign-in and, through the guard, every live session,
// then removes every binding they hold and voids the invitations they made.
// The user is marked first: if removing the bindings then fails, the user is
// already refused everywhere, and blocking again finishes the job. Blocking a
// blocked user is the same as once.
func (a *AdminUserAPI) Block(ctx context.Context, in *AdminUserInput) (*AdminUserOutput, error) {
	defer a.listingsChanged()
	caller, ok := SessionFromContext(ctx)
	if !ok || caller.UserID == "" {
		return nil, huma.Error403Forbidden("only a signed-in user can block users")
	}
	if err := checkSubject(in.Subject); err != nil {
		return nil, err
	}
	if in.Subject == caller.UserID {
		return nil, huma.Error409Conflict("you cannot block yourself")
	}
	var row sqlc.User
	err := a.bindings.Atomically(func() error {
		admin, err := a.bindings.IsGlobalAdmin(in.Subject)
		if err != nil {
			return fmt.Errorf("read whether the user is the Admin: %w", err)
		}
		if admin {
			return errBlockAdmin
		}
		sole, err := a.bindings.SoleOwnerOrganizations(in.Subject, a.blocked.IsBlocked)
		if err != nil {
			return fmt.Errorf("read the user's Owner bindings: %w", err)
		}
		if len(sole) > 0 {
			names, err := a.organizationNames(ctx, sole)
			if err != nil {
				return err
			}
			if len(names) > 0 {
				return &lastOwnerError{organizations: names}
			}
		}
		row, err = a.store.BlockUser(ctx, sqlc.BlockUserParams{Subject: in.Subject, BlockedBy: pgtype.Text{String: caller.UserID, Valid: true}})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoUser
		}
		if err != nil {
			return fmt.Errorf("mark the user blocked: %w", err)
		}
		a.blocked.add(in.Subject)
		if _, err := a.bindings.RemoveBindingsOf(in.Subject); err != nil {
			return fmt.Errorf("remove the user's bindings: %w", err)
		}
		if _, err := a.store.DeleteInvitationsByInviter(ctx, in.Subject); err != nil {
			return fmt.Errorf("void the user's invitations: %w", err)
		}
		return nil
	})
	if err != nil {
		var lo *lastOwnerError
		switch {
		case errors.Is(err, errNoUser):
			return nil, huma.Error404NotFound("no such user")
		case errors.Is(err, errBlockAdmin):
			return nil, huma.Error409Conflict("the global Admin cannot be blocked; replace the Admin first (a new HUDDLE_ADMIN_SUB and a restart) and remove its binding by hand")
		case errors.As(err, &lo):
			return nil, huma.Error409Conflict("the user is the last Organization Owner of " + strings.Join(lo.organizations, ", ") + "; delete those organizations or add another Owner first")
		}
		return nil, a.internal(ctx, "block the user", err)
	}
	a.log.Info("user blocked", zap.String("user_sub", in.Subject), zap.String("blocked_by", caller.UserID), zap.String("request_id", RequestIDFromContext(ctx)))
	return a.one(ctx, row)
}

var (
	errNoUser     = errors.New("no such user")
	errBlockAdmin = errors.New("the user is the global Admin")
)

// lastOwnerError is the refusal to block the last Owner of organizations,
// carrying their slugs.
type lastOwnerError struct{ organizations []string }

func (e *lastOwnerError) Error() string {
	return "the user is the last Organization Owner of " + strings.Join(e.organizations, ", ")
}

// organizationNames maps organization domains to slugs. A domain with no
// organization (a binding left in a deleted one) names nothing, so it does
// not hold a block back, and neither does a personal organization.
func (a *AdminUserAPI) organizationNames(ctx context.Context, domains []string) ([]string, error) {
	orgs, err := a.store.ListOrganizations(ctx)
	if err != nil {
		return nil, fmt.Errorf("list organizations: %w", err)
	}
	slug := make(map[string]string, len(orgs))
	for _, o := range orgs {
		if o.PersonalOwner.Valid {
			// A personal organization's only Owner is its owner, so the
			// last-Owner rule would make the owner unblockable. Blocking
			// strips the binding and leaves the organization for the
			// Admin's cascade delete (IMM-2738).
			continue
		}
		slug[db.OrganizationDomain(o.ID)] = o.Slug
	}
	var names []string
	for _, d := range domains {
		if s, ok := slug[d]; ok {
			names = append(names, s)
		}
	}
	sort.Strings(names)
	return names, nil
}

// Unblock is DELETE /api/v1/admin/users/{subject}/block. The user may sign in
// again, and their bindings are not restored. Unblocking a user who is not
// blocked changes nothing.
func (a *AdminUserAPI) Unblock(ctx context.Context, in *AdminUserInput) (*AdminUserOutput, error) {
	defer a.listingsChanged()
	caller, ok := SessionFromContext(ctx)
	if !ok || caller.UserID == "" {
		return nil, huma.Error403Forbidden("only a signed-in user can unblock users")
	}
	if err := checkSubject(in.Subject); err != nil {
		return nil, err
	}
	row, err := a.store.UnblockUser(ctx, in.Subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error404NotFound("no such user")
	}
	if err != nil {
		return nil, a.internal(ctx, "unblock the user", err)
	}
	a.blocked.remove(in.Subject)
	a.log.Info("user unblocked", zap.String("user_sub", in.Subject), zap.String("unblocked_by", caller.UserID), zap.String("request_id", RequestIDFromContext(ctx)))
	return a.one(ctx, row)
}

func (a *AdminUserAPI) one(ctx context.Context, row sqlc.User) (*AdminUserOutput, error) {
	ix, err := a.orgIndex(ctx)
	if err != nil {
		return nil, a.internal(ctx, "read the user", err)
	}
	u, err := a.adminUser(row, ix)
	if err != nil {
		return nil, a.internal(ctx, "read the user", err)
	}
	return &AdminUserOutput{Body: u}, nil
}

// WithListingWake sets what wakes the listing streams after a write that changes what a list shows (IMM-2831).
func (a *AdminUserAPI) WithListingWake(wake func()) *AdminUserAPI {
	a.listings = wake
	return a
}

// listingsChanged wakes the listing streams, all of them: the readers of a renamed or deleted project or
// organization, and anyone whose access a grant changed, are not known here.
func (a *AdminUserAPI) listingsChanged() {
	if a.listings != nil {
		a.listings()
	}
}
