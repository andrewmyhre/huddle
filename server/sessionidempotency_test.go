package server

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/client"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The in-memory key queries (IMM-2218). Each does under m.mu what its
// query does in one statement; the create's insert checks the partial
// unique index as Postgres does (db/idempotency_test.go races the real
// one). A session's created_at is on the fake's clock, a message's
// sent_at on the runner's (the wall clock), so each is aged against its
// own.

func (m *memConvDB) convKeyLiveLocked(c sqlc.Session, retention float64) bool {
	return c.CreatedAt.Time.After(m.clock.Add(-time.Duration(retention * float64(time.Second))))
}

func msgKeyLive(ms sqlc.SessionMessage, retention float64) bool {
	return ms.SentAt.Time.After(time.Now().Add(-time.Duration(retention * float64(time.Second))))
}

func (m *memConvDB) CreateSessionWithIdempotencyKey(_ context.Context, a sqlc.CreateSessionWithIdempotencyKeyParams) (sqlc.Session, error) {
	m.runOnCreate()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.convs {
		if c.ProjectID == a.ProjectID && c.CreatedBy == a.CreatedBy && c.IdempotencyKey.Valid && c.IdempotencyKey.String == a.IdempotencyKey.String {
			// ON CONFLICT DO NOTHING: no rows.
			return sqlc.Session{}, pgx.ErrNoRows
		}
	}
	c, err := m.createSessionLocked(sqlc.CreateSessionParams{
		ID: a.ID, ProjectID: a.ProjectID, CreatedBy: a.CreatedBy, Title: a.Title, HarnessKind: a.HarnessKind,
		ProviderID: a.ProviderID, ProviderName: a.ProviderName, Model: a.Model, Status: a.Status,
		SingleReply: a.SingleReply, Unattended: a.Unattended, ImageID: a.ImageID, ImageReference: a.ImageReference,
	})
	if err != nil {
		return c, err
	}
	c.IdempotencyKey, c.RequestHash = a.IdempotencyKey, a.RequestHash
	m.convs[a.ID] = c
	return c, nil
}

func (m *memConvDB) GetSessionByIdempotencyKey(_ context.Context, a sqlc.GetSessionByIdempotencyKeyParams) (sqlc.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.convs {
		if c.ProjectID == a.ProjectID && c.CreatedBy == a.CreatedBy && c.IdempotencyKey == a.IdempotencyKey && m.convKeyLiveLocked(c, a.RetentionSeconds) {
			return c, nil
		}
	}
	return sqlc.Session{}, pgx.ErrNoRows
}

func (m *memConvDB) ExpireSessionKey(_ context.Context, a sqlc.ExpireSessionKeyParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for id, c := range m.convs {
		if c.ProjectID == a.ProjectID && c.CreatedBy == a.CreatedBy && c.IdempotencyKey == a.IdempotencyKey && !m.convKeyLiveLocked(c, a.RetentionSeconds) {
			c.IdempotencyKey, c.RequestHash = pgtype.Text{}, nil
			m.convs[id] = c
			n++
		}
	}
	return n, nil
}

func (m *memConvDB) ClearSessionKey(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[id]
	if !ok {
		return 0, nil
	}
	c.IdempotencyKey, c.RequestHash = pgtype.Text{}, nil
	m.convs[id] = c
	return 1, nil
}

func (m *memConvDB) GetSessionMessageByIdempotencyKey(_ context.Context, a sqlc.GetSessionMessageByIdempotencyKeyParams) (sqlc.SessionMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ms := range m.messages[a.SessionID] {
		if ms.IdempotencyKey == a.IdempotencyKey && msgKeyLive(ms, a.RetentionSeconds) {
			return ms, nil
		}
	}
	return sqlc.SessionMessage{}, pgx.ErrNoRows
}

func (m *memConvDB) ExpireMessageKey(_ context.Context, a sqlc.ExpireMessageKeyParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	ms := m.messages[a.SessionID]
	for i := range ms {
		if ms[i].IdempotencyKey == a.IdempotencyKey && !msgKeyLive(ms[i], a.RetentionSeconds) {
			ms[i].IdempotencyKey, ms[i].RequestHash = pgtype.Text{}, nil
			n++
		}
	}
	return n, nil
}

func (m *memConvDB) ExpireSessionKeys(_ context.Context, retention float64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for id, c := range m.convs {
		if c.IdempotencyKey.Valid && !m.convKeyLiveLocked(c, retention) {
			c.IdempotencyKey, c.RequestHash = pgtype.Text{}, nil
			m.convs[id] = c
			n++
		}
	}
	return n, nil
}

func (m *memConvDB) ExpireMessageKeys(_ context.Context, retention float64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, ms := range m.messages {
		for i := range ms {
			if ms[i].IdempotencyKey.Valid && !msgKeyLive(ms[i], retention) {
				ms[i].IdempotencyKey, ms[i].RequestHash = pgtype.Text{}, nil
				n++
			}
		}
	}
	return n, nil
}

// storedKeys are the keys stored on session id's messages, by n.
func (m *memConvDB) storedKeys(id pgtype.UUID) map[int32]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[int32]string{}
	for _, ms := range m.messages[id] {
		if ms.IdempotencyKey.Valid {
			out[ms.N] = ms.IdempotencyKey.String
		}
	}
	return out
}

// ageKeys moves every stored key's create or send time back past
// retention, as if a week had gone by.
func (m *memConvDB) ageKeys() {
	m.mu.Lock()
	defer m.mu.Unlock()
	back := idempotencyRetention + time.Hour
	for id, c := range m.convs {
		c.CreatedAt.Time = c.CreatedAt.Time.Add(-back)
		m.convs[id] = c
	}
	for _, ms := range m.messages {
		for i := range ms {
			ms[i].SentAt.Time = ms[i].SentAt.Time.Add(-back)
		}
	}
}

func (m *memConvDB) convCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.convs)
}

// keyedCreate is a create body with an idempotency key; extra fields are
// merged in.
func (rig *convAPIRig) keyedCreate(t *testing.T, key, message string, extra map[string]any) *http.Response {
	t.Helper()
	body := map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": message, "title": "First"}
	if key != "" {
		body["idempotency_key"] = key
	}
	for k, v := range extra {
		body[k] = v
	}
	b, _ := json.Marshal(body)
	return rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(b)).Result()
}

type createAnswer struct {
	code int
	body string
	out  ConversationCreatedOutput
}

func readCreate(t *testing.T, resp *http.Response) createAnswer {
	t.Helper()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	a := createAnswer{code: resp.StatusCode, body: buf.String()}
	if a.code == http.StatusCreated {
		if err := json.Unmarshal(buf.Bytes(), &a.out.Body); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

// keyedSend sends a follow-up with an idempotency key.
func (rig *convAPIRig) keyedSend(t *testing.T, id, key, message string) (int, SendConversationMessageOutput, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"message": message, "idempotency_key": key})
	rec := rig.do(t, http.MethodPost, convPath(ConversationMessagesPath, rig.project, id), string(b))
	var out SendConversationMessageOutput
	if rec.Code == http.StatusAccepted {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, out, rec.Body.String()
}

// TestIdempotentCreate: two creates with one key are one session and
// one launch, the second answering the first's session id and prompt
// id with replayed true, and the message as it is now (its turn completed
// by then, so its reply), not as first accepted.
func TestIdempotentCreate(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	first := readCreate(t, rig.keyedCreate(t, "acme-app:task-1:step-2", "hello", nil))
	if first.code != http.StatusCreated || first.out.Body.Replayed {
		t.Fatalf("first create = %d replayed %v: %s", first.code, first.out.Body.Replayed, first.body)
	}
	c := first.out.Body.Conversation
	if strings.Contains(first.body, `"replayed"`) {
		t.Errorf("a first create's body carries replayed: %s", first.body)
	}
	rig.waitTurns(t, c.ID, 1)
	again := readCreate(t, rig.keyedCreate(t, "acme-app:task-1:step-2", "hello", nil))
	if again.code != http.StatusCreated || !again.out.Body.Replayed {
		t.Fatalf("repeat = %d replayed %v: %s", again.code, again.out.Body.Replayed, again.body)
	}
	if got := again.out.Body.Conversation.ID; got != c.ID {
		t.Errorf("repeat session = %s, want %s", got, c.ID)
	}
	m := again.out.Body.Message
	if m.PromptID != first.out.Body.Message.PromptID || m.N != 1 || m.CompletedAt == nil || m.Reply == "" || m.Queued {
		t.Errorf("repeat message = %+v, want the first create's, as it is now (completed with its reply)", m)
	}
	if n := rig.db.convCount(); n != 1 {
		t.Errorf("%d sessions stored, want 1", n)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d launches, want 1", n)
	}
	if ms := rig.get(t, c.ID).Body.Messages; len(ms) != 1 {
		t.Errorf("messages = %+v, want the one", ms)
	}
	// Without a key, the same body is a new session.
	if plain := readCreate(t, rig.keyedCreate(t, "", "hello", nil)); plain.code != http.StatusCreated || plain.out.Body.Conversation.ID == c.ID {
		t.Errorf("unkeyed create = %d %s, want a new session", plain.code, plain.out.Body.Conversation.ID)
	}
	// The same key in another project is that project's own.
	b, _ := json.Marshal(map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "hello", "title": "First", "idempotency_key": "acme-app:task-1:step-2"})
	rig.authz.set(grantsIn(rig.other, convCreate, convRead, msgCreate, msgRead))
	if rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.other, ""), string(b)); rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), c.ID) {
		t.Errorf("the key in another project = %d %s, want a new session", rec.Code, rec.Body)
	}
}

// TestIdempotentCreateAfterRefusal: a repeat answers its create even when
// the same create would now be refused (here, the provider is gone).
func TestIdempotentCreateAfterRefusal(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	first := readCreate(t, rig.keyedCreate(t, "k", "hello", nil))
	if first.code != http.StatusCreated {
		t.Fatalf("first = %d %s", first.code, first.body)
	}
	rig.api.plan = func(context.Context, pgtype.UUID, LabConfig) (labPlan, error) { return labPlan{}, errNoSuchProvider() }
	if plain := readCreate(t, rig.keyedCreate(t, "", "hello", nil)); plain.code != http.StatusUnprocessableEntity {
		t.Fatalf("an unkeyed create now = %d, want 422 (the control)", plain.code)
	}
	again := readCreate(t, rig.keyedCreate(t, "k", "hello", nil))
	if again.code != http.StatusCreated || !again.out.Body.Replayed || again.out.Body.Conversation.ID != first.out.Body.Conversation.ID {
		t.Errorf("repeat = %d %s, want the first create replayed", again.code, again.body)
	}
}

// TestIdempotentCreateMismatch: the key reused with any other field is
// 422 naming body.idempotency_key, and starts nothing.
func TestIdempotentCreateMismatch(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	if a := readCreate(t, rig.keyedCreate(t, "k1", "hello", nil)); a.code != http.StatusCreated {
		t.Fatalf("first = %d: %s", a.code, a.body)
	}
	for name, change := range map[string]struct {
		message string
		extra   map[string]any
	}{
		"message":       {"hello!", nil},
		"title":         {"hello", map[string]any{"title": "Second"}},
		"model":         {"hello", map[string]any{"model": "claude-other"}},
		"single_reply":  {"hello", map[string]any{"single_reply": true}},
		"unattended":    {"hello", map[string]any{"unattended": true}},
		"output_schema": {"hello", map[string]any{"output_schema": json.RawMessage(`{"type":"object"}`)}},
		// Looked up before the temperature check: an Anthropic provider
		// refuses any temperature, so a 422 at body.idempotency_key here
		// is the replay lookup answering first.
		"temperature": {"hello", map[string]any{"temperature": 0.5}},
	} {
		a := readCreate(t, rig.keyedCreate(t, "k1", change.message, change.extra))
		if a.code != http.StatusUnprocessableEntity || !strings.Contains(a.body, "body.idempotency_key") || !strings.Contains(a.body, "different request") {
			t.Errorf("%s changed = %d %s, want 422 at body.idempotency_key", name, a.code, a.body)
		}
	}
	if n := rig.db.convCount(); n != 1 {
		t.Errorf("%d sessions, want 1", n)
	}
}

// TestIdempotentCreateConcurrent: creates racing with one key are one
// session, and every one answers its id and prompt id.
func TestIdempotentCreateConcurrent(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	const n = 8
	answers := make([]createAnswer, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			answers[i] = readCreate(t, rig.keyedCreate(t, "race", "hello", nil))
		}()
	}
	close(start)
	wg.Wait()
	replayed := 0
	for i, a := range answers {
		if a.code != http.StatusCreated {
			t.Fatalf("create %d = %d: %s", i, a.code, a.body)
		}
		if a.out.Body.Conversation.ID != answers[0].out.Body.Conversation.ID || a.out.Body.Message.PromptID != answers[0].out.Body.Message.PromptID {
			t.Errorf("create %d answered %s %s, create 0 %s %s", i, a.out.Body.Conversation.ID, a.out.Body.Message.PromptID,
				answers[0].out.Body.Conversation.ID, answers[0].out.Body.Message.PromptID)
		}
		if a.out.Body.Replayed {
			replayed++
		}
	}
	if replayed != n-1 {
		t.Errorf("%d answers replayed, want %d", replayed, n-1)
	}
	if c := rig.db.convCount(); c != 1 {
		t.Errorf("%d sessions, want 1", c)
	}
	waitUntil(t, "launch", func() bool { return len(rig.launcher.all()) == 1 })
	time.Sleep(20 * time.Millisecond)
	if l := len(rig.launcher.all()); l != 1 {
		t.Errorf("%d launches, want 1", l)
	}
}

// TestIdempotentCreateLosesRace: a create that found no key, then lost
// the insert to another create with the key (on another server, say),
// answers that create's session rather than an error.
func TestIdempotentCreateLosesRace(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	project := mustUUID(t, rig.project)
	winner := mustUUID(t, "77777777-7777-4777-8777-777777777777")
	rig.db.onCreate = func() {
		ctx := context.Background()
		if _, err := rig.db.CreateSessionWithIdempotencyKey(ctx, sqlc.CreateSessionWithIdempotencyKeyParams{
			ID: winner, ProjectID: project, CreatedBy: testSub, Title: "First", HarnessKind: LabHarnessClaude, ProviderID: mustUUID(t, rig.provider),
			ProviderName: "Claude", Model: "claude-test", Status: SessionRunning,
			IdempotencyKey: pgtype.Text{String: "race", Valid: true},
			RequestHash:    createDigest(testSub, LabHarnessClaude, createInput(rig, "race", "hello")),
		}); err != nil {
			t.Error(err)
		}
		if _, err := rig.db.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
			SessionID: winner, Generation: 1, N: 1, PromptID: "conv-77777777-7777-4777-8777-777777777777-1",
			Prompt: "hello", CreatedBy: testSub,
		}); err != nil {
			t.Error(err)
		}
	}
	a := readCreate(t, rig.keyedCreate(t, "race", "hello", nil))
	if a.code != http.StatusCreated || !a.out.Body.Replayed || a.out.Body.Conversation.ID != "77777777-7777-4777-8777-777777777777" {
		t.Errorf("the losing create = %d %s, want the winner's session replayed", a.code, a.body)
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Errorf("%d launches, want none: the loser launched", n)
	}
}

// TestIdempotentMessage: two follow-ups with one key are one message and
// one prompt to the harness; a racing burst of them too; another body is
// 422; the key is the session's, so another session may use it.
func TestIdempotentMessage(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	code, first, body := rig.keyedSend(t, c.ID, "k", "again")
	if code != http.StatusAccepted || first.Body.Replayed || first.Body.Message.N != 2 {
		t.Fatalf("first send = %d %s", code, body)
	}
	rig.waitTurns(t, c.ID, 2)
	code, again, body := rig.keyedSend(t, c.ID, "k", "again")
	if code != http.StatusAccepted || !again.Body.Replayed {
		t.Fatalf("repeat = %d %s", code, body)
	}
	if m := again.Body.Message; m.N != 2 || m.PromptID != first.Body.Message.PromptID || m.CompletedAt == nil || m.Queued {
		t.Errorf("repeat message = %+v, want message 2 as it is now", m)
	}
	if code, _, body := rig.keyedSend(t, c.ID, "k", "something else"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "body.idempotency_key") {
		t.Errorf("another body with the key = %d %s, want 422", code, body)
	}

	// A burst racing with one key.
	const n = 8
	type answer struct {
		code int
		out  SendConversationMessageOutput
	}
	answers := make([]answer, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			code, out, _ := rig.keyedSend(t, c.ID, "burst", "third")
			answers[i] = answer{code, out}
		}()
	}
	close(start)
	wg.Wait()
	for i, a := range answers {
		if a.code != http.StatusAccepted || a.out.Body.Message.N != 3 || a.out.Body.Message.PromptID != "conv-"+c.ID+"-3" {
			t.Errorf("burst send %d = %d %+v, want message 3", i, a.code, a.out.Body.Message)
		}
	}
	out := rig.waitTurns(t, c.ID, 3)
	if len(out.Body.Messages) != 3 {
		t.Errorf("messages = %d, want 3", len(out.Body.Messages))
	}
	if ps := rig.launcher.all()[0].promptList(); len(ps) != 3 {
		t.Errorf("harness prompts = %v, want 3", ps)
	}

	other := rig.create(t, "elsewhere")
	rig.waitTurns(t, other.ID, 1)
	if code, out, body := rig.keyedSend(t, other.ID, "k", "again"); code != http.StatusAccepted || out.Body.Replayed {
		t.Errorf("the key in another session = %d %s, want a new message", code, body)
	}
}

// TestIdempotentReplayAfterEnd: once the session is stopped, a repeat
// of its create and of a follow-up answer the originals, not the 409 an
// ended session gives a new message.
func TestIdempotentReplayAfterEnd(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	a := readCreate(t, rig.keyedCreate(t, "c", "hello", nil))
	if a.code != http.StatusCreated {
		t.Fatalf("create = %d %s", a.code, a.body)
	}
	id := a.out.Body.Conversation.ID
	rig.waitTurns(t, id, 1)
	if code, _, body := rig.keyedSend(t, id, "m", "again"); code != http.StatusAccepted {
		t.Fatalf("send = %d %s", code, body)
	}
	rig.waitTurns(t, id, 2)
	if rec := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, id), ""); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.send(t, id, "new"); rec.Code != http.StatusConflict {
		t.Fatalf("a new message after stop = %d, want 409 (the control)", rec.Code)
	}
	code, out, body := rig.keyedSend(t, id, "m", "again")
	if code != http.StatusAccepted || !out.Body.Replayed || out.Body.Message.N != 2 {
		t.Errorf("repeat after stop = %d %s, want message 2 replayed", code, body)
	}
	if code, _, body := rig.keyedSend(t, id, "m", "not again"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "body.idempotency_key") {
		t.Errorf("the key with another request after stop = %d %s, want 422 (from the stored message)", code, body)
	}
	again := readCreate(t, rig.keyedCreate(t, "c", "hello", nil))
	if again.code != http.StatusCreated || !again.out.Body.Replayed || again.out.Body.Conversation.Status != SessionStopped {
		t.Errorf("create repeat after stop = %d %s, want the stopped session replayed", again.code, again.body)
	}
	// A key whose first send was refused is not kept.
	if code, _, _ := rig.keyedSend(t, id, "late", "new"); code != http.StatusConflict {
		t.Errorf("a new keyed message after stop = %d, want 409", code)
	}
	for n, k := range rig.db.storedKeys(mustUUID(t, id)) {
		if k == "late" {
			t.Errorf("a refused send stored its key on message %d", n)
		}
	}
}

// TestIdempotentSingleReply: a repeat of a single-reply create once it has
// stopped answers it with its reply, not the single-reply 409.
func TestIdempotentSingleReply(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	a := readCreate(t, rig.keyedCreate(t, "once", "what is it?", map[string]any{"single_reply": true}))
	if a.code != http.StatusCreated {
		t.Fatalf("create = %d %s", a.code, a.body)
	}
	id := a.out.Body.Conversation.ID
	waitUntil(t, "stopped", func() bool { return rig.get(t, id).Body.Conversation.Status == SessionStopped })
	if rec := rig.send(t, id, "more"); rec.Code != http.StatusConflict {
		t.Fatalf("follow-up = %d, want the single-reply 409 (the control)", rec.Code)
	}
	again := readCreate(t, rig.keyedCreate(t, "once", "what is it?", map[string]any{"single_reply": true}))
	if again.code != http.StatusCreated || !again.out.Body.Replayed || again.out.Body.Message.Reply == "" ||
		again.out.Body.Message.PromptID != a.out.Body.Message.PromptID || !again.out.Body.Conversation.SingleReply {
		t.Errorf("repeat = %d %s, want the original with its reply", again.code, again.body)
	}
}

// TestIdempotentUnattended: an unattended create's repeat answers it; the
// same key without unattended is another request.
func TestIdempotentUnattended(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	a := readCreate(t, rig.keyedCreate(t, "u", "summarise", map[string]any{"unattended": true}))
	if a.code != http.StatusCreated {
		t.Fatalf("create = %d %s", a.code, a.body)
	}
	again := readCreate(t, rig.keyedCreate(t, "u", "summarise", map[string]any{"unattended": true}))
	if again.code != http.StatusCreated || !again.out.Body.Replayed || !again.out.Body.Conversation.Unattended ||
		again.out.Body.Conversation.ID != a.out.Body.Conversation.ID {
		t.Errorf("repeat = %d %s", again.code, again.body)
	}
	if off := readCreate(t, rig.keyedCreate(t, "u", "summarise", nil)); off.code != http.StatusUnprocessableEntity {
		t.Errorf("without unattended = %d %s, want 422", off.code, off.body)
	}
}

// createInput is the CreateConversationInput keyedCreate sends.
func createInput(rig *convAPIRig, key, message string) *CreateConversationInput {
	in := &CreateConversationInput{}
	in.Body.ProviderID, in.Body.Model, in.Body.Message, in.Body.Title, in.Body.IdempotencyKey = rig.provider, "claude-test", message, "First", key
	return in
}

// actorCtx is a request context signed in as the test user, for calling
// the API's methods directly.
func actorCtx() context.Context {
	return noteRequestSession(context.Background(), &Session{UserID: testSub})
}

// sendInput is a keyed follow-up's input.
func (rig *convAPIRig) sendInput(id, key, message string) *SendConversationMessageInput {
	in := &SendConversationMessageInput{ProjectID: rig.project, SessionID: id}
	in.Body.Message, in.Body.IdempotencyKey = message, key
	return in
}

// secondServer is another API replica on the rig's database and cluster
// (its launcher lists the rig's harnesses), as a second pod.
func (rig *convAPIRig) secondServer(t *testing.T) *SessionAPI {
	t.Helper()
	b := &SessionAPI{q: rig.db, runner: newSessionRunner(rig.db, zap.NewNop()), log: zap.NewNop(), plan: rig.api.plan}
	b.runner.flushEvery = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	if err := b.Start(ctx, rig.launcher); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); b.Wait() })
	return b
}

// statusOf is the HTTP status of a huma error, 0 for nil.
func statusOf(err error) int {
	var se huma.StatusError
	if errors.As(err, &se) {
		return se.GetStatus()
	}
	if err != nil {
		return -1
	}
	return 0
}

// TestIdempotentCreateFirstMessagePending: a create's repeat that finds
// the session still running without its first message (another
// server has not stored it yet) waits, answers 409 when it is not stored
// in time and replays it once it is. A session that ended without it
// is 410 lost for as long as the key is kept: never a second create.
func TestIdempotentCreateFirstMessagePending(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	rig.api.replayPoll, rig.api.replayWait = 5*time.Millisecond, 100*time.Millisecond
	project := mustUUID(t, rig.project)
	insert := func(id pgtype.UUID, key string) {
		t.Helper()
		if _, err := rig.db.CreateSessionWithIdempotencyKey(context.Background(), sqlc.CreateSessionWithIdempotencyKeyParams{
			ID: id, ProjectID: project, CreatedBy: testSub, Title: "First", HarnessKind: LabHarnessClaude, ProviderID: mustUUID(t, rig.provider),
			ProviderName: "Claude", Model: "claude-test", Status: SessionRunning,
			IdempotencyKey: pgtype.Text{String: key, Valid: true}, RequestHash: createDigest(testSub, LabHarnessClaude, createInput(rig, key, "hello")),
		}); err != nil {
			t.Fatal(err)
		}
	}
	pending := mustUUID(t, "22222222-2222-4222-8222-222222222222")
	insert(pending, "late")
	if a := readCreate(t, rig.keyedCreate(t, "late", "hello", nil)); a.code != http.StatusConflict || !strings.Contains(a.body, "still being processed") {
		t.Errorf("repeat before the first message is stored = %d %s, want 409", a.code, a.body)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		_, _ = rig.db.InsertSessionMessage(context.Background(), sqlc.InsertSessionMessageParams{
			SessionID: pending, Generation: 1, N: 1, PromptID: "conv-22222222-2222-4222-8222-222222222222-1", Prompt: "hello", CreatedBy: testSub,
		})
	}()
	if a := readCreate(t, rig.keyedCreate(t, "late", "hello", nil)); a.code != http.StatusCreated || !a.out.Body.Replayed || a.out.Body.Message.N != 1 {
		t.Errorf("repeat once it is stored = %d %s, want message 1 replayed", a.code, a.body)
	}

	lost := mustUUID(t, "33333333-3333-4333-8333-333333333333")
	insert(lost, "lost")
	rig.db.mu.Lock()
	c := rig.db.convs[lost]
	c.Status = SessionInterrupted
	rig.db.convs[lost] = c
	rig.db.mu.Unlock()
	before := rig.db.convCount()
	for range 2 {
		if a := readCreate(t, rig.keyedCreate(t, "lost", "hello", nil)); a.code != http.StatusGone || !strings.Contains(a.body, "never stored its first message") ||
			!strings.Contains(a.body, `"message":"idempotency_key_lost","location":"body.idempotency_key"`) {
			t.Errorf("repeat of a create that lost its first message = %d %s, want 410 with idempotency_key_lost", a.code, a.body)
		}
	}
	if n := rig.db.convCount(); n != before || len(rig.launcher.all()) != 0 {
		t.Errorf("%d sessions (want %d), %d launches (want 0): the lost create was sent again", n, before, len(rig.launcher.all()))
	}
}

// TestIdempotentExpiredKeys: a key past retention neither replays nor
// 422s, for a create (the same request and another) and a follow-up; the
// new send takes the key over; the sweep clears every expired key.
func TestIdempotentExpiredKeys(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	first := readCreate(t, rig.keyedCreate(t, "k", "hello", nil))
	if first.code != http.StatusCreated {
		t.Fatalf("first = %d %s", first.code, first.body)
	}
	id := first.out.Body.Conversation.ID
	rig.waitTurns(t, id, 1)
	if code, _, body := rig.keyedSend(t, id, "m", "again"); code != http.StatusAccepted {
		t.Fatalf("send = %d %s", code, body)
	}
	rig.waitTurns(t, id, 2)
	rig.endIdle(t, id, 1)
	rig.db.ageKeys()

	same := readCreate(t, rig.keyedCreate(t, "k", "hello", nil))
	if same.code != http.StatusCreated || same.out.Body.Replayed || same.out.Body.Conversation.ID == id {
		t.Errorf("expired key, same request = %d replayed %v: %.300s; want a new session", same.code, same.out.Body.Replayed, same.body)
	}
	rig.db.ageKeys()
	other := readCreate(t, rig.keyedCreate(t, "k", "a different message", nil))
	if other.code != http.StatusCreated || other.out.Body.Replayed {
		t.Errorf("expired key, another request = %d replayed %v: %.300s; want a new session", other.code, other.out.Body.Replayed, other.body)
	}
	if again := readCreate(t, rig.keyedCreate(t, "k", "a different message", nil)); !again.out.Body.Replayed || again.out.Body.Conversation.ID != other.out.Body.Conversation.ID {
		t.Errorf("the new create's own repeat = %d %s, want it replayed", again.code, again.body)
	}

	code, out, body := rig.keyedSend(t, id, "m", "something new")
	if code != http.StatusAccepted || out.Body.Replayed || out.Body.Message.N != 3 {
		t.Errorf("expired follow-up key, another request = %d %s, want message 3 sent", code, body)
	}
	rig.waitTurns(t, id, 3)
	waitUntil(t, "message 3 stored with the key", func() bool { return rig.db.storedKeys(mustUUID(t, id))[3] == "m" })
	if got := rig.db.storedKeys(mustUUID(t, id)); len(got) != 1 {
		t.Errorf("stored keys = %v, want m on message 3 only", got)
	}

	rig.db.ageKeys()
	rig.api.sweepIdempotencyKeysOnce(context.Background())
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	for _, c := range rig.db.convs {
		if c.IdempotencyKey.Valid || c.RequestHash != nil {
			t.Errorf("session %s kept key %q after the sweep", uuidString(c.ID), c.IdempotencyKey.String)
		}
	}
	for _, ms := range rig.db.messages {
		for _, m := range ms {
			if m.IdempotencyKey.Valid || m.RequestHash != nil {
				t.Errorf("message %d kept key %q after the sweep", m.N, m.IdempotencyKey.String)
			}
		}
	}
}

// TestIdempotentFlushWindowSecondServer is the review's cross-server hole:
// a follow-up accepted on server A, its message not yet stored (A's flush
// is held) while the session's stored status is idle, repeated on
// server B. B must neither send it nor take a claim that could fence A
// out: it answers 409 without claiming, A's message is stored with its
// key, and repeats on either server then replay it. One turn is sent.
func TestIdempotentFlushWindowSecondServer(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	b := rig.secondServer(t)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	conv := mustUUID(t, c.ID)
	waitUntil(t, "stored idle", func() bool {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		return rig.db.convs[conv].Status == SessionIdle
	})
	release, held := make(chan struct{}), make(chan struct{}, 1)
	rig.db.mu.Lock()
	rig.db.insertGate = func(a sqlc.InsertSessionMessageParams) {
		if a.IdempotencyKey.String == "fw" {
			held <- struct{}{}
			<-release
		}
	}
	rig.db.mu.Unlock()
	code, first, body := rig.keyedSend(t, c.ID, "fw", "again")
	if code != http.StatusAccepted || first.Body.Message.N != 2 {
		t.Fatalf("send on A = %d %s", code, body)
	}
	<-held
	claims := func() int { rig.db.mu.Lock(); defer rig.db.mu.Unlock(); return rig.db.claims }
	before := claims()
	_, err := b.SendMessage(actorCtx(), rig.sendInput(c.ID, "fw", "again"))
	if statusOf(err) != http.StatusConflict || !strings.Contains(err.Error(), "still running") {
		t.Errorf("repeat on B in A's flush window = %v, want 409 (a harness still running)", err)
	}
	if n := claims() - before; n != 0 {
		t.Errorf("B took %d claims; a claim during A's flush can fence A's write out", n)
	}
	close(release)
	rig.waitTurns(t, c.ID, 2)
	waitUntil(t, "message 2 stored with its key", func() bool { return rig.db.storedKeys(conv)[2] == "fw" })
	out, err := b.SendMessage(actorCtx(), rig.sendInput(c.ID, "fw", "again"))
	if err != nil || !out.Body.Replayed || out.Body.Message.PromptID != first.Body.Message.PromptID {
		t.Errorf("repeat on B once stored = %+v, %v; want message 2 replayed", out, err)
	}
	if code, out, body := rig.keyedSend(t, c.ID, "fw", "again"); code != http.StatusAccepted || !out.Body.Replayed {
		t.Errorf("repeat on A = %d %s, want replayed", code, body)
	}
	if ps := rig.launcher.all()[0].promptList(); len(ps) != 2 || len(rig.launcher.all()) != 1 {
		t.Errorf("harness prompts %v over %d launches, want 2 over 1", ps, len(rig.launcher.all()))
	}
}

// TestIdempotentCancelledAfterAccept: a request whose context ends after
// the run accepted its message answers 503, and its retry with the key
// replays the accepted message rather than sending it again.
func TestIdempotentCancelledAfterAccept(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	ctx, cancel := context.WithCancel(actorCtx())
	// The hook holds the run's answer until the request has given up on
	// its cancelled context, so the 503 is not a race with the answer.
	returned := make(chan struct{})
	rig.api.runner.acceptHook = func() {
		cancel()
		<-returned
	}
	var err error
	go func() {
		defer close(returned)
		_, err = rig.api.SendMessage(ctx, rig.sendInput(c.ID, "x", "again"))
	}()
	<-returned
	rig.api.runner.acceptHook = nil
	if statusOf(err) != http.StatusServiceUnavailable {
		t.Fatalf("send whose request ended after the accept = %v, want 503", err)
	}
	code, out, body := rig.keyedSend(t, c.ID, "x", "again")
	if code != http.StatusAccepted || !out.Body.Replayed || out.Body.Message.N != 2 {
		t.Errorf("retry = %d %s, want message 2 replayed", code, body)
	}
	rig.waitTurns(t, c.ID, 2)
	if ps := rig.launcher.all()[0].promptList(); len(ps) != 2 {
		t.Errorf("harness prompts = %v, want 2", ps)
	}
}

// TestIdempotentSlowOriginal: a repeat that arrives while the original's
// request has still not been answered (held after the accept for as long
// as the test likes: there is no timeout after which a repeat takes over)
// replays the accepted message at once. One message, one prompt.
func TestIdempotentSlowOriginal(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	release, held := make(chan struct{}), make(chan struct{})
	var once sync.Once
	rig.api.runner.acceptHook = func() {
		once.Do(func() { close(held); <-release })
	}
	defer once.Do(func() {})
	type answer struct {
		code int
		out  SendConversationMessageOutput
	}
	orig := make(chan answer, 1)
	go func() { code, out, _ := rig.keyedSend(t, c.ID, "slow", "again"); orig <- answer{code, out} }()
	<-held
	code, rep, body := rig.keyedSend(t, c.ID, "slow", "again")
	select {
	case o := <-orig:
		t.Errorf("the original answered while held: %d %+v", o.code, o.out)
	default:
	}
	close(release)
	o := <-orig
	if o.code != http.StatusAccepted || o.out.Body.Replayed || code != http.StatusAccepted || !rep.Body.Replayed ||
		rep.Body.Message.PromptID != o.out.Body.Message.PromptID {
		t.Errorf("original %d %+v, repeat %d %s; want the repeat to replay the original", o.code, o.out.Body, code, body)
	}
	rig.waitTurns(t, c.ID, 2)
	if ps := rig.launcher.all()[0].promptList(); len(ps) != 2 {
		t.Errorf("harness prompts = %v, want 2", ps)
	}
}

// TestIdempotentOtherCaller: a create's key is the creator's, so another
// caller (a project token) with the same key and body gets a session of
// its own, never the first caller's. (A follow-up's sender is in its hash,
// TestRequestDigests, so another caller reusing a follow-up key is 422.)
func TestIdempotentOtherCaller(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	mine := readCreate(t, rig.keyedCreate(t, "shared", "hello", nil))
	if mine.code != http.StatusCreated {
		t.Fatalf("create = %d %s", mine.code, mine.body)
	}
	rig.waitTurns(t, mine.out.Body.Conversation.ID, 1)
	auth := "Bearer " + rig.mint(t, rig.project, "pipeline")
	b, _ := json.Marshal(map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "hello", "title": "First", "idempotency_key": "shared"})
	rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(b))
	var theirs ConversationCreatedOutput
	if rec.Code != http.StatusCreated {
		t.Fatalf("the token's create = %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &theirs.Body); err != nil {
		t.Fatal(err)
	}
	if theirs.Body.Replayed || theirs.Body.Conversation.ID == mine.out.Body.Conversation.ID {
		t.Errorf("another caller's create with the key = %s replayed %v, want its own session", theirs.Body.Conversation.ID, theirs.Body.Replayed)
	}
}

// TestIdempotentKeyBackstop: should the single-acceptor guarantee ever
// break and a key reach the store twice, the unique index refuses the
// second insert and the accepted message is stored without its key rather
// than lost, logged as an error.
func TestIdempotentKeyBackstop(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	conv := mustUUID(t, c.ID)
	rig.db.mu.Lock()
	gen := rig.db.convs[conv].Generation
	rig.db.mu.Unlock()
	// Stored behind the run's back, so neither it nor the lookup before it
	// knows of it: what a second acceptor would leave.
	if _, err := rig.db.InsertSessionMessage(context.Background(), sqlc.InsertSessionMessageParams{
		SessionID: conv, Generation: gen, N: 90, PromptID: "conv-x-90", Prompt: "again", CreatedBy: testSub,
		SentAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, IdempotencyKey: pgtype.Text{String: "dup", Valid: true},
		RequestHash: messageDigest(c.ID, testSub, "again", nil, nil, false),
	}); err != nil {
		t.Fatal(err)
	}
	r := rig.api.runner.activeSession(c.ID)
	if r == nil {
		t.Fatal("not in flight")
	}
	res, err := r.send(context.Background(), labPromptReq{text: "again", author: testSub, keyed: keyedSend{key: "dup", hash: messageDigest(c.ID, testSub, "again", nil, nil, false)}})
	if err != nil || res.err != nil || res.prompt.N != 2 {
		t.Fatalf("send = %+v, %v", res, err)
	}
	waitUntil(t, "message 2 stored", func() bool {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		for _, m := range rig.db.messages[conv] {
			if m.N == 2 {
				return !m.IdempotencyKey.Valid
			}
		}
		return false
	})
	if !strings.Contains(rig.logs.String(), "already stored on another message") {
		t.Error("the key conflict was not logged")
	}
}

// TestIdempotentResumeFindsStoredKey: a resume whose message's key was
// stored after the caller looked (by another server) answers the stored
// message, launches nothing and gives its claim back; one with another
// request is 422, also with the claim given back.
func TestIdempotentResumeFindsStoredKey(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	if code, _, body := rig.keyedSend(t, c.ID, "r", "again"); code != http.StatusAccepted {
		t.Fatalf("send = %d %s", code, body)
	}
	rig.waitTurns(t, c.ID, 2)
	rig.endIdle(t, c.ID, 1)
	conv := mustUUID(t, c.ID)
	rig.db.mu.Lock()
	row := rig.db.convs[conv]
	rig.db.mu.Unlock()
	launches := len(rig.launcher.all())
	ctx := actorCtx()
	_, replay, err := rig.api.resume(ctx, row, "again", testSub, nil, nil, false, keyedSend{key: "r", hash: messageDigest(c.ID, testSub, "again", nil, nil, false)})
	if err != nil || replay == nil || replay.N != 2 {
		t.Errorf("resume with a stored key = %+v, %v; want message 2", replay, err)
	}
	_, replay, err = rig.api.resume(ctx, row, "other", testSub, nil, nil, false, keyedSend{key: "r", hash: messageDigest(c.ID, testSub, "other", nil, nil, false)})
	if replay != nil || statusOf(err) != http.StatusUnprocessableEntity {
		t.Errorf("resume with the key and another request = %+v, %v; want 422", replay, err)
	}
	rig.db.mu.Lock()
	after := rig.db.convs[conv]
	rig.db.mu.Unlock()
	if after.Status != SessionIdle || after.Generation != row.Generation || len(rig.launcher.all()) != launches {
		t.Errorf("after = %s gen %d, %d launches; want idle gen %d, %d launches", after.Status, after.Generation, len(rig.launcher.all()), row.Generation, launches)
	}
}

// TestIdempotencyKeyChecked: a key that is empty, too long, or holds a
// space, a control character or non-ASCII is 422, and nothing is stored.
func TestIdempotencyKeyChecked(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	for _, key := range []string{"", "a b", "a\x00b", "tab\t", "é", strings.Repeat("k", 256)} {
		b, _ := json.Marshal(map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "hi", "idempotency_key": key})
		if rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(b)); rec.Code != http.StatusUnprocessableEntity ||
			!strings.Contains(rec.Body.String(), "idempotency_key") {
			t.Errorf("key %q = %d %s, want 422", key, rec.Code, rec.Body)
		}
	}
	if a := readCreate(t, rig.keyedCreate(t, strings.Repeat("k", 255), "hi", nil)); a.code != http.StatusCreated {
		t.Errorf("a 255-character key = %d %s, want 201", a.code, a.body)
	}
	if n := rig.db.convCount(); n != 1 {
		t.Errorf("%d sessions, want 1", n)
	}
}

// TestRequestDigests: every field a digest covers changes it, and nothing
// else does: not the schema's key order or spacing, nor the key itself.
func TestRequestDigests(t *testing.T) {
	t.Parallel()
	base := func() *CreateConversationInput {
		in := &CreateConversationInput{}
		b := &in.Body
		b.ProviderID, b.Model, b.Message, b.Title, b.IdempotencyKey = "Claude", "m", "hello", "T", "k"
		b.OutputSchema = json.RawMessage(`{"type":"object","required":["a"]}`)
		return in
	}
	half := 0.5
	want := createDigest("u1", LabHarnessClaude, base())
	for name, change := range map[string]func(in *CreateConversationInput) (string, string){
		"created_by": func(*CreateConversationInput) (string, string) { return "u2", LabHarnessClaude },
		"harness":    func(*CreateConversationInput) (string, string) { return "u1", "other" },
		"message": func(in *CreateConversationInput) (string, string) {
			in.Body.Message += " "
			return "u1", LabHarnessClaude
		},
		"provider_id": func(in *CreateConversationInput) (string, string) {
			in.Body.ProviderID = "x"
			return "u1", LabHarnessClaude
		},
		"model": func(in *CreateConversationInput) (string, string) { in.Body.Model = "x"; return "u1", LabHarnessClaude },
		"title": func(in *CreateConversationInput) (string, string) { in.Body.Title = "x"; return "u1", LabHarnessClaude },
		"single_reply": func(in *CreateConversationInput) (string, string) {
			in.Body.SingleReply = true
			return "u1", LabHarnessClaude
		},
		"unattended": func(in *CreateConversationInput) (string, string) {
			in.Body.Unattended = true
			return "u1", LabHarnessClaude
		},
		"output_schema": func(in *CreateConversationInput) (string, string) {
			in.Body.OutputSchema = nil
			return "u1", LabHarnessClaude
		},
		"temperature": func(in *CreateConversationInput) (string, string) {
			in.Body.Temperature = &half
			return "u1", LabHarnessClaude
		},
		"schema number": func(in *CreateConversationInput) (string, string) {
			in.Body.OutputSchema = json.RawMessage(`{"type":"object","required":["a"],"maxProperties":1}`)
			return "u1", LabHarnessClaude
		},
		// A provider id and model that swap places are not the same.
		"swap": func(in *CreateConversationInput) (string, string) {
			in.Body.ProviderID, in.Body.Model = in.Body.Model, in.Body.ProviderID
			return "u1", LabHarnessClaude
		},
	} {
		in := base()
		by, harness := change(in)
		if bytes.Equal(createDigest(by, harness, in), want) {
			t.Errorf("changing %s left the create digest as it was", name)
		}
	}
	same := base()
	same.Body.IdempotencyKey = "other"
	same.Body.OutputSchema = json.RawMessage(` { "required" : [ "a" ], "type" : "object" } `)
	if !bytes.Equal(createDigest("u1", LabHarnessClaude, same), want) {
		t.Error("the key, or the schema's key order and spacing, changed the create digest")
	}

	zero, negZero := 0.0, math.Copysign(0, -1)
	m := messageDigest("c1", "u1", "hi", nil, nil, false)
	for name, d := range map[string][]byte{
		"conversation": messageDigest("c2", "u1", "hi", nil, nil, false),
		"created_by":   messageDigest("c1", "u2", "hi", nil, nil, false),
		"message":      messageDigest("c1", "u1", "hi!", nil, nil, false),
		"schema":       messageDigest("c1", "u1", "hi", json.RawMessage(`{}`), nil, false),
		"temperature":  messageDigest("c1", "u1", "hi", nil, &zero, false),
		"fresh":        messageDigest("c1", "u1", "hi", nil, nil, true),
		// Field boundaries: moving text across them is another request.
		"boundary": messageDigest("c1", "u1h", "i", nil, nil, false),
	} {
		if bytes.Equal(d, m) {
			t.Errorf("changing %s left the message digest as it was", name)
		}
	}
	if bytes.Equal(messageDigest("c1", "u1", "hi", nil, &zero, false), messageDigest("c1", "u1", "hi", nil, &half, false)) {
		t.Error("two temperatures digest alike")
	}
	if !bytes.Equal(messageDigest("c1", "u1", "hi", nil, &zero, false), messageDigest("c1", "u1", "hi", nil, &negZero, false)) {
		t.Error("-0 and 0 digest differently")
	}
	if bytes.Equal(messageDigest("c1", "u1", "hi", json.RawMessage(`{"a":1}`), nil, false), messageDigest("c1", "u1", "hi", json.RawMessage(`{"a":1.0}`), nil, false)) {
		t.Error("1 and 1.0 in a schema digest alike; numbers are taken as written")
	}
	if !bytes.Equal(messageDigest("c1", "u1", "hi", json.RawMessage("null"), nil, false), m) {
		t.Error("a null schema is not the same as none")
	}
}

// TestClientIdempotencyKey is the issue's acceptance through the Go client
// over the real router: two sends with one key are one session and one
// turn with the same SessionID and PromptID, WaitForReply on the repeat's
// prompt id answers the turn, a follow-up repeats the same way, and a
// reused key with another message is a 422 *APIError.
func TestClientIdempotencyKey(t *testing.T) {
	t.Parallel()
	rig, c := singleReplyClient(t, &sessionPlan{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	build := func(b *client.MessageBuilder) client.SendMessageRequest {
		t.Helper()
		req, err := b.Build()
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	req := build(client.NewMessage().WithMessage("what is it?").
		WithProvider(&client.Provider{ID: rig.provider, Model: "claude-test"}).WithIdempotencyKey("task-7:step-1"))
	first, err := c.SendMessage(ctx, rig.project, req)
	if err != nil || first.Replayed {
		t.Fatalf("first = %+v, %v", first, err)
	}
	again, err := c.SendMessage(ctx, rig.project, req)
	if err != nil || !again.Replayed || again.SessionID != first.SessionID || again.PromptID != first.PromptID || again.Session == nil {
		t.Fatalf("repeat = %+v, %v; want the first send's session and prompt", again, err)
	}
	m, err := c.WaitForReply(ctx, rig.project, again.SessionID, again.PromptID)
	if err != nil || m.Reply == "" {
		t.Fatalf("WaitForReply on the repeat = %+v, %v", m, err)
	}
	sessions, err := c.ListSessions(ctx, rig.project, 0, 0)
	if err != nil || len(sessions) != 1 {
		t.Errorf("sessions = %d, %v; want 1", len(sessions), err)
	}
	d, err := c.GetSession(ctx, rig.project, first.SessionID)
	if err != nil || len(d.Messages) != 1 || d.Session.Summary == nil || d.Session.Summary.Turns != 1 {
		t.Errorf("session = %+v, %v; want one message and one turn", d, err)
	}

	follow := build(client.NewMessage().ForSession(first.SessionID).WithMessage("and then?").WithIdempotencyKey("task-7:step-2"))
	f1, err := c.SendMessage(ctx, rig.project, follow)
	if err != nil {
		t.Fatal(err)
	}
	f2, err := c.SendMessage(ctx, rig.project, follow)
	if err != nil || !f2.Replayed || f2.PromptID != f1.PromptID {
		t.Fatalf("follow-up repeat = %+v, %v", f2, err)
	}
	if _, err := c.WaitForReply(ctx, rig.project, f2.SessionID, f2.PromptID); err != nil {
		t.Fatal(err)
	}
	if d, err := c.GetSession(ctx, rig.project, first.SessionID); err != nil || len(d.Messages) != 2 {
		t.Errorf("messages after the follow-up's repeat = %d, %v; want 2", len(d.Messages), err)
	}

	other := build(client.NewMessage().ForSession(first.SessionID).WithMessage("something else").WithIdempotencyKey("task-7:step-2"))
	var apiErr *client.APIError
	if _, err := c.SendMessage(ctx, rig.project, other); !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnprocessableEntity {
		t.Errorf("a reused key with another message = %v, want a 422 *APIError", err)
	}
}

// TestRequestHashStable pins the hashes of one create and one follow-up
// sent without attachments or a temperature. A field added to a request
// later (attachments, IMM-2220) is left out of the hash when not sent, so
// these must not change when it is added: a hash stored before it still
// matches a repeat without it. With attachments, each one's URL counts
// without its query string or fragment, and their order, media type and
// name count.
func TestRequestHashStable(t *testing.T) {
	t.Parallel()
	in := &CreateConversationInput{}
	in.Body.ProviderID, in.Body.Model, in.Body.Message, in.Body.Title = "p1", "m", "hello", "T"
	in.Body.OutputSchema = json.RawMessage(`{"type":"object"}`)
	const wantCreate, wantMessage = "7f6e61eee912a07b822ba3bda4e3fe7d8d3c8ab5b3d3a588df9bc0c8de342485", "32924a0010d9270290fccd69a01ac4799a63f91dee02f8e323bea1b51104160b"
	if got := hex.EncodeToString(createDigest("u1", LabHarnessClaude, in)); got != wantCreate {
		t.Errorf("create hash = %s, want %s: a stored hash no longer matches its repeat", got, wantCreate)
	}
	if got := hex.EncodeToString(messageDigest("c1", "u1", "hi", nil, nil, false)); got != wantMessage {
		t.Errorf("message hash = %s, want %s: a stored hash no longer matches its repeat", got, wantMessage)
	}
	// With attachments (IMM-2220): the count, then each one's URL (query
	// dropped, host lowercased), media_type and name, all pinned.
	const wantAttached = "da974347dd95872e99515fd7dbf7922d950e567c81f1e05adb9d1026332cc22b"
	if got := hex.EncodeToString(messageDigest("c1", "u1", "hi", nil, nil, false,
		hashAttachment{URL: "https://Files.Example/a.pdf?sig=1", MediaType: "application/pdf", Name: "a.pdf"},
		hashAttachment{URL: "https://files.example/b.png"})); got != wantAttached {
		t.Errorf("message hash with attachments = %s, want %s: a stored hash no longer matches its repeat", got, wantAttached)
	}
	if bytes.Equal(messageDigest("c1", "u1", "hi", nil, nil, true), messageDigest("c1", "u1", "hi", nil, nil, false)) {
		t.Error("fresh left the message hash as it was")
	}
	if !bytes.Equal(createDigest("u1", LabHarnessClaude, in, []hashAttachment{}...), createDigest("u1", LabHarnessClaude, in)) {
		t.Error("an empty attachment list changed the create hash")
	}

	a := hashAttachment{URL: "https://files.example/a.pdf?X-Amz-Signature=one#p2", MediaType: "application/pdf", Name: "a.pdf"}
	b := hashAttachment{URL: "https://files.example/b.png", Name: "b.png"}
	base := messageDigest("c1", "u1", "hi", nil, nil, false, a, b)
	resigned := a
	resigned.URL = "https://FILES.example/a.pdf?X-Amz-Signature=two"
	if !bytes.Equal(messageDigest("c1", "u1", "hi", nil, nil, false, resigned, b), base) {
		t.Error("a re-signed URL (another query string) or the host's case changed the hash")
	}
	for name, atts := range map[string][]hashAttachment{
		"none":       nil,
		"order":      {b, a},
		"one":        {a},
		"path":       {{URL: "https://files.example/c.pdf", MediaType: a.MediaType, Name: a.Name}, b},
		"media_type": {{URL: a.URL, Name: a.Name}, b},
		"name":       {{URL: a.URL, MediaType: a.MediaType, Name: "x.pdf"}, b},
	} {
		if bytes.Equal(messageDigest("c1", "u1", "hi", nil, nil, false, atts...), base) {
			t.Errorf("changing the attachments (%s) left the hash as it was", name)
		}
	}
}

// TestIdempotentReplayAfterResume: a keyed message stored by an earlier
// launch is known to the next one: after the session is resumed by
// another message, a repeat reaches the new run (in flight here, so the
// stored row is not read) and replays the stored message from it.
func TestIdempotentReplayAfterResume(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	code, first, body := rig.keyedSend(t, c.ID, "early", "again")
	if code != http.StatusAccepted {
		t.Fatalf("send = %d %s", code, body)
	}
	rig.waitTurns(t, c.ID, 2)
	rig.endIdle(t, c.ID, 1)
	if rec := rig.send(t, c.ID, "resume"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 3)
	if rig.api.runner.activeSession(c.ID) == nil {
		t.Fatal("the resumed run is not in flight")
	}
	code, again, body := rig.keyedSend(t, c.ID, "early", "again")
	if code != http.StatusAccepted || !again.Body.Replayed || again.Body.Message.PromptID != first.Body.Message.PromptID {
		t.Errorf("repeat to the resumed run = %d %s, want message 2 replayed", code, body)
	}
	if code, _, body := rig.keyedSend(t, c.ID, "early", "different"); code != http.StatusUnprocessableEntity {
		t.Errorf("the key with another request = %d %s, want 422", code, body)
	}
	if n := len(rig.get(t, c.ID).Body.Messages); n != 3 {
		t.Errorf("%d messages, want 3", n)
	}
}

// TestIdempotentRunDecides: the run itself, not only the lookup before
// it, refuses to accept a key twice: two keyed sends handed straight to
// the run (as two requests that both passed the lookup before either was
// accepted) are one message, the second answered with the first, and a
// third with another hash is the mismatch.
func TestIdempotentRunDecides(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	r := rig.api.runner.activeSession(c.ID)
	if r == nil {
		t.Fatal("not in flight")
	}
	k := keyedSend{key: "both", hash: messageDigest(c.ID, testSub, "again", nil, nil, false)}
	first, err := r.send(context.Background(), labPromptReq{text: "again", author: testSub, keyed: k})
	if err != nil || first.err != nil || first.replay != nil || first.prompt.N != 2 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	second, err := r.send(context.Background(), labPromptReq{text: "again", author: testSub, keyed: k})
	if err != nil || second.err != nil || second.replay == nil || second.replay.PromptID != first.prompt.PromptID {
		t.Errorf("second = %+v, %v; want message 2 replayed", second, err)
	}
	other, err := r.send(context.Background(), labPromptReq{text: "other", author: testSub,
		keyed: keyedSend{key: "both", hash: messageDigest(c.ID, testSub, "other", nil, nil, false)}})
	if err != nil || !errors.Is(other.err, errIdempotencyMismatch) {
		t.Errorf("another request = %+v, %v; want the mismatch", other, err)
	}
	rig.waitTurns(t, c.ID, 2)
	if ps := rig.launcher.all()[0].promptList(); len(ps) != 2 {
		t.Errorf("harness prompts = %v, want 2", ps)
	}
}

// TestIdempotentFresh: a fresh follow-up (IMM-2221) with a key replays as
// any other, fresh on the replay too, and is sent once; the same key with
// fresh flipped is another request, 422, in either direction.
func TestIdempotentFresh(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	rig.launcher.caps = freshCaps()
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	send := func(key, message string, fresh bool) (int, SendConversationMessageOutput, string) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"message": message, "idempotency_key": key, "fresh": fresh})
		rec := rig.do(t, http.MethodPost, convPath(ConversationMessagesPath, rig.project, c.ID), string(b))
		var out SendConversationMessageOutput
		if rec.Code == http.StatusAccepted {
			if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, out, rec.Body.String()
	}
	code, first, body := send("side", "aside", true)
	if code != http.StatusAccepted || first.Body.Replayed || !first.Body.Message.Fresh {
		t.Fatalf("fresh send = %d %s", code, body)
	}
	rig.waitTurns(t, c.ID, 2)
	code, again, body := send("side", "aside", true)
	if code != http.StatusAccepted || !again.Body.Replayed || again.Body.Message.PromptID != first.Body.Message.PromptID || !again.Body.Message.Fresh {
		t.Errorf("fresh repeat = %d %s, want message 2 replayed, fresh", code, body)
	}
	if code, _, body := send("side", "aside", false); code != http.StatusUnprocessableEntity || !strings.Contains(body, "body.idempotency_key") {
		t.Errorf("the key with fresh flipped off = %d %s, want 422", code, body)
	}
	if code, _, body := send("main", "go on", false); code != http.StatusAccepted {
		t.Fatalf("send = %d %s", code, body)
	}
	rig.waitTurns(t, c.ID, 3)
	if code, _, body := send("main", "go on", true); code != http.StatusUnprocessableEntity {
		t.Errorf("the key with fresh flipped on = %d %s, want 422", code, body)
	}
	if n := len(rig.get(t, c.ID).Body.Messages); n != 3 {
		t.Errorf("%d messages, want 3", n)
	}
}

// TestIdempotentQueuedKeyAfterResume (the re-review's probe): a keyed
// message stored still queued is loaded by the resumed run with its key,
// so a repeat to that run replays it rather than accepting it again.
func TestIdempotentQueuedKeyAfterResume(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	conv := mustUUID(t, c.ID)
	rig.db.mu.Lock()
	rig.db.messages[conv] = append(rig.db.messages[conv], sqlc.SessionMessage{
		SessionID: conv, N: 2, PromptID: fmt.Sprintf("conv-%s-2", c.ID), Prompt: "again",
		SentAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, CreatedBy: testSub, Queued: true,
		IdempotencyKey: pgtype.Text{String: "q", Valid: true},
		RequestHash:    messageDigest(c.ID, testSub, "again", nil, nil, false),
	})
	rig.db.mu.Unlock()
	if rec := rig.send(t, c.ID, "resume"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d %s", rec.Code, rec.Body)
	}
	if rig.api.runner.activeSession(c.ID) == nil {
		t.Fatal("not in flight")
	}
	code, out, body := rig.keyedSend(t, c.ID, "q", "again")
	if code != http.StatusAccepted || !out.Body.Replayed || out.Body.Message.N != 2 {
		t.Errorf("repeat of the queued keyed message to the resumed run = %d %s, want message 2 replayed", code, body)
	}
	rig.waitTurns(t, c.ID, 3)
	if n := len(rig.get(t, c.ID).Body.Messages); n != 3 {
		t.Errorf("%d messages, want 3", n)
	}
}

// TestMessageNULRefused: a NUL in a message is 422 at body.message, for a
// create and a follow-up, keyed or not: Postgres text cannot store it, so
// the message's insert, and its key, would be lost after the accept.
func TestMessageNULRefused(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	for _, key := range []string{"", "nul"} {
		if a := readCreate(t, rig.keyedCreate(t, key, "a\x00b", nil)); a.code != http.StatusUnprocessableEntity || !strings.Contains(a.body, "body.message") {
			t.Errorf("create with a NUL (key %q) = %d %s, want 422 at body.message", key, a.code, a.body)
		}
	}
	if n := rig.db.convCount(); n != 0 {
		t.Errorf("%d sessions stored, want none", n)
	}
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	if code, _, body := rig.keyedSend(t, c.ID, "nul", "a\x00b"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "body.message") {
		t.Errorf("keyed follow-up with a NUL = %d %s, want 422 at body.message", code, body)
	}
	b, _ := json.Marshal(map[string]any{"message": "a\x00b"})
	if rec := rig.do(t, http.MethodPost, convPath(ConversationMessagesPath, rig.project, c.ID), string(b)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("unkeyed follow-up with a NUL = %d %s, want 422", rec.Code, rec.Body)
	}
	if n := len(rig.get(t, c.ID).Body.Messages); n != 1 {
		t.Errorf("%d messages, want 1", n)
	}
}

// TestResumeListingErrorFailsClosed: when the harnesses cannot be listed
// before the claim, the resume is refused (503) without claiming, so a run
// in flight elsewhere that the listing could not show is never fenced out.
func TestResumeListingErrorFailsClosed(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	rig.launcher.mu.Lock()
	rig.launcher.liveErr = errors.New("list pods: forbidden")
	rig.launcher.mu.Unlock()
	rig.db.mu.Lock()
	before := rig.db.claims
	rig.db.mu.Unlock()
	if code, _, body := rig.keyedSend(t, c.ID, "k", "again"); code != http.StatusServiceUnavailable {
		t.Errorf("send when the harnesses cannot be listed = %d %s, want 503", code, body)
	}
	rig.db.mu.Lock()
	claims := rig.db.claims - before
	rig.db.mu.Unlock()
	if claims != 0 {
		t.Errorf("%d claims taken while the harnesses could not be listed, want 0", claims)
	}
}

// TestClientIdempotencyKeyLost: through the Go client, a create's repeat
// whose first message was lost is an *APIError (410) that errors.Is
// matches as ErrIdempotencyKeyLost; the transient 409 (still being stored)
// is not.
func TestClientIdempotencyKeyLost(t *testing.T) {
	t.Parallel()
	rig, c := singleReplyClient(t, &sessionPlan{})
	rig.api.replayPoll, rig.api.replayWait = 5*time.Millisecond, 50*time.Millisecond
	ctx := context.Background()
	project := mustUUID(t, rig.project)
	seed := func(id pgtype.UUID, key, status string) {
		t.Helper()
		in := &CreateConversationInput{}
		in.Body.ProviderID, in.Body.Model, in.Body.Message, in.Body.IdempotencyKey = rig.provider, "claude-test", "hello", key
		if _, err := rig.db.CreateSessionWithIdempotencyKey(ctx, sqlc.CreateSessionWithIdempotencyKeyParams{
			ID: id, ProjectID: project, CreatedBy: testSub, HarnessKind: LabHarnessClaude, ProviderID: mustUUID(t, rig.provider),
			ProviderName: "Claude", Model: "claude-test", Status: status,
			IdempotencyKey: pgtype.Text{String: key, Valid: true}, RequestHash: createDigest(testSub, LabHarnessClaude, in),
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed(mustUUID(t, "55555555-5555-4555-8555-555555555555"), "lost", SessionInterrupted)
	seed(mustUUID(t, "66666666-6666-4666-8666-666666666666"), "pending", SessionRunning)
	send := func(key string) error {
		req, err := client.NewMessage().WithMessage("hello").
			WithProvider(&client.Provider{ID: rig.provider, Model: "claude-test"}).WithIdempotencyKey(key).Build()
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.SendMessage(ctx, rig.project, req)
		return err
	}
	var apiErr *client.APIError
	if err := send("lost"); !errors.Is(err, client.ErrIdempotencyKeyLost) || !errors.As(err, &apiErr) || apiErr.Status != http.StatusGone {
		t.Errorf("lost create's repeat = %v, want a 410 matching ErrIdempotencyKeyLost", err)
	}
	if err := send("pending"); errors.Is(err, client.ErrIdempotencyKeyLost) || !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Errorf("pending create's repeat = %v, want a 409 that is not ErrIdempotencyKeyLost", err)
	}
}
