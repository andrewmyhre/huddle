package server

import (
	"errors"
	"net/http"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2722: a session shows Starting, not Running, from the moment its turn
// is in flight until its harness first says Hello.

func (rig *activityRig) sayHello(s *fakeLabSession) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{HarnessId: "h", HarnessKind: LabHarnessClaude, HarnessVersion: "1"}}})
}

// TestActivityStartingUntilTheHarnessConnects: with no Hello yet the Activity
// row and the session read both say starting while the status stays
// running; once the harness says Hello the row is running and the flag is
// gone.
func TestActivityStartingUntilTheHarnessConnects(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.launcher.mu.Lock()
	rig.launcher.noHello = true
	rig.launcher.mu.Unlock()
	conv := rig.create(t, "go")
	s := rig.liveSession(t)

	row := rig.list(t, "")[0]
	if row.State != ActivityStarting || row.Status != SessionRunning || row.Waiting || row.Lost {
		t.Fatalf("before Hello: state %q status %q", row.State, row.Status)
	}
	if got := rig.get(t, conv.ID).Body.Conversation; !got.Starting || got.Status != SessionRunning {
		t.Fatalf("before Hello: session starting %v status %q, want true and running", got.Starting, got.Status)
	}

	rig.sayHello(s)
	waitUntil(t, "the row running", func() bool { return rig.list(t, "")[0].State == SessionRunning })
	if got := rig.get(t, conv.ID).Body.Conversation; got.Starting {
		t.Fatalf("after Hello: session still starting")
	}
}

// TestActivityStartingYieldsToStopping: a stop accepted before the harness
// connects reads stopping, not starting.
func TestActivityStartingYieldsToStopping(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.launcher.mu.Lock()
	rig.launcher.noHello = true
	rig.launcher.mu.Unlock()
	conv := rig.create(t, "go")
	s := rig.liveSession(t)
	hold := make(chan struct{})
	release := releaseOnce(t, hold)
	s.mu.Lock()
	s.holdStop = hold
	s.mu.Unlock()
	wait := rig.stopAsync(t, conv.ID)
	waitUntil(t, "the row stopping", func() bool { return rig.list(t, "")[0].State == ActivityStopping })
	release()
	if c := wait(); c != http.StatusOK {
		t.Fatalf("stop = %d", c)
	}
}

// TestActivityStartingNeverMasksALaunchFailure: a launch that fails ends the
// session failed, and the row says failed, not starting.
func TestActivityStartingNeverMasksALaunchFailure(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.launcher.mu.Lock()
	rig.launcher.err = errors.New("no capacity")
	rig.launcher.mu.Unlock()
	conv := rig.create(t, "go")
	waitUntil(t, "the session failed", func() bool {
		rows := rig.list(t, "?status=failed")
		return len(rows) == 1 && rows[0].ID == conv.ID
	})
	row := rig.list(t, "?status=failed")[0]
	if row.State != SessionFailed || row.Status != SessionFailed {
		t.Fatalf("row state %q status %q, want failed", row.State, row.Status)
	}
	if got := rig.get(t, conv.ID).Body.Conversation; got.Starting {
		t.Fatal("a failed session reads starting")
	}
}

// TestActivityStartingEndsFailedWhenNoHelloComes: a first launch whose
// harness never says Hello within the Hello wait fails the session
// (end_reason no_hello); Starting does not outlast it.
func TestActivityStartingEndsFailedWhenNoHelloComes(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.api.runner.helloTimeout = 100 * time.Millisecond
	rig.launcher.mu.Lock()
	rig.launcher.noHello = true
	rig.launcher.mu.Unlock()
	conv := rig.create(t, "go")
	waitUntil(t, "the session failed", func() bool {
		rows := rig.list(t, "?status=failed")
		return len(rows) == 1 && rows[0].ID == conv.ID
	})
	row := rig.list(t, "?status=failed")[0]
	if row.State != SessionFailed {
		t.Fatalf("state = %q, want failed", row.State)
	}
	if got := rig.get(t, conv.ID).Body.Conversation; got.Starting || got.Summary == nil || got.Summary.EndReason != SessionEndNoHello {
		t.Fatalf("session starting %v summary %+v, want not starting and end_reason no_hello", got.Starting, got.Summary)
	}
}

// TestStartingNowGuards pins each term of the starting condition: a turn is
// in flight (or a single reply), the run is not waiting for a provider
// slot or at the launch gate, and no Hello has arrived.
func TestStartingNowGuards(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		r    *sessionRun
		want bool
	}{
		{"in flight, no hello", &sessionRun{inFlight: true}, true},
		{"single reply, no hello", &sessionRun{singleReply: true}, true},
		{"idle", &sessionRun{}, false},
		{"helloed", &sessionRun{inFlight: true, helloed: true}, false},
		{"waiting for a slot", &sessionRun{inFlight: true, waitingSlot: true}, false},
		{"waiting at the launch gate", &sessionRun{inFlight: true, launchWaiting: true}, false},
	} {
		if got := tc.r.startingNow(); got != tc.want {
			t.Errorf("%s: startingNow = %v, want %v", tc.name, got, tc.want)
		}
	}
}
