package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Typed state events on the session stream (IMM-2648).
//
// GET .../events/stream?state=true carries, besides the stored events, the
// rest of what the open session shows, so a client needs no timed re-read:
//
//   - `event: session`, data {"session":..., "view":...}: the row
//     (status, mode, title, summary, context fill) and the live agent tree,
//     as GET .../conversations/{id} returns them;
//   - `event: messages`, data {"messages":[...]}: every message, as that GET
//     returns them;
//   - `event: queue`, data {"sig":"..."}: the queue of messages changed. The
//     queue's action flags depend on who asks, so it carries no state: the
//     client reads GET /requests once.
//
// None carries an `id:` line, so Last-Event-ID stays the seq of the last
// stored event and resume is unchanged. Each is sent when its content differs
// from what this stream last sent, and all of them are sent once on connect
// (a reconnect may have missed any). They are checked on every pass of the
// stream, so a change reaches the client as soon as the broker wakes it:
// the run's writer wakes it after storing a batch, and the routes that change
// a session without a run write (rename, queue and permission actions, resume
// and the like) wake it through wakeStream. The summary's two clock fields
// (wall_time_ms, total_time_ms) are sent but left out of the session
// event's change test, since they differ at every read of a live run.
//
// The stream needs AgentConversations: Read as well as AgentMessages: Read.
type streamState struct {
	session, messages, queue string
	// delta is set by ?delta=true (IMM-2658): the messages event is sent in full
	// once, then only what changed. sigs holds the hash of each message as last
	// sent, by n, and v the version of the last messages frame (0 before any).
	delta bool
	sigs  map[int]string
	v     int64
}

// messageFrame decides what the messages event sends in delta mode (IMM-2658)
// and records it: the full list (event "messages", which also resets the
// client's version) the first time and whenever a message that was sent is
// gone, else only the messages that are new or differ from what was sent
// (event "messages_delta", with prev, the version it applies to). It returns
// an empty event when nothing changed.
func (st *streamState) messageFrame(msgs []ConversationMessage) (event string, payload any) {
	sigs := make(map[int]string, len(msgs))
	var changed []ConversationMessage
	for _, m := range msgs {
		b, err := json.Marshal(m)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(b)
		sig := hex.EncodeToString(sum[:])
		sigs[m.N] = sig
		if old, ok := st.sigs[m.N]; !ok || old != sig {
			changed = append(changed, m)
		}
	}
	full := st.sigs == nil
	for n := range st.sigs {
		if _, ok := sigs[n]; !ok {
			full = true
		}
	}
	if !full && len(changed) == 0 {
		return "", nil
	}
	prev := st.v
	st.sigs, st.v = sigs, st.v+1
	if full {
		return "messages", map[string]any{"v": st.v, "messages": msgs}
	}
	return "messages_delta", map[string]any{"v": st.v, "prev": prev, "messages": changed}
}

// sendState reads the session as GET returns it and writes the typed
// events whose content changed since the last call. It reports false only
// when the client is gone; a store error is logged and the next pass retries.
func (a *SessionAPI) sendState(ctx context.Context, w io.Writer, flush func(), row sqlc.Session, read *sqlc.Session, st *streamState, sessionNames bool) bool {
	// The /sessions stream names the row frame session (IMM-2661).
	rowKey := "conversation"
	if sessionNames {
		rowKey = "session"
	}
	id := uuidString(row.ID)
	// The row streamLive read this pass, when it read one; else read it now.
	fresh := sqlc.Session{}
	var err error
	if read != nil {
		fresh = *read
	} else {
		fresh, err = a.q.GetSession(ctx, row.ID)
	}
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
			a.log.Warn("read session state failed", zap.String("scope", "session-stream"), zap.String("session_id", id), zap.Error(err))
		}
		return true
	}
	out, err := a.detailSince(ctx, fresh, "")
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("read session state failed", zap.String("scope", "session-stream"), zap.String("session_id", id), zap.Error(err))
		}
		return true
	}
	type queuedMessage struct {
		N       int    `json:"n"`
		Message string `json:"message"`
	}
	queued := []queuedMessage{}
	for _, m := range out.Body.Messages {
		if m.Queued {
			queued = append(queued, queuedMessage{N: m.N, Message: m.Message})
		}
	}
	frames := []struct {
		event string
		last  *string
		value any
	}{
		{rowKey, &st.session, map[string]any{rowKey: out.Body.Conversation, "view": out.Body.View}},
		{"messages", &st.messages, map[string]any{"messages": out.Body.Messages}},
		// The queue's own sig: its messages and the status its flags follow.
		{"queue", &st.queue, map[string]any{"status": out.Body.Conversation.Status, "queued": queued}},
	}
	wrote := false
	for _, f := range frames {
		event := f.event
		value := f.value
		if st.delta && event == "messages" {
			if event, value = st.messageFrame(out.Body.Messages); event == "" {
				continue
			}
		}
		data, err := json.Marshal(value)
		if err != nil {
			continue
		}
		hashed := data
		if st.delta && f.event == "messages" {
			// messageFrame has compared it with what was sent and recorded it.
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
				return false
			}
			wrote = true
			continue
		}
		if f.event == rowKey {
			// The summary's two clock fields move with every read of a live run, so a
			// frame that differs only in them is not a change: they are left out of the
			// hash, not out of the frame.
			conv := out.Body.Conversation
			if conv.Summary != nil {
				sm := *conv.Summary
				sm.WallTimeMS, sm.TotalTimeMS = 0, 0
				conv.Summary = &sm
			}
			if h, err := json.Marshal(map[string]any{rowKey: conv, "view": out.Body.View}); err == nil {
				hashed = h
			}
		}
		sum := sha256.Sum256(hashed)
		sig := hex.EncodeToString(sum[:])
		if sig == *f.last {
			continue
		}
		*f.last = sig
		if f.event == "queue" {
			data = []byte(fmt.Sprintf(`{"sig":%q}`, sig))
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", f.event, data); err != nil {
			return false
		}
		wrote = true
	}
	if wrote {
		flush()
	}
	return true
}

// wakeStream wakes the open streams of session id once a route has
// changed it (IMM-2648). A handler defers it first, so it runs after the
// handler's writes, on a refusal too: a refused change wakes one pass that
// reads nothing new and sends nothing.
func (a *SessionAPI) wakeStream(id string) {
	a.runner.broker.notify(strings.ToLower(id))
}
