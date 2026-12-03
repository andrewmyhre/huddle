package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// IMM-2701: the registry holds the server's refresh lock across its revoke
// and the transaction that drops the OAuth row, so a refresh in flight
// finishes first and its write is dropped with the rest. The revoker here is
// the real shape (take the lock, return the release) over an in-process
// lock; projectmcpservers_db_test.go runs the same race over Postgres.

// lockingRevoker makes the rig's revoker take l's lock and hold it.
func (rig *mcpRegistryRig) lockingRevoker(l MCPOAuthLocker) {
	rig.api.revoker = func(ctx context.Context, _, srv pgtype.UUID, revoke func(context.Context) (bool, error)) (func(), error) {
		unlock, err := l.Lock(ctx, srv)
		if err != nil {
			return nil, err
		}
		if _, err := revoke(ctx); err != nil {
			unlock()
			return nil, err
		}
		return unlock, nil
	}
}

// refreshWrites is a refresh that finished mid-flight: it rewrites the row.
func (rig *mcpRegistryRig) refreshWrites(srv pgtype.UUID) {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	rig.store.oauth[srv] = memMCPOAuth{access: []byte("refreshed-a"), refresh: []byte("refreshed-r"), client: []byte("c")}
}

func (rig *mcpRegistryRig) oauthRows() int {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	return len(rig.store.oauth)
}

// dropWaitsForARefresh runs req (a patch or a delete that drops the row)
// while a refresh holds the server's lock: it must not finish until the
// refresh has written and let go, and no token row may remain after.
func dropWaitsForARefresh(t *testing.T, method, body string, connected bool) {
	t.Helper()
	rig := newMCPRegistryRig(t)
	locker := &mutexLocker{}
	rig.lockingRevoker(locker)
	s := rig.created(t, "monarch")
	srv := rig.serverID(t, s.ID)
	if connected {
		rig.connect(t, s.ID)
	} else {
		// A registered client and no token yet: a sign-in is about to finish.
		rig.store.mu.Lock()
		rig.store.oauth[srv] = memMCPOAuth{client: []byte("c")}
		rig.store.mu.Unlock()
	}

	unlock, err := locker.Lock(context.Background(), srv) // the refresh, in flight
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- rig.do(method, mcpPath(rig.project, s.ID), body).Code }()
	select {
	case code := <-done:
		unlock()
		t.Fatalf("the registry wrote (%d) while a refresh held the server's lock", code)
	case <-time.After(200 * time.Millisecond):
	}
	rig.refreshWrites(srv) // the refresh finishes its write, then lets go
	unlock()
	select {
	case code := <-done:
		if code != http.StatusOK && code != http.StatusNoContent {
			t.Fatalf("%s = %d", method, code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the registry never finished")
	}
	if n := rig.oauthRows(); n != 0 {
		t.Errorf("%d oauth rows survive the %s: a refresh's tokens outlived the drop", n, method)
	}
}

func TestMCPServerPatchURLWaitsForARefreshAndDropsItsTokens(t *testing.T) {
	t.Parallel()
	dropWaitsForARefresh(t, http.MethodPatch, `{"url":"https://mcp.example.org/v2"}`, true)
}

func TestMCPServerDeleteWaitsForARefreshAndDropsItsTokens(t *testing.T) {
	t.Parallel()
	dropWaitsForARefresh(t, http.MethodDelete, "", true)
}

// The lock is let go when the write is over, success or refusal, and a lock
// that cannot be taken refuses the write instead of going on without it.
func TestMCPServerDropReleasesTheLockAndRefusesWithoutIt(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	locker := &mutexLocker{}
	rig.lockingRevoker(locker)
	s := rig.created(t, "monarch")
	rig.connect(t, s.ID)
	srv := rig.serverID(t, s.ID)
	p := mcpPath(rig.project, s.ID)

	// A refused patch (the shape check fails after the lock is taken).
	if rec := rig.do(http.MethodPatch, p, `{"auth_kind":"header"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("header without its fields = %d", rec.Code)
	}
	unlock, err := locker.Lock(context.Background(), srv)
	if err != nil {
		t.Fatal("a refused patch kept the lock")
	}
	unlock()

	rig.api.revoker = func(context.Context, pgtype.UUID, pgtype.UUID, func(context.Context) (bool, error)) (func(), error) {
		return nil, context.DeadlineExceeded
	}
	if rec := rig.do(http.MethodDelete, p, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("delete without the lock = %d, want 503", rec.Code)
	}
	if rec := rig.do(http.MethodPatch, p, `{"url":"https://mcp.example.org/v2"}`); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("patch without the lock = %d, want 503", rec.Code)
	}
	if rig.oauthRows() != 1 {
		t.Error("a write that never got the lock dropped the connection")
	}
}

// The lock is let go only after the transaction: when release runs, the
// OAuth row is already gone.
func TestMCPServerDropReleasesAfterTheTransaction(t *testing.T) {
	t.Parallel()
	for name, req := range map[string][2]string{
		"patch":  {http.MethodPatch, `{"url":"https://mcp.example.org/v2"}`},
		"delete": {http.MethodDelete, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newMCPRegistryRig(t)
			s := rig.created(t, "monarch")
			rig.connect(t, s.ID)
			rowsAtRelease := -1
			rig.api.revoker = func(context.Context, pgtype.UUID, pgtype.UUID, func(context.Context) (bool, error)) (func(), error) {
				return func() { rowsAtRelease = rig.oauthRows() }, nil
			}
			if rec := rig.do(req[0], mcpPath(rig.project, s.ID), req[1]); rec.Code/100 != 2 {
				t.Fatalf("%s = %d", name, rec.Code)
			}
			if rowsAtRelease != 0 {
				t.Errorf("the lock was released with %d oauth rows left, want 0 (before the transaction ended)", rowsAtRelease)
			}
		})
	}
}

// A client row with no token yet (a sign-in that finishes mid-write) is not
// "connected", and the registry still waits for it: the callback's tokens
// are dropped with the rest (IMM-2701 review).
func TestMCPServerDropWaitsForASignInThatHasNoTokenYet(t *testing.T) {
	t.Parallel()
	dropWaitsForARefresh(t, http.MethodPatch, `{"url":"https://mcp.example.org/v2"}`, false)
	dropWaitsForARefresh(t, http.MethodDelete, "", false)
}

// A patch that names the url or auth kind it already has takes the lock but
// revokes nothing and drops nothing.
func TestMCPServerPatchOfTheSameURLKeepsTheConnection(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	locker := &mutexLocker{}
	rig.lockingRevoker(locker)
	s := rig.created(t, "monarch")
	rig.connect(t, s.ID)
	if rec := rig.do(http.MethodPatch, mcpPath(rig.project, s.ID), `{"url":"https://api.example.com/mcp","auth_kind":"oauth"}`); rec.Code != http.StatusOK {
		t.Fatalf("patch = %d", rec.Code)
	}
	if rig.oauthRows() != 1 {
		t.Error("an unchanged url dropped the connection")
	}
}

// Whether a patch drops the connection is decided under the lock, from the
// row as it is then: a url that matched when the request was read but was
// moved by another edit while it waited is a change, and is revoked.
func TestMCPServerPatchDecidesTheDropUnderTheLock(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	locker := &mutexLocker{}
	inner := rig.api.revoker // records a revoke when the decision says drop
	rig.api.revoker = func(ctx context.Context, p, srv pgtype.UUID, revoke func(context.Context) (bool, error)) (func(), error) {
		unlock, err := locker.Lock(ctx, srv)
		if err != nil {
			return nil, err
		}
		rel, err := inner(ctx, p, srv, revoke)
		if err != nil {
			unlock()
			return nil, err
		}
		return func() { rel(); unlock() }, nil
	}
	s := rig.created(t, "monarch")
	rig.connect(t, s.ID)
	srv := rig.serverID(t, s.ID)
	unlock, err := locker.Lock(context.Background(), srv)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		done <- rig.do(http.MethodPatch, mcpPath(rig.project, s.ID), `{"url":"https://api.example.com/mcp"}`).Code
	}()
	time.Sleep(100 * time.Millisecond)
	rig.store.mu.Lock() // another edit moved the url while the patch waited
	for i := range rig.store.rows {
		rig.store.rows[i].Url = "https://moved.example.net/mcp"
	}
	rig.store.mu.Unlock()
	unlock()
	if code := <-done; code != http.StatusOK {
		t.Fatalf("patch = %d", code)
	}
	if len(rig.revoked) != 1 || rig.oauthRows() != 0 {
		t.Errorf("revokes %d, oauth rows %d: want the move revoked and dropped", len(rig.revoked), rig.oauthRows())
	}
}
