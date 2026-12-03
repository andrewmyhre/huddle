package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These cover the upstream model lists in a project's providers list
// (IMM-2188): a provider neither it nor the project limits gets the models
// its upstream lists, through ProviderAPI.ListedModels over an httptest
// upstream, with no Postgres.

// countingUpstream is an httptest upstream that counts its requests and
// answers each with answer.
type countingUpstream struct {
	*httptest.Server
	hits atomic.Int32
}

func newCountingUpstream(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) *countingUpstream {
	t.Helper()
	u := &countingUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		answer(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

// modelsRig is the session rig with a real ProviderAPI behind its
// providers list, reading provider rows from rows.
type modelsRig struct {
	*convAPIRig
	prov *ProviderAPI
	rows map[[16]byte]sqlc.Provider
	logs *lockedLog
	now  time.Time
}

func newModelsRig(t *testing.T) *modelsRig {
	t.Helper()
	rig := &modelsRig{convAPIRig: newConvAPIRig(t, nil), rows: map[[16]byte]sqlc.Provider{}, logs: &lockedLog{}, now: time.Unix(1_700_000_000, 0)}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	rig.prov = allowLoopbackUpstreams(t, NewProviderAPI(nil, newTestBox(t), log))
	rig.prov.now = func() time.Time { return rig.now }
	rig.prov.loadProvider = func(_ context.Context, id pgtype.UUID) (sqlc.Provider, error) {
		row, ok := rig.rows[id.Bytes]
		if !ok {
			return sqlc.Provider{}, pgx.ErrNoRows
		}
		return row, nil
	}
	rig.api.listModels = rig.prov.ListedModels
	// The lab's plan for the providers addProvider adds, as the rig's own
	// plan does for its Claude.
	plan := rig.api.plan
	rig.api.plan = func(ctx context.Context, org pgtype.UUID, c LabConfig) (labPlan, error) {
		id, err := parseUUID(c.ProviderID)
		row, ok := rig.rows[id.Bytes]
		if err != nil || !ok {
			return plan(ctx, org, c)
		}
		c.Model = strings.TrimSpace(c.Model)
		env, err := LabEnv(row, []byte(convSecret), c.Model)
		if err != nil {
			return labPlan{}, labEnvError(err)
		}
		return labPlan{cfg: c, provider: row, env: env, secret: []byte(convSecret),
			harness: LabHarness{Image: "registry.invalid/harness:1"}}, nil
	}
	return rig
}

// addProvider adds a provider the project may choose, with the given
// allowed_models (nil: every model), served by upstream with credential.
func (rig *modelsRig) addProvider(t *testing.T, name string, allowed []byte, upstream, credential string) pgtype.UUID {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := rig.prov.box.Seal([]byte(credential), id.Bytes[:])
	if err != nil {
		t.Fatal(err)
	}
	rig.rows[id.Bytes] = sqlc.Provider{ID: id, Name: name, Kind: string(KindOpenAICompatible), BaseUrl: upstream, CredentialCiphertext: sealed, AllowedModels: allowed}
	rig.db.mu.Lock()
	rig.db.choices = append(rig.db.choices, sqlc.ListProviderChoicesRow{ID: id, Name: name, Kind: string(KindOpenAICompatible), AllowedModels: allowed})
	rig.db.providerNames[name] = id
	rig.db.mu.Unlock()
	return id
}

// TestListProjectProvidersListsUpstreamModels: an open provider gets its
// upstream's models in the upstream's order, asked with the stored
// credential; an upstream that is down or not 200 leaves the list empty;
// nothing about the upstream reaches the response or the logs.
func TestListProjectProvidersListsUpstreamModels(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	const secret = "sk-upstream-secret"
	var badAuth atomic.Int32
	open := newCountingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer "+secret {
			badAuth.Add(1)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"zeta"},{"id":"alpha"}]}`))
	})
	broken := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream body "+secret, http.StatusInternalServerError)
	})
	gone := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	goneURL := gone.URL
	gone.Close()
	rig.addProvider(t, "Open", nil, open.URL, secret)
	rig.addProvider(t, "Broken", nil, broken.URL, secret)
	rig.addProvider(t, "Gone", nil, goneURL, secret)

	out := rig.listChoices(t)
	if got, want := choiceSummary(out.Body.Providers), "Claude=claude-test,claude-other Open=zeta,alpha Broken= Gone="; got != want {
		t.Errorf("providers = %s, want %s", got, want)
	}
	if open.hits.Load() != 1 || broken.hits.Load() != 1 || badAuth.Load() != 0 {
		t.Errorf("upstream hits open=%d broken=%d bad auth=%d, want 1, 1, 0", open.hits.Load(), broken.hits.Load(), badAuth.Load())
	}
	raw := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), "").Body.String()
	logs := rig.logs.String()
	for _, leak := range []string{secret, open.URL, broken.URL, goneURL, "upstream body"} {
		if strings.Contains(raw, leak) || strings.Contains(logs, leak) {
			t.Errorf("%q leaked: response %s logs %s", leak, raw, logs)
		}
	}
	if strings.Contains(raw, `"models":null`) || !strings.Contains(raw, `"name":"Broken","accepts_temperature":true,"anthropic":false,"tier":"install","models":[]`) ||
		!strings.Contains(raw, `"name":"Gone","accepts_temperature":true,"anthropic":false,"tier":"install","models":[]`) || !strings.Contains(raw, `"name":"Open","accepts_temperature":true,"anthropic":false,"tier":"install","models":["zeta","alpha"]`) {
		t.Errorf("providers list %s: want Open with its upstream's models, Broken and Gone with [], never null", raw)
	}
	if !strings.Contains(logs, "cannot list a provider's models") {
		t.Errorf("logs %s: want the failed listing noted", logs)
	}
	// A failure is cached too, for listedModelsFailureTTL: neither is
	// asked again by the second list.
	if open.hits.Load() != 1 || broken.hits.Load() != 1 {
		t.Errorf("after a second list open=%d broken=%d, want 1 and 1", open.hits.Load(), broken.hits.Load())
	}
}

// TestListProjectProvidersRestrictedAsksNoUpstream: a provider with its own
// allowed_models, and an open provider the project narrows, keep their
// lists and ordering, and their upstream is never asked.
func TestListProjectProvidersRestrictedAsksNoUpstream(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	up := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"from-upstream"}]}`))
	})
	restricted := rig.addProvider(t, "Restricted", []byte(`["r2","r1"]`), up.URL, "k")
	open := rig.addProvider(t, "Open", nil, up.URL, "k")
	rig.editProject(t, func(p *sqlc.Project, rows *[]sqlc.ProjectProvider) {
		p.RestrictProviders = true
		*rows = []sqlc.ProjectProvider{
			{ProjectID: p.ID, ProviderID: restricted},
			{ProjectID: p.ID, ProviderID: open, Models: []byte(`["o2","o1"]`)},
		}
	})
	if got, want := choiceSummary(rig.listChoices(t).Body.Providers), "Restricted=r2,r1 Open=o2,o1"; got != want {
		t.Errorf("providers = %s, want %s", got, want)
	}
	if n := up.hits.Load(); n != 0 {
		t.Errorf("upstream asked %d times, want 0", n)
	}
	// The project not narrowing Open: now it is asked, once.
	rig.editProject(t, func(p *sqlc.Project, rows *[]sqlc.ProjectProvider) {
		*rows = []sqlc.ProjectProvider{{ProjectID: p.ID, ProviderID: restricted}, {ProjectID: p.ID, ProviderID: open}}
	})
	if got, want := choiceSummary(rig.listChoices(t).Body.Providers), "Restricted=r2,r1 Open=from-upstream"; got != want || up.hits.Load() != 1 {
		t.Errorf("providers = %s after %d asks, want %s after 1", got, up.hits.Load(), want)
	}
}

// TestListedModelsCache: a second list within the TTL asks no upstream; a
// patch (forgetListedModels) or the TTL passing asks again; a fetch that
// overlaps a patch does not store what it read.
func TestListedModelsCache(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	up := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	})
	id := rig.addProvider(t, "Open", nil, up.URL, "k")
	list := func() string { return choiceSummary(rig.listChoices(t).Body.Providers) }
	step := func(what string, wantHits int32) {
		t.Helper()
		if got := list(); got != "Claude=claude-test,claude-other Open=m" || up.hits.Load() != wantHits {
			t.Errorf("%s: providers %s after %d asks, want Open=m after %d", what, got, up.hits.Load(), wantHits)
		}
	}
	step("first list", 1)
	step("cached", 1)
	rig.now = rig.now.Add(listedModelsTTL - time.Second)
	step("just inside the TTL", 1)
	rig.now = rig.now.Add(2 * time.Second)
	step("past the TTL", 2)
	rig.prov.forgetListedModels(id)
	step("after a patch", 3)

	// A patch lands while a fetch is reading the row: the fetch's result is
	// returned but not cached, so the next list asks again.
	load := rig.prov.loadProvider
	rig.prov.loadProvider = func(ctx context.Context, pid pgtype.UUID) (sqlc.Provider, error) {
		rig.prov.forgetListedModels(pid)
		return load(ctx, pid)
	}
	rig.prov.forgetListedModels(id)
	step("fetch overlapping a patch", 4)
	rig.prov.loadProvider = load
	step("after the overlapped fetch", 5)
	step("cached again", 5)

	// What a caller does to its list does not reach the cache, whether it
	// got the list from the fetch (a miss) or from the cache (a hit).
	rig.prov.forgetListedModels(id)
	miss := rig.prov.ListedModels(context.Background(), id)
	miss[0] = "changed"
	if again := rig.prov.ListedModels(context.Background(), id); len(again) != 1 || again[0] != "m" || up.hits.Load() != 6 {
		t.Errorf("after a caller changed its missed copy = %v after %d asks, want [m] after 6", again, up.hits.Load())
	}
	got := rig.prov.ListedModels(context.Background(), id)
	got[0] = "changed"
	if again := rig.prov.ListedModels(context.Background(), id); len(again) != 1 || again[0] != "m" || up.hits.Load() != 6 {
		t.Errorf("after a caller changed its copy = %v after %d asks, want [m] after 6", again, up.hits.Load())
	}
}

// TestListProjectProvidersDefaultOnAnOpenProvider: on a provider neither
// level limits, the default is usable only when the upstream lists its
// model, and not when the upstream cannot be listed.
func TestListProjectProvidersDefaultOnAnOpenProvider(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	up := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"listed"}]}`))
	})
	id := rig.addProvider(t, "Open", nil, up.URL, "k")
	rig.setDefault(t, uuidString(id), "listed")
	if d := rig.listChoices(t).Body.Default; d == nil || d.Model != "listed" {
		t.Errorf("listed default = %+v, want listed on Open", d)
	}
	rig.setDefault(t, uuidString(id), "unlisted")
	if d := rig.listChoices(t).Body.Default; d != nil {
		t.Errorf("unlisted default = %+v, want null", d)
	}
	down := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	gone := rig.addProvider(t, "Down", nil, down.URL, "k")
	rig.setDefault(t, uuidString(gone), "listed")
	if d := rig.listChoices(t).Body.Default; d != nil {
		t.Errorf("default on an upstream that cannot be listed = %+v, want null", d)
	}
}

// TestListedModelsNoProvider: an unknown id, and a nil ProviderAPI (a
// server with none), list nothing.
func TestListedModelsNoProvider(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if got := rig.prov.ListedModels(context.Background(), id); got != nil {
		t.Errorf("unknown provider = %v, want nil", got)
	}
	var none *ProviderAPI
	if got := none.ListedModels(context.Background(), id); got != nil {
		t.Errorf("nil ProviderAPI = %v, want nil", got)
	}
}

// TestPatchAndDeleteForgetListedModels runs against the test Postgres: a
// Patch of a provider makes its next listing ask the upstream again (its
// base URL or credential may have changed), and a Delete drops its entry.
func TestPatchAndDeleteForgetListedModels(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	up := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	})
	p := rig.create(t, `{"name":"Cached","kind":"openai_compatible","base_url":"`+up.URL+`","credential":"sk-cache"}`)
	id, err := parseUUID(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	list := func(what string, wantHits int32) {
		t.Helper()
		if got := rig.api.ListedModels(context.Background(), id); len(got) != 1 || got[0] != "m" || up.hits.Load() != wantHits {
			t.Errorf("%s: %v after %d asks, want [m] after %d", what, got, up.hits.Load(), wantHits)
		}
	}
	list("first", 1)
	list("cached", 1)
	if rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"name":"Renamed"}`); rec.Code != http.StatusOK {
		t.Fatalf("patch = %d %s", rec.Code, rec.Body)
	}
	list("after a patch", 2)
	if rec := rig.do(t, http.MethodDelete, ProvidersPath+"/"+p.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if got := rig.api.ListedModels(context.Background(), id); got != nil || up.hits.Load() != 2 {
		t.Errorf("after a delete = %v after %d asks, want nil after 2", got, up.hits.Load())
	}

	// A cached failure is dropped by a Patch too: a provider pointed at a
	// down upstream and then at a working one lists at once.
	down := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	q := rig.create(t, `{"name":"Moved","kind":"openai_compatible","base_url":"`+down.URL+`","credential":"sk-cache"}`)
	qid, err := parseUUID(q.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := rig.api.ListedModels(context.Background(), qid); got != nil || down.hits.Load() != 1 {
		t.Errorf("down upstream = %v after %d asks, want nil after 1", got, down.hits.Load())
	}
	if rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+q.ID, `{"base_url":"`+up.URL+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("patch base_url = %d %s", rec.Code, rec.Body)
	}
	if got := rig.api.ListedModels(context.Background(), qid); len(got) != 1 || got[0] != "m" || up.hits.Load() != 3 {
		t.Errorf("after moving to a working upstream = %v after %d asks, want [m] after 3", got, up.hits.Load())
	}
}

// TestListedModelsFailureCache: a failed listing is remembered for
// listedModelsFailureTTL, so the upstream is not asked again inside it;
// past it, or after a patch, it is.
func TestListedModelsFailureCache(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	down := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	id := rig.addProvider(t, "Down", nil, down.URL, "k")
	ask := func(what string, wantHits int32) {
		t.Helper()
		if got := rig.prov.ListedModels(context.Background(), id); got != nil || down.hits.Load() != wantHits {
			t.Errorf("%s: %v after %d asks, want nil after %d", what, got, down.hits.Load(), wantHits)
		}
	}
	ask("first", 1)
	ask("again at once", 1)
	rig.now = rig.now.Add(listedModelsFailureTTL - time.Second)
	ask("just inside the failure TTL", 1)
	rig.now = rig.now.Add(2 * time.Second)
	ask("past the failure TTL", 2)
	rig.prov.forgetListedModels(id)
	ask("after a patch", 3)
	ask("cached again", 3)
}

// TestListedModelsSharesAColdFetch: callers that miss the cache while a
// fetch for the same provider is under way wait for it, so N of them ask
// the upstream once.
func TestListedModelsSharesAColdFetch(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	release := make(chan struct{})
	up := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	})
	id := rig.addProvider(t, "Slow", nil, up.URL, "k")
	const n = 5
	results := make(chan []string, n)
	call := func() { results <- rig.prov.ListedModels(context.Background(), id) }
	go call()
	// The first fetch is under way once the upstream sees it.
	for deadline := time.Now().Add(2 * time.Second); up.hits.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("the first fetch never reached the upstream")
		}
	}
	for range n - 1 {
		go call()
	}
	// The window in which a caller that did not wait would reach the
	// upstream: a claim that something does not happen needs one.
	time.Sleep(100 * time.Millisecond)
	if got := up.hits.Load(); got != 1 {
		t.Errorf("upstream asked %d times while one fetch was under way, want 1", got)
	}
	close(release)
	for range n {
		select {
		case got := <-results:
			if len(got) != 1 || got[0] != "m" {
				t.Errorf("a caller got %v, want [m]", got)
			}
		case <-time.After(loadFactor * 5 * time.Second):
			t.Fatal("a caller never returned")
		}
	}
	if got := up.hits.Load(); got != 1 {
		t.Errorf("upstream asked %d times in all, want 1", got)
	}
}

// TestListProjectProvidersSlowUpstreamsInParallel: four blackholed
// upstreams cost a providers list about one listTimeout, not one each,
// and each ends with an empty list.
func TestListProjectProvidersSlowUpstreamsInParallel(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	const timeout = 300 * time.Millisecond
	rig.prov.listTimeout = timeout
	release := make(chan struct{})
	var ups []*countingUpstream
	for _, name := range []string{"Hole1", "Hole2", "Hole3", "Hole4"} {
		up := newCountingUpstream(t, func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		})
		ups = append(ups, up)
		rig.addProvider(t, name, nil, up.URL, "k")
	}
	// Runs before the upstreams' Close (cleanups run last first), which
	// waits for their handlers.
	t.Cleanup(func() { close(release) })
	done := make(chan string, 1)
	start := time.Now()
	go func() { done <- choiceSummary(rig.listChoices(t).Body.Providers) }()
	select {
	case got := <-done:
		elapsed := time.Since(start)
		if want := "Claude=claude-test,claude-other Hole1= Hole2= Hole3= Hole4="; got != want {
			t.Errorf("providers = %s, want %s", got, want)
		}
		if limit := timeout * 5 / 2; elapsed < timeout || elapsed >= limit {
			t.Errorf("list took %v with four blackholed upstreams, want about one timeout (%v), under %v (in turn they take %v)", elapsed, timeout, limit, 4*timeout)
		}
	case <-time.After(loadFactor * 3 * time.Second):
		t.Fatal("list did not return within 3s: the timeout does not bound the upstream call")
	}
	for i, up := range ups {
		if up.hits.Load() != 1 {
			t.Errorf("Hole%d asked %d times, want 1", i+1, up.hits.Load())
		}
	}
}

// TestUpstreamModelsDedupes: an upstream that names a model twice lists it
// once, at its first place.
func TestUpstreamModelsDedupes(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	up := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"b"},{"id":"a"},{"id":"b"},{"id":"c"},{"id":"a"}]}`))
	})
	id := rig.addProvider(t, "Dup", nil, up.URL, "k")
	if got := strings.Join(rig.prov.ListedModels(context.Background(), id), ","); got != "b,a,c" {
		t.Errorf("models = %s, want b,a,c", got)
	}
}

// TestListedModelsSharedFetchOutlivesItsCaller: the caller that started a
// fetch going away does not fail it for a caller waiting on it; a waiter
// that goes away returns at once; and after a patch a new caller does not
// join the fetch that began before it.
func TestListedModelsSharedFetchOutlivesItsCaller(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	release := make(chan struct{})
	up := newCountingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	id := rig.addProvider(t, "Slow", nil, up.URL, "k")
	waitHits := func(n int32) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); up.hits.Load() < n; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("upstream reached %d times, want %d", up.hits.Load(), n)
			}
		}
	}
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leader := make(chan []string, 1)
	go func() { leader <- rig.prov.ListedModels(leaderCtx, id) }()
	waitHits(1)

	// A waiter whose request is gone returns nil at once.
	gone, cancelGone := context.WithCancel(context.Background())
	cancelGone()
	if got := rig.prov.ListedModels(gone, id); got != nil {
		t.Errorf("a cancelled waiter = %v, want nil", got)
	}

	follower := make(chan []string, 1)
	go func() { follower <- rig.prov.ListedModels(context.Background(), id) }()
	time.Sleep(50 * time.Millisecond) // let the follower join the fetch
	cancelLeader()
	time.Sleep(50 * time.Millisecond) // a fetch tied to the leader would end here
	close(release)
	select {
	case got := <-follower:
		if len(got) != 1 || got[0] != "m" {
			t.Errorf("follower after its leader went away = %v, want [m]", got)
		}
	case <-time.After(loadFactor * 3 * time.Second):
		t.Fatal("follower never returned")
	}
	<-leader
	if got := up.hits.Load(); got != 1 {
		t.Errorf("upstream asked %d times, want 1", got)
	}

	// A patch while a fetch is under way: the next caller asks again
	// rather than waiting on the old fetch.
	release2 := make(chan struct{})
	up2 := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		<-release2
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	})
	id2 := rig.addProvider(t, "Patched", nil, up2.URL, "k")
	first := make(chan []string, 1)
	go func() { first <- rig.prov.ListedModels(context.Background(), id2) }()
	for deadline := time.Now().Add(2 * time.Second); up2.hits.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			close(release2)
			t.Fatal("first fetch never reached the upstream")
		}
	}
	rig.prov.forgetListedModels(id2)
	second := make(chan []string, 1)
	go func() { second <- rig.prov.ListedModels(context.Background(), id2) }()
	for deadline := time.Now().Add(time.Second); up2.hits.Load() < 2 && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
	}
	if got := up2.hits.Load(); got != 2 {
		t.Errorf("after a patch mid-fetch the upstream was asked %d times, want 2 (a new fetch)", got)
	}
	close(release2)
	<-first
	<-second
}

// TestCreateChecksTheUpstreamList: where neither the provider nor the
// project limits the models, a create may use only a model the upstream
// lists, by name or through the project default; an upstream that cannot
// be listed refuses with a 503 that quotes nothing of it; where either
// level limits the models, the upstream is never asked.
func TestCreateChecksTheUpstreamList(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	const secret = "sk-create-secret"
	listed := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"listed"}]}`))
	})
	down := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream body "+secret, http.StatusBadGateway)
	})
	untouched := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"from-upstream"}]}`))
	})
	open := rig.addProvider(t, "Open", nil, listed.URL, secret)
	gone := rig.addProvider(t, "Down", nil, down.URL, secret)
	restricted := rig.addProvider(t, "Restricted", []byte(`["r1"]`), untouched.URL, secret)
	narrowed := rig.addProvider(t, "Narrowed", nil, untouched.URL, secret)
	path := convPath(ConversationsPath, rig.project, "")
	create := func(fields map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.do(t, http.MethodPost, path, createJSON(fields))
	}
	want := func(what string, rec *httptest.ResponseRecorder, code int, detail string) {
		t.Helper()
		if rec.Code != code {
			t.Errorf("%s = %d %s, want %d", what, rec.Code, rec.Body, code)
			return
		}
		if detail != "" && problemDetail(t, rec.Body.Bytes()) != detail {
			t.Errorf("%s detail = %q, want %q", what, problemDetail(t, rec.Body.Bytes()), detail)
		}
		for _, leak := range []string{secret, listed.URL, down.URL, "upstream body"} {
			if strings.Contains(rec.Body.String(), leak) {
				t.Errorf("%s leaked %q: %s", what, leak, rec.Body)
			}
		}
	}
	id := uuidString

	want("listed model", create(map[string]string{"provider_id": id(open), "model": "listed"}), http.StatusCreated, "")
	want("unlisted model", create(map[string]string{"provider_id": "Open", "model": "unlisted"}), http.StatusUnprocessableEntity, "the provider does not list model unlisted")
	want("upstream down", create(map[string]string{"provider_id": id(gone), "model": "listed"}), http.StatusServiceUnavailable,
		"the provider's models cannot be listed right now, so no model can be used on it; try again later")

	// The default: listed, unlisted, and on an upstream that cannot be
	// listed (a 503, not "no longer allowed").
	rig.setDefault(t, id(open), "listed")
	want("listed default", create(map[string]string{}), http.StatusCreated, "")
	rig.setDefault(t, id(open), "unlisted")
	want("unlisted default", create(map[string]string{}), http.StatusUnprocessableEntity,
		"the project's default provider and model are no longer allowed: the provider does not list model unlisted")
	rig.setDefault(t, id(gone), "listed")
	want("default on an upstream down", create(map[string]string{}), http.StatusServiceUnavailable,
		"the provider's models cannot be listed right now, so no model can be used on it; try again later")

	// The provider's own list, and the project's narrowing, decide alone.
	want("restricted provider", create(map[string]string{"provider_id": id(restricted), "model": "r1"}), http.StatusCreated, "")
	rig.editProject(t, func(p *sqlc.Project, rows *[]sqlc.ProjectProvider) {
		p.RestrictProviders = true
		*rows = []sqlc.ProjectProvider{{ProjectID: p.ID, ProviderID: narrowed, Models: []byte(`["n1"]`)}}
	})
	want("narrowed by the project", create(map[string]string{"provider_id": id(narrowed), "model": "n1"}), http.StatusCreated, "")
	if n := untouched.hits.Load(); n != 0 {
		t.Errorf("restricted or narrowed provider's upstream asked %d times, want 0", n)
	}
	if n := listed.hits.Load(); n != 1 {
		t.Errorf("listed upstream asked %d times across its creates, want 1 (cached)", n)
	}

	// A server with no provider API to ask refuses rather than allows.
	rig.editProject(t, func(p *sqlc.Project, rows *[]sqlc.ProjectProvider) { p.RestrictProviders = false; *rows = nil })
	rig.api.listModels = nil
	want("nothing to ask", create(map[string]string{"provider_id": id(open), "model": "listed"}), http.StatusServiceUnavailable, "")
}

// TestCheckListedModel: each term of the condition, directly.
func TestCheckListedModel(t *testing.T) {
	t.Parallel()
	pid, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	id := uuidString(pid)
	asked := 0
	list := func(_ context.Context, _ pgtype.UUID) []string { asked++; return []string{"a"} }
	fail := func(_ context.Context, _ pgtype.UUID) []string { asked++; return nil }
	openProvider := sqlc.Provider{ID: pid}
	all := db.ProjectAccess{AllProviders: true}
	for _, tc := range []struct {
		name     string
		list     func(context.Context, pgtype.UUID) []string
		access   db.ProjectAccess
		provider sqlc.Provider
		model    string
		want     int // 0 nil, else the status
		asks     int
	}{
		{"open, listed", list, all, openProvider, "a", 0, 1},
		{"open, unlisted", list, all, openProvider, "b", http.StatusUnprocessableEntity, 1},
		{"open, cannot list", fail, all, openProvider, "a", http.StatusServiceUnavailable, 1},
		{"open, nothing to ask", nil, all, openProvider, "a", http.StatusServiceUnavailable, 0},
		{"provider's own list", list, all, sqlc.Provider{ID: pid, AllowedModels: []byte(`["b"]`)}, "b", 0, 0},
		{"corrupt provider list", list, all, sqlc.Provider{ID: pid, AllowedModels: []byte(`{}`)}, "b", 0, 0},
		{"project narrows", list, db.ProjectAccess{Providers: []db.ProjectProviderAccess{{ProviderID: id, Models: []string{"b"}}}}, openProvider, "b", 0, 0},
		{"project lists every model", list, db.ProjectAccess{Providers: []db.ProjectProviderAccess{{ProviderID: id, AllModels: true}}}, openProvider, "b", http.StatusUnprocessableEntity, 1},
		{"project leaves it out", list, db.ProjectAccess{}, openProvider, "b", 0, 0},
	} {
		asked = 0
		err := checkListedModel(context.Background(), tc.list, tc.access, tc.provider, tc.model)
		got := 0
		var se huma.StatusError
		if errors.As(err, &se) {
			got = se.GetStatus()
		} else if err != nil {
			got = -1
		}
		if got != tc.want || asked != tc.asks {
			t.Errorf("%s: status %d after %d asks, want %d after %d (%v)", tc.name, got, asked, tc.want, tc.asks, err)
		}
		if tc.want == http.StatusUnprocessableEntity && !isRefusedChoice(err) {
			t.Errorf("%s: a 422 not marked refusedChoice, so a default would not say why", tc.name)
		}
	}
}

// TestProjectDefaultMustBeListed runs against the test Postgres: a PATCH
// setting a default on a provider neither level limits needs a model the
// upstream lists, and a 503 when it cannot be listed; a change of
// allowed_providers alone does not ask the upstream.
func TestProjectDefaultMustBeListed(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	up := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"up1"}]}`))
	})
	down := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	open := rig.openProvider(t, "UpOpen", up.URL)
	gone := rig.openProvider(t, "DownOpen", down.URL)
	p := rig.create(t, `{"slug":"listed-default","name":"L"}`)
	path := ProjectsPath + "/" + p.ID
	patch := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.do(t, subAdmin, http.MethodPatch, path, body)
	}
	if rec := patch(`{"default":{"provider_id":"UpOpen","model":"up1"}}`); rec.Code != http.StatusOK {
		t.Errorf("listed default = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := patch(`{"default":{"provider_id":"UpOpen","model":"nope"}}`); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "default.model nope is not one the provider lists") {
		t.Errorf("unlisted default = %d %s, want 422", rec.Code, rec.Body)
	}
	if rec := patch(`{"default":{"provider_id":"DownOpen","model":"up1"}}`); rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), down.URL) {
		t.Errorf("default on an upstream down = %d %s, want 503 quoting nothing of it", rec.Code, rec.Body)
	}
	// Narrowing allowed_providers while keeping the (listed) default picks
	// no model, so the upstream is not asked again.
	before := up.hits.Load()
	if rec := patch(fmt.Sprintf(`{"allowed_providers":[{"provider_id":%q},{"provider_id":%q}]}`, open, gone)); rec.Code != http.StatusOK {
		t.Errorf("allowed_providers change = %d %s, want 200", rec.Code, rec.Body)
	}
	if up.hits.Load() != before {
		t.Errorf("an allowed_providers change asked the upstream %d more times, want 0", up.hits.Load()-before)
	}
}

// TestResumeDoesNotAskTheUpstream: a resume picks no model, so an
// upstream that cannot be listed by then does not stop it, and it is not
// asked.
func TestResumeDoesNotAskTheUpstream(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	var down atomic.Bool
	up := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"listed"}]}`))
	})
	open := rig.addProvider(t, "Open", nil, up.URL, "k")
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createJSON(map[string]string{"provider_id": uuidString(open), "model": "listed", "message": "hello"}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var out ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	id := out.Body.Conversation.ID
	rig.waitTurns(t, id, 1)
	rig.endIdle(t, id, 0)
	down.Store(true)
	rig.prov.forgetListedModels(open)
	hits := up.hits.Load()
	if rec := rig.send(t, id, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume with the upstream down = %d %s, want 202", rec.Code, rec.Body)
	}
	if up.hits.Load() != hits {
		t.Errorf("resume asked the upstream %d times, want 0", up.hits.Load()-hits)
	}
	rig.waitTurns(t, id, 2)
	rig.endIdle(t, id, 1)
}

// openProvider creates a provider with no allowed_models on upstream url,
// through the project rig's provider API.
func (rig *projectRig) openProvider(t *testing.T, name, url string) string {
	t.Helper()
	in := &CreateProviderInput{}
	in.Body.Name, in.Body.Kind, in.Body.BaseURL = name, KindOpenAICompatible, url
	out, err := rig.providers.Create(context.Background(), in)
	if err != nil {
		t.Fatalf("create provider %s: %v", name, err)
	}
	return out.Body.ID
}

// TestProjectDefaultFetchesOutsideTheTransaction runs against the test
// Postgres: while a PATCH setting a default waits on a slow upstream, a
// concurrent PATCH of the same project goes through, so the upstream is
// not asked under the project's row lock.
func TestProjectDefaultFetchesOutsideTheTransaction(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	release := make(chan struct{})
	up := newCountingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"up1"}]}`))
	})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	rig.openProvider(t, "Slow", up.URL)
	p := rig.create(t, `{"slug":"slow-default","name":"S"}`)
	path := ProjectsPath + "/" + p.ID
	first := make(chan int, 1)
	go func() {
		first <- rig.do(t, subAdmin, http.MethodPatch, path, `{"default":{"provider_id":"Slow","model":"up1"}}`).Code
	}()
	for deadline := time.Now().Add(3 * time.Second); up.hits.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the default PATCH never reached the upstream")
		}
	}
	second := make(chan int, 1)
	go func() { second <- rig.do(t, subAdmin, http.MethodPatch, path, `{"name":"Renamed"}`).Code }()
	select {
	case code := <-second:
		if code != http.StatusOK {
			t.Errorf("concurrent PATCH = %d, want 200", code)
		}
	case <-time.After(loadFactor * 3 * time.Second):
		t.Error("a concurrent PATCH waited on the upstream fetch: it is asked under the row lock")
	}
	once.Do(func() { close(release) })
	select {
	case code := <-first:
		if code != http.StatusOK {
			t.Errorf("default PATCH = %d, want 200", code)
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the default PATCH never returned")
	}
}

// TestProjectDefaultProviderChangedMidPatch runs against the test
// Postgres: when the name a default gives resolves to another provider in
// the transaction than the one whose list was read before it, the PATCH is
// refused with a 409, and the other provider's upstream is not asked under
// the lock.
func TestProjectDefaultProviderChangedMidPatch(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	other := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"up1"}]}`))
	})
	var x, y string
	up := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		// While the list is read, X's name moves to the other provider.
		for _, stmt := range []struct{ name, id string }{{"X-old", x}, {"X", y}} {
			if _, err := rig.pool.Exec(context.Background(), "UPDATE providers SET name = $1 WHERE id = $2", stmt.name, stmt.id); err != nil {
				t.Errorf("rename: %v", err)
			}
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"up1"}]}`))
	})
	x = rig.openProvider(t, "X", up.URL)
	y = rig.openProvider(t, "Y", other.URL)
	p := rig.create(t, `{"slug":"moved-default","name":"M"}`)
	rec := rig.do(t, subAdmin, http.MethodPatch, ProjectsPath+"/"+p.ID, `{"default":{"provider_id":"X","model":"up1"}}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "the default's provider was renamed, or its allowed_models changed, while the default was being set") {
		t.Errorf("PATCH = %d %s, want 409", rec.Code, rec.Body)
	}
	if n := other.hits.Load(); n != 0 {
		t.Errorf("the other provider's upstream was asked %d times, want 0", n)
	}
}

// TestListedModelsPanickingFetchEnds: a fetch that panics still ends, so
// a later caller for the provider is not left waiting on it; the panic is
// recorded as a failure and goes on up.
func TestListedModelsPanickingFetchEnds(t *testing.T) {
	t.Parallel()
	rig := newModelsRig(t)
	up := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	})
	id := rig.addProvider(t, "Panics", nil, up.URL, "k")
	load := rig.prov.loadProvider
	rig.prov.loadProvider = func(context.Context, pgtype.UUID) (sqlc.Provider, error) { panic("lister failed") }
	func() {
		defer func() {
			if r := recover(); r != "lister failed" {
				t.Errorf("recovered %v, want the lister's panic to go on up", r)
			}
		}()
		rig.prov.ListedModels(context.Background(), id)
	}()
	rig.prov.loadProvider = load
	call := func(what string) []string {
		t.Helper()
		got := make(chan []string, 1)
		go func() { got <- rig.prov.ListedModels(context.Background(), id) }()
		select {
		case m := <-got:
			return m
		case <-time.After(loadFactor * 2 * time.Second):
			t.Fatalf("%s: stuck waiting on the panicked fetch", what)
			return nil
		}
	}
	if got := call("inside the failure TTL"); got != nil || up.hits.Load() != 0 {
		t.Errorf("after the panic = %v after %d asks, want nil (a cached failure) after 0", got, up.hits.Load())
	}
	rig.now = rig.now.Add(listedModelsFailureTTL + time.Second)
	if got := call("past the failure TTL"); len(got) != 1 || got[0] != "m" || up.hits.Load() != 1 {
		t.Errorf("past the failure TTL = %v after %d asks, want [m] after 1", got, up.hits.Load())
	}
}
