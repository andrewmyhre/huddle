package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const testToken = "hgo_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// TestWithTokenSendsBearerOnEveryMethod: every method, each of Stream's
// polls included, carries `Authorization: Bearer <token>`, and a Client
// without the option sends no Authorization header at all.
func TestWithTokenSendsBearerOnEveryMethod(t *testing.T) {
	// Each exercise run gets its own server and recorders, so a Stream
	// poll still in flight when its client's context is cancelled lands in
	// that client's recorders and never in the other client's.
	newRecorder := func() (string, *sync.Mutex, map[string][]string, *[]string) {
		t.Helper()
		var mu sync.Mutex
		var streamPolls []string
		auth := map[string][]string{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := r.Method + " " + r.URL.Path
			got := r.Header.Get("Authorization")
			mu.Lock()
			auth[key] = append(auth[key], got)
			if strings.HasSuffix(r.URL.Path, "/events") && r.URL.Query().Get("after_seq") != "9" {
				streamPolls = append(streamPolls, got)
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			base := "/api/v1/projects/" + testProject + "/sessions"
			switch {
			case r.URL.Path == base && r.Method == http.MethodPost:
				w.WriteHeader(201)
				io.WriteString(w, createdJSON())
			case r.URL.Path == base:
				io.WriteString(w, `{"sessions":[]}`)
			case r.URL.Path == base+"/"+testConv+"/messages":
				w.WriteHeader(202)
				io.WriteString(w, `{"message":{"n":2,"prompt_id":"p2"}}`)
			case r.URL.Path == base+"/"+testConv+"/events":
				after, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)
				if after < 2 {
					json.NewEncoder(w).Encode(EventPage{Events: []Event{{Seq: after + 1, Kind: "message"}}, NextAfterSeq: after + 1})
					return
				}
				io.WriteString(w, `{"events":[],"next_after_seq":`+strconv.FormatInt(after, 10)+`}`)
			default:
				io.WriteString(w, `{"session":`+sessionBody("running")+`,"messages":[],"view":null}`)
			}
		}))
		t.Cleanup(srv.Close)
		return srv.URL, &mu, auth, &streamPolls
	}

	exercise := func(c *Client) {
		t.Helper()
		ctx := context.Background()
		if _, err := c.SendMessage(ctx, testProject, SendMessageRequest{Message: "hi"}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.ListSessions(ctx, testProject, 0, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := c.GetSession(ctx, testProject, testConv); err != nil {
			t.Fatal(err)
		}
		if _, err := c.SendMessage(ctx, testProject, SendMessageRequest{SessionID: testConv, Message: "again"}); err != nil {
			t.Fatal(err)
		}
		// ListEvents' own call uses after_seq 9 so it is told apart from
		// Stream's polls.
		if _, err := c.ListEvents(ctx, testProject, testConv, 9); err != nil {
			t.Fatal(err)
		}
		if _, err := c.StopSession(ctx, testProject, testConv); err != nil {
			t.Fatal(err)
		}
		if _, err := c.ListProjectProviders(ctx, testProject); err != nil {
			t.Fatal(err)
		}
		// Stream: two pages of one event each, then empty polls until the
		// context ends.
		sctx, cancel := context.WithCancel(ctx)
		ch := c.Stream(sctx, testProject, testConv, 0)
		for i := 0; i < 2; i++ {
			<-ch
		}
		cancel()
		for range ch {
		}
	}

	tokenURL, tokenMu, tokenAuth, tokenPolls := newRecorder()
	exercise(New(tokenURL, nil, WithToken(testToken)))
	tokenMu.Lock()
	base := "/api/v1/projects/" + testProject + "/sessions"
	for _, k := range []string{
		"POST " + base,
		"GET " + base,
		"GET " + base + "/" + testConv,
		"POST " + base + "/" + testConv + "/messages",
		"GET " + base + "/" + testConv + "/events",
		"POST " + base + "/" + testConv + "/stop",
		"GET /api/v1/projects/" + testProject + "/providers",
	} {
		if len(tokenAuth[k]) == 0 {
			t.Errorf("%s was never called", k)
		}
		for i, got := range tokenAuth[k] {
			if got != "Bearer "+testToken {
				t.Errorf("%s call %d: Authorization = %q, want the bearer token", k, i, got)
			}
		}
	}
	if len(*tokenPolls) < 2 {
		t.Errorf("Stream polled %d times, want at least 2", len(*tokenPolls))
	}
	for i, got := range *tokenPolls {
		if got != "Bearer "+testToken {
			t.Errorf("Stream poll %d: Authorization = %q, want the bearer token", i, got)
		}
	}
	tokenMu.Unlock()

	// A fresh server and recorders for the tokenless client, so a late
	// Stream poll from the token client cannot be counted against it.
	plainURL, plainMu, plainAuth, _ := newRecorder()
	exercise(New(plainURL, nil))
	plainMu.Lock()
	defer plainMu.Unlock()
	if len(plainAuth) == 0 {
		t.Fatal("the tokenless client made no calls")
	}
	for k, vs := range plainAuth {
		for _, v := range vs {
			if v != "" {
				t.Errorf("%s without WithToken sent Authorization %q", k, v)
			}
		}
	}
}

// TestTokenNeverInErrorsOrFormat: the token appears in no APIError, no
// transport error and no fmt rendering of the Client.
func TestTokenNeverInErrorsOrFormat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(401)
		io.WriteString(w, `{"status":401,"detail":"the token is not valid"}`)
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, nil, WithToken(testToken))
	secretPart := strings.TrimPrefix(testToken, "hgo_")
	check := func(what, s string) {
		t.Helper()
		if strings.Contains(s, secretPart) {
			t.Errorf("%s contains the token: %s", what, s)
		}
	}
	_, err := c.GetSession(context.Background(), testProject, testConv)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 401 {
		t.Fatalf("err = %v, want a 401 APIError", err)
	}
	check("APIError", err.Error())
	check("APIError formatted", fmt.Sprintf("%+v %#v", apiErr, apiErr))

	dead := New("http://127.0.0.1:1", nil, WithToken(testToken))
	_, err = dead.GetSession(context.Background(), testProject, testConv)
	if err == nil {
		t.Fatal("expected a transport error")
	}
	check("transport error", err.Error())

	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		check("*Client "+verb, fmt.Sprintf(verb, c))
		check("Client "+verb, fmt.Sprintf(verb, *c))
	}
	// Positive control: the rendering does carry the base URL, so the check
	// above is looking at real output.
	if got := fmt.Sprintf("%+v", c); !strings.Contains(got, srv.URL) || !strings.Contains(got, "auth: token") {
		t.Errorf("Client formats as %q, want its base URL and auth: token", got)
	}
}

// TestMessageCreatedBy: a message's created_by is decoded.
func TestMessageCreatedBy(t *testing.T) {
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages": {status: 202, body: `{"message":{"n":2,"prompt_id":"p2","created_by":"token:acme-app"}}`},
	}}
	out, err := newTestClient(t, f).SendMessage(context.Background(), testProject, SendMessageRequest{SessionID: testConv, Message: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Message.CreatedBy != "token:acme-app" {
		t.Errorf("created_by = %q", out.Message.CreatedBy)
	}
}
