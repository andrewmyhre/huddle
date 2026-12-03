// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

// These tests run the real path: the fake harness binary is built with go
// build, started through the local driver, and dials the hub over TCP with
// the env the driver gives it.

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/runtime/local"
	"github.com/andrewmyhre/huddle/harness/state"
)

var (
	fakeOnce sync.Once
	fakeBin  string
	fakeErr  error
	fakeDir  string
)

func TestMain(m *testing.M) {
	code := m.Run()
	if fakeDir != "" {
		_ = os.RemoveAll(fakeDir)
	}
	os.Exit(code)
}

// fakeHarness builds the fake harness once per test binary.
func fakeHarness(t *testing.T) string {
	t.Helper()
	fakeOnce.Do(func() {
		fakeDir, fakeErr = os.MkdirTemp("", "fakeharness")
		if fakeErr != nil {
			return
		}
		fakeBin = filepath.Join(fakeDir, "fakeharness")
		out, err := exec.Command("go", "build", "-o", fakeBin, "./internal/fakeharness").CombinedOutput()
		if err != nil {
			fakeErr = &buildError{err: err, out: string(out)}
		}
	})
	if fakeErr != nil {
		t.Fatalf("build fake harness: %v", fakeErr)
	}
	return fakeBin
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return e.err.Error() + ": " + e.out }

// lockedLog is a zap logger writing JSON into a buffer tests can read.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedLog) logger() *zap.Logger {
	core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(l), zap.DebugLevel)
	return zap.New(core)
}

// pidDriver wraps the local driver and remembers each launch's pid.
type pidDriver struct {
	*local.Driver
	mu   sync.Mutex
	pids map[string]int
}

func (d *pidDriver) Start(ctx context.Context, id string, spec runtime.Spec, dial runtime.DialInfo) (runtime.Handle, error) {
	h, err := d.Driver.Start(ctx, id, spec, dial)
	if err == nil {
		d.mu.Lock()
		d.pids[id] = h.(interface{ PID() int }).PID()
		d.mu.Unlock()
	}
	return h, err
}

func (d *pidDriver) pid(id string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pids[id]
}

type realHub struct {
	hub    *Hub
	driver *pidDriver
	logs   *lockedLog
}

// startRealHub serves a hub on loopback TCP, with the local driver; hub and
// driver log into the same buffer.
func startRealHub(t *testing.T, opts Options) *realHub {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedLog{}
	d := &pidDriver{Driver: local.New(logs.logger()), pids: map[string]int{}}
	opts.Driver = d
	opts.Addr = lis.Addr().String()
	opts.Logger = logs.logger()
	h := New(opts)
	srv := grpc.NewServer()
	h.Register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return &realHub{hub: h, driver: d, logs: logs}
}

func (r *realHub) launch(t *testing.T, script string, env map[string]string) *Session {
	t.Helper()
	all := map[string]string{"FAKE_SCRIPT": script}
	for k, v := range env {
		all[k] = v
	}
	sess, err := r.hub.Launch(context.Background(), Spec{
		HarnessKind: "fake-harness",
		Command:     []string{fakeHarness(t)},
		Env:         all,
		WorkDir:     t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Stop(context.Background()) })
	return sess
}

// nextEvent waits for an event matching ok, failing on close or timeout.
func nextEvent(t *testing.T, sess *Session, what string, ok func(*harnessv1.FromHarness) bool) *harnessv1.FromHarness {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case m, open := <-sess.Events():
			if !open {
				t.Fatalf("events closed waiting for %s (err %v)", what, sess.EventsErr())
			}
			if ok(m) {
				return m
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func eventuallyIn(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestFakeHarnessPromptTurn(t *testing.T) {
	r := startRealHub(t, Options{})
	sess := r.launch(t, "basic", nil)

	nextEvent(t, sess, "hello", func(m *harnessv1.FromHarness) bool { return m.GetHello() != nil })
	eventuallyIn(t, 5*time.Second, "root idle", func() bool {
		n := sess.View().Agent("root")
		return n != nil && n.State == harnessv1.AgentState_IDLE
	})
	if err := sess.Prompt(context.Background(), "p1", "do the thing"); err != nil {
		t.Fatal(err)
	}
	tc := nextEvent(t, sess, "turn completed", func(m *harnessv1.FromHarness) bool {
		return m.GetAgentEvent().GetTurnCompleted() != nil
	})
	if c := tc.GetAgentEvent().GetTurnCompleted(); c.GetPromptId() != "p1" || !c.GetSuccess() {
		t.Fatalf("turn completed = %v", c)
	}
	eventuallyIn(t, 5*time.Second, "turn in view", func() bool {
		n := sess.View().Agent("root")
		return n != nil && !n.TurnOpen && n.LastTurnSuccess && n.LastMessage == "reply to p1" && n.LastSeq == 5
	})
	v := sess.View()
	if !v.Helloed || v.HarnessKind != "fake-harness" || len(v.Roots) != 1 || v.Roots[0].ID != "root" {
		t.Fatalf("view = %+v", v)
	}
}

func TestFakeHarnessSnapshotOnRequest(t *testing.T) {
	r := startRealHub(t, Options{})
	sess := r.launch(t, "basic", nil)
	eventuallyIn(t, 5*time.Second, "root", func() bool { return sess.View().Agent("root") != nil })
	if err := sess.RequestSnapshot(context.Background(), "req-7"); err != nil {
		t.Fatal(err)
	}
	m := nextEvent(t, sess, "snapshot", func(m *harnessv1.FromHarness) bool { return m.GetSnapshot() != nil })
	if m.GetSnapshot().GetRequestId() != "req-7" || len(m.GetSnapshot().GetAgents()) != 1 {
		t.Fatalf("snapshot = %v", m.GetSnapshot())
	}
}

// TestFakeHarnessReconnect: the fake changes state without telling the
// hub, drops its stream and redials; the only way the view can show the
// new state is the SnapshotRequest the hub sends after the new Hello.
func TestFakeHarnessReconnect(t *testing.T) {
	r := startRealHub(t, Options{})
	sess := r.launch(t, "basic", map[string]string{"FAKE_REDIAL_DELAY": "200ms"})
	eventuallyIn(t, 5*time.Second, "root idle", func() bool {
		n := sess.View().Agent("root")
		return n != nil && n.State == harnessv1.AgentState_IDLE
	})
	if err := sess.Prompt(context.Background(), "p-drop", "drop"); err != nil {
		t.Fatal(err)
	}
	snap := nextEvent(t, sess, "resync snapshot", func(m *harnessv1.FromHarness) bool { return m.GetSnapshot() != nil })
	if snap.GetSnapshot().GetRequestId() == "" {
		t.Fatal("resync snapshot has no request id")
	}
	v := sess.View()
	n := v.Agent("root")
	if n == nil || n.State != harnessv1.AgentState_WORKING || n.LastSeq != 3 || v.Lost {
		t.Fatalf("view after reconnect = %+v (root %+v)", v, n)
	}
	// The new stream is live: a prompt goes through it.
	if err := sess.Prompt(context.Background(), "p2", "after"); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, sess, "turn on new stream", func(m *harnessv1.FromHarness) bool {
		return m.GetAgentEvent().GetTurnCompleted().GetPromptId() == "p2"
	})
}

// TestFakeHarnessKilledMidTool: SIGKILL the harness while the root and its
// sub-agent both run a tool. Nothing may read LOST before the liveness
// timeout has run out since the last message; everything non-terminal
// reads LOST after it, tools included, and nothing reads STOPPED.
func TestFakeHarnessKilledMidTool(t *testing.T) {
	const liveness = time.Second
	const heartbeat = 50 * time.Millisecond
	r := startRealHub(t, Options{LivenessTimeout: liveness})
	sess := r.launch(t, "midtool", map[string]string{"FAKE_HEARTBEAT": heartbeat.String()})

	allLive := func(v viewCheck) bool {
		return v.state("root") == harnessv1.AgentState_WORKING && v.state("child") == harnessv1.AgentState_WORKING && !v.anyToolLost()
	}
	eventuallyIn(t, 5*time.Second, "root and child working with tools", func() bool {
		v := viewCheck{sess.View()}
		return allLive(v) && len(v.Agent("root").Tools) == 1 && len(v.Agent("child").Tools) == 1
	})
	// Heartbeats keep it live well past the liveness timeout.
	heartbeatsFrom := time.Now()
	for end := time.Now().Add(3 * liveness); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if v := (viewCheck{sess.View()}); !allLive(v) || v.Lost {
			t.Fatalf("view went LOST while the harness was alive: %+v", v.View)
		}
	}

	killedAt := time.Now()
	if err := syscall.Kill(r.driver.pid(sess.ID()), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// Nothing may read LOST before the liveness timeout has run out since
	// the last message. That is a negative claim, so the sleep-free form
	// compares two clocks the hub itself keeps: LostSince is the last contact
	// plus the liveness timeout, and the view must not have read LOST before
	// it. The earlier form measured from the moment the test called kill,
	// which assumed the last heartbeat landed within one heartbeat of it; on
	// a loaded runner the test goroutine can stall between the last message
	// and the kill, and LOST then rightly appears sooner than liveness minus
	// one heartbeat after the kill (IMM-2543: 227ms against 250ms).
	var lostAt time.Time
	var lostSince time.Time
	eventuallyIn(t, 5*time.Second, "LOST", func() bool {
		v := viewCheck{sess.View()}
		if v.state("root") == harnessv1.AgentState_LOST || v.state("child") == harnessv1.AgentState_LOST || v.anyToolLost() {
			lostAt = time.Now()
			lostSince = v.LostSince
			return true
		}
		return false
	})
	lastContact := lostSince.Add(-liveness)
	if lostSince.IsZero() {
		// The read that showed LOST was not yet Lost at the tree level.
		t.Fatalf("an agent read LOST at %v but the view was not Lost", lostAt.Sub(killedAt))
	}
	if lostAt.Before(lostSince) {
		t.Fatalf("view read LOST %v before the liveness timeout ran out since the last message", lostSince.Sub(lostAt))
	}
	// LostSince is derived inside the tree from the timeout the hub was
	// configured with, so the checks above alone cannot tell a hub that
	// ignores LivenessTimeout from one that honours it. Tie LostSince minus
	// the CONFIGURED liveness to the test's own clock instead: the last
	// message was a heartbeat that the harness sent at most one interval
	// before the kill, and none can arrive after it. A timeout of half the
	// configured value puts the derived last contact liveness/2 early and a
	// doubled one puts it liveness later, both outside this window. The
	// lower slack is generous (load can stall the test between the last
	// heartbeat and the kill) yet still smaller than liveness/2.
	const stallSlack = 400 * time.Millisecond
	if lastContact.Before(killedAt.Add(-stallSlack)) || lastContact.After(killedAt.Add(heartbeat)) {
		t.Fatalf("LostSince-%v = %v from the kill, want within [-%v, +%v]: the hub is not using the configured liveness timeout", liveness, lastContact.Sub(killedAt), stallSlack, heartbeat)
	}
	if lastContact.Before(heartbeatsFrom) {
		t.Fatalf("last contact %v is before the heartbeat loop began", heartbeatsFrom.Sub(lastContact))
	}
	v := viewCheck{sess.View()}
	root, child := v.Agent("root"), v.Agent("child")
	if !v.Lost || root.State != harnessv1.AgentState_LOST || child.State != harnessv1.AgentState_LOST {
		t.Fatalf("after the timeout: lost=%v root=%v child=%v", v.Lost, root.State, child.State)
	}
	if !root.Tools[0].Lost || !child.Tools[0].Lost || root.Terminal || child.Terminal {
		t.Fatalf("tools not lost or agent faked terminal: root %+v child %+v", root, child)
	}
	if child.ParentID != "root" || len(root.Children) != 1 {
		t.Fatalf("child not under root: %+v", v.View)
	}
	select {
	case <-sess.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done not closed after the harness died")
	}
	if s := (viewCheck{sess.View()}).state("root"); s != harnessv1.AgentState_LOST {
		t.Fatalf("after exit root reads %v, want LOST", s)
	}
}

// viewCheck adds lookups to a view.
type viewCheck struct{ state.View }

func (v viewCheck) state(id string) harnessv1.AgentState {
	if n := v.Agent(id); n != nil {
		return n.State
	}
	return harnessv1.AgentState_AGENT_STATE_UNSPECIFIED
}

func (v viewCheck) anyToolLost() bool {
	var walk func([]*state.Node) bool
	walk = func(ns []*state.Node) bool {
		for _, n := range ns {
			for _, tl := range n.Tools {
				if tl.Lost {
					return true
				}
			}
			if walk(n.Children) {
				return true
			}
		}
		return false
	}
	return walk(v.Roots)
}

// TestFakeHarnessSlowDialStillSaysHello: a dial slower than the heartbeat
// interval must not make the harness send on a stream it has not got yet
// (IMM-2544: that nil dereference killed it with exit status 2 before Hello,
// on a starved CI node). The delay is 20 heartbeat ticks.
func TestFakeHarnessSlowDialStillSaysHello(t *testing.T) {
	t.Parallel()
	r := startRealHub(t, Options{})
	sess := r.launch(t, "basic", map[string]string{"FAKE_HEARTBEAT": "5ms", "FAKE_DIAL_DELAY": "100ms"})
	eventuallyIn(t, 10*time.Second, "root after a slow dial", func() bool { return sess.View().Agent("root") != nil })
}

func TestFakeHarnessNoHelloIsClosed(t *testing.T) {
	r := startRealHub(t, Options{HelloTimeout: 300 * time.Millisecond})
	sess := r.launch(t, "nohello", nil)
	select {
	case <-sess.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the harness was not closed for its missing Hello")
	}
	eventuallyIn(t, 2*time.Second, "close logged", func() bool {
		return strings.Contains(r.logs.String(), "stream ended code=InvalidArgument")
	})
}

func TestFakeHarnessStopKillsProcess(t *testing.T) {
	r := startRealHub(t, Options{})
	sess := r.launch(t, "basic", nil)
	eventuallyIn(t, 5*time.Second, "root", func() bool { return sess.View().Agent("root") != nil })
	pid := r.driver.pid(sess.ID())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sess.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sess.Done():
	default:
		t.Fatal("Done not closed when Stop returned")
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("harness pid %d still exists after Stop", pid)
	}
	if n := sess.View().Agent("root"); n == nil || n.State == harnessv1.AgentState_STOPPED {
		t.Fatalf("Stop faked a state: %+v", n)
	}
}

// TestFakeHarnessGracefulStop: Stop through the real local driver sends
// SIGTERM, so a harness that handles it finishes its agents STOPPED and the
// hub applies that before the session ends; past the liveness timeout the
// root still reads STOPPED, not LOST.
func TestFakeHarnessGracefulStop(t *testing.T) {
	r := startRealHub(t, Options{})
	sess := r.launch(t, "basic", map[string]string{"FAKE_ON_TERM": "finish"})
	eventuallyIn(t, 5*time.Second, "root idle", func() bool {
		n := sess.View().Agent("root")
		return n != nil && n.State == harnessv1.AgentState_IDLE
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	began := time.Now()
	if err := sess.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took >= local.DefaultStopGrace/2 {
		t.Fatalf("Stop took %v: the harness should have exited on SIGTERM", took)
	}
	if n := sess.View().Agent("root"); n == nil || n.State != harnessv1.AgentState_STOPPED {
		t.Fatalf("root after Stop = %+v, want STOPPED", n)
	}
	if n := sess.viewAt(time.Now().Add(time.Minute)).Agent("root"); n == nil || n.State != harnessv1.AgentState_STOPPED {
		t.Fatalf("root past the liveness timeout = %+v, want STOPPED, not LOST", n)
	}
	// It exited 0 on its own, not on the SIGKILL.
	eventuallyIn(t, 2*time.Second, "clean exit logged", func() bool {
		return strings.Contains(r.logs.String(), `"clean":true`)
	})
}

// TestFakeHarnessSecretsNeverLogged: the fake prints an Env secret and its
// hub token on stdout and stderr, and the hub is sent a prompt; neither the
// secret, the token nor the prompt text may reach the logs. The line markers around them must, or the test proves
// nothing.
func TestFakeHarnessSecretsNeverLogged(t *testing.T) {
	const secret = "sk-fake-secret-value-0123456789"
	const promptText = "please keep this prompt text private 7731"
	r := startRealHub(t, Options{})
	sess := r.launch(t, "echoenv", map[string]string{"FAKE_SECRET": secret, "OTHER": "unrelated-config"})
	eventuallyIn(t, 5*time.Second, "root", func() bool { return sess.View().Agent("root") != nil })
	if err := sess.Prompt(context.Background(), "p-secret", promptText); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, sess, "turn", func(m *harnessv1.FromHarness) bool {
		return m.GetAgentEvent().GetTurnCompleted() != nil
	})
	eventuallyIn(t, 5*time.Second, "output logged", func() bool {
		out := r.logs.String()
		return strings.Contains(out, "secret on stdout: *** token: ***") &&
			strings.Contains(out, "secret on stderr: *** token: ***") &&
			strings.Contains(out, "prompt received")
	})
	token := r.tokenFor(sess.ID())
	if len(token) != 43 {
		t.Fatalf("token has length %d, want 43", len(token))
	}
	if err := sess.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	out := r.logs.String()
	for name, v := range map[string]string{"env secret": secret, "token": token, "prompt text": "keep this prompt text private"} {
		if strings.Contains(out, v) {
			t.Fatalf("%s found in logs:\n%s", name, out)
		}
	}
	if !strings.Contains(out, `"text_len":41`) {
		t.Fatalf("prompt length not logged:\n%s", out)
	}
}

func (r *realHub) tokenFor(id string) string {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	if l := r.hub.launches[id]; l != nil {
		return l.token
	}
	return ""
}
