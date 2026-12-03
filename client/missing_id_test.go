package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestEmptyIDRefusedBeforeSending: every method that takes a project,
// session or prompt id refuses an empty or blank one with an error
// wrapping ErrMissingID that names the method and the id, and sends
// nothing.
func TestEmptyIDRefusedBeforeSending(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		t.Errorf("a request was sent: %s %s", r.Method, r.URL.Path)
		http.Error(w, "no", http.StatusTeapot)
	}))
	defer srv.Close()
	c := New(srv.URL, srv.Client())
	ctx := boundedCtx(t)

	resp := func(project, session, prompt string) *SendMessageResponse {
		return &SendMessageResponse{SessionID: session, PromptID: prompt, client: c, projectID: project}
	}
	structured := func(project, session, prompt string) *StructuredResponse[struct{}] {
		return &StructuredResponse[struct{}]{SendMessageResponse: resp(project, session, prompt)}
	}
	waitAsync := func(w *Watcher) error {
		select {
		case <-w.Done():
			return w.Err()
		case <-time.After(5 * time.Second):
			w.Stop()
			return errors.New("the watcher did not end")
		}
	}

	type call func(id string) error
	cases := []struct {
		method, arg string
		call        call
	}{
		{"ListProjectProviders", "project", func(id string) error { _, err := c.ListProjectProviders(ctx, id); return err }},
		{"SendMessage", "project", func(id string) error {
			_, err := c.SendMessage(ctx, id, SendMessageRequest{Message: "hi"})
			return err
		}},
		{"SendMessage", "session", func(id string) error {
			if id == "" {
				id = "\t" // an empty SessionID starts a session
			}
			_, err := c.SendMessage(ctx, testProject, SendMessageRequest{SessionID: id, Message: "hi"})
			return err
		}},
		{"SendMessage", "project", func(id string) error {
			_, err := SendStructured[struct{}](ctx, c, id, SendMessageRequest{Message: "hi"})
			return err
		}},
		{"ListSessions", "project", func(id string) error { _, err := c.ListSessions(ctx, id, 0, 0); return err }},
		{"GetSession", "project", func(id string) error { _, err := c.GetSession(ctx, id, testConv); return err }},
		{"GetSession", "session", func(id string) error { _, err := c.GetSession(ctx, testProject, id); return err }},
		{"GetSessionSince", "project", func(id string) error { _, err := c.GetSessionSince(ctx, id, testConv, "p1"); return err }},
		{"GetSessionSince", "session", func(id string) error { _, err := c.GetSessionSince(ctx, testProject, id, "p1"); return err }},
		{"ListEvents", "project", func(id string) error { _, err := c.ListEvents(ctx, id, testConv, 0); return err }},
		{"ListEvents", "session", func(id string) error { _, err := c.ListEvents(ctx, testProject, id, 0); return err }},
		{"Compact", "project", func(id string) error { _, err := c.Compact(ctx, id, testConv); return err }},
		{"Compact", "session", func(id string) error { _, err := c.Compact(ctx, testProject, id); return err }},
		{"StopSession", "project", func(id string) error { _, err := c.StopSession(ctx, id, testConv); return err }},
		{"StopSession", "session", func(id string) error { _, err := c.StopSession(ctx, testProject, id); return err }},
		{"WaitForReply", "project", func(id string) error { _, err := c.WaitForReply(ctx, id, testConv, "p1"); return err }},
		{"WaitForReply", "session", func(id string) error { _, err := c.WaitForReply(ctx, testProject, id, "p1"); return err }},
		{"WaitForReply", "prompt", func(id string) error {
			if id == "" {
				id = " " // an empty prompt id is ErrNoPromptID itself
			}
			_, err := c.WaitForReply(ctx, testProject, testConv, id)
			return err
		}},
		{"Watch", "project", func(id string) error { return c.Watch(ctx, id, testConv, Handlers{}) }},
		{"Watch", "session", func(id string) error { return c.Watch(ctx, testProject, id, Handlers{}) }},
		{"Watch", "session", func(id string) error { return waitAsync(c.WatchAsync(ctx, testProject, id, Handlers{})) }},
		{"Watch", "project", func(id string) error { return resp(id, testConv, "p1").Watch(ctx, Handlers{}) }},
		{"Watch", "session", func(id string) error { return resp(testProject, id, "p1").Watch(ctx, Handlers{}) }},
		{"Watch", "session", func(id string) error {
			return waitAsync(resp(testProject, id, "p1").WatchAsync(ctx, Handlers{}))
		}},
		{"WaitForReply", "session", func(id string) error {
			_, _, err := structured(testProject, id, "p1").WaitForReply(ctx)
			return err
		}},
		{"WatchReply", "project", func(id string) error { return structured(id, testConv, "p1").WatchReply(ctx, Handlers{}, nil) }},
		{"WatchReply", "session", func(id string) error {
			return waitAsync(structured(testProject, id, "p1").WatchReplyAsync(ctx, Handlers{}, nil))
		}},
	}
	for _, tc := range cases {
		for _, id := range []string{"", "  \t\n"} {
			err := tc.call(id)
			if !errors.Is(err, ErrMissingID) {
				t.Errorf("%s with %s id %q: err = %v, want ErrMissingID", tc.method, tc.arg, id, err)
				continue
			}
			want := "client: " + tc.method + ": " + tc.arg + " id is empty"
			if !strings.HasPrefix(err.Error(), want) {
				t.Errorf("%s with %s id %q: err = %q, want it to start %q", tc.method, tc.arg, id, err, want)
			}
		}
	}

	// Stream cannot return an error: its channel closes, unsent.
	for _, id := range []string{"", " "} {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		for range c.Stream(sctx, testProject, id, 0) {
			t.Errorf("Stream with session id %q delivered an event", id)
		}
		if sctx.Err() != nil {
			t.Errorf("Stream with session id %q did not close at once", id)
		}
		cancel()
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d requests reached the server", n)
	}
}

// TestBlankPromptIDIsAlsoErrNoPromptID: a blank prompt id wraps
// ErrNoPromptID too, and an empty one is still ErrNoPromptID itself.
func TestBlankPromptIDIsAlsoErrNoPromptID(t *testing.T) {
	c := New("http://127.0.0.1:1", nil)
	ctx := boundedCtx(t)
	if _, err := c.WaitForReply(ctx, testProject, testConv, " "); !errors.Is(err, ErrNoPromptID) || !errors.Is(err, ErrMissingID) {
		t.Errorf("blank prompt id: err = %v, want ErrNoPromptID and ErrMissingID", err)
	}
	if _, err := c.WaitForReply(ctx, testProject, testConv, ""); err != ErrNoPromptID {
		t.Errorf("empty prompt id: err = %v, want ErrNoPromptID", err)
	}
	r := &SendMessageResponse{SessionID: testConv, PromptID: " ", client: c, projectID: testProject}
	if err := r.Watch(ctx, Handlers{}); !errors.Is(err, ErrNoPromptID) || !errors.Is(err, ErrMissingID) {
		t.Errorf("Watch with a blank prompt id: err = %v, want ErrNoPromptID and ErrMissingID", err)
	}
}
