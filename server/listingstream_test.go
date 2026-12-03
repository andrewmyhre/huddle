package server

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
)

const (
	lsOrgA, lsOrgB   = "org-a", "org-b"
	lsProj1, lsProj2 = "proj-1", "proj-2"
)

func lsScope(all bool, orgs, projects []string) listingScope {
	s := listingScope{all: all, orgs: map[string]struct{}{}, projects: map[string]struct{}{}}
	for _, o := range orgs {
		s.orgs[o] = struct{}{}
	}
	for _, p := range projects {
		s.projects[p] = struct{}{}
	}
	return s
}

func lsBroker() *listingBroker {
	b := newListingBroker()
	b.orgOf = func(p string) (string, bool) {
		switch p {
		case lsProj1:
			return lsOrgA, true
		case lsProj2:
			return lsOrgB, true
		}
		return "", false
	}
	return b
}

func woke(s *listingSub) bool {
	select {
	case <-s.C:
		return true
	default:
		return false
	}
}

func TestListingBrokerWakesOnlyWhoReads(t *testing.T) {
	b := lsBroker()
	byProject := b.subscribe("u-project", lsScope(false, nil, []string{lsProj1}))
	byOrg := b.subscribe("u-org", lsScope(false, []string{lsOrgA}, nil))
	global := b.subscribe("u-all", lsScope(true, nil, nil))
	other := b.subscribe("u-other", lsScope(false, []string{lsOrgB}, []string{lsProj2}))
	nobody := b.subscribe("u-none", lsScope(false, nil, nil))

	b.notify(lsProj1)
	for name, tc := range map[string]struct {
		s    *listingSub
		want bool
	}{"project": {byProject, true}, "org": {byOrg, true}, "global": {global, true}, "other project and org": {other, false}, "reads nothing": {nobody, false}} {
		if got := woke(tc.s); got != tc.want {
			t.Errorf("%s: woken = %v, want %v", name, got, tc.want)
		}
	}
}

func TestListingBrokerPerUserKey(t *testing.T) {
	b := lsBroker()
	me := b.subscribe("me", lsScope(false, nil, nil))
	them := b.subscribe("them", lsScope(false, nil, nil))
	b.notify("", "me")
	if !woke(me) {
		t.Error("the person a change names is not woken")
	}
	if woke(them) {
		t.Error("another user was woken by a change that names someone else")
	}
	// A change that names a person and no project is not a change in every project: a global reader is not woken.
	admin := b.subscribe("admin", lsScope(true, nil, nil))
	b.notify("", "me")
	if woke(admin) {
		t.Error("a global reader was woken by another person's invitation")
	}
	// An empty user never matches an empty subscriber id.
	anon := b.subscribe("", lsScope(false, nil, nil))
	b.notify("", "")
	if woke(anon) {
		t.Error("an empty user id matched")
	}
}

func TestListingBrokerUnknownOrganizationLeavesOrgReadersAlone(t *testing.T) {
	b := lsBroker()
	org := b.subscribe("u", lsScope(false, []string{lsOrgA}, nil))
	b.notify("proj-unknown")
	if woke(org) {
		t.Error("a project whose organization is unknown woke an organization reader")
	}
	b.orgOf = nil
	b.notify(lsProj1)
	if woke(org) {
		t.Error("with no organization lookup an organization reader was woken")
	}
}

func TestListingBrokerRemembersOrganizations(t *testing.T) {
	b := lsBroker()
	calls := 0
	inner := b.orgOf
	b.orgOf = func(p string) (string, bool) { calls++; return inner(p) }
	b.subscribe("u", lsScope(false, []string{lsOrgA}, nil))
	b.notify(lsProj1)
	b.notify(lsProj1)
	if calls != 1 {
		t.Errorf("organization looked up %d times, want 1", calls)
	}
}

func TestListingBrokerScopeIsReplaceable(t *testing.T) {
	b := lsBroker()
	s := b.subscribe("u", lsScope(false, nil, []string{lsProj1}))
	s.setScope(lsScope(false, nil, nil))
	b.notify(lsProj1)
	if woke(s) {
		t.Error("a stream whose access was withdrawn still woke")
	}
	s.setScope(lsScope(false, nil, []string{lsProj1}))
	b.notify(lsProj1)
	if !woke(s) {
		t.Error("a stream whose access was granted did not wake")
	}
}

func TestListingBrokerCloseAndNil(t *testing.T) {
	b := lsBroker()
	s := b.subscribe("u", lsScope(true, nil, nil))
	if b.count() != 1 {
		t.Fatalf("count = %d", b.count())
	}
	s.close()
	if b.count() != 0 {
		t.Fatalf("count after close = %d", b.count())
	}
	b.notify(lsProj1) // no subscriber: nothing to do
	var nilBroker *listingBroker
	nilBroker.notify(lsProj1, "u") // must not panic
	(*SessionAPI)(nil).listingChanged(pgtype.UUID{})
	(&SessionAPI{}).listingChanged(pgtype.UUID{})
}

func TestListingScopeUnion(t *testing.T) {
	a := lsScope(false, []string{lsOrgA}, []string{lsProj1})
	c := lsScope(false, []string{lsOrgB}, nil)
	u := a.union(c)
	if !u.covers("x", lsOrgA) || !u.covers("x", lsOrgB) || !u.covers(lsProj1, "") || u.covers("x", "other") || u.covers("x", "") {
		t.Errorf("union covers wrongly: %+v", u)
	}
	if !a.union(lsScope(true, nil, nil)).covers("anything", "") {
		t.Error("a global scope in a union must cover everything")
	}
}

type listingRun struct {
	out    *syncBuffer
	done   chan struct{}
	cancel context.CancelFunc
	sub    *listingBroker
}

func startListing(t *testing.T, scope listingScope, user string, recheck func(context.Context) int, tune func(*SessionAPI)) *listingRun {
	t.Helper()
	b := lsBroker()
	a := &SessionAPI{runner: &sessionRunner{listing: b, broker: newEventBroker()}}
	a.streamHeartbeat = time.Hour
	a.listingGap = 20 * time.Millisecond
	if tune != nil {
		tune(a)
	}
	if recheck == nil {
		recheck = func(context.Context) int { return 200 }
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &listingRun{out: &syncBuffer{}, done: make(chan struct{}), cancel: cancel, sub: b}
	go func() {
		defer close(r.done)
		a.serveListing(ctx, r.out, func() {}, user, scope, recheck)
	}()
	t.Cleanup(func() { cancel(); <-r.done })
	return r
}

func (r *listingRun) frames() int { return strings.Count(r.out.String(), "event: listing\n") }

func (r *listingRun) waitFrames(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for r.frames() < want {
		if time.Now().After(deadline) {
			t.Fatalf("frames = %d, want %d; output: %q", r.frames(), want, r.out.String())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// settle waits long enough for a signal that was going to arrive to have arrived.
func settle() { time.Sleep(150 * time.Millisecond) }

func TestListingStreamSignalsEachChangeType(t *testing.T) {
	r := startListing(t, lsScope(false, nil, []string{lsProj1}), "me", nil, nil)
	r.waitFrames(t, 1)
	if !strings.HasPrefix(r.out.String(), "retry: 2000\n\n") || !strings.Contains(r.out.String(), "event: listing\ndata: {\"reason\":\"structure\"}\n\n") {
		t.Fatalf("first frames: %q", r.out.String())
	}
	// Every change type reaches a broker as a notify for the project (the write-site table below proves each
	// handler makes it); here each is one signal on the stream.
	for i, kind := range []string{"new session", "ended session", "renamed session", "queue change"} {
		r.sub.notify(lsProj1)
		r.waitFrames(t, i+2)
		_ = kind
	}
	// An invitation names the person, in no project they read.
	r.sub.notify("", "me")
	r.waitFrames(t, 6)
}

func TestListingStreamIgnoresOtherUsersAndProjects(t *testing.T) {
	r := startListing(t, lsScope(false, nil, []string{lsProj1}), "me", nil, nil)
	r.waitFrames(t, 1)
	r.sub.notify(lsProj2)         // a project (and organization) the caller does not read
	r.sub.notify("", "someone")   // another user's invitation
	r.sub.notify(lsProj2, "else") // another user's change in a project the caller does not read
	settle()
	if r.frames() != 1 {
		t.Fatalf("a change the caller cannot read signalled: %q", r.out.String())
	}
}

func TestListingStreamCoalescesABurst(t *testing.T) {
	r := startListing(t, lsScope(true, nil, nil), "me", nil, func(a *SessionAPI) { a.listingGap = 200 * time.Millisecond })
	r.waitFrames(t, 1)
	for i := 0; i < 20; i++ {
		r.sub.notify(lsProj1)
	}
	r.waitFrames(t, 2)
	time.Sleep(450 * time.Millisecond)
	if r.frames() != 2 {
		t.Fatalf("a burst became %d frames, want 2 (the first and one trailing)", r.frames())
	}
}

func TestListingStreamEndsWhenAccessIsWithdrawn(t *testing.T) {
	r := startListing(t, lsScope(true, nil, nil), "me", func(context.Context) int { return 401 }, func(a *SessionAPI) { a.streamHeartbeat = 10 * time.Millisecond })
	select {
	case <-r.done:
	case <-time.After(3 * time.Second):
		t.Fatal("the stream outlived a 401 re-authorization")
	}
	if !strings.Contains(r.out.String(), `event: error`) || !strings.Contains(r.out.String(), `"retry":false`) {
		t.Fatalf("no final error frame: %q", r.out.String())
	}
}

func TestListingStreamToleratesAnOutageButNotForever(t *testing.T) {
	n := 0
	r := startListing(t, lsScope(true, nil, nil), "me", func(context.Context) int { n++; return 503 }, func(a *SessionAPI) { a.streamHeartbeat = 10 * time.Millisecond })
	select {
	case <-r.done:
	case <-time.After(3 * time.Second):
		t.Fatal("the stream outlived repeated 5xx re-authorizations")
	}
	if n != streamRecheckFailures || !strings.Contains(r.out.String(), `"retry":true`) {
		t.Fatalf("rechecks = %d (want %d), output %q", n, streamRecheckFailures, r.out.String())
	}
}

func TestListingStreamKeepsAliveAndEndsAtItsLifetime(t *testing.T) {
	r := startListing(t, lsScope(true, nil, nil), "me", nil, func(a *SessionAPI) {
		a.streamHeartbeat = 10 * time.Millisecond
		a.listingLifetime = 120 * time.Millisecond
	})
	select {
	case <-r.done:
	case <-time.After(3 * time.Second):
		t.Fatal("the stream outlived its lifetime")
	}
	if !strings.Contains(r.out.String(), ": keep-alive") {
		t.Fatalf("no heartbeat: %q", r.out.String())
	}
}

func TestListingStreamUnsubscribesWhenItEnds(t *testing.T) {
	r := startListing(t, lsScope(true, nil, nil), "me", nil, nil)
	r.waitFrames(t, 1)
	if r.sub.count() != 1 {
		t.Fatalf("subscriptions = %d", r.sub.count())
	}
	r.cancel()
	<-r.done
	if r.sub.count() != 0 {
		t.Fatalf("subscriptions after the stream ended = %d", r.sub.count())
	}
}

// Every function that writes what a list shows must wake the listing streams, and wake them AFTER the write: a
// stream that reads before the write lands finds nothing new and nothing wakes it again. This is the register of
// them: a new write site that is not here, or here without its wake-up, is visible in review (IMM-2649).
//
// mode: "defer" - the wake is in a deferred call (so it runs after every write in the function, on every path);
// "go" - the wake is started in a goroutine (the caller holds a lock); "after:X" - the wake is a plain call that
// comes after the call to X in the source.
func TestListingWriteSitesWakeTheStreams(t *testing.T) {
	sites := []struct{ file, fn, mode, why string }{
		{"sessions.go", "Create", "defer", "a new session"},
		{"sessions.go", "resume", "defer", "a session claimed to run again"},
		{"sessions.go", "stopDormant", "defer", "an idle session ended"},
		{"sessions.go", "Dismiss", "defer", "a failed session moved to History"},
		{"sessions.go", "reopenStopped", "defer", "a stopped session reopened"},
		{"sessions.go", "giveUpQueued", "defer", "queued messages given up"},
		{"sessiondelete.go", "deleteSession", "defer", "a session deleted"},
		{"sessionrename.go", "Rename", "defer", "a renamed session"},
		{"sessionparticipants.go", "invite", "defer", "an invitation (also by mention)"},
		{"sessionparticipants.go", "answerInvitation", "defer", "join, dismiss or leave"},
		{"sessionparticipants.go", "RemoveParticipant", "defer", "a participant removed or an invitation cancelled"},
		{"sessionread.go", "MarkRead", "defer", "the unread flag (this person's streams only)"},
		{"sessionagentdismiss.go", "DismissAgent", "after:RetireAgent", "a sub-agent dismissed from the Agents dialog"},
		{"requestpatch.go", "redirectLive", "defer", "a queued request moved, run here"},
		{"requestpatch.go", "redirectStored", "defer", "a queued request moved, no run here"},
		{"sessiondispatch.go", "dispatchChild", "defer", "a sub-agent session created by a dispatch"},
		{"sessionrun.go", "run", "defer", "a run ended (final status)"},
		{"sessionrun.go", "flush", "defer", "messages, queue state, status and events stored"},
		{"organizations.go", "Patch", "defer", "an organization renamed (rows show its name)"},
		{"organizations.go", "Delete", "defer", "an organization deleted, its projects and sessions with it"},
		{"organizations.go", "Bind", "defer", "a role granted, at an organization or a project: what a user can list changes"},
		{"organizations.go", "Unbind", "defer", "a role revoked"},
		{"projects.go", "Patch", "defer", "a project renamed (rows show its name)"},
		{"projects.go", "Delete", "defer", "a project deleted, its sessions with it"},
		{"projects.go", "Leave", "defer", "the caller's own project bindings removed"},
		{"adminusers.go", "Block", "defer", "a user blocked"},
		{"adminusers.go", "Unblock", "defer", "a user unblocked"},
		{"sessionrun.go", "markStoppingLocked", "go", "a stop accepted (the lists show Stopping before anything is stored)"},
	}
	fset := token.NewFileSet()
	for _, s := range sites {
		f, err := parser.ParseFile(fset, s.file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		var deferred, goes bool
		var wakePos, writePos token.Pos
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Name.Name != s.fn || fd.Body == nil {
				continue
			}
			found = true
			isWake := func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				return ok && (sel.Sel.Name == "listingChanged" || sel.Sel.Name == "listingChangedFor" || sel.Sel.Name == "listingsChanged" ||
					((sel.Sel.Name == "notify" || sel.Sel.Name == "notifyEvents") && strings.HasSuffix(exprText(sel.X), "listing")))
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.DeferStmt:
					ast.Inspect(x.Call, func(m ast.Node) bool {
						if isWake(m) {
							deferred = true
						}
						return true
					})
				case *ast.GoStmt:
					ast.Inspect(x.Call, func(m ast.Node) bool {
						if isWake(m) {
							goes = true
						}
						return true
					})
				case *ast.CallExpr:
					if isWake(x.Fun) && wakePos == 0 {
						wakePos = x.Pos()
					}
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && strings.HasPrefix(s.mode, "after:") && sel.Sel.Name == strings.TrimPrefix(s.mode, "after:") {
						writePos = x.Pos()
					}
				}
				return true
			})
		}
		switch {
		case !found:
			t.Errorf("%s: no func %s (%s): update the register", s.file, s.fn, s.why)
		case s.mode == "defer" && !deferred:
			t.Errorf("%s: %s does not wake the listing streams from a defer, so it may run before the write (%s)", s.file, s.fn, s.why)
		case s.mode == "go" && !goes:
			t.Errorf("%s: %s does not start its wake-up in a goroutine (%s)", s.file, s.fn, s.why)
		case strings.HasPrefix(s.mode, "after:") && (writePos == 0 || wakePos == 0 || wakePos < writePos):
			t.Errorf("%s: %s does not wake the listing streams after %s (%s)", s.file, s.fn, strings.TrimPrefix(s.mode, "after:"), s.why)
		}
	}
}

func exprText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprText(x.X) + "." + x.Sel.Name
	}
	return ""
}

// scopeAccess is an authorizer and role reader whose bindings can change between calls.
type scopeAccess struct {
	mu       *sync.Mutex
	bindings *[]db.Binding
}

func newScopeAccess(b ...db.Binding) scopeAccess {
	return scopeAccess{mu: &sync.Mutex{}, bindings: &b}
}

func (s scopeAccess) set(b ...db.Binding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*s.bindings = b
}

func (s scopeAccess) RoleBindingsOf(string) ([]db.Binding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.Binding(nil), *s.bindings...), nil
}

// Authorize grants sessions only in a project and requests only in an organization (or globally), so a
// scope that is missing either half shows.
func (s scopeAccess) Authorize(_ string, sc db.Scope, object, action string) (bool, error) {
	if action != string(Read) {
		return false, nil
	}
	switch object {
	case string(AgentConversations):
		return sc.Organization == "", nil
	case string(Requests):
		return sc.Project == "", nil
	}
	return false, nil
}

const (
	lsUUIDProj = "11111111-1111-4111-8111-111111111111"
	lsUUIDOrg  = "22222222-2222-4222-8222-222222222222"
)

func TestListingScopeOfJoinsSessionAndRequestReads(t *testing.T) {
	acc := newScopeAccess(db.Binding{Role: "Contributor", Domain: lsUUIDProj}, db.Binding{Role: "Contributor", Domain: "org:" + lsUUIDOrg})
	a := &SessionAPI{}
	a.WithActivityAccess(ActivityAccess{Authorizer: acc, Roles: acc})
	sc, err := a.listingScopeOf(context.Background(), "me")
	if err != nil {
		t.Fatal(err)
	}
	if !sc.covers(lsUUIDProj, "") || !sc.covers("any", lsUUIDOrg) || sc.covers("any", "other-org") || sc.all {
		t.Errorf("scope = %+v", sc)
	}
	// Nothing configured: it fails closed, reading nowhere.
	none, err := (&SessionAPI{}).listingScopeOf(context.Background(), "me")
	if err != nil || none.all || none.covers(lsUUIDProj, lsUUIDOrg) {
		t.Errorf("an unconfigured server must read nowhere: %+v, %v", none, err)
	}
	acc.set(db.Binding{Role: "Admin", Domain: db.Global})
	sc, _ = a.listingScopeOf(context.Background(), "me")
	if !sc.all {
		t.Error("a global binding must read everywhere")
	}
}

func TestListingStreamRefreshesScopeOnTheHeartbeat(t *testing.T) {
	acc := newScopeAccess()
	r := startListing(t, lsScope(false, nil, nil), "me", nil, func(a *SessionAPI) {
		a.WithActivityAccess(ActivityAccess{Authorizer: acc, Roles: acc})
		a.streamHeartbeat = 10 * time.Millisecond
	})
	r.waitFrames(t, 1)
	r.sub.notify(lsUUIDProj)
	settle()
	if r.frames() != 1 {
		t.Fatalf("signalled before it had access: %q", r.out.String())
	}
	acc.set(db.Binding{Role: "Contributor", Domain: lsUUIDProj})
	settle() // a heartbeat takes the new binding
	r.sub.notify(lsUUIDProj)
	r.waitFrames(t, 2)
}

func (r *listingRun) reasons() []string {
	var out []string
	for _, l := range strings.Split(r.out.String(), "\n") {
		if strings.HasPrefix(l, `data: {"reason":"`) {
			out = append(out, strings.TrimSuffix(strings.TrimPrefix(l, `data: {"reason":"`), `"}`))
		}
	}
	return out
}

func TestListingFramesCarryAReason(t *testing.T) {
	r := startListing(t, lsScope(true, nil, nil), "me", nil, func(a *SessionAPI) {
		a.listingGap, a.listingEventsGap = 20*time.Millisecond, 20*time.Millisecond
	})
	r.waitFrames(t, 1)
	r.sub.notifyEvents(lsProj1)
	r.waitFrames(t, 2)
	r.sub.notify(lsProj1)
	r.waitFrames(t, 3)
	if got := strings.Join(r.reasons(), ","); got != "structure,events,structure" {
		t.Fatalf("reasons = %s", got)
	}
	// Structure wins when both are pending in one frame.
	time.Sleep(30 * time.Millisecond)
	r.sub.notifyEvents(lsProj1)
	r.sub.notify(lsProj1)
	r.waitFrames(t, 4)
	if got := r.reasons(); got[len(got)-1] != "structure" {
		t.Fatalf("reasons = %v", got)
	}
}

func TestListingEventsWakesAreSpacedWiderThanStructure(t *testing.T) {
	r := startListing(t, lsScope(true, nil, nil), "me", nil, func(a *SessionAPI) {
		a.listingGap, a.listingEventsGap = 20*time.Millisecond, 400*time.Millisecond
	})
	r.waitFrames(t, 1)
	start := time.Now()
	r.sub.notifyEvents(lsProj1)
	time.Sleep(150 * time.Millisecond)
	if r.frames() != 1 {
		t.Fatalf("an events wake went out inside its gap: %q", r.out.String())
	}
	r.waitFrames(t, 2)
	if time.Since(start) < 380*time.Millisecond {
		t.Fatalf("events wake after %v, want its 400ms gap", time.Since(start))
	}
	// A structure wake arriving while an events wake waits shortens the wait to the structure gap.
	r.sub.notifyEvents(lsProj1)
	time.Sleep(50 * time.Millisecond)
	r.sub.notify(lsProj1)
	r.waitFrames(t, 3)
	if got := r.reasons(); got[len(got)-1] != "structure" {
		t.Fatalf("reasons = %v", got)
	}
}

func TestListingFailsClosedWhenTheScopeCannotBeRead(t *testing.T) {
	acc := newScopeAccess(db.Binding{Role: "Contributor", Domain: lsUUIDProj})
	failing := &flakyRoles{scopeAccess: acc}
	r := startListing(t, lsScope(false, nil, []string{lsUUIDProj}), "me", nil, func(a *SessionAPI) {
		a.WithActivityAccess(ActivityAccess{Authorizer: failing, Roles: failing})
		a.streamHeartbeat = 10 * time.Millisecond
	})
	r.waitFrames(t, 1)
	r.sub.notify(lsUUIDProj)
	r.waitFrames(t, 2) // before the first heartbeat read fails or after: the stream still reads the project it was given
	failing.fail.Store(true)
	settle()
	r.sub.notify(lsUUIDProj)
	settle()
	if r.frames() != 2 {
		t.Fatalf("a stream whose scope could not be read still signalled: %q", r.out.String())
	}
}

type flakyRoles struct {
	scopeAccess
	fail atomic.Bool
}

func (f *flakyRoles) RoleBindingsOf(sub string) ([]db.Binding, error) {
	if f.fail.Load() {
		return nil, errStoreDown
	}
	return f.scopeAccess.RoleBindingsOf(sub)
}

func TestListingStopsSignallingAProjectOnceTheRoleIsRevoked(t *testing.T) {
	acc := newScopeAccess(db.Binding{Role: "Contributor", Domain: lsUUIDProj})
	r := startListing(t, lsScope(false, nil, []string{lsUUIDProj}), "me", nil, func(a *SessionAPI) {
		a.WithActivityAccess(ActivityAccess{Authorizer: acc, Roles: acc})
		a.streamHeartbeat = 10 * time.Millisecond
	})
	r.waitFrames(t, 1)
	r.sub.notify(lsUUIDProj)
	r.waitFrames(t, 2)
	acc.set()          // revoked
	r.waitFrames(t, 3) // the heartbeat sees the scope shrink and says so (IMM-2831): the lists lose the project
	settle()
	r.sub.notify(lsUUIDProj)
	settle()
	if r.frames() != 3 {
		t.Fatalf("a revoked project still signalled: %q", r.out.String())
	}
}

// IMM-2831: a grant changes what the lists show, so the heartbeat that sees the caller's scope change wakes the
// stream at once, as a structure wake, and stays quiet while the scope is the same.
func TestListingScopeChangeWakesTheStream(t *testing.T) {
	acc := newScopeAccess()
	r := startListing(t, lsScope(false, nil, nil), "me", nil, func(a *SessionAPI) {
		a.WithActivityAccess(ActivityAccess{Authorizer: acc, Roles: acc})
		a.streamHeartbeat = 10 * time.Millisecond
	})
	r.waitFrames(t, 1)
	settle()
	if r.frames() != 1 {
		t.Fatalf("an unchanged scope woke the stream: %q", r.out.String())
	}
	acc.set(db.Binding{Role: "Contributor", Domain: lsUUIDProj}) // granted
	r.waitFrames(t, 2)
	if got := r.reasons(); got[len(got)-1] != "structure" {
		t.Fatalf("reasons = %v", got)
	}
	settle()
	if r.frames() != 2 {
		t.Fatalf("one grant woke the stream more than once: %q", r.out.String())
	}
}

// IMM-2831: notifyAll (a rename, a delete, a block, a sweep) wakes every stream whatever its scope, as structure.
func TestListingNotifyAllWakesEveryStream(t *testing.T) {
	b := lsBroker()
	one := b.subscribe("a", lsScope(false, nil, []string{lsProj1}))
	two := b.subscribe("b", lsScope(false, nil, nil))
	b.notifyAll()
	if !woke(one) || !woke(two) {
		t.Fatal("notifyAll must wake every stream")
	}
	if one.take() != listingStructure || two.take() != listingStructure {
		t.Fatal("notifyAll must be a structure wake")
	}
	var nilBroker *listingBroker
	nilBroker.notifyAll()
}

func TestListingBrokerEventsWakeIsNotStructure(t *testing.T) {
	b := lsBroker()
	s := b.subscribe("u", lsScope(true, nil, nil))
	b.notifyEvents(lsProj1)
	if !woke(s) || s.peek() != listingEvents {
		t.Fatal("an events wake must wake with reason events")
	}
	b.notify(lsProj1)
	if s.take() != listingStructure || s.peek() != listingEvents {
		t.Fatal("a structure wake must win once, and take clears it")
	}
}

func TestListingBrokerRemembersAFailedOrganizationLookup(t *testing.T) {
	b := lsBroker()
	now := time.Now()
	b.now = func() time.Time { return now }
	calls := 0
	b.orgOf = func(string) (string, bool) { calls++; return "", false }
	b.subscribe("u", lsScope(false, []string{lsOrgA}, nil))
	b.notify("x")
	b.notify("x")
	if calls != 1 {
		t.Fatalf("lookups = %d, want 1 within the miss window", calls)
	}
	now = now.Add(listingMissTTL + time.Second)
	b.notify("x")
	if calls != 2 {
		t.Fatalf("lookups = %d, want a retry after the window", calls)
	}
}

func TestStreamListingRefusals(t *testing.T) {
	status := func(err error) int {
		var se huma.StatusError
		if errors.As(err, &se) {
			return se.GetStatus()
		}
		return 0
	}
	newAPI := func() *SessionAPI {
		a := &SessionAPI{runner: &sessionRunner{listing: newListingBroker(), broker: newEventBroker()}}
		a.listingReauth = http.NotFoundHandler()
		return a
	}
	sess := &Session{UserID: "me"}

	_, err := newAPI().StreamListing(context.Background(), &StreamListingInput{})
	if status(err) != 401 {
		t.Errorf("no session: %v", err)
	}
	// A bearer token (or a cookie beside one) is refused: the request is the token's, and a token has no lists.
	bearer := context.WithValue(noteRequestSession(context.Background(), sess), bearerKey{}, true)
	if _, err := newAPI().StreamListing(bearer, &StreamListingInput{}); status(err) != 401 {
		t.Errorf("cookie plus bearer: %v", err)
	}
	if _, err := newAPI().StreamListing(context.WithValue(context.Background(), bearerKey{}, true), &StreamListingInput{}); status(err) != 401 {
		t.Errorf("bearer alone: %v", err)
	}
	// No re-authorization handler: fail closed.
	a := newAPI()
	a.listingReauth = nil
	if _, err := a.StreamListing(noteRequestSession(context.Background(), sess), &StreamListingInput{}); status(err) != 503 {
		t.Errorf("no reauth: %v", err)
	}
	// The cap: 20 open, the 21st is refused, and a closed one frees a place.
	a = newAPI()
	ctx := noteRequestSession(context.Background(), sess)
	var releases []func()
	for i := 0; i < defaultStreamsPerActor; i++ {
		rel, ok := a.runner.broker.acquire("listing:me", defaultStreamsPerActor)
		if !ok {
			t.Fatalf("stream %d refused early", i)
		}
		releases = append(releases, rel)
	}
	if _, err := a.StreamListing(ctx, &StreamListingInput{}); status(err) != 429 {
		t.Errorf("21st stream: %v", err)
	}
	releases[0]()
	if res, err := a.StreamListing(ctx, &StreamListingInput{}); err != nil || res == nil {
		t.Errorf("after one closed: %v", err)
	}
}

// IMM-2831: the HTTP listener is up before the sweep runs (runBackground does not wait for it), so a stream may be
// open when sessions left running are marked interrupted: the sweep wakes the streams when it changed any.
func TestSweepWakesTheListingStreamsOnlyWhenItChangedSessions(t *testing.T) {
	store := &fakeConvStore{}
	c := newSessionRunner(store, nil)
	s := c.listing.subscribe("u", lsScope(false, nil, nil))
	if err := c.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if woke(s) {
		t.Fatal("a sweep that changed nothing woke the streams")
	}
	store.sweptRows = 2
	if err := c.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !woke(s) || s.take() != listingStructure {
		t.Fatal("a sweep that interrupted sessions must wake the streams as structure")
	}
}
