// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import (
	"context"
	"errors"
	"testing"
	"time"
)

// CompactContext (IMM-2455) reaches the harness on the stream with the
// request id whole, and is refused before a stream is attached or without a
// request id.
func TestCompactContext(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.CompactContext(context.Background(), "compact-1"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("CompactContext before attach = %v, want ErrNotConnected", err)
	}
	if err := sess.CompactContext(context.Background(), ""); !errors.Is(err, ErrInvalidCompact) {
		t.Fatalf("CompactContext with no request id = %v, want ErrInvalidCompact", err)
	}
	token := th.driver.dial(sess.ID()).Token
	s := th.attach(t, sess.ID(), token)
	send(t, s, helloMsg())
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	recvAttached(t, s, map[string]uint64{})

	if err := sess.CompactContext(context.Background(), "compact-1"); err != nil {
		t.Fatalf("CompactContext: %v", err)
	}
	got := recvTo(t, s, 2*time.Second)
	if c := got.GetCompactContext(); c == nil || c.GetRequestId() != "compact-1" {
		t.Fatalf("message on stream = %v, want CompactContext compact-1", got)
	}
}
