package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// These tests cover a launch racing a project delete (IMM-2446): while a
// delete is under way nothing launches in the project, whether it is new, a
// resume, a dispatched child or a session already waiting in the provider's
// line, and the mark ends with the delete.

// markDeleting sets the project's mark as StopProject does, without stopping
// anything, so a test can isolate one guard.
func markDeleting(c *sessionRunner, project string) {
	c.mu.Lock()
	if c.deleting == nil {
		c.deleting = map[string]int{}
	}
	c.deleting[project]++
	c.mu.Unlock()
}

// TestLaunchDuringDeleteIsRefused: a new session and a resume in a project
// being deleted get errProjectDeleting, register no run and launch no pod.
// Kills: removing the check in launchSession (the start succeeds, and
// the assertion on the error fails).
func TestLaunchDuringDeleteIsRefused(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	_, row := rig.endIdle(t)
	pods := len(rig.launcher.all())
	markDeleting(rig.runner, uuidString(rig.project))
	_, err := rig.runner.startSession(row, labPlan{}, "late", nil)
	if !errors.Is(err, errProjectDeleting) {
		t.Fatalf("start err = %v, want errProjectDeleting", err)
	}
	if _, _, err := rig.resume(t, row, "again"); !errors.Is(err, errProjectDeleting) {
		t.Fatalf("resume err = %v, want errProjectDeleting", err)
	}
	if got := len(rig.runner.activeOfProject(uuidString(rig.project))); got != 0 {
		t.Errorf("%d runs registered in a project being deleted", got)
	}
	if got := len(rig.launcher.all()); got != pods {
		t.Errorf("%d pods launched, want %d", got, pods)
	}
}

// TestSessionWaitingInLineIsEndedByDeleteAndGivesItsSlotBack: a session
// waiting for the provider holds no pod; StopProject ends it, it never
// launches, and its place in the line is returned.
// Kills: StopProject not stopping runs that wait (the run is never
// stop-requested: the bounded poll fails, a "timed out waiting" kill).
func TestSessionWaitingInLineIsEndedByDeleteAndGivesItsSlotBack(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	key := uuidString(provider)
	hold := rig.runner.slots.acquire(context.Background(), provider, &one)
	<-hold.ready
	t.Cleanup(hold.release)
	waiting := rig.startSingle(t, "waits", provider, &one)
	waitUntil(t, "it waits", func() bool { _, w := rig.runner.slots.counts(key); return w == 1 })
	ctx, cancel := context.WithTimeout(context.Background(), loadFactor*10*time.Second)
	defer cancel()
	stopErr := make(chan error, 1)
	go func() { stopErr <- rig.runner.StopProject(ctx, uuidString(rig.project)) }()
	// Asserted directly and by a bounded poll: the waiting run was asked to
	// stop, whether or not anything else would have ended it.
	waitUntil(t, "the waiting run to be stop-requested", func() bool { return stopped(waiting) })
	if err := <-stopErr; err != nil {
		t.Fatal(err)
	}
	waitDone(t, waiting)
	if _, w := rig.runner.slots.counts(key); w != 0 {
		t.Errorf("waiting = %d, want the stopped session out of the line", w)
	}
	hold.release()
	if h, w := rig.runner.slots.counts(key); h != 0 || w != 0 {
		t.Errorf("held=%d waiting=%d, want the provider free", h, w)
	}
	if order, attempts, _, _ := ll.snapshot(); len(order) != 0 || attempts != 0 {
		t.Errorf("launched %v after %d attempts, want none", order, attempts)
	}
}

// TestWaitingSessionReachingTheFrontDuringDeleteDoesNotLaunch: a session
// whose slot is granted after the delete began (the stop did not reach it
// first) ends without a pod and gives the slot back. Isolates the guard in
// launchInLine by marking without stopping.
// Kills: removing the guard in launchInLine (a pod launches: the launch and
// slot assertions fail).
func TestWaitingSessionReachingTheFrontDuringDeleteDoesNotLaunch(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	key := uuidString(provider)
	hold := rig.runner.slots.acquire(context.Background(), provider, &one)
	<-hold.ready
	t.Cleanup(hold.release)
	waiting := rig.startSingle(t, "waits", provider, &one)
	waitUntil(t, "it waits", func() bool { _, w := rig.runner.slots.counts(key); return w == 1 })
	markDeleting(rig.runner, uuidString(rig.project))
	hold.release()
	waitDone(t, waiting)
	if order, attempts, _, _ := ll.snapshot(); len(order) != 0 || attempts != 0 {
		t.Errorf("launched %v after %d attempts, want none", order, attempts)
	}
	if h, w := rig.runner.slots.counts(key); h != 0 || w != 0 {
		t.Errorf("held=%d waiting=%d, want the slot returned", h, w)
	}
}

// TestLaunchAfterFailedDeleteWorks: EndProjectDelete, which Delete calls on
// success or failure, lifts the refusal.
// Kills: never clearing the mark (the start is refused).
func TestLaunchAfterFailedDeleteWorks(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	project := uuidString(rig.project)
	if err := rig.runner.StopProject(context.Background(), project); err != nil {
		t.Fatal(err)
	}
	rig.runner.EndProjectDelete(project, false)
	r := rig.start(t, "after the failed delete")
	rig.hello(t, r)
	if got := len(rig.launcher.all()); got != 1 {
		t.Errorf("%d pods launched, want 1", got)
	}
}

// TestDispatchedChildDuringDeleteIsRefused: a child of a session in the
// project is refused while the project is being deleted.
// Kills: as the first test, for the child's path (the child starts).
func TestDispatchedChildDuringDeleteIsRefused(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	parent := rig.start(t, "parent")
	rig.hello(t, parent)
	markDeleting(rig.runner, uuidString(rig.project))
	if _, err := rig.startChildOf(parent, 1, "child task"); !errors.Is(err, errProjectDeleting) {
		t.Fatalf("child err = %v, want errProjectDeleting", err)
	}
	if got := len(rig.runner.activeChildrenOf(parent.idStr)); got != 0 {
		t.Errorf("%d children registered", got)
	}
}

// TestLaunchAfterASuccessfulDeleteIsStillRefused: a launch whose plan was
// built before the delete can register after it finished; the project id is
// never reused, so it is refused for good. A failed delete lifts the mark.
// Kills: EndProjectDelete forgetting a finished delete (the start succeeds).
func TestLaunchAfterASuccessfulDeleteIsStillRefused(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	_, row := rig.endIdle(t)
	project := uuidString(rig.project)
	if err := rig.runner.StopProject(context.Background(), project); err != nil {
		t.Fatal(err)
	}
	rig.runner.EndProjectDelete(project, true)
	if _, err := rig.runner.startSession(row, labPlan{}, "late", nil); !errors.Is(err, errProjectDeleting) {
		t.Fatalf("start after a finished delete: err = %v, want errProjectDeleting", err)
	}
}

// TestFinishedDeletesAreRememberedWithinABound: the memory of finished
// deletes holds the last maxDeletedProjects and drops the oldest.
func TestFinishedDeletesAreRememberedWithinABound(t *testing.T) {
	t.Parallel()
	c := &sessionRunner{active: map[string]*sessionRun{}, now: time.Now}
	for i := range maxDeletedProjects + 5 {
		p := "p" + itoa(int64(i))
		_ = c.StopProject(context.Background(), p)
		c.EndProjectDelete(p, true)
	}
	if c.projectDeleting("p0") || !c.projectDeleting("p"+itoa(int64(maxDeletedProjects+4))) {
		t.Error("the oldest finished delete should be forgotten and the newest kept")
	}
	if len(c.deleted) != maxDeletedProjects || len(c.deletedOrder) != maxDeletedProjects {
		t.Errorf("remembered %d/%d, want %d", len(c.deleted), len(c.deletedOrder), maxDeletedProjects)
	}
}

// TestCreateAndResumeDuringADeleteAnswer409: the refusal is a 409 with the
// reason, not a 503 (which would say the server cannot launch), and a failed
// create leaves nothing running.
// Kills: mapping errProjectDeleting to 503 in Create or in resume.
func TestCreateAndResumeDuringADeleteAnswer409(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "first")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	markDeleting(rig.api.runner, rig.project)
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "late"))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errProjectDeleting.Error()) {
		t.Errorf("create = %d %s, want 409 naming the delete", rec.Code, rec.Body)
	}
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errProjectDeleting.Error()) {
		t.Errorf("resume = %d %s, want 409 naming the delete", rec.Code, rec.Body)
	}
}

// TestAutoResumeRetriesWhileTheProjectIsBeingDeleted: a queued message is
// not given up for a delete that may yet fail; the resume is retried, and the
// message stays queued.
// Kills: errProjectDeleting treated as a lasting refusal (outcome settled and
// the message unqueued).
func TestAutoResumeRetriesWhileTheProjectIsBeingDeleted(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, _ := rig.queueOn(t, "left queued")
	markDeleting(rig.api.runner, rig.project)
	if got := rig.api.resumeQueued(cid); got != resumeRetry {
		t.Fatalf("outcome = %v, want a retry", got)
	}
	if m := rig.get(t, cid).Body.Messages[1]; !m.Queued {
		t.Errorf("message 2 = %+v, want still queued", m)
	}
}
