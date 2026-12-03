package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/runtime/local"
	"github.com/andrewmyhre/huddle/server"
	"github.com/andrewmyhre/huddle/settings"
)

// cleanupDriver is the local driver plus a Cleanup that counts its calls,
// so the test can see startHub run hub.Cleanup before it serves.
type cleanupDriver struct {
	*local.Driver
	cleanups   atomic.Int32
	servedWhen atomic.Bool
	addr       string
}

func (d *cleanupDriver) Cleanup(ctx context.Context) error {
	d.cleanups.Add(1)
	// Whether the hub already answered an Attach when Cleanup ran. The
	// port is bound by then, so a TCP connect would succeed either way; an
	// answer (Unauthenticated, as there is no token) means it was serving.
	d.servedWhen.Store(status.Code(attachNoToken(ctx, d.addr, 300*time.Millisecond)) != codes.DeadlineExceeded)
	return nil
}

// attachNoToken opens an Attach stream with no credentials and returns how
// it ended.
func attachNoToken(ctx context.Context, addr string, wait time.Duration) error {
	conn, err := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	actx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	stream, err := harnessv1.NewHarnessHubClient(conn).Attach(actx)
	if err == nil {
		_, err = stream.Recv()
	}
	return err
}

func buildFakeHarness(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fakeharness")
	out, err := exec.Command("go", "build", "-o", bin, "github.com/andrewmyhre/huddle/harness/hub/internal/fakeharness").CombinedOutput()
	if err != nil {
		t.Fatalf("build fake harness: %v: %s", err, out)
	}
	return bin
}

// freeAddr is a loopback address nothing listens on yet.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// TestServeHubEndToEnd runs the hub the way Options.Run does (startHub) and a
// fake harness through the local driver, which dials the advertised
// address over real TCP with the per-launch token: the launch's session
// gets the harness's Hello, a stream without a token is refused, and
// ending ctx closes the listener.
func TestServeHubEndToEnd(t *testing.T) {
	bin := buildFakeHarness(t)
	old := hubStopTimeout
	hubStopTimeout = 500 * time.Millisecond
	t.Cleanup(func() { hubStopTimeout = old })
	cfg := settings.Default()
	cfg.HubListenAddr = freeAddr(t)
	d := &cleanupDriver{Driver: local.New(zap.NewNop()), addr: cfg.HubListenAddr}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sh, err := startHub(ctx, d, cfg, zap.NewNop(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sh.stop()
	if n := d.cleanups.Load(); n != 1 {
		t.Errorf("hub.Cleanup ran %d times at start, want 1", n)
	}
	if d.servedWhen.Load() {
		t.Error("the hub was serving before Cleanup removed the previous run's harnesses")
	}
	port := sh.addr.(*net.TCPAddr).Port
	if want := "127.0.0.1:" + strconv.Itoa(port); sh.advertised != want || sh.addr.String() != cfg.HubListenAddr {
		t.Errorf("listening on %s advertising %q, want %s advertising %q", sh.addr, sh.advertised, cfg.HubListenAddr, want)
	}

	// Not ctx: the local driver ends the process with the launch context,
	// and the harness must outlive ctx to hold its stream open at stop.
	sess, err := sh.hub.Launch(context.Background(), hub.Spec{
		HarnessKind: "fake-harness",
		Command:     []string{bin},
		Env:         map[string]string{"FAKE_SCRIPT": "basic"},
		WorkDir:     t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Stop(context.Background()) }()
	timeout := time.After(10 * time.Second)
	for hello := false; !hello; {
		select {
		case m, open := <-sess.Events():
			if !open {
				t.Fatalf("events closed before Hello: %v", sess.EventsErr())
			}
			hello = m.GetHello() != nil
		case <-timeout:
			t.Fatal("no Hello from the fake harness through the served hub")
		}
	}

	// The auth path is the hub's own: no token, no stream.
	if err := attachNoToken(ctx, sh.advertised, 5*time.Second); status.Code(err) != codes.Unauthenticated {
		t.Errorf("Attach without a token = %v, want Unauthenticated", err)
	}

	// Ending ctx alone stops the hub: the listener closes at once, and
	// the harness's still-open stream, which GracefulStop would wait for
	// forever, is closed after hubStopTimeout.
	cancel()
	start := time.Now()
	waitClosed(t, sh.addr.String(), 2*time.Second)
	stopped := make(chan struct{})
	go func() { sh.stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(hubStopTimeout + 5*time.Second):
		t.Fatal("stop did not return with a harness stream open")
	}
	if took := time.Since(start); took < hubStopTimeout {
		t.Errorf("stop took %s, under hubStopTimeout %s: the harness stream was not open, so this did not test the force stop", took, hubStopTimeout)
	}
}

// waitClosed waits until nothing accepts TCP on addr.
func waitClosed(t *testing.T, addr string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err != nil {
			return
		}
		_ = c.Close()
		if time.Now().After(deadline) {
			t.Fatalf("%s still accepting connections", addr)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestServeServesTheHub runs serve itself (core's, with huddle-go's options)
// with nothing but the two listeners configured: the hub answers while the
// HTTP server is up (an Attach without a token is refused by the hub, not
// unanswered), and both close when ctx ends. The hub is started by
// Options.Run, so this is also what pins that Run runs under serve.
func TestServeServesTheHub(t *testing.T) {
	cleanEnv(t)
	addr, hubAddr := os.Getenv("HUDDLE_ADDR"), os.Getenv("HUDDLE_HUB_LISTEN_ADDR")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runServe(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		err := attachNoToken(ctx, hubAddr, 200*time.Millisecond)
		if status.Code(err) == codes.Unauthenticated {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("serve returned %v before the hub answered", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("hub never answered while serve ran: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Both listeners are Run's and core's, started concurrently, so the HTTP
	// one may need a moment more.
	httpUp := false
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			_ = c.Close()
			httpUp = true
			break
		}
	}
	if !httpUp {
		t.Error("HTTP server not up while the hub is")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve = %v after ctx ended, want nil", err)
		}
	case <-time.After(hubStopTimeout + 10*time.Second):
		t.Fatal("serve did not return after ctx ended")
	}
	waitClosed(t, hubAddr, 2*time.Second)
}

// TestServeFailsWhenTheHubCannotListen: a busy HUDDLE_HUB_LISTEN_ADDR is
// fatal. Options.Run returns the error, so core stops the listener and serve
// returns it and the process exits non-zero, as it did when serve called
// startHub itself, rather than leaving an API that cannot launch anything.
func TestServeFailsWhenTheHubCannotListen(t *testing.T) {
	cleanEnv(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	t.Setenv("HUDDLE_HUB_LISTEN_ADDR", l.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runServe(ctx) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "HUDDLE_HUB_LISTEN_ADDR") {
			t.Fatalf("serve = %v, want the hub's listen error naming HUDDLE_HUB_LISTEN_ADDR", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve kept running with no hub")
	}
}

// TestStartHubRefusesABusyAddress: a listen failure is startup's error,
// naming the setting, so serve stops before the HTTP server starts.
func TestStartHubRefusesABusyAddress(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	cfg := settings.Default()
	cfg.HubListenAddr = l.Addr().String()
	if _, err := startHub(t.Context(), local.New(zap.NewNop()), cfg, zap.NewNop(), nil); err == nil {
		t.Fatal("startHub on a busy address succeeded")
	} else if want := "HUDDLE_HUB_LISTEN_ADDR"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want one naming %s", err, want)
	}
}

// dialRecorder records the DialInfo a launch is given and starts nothing.
type dialRecorder struct {
	*local.Driver
	got chan runtime.DialInfo
}

func (d *dialRecorder) Start(_ context.Context, _ string, _ runtime.Spec, dial runtime.DialInfo) (runtime.Handle, error) {
	d.got <- dial
	return nil, context.Canceled
}

// TestStartHubAdvertisesTheConfiguredAddress: with HUDDLE_HUB_ADVERTISE_ADDR
// set (kubernetes), that is the address a launch is told to dial, not the
// listen address.
func TestStartHubAdvertisesTheConfiguredAddress(t *testing.T) {
	cfg := settings.Default()
	cfg.HubListenAddr = "127.0.0.1:0"
	cfg.HubAdvertiseAddr = "huddle-go-api.huddle-go-dev.svc.cluster.local:9090"
	d := &dialRecorder{Driver: local.New(zap.NewNop()), got: make(chan runtime.DialInfo, 1)}
	sh, err := startHub(t.Context(), d, cfg, zap.NewNop(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sh.stop()
	_, _ = sh.hub.Launch(t.Context(), hub.Spec{HarnessKind: "fake-harness", Command: []string{"true"}})
	dial := <-d.got
	if dial.Addr != cfg.HubAdvertiseAddr || dial.Token == "" {
		t.Errorf("launch dial info = %q (token set %v), want %q and a token", dial.Addr, dial.Token != "", cfg.HubAdvertiseAddr)
	}
}

// TestStartHubSweepsBeforeCleanup (IMM-2129): the sessions' sweep runs
// before hub.Cleanup deletes a previous server's harnesses, so a run whose
// harness Cleanup kills mid-turn is already fenced and cannot write failed
// over interrupted. A failed sweep stops startup before anything is
// cleaned up.
func TestStartHubSweepsBeforeCleanup(t *testing.T) {
	cfg := settings.Default()
	cfg.HubListenAddr = "127.0.0.1:0"
	d := &cleanupDriver{Driver: local.New(zap.NewNop())}
	var cleanupsAtSweep int32 = -1
	sh, err := startHub(t.Context(), d, cfg, zap.NewNop(), func(context.Context) error {
		cleanupsAtSweep = d.cleanups.Load()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sh.stop()
	if cleanupsAtSweep != 0 || d.cleanups.Load() != 1 {
		t.Errorf("cleanups when the sweep ran = %d, after startup = %d; want 0 then 1", cleanupsAtSweep, d.cleanups.Load())
	}

	d2 := &cleanupDriver{Driver: local.New(zap.NewNop())}
	sweepErr := errors.New("database down")
	if _, err := startHub(t.Context(), d2, cfg, zap.NewNop(), func(context.Context) error { return sweepErr }); !errors.Is(err, sweepErr) {
		t.Errorf("startHub with a failing sweep = %v, want its error", err)
	}
	if n := d2.cleanups.Load(); n != 0 {
		t.Errorf("cleanups after a failed sweep = %d, want 0", n)
	}
}

// TestBeforeHubCleanupIsTheSessionsSweep: serve hands startHub the
// sessions' sweep when it has sessions, and nothing otherwise.
func TestBeforeHubCleanupIsTheSessionsSweep(t *testing.T) {
	if f := beforeHubCleanup(deps{}); f != nil {
		t.Error("beforeHubCleanup without sessions is set")
	}
	api := server.NewSessionAPI(nil, nil, nil)
	f := beforeHubCleanup(deps{sessionAPI: api})
	if f == nil {
		t.Fatal("beforeHubCleanup with sessions is nil")
	}
	if got, want := reflect.ValueOf(f).Pointer(), reflect.ValueOf(api.Sweep).Pointer(); got != want {
		t.Error("beforeHubCleanup is not the sessions' Sweep")
	}
}
