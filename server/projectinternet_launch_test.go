package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// The launch half of the internet egress toggle (IMM-2486): a create and
// every resume read the project's toggle into runtime.Spec.InternetEgress.

// internetReader is SessionAPI.internetEgress over values a test sets.
type internetReader struct {
	mu    sync.Mutex
	on    bool
	err   error
	calls int
}

func (r *internetReader) read(_ context.Context, _ pgtype.UUID) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return r.on, r.err
}

func (r *internetReader) set(on bool) {
	r.mu.Lock()
	r.on = on
	r.mu.Unlock()
}

// TestSessionLaunchGetsInternetEgress: a create launches with the
// project's toggle, and a resume reads it again, so turning it off applies
// from the next launch.
func TestSessionLaunchGetsInternetEgress(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	r := &internetReader{on: true}
	rig.api.WithInternetEgress(r.read)

	c := rig.create(t, "pip install requests")
	rig.waitTurns(t, c.ID, 1)
	if s := rig.launcher.all(); len(s) != 1 || !s[0].spec.InternetEgress {
		t.Fatalf("create launched %d harnesses, internet egress %v", len(s), len(s) == 1 && s[0].spec.InternetEgress)
	}
	rig.endIdle(t, c.ID, 0)
	r.set(false)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	s := rig.launcher.all()
	if len(s) != 2 || s[1].spec.InternetEgress {
		t.Fatalf("resume launched %d harnesses in all, the second with internet egress %v", len(s), len(s) == 2 && s[1].spec.InternetEgress)
	}
	r.mu.Lock()
	calls := r.calls
	r.mu.Unlock()
	if calls != 2 {
		t.Errorf("toggle read %d times, want once per launch (2)", calls)
	}
}

// TestSessionLaunchWithoutInternetEgress: no reader launches without
// the internet rules.
func TestSessionLaunchWithoutInternetEgress(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	if rig.launcher.all()[0].spec.InternetEgress {
		t.Error("launched with internet egress and no reader")
	}
}

// TestSessionLaunchRefusedWhenInternetUnread: a toggle that cannot be
// read refuses the create with 503, launching nothing.
func TestSessionLaunchRefusedWhenInternetUnread(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithInternetEgress((&internetReader{on: true, err: errors.New("store down")}).read)
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi"))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "internet egress") {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Errorf("launched %d harnesses", n)
	}
}
