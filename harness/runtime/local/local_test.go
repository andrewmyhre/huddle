// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/integrations"
)

const secretValue = "topsecret-huddle-value-42"

// lockedBuf is safe for the logger to write while tests read it.
type lockedBuf struct {
	sync.Mutex
	b bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.Lock()
	defer l.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.Lock()
	defer l.Unlock()
	return l.b.String()
}

func newTestDriver(t *testing.T) (*Driver, *lockedBuf) {
	t.Helper()
	buf := &lockedBuf{}
	return New(newLogger(buf)), buf
}

func newLogger(buf *lockedBuf) *zap.Logger {
	return zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(buf), zap.DebugLevel))
}

func waitLogContains(t *testing.T, buf *lockedBuf, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("log does not contain %q; log:\n%s", want, buf.String())
}

func start(t *testing.T, d *Driver, spec runtime.Spec) (runtime.Handle, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h, err := d.Start(ctx, "launch-test", spec, runtime.DialInfo{Addr: "127.0.0.1:1", Token: "tok"})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	return h, cancel
}

func TestEchoAndRedaction(t *testing.T) {
	d, buf := newTestDriver(t)
	spec := runtime.Spec{
		Command: []string{"/bin/sh", "-c", `echo "key=$TOPSECRET"; echo "hello from child"`},
		Env:     map[string]string{"TOPSECRET": secretValue},
	}
	h, cancel := start(t, d, spec)
	waitLogContains(t, buf, "hello from child")
	waitLogContains(t, buf, `"key=***"`)
	if strings.Contains(buf.String(), secretValue) {
		t.Fatalf("secret value in log:\n%s", buf.String())
	}
	<-h.Exited()
	cancel()
}

func TestProcessGroupAndStop(t *testing.T) {
	d, buf := newTestDriver(t)
	spec := runtime.Spec{
		Command: []string{"/bin/sh", "-c", `sleep 30 & echo "childpid=$!"; wait`},
	}
	h, cancel := start(t, d, spec)
	waitLogContains(t, buf, "childpid=")

	pgh, _ := h.(*handle)
	shPID := pgh.PID()
	pgid, err := syscall.Getpgid(shPID)
	if err != nil {
		t.Fatal(err)
	}
	if pgid != shPID {
		t.Fatalf("process group %d, want own group %d", pgid, shPID)
	}
	sleepPID, err := strconv.Atoi(childPIDFromLog(t, buf))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := syscall.Getpgid(sleepPID); err != nil || p != pgid {
		t.Fatalf("sleep pid %d group %d, want %d (err %v)", sleepPID, p, pgid, err)
	}

	// The background sleep holds stdout, so only a group kill lets Stop
	// return before the pipe wait delay would.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), waitDelay/2)
	defer stopCancel()
	if err := h.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	select {
	case err := <-h.Exited():
		if err == nil {
			t.Fatal("exit error is nil")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Exited did not close")
	}
	// Both the shell and its child must be dead (or just zombies awaiting
	// reaping).
	for _, pid := range []int{shPID, sleepPID} {
		if alive := processAlive(pid); alive {
			t.Fatalf("pid %d still alive after group kill", pid)
		}
	}
	cancel()
}

func TestCtxCancelKills(t *testing.T) {
	d, _ := newTestDriver(t)
	spec := runtime.Spec{
		Command: []string{"/bin/sh", "-c", `sleep 30`},
	}
	h, cancel := start(t, d, spec)
	cancel()
	select {
	case <-h.Exited():
	case <-time.After(5 * time.Second):
		t.Fatal("Exited did not close after ctx cancel")
	}
}

func TestStartRejectsEmptyCommand(t *testing.T) {
	d, _ := newTestDriver(t)
	if _, err := d.Start(context.Background(), "l", runtime.Spec{}, runtime.DialInfo{}); err == nil {
		t.Fatal("want error for empty command")
	}
}

func TestStartRejectsMissingBinary(t *testing.T) {
	d, _ := newTestDriver(t)
	if _, err := d.Start(context.Background(), "l", runtime.Spec{
		Command: []string{"/nonexistent/harness"},
	}, runtime.DialInfo{}); err == nil {
		t.Fatal("want error for missing binary")
	}
}

func TestRedactorOverlapping(t *testing.T) {
	// "xyz" sorts after "secretxyz", so a reverse lexical order would
	// replace the short value first and leave "secret" in the line.
	r := newRedactor([]string{"xyz", "secretxyz", "ab", "abc", ""})
	got := r.redact("x abc and ab y secretxyz")
	if got != "x *** and *** y ***" {
		t.Fatalf("got %q", got)
	}
	if got := r.redact("nothing here"); got != "nothing here" {
		t.Fatalf("got %q", got)
	}
	if got := r.cutSecretPrefix("line ends secre"); got != "line ends " {
		t.Fatalf("cutSecretPrefix = %q", got)
	}
}

func TestTokenRedactedAndEnvNotInherited(t *testing.T) {
	t.Setenv("HUB_ONLY_SECRET", "parent-env-must-not-leak")
	d, buf := newTestDriver(t)
	spec := runtime.Spec{
		Command: []string{"/bin/sh", "-c", `echo "T=$HUDDLE_HUB_TOKEN id=$HUDDLE_LAUNCH_ID addr=$HUDDLE_HUB_ADDR parent=[$HUB_ONLY_SECRET] done"`},
		// spec.Env cannot override the hub's variables.
		Env: map[string]string{"HUDDLE_HUB_TOKEN": "spoofed", "HUDDLE_LAUNCH_ID": "spoofed"},
	}
	h, cancel := start(t, d, spec)
	defer cancel()
	<-h.Exited()
	waitLogContains(t, buf, "T=*** id=launch-test addr=127.0.0.1:1 parent=[] done")
}

func TestExitedClosesAndStopAfterExit(t *testing.T) {
	d, _ := newTestDriver(t)
	h, cancel := start(t, d, runtime.Spec{Command: []string{"/bin/sh", "-c", "exit 3"}})
	defer cancel()
	if err := <-h.Exited(); err == nil {
		t.Fatal("exit 3 reported as clean")
	}
	select {
	case <-h.Exited():
	case <-time.After(time.Second):
		t.Fatal("Exited not closed after the exit status")
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatalf("Stop after exit: %v", err)
	}
}

// TestGrandchildHoldingStdoutIsKilled: the leader exits while a background
// process of its group keeps stdout open. Exited must still fire, and the
// group must be killed with it.
func TestGrandchildHoldingStdoutIsKilled(t *testing.T) {
	d, buf := newTestDriver(t)
	h, cancel := start(t, d, runtime.Spec{Command: []string{"/bin/sh", "-c", `sleep 30 & echo "childpid=$!"`}})
	defer cancel()
	waitLogContains(t, buf, "childpid=")
	pid, err := strconv.Atoi(childPIDFromLog(t, buf))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.Exited():
	case <-time.After(waitDelay + 3*time.Second):
		t.Fatal("Exited never fired while a grandchild held stdout")
	}
	if processAlive(pid) {
		t.Fatalf("grandchild %d outlived its leader", pid)
	}
}

func TestOverlongLineTruncatedWithoutSecretPrefix(t *testing.T) {
	_, buf := newTestDriver(t)
	red := newRedactor([]string{"SECRETVALUE"})
	l := &lineLogger{log: newLogger(buf), launch: "l", stream: "stdout", red: red}
	// The secret straddles two writes, and the cut at maxLine falls inside
	// it: the logged prefix must not end with its first letters.
	_, _ = l.Write([]byte(strings.Repeat("a", maxLine-3) + "SECR"))
	_, _ = l.Write([]byte("ETVALUE tail\nshort line\npartial"))
	l.flush()
	out := buf.String()
	if strings.Contains(out, "aS") || strings.Contains(out, "SEC") || strings.Contains(out, "tail") {
		t.Fatalf("overlong line leaked a secret prefix or its tail")
	}
	for _, want := range []string{`"truncated":true`, `"line":"short line"`, `"line":"partial"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("log lacks %s", want)
		}
	}
}

// processAlive reports whether pid is a live (non-zombie) process.
func processAlive(pid int) bool {
	deadline := time.Now().Add(2 * time.Second)
	for {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return false
		}
		// stat format: pid (comm) state ...
		if i := strings.Index(string(b), ") "); i > 0 {
			if string(b[i+2]) == "Z" {
				return false // zombie: dead, awaiting reap
			}
		}
		if time.Now().After(deadline) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// childPIDFromLog extracts the pid reported by the test harness child.
func childPIDFromLog(t *testing.T, buf *lockedBuf) string {
	t.Helper()
	log := buf.String()
	i := strings.Index(log, "childpid=")
	if i < 0 {
		t.Fatalf("childpid not found in log:\n%s", log)
	}
	i += len("childpid=")
	j := i
	for j < len(log) && log[j] >= '0' && log[j] <= '9' {
		j++
	}
	if j == i {
		t.Fatalf("childpid has no digits in log:\n%s", log)
	}
	return log[i:j]
}

// TestStopTermsFirst: a child that handles SIGTERM gets to exit on its own,
// well inside the grace period, with its own exit status.
func TestStopTermsFirst(t *testing.T) {
	buf := &lockedBuf{}
	d := New(newLogger(buf), WithStopGrace(5*time.Second))
	spec := runtime.Spec{
		Command: []string{"/bin/sh", "-c", `trap 'echo "got TERM"; exit 0' TERM; echo ready; while :; do sleep 0.05; done`},
	}
	h, cancel := start(t, d, spec)
	defer cancel()
	waitLogContains(t, buf, "ready")
	began := time.Now()
	ctx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopCancel()
	if err := h.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if took := time.Since(began); took >= 2*time.Second {
		t.Fatalf("Stop took %v; the child should have exited on SIGTERM", took)
	}
	if err := <-h.Exited(); err != nil {
		t.Fatalf("exit after SIGTERM = %v, want the trap's clean exit", err)
	}
	waitLogContains(t, buf, "got TERM")
}

// TestStopKillsAfterGrace: a child that ignores SIGTERM is killed once the
// grace period has passed, and not before.
func TestStopKillsAfterGrace(t *testing.T) {
	const grace = 400 * time.Millisecond
	buf := &lockedBuf{}
	d := New(newLogger(buf), WithStopGrace(grace))
	spec := runtime.Spec{
		Command: []string{"/bin/sh", "-c", `trap '' TERM; echo ready; while :; do sleep 0.05; done`},
	}
	h, cancel := start(t, d, spec)
	defer cancel()
	waitLogContains(t, buf, "ready")
	began := time.Now()
	ctx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopCancel()
	if err := h.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	took := time.Since(began)
	if took < grace {
		t.Fatalf("Stop returned after %v, before the %v grace", took, grace)
	}
	if took >= grace+2*time.Second {
		t.Fatalf("Stop took %v; the SIGKILL should follow the %v grace", took, grace)
	}
	err := <-h.Exited()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("exit = %v, want an ExitError", err)
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("exit = %v, want killed by SIGKILL", err)
	}
}

// TestStopCtxEndKillsAtOnce: a Stop whose ctx ends inside the grace period
// kills the group then, rather than waiting the grace out.
func TestStopCtxEndKillsAtOnce(t *testing.T) {
	buf := &lockedBuf{}
	d := New(newLogger(buf), WithStopGrace(time.Minute))
	spec := runtime.Spec{
		Command: []string{"/bin/sh", "-c", `trap '' TERM; echo ready; while :; do sleep 0.05; done`},
	}
	h, cancel := start(t, d, spec)
	defer cancel()
	waitLogContains(t, buf, "ready")
	ctx, stopCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer stopCancel()
	if err := h.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop = %v, want DeadlineExceeded", err)
	}
	select {
	case <-h.Exited():
	case <-time.After(5 * time.Second):
		t.Fatal("child not killed after the Stop ctx ended")
	}
}

// dirsScript prints the child's working directory and CLAUDE_CONFIG_DIR and
// whether both exist, then exits.
const dirsScript = `cfg="$CLAUDE_CONFIG_DIR"; ok=no; [ -d "$PWD" ] && [ -d "$cfg" ] && ok=yes; echo "dirs pwd=$PWD cfg=$cfg ok=$ok end"`

var dirsLine = regexp.MustCompile(`dirs pwd=(\S*) cfg=(\S*) ok=(\S+) end`)

func runDirs(t *testing.T, spec runtime.Spec) (pwd, cfg, ok string) {
	t.Helper()
	d, buf := newTestDriver(t)
	spec.Command = []string{"/bin/sh", "-c", dirsScript}
	h, cancel := start(t, d, spec)
	defer cancel()
	select {
	case err := <-h.Exited():
		if err != nil {
			t.Fatalf("exit = %v; log:\n%s", err, buf.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("child did not exit")
	}
	m := dirsLine.FindStringSubmatch(buf.String())
	if m == nil {
		t.Fatalf("no dirs line; log:\n%s", buf.String())
	}
	return m[1], m[2], m[3]
}

// TestScratchDirsRemovedOnExit: a scratch launch runs in a temporary
// workspace with a temporary CLAUDE_CONFIG_DIR, both of which exist while
// it runs and are gone once Exited yields.
func TestScratchDirsRemovedOnExit(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	keep := t.TempDir()
	pwd, cfg, ok := runDirs(t, runtime.Spec{
		Scratch: true, WorkDir: keep,
		Env: map[string]string{"CLAUDE_CONFIG_DIR": "/nope"},
	})
	if ok != "yes" {
		t.Errorf("scratch dirs missing while running: pwd=%q cfg=%q", pwd, cfg)
	}
	if !strings.HasPrefix(pwd, tmp+"/") || !strings.HasSuffix(pwd, "/workspace") {
		t.Errorf("pwd = %q, want a workspace under %s", pwd, tmp)
	}
	if filepath.Dir(cfg) != filepath.Dir(pwd) || filepath.Base(cfg) != "sessions" {
		t.Errorf("cfg = %q, want the scratch sessions dir beside %q", cfg, pwd)
	}
	for _, p := range []string{pwd, cfg, filepath.Dir(pwd)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s still there after exit (%v)", p, err)
		}
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("TMPDIR holds %d entries after exit", len(left))
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("spec.WorkDir touched: %v", err)
	}
}

// TestNonScratchKeepsWorkDir: without Scratch the child runs in
// spec.WorkDir, gets no CLAUDE_CONFIG_DIR of the driver's and the directory
// survives its exit.
func TestNonScratchKeepsWorkDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	work := t.TempDir()
	pwd, cfg, _ := runDirs(t, runtime.Spec{WorkDir: work})
	if pwd != work {
		t.Errorf("pwd = %q, want %q", pwd, work)
	}
	if cfg != "" {
		t.Errorf("CLAUDE_CONFIG_DIR = %q, want unset", cfg)
	}
	if _, err := os.Stat(work); err != nil {
		t.Errorf("work dir removed: %v", err)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("non-scratch launch made %d entries in TMPDIR", len(left))
	}
}

// TestScratchStartFailureRemovesDirs: a scratch launch whose command does
// not exist leaves no temporary directory behind.
func TestScratchStartFailureRemovesDirs(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	d, _ := newTestDriver(t)
	if _, err := d.Start(context.Background(), "l", runtime.Spec{Scratch: true, Command: []string{"/no/such/binary"}}, runtime.DialInfo{}); err == nil {
		t.Fatal("Start of a missing binary succeeded")
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("failed scratch start left %d entries in TMPDIR", len(left))
	}
}

// IMM-2611: a multi-line secret (a PEM key) reaches the output a line at a
// time, so each of its long lines is redacted on its own as well as whole.
func TestRedactorRedactsLinesOfMultiLineSecret(t *testing.T) {
	body := []string{
		"MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj",
		"MMrXDcYNJLbzHgRMhWfNvtJ6DvZhZbSGsX0ZRtvgeD4cHQpGMBYV3S9/9D3cYdEF",
		"Hb7pCGdl3YbqTr8oPRjOQ6V5RlRBfLq0x0d0p3s8W3H6v9GzN2xwWzPO3oVF1LLG",
	}
	pem := "-----BEGIN PRIVATE KEY-----\n" + strings.Join(body, "\n") + "\n-----END PRIVATE KEY-----\n"
	r := newRedactor([]string{pem})
	// A 3-line excerpt, as head -3 prints it.
	excerpt := strings.Join(body, "\n")
	got := r.redact(excerpt)
	for _, line := range body {
		if strings.Contains(got, line) {
			t.Fatalf("excerpt still holds a key line: %q", got)
		}
	}
	if got != "***\n***\n***" {
		t.Fatalf("excerpt = %q", got)
	}
	// Whole value still replaced whole.
	if got := r.redact(pem); strings.Contains(got, body[0]) || got != "***" {
		t.Fatalf("whole value = %q", got)
	}
	// Ordinary output with no secret is untouched, and so is a single-line secret's text.
	single := newRedactor([]string{"sk-live-abc123def456"})
	if got := single.redact("key " + body[0]); got != "key "+body[0] {
		t.Fatalf("single-line secret changed unrelated text: %q", got)
	}
}

// A claude-login launch (IMM-2961) is refused: it would write a credential
// into a host directory rather than a subscription's volume. The command is
// real, so only the kind can be what refuses it.
func TestStartRefusesLoginKind(t *testing.T) {
	d, _ := newTestDriver(t)
	spec := runtime.Spec{Command: []string{"/bin/true"}, LaunchKind: runtime.LaunchKindClaudeLogin}
	if _, err := d.Start(context.Background(), "l1", spec, runtime.DialInfo{}); err == nil || !strings.Contains(err.Error(), "kubernetes driver") {
		t.Fatalf("Start = %v, want a refusal naming the kubernetes driver", err)
	}
	spec.LaunchKind = ""
	h, err := d.Start(context.Background(), "l2", spec, runtime.DialInfo{})
	if err != nil {
		t.Fatalf("control: Start without the kind = %v", err)
	}
	<-h.Exited()
}

// TestStartIgnoresSessionMounts: the local driver has no volumes, so mounts
// are ignored and the launch runs.
func TestStartIgnoresSessionMounts(t *testing.T) {
	d := New(zap.NewNop())
	s := runtime.Spec{Command: []string{"true"}, Mounts: []integrations.Mount{{Name: "data", ClaimName: "c", Path: "/mnt/data"}}}
	h, err := d.Start(context.Background(), "l1", s, runtime.DialInfo{})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-h.Exited():
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("harness did not exit")
	}
}
