package db

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// captureQueries records the one row MintProjectTokenWith would insert.
type captureQueries struct {
	got *sqlc.CreateProjectTokenParams
}

func (c *captureQueries) CreateProjectToken(_ context.Context, a sqlc.CreateProjectTokenParams) (sqlc.ProjectToken, error) {
	c.got = &a
	return sqlc.ProjectToken{ID: a.ID, Role: a.Role, Permissions: a.Permissions}, nil
}

func TestMintCustomTokenStoresSortedSet(t *testing.T) {
	t.Parallel()
	q := &captureQueries{}
	_, row, err := MintProjectTokenWith(context.Background(), q, pgtype.UUID{Valid: true}, "n", "",
		[]string{"ProjectFiles: Read", "AgentConversations: Create", "ProjectFiles: Read"}, "creator", time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"AgentConversations: Create", "ProjectFiles: Read"}
	if q.got.Role != CustomTokenRole || !reflect.DeepEqual(q.got.Permissions, want) || row.Role != CustomTokenRole {
		t.Errorf("stored role %q permissions %v, want Custom %v", q.got.Role, q.got.Permissions, want)
	}
}

func TestMintFixedRoleStoresNoSet(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"", AgentClientRole, ProjectAgentClientRole, ProjectFilesWriterRole} {
		q := &captureQueries{}
		if _, _, err := MintProjectToken(context.Background(), q, pgtype.UUID{Valid: true}, "n", role, "creator", time.Time{}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if q.got.Permissions != nil {
			t.Errorf("role %q stored the set %v", role, q.got.Permissions)
		}
	}
}

func TestMintCustomTokenRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		role  string
		perms []string
		err   error
	}{
		{"empty set", "", []string{}, ErrProjectTokenPermission},
		{"never grantable", "", []string{"Secrets: Create"}, ErrProjectTokenPermission},
		{"role and set", AgentClientRole, []string{"ProjectFiles: Read"}, ErrProjectTokenRoleAndPermissions},
		{"Custom without a set", CustomTokenRole, nil, ErrProjectTokenRole},
	} {
		q := &captureQueries{}
		_, _, err := MintProjectTokenWith(context.Background(), q, pgtype.UUID{Valid: true}, "n", c.role, c.perms, "creator", time.Time{}, time.Now())
		if !errors.Is(err, c.err) {
			t.Errorf("%s: error %v, want %v", c.name, err, c.err)
		}
		if q.got != nil {
			t.Errorf("%s: a row was written", c.name)
		}
	}
}

// TestProjectTokenPermissionsColumn (IMM-2468, needs Postgres): the stored
// set round-trips through the row, and the table's CHECK keeps a Custom
// token's set non-empty and a fixed-role token's set absent.
func TestProjectTokenPermissionsColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	p := tokenUUID(t, 7)
	newProject(t, pool, p, "perm-col")
	now := time.Now()

	secret, row, err := MintProjectTokenWith(ctx, q, p, "custom", "", []string{"ProjectFiles: Read", "AgentConversations: Read"}, "u1", time.Time{}, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := q.GetProjectTokenBySecret(ctx, HashProjectToken(secret))
	want := []string{"AgentConversations: Read", "ProjectFiles: Read"}
	if err != nil || got.Role != CustomTokenRole || !reflect.DeepEqual(got.Permissions, want) || got.ID != row.ID {
		t.Fatalf("lookup = %q %v, %v; want Custom %v", got.Role, got.Permissions, err, want)
	}
	listed, err := q.ListProjectTokens(ctx, p)
	if err != nil || len(listed) != 1 || !reflect.DeepEqual(listed[0].Permissions, want) {
		t.Errorf("list = %+v, %v; want the set", listed, err)
	}

	// The CHECK, below the Go validation: each statement is one the table
	// must refuse.
	for i, c := range []struct{ name, role, perms string }{
		{"custom with no set", "Custom", "NULL"},
		{"custom with an empty set", "Custom", "ARRAY[]::text[]"},
		{"a role with a stray set", "Agent Client", "ARRAY['ProjectFiles: Read']"},
		{"a role with an empty set", "Agent Client", "ARRAY[]::text[]"},
	} {
		_, err := pool.Exec(ctx, `INSERT INTO project_tokens (id, project_id, name, secret_sha256, role, created_by, permissions)
			VALUES (gen_random_uuid(), $1, $2, decode(md5(random()::text), 'hex'), $3, 'u1', `+c.perms+`)`, p, fmt.Sprintf("chk-%d", i), c.role)
		if err == nil {
			t.Errorf("%s: the table accepted it", c.name)
		}
	}
}

// TestMCPServersAreNotGrantableToAToken: a project token never holds
// ProjectMCPServers (IMM-2673): it must not register a server or reconnect a
// third-party account, whatever the creator holds. The allow-list is why;
// this pins it.
func TestMCPServersAreNotGrantableToAToken(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"Read", "Create", "Patch", "Delete"} {
		p := "ProjectMCPServers: " + v
		if _, err := NormalizeTokenPermissions([]string{"ProjectFiles: Read", p}); !errors.Is(err, ErrProjectTokenPermission) {
			t.Errorf("%s as a token permission = %v, want ErrProjectTokenPermission", p, err)
		}
	}
	// The control: the same call without it is fine, so the refusal is about
	// the permission.
	if _, err := NormalizeTokenPermissions([]string{"ProjectFiles: Read"}); err != nil {
		t.Errorf("a grantable set = %v", err)
	}
}

// TestOrganizationEmailIsNotGrantableToAToken: an organization's email
// backend is never a project token's (IMM-2753): it holds the organization's
// credentials and the right to send mail as it. Nor are the organization's
// and the installation's MCP servers (IMM-2742): a connection there is
// shared by everyone the realm reaches.
func TestOrganizationEmailIsNotGrantableToAToken(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"Read", "Create", "Patch", "Delete"} {
		for _, res := range []string{"OrganizationEmail", "OrganizationMCPServers", "InstallMCPServers", "OrganizationIntegrations", "ProjectIntegrations"} {
			p := res + ": " + v
			if _, err := NormalizeTokenPermissions([]string{"ProjectFiles: Read", p}); !errors.Is(err, ErrProjectTokenPermission) {
				t.Errorf("%s as a token permission = %v, want ErrProjectTokenPermission", p, err)
			}
		}
	}
	if _, err := NormalizeTokenPermissions([]string{"ProjectFiles: Read"}); err != nil {
		t.Errorf("a grantable set = %v", err)
	}
}

// TestInstallProvidersIsNotGrantableToAToken: the install-wide providers are
// the global Admin's (IMM-2727) and never a project token's.
func TestInstallProvidersIsNotGrantableToAToken(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"Read", "Create", "Patch", "Delete"} {
		p := "InstallProviders: " + v
		if _, err := NormalizeTokenPermissions([]string{"ProjectFiles: Read", p}); !errors.Is(err, ErrProjectTokenPermission) {
			t.Errorf("%s as a token permission = %v, want ErrProjectTokenPermission", p, err)
		}
	}
	if _, err := NormalizeTokenPermissions([]string{"ProjectFiles: Read"}); err != nil {
		t.Errorf("a grantable set = %v", err)
	}
}
