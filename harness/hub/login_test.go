// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// SendLoginCode (IMM-2961) reaches the login harness on the stream whole, is
// refused before a stream is attached or for an empty code, and the code is
// in no log line. The LoginUrl and LoginResult the harness sends come out on
// Events like any other message.
func TestSendLoginCode(t *testing.T) {
	logs := &lockedLog{}
	th := startHub(t, withLogger(logs.logger()))
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	const code = "SECRETc0de-9f8e#state-1a2b"
	if err := sess.SendLoginCode(context.Background(), code); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("SendLoginCode before attach = %v, want ErrNotConnected", err)
	}
	if err := sess.SendLoginCode(context.Background(), ""); !errors.Is(err, ErrInvalidLoginCode) {
		t.Fatalf("SendLoginCode with no code = %v, want ErrInvalidLoginCode", err)
	}
	token := th.driver.dial(sess.ID()).Token
	s := th.attach(t, sess.ID(), token)
	send(t, s, helloMsg())
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	recvAttached(t, s, map[string]uint64{})

	send(t, s, &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_LoginUrl{LoginUrl: &harnessv1.LoginUrl{Url: "https://claude.com/cai/oauth/authorize?x=1"}}})
	if got := nextFrom(t, sess, func(m *harnessv1.FromHarness) bool { return m.GetLoginUrl() != nil }); got.GetLoginUrl().GetUrl() != "https://claude.com/cai/oauth/authorize?x=1" {
		t.Fatalf("LoginUrl on Events = %v", got)
	}

	if err := sess.SendLoginCode(context.Background(), code); err != nil {
		t.Fatalf("SendLoginCode: %v", err)
	}
	got := recvTo(t, s, 2*time.Second)
	if lc := got.GetLoginCode(); lc == nil || lc.GetCode() != code {
		t.Fatalf("message on stream = %v, want LoginCode with the code whole", got)
	}

	send(t, s, &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_LoginResult{LoginResult: &harnessv1.LoginResult{Success: true, AccountEmail: "a@example.com"}}})
	if r := nextFrom(t, sess, func(m *harnessv1.FromHarness) bool { return m.GetLoginResult() != nil }).GetLoginResult(); !r.GetSuccess() || r.GetAccountEmail() != "a@example.com" {
		t.Fatalf("LoginResult on Events = %v", r)
	}

	out := logs.String()
	// Positive control: the relay itself is logged, so the log is being read.
	if !strings.Contains(out, "hub: login code relayed") {
		t.Fatalf("no relay line in the log; the capture is not working:\n%s", out)
	}
	for _, part := range []string{code, "SECRETc0de", "state-1a2b"} {
		if strings.Contains(out, part) {
			t.Fatalf("the log holds %q:\n%s", part, out)
		}
	}
}

// nextFrom reads sess's Events until ok matches, failing after 2s.
func nextFrom(t *testing.T, sess *Session, ok func(*harnessv1.FromHarness) bool) *harnessv1.FromHarness {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case m, open := <-sess.Events():
			if !open {
				t.Fatal("Events closed")
			}
			if ok(m) {
				return m
			}
		case <-deadline:
			t.Fatal("no matching event within 2s")
		}
	}
}
