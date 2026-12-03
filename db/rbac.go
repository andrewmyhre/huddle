// Package db is the durable storage for the huddle-go API.
//
// It owns the PostgreSQL connection and all data access, the generated
// queries, and the domain services that sit on top of them. It does not
// know about HTTP: the server package adapts the results it returns to the
// wire.
package db

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"github.com/casbin/casbin/v2"
	"github.com/casbin/casbin/v2/model"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	rolegraph "github.com/andrewmyhre/huddle/roles"
)

// Global is the special Casbin domain. A role binding made in this domain
// applies in every organization and every project. Role definitions also
// live here: a binding in any domain draws the permissions of the role it
// is bound to, whatever that domain is, so a binding in the global domain
// is a wildcard the authorizer checks in addition to the request's
// organization and project.
//
// There are three kinds of domain (IMM-2183), and no value can be two of
// them at once:
//
//   - Global, the literal "global".
//   - an organization's: OrganizationDomain, "org:" and the organization's
//     id. A binding there applies in every project of that organization.
//   - a project's: the project's id. A binding there applies only in that
//     project.
//
// A project id is a uuid, which never contains a colon, so it can be
// neither "global" nor an organization's domain; an organization's domain
// always has the prefix, so it is never "global" either, whatever the
// organization's slug. The domain is built from the organization's id, not
// its slug, so a rename moves nothing.
const Global = "global"

// orgDomainPrefix starts every organization's domain.
const orgDomainPrefix = "org:"

// OrganizationDomain is the Casbin domain of the organization with this
// id: "org:" and the id in canonical (lowercase) uuid form. An invalid id
// has no domain and gives "", which Authorize treats as no organization.
func OrganizationDomain(id pgtype.UUID) string {
	v, _ := id.Value() // the canonical string; nil for an invalid id
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return orgDomainPrefix + s
}

// IsOrganizationDomain reports whether domain is an organization's.
func IsOrganizationDomain(domain string) bool {
	return strings.HasPrefix(domain, orgDomainPrefix) && len(domain) > len(orgDomainPrefix)
}

// AdminRole is the role the configured admin user is bound to in the global
// domain. It operates the instance (organizations, users, Activity counts)
// and reads no content: it inherits nothing, and a member who wants its help
// binds it in their organization (IMM-2254). It is the only role the global
// domain grants through: AuthorizeIn ignores a stored global binding of any
// other role.
const AdminRole = rolegraph.Admin

// The organization-scope roles (IMM-2183): Admin and Manager inside one
// organization.
const (
	OrganizationManagerRole = rolegraph.OrganizationManager
	OrganizationAdminRole   = rolegraph.OrganizationAdmin
	// ProviderManagerRole manages one organization's providers and and holds HarnessLab: Run
	// (no route needs it since IMM-2560), and nothing else (IMM-2240).
	ProviderManagerRole = rolegraph.ProviderManager
	// OrganizationOwnerRole is Organization Admin and Provider Manager
	// together, plus deleting the organization (IMM-2240). Whoever creates an
	// organization is bound to it.
	OrganizationOwnerRole = rolegraph.OrganizationOwner
)

// Errors returned for subjects that cannot be authorized or bootstrapped.
var (
	// ErrSubjectIsRole is returned when a subject is the name of a role.
	// Casbin treats every name as linked to itself, so a request whose
	// subject is "Admin" would otherwise draw the Admin role's permissions
	// with no binding at all.
	ErrSubjectIsRole = coredb.ErrSubjectIsRole
	// ErrEmptySubject is returned when a subject is empty.
	ErrEmptySubject = coredb.ErrEmptySubject
	// ErrAdminSubIsEmail is returned when the configured admin is an email
	// address. The bootstrap binds the OIDC subject, never an email.
	ErrAdminSubIsEmail = coredb.ErrAdminSubIsEmail
)

// permission is one (resource, verb) a role grants. The strings are the
// server package's Resource and Verb values (server.Permission); a test in
// this package validates every one of them against server.Permission.
type permission struct {
	resource string
	action   string
}

// scope is the widest kind of domain a role is meant for (roles.Scope). A
// role may be bound in its own scope or a wider one, never a narrower one
// (CanGrant): a project role may be bound in a project or an organization;
// an organization role in an organization; a global role only globally.
// Admin is the only global role, and the only role bound globally at all
// (IMM-2254).
type scope = rolegraph.Scope

const (
	projectScope      = rolegraph.ProjectScope
	organizationScope = rolegraph.OrganizationScope
	globalScope       = rolegraph.GlobalScope
)

// role is one role of the graph as the enforcer works with it: the roles it
// inherits from, the permissions it grants on its own, and its scope. A
// token role is a project token's (IMM-2149) and is never bound to a user.
type role struct {
	name        string
	scope       scope
	token       bool
	inherits    []string
	permissions []permission
}

// roles is the role graph, derived once from the roles package, where it is
// defined (IMM-2284; docs/roles.md describes it and TestRolesMatchDocs
// checks the two agree). A role's effective permissions are the union of
// its own and every role it inherits (flatten).
var roles = loadRoles(rolegraph.Roles())

// loadRoles turns the graph's "Resource: Verb" strings into the enforcer's
// working form. It panics on a permission that is not in that form or a
// role with no scope tag: both are programmer errors the roles package's
// own tests catch first, and a graph the enforcer cannot read must not
// start.
func loadRoles(defs []coredb.RoleDef) []role {
	out := make([]role, 0, len(defs))
	for _, d := range defs {
		sc, ok := rolegraph.ScopeOf(d.Name)
		if !ok {
			panic(fmt.Sprintf("db: role %q has no scope tag in the roles package", d.Name))
		}
		r := role{name: d.Name, scope: sc, token: rolegraph.IsTokenRole(d.Name), inherits: d.Inherits}
		for _, ps := range d.Permissions {
			res, act, ok := strings.Cut(ps, ": ")
			if !ok || res == "" || act == "" {
				panic(fmt.Sprintf("db: role %q permission %q is not \"Resource: Verb\"", d.Name, ps))
			}
			r.permissions = append(r.permissions, permission{resource: res, action: act})
		}
		out = append(out, r)
	}
	return out
}

func roleByName(name string) *role {
	for i := range roles {
		if roles[i].name == name {
			return &roles[i]
		}
	}
	return nil
}

// isRoleName reports whether name is one of the roles above.
func isRoleName(name string) bool { return roleByName(name) != nil }

// flatten returns name's full permission set: its own permissions plus the
// permissions of every role it (transitively) inherits, de-duplicated, own
// first then inherited. Collapsing the role graph into per-role permissions
// (instead of relying on Casbin to walk role-to-role links) is what lets a
// binding in any project draw the full set: Casbin's domain-scoped role
// inheritance would only reach links stored in the same domain, but a role's
// permissions are a fixed set regardless of where its members sit.
func flatten(name string) []permission {
	visited := map[string]bool{}
	seen := map[permission]bool{}
	var out []permission
	var visit func(string)
	visit = func(r string) {
		if visited[r] {
			return
		}
		visited[r] = true
		role := roleByName(r)
		if role == nil {
			return
		}
		for _, p := range role.permissions {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
		for _, parent := range role.inherits {
			visit(parent)
		}
	}
	visit(name)
	return out
}

// RolePermissions returns every role's flattened permissions as
// "Resource: Verb" strings, sorted, keyed by role name. It is the role graph
// as the enforcer sees it, for checks outside this package.
func RolePermissions() map[string][]string {
	out := make(map[string][]string, len(roles))
	for _, r := range roles {
		var perms []string
		for _, p := range flatten(r.name) {
			perms = append(perms, p.resource+": "+p.action)
		}
		sort.Strings(perms)
		out[r.name] = perms
	}
	return out
}

// Enforcer is the Casbin enforcer every authorization decision and every
// binding change goes through, over core's plain *casbin.Enforcer (core's
// db.NewEnforcer, IMM-2285).
//
// A plain casbin.Enforcer is not safe for a read alongside a write: every
// request goroutine reads it while a bind or an unbind writes it, and an
// unguarded pair dies with "concurrent map writes". Core guards its own
// calls (BindRole, Authorize, HasRoleBinding) with the enforcer's lock,
// coredb.LockOf, and an app that touches the policy directly must hold that
// same lock: RLock for a read, Lock for a write. Enforcer's methods do so,
// one lock per call. The underlying enforcer is deliberately not embedded,
// so no policy call can bypass the lock by being promoted; Core hands it out
// for core's own functions, which take the lock themselves. A
// casbin.SyncedEnforcer would not do here, because its mutex is separate
// from LockOf's, so core's sign-in bind and an app write would not exclude
// each other.
//
// That lock covers one call and is not reentrant. A change made of several,
// such as Unbind's count and removal, or the organizations API's bind and
// re-read, also holds the binding lock (Atomically), so two of them never
// interleave. Never call a core function that takes LockOf (BindRole,
// Authorize, HasRoleBinding, RoleBindingsOf) while holding it by hand.
//
// The policy is also kept equal to the stored one across API pods
// (IMM-2194): WatchPolicy, LoadPolicy's off-lock read and the advisory half
// of Atomically are in rbac_sync.go, which says how.
type Enforcer struct {
	e        *casbin.Enforcer
	bindings sync.Mutex

	// pool is the database the policy is stored in. It is set by
	// AdoptEnforcer; an enforcer without one (NewMemoryEnforcer) has no
	// other pod to share the policy with, so Atomically takes only the
	// in-process lock and WatchPolicy refuses (rbac_sync.go).
	pool *pgxpool.Pool
	sync policySync

	// gen counts the writes made through this enforcer, under the write
	// lock. LoadPolicy compares it before and after its read of the table,
	// to know whether a local write landed in between.
	gen uint64
	// loadMu serialises calls to the adapter's LoadPolicy: core's adapter
	// sets a field on every load with no lock of its own, and the listener,
	// Atomically and a read that timed out can overlap.
	loadMu  sync.Mutex
	loadSeq uint64 // reads begun, under loadMu
	// swappedSeq is the latest read whose rules were swapped in, under the
	// write lock: a read that finishes after a later one does not swap in.
	swappedSeq uint64
}

// WrapEnforcer wraps core's enforcer e for the app's use.
func WrapEnforcer(e *casbin.Enforcer) *Enforcer { return &Enforcer{e: e} }

// Core returns the underlying enforcer, for core's own functions (BindRole,
// Authorize, HasRoleBinding, and the Deps.Enforcer hand-off), which hold
// coredb.LockOf themselves. Do not call the policy methods on it directly.
func (e *Enforcer) Core() *casbin.Enforcer { return e.e }

// read runs fn holding the enforcer's read lock.
func (e *Enforcer) read(fn func()) {
	l := coredb.LockOf(e.e)
	l.RLock()
	defer l.RUnlock()
	fn()
}

// write runs fn holding the enforcer's write lock.
func (e *Enforcer) write(fn func()) {
	l := coredb.LockOf(e.e)
	l.Lock()
	defer l.Unlock()
	e.gen++
	fn()
}

// Enforce is casbin's Enforce under the read lock.
func (e *Enforcer) Enforce(rvals ...interface{}) (ok bool, err error) {
	e.read(func() { ok, err = e.e.Enforce(rvals...) })
	return
}

// HasPolicy is casbin's HasPolicy under the read lock.
func (e *Enforcer) HasPolicy(params ...interface{}) (ok bool, err error) {
	e.read(func() { ok, err = e.e.HasPolicy(params...) })
	return
}

// HasGroupingPolicy is casbin's HasGroupingPolicy under the read lock.
func (e *Enforcer) HasGroupingPolicy(params ...interface{}) (ok bool, err error) {
	e.read(func() { ok, err = e.e.HasGroupingPolicy(params...) })
	return
}

// GetPolicy is casbin's GetPolicy under the read lock.
func (e *Enforcer) GetPolicy() (rules [][]string, err error) {
	e.read(func() { rules, err = e.e.GetPolicy() })
	return
}

// GetFilteredPolicy is casbin's GetFilteredPolicy under the read lock.
func (e *Enforcer) GetFilteredPolicy(fieldIndex int, fieldValues ...string) (rules [][]string, err error) {
	e.read(func() { rules, err = e.e.GetFilteredPolicy(fieldIndex, fieldValues...) })
	return
}

// GetGroupingPolicy is casbin's GetGroupingPolicy under the read lock.
func (e *Enforcer) GetGroupingPolicy() (rules [][]string, err error) {
	e.read(func() { rules, err = e.e.GetGroupingPolicy() })
	return
}

// GetFilteredGroupingPolicy is casbin's GetFilteredGroupingPolicy under the
// read lock.
func (e *Enforcer) GetFilteredGroupingPolicy(fieldIndex int, fieldValues ...string) (rules [][]string, err error) {
	e.read(func() { rules, err = e.e.GetFilteredGroupingPolicy(fieldIndex, fieldValues...) })
	return
}

// AddPolicy is casbin's AddPolicy under the write lock.
func (e *Enforcer) AddPolicy(params ...interface{}) (added bool, err error) {
	e.write(func() { added, err = e.e.AddPolicy(params...) })
	return
}

// RemovePolicy is casbin's RemovePolicy under the write lock.
func (e *Enforcer) RemovePolicy(params ...interface{}) (removed bool, err error) {
	e.write(func() { removed, err = e.e.RemovePolicy(params...) })
	return
}

// AddGroupingPolicy is casbin's AddGroupingPolicy under the write lock.
func (e *Enforcer) AddGroupingPolicy(params ...interface{}) (added bool, err error) {
	e.write(func() { added, err = e.e.AddGroupingPolicy(params...) })
	return
}

// RemoveGroupingPolicy is casbin's RemoveGroupingPolicy under the write lock.
func (e *Enforcer) RemoveGroupingPolicy(params ...interface{}) (removed bool, err error) {
	e.write(func() { removed, err = e.e.RemoveGroupingPolicy(params...) })
	return
}

// RemoveFilteredGroupingPolicy is casbin's RemoveFilteredGroupingPolicy
// under the write lock.
func (e *Enforcer) RemoveFilteredGroupingPolicy(fieldIndex int, fieldValues ...string) (removed bool, err error) {
	e.write(func() { removed, err = e.e.RemoveFilteredGroupingPolicy(fieldIndex, fieldValues...) })
	return
}

// LoadPolicy replaces the in-memory policy with the stored one. The read of
// the table runs OFF the enforcer's lock and is bounded by
// PolicyWriteTimeout; only the swap holds the write lock, and it is a
// handful of assignments that cannot fail halfway: each assertion's rules
// are replaced by those of a complete model built off-lock, as casbin's own
// load replaces its model. Core's adapter reads with context.Background(),
// so a read under the lock could stall every Enforce for as long as a full
// pool or a hung database took. A read that times out leaves the policy as
// it was and returns an error.
//
// Reads are serialised and numbered; one that finishes after a later read
// was swapped in is dropped, so an older policy never replaces a newer one.
//
// A write made through this enforcer between the start of the read and the
// swap would be overwritten by rules read before it, so a removed binding
// would come back. The swap therefore checks the write count taken when the
// read began and, if it moved, reads again (a few times, then an error).
// A write made by another pod in that window is covered by its own
// notification, which reloads again.
func (e *Enforcer) LoadPolicy() error {
	ad := e.e.GetAdapter()
	if ad == nil {
		return nil // an enforcer with no storage has nothing to load
	}
	timeout := e.sync.loadTimeout
	if timeout <= 0 {
		timeout = PolicyWriteTimeout
	}
	for attempt := 0; attempt < loadAttempts; attempt++ {
		var fresh model.Model
		var gen uint64
		e.read(func() { fresh, gen = e.e.GetModel().Copy(), e.gen })
		fresh.ClearPolicy()
		type result struct {
			seq uint64
			err error
		}
		done := make(chan result, 1)
		go func() { // abandoned, not interrupted, on a timeout
			e.loadMu.Lock()
			defer e.loadMu.Unlock()
			e.loadSeq++
			done <- result{e.loadSeq, ad.LoadPolicy(fresh)}
		}()
		var seq uint64
		select {
		case r := <-done:
			if r.err != nil {
				return fmt.Errorf("load the policy: %w", r.err)
			}
			seq = r.seq
		case <-time.After(timeout):
			return fmt.Errorf("load the policy: no answer in %v", timeout)
		}
		if e.sync.beforeSwap != nil {
			e.sync.beforeSwap(seq)
		}
		var err error
		stale := false
		l := coredb.LockOf(e.e)
		l.Lock()
		if e.gen != gen {
			stale = true
		} else if seq < e.swappedSeq {
			// A read begun after this one has been swapped in already.
		} else {
			e.swappedSeq = seq
			m := e.e.GetModel()
			for _, sec := range []string{"p", "g"} {
				for ptype, as := range m[sec] {
					if f, ok := fresh[sec][ptype]; ok {
						as.Policy, as.PolicyMap = f.Policy, f.PolicyMap
					}
				}
			}
			err = e.e.BuildRoleLinks()
		}
		l.Unlock()
		if stale {
			continue
		}
		if err != nil {
			return fmt.Errorf("swap in the loaded policy: %w", err)
		}
		return nil
	}
	return fmt.Errorf("load the policy: a local write landed during %d reads in a row", loadAttempts)
}

// loadAttempts is how many times LoadPolicy reads again after a local write
// landed during its read.
const loadAttempts = 5

// addGroupingInMemory adds a g rule to the loaded policy only, under the
// write lock, and rebuilds the role links.
func (e *Enforcer) addGroupingInMemory(rule []string) (err error) {
	e.write(func() {
		if err = e.e.GetModel().AddPolicy("g", "g", rule); err != nil {
			return
		}
		err = e.e.BuildRoleLinks()
	})
	return
}

// Atomically runs fn holding the binding lock, so no other compound
// binding change (another Atomically, or Unbind) runs until it returns,
// in this pod or in any other (IMM-2194). Single reads and writes do not
// take it, so authorization is never held up by it. fn must not call
// Unbind or Atomically, which take the same lock.
//
// The lock is two locks. The in-process mutex queues the callers of one
// enforcer, so at most one of them waits on the database. The database lock
// is a Postgres advisory lock (policyLockKey), taken in a transaction held
// open for the length of fn and released by its rollback, so it also goes
// if the pod dies. A waiter does not sit on the lock: it tries
// (pg_try_advisory_xact_lock), and when another pod holds it gives the pool
// connection back and tries again shortly. A blocking wait would park one
// pool connection per waiting enforcer, and the holder needs one to run fn
// (TestClaimFirstAdminRace starved a small pool that way, with twelve
// enforcers on one); a connection of its own per call would instead add a
// server connection per call to the database's limit. Once the lock is held
// the policy is reloaded from the table, because the pod that held the lock
// before this one may have written after this pod last heard (the
// notification takes a moment), and fn reads the policy to decide. An
// enforcer with no pool takes only the mutex.
//
// ErrBindingLock has two timings. Before fn runs it means the lock was not
// taken and nothing was done. AFTER fn returned nil it means the lock
// transaction died while fn ran: fn's writes are committed, another pod may
// have run alongside it, and the change was not made exclusively. A caller
// must not retry blindly; it should read the policy again and decide.
func (e *Enforcer) Atomically(fn func() error) error {
	e.bindings.Lock()
	defer e.bindings.Unlock()
	if e.pool == nil {
		return fn()
	}
	ctx, cancel := context.WithTimeout(context.Background(), bindingLockTimeout)
	defer cancel()
	var tx pgx.Tx
	for {
		t, err := e.pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("%w: begin: %w", ErrBindingLock, err)
		}
		var got bool
		if err := t.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, policyLockKey).Scan(&got); err != nil {
			_ = t.Rollback(context.WithoutCancel(ctx))
			return fmt.Errorf("%w: take the advisory lock: %w", ErrBindingLock, err)
		}
		if got {
			tx = t
			break
		}
		_ = t.Rollback(context.WithoutCancel(ctx))
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: another pod held it for %v", ErrBindingLock, bindingLockTimeout)
		case <-time.After(lockRetry):
		}
	}
	// Ending the transaction releases the advisory lock. It must run even
	// when ctx is done.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := e.LoadPolicy(); err != nil {
		return fmt.Errorf("%w: reload the policy: %w", ErrBindingLock, err)
	}
	if err := fn(); err != nil {
		return err
	}
	// The lock lives as long as this transaction. If its connection died
	// during fn the lock was gone and another pod may have run meanwhile, so
	// the change must not be reported as made under the lock.
	checkCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if _, err := tx.Exec(checkCtx, `SELECT 1`); err != nil {
		return fmt.Errorf("%w: the lock transaction ended before the change did: %w", ErrBindingLock, err)
	}
	return nil
}

// NewEnforcer builds the app's enforcer over core's db.NewEnforcer: the
// RBAC-with-domains model, the role graph of the roles package reconciled
// into the policy, and, when adminSub is not empty, the binding of adminSub
// to the Admin role in the global domain. Every adapter write is bounded by
// PolicyWriteTimeout.
//
// The role definitions in the database are reconciled to the code: missing
// ones are added and any other p rule is removed, so a permission dropped
// from a role stops applying on the next start. Running it again over the
// same pool (a restart) writes nothing. The admin binding is only ever
// added: changing adminSub does not revoke the previous admin.
//
// Core binds adminSub but does not record the instance bootstrap claim
// (IMM-2246); NewEnforcer does, so a later ClaimFirstAdmin loses. The claim
// also refuses while any global Admin binding exists, so the order of the
// two does not matter.
func NewEnforcer(ctx context.Context, pool *pgxpool.Pool, adminSub string) (*Enforcer, error) {
	ce, err := coredb.NewEnforcer(ctx, pool, adminSub, rolegraph.Roles(), coredb.WithPolicyWriteTimeout(PolicyWriteTimeout))
	if err != nil {
		return nil, err
	}
	return AdoptEnforcer(ctx, pool, ce, adminSub)
}

// AdoptEnforcer is NewEnforcer's second half, for an enforcer core built
// (app.Deps.Enforcer, from app.Options.Roles and PolicyWriteTimeout): it
// records the bootstrap claim for adminSub, which core does not, and wraps
// the enforcer. adminSub is the one core bound.
func AdoptEnforcer(ctx context.Context, pool *pgxpool.Pool, ce *casbin.Enforcer, adminSub string) (*Enforcer, error) {
	if adminSub != "" {
		// The instance has now had an Admin, for good (IMM-2246).
		if err := markBootstrapped(ctx, pool, adminSub); err != nil {
			return nil, fmt.Errorf("bootstrap admin %q: %w", adminSub, err)
		}
	}
	e := WrapEnforcer(ce)
	e.pool = pool
	return e, nil
}

// PolicyWriteTimeout bounds each write the adapter makes. The enforcer
// holds its write lock while the adapter writes, and every authorization
// decision waits on that lock, so a hung database must fail the write
// rather than stall every request.
const PolicyWriteTimeout = 5 * time.Second

// checkAdminSub refuses an admin subject that cannot be an OIDC sub.
func checkAdminSub(sub string) error {
	if isRoleName(sub) {
		return ErrSubjectIsRole
	}
	if strings.Contains(sub, "@") {
		return ErrAdminSubIsEmail
	}
	return nil
}

// bindAdmin binds adminSub to the Admin role in the global domain.
func bindAdmin(e *Enforcer, adminSub string) error {
	if _, err := e.AddGroupingPolicy(adminSub, AdminRole, Global); err != nil {
		return err
	}
	return nil
}

// Scope is where a request acts, as Casbin domains: a project's (its id)
// and the organization's it belongs to (OrganizationDomain). Either may be
// empty, and Project may be Global, which names no project. The zero Scope
// is the global domain alone.
//
// Nothing here checks that Organization is the organization Project is in:
// a Scope pairing a project with another organization would let that
// organization's bindings act in the project. So a Scope must come from
// the database, never from the request: the guard's resolved value
// (server.AuthScopeFromContext), or a project row's own id and
// organization_id read together.
type Scope struct {
	Project      string
	Organization string
}

// ErrBadScope is returned for a Scope whose Project is an organization's
// domain, or whose Organization is not one, so one kind of domain can never
// be checked as the other.
var ErrBadScope = errors.New("scope names the wrong kind of domain")

// check refuses a Scope that mixes the kinds of domain up.
func (s Scope) check() error {
	if strings.HasPrefix(s.Project, orgDomainPrefix) {
		return fmt.Errorf("%w: project %q is an organization's domain", ErrBadScope, s.Project)
	}
	if s.Organization != "" && !IsOrganizationDomain(s.Organization) {
		return fmt.Errorf("%w: organization %q is not an organization's domain", ErrBadScope, s.Organization)
	}
	return nil
}

// domains is the chain a request in s is checked against, most specific
// first: the project's domain, its organization's, then global. A domain s
// leaves empty is skipped, and global is always last and never repeated.
func (s Scope) domains() []string {
	out := make([]string, 0, 3)
	if s.Project != "" && s.Project != Global {
		out = append(out, s.Project)
	}
	if s.Organization != "" {
		out = append(out, s.Organization)
	}
	return append(out, Global)
}

// Authorize reports whether sub may act on object with action in project,
// checking project's domain and then the global one. It is AuthorizeIn
// with no organization.
func Authorize(e *Enforcer, sub, project, object, action string) (bool, error) {
	return AuthorizeIn(e, sub, Scope{Project: project}, object, action)
}

// AuthorizeIn reports whether sub may act on object with action in scope.
// A binding in the project's own domain applies there; one in its
// organization's domain applies in every project of that organization; a
// binding in the global domain applies everywhere. So each domain of the
// chain is checked in turn (Scope.domains), and any one granting is
// enough. It denies, with an error, an empty subject, one that is a role
// name, and a scope that mixes the kinds of domain up. Every error is a
// denial. scope must come from the database (see Scope): AuthorizeIn
// trusts that its project is in its organization.
func AuthorizeIn(e *Enforcer, sub string, scope Scope, object, action string) (bool, error) {
	if sub == "" {
		return false, ErrEmptySubject
	}
	if isRoleName(sub) {
		return false, fmt.Errorf("%w: %q", ErrSubjectIsRole, sub)
	}
	if err := scope.check(); err != nil {
		return false, err
	}
	for _, dom := range scope.domains() {
		if dom == Global {
			ok, err := authorizeGlobal(e, sub, object, action)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
			continue
		}
		ok, err := e.Enforce(sub, dom, object, action)
		if err != nil {
			return false, fmt.Errorf("enforce %s on %s/%s in %s: %w", sub, object, action, dom, err)
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// authorizeGlobal is the global step of AuthorizeIn (IMM-2254). The global
// domain grants only through a global Admin binding, and then only what the
// Admin role's own p rules hold, as AuthorizeRole reads them. A stored
// global binding of any other role grants nothing: no route writes one and
// CanGrant refuses it, so one can only have been written by hand into
// casbin_rule, where it would otherwise read every organization.
func authorizeGlobal(e *Enforcer, sub, object, action string) (bool, error) {
	bound, err := e.HasGroupingPolicy(sub, AdminRole, Global)
	if err != nil {
		return false, fmt.Errorf("read global binding of %s: %w", sub, err)
	}
	if !bound {
		return false, nil
	}
	ok, err := e.HasPolicy(AdminRole, object, action, Global)
	if err != nil {
		return false, fmt.Errorf("read policy of %s on %s/%s: %w", AdminRole, object, action, err)
	}
	return ok, nil
}

// GlobalBinding is a role a subject is bound to in the global domain.
type GlobalBinding struct {
	Subject string
	Role    string
}

// GlobalBindingsOfOtherRoles returns every stored global binding of a role
// other than Admin, sorted by subject and then role. AuthorizeIn ignores each of them (IMM-2254), so the server logs them
// at startup rather than deleting them: they can only have been written by
// hand.
func GlobalBindingsOfOtherRoles(e *Enforcer) ([]GlobalBinding, error) {
	rules, err := e.GetFilteredGroupingPolicy(2, Global)
	if err != nil {
		return nil, fmt.Errorf("read global bindings: %w", err)
	}
	var out []GlobalBinding
	for _, r := range rules {
		if len(r) < 3 {
			return nil, fmt.Errorf("binding in global has %d fields, want 3: %v", len(r), r)
		}
		if r[1] != AdminRole {
			out = append(out, GlobalBinding{Subject: r[0], Role: r[1]})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Subject != out[j].Subject {
			return out[i].Subject < out[j].Subject
		}
		return out[i].Role < out[j].Role
	})
	return out, nil
}

// Grant errors, each a refusal of CanGrant.
var (
	// ErrNotGrantable is returned for a role no user may be bound to (a
	// token role, or a name that is not a role).
	ErrNotGrantable = errors.New("role cannot be bound to a user")
	// ErrScopeTooNarrow is returned for a role bound in a narrower domain
	// than its scope, such as Admin in an organization.
	ErrScopeTooNarrow = errors.New("role cannot be bound in this domain")
	// ErrGlobalRoleNotAdmin is returned for any role but Admin bound in the
	// global domain (IMM-2254): the global domain grants only through Admin
	// (AuthorizeIn), so such a binding would grant nothing.
	ErrGlobalRoleNotAdmin = errors.New("only Admin can be bound globally")
)

// GrantDomain is the domain a binding made in scope is written in: the
// most specific one scope names.
func GrantDomain(scope Scope) string {
	return scope.domains()[0]
}

// CanGrant reports whether granter may bind role to someone, themselves
// included, in scope's most specific domain (GrantDomain). It is what a
// route that writes a binding asks first, so a role can never be laundered
// up through a binding:
//
//   - role must be a user role: never a token role.
//   - role's scope must be at least as wide as the domain: a global role
//     (Admin) only globally, an organization role in an organization, a
//     project role anywhere but globally.
//   - no role but Admin is bound globally (ErrGlobalRoleNotAdmin), since the
//     global domain grants only through Admin (IMM-2254).
//   - granter must hold RoleBindings: Create in scope.
//   - granter must hold, in scope, every permission role grants. So an
//     Organization Admin can grant at most Organization Admin, and only in
//     its own organization and that organization's projects.
//
// scope must come from the database, never from the request (see Scope):
// CanGrant trusts that its project is in its organization, and a mispaired
// scope would let an organization's admin bind roles in another
// organization's project. It does not check the grantee either: the caller
// refuses a role name or a token subject as the one being bound.
//
// The answer is false with an error saying why for the first two, which are
// about the request rather than the granter, and for a scope AuthorizeIn
// refuses; false with no error for the last two. Every error is a refusal.
func CanGrant(e *Enforcer, granter string, scope Scope, roleName string) (bool, error) {
	r := roleByName(roleName)
	if r == nil || r.token {
		return false, fmt.Errorf("%w: %q", ErrNotGrantable, roleName)
	}
	if GrantDomain(scope) == Global && r.name != AdminRole {
		return false, fmt.Errorf("%w: %s", ErrGlobalRoleNotAdmin, r.name)
	}
	if domainScope(GrantDomain(scope)) < r.scope {
		return false, fmt.Errorf("%w: %s is a %s role, not bindable in %s", ErrScopeTooNarrow, r.name, r.scope, GrantDomain(scope))
	}
	return holdsGrantPermissions(e, granter, scope, r)
}

// holdsGrantPermissions is the part of CanGrant about the granter rather than
// the request: RoleBindings: Create in scope, and every permission r grants.
// Unbind uses it alone for a stray binding in a place too narrow for its role.
func holdsGrantPermissions(e *Enforcer, granter string, scope Scope, r *role) (bool, error) {
	ok, err := AuthorizeIn(e, granter, scope, "RoleBindings", "Create")
	if err != nil || !ok {
		return false, err
	}
	for _, p := range flatten(r.name) {
		ok, err := AuthorizeIn(e, granter, scope, p.resource, p.action)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// domainScope is the kind of domain d is.
func domainScope(d string) scope {
	switch {
	case d == Global:
		return globalScope
	case IsOrganizationDomain(d):
		return organizationScope
	}
	return projectScope
}

// AuthorizeRole reports whether role itself grants object with action: a
// role definition in the enforcer's loaded policy, the same p rules a
// binding draws from. It is how a project token is authorized: the token's
// row is its binding, so there is no g rule to consult, and the caller
// checks the token's project. It denies, with an error, a name that is not
// a role. Every error is a denial.
func AuthorizeRole(e *Enforcer, role, object, action string) (bool, error) {
	if !isRoleName(role) {
		return false, fmt.Errorf("%q is not a role", role)
	}
	ok, err := e.HasPolicy(role, object, action, Global)
	if err != nil {
		return false, fmt.Errorf("read policy of %s on %s/%s: %w", role, object, action, err)
	}
	return ok, nil
}

// HasRoleBinding reports whether sub is bound to any role in any domain:
// the global domain or a project's. It is the sign-in gate: a subject with
// no binding at all is refused before a session is created. It reads the
// enforcer's loaded policy, the same policy Authorize decides from. It
// refuses, with an error, an empty subject or one that is a role name, so
// a role can never sign in as itself. Every error is a refusal.
func HasRoleBinding(e *Enforcer, sub string) (bool, error) {
	if sub == "" {
		return false, ErrEmptySubject
	}
	if isRoleName(sub) {
		return false, fmt.Errorf("%w: %q", ErrSubjectIsRole, sub)
	}
	rules, err := e.GetFilteredGroupingPolicy(0, sub)
	if err != nil {
		return false, fmt.Errorf("read bindings of %s: %w", sub, err)
	}
	return len(rules) > 0, nil
}

// Binding is one role a subject is bound to, and the domain it is bound in:
// Global or a project's ID.
type Binding struct {
	Role   string
	Domain string
}

// RoleBindingsOf returns every role sub is bound to, in every domain,
// sorted by domain and then role. It reads the enforcer's loaded policy,
// the same policy Authorize decides from. A subject with no binding gets an
// empty, non-nil slice. Like HasRoleBinding it refuses, with an error, an
// empty subject or one that is a role name.
func RoleBindingsOf(e *Enforcer, sub string) ([]Binding, error) {
	if sub == "" {
		return nil, ErrEmptySubject
	}
	if isRoleName(sub) {
		return nil, fmt.Errorf("%w: %q", ErrSubjectIsRole, sub)
	}
	rules, err := e.GetFilteredGroupingPolicy(0, sub)
	if err != nil {
		return nil, fmt.Errorf("read bindings of %s: %w", sub, err)
	}
	out := make([]Binding, 0, len(rules))
	for _, r := range rules {
		// A g rule is (subject, role, domain).
		if len(r) < 3 {
			return nil, fmt.Errorf("binding of %s has %d fields, want 3: %v", sub, len(r), r)
		}
		out = append(out, Binding{Role: r[1], Domain: r[2]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Domain != out[j].Domain {
			return out[i].Domain < out[j].Domain
		}
		return out[i].Role < out[j].Role
	})
	return out, nil
}

// ErrGlobalDomain is returned by RemoveProjectBindings for the global
// domain, an empty one, or an organization's: none of those is a project's.
var ErrGlobalDomain = errors.New("not a project domain")

// RemoveProjectBindings removes every role binding made in project's
// domain, for when the project is deleted, so nobody keeps a binding to a
// project that no longer exists (HasRoleBinding would still let them sign
// in). It refuses the global domain. Role definitions are all in the global
// domain, so none is touched.
func RemoveProjectBindings(e *Enforcer, project string) error {
	if project == "" || project == Global || strings.HasPrefix(project, orgDomainPrefix) {
		return fmt.Errorf("%w: %q", ErrGlobalDomain, project)
	}
	if _, err := e.RemoveFilteredGroupingPolicy(2, project); err != nil {
		return fmt.Errorf("%w: remove bindings in %s: %w", ErrPolicyWrite, project, err)
	}
	return nil
}
