// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Package local is the local-process RuntimeDriver: it runs spec.Command as
// a child process in its own process group, hands it the hub dial
// information and spec.Env. Stop (and a Start ctx cancel) is graceful: the
// whole group gets SIGTERM, then SIGKILL once the stop grace has passed
// (WithStopGrace, 10s by default), so a harness can finish its agents and
// flush its stream first. Whatever of the group is left when the leader
// exits is killed. The child's stdout and stderr go to the
// logger line by line with every value in spec.Env, and the hub token,
// redacted.
//
// The child does not inherit the parent's environment: it sees exactly
// spec.Env plus HUDDLE_HUB_ADDR, HUDDLE_HUB_TOKEN and HUDDLE_LAUNCH_ID, and
// spec.Env cannot override those three. A harness that needs PATH or HOME
// gets them through spec.Env.
//
// A scratch launch (spec.Scratch) ignores spec.WorkDir: the driver makes a
// temporary directory holding workspace/ (the child's working directory)
// and sessions/ (its CLAUDE_CONFIG_DIR, which then overrides spec.Env), and
// removes it once the process has exited.
package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

const (
	// redaction replaces a secret value in a log line.
	redaction = "***"
	// maxLine bounds one logged line; the rest of an overlong line is
	// dropped and the record carries truncated=true.
	maxLine = 64 * 1024
	// waitDelay bounds how long Wait waits for the output pipes after the
	// leader exits, in case another process of the group still holds them.
	waitDelay = 2 * time.Second
	// DefaultStopGrace is how long Stop waits after SIGTERM before it
	// sends SIGKILL.
	DefaultStopGrace = 10 * time.Second
)

// Driver runs harnesses as local processes.
type Driver struct {
	log        *zap.Logger
	mountsOnce sync.Once
	grace      time.Duration
}

// Option configures a Driver.
type Option func(*Driver)

// WithStopGrace sets how long Stop waits between SIGTERM and SIGKILL; a
// value <= 0 keeps DefaultStopGrace.
func WithStopGrace(d time.Duration) Option {
	return func(dr *Driver) {
		if d > 0 {
			dr.grace = d
		}
	}
}

// New returns a Driver that logs the harness output with log; a nil log
// drops the output.
func New(log *zap.Logger, opts ...Option) *Driver {
	if log == nil {
		log = zap.NewNop()
	}
	d := &Driver{log: log, grace: DefaultStopGrace}
	for _, o := range opts {
		o(d)
	}
	return d
}

// Start implements runtime.RuntimeDriver.
func (d *Driver) Start(ctx context.Context, launchID string, spec runtime.Spec, dial runtime.DialInfo) (runtime.Handle, error) {
	if spec.LaunchKind != "" {
		// A claude-login launch (IMM-2961) writes a subscription's credential
		// into its auth volume, which only the Kubernetes driver mounts; on a
		// workstation it would land in a host directory instead.
		return nil, fmt.Errorf("local: the %s launch kind needs the kubernetes driver", spec.LaunchKind)
	}
	if len(spec.Mounts) > 0 {
		d.mountsOnce.Do(func() {
			d.log.Warn("local: ignoring session mounts, only the kubernetes driver honours them", zap.Int("mounts", len(spec.Mounts)))
		})
	}
	if len(spec.Command) == 0 {
		return nil, errors.New("local: empty command")
	}
	cmd := exec.Command(spec.Command[0], spec.Command[1:]...)
	if spec.WorkDir != "" {
		cmd.Dir = spec.WorkDir
	}
	cmd.Env = buildEnv(launchID, spec.Env, dial)
	scratch := ""
	if spec.Scratch {
		var err error
		if scratch, err = newScratch(); err != nil {
			return nil, err
		}
		cmd.Dir = filepath.Join(scratch, "workspace")
		// Appended last, so it wins over spec.Env's CLAUDE_CONFIG_DIR.
		cmd.Env = append(cmd.Env, "CLAUDE_CONFIG_DIR="+filepath.Join(scratch, "sessions"))
	}
	removeScratch := func() {
		if scratch != "" {
			if err := os.RemoveAll(scratch); err != nil {
				d.log.Warn("local: remove scratch dir", zap.String("launch", launchID), zap.Error(err))
			}
		}
	}
	// Own process group so Stop can kill the whole tree.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	secrets := make([]string, 0, len(spec.Env)+1)
	for _, v := range spec.Env {
		secrets = append(secrets, v)
	}
	secrets = append(secrets, dial.Token)
	red := newRedactor(secrets)
	stdout := &lineLogger{log: d.log, launch: launchID, stream: "stdout", red: red}
	stderr := &lineLogger{log: d.log, launch: launchID, stream: "stderr", red: red}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	if err := cmd.Start(); err != nil {
		removeScratch()
		// exec errors name the binary, never the env.
		return nil, err
	}
	h := &handle{pid: cmd.Process.Pid, grace: d.grace, exited: make(chan error, 1), done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		stdout.flush()
		stderr.flush()
		// The leader is gone; nothing of its group may outlive it. The
		// group id stays reserved while any member lives, so this cannot
		// hit an unrelated group that still has members.
		_ = syscall.Kill(-h.pid, syscall.SIGKILL)
		removeScratch()
		h.exited <- err
		close(h.exited)
		close(h.done)
	}()
	// Stop on Start ctx cancel as well as Stop; the watcher ends with the
	// process.
	go func() {
		select {
		case <-ctx.Done():
			_ = h.Stop(context.Background())
		case <-h.done:
		}
	}()
	return h, nil
}

// newScratch makes a scratch launch's temporary directory with its
// workspace and sessions subdirectories.
func newScratch() (string, error) {
	dir, err := os.MkdirTemp("", "huddle-scratch-")
	if err != nil {
		return "", err
	}
	for _, sub := range []string{"workspace", "sessions"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o700); err != nil {
			_ = os.RemoveAll(dir)
			return "", err
		}
	}
	return dir, nil
}

// buildEnv is spec.Env, then the three hub variables, so the hub's values
// win over anything spec.Env says for the same names.
func buildEnv(launchID string, specEnv map[string]string, dial runtime.DialInfo) []string {
	env := make([]string, 0, len(specEnv)+3)
	for k, v := range specEnv {
		switch k {
		case "HUDDLE_HUB_ADDR", "HUDDLE_HUB_TOKEN", "HUDDLE_LAUNCH_ID":
			continue
		}
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	return append(env,
		"HUDDLE_HUB_ADDR="+dial.Addr,
		"HUDDLE_HUB_TOKEN="+dial.Token,
		"HUDDLE_LAUNCH_ID="+launchID,
	)
}

// lineLogger is an io.Writer that logs each complete line, redacted.
type lineLogger struct {
	log    *zap.Logger
	launch string
	stream string
	red    *redactor

	mu        sync.Mutex
	buf       []byte
	truncated bool // the current line overflowed maxLine; drop until '\n'
}

func (l *lineLogger) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		if !l.truncated {
			l.buf = append(l.buf, chunk...)
			if len(l.buf) > maxLine {
				l.emit(true)
				l.truncated = true
			}
		}
		if i < 0 {
			break
		}
		if !l.truncated {
			l.emit(false)
		}
		l.truncated = false
		p = p[i+1:]
	}
	return n, nil
}

// flush logs a final line with no newline.
func (l *lineLogger) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 && !l.truncated {
		l.emit(false)
	}
	l.buf = nil
	l.truncated = false
}

// emit logs l.buf and resets it. A truncated line is redacted whole before
// it is cut, and any tail that could be the start of a secret is cut too,
// so a secret straddling the cut never leaks its prefix.
func (l *lineLogger) emit(truncated bool) {
	line := l.red.redact(string(l.buf))
	if truncated {
		if len(line) > maxLine {
			line = line[:maxLine]
		}
		line = l.red.cutSecretPrefix(line)
	}
	l.buf = l.buf[:0]
	l.log.Info("harness output",
		zap.String("launch", l.launch),
		zap.String("stream", l.stream),
		zap.String("line", line),
		zap.Bool("truncated", truncated),
	)
}

// redactor removes every secret value from text.
type redactor struct {
	values []string // longest first
}

func newRedactor(secrets []string) *redactor {
	seen := make(map[string]bool)
	values := make([]string, 0, len(secrets))
	for _, v := range secrets {
		if v != "" && !seen[v] {
			seen[v] = true
			values = append(values, v)
		}
	}
	// The long lines of a multi-line value (IMM-2611): each is shorter than
	// its value, so the sort below still replaces the whole value first.
	for _, v := range values {
		for _, line := range runtime.SecretLines(v) {
			if !seen[line] {
				seen[line] = true
				values = append(values, line)
			}
		}
	}
	// Longest first, so a value that contains another is replaced whole
	// before the shorter one can split it.
	sort.Slice(values, func(i, j int) bool {
		if len(values[i]) != len(values[j]) {
			return len(values[i]) > len(values[j])
		}
		return values[i] < values[j]
	})
	return &redactor{values: values}
}

func (r *redactor) redact(s string) string {
	for _, v := range r.values {
		s = strings.ReplaceAll(s, v, redaction)
	}
	return s
}

// cutSecretPrefix drops the longest tail of s that is a proper prefix of a
// secret, for a line that was cut mid-way.
func (r *redactor) cutSecretPrefix(s string) string {
	cut := 0
	for _, v := range r.values {
		for k := len(v) - 1; k > cut; k-- {
			if strings.HasSuffix(s, v[:k]) {
				cut = k
				break
			}
		}
	}
	return s[:len(s)-cut]
}

// handle is one running process group.
type handle struct {
	pid    int
	grace  time.Duration
	exited chan error
	done   chan struct{}

	stopOnce sync.Once
	stopErr  error
}

// PID returns the leader's process id, for tests and observability.
func (h *handle) PID() int { return h.pid }

// Exited implements runtime.Handle. It yields the exit status once and is
// then closed.
func (h *handle) Exited() <-chan error { return h.exited }

// Stop implements runtime.Handle. The first call sends SIGTERM to the whole
// process group and arranges a SIGKILL of the group once the grace period
// has passed, so a harness that handles SIGTERM can finish its agents and
// flush its stream. Every call waits for the leader to be reaped; if ctx
// ends first, the group is killed at once and ctx's error returned. It is
// idempotent.
func (h *handle) Stop(ctx context.Context) error {
	h.stopOnce.Do(func() {
		select {
		case <-h.done:
			return // already exited and its group killed
		default:
		}
		if err := syscall.Kill(-h.pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			h.stopErr = err
			return
		}
		go func() {
			t := time.NewTimer(h.grace)
			defer t.Stop()
			select {
			case <-h.done:
			case <-t.C:
				h.kill()
			}
		}()
	})
	if h.stopErr != nil {
		return h.stopErr
	}
	select {
	case <-h.done:
		return nil
	case <-ctx.Done():
		h.kill()
		return ctx.Err()
	}
}

// kill sends SIGKILL to the group unless the leader has already been
// reaped (the exit watcher has killed the group by then).
func (h *handle) kill() {
	select {
	case <-h.done:
		return
	default:
	}
	_ = syscall.Kill(-h.pid, syscall.SIGKILL)
}
