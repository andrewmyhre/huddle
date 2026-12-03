package server

import (
	"testing"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestActivityParticipantCount (IMM-2713): each Activity row carries the
// number of people in the session, the starter included, counting a pending
// invitation and not someone who left or dismissed. The lists mark a session
// shared when it is more than one. The count comes in the same list read, so
// the store is asked once however many rows there are.
func TestActivityParticipantCount(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	solo := rig.stored(t, rig.project, SessionIdle, "m", activityT0)
	invited := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(1))
	joined := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(2))
	gone := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(3))
	token := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(4))
	add := func(session, user, state string) {
		rig.db.setParticipant(sqlc.SessionParticipant{SessionID: mustUUID(t, session), UserID: user, Role: ParticipantRoleMember, State: state})
	}
	owner := func(session string) {
		rig.db.setParticipant(sqlc.SessionParticipant{SessionID: mustUUID(t, session), UserID: "owner-" + session, Role: ParticipantOwner, State: ParticipantJoined})
	}
	owner(solo)
	owner(invited)
	add(invited, "bob", ParticipantInvited)
	owner(joined)
	add(joined, "bob", ParticipantJoined)
	add(joined, "carol", ParticipantInvited)
	owner(gone)
	add(gone, "bob", ParticipantLeft)
	add(gone, "carol", ParticipantDismissed)
	// token has no owner row: a project token started it, so it counts as 1.
	// tokenInvited is one a Project Manager invited bob into: shared.
	tokenInvited := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(5))
	add(tokenInvited, "bob", ParticipantInvited)

	before := len(rig.db.activity)
	got := map[string]int{}
	for _, s := range rig.list(t, "") {
		got[s.ID] = s.ParticipantCount
	}
	want := map[string]int{solo: 1, invited: 2, joined: 3, gone: 1, token: 1, tokenInvited: 2}
	for id, n := range want {
		if got[id] != n {
			t.Errorf("participant_count of %s = %d, want %d (all: %v)", id, got[id], n, got)
		}
	}
	if n := len(rig.db.activity) - before; n != 1 {
		t.Errorf("the list asked the store %d times, want 1: the count must not cost a query per row", n)
	}
}
