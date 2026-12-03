package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// IMM-2771: a change of the project's network rules reaches the running
// sessions. The rules are read by the launch's own code (withProjectEgress),
// so the spec a push carries is the one a fresh launch would get.

type egressPushRig struct {
	*convAPIRig
	res *egressResolver
	net *internetReader
	id  string
	r   *sessionRun
	s   *fakeLabSession
}

func newEgressPushRig(t *testing.T, rules []runtime.ServiceEndpoint, internet bool) *egressPushRig {
	t.Helper()
	rig := newConvAPIRig(t, nil)
	res := &egressResolver{rules: rules}
	net := &internetReader{on: internet}
	rig.api.WithProjectEgress(res.resolve)
	rig.api.WithInternetEgress(net.read)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	r := rig.api.runner.activeSession(c.ID)
	if r == nil {
		t.Fatal("no run")
	}
	waitUntil(t, "hello", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.helloed })
	return &egressPushRig{convAPIRig: rig, res: res, net: net, id: c.ID, r: r, s: r.session.(*fakeLabSession)}
}

func (rig *egressPushRig) changed(t *testing.T) {
	t.Helper()
	rig.api.EgressChanged(context.Background(), mustUUID(t, rig.project))
}

func (rig *egressPushRig) pushed() []runtime.Spec {
	rig.s.mu.Lock()
	defer rig.s.mu.Unlock()
	return append([]runtime.Spec(nil), rig.s.netSpecs...)
}

// notices are the session's notices, stored and not yet stored. The run's
// writer moves them to the store on its own tick, so a caller that expects n
// waits for them with waitNotices.
func (rig *egressPushRig) notices(t *testing.T) []string {
	t.Helper()
	out := ofKind(rig.eventsAs(t, "", rig.id), noticeEventKind)
	rig.r.mu.Lock()
	defer rig.r.mu.Unlock()
	for _, e := range rig.r.pending {
		if e.kind == noticeEventKind {
			out = append(out, string(e.event))
		}
	}
	return out
}

func (rig *egressPushRig) waitNotices(t *testing.T, n int) []string {
	t.Helper()
	var got []string
	waitUntil(t, "notices", func() bool { got = rig.notices(t); return len(got) >= n })
	return got
}

func moviesEndpoint() runtime.ServiceEndpoint {
	return runtime.ServiceEndpoint{Namespace: "media", Selector: map[string]string{"app.kubernetes.io/name": "movies"}, Port: 7878}
}

func cidrEndpoint(cidr string) runtime.ServiceEndpoint {
	return runtime.ServiceEndpoint{CIDR: cidr, Protocol: "tcp", Ports: []int32{80}, Except: []string{"10.0.0.0/8"}}
}

// An allow-list add and remove, a CIDR add and remove and the internet toggle
// each reach the running session's policy, and the spec sent is the one a
// fresh launch gets: the same rules, the launch's own provider addresses.
// Kills: dropping the hook call (assertion: no spec pushed), sending the
// stale rules (assertion), replacing the launch spec's provider addresses
// (assertion on ProviderEgress).
func TestEgressChangeReachesARunningSession(t *testing.T) {
	t.Parallel()
	rig := newEgressPushRig(t, []runtime.ServiceEndpoint{tvEndpoint()}, false)
	launch := rig.r.spec
	steps := []struct {
		name     string
		rules    []runtime.ServiceEndpoint
		internet bool
	}{
		{"allow-list add", []runtime.ServiceEndpoint{tvEndpoint(), moviesEndpoint()}, false},
		{"allow-list remove", []runtime.ServiceEndpoint{moviesEndpoint()}, false},
		{"cidr add", []runtime.ServiceEndpoint{moviesEndpoint(), cidrEndpoint("203.0.113.0/24")}, false},
		{"cidr remove", []runtime.ServiceEndpoint{moviesEndpoint()}, false},
		{"internet on", []runtime.ServiceEndpoint{moviesEndpoint()}, true},
		{"internet off", []runtime.ServiceEndpoint{moviesEndpoint()}, false},
	}
	for i, st := range steps {
		rig.res.set(st.rules, nil, nil)
		rig.net.set(st.internet)
		rig.changed(t)
		got := rig.pushed()
		if len(got) != i+1 {
			t.Fatalf("%s: %d pushes, want %d", st.name, len(got), i+1)
		}
		last := got[len(got)-1]
		if !reflect.DeepEqual(last.ServiceEgress, st.rules) || last.InternetEgress != st.internet {
			t.Errorf("%s: pushed rules %+v internet %v", st.name, last.ServiceEgress, last.InternetEgress)
		}
		// Everything else is the launch's: the same spec a fresh launch builds.
		want := launch
		want.ServiceEgress, want.InternetEgress = st.rules, st.internet
		if !reflect.DeepEqual(last, want) {
			t.Errorf("%s: pushed spec differs from the launch's beyond its egress:\n got %+v\nwant %+v", st.name, last, want)
		}
		rig.r.mu.Lock()
		held := rig.r.spec
		rig.r.mu.Unlock()
		if !reflect.DeepEqual(held.ServiceEgress, st.rules) || held.InternetEgress != st.internet {
			t.Errorf("%s: the run holds rules %+v internet %v", st.name, held.ServiceEgress, held.InternetEgress)
		}
	}
	if codes := rig.waitNotices(t, len(steps)); len(codes) != len(steps) || !strings.Contains(codes[0], `"code":"egress_updated"`) {
		t.Errorf("notices = %v", codes)
	}
}

// A push gives the same rules a fresh launch of the same project gets.
// Kills: reading the rules anywhere but withProjectEgress (assertion).
func TestEgressPushMatchesAFreshLaunch(t *testing.T) {
	t.Parallel()
	rig := newEgressPushRig(t, []runtime.ServiceEndpoint{tvEndpoint()}, false)
	rig.res.set([]runtime.ServiceEndpoint{moviesEndpoint(), cidrEndpoint("203.0.113.0/24")}, nil, nil)
	rig.net.set(true)
	rig.changed(t)
	pushed := rig.pushed()
	if len(pushed) != 1 {
		t.Fatalf("%d pushes", len(pushed))
	}
	c := rig.create(t, "a fresh one")
	rig.waitTurns(t, c.ID, 1)
	all := rig.launcher.all()
	fresh := all[len(all)-1].spec
	if !reflect.DeepEqual(fresh.ServiceEgress, pushed[0].ServiceEgress) || fresh.InternetEgress != pushed[0].InternetEgress {
		t.Errorf("fresh launch rules %+v internet %v, push %+v internet %v", fresh.ServiceEgress, fresh.InternetEgress, pushed[0].ServiceEgress, pushed[0].InternetEgress)
	}
}

// Nothing changed: nothing is pushed and nothing is said.
// Kills: removing the unchanged check (assertion).
func TestEgressChangeThatChangesNothingPushesNothing(t *testing.T) {
	t.Parallel()
	rig := newEgressPushRig(t, []runtime.ServiceEndpoint{tvEndpoint()}, true)
	rig.changed(t)
	if got := rig.pushed(); len(got) != 0 {
		t.Errorf("%d pushes for no change", len(got))
	}
	if codes := rig.notices(t); len(codes) != 0 {
		t.Errorf("notices = %v", codes)
	}
}

// A widening whose update fails leaves the old, narrower policy: the run
// still holds the old rules, is not stopped, and the session is told.
// Kills: recording the new rules before the update (assertion on the held
// spec), stopping on a widening (assertion on stops), dropping the notice.
func TestFailedWideningKeepsTheOldPolicy(t *testing.T) {
	t.Parallel()
	rig := newEgressPushRig(t, []runtime.ServiceEndpoint{tvEndpoint()}, false)
	rig.s.mu.Lock()
	rig.s.netErr = errors.New("kube: update network policy: forbidden")
	rig.s.mu.Unlock()
	rig.res.set([]runtime.ServiceEndpoint{tvEndpoint(), moviesEndpoint()}, nil, nil)
	rig.net.set(true)
	rig.changed(t)
	rig.r.mu.Lock()
	held, stopped := rig.r.spec, rig.r.userStopped
	rig.r.mu.Unlock()
	if !reflect.DeepEqual(held.ServiceEgress, []runtime.ServiceEndpoint{tvEndpoint()}) || held.InternetEgress {
		t.Errorf("the run holds %+v internet %v after a failed widening", held.ServiceEgress, held.InternetEgress)
	}
	if stopped {
		t.Error("a failed widening stopped the session")
	}
	codes := rig.waitNotices(t, 1)
	if len(codes) != 1 || !strings.Contains(codes[0], `"code":"egress_update_failed"`) || strings.Contains(codes[0], "was stopped") {
		t.Errorf("notices = %v", codes)
	}
}

// A narrowing whose update fails would leave a rule the project removed, so
// the session is stopped and told. The same when the rules cannot be read.
// Kills: treating a narrowing as a widening (assertion on the stop), the
// read-failure branch not stopping (assertion).
func TestFailedNarrowingStopsTheSession(t *testing.T) {
	t.Parallel()
	t.Run("update fails", func(t *testing.T) {
		t.Parallel()
		rig := newEgressPushRig(t, []runtime.ServiceEndpoint{tvEndpoint(), moviesEndpoint()}, true)
		rig.s.mu.Lock()
		rig.s.netErr = errors.New("kube: update network policy: forbidden")
		rig.s.mu.Unlock()
		rig.res.set([]runtime.ServiceEndpoint{tvEndpoint()}, nil, nil)
		rig.changed(t)
		assertStoppedWithNotice(t, rig)
	})
	t.Run("internet off fails", func(t *testing.T) {
		t.Parallel()
		rig := newEgressPushRig(t, nil, true)
		rig.s.mu.Lock()
		rig.s.netErr = errors.New("boom")
		rig.s.mu.Unlock()
		rig.net.set(false)
		rig.changed(t)
		assertStoppedWithNotice(t, rig)
	})
	t.Run("rules unreadable", func(t *testing.T) {
		t.Parallel()
		rig := newEgressPushRig(t, []runtime.ServiceEndpoint{tvEndpoint()}, false)
		rig.res.set(nil, nil, errors.New("store down"))
		rig.changed(t)
		assertStoppedWithNotice(t, rig)
		if got := rig.pushed(); len(got) != 0 {
			t.Errorf("%d pushes with unreadable rules", len(got))
		}
	})
}

func assertStoppedWithNotice(t *testing.T, rig *egressPushRig) {
	t.Helper()
	rig.r.mu.Lock()
	stopped := rig.r.userStopped
	rig.r.mu.Unlock()
	if !stopped {
		t.Error("the session was not stopped")
	}
	codes := rig.waitNotices(t, 1)
	if len(codes) != 1 || !strings.Contains(codes[0], `"code":"egress_update_failed"`) || !strings.Contains(codes[0], "was stopped") {
		t.Errorf("notices = %v", codes)
	}
}

// Every run of the project is pushed, however many, and a run of another
// project is not.
// Kills: pushing to one run only (assertion), pushing to every project's runs
// (assertion on the other project).
func TestEgressChangeReachesEveryRunOfTheProjectOnly(t *testing.T) {
	t.Parallel()
	rig := newEgressPushRig(t, nil, false)
	c2 := rig.create(t, "second")
	rig.waitTurns(t, c2.ID, 1)
	r2 := rig.api.runner.activeSession(c2.ID)
	waitUntil(t, "hello", func() bool { r2.mu.Lock(); defer r2.mu.Unlock(); return r2.helloed })
	s2 := r2.session.(*fakeLabSession)
	rig.res.set([]runtime.ServiceEndpoint{tvEndpoint()}, nil, nil)
	// A change in another project reaches neither.
	rig.api.EgressChanged(context.Background(), mustUUID(t, rig.other))
	if len(rig.pushed()) != 0 {
		t.Fatal("another project's change reached this project's run")
	}
	rig.changed(t)
	if len(rig.pushed()) != 1 {
		t.Errorf("first run got %d pushes", len(rig.pushed()))
	}
	s2.mu.Lock()
	n := len(s2.netSpecs)
	s2.mu.Unlock()
	if n != 1 {
		t.Errorf("second run got %d pushes", n)
	}
}

// Rules that change between a launch's read and its pod are caught up once
// the harness is launched: the first read (the launch's) gives one rule, the
// later one another, and the run's first push carries the later.
// Kills: not calling the hook after a launch (assertion: no push), the hook
// not set by NewSessionAPI (assertion on the wiring test below).
func TestEgressChangeDuringALaunchIsCaughtUp(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.runner.afterLaunch = rig.api.catchUpNetwork
	var mu sync.Mutex
	reads := 0
	rig.api.WithProjectEgress(func(context.Context, pgtype.UUID) ([]runtime.ServiceEndpoint, []SessionNotice, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		if reads == 1 {
			return []runtime.ServiceEndpoint{tvEndpoint()}, nil, nil
		}
		return []runtime.ServiceEndpoint{moviesEndpoint()}, nil, nil
	})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	s := rig.api.runner.activeSession(c.ID).session.(*fakeLabSession)
	waitUntil(t, "the catch-up push", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.netSpecs) == 1 })
	s.mu.Lock()
	got := s.netSpecs[0].ServiceEgress
	s.mu.Unlock()
	if !reflect.DeepEqual(got, []runtime.ServiceEndpoint{moviesEndpoint()}) {
		t.Errorf("caught up with %+v", got)
	}
}

// NewSessionAPI wires the catch-up.
func TestNewSessionAPIWiresTheNetworkCatchUp(t *testing.T) {
	t.Parallel()
	if a := NewSessionAPI(nil, nil, nil); a.runner.afterLaunch == nil {
		t.Error("the runner has no after-launch hook")
	}
}

func TestNarrowsEgress(t *testing.T) {
	t.Parallel()
	a, b := tvEndpoint(), moviesEndpoint()
	cases := []struct {
		name         string
		old          []runtime.ServiceEndpoint
		oldNet       bool
		new          []runtime.ServiceEndpoint
		newNet, want bool
	}{
		{"add", []runtime.ServiceEndpoint{a}, false, []runtime.ServiceEndpoint{a, b}, false, false},
		{"remove", []runtime.ServiceEndpoint{a, b}, false, []runtime.ServiceEndpoint{a}, false, true},
		{"swap", []runtime.ServiceEndpoint{a}, false, []runtime.ServiceEndpoint{b}, false, true},
		{"reorder", []runtime.ServiceEndpoint{a, b}, false, []runtime.ServiceEndpoint{b, a}, false, false},
		{"internet on", nil, false, nil, true, false},
		{"internet off", nil, true, nil, false, true},
		{"internet off, rule added", nil, true, []runtime.ServiceEndpoint{a}, false, true},
	}
	for _, c := range cases {
		if got := narrowsEgress(c.old, c.oldNet, c.new, c.newNet); got != c.want {
			t.Errorf("%s: narrows = %v, want %v", c.name, got, c.want)
		}
	}
}

// Every write to the allow-list or the internet toggle that commits tells the
// sessions, for the project it changed; one that is refused or changes
// nothing does not.
// Kills: dropping the hook call in Add, Delete or setInternet (assertion on
// the count), calling it before the commit succeeds (assertion on the refused
// writes), calling it for a no-op toggle (assertion).
func TestEgressWritesTellTheSessions(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	var mu sync.Mutex
	var told []string
	rig.api.WithEgressChanged(func(_ context.Context, p pgtype.UUID) {
		mu.Lock()
		told = append(told, uuidString(p))
		mu.Unlock()
	})
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(told) }
	rec := rig.add(t, "service", "media", "tv", 8989)
	if rec.Code != http.StatusCreated || count() != 1 {
		t.Fatalf("add = %d, told %d times", rec.Code, count())
	}
	var out AddProjectEgressOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	// A duplicate and a floor namespace are refused: nobody is told.
	if rec := rig.add(t, "service", "media", "tv", 8989); rec.Code == http.StatusCreated || count() != 1 {
		t.Errorf("duplicate add = %d, told %d times", rec.Code, count())
	}
	if rec := rig.add(t, "namespace", "kube-system", "", 0); rec.Code == http.StatusCreated || count() != 1 {
		t.Errorf("floor add = %d, told %d times", rec.Code, count())
	}
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, out.Body.Entry.ID), ""); rec.Code != http.StatusNoContent || count() != 2 {
		t.Errorf("delete = %d, told %d times", rec.Code, count())
	}
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, out.Body.Entry.ID), ""); rec.Code != http.StatusNotFound || count() != 2 {
		t.Errorf("second delete = %d, told %d times", rec.Code, count())
	}
	if code, _ := rig.internet(t, http.MethodPost); code != http.StatusOK || count() != 3 {
		t.Errorf("internet on = %d, told %d times", code, count())
	}
	// On again changes nothing: nobody is told.
	if code, _ := rig.internet(t, http.MethodPost); code != http.StatusOK || count() != 3 {
		t.Errorf("internet on again = %d, told %d times", code, count())
	}
	if code, _ := rig.internet(t, http.MethodDelete); code != http.StatusOK || count() != 4 {
		t.Errorf("internet off = %d, told %d times", code, count())
	}
	if code, _ := rig.internet(t, http.MethodDelete); code != http.StatusOK || count() != 4 {
		t.Errorf("internet off again = %d, told %d times", code, count())
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range told {
		if p != rig.project {
			t.Errorf("told for project %s, want %s", p, rig.project)
		}
	}
}

// What the rules could not apply reaches the session as a launch tells it,
// after the update notice.
// Kills: dropping the plan's notices (assertion).
func TestEgressPushTellsWhatItCouldNotApply(t *testing.T) {
	t.Parallel()
	rig := newEgressPushRig(t, nil, false)
	skipped := SessionNotice{Code: NoticeEgressSkipped, Text: "1 egress allow-list entry gave this session no rule: service media/jellyfin runs on the host network."}
	rig.res.set([]runtime.ServiceEndpoint{tvEndpoint()}, []SessionNotice{skipped}, nil)
	rig.changed(t)
	codes := rig.waitNotices(t, 2)
	if len(codes) != 2 || !strings.Contains(codes[0], "egress_updated") || !strings.Contains(codes[1], "egress_skipped") {
		t.Errorf("notices = %v", codes)
	}
}

// session.md follows the policy: after a successful update the context
// document is re-sent with the new network facts, and after a failed one it
// is not, so it never claims access the policy does not grant.
// Kills: dropping the call (assertion), calling it before the update
// (assertion on the failed case).
func TestEgressPushRefreshesSessionContextOnlyAfterSuccess(t *testing.T) {
	t.Parallel()
	docs := func(rig *egressPushRig) []string {
		rig.s.mu.Lock()
		defer rig.s.mu.Unlock()
		return append([]string(nil), rig.s.ctxDocs...)
	}
	t.Run("success", func(t *testing.T) {
		t.Parallel()
		rig := newEgressPushRig(t, nil, false)
		before := len(docs(rig))
		rig.res.set([]runtime.ServiceEndpoint{tvEndpoint()}, nil, nil)
		rig.net.set(true)
		rig.changed(t)
		got := docs(rig)
		if len(got) != before+1 || !strings.Contains(got[len(got)-1], "tv") {
			t.Errorf("documents before %d, after %d: %v", before, len(got), got)
		}
	})
	t.Run("failure", func(t *testing.T) {
		t.Parallel()
		rig := newEgressPushRig(t, nil, false)
		before := len(docs(rig))
		rig.s.mu.Lock()
		rig.s.netErr = errors.New("forbidden")
		rig.s.mu.Unlock()
		rig.res.set([]runtime.ServiceEndpoint{tvEndpoint()}, nil, nil)
		rig.changed(t)
		if got := docs(rig); len(got) != before {
			t.Errorf("a failed update re-sent the context: %v", got)
		}
	})
}

func (rig *egressPushRig) settingsChanged(t *testing.T) bool {
	t.Helper()
	row := sqlc.Session{ProjectID: mustUUID(t, rig.project), ID: rig.r.id}
	return rig.api.settingsChanged(context.Background(), row, rig.r)
}

// setSettingsChangedAt makes the fake database report a recorded settings
// change (a secret, instructions, image or network row) at at.
func (rig *egressPushRig) setSettingsChangedAt(at time.Time) {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	rig.db.settingsChangedAt = at
}

// A server that cannot change a policy (found at startup) keeps the old
// behaviour: nothing is pushed, the session is told to restart, and egress
// changes count for the Restart hint; a server that can counts them too
// (IMM-2909; the audit kind itself is pinned over Postgres by
// TestProjectSettingsChangedAtKindsOverPostgres).
// Kills: pushing anyway (assertion), dropping the notice (timeout in the wait),
// ignoring the recorded change time (assertion).
func TestEgressFallbackWhenPolicyUpdatesAreUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("unavailable", func(t *testing.T) {
		t.Parallel()
		rig := newEgressPushRig(t, nil, false)
		rig.s.mu.Lock()
		rig.s.netUnavailable = true
		rig.s.mu.Unlock()
		rig.res.set([]runtime.ServiceEndpoint{tvEndpoint()}, nil, nil)
		rig.changed(t)
		if got := rig.pushed(); len(got) != 0 {
			t.Errorf("%d pushes to a server that cannot update", len(got))
		}
		codes := rig.waitNotices(t, 1)
		if len(codes) != 1 || !strings.Contains(codes[0], `"code":"egress_restart_needed"`) {
			t.Errorf("notices = %v", codes)
		}
		rig.setSettingsChangedAt(time.Now().Add(time.Hour))
		if !rig.settingsChanged(t) {
			t.Error("egress changes do not count for the Restart hint on a server that cannot update")
		}
	})
	// IMM-2909: a network change after launch counts where live updates
	// work too, and a change from before the launch does not.
	t.Run("available", func(t *testing.T) {
		t.Parallel()
		rig := newEgressPushRig(t, nil, false)
		if rig.settingsChanged(t) {
			t.Error("hint with no change recorded")
		}
		rig.setSettingsChangedAt(time.Now().Add(-time.Hour))
		if rig.settingsChanged(t) {
			t.Error("hint for a change from before the launch")
		}
		rig.setSettingsChangedAt(time.Now().Add(time.Hour))
		if !rig.settingsChanged(t) {
			t.Error("a network change after launch does not count on a server that takes live updates")
		}
	})
	t.Run("update says unavailable", func(t *testing.T) {
		t.Parallel()
		rig := newEgressPushRig(t, nil, false)
		rig.s.mu.Lock()
		rig.s.netErr = runtime.ErrPolicyUpdatesUnavailable
		rig.s.mu.Unlock()
		rig.res.set([]runtime.ServiceEndpoint{tvEndpoint()}, nil, nil)
		rig.changed(t)
		codes := rig.waitNotices(t, 1)
		if len(codes) != 1 || !strings.Contains(codes[0], `"code":"egress_restart_needed"`) {
			t.Errorf("notices = %v", codes)
		}
	})
}

// While discovery is down the plan lacks every Service rule, so a push would
// strip them whatever changed: nothing is pushed, the session is told to
// restart and keeps its Restart hint.
// Kills: removing the outage check (assertion: a push with no Service rules).
func TestEgressChangeDuringADiscoveryOutagePushesNothing(t *testing.T) {
	t.Parallel()
	rig := newEgressPushRig(t, []runtime.ServiceEndpoint{tvEndpoint(), cidrEndpoint("203.0.113.0/24")}, false)
	rig.res.set([]runtime.ServiceEndpoint{cidrEndpoint("203.0.113.0/24")},
		[]SessionNotice{{Code: NoticeEgressUnavailable, Text: "discovery is off"}}, nil)
	rig.net.set(true)
	rig.changed(t)
	if got := rig.pushed(); len(got) != 0 {
		t.Errorf("pushed %+v during an outage", got)
	}
	codes := rig.waitNotices(t, 1)
	if len(codes) != 1 || !strings.Contains(codes[0], `"code":"egress_restart_needed"`) {
		t.Errorf("notices = %v", codes)
	}
	if !rig.settingsChanged(t) {
		t.Error("no Restart hint after a skipped push")
	}
}

// A failed widening keeps the Restart button; a later success clears it.
// Kills: not setting the flag (assertion), not clearing it (assertion).
func TestFailedWideningKeepsTheRestartHint(t *testing.T) {
	t.Parallel()
	rig := newEgressPushRig(t, nil, false)
	rig.s.mu.Lock()
	rig.s.netErr = errors.New("forbidden")
	rig.s.mu.Unlock()
	rig.res.set([]runtime.ServiceEndpoint{tvEndpoint()}, nil, nil)
	rig.changed(t)
	if !rig.settingsChanged(t) {
		t.Error("no Restart hint after a failed widening")
	}
	rig.s.mu.Lock()
	rig.s.netErr = nil
	rig.s.mu.Unlock()
	rig.changed(t)
	if rig.settingsChanged(t) {
		t.Error("the Restart hint stayed after the push succeeded")
	}
}

// A run whose harness has ended is neither updated nor told anything, and a
// narrowing for it does not stop it.
// Kills: treating ended as a failure (assertion on notices and stop).
func TestEgressUpdateOfAnEndedRunSaysNothing(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{"not connected": hub.ErrNotConnected, "gone": runtime.ErrHarnessGone} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newEgressPushRig(t, []runtime.ServiceEndpoint{tvEndpoint()}, false)
			rig.s.mu.Lock()
			rig.s.netErr = fmt.Errorf("update: %w", err)
			rig.s.mu.Unlock()
			rig.res.set(nil, nil, nil)
			rig.changed(t)
			rig.r.mu.Lock()
			stopped, stale := rig.r.userStopped, rig.r.networkStale
			rig.r.mu.Unlock()
			if stopped || stale {
				t.Errorf("ended run: stopped %v stale %v", stopped, stale)
			}
			if n := rig.notices(t); len(n) != 0 {
				t.Errorf("notices = %v", n)
			}
		})
	}
}

// One run that takes the whole bound does not make the rest read as
// unreadable: each run has its own.
// Kills: one bound for the whole push (assertion: the second run is stopped or
// not updated).
func TestEgressPushBoundIsPerRun(t *testing.T) {
	t.Parallel()
	rig := newEgressPushRig(t, []runtime.ServiceEndpoint{tvEndpoint()}, false)
	rig.api.runner.egressRunBound = 150 * time.Millisecond
	c2 := rig.create(t, "second")
	rig.waitTurns(t, c2.ID, 1)
	r2 := rig.api.runner.activeSession(c2.ID)
	waitUntil(t, "hello", func() bool { r2.mu.Lock(); defer r2.mu.Unlock(); return r2.helloed })
	s2 := r2.session.(*fakeLabSession)
	// The first run's update never answers; the push narrows both.
	rig.s.mu.Lock()
	rig.s.netBlock = true
	rig.s.mu.Unlock()
	rig.res.set(nil, nil, nil)
	rig.changed(t)
	s2.mu.Lock()
	n := len(s2.netSpecs)
	s2.mu.Unlock()
	r2.mu.Lock()
	stopped := r2.userStopped
	r2.mu.Unlock()
	if n != 1 || stopped {
		t.Errorf("second run: %d pushes, stopped %v", n, stopped)
	}
	rig.r.mu.Lock()
	first := rig.r.userStopped
	rig.r.mu.Unlock()
	if !first {
		t.Error("the run whose narrowing never applied was not stopped")
	}
}

// Where policies cannot be updated, a fresh launch is not stale: the launch
// hook (wired as production wires it) says nothing, sets no flag and reads no
// discovery. A later change tells only the runs whose rules differ.
// Kills: catch-up running in fallback (assertion: a notice, the stale flag, or
// a second read), telling runs whose rules already match (assertion).
func TestFallbackLaunchIsNotStale(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.runner.afterLaunch = rig.api.catchUpNetwork
	rig.launcher.netUnavailable = true
	res := &egressResolver{rules: []runtime.ServiceEndpoint{tvEndpoint()}}
	net := &internetReader{on: false}
	rig.api.WithProjectEgress(res.resolve)
	rig.api.WithInternetEgress(net.read)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	r := rig.api.runner.activeSession(c.ID)
	waitUntil(t, "hello", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.helloed })
	pr := &egressPushRig{convAPIRig: rig, res: res, net: net, id: c.ID, r: r, s: r.session.(*fakeLabSession)}

	res.mu.Lock()
	calls := len(res.calls)
	res.mu.Unlock()
	if calls != 1 {
		t.Errorf("discovery read %d times for one fallback launch, want the launch's alone", calls)
	}
	r.mu.Lock()
	stale := r.networkStale
	r.mu.Unlock()
	if stale || pr.settingsChanged(t) {
		t.Errorf("a fresh fallback launch is stale: flag %v hint %v", stale, pr.settingsChanged(t))
	}
	if n := pr.notices(t); len(n) != 0 {
		t.Errorf("notices on a fresh fallback launch = %v", n)
	}

	// A change that leaves this run's rules as they are tells it nothing.
	pr.changed(t)
	if n := pr.notices(t); len(n) != 0 {
		t.Errorf("notices after a change that matches the launch = %v", n)
	}
	// One that differs tells it to restart, and keeps the Restart button.
	res.set([]runtime.ServiceEndpoint{tvEndpoint(), moviesEndpoint()}, nil, nil)
	pr.changed(t)
	if n := pr.waitNotices(t, 1); len(n) != 1 || !strings.Contains(n[0], "egress_restart_needed") {
		t.Errorf("notices = %v", n)
	}
	if !pr.settingsChanged(t) {
		t.Error("no Restart hint after a differing change")
	}
}

// In fallback each term of "the rules differ" tells the run to restart: the
// Service rules, the internet toggle, and rules that cannot be read.
// Kills: dropping the internet term, or counting an unreadable plan as the
// same (assertion).
func TestFallbackTellsARunWhateverDiffers(t *testing.T) {
	t.Parallel()
	// unreadable starts with no rules: the zero plan an unread list leaves
	// equals them, so only the read error says it differs.
	cases := map[string]struct {
		start  []runtime.ServiceEndpoint
		change func(rig *egressPushRig)
	}{
		"service rules": {[]runtime.ServiceEndpoint{tvEndpoint()}, func(rig *egressPushRig) { rig.res.set([]runtime.ServiceEndpoint{moviesEndpoint()}, nil, nil) }},
		"internet":      {[]runtime.ServiceEndpoint{tvEndpoint()}, func(rig *egressPushRig) { rig.net.set(true) }},
		"unreadable":    {nil, func(rig *egressPushRig) { rig.res.set(nil, nil, errors.New("store down")) }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newEgressPushRig(t, c.start, false)
			rig.s.mu.Lock()
			rig.s.netUnavailable = true
			rig.s.mu.Unlock()
			c.change(rig)
			rig.changed(t)
			if n := rig.waitNotices(t, 1); len(n) != 1 || !strings.Contains(n[0], "egress_restart_needed") {
				t.Errorf("notices = %v", n)
			}
			if got := rig.pushed(); len(got) != 0 {
				t.Errorf("%d pushes in fallback", len(got))
			}
		})
	}
}
