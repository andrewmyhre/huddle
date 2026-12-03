// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

func rulesHello(capable bool) *harnessv1.FromHarness {
	m := helloMsg()
	m.GetHello().Capabilities.ProjectPermissionRules = capable
	return m
}

func rule(tool, content string) *harnessv1.PermissionRule {
	return &harnessv1.PermissionRule{ToolName: tool, RuleContent: content}
}

// Rules set before a harness attaches reach it right after Attached; rules
// set later reach the live stream at once and replace the list, so a rule
// deleted mid-session is gone from the next message (IMM-2417).
func TestPermissionRulesSentAfterAttachedAndOnChange(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.SetPermissionRules(context.Background(), []*harnessv1.PermissionRule{rule("Bash", "npm test:*"), rule("Read", "")}); err != nil {
		t.Fatalf("SetPermissionRules before attach: %v", err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, rulesHello(true))
	recvAttached(t, s, map[string]uint64{})
	got := recvTo(t, s, 2*time.Second).GetPermissionRules()
	if got == nil || len(got.GetRules()) != 2 || got.GetRules()[0].GetToolName() != "Bash" || got.GetRules()[0].GetRuleContent() != "npm test:*" {
		t.Fatalf("rules after Attached = %v, want Bash(npm test:*) and Read", got)
	}
	if !sess.ProjectPermissionRulesSupported() {
		t.Fatal("ProjectPermissionRulesSupported = false after a capable Hello")
	}

	if err := sess.SetPermissionRules(context.Background(), []*harnessv1.PermissionRule{rule("Read", "")}); err != nil {
		t.Fatalf("SetPermissionRules mid-session: %v", err)
	}
	got = recvTo(t, s, 2*time.Second).GetPermissionRules()
	if got == nil || len(got.GetRules()) != 1 || got.GetRules()[0].GetToolName() != "Read" {
		t.Fatalf("rules after delete = %v, want only Read", got)
	}
	if err := sess.SetPermissionRules(context.Background(), nil); err != nil {
		t.Fatalf("clear: %v", err)
	}
	got = recvTo(t, s, 2*time.Second).GetPermissionRules()
	if got == nil || len(got.GetRules()) != 0 {
		t.Fatalf("rules after clear = %v, want an empty list", got)
	}
}

// A harness that does not advertise project_permission_rules is sent
// nothing, and the hub says it is unsupported.
func TestPermissionRulesNotSentWithoutCapability(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.SetPermissionRules(context.Background(), []*harnessv1.PermissionRule{rule("Read", "")}); err != nil {
		t.Fatalf("SetPermissionRules: %v", err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, rulesHello(false))
	recvAttached(t, s, map[string]uint64{})
	if err := sess.SetPermissionRules(context.Background(), []*harnessv1.PermissionRule{}); err != nil {
		t.Fatalf("SetPermissionRules: %v", err)
	}
	if sess.ProjectPermissionRulesSupported() {
		t.Fatal("ProjectPermissionRulesSupported = true for a harness that did not say so")
	}
	// Nothing follows Attached: the next message is the one we provoke.
	if err := sess.InterruptTurn(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	if got := recvTo(t, s, 2*time.Second); got.GetPermissionRules() != nil || got.GetInterruptTurn() == nil {
		t.Fatalf("next message = %v, want only the InterruptTurn", got)
	}
}

// A prompt is held back until the harness has had its Attached and the
// project's rules, so its first tool call is decided by them (IMM-2417).
func TestPromptWaitsForTheRulesToBeSent(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	actx, acancel := context.WithCancelCause(context.Background())
	rec := &recStream{}
	st := &attach{stream: rec, ctx: actx, cancel: acancel, quit: make(chan struct{}), ready: make(chan struct{})}
	sess.mu.Lock()
	sess.live = st
	sess.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := sess.Prompt(ctx, "p1", "hello"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Prompt before the stream is ready = %v, want it to wait (deadline exceeded)", err)
	}
	if n := rec.count(); n != 0 {
		t.Fatalf("%d messages reached the harness before the stream was ready, want none", n)
	}
	// A stream that ends while a prompt waits releases it with an error.
	done := make(chan error, 1)
	go func() { done <- sess.Prompt(context.Background(), "p2", "hello") }()
	time.Sleep(20 * time.Millisecond)
	st.cancel(errStopped)
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotConnected) {
			t.Fatalf("Prompt on a stream that ended = %v, want ErrNotConnected", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Prompt stayed blocked on a stream that ended")
	}
}

// recStream records what is sent to the harness; the rest of the stream is
// never used by the test.
type recStream struct {
	grpc.ServerStream
	mu   sync.Mutex
	sent []*harnessv1.ToHarness
}

func (r *recStream) Send(m *harnessv1.ToHarness) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, m)
	return nil
}

func (r *recStream) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sent)
}

func (r *recStream) Recv() (*harnessv1.FromHarness, error) { return nil, errors.New("not used") }

// A session that has ended takes no rules.
func TestPermissionRulesRefusedOnceEnded(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	sess.markDone()
	if err := sess.SetPermissionRules(context.Background(), []*harnessv1.PermissionRule{rule("Read", "")}); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("SetPermissionRules after the session ended = %v, want ErrNotConnected", err)
	}
}

// A change that lands between the handler reading the list after Attached
// and sending it must be the last list the harness gets, not the older one
// the handler read (IMM-2417). The hook starts the change at exactly that
// point and gives it time to send first, were it not made to wait.
func TestPermissionRulesChangeDuringAttachIsSentLast(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.SetPermissionRules(context.Background(), []*harnessv1.PermissionRule{rule("Bash", "old")}); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	sess.afterRulesRead = func() {
		once.Do(func() {
			go func() {
				_ = sess.SetPermissionRules(context.Background(), []*harnessv1.PermissionRule{rule("Bash", "new")})
			}()
			time.Sleep(150 * time.Millisecond)
		})
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, rulesHello(true))
	recvAttached(t, s, map[string]uint64{})
	var last string
	deadline := time.After(2 * time.Second)
	for last != "new" {
		select {
		case <-deadline:
			t.Fatalf("the newest list never arrived; last seen %q", last)
		default:
		}
		got := recvTo(t, s, 2*time.Second).GetPermissionRules()
		if got == nil || len(got.GetRules()) != 1 {
			t.Fatalf("message = %v, want a one-rule list", got)
		}
		last = got.GetRules()[0].GetRuleContent()
	}
	// Nothing older follows it, even after the handler's own send has had time to run.
	time.Sleep(300 * time.Millisecond)
	if err := sess.InterruptTurn(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	if got := recvTo(t, s, 2*time.Second); got.GetInterruptTurn() == nil {
		t.Fatalf("after the newest list came %v, want only the InterruptTurn marker", got)
	}
}
