// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import "testing"

// IMM-3075. Killed by: dropping the live check (no stream yet reads as
// unsupported) or the capability check.
func TestSessionGoalUnsupportedNeedsALiveHelloWithoutTheCapability(t *testing.T) {
	s := &Session{}
	if s.SessionGoalUnsupported() {
		t.Error("no live stream: nothing is known, so not unsupported")
	}
	s.live = &attach{}
	if !s.SessionGoalUnsupported() {
		t.Error("live Hello without session_goal: unsupported")
	}
	s.goalCapable = true
	if s.SessionGoalUnsupported() {
		t.Error("live Hello with session_goal: supported")
	}
}
