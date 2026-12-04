package db

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	rolegraph "github.com/andrewmyhre/huddle/roles"
)

// These tests cover minting a token of each scope (IMM-2837, epic IMM-2836)
// without Postgres: the Go checks and the allow-lists. The table's own CHECKs
// and keys are in project_tokens_scope_migration_test.go.

func someUUID(b byte) pgtype.UUID {
	var u pgtype.UUID
	u.Bytes[0], u.Bytes[6], u.Bytes[8], u.Valid = b, 0x40, 0x80, true
	return u
}

func mintAt(t *testing.T, target TokenTarget, role string, perms []string, expires time.Time) (*captureQueries, error) {
	t.Helper()
	q := &captureQueries{}
	_, _, err := MintTokenWith(context.Background(), q, target, "n", role, perms, "creator", expires, tokenNow)
	return q, err
}

var tokenNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func TestMintTokenStoresScopeAndIDs(t *testing.T) {
	t.Parallel()
	proj, org := someUUID(1), someUUID(2)
	for _, c := range []struct {
		name    string
		target  TokenTarget
		role    string
		perms   []string
		expires time.Time
	}{
		{"project", ProjectTokenTarget(proj), "", nil, time.Time{}},
		{"organization", OrganizationTokenTarget(org), ProjectAgentClientRole, nil, time.Time{}},
		{"install", InstallTokenTarget(), "", []string{"Users: Read"}, tokenNow.Add(time.Hour)},
	} {
		q, err := mintAt(t, c.target, c.role, c.perms, c.expires)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if q.got.Scope != string(c.target.Scope) || q.got.ProjectID != c.target.ProjectID || q.got.OrganizationID != c.target.OrganizationID {
			t.Errorf("%s stored scope %q project %v org %v, want %q %v %v", c.name, q.got.Scope, q.got.ProjectID, q.got.OrganizationID,
				c.target.Scope, c.target.ProjectID, c.target.OrganizationID)
		}
	}
	// The older entry points are project tokens.
	q := &captureQueries{}
	if _, _, err := MintProjectToken(context.Background(), q, proj, "n", "", "creator", time.Time{}, tokenNow); err != nil {
		t.Fatal(err)
	}
	if q.got.Scope != "project" || q.got.ProjectID != proj || q.got.OrganizationID.Valid {
		t.Errorf("MintProjectToken stored %+v, want a project token", q.got)
	}
}

// A target must name exactly what its scope takes, and nothing is written
// otherwise.
func TestMintTokenRefusesAMismatchedTarget(t *testing.T) {
	t.Parallel()
	proj, org := someUUID(1), someUUID(2)
	for name, target := range map[string]TokenTarget{
		"project, no project":      {Scope: TokenScopeProject},
		"project with an org":      {Scope: TokenScopeProject, ProjectID: proj, OrganizationID: org},
		"project with only an org": {Scope: TokenScopeProject, OrganizationID: org},
		"org, no org":              {Scope: TokenScopeOrganization},
		"org with a project":       {Scope: TokenScopeOrganization, OrganizationID: org, ProjectID: proj},
		"org with only a project":  {Scope: TokenScopeOrganization, ProjectID: proj},
		"install with a project":   {Scope: TokenScopeInstall, ProjectID: proj},
		"install with an org":      {Scope: TokenScopeInstall, OrganizationID: org},
		"no scope":                 {ProjectID: proj},
		"unknown scope":            {Scope: "galaxy", ProjectID: proj},
	} {
		q, err := mintAt(t, target, "", []string{"Users: Read"}, tokenNow.Add(time.Hour))
		if !errors.Is(err, ErrTokenTarget) || q.got != nil {
			t.Errorf("%s = %v (wrote %v), want ErrTokenTarget and no write", name, err, q.got != nil)
		}
	}
}

// The allow-list of each scope, exactly. The project list is unchanged.
func TestGrantableTokenPermissionsPerScope(t *testing.T) {
	t.Parallel()
	project := GrantableTokenPermissionsFor(TokenScopeProject)
	if !reflect.DeepEqual(project, GrantableTokenPermissions()) {
		t.Error("GrantableTokenPermissions is not the project scope's list")
	}
	for _, p := range project {
		if strings.HasPrefix(p, "Projects: ") {
			t.Errorf("a project token may be given %s", p)
		}
	}
	org := GrantableTokenPermissionsFor(TokenScopeOrganization)
	if want := append(append([]string{}, project...), "Projects: Read", "Projects: Create"); !reflect.DeepEqual(org, want) {
		t.Errorf("organization allow-list = %v, want the project list plus Projects: Read and Create", org)
	}
	install := GrantableTokenPermissionsFor(TokenScopeInstall)
	wantInstall := []string{"Organizations: Read", "ActivityCounts: Read", "Users: Read", "InstallProviders: Read", "InstallMCPServers: Read", "HarnessImages: Read"}
	if !reflect.DeepEqual(install, wantInstall) {
		t.Errorf("install allow-list = %v, want %v", install, wantInstall)
	}
	if got := GrantableTokenPermissionsFor("galaxy"); len(got) != 0 {
		t.Errorf("an unknown scope has an allow-list: %v", got)
	}
}

// Nothing a token must never hold is in any scope's list, and an install
// token holds no session or file content (decision 1 of IMM-2836).
func TestNoScopeGrantsTheNeverList(t *testing.T) {
	t.Parallel()
	never := []string{"Secrets", "RoleBindings", "ProjectEgress", "ProjectMCPServers", "Skills", "PermissionRules", "OrganizationPermissionRules", "InstallPermissionRules", "InstallEgressGrants", "InstallDirectory", "InstallIntegrations", "OrganizationIntegrations", "OrganizationMCPServers", "AccessReviews", "Providers", "UserInvitation"}
	for _, scope := range []TokenScope{TokenScopeProject, TokenScopeOrganization, TokenScopeInstall} {
		for _, p := range GrantableTokenPermissionsFor(scope) {
			res, verb, _ := SplitTokenPermission(p)
			for _, n := range never {
				if res == n {
					t.Errorf("%s allow-list holds %s", scope, p)
				}
			}
			if (p == "Organizations: Delete" || p == "Users: Delete" || p == "Projects: Patch" || p == "Projects: Delete") || (res == "Projects" && verb != "Read" && verb != "Create") {
				t.Errorf("%s allow-list holds %s", scope, p)
			}
		}
	}
	for _, p := range GrantableTokenPermissionsFor(TokenScopeInstall) {
		res, _, _ := SplitTokenPermission(p)
		switch res {
		case "AgentConversations", "AgentMessages", "Requests", "ProjectFiles", "Projects":
			t.Errorf("an install token may be given %s, which is session or file content", p)
		}
		if !strings.HasSuffix(p, ": Read") {
			t.Errorf("an install token may be given %s, which is not a read", p)
		}
	}
}

// Projects: Create is a custom organization token's alone: not a project
// token's, not an install token's, and no preset role holds it.
func TestProjectsCreateOnlyOnACustomOrganizationToken(t *testing.T) {
	t.Parallel()
	perms := []string{"Projects: Create"}
	soon := tokenNow.Add(time.Hour)
	if q, err := mintAt(t, OrganizationTokenTarget(someUUID(2)), "", perms, time.Time{}); err != nil || !reflect.DeepEqual(q.got.Permissions, perms) || q.got.Role != CustomTokenRole {
		t.Errorf("organization custom Projects: Create = %v, want stored under role Custom", err)
	}
	if _, err := mintAt(t, ProjectTokenTarget(someUUID(1)), "", perms, time.Time{}); !errors.Is(err, ErrProjectTokenPermission) {
		t.Errorf("project custom Projects: Create = %v, want ErrProjectTokenPermission", err)
	}
	if _, err := mintAt(t, InstallTokenTarget(), "", perms, soon); !errors.Is(err, ErrProjectTokenPermission) {
		t.Errorf("install custom Projects: Create = %v, want ErrProjectTokenPermission", err)
	}
	// Projects: Read is the organization token's other Projects permission.
	if _, err := mintAt(t, OrganizationTokenTarget(someUUID(2)), "", []string{"Projects: Read"}, time.Time{}); err != nil {
		t.Errorf("organization Projects: Read = %v", err)
	}
	for _, d := range rolegraph.Roles() {
		if !rolegraph.IsTokenRole(d.Name) {
			continue
		}
		for _, p := range d.Permissions {
			if p == "Projects: Create" {
				t.Errorf("preset token role %q holds Projects: Create", d.Name)
			}
		}
	}
	// Organization tokens keep the three preset roles, and store no set.
	for _, role := range []string{AgentClientRole, ProjectAgentClientRole, ProjectFilesWriterRole} {
		q, err := mintAt(t, OrganizationTokenTarget(someUUID(2)), role, nil, time.Time{})
		if err != nil || q.got.Role != role || q.got.Permissions != nil {
			t.Errorf("organization role %q = %v, stored %+v", role, err, q.got)
		}
	}
	if _, err := mintAt(t, OrganizationTokenTarget(someUUID(2)), "Contributor", nil, time.Time{}); !errors.Is(err, ErrProjectTokenRole) {
		t.Errorf("organization token with a user role = %v, want ErrProjectTokenRole", err)
	}
}

// Each scope refuses a set outside its own allow-list, and accepts the
// control from the same list.
func TestMintRefusesOutOfAllowListPerScope(t *testing.T) {
	t.Parallel()
	soon := tokenNow.Add(time.Hour)
	for _, c := range []struct {
		name   string
		target TokenTarget
		ok     string
		bad    []string
	}{
		{"project", ProjectTokenTarget(someUUID(1)), "ProjectFiles: Read",
			[]string{"Projects: Read", "Users: Read", "Secrets: Create", "Organizations: Read"}},
		{"organization", OrganizationTokenTarget(someUUID(2)), "ProjectFiles: Read",
			[]string{"Projects: Patch", "Projects: Delete", "Users: Read", "Organizations: Read", "Secrets: Create", "RoleBindings: Create", "Organizations: Delete"}},
		{"install", InstallTokenTarget(), "Users: Read",
			[]string{"ProjectFiles: Read", "AgentConversations: Read", "AgentMessages: Read", "Projects: Read", "Users: Delete", "Organizations: Delete", "Secrets: Read", "InstallProviders: Create", "RoleBindings: Read"}},
	} {
		if _, err := mintAt(t, c.target, "", []string{c.ok}, soon); err != nil {
			t.Errorf("%s: the control %s = %v", c.name, c.ok, err)
		}
		for _, p := range c.bad {
			q, err := mintAt(t, c.target, "", []string{c.ok, p}, soon)
			if !errors.Is(err, ErrProjectTokenPermission) || q.got != nil {
				t.Errorf("%s with %s = %v (wrote %v), want ErrProjectTokenPermission and no write", c.name, p, err, q.got != nil)
			}
		}
	}
}

// Install tokens: a set and never a role, an expiry required, at most 365
// days. Organization and project tokens keep an optional expiry.
func TestInstallTokenRules(t *testing.T) {
	t.Parallel()
	install := InstallTokenTarget()
	set := []string{"Organizations: Read"}
	max := tokenNow.Add(InstallTokenMaxLifetime)
	if InstallTokenMaxLifetime != 365*24*time.Hour {
		t.Fatalf("InstallTokenMaxLifetime = %v, want 365 days", InstallTokenMaxLifetime)
	}
	for _, c := range []struct {
		name    string
		role    string
		perms   []string
		expires time.Time
		want    error
	}{
		{"a set, one hour", "", set, tokenNow.Add(time.Hour), nil},
		{"a set, exactly 365 days", "", set, max, nil},
		{"a set, 365 days and a second", "", set, max.Add(time.Second), ErrTokenExpiryTooFar},
		{"a set, ten years", "", set, tokenNow.Add(10 * 365 * 24 * time.Hour), ErrTokenExpiryTooFar},
		{"a set, no expiry", "", set, time.Time{}, ErrTokenExpiryRequired},
		{"a set, expiry now", "", set, tokenNow, ErrProjectTokenExpiry},
		{"a set, expiry past", "", set, tokenNow.Add(-time.Hour), ErrProjectTokenExpiry},
		{"a role", AgentClientRole, nil, tokenNow.Add(time.Hour), ErrInstallTokenRole},
		{"no role, no set", "", nil, tokenNow.Add(time.Hour), ErrInstallTokenRole},
		{"Custom, no set", CustomTokenRole, nil, tokenNow.Add(time.Hour), ErrInstallTokenRole},
		{"a role and a set", AgentClientRole, set, tokenNow.Add(time.Hour), ErrProjectTokenRoleAndPermissions},
	} {
		q, err := mintAt(t, install, c.role, c.perms, c.expires)
		if !errors.Is(err, c.want) || (c.want != nil) != (q.got == nil) {
			t.Errorf("install, %s = %v (wrote %v), want %v", c.name, err, q.got != nil, c.want)
		}
	}
	// Other scopes: no expiry is fine, and so is a long one.
	for name, target := range map[string]TokenTarget{"project": ProjectTokenTarget(someUUID(1)), "organization": OrganizationTokenTarget(someUUID(2))} {
		for _, exp := range []time.Time{{}, tokenNow.Add(400 * 24 * time.Hour)} {
			if _, err := mintAt(t, target, AgentClientRole, nil, exp); err != nil {
				t.Errorf("%s token expiring %v = %v", name, exp, err)
			}
		}
	}
}

func TestTokenActorPrefixes(t *testing.T) {
	t.Parallel()
	const orgA, orgB = "a0000000-0000-4000-8000-0000000000a0", "b0000000-0000-4000-8000-0000000000b0"
	for scope, want := range map[TokenScope]string{
		TokenScopeProject: "token:ci", "": "token:ci", TokenScopeOrganization: "token:org:" + orgA + ":ci", TokenScopeInstall: "token:install:ci",
	} {
		got := TokenActor(scope, orgA, "ci")
		if got != want || !strings.HasPrefix(got, TokenSubjectPrefix) {
			t.Errorf("TokenActor(%q) = %q, want %q", scope, got, want)
		}
	}
	// Two organizations may each own a token named ci, so the organization is
	// in the actor (names are unique per organization only).
	if TokenActor(TokenScopeOrganization, orgA, "ci") == TokenActor(TokenScopeOrganization, orgB, "ci") {
		t.Error("two organizations' tokens of one name share an actor")
	}
	// A project or install token's actor does not carry the organization.
	if got := TokenActor(TokenScopeProject, orgA, "ci"); strings.Contains(got, orgA) {
		t.Errorf("a project token's actor %q names an organization", got)
	}
	// A name cannot contain ':', so no project token's actor equals another
	// scope's.
	if projectTokenName.MatchString("org:ci") || projectTokenName.MatchString("install:ci") {
		t.Error("a token name may contain a colon, so actors could collide across scopes")
	}
}
