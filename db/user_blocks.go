package db

import (
	"fmt"
	"sort"
)

// The binding side of blocking a user (IMM-2256, docs/self-service-
// organizations.md 2.3). The users row carries the block; these three read
// and remove what the user holds in the policy. They are meant to run under
// Enforcer.Atomically, so a bind or an unbind cannot interleave between the
// last-Owner check and the removal.

// IsGlobalAdmin reports whether sub is bound to the Admin role in the global
// domain. A global binding of any other role is ignored by AuthorizeIn
// (IMM-2254) and so does not make anyone an Admin here either.
func IsGlobalAdmin(e *Enforcer, sub string) (bool, error) {
	if err := CheckGrantee(sub); err != nil {
		return false, err
	}
	ok, err := e.HasGroupingPolicy(sub, AdminRole, Global)
	if err != nil {
		return false, fmt.Errorf("read global binding of %s: %w", sub, err)
	}
	return ok, nil
}

// SoleOwnerOrganizations returns the domains of the organizations where sub
// holds an Organization Owner binding and no other Owner would remain,
// sorted. An Owner for whom ignore returns true (a blocked user, whose
// bindings are about to go too, or already did) does not count as
// remaining. ignore may be nil. A binding in a domain that is not an
// organization's is not an Owner binding and is skipped.
func SoleOwnerOrganizations(e *Enforcer, sub string, ignore func(owner string) bool) ([]string, error) {
	if err := CheckGrantee(sub); err != nil {
		return nil, err
	}
	mine, err := e.GetFilteredGroupingPolicy(0, sub)
	if err != nil {
		return nil, fmt.Errorf("read bindings of %s: %w", sub, err)
	}
	var out []string
	for _, r := range mine {
		if len(r) < 3 {
			return nil, fmt.Errorf("binding of %s has %d fields, want 3: %v", sub, len(r), r)
		}
		if r[1] != OrganizationOwnerRole || !IsOrganizationDomain(r[2]) {
			continue
		}
		owners, err := e.GetFilteredGroupingPolicy(1, OrganizationOwnerRole, r[2])
		if err != nil {
			return nil, fmt.Errorf("read Organization Owner bindings in %s: %w", r[2], err)
		}
		others := 0
		for _, o := range owners {
			if o[0] == sub || (ignore != nil && ignore(o[0])) {
				continue
			}
			others++
		}
		if others == 0 {
			out = append(out, r[2])
		}
	}
	sort.Strings(out)
	return out, nil
}

// RemoveBindingsOf removes every role binding sub holds, in every domain,
// and reports whether it held any. It refuses an empty subject, which the
// policy would read as "every subject", a role name, and anything else
// CheckGrantee refuses. A removal the policy could not write is an error
// wrapping ErrPolicyWrite.
func RemoveBindingsOf(e *Enforcer, sub string) (bool, error) {
	if err := CheckGrantee(sub); err != nil {
		return false, err
	}
	removed, err := e.RemoveFilteredGroupingPolicy(0, sub)
	if err != nil {
		return false, fmt.Errorf("%w: remove every binding of %s: %w", ErrPolicyWrite, sub, err)
	}
	return removed, nil
}
