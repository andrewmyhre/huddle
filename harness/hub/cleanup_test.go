// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// cleaningDriver is a fakeDriver that also implements runtime.Cleaner.
type cleaningDriver struct {
	fakeDriver
	calls int
	err   error
}

func (d *cleaningDriver) Cleanup(context.Context) error { d.calls++; return d.err }

func TestCleanupCallsTheDriversCleaner(t *testing.T) {
	d := &cleaningDriver{}
	h := New(Options{Driver: d})
	if err := h.Cleanup(context.Background()); err != nil || d.calls != 1 {
		t.Fatalf("Cleanup = %v after %d calls, want nil after 1", err, d.calls)
	}
	d.err = errors.New("forbidden")
	if err := h.Cleanup(context.Background()); err == nil || !errors.Is(err, d.err) {
		t.Errorf("Cleanup = %v, want the driver's error wrapped", err)
	}
	// A driver without Cleanup makes it a no-op.
	if err := New(Options{Driver: &fakeDriver{}}).Cleanup(context.Background()); err != nil {
		t.Errorf("Cleanup without a Cleaner = %v", err)
	}
}

// listingDriver is a fakeDriver that also implements runtime.HarnessLister.
type listingDriver struct {
	fakeDriver
	asked []string
	names []string
	err   error
}

func (d *listingDriver) LiveHarnesses(_ context.Context, sessionID string) ([]string, error) {
	d.asked = append(d.asked, sessionID)
	return d.names, d.err
}

// sessionListingDriver also lists every session's harnesses at once.
type sessionListingDriver struct {
	listingDriver
	live map[string][]string
}

func (d *sessionListingDriver) LiveHarnessSessions(context.Context) (map[string][]string, error) {
	return d.live, d.err
}

// TestLiveHarnessSessionsAsksTheDriverOnce (IMM-2449): the hub returns the
// driver's whole listing, wraps its error, and says when the driver cannot
// list every session at once.
func TestLiveHarnessSessionsAsksTheDriverOnce(t *testing.T) {
	d := &sessionListingDriver{live: map[string][]string{"s1": {"harness-a"}}}
	h := New(Options{Driver: d})
	if live, ok, err := h.LiveHarnessSessions(context.Background()); err != nil || !ok || strings.Join(live["s1"], ",") != "harness-a" {
		t.Fatalf("LiveHarnessSessions = %v, %v, %v; want s1's harness-a", live, ok, err)
	}
	d.err = errors.New("forbidden")
	if _, ok, err := h.LiveHarnessSessions(context.Background()); !ok || !errors.Is(err, d.err) {
		t.Errorf("LiveHarnessSessions = %v, %v; want the driver's error wrapped", ok, err)
	}
	if live, ok, err := New(Options{Driver: &listingDriver{}}).LiveHarnessSessions(context.Background()); ok || err != nil || live != nil {
		t.Errorf("LiveHarnessSessions without a session lister = %v, %v, %v; want none, false, nil", live, ok, err)
	}
}

// TestLiveHarnessesAsksTheDriver (IMM-2129): the hub passes the session to
// the driver's lister and returns its names, wraps its error, and names
// none for a driver that cannot list.
func TestLiveHarnessesAsksTheDriver(t *testing.T) {
	d := &listingDriver{names: []string{"harness-a", "harness-b"}}
	h := New(Options{Driver: d})
	if names, err := h.LiveHarnesses(context.Background(), "s1"); err != nil || strings.Join(names, ",") != "harness-a,harness-b" || len(d.asked) != 1 || d.asked[0] != "s1" {
		t.Fatalf("LiveHarnesses = %v, %v after asking %v; want [harness-a harness-b], nil after asking [s1]", names, err, d.asked)
	}
	d.err = errors.New("forbidden")
	if _, err := h.LiveHarnesses(context.Background(), "s1"); !errors.Is(err, d.err) {
		t.Errorf("LiveHarnesses = %v, want the driver's error wrapped", err)
	}
	if names, err := New(Options{Driver: &fakeDriver{}}).LiveHarnesses(context.Background(), "s1"); err != nil || len(names) != 0 {
		t.Errorf("LiveHarnesses without a lister = %v, %v; want none, nil", names, err)
	}
}
