package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover the send-now endpoint and the can_send_now flag
// (IMM-2026) over HTTP, on sessions a real run holds.

func (rig *convAPIRig) sendNowRec(t *testing.T, project, cid string, n int) (int, string) {
	t.Helper()
	path := convPath(ConversationMessageSendNowPath, project, cid)
	rec := rig.do(t, http.MethodPost, strings.Replace(path, "{n}", strconv.Itoa(n), 1), "")
	return rec.Code, rec.Body.String()
}

// canSendNow is the can_send_now flag the listing gives message n of cid, and
// whether the listing has the message at all. It ranks the session's
// stored messages with the live runs, as the handler does, for a caller with
// Requests: Patch everywhere (the grant has its own test).
func (rig *convAPIRig) canSendNow(t *testing.T, cid string, n int) (flag, found bool) {
	t.Helper()
	return rig.canSendNowWith(t, cid, n, requestScope{all: true})
}

// canSendNowWith is canSendNow for a caller whose patch grant is scope.
func (rig *convAPIRig) canSendNowWith(t *testing.T, cid string, n int, scope requestScope) (flag, found bool) {
	t.Helper()
	it, found := rig.requestItem(t, cid, n, scope)
	return it.CanSendNow, found
}

// requestItem is the listing's item for message n of cid, as rankRequests
// builds it for a caller whose patch grant is scope.
func (rig *convAPIRig) requestItem(t *testing.T, cid string, n int, scope requestScope) (RequestItem, bool) {
	t.Helper()
	var id pgtype.UUID
	if err := id.Scan(cid); err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	conv := rig.db.convs[id]
	var rows []sqlc.ListRequestsRow
	for _, m := range rig.db.messages[id] {
		if m.CompletedAt.Valid {
			continue
		}
		rows = append(rows, sqlc.ListRequestsRow{
			SessionID: id, N: m.N, CreatedBy: m.CreatedBy, Prompt: m.Prompt, SentAt: m.SentAt, Queued: m.Queued,
			ConsumedAt: m.ConsumedAt, Priority: m.Priority, ProjectID: conv.ProjectID, SessionStatus: conv.Status,
		})
	}
	rig.db.mu.Unlock()
	for _, it := range rankRequests(rows, rig.api.runner.activeSession, scope, testSub, func(string) bool { return false }) {
		if it.N == n {
			return it, true
		}
	}
	return RequestItem{}, false
}

// openTurnRig starts a session whose first turn stays open on the
// serial fake harness, which advertises interrupt_turn when capable, and
// returns its run, session and harness.
func openTurnRig(t *testing.T, capable bool) (*convAPIRig, Conversation, *sessionRun, *serialHarness, *fakeLabSession) {
	t.Helper()
	rig := newConvAPIRig(t, &sessionPlan{})
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	rig.launcher.mu.Lock()
	rig.launcher.caps = &harnessv1.Capabilities{PromptConsumed: true, InterruptTurn: capable, AttachmentFiles: true}
	rig.launcher.mu.Unlock()
	c := rig.create(t, "a long task")
	var run *sessionRun
	waitUntil(t, "the first turn is open", func() bool {
		run = rig.api.runner.activeSession(c.ID)
		if run == nil {
			return false
		}
		run.mu.Lock()
		defer run.mu.Unlock()
		return len(run.prompts) == 1 && run.prompts[0].turnID != "" && !run.prompts[0].queued
	})
	return rig, c, run, h, rig.launcher.all()[0]
}

// waitListed waits until the listing has message n of cid (its row is stored).
func (rig *convAPIRig) waitListed(t *testing.T, cid string, n int) {
	t.Helper()
	waitUntil(t, "message "+strconv.Itoa(n)+" is listed", func() bool {
		_, found := rig.canSendNow(t, cid, n)
		return found
	})
}

// TestSendNowFlagMatchesTheEndpoint: for each state, can_send_now is true
// exactly when the endpoint would succeed and change something. Where a
// refusal is expected the endpoint answers 409 with its reason, and where the
// flag is false but the endpoint is a harmless no-op (the message is already
// next, no turn is running) it answers 200.
func TestSendNowFlagMatchesTheEndpoint(t *testing.T) {
	t.Parallel()
	t.Run("a turn is running and can be interrupted", func(t *testing.T) {
		rig, c, run, _, _ := openTurnRig(t, true)
		two, err := run.sendMessage(context.Background(), "urgent", testSub, nil, nil, false, attachment())
		if err != nil {
			t.Fatal(err)
		}
		rig.waitListed(t, c.ID, two.N)
		if flag, _ := rig.canSendNow(t, c.ID, two.N); !flag {
			t.Fatal("can_send_now = false, want true")
		}
		if it, _ := rig.requestItem(t, c.ID, two.N, requestScope{all: true}); !it.WillInterrupt {
			t.Error("will_interrupt = false, want true: a turn is running")
		}
		if code, body := rig.sendNowRec(t, rig.project, c.ID, two.N); code != http.StatusOK || !strings.Contains(body, `"n":2`) {
			t.Fatalf("send now = %d: %s", code, body)
		}
		waitUntil(t, "message 1 is cut", func() bool {
			for _, m := range rig.get(t, c.ID).Body.Messages {
				if m.N == 1 && m.Failure == "turn_interrupted" {
					return true
				}
			}
			return false
		})
	})
	t.Run("the harness cannot interrupt", func(t *testing.T) {
		rig, c, run, _, _ := openTurnRig(t, false)
		two, _ := run.sendMessage(context.Background(), "urgent", testSub, nil, nil, false, attachment())
		rig.waitListed(t, c.ID, two.N)
		if flag, _ := rig.canSendNow(t, c.ID, two.N); flag {
			t.Error("can_send_now = true, want false")
		}
		code, body := rig.sendNowRec(t, rig.project, c.ID, two.N)
		if code != http.StatusConflict || !strings.Contains(body, "interrupt_turn") {
			t.Errorf("send now = %d: %s, want 409 naming interrupt_turn", code, body)
		}
	})
	t.Run("the target and another message are with the harness", func(t *testing.T) {
		rig, c, run, h, _ := openTurnRig(t, true)
		two, _ := run.sendMessage(context.Background(), "held", testSub, nil, nil, false)
		three, _ := run.sendMessage(context.Background(), "also held", testSub, nil, nil, false)
		rig.waitListed(t, c.ID, three.N)
		for _, n := range []int{two.N, three.N} {
			it, _ := rig.requestItem(t, c.ID, n, requestScope{all: true})
			if !it.CanSendNow || !it.WillInterrupt {
				t.Errorf("message %d: can_send_now=%v will_interrupt=%v, want both true", n, it.CanSendNow, it.WillInterrupt)
			}
		}
		if code, body := rig.sendNowRec(t, rig.project, c.ID, three.N); code != http.StatusOK {
			t.Fatalf("send now = %d: %s, want 200", code, body)
		}
		if got := h.interruptList(); len(got) != 1 {
			t.Errorf("interrupts = %v, want 1", got)
		}
		// Once the cut lands the target is no longer the running turn's to cut.
		waitUntil(t, "message 2 runs", func() bool {
			it, found := rig.requestItem(t, c.ID, two.N, requestScope{all: true})
			return !found || it.State == RequestRunning
		})
	})
	t.Run("the running message itself", func(t *testing.T) {
		rig, c, _, _, _ := openTurnRig(t, true)
		if flag, _ := rig.canSendNow(t, c.ID, 1); flag {
			t.Error("can_send_now = true on a running request")
		}
		if code, body := rig.sendNowRec(t, rig.project, c.ID, 1); code != http.StatusConflict || !strings.Contains(body, "not queued") {
			t.Errorf("send now = %d: %s, want 409 not queued", code, body)
		}
	})
	t.Run("no turn is running: process next", func(t *testing.T) {
		rig := newConvAPIRig(t, nil)
		cid, id := rig.queueOn(t, "two")
		queueThird(rig, id, cid)
		for n, want := range map[int]bool{2: false, 3: true} {
			if flag, found := rig.canSendNow(t, cid, n); !found || flag != want {
				t.Errorf("message %d: can_send_now = %v (listed %v), want %v", n, flag, found, want)
			}
		}
		for _, n := range []int{2, 3} {
			if code, body := rig.sendNowRec(t, rig.project, cid, n); code != http.StatusOK {
				t.Errorf("message %d: send now = %d: %s, want 200 (process next)", n, code, body)
			}
		}
		if got := rig.priorityOf(id, 3); got != 1 {
			t.Errorf("message 3 priority = %d, want 1", got)
		}
	})
	t.Run("unknown message and another project", func(t *testing.T) {
		rig, c, _, _, _ := openTurnRig(t, true)
		if code, _ := rig.sendNowRec(t, rig.project, c.ID, 99); code != http.StatusNotFound {
			t.Errorf("unknown message = %d, want 404", code)
		}
		if code, _ := rig.sendNowRec(t, rig.other, c.ID, 1); code != http.StatusForbidden {
			t.Errorf("a project the caller has no grant in = %d, want 403", code)
		}
	})
}

// A caller whose grant is only Requests: PatchOwn may send its own request
// now and gets 404 for another sender's, with no interrupt sent; the flag
// follows.
func TestSendNowWithOnlyPatchOwn(t *testing.T) {
	t.Parallel()
	rig, c, run, h, _ := openTurnRig(t, true)
	mine, _ := run.sendMessage(context.Background(), "mine", testSub, nil, nil, false, attachment())
	theirs, _ := run.sendMessage(context.Background(), "theirs", "someone-else", nil, nil, false, attachment())
	rig.waitListed(t, c.ID, theirs.N)
	var project pgtype.UUID
	if err := project.Scan(rig.project); err != nil {
		t.Fatal(err)
	}
	own := requestScope{ownProjects: []pgtype.UUID{project}}
	rig.authz.set(map[string]bool{rig.project + "|Requests|PatchOwn": true, rig.project + "|Requests|Read": true})

	if flag, _ := rig.canSendNowWith(t, c.ID, theirs.N, own); flag {
		t.Error("can_send_now on another sender's request, want false")
	}
	if code, body := rig.sendNowRec(t, rig.project, c.ID, theirs.N); code != http.StatusNotFound {
		t.Errorf("another sender's request = %d: %s, want 404", code, body)
	}
	if len(h.interruptList()) != 0 {
		t.Fatal("a refused send now interrupted the turn")
	}
	if flag, _ := rig.canSendNowWith(t, c.ID, mine.N, own); !flag {
		t.Error("can_send_now on its own request = false, want true")
	}
	if code, body := rig.sendNowRec(t, rig.project, c.ID, mine.N); code != http.StatusOK {
		t.Errorf("own request = %d: %s, want 200", code, body)
	}
	if got := h.interruptList(); len(got) != 1 {
		t.Errorf("interrupts = %v, want 1", got)
	}
	rig.authz.set(map[string]bool{})
	if code, _ := rig.sendNowRec(t, rig.project, c.ID, mine.N); code != http.StatusForbidden {
		t.Errorf("no grant = %d, want 403", code)
	}
}

// A PatchOwn-only caller may cut only a turn whose messages are all its own:
// when the running request is another sender's the answer is 404, nothing is
// interrupted, and the flag is false; a Patch holder is unaffected.
func TestSendNowCutsOnlyAnOwnTurnWithPatchOwn(t *testing.T) {
	t.Parallel()
	rig, c, run, h, _ := openTurnRig(t, true)
	run.mu.Lock()
	run.prompts[0].author = "someone-else" // the running request is not the caller's
	run.mu.Unlock()
	mine, _ := run.sendMessage(context.Background(), "mine", testSub, nil, nil, false, attachment())
	rig.waitListed(t, c.ID, mine.N)
	var project pgtype.UUID
	if err := project.Scan(rig.project); err != nil {
		t.Fatal(err)
	}
	own := requestScope{ownProjects: []pgtype.UUID{project}}
	rig.authz.set(map[string]bool{rig.project + "|Requests|PatchOwn": true})
	if it, _ := rig.requestItem(t, c.ID, mine.N, own); it.CanSendNow || it.WillInterrupt {
		t.Errorf("flags on a request whose cut would fail another sender's = %+v, want false", it)
	}
	if code, body := rig.sendNowRec(t, rig.project, c.ID, mine.N); code != http.StatusNotFound {
		t.Errorf("send now = %d: %s, want 404", code, body)
	}
	if len(h.interruptList()) != 0 {
		t.Fatal("a refused send now interrupted the turn")
	}
	if it, _ := rig.requestItem(t, c.ID, mine.N, requestScope{all: true}); !it.CanSendNow {
		t.Error("a Patch holder cannot send now, want it unaffected")
	}
	rig.authz.set(map[string]bool{rig.project + "|Requests|Patch": true})
	if code, body := rig.sendNowRec(t, rig.project, c.ID, mine.N); code != http.StatusOK {
		t.Errorf("Patch holder = %d: %s, want 200", code, body)
	}
}

// While a send now is cutting the turn, no other request of the session
// can be moved or sent now.
func TestSendNowFlagsDuringAnInterrupt(t *testing.T) {
	t.Parallel()
	rig, c, run, h, _ := openTurnRig(t, true)
	h.mu.Lock()
	h.ignoreInterrupt = true
	h.mu.Unlock()
	two, _ := run.sendMessage(context.Background(), "urgent", testSub, nil, nil, false, attachment())
	three, _ := run.sendMessage(context.Background(), "other", testSub, nil, nil, false, attachment())
	rig.waitListed(t, c.ID, three.N)
	if it, _ := rig.requestItem(t, c.ID, three.N, requestScope{all: true}); !it.CanSendNow || !it.CanProcessNext {
		t.Fatalf("before: %+v, want both flags", it)
	}
	if code, body := rig.sendNowRec(t, rig.project, c.ID, two.N); code != http.StatusOK {
		t.Fatalf("send now = %d: %s", code, body)
	}
	it, _ := rig.requestItem(t, c.ID, three.N, requestScope{all: true})
	if it.CanSendNow || it.CanProcessNext || it.WillInterrupt {
		t.Errorf("during the interrupt: send=%v next=%v will=%v, want all false", it.CanSendNow, it.CanProcessNext, it.WillInterrupt)
	}
	if code, _ := rig.sendNowRec(t, rig.project, c.ID, three.N); code != http.StatusConflict {
		t.Errorf("second send now = %d, want 409", code)
	}
	if code, _ := rig.do(t, http.MethodPost, strings.Replace(convPath(ConversationMessageProcessNextPath, rig.project, c.ID), "{n}", strconv.Itoa(three.N), 1), "").Code, 0; code != http.StatusConflict {
		t.Errorf("process next = %d, want 409", code)
	}
}
