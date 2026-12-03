package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/andrewmyhre/go-web-base/core/redis"
	"github.com/andrewmyhre/huddle/db"
)

// testSub and testSessionID are the session newMemStore starts with.
const (
	testSub       = "100000000000000000001"
	testSessionID = "0000000000000000000000000000000000000000000000000000000000000001"
)

// memStore is an in-memory SessionStore. Its ids have the shape of
// redis.Store ids. fail makes every call return errStoreDown.
type memStore struct {
	mu   sync.Mutex
	data map[string]map[string]string
	ttl  map[string]time.Duration
	n    int
	fail bool
	// failGets makes the next that many Gets fail; gets and writes count the
	// calls (Create, Take and Delete are writes), for the read-only checks.
	failGets, gets, writes int
}

var errStoreDown = errors.New("store is down")

func newMemStore() *memStore {
	return &memStore{
		data: map[string]map[string]string{
			testSessionID: {sessionSub: testSub, sessionName: "Test User", sessionEmail: "test@example.com", sessionAvatar: "https://example.com/a.png"},
		},
		ttl: map[string]time.Duration{testSessionID: SessionTTL},
	}
}

func (m *memStore) Create(_ context.Context, ttl time.Duration, data map[string]string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes++
	if m.fail {
		return "", errStoreDown
	}
	m.n++
	id, err := randomHex(32)
	if err != nil {
		return "", err
	}
	m.data[id] = data
	m.ttl[id] = ttl
	return id, nil
}

func (m *memStore) Get(_ context.Context, id string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets++
	if m.failGets > 0 {
		m.failGets--
		return nil, errStoreDown
	}
	if m.fail {
		return nil, errStoreDown
	}
	d, ok := m.data[id]
	if !ok {
		return nil, redis.ErrNotFound
	}
	return d, nil
}

func (m *memStore) Take(_ context.Context, id string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes++
	if m.fail {
		return nil, errStoreDown
	}
	d, ok := m.data[id]
	if !ok {
		return nil, redis.ErrNotFound
	}
	delete(m.data, id)
	return d, nil
}

func (m *memStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes++
	if m.fail {
		return errStoreDown
	}
	delete(m.data, id)
	return nil
}

func (m *memStore) has(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.data[id]
	return ok
}

// scopeProject is the project domain scope names, db.Global when it names
// none: what the fakes key their grants by.
func scopeProject(scope db.Scope) string {
	if scope.Project == "" {
		return db.Global
	}
	return scope.Project
}

// allowAll is an Authorizer that allows every check.
type allowAll struct{}

func (allowAll) Authorize(string, db.Scope, string, string) (bool, error) { return true, nil }

// grants is an Authorizer that allows exactly the "sub|object|action"
// entries it holds, in any domain, and returns err when it is set. A call
// is recorded as "sub|project domain|object|action".
type grants struct {
	allowed map[string]bool
	err     error
	calls   []string
}

func (g *grants) Authorize(sub string, scope db.Scope, object, action string) (bool, error) {
	g.calls = append(g.calls, strings.Join([]string{sub, scopeProject(scope), object, action}, "|"))
	if g.err != nil {
		return false, g.err
	}
	return g.allowed[sub+"|"+object+"|"+action], nil
}

// bindings is a RoleBindings over a set of bound subjects. It returns err
// when that is set.
type bindings struct {
	bound map[string]bool
	err   error
	calls []string
	// failAfter, when > 0, makes every read after that many succeed with
	// an error, the way a database that went down between two reads does.
	failAfter int
}

func (b *bindings) HasRoleBinding(sub string) (bool, error) {
	b.calls = append(b.calls, sub)
	if b.failAfter > 0 && len(b.calls) > b.failAfter {
		return false, errors.New("bindings went away")
	}
	if b.err != nil {
		return false, b.err
	}
	return b.bound[sub], nil
}

// firstAdmin is a FirstAdminClaimer: it lets the first claim win, once, and
// records every call and the order of calls against a shared log.
type firstAdmin struct {
	claimed bool
	err     error
	calls   []string
	order   *[]string
}

func (f *firstAdmin) ClaimFirstAdmin(_ context.Context, sub string) (bool, error) {
	f.calls = append(f.calls, sub)
	if f.order != nil {
		*f.order = append(*f.order, "claim")
	}
	if f.err != nil {
		return false, f.err
	}
	if f.claimed {
		return false, nil
	}
	f.claimed = true
	return true, nil
}

// fakeVolumes is an in-memory ProjectVolumes holding the claim names of each
// project. failProvision makes Provision create the files claim and then
// fail, the partial state a real failure can leave; failRemove makes every
// Remove fail and remove nothing, as does a cancelled context.
type fakeVolumes struct {
	mu            sync.Mutex
	claims        map[string]bool
	failProvision bool
	failRemove    bool
	provisions    []string
	removes       []string
	// onProvision, when set, runs after Provision has made both claims.
	onProvision func()
	// onRemove, when set, runs at the start of every Remove.
	onRemove func()
}

var errVolumesDown = errors.New("volumes are down")

func newFakeVolumes() *fakeVolumes { return &fakeVolumes{claims: map[string]bool{}} }

func (f *fakeVolumes) Provision(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.provisions = append(f.provisions, id)
	f.claims["project-"+id+"-files"] = true
	if f.failProvision {
		return errVolumesDown
	}
	f.claims["project-"+id+"-sessions"] = true
	if f.onProvision != nil {
		f.onProvision()
	}
	return nil
}

func (f *fakeVolumes) Remove(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes = append(f.removes, id)
	if f.onRemove != nil {
		f.onRemove()
	}
	if f.failRemove {
		return errVolumesDown
	}
	// Like a real client, a cancelled context reaches nothing.
	if err := ctx.Err(); err != nil {
		return err
	}
	delete(f.claims, "project-"+id+"-files")
	delete(f.claims, "project-"+id+"-sessions")
	return nil
}

// of lists the claims a project holds, sorted.
func (f *fakeVolumes) of(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, n := range []string{"project-" + id + "-files", "project-" + id + "-sessions"} {
		if f.claims[n] {
			out = append(out, n)
		}
	}
	return out
}

// total is the number of claims held across every project.
func (f *fakeVolumes) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.claims)
}

// set flips the failure switches under the lock.
func (f *fakeVolumes) set(failProvision, failRemove bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failProvision, f.failRemove = failProvision, failRemove
}

// fakeFolders is an in-memory ProjectFolders (the files broker). failRemove
// makes every Remove fail with removeErr (errVolumesDown when nil) and remove
// nothing.
type fakeFolders struct {
	mu         sync.Mutex
	folders    map[string]bool
	failRemove bool
	removeErr  error
	removes    []string
	// onRemove, when set, runs at the start of every Remove.
	onRemove func()
}

func newFakeFolders() *fakeFolders { return &fakeFolders{folders: map[string]bool{}} }

// add makes the folder the NFS provisioner would have made with the claim.
func (f *fakeFolders) add(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.folders[id] = true
}

func (f *fakeFolders) Remove(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes = append(f.removes, id)
	if f.onRemove != nil {
		f.onRemove()
	}
	if f.failRemove {
		if f.removeErr != nil {
			return f.removeErr
		}
		return errVolumesDown
	}
	delete(f.folders, id)
	return nil
}

func (f *fakeFolders) has(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.folders[id]
}

func (f *fakeFolders) set(failRemove bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failRemove, f.removeErr = failRemove, err
}

// fakeRuns is a ProjectRuns recording the projects it was asked to stop.
type fakeRuns struct {
	mu         sync.Mutex
	stops      []string
	ends       []string
	endDeleted []bool
	fail       bool
	onStop     func()
}

func (f *fakeRuns) EndProjectDelete(id string, deleted bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends = append(f.ends, id)
	f.endDeleted = append(f.endDeleted, deleted)
}

func (f *fakeRuns) StopProject(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, id)
	if f.onStop != nil {
		f.onStop()
	}
	if f.fail {
		return errVolumesDown
	}
	return nil
}

// noteRequestSession returns ctx as a request that signed in as s would
// give it to a handler: it sends a request carrying ctx through core's
// router and session middleware and returns the context the handler saw.
// Core keeps its session key private, so there is no other way to put a
// session on a context.
func noteRequestSession(ctx context.Context, s *Session) context.Context {
	store := newMemStore()
	store.data[testSessionID] = sessionData(s)
	r := NewRouter("t", "0").WithAuth(store, nil)
	var seen context.Context
	if err := Register(r, Operation{OperationID: "seen", Method: http.MethodGet, Path: "/seen", Permission: Public},
		func(c context.Context, _ *struct{}) (*struct{}, error) { seen = c; return &struct{}{}, nil }); err != nil {
		panic(err)
	}
	h, err := r.Build(nil)
	if err != nil {
		panic(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/seen", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen == nil {
		panic("noteRequestSession: the handler did not run")
	}
	return seen
}

// syncBuffer is a bytes.Buffer safe for the concurrent writes a logger makes
// from several request goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}
