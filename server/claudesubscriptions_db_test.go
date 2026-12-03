package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The Claude subscription routes (IMM-2956) over the real test Postgres and
// the real Casbin enforcer, with project tokens switched on, so the guard
// decides every caller exactly as in production. Runs only where
// HUDDLE_TEST_DATABASE_URL is set.

const (
	subUserA    = "500000000000000000001"
	subUserB    = "500000000000000000002"
	subOrgOwner = "500000000000000000003"
)

// fakeAuthVolumes records the volume calls, standing in for the Kubernetes
// provisioner (whose own lifecycle volumes/claudeauth_test.go tests over the
// fake clientset).
type fakeAuthVolumes struct {
	mu                   sync.Mutex
	live                 map[string]bool
	provisions, removals []string
	failProvision        error
	failRemove           error
}

func newFakeAuthVolumes() *fakeAuthVolumes { return &fakeAuthVolumes{live: map[string]bool{}} }

func (f *fakeAuthVolumes) ProvisionClaudeAuth(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.provisions = append(f.provisions, id)
	if f.failProvision != nil {
		return f.failProvision
	}
	f.live[id] = true
	return nil
}

func (f *fakeAuthVolumes) RemoveClaudeAuth(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removals = append(f.removals, id)
	if f.failRemove != nil {
		return f.failRemove
	}
	delete(f.live, id)
	return nil
}

func (f *fakeAuthVolumes) liveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.live)
}

func (f *fakeAuthVolumes) removed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.removals...)
}

type subscriptionRig struct {
	t    *testing.T
	pool *pgxpool.Pool
	q    *sqlc.Queries
	api  *ClaudeSubscriptionAPI
	vols *fakeAuthVolumes
	h    http.Handler
	logs *lockedLog
}

func newSubscriptionRig(t *testing.T) *subscriptionRig {
	t.Helper()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	e, err := db.NewEnforcer(ctx, pool, subAdmin)
	if err != nil {
		t.Fatal(err)
	}
	authz := CasbinAuthorizer{Enforcer: e}
	store := newMemStore()
	for _, sub := range []string{subUserA, subUserB, subOrgOwner, subAdmin} {
		if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: sub, Name: "n" + sub, Email: sub + "@example.com"}); err != nil {
			t.Fatal(err)
		}
		store.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	if _, err := e.AddGroupingPolicy(subOrgOwner, db.OrganizationOwnerRole, db.OrganizationDomain(db.DefaultOrganization())); err != nil {
		t.Fatal(err)
	}
	rig := &subscriptionRig{t: t, pool: pool, q: q, vols: newFakeAuthVolumes(), logs: &lockedLog{}}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	rig.api = NewClaudeSubscriptionAPI(pool, func(id string) string { return "claude-auth-" + id }, log).WithVolumes(rig.vols)
	r := NewRouter("t", "0").WithAuth(store, authz).WithTokens(q, authz).WithLog(log)
	for _, err := range []error{
		Register(r, op(http.MethodGet, MeSubscriptionsPath, Authenticated), rig.api.List),
		Register(r, Operation{OperationID: "create-my-sub", Method: http.MethodPost, Path: MeSubscriptionsPath, Permission: Authenticated, DefaultStatus: http.StatusCreated}, rig.api.Create),
		Register(r, op(http.MethodPatch, MeSubscriptionPath, Authenticated), rig.api.Patch),
		Register(r, op(http.MethodDelete, MeSubscriptionPath, Authenticated), rig.api.Delete),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *subscriptionRig) do(as, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case strings.HasPrefix(as, "Bearer "):
		req.Header.Set("Authorization", as)
	case as != "":
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(as)})
	}
	rig.h.ServeHTTP(rec, req)
	return rec
}

func subPath(id string) string { return strings.Replace(MeSubscriptionPath, "{subscriptionID}", id, 1) }

func decodeSub(t *testing.T, rec *httptest.ResponseRecorder) ClaudeSubscription {
	t.Helper()
	var out struct {
		Subscription ClaudeSubscription `json:"subscription"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Subscription
}

// create registers a subscription as as (named name when not empty).
func (rig *subscriptionRig) create(as, name string, makeDefault bool) (*httptest.ResponseRecorder, ClaudeSubscription) {
	rig.t.Helper()
	f := map[string]any{}
	if name != "" {
		f["name"] = name
	}
	if makeDefault {
		f["default"] = true
	}
	b, _ := json.Marshal(f)
	rec := rig.do(as, http.MethodPost, MeSubscriptionsPath, string(b))
	return rec, decodeSub(rig.t, rec)
}

func (rig *subscriptionRig) mustCreate(as, name string) ClaudeSubscription {
	rig.t.Helper()
	rec, s := rig.create(as, name, false)
	if rec.Code != http.StatusCreated {
		rig.t.Fatalf("create as %s = %d: %s", as, rec.Code, rec.Body)
	}
	return s
}

func (rig *subscriptionRig) list(as string) []ClaudeSubscription {
	rig.t.Helper()
	rec := rig.do(as, http.MethodGet, MeSubscriptionsPath, "")
	if rec.Code != http.StatusOK {
		rig.t.Fatalf("list as %s = %d: %s", as, rec.Code, rec.Body)
	}
	var out struct {
		Subscriptions []ClaudeSubscription `json:"subscriptions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		rig.t.Fatal(err)
	}
	return out.Subscriptions
}

func defaultsOf(subs []ClaudeSubscription) (ids []string) {
	for _, s := range subs {
		if s.IsDefault {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

// attempt reads the two columns that record a sign-in attempt.
func (rig *subscriptionRig) attempt(id string) (started, failed pgtype.Timestamptz) {
	rig.t.Helper()
	if err := rig.pool.QueryRow(context.Background(), `SELECT login_started_at, login_error_at FROM user_claude_subscriptions WHERE id = $1`, id).Scan(&started, &failed); err != nil {
		rig.t.Fatal(err)
	}
	return
}

func (rig *subscriptionRig) status(id string) (status string, email, org pgtype.Text, login, used pgtype.Timestamptz) {
	rig.t.Helper()
	if err := rig.pool.QueryRow(context.Background(), `SELECT status, account_email, account_org, last_login_at, last_used_at FROM user_claude_subscriptions WHERE id = $1`, id).
		Scan(&status, &email, &org, &login, &used); err != nil {
		rig.t.Fatal(err)
	}
	return
}

func TestClaudeSubscriptionLifecycle(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	rec, s1 := rig.create(subUserA, "  Work  ", false)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	if s1.Name == nil || *s1.Name != "Work" || s1.Status != SubscriptionPendingLogin || !s1.IsDefault || s1.AccountEmail != nil || s1.LastUsedAt != nil || s1.LastLoginAt != nil {
		t.Fatalf("created = %+v", s1)
	}
	if !rig.vols.live[s1.ID] || len(rig.vols.provisions) != 1 {
		t.Fatalf("the volume was not provisioned for %s: %v", s1.ID, rig.vols.provisions)
	}
	for _, k := range []string{"credential", "ciphertext", "token"} {
		if strings.Contains(rec.Body.String(), k) {
			t.Fatalf("the answer mentions %q: %s", k, rec.Body)
		}
	}
	s2 := rig.mustCreate(subUserA, "")
	if s2.Name != nil || s2.IsDefault {
		t.Fatalf("second = %+v", s2)
	}
	if got := rig.list(subUserA); len(got) != 2 || got[0].ID != s1.ID || got[1].ID != s2.ID {
		t.Fatalf("list = %+v", got)
	}
	if rec, _ := rig.create(subUserA, "WORK", false); rec.Code != http.StatusConflict {
		t.Fatalf("a duplicate name ignoring case = %d, want 409: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(subUserA, http.MethodPatch, subPath(s2.ID), `{"name":"work"}`); rec.Code != http.StatusConflict {
		t.Fatalf("a rename onto an existing name = %d, want 409", rec.Code)
	}
	rig.mustCreate(subUserB, "work")
	if rec := rig.do(subUserA, http.MethodPatch, subPath(s2.ID), `{"name":" Home "}`); rec.Code != 200 || decodeSub(t, rec).Name == nil || *decodeSub(t, rec).Name != "Home" {
		t.Fatalf("rename = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(subUserA, http.MethodPatch, subPath(s2.ID), `{"name":""}`); rec.Code != 200 || decodeSub(t, rec).Name != nil {
		t.Fatalf("clear the name = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(subUserA, http.MethodPatch, subPath(s2.ID), `{"is_default":true}`); rec.Code != 200 {
		t.Fatalf("set default = %d: %s", rec.Code, rec.Body)
	}
	if got := defaultsOf(rig.list(subUserA)); len(got) != 1 || got[0] != s2.ID {
		t.Fatalf("defaults = %v, want only %s", got, s2.ID)
	}
	rec, s3 := rig.create(subUserA, "", true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("default create = %d", rec.Code)
	}
	if got := defaultsOf(rig.list(subUserA)); len(got) != 1 || got[0] != s3.ID {
		t.Fatalf("defaults after a default create = %v, want only %s", got, s3.ID)
	}
	if rec := rig.do(subUserA, http.MethodPatch, subPath(s3.ID), `{"is_default":false}`); rec.Code != 200 {
		t.Fatalf("clear default = %d", rec.Code)
	}
	if got := defaultsOf(rig.list(subUserA)); len(got) != 0 {
		t.Fatalf("defaults after clearing = %v", got)
	}
	if got := defaultsOf(rig.list(subUserB)); len(got) != 1 {
		t.Fatalf("B's defaults = %v, want its one", got)
	}
	if rec := rig.do(subUserA, http.MethodPatch, subPath(s1.ID), `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty patch = %d", rec.Code)
	}
	if rec := rig.do(subUserA, http.MethodPatch, subPath(s1.ID), `{"name":"`+strings.Repeat("n", 65)+`"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a long name = %d", rec.Code)
	}
	if rec := rig.do(subUserA, http.MethodPatch, subPath(s1.ID), `{"name":"a\nb"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a control character in a name = %d", rec.Code)
	}
	// Delete removes the volume and the row; the second delete is 404.
	if rec := rig.do(subUserA, http.MethodDelete, subPath(s1.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	if rig.vols.live[s1.ID] {
		t.Fatal("the volume outlived its subscription")
	}
	if rec := rig.do(subUserA, http.MethodDelete, subPath(s1.ID), ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete = %d", rec.Code)
	}
	if got := rig.list(subUserA); len(got) != 2 {
		t.Fatalf("list after delete = %d, want 2", len(got))
	}
	if rec := rig.do(subUserA, http.MethodDelete, subPath("not-a-uuid"), ""); rec.Code != http.StatusNotFound && rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("malformed id = %d", rec.Code)
	}
}

// TestClaudeSubscriptionVolumeFailures: the volume and the row stay in step. A
// volume that cannot be made leaves no row; a row that cannot be stored takes
// its volume away; a volume that cannot be removed leaves the row for a retry;
// and without volumes nothing is registered.
func TestClaudeSubscriptionVolumeFailures(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	rig.vols.failProvision = errors.New("api down")
	if rec, _ := rig.create(subUserA, "x", false); rec.Code != http.StatusInternalServerError {
		t.Fatalf("a failed provision = %d, want 500", rec.Code)
	}
	if got := rig.list(subUserA); len(got) != 0 {
		t.Fatalf("a failed provision left %d rows", len(got))
	}
	if len(rig.vols.removed()) != 1 {
		t.Fatalf("a failed provision did not clean up its volume: removals %v", rig.vols.removed())
	}
	rig.vols.failProvision = nil
	rig.mustCreate(subUserA, "taken")
	before, removedBefore := len(rig.vols.provisions), len(rig.vols.removed())
	if rec, _ := rig.create(subUserA, "TAKEN", false); rec.Code != http.StatusConflict {
		t.Fatalf("a duplicate name = %d, want 409", rec.Code)
	}
	if len(rig.vols.provisions) != before || len(rig.vols.removed()) != removedBefore {
		t.Fatalf("a refused create touched volumes: provisions %d (was %d), removals %v", len(rig.vols.provisions), before, rig.vols.removed())
	}
	if rig.vols.liveCount() != 1 {
		t.Fatalf("%d live volumes, want only the first subscription's", rig.vols.liveCount())
	}
	s := rig.mustCreate(subUserA, "keep")
	rig.vols.failRemove = errors.New("api down")
	if rec := rig.do(subUserA, http.MethodDelete, subPath(s.ID), ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("a failed volume removal = %d, want 500", rec.Code)
	}
	if got := rig.list(subUserA); len(got) != 2 {
		t.Fatalf("a failed volume removal dropped the row: %d left", len(got))
	}
	rig.vols.failRemove = nil
	if rec := rig.do(subUserA, http.MethodDelete, subPath(s.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("the retry = %d", rec.Code)
	}
	rig.api.volumes = nil
	if rec, _ := rig.create(subUserA, "novol", false); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("create without volumes = %d, want 503", rec.Code)
	}
	// Delete without volumes refuses, and the row stays rather than orphaning a volume.
	keep := rig.list(subUserA)
	if len(keep) != 1 {
		t.Fatalf("%d rows before the delete, want 1", len(keep))
	}
	if rec := rig.do(subUserA, http.MethodDelete, subPath(keep[0].ID), ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("delete without volumes = %d, want 503", rec.Code)
	}
	if got := rig.list(subUserA); len(got) != 1 {
		t.Fatalf("a refused delete dropped a row: %d left", len(got))
	}
	// Another user's id is still 404 there, not 503.
	if rec := rig.do(subUserB, http.MethodDelete, subPath(keep[0].ID), ""); rec.Code != http.StatusNotFound {
		t.Fatalf("another user's delete without volumes = %d, want 404", rec.Code)
	}
}

// TestClaudeSubscriptionCap: a user may have MaxClaudeSubscriptions, the next
// create is 409 with a clear message and provisions nothing, deleting one frees
// a place, and the cap is per user.
func TestClaudeSubscriptionCap(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	var first ClaudeSubscription
	for i := 0; i < MaxClaudeSubscriptions; i++ {
		s := rig.mustCreate(subUserA, "")
		if i == 0 {
			first = s
		}
	}
	before := len(rig.vols.provisions)
	rec, _ := rig.create(subUserA, "", false)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "most Claude subscriptions") {
		t.Fatalf("a sixth = %d: %s", rec.Code, rec.Body)
	}
	if len(rig.vols.provisions) != before {
		t.Fatalf("a refused create provisioned a volume")
	}
	if got := rig.list(subUserA); len(got) != MaxClaudeSubscriptions {
		t.Fatalf("%d subscriptions, want %d", len(got), MaxClaudeSubscriptions)
	}
	rig.mustCreate(subUserB, "") // the cap is per user
	if rec := rig.do(subUserA, http.MethodDelete, subPath(first.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d", rec.Code)
	}
	rig.mustCreate(subUserA, "")
}

// TestClaudeSubscriptionIsolation: another user, an Organization Owner and the
// Admin reach nothing of a user's subscription by any route; each gets the
// same 404 as for an id that does not exist, the owner's row is untouched, and
// no volume is touched.
func TestClaudeSubscriptionIsolation(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	s := rig.mustCreate(subUserA, "mine")
	missing := "00000000-0000-4000-8000-000000000000"
	for _, who := range []string{subUserB, subOrgOwner, subAdmin} {
		for _, c := range []struct{ method, body string }{
			{http.MethodPatch, `{"name":"stolen"}`},
			{http.MethodPatch, `{"is_default":false}`},
			{http.MethodPatch, `{"is_default":true}`},
			{http.MethodDelete, ""},
		} {
			got := rig.do(who, c.method, subPath(s.ID), c.body)
			if got.Code != http.StatusNotFound {
				t.Errorf("%s %s as %s = %d, want 404: %s", c.method, c.body, who, got.Code, got.Body)
			}
			if want := rig.do(who, c.method, subPath(missing), c.body); want.Code != got.Code || want.Body.String() != got.Body.String() {
				t.Errorf("%s %s as %s tells another user's id from a missing one: %d %s vs %d %s", c.method, c.body, who, got.Code, got.Body, want.Code, want.Body)
			}
		}
		if got := rig.list(who); len(got) != 0 {
			t.Errorf("%s lists %d of another user's subscriptions", who, len(got))
		}
	}
	got := rig.list(subUserA)
	if len(got) != 1 || got[0].ID != s.ID || got[0].Name == nil || *got[0].Name != "mine" || !got[0].IsDefault {
		t.Fatalf("the owner's subscription after the attempts = %+v", got)
	}
	if !rig.vols.live[s.ID] || len(rig.vols.removed()) != 0 {
		t.Fatalf("another user's delete touched the volume: live=%v removals=%v", rig.vols.live, rig.vols.removed())
	}
}

// TestClaudeSubscriptionQueriesAreKeyedByOwner pins the owner predicate of each
// query on its own. The routes check ownership by reading first, so a query
// whose predicate were dropped would still be shielded there; the relay and the
// planner reach them directly.
func TestClaudeSubscriptionQueriesAreKeyedByOwner(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	ctx := context.Background()
	a := rig.mustCreate(subUserA, "mine")
	id, _ := parseSubscriptionID(a.ID)
	b := subUserB

	if _, err := rig.q.GetClaudeSubscription(ctx, sqlc.GetClaudeSubscriptionParams{OwnerUserID: b, ID: id}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("GetClaudeSubscription as B = %v, want no rows", err)
	}
	if rows, err := rig.q.ListClaudeSubscriptions(ctx, b); err != nil || len(rows) != 0 {
		t.Errorf("ListClaudeSubscriptions as B = %d rows, %v", len(rows), err)
	}
	if n, err := rig.q.CountClaudeSubscriptions(ctx, b); err != nil || n != 0 {
		t.Errorf("CountClaudeSubscriptions as B = %d, %v", n, err)
	}
	for name, run := range map[string]func() (int64, error){
		"Rename": func() (int64, error) {
			return rig.q.RenameClaudeSubscription(ctx, sqlc.RenameClaudeSubscriptionParams{OwnerUserID: b, ID: id, Name: pgtype.Text{String: "x", Valid: true}})
		},
		"SetDefault": func() (int64, error) {
			return rig.q.SetClaudeSubscriptionDefault(ctx, sqlc.SetClaudeSubscriptionDefaultParams{OwnerUserID: b, ID: id, IsDefault: false})
		},
		"ClearDefault": func() (int64, error) { return rig.q.ClearClaudeSubscriptionDefault(ctx, b) },
		"Touch": func() (int64, error) {
			return rig.q.TouchClaudeSubscription(ctx, sqlc.TouchClaudeSubscriptionParams{OwnerUserID: b, ID: id})
		},
		"MarkLoginStarted": func() (int64, error) {
			return rig.q.MarkClaudeSubscriptionLoginStarted(ctx, sqlc.MarkClaudeSubscriptionLoginStartedParams{OwnerUserID: b, ID: id})
		},
		"MarkActive": func() (int64, error) {
			return rig.q.MarkClaudeSubscriptionActive(ctx, sqlc.MarkClaudeSubscriptionActiveParams{OwnerUserID: b, ID: id})
		},
		"MarkSignedOut": func() (int64, error) {
			return rig.q.MarkClaudeSubscriptionSignedOut(ctx, sqlc.MarkClaudeSubscriptionSignedOutParams{OwnerUserID: b, ID: id})
		},
		"MarkError": func() (int64, error) {
			return rig.q.MarkClaudeSubscriptionError(ctx, sqlc.MarkClaudeSubscriptionErrorParams{OwnerUserID: b, ID: id})
		},
		"Delete": func() (int64, error) {
			return rig.q.DeleteClaudeSubscription(ctx, sqlc.DeleteClaudeSubscriptionParams{OwnerUserID: b, ID: id})
		},
	} {
		if n, err := run(); err != nil || n != 0 {
			t.Errorf("%s as B changed %d rows, %v", name, n, err)
		}
	}
	var name pgtype.Text
	var def bool
	var status string
	var used pgtype.Timestamptz
	if err := rig.pool.QueryRow(ctx, `SELECT name, is_default, status, last_used_at FROM user_claude_subscriptions WHERE id = $1`, id).Scan(&name, &def, &status, &used); err != nil {
		t.Fatalf("A's row is gone: %v", err)
	}
	if name.String != "mine" || !def || status != SubscriptionPendingLogin || used.Valid {
		t.Fatalf("A's row after B's queries: name=%v default=%v status=%s last_used=%v", name, def, status, used)
	}
}

// TestOpenSubscription: the planner's method returns the volume name to the
// owner only, only once the subscription is active, and records the use.
func TestOpenSubscription(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	ctx := context.Background()
	s := rig.mustCreate(subUserA, "")
	for _, st := range []string{SubscriptionPendingLogin, SubscriptionSignedOut, SubscriptionError} {
		if _, err := rig.pool.Exec(ctx, `UPDATE user_claude_subscriptions SET status = $1 WHERE id = $2`, st, s.ID); err != nil {
			t.Fatal(err)
		}
		if vol, err := rig.api.OpenSubscription(ctx, subUserA, s.ID); !errors.Is(err, ErrSubscriptionNotActive) || vol != "" {
			t.Errorf("OpenSubscription while %s = %q, %v; want ErrSubscriptionNotActive", st, vol, err)
		}
		if _, _, _, _, used := rig.status(s.ID); used.Valid {
			t.Errorf("a refused open recorded a use while %s", st)
		}
	}
	if err := rig.api.MarkActive(ctx, subUserA, s.ID, "a@example.com", "Acme"); err != nil {
		t.Fatal(err)
	}
	vol, err := rig.api.OpenSubscription(ctx, subUserA, s.ID)
	if err != nil || vol != "claude-auth-"+s.ID {
		t.Fatalf("OpenSubscription as the owner = %q, %v", vol, err)
	}
	if _, _, _, _, used := rig.status(s.ID); !used.Valid {
		t.Fatal("OpenSubscription did not record last_used_at")
	}
	if list := rig.list(subUserA); list[0].LastUsedAt == nil {
		t.Fatal("the list does not show last_used_at")
	}
	for _, who := range []string{subUserB, subOrgOwner, subAdmin, "", "nobody"} {
		vol, err := rig.api.OpenSubscription(ctx, who, s.ID)
		if !errors.Is(err, ErrNoSubscription) || vol != "" {
			t.Errorf("OpenSubscription as %q = %q, %v; want ErrNoSubscription", who, vol, err)
		}
	}
	for _, id := range []string{"00000000-0000-4000-8000-000000000000", "not-a-uuid", ""} {
		if _, err := rig.api.OpenSubscription(ctx, subUserA, id); !errors.Is(err, ErrNoSubscription) {
			t.Errorf("OpenSubscription of %q = %v, want ErrNoSubscription", id, err)
		}
	}
}

// TestClaudeSubscriptionRelayMarks: the login relay's methods record the
// account and refuse another user's subscription without changing it.
func TestClaudeSubscriptionRelayMarks(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	ctx := context.Background()
	s := rig.mustCreate(subUserA, "")
	if err := rig.api.MarkActive(ctx, subUserA, s.ID, "a@example.com", "Acme"); err != nil {
		t.Fatal(err)
	}
	st, email, org, login, _ := rig.status(s.ID)
	if st != SubscriptionActive || email.String != "a@example.com" || org.String != "Acme" || !login.Valid {
		t.Fatalf("after MarkActive: %s %v %v %v", st, email, org, login)
	}
	if err := rig.api.MarkActive(ctx, subUserA, s.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, email, org, _, _ := rig.status(s.ID); email.Valid || org.Valid {
		t.Fatalf("an empty account is stored as %v %v, want none", email, org)
	}
	if err := rig.api.MarkActive(ctx, subUserA, s.ID, "keep@example.com", "Keep"); err != nil {
		t.Fatal(err)
	}
	calls := map[string]func(owner, id string) error{
		"MarkLoginStarted": func(o, id string) error { return rig.api.MarkLoginStarted(ctx, o, id) },
		"MarkActive":       func(o, id string) error { return rig.api.MarkActive(ctx, o, id, "evil@example.com", "Evil") },
		"MarkSignedOut":    func(o, id string) error { return rig.api.MarkSignedOut(ctx, o, id) },
		"MarkError":        func(o, id string) error { return rig.api.MarkError(ctx, o, id) },
	}
	for name, call := range calls {
		for _, who := range []string{subUserB, subOrgOwner, subAdmin} {
			if err := call(who, s.ID); !errors.Is(err, ErrNoSubscription) {
				t.Errorf("%s as %s = %v, want ErrNoSubscription", name, who, err)
			}
		}
		for _, id := range []string{"00000000-0000-4000-8000-000000000000", "junk"} {
			if err := call(subUserA, id); !errors.Is(err, ErrNoSubscription) {
				t.Errorf("%s of %q = %v, want ErrNoSubscription", name, id, err)
			}
		}
	}
	if st, email, org, _, _ := rig.status(s.ID); st != SubscriptionActive || email.String != "keep@example.com" || org.String != "Keep" {
		t.Fatalf("the owner's row after the attempts: %s %v %v", st, email, org)
	}
	if started, failed := rig.attempt(s.ID); started.Valid || failed.Valid {
		t.Fatalf("another user's marks recorded an attempt: %v %v", started, failed)
	}
}

// TestClaudeSubscriptionLoginTransitions pins every transition of the status
// and the two attempt columns, from every status. A sign-in attempt never takes
// an active subscription out of service (a re-login that is started, or that
// fails, leaves it active and usable), and the others move as the relay needs.
func TestClaudeSubscriptionLoginTransitions(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	ctx := context.Background()
	type state struct {
		status           string
		started, errored bool
	}
	ops := map[string]func(id string) error{
		"started":   func(id string) error { return rig.api.MarkLoginStarted(ctx, subUserA, id) },
		"active":    func(id string) error { return rig.api.MarkActive(ctx, subUserA, id, "a@example.com", "Acme") },
		"error":     func(id string) error { return rig.api.MarkError(ctx, subUserA, id) },
		"signedout": func(id string) error { return rig.api.MarkSignedOut(ctx, subUserA, id) },
	}
	// from: the setup that reaches each starting state, including an active one
	// with a re-login already under way, and one whose re-login already failed.
	from := map[string][]string{
		"pending_login":      nil,
		"active":             {"active"},
		"active+relogin":     {"active", "started"},
		"active+failed":      {"active", "error"},
		"signed_out":         {"signedout"},
		"error":              {"error"},
		"pending+logging in": {"started"},
	}
	want := map[string]map[string]state{
		"pending_login":      {"started": {"pending_login", true, false}, "active": {"active", false, false}, "error": {"error", false, true}, "signedout": {"signed_out", false, false}},
		"active":             {"started": {"active", true, false}, "active": {"active", false, false}, "error": {"active", false, true}, "signedout": {"signed_out", false, false}},
		"active+relogin":     {"started": {"active", true, false}, "active": {"active", false, false}, "error": {"active", false, true}, "signedout": {"signed_out", false, false}},
		"active+failed":      {"started": {"active", true, false}, "active": {"active", false, false}, "error": {"active", false, true}, "signedout": {"signed_out", false, false}},
		"signed_out":         {"started": {"pending_login", true, false}, "active": {"active", false, false}, "error": {"error", false, true}, "signedout": {"signed_out", false, false}},
		"error":              {"started": {"pending_login", true, false}, "active": {"active", false, false}, "error": {"error", false, true}, "signedout": {"signed_out", false, false}},
		"pending+logging in": {"started": {"pending_login", true, false}, "active": {"active", false, false}, "error": {"error", false, true}, "signedout": {"signed_out", false, false}},
	}
	for fromName, setup := range from {
		for opName, op := range ops {
			s := rig.mustCreate(subUserA, "")
			for _, step := range setup {
				if err := ops[step](s.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := op(s.ID); err != nil {
				t.Fatal(err)
			}
			st, _, _, _, _ := rig.status(s.ID)
			started, failed := rig.attempt(s.ID)
			got := state{st, started.Valid, failed.Valid}
			if w := want[fromName][opName]; got != w {
				t.Errorf("%s then %s = %+v, want %+v", fromName, opName, got, w)
			}
			// What the planner sees: an active subscription stays usable through an attempt.
			_, err := rig.api.OpenSubscription(ctx, subUserA, s.ID)
			if usable := err == nil; usable != (got.status == SubscriptionActive) {
				t.Errorf("%s then %s: status %s, OpenSubscription = %v", fromName, opName, got.status, err)
			}
			// Free the place: a user may have only MaxClaudeSubscriptions.
			if rec := rig.do(subUserA, http.MethodDelete, subPath(s.ID), ""); rec.Code != http.StatusNoContent {
				t.Fatalf("cleanup delete = %d", rec.Code)
			}
		}
	}
	// A sign-out forgets the account, and a re-login does not.
	s := rig.mustCreate(subUserA, "")
	_ = rig.api.MarkActive(ctx, subUserA, s.ID, "a@example.com", "Acme")
	_ = rig.api.MarkLoginStarted(ctx, subUserA, s.ID)
	if _, email, _, _, _ := rig.status(s.ID); email.String != "a@example.com" {
		t.Errorf("a re-login forgot the account: %v", email)
	}
	_ = rig.api.MarkSignedOut(ctx, subUserA, s.ID)
	if _, email, org, _, _ := rig.status(s.ID); email.Valid || org.Valid {
		t.Errorf("a sign-out kept the account: %v %v", email, org)
	}
	// The list shows the attempt.
	_ = rig.api.MarkActive(ctx, subUserA, s.ID, "a@example.com", "Acme")
	_ = rig.api.MarkLoginStarted(ctx, subUserA, s.ID)
	var got ClaudeSubscription
	for _, c := range rig.list(subUserA) {
		if c.ID == s.ID {
			got = c
		}
	}
	if got.Status != SubscriptionActive || got.LoginStartedAt == nil || got.LoginErrorAt != nil {
		t.Errorf("the list shows %+v for an active subscription mid re-login", got)
	}
}

// TestClaudeSubscriptionRefusesTokensAndAnonymous: a project token is 403 on
// every route and changes nothing; no credentials is 401; the handlers refuse
// a caller with no session when called without the guard.
func TestClaudeSubscriptionRefusesTokensAndAnonymous(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	ctx := context.Background()
	s := rig.mustCreate(subUserA, "")
	project, _ := newUUID()
	if _, err := rig.q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "subs", Name: "subs", CreatedBy: subAdmin, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	routes := []struct{ method, path, body string }{
		{http.MethodGet, MeSubscriptionsPath, ""},
		{http.MethodPost, MeSubscriptionsPath, `{}`},
		{http.MethodPatch, subPath(s.ID), `{"name":"x"}`},
		{http.MethodDelete, subPath(s.ID), ""},
	}
	for _, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole} {
		secret, _, err := db.MintProjectToken(ctx, rig.q, project, strings.ToLower(strings.ReplaceAll(role, " ", "-")), role, subAdmin, time.Time{}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range routes {
			if rec := rig.do("Bearer "+secret, c.method, c.path, c.body); rec.Code != http.StatusForbidden {
				t.Errorf("%s token %s %s = %d, want 403: %s", role, c.method, c.path, rec.Code, rec.Body)
			}
		}
	}
	for _, c := range routes {
		if rec := rig.do("", c.method, c.path, c.body); rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", c.method, c.path, rec.Code)
		}
	}
	if got := rig.list(subUserA); len(got) != 1 {
		t.Fatalf("A has %d subscriptions after the refused calls, want 1", len(got))
	}
	if _, err := rig.api.List(ctx, nil); err == nil {
		t.Error("List answered a caller with no session")
	}
	if _, err := rig.api.Create(ctx, &CreateClaudeSubscriptionInput{}); err == nil {
		t.Error("Create answered a caller with no session")
	}
	if _, err := rig.api.Patch(ctx, &PatchClaudeSubscriptionInput{}); err == nil {
		t.Error("Patch answered a caller with no session")
	}
	if _, err := rig.api.Delete(ctx, &ClaudeSubscriptionInput{}); err == nil {
		t.Error("Delete answered a caller with no session")
	}
	if len(rig.vols.provisions) != 1 {
		t.Errorf("refused calls provisioned volumes: %v", rig.vols.provisions)
	}
}

// TestClaudeSubscriptionTableRules: the migration's own constraints, which
// guard the table against a writer that is not this package, and the point of
// the design: the table has no column that could hold a credential.
func TestClaudeSubscriptionTableRules(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	ctx := context.Background()
	insert := func(owner string, name any, status string, def bool) error {
		id, _ := newUUID()
		_, err := rig.pool.Exec(ctx, `INSERT INTO user_claude_subscriptions (id, owner_user_id, name, status, is_default) VALUES ($1, $2, $3, $4, $5)`, id, owner, name, status, def)
		return err
	}
	code := func(err error) string {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			return pgErr.Code + " " + pgErr.ConstraintName
		}
		return "none"
	}
	if err := insert(subUserA, "first", "pending_login", true); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"a second default":     {insert(subUserA, "second", "active", true), "23505 user_claude_subscriptions_owner_default_key"},
		"a name ignoring case": {insert(subUserA, "FIRST", "active", false), "23505 user_claude_subscriptions_owner_name_key"},
		"another status":       {insert(subUserA, nil, "logged_in", false), "23514 user_claude_subscriptions_status_check"},
		"an untrimmed name":    {insert(subUserA, " pad", "active", false), "23514 user_claude_subscriptions_name_check"},
		"an unknown owner":     {insert("no-such-user", nil, "active", false), "23503 user_claude_subscriptions_owner_user_id_fkey"},
	} {
		if got := code(c.err); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
	for i := 0; i < 3; i++ {
		if err := insert(subUserA, nil, "signed_out", false); err != nil {
			t.Fatalf("unnamed non-default row %d: %v", i, err)
		}
	}
	if err := insert(subUserB, "first", "error", true); err != nil {
		t.Fatalf("another user's name and default: %v", err)
	}
	rows, err := rig.pool.Query(ctx, `SELECT column_name FROM information_schema.columns WHERE table_name = 'user_claude_subscriptions'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		n++
		for _, bad := range []string{"cipher", "token", "secret", "credential", "password", "key"} {
			if strings.Contains(c, bad) {
				t.Errorf("column %q could hold a credential", c)
			}
		}
	}
	if n != 12 {
		t.Errorf("%d columns, want the 12 of the design", n)
	}
	if _, err := rig.pool.Exec(ctx, `DELETE FROM users WHERE subject = $1`, subUserB); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM user_claude_subscriptions WHERE owner_user_id = $1`, subUserB).Scan(&left); err != nil || left != 0 {
		t.Fatalf("subscriptions of a deleted user: %d, %v", left, err)
	}
}

// TestMarkSignedOutSince (IMM-2958): a run's failed login marks an active
// subscription signed out only when it was not signed in again after the run
// began, only for its owner, and only from active.
func TestMarkSignedOutSince(t *testing.T) {
	t.Parallel()
	rig := newSubscriptionRig(t)
	ctx := context.Background()
	s := rig.mustCreate(subUserA, "")
	if err := rig.api.MarkActive(ctx, subUserA, s.ID, "a@example.com", "Acme"); err != nil {
		t.Fatal(err)
	}
	// The run began before the login that just happened: refused, still active.
	if ok, err := rig.api.MarkSignedOutSince(ctx, subUserA, s.ID, time.Now().Add(-time.Hour)); err != nil || ok {
		t.Fatalf("a run older than the login = %v %v, want not marked", ok, err)
	}
	if st, _, _, _, _ := rig.status(s.ID); st != SubscriptionActive {
		t.Fatalf("status = %s, want active", st)
	}
	// Another user's call changes nothing.
	if ok, err := rig.api.MarkSignedOutSince(ctx, subUserB, s.ID, time.Now().Add(time.Hour)); err != nil || ok {
		t.Fatalf("another user's mark = %v %v, want not marked", ok, err)
	}
	if st, _, _, _, _ := rig.status(s.ID); st != SubscriptionActive {
		t.Fatalf("another user's mark changed the status to %s", st)
	}
	// A run that began after the login: marked, account forgotten.
	if ok, err := rig.api.MarkSignedOutSince(ctx, subUserA, s.ID, time.Now().Add(time.Hour)); err != nil || !ok {
		t.Fatalf("a run newer than the login = %v %v, want marked", ok, err)
	}
	if st, email, _, _, _ := rig.status(s.ID); st != SubscriptionSignedOut || email.Valid {
		t.Fatalf("after the mark: %s %v", st, email)
	}
	// Not active any more: nothing to mark.
	if ok, err := rig.api.MarkSignedOutSince(ctx, subUserA, s.ID, time.Now().Add(time.Hour)); err != nil || ok {
		t.Fatalf("a repeat = %v %v, want not marked", ok, err)
	}
}
