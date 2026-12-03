package server

import (
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// The listing broker (IMM-2649) wakes the listing streams (listingstream.go)
// when something a list shows has changed: a session was started, ended,
// renamed, deleted or dismissed, a participant or invitation changed, a
// message was queued, taken in or finished, or a run stored events.
//
// It is content-free on purpose. A wake-up says "something you may read
// changed"; the client reads the lists again through their own
// permission-checked routes, so the signal can never show more than they do.
// What keeps one user's change from waking another is the SCOPE a stream
// holds: the projects and organizations the caller reads sessions or
// requests in (taken when the stream opens, refreshed on every heartbeat),
// plus a per-user key for the changes that concern one person (an invitation
// to a session, a participant removed).
//
// A wake-up has a reason, a category and not data: structure (a row was
// added, ended, renamed, moved, or a participant or invitation changed) or
// events (a run only stored events). The stream sends it so a client can skip
// reads an events-only wake cannot change, and spaces events-only wakes wider.
//
// Lost is derived at read time and no write marks it, so the run's liveness check wakes the streams when a live
// view flips into or out of it (IMM-2831). No client re-reads on a timer, so every write site that changes what a
// list shows must wake the streams: TestListingWriteSitesWakeTheStreams is the register. This repo has no retention
// job that deletes listed rows; one added later must call notify.
//
// Like eventBroker it is in memory and serves one API replica. A second
// replica would wake only the streams it holds for changes it makes itself;
// making the rest prompt needs a shared signal (Redis pub/sub or Postgres
// LISTEN/NOTIFY) calling notify, and until then those changes reach a client on its next event.

// listingScope is what one stream may be woken for.
type listingScope struct {
	// all: a global role reads everywhere.
	all bool
	// orgs and projects are uuid strings.
	orgs, projects map[string]struct{}
}

// scopeOf builds a scope from uuid lists.
func scopeOf(all bool, orgs, projects []pgtype.UUID) listingScope {
	s := listingScope{all: all, orgs: map[string]struct{}{}, projects: map[string]struct{}{}}
	for _, o := range orgs {
		s.orgs[uuidString(o)] = struct{}{}
	}
	for _, p := range projects {
		s.projects[uuidString(p)] = struct{}{}
	}
	return s
}

// union is the scope that holds everything a or b holds.
func (a listingScope) union(b listingScope) listingScope {
	s := listingScope{all: a.all || b.all, orgs: map[string]struct{}{}, projects: map[string]struct{}{}}
	for _, m := range []map[string]struct{}{a.orgs, b.orgs} {
		for k := range m {
			s.orgs[k] = struct{}{}
		}
	}
	for _, m := range []map[string]struct{}{a.projects, b.projects} {
		for k := range m {
			s.projects[k] = struct{}{}
		}
	}
	return s
}

// covers reports whether a change in project (of organization org, "" when
// unknown) is one the scope reads.
func (s listingScope) covers(project, org string) bool {
	if s.all {
		return true
	}
	if _, ok := s.projects[project]; ok {
		return true
	}
	if org != "" {
		_, ok := s.orgs[org]
		return ok
	}
	return false
}

// listingSub is one stream's subscription. C holds at most one pending
// wake-up: several signals before the stream looks are one read.
type listingSub struct {
	C    chan struct{}
	b    *listingBroker
	user string
	mu   sync.Mutex
	sc   listingScope
	// structure: a structure wake is pending since the stream last took one.
	structure bool
}

// Reasons a wake carries.
const (
	listingStructure = "structure"
	listingEvents    = "events"
)

// take returns the reason of the pending wake and clears it: structure when
// any structure wake is pending, else events.
func (s *listingSub) take() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := listingEvents
	if s.structure {
		r = listingStructure
	}
	s.structure = false
	return r
}

// peek is the reason take would return.
func (s *listingSub) peek() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.structure {
		return listingStructure
	}
	return listingEvents
}

// wakeStructure marks a structure wake pending and wakes the stream.
func (s *listingSub) wakeStructure() {
	s.mu.Lock()
	s.structure = true
	s.mu.Unlock()
	select {
	case s.C <- struct{}{}:
	default:
	}
}

// scopeEqual reports whether a and b read the same things.
func scopeEqual(a, b listingScope) bool {
	if a.all != b.all || len(a.orgs) != len(b.orgs) || len(a.projects) != len(b.projects) {
		return false
	}
	for k := range a.orgs {
		if _, ok := b.orgs[k]; !ok {
			return false
		}
	}
	for k := range a.projects {
		if _, ok := b.projects[k]; !ok {
			return false
		}
	}
	return true
}

// setScope replaces what the stream is woken for.
func (s *listingSub) setScope(sc listingScope) {
	s.mu.Lock()
	s.sc = sc
	s.mu.Unlock()
}

// scope is what the stream is woken for now.
func (s *listingSub) scope() listingScope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sc
}

// close removes the subscription.
func (s *listingSub) close() {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	delete(s.b.subs, s)
}

type listingBroker struct {
	mu   sync.Mutex
	subs map[*listingSub]struct{}
	// orgOf finds the organization of a project (uuid strings); nil, or a
	// miss, leaves a change to the streams that hold the project itself.
	orgOf func(project string) (string, bool)
	orgs  map[string]string
	// misses remembers a failed lookup until the time, so a project the store cannot answer for does not cost a read
	// per change; organization readers miss its wake-ups meanwhile until their next event.
	misses map[string]time.Time
	now    func() time.Time
}

// listingMissTTL is how long a failed organization lookup is remembered.
const listingMissTTL = 30 * time.Second

func newListingBroker() *listingBroker {
	return &listingBroker{subs: map[*listingSub]struct{}{}, orgs: map[string]string{}, misses: map[string]time.Time{}, now: time.Now}
}

// subscribe registers a wake-up channel for user's stream, holding scope.
func (b *listingBroker) subscribe(user string, scope listingScope) *listingSub {
	s := &listingSub{C: make(chan struct{}, 1), b: b, user: user, sc: scope}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[s] = struct{}{}
	return s
}

// count is the subscriptions held, for tests.
func (b *listingBroker) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// organizationOf is project's organization, remembered (a project never
// moves between organizations).
func (b *listingBroker) organizationOf(project string) string {
	b.mu.Lock()
	org, ok := b.orgs[project]
	find := b.orgOf
	until, missed := b.misses[project]
	missing := missed && b.now().Before(until)
	b.mu.Unlock()
	if ok || find == nil || missing {
		return org
	}
	// Outside the lock: it may read the database.
	org, ok = find(project)
	if !ok {
		b.mu.Lock()
		b.misses[project] = b.now().Add(listingMissTTL)
		b.mu.Unlock()
		return ""
	}
	b.mu.Lock()
	b.orgs[project] = org
	b.mu.Unlock()
	return org
}

// notify wakes every stream that reads project, and the streams of users, for
// a change of structure. project may be "" for a change that concerns only
// users. It never blocks and is safe on a nil broker.
func (b *listingBroker) notify(project string, users ...string) {
	b.wake(listingStructure, project, users)
}

// notifyEvents wakes every stream that reads project because a run stored
// events and nothing else.
func (b *listingBroker) notifyEvents(project string) {
	b.wake(listingEvents, project, nil)
}

// notifyAll wakes every stream for a change of structure whoever it concerns: a project or organization renamed or
// deleted, a grant, a block, a sweep (IMM-2831). Rare writes, so waking streams that do not read the change costs
// one read each.
func (b *listingBroker) notifyAll() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.subs {
		s.wakeStructure()
	}
}

func (b *listingBroker) wake(reason, project string, users []string) {
	if b == nil {
		return
	}
	org := ""
	if project != "" {
		org = b.organizationOf(project)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.subs {
		hit := false
		for _, u := range users {
			if u != "" && u == s.user {
				hit = true
				break
			}
		}
		if !hit && project != "" {
			s.mu.Lock()
			hit = s.sc.covers(project, org)
			s.mu.Unlock()
		}
		if !hit {
			continue
		}
		if reason == listingStructure {
			s.mu.Lock()
			s.structure = true
			s.mu.Unlock()
		}
		select {
		case s.C <- struct{}{}:
		default:
		}
	}
}
