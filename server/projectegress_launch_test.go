package server

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// The launch half of the egress allow-list (IMM-2464): a session's
// create and every resume carry the project's resolved Services in
// runtime.Spec.ServiceEgress, and what could not be applied reaches the
// session as a stored notice event.

// egressResolver is SessionAPI.projectEgress over values a test sets.
type egressResolver struct {
	mu      sync.Mutex
	rules   []runtime.ServiceEndpoint
	notices []SessionNotice
	err     error
	calls   []string
}

func (r *egressResolver) resolve(_ context.Context, project pgtype.UUID) ([]runtime.ServiceEndpoint, []SessionNotice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, uuidString(project))
	return r.rules, r.notices, r.err
}

func (r *egressResolver) set(rules []runtime.ServiceEndpoint, notices []SessionNotice, err error) {
	r.mu.Lock()
	r.rules, r.notices, r.err = rules, notices, err
	r.mu.Unlock()
}

func tvEndpoint() runtime.ServiceEndpoint {
	return runtime.ServiceEndpoint{Namespace: "media", Selector: map[string]string{"app.kubernetes.io/name": "tv"}, Port: 8989}
}

// TestSessionLaunchGetsProjectEgress: a create launches with the
// project's resolved Services and stores the launch's notice as an event
// people see; a resume resolves again, so a change applies from the next
// launch, and its own notice follows the earlier events.
func TestSessionLaunchGetsProjectEgress(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	skipped := SessionNotice{Code: NoticeEgressSkipped, Text: "1 egress allow-list entry gave this session no rule, so the agent cannot reach it: service media/jellyfin runs on the host network; a pod selector cannot reach it."}
	res := &egressResolver{rules: []runtime.ServiceEndpoint{tvEndpoint()}, notices: []SessionNotice{skipped}}
	rig.api.WithProjectEgress(res.resolve)

	c := rig.create(t, "list my series")
	rig.waitTurns(t, c.ID, 1)
	sessions := rig.launcher.all()
	if len(sessions) != 1 {
		t.Fatalf("launched %d harnesses", len(sessions))
	}
	if got := sessions[0].spec.ServiceEgress; !reflect.DeepEqual(got, []runtime.ServiceEndpoint{tvEndpoint()}) {
		t.Errorf("launch service egress = %+v", got)
	}
	// The writer stores events on its own tick, so wait for the store.
	var evs []LabEvent
	waitUntil(t, "the launch's notice stored", func() bool {
		evs = rig.eventsAs(t, "", c.ID)
		return len(ofKind(evs, noticeEventKind)) > 0 && evs[len(evs)-1].Kind != noticeEventKind
	})
	notices := ofKind(evs, noticeEventKind)
	if len(notices) != 1 || !strings.Contains(notices[0], `"code":"egress_skipped"`) || !strings.Contains(notices[0], "media/jellyfin") {
		t.Fatalf("notice events = %v", notices)
	}
	// The notice is the launch's first event, before the message it affects.
	if evs[0].Kind != noticeEventKind || evs[0].Seq != 1 {
		t.Errorf("first event = %s seq %d, want the notice at 1", evs[0].Kind, evs[0].Seq)
	}

	// The allow-list changes before the resume: the resume resolves it
	// again, so it launches with the new rules (not the first launch's,
	// and not none) and its own notice.
	rig.endIdle(t, c.ID, 0)
	movies := runtime.ServiceEndpoint{Namespace: "media", Selector: map[string]string{"app.kubernetes.io/name": "movies"}, Port: 7878}
	over := SessionNotice{Code: NoticeEgressOverCap, Text: "The project's egress allow-list resolves to 65 Service ports, more than the 64 one launch may carry."}
	res.set([]runtime.ServiceEndpoint{movies}, []SessionNotice{over}, nil)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	sessions = rig.launcher.all()
	if len(sessions) != 2 {
		t.Fatalf("resume launched %d harnesses in all, want 2", len(sessions))
	}
	if got := sessions[1].spec.ServiceEgress; !reflect.DeepEqual(got, []runtime.ServiceEndpoint{movies}) {
		t.Fatalf("resume service egress = %+v, want the re-resolved %+v", got, movies)
	}
	waitUntil(t, "the resume's notice stored", func() bool {
		evs = rig.eventsAs(t, "", c.ID)
		// And the resume's own events after it.
		return len(ofKind(evs, noticeEventKind)) > 1 && evs[len(evs)-1].Kind != noticeEventKind
	})
	notices = ofKind(evs, noticeEventKind)
	if len(notices) != 2 || !strings.Contains(notices[1], `"code":"egress_over_cap"`) {
		t.Errorf("notice events after the resume = %v", notices)
	}
	// The resume's notice comes after the first launch's events and
	// before its own.
	var seqs []int64
	for _, e := range evs {
		if e.Kind == noticeEventKind {
			seqs = append(seqs, e.Seq)
		}
	}
	if last := evs[len(evs)-1].Seq; len(seqs) != 2 || seqs[1] <= seqs[0]+1 || seqs[1] >= last {
		t.Errorf("notices at seqs %v of %d", seqs, last)
	}
	res.mu.Lock()
	calls := len(res.calls)
	res.mu.Unlock()
	if calls != 2 {
		t.Errorf("egress resolved %d times, want once per launch (2)", calls)
	}
}

// TestSessionLaunchWithoutEgress: no resolver, or nothing allowed,
// launches with no Service rules and no notice.
func TestSessionLaunchWithoutEgress(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithProjectEgress((&egressResolver{}).resolve)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	if got := rig.launcher.all()[0].spec.ServiceEgress; len(got) != 0 {
		t.Errorf("service egress = %+v", got)
	}
	if n := rig.storedKinds(c.ID)[noticeEventKind]; n != 0 {
		t.Errorf("%d notices", n)
	}
}

// TestSessionLaunchRefusedWhenEgressUnread: an allow-list that cannot
// be read refuses the create with 503, writing no session and
// launching nothing.
func TestSessionLaunchRefusedWhenEgressUnread(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithProjectEgress((&egressResolver{err: errors.New("store down")}).resolve)
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi"))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "egress allow-list") {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Errorf("launched %d harnesses", n)
	}
	rig.db.mu.Lock()
	n := len(rig.db.convs)
	rig.db.mu.Unlock()
	if n != 0 {
		t.Errorf("%d sessions written", n)
	}
}
