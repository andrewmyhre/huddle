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

func ctxHello(capable bool) *harnessv1.FromHarness {
	m := helloMsg()
	m.GetHello().Capabilities.LiveSessionContext = capable
	return m
}

// A document set before a harness attaches reaches it right after Attached,
// a later one replaces it on the live stream (IMM-2776).
func TestSessionContextSentAfterAttachedAndOnChange(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.SetSessionContext(context.Background(), "one\n"); err != nil {
		t.Fatalf("before attach: %v", err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, ctxHello(true))
	recvAttached(t, s, map[string]uint64{})
	if err := sess.InterruptTurn(context.Background(), "t-first"); err != nil {
		t.Fatal(err)
	}
	if got := recvTo(t, s, 2*time.Second).GetSessionContext().GetMarkdown(); got != "one\n" {
		t.Fatalf("first message after Attached = %q, want the document", got)
	}
	if m := recvTo(t, s, 2*time.Second); m.GetInterruptTurn() == nil {
		t.Fatalf("second message = %v, want the sentinel", m)
	}
	if !sess.LiveSessionContextSupported() {
		t.Fatal("LiveSessionContextSupported = false after a capable Hello")
	}
	if err := sess.SetSessionContext(context.Background(), "two\n"); err != nil {
		t.Fatal(err)
	}
	if got := recvTo(t, s, 2*time.Second).GetSessionContext().GetMarkdown(); got != "two\n" {
		t.Fatalf("live push = %q, want the replacement", got)
	}
}

// A harness without live_session_context is sent nothing, before or after
// Attached.
func TestSessionContextNotSentWithoutCapability(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.SetSessionContext(context.Background(), "one\n"); err != nil {
		t.Fatal(err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, ctxHello(false))
	recvAttached(t, s, map[string]uint64{})
	if err := sess.SetSessionContext(context.Background(), "two\n"); err != nil {
		t.Fatal(err)
	}
	if sess.LiveSessionContextSupported() {
		t.Fatal("LiveSessionContextSupported = true for a harness that did not say so")
	}
	if err := sess.InterruptTurn(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	if got := recvTo(t, s, 2*time.Second); got.GetSessionContext() != nil || got.GetInterruptTurn() == nil {
		t.Fatalf("next message = %v, want only the InterruptTurn", got)
	}
}

// A document over the byte budget is refused, exactly the budget is taken,
// and the refused one does not replace the kept document.
func TestSessionContextByteBudget(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.SetSessionContext(context.Background(), "kept\n"); err != nil {
		t.Fatal(err)
	}
	err = sess.SetSessionContext(context.Background(), strings.Repeat("x", MaxSessionContextBytes+1))
	if !errors.Is(err, ErrSessionContextTooLarge) {
		t.Fatalf("over the budget: err = %v, want ErrSessionContextTooLarge", err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, ctxHello(true))
	recvAttached(t, s, map[string]uint64{})
	// A sentinel sent now arrives after the document, so a document that was
	// never sent fails on the order, not on a receive timeout.
	if err := sess.InterruptTurn(context.Background(), "sentinel"); err != nil {
		t.Fatal(err)
	}
	if got := recvTo(t, s, 2*time.Second).GetSessionContext().GetMarkdown(); got != "kept\n" {
		t.Fatalf("after a refusal the harness got %q, want the kept document", got)
	}
	if m := recvTo(t, s, 2*time.Second); m.GetInterruptTurn() == nil {
		t.Fatalf("second message = %v, want the sentinel", m)
	}
	exact := strings.Repeat("y", MaxSessionContextBytes)
	if err := sess.SetSessionContext(context.Background(), exact); err != nil {
		t.Fatalf("exactly the budget: %v", err)
	}
	if got := recvTo(t, s, 2*time.Second).GetSessionContext().GetMarkdown(); got != exact {
		t.Fatalf("exact-budget document not delivered whole (len %d)", len(got))
	}
}

// A document set on an ended session is refused.
func TestSessionContextRefusedAfterEnd(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	sess.mu.Lock()
	sess.ended = true
	sess.mu.Unlock()
	if err := sess.SetSessionContext(context.Background(), "x"); err != ErrNotConnected {
		t.Fatalf("after end = %v, want ErrNotConnected", err)
	}
}
