package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
	rolegraph "github.com/andrewmyhre/huddle/roles"
)

// Project tokens (IMM-2149) are the credential a non-browser client sends as
// `Authorization: Bearer hgo_...`. A token belongs to one project and holds
// one role there, AgentClientRole; the project_tokens row is that binding.
// Only the secret's SHA-256 is stored, so the secret exists only in the
// answer that minted it.

// ProjectTokenPrefix starts every project token secret, so a leaked one is
// recognisable (and scannable) as a huddle-go credential.
const ProjectTokenPrefix = "hgo_"

// projectTokenBytes is how much randomness a secret carries.
const projectTokenBytes = 32

// projectTokenLen is the length of a secret: the prefix and 32 bytes in
// unpadded base64url (43 characters).
var projectTokenLen = len(ProjectTokenPrefix) + base64.RawURLEncoding.EncodedLen(projectTokenBytes)

// The roles a project token can hold, in its own project only (the
// role table in rbac.go). AgentClientRole, the default, starts
// conversations and reaches only the ones it started (ReadOwn, CreateOwn);
// ProjectAgentClientRole reaches every conversation of the project.
// ProjectFilesWriterRole copies files in (huddle-import, IMM-2457).
const (
	AgentClientRole        = rolegraph.AgentClient
	ProjectAgentClientRole = rolegraph.ProjectAgentClient
	ProjectFilesWriterRole = rolegraph.ProjectFilesWriter
)

// CustomTokenRole is the role of a token minted with a chosen permission set
// (IMM-2468). It is not a casbin role: there is no p rule under this name, so
// db.AuthorizeRole never answers for it, and a token holding it is decided
// from its own set (server.Token.Allows).
const CustomTokenRole = "Custom"

// TokenScope is where a token applies (IMM-2837, epic IMM-2836): one
// project, every project of one organization, or the whole install.
type TokenScope string

const (
	TokenScopeProject      TokenScope = "project"
	TokenScopeOrganization TokenScope = "organization"
	TokenScopeInstall      TokenScope = "install"
	// TokenScopeUser is a personal token (IMM-2871): it acts as one user, the
	// row's created_by, narrowed by the scopes it was minted with.
	TokenScopeUser TokenScope = "user"
)

// The scopes a personal token is minted with (IMM-2871), stored in the row's
// permissions. They are not permissions of the role graph: a personal token
// acts as its user, so the user's own roles decide what exists, and these
// only narrow it (server.personalRoutes names the routes each one opens).
const (
	// PersonalScopeReadSessions reads sessions, events, messages, attachments,
	// the files a session shows and the session and activity lists.
	PersonalScopeReadSessions = "read_sessions"
	// PersonalScopeSendMessages posts a message or prompt to a session.
	PersonalScopeSendMessages = "send_messages"
	// PersonalScopeManageWorkflows manages an organization's workflows: list,
	// read, create, change and delete them, and their steps, links and
	// inputs (IMM-3079).
	PersonalScopeManageWorkflows = "manage_workflows"
	// PersonalScopeRunWorkflows lists a project's workflows, starts and
	// cancels runs, and lists and reads them (IMM-3079).
	PersonalScopeRunWorkflows = "run_workflows"
)

// PersonalTokenScopes lists every scope a personal token may hold, in the
// order the UI shows them.
func PersonalTokenScopes() []string {
	return []string{PersonalScopeReadSessions, PersonalScopeSendMessages, PersonalScopeManageWorkflows, PersonalScopeRunWorkflows}
}

// PersonalTokenMaxLifetime is the longest a personal token may live from the
// moment it is minted; one must also expire (IMM-2871). It is the same bound
// as an install token's.
const PersonalTokenMaxLifetime = 365 * 24 * time.Hour

// PersonalTokenDefaultLifetime is what the UI offers by default.
const PersonalTokenDefaultLifetime = 30 * 24 * time.Hour

// InstallTokenMaxLifetime is the longest an install token may live from the
// moment it is minted; one must also expire (decision 4 of IMM-2836).
const InstallTokenMaxLifetime = 365 * 24 * time.Hour

// permissionGroup is the verbs of one resource, in the order the grid shows.
type permissionGroup struct {
	Resource string
	Verbs    []string
}

// grantable is every permission a project token may be given, grouped by
// resource, in the order the UI's grid shows them. It is an allow-list on
// purpose: a resource added to the role graph later is not grantable to a
// token until someone adds it here. Never in it: Secrets, ProjectEgress,
// ProjectMCPServers (a token must not register servers or reconnect a
// third-party account, IMM-2673) and RoleBindings, the Projects resource (a project's tokens are managed under
// Projects: Patch, so granting it would let a token mint tokens), and
// anything organization-scoped. The ceiling (the creator must hold each
// one in the project) is the server's check, not this table's.
var grantable = []permissionGroup{
	{"AgentConversations", []string{"Read", "ReadOwn", "Create", "Patch", "Delete"}},
	{"AgentMessages", []string{"Read", "ReadOwn", "Create", "CreateOwn", "Patch"}},
	{"Requests", []string{"Read", "ReadOwn", "Patch", "PatchOwn"}},
	{"ProjectFiles", []string{"Read", "Create", "Patch", "Delete"}},
}

// grantableOrganization is an organization token's allow-list: the project
// list, which applies in every project of the organization, plus
// Projects: Read and Projects: Create (the latter makes new projects, and no
// preset role holds it: only a custom organization token may, decision 3).
// Projects: Patch and Delete stay out, because a project's tokens and
// settings are managed under them.
var grantableOrganization = append(append([]permissionGroup{}, grantable...),
	permissionGroup{"Projects", []string{"Read", "Create"}})

// grantableInstall is an install token's allow-list: the operator reads the
// global Admin holds (IMM-2254 made the Admin read no conversation or file
// content, so none appears here: decision 1). Never in it: Secrets,
// RoleBindings, ProjectEgress, anything that manages tokens,
// Organizations: Delete or Users: Delete.
var grantableInstall = []permissionGroup{
	{"Organizations", []string{"Read"}},
	{"ActivityCounts", []string{"Read"}},
	{"Users", []string{"Read"}},
	{"InstallProviders", []string{"Read"}},
	{"InstallMCPServers", []string{"Read"}},
	{"HarnessImages", []string{"Read"}},
}

// grantableFor is scope's allow-list, nil for a scope that is not one.
func grantableFor(scope TokenScope) []permissionGroup {
	switch scope {
	case TokenScopeProject:
		return grantable
	case TokenScopeOrganization:
		return grantableOrganization
	case TokenScopeInstall:
		return grantableInstall
	}
	return nil
}

// GrantableTokenPermissionsFor lists every permission a custom token of scope
// may hold, as "Resource: Verb", in the grid's order. A scope that is not one
// has none.
func GrantableTokenPermissionsFor(scope TokenScope) []string {
	if scope == TokenScopeUser {
		return PersonalTokenScopes()
	}
	var out []string
	for _, g := range grantableFor(scope) {
		for _, v := range g.Verbs {
			out = append(out, g.Resource+": "+v)
		}
	}
	return out
}

// GrantableTokenPermissions lists every permission a custom project token may
// hold (GrantableTokenPermissionsFor the project scope).
func GrantableTokenPermissions() []string { return GrantableTokenPermissionsFor(TokenScopeProject) }

// SplitTokenPermission splits "Resource: Verb" into its two halves.
func SplitTokenPermission(p string) (resource, verb string, ok bool) {
	resource, verb, ok = strings.Cut(p, ": ")
	return resource, verb, ok && resource != "" && verb != ""
}

// NormalizeTokenPermissions is NormalizeTokenPermissionsFor a project token.
func NormalizeTokenPermissions(perms []string) ([]string, error) {
	return NormalizeTokenPermissionsFor(TokenScopeProject, perms)
}

// NormalizeTokenPermissionsFor validates a custom token's set and returns it
// sorted with no duplicates. Each entry must be one
// GrantableTokenPermissionsFor(scope) lists (anything else, Secrets: Create
// included, is ErrProjectTokenPermission), and the set may not be empty.
func NormalizeTokenPermissionsFor(scope TokenScope, perms []string) ([]string, error) {
	if len(perms) == 0 {
		return nil, fmt.Errorf("%w: choose at least one", ErrProjectTokenPermission)
	}
	allowed := map[string]bool{}
	for _, p := range GrantableTokenPermissionsFor(scope) {
		allowed[p] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range perms {
		if !allowed[p] {
			return nil, fmt.Errorf("%w: %q cannot be granted to a token of this scope", ErrProjectTokenPermission, p)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// IsProjectTokenRole reports whether role is one a project token may hold.
func IsProjectTokenRole(role string) bool {
	return role == AgentClientRole || role == ProjectAgentClientRole || role == ProjectFilesWriterRole
}

// TokenSubjectPrefix starts the created_by of what a token created, and the
// subject an rbac or access log line names a token by.
const TokenSubjectPrefix = "token:"

// projectTokenName is the shape the migration's CHECK enforces.
var projectTokenName = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// Errors MintProjectToken returns for a request it refuses before writing.
var (
	ErrProjectTokenName      = errors.New("token name must be 1-64 lowercase letters, digits, '.', '_' or '-', starting and ending with a letter or digit")
	ErrProjectTokenCreatedBy = errors.New("token creator is empty")
	ErrProjectTokenExpiry    = errors.New("token expiry is not in the future")
	ErrProjectTokenRole      = errors.New("token role must be Agent Client, Project Agent Client or Project Files Writer")
	// ErrProjectTokenPermission is a custom permission set that is empty or
	// names something a token may not hold (IMM-2468).
	ErrProjectTokenPermission = errors.New("token permissions are not valid")
	// ErrProjectTokenRoleAndPermissions is a request naming both a role and
	// a permission set: a token has one or the other.
	ErrProjectTokenRoleAndPermissions = errors.New("a token takes a role or a permission set, not both")
	// ErrTokenTarget is a token whose scope does not match the ids it names:
	// a project token takes a project only, an organization token an
	// organization only, an install token neither.
	ErrTokenTarget = errors.New("token scope does not match the project or organization it names")
	// ErrInstallTokenRole is an install token minted with a role: it holds a
	// chosen permission set only.
	ErrInstallTokenRole = errors.New("an install token holds a chosen permission set, not a role")
	// ErrTokenExpiryRequired is an install token with no expiry.
	ErrTokenExpiryRequired = errors.New("an install token must expire")
	// ErrTokenExpiryTooFar is an install token expiring more than
	// InstallTokenMaxLifetime after it is minted.
	ErrTokenExpiryTooFar = errors.New("an install token may live at most 365 days")
	// ErrPersonalTokenExpiryRequired is a personal token with no expiry.
	ErrPersonalTokenExpiryRequired = errors.New("a personal token must expire")
	// ErrPersonalTokenExpiryTooFar is a personal token expiring more than
	// PersonalTokenMaxLifetime after it is minted.
	ErrPersonalTokenExpiryTooFar = errors.New("a personal token may live at most 365 days")
)

// TokenActor is what a token's sessions and messages record as created_by:
// token:<name> for a project token, token:org:<organization id>:<name> for an
// organization's and token:install:<name> for an install token. Names are
// slugs and cannot hold a colon, so no prefix collides with a project token's
// name, and each keeps the TokenSubjectPrefix that sessionparticipants' "is
// it a token" check reads. The organization's id is part of an organization
// token's actor because two organizations may each have a token of the same
// name (names are unique per organization only), and an audit row or a
// session's created_by must tell them apart. A scope that is not one is read
// as a project's, the older shape.
func TokenActor(scope TokenScope, organizationID, name string) string {
	switch scope {
	case TokenScopeOrganization:
		return TokenSubjectPrefix + "org:" + organizationID + ":" + name
	case TokenScopeInstall:
		return TokenSubjectPrefix + "install:" + name
	}
	return TokenSubjectPrefix + name
}

// TokenTarget is where a minted token applies: its scope and the one id that
// scope names.
type TokenTarget struct {
	Scope          TokenScope
	ProjectID      pgtype.UUID
	OrganizationID pgtype.UUID
	// UserSubject is the user a personal token acts as (IMM-2871): the OIDC
	// subject, which is also the row's created_by. Empty for every other scope.
	UserSubject string
}

// UserTokenTarget is the target of a personal token of user.
func UserTokenTarget(user string) TokenTarget {
	return TokenTarget{Scope: TokenScopeUser, UserSubject: user}
}

// ProjectTokenTarget is the target of a token of one project.
func ProjectTokenTarget(project pgtype.UUID) TokenTarget {
	return TokenTarget{Scope: TokenScopeProject, ProjectID: project}
}

// OrganizationTokenTarget is the target of a token of every project of one
// organization.
func OrganizationTokenTarget(org pgtype.UUID) TokenTarget {
	return TokenTarget{Scope: TokenScopeOrganization, OrganizationID: org}
}

// InstallTokenTarget is the target of a token of the whole install.
func InstallTokenTarget() TokenTarget { return TokenTarget{Scope: TokenScopeInstall} }

// valid reports whether the target names exactly what its scope takes.
func (t TokenTarget) valid() bool {
	switch t.Scope {
	case TokenScopeProject:
		return t.ProjectID.Valid && !t.OrganizationID.Valid && t.UserSubject == ""
	case TokenScopeOrganization:
		return t.OrganizationID.Valid && !t.ProjectID.Valid && t.UserSubject == ""
	case TokenScopeInstall:
		return !t.ProjectID.Valid && !t.OrganizationID.Valid && t.UserSubject == ""
	case TokenScopeUser:
		return !t.ProjectID.Valid && !t.OrganizationID.Valid && t.UserSubject != ""
	}
	return false
}

// NewProjectTokenSecret returns a fresh secret: ProjectTokenPrefix and 32
// random bytes in unpadded base64url.
func NewProjectTokenSecret() (string, error) {
	b := make([]byte, projectTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random token bytes: %w", err)
	}
	return ProjectTokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// ValidProjectTokenShape reports whether s has the shape of a secret
// NewProjectTokenSecret mints. Anything else is never looked up.
func ValidProjectTokenShape(s string) bool {
	if len(s) != projectTokenLen || !strings.HasPrefix(s, ProjectTokenPrefix) {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s[len(ProjectTokenPrefix):])
	return err == nil && len(b) == projectTokenBytes
}

// HashProjectToken is what project_tokens.secret_sha256 stores for secret:
// the SHA-256 of the whole string, prefix included.
func HashProjectToken(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// ProjectTokenQueries is the storage MintProjectToken writes through.
// *sqlc.Queries satisfies it.
type ProjectTokenQueries interface {
	CreateProjectToken(ctx context.Context, arg sqlc.CreateProjectTokenParams) (sqlc.ProjectToken, error)
}

// MintProjectToken creates a token for project, named name, holding role
// (AgentClientRole when empty, or ProjectAgentClientRole), created by
// createdBy (the minting user's subject). A
// zero expiresAt never expires; otherwise it must be after now. It returns
// the secret, which is not stored anywhere and cannot be recovered: hand it
// to the caller once. The row carries only the secret's SHA-256.
//
// A name already used in the token's scope (revoked tokens included) fails on
// the table's unique constraint; the caller maps that to a conflict.
func MintProjectToken(ctx context.Context, q ProjectTokenQueries, project pgtype.UUID, name, role, createdBy string, expiresAt, now time.Time) (string, sqlc.ProjectToken, error) {
	return MintProjectTokenWith(ctx, q, project, name, role, nil, createdBy, expiresAt, now)
}

// MintProjectTokenWith is MintProjectToken for a token that may hold a chosen
// permission set instead of a role (IMM-2468). With a non-nil permissions the
// role must be empty: the token's role is CustomTokenRole and the set is
// validated by NormalizeTokenPermissions and stored on its row. The ceiling
// (the creator holds every one in the project) is the caller's check, made
// before this is called.
func MintProjectTokenWith(ctx context.Context, q ProjectTokenQueries, project pgtype.UUID, name, role string, permissions []string, createdBy string, expiresAt, now time.Time) (string, sqlc.ProjectToken, error) {
	return MintTokenWith(ctx, q, ProjectTokenTarget(project), name, role, permissions, createdBy, expiresAt, now)
}

// MintTokenWith is MintProjectTokenWith for a token of any scope (IMM-2837).
// A personal token (IMM-2871) is made by its user, holds a chosen set of
// PersonalTokenScopes (never a role), and must expire within
// PersonalTokenMaxLifetime.
// target says where it applies; what differs by scope:
//
//   - project: as MintProjectTokenWith always did.
//   - organization: the same three roles, or a custom set from the
//     organization allow-list (which adds Projects: Read and Create). Expiry
//     is optional.
//   - install: a custom set from the install allow-list only (a role is
//     ErrInstallTokenRole), and an expiry is required, no more than
//     InstallTokenMaxLifetime after now.
//
// The ceiling (the creator holds every permission in the token's own scope)
// is the caller's check, made before this is called; so is who may mint a
// token of the scope at all.
func MintTokenWith(ctx context.Context, q ProjectTokenQueries, target TokenTarget, name, role string, permissions []string, createdBy string, expiresAt, now time.Time) (string, sqlc.ProjectToken, error) {
	if !target.valid() {
		return "", sqlc.ProjectToken{}, ErrTokenTarget
	}
	if !projectTokenName.MatchString(name) {
		return "", sqlc.ProjectToken{}, ErrProjectTokenName
	}
	if target.Scope == TokenScopeInstall && permissions == nil {
		return "", sqlc.ProjectToken{}, ErrInstallTokenRole
	}
	if target.Scope == TokenScopeUser && permissions == nil {
		// A personal token holds chosen scopes, never a role.
		return "", sqlc.ProjectToken{}, ErrProjectTokenPermission
	}
	var stored []string
	if permissions != nil {
		if role != "" {
			return "", sqlc.ProjectToken{}, ErrProjectTokenRoleAndPermissions
		}
		var err error
		if stored, err = NormalizeTokenPermissionsFor(target.Scope, permissions); err != nil {
			return "", sqlc.ProjectToken{}, err
		}
		role = CustomTokenRole
	}
	if role == "" {
		role = AgentClientRole
	}
	if stored == nil && !IsProjectTokenRole(role) {
		return "", sqlc.ProjectToken{}, ErrProjectTokenRole
	}
	if createdBy == "" || (target.Scope == TokenScopeUser && createdBy != target.UserSubject) {
		// A personal token is made by the user it acts as, and by no one else.
		return "", sqlc.ProjectToken{}, ErrProjectTokenCreatedBy
	}
	if target.Scope == TokenScopeInstall && expiresAt.IsZero() {
		return "", sqlc.ProjectToken{}, ErrTokenExpiryRequired
	}
	if target.Scope == TokenScopeUser && expiresAt.IsZero() {
		return "", sqlc.ProjectToken{}, ErrPersonalTokenExpiryRequired
	}
	expires := pgtype.Timestamptz{}
	if !expiresAt.IsZero() {
		if !expiresAt.After(now) {
			return "", sqlc.ProjectToken{}, ErrProjectTokenExpiry
		}
		if target.Scope == TokenScopeInstall && expiresAt.After(now.Add(InstallTokenMaxLifetime)) {
			return "", sqlc.ProjectToken{}, ErrTokenExpiryTooFar
		}
		if target.Scope == TokenScopeUser && expiresAt.After(now.Add(PersonalTokenMaxLifetime)) {
			return "", sqlc.ProjectToken{}, ErrPersonalTokenExpiryTooFar
		}
		expires = pgtype.Timestamptz{Time: expiresAt, Valid: true}
	}
	secret, err := NewProjectTokenSecret()
	if err != nil {
		return "", sqlc.ProjectToken{}, err
	}
	var id pgtype.UUID
	if _, err := rand.Read(id.Bytes[:]); err != nil {
		return "", sqlc.ProjectToken{}, fmt.Errorf("read random token id: %w", err)
	}
	id.Bytes[6] = (id.Bytes[6] & 0x0f) | 0x40 // version 4
	id.Bytes[8] = (id.Bytes[8] & 0x3f) | 0x80 // RFC 4122 variant
	id.Valid = true
	row, err := q.CreateProjectToken(ctx, sqlc.CreateProjectTokenParams{
		ID: id, Scope: string(target.Scope), ProjectID: target.ProjectID, OrganizationID: target.OrganizationID,
		Name: name, SecretSha256: HashProjectToken(secret), Role: role, CreatedBy: createdBy, ExpiresAt: expires, Permissions: stored,
	})
	if err != nil {
		// The error is the database's and never quotes the secret: only
		// its hash was sent.
		return "", sqlc.ProjectToken{}, fmt.Errorf("create project token: %w", err)
	}
	return secret, row, nil
}

// ProjectTokenUsable reports whether t may authenticate at now: not
// revoked, and not expired (an expiry at or before now has passed). It
// returns the reason when it may not, for the operator's log.
func ProjectTokenUsable(t sqlc.ProjectToken, now time.Time) (bool, string) {
	if t.RevokedAt.Valid {
		return false, "revoked"
	}
	if t.ExpiresAt.Valid && !now.Before(t.ExpiresAt.Time) {
		return false, "expired"
	}
	return true, ""
}
