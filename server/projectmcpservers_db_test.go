package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpauth"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The project MCP server API over the real test Postgres (IMM-2673): the
// queries, the two flags of the OAuth join, the project lock, the audit row
// in the same transaction and the cascades. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestProjectMCPServersOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "mcp", Name: "mcp", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	a := NewProjectMCPServerAPI(pool, nil)
	a.urls = mcpURLPolicy{resolve: mcpResolve}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	pid := uuidString(project)

	in := &CreateProjectMCPServerInput{ProjectID: pid}
	in.Body.Name, in.Body.URL = "monarch", "https://api.example.com/mcp"
	created, err := a.Create(sctx, in)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	s := created.Body.Server
	if s.Status != MCPStatusNeedsAuth || s.OAuthConnected || s.ClientSecretSet || s.CreatedAt.IsZero() || s.AuthKind != "oauth" || s.Transport != "http" || !s.Enabled {
		t.Errorf("created = %+v", s)
	}
	if _, err := a.Create(sctx, in); err == nil || !strings.Contains(err.Error(), "already has") {
		t.Errorf("a second monarch = %v, want 409", err)
	} else if he, ok := err.(huma.StatusError); !ok || he.GetStatus() != http.StatusConflict {
		t.Errorf("a second monarch = %v, want status 409", err)
	}

	// Another project's id reaches nothing of this project's server.
	other, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: other, Slug: "mcp-other", Name: "other", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	oid := uuidString(other)
	if _, err := a.Get(sctx, &ProjectMCPServerInput{ProjectID: oid, ServerID: s.ID}); err == nil {
		t.Error("another project read this project's server")
	}
	off := false
	cross := &PatchProjectMCPServerInput{ProjectID: oid, ServerID: s.ID}
	cross.Body.Enabled = &off
	if _, err := a.Patch(sctx, cross); err == nil {
		t.Error("another project patched this project's server")
	}
	if _, err := a.Delete(sctx, &ProjectMCPServerInput{ProjectID: oid, ServerID: s.ID}); err == nil {
		t.Error("another project deleted this project's server")
	}
	if l, err := a.List(sctx, &ProjectMCPServersInput{ProjectID: oid}); err != nil || len(l.Body.Servers) != 0 {
		t.Errorf("another project's list = %+v, %v", l, err)
	}
	if g, err := a.Get(sctx, &ProjectMCPServerInput{ProjectID: pid, ServerID: s.ID}); err != nil || !g.Body.Server.Enabled {
		t.Errorf("the server after the cross-project attempts = %+v, %v", g, err)
	}

	// A connected row shows as flags, never as bytes.
	var srv = s.ID
	if _, err := pool.Exec(ctx, `INSERT INTO project_mcp_oauth (server_id, client_id, client_secret_ciphertext, access_ciphertext, refresh_ciphertext)
		VALUES ($1, 'c', '\x0102', '\x0304', '\x0506')`, srv); err != nil {
		t.Fatal(err)
	}
	got, err := a.Get(sctx, &ProjectMCPServerInput{ProjectID: pid, ServerID: srv})
	if err != nil || !got.Body.Server.OAuthConnected || !got.Body.Server.ClientSecretSet {
		t.Fatalf("get = %+v, %v; want both flags true", got, err)
	}
	// An OAuth row with no access token is not connected.
	if _, err := pool.Exec(ctx, `UPDATE project_mcp_oauth SET access_ciphertext = NULL, client_secret_ciphertext = NULL WHERE server_id = $1`, srv); err != nil {
		t.Fatal(err)
	}
	if l, err := a.List(sctx, &ProjectMCPServersInput{ProjectID: pid}); err != nil || len(l.Body.Servers) != 1 || l.Body.Servers[0].OAuthConnected || l.Body.Servers[0].ClientSecretSet {
		t.Errorf("list with an empty oauth row = %+v, %v", l, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE project_mcp_oauth SET access_ciphertext = '\x03' WHERE server_id = $1`, srv); err != nil {
		t.Fatal(err)
	}

	// A new url drops the connection and resets the status.
	newURL := "https://mcp.example.org/v2"
	p := &PatchProjectMCPServerInput{ProjectID: pid, ServerID: srv}
	p.Body.URL = &newURL
	out, err := a.Patch(sctx, p)
	if err != nil || out.Body.Server.OAuthConnected || out.Body.Server.URL != newURL || out.Body.Server.Status != MCPStatusNeedsAuth {
		t.Fatalf("patch url = %+v, %v", out, err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_oauth WHERE server_id = $1`, srv).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d oauth rows after a new url (%v)", rows, err)
	}

	// The audit rows, newest first, name only.
	ev, err := q.ListProjectAuditEvents(ctx, sqlc.ListProjectAuditEventsParams{ProjectID: project, Kind: "mcp_server", RowLimit: 10})
	if err != nil || len(ev) != 2 || ev[0].Action != "replace" || ev[1].Action != "set" || ev[0].Subject != "monarch" || ev[0].Actor != testSub {
		t.Errorf("audit = %+v, %v", ev, err)
	}

	// Delete takes the oauth row (a fresh one) and writes its audit row.
	if _, err := pool.Exec(ctx, `INSERT INTO project_mcp_oauth (server_id, access_ciphertext) VALUES ($1, '\x01')`, srv); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Delete(sctx, &ProjectMCPServerInput{ProjectID: pid, ServerID: srv}); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_oauth`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d oauth rows after the server's delete (%v)", rows, err)
	}
	if _, err := a.Delete(sctx, &ProjectMCPServerInput{ProjectID: pid, ServerID: srv}); err == nil {
		t.Error("deleting a deleted server succeeded")
	}
	if ev, err := q.ListProjectAuditEvents(ctx, sqlc.ListProjectAuditEventsParams{ProjectID: project, Kind: "mcp_server", RowLimit: 10}); err != nil || len(ev) != 3 || ev[0].Action != "delete" {
		t.Errorf("audit after delete = %+v, %v", ev, err)
	}

	// The project's rows go with it.
	if _, err := a.Create(sctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DeleteProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_servers WHERE project_id = $1`, project).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d servers survive their project (%v)", rows, err)
	}
	if _, err := a.Create(sctx, in); err == nil {
		t.Error("create in a deleted project succeeded")
	}
}

// IMM-2701 over Postgres: a refresh holds the server's advisory lock mid
// flight, the registry's url patch (or delete) waits for it, and no token row
// is left after, even though the refresh rewrote the row. The API pool has
// TWO connections: the lock holds one for the whole write and the registry's
// transaction needs the other, so this also shows that one pooled connection
// per server beside the transaction is enough. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestProjectMCPServerDropHoldsTheRefreshLockOverPostgres(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"patch", "delete"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			big := testDBPool(t)
			cfg := big.Config().Copy()
			cfg.MaxConns, cfg.MinConns = 2, 0
			pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			ctx := context.Background()
			q := sqlc.New(big)
			project, _ := newUUID()
			if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "mcp-lock", Name: "mcp-lock", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
				t.Fatal(err)
			}
			box, _ := secretbox.New(make([]byte, 32))
			oa, err := NewPGMCPOAuthAPI(pool, box, newMemStore(), nil, "https://huddle.test"+MCPOAuthCallbackPath, nil)
			if err != nil {
				t.Fatal(err)
			}
			reg := NewProjectMCPServerAPI(pool, nil).WithOAuthRevoker(oa.RevokeAndHold)
			reg.urls = mcpURLPolicy{resolve: mcpResolve}
			sctx := noteRequestSession(ctx, &Session{UserID: testSub})
			in := &CreateProjectMCPServerInput{ProjectID: uuidString(project)}
			in.Body.Name, in.Body.URL = "monarch", "https://api.example.com/mcp"
			created, err := reg.Create(sctx, in)
			if err != nil {
				t.Fatal(err)
			}
			id := created.Body.Server.ID
			srv, _ := parseServerID(id)
			save := func(at string) {
				st := &mcpauth.State{Resource: "https://api.example.com/mcp", ClientID: "c", AccessToken: at, RefreshToken: "r"}
				if err := oa.store.Save(ctx, id, st); err != nil {
					t.Error(err)
				}
			}
			save("old")

			unlock, err := oa.store.Lock(ctx, id) // the refresh, in flight
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				var err error
				if kind == "patch" {
					p := &PatchProjectMCPServerInput{ProjectID: uuidString(project), ServerID: id}
					u := "https://mcp.example.org/v2"
					p.Body.URL = &u
					_, err = reg.Patch(sctx, p)
				} else {
					_, err = reg.Delete(sctx, &ProjectMCPServerInput{ProjectID: uuidString(project), ServerID: id})
				}
				done <- err
			}()
			select {
			case err := <-done:
				unlock()
				t.Fatalf("the registry wrote (%v) while a refresh held the lock", err)
			case <-time.After(300 * time.Millisecond):
			}
			save("refreshed") // the refresh's own write
			unlock()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the registry never finished")
			}
			if row, err := q.GetProjectMCPOAuth(ctx, srv); err == nil {
				t.Errorf("a token row survived the %s: access %d bytes", kind, len(row.AccessCiphertext))
			}
		})
	}
}

// IMM-2701 review, finding 3: more concurrent registry drops (each holding a
// lock connection and needing a transaction connection) than the pool can
// serve. The locker's process-wide cap (pool max / 2, at least 1) keeps
// connections free for the holders' own work, so every drop finishes or is
// refused with 503 within the wait bound, and none hangs. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestProjectMCPServerDropsOverASmallPoolNeverHang(t *testing.T) {
	t.Parallel()
	for _, maxConns := range []int32{2, 4} {
		t.Run(fmt.Sprintf("pool%d", maxConns), func(t *testing.T) {
			t.Parallel()
			big := testDBPool(t)
			cfg := big.Config().Copy()
			cfg.MaxConns, cfg.MinConns = maxConns, 0
			pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			ctx := context.Background()
			q := sqlc.New(big)
			project, _ := newUUID()
			if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "mcp-pool", Name: "mcp-pool", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
				t.Fatal(err)
			}
			box, _ := secretbox.New(make([]byte, 32))
			oa, err := NewPGMCPOAuthAPI(pool, box, newMemStore(), nil, "https://huddle.test"+MCPOAuthCallbackPath, nil)
			if err != nil {
				t.Fatal(err)
			}
			reg := NewProjectMCPServerAPI(pool, nil).WithOAuthRevoker(oa.RevokeAndHold)
			reg.urls = mcpURLPolicy{resolve: mcpResolve}
			sctx := noteRequestSession(ctx, &Session{UserID: testSub})
			const n = 12 // well over the cap
			ids := make([]string, n)
			for i := range ids {
				in := &CreateProjectMCPServerInput{ProjectID: uuidString(project)}
				in.Body.Name, in.Body.URL = fmt.Sprintf("srv_%d", i), "https://api.example.com/mcp"
				created, err := reg.Create(sctx, in)
				if err != nil {
					t.Fatal(err)
				}
				ids[i] = created.Body.Server.ID
				st := &mcpauth.State{Resource: "https://api.example.com/mcp", ClientID: "c", AccessToken: "a", RefreshToken: "r"}
				if err := oa.store.Save(ctx, ids[i], st); err != nil {
					t.Fatal(err)
				}
			}
			errs := make([]error, n)
			done := make(chan struct{})
			go func() {
				defer close(done)
				var wg sync.WaitGroup
				for i := range ids {
					wg.Add(1)
					go func() {
						defer wg.Done()
						_, errs[i] = reg.Delete(sctx, &ProjectMCPServerInput{ProjectID: uuidString(project), ServerID: ids[i]})
					}()
				}
				wg.Wait()
			}()
			select {
			case <-done:
			case <-time.After(mcpLockWait + 30*time.Second):
				t.Fatal("concurrent drops hung")
			}
			ok := 0
			for i, err := range errs {
				var se huma.StatusError
				switch {
				case err == nil:
					ok++
					if _, err := q.GetProjectMCPOAuth(ctx, mustServerID(t, ids[i])); err == nil {
						t.Errorf("drop %d left a token row", i)
					}
				case errors.As(err, &se) && se.GetStatus() == http.StatusServiceUnavailable:
				default:
					t.Errorf("drop %d: %v, want success or 503", i, err)
				}
			}
			if ok == 0 {
				t.Error("no drop finished")
			}
		})
	}
}

func mustServerID(t *testing.T, id string) pgtype.UUID {
	t.Helper()
	u, err := parseServerID(id)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
