package server

import (
	"net/http"
	"sync"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2263: a session shows stopping from the moment a stop of an in-flight
// run is accepted until it is gone.

// releaseOnce returns a function closing hold at most once, also run when
// the test ends, so a failed assertion never leaves a harness held.
func releaseOnce(t *testing.T, hold chan struct{}) func() {
	t.Helper()
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release)
	return release
}

// stopAsync posts the stop of a session and returns a function that
// waits for its answer.
func (rig *activityRig) stopAsync(t *testing.T, id string) func() int {
	t.Helper()
	code := make(chan int, 1)
	go func() {
		code <- rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, id), "").Code
	}()
	return func() int {
		select {
		case c := <-code:
			return c
		case <-time.After(loadFactor * 5 * time.Second):
			t.Fatal("the stop did not answer")
			return 0
		}
	}
}

// TestActivityStoppingWindow: running, then stopping from the accepted stop
// while the harness takes its time to go, then stopped. The row, its
// sub-agents and the detail's live view all say so, and nothing is waiting.
func TestActivityStoppingWindow(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	conv := rig.create(t, "go")
	s := rig.liveSession(t)
	l := family(t)
	l.start(t, "idler", "main", "Idle helper", 6*time.Second)
	l.set(t, "idler", harnessv1.AgentState_IDLE, 7*time.Second)
	l.background(t, "main", 8*time.Second, &harnessv1.BackgroundTask{TaskId: "bf6x", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_SHELL, Description: "gh pr checks --watch"})
	s.mu.Lock()
	s.view = l.view(activityT0.Add(31*time.Second), activityT0.Add(31*time.Second))
	hold := make(chan struct{})
	release := releaseOnce(t, hold)
	s.holdStop = hold
	s.mu.Unlock()

	row := rig.list(t, "")[0]
	if row.State != SessionRunning || !row.Attention {
		t.Fatalf("before the stop: state %q attention %v, want running and attention", row.State, row.Attention)
	}
	if v := rig.get(t, conv.ID).Body.View; v == nil || v.Stopping {
		t.Fatalf("before the stop: view = %+v, want not stopping", v)
	}
	// IMM-2926: the row and the session read both carry the root's task.
	if len(row.BackgroundTasks) != 1 || row.BackgroundTasks[0].ID != "bf6x" || row.BackgroundTasks[0].Kind != "shell" {
		t.Fatalf("before the stop: background_tasks = %+v", row.BackgroundTasks)
	}
	if v := rig.get(t, conv.ID).Body.View; len(v.Roots) != 1 || len(v.Roots[0].BackgroundTasks) != 1 || v.Roots[0].BackgroundTasks[0].Description != "gh pr checks --watch" {
		t.Fatalf("before the stop: the session read's tasks = %+v", v.Roots)
	}

	wait := rig.stopAsync(t, conv.ID)
	waitUntil(t, "the row stopping", func() bool { return rig.list(t, "")[0].State == ActivityStopping })
	row = rig.list(t, "")[0]
	if row.Waiting || row.Attention || row.Lost || row.Detail != "" || row.Status != SessionRunning {
		t.Fatalf("stopping row = %+v", row)
	}
	if len(row.BackgroundTasks) != 0 {
		t.Fatalf("stopping row lists background tasks %+v: a stopping run is not waiting on them", row.BackgroundTasks)
	}
	if row.StateSince.Before(row.UpdatedAt) || time.Since(row.StateSince) > time.Minute {
		t.Fatalf("state_since = %v, want when the stop was accepted", row.StateSince)
	}
	got := map[string]ActivitySubAgent{}
	for _, sa := range row.SubAgents {
		got[sa.ID] = sa
	}
	for _, id := range []string{"explore", "tester", "idler"} {
		if sa := got[id]; sa.State != ActivityStopping || sa.Waiting || sa.Detail != "" || !sa.StateSince.Equal(row.StateSince) {
			t.Errorf("sub-agent %s = %+v, want stopping, not waiting, since the row's", id, sa)
		}
	}
	if sa := got["plan"]; sa.State != ActivityDone {
		t.Errorf("finished sub-agent state = %q, want done", sa.State)
	}
	if v := rig.get(t, conv.ID).Body.View; v == nil || !v.Stopping {
		t.Fatalf("while stopping: view = %+v, want stopping", v)
	}

	release()
	if c := wait(); c != http.StatusOK {
		t.Fatalf("stop = %d", c)
	}
	rows := rig.list(t, "?status=stopped")
	if len(rows) != 1 || rows[0].State != SessionStopped || rows[0].Status != SessionStopped {
		t.Fatalf("after the stop: %+v", rows)
	}
	if v := rig.get(t, conv.ID).Body.View; v != nil && v.Stopping {
		t.Errorf("after the stop: view = %+v, want not stopping", v)
	}
}

// TestActivityStoppingYieldsToLost: a harness that has gone quiet is lost
// even while it is being stopped, and its sub-agents stay lost.
func TestActivityStoppingYieldsToLost(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	conv := rig.create(t, "go")
	s := rig.liveSession(t)
	l := family(t)
	s.mu.Lock()
	s.view = l.view(activityT0.Add(30*time.Second), activityT0.Add(10*time.Minute))
	hold := make(chan struct{})
	release := releaseOnce(t, hold)
	s.holdStop = hold
	s.mu.Unlock()
	wait := rig.stopAsync(t, conv.ID)
	waitUntil(t, "the stop reaching the harness", func() bool { return s.stopCount() == 1 })
	row := rig.list(t, "")[0]
	if row.State != ActivityLost || !row.Lost {
		t.Fatalf("state %q lost %v, want lost", row.State, row.Lost)
	}
	for _, sa := range row.SubAgents {
		if sa.State == ActivityStopping {
			t.Errorf("sub-agent %s is stopping, want lost or done", sa.ID)
		}
	}
	release()
	wait()
}

// TestSessionStoppingWindows: every server-side stop of an in-flight
// run is stopping while its harness goes, and a shutdown between turns is
// not.
func TestSessionStoppingWindows(t *testing.T) {
	t.Parallel()
	notStopping := func(t *testing.T, r *sessionRun, when string) {
		t.Helper()
		if on, _ := r.stoppingNow(); on {
			t.Fatalf("%s: stopping", when)
		}
		if v := r.view(); v != nil && v.Stopping {
			t.Fatalf("%s: view stopping", when)
		}
	}
	isStopping := func(t *testing.T, r *sessionRun, when string) {
		t.Helper()
		on, since := r.stoppingNow()
		if !on || since.IsZero() {
			t.Fatalf("%s: stopping %v since %v", when, on, since)
		}
		if v := r.view(); v == nil || !v.Stopping {
			t.Fatalf("%s: view = %+v, want stopping", when, v)
		}
	}

	t.Run("a person's stop", func(t *testing.T) {
		rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
		hold := make(chan struct{})
		release := releaseOnce(t, hold)
		rig.launcher.holdStop = hold
		r := rig.start(t, "hi")
		rig.waitTurnStarted(t)
		notStopping(t, r, "before")
		if !r.requestStop() {
			t.Fatal("stop refused")
		}
		isStopping(t, r, "accepted")
		_, accepted := r.stoppingNow()
		// The run goroutine then stops the harness, which must not restart
		// the clock the row's state_since reads.
		waitUntil(t, "the stop reaching the harness", func() bool { return rig.launcher.all()[0].stopCount() == 1 })
		if _, since := r.stoppingNow(); !since.Equal(accepted) {
			t.Fatalf("stopping since %v moved from %v", since, accepted)
		}
		release()
		waitDone(t, r)
		rig.assertStatuses(t, SessionRunning, SessionStopped)
	})

	t.Run("the run cap", func(t *testing.T) {
		three := int32(3)
		rig, _ := capRig(t, 20*time.Millisecond)
		hold := make(chan struct{})
		release := releaseOnce(t, hold)
		rig.launcher.holdStop = hold
		r := rig.startProvider(t, "hi", capProvider(t, &three))
		rig.waitTurnStarted(t)
		waitUntil(t, "stopping at the cap", func() bool { on, _ := r.stoppingNow(); return on })
		isStopping(t, r, "run cap")
		release()
		waitDone(t, r)
	})

	t.Run("a lost harness", func(t *testing.T) {
		rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
		rig.fastLiveness(20 * time.Millisecond)
		hold := make(chan struct{})
		release := releaseOnce(t, hold)
		rig.launcher.holdStop = hold
		r := rig.start(t, "hi")
		rig.waitTurnStarted(t)
		notStopping(t, r, "before")
		s := rig.launcher.all()[0]
		s.goSilent(time.Now().Add(-time.Second))
		waitUntil(t, "stopping when lost", func() bool { on, _ := r.stoppingNow(); return on })
		isStopping(t, r, "lost")
		release()
		waitDone(t, r)
	})

	t.Run("a superseded run", func(t *testing.T) {
		rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
		hold := make(chan struct{})
		release := releaseOnce(t, hold)
		rig.launcher.holdStop = hold
		r := rig.start(t, "hi")
		rig.waitTurnStarted(t)
		r.supersede("test")
		waitUntil(t, "stopping when superseded", func() bool { on, _ := r.stoppingNow(); return on })
		isStopping(t, r, "superseded")
		release()
		waitDone(t, r)
	})

	t.Run("ending between turns is not stopping", func(t *testing.T) {
		rig := newConvRig(t, &sessionPlan{})
		hold := make(chan struct{})
		release := releaseOnce(t, hold)
		rig.launcher.holdStop = hold
		r := rig.start(t, "hi")
		rig.waitCompleted(t, 1)
		endBetweenTurns(t, r)
		s := rig.launcher.all()[0]
		waitUntil(t, "the stop reached the harness", func() bool { return s.stopCount() == 1 })
		notStopping(t, r, "idle shutdown in progress")
		release()
		waitDone(t, r)
		rig.assertStatuses(t, SessionRunning, SessionIdle, SessionIdle)
	})
}
