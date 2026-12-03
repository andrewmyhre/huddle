package server

import (
	"errors"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
)

// errNoCeilingAuthorizer is TokenCeilingMissing with no authorizer: the
// ceiling cannot be checked, so it fails closed (a caller maps it to 403).
var errNoCeilingAuthorizer = errors.New("no authorizer to check the creator's permissions with")

// tokenCeilingScope is the Casbin scope a token's ceiling is checked in: the
// token's own scope (IMM-2837), never a wider one.
//
//   - project: the project's domain, its organization's and global, as every
//     project check is (projectOrganization is the project's organization_id,
//     read together with it).
//   - organization: the organization's domain and global. Nothing narrower: a
//     binding in one project of the organization does not let its holder mint
//     a token for them all.
//   - install: global only. A binding in an organization's domain, however
//     high, does not let its holder mint an install token.
func tokenCeilingScope(target db.TokenTarget, projectOrganization pgtype.UUID) (db.Scope, bool) {
	switch target.Scope {
	case db.TokenScopeProject:
		return db.Scope{Project: uuidString(target.ProjectID), Organization: organizationDomainOf(uuidString(projectOrganization))}, true
	case db.TokenScopeOrganization:
		return db.Scope{Organization: organizationDomainOf(uuidString(target.OrganizationID))}, true
	case db.TokenScopeInstall:
		return db.Scope{}, true
	}
	return db.Scope{}, false
}

// TokenCeilingMissing is the first of perms that creator does not hold in the
// token's own scope, or "" when they hold every one. perms is validated
// against the scope's allow-list first, so a name no token of the scope may
// hold is db.ErrProjectTokenPermission whatever the creator holds. The check
// is made once, at mint: a token keeps its set when its creator later loses a
// right (decision 2 of IMM-2836). projectOrganization is read only for a
// project token. A nil authorizer, or a target that is not a scope, is an
// error: the ceiling fails closed.
func TokenCeilingMissing(authz Authorizer, creator string, target db.TokenTarget, projectOrganization pgtype.UUID, perms []string) (string, error) {
	norm, err := db.NormalizeTokenPermissionsFor(target.Scope, perms)
	if err != nil {
		return "", err
	}
	if authz == nil {
		return "", errNoCeilingAuthorizer
	}
	scope, ok := tokenCeilingScope(target, projectOrganization)
	if !ok {
		return "", db.ErrTokenTarget
	}
	return ceilingMissing(authz, creator, scope, norm)
}
