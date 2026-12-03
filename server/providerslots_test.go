package server

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// TestProviderSlotsAreShared: the planner and session APIs use the
// provider API's one set of slots, so a provider's limit counts both.
func TestProviderSlotsAreShared(t *testing.T) {
	t.Parallel()
	providers := NewProviderAPI(nil, nil, nil)
	planner := NewHarnessPlanner(nil, providers, nil, nil)
	conv := NewSessionAPI(nil, planner, nil)
	if planner.slots != providers.slots || conv.runner.slots != providers.slots {
		t.Errorf("slots: providers %p planner %p sessions %p, want one", providers.slots, planner.slots, conv.runner.slots)
	}
}

// TestProviderSlotsSetLimitWakesWaiters: an edited limit applies to the
// waiting line at once (L1), and a stale fallback never overrides a limit
// read from the store (L2).
func TestProviderSlotsSetLimitWakesWaiters(t *testing.T) {
	t.Parallel()
	s := newProviderSlots()
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	one, three := int32(1), int32(3)
	reads := 0
	s.limitOf = func(context.Context, pgtype.UUID) (*int32, error) {
		reads++
		if reads > 1 {
			return nil, context.DeadlineExceeded // a failed read: fall back
		}
		return &one, nil
	}
	a := s.acquire(context.Background(), provider, &three)
	b := s.acquire(context.Background(), provider, &three) // stale 3 must not apply
	select {
	case <-b.ready:
		t.Fatal("a stale fallback limit raised the line's limit")
	default:
	}
	s.setLimit(provider, &three)
	select {
	case <-b.ready:
	default:
		t.Fatal("raising the limit did not grant the waiter")
	}
	a.release()
	b.release()
}
