package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// These tests cover POST .../conversations/{id}/dismiss (IMM-2618) through
// the real router and guard over memConvDB. The SQL (the dismissal row, its
// comparison with updated_at, the activity filter) is tested against
// Postgres in db/conversation_dismissal_test.go, in CI.

func (rig *convAPIRig) dismissConv(t *testing.T, id string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.do(t, http.MethodPost, convPath(ConversationDismissPath, rig.project, id), "")
}

// moveStatus is a later status change: the status is written and updated_at
// moves, as every real status write does.
func (rig *convAPIRig) moveStatus(t *testing.T, id, status string) {
	t.Helper()
	var cid pgtype.UUID
	_ = cid.Scan(id)
	rig.db.mu.Lock()
	c := rig.db.convs[cid]
	c.Status, c.UpdatedAt = status, rig.db.tickLocked()
	rig.db.convs[cid] = c
	rig.db.mu.Unlock()
}

// TestSessionDismissFailedAndInterrupted: a failed or interrupted
// session is dismissed with 200 and the read then says so, the status
// stays what it was, and a repeat is 200 again.
func TestSessionDismissFailedAndInterrupted(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	for _, status := range []string{SessionFailed, SessionInterrupted} {
		id := rig.seedStatus(t, status)
		if got := rig.get(t, id).Body.Conversation.Dismissed; got {
			t.Errorf("%s read dismissed before any dismiss", status)
		}
		if rec := rig.dismissConv(t, id); rec.Code != http.StatusOK {
			t.Fatalf("dismiss %s = %d, want 200: %s", status, rec.Code, rec.Body)
		}
		if c := rig.get(t, id).Body.Conversation; !c.Dismissed || c.Status != status {
			t.Errorf("%s read after dismiss: dismissed %v status %s, want true and unchanged", status, c.Dismissed, c.Status)
		}
		if rec := rig.dismissConv(t, id); rec.Code != http.StatusOK {
			t.Errorf("second dismiss of %s = %d, want 200 (idempotent)", status, rec.Code)
		}
	}
}

// TestSessionDismissRefusesOtherStatuses: an open or stopped
// session is 409 and nothing is recorded.
func TestSessionDismissRefusesOtherStatuses(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	for _, status := range []string{SessionRunning, SessionQueued, SessionIdle, SessionStopped} {
		id := rig.seedStatus(t, status)
		rec := rig.dismissConv(t, id)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errNotDismissable.Error()) {
			t.Errorf("dismiss of %s = %d %s, want 409", status, rec.Code, rec.Body)
		}
		if rig.get(t, id).Body.Conversation.Dismissed {
			t.Errorf("%s reads dismissed after a refused dismiss", status)
		}
	}
}

// TestSessionDismissEndsWithTheNextStatusChange: a dismissed interrupted
// session that is resumed and fails again is not dismissed any more.
func TestSessionDismissEndsWithTheNextStatusChange(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	id := rig.seedStatus(t, SessionInterrupted)
	if rec := rig.dismissConv(t, id); rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d: %s", rec.Code, rec.Body)
	}
	rig.moveStatus(t, id, SessionFailed)
	if rig.get(t, id).Body.Conversation.Dismissed {
		t.Error("a session that failed after its dismissal still reads dismissed")
	}
}

// TestSessionListMarksDismissed: the project list carries dismissed on
// the rows a person moved, and only those.
func TestSessionListMarksDismissed(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	moved := rig.seedStatus(t, SessionFailed)
	kept := rig.seedStatus(t, SessionFailed)
	if rec := rig.dismissConv(t, moved); rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d: %s", rec.Code, rec.Body)
	}
	rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.project, ""), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var out ListConversationsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, c := range out.Body.Sessions {
		got[c.ID] = c.Dismissed
	}
	if !got[moved] || got[kept] {
		t.Errorf("list dismissed flags %v, want %s true and %s false", got, moved, kept)
	}
}

// TestSessionDismissNotYours: another project's session is 404
// through this project's path and is not recorded.
func TestSessionDismissNotYours(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	id := rig.seedStatus(t, SessionFailed)
	rig.authz.set(grantsIn(rig.other, msgCreate))
	if rec := rig.do(t, http.MethodPost, convPath(ConversationDismissPath, rig.other, id), ""); rec.Code != http.StatusNotFound {
		t.Errorf("dismiss through another project = %d, want 404", rec.Code)
	}
}
