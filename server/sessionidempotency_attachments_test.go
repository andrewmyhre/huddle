package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// keyedSendWith is keyedSend with attachments in the body.
func (rig *convAPIRig) keyedSendWith(t *testing.T, id, key, message string, attachments any) (int, SendConversationMessageOutput, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"message": message, "idempotency_key": key, "attachments": attachments})
	rec := rig.do(t, http.MethodPost, convPath(ConversationMessagesPath, rig.project, id), string(b))
	var out SendConversationMessageOutput
	if rec.Code == http.StatusAccepted {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, out, rec.Body.String()
}

// TestIdempotentCreateAttachments (IMM-2218 with IMM-2220): a keyed create
// with an attachment replays when repeated with the URL re-signed (another
// query string), fetching nothing again; a changed URL, a dropped
// attachment or a changed name is the 422.
func TestIdempotentCreateAttachments(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/a.zip": testZip, "/b.zip": testZip}, nil)
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
	att := func(path, query, name string) []map[string]string {
		m := map[string]string{"url": host.srv.URL + path + "?" + query}
		if name != "" {
			m["name"] = name
		}
		return []map[string]string{m}
	}
	first := readCreate(t, rig.keyedCreate(t, "att", "look", map[string]any{"attachments": att("/a.zip", attachmentQuery, "a.zip")}))
	if first.code != http.StatusCreated {
		t.Fatalf("keyed create with an attachment = %d %s", first.code, first.body)
	}
	rig.waitTurns(t, first.out.Body.Conversation.ID, 1)
	hits := host.hits.Load()
	again := readCreate(t, rig.keyedCreate(t, "att", "look", map[string]any{"attachments": att("/a.zip", "X-Amz-Signature=RESIGNED", "a.zip")}))
	if again.code != http.StatusCreated || !again.out.Body.Replayed || again.out.Body.Conversation.ID != first.out.Body.Conversation.ID {
		t.Errorf("repeat with the URL re-signed = %d %s, want the first create replayed", again.code, again.body)
	}
	if n := host.hits.Load() - hits; n != 0 {
		t.Errorf("the repeat fetched %d times, want none", n)
	}
	for name, extra := range map[string]map[string]any{
		"another URL":         {"attachments": att("/b.zip", attachmentQuery, "a.zip")},
		"another name":        {"attachments": att("/a.zip", attachmentQuery, "other.zip")},
		"attachment dropped":  {},
		"attachment repeated": {"attachments": append(att("/a.zip", attachmentQuery, "a.zip"), att("/a.zip", attachmentQuery, "a.zip")...)},
	} {
		if a := readCreate(t, rig.keyedCreate(t, "att", "look", extra)); a.code != http.StatusUnprocessableEntity || !strings.Contains(a.body, "body.idempotency_key") {
			t.Errorf("%s: repeat = %d %s, want 422 at body.idempotency_key", name, a.code, a.body)
		}
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d harnesses launched, want 1", n)
	}
	// The origin no longer allowed: the repeat still replays, since the
	// key is looked up before the attachments are checked.
	rig.api.WithAttachmentPolicy(nil)
	if a := readCreate(t, rig.keyedCreate(t, "att", "look", map[string]any{"attachments": att("/a.zip", attachmentQuery, "a.zip")})); a.code != http.StatusCreated || !a.out.Body.Replayed {
		t.Errorf("repeat once the origin is no longer allowed = %d %s, want the first create replayed", a.code, a.body)
	}
	rig.noQueryLeak(t)
}

// TestIdempotentMessageAttachments: the same for a follow-up, both while
// its run is in flight and after the session has ended (answered
// from the stored row), and one turn only.
func TestIdempotentMessageAttachments(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/a.zip": testZip, "/b.zip": testZip}, nil)
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	att := func(path, query string) []map[string]string {
		return []map[string]string{{"url": host.srv.URL + path + "?" + query}}
	}
	code, first, body := rig.keyedSendWith(t, c.ID, "m", "look", att("/a.zip", attachmentQuery))
	if code != http.StatusAccepted {
		t.Fatalf("keyed follow-up with an attachment = %d %s", code, body)
	}
	rig.waitTurns(t, c.ID, 2)
	check := func(when string) {
		t.Helper()
		hits := host.hits.Load()
		code, out, body := rig.keyedSendWith(t, c.ID, "m", "look", att("/a.zip", "X-Amz-Signature=RESIGNED"))
		if code != http.StatusAccepted || !out.Body.Replayed || out.Body.Message.N != first.Body.Message.N {
			t.Errorf("%s: repeat with the URL re-signed = %d %s, want message %d replayed", when, code, body, first.Body.Message.N)
		}
		if n := host.hits.Load() - hits; n != 0 {
			t.Errorf("%s: the repeat fetched %d times, want none", when, n)
		}
		if code, _, body := rig.keyedSendWith(t, c.ID, "m", "look", att("/b.zip", attachmentQuery)); code != http.StatusUnprocessableEntity || !strings.Contains(body, "body.idempotency_key") {
			t.Errorf("%s: repeat with another URL = %d %s, want 422", when, code, body)
		}
		if code, _, body := rig.keyedSend(t, c.ID, "m", "look"); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: repeat without the attachment = %d %s, want 422", when, code, body)
		}
	}
	check("in flight")
	if rec := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, c.ID), ""); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	check("after stop")
	rig.api.WithAttachmentPolicy(nil)
	if code, out, body := rig.keyedSendWith(t, c.ID, "m", "look", att("/a.zip", attachmentQuery)); code != http.StatusAccepted || !out.Body.Replayed {
		t.Errorf("repeat once the origin is no longer allowed = %d %s, want a replay", code, body)
	}
	if n := len(rig.get(t, c.ID).Body.Messages); n != 2 {
		t.Errorf("%d messages, want 2", n)
	}
	rig.noQueryLeak(t)
}

// TestIdempotentAttachmentStoreFailure: a keyed create whose attachments
// could not be stored sent nothing, so its key is cleared and a retry is a
// new create rather than the 410 for a lost first message.
func TestIdempotentAttachmentStoreFailure(t *testing.T) {
	t.Parallel()
	host := newFileHost(t, false, map[string][]byte{"/a.zip": testZip}, nil)
	rig := attachmentRig(t, nil, attachmentPolicyFor(t, "127.0.0.0/8", host))
	extra := map[string]any{"attachments": attachmentsBody(host.srv.URL + "/a.zip")}
	rig.db.mu.Lock()
	rig.db.failAttachmentInsert = true
	rig.db.mu.Unlock()
	if a := readCreate(t, rig.keyedCreate(t, "s", "look", extra)); a.code != http.StatusServiceUnavailable {
		t.Fatalf("create = %d %s, want 503", a.code, a.body)
	}
	rig.db.mu.Lock()
	rig.db.failAttachmentInsert = false
	rig.db.mu.Unlock()
	if a := readCreate(t, rig.keyedCreate(t, "s", "look", extra)); a.code != http.StatusCreated || a.out.Body.Replayed {
		t.Errorf("retry after the store failure = %d %s, want a new create", a.code, a.body)
	}
}
