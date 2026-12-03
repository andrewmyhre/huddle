package db

import (
	"context"
	"errors"
	"fmt"
)

// PersonalDomainFinder says which of a set of RBAC domains belong to a
// personal organization (IMM-2733): the domain of the organization itself
// ("org:<id>") or the id of a project inside one. OrganizationStore
// implements it with one query.
type PersonalDomainFinder interface {
	PersonalDomains(ctx context.Context, domains []string) ([]string, error)
}

// NoPersonalDomains is a PersonalDomainFinder that finds none: every binding
// counts as invited. It is the explicit opt-in for test rigs with no
// database; production wiring must use OrganizationStore.
type NoPersonalDomains struct{}

// PersonalDomains implements PersonalDomainFinder, returning none.
func (NoPersonalDomains) PersonalDomains(context.Context, []string) ([]string, error) {
	return nil, nil
}

// ErrNoPersonalDomains is returned by HasInvitedBinding when it has no
// PersonalDomainFinder: with no way to tell a personal binding from an
// invited one the rule cannot be applied, so it refuses.
var ErrNoPersonalDomains = errors.New("no personal domain finder")

// HasInvitedBinding is the invite-only gate's question (IMM-2735, plan step
// 3c of docs/personal-organization.md): does sub hold a binding that
// someone granted? It is HasRoleBinding with the bindings in personal
// organizations ignored, both the organization's own domain and the domains
// of the projects in it. Every user gets a personal Owner binding on their
// own organization the first time they ask for one, so counting it would
// let anyone who signs in once past the gate forever, and make removing a
// user's last invited binding stop taking access away.
//
// Any binding in any other domain counts: the global one, an organization
// the user was added to, a project in one. It refuses an empty subject or a
// role name like HasRoleBinding, and every error is a refusal, a failure to
// read the personal domains included.
func HasInvitedBinding(ctx context.Context, e *Enforcer, f PersonalDomainFinder, sub string) (bool, error) {
	if sub == "" {
		return false, ErrEmptySubject
	}
	if isRoleName(sub) {
		return false, fmt.Errorf("%w: %q", ErrSubjectIsRole, sub)
	}
	if f == nil {
		return false, ErrNoPersonalDomains
	}
	rules, err := e.GetFilteredGroupingPolicy(0, sub)
	if err != nil {
		return false, fmt.Errorf("read bindings of %s: %w", sub, err)
	}
	if len(rules) == 0 {
		return false, nil
	}
	domains := make([]string, 0, len(rules))
	for _, r := range rules {
		// A g rule is (subject, role, domain).
		if len(r) < 3 {
			return false, fmt.Errorf("binding of %s has %d fields, want 3: %v", sub, len(r), r)
		}
		// The global domain is never personal: answer from memory, so a
		// database failure cannot refuse an existing Admin.
		if r[2] == Global {
			return true, nil
		}
		domains = append(domains, r[2])
	}
	personal, err := f.PersonalDomains(ctx, domains)
	if err != nil {
		return false, fmt.Errorf("read personal domains of %s: %w", sub, err)
	}
	isPersonal := make(map[string]bool, len(personal))
	for _, d := range personal {
		isPersonal[d] = true
	}
	for _, d := range domains {
		if !isPersonal[d] {
			return true, nil
		}
	}
	return false, nil
}

// PersonalDomains implements PersonalDomainFinder: of domains, those that
// are the "org:<id>" domain of an organization with personal_owner set, or
// the id of a project whose organization has it set. A domain that matches
// no row (global, or a deleted organization's) is not returned.
func (s OrganizationStore) PersonalDomains(ctx context.Context, domains []string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `
SELECT d FROM unnest($1::text[]) AS d
WHERE EXISTS (SELECT 1 FROM organizations o
              WHERE o.personal_owner IS NOT NULL AND 'org:' || o.id::text = d)
   OR EXISTS (SELECT 1 FROM projects p JOIN organizations o ON o.id = p.organization_id
              WHERE o.personal_owner IS NOT NULL AND p.id::text = d)`, domains)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
