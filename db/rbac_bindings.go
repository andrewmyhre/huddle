package db

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
)

// Writing and removing role bindings through the organizations API
// (IMM-2184). Every write goes through Bind, which asks CanGrant, and every
// removal through Unbind, which asks RoleBindings: Delete; neither ever
// touches the global domain.

// Grantee and binding errors, each a refusal.
var (
	// ErrTokenSubject is returned for a grantee that is a project token's
	// subject (TokenSubjectPrefix and the token's id) or its created_by
	// actor (the prefix and its name). A token's role is its row
	// (AuthorizeRole), never a binding, so a binding to one would be a
	// second, unrevocable grant.
	ErrTokenSubject = errors.New("grantee is a project token")
	// ErrNotPermitted is returned when the caller lacks the permission a
	// binding change needs. It carries no detail of which permission.
	ErrNotPermitted = errors.New("not permitted to change this binding")
	// ErrNoOrganization is returned for a Scope with no organization: the
	// organizations API binds and unbinds only inside one.
	ErrNoOrganization = errors.New("scope names no organization")
	// ErrBadGrantee is returned for a grantee that is not shaped like a
	// user id: one with surrounding whitespace, or one shaped like an RBAC
	// domain (global, org: and anything, or a project's uuid).
	ErrBadGrantee = errors.New("grantee is not a user id")
	// ErrLastOrganizationOwner is returned by Unbind for the removal of an
	// organization's last Organization Owner binding, by anyone: the
	// global Admin included. Without an Owner nobody could manage the
	// organization's providers or delete it.
	ErrLastOrganizationOwner = errors.New("the organization's last Organization Owner binding")
	// ErrPolicyWrite wraps a failure to write a binding change to the
	// policy (the store, or the enforcer's copy of it): a fault, not a
	// refusal, so the caller answers it as one.
	ErrPolicyWrite = errors.New("write the policy")
)

// CheckGrantee refuses a subject that cannot be bound to a role: an empty
// one (or only spaces), one with surrounding whitespace ("Admin " is not a
// user, and would only look like the role), the name of a role (Casbin
// links every name to itself, so binding "Admin" to a role would be
// meaningless at best), a project token's subject or actor (anything with
// TokenSubjectPrefix, in any case), and anything shaped like an RBAC
// domain: global, org: and anything, or a uuid (a project's domain), in
// any case. CanGrant does not check the grantee; Bind calls this as well.
func CheckGrantee(sub string) error {
	if strings.TrimSpace(sub) == "" {
		return ErrEmptySubject
	}
	if sub != strings.TrimSpace(sub) {
		return fmt.Errorf("%w: %q has surrounding whitespace", ErrBadGrantee, sub)
	}
	if isRoleName(sub) {
		return fmt.Errorf("%w: %q", ErrSubjectIsRole, sub)
	}
	lower := strings.ToLower(sub)
	if strings.HasPrefix(lower, TokenSubjectPrefix) {
		return fmt.Errorf("%w: %q", ErrTokenSubject, sub)
	}
	if lower == Global || strings.HasPrefix(lower, orgDomainPrefix) || isUUID(sub) {
		return fmt.Errorf("%w: %q is shaped like an RBAC domain", ErrBadGrantee, sub)
	}
	return nil
}

// isUUID reports whether s parses as a uuid, the shape of a project's
// domain.
func isUUID(s string) bool {
	var u pgtype.UUID
	return u.Scan(s) == nil && u.Valid
}

// Bind binds grantee to role in scope's most specific domain (GrantDomain)
// for granter, and reports whether the binding is new. It refuses a scope
// with no organization (ErrNoOrganization), a grantee CheckGrantee refuses,
// and anything CanGrant refuses: the CanGrant errors as they are, and a
// plain refusal as ErrNotPermitted.
//
// scope must come from the database, never from the request (see Scope):
// the guard's resolved organization, with, for a binding in a project, the
// project row's own id once the caller has checked the row is in that
// organization.
func Bind(e *Enforcer, granter string, scope Scope, grantee, role string) (bool, error) {
	if scope.Organization == "" {
		return false, ErrNoOrganization
	}
	if err := CheckGrantee(grantee); err != nil {
		return false, err
	}
	ok, err := CanGrant(e, granter, scope, role)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, ErrNotPermitted
	}
	added, err := e.AddGroupingPolicy(grantee, role, GrantDomain(scope))
	if err != nil {
		return false, fmt.Errorf("%w: bind %s to %s in %s: %w", ErrPolicyWrite, grantee, role, GrantDomain(scope), err)
	}
	return added, nil
}

// Unbind removes grantee's binding to role in scope's most specific domain
// (GrantDomain) for remover, and reports whether there was one. remover
// must hold RoleBindings: Delete in scope and CanGrant on role there
// (ErrNotPermitted otherwise): nobody removes a role they could not grant,
// so an Organization Admin cannot remove an Organization Owner, or a
// Provider Manager unless it is also one. A binding CanGrant calls
// too narrow for its role (ErrScopeTooNarrow: a stray organization role bound
// in a project) could never have been made legitimately, so only the
// scope-width check is skipped: the remover must still hold every permission
// of the role, so an Organization Admin cannot remove a stray Owner. The domain is always the organization's or one of its
// projects': a scope with no organization is refused (ErrNoOrganization),
// so Unbind never removes a global binding or another organization's,
// whatever names it is given. scope must come from the database, as for
// Bind.
//
// Nobody may remove an organization's last Organization Owner binding
// (ErrLastOrganizationOwner, with the binding left in place), a global
// Admin included. An organization with an Owner and no Organization Admin
// is fine. The count and the removal run under the binding lock
// (Atomically), so two removals cannot both see another Owner left:
// nothing is removed until the count says it may be.
//
// A removal the policy could not write is an error wrapping ErrPolicyWrite.
func Unbind(e *Enforcer, remover string, scope Scope, grantee, role string) (bool, error) {
	if scope.Organization == "" {
		return false, ErrNoOrganization
	}
	var removed bool
	err := e.Atomically(func() error {
		var err error
		removed, err = unbind(e, remover, scope, grantee, role)
		return err
	})
	return removed, err
}

// unbind is Unbind with the binding lock held.
func unbind(e *Enforcer, remover string, scope Scope, grantee, role string) (bool, error) {
	ok, err := AuthorizeIn(e, remover, scope, "RoleBindings", "Delete")
	if err != nil {
		return false, err
	}
	if !ok {
		return false, ErrNotPermitted
	}
	// With an organization in scope this is the project's domain or the
	// organization's, never Global (Scope.domains).
	domain := GrantDomain(scope)
	has, err := e.HasGroupingPolicy(grantee, role, domain)
	if err != nil {
		return false, fmt.Errorf("read binding of %s to %s in %s: %w", grantee, role, domain, err)
	}
	if !has {
		return false, nil
	}
	ok, err = CanGrant(e, remover, scope, role)
	if errors.Is(err, ErrScopeTooNarrow) {
		// A stray organization role in a project: skip only the scope-width
		// check, and still require every permission of the role.
		ok, err = holdsGrantPermissions(e, remover, scope, roleByName(role))
	}
	if err != nil {
		return false, err
	}
	if !ok {
		return false, ErrNotPermitted
	}
	if role == OrganizationOwnerRole && scope.Project == "" {
		owners, err := e.GetFilteredGroupingPolicy(1, OrganizationOwnerRole, domain)
		if err != nil {
			return false, fmt.Errorf("read Organization Owner bindings in %s: %w", domain, err)
		}
		others := 0
		for _, r := range owners {
			if r[0] != grantee {
				others++
			}
		}
		if others == 0 {
			return false, ErrLastOrganizationOwner
		}
	}
	removed, err := e.RemoveGroupingPolicy(grantee, role, domain)
	if err != nil {
		return false, fmt.Errorf("%w: unbind %s from %s in %s: %w", ErrPolicyWrite, grantee, role, domain, err)
	}
	return removed, nil
}

// LeaveProject removes every binding sub holds in the project's own domain
// and returns the roles removed (none when sub had no binding there). It
// reads and removes only project's domain: never an organization-level
// binding of sub's, a global one, or another subject's. project must be a
// project's domain (ErrGlobalDomain for global, an empty one or an
// organization's), and sub a plain user id (CheckGrantee), so a token's
// subject is refused.
//
// Anyone may leave, the only Project Manager included: the project is never
// orphaned, because Organization Manager, Admin and Owner inherit Project
// Manager and an organization always keeps an Owner (ErrLastOrganizationOwner).
// The read and the removal run under the binding lock (Atomically).
//
// There is no permission check here: leaving one's own binding needs no
// right to grant the role. A removal the policy could not write is an error
// wrapping ErrPolicyWrite.
func LeaveProject(e *Enforcer, sub, project string) ([]string, error) {
	if project == "" || project == Global || strings.HasPrefix(project, orgDomainPrefix) {
		return nil, fmt.Errorf("%w: %q", ErrGlobalDomain, project)
	}
	if err := CheckGrantee(sub); err != nil {
		return nil, err
	}
	var left []string
	err := e.Atomically(func() error {
		rules, err := e.GetFilteredGroupingPolicy(2, project)
		if err != nil {
			return fmt.Errorf("read bindings in %s: %w", project, err)
		}
		var roles []string
		for _, r := range rules {
			if len(r) < 3 {
				return fmt.Errorf("binding in %s has %d fields, want 3: %v", project, len(r), r)
			}
			if r[0] == sub {
				roles = append(roles, r[1])
			}
		}
		for _, role := range roles {
			if _, err := e.RemoveGroupingPolicy(sub, role, project); err != nil {
				return fmt.Errorf("%w: leave %s: remove %s from %s: %w", ErrPolicyWrite, project, sub, role, err)
			}
		}
		left = roles
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(left)
	return left, nil
}

// Revoke removes grantee's binding to role in domain with no permission
// check, for a caller that has just made it (the organizations API, when
// the organization turned out to be deleted while it bound). It refuses
// the global domain and an empty one. A removal the policy could not write
// is an error wrapping ErrPolicyWrite.
func Revoke(e *Enforcer, grantee, role, domain string) error {
	if domain == "" || domain == Global {
		return fmt.Errorf("%w: %q", ErrGlobalDomain, domain)
	}
	if _, err := e.RemoveGroupingPolicy(grantee, role, domain); err != nil {
		return fmt.Errorf("%w: revoke %s from %s in %s: %w", ErrPolicyWrite, grantee, role, domain, err)
	}
	return nil
}

// DomainBinding is one role binding: who, which role, and where.
type DomainBinding struct {
	Subject string
	Role    string
	Domain  string
}

// BindingsIn lists every role binding made in any of domains, sorted by
// domain, then subject, then role. It refuses the global domain and an
// empty one, so a listing for an organization never shows a global
// binding.
func BindingsIn(e *Enforcer, domains []string) ([]DomainBinding, error) {
	out := []DomainBinding{}
	for _, d := range domains {
		if d == "" || d == Global {
			return nil, fmt.Errorf("%w: %q", ErrGlobalDomain, d)
		}
		rules, err := e.GetFilteredGroupingPolicy(2, d)
		if err != nil {
			return nil, fmt.Errorf("read bindings in %s: %w", d, err)
		}
		for _, r := range rules {
			if len(r) < 3 {
				return nil, fmt.Errorf("binding in %s has %d fields, want 3: %v", d, len(r), r)
			}
			out = append(out, DomainBinding{Subject: r[0], Role: r[1], Domain: r[2]})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Domain != b.Domain {
			return a.Domain < b.Domain
		}
		if a.Subject != b.Subject {
			return a.Subject < b.Subject
		}
		return a.Role < b.Role
	})
	return out, nil
}

// RemoveOrganizationBindings removes every role binding made in the
// organization domain org, for when the organization is deleted, as
// RemoveProjectBindings does for a project: otherwise a member of a deleted
// organization would still pass the sign-in gate (HasRoleBinding). It
// refuses anything that is not an organization's domain. The organization's
// projects are already gone (the delete is refused while it has any), and
// their own bindings went with each project.
func RemoveOrganizationBindings(e *Enforcer, org string) error {
	if !IsOrganizationDomain(org) {
		return fmt.Errorf("%w: %q is not an organization's domain", ErrBadScope, org)
	}
	if _, err := e.RemoveFilteredGroupingPolicy(2, org); err != nil {
		return fmt.Errorf("%w: remove bindings in %s: %w", ErrPolicyWrite, org, err)
	}
	return nil
}

// ReloadBindings reloads the enforcer's in-memory policy from the store,
// for a binding written to the store directly in a transaction with another
// row (OrganizationStore.CreateOrganizationWithOwner). Every other binding
// write goes through the enforcer and writes the store itself, so a reload
// only ever adds what such a transaction committed.
func ReloadBindings(e *Enforcer) error {
	if err := e.LoadPolicy(); err != nil {
		return fmt.Errorf("%w: reload bindings: %w", ErrPolicyWrite, err)
	}
	return nil
}

// AddBindingInMemory adds the binding (grantee, role, domain) to the
// enforcer's loaded policy only, without writing the store: for a binding
// already committed there whose reload failed (ReloadBindings), so its
// holder is not left without it until the next restart. It refuses a
// grantee CheckGrantee refuses and a domain that is not an organization's.
func AddBindingInMemory(e *Enforcer, grantee, role, domain string) error {
	if err := CheckGrantee(grantee); err != nil {
		return err
	}
	if !IsOrganizationDomain(domain) {
		return fmt.Errorf("%w: %q is not an organization's domain", ErrBadScope, domain)
	}
	if err := e.addGroupingInMemory([]string{grantee, role, domain}); err != nil {
		return fmt.Errorf("%w: add binding in memory: %w", ErrPolicyWrite, err)
	}
	return nil
}

// SubjectsIn lists, sorted and without repeats, every subject bound to any
// role in a domain a request in scope is checked against: the project's, its
// organization's and the global one (IMM-2607). It is the candidate set for
// "who is a member of this project": a caller must still be authorized for
// whatever makes someone a member, since a binding alone grants nothing
// specific. A token's subject is a binding like any other here, and is left
// for the caller to drop.
func SubjectsIn(e *Enforcer, scope Scope) ([]string, error) {
	if err := scope.check(); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []string{}
	for _, d := range scope.domains() {
		rules, err := e.GetFilteredGroupingPolicy(2, d)
		if err != nil {
			return nil, fmt.Errorf("read bindings in %s: %w", d, err)
		}
		for _, r := range rules {
			if len(r) < 3 {
				return nil, fmt.Errorf("binding in %s has %d fields, want 3: %v", d, len(r), r)
			}
			if !seen[r[0]] {
				seen[r[0]] = true
				out = append(out, r[0])
			}
		}
	}
	sort.Strings(out)
	return out, nil
}
