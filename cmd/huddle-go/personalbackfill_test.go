package main

import (
	"context"
	"sync/atomic"
	"testing"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/server"
)

type countingBackfiller struct{ calls atomic.Int32 }

func (c *countingBackfiller) BackfillPersonalOrganizations(context.Context, server.PersonalBackfillJobs) (server.BackfillResult, error) {
	c.calls.Add(1)
	return server.BackfillResult{}, nil
}

// TestPersonalBackfillGate (IMM-2740): with HUDDLE_PERSONAL_ORG_BACKFILL off
// (the default) no ensure runs, and a nil backfill is harmless; on, it runs
// once, and the returned wait covers it.
func TestPersonalBackfillGate(t *testing.T) {
	off := &countingBackfiller{}
	(&personalBackfill{enabled: false, runner: off, log: zap.NewNop()}).start(context.Background())()
	if n := off.calls.Load(); n != 0 {
		t.Errorf("flag off: %d backfill calls, want 0", n)
	}
	(*personalBackfill)(nil).start(context.Background())()

	on := &countingBackfiller{}
	(&personalBackfill{enabled: true, runner: on, log: zap.NewNop()}).start(context.Background())()
	if n := on.calls.Load(); n != 1 {
		t.Errorf("flag on: %d backfill calls, want 1", n)
	}
}
