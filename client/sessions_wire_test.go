package client

import (
	"context"
	"testing"
)

// IMM-2662: the client reads the session JSON names. Each test answers a fixed body under the new key and, where it
// matters, the same body under the old key, which must decode to nothing: the client no longer reads it.
func TestSessionWireNames(t *testing.T) {
	ctx := context.Background()
	base := "/api/v1/projects/" + testProject + "/sessions"
	cases := map[string]struct {
		routes map[string]route
		read   func(c *Client) (string, error)
	}{
		"create reads session": {
			routes: map[string]route{"POST " + base: {status: 201, body: createdJSON()}},
			read: func(c *Client) (string, error) {
				r, err := c.SendMessage(ctx, testProject, SendMessageRequest{Message: "hi"})
				if r == nil {
					return "", err
				}
				return r.SessionID, err
			},
		},
		"list reads sessions": {
			routes: map[string]route{"GET " + base: {status: 200, body: `{"sessions":[` + sessionBody("idle") + `]}`}},
			read: func(c *Client) (string, error) {
				l, err := c.ListSessions(ctx, testProject, 0, 0)
				if len(l) != 1 {
					return "", err
				}
				return l[0].ID, err
			},
		},
		"get reads session": {
			routes: map[string]route{"GET " + base + "/" + testConv: {status: 200, body: `{"session":` + sessionBody("idle") + `,"messages":[],"view":null}`}},
			read: func(c *Client) (string, error) {
				d, err := c.GetSession(ctx, testProject, testConv)
				if d == nil {
					return "", err
				}
				return d.Session.ID, err
			},
		},
		"stop reads session": {
			routes: map[string]route{"POST " + base + "/" + testConv + "/stop": {status: 200, body: `{"session":` + sessionBody("stopped") + `,"messages":[],"view":null}`}},
			read: func(c *Client) (string, error) {
				d, err := c.StopSession(ctx, testProject, testConv)
				if d == nil {
					return "", err
				}
				return d.Session.ID, err
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newTestClient(t, &fakeServer{routes: tc.routes})
			got, err := tc.read(c)
			if err != nil {
				t.Fatal(err)
			}
			if got != testConv {
				t.Errorf("session id = %q, want %q", got, testConv)
			}
		})
	}
}

// TestOldConversationKeysAreNotRead: a body that still says conversation (an old server) decodes to an empty session,
// so a client with the new tags never silently takes the old shape for the new.
func TestOldConversationKeysAreNotRead(t *testing.T) {
	base := "/api/v1/projects/" + testProject + "/sessions"
	f := &fakeServer{routes: map[string]route{
		"GET " + base:                  {status: 200, body: `{"conversations":[` + sessionBody("idle") + `]}`},
		"GET " + base + "/" + testConv: {status: 200, body: `{"conversation":` + sessionBody("idle") + `,"messages":[],"view":null}`},
	}}
	c := newTestClient(t, f)
	if l, err := c.ListSessions(context.Background(), testProject, 0, 0); err != nil || len(l) != 0 {
		t.Errorf("list of an old-shaped body = %+v, %v; want empty", l, err)
	}
	if d, err := c.GetSession(context.Background(), testProject, testConv); err != nil || d.Session.ID != "" {
		t.Errorf("get of an old-shaped body = %+v, %v; want an empty session", d, err)
	}
}
