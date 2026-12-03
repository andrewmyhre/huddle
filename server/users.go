package server

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The user directory (IMM-2202). Users are not accounts here: the IdP is
// the source of truth, and sign-in records the ID token's name, verified
// email and picture under the user's OIDC subject (migration 000019,
// SignInGate.WithUsers). GET /api/v1/users then resolves subjects, the ids every
// created_by, answered_by and role binding carries, to names.
//
// Why a lookup route rather than a user object embedded in every response:
// an email is personal data, and this is the one route that can return
// someone else's. Every other response keeps carrying the bare subject, so
// the email rule lives in one handler (emailVisible) and one test can
// check, from the OpenAPI spec, that no other response has an email field
// at all (TestOnlyMeAndUsersCarryAnEmail in cmd/huddle-go). The UI asks
// once per new set of subjects and caches the answer, so a page that polls
// (Activity) does not ask again on every poll.
//
// Who sees what, decided by the owner on 2026-11-15:
//
//   - Every signed-in user sees names. Every token (project, organization and install) is refused (the
//     route is Authenticated): people are meant to use OAuth, and a token's
//     own created_by is token:<name>, which needs no lookup.
//   - Emails: a global Admin (Users: Read in the global domain) sees
//     everyone's. An Organization Admin (RoleBindings: Read in an
//     organization) sees the email of anyone bound in that organization or
//     one of its projects: the people whose bindings it already manages.
//     Everyone sees their own (GET /api/v1/me shows it too). Nobody else
//     sees one.
//   - A subject with no row (never signed in) and any token:<name> are left
//     out of the answer, so the caller shows the raw subject.

// MaxUserLookup is how many subjects one GET /api/v1/users may name: the
// Activity page's largest listing.
const MaxUserLookup = 200

// MaxSubjectLength is the longest subject GET /api/v1/users takes, the
// same limit a role binding's subject has.
const MaxSubjectLength = 255

// MaxNameLength is how many runes of a name sign-in records; a longer
// claim is cut there, so one odd ID token cannot store an unbounded string.
const MaxNameLength = 200

// recordTimeout bounds the directory write at sign-in, so a stalled
// database delays the callback by at most this much.
const recordTimeout = 2 * time.Second

// UserStore is the user directory's storage (*sqlc.Queries in production).
// ListProjects maps a project binding's domain to its organization.
type UserStore interface {
	UpsertUser(ctx context.Context, arg sqlc.UpsertUserParams) error
	GetUsersBySubject(ctx context.Context, subjects []string) ([]sqlc.User, error)
	ListProjects(ctx context.Context) ([]sqlc.Project, error)
}

// User is one subject resolved to the person behind it.
type User struct {
	Subject string `json:"subject" doc:"The OIDC subject asked for."`
	Name    string `json:"name" doc:"Display name from the user's last sign-in, at most 200 characters. Empty if the IdP gave none."`
	Email   string `json:"email,omitempty" doc:"Verified email from the last sign-in. Only for a global Admin, an Organization Admin of an organization the user is bound in (or in one of its projects), or the user themselves; left out otherwise, and when there is none."`
}

// ListUsersInput is the request of GET /api/v1/users.
type ListUsersInput struct {
	Subject []string `query:"subject" maxItems:"200" doc:"The subjects to resolve, comma separated, at most 200, each at most 255 characters. Duplicates are answered once. A token:<name> or a subject that never signed in is left out of the answer."`
}

// ListUsersOutput is the response of GET /api/v1/users.
type ListUsersOutput struct {
	Body struct {
		Users []User `json:"users" nullable:"false" doc:"One per subject asked for that has signed in, in the order asked."`
	}
}

// UserAPI serves the user directory.
type UserAPI struct {
	store      UserStore
	authorizer Authorizer
	roles      RoleReader
	log        *zap.Logger
}

// NewUserAPI returns the user directory handler. Every argument is used
// only when a handler runs, so the OpenAPI command passes nil.
func NewUserAPI(store UserStore, authorizer Authorizer, roles RoleReader, log *zap.Logger) *UserAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &UserAPI{store: store, authorizer: authorizer, roles: roles, log: log}
}

// List is GET /api/v1/users.
func (u *UserAPI) List(ctx context.Context, in *ListUsersInput) (*ListUsersOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok || s.UserID == "" {
		return nil, huma.Error403Forbidden("only a signed-in user can look up users")
	}
	want := make([]string, 0, len(in.Subject))
	seen := make(map[string]bool, len(in.Subject))
	for _, sub := range in.Subject {
		sub = strings.TrimSpace(sub)
		if utf8.RuneCountInString(sub) > MaxSubjectLength {
			return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("a subject is at most %d characters", MaxSubjectLength))
		}
		if sub == "" || seen[sub] || strings.HasPrefix(sub, db.TokenSubjectPrefix) {
			continue
		}
		seen[sub] = true
		want = append(want, sub)
	}
	out := &ListUsersOutput{}
	out.Body.Users = []User{}
	if len(want) == 0 {
		return out, nil
	}
	rows, err := u.store.GetUsersBySubject(ctx, want)
	if err != nil {
		return nil, u.internal(ctx, "read users", err)
	}
	bySub := make(map[string]sqlc.User, len(rows))
	for _, r := range rows {
		bySub[r.Subject] = r
	}
	v := &emailScope{u: u, ctx: ctx, caller: s.UserID, orgs: map[string]bool{}}
	for _, sub := range want {
		r, ok := bySub[sub]
		if !ok {
			continue
		}
		user := User{Subject: r.Subject, Name: r.Name}
		if r.Email != "" && v.visible(sub) {
			user.Email = r.Email
		}
		out.Body.Users = append(out.Body.Users, user)
	}
	return out, nil
}

// emailScope decides, for one request, whose email the caller may see
// (see the package comment above). Every error is a no: an email is never
// shown because a check failed. The caller's checks are cached per request.
type emailScope struct {
	u      *UserAPI
	ctx    context.Context
	caller string
	global *bool
	orgs   map[string]bool
	// projectOrg maps a project domain to its organization's domain, read
	// once and only if a subject has a project binding.
	projectOrg map[string]string
	projectErr bool
}

func (v *emailScope) visible(sub string) bool {
	if sub == v.caller {
		return true
	}
	if v.global == nil {
		g := v.can(db.Scope{}, Users, Read)
		v.global = &g
	}
	if *v.global {
		return true
	}
	if v.u.roles == nil {
		return false
	}
	bindings, err := v.u.roles.RoleBindingsOf(sub)
	if err != nil {
		v.u.log.Warn("read role bindings for an email check", zap.String("request_id", RequestIDFromContext(v.ctx)), zap.Error(err))
		return false
	}
	for _, b := range bindings {
		org := v.orgOf(b.Domain)
		if org == "" {
			continue
		}
		ok, done := v.orgs[org]
		if !done {
			ok = v.can(db.Scope{Organization: org}, RoleBindingsResource, Read)
			v.orgs[org] = ok
		}
		if ok {
			return true
		}
	}
	return false
}

// orgOf is the organization domain a binding's domain is in: itself for an
// organization's, its project's organization for a project's, and "" for
// the global domain or a project that no longer exists.
func (v *emailScope) orgOf(domain string) string {
	if db.IsOrganizationDomain(domain) {
		return domain
	}
	if domain == "" || domain == db.Global {
		return ""
	}
	if v.projectOrg == nil && !v.projectErr {
		projects, err := v.u.store.ListProjects(v.ctx)
		if err != nil {
			v.u.log.Warn("list projects for an email check", zap.String("request_id", RequestIDFromContext(v.ctx)), zap.Error(err))
			v.projectErr = true
			return ""
		}
		v.projectOrg = make(map[string]string, len(projects))
		for _, p := range projects {
			v.projectOrg[uuidString(p.ID)] = db.OrganizationDomain(p.OrganizationID)
		}
	}
	return v.projectOrg[domain]
}

func (v *emailScope) can(scope db.Scope, resource Resource, verb Verb) bool {
	if v.u.authorizer == nil {
		return false
	}
	ok, err := v.u.authorizer.Authorize(v.caller, scope, string(resource), string(verb))
	if err != nil {
		v.u.log.Warn("rbac check for an email failed", zap.String("request_id", RequestIDFromContext(v.ctx)), zap.Error(err))
		return false
	}
	return ok
}

func (u *UserAPI) internal(ctx context.Context, what string, err error) error {
	u.log.Error("users: "+what, zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("could not read users")
}

// UserRecorder records a sign-in in the user directory (UserStore's
// UpsertUser; *sqlc.Queries in production).
type UserRecorder interface {
	UpsertUser(ctx context.Context, arg sqlc.UpsertUserParams) error
}

// firstRunes keeps the first n runes of s.
func firstRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
