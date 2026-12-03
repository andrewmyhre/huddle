package server

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpauth"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The sealed OAuth store over the real test Postgres (IMM-2674): the upsert,
// the connected flags the registry reads back, disconnect keeping the client,
// the status write and the cascade. Runs only where HUDDLE_TEST_DATABASE_URL
// is set (CI).
func TestMCPSealedOAuthStoreOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	project, _ := newUUID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "mcp-oauth", Name: "mcp-oauth", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	reg := NewProjectMCPServerAPI(pool, nil)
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
	key := make([]byte, 32)
	box, _ := secretbox.New(key)
	store := &mcpOAuthStore{db: q, box: box}

	if _, err := store.Load(ctx, id); err != mcpauth.ErrNotFound {
		t.Fatalf("empty load: %v", err)
	}
	st := &mcpauth.State{Resource: "https://api.example.com/mcp", Issuer: "https://as.example.com", AuthorizationEndpoint: "https://as.example.com/a",
		TokenEndpoint: "https://as.example.com/t", RedirectURI: "https://huddle.test/cb", Scope: "mcp:read", ScopesSupported: []string{"mcp:read", "mcp:write"},
		ClientID: "c1", ClientSecret: "s3cret", AuthMethod: "client_secret_basic", AccessToken: "AT", RefreshToken: "RT", Expiry: time.Now().Add(time.Hour).Truncate(time.Second)}
	if err := store.Save(ctx, id, st); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(ctx, id)
	if err != nil || got.AccessToken != "AT" || got.RefreshToken != "RT" || got.ClientSecret != "s3cret" || got.ClientID != "c1" ||
		got.Scope != "mcp:read" || len(got.ScopesSupported) != 2 || !got.Expiry.Equal(st.Expiry) || got.Dynamic {
		t.Fatalf("round trip %+v %v", got, err)
	}
	row, _ := q.GetProjectMCPOAuth(ctx, srv)
	if string(row.AccessCiphertext) == "AT" || string(row.RefreshCiphertext) == "RT" || string(row.ClientSecretCiphertext) == "s3cret" {
		t.Fatal("not sealed")
	}
	read, err := reg.Get(sctx, &ProjectMCPServerInput{ProjectID: uuidString(project), ServerID: id})
	if err != nil || !read.Body.Server.OAuthConnected || !read.Body.Server.ClientSecretSet {
		t.Fatalf("flags %+v %v", read, err)
	}
	if n, err := q.MarkProjectMCPOAuthConnected(ctx, sqlc.MarkProjectMCPOAuthConnectedParams{ServerID: srv}); err != nil || n != 1 {
		t.Fatalf("mark %d %v", n, err)
	}
	if n, err := q.ForceProjectMCPServerStatus(ctx, sqlc.ForceProjectMCPServerStatusParams{ID: srv, ProjectID: project, Status: MCPStatusConnected}); err != nil || n != 1 {
		t.Fatalf("status %d %v", n, err)
	}
	other, _ := newUUID()
	if n, _ := q.ForceProjectMCPServerStatus(ctx, sqlc.ForceProjectMCPServerStatusParams{ID: srv, ProjectID: other, Status: MCPStatusError}); n != 0 {
		t.Fatal("another project set the status")
	}
	if err := store.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	after, _ := store.Load(ctx, id)
	if after == nil || after.AccessToken != "" || after.RefreshToken != "" || after.ClientID != "c1" || after.ClientSecret != "s3cret" {
		t.Fatalf("after disconnect %+v", after)
	}
	if _, err := reg.Delete(sctx, &ProjectMCPServerInput{ProjectID: uuidString(project), ServerID: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetProjectMCPOAuth(ctx, srv); err == nil {
		t.Fatal("the oauth row outlived its server")
	}
}

// TestMCPLockerOverAPoolSmallerThanItsWaiters: more concurrent refreshes of
// one server than the pool has connections. Each holder needs a pooled
// connection of its own inside the lock (a Load and a Save); if every waiter
// held one while waiting for Postgres, the holder would starve and nothing
// would finish. The per-server in-process lock keeps it to one. Runs only
// where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestMCPLockerOverAPoolSmallerThanItsWaiters(t *testing.T) {
	t.Parallel()
	big := testDBPool(t)
	cfg := big.Config().Copy()
	cfg.MaxConns, cfg.MinConns = 3, 0
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	l := NewPGMCPLocker(pool)
	srv, _ := newUUID()
	other, _ := newUUID()
	const n = 12 // four times the pool
	var inside, maxInside atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, n+1)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			unlock, err := l.Lock(ctx, srv)
			if err != nil {
				errs <- err
				return
			}
			defer unlock()
			cur := inside.Add(1)
			for {
				m := maxInside.Load()
				if cur <= m || maxInside.CompareAndSwap(m, cur) {
					break
				}
			}
			// The critical section's own work: a query on the same pool.
			if _, err := pool.Exec(ctx, "SELECT 1"); err != nil {
				errs <- err
			}
			time.Sleep(10 * time.Millisecond)
			inside.Add(-1)
		}()
	}
	// A different server's lock is not held up by them.
	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		unlock, err := l.Lock(ctx, other)
		if err != nil {
			errs <- err
			return
		}
		unlock()
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("lock: %v", err)
	}
	if maxInside.Load() != 1 {
		t.Errorf("%d holders at once, want 1", maxInside.Load())
	}
	// A wait bounded by its context ends with the context's error, and leaves
	// no lock behind: the next caller takes it.
	hold, err := l.Lock(context.Background(), srv)
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	if _, err := l.Lock(cctx, srv); err == nil {
		t.Error("a second holder was let in")
	}
	cancel()
	hold()
	again, err := l.Lock(context.Background(), srv)
	if err != nil {
		t.Fatalf("the lock was left taken: %v", err)
	}
	again()
	// Everything went back to the pool: all its connections are idle.
	if s := pool.Stat(); s.AcquiredConns() != 0 {
		t.Errorf("%d connections still acquired", s.AcquiredConns())
	}
}
