package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/jackc/pgx/v5/pgtype"
)

// These tests pin last_turn_failed and last_turn_error (IMM-2867) on the
// Activity listing and on the session read. The SQL behind the listing is
// tested against Postgres in db/activity_test.go; here the rule and the
// handler's gating are pinned over the rig's in-memory store, which answers
// the latest-completed-turn query as the SQL does.

// turnMsg is a stored message n whose turn completed: ok, failure, error.
func turnMsg(n int32, ok bool, failure, errText string) sqlc.SessionMessage {
	at := pgtype.Timestamptz{Time: activityT0.Add(time.Duration(n) * time.Minute), Valid: true}
	return sqlc.SessionMessage{
		N: n, PromptID: "p", Prompt: "hi", SentAt: at, TurnID: "turn", CompletedAt: at,
		Success: pgtype.Bool{Bool: ok, Valid: true}, Failure: failure, Error: errText,
	}
}

// storedWith adds a stored session of status with msgs, and returns its id.
func (rig *activityRig) storedWith(t *testing.T, status string, msgs ...sqlc.SessionMessage) string {
	t.Helper()
	id := rig.stored(t, rig.project, status, "claude-test", activityT0)
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	if rig.db.messages == nil {
		rig.db.messages = map[pgtype.UUID][]sqlc.SessionMessage{}
	}
	rig.db.messages[mustUUID(t, id)] = msgs
	return id
}

func TestLastTurnFailedOnTheListingAndTheRead(t *testing.T) {
	t.Parallel()
	queued := turnMsg(9, false, "", "queued one")
	queued.Queued, queued.TurnID = true, ""
	unsent := turnMsg(9, false, "cancelled", "cancelled before it was sent")
	unsent.TurnID = ""
	open := turnMsg(9, false, "", "still open")
	open.CompletedAt = pgtype.Timestamptz{}
	for _, c := range []struct {
		name       string
		status     string
		msgs       []sqlc.SessionMessage
		wantFailed bool
		wantErr    string
	}{
		{"an idle session whose last turn failed", SessionIdle, []sqlc.SessionMessage{turnMsg(1, true, "", ""), turnMsg(2, false, "", "Prompt is too long")}, true, "Prompt is too long"},
		{"a later success clears it", SessionIdle, []sqlc.SessionMessage{turnMsg(1, false, "", "boom"), turnMsg(2, true, "", "")}, false, ""},
		{"a failure with no recorded error", SessionIdle, []sqlc.SessionMessage{turnMsg(1, false, "unattended_tool", "")}, true, ""},
		{"a person's stop is not a failure", SessionIdle, []sqlc.SessionMessage{turnMsg(1, false, "stopped", "stopped")}, false, ""},
		{"a cancel is not a failure", SessionIdle, []sqlc.SessionMessage{turnMsg(1, false, "cancelled", "cancelled")}, false, ""},
		{"a send-now cut is not a failure", SessionIdle, []sqlc.SessionMessage{turnMsg(1, false, "turn_interrupted", "cut")}, false, ""},
		{"a server-ended harness is a failure", SessionIdle, []sqlc.SessionMessage{turnMsg(1, false, "interrupted", "restarted")}, true, "restarted"},
		{"no turn yet", SessionIdle, nil, false, ""},
		{"a queued message after it is not a turn", SessionIdle, []sqlc.SessionMessage{turnMsg(1, false, "", "boom"), queued}, true, "boom"},
		{"a cancelled-before-sent message after it is not a turn", SessionIdle, []sqlc.SessionMessage{turnMsg(1, false, "", "boom"), unsent}, true, "boom"},
		{"a turn still open after it is not ended", SessionIdle, []sqlc.SessionMessage{turnMsg(1, false, "", "boom"), open}, true, "boom"},
		{"the error is clipped to 500 characters", SessionIdle, []sqlc.SessionMessage{turnMsg(1, false, "", strings.Repeat("x", 800))}, true, strings.Repeat("x", 497) + "..."},
		{"a failed session is not idle, so it carries no flag", SessionFailed, []sqlc.SessionMessage{turnMsg(1, false, "", "boom")}, false, ""},
		{"an interrupted session carries no flag", SessionInterrupted, []sqlc.SessionMessage{turnMsg(1, false, "", "boom")}, false, ""},
		{"a running session carries no flag", SessionRunning, []sqlc.SessionMessage{turnMsg(1, false, "", "boom")}, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newActivityRig(t, nil)
			id := rig.storedWith(t, c.status, c.msgs...)
			rows := rig.list(t, "?status="+c.status)
			if len(rows) != 1 {
				t.Fatalf("listing = %d rows, want 1", len(rows))
			}
			if rows[0].LastTurnFailed != c.wantFailed || rows[0].LastTurnError != c.wantErr {
				t.Errorf("listing: failed %v error %q, want %v and %q", rows[0].LastTurnFailed, rows[0].LastTurnError, c.wantFailed, c.wantErr)
			}
			// The project page's listing (IMM-2867), which ProjectSessions reads.
			rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.project, "")+"?limit=100", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("project listing = %d: %s", rec.Code, rec.Body)
			}
			var page ListConversationsOutput
			if err := json.Unmarshal(rec.Body.Bytes(), &page.Body); err != nil {
				t.Fatal(err)
			}
			var found bool
			for _, cs := range page.Body.Sessions {
				if cs.ID != id {
					continue
				}
				found = true
				if cs.LastTurnFailed != c.wantFailed || cs.LastTurnError != c.wantErr {
					t.Errorf("project listing: failed %v error %q, want %v and %q", cs.LastTurnFailed, cs.LastTurnError, c.wantFailed, c.wantErr)
				}
			}
			if !found {
				t.Fatalf("project listing does not hold %s", id)
			}
			read := rig.get(t, id).Body.Conversation
			if read.LastTurnFailed != c.wantFailed || read.LastTurnError != c.wantErr {
				t.Errorf("read: failed %v error %q, want %v and %q", read.LastTurnFailed, read.LastTurnError, c.wantFailed, c.wantErr)
			}
		})
	}
}

// TestLastTurnReadOnlyAsksForAnIdleSession: the read spends its one query on
// an idle session only, as the listing's SQL does.
func TestLastTurnReadOnlyAsksForAnIdleSession(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	failed := rig.storedWith(t, SessionFailed, turnMsg(1, false, "", "boom"))
	rig.get(t, failed)
	rig.db.mu.Lock()
	n := rig.db.endedTurnReads
	rig.db.mu.Unlock()
	if n != 0 {
		t.Errorf("a failed session's read asked for its last turn %d times, want 0", n)
	}
}

func TestLastTurnFailureRule(t *testing.T) {
	t.Parallel()
	ok := pgtype.Bool{Bool: true, Valid: true}
	bad := pgtype.Bool{Bool: false, Valid: true}
	for _, c := range []struct {
		name    string
		ended   bool
		success pgtype.Bool
		failure string
		want    bool
	}{
		{"no turn", false, bad, "", false},
		{"success", true, ok, "", false},
		{"unset success counts as failed, as turnOutcome", true, pgtype.Bool{}, "", true},
		{"plain failure", true, bad, "", true},
		{"stopped", true, bad, "stopped", false},
		{"cancelled", true, bad, "cancelled", false},
		{"turn_interrupted", true, bad, "turn_interrupted", false},
		{"interrupted", true, bad, "interrupted", true},
	} {
		if got, _ := lastTurnFailure(c.ended, c.success, c.failure, "e"); got != c.want {
			t.Errorf("%s: failed = %v, want %v", c.name, got, c.want)
		}
	}
}
