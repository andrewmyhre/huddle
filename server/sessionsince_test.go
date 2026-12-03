package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// sinceBody is a get-session response split into its top-level
// fields, so the session and view can be compared byte for byte.
type sinceBody struct {
	Conversation json.RawMessage       `json:"conversation"`
	View         json.RawMessage       `json:"view"`
	Messages     []ConversationMessage `json:"messages"`
}

func (rig *convAPIRig) getSince(t *testing.T, id, since string) (*httptest.ResponseRecorder, sinceBody) {
	t.Helper()
	p := convPath(ConversationPath, rig.project, id)
	if since != "" {
		p += "?since=" + url.QueryEscape(since)
	}
	rec := rig.do(t, http.MethodGet, p, "")
	var b sinceBody
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
	}
	return rec, b
}

// liveClock matches the summary's total_time_ms, which runs on with the
// clock while a session is in flight here ("to now"), so two full
// reads of one in flight differ in it too.
var liveClock = regexp.MustCompile(`"total_time_ms":[0-9]+`)

// liveUpdated matches updated_at, which also moves while a session is
// in flight: since IMM-2455 the harness's context reading for a turn lands
// just after the turn completes and touches the row, so a read can fall
// either side of it (PR pipeline 1051: 09:00:03Z against 09:00:14Z).
var liveUpdated = regexp.MustCompile(`"updated_at":"[^"]*"`)

// checkSince asserts that since=<the prompt id of message i> holds exactly
// the full response's messages from i on, with the same session and
// view bytes, for every i. With live, total_time_ms and updated_at are not
// compared.
func checkSince(t *testing.T, rig *convAPIRig, id string, full sinceBody, where string, live bool) {
	t.Helper()
	norm := func(b []byte) []byte {
		if live {
			b = liveClock.ReplaceAll(b, []byte(`"total_time_ms":0`))
			return liveUpdated.ReplaceAll(b, []byte(`"updated_at":""`))
		}
		return b
	}
	for i, m := range full.Messages {
		rec, got := rig.getSince(t, id, m.PromptID)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: since=%s = %d: %s", where, m.PromptID, rec.Code, rec.Body)
		}
		if !bytes.Equal(norm(got.Conversation), norm(full.Conversation)) || !bytes.Equal(got.View, full.View) {
			t.Errorf("%s: since=%s session or view differ from the full response:\n%s %s\n%s %s",
				where, m.PromptID, got.Conversation, got.View, full.Conversation, full.View)
		}
		want := full.Messages[i:]
		if len(got.Messages) != len(want) {
			t.Fatalf("%s: since=%s returned %d messages, want %d", where, m.PromptID, len(got.Messages), len(want))
		}
		for j := range want {
			gj, _ := json.Marshal(got.Messages[j])
			wj, _ := json.Marshal(want[j])
			if !bytes.Equal(gj, wj) {
				t.Errorf("%s: since=%s message %d = %s, want %s", where, m.PromptID, j, gj, wj)
			}
		}
	}
}

// checkUnknownSince asserts a since naming no message of the session
// is 422 naming query.since, not an empty list.
func checkUnknownSince(t *testing.T, rig *convAPIRig, id, since, where string) {
	t.Helper()
	rec, _ := rig.getSince(t, id, since)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("%s: since=%q = %d, want 422: %s", where, since, rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "query.since") {
		t.Errorf("%s: the 422 does not name query.since: %s", where, rec.Body)
	}
}

// TestSessionGetSince (IMM-2456): on a session of six turns,
// since=<prompt id> returns exactly that message onward with the
// session-level fields byte-identical to the full response, both
// while the session is in flight here (its messages in memory) and
// after it ended idle (its messages read with the since query, not the
// full list); a prompt id of no message, and one of another session,
// are 422.
func TestSessionGetSince(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "turn 1")
	rig.waitTurns(t, c.ID, 1)
	const turns = 6
	for n := 2; n <= turns; n++ {
		if rec := rig.send(t, c.ID, fmt.Sprintf("turn %d", n)); rec.Code != http.StatusAccepted {
			t.Fatalf("send %d = %d: %s", n, rec.Code, rec.Body)
		}
		rig.waitTurns(t, c.ID, n)
	}
	other := rig.create(t, "another conversation")
	rig.waitTurns(t, other.ID, 1)
	foreign := rig.get(t, other.ID).Body.Messages[0].PromptID

	// The turns are done, but their last events are stored by the run's
	// writer every flushEvery: until the stored last seq has caught up with
	// the run's, two reads can fall either side of a write (last_seq 19
	// against 16 in pipeline 1114). Wait for it, then compare.
	waitUntil(t, "the run's events stored", func() bool {
		r := rig.api.runner.activeSession(c.ID)
		if r == nil {
			return false
		}
		cid, err := parseUUID(c.ID)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := rig.db.LastSessionEventSeq(context.Background(), cid)
		if err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.pending) == 0 && stored == r.seq
	})

	rec, full := rig.getSince(t, c.ID, "")
	if rec.Code != http.StatusOK || len(full.Messages) != turns {
		t.Fatalf("full get = %d with %d messages, want 200 with %d", rec.Code, len(full.Messages), turns)
	}
	if !liveClock.Match(full.Conversation) {
		t.Fatalf("the masked field is not in the response: %s", full.Conversation)
	}
	checkSince(t, rig, c.ID, full, "in flight", true)
	checkUnknownSince(t, rig, c.ID, foreign, "in flight, another conversation's prompt id")
	checkUnknownSince(t, rig, c.ID, fmt.Sprintf("conv-%s-%d", c.ID, turns+1), "in flight, no such message")

	// End both idle: fire every idle timer still armed (one is armed per
	// completed turn) until c is no longer in flight here.
	waitUntil(t, "the session ended idle", func() bool {
		if r := rig.api.runner.activeSession(c.ID); r != nil {
			r.endForRedirect()
		}
		return rig.api.runner.activeSession(c.ID) == nil
	})
	if got := rig.get(t, c.ID).Body.Conversation.Status; got != SessionIdle {
		t.Fatalf("status after ending between turns = %q, want idle", got)
	}
	rec, full = rig.getSince(t, c.ID, "")
	if rec.Code != http.StatusOK || len(full.Messages) != turns {
		t.Fatalf("stored full get = %d with %d messages, want 200 with %d", rec.Code, len(full.Messages), turns)
	}
	rig.db.mu.Lock()
	fullBefore, sinceBefore := rig.db.fullReads, rig.db.sinceReads
	rig.db.mu.Unlock()
	checkSince(t, rig, c.ID, full, "stored", false)
	rig.db.mu.Lock()
	fullAfter, sinceAfter := rig.db.fullReads, rig.db.sinceReads
	rig.db.mu.Unlock()
	if fullAfter != fullBefore || sinceAfter-sinceBefore != turns {
		t.Errorf("stored since gets read the full list %d times and the since query %d times, want 0 and %d",
			fullAfter-fullBefore, sinceAfter-sinceBefore, turns)
	}
	checkUnknownSince(t, rig, c.ID, foreign, "stored, another conversation's prompt id")
	checkUnknownSince(t, rig, c.ID, fmt.Sprintf("conv-%s-%d", c.ID, turns+1), "stored, no such message")
}

// TestSessionGetLastSeq (IMM-2467): the session read, with and
// without since, carries last_seq, the highest stored event seq, so a client
// can open the event stream after it instead of replaying the history.
func TestSessionGetLastSeq(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "turn 1")
	rig.waitTurns(t, c.ID, 1)
	want := int64(-1)
	waitUntil(t, "events stored", func() bool {
		n, err := rig.api.q.LastSessionEventSeq(t.Context(), mustUUID(t, c.ID))
		want = n
		return err == nil && n > 0
	})
	for _, since := range []string{"", rig.get(t, c.ID).Body.Messages[0].PromptID} {
		rec, b := rig.getSince(t, c.ID, since)
		if rec.Code != http.StatusOK {
			t.Fatalf("since %q = %d: %s", since, rec.Code, rec.Body)
		}
		var conv struct {
			LastSeq *int64 `json:"last_seq"`
		}
		if err := json.Unmarshal(b.Conversation, &conv); err != nil {
			t.Fatal(err)
		}
		if conv.LastSeq == nil || *conv.LastSeq < want {
			t.Errorf("since %q: last_seq = %v, want at least the stored maximum %d", since, conv.LastSeq, want)
		}
	}
}
