// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/state"
)

// hubAddr is the dial address handed to the driver; tests compare against it.
const hubAddr = "hub.test:443"

// bidiStream is the generic client stream type for Attach.
type bidiStream = grpc.BidiStreamingClient[harnessv1.FromHarness, harnessv1.ToHarness]

// ---------------------------------------------------------------------------
// fakes
// ---------------------------------------------------------------------------

// fakeDriver implements runtime.RuntimeDriver, recording the dial infos it is
// asked with and handing out handles the tests can drive.
type fakeDriver struct {
	mu       sync.Mutex
	handles  map[string]*fakeHandle
	dials    map[string]runtime.DialInfo
	startErr error
}

func (d *fakeDriver) Start(_ context.Context, launchID string, _ runtime.Spec, dial runtime.DialInfo) (runtime.Handle, error) {
	if d.startErr != nil {
		return nil, d.startErr
	}
	h := &fakeHandle{exited: make(chan error, 1)}
	d.mu.Lock()
	d.handles[launchID] = h
	d.dials[launchID] = dial
	d.mu.Unlock()
	return h, nil
}

func (d *fakeDriver) handle(launchID string) *fakeHandle {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.handles[launchID]
}

func (d *fakeDriver) dial(launchID string) runtime.DialInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dials[launchID]
}

// fakeHandle implements runtime.Handle.
type fakeHandle struct {
	stopOnce sync.Once
	stopped  atomic.Bool
	exited   chan error
	// onStop, if set, runs as the first Stop begins, before the handle
	// reports the harness gone: what a harness does when it gets SIGTERM.
	onStop func()
}

func (h *fakeHandle) Stop(_ context.Context) error {
	h.stopped.Store(true)
	h.stopOnce.Do(func() {
		if h.onStop != nil {
			h.onStop()
		}
		close(h.exited)
	})
	return nil
}

func (h *fakeHandle) Exited() <-chan error { return h.exited }

// exit simulates the harness dying on its own, e.g. a SIGKILL: the exited
// channel closes without Stop ever being called.
func (h *fakeHandle) exit() { h.stopOnce.Do(func() { close(h.exited) }) }

// ---------------------------------------------------------------------------
// harness-side message builders
// ---------------------------------------------------------------------------

func helloMsg() *harnessv1.FromHarness {
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{
		HarnessId:      "h1",
		HarnessKind:    "fake-harness",
		HarnessVersion: "0.9",
		Capabilities: &harnessv1.Capabilities{
			SubagentTools: true, SubagentState: true, ExactParentLinks: true,
		},
	}}}
}

func heartbeatMsg() *harnessv1.FromHarness {
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Heartbeat{Heartbeat: &harnessv1.Heartbeat{}}}
}

func startMsg(id string) *harnessv1.FromHarness {
	ev := &harnessv1.AgentEvent{AgentId: id, Seq: 1}
	ev.Kind = &harnessv1.AgentEvent_AgentStarted{AgentStarted: &harnessv1.AgentStarted{
		Name: "name-" + id, Model: "model", Provider: "prov",
	}}
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}}
}

func stateMsg(id string, seq uint64, s harnessv1.AgentState) *harnessv1.FromHarness {
	ev := &harnessv1.AgentEvent{AgentId: id, Seq: seq}
	ev.Kind = &harnessv1.AgentEvent_StateChanged{StateChanged: &harnessv1.StateChanged{State: s}}
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}}
}

func permissionMsg(id string, seq uint64, reqID, toolCall, tool string) *harnessv1.FromHarness {
	ev := &harnessv1.AgentEvent{AgentId: id, Seq: seq}
	ev.Kind = &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: &harnessv1.PermissionRequested{
		RequestId: reqID, ToolCallId: toolCall, ToolName: tool, InputJson: `{"command":"rm -rf /"}`,
	}}
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}}
}

func resolvedMsg(id string, seq uint64, reqID string, outcome harnessv1.PermissionOutcome) *harnessv1.FromHarness {
	ev := &harnessv1.AgentEvent{AgentId: id, Seq: seq}
	ev.Kind = &harnessv1.AgentEvent_PermissionResolved{PermissionResolved: &harnessv1.PermissionResolved{
		RequestId: reqID, Outcome: outcome,
	}}
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}}
}

// permHelloMsg is helloMsg advertising permission_requests (IMM-2063).
func permHelloMsg() *harnessv1.FromHarness {
	m := helloMsg()
	m.GetHello().Capabilities.PermissionRequests = true
	return m
}

func snapshotMsg(reqID string, nodes ...*harnessv1.AgentNode) *harnessv1.FromHarness {
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Snapshot{Snapshot: &harnessv1.Snapshot{
		RequestId: reqID, Agents: nodes,
	}}}
}

// ---------------------------------------------------------------------------
// hub + fake-harness client plumbing
// ---------------------------------------------------------------------------

type option func(*Options)

func withEventBuffer(n int) option        { return func(o *Options) { o.EventBuffer = n } }
func withLiveness(d time.Duration) option { return func(o *Options) { o.LivenessTimeout = d } }
func withLogger(l *zap.Logger) option     { return func(o *Options) { o.Logger = l } }

// testHub holds the hub under test plus the fake harness client side.
type testHub struct {
	hub    *Hub
	driver *fakeDriver
	client harnessv1.HarnessHubClient
}

// startHub brings up a hub on a bufconn gRPC server and a client that plays
// the role of the harness process.
func startHub(t *testing.T, opts ...option) *testHub {
	t.Helper()
	driver := &fakeDriver{handles: make(map[string]*fakeHandle), dials: make(map[string]runtime.DialInfo)}
	o := Options{
		Driver:          driver,
		Addr:            hubAddr,
		HelloTimeout:    400 * time.Millisecond,
		LivenessTimeout: 400 * time.Millisecond,
	}
	for _, f := range opts {
		f(&o)
	}
	h := New(o)
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	h.Register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		// The Claude harness's client (connect-node) reads messages of up to
		// 4 GiB; grpc-go's own default of 4 MiB would refuse a prompt with
		// images that the real harness takes (IMM-2220).
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20)),
	)
	if err != nil {
		t.Fatalf("dial hub: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &testHub{hub: h, driver: driver, client: harnessv1.NewHarnessHubClient(conn)}
}

// attach opens an Attach stream carrying launch-id and token metadata.
func (th *testHub) attach(t *testing.T, launchID, token string) bidiStream {
	t.Helper()
	return th.attachCtx(t, metadata.Pairs("huddle-launch-id", launchID, "authorization", "Bearer "+token))
}

// attachNoAuth opens an Attach stream with no metadata at all.
func (th *testHub) attachNoAuth(t *testing.T) bidiStream {
	t.Helper()
	return th.attachCtx(t, metadata.MD{})
}

func (th *testHub) attachCtx(t *testing.T, md metadata.MD) bidiStream {
	t.Helper()
	ctx := metadata.NewOutgoingContext(context.Background(), md)
	s, err := th.client.Attach(ctx)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	return s
}

// launchAndHello attaches the fake harness to a freshly launched session and
// sends its hello, returning the stream.
func (th *testHub) launchAndHello(t *testing.T) (*Session, bidiStream) {
	t.Helper()
	sess, err := th.hub.Launch(context.Background(), Spec{HarnessKind: "fake-harness"})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, helloMsg())
	return sess, s
}

// ---------------------------------------------------------------------------
// small helpers
// ---------------------------------------------------------------------------

func send(t *testing.T, s bidiStream, m *harnessv1.FromHarness) {
	t.Helper()
	if err := s.SendMsg(m); err != nil {
		t.Fatalf("send harness message: %v", err)
	}
}

// recvTo waits for the next hub->harness message with a deadline.
func recvTo(t *testing.T, s bidiStream, timeout time.Duration) *harnessv1.ToHarness {
	t.Helper()
	type res struct {
		m   *harnessv1.ToHarness
		err error
	}
	ch := make(chan res, 1)
	go func() {
		var m harnessv1.ToHarness
		ch <- res{&m, s.RecvMsg(&m)}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("recv hub message: %v", r.err)
		}
		return r.m
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for a hub message")
		return nil
	}
}

// recvAttached reads the hub's Attached acknowledgement on s and checks its
// applied seqs. The hub sends it first on every accepted stream, before a
// SnapshotRequest or Prompt, so tests that read a later message must drain
// it.
func recvAttached(t *testing.T, s bidiStream, want map[string]uint64) {
	t.Helper()
	got := recvTo(t, s, 2*time.Second)
	a := got.GetAttached()
	if a == nil {
		t.Fatalf("first hub message = %v, want Attached", got)
	}
	if !maps.Equal(a.GetAppliedSeq(), want) {
		t.Fatalf("Attached applied seq = %v, want %v", a.GetAppliedSeq(), want)
	}
}

// streamErr waits for the stream to end and returns its terminal error.
func streamErr(t *testing.T, s bidiStream, timeout time.Duration) error {
	t.Helper()
	ch := make(chan error, 1)
	go func() {
		var m harnessv1.FromHarness
		ch <- s.RecvMsg(&m)
	}()
	select {
	case err := <-ch:
		return err
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for the stream to end")
		return nil
	}
}

// recvEvent waits for the next published session event.
func recvEvent(t *testing.T, sess *Session) *harnessv1.FromHarness {
	t.Helper()
	select {
	case m, ok := <-sess.Events():
		if !ok {
			t.Fatal("event channel closed unexpectedly")
		}
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a session event")
		return nil
	}
}

// waitFor polls cond until it holds or the time budget runs out.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	st, _ := status.FromError(err)
	if st.Code() != want {
		t.Fatalf("status = %v, want %v (err=%v)", st.Code(), want, err)
	}
}

// ---------------------------------------------------------------------------
// tests
// ---------------------------------------------------------------------------

func TestLaunchHelloAndEvents(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t)

	if sess.ID() == "" {
		t.Fatal("session has no id")
	}
	if d := th.driver.dial(sess.ID()); d.Addr != hubAddr || d.Token == "" {
		t.Fatalf("driver dial info = %+v", d)
	}

	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	v := sess.View()
	if v.HarnessID != "h1" || v.HarnessKind != "fake-harness" || v.HarnessVersion != "0.9" {
		t.Fatalf("hello identity = %q %q %q", v.HarnessID, v.HarnessKind, v.HarnessVersion)
	}
	if !v.Capabilities.SubagentTools || !v.Capabilities.SubagentState || !v.Capabilities.ExactParentLinks {
		t.Fatalf("capabilities not recorded: %+v", v.Capabilities)
	}
	if v.Lost {
		t.Fatal("view reports lost right after contact")
	}

	send(t, s, startMsg("a1"))
	send(t, s, stateMsg("a1", 2, harnessv1.AgentState_WORKING))
	waitFor(t, "agent working", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && n.State == harnessv1.AgentState_WORKING
	})
	v = sess.View()
	if n := v.Agent("a1"); n == nil || n.LastSeq != 2 || n.Name != "name-a1" || len(v.Roots) != 1 || v.Roots[0].ID != "a1" {
		t.Fatalf("agent a1 not as expected: %+v", v)
	}

	// The Hello and both agent events were published, in order.
	if m0 := recvEvent(t, sess); m0.GetHello().GetHarnessId() != "h1" {
		t.Fatalf("first published event = %v, want the Hello", m0)
	}
	m1 := recvEvent(t, sess)
	if m1.GetAgentEvent().GetAgentId() != "a1" || m1.GetAgentEvent().GetSeq() != 1 {
		t.Fatalf("first published event = %v", m1)
	}
	m2 := recvEvent(t, sess)
	ev2 := m2.GetAgentEvent()
	sc, ok := ev2.GetKind().(*harnessv1.AgentEvent_StateChanged)
	if ev2.GetSeq() != 2 || !ok || sc.StateChanged.GetState() != harnessv1.AgentState_WORKING {
		t.Fatalf("second published event = %v", m2)
	}
}

func TestAttachAuth(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	token := th.driver.dial(sess.ID()).Token

	other, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	otherToken := th.driver.dial(other.ID()).Token
	stopped, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	stoppedToken := th.driver.dial(stopped.ID()).Token
	if err := stopped.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if len(token) != 43 || token == otherToken {
		t.Fatalf("token %q is not a fresh 32-byte base64url value", token)
	}

	cases := []struct {
		name   string
		attach func() bidiStream
	}{
		{"wrong token", func() bidiStream { return th.attach(t, sess.ID(), "not-the-token") }},
		{"unknown launch", func() bidiStream { return th.attach(t, "other-launch", token) }},
		{"token of another launch", func() bidiStream { return th.attach(t, sess.ID(), otherToken) }},
		{"empty token", func() bidiStream { return th.attach(t, sess.ID(), "") }},
		{"empty launch and token", func() bidiStream { return th.attach(t, "", "") }},
		{"stopped session", func() bidiStream { return th.attach(t, stopped.ID(), stoppedToken) }},
		{"no metadata", func() bidiStream { return th.attachNoAuth(t) }},
	}
	var msgs []string
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := streamErr(t, tc.attach(), 2*time.Second)
			wantCode(t, err, codes.Unauthenticated)
			msgs = append(msgs, status.Convert(err).Message())
		})
	}
	for i, m := range msgs {
		if m != msgs[0] {
			t.Fatalf("refusal %d says %q, refusal 0 says %q: the message must not reveal which check failed", i, m, msgs[0])
		}
	}

	// The real token still works, so the refusals above were not a broken
	// hub (positive control).
	s := th.attach(t, sess.ID(), token)
	send(t, s, helloMsg())
	waitFor(t, "hello applied with the right token", func() bool { return sess.View().Helloed })
}

func TestFirstMessageMustBeHello(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	token := th.driver.dial(sess.ID()).Token

	t.Run("non-hello first", func(t *testing.T) {
		s := th.attach(t, sess.ID(), token)
		send(t, s, heartbeatMsg())
		wantCode(t, streamErr(t, s, 2*time.Second), codes.InvalidArgument)
	})

	t.Run("hello timeout", func(t *testing.T) {
		s := th.attach(t, sess.ID(), token)
		// No message at all: the hub must abort on its hello timeout.
		wantCode(t, streamErr(t, s, 2*time.Second), codes.InvalidArgument)
	})
}

func TestReconnectRequestsSnapshot(t *testing.T) {
	log, err := zap.NewDevelopment()
	if err != nil {
		t.Fatal(err)
	}
	th := startHub(t, withLogger(log))
	sess, s1 := th.launchAndHello(t)
	_ = s1 // first stream stays idle; the second stream supersedes it
	// launchAndHello returns as soon as the send succeeds; wait until the
	// hub has applied stream 1's Hello so that stream 2 is strictly the
	// newer attach regardless of gRPC's handler scheduling order.
	waitFor(t, "hello applied on first stream", func() bool { return sess.View().Helloed })

	s2 := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s2, helloMsg())
	// The hub acknowledges the stream before it asks for the snapshot; the
	// first stream applied no events, so no agent has a seq.
	recvAttached(t, s2, map[string]uint64{})

	req := recvTo(t, s2, 2*time.Second)
	sr := req.GetSnapshotRequest()
	if sr == nil || sr.GetRequestId() == "" {
		t.Fatalf("second stream did not receive a SnapshotRequest: %v", req)
	}

	// Answer it; the snapshot replaces the tree.
	node := &harnessv1.AgentNode{
		AgentId: "a1", Name: "a1", Model: "m", Provider: "p",
		State: harnessv1.AgentState_WORKING, LastSeq: 5,
	}
	send(t, s2, snapshotMsg(sr.GetRequestId(), node))
	waitFor(t, "snapshot applied", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && n.State == harnessv1.AgentState_WORKING && n.LastSeq == 5
	})

	// Events after the snapshot continue in sequence.
	send(t, s2, stateMsg("a1", 6, harnessv1.AgentState_IDLE))
	waitFor(t, "post-snapshot event", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && n.State == harnessv1.AgentState_IDLE && n.LastSeq == 6
	})
}

func TestPromptAndSnapshotRequest(t *testing.T) {
	th := startHub(t)
	t.Log("step: hub started")
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	t.Log("step: launched")

	if err := sess.Prompt(context.Background(), "p0", "hi"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("Prompt before attach = %v, want ErrNotConnected", err)
	}
	if err := sess.RequestSnapshot(context.Background(), "r0"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("RequestSnapshot before attach = %v, want ErrNotConnected", err)
	}
	t.Log("step: pre-attach refusal OK")

	token := th.driver.dial(sess.ID()).Token
	t.Log("step: calling attach")
	s := th.attach(t, sess.ID(), token)
	t.Log("step: attached")
	send(t, s, helloMsg())
	t.Log("step: hello sent")
	// The handler attaches the stream before applying the hello, so this
	// also orders the test after attachStream.
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	t.Log("step: hello applied")
	recvAttached(t, s, map[string]uint64{})
	t.Log("step: attached acked")

	if err := sess.Prompt(context.Background(), "p1", "hello world"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	t.Log("step: prompt p1 sent")
	got := recvTo(t, s, 2*time.Second)
	if p := got.GetPrompt(); p == nil || p.GetPromptId() != "p1" || p.GetText() != "hello world" || p.GetOutputSchema() != nil {
		t.Fatalf("prompt on stream = %v", got)
	}
	t.Log("step: prompt echoed")

	// IMM-2191: an output schema reaches the harness on the prompt, whole.
	schema, err := structpb.NewStruct(map[string]any{"type": "object", "required": []any{"n"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Prompt(context.Background(), "p2", "structured", WithOutputSchema(schema)); err != nil {
		t.Fatalf("Prompt with schema: %v", err)
	}
	got = recvTo(t, s, 2*time.Second)
	if p := got.GetPrompt(); p == nil || p.GetPromptId() != "p2" || !proto.Equal(p.GetOutputSchema(), schema) {
		t.Fatalf("structured prompt on stream = %v", got)
	}
	t.Log("step: structured prompt echoed")

	// IMM-2220: images reach the harness on the prompt, bytes and media
	// types whole and in order. 5 MiB, past gRPC's 4 MiB default receive
	// size, so a lowered send or receive limit on either side fails here.
	big := make([]byte, 5<<20)
	for i := range big {
		big[i] = byte(i)
	}
	images := []*harnessv1.PromptAttachment{
		{MediaType: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}, Name: "a.png", Inline: true},
		{MediaType: "application/zip", Data: big, Name: "b.zip"},
	}
	if err := sess.Prompt(context.Background(), "p3", "two pages", WithAttachments(images)); err != nil {
		t.Fatalf("Prompt with images: %v", err)
	}
	got = recvTo(t, s, 5*time.Second)
	if p := got.GetPrompt(); p == nil || p.GetPromptId() != "p3" || len(p.GetAttachments()) != 2 ||
		!proto.Equal(p.GetAttachments()[0], images[0]) || !proto.Equal(p.GetAttachments()[1], images[1]) {
		t.Fatalf("prompt with images on stream: id %q, %d images", got.GetPrompt().GetPromptId(), len(got.GetPrompt().GetAttachments()))
	}
	t.Log("step: prompt with images echoed")

	if err := sess.RequestSnapshot(context.Background(), "req-42"); err != nil {
		t.Fatalf("RequestSnapshot: %v", err)
	}
	t.Log("step: snapshot request sent")
	got = recvTo(t, s, 2*time.Second)
	if sr := got.GetSnapshotRequest(); sr == nil || sr.GetRequestId() != "req-42" {
		t.Fatalf("snapshot request on stream = %v", got)
	}
	t.Log("step: snapshot request echoed")
}

// IMM-2063: the hub forwards a decision for a held PermissionRequested to the
// harness and records the answer; the request stays listed, answered, until
// the harness's PermissionResolved closes it. A stale or duplicate decision
// is refused with ErrNotPending.
func TestRespondPermission(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}

	// A decision that names no request is invalid; a valid one is refused
	// before the stream has attached.
	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{Allow: true}); !errors.Is(err, ErrInvalidDecision) {
		t.Fatalf("RespondPermission(no id) = %v, want ErrInvalidDecision", err)
	}
	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "r1", Allow: true}); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("RespondPermission before attach = %v, want ErrNotConnected", err)
	}

	token := th.driver.dial(sess.ID()).Token
	s := th.attach(t, sess.ID(), token)
	send(t, s, permHelloMsg())
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	recvAttached(t, s, map[string]uint64{})

	// A decision for a request nobody holds is refused, and nothing is sent.
	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "req-1", Allow: true}); !errors.Is(err, ErrNotPending) {
		t.Fatalf("RespondPermission(unknown) = %v, want ErrNotPending", err)
	}

	// The harness holds a gated call for a decision.
	send(t, s, startMsg("a1"))
	send(t, s, stateMsg("a1", 2, harnessv1.AgentState_AWAITING_PERMISSION))
	send(t, s, permissionMsg("a1", 3, "req-1", "call-1", "Bash"))
	waitFor(t, "permission request held", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && len(n.PermissionRequests) == 1
	})

	person := harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON
	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{
		RequestId: "req-1", Allow: true, Message: "go ahead", AnsweredBy: person, Answerer: "human-1",
	}); err != nil {
		t.Fatalf("RespondPermission: %v", err)
	}
	d := recvTo(t, s, 2*time.Second).GetPermissionDecision()
	if d == nil || d.GetRequestId() != "req-1" || !d.GetAllow() || d.GetAnsweredBy() != person || d.GetAnswerer() != "human-1" {
		t.Fatalf("decision on stream = %v", d)
	}
	n := sess.View().Agent("a1")
	if len(n.PermissionRequests) != 1 {
		t.Fatalf("requests = %+v, want req-1 still listed until resolved", n.PermissionRequests)
	}
	a := n.PermissionRequests[0].Answer
	if a == nil || a.AnsweredBy != person || a.Answerer != "human-1" || !a.Allow || a.At.IsZero() {
		t.Fatalf("answer = %+v", a)
	}

	// A duplicate answer is refused.
	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "req-1", Allow: false}); !errors.Is(err, ErrNotPending) {
		t.Fatalf("duplicate RespondPermission = %v, want ErrNotPending", err)
	}

	// The harness confirms; the request is closed with the audit, and a late
	// answer is refused too.
	send(t, s, resolvedMsg("a1", 4, "req-1", harnessv1.PermissionOutcome_PERMISSION_OUTCOME_ALLOWED))
	waitFor(t, "request resolved", func() bool { return len(sess.View().Agent("a1").PermissionRequests) == 0 })
	lp := sess.View().Agent("a1").LastPermission
	if lp == nil || lp.RequestID != "req-1" || lp.Outcome != harnessv1.PermissionOutcome_PERMISSION_OUTCOME_ALLOWED || lp.Answer == nil || lp.Answer.Answerer != "human-1" {
		t.Fatalf("last permission = %+v", lp)
	}
	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "req-1", Allow: true}); !errors.Is(err, ErrNotPending) {
		t.Fatalf("stale RespondPermission = %v, want ErrNotPending", err)
	}
}

// IMM-2011 carry-over 2: once the harness has exited, its held requests are
// neither offered nor answerable, even while its stream is still attached
// and before liveness lapses.
func TestRespondPermissionAfterHarnessExit(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, permHelloMsg())
	recvAttached(t, s, map[string]uint64{})
	send(t, s, startMsg("a1"))
	send(t, s, stateMsg("a1", 2, harnessv1.AgentState_AWAITING_PERMISSION))
	send(t, s, permissionMsg("a1", 3, "req-1", "call-1", "Bash"))
	waitFor(t, "permission request held", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && len(n.PermissionRequests) == 1
	})

	th.driver.handle(sess.ID()).exit()
	select {
	case <-sess.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done did not close after the harness exited")
	}
	if n := sess.View().Agent("a1"); n == nil || n.State == harnessv1.AgentState_LOST || len(n.PermissionRequests) != 0 {
		t.Fatalf("after exit, before liveness lapses: %+v; want the agent shown, not yet LOST, offering no request", n)
	}
	err = sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{
		RequestId: "req-1", Allow: true, AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON, Answerer: "u",
	})
	if !errors.Is(err, ErrNotPending) {
		t.Fatalf("RespondPermission after exit = %v, want ErrNotPending", err)
	}
}

// IMM-2063: a harness that did not advertise permission_requests gets no
// decision.
func TestRespondPermissionUnsupported(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t) // helloMsg: permission_requests false
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	recvAttached(t, s, map[string]uint64{})
	send(t, s, startMsg("a1"))
	send(t, s, stateMsg("a1", 2, harnessv1.AgentState_AWAITING_PERMISSION))
	send(t, s, permissionMsg("a1", 3, "req-1", "call-1", "Bash"))
	waitFor(t, "request applied", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && len(n.PermissionRequests) == 1
	})
	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "req-1", Allow: true}); !errors.Is(err, ErrPermissionsUnsupported) {
		t.Fatalf("RespondPermission = %v, want ErrPermissionsUnsupported", err)
	}
	if a := sess.View().Agent("a1").PermissionRequests[0].Answer; a != nil {
		t.Fatalf("refused decision recorded an answer: %+v", a)
	}
}

// failingStream is an attach stream whose Send fails, standing in for one
// that broke between the hub choosing it and writing to it.
type failingStream struct {
	grpc.BidiStreamingServer[harnessv1.FromHarness, harnessv1.ToHarness]
	ctx context.Context
}

func (f failingStream) Context() context.Context        { return f.ctx }
func (f failingStream) Send(*harnessv1.ToHarness) error { return errSendBroken }

var errSendBroken = errors.New("send broken")

// IMM-2063 B2: a decision whose send fails is reported, and the request stays
// answerable rather than silently cleared.
func TestRespondPermissionSendFailure(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t)
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	recvAttached(t, s, map[string]uint64{})
	send(t, s, startMsg("a1"))
	send(t, s, stateMsg("a1", 2, harnessv1.AgentState_AWAITING_PERMISSION))
	send(t, s, permissionMsg("a1", 3, "req-1", "call-1", "Bash"))
	waitFor(t, "request applied", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && len(n.PermissionRequests) == 1
	})

	// Swap the live stream for one whose Send fails, and advertise the
	// capability (helloMsg does not) directly on the tree.
	sess.mu.Lock()
	sess.tree.Hello(permHelloMsg().GetHello(), time.Now())
	real := sess.live
	sess.live = newAttach(failingStream{ctx: context.Background()})
	sess.mu.Unlock()

	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "req-1", Allow: true}); !errors.Is(err, errSendBroken) {
		t.Fatalf("RespondPermission = %v, want the send error", err)
	}
	n := sess.View().Agent("a1")
	if len(n.PermissionRequests) != 1 || n.PermissionRequests[0].Answer != nil {
		t.Fatalf("after a failed send: %+v, want req-1 held and unanswered", n.PermissionRequests)
	}

	// Back on the real stream the same request can be answered.
	sess.mu.Lock()
	sess.live = real
	sess.mu.Unlock()
	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "req-1", Allow: true}); err != nil {
		t.Fatalf("RespondPermission after the failure: %v", err)
	}
	if d := recvTo(t, s, 2*time.Second).GetPermissionDecision(); d.GetRequestId() != "req-1" {
		t.Fatalf("decision on stream = %v", d)
	}
}

// IMM-2063 B1: a reconnect while a call is held keeps it answerable. The
// decision sent on the old stream is lost with it; the new stream's resync
// snapshot lists the request again, and the hub accepts a new answer.
func TestRespondPermissionAcrossReconnect(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	token := th.driver.dial(sess.ID()).Token
	s1 := th.attach(t, sess.ID(), token)
	send(t, s1, permHelloMsg())
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	recvAttached(t, s1, map[string]uint64{})
	send(t, s1, startMsg("a1"))
	send(t, s1, stateMsg("a1", 2, harnessv1.AgentState_AWAITING_PERMISSION))
	send(t, s1, permissionMsg("a1", 3, "req-1", "call-1", "Bash"))
	waitFor(t, "request held", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && len(n.PermissionRequests) == 1
	})
	// Answered on stream 1, which the harness never reads.
	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "req-1", Allow: true}); err != nil {
		t.Fatalf("RespondPermission on stream 1: %v", err)
	}

	s2 := th.attach(t, sess.ID(), token)
	send(t, s2, permHelloMsg())
	recvAttached(t, s2, map[string]uint64{"a1": 3})
	sr := recvTo(t, s2, 2*time.Second).GetSnapshotRequest()
	if sr == nil {
		t.Fatal("no SnapshotRequest on stream 2")
	}
	send(t, s2, snapshotMsg(sr.GetRequestId(), &harnessv1.AgentNode{
		AgentId: "a1", Name: "a1", State: harnessv1.AgentState_AWAITING_PERMISSION, LastSeq: 3,
		PendingPermissions: []*harnessv1.PermissionRequested{{RequestId: "req-1", ToolCallId: "call-1", ToolName: "Bash"}},
	}))
	waitFor(t, "resync left req-1 unanswered", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && len(n.PermissionRequests) == 1 && n.PermissionRequests[0].Answer == nil
	})
	if err := sess.RespondPermission(context.Background(), &harnessv1.PermissionDecision{RequestId: "req-1", Allow: true}); err != nil {
		t.Fatalf("RespondPermission on stream 2: %v", err)
	}
	if d := recvTo(t, s2, 2*time.Second).GetPermissionDecision(); d.GetRequestId() != "req-1" {
		t.Fatalf("decision on stream 2 = %v", d)
	}
}

func TestStopKillsHarness(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t)
	send(t, s, startMsg("a1"))
	waitFor(t, "agent visible", func() bool { return sess.View().Agent("a1") != nil })

	if err := sess.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case <-sess.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done did not close after Stop")
	}
	h := th.driver.handle(sess.ID())
	if h == nil || !h.stopped.Load() {
		t.Fatal("Stop did not reach the driver handle")
	}
	// The harness said nothing more, so Stop waited out one liveness
	// timeout for it: the agent reads LOST, never a STOPPED the hub made up.
	if n := sess.View().Agent("a1"); n == nil || n.State != harnessv1.AgentState_LOST {
		t.Fatalf("Stop must not fake a terminal state: %+v", n)
	}
}

func finishedMsg(id string, seq uint64, s harnessv1.AgentState) *harnessv1.FromHarness {
	ev := &harnessv1.AgentEvent{AgentId: id, Seq: seq}
	ev.Kind = &harnessv1.AgentEvent_AgentFinished{AgentFinished: &harnessv1.AgentFinished{State: s}}
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}}
}

// TestStopAppliesEventsSentAfterTerm: a graceful stop lets the harness's
// last events in. The driver reports the harness gone at once, while its
// AgentFinished{STOPPED} is still on the way (a pod the Kubernetes driver
// reads as gone, a local process reaped before the hub has read its last
// frames); Stop must still apply it, and the agent reads STOPPED, not LOST.
func TestStopAppliesEventsSentAfterTerm(t *testing.T) {
	th := startHub(t, withLiveness(2*time.Second))
	sess, s := th.launchAndHello(t)
	send(t, s, startMsg("a1"))
	send(t, s, stateMsg("a1", 2, harnessv1.AgentState_WORKING))
	waitFor(t, "agent working", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && n.State == harnessv1.AgentState_WORKING
	})
	sent := make(chan error, 1)
	th.driver.handle(sess.ID()).onStop = func() {
		go func() {
			time.Sleep(100 * time.Millisecond)
			if err := s.SendMsg(finishedMsg("a1", 3, harnessv1.AgentState_STOPPED)); err != nil {
				sent <- err
				return
			}
			sent <- s.CloseSend()
		}()
	}

	if err := sess.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-sent; err != nil {
		t.Fatalf("harness send after TERM: %v", err)
	}
	n := sess.View().Agent("a1")
	if n == nil || n.State != harnessv1.AgentState_STOPPED || !n.Terminal {
		t.Fatalf("after Stop the agent is %+v, want STOPPED", n)
	}
	if later := sess.viewAt(time.Now().Add(10 * time.Second)).Agent("a1"); later == nil || later.State != harnessv1.AgentState_STOPPED {
		t.Fatalf("past the liveness timeout the agent is %+v, want STOPPED, not LOST", later)
	}
	// The stream ended on the harness's own close, not on the hub's.
	recvAttached(t, s, map[string]uint64{})
	if err := streamErr(t, s, 2*time.Second); !errors.Is(err, io.EOF) {
		t.Fatalf("stream end = %v, want a clean EOF", err)
	}
	var kinds []string
	timeout := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case m, ok := <-sess.Events():
			if open = ok; ok && m.GetAgentEvent().GetAgentFinished() != nil {
				kinds = append(kinds, "AgentFinished")
			}
		case <-timeout:
			t.Fatal("Events not closed after Stop")
		}
	}
	if len(kinds) != 1 || sess.EventsErr() != nil {
		t.Fatalf("AgentFinished published %d times, EventsErr %v; want once, nil", len(kinds), sess.EventsErr())
	}
}

func TestHarnessExitMarksLost(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t)
	send(t, s, startMsg("a1"))
	send(t, s, stateMsg("a1", 2, harnessv1.AgentState_WORKING))
	waitFor(t, "agent working", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && n.State == harnessv1.AgentState_WORKING
	})

	h := th.driver.handle(sess.ID())
	if h == nil {
		t.Fatal("no driver handle")
	}
	h.exit() // SIGKILL: the process dies, the hub never Stops it

	select {
	case <-sess.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done did not close after the harness exited")
	}
	if h.stopped.Load() {
		t.Fatal("handle was stopped; expected a natural exit")
	}

	// After the liveness timeout the view is lost and the agent is LOST.
	waitFor(t, "lost view", func() bool {
		v := sess.View()
		n := v.Agent("a1")
		return v.Lost && n != nil && n.State == harnessv1.AgentState_LOST
	})
}

func TestHeartbeatKeepsLiveness(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t)

	// Once the liveness window (400ms) lapses, the view reads lost.
	time.Sleep(600 * time.Millisecond)
	if !sess.View().Lost {
		t.Fatal("expected a lost view after the liveness timeout")
	}

	// A heartbeat refreshes liveness and restores the live view.
	send(t, s, heartbeatMsg())
	waitFor(t, "liveness restored", func() bool { return !sess.View().Lost })
}

func TestEventChannelFullDisconnects(t *testing.T) {
	log, err := zap.NewDevelopment()
	if err != nil {
		t.Fatal(err)
	}
	th := startHub(t, withEventBuffer(2), withLogger(log))
	sess, s := th.launchAndHello(t)
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })

	// Keep the consumer off the channel while the events are published so
	// the buffer of two (the Hello and the start) actually fills: a
	// draining consumer would prevent it from ever reaching capacity.
	send(t, s, startMsg("a1"))
	send(t, s, stateMsg("a1", 2, harnessv1.AgentState_WORKING))
	send(t, s, stateMsg("a1", 3, harnessv1.AgentState_IDLE))
	// All three applied to the state means the third publish already ran;
	// with the buffer of two full it closed the event channel.
	waitFor(t, "all events applied", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && n.LastSeq == 3
	})
	time.Sleep(50 * time.Millisecond) // let the close land before we start reading

	// A consumer attached now must see only the first two events and then
	// the channel close.
	done := make(chan int, 1)
	n := 0
	go func() {
		for m := range sess.Events() {
			t.Logf("consumer read %v", fmt.Sprintf("%T", m.GetMsg()))
			n++
		}
		done <- n
	}()
	select {
	case n := <-done:
		if n != 2 {
			t.Fatalf("consumer read %d events before disconnect, want 2", n)
		}
		if !errors.Is(sess.EventsErr(), ErrSlowConsumer) {
			t.Fatalf("EventsErr = %v, want ErrSlowConsumer", sess.EventsErr())
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("event channel was not closed for a full buffer (cap=%d)", cap(sess.Events()))
	}

	// The consumer is disconnected, but the harness stream stays attached:
	// events keep applying to the state tree.
	send(t, s, stateMsg("a1", 4, harnessv1.AgentState_WORKING))
	waitFor(t, "harness stream still live after consumer disconnect", func() bool {
		n := sess.View().Agent("a1")
		return n != nil && n.LastSeq == 4
	})
}

func TestSupersededStreamAborted(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	token := th.driver.dial(sess.ID()).Token

	s1 := th.attach(t, sess.ID(), token)
	send(t, s1, helloMsg())
	// Consume the ack on the first stream; the Aborted check below reads the
	// stream's terminal status and must not meet a buffered message first.
	recvAttached(t, s1, map[string]uint64{})
	// Wait until stream 1's Hello has been applied before opening stream 2,
	// so stream 2 is strictly the newer attach regardless of gRPC's handler
	// scheduling order.
	waitFor(t, "hello applied on stream 1", func() bool { return sess.View().Helloed })

	// A second attachment supersedes the first stream.
	s2 := th.attach(t, sess.ID(), token)
	send(t, s2, helloMsg())
	recvAttached(t, s2, map[string]uint64{})
	if req := recvTo(t, s2, 2*time.Second); req.GetSnapshotRequest() == nil {
		t.Fatalf("second stream should receive a SnapshotRequest, got %v", req)
	}

	// Regression for the ctx-cancellation fix: the superseded handler must
	// have been aborted, otherwise the stream stays open and this times out.
	wantCode(t, streamErr(t, s1, 2*time.Second), codes.Aborted)

	// The new stream is the live one.
	send(t, s2, startMsg("a1"))
	waitFor(t, "agent via new stream", func() bool {
		return sess.View().Agent("a1") != nil
	})
}

func TestLaunchNoDriver(t *testing.T) {
	h := New(Options{Addr: hubAddr})
	if _, err := h.Launch(context.Background(), Spec{}); err == nil {
		t.Fatal("Launch without a driver must fail")
	}
}

func TestLaunchDriverFails(t *testing.T) {
	d := &fakeDriver{
		handles:  make(map[string]*fakeHandle),
		dials:    make(map[string]runtime.DialInfo),
		startErr: errors.New("boom"),
	}
	h := New(Options{Driver: d, Addr: hubAddr})
	if _, err := h.Launch(context.Background(), Spec{}); err == nil {
		t.Fatal("Launch with a failing driver must fail")
	}
}

// TestReconnectAfterDropRequestsSnapshot is the common reconnect: the old
// stream is gone before the harness redials, so nothing is replaced, and
// the hub must still ask for a snapshot because a Hello was seen before.
func TestReconnectAfterDropRequestsSnapshot(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	token := th.driver.dial(sess.ID()).Token

	ctx, cancel := context.WithCancel(metadata.NewOutgoingContext(context.Background(),
		metadata.Pairs("huddle-launch-id", sess.ID(), "authorization", "Bearer "+token)))
	s1, err := th.client.Attach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	send(t, s1, helloMsg())
	waitFor(t, "first hello", func() bool { return sess.View().Helloed })
	cancel()
	waitFor(t, "first stream detached", func() bool { return sess.liveStream() == nil })

	s2 := th.attach(t, sess.ID(), token)
	send(t, s2, helloMsg())
	recvAttached(t, s2, map[string]uint64{})
	if req := recvTo(t, s2, 2*time.Second); req.GetSnapshotRequest().GetRequestId() == "" {
		t.Fatalf("redialled stream got %v, want a SnapshotRequest", req)
	}
}

// TestAttachedPrecedesSnapshotRequest: on a reconnect the hub acknowledges
// the stream with the last applied seq per agent, then asks for the
// snapshot, so the harness can drop the events the hub has and resend only
// the rest. An event buffered past a gap is not applied, so it is not in
// the ack.
func TestAttachedPrecedesSnapshotRequest(t *testing.T) {
	th := startHub(t)
	sess, s1 := th.launchAndHello(t)
	recvAttached(t, s1, map[string]uint64{})
	send(t, s1, startMsg("a1"))
	send(t, s1, stateMsg("a1", 2, harnessv1.AgentState_WORKING))
	send(t, s1, stateMsg("a1", 3, harnessv1.AgentState_IDLE))
	send(t, s1, startMsg("a2"))
	// a2 seq 3 waits for seq 2, which never comes.
	send(t, s1, stateMsg("a2", 3, harnessv1.AgentState_WORKING))
	waitFor(t, "events applied", func() bool {
		v := sess.View()
		a1, a2 := v.Agent("a1"), v.Agent("a2")
		return a1 != nil && a1.LastSeq == 3 && a2 != nil && v.Gap
	})

	s2 := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s2, helloMsg())
	recvAttached(t, s2, map[string]uint64{"a1": 3, "a2": 1})
	req := recvTo(t, s2, 2*time.Second)
	if sr := req.GetSnapshotRequest(); sr == nil || sr.GetRequestId() == "" {
		t.Fatalf("message after Attached = %v, want the SnapshotRequest", req)
	}
}

// TestFirstStreamGetsNoSnapshotRequest pins the other side of the resync
// rule: a first Hello is not a reconnect.
func TestFirstStreamGetsNoSnapshotRequest(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t)
	waitFor(t, "hello", func() bool { return sess.View().Helloed })
	recvAttached(t, s, map[string]uint64{})
	if err := sess.Prompt(context.Background(), "p1", "x"); err != nil {
		t.Fatal(err)
	}
	if got := recvTo(t, s, 2*time.Second); got.GetPrompt() == nil {
		t.Fatalf("first message to a first stream = %v, want the Prompt", got)
	}
}

func TestStopEndsStreamEventsAndAuth(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t)
	token := th.driver.dial(sess.ID()).Token
	waitFor(t, "hello", func() bool { return sess.View().Helloed })

	if err := sess.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sess.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	recvAttached(t, s, map[string]uint64{})
	wantCode(t, streamErr(t, s, 2*time.Second), codes.Unavailable)

	n := 0
	timeout := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-sess.Events():
			if open {
				n++
			}
		case <-timeout:
			t.Fatal("Events not closed after Stop")
		}
	}
	if n != 1 || sess.EventsErr() != nil {
		t.Fatalf("read %d events (want the Hello), EventsErr %v (want nil)", n, sess.EventsErr())
	}
	if err := sess.Prompt(context.Background(), "p", "x"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("Prompt after Stop = %v", err)
	}
	wantCode(t, streamErr(t, th.attach(t, sess.ID(), token), 2*time.Second), codes.Unauthenticated)
	if _, ok := th.hub.lookup(sess.ID()); ok {
		t.Fatal("stopped launch still registered")
	}
}

// TestExitDrainsThenClosesEvents: after the harness dies, what it sent is
// still applied and published, and Events closes once its stream ends.
func TestExitDrainsThenClosesEvents(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t)
	waitFor(t, "hello", func() bool { return sess.View().Helloed })
	th.driver.handle(sess.ID()).exit()
	<-sess.Done()
	send(t, s, startMsg("late"))
	waitFor(t, "late event applied", func() bool { return sess.View().Agent("late") != nil })
	if err := s.CloseSend(); err != nil {
		t.Fatal(err)
	}
	var got []*harnessv1.FromHarness
	timeout := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case m, ok := <-sess.Events():
			open = ok
			if ok {
				got = append(got, m)
			}
		case <-timeout:
			t.Fatal("Events not closed after the stream ended")
		}
	}
	if len(got) != 2 || got[1].GetAgentEvent().GetAgentId() != "late" {
		t.Fatalf("events = %v, want Hello then the late start", got)
	}
}

// TestApplyErrorIsLoggedNotFatal: a malformed event is logged with its
// agent id and seq and the stream carries on.
func TestApplyErrorIsLoggedNotFatal(t *testing.T) {
	logs := &lockedLog{}
	th := startHub(t, withLogger(logs.logger()))
	sess, s := th.launchAndHello(t)
	send(t, s, stateMsg("bad-agent", 0, harnessv1.AgentState_WORKING))
	send(t, s, startMsg("a1"))
	waitFor(t, "stream survives", func() bool { return sess.View().Agent("a1") != nil })
	out := logs.String()
	if !strings.Contains(out, `"agent_id":"bad-agent"`) || !strings.Contains(out, `"seq":0`) || !strings.Contains(out, "apply failed") {
		t.Fatalf("apply error not logged with agent id and seq:\n%s", out)
	}
}

// TestNoGoroutineLeak: streams, receivers and exit watchers all end once
// their sessions are stopped and the server is gone.
func TestNoGoroutineLeak(t *testing.T) {
	before := goruntime.NumGoroutine()
	func() {
		driver := &fakeDriver{handles: map[string]*fakeHandle{}, dials: map[string]runtime.DialInfo{}}
		h := New(Options{Driver: driver, Addr: hubAddr, HelloTimeout: 200 * time.Millisecond, LivenessTimeout: 200 * time.Millisecond})
		lis := bufconn.Listen(1 << 20)
		srv := grpc.NewServer()
		h.Register(srv)
		go func() { _ = srv.Serve(lis) }()
		defer srv.Stop()
		conn, err := grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		th := &testHub{hub: h, driver: driver, client: harnessv1.NewHarnessHubClient(conn)}
		for i := 0; i < 10; i++ {
			sess, s := th.launchAndHello(t)
			// A replacing stream, then Stop or a natural exit.
			s2 := th.attach(t, sess.ID(), driver.dial(sess.ID()).Token)
			send(t, s2, helloMsg())
			_ = streamErr(t, s, 2*time.Second)
			if i%2 == 0 {
				_ = sess.Stop(context.Background())
			} else {
				driver.handle(sess.ID()).exit()
				_ = s2.CloseSend()
			}
			<-sess.Done()
			waitFor(t, "events closed", func() bool {
				select {
				case <-sess.drained:
					return true
				default:
					return false
				}
			})
		}
	}()
	waitFor(t, "goroutines back to baseline", func() bool { return goruntime.NumGoroutine() <= before+2 })
}

// TestReplacedStreamCannotApply: once a newer stream has sent its Hello, a
// message still arriving on the old one is neither applied nor published.
func TestReplacedStreamCannotApply(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	mk := func() *attach {
		ctx, cancel := context.WithCancelCause(context.Background())
		return &attach{ctx: ctx, cancel: cancel, quit: make(chan struct{})}
	}
	oldSt, newSt := mk(), mk()
	if _, _, ok := sess.hello(oldSt, helloMsg(), time.Now()); !ok {
		t.Fatal("old hello refused")
	}
	if _, resync, ok := sess.hello(newSt, helloMsg(), time.Now()); !ok || !resync {
		t.Fatalf("new hello: ok=%v resync=%v", ok, resync)
	}
	if !errors.Is(context.Cause(oldSt.ctx), errReplaced) {
		t.Fatalf("old stream cause = %v, want errReplaced", context.Cause(oldSt.ctx))
	}
	if sess.receive(oldSt, startMsg("ghost"), time.Now()) {
		t.Fatal("replaced stream's message accepted")
	}
	if sess.View().Agent("ghost") != nil || len(sess.Events()) != 2 {
		t.Fatalf("replaced stream's message applied or published (%d events)", len(sess.Events()))
	}
	if !sess.receive(newSt, startMsg("real"), time.Now()) || sess.View().Agent("real") == nil {
		t.Fatal("live stream's message not applied (positive control)")
	}
}

// TestExitErrIsTheDriversExitStatus (IMM-2483): a harness that exits on its
// own with an error (a kube pod whose image would not pull, past the start
// deadline) leaves that error on the session by the time Done closes, so
// the session can say why the launch failed; a running session, and
// one ended by Stop, report none.
func TestExitErrIsTheDriversExitStatus(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.ExitErr(); err != nil {
		t.Fatalf("ExitErr while running = %v, want nil", err)
	}
	pull := errors.New("kube: harness pod did not start in time: not running after 2m0s: image pull: ErrImagePull")
	h := th.driver.handle(sess.ID())
	h.exited <- pull
	h.exit()
	select {
	case <-sess.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done did not close after the harness exited")
	}
	if got := sess.ExitErr(); !errors.Is(got, pull) {
		t.Fatalf("ExitErr after the exit = %v, want %v", got, pull)
	}

	stopped, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	// The driver reports the stop's own status, as kube.ErrStopped, which
	// is not a failure: ExitErr stays nil once Stop was called.
	sh := th.driver.handle(stopped.ID())
	sh.onStop = func() {
		sh.exited <- errors.New("kube: harness stopped")
		// Hold Stop until watchExit has taken the status, so the
		// stop's report reaches the setter before Stop's own markDone.
		time.Sleep(50 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = stopped.Stop(ctx)
	// watchExit has run by the time Done is closed and a liveness lapsed.
	time.Sleep(50 * time.Millisecond)
	if got := stopped.ExitErr(); got != nil {
		t.Errorf("ExitErr after Stop = %v, want nil", got)
	}
}

// A finished sub-agent leaves the live tree once the state package's window
// has passed (IMM-2584), as seen through the session's view; a root and a
// sub-agent inside the window stay.
func TestViewSweepsFinishedSubAgents(t *testing.T) {
	th := startHub(t)
	sess, s := th.launchAndHello(t)
	send(t, s, startMsg("root"))
	sub := startMsg("sub")
	sub.GetAgentEvent().GetAgentStarted().ParentAgentId = "root"
	send(t, s, sub)
	send(t, s, finishedMsg("sub", 2, harnessv1.AgentState_STOPPED))
	waitFor(t, "sub finished", func() bool {
		n := sess.View().Agent("sub")
		return n != nil && n.Terminal
	})
	if n := sess.viewAt(time.Now().Add(state.FinishedAgentTTL - time.Minute)).Agent("sub"); n == nil {
		t.Fatal("swept inside the window")
	}
	if n := sess.viewAt(time.Now().Add(state.FinishedAgentTTL + time.Minute)).Agent("sub"); n != nil {
		t.Fatalf("still listed past the window: %+v", n)
	}
	if n := sess.viewAt(time.Now()).Agent("root"); n == nil {
		t.Fatal("the root was swept")
	}
}
