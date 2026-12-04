package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Idempotency keys on a sent message (IMM-2218). A create or a follow-up
// may carry idempotency_key; a repeat of it with the same request answers
// the first send's message (the same session id and prompt id, as the
// message is now) instead of sending again, and a reuse with a different
// request is refused with 422. docs/sessions.md, Idempotency keys,
// has the rules; this file is where they are kept.
//
// A key is stored on the row its send created, with the request's hash
// (migration 000027):
//
//   - A create's key is on its session, unique per project and
//     creator, and written by the session's insert: of two racing
//     creates the unique index lets one insert, and the other answers it.
//   - A follow-up's key is on its message, unique per session. Only
//     the one run goroutine serving a session accepts its messages
//     (IMM-2129: a launch needs ResumeSession's claim and no live
//     harness of the session anywhere, and a run's accepts are
//     serialised through its drive loop), so the run decides in memory,
//     at accept, against the messages it holds and those stored before
//     it launched. The unique index is the backstop (storeMessage).

// idempotencyRetention is how long a key is kept: a repeat within it
// answers the first send; after it every lookup ignores the key, so it
// is a new send, and the sweep sets it to NULL.
const idempotencyRetention = 7 * 24 * time.Hour

// idempotencySweepEvery is how often the API clears expired keys.
const idempotencySweepEvery = time.Hour

// idempotencyKeyRetention is idempotencyRetention as the queries take it.
var idempotencyKeyRetention = idempotencyRetention.Seconds()

// errIdempotencyMismatch: a key already used with a different request.
var errIdempotencyMismatch = errors.New("idempotency_key was already used with a different request; use a new key for a new request")

// errIdempotencyInProgress: the create a key names is still storing its
// first message on another server.
var errIdempotencyInProgress = errors.New("a request with this idempotency_key is still being processed; try again shortly")

// errIdempotencyLost: the create a key names ended without storing its
// first message (its server died within the store's flush window), so
// whether that message was sent is unknown and it is never sent again.
var errIdempotencyLost = errors.New("the conversation this idempotency_key created never stored its first message, so it is not sent again; use a new key")

// IdempotencyLostCode is the stable code a 410 for errIdempotencyLost
// carries as its field error's message at body.idempotency_key, which the
// Go client matches (client.ErrIdempotencyKeyLost).
const IdempotencyLostCode = "idempotency_key_lost"

// idempotencyLost is the 410 Gone for errIdempotencyLost: unlike the 409s,
// it never passes with time, so a retry with the key is pointless.
func idempotencyLost() error {
	return huma.NewError(http.StatusGone, errIdempotencyLost.Error(), &huma.ErrorDetail{
		Location: "body.idempotency_key", Message: IdempotencyLostCode,
	})
}

// idempotencyMismatch is the 422 for errIdempotencyMismatch, naming the
// field.
func idempotencyMismatch() error {
	return huma.Error422UnprocessableEntity(errIdempotencyMismatch.Error(), &huma.ErrorDetail{
		Location: "body.idempotency_key", Message: "already used with a different request",
	})
}

// keyedSend is a follow-up's key and request hash; the zero value is a
// message sent without a key.
type keyedSend struct {
	key  string
	hash []byte
}

// keyLive reports whether a key on a message sent at sentAt is still kept
// at now.
func keyLive(sentAt, now time.Time) bool {
	return now.Sub(sentAt) < idempotencyRetention
}

// requestDigest is the SHA-256 that says whether two requests are the
// same: a version, then each field as its name and its value, each
// length-prefixed, so no two different field lists encode alike.
type requestDigest struct{ b bytes.Buffer }

func newRequestDigest(kind string) *requestDigest {
	d := &requestDigest{}
	d.field("v", "1")
	d.field("kind", kind)
	return d
}

func (d *requestDigest) field(name, value string) {
	for _, s := range []string{name, value} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		d.b.Write(n[:])
		d.b.WriteString(s)
	}
}

func (d *requestDigest) flag(name string, v bool) {
	if v {
		d.field(name, "true")
	} else {
		d.field(name, "false")
	}
}

// temperature adds a sampling temperature (IMM-2219) when one is set,
// as the shortest decimal that reads back as the same float64, with
// negative zero as zero. nil adds nothing, so a hash stored before the
// field existed still matches a repeat without it.
func (d *requestDigest) temperature(t *float64) {
	if t == nil {
		return
	}
	v := *t
	if v == 0 {
		v = 0 // -0 is 0
	}
	d.field("temperature", strconv.FormatFloat(v, 'g', -1, 64))
}

// hashAttachment is one attachment as the request hash takes it
// (IMM-2220): what the caller sent, since the hash is checked before
// anything is fetched.
type hashAttachment struct {
	URL, ProjectPath, MediaType, Name string
}

// hashAttachments is a request's attachments as the hash takes them.
func hashAttachments(in []AttachmentInput) []hashAttachment {
	if len(in) == 0 {
		return nil
	}
	out := make([]hashAttachment, len(in))
	for i, a := range in {
		out[i] = hashAttachment{URL: a.URL, ProjectPath: a.ProjectPath, MediaType: a.MediaType, Name: a.Name}
	}
	return out
}

// attachments adds a message's attachments when it has any, in order:
// their count, then each one's URL without its query string or fragment
// (a presigned URL's signature changes on every retry and is a
// credential), with the scheme and host lowercased, its media_type and
// its name, all as sent. None adds nothing, so every hash stored before
// attachments existed still matches a repeat without them.
func (d *requestDigest) attachments(as []hashAttachment) {
	if len(as) == 0 {
		return
	}
	d.field("attachments", strconv.Itoa(len(as)))
	for _, a := range as {
		d.field("attachment.url", canonicalAttachmentURL(a.URL))
		if a.ProjectPath != "" {
			// Only when given, so a hash stored before project paths
			// (IMM-2432) still matches its repeat.
			d.field("attachment.project_path", a.ProjectPath)
		}
		d.field("attachment.media_type", a.MediaType)
		d.field("attachment.name", a.Name)
	}
}

// canonicalAttachmentURL is raw without its query string or fragment, its
// scheme and host lowercased; raw itself when it does not parse.
func canonicalAttachmentURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	return u.String()
}

func (d *requestDigest) sum() []byte {
	h := sha256.Sum256(d.b.Bytes())
	return h[:]
}

// canonicalSchema is an output schema as the digest takes it: empty for
// none (absent or null), otherwise the JSON re-encoded with object keys
// sorted, no insignificant space and every number as written. So two
// spellings of one schema (key order, spacing) are the same request, and
// the schema as sent and as stored (compacted) digest alike.
func canonicalSchema(raw json.RawMessage) string {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(t))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		// Never reached for a schema that passed checkOutputSchema; the
		// bytes themselves are then the request.
		return string(t)
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return string(t)
	}
	return string(bytes.TrimSuffix(out.Bytes(), []byte("\n")))
}

// messageDigest is a follow-up's request hash: the session, who sent
// it, its text exactly as sent, its output schema, its temperature and
// whether it is fresh. It
// is stored with the message and compared as stored: it is never
// recomputed from a stored row, so a field the row does not keep (as
// attachments may not) still counts.
//
// atts are its attachments (IMM-2220), none until that field is wired in.
func messageDigest(sessionID, by, text string, schema json.RawMessage, temp *float64, fresh bool, atts ...hashAttachment) []byte {
	d := newRequestDigest("message")
	// The field name is part of every stored message digest, so a rename would
	// break the replay of every key already stored: it stays conversation_id.
	d.field("conversation_id", sessionID)
	d.field("created_by", by)
	d.field("message", text)
	d.field("output_schema", canonicalSchema(schema))
	d.temperature(temp)
	if fresh {
		// A fresh turn (IMM-2221). Only true is added, so a hash stored
		// before the field existed matches a repeat that is not fresh.
		d.field("fresh", "true")
	}
	d.attachments(atts)
	return d.sum()
}

// createDigest is a create's request hash: who sent it, and every body
// field but the key as sent (provider and model before the project's
// default fills them, the title before it is trimmed), the harness with its
// default applied, and its attachments (atts, as for messageDigest).
func createDigest(by, harness string, in *CreateConversationInput, atts ...hashAttachment) []byte {
	b := in.Body
	d := newRequestDigest("create")
	d.field("created_by", by)
	d.field("message", b.Message)
	d.field("harness", harness)
	d.field("provider_id", b.ProviderID)
	// Only when sent (IMM-2958), so a key stored before the field existed
	// still matches its repeat.
	if b.SubscriptionID != "" {
		d.field("subscription_id", strings.ToLower(strings.TrimSpace(b.SubscriptionID)))
	}
	d.field("model", b.Model)
	d.field("title", b.Title)
	d.flag("single_reply", b.SingleReply)
	d.flag("unattended", b.Unattended)
	d.field("output_schema", canonicalSchema(b.OutputSchema))
	d.temperature(b.Temperature)
	d.attachments(atts)
	// Only when sent (IMM-2483), so a key stored before the field existed
	// still matches its repeat.
	if b.ImageID != "" {
		d.field("image_id", b.ImageID)
	}
	// Likewise (IMM-2928).
	if b.PermissionMode != "" {
		d.field("permission_mode", b.PermissionMode)
	}
	// Likewise (IMM-3057).
	if b.Goal != nil {
		d.field("goal_objective", b.Goal.Objective)
		d.field("goal_criteria", b.Goal.Criteria)
	}
	return d.sum()
}

// replayTimes are how often, and for how long at most, a create's repeat
// waits for another server to store the create's first message before it
// answers 409 (fields of SessionAPI so a test can shorten them).
const (
	defaultReplayPoll = 50 * time.Millisecond
	defaultReplayWait = 10 * time.Second
)

func (a *SessionAPI) replayTimes() (poll, wait time.Duration) {
	poll, wait = defaultReplayPoll, defaultReplayWait
	if a.replayPoll > 0 {
		poll = a.replayPoll
	}
	if a.replayWait > 0 {
		wait = a.replayWait
	}
	return poll, wait
}

// pause waits d, or until ctx ends (a 503).
func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return huma.Error503ServiceUnavailable("the request ended while it waited; try again")
	}
}

// maskQueued is a stored message as detail answers it: queued only while
// its session can still send it.
func maskQueued(row sqlc.Session, m sqlc.SessionMessage) ConversationMessage {
	cm := sessionMessageFromRow(m)
	cm.Queued = cm.Queued && (sessionResumable(row.Status) || sessionInFlightStatus(row.Status))
	return cm
}

// replayMessage is the answer to a follow-up whose key session row
// already holds: nil, nil when it holds none, a 422 when the key was sent
// with another request. The run in flight here answers from memory;
// otherwise the stored message does. A key it holds none of may still be
// stored on a message past retention, which is cleared so the new
// message's insert can take it.
func (a *SessionAPI) replayMessage(ctx context.Context, row sqlc.Session, k keyedSend) (*SendConversationMessageOutput, error) {
	if r := a.runner.activeSession(uuidString(row.ID)); r != nil {
		m, found, err := r.keyedMessage(k)
		if err != nil {
			return nil, idempotencyMismatch()
		}
		if found {
			return a.messageReplayed(ctx, row, m), nil
		}
	} else {
		m, err := a.q.GetSessionMessageByIdempotencyKey(ctx, sqlc.GetSessionMessageByIdempotencyKeyParams{
			SessionID: row.ID, IdempotencyKey: pgtype.Text{String: k.key, Valid: true}, RetentionSeconds: idempotencyKeyRetention,
		})
		switch {
		case err == nil && !bytes.Equal(m.RequestHash, k.hash):
			return nil, idempotencyMismatch()
		case err == nil:
			return a.messageReplayed(ctx, row, maskQueued(row, m)), nil
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, a.internal(ctx, "read idempotency key", err)
		}
	}
	if _, err := a.q.ExpireMessageKey(ctx, sqlc.ExpireMessageKeyParams{
		SessionID: row.ID, IdempotencyKey: pgtype.Text{String: k.key, Valid: true}, RetentionSeconds: idempotencyKeyRetention,
	}); err != nil {
		return nil, a.internal(ctx, "clear expired idempotency key", err)
	}
	return nil, nil
}

// messageReplayed logs a replayed follow-up and answers with m.
func (a *SessionAPI) messageReplayed(ctx context.Context, row sqlc.Session, m ConversationMessage) *SendConversationMessageOutput {
	a.log.Info("session message replayed",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.Int("n", m.N))
	out := &SendConversationMessageOutput{}
	out.Body.Message = m
	out.Body.Replayed = true
	return out
}

// keyedMessage is the message this launch holds under k's key, as now:
// one it accepted, or one stored before it launched. err is
// errIdempotencyMismatch when the key was sent with another request. A key
// past retention is ignored.
func (r *sessionRun) keyedMessage(k keyedSend) (ConversationMessage, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.keyedMessageLocked(k)
}

func (r *sessionRun) keyedMessageLocked(k keyedSend) (ConversationMessage, bool, error) {
	now := r.c.now()
	for i := range r.prompts {
		p := &r.prompts[i]
		if p.key == "" || p.key != k.key || !keyLive(p.sentAt, now) {
			continue
		}
		if !bytes.Equal(p.hash, k.hash) {
			return ConversationMessage{}, true, errIdempotencyMismatch
		}
		return sessionMessageFromPrompt(p.api()), true, nil
	}
	if pk, ok := r.priorKeys[k.key]; ok && keyLive(pk.sentAt, now) {
		if !bytes.Equal(pk.hash, k.hash) {
			return ConversationMessage{}, true, errIdempotencyMismatch
		}
		return pk.message, true, nil
	}
	return ConversationMessage{}, false, nil
}

// priorKey is a keyed message stored before this launch, which a repeat
// of it is answered with.
type priorKey struct {
	hash    []byte
	sentAt  time.Time
	message ConversationMessage
}

// storedKeyed is the message of ms (a session's stored messages) with
// k's key, kept: found false when there is none, err errIdempotencyMismatch
// when its request differs.
func storedKeyed(ms []sqlc.SessionMessage, k keyedSend, now time.Time) (sqlc.SessionMessage, bool, error) {
	for _, m := range ms {
		if !m.IdempotencyKey.Valid || m.IdempotencyKey.String != k.key || !keyLive(m.SentAt.Time, now) {
			continue
		}
		if !bytes.Equal(m.RequestHash, k.hash) {
			return m, true, errIdempotencyMismatch
		}
		return m, true, nil
	}
	return sqlc.SessionMessage{}, false, nil
}

// isKeyConflict reports whether err is the unique violation of a message's
// idempotency key (session_messages_idempotency_key).
func isKeyConflict(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "session_messages_idempotency_key"
}

// replayCreate is the answer to a create whose key the creator already
// holds in project: found false when it holds none (or only one past
// retention), a 422 when the key was sent with another request. The
// session is answered as now with its first message: from the run in
// flight here, else as stored. A first message not stored yet is being
// stored by another server (within its flush window), so it is waited for;
// one the session ended without was lost with its server, and is 410
// (errIdempotencyLost) rather than sent again.
func (a *SessionAPI) replayCreate(ctx context.Context, project sqlc.Project, by, key string, digest []byte) (out *ConversationCreatedOutput, found bool, err error) {
	poll, wait := a.replayTimes()
	deadline := time.Now().Add(wait)
	for {
		row, err := a.q.GetSessionByIdempotencyKey(ctx, sqlc.GetSessionByIdempotencyKeyParams{
			ProjectID: project.ID, CreatedBy: by, IdempotencyKey: pgtype.Text{String: key, Valid: true}, RetentionSeconds: idempotencyKeyRetention,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}
		if err != nil {
			return nil, true, a.internal(ctx, "read idempotency key", err)
		}
		if !bytes.Equal(row.RequestHash, digest) {
			return nil, true, idempotencyMismatch()
		}
		id := uuidString(row.ID)
		r := a.runner.activeSession(id)
		var first *ConversationMessage
		if r != nil {
			if p := r.promptAPI(1); p.N == 1 {
				m := sessionMessageFromPrompt(p)
				first = &m
			}
		}
		if first == nil {
			ms, err := a.q.ListSessionMessages(ctx, row.ID)
			if err != nil {
				return nil, true, a.internal(ctx, "list session messages", err)
			}
			for _, m := range ms {
				if m.N == 1 {
					cm := maskQueued(row, m)
					first = &cm
					break
				}
			}
		}
		if first != nil {
			out := &ConversationCreatedOutput{}
			out.Body.Conversation = a.fromRow(row, r)
			out.Body.Message = *first
			out.Body.Replayed = true
			a.log.Info("session create replayed",
				zap.String("scope", logging.ScopeAPI), zap.String("request_id", RequestIDFromContext(ctx)),
				zap.String("project_id", uuidString(project.ID)), zap.String("session_id", id))
			return out, true, nil
		}
		if !sessionInFlightStatus(row.Status) {
			return nil, true, idempotencyLost()
		}
		if time.Now().After(deadline) {
			return nil, true, huma.Error409Conflict(errIdempotencyInProgress.Error())
		}
		if err := pause(ctx, poll); err != nil {
			return nil, true, err
		}
	}
}

// createKeyed is CreateSession with the create's key and hash on the
// row (CreateSessionWithIdempotencyKey), after clearing the key from
// a session that holds it past retention. pgx.ErrNoRows: a kept
// holder took the key first.
func (a *SessionAPI) createKeyed(ctx context.Context, p sqlc.CreateSessionParams, key string, digest []byte) (sqlc.Session, error) {
	k := pgtype.Text{String: key, Valid: true}
	if _, err := a.q.ExpireSessionKey(ctx, sqlc.ExpireSessionKeyParams{
		ProjectID: p.ProjectID, CreatedBy: p.CreatedBy, IdempotencyKey: k, RetentionSeconds: idempotencyKeyRetention,
	}); err != nil {
		return sqlc.Session{}, err
	}
	return a.q.CreateSessionWithIdempotencyKey(ctx, sqlc.CreateSessionWithIdempotencyKeyParams{
		ID: p.ID, ProjectID: p.ProjectID, CreatedBy: p.CreatedBy, Title: p.Title, HarnessKind: p.HarnessKind,
		ProviderID: p.ProviderID, ProviderName: p.ProviderName, Model: p.Model, Status: p.Status,
		SingleReply: p.SingleReply, Unattended: p.Unattended, IdempotencyKey: k, RequestHash: digest,
		ImageID: p.ImageID, ImageReference: p.ImageReference, SubscriptionID: p.SubscriptionID,
	})
}

// sweepIdempotencyKeys clears expired keys every idempotencySweepEvery
// until ctx ends. Lookups already ignore an expired key, so the sweep only
// stops old keys from being stored for ever. Each half is one UPDATE by
// age, so any number of API replicas may run it at once.
func (a *SessionAPI) sweepIdempotencyKeys(ctx context.Context) {
	t := time.NewTicker(idempotencySweepEvery)
	defer t.Stop()
	for {
		a.sweepIdempotencyKeysOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *SessionAPI) sweepIdempotencyKeysOnce(ctx context.Context) {
	sctx, cancel := context.WithTimeout(ctx, labWriteTimeout)
	defer cancel()
	for _, sweep := range []struct {
		what string
		run  func(context.Context, float64) (int64, error)
	}{{"create", a.q.ExpireSessionKeys}, {"message", a.q.ExpireMessageKeys}} {
		n, err := sweep.run(sctx, idempotencyKeyRetention)
		switch {
		case err != nil && ctx.Err() == nil:
			a.log.Warn("sessions: clear expired idempotency keys failed", zap.String("scope", logging.ScopeAPI), zap.String("keys", sweep.what), zap.Error(err))
		case n > 0:
			a.log.Info("sessions: expired idempotency keys cleared", zap.String("scope", logging.ScopeAPI), zap.String("keys", sweep.what), zap.Int64("cleared", n))
		}
	}
}
