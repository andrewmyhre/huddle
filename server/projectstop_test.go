package server

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/andrewmyhre/huddle/files/brokerclient"
)

func newStopRun(c *sessionRunner, id, project string) *sessionRun {
	r := &sessionRun{c: c, idStr: id, projectID: project, finished: make(chan struct{}), stopReq: make(chan struct{})}
	c.active[id] = r
	return r
}

// finishOnStop plays the run goroutine: when a stop is requested the run
// leaves c.active and finishes.
func finishOnStop(c *sessionRunner, r *sessionRun) {
	go func() {
		<-r.stopReq
		c.mu.Lock()
		delete(c.active, r.idStr)
		c.mu.Unlock()
		close(r.finished)
	}()
}

func stopped(r *sessionRun) bool {
	select {
	case <-r.stopReq:
		return true
	default:
		return false
	}
}

// TestStopProjectStopsOnlyThatProjectAndWaits (IMM-2425).
func TestStopProjectStopsOnlyThatProjectAndWaits(t *testing.T) {
	t.Parallel()
	c := &sessionRunner{active: map[string]*sessionRun{}, now: time.Now}
	a1, a2, b := newStopRun(c, "a1", "pa"), newStopRun(c, "a2", "pa"), newStopRun(c, "b", "pb")
	finishOnStop(c, a1)
	finishOnStop(c, a2)
	if err := c.StopProject(context.Background(), "pa"); err != nil {
		t.Fatal(err)
	}
	if !stopped(a1) || !stopped(a2) || stopped(b) {
		t.Errorf("stopped a1=%v a2=%v b=%v, want true true false", stopped(a1), stopped(a2), stopped(b))
	}
	select {
	case <-a1.finished:
	default:
		t.Error("StopProject returned before a1 finished")
	}
	if got := c.activeOfProject("pa"); len(got) != 0 {
		t.Errorf("%d runs left in the project", len(got))
	}
	// Nothing to stop is success and touches nothing.
	if err := c.StopProject(context.Background(), "none"); err != nil || stopped(b) {
		t.Errorf("empty project: err=%v, b stopped=%v", err, stopped(b))
	}
}

// TestStopProjectGivesUpWhenARunNeverFinishes: ctx ends the wait with an error
// so delete keeps the project instead of removing storage under a live pod.
func TestStopProjectGivesUpWhenARunNeverFinishes(t *testing.T) {
	t.Parallel()
	c := &sessionRunner{active: map[string]*sessionRun{}, now: time.Now}
	newStopRun(c, "a1", "pa")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c.StopProject(ctx, "pa"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}
}

// TestStopProjectMarksTheProjectUntilTheDeleteEnds (IMM-2446): StopProject
// sets the mark, EndProjectDelete clears it, and two deletes of one project
// hold it until both end.
func TestStopProjectMarksTheProjectUntilTheDeleteEnds(t *testing.T) {
	t.Parallel()
	c := &sessionRunner{active: map[string]*sessionRun{}, now: time.Now}
	if c.projectDeleting("pa") {
		t.Fatal("marked before any delete")
	}
	_ = c.StopProject(context.Background(), "pa")
	_ = c.StopProject(context.Background(), "pa")
	if !c.projectDeleting("pa") || c.projectDeleting("pb") {
		t.Errorf("pa=%v pb=%v, want true false", c.projectDeleting("pa"), c.projectDeleting("pb"))
	}
	c.EndProjectDelete("pa", false)
	if !c.projectDeleting("pa") {
		t.Error("the first end cleared a mark the second delete still holds")
	}
	c.EndProjectDelete("pa", false)
	if c.projectDeleting("pa") {
		t.Error("the mark outlived both deletes")
	}
}

// TestFilesRemoveErrorMapping: a broker conflict is a clear 409 that a retry
// cannot fix; every other failure is a retryable 503.
func TestFilesRemoveErrorMapping(t *testing.T) {
	t.Parallel()
	status := func(err error) int {
		var se huma.StatusError
		if !errors.As(err, &se) {
			t.Fatalf("%v is no status error", err)
		}
		return se.GetStatus()
	}
	conflict := &brokerclient.Error{Kind: brokerclient.ErrConflict, Status: 409, Message: "not a directory"}
	if got := status(filesRemoveError(conflict)); got != http.StatusConflict {
		t.Errorf("conflict = %d, want 409", got)
	}
	for _, e := range []error{
		&brokerclient.Error{Kind: brokerclient.ErrBusy, Status: 503},
		&brokerclient.Error{Kind: brokerclient.ErrForbidden, Status: 403},
		&brokerclient.Error{Kind: brokerclient.ErrUnavailable},
		errors.New("boom"),
	} {
		if got := status(filesRemoveError(e)); got != http.StatusServiceUnavailable {
			t.Errorf("%v = %d, want 503", e, got)
		}
	}
}
