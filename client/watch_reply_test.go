package client

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// replyEvents is a session in which p1's turn completes, then p2's, then
// more follows: p2 was queued behind p1.
func replyEvents(t *testing.T, p2ok bool) []string {
	return []string{
		heartbeat(t, 1),
		agentStarted(t, 2, "main", ""),
		turnStarted(t, 3, "p1"),
		message(t, 4, "main", "p1's reply"),
		turnCompleted(t, 5, "p1", true),
		heartbeat(t, 6),
		turnStarted(t, 7, "p2"),
		agentStarted(t, 8, "sub-1", "main"),
		message(t, 9, "sub-1", "p2's sub-agent"),
		turnCompleted(t, 10, "p2", p2ok),
		message(t, 11, "main", "later"),
	}
}

func replyTo(c *Client, prompt string, newSession bool) *SendMessageResponse {
	r := &SendMessageResponse{SessionID: testConv, PromptID: prompt, client: c, projectID: testProject}
	if newSession {
		r.Session = &Session{ID: testConv}
	}
	return r
}

// TestResponseWatchFromItsTurn: on an existing session the response's
// Watch delivers from its own TurnStarted to its own TurnCompleted and
// returns nil: not p1's turn before it, not what follows. The sub-agent
// it started has its parent.
func TestResponseWatchFromItsTurn(t *testing.T) {
	s := &watchServer{events: replyEvents(t, true)}
	c := s.client(t)
	var seqs []int64
	var parent string
	h := anyOnly(&seqs)
	h.Message = func(m Message) error { parent = m.ParentAgentID; return nil }
	if err := replyTo(c, "p2", false).Watch(boundedCtx(t), h); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seqs, []int64{7, 8, 9, 10}) {
		t.Errorf("delivered %v, want p2's turn, 7 to 10", seqs)
	}
	if parent != "main" {
		t.Errorf("sub-1's parent %q, want main", parent)
	}
}

// TestResponseWatchOtherCompletions: a TurnCompleted of another prompt
// inside the watched turn (a sub-agent's) does not end it; only its own
// prompt's does.
func TestResponseWatchOtherCompletions(t *testing.T) {
	s := &watchServer{events: []string{
		turnStarted(t, 1, "p2"),
		storedAgent(t, 2, "turn_completed", "sub-1", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{TurnId: "sub-turn", Success: true}}
		}),
		message(t, 3, "main", "done"),
		turnCompleted(t, 4, "p2", true),
	}}
	c := s.client(t)
	var seqs []int64
	if err := replyTo(c, "p2", false).Watch(boundedCtx(t), anyOnly(&seqs)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seqs, []int64{1, 2, 3, 4}) {
		t.Errorf("delivered %v, want 1 to 4", seqs)
	}
}

// TestResponseWatchNewSession: a message that started its session is
// watched from the first event, through to its turn's completion.
func TestResponseWatchNewSession(t *testing.T) {
	s := &watchServer{events: replyEvents(t, true)}
	c := s.client(t)
	var seqs []int64
	if err := replyTo(c, "p1", true).Watch(boundedCtx(t), anyOnly(&seqs)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seqs, []int64{1, 2, 3, 4, 5}) {
		t.Errorf("delivered %v, want 1 to 5", seqs)
	}
}

// TestResponseWatchFailedTurn: a failed turn is delivered, then returned
// as a *TurnFailedError with the client's Failure constant and the
// reason, as WaitForReply reports it.
func TestResponseWatchFailedTurn(t *testing.T) {
	s := &watchServer{events: replyEvents(t, false)}
	c := s.client(t)
	var got []TurnCompleted
	err := replyTo(c, "p2", false).Watch(boundedCtx(t), Handlers{TurnCompleted: func(e TurnCompleted) error {
		got = append(got, e)
		return nil
	}})
	var tf *TurnFailedError
	if !errors.As(err, &tf) || tf.Failure != FailureStructuredOutputRetries || tf.Reason != "the model gave up" {
		t.Fatalf("err = %v, want a TurnFailedError for structured_output_retries", err)
	}
	if len(got) != 1 || got[0].Success || got[0].PromptID != "p2" {
		t.Errorf("TurnCompleted calls %+v, want p2's failed one only", got)
	}
}

// TestResponseWatchSessionEnded: the session goes idle with the message
// never answered, so its turn never completes: a *SessionEndedError, once
// the events are read. Stopped likewise.
func TestResponseWatchSessionEnded(t *testing.T) {
	for _, status := range []string{"idle", "stopped"} {
		t.Run(status, func(t *testing.T) {
			s := &watchServer{statuses: []string{status}, events: replyEvents(t, true)[:6],
				messages: []string{waitMsg("1", completed) + "," + waitMsg("2", "")}}
			c := s.client(t)
			err := replyTo(c, "p2", false).Watch(boundedCtx(t), Handlers{})
			var se *SessionEndedError
			if !errors.As(err, &se) || se.Status != status {
				t.Errorf("err = %v, want a SessionEndedError for %s", err, status)
			}
		})
	}
}

// TestResponseWatchQueuedThroughAResume (IMM-2209): the session goes idle
// with the message still queued, so the server resumes it to send it:
// Watch goes on and ends on the message's completion.
func TestResponseWatchQueuedThroughAResume(t *testing.T) {
	queued := `"completed_at":null,"success":null,"queued":true`
	s := &watchServer{statuses: []string{"idle", "idle", "running", "idle"}, visible: []int{6, 6, 6, 11},
		events: replyEvents(t, true),
		messages: []string{
			waitMsg("1", completed) + "," + waitMsg("2", queued),
			waitMsg("1", completed) + "," + waitMsg("2", queued),
			waitMsg("1", completed) + "," + waitMsg("2", ""),
			waitMsg("1", completed) + "," + waitMsg("2", completed),
		}}
	c := s.client(t)
	if err := replyTo(c, "p2", false).Watch(boundedCtx(t), Handlers{}); err != nil {
		t.Errorf("err = %v, want the turn's completion", err)
	}
}

// TestResponseWatchWaitsForTheEvent: the session says the turn completed
// before its event is stored (the live view leads the writes): Watch
// waits for the event and ends on it, rather than on the status.
func TestResponseWatchWaitsForTheEvent(t *testing.T) {
	s := &watchServer{statuses: []string{"idle"}, visible: []int{9, 9, 9, 11},
		events:   replyEvents(t, true),
		messages: []string{waitMsg("1", completed) + "," + waitMsg("2", completed)}}
	c := s.client(t)
	var seqs []int64
	if err := replyTo(c, "p2", false).Watch(boundedCtx(t), anyOnly(&seqs)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seqs, []int64{7, 8, 9, 10}) {
		t.Errorf("delivered %v, want through the completion, 10", seqs)
	}
}

// TestResponseWatchGrace: a completion whose event never arrives (a
// dropped write) is answered from the message after the grace.
func TestResponseWatchGrace(t *testing.T) {
	s := &watchServer{statuses: []string{"idle"}, events: replyEvents(t, true)[:9],
		messages: []string{waitMsg("1", completed) + "," + waitMsg("2", `"completed_at":"2026-11-12T09:30:00Z","success":false,"error":"x","failure":"structured_output_invalid"`)}}
	c := s.client(t)
	err := replyTo(c, "p2", false).Watch(boundedCtx(t), Handlers{})
	var tf *TurnFailedError
	if !errors.As(err, &tf) || tf.Failure != FailureStructuredOutputInvalid || tf.Reason != "x" {
		t.Errorf("err = %v, want the message's failure", err)
	}
}

// TestResponseWatchErrors: a hand-built response has no client, an empty
// prompt id has nothing to find, and a prompt id the session lacks is
// ErrPromptNotFound.
func TestResponseWatchErrors(t *testing.T) {
	if err := (&SendMessageResponse{SessionID: testConv, PromptID: "p1"}).Watch(boundedCtx(t), Handlers{}); err != ErrNoClient {
		t.Errorf("hand-built: %v, want ErrNoClient", err)
	}
	var nilResp *SendMessageResponse
	if err := nilResp.Watch(boundedCtx(t), Handlers{}); err != ErrNoClient {
		t.Errorf("nil: %v, want ErrNoClient", err)
	}
	s := &watchServer{events: replyEvents(t, true)[:2]}
	c := s.client(t)
	if err := replyTo(c, "", false).Watch(boundedCtx(t), Handlers{}); err != ErrNoPromptID {
		t.Errorf("no prompt id: %v, want ErrNoPromptID", err)
	}
	if err := replyTo(c, "p9", false).Watch(boundedCtx(t), Handlers{}); !errors.Is(err, ErrPromptNotFound) {
		t.Errorf("unknown prompt id: %v, want ErrPromptNotFound", err)
	}
}

// TestSendMessageResponseWatches: SendMessage's own answer, for a new
// session and an existing one, carries its client and project, so its
// Watch reads that session's events.
func TestSendMessageResponseWatches(t *testing.T) {
	events := &watchServer{events: replyEvents(t, true)}
	shortenWatch(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "/api/v1/projects/" + testProject + "/sessions"
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == base:
			_, _ = w.Write([]byte(`{"session":` + sessionBody("running") + `,"message":` + waitMsg("1", "") + `}`))
		case r.Method == http.MethodPost && r.URL.Path == base+"/"+testConv+"/messages":
			_, _ = w.Write([]byte(`{"message":` + waitMsg("2", "") + `}`))
		case strings.HasPrefix(r.URL.Path, base+"/"+testConv):
			events.serve(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, nil)
	for _, tc := range []struct {
		session string
		want    []int64
	}{{"", []int64{1, 2, 3, 4, 5}}, {testConv, []int64{7, 8, 9, 10}}} {
		resp, err := c.SendMessage(boundedCtx(t), testProject, SendMessageRequest{SessionID: tc.session, Message: "m"})
		if err != nil {
			t.Fatal(err)
		}
		var seqs []int64
		if err := resp.Watch(boundedCtx(t), anyOnly(&seqs)); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(seqs, tc.want) {
			t.Errorf("session %q: delivered %v, want %v", tc.session, seqs, tc.want)
		}
	}
}
