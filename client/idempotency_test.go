package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestBuilderIdempotencyKey (IMM-2218): WithIdempotencyKey lands on the
// request for a new session and a follow-up alike, and Build refuses a key
// the server would: empty, over 255 bytes, or with a byte outside
// printable ASCII.
func TestBuilderIdempotencyKey(t *testing.T) {
	for _, b := range []*MessageBuilder{
		NewMessage().WithMessage("hi").WithIdempotencyKey("task-1:step-2"),
		NewMessage().WithMessage("hi").ForSession(testConv).WithIdempotencyKey("task-1:step-2"),
	} {
		req, err := b.Build()
		if err != nil || req.IdempotencyKey != "task-1:step-2" {
			t.Errorf("Build = %+v, %v; want the key", req, err)
		}
	}
	if err := CheckIdempotencyKey(strings.Repeat("k", MaxIdempotencyKeyLength)); err != nil {
		t.Errorf("a %d-byte key: %v", MaxIdempotencyKeyLength, err)
	}
	if err := CheckIdempotencyKey("!~"); err != nil {
		t.Errorf("the ends of the range: %v", err)
	}
	for _, key := range []string{"", " ", "a b", "a\x00b", "a\tb", "a\x7fb", "é", strings.Repeat("k", MaxIdempotencyKeyLength+1)} {
		if _, err := NewMessage().WithMessage("hi").WithIdempotencyKey(key).Build(); !errors.Is(err, ErrInvalidIdempotencyKey) {
			t.Errorf("key %q: Build = %v, want ErrInvalidIdempotencyKey", key, err)
		}
	}
	// No WithIdempotencyKey is no key, not an empty one.
	if req, err := NewMessage().WithMessage("hi").Build(); err != nil || req.IdempotencyKey != "" {
		t.Errorf("no key: %+v %v", req, err)
	}
}

// TestSendMessageIdempotencyKey: SendMessage sends the key in the body of
// a create and of a follow-up, reads replayed, and refuses a bad key on a
// hand-built request before sending anything.
func TestSendMessageIdempotencyKey(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		bodies = append(bodies, b)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"message":{"n":2,"prompt_id":"conv-x-2"},"replayed":true}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"session":{"id":"x"},"message":{"n":1,"prompt_id":"conv-x-1","queued":true}}`)
	}))
	defer srv.Close()
	c := New(srv.URL, srv.Client())
	ctx := context.Background()
	created, err := c.SendMessage(ctx, "p", SendMessageRequest{Message: "hi", IdempotencyKey: "k1"})
	if err != nil || created.Replayed || created.PromptID != "conv-x-1" {
		t.Fatalf("create = %+v, %v", created, err)
	}
	sent, err := c.SendMessage(ctx, "p", SendMessageRequest{SessionID: "x", Message: "again", IdempotencyKey: "k2"})
	if err != nil || !sent.Replayed || sent.PromptID != "conv-x-2" {
		t.Fatalf("follow-up = %+v, %v", sent, err)
	}
	if len(bodies) != 2 || bodies[0]["idempotency_key"] != "k1" || bodies[1]["idempotency_key"] != "k2" {
		t.Errorf("bodies = %v, want each with its key", bodies)
	}
	if _, err := c.SendMessage(ctx, "p", SendMessageRequest{Message: "hi"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := bodies[2]["idempotency_key"]; ok {
		t.Errorf("an unkeyed create sent %v", bodies[2])
	}
	if _, err := c.SendMessage(ctx, "p", SendMessageRequest{Message: "hi", IdempotencyKey: "a b"}); !errors.Is(err, ErrInvalidIdempotencyKey) {
		t.Errorf("a bad key = %v, want ErrInvalidIdempotencyKey", err)
	}
	if len(bodies) != 3 {
		t.Errorf("%d requests, want 3: a bad key was sent", len(bodies))
	}
}
