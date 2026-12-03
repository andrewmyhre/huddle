package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/client"
)

// TestGoClientAuthenticatesWithTokenOnly (IMM-2151): the Go client, given
// only a project token and no cookie jar, drives the real router end to
// end: create, list, get, send, events, Stream and stop, with created_by
// token:<name> on the session and both messages. The same calls
// without the token, or with an unknown one, answer 401, so the token is
// what let them through.
func TestGoClientAuthenticatesWithTokenOnly(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	secret := rig.mint(t, rig.project, "acme-app")
	srv := httptest.NewServer(rig.h)
	t.Cleanup(srv.Close)
	const actor = "token:acme-app"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for name, c := range map[string]*client.Client{
		"no token":      client.New(srv.URL, nil),
		"unknown token": client.New(srv.URL, nil, client.WithToken("hgo_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")),
	} {
		_, err := c.ListSessions(ctx, rig.project, 0, 0)
		var apiErr *client.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
			t.Errorf("%s: list err = %v, want 401", name, err)
		}
	}

	c := client.New(srv.URL, &http.Client{Timeout: 10 * time.Second}, client.WithToken(secret))
	first, err := c.SendMessage(ctx, rig.project, client.SendMessageRequest{
		Provider: &client.Provider{ID: rig.provider, Model: "claude-test"}, Message: "hello", Title: "First",
	})
	if err != nil {
		t.Fatal(err)
	}
	conv := first.Session
	if conv == nil || conv.ID != first.SessionID || conv.CreatedBy != actor || conv.ProjectID != rig.project {
		t.Fatalf("created = %+v, want created_by %q in %s", conv, actor, rig.project)
	}
	if first.PromptID != "conv-"+conv.ID+"-1" || first.Message.N != 1 || first.Message.CreatedBy != actor {
		t.Errorf("first message = %+v, want n 1, prompt conv-%s-1, by %s", first, conv.ID, actor)
	}
	replied, err := c.WaitForReply(ctx, rig.project, conv.ID, first.PromptID)
	if err != nil || replied.PromptID != first.PromptID || replied.Success == nil || !*replied.Success {
		t.Fatalf("WaitForReply(first) = %+v, %v", replied, err)
	}
	waitIdle := func(turns int) *client.SessionDetail {
		t.Helper()
		var d *client.SessionDetail
		waitUntil(t, "turns completed over the client", func() bool {
			var err error
			d, err = c.GetSession(ctx, rig.project, conv.ID)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			done := 0
			for _, m := range d.Messages {
				if m.CompletedAt != nil {
					done++
				}
			}
			return done == turns && d.Session.Status == SessionIdle
		})
		return d
	}
	waitIdle(1)

	list, err := c.ListSessions(ctx, rig.project, 0, 0)
	if err != nil || len(list) != 1 || list[0].ID != conv.ID {
		t.Fatalf("list = %+v, %v", list, err)
	}
	sent, err := c.SendMessage(ctx, rig.project, client.SendMessageRequest{SessionID: conv.ID, Message: "again"})
	if err != nil {
		t.Fatal(err)
	}
	if sent.Message.CreatedBy != actor || sent.SessionID != conv.ID || sent.PromptID != "conv-"+conv.ID+"-2" {
		t.Errorf("sent = %+v, want prompt conv-%s-2 by %q", sent, conv.ID, actor)
	}
	detail := waitIdle(2)
	if len(detail.Messages) != 2 {
		t.Fatalf("messages = %+v", detail.Messages)
	}
	for _, m := range detail.Messages {
		if m.CreatedBy != actor {
			t.Errorf("message %d created_by = %q, want %q", m.N, m.CreatedBy, actor)
		}
	}

	// The events reach the store after the turns, so wait for them.
	var page *client.EventPage
	waitUntil(t, "events stored", func() bool {
		var err error
		page, err = c.ListEvents(ctx, rig.project, conv.ID, 0)
		if err != nil {
			t.Fatalf("events: %v", err)
		}
		return len(page.Events) >= 5
	})
	// Stream over the token alone delivers the stored events: a poll
	// refused 401 would close the channel with none.
	sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
	streamed := 0
	for ev := range c.Stream(sctx, rig.project, conv.ID, 0) {
		streamed++
		if ev.Seq == page.Events[len(page.Events)-1].Seq {
			break
		}
	}
	scancel()
	if streamed != len(page.Events) {
		t.Errorf("Stream delivered %d events, want the %d stored", streamed, len(page.Events))
	}

	stopped, err := c.StopSession(ctx, rig.project, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Session.Status != SessionStopped {
		t.Errorf("stopped status = %q", stopped.Session.Status)
	}
	rig.assertNoPlaintext(t, secret)
}
