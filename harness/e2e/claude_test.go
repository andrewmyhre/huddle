// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Package e2e runs real harnesses against a real hub. Every test here is
// skipped unless its environment variable asks for it, so `go test ./...`
// stays hermetic.
package e2e

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/runtime/local"
	"github.com/andrewmyhre/huddle/harness/state"
)

const (
	defaultOllamaURL   = "http://192.168.77.11:11434"
	defaultOllamaModel = "qwen3.8:27b"
	helloWait          = 60 * time.Second
	turnWait           = 10 * time.Minute
	exitWait           = 30 * time.Second
	rootAgentID        = "main"
	promptID           = "p1"
	// noteFile is the file the prompt asks the model to Read; its contents
	// are a token the model would not otherwise produce.
	noteFile  = "note.txt"
	noteToken = "HUDDLE-E2E-7319"
)

// prompt asks for a Read the harness allows, a Bash call it denies, and a
// sub-agent (the dispatch_agent tool, allowed; the SDK's Agent tool is not
// offered, IMM-2655) that reads the same file. Read needs
// an absolute path, so the note's path is spelled out. It also tells the
// model not to retry: a local model left to itself can keep re-issuing a
// denied call.
func prompt(notePath string) string {
	return fmt.Sprintf(`You are being tested. Do exactly these three steps, in order, and nothing else.

Step 1: call the Read tool with file_path %q.

Step 2: call the Bash tool with the command "ls -la".

Step 3: call the mcp__huddle__dispatch_agent tool (the sub-agent tool) with agent_type "general-purpose", description "read the note", and prompt "Use the Read tool to read the file %s and reply with its exact contents."

A call may be denied. If a call is denied, do not retry it and do not try another tool: go to the next step. After step 3, reply with one short sentence saying what happened.`, notePath, notePath)
}

// TestClaudeHarnessAgainstOllama starts the built Claude harness through the
// local driver, sends it one prompt, and checks the structured stream that
// comes back: Hello with its allowlist, the root agent, a Read that
// SUCCEEDED and a Bash that was DENIED, raw hooks, the turn, a dispatch_agent
// call whose request the test answers itself (IMM-2655: there is no server
// here to run a child), and a clean Session.Stop that
// ends with STOPPED.
func TestClaudeHarnessAgainstOllama(t *testing.T) {
	if os.Getenv("HUDDLE_TEST_CLAUDE_HARNESS") != "1" {
		t.Skip("set HUDDLE_TEST_CLAUDE_HARNESS=1 to run the Claude harness against Ollama (see harnesses/claude/README.md)")
	}
	mainJS, err := filepath.Abs(filepath.Join("..", "..", "harnesses", "claude", "dist", "main.js"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mainJS); err != nil {
		t.Fatalf("harness not built: %s is missing; run `cd harnesses/claude && pnpm install --frozen-lockfile && pnpm build`", mainJS)
	}
	node, err := exec.LookPath(envOr("HUDDLE_TEST_NODE", "node"))
	if err != nil {
		t.Fatalf("node not found (set HUDDLE_TEST_NODE): %v", err)
	}
	baseURL := envOr("HUDDLE_TEST_OLLAMA_URL", defaultOllamaURL)
	model := envOr("HUDDLE_TEST_OLLAMA_MODEL", defaultOllamaModel)

	workDir := t.TempDir()
	for _, f := range []string{"alpha.txt", "beta.txt", "gamma.txt"} {
		if err := os.WriteFile(filepath.Join(workDir, f), []byte(f+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	notePath := filepath.Join(workDir, noteFile)
	if err := os.WriteFile(notePath, []byte(noteToken+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()

	logs := &lockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("hub and harness log:\n%s", logs.String())
		}
	})
	logger := logs.logger()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	driver := &exitDriver{Driver: local.New(logger)}
	h := hub.New(hub.Options{Driver: driver, Addr: lis.Addr().String(), Logger: logger})
	srv := grpc.NewServer()
	h.Register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sess, err := h.Launch(ctx, hub.Spec{
		HarnessKind: "claude-agent-sdk",
		Command:     []string{node, mainJS},
		Env:         harnessEnv(baseURL, model, workDir, home),
		WorkDir:     workDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Stop(context.Background()) })

	rec := newRecorder(sess)

	// Hello, with the capabilities the harness claims.
	hello := rec.waitFor(t, helloWait, "Hello", func(m *harnessv1.FromHarness) bool { return m.GetHello() != nil }).GetHello()
	caps := hello.GetCapabilities()
	if hello.GetHarnessKind() != "claude-agent-sdk" {
		t.Errorf("Hello harness_kind = %q, want claude-agent-sdk", hello.GetHarnessKind())
	}
	if !caps.GetSubagentTools() || !caps.GetSubagentState() || !caps.GetExactParentLinks() || !caps.GetAgentModel() || !caps.GetAgentProvider() {
		t.Errorf("Hello capabilities = %v, want subagent_tools, subagent_state, exact_parent_links, agent_model and agent_provider", caps)
	}
	if len(caps.GetHookNames()) == 0 {
		t.Errorf("Hello hook_names is empty")
	}
	for _, n := range caps.GetHookNames() {
		if n == "" {
			t.Errorf("Hello hook_names has an empty name: %q", caps.GetHookNames())
		}
	}

	allowed := map[string]bool{}
	for _, n := range caps.GetAllowedTools() {
		allowed[n] = true
	}
	for _, n := range []string{"Read", "mcp__huddle__dispatch_agent"} {
		if !allowed[n] {
			t.Errorf("Hello allowed_tools = %q, want it to include %s", caps.GetAllowedTools(), n)
		}
	}
	for _, n := range []string{"Bash", "Edit", "Write", "Agent", "Task"} {
		if allowed[n] {
			t.Errorf("Hello allowed_tools = %q, want it to exclude %s", caps.GetAllowedTools(), n)
		}
	}

	if err := sess.Prompt(ctx, promptID, prompt(notePath)); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	started := time.Now()
	tc := rec.waitFor(t, turnWait, "TurnCompleted", func(m *harnessv1.FromHarness) bool {
		return m.GetAgentEvent().GetTurnCompleted().GetPromptId() == promptID
	}).GetAgentEvent().GetTurnCompleted()
	t.Logf("turn completed in %v: success=%v error=%q", time.Since(started).Round(time.Second), tc.GetSuccess(), tc.GetError())

	events := rec.snapshot()

	// The root agent.
	v := sess.View()
	root := v.Agent(rootAgentID)
	if root == nil || root.ParentID != "" {
		t.Fatalf("no root agent %q in the view: %s", rootAgentID, formatTree(v))
	}
	if root.Model != model {
		t.Errorf("root model = %q, want %q", root.Model, model)
	}

	// The allowlist: a tool in Hello's allowed_tools is never DENIED and
	// every other tool always is. Read must have run and Bash must have been
	// denied, or one side of the rule is unexercised.
	tools := toolOutcomes(events)
	for id, tool := range tools {
		denied := tool.status == harnessv1.ToolStatus_DENIED
		if allowed[tool.name] && denied {
			t.Errorf("allowed tool %s (%s) on %s was DENIED", id, tool.name, tool.agent)
		}
		if !allowed[tool.name] && !denied {
			t.Errorf("tool %s (%s) on %s finished %v, want DENIED", id, tool.name, tool.agent, tool.status)
		}
		t.Logf("TOOL: %s on %s finished %v", tool.name, tool.agent, tool.status)
	}
	if countToolStatus(tools, "Read", harnessv1.ToolStatus_SUCCEEDED) == 0 {
		t.Errorf("no Read SUCCEEDED; the allowed path is unexercised")
	}
	if countToolStatus(tools, "Bash", harnessv1.ToolStatus_DENIED) == 0 {
		t.Errorf("no Bash DENIED; the denied path is unexercised")
	}

	// Raw hooks, each classified.
	hooks := 0
	for _, m := range events {
		hk := m.GetAgentEvent().GetHook()
		if hk == nil {
			continue
		}
		hooks++
		if hk.GetName() == "" || hk.GetCategory() == harnessv1.HookCategory_HOOK_CATEGORY_UNSPECIFIED {
			t.Errorf("hook %q has category %v", hk.GetName(), hk.GetCategory())
		}
		if hk.GetPayloadJson() == "" {
			t.Errorf("hook %q has an empty payload", hk.GetName())
		}
	}
	if hooks == 0 {
		t.Errorf("no Hook events")
	}
	if len(tools) > 0 && countHook(events, "PreToolUse") == 0 {
		t.Errorf("tools ran but no PreToolUse hook was forwarded")
	}

	// The sub-agent goes through dispatch_agent (IMM-2655): a call of that
	// tool, finished from the answer above, and no in-process Agent or Task.
	if countTool(tools, "mcp__huddle__dispatch_agent") == 0 {
		t.Errorf("no dispatch_agent call (Agent/Task attempts: %d)", countTool(tools, "Agent")+countTool(tools, "Task"))
	}
	if countTool(tools, "Agent")+countTool(tools, "Task") != 0 {
		t.Errorf("the in-process Agent or Task tool ran: it must not be offered")
	}
	if len(subAgents(events)) != 0 {
		t.Errorf("an in-process sub-agent started: %d", len(subAgents(events)))
	}

	// The normal stop: Session.Stop has the local driver send SIGTERM, and
	// the harness finishes every agent STOPPED, flushes the stream and
	// exits 0 well inside the grace period, before any SIGKILL.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), exitWait)
	defer stopCancel()
	stopStarted := time.Now()
	if err := sess.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	stopTook := time.Since(stopStarted)
	if stopTook >= local.DefaultStopGrace {
		t.Errorf("Stop took %v, past the %v grace: the harness was killed, not stopped", stopTook, local.DefaultStopGrace)
	}
	t.Logf("stop took %v", stopTook.Round(time.Millisecond))
	select {
	case err := <-driver.exit():
		if err != nil {
			t.Errorf("harness exit after Stop = %v, want a clean exit", err)
		}
	case <-time.After(exitWait):
		t.Fatalf("no harness exit status within %v of Stop", exitWait)
	}
	select {
	case <-rec.done:
	case <-time.After(exitWait):
		t.Fatalf("events not closed within %v of Stop", exitWait)
	}
	if err := sess.EventsErr(); err != nil {
		t.Errorf("EventsErr = %v", err)
	}
	events = rec.snapshot()
	v = sess.View()
	if n := v.Agent(rootAgentID); n == nil || n.State != harnessv1.AgentState_STOPPED {
		t.Errorf("root after Stop: %s", formatTree(v))
	}
	if v.Gap {
		t.Errorf("view has a seq gap: %s", formatTree(v))
	}

	t.Logf("SUMMARY\n%s", summarize(events, v))
}

// harnessEnv is the harness's whole environment: the local driver passes
// nothing else, so no host credential (a real ANTHROPIC_API_KEY,
// CLAUDE_CODE_OAUTH_TOKEN) can reach it.
func harnessEnv(baseURL, model, workDir, home string) map[string]string {
	return map[string]string{
		"PATH":               os.Getenv("PATH"),
		"HOME":               home,
		"ANTHROPIC_BASE_URL": baseURL,
		"ANTHROPIC_API_KEY":  "ollama",
		"HUDDLE_MODEL":       model,
		"HUDDLE_PROVIDER":    "ollama",
		"HUDDLE_WORKDIR":     workDir,
		"CLAUDE_CONFIG_DIR":  filepath.Join(home, ".claude"),
		// Every model the SDK might pick on its own goes to Ollama too.
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":            model,
		"ANTHROPIC_DEFAULT_SONNET_MODEL":           model,
		"ANTHROPIC_DEFAULT_OPUS_MODEL":             model,
		"ANTHROPIC_SMALL_FAST_MODEL":               model,
		"CLAUDE_CODE_SUBAGENT_MODEL":               model,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		"DISABLE_AUTOUPDATER":                      "1",
		"DISABLE_TELEMETRY":                        "1",
	}
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// exitDriver is the local driver plus a copy of each harness's exit status,
// which the hub otherwise consumes from the handle.
type exitDriver struct {
	*local.Driver
	mu     sync.Mutex
	exited chan error
}

func (d *exitDriver) Start(ctx context.Context, id string, spec runtime.Spec, dial runtime.DialInfo) (runtime.Handle, error) {
	h, err := d.Driver.Start(ctx, id, spec, dial)
	if err != nil {
		return nil, err
	}
	tee := &teeHandle{Handle: h, out: make(chan error, 1)}
	copyCh := make(chan error, 1)
	d.mu.Lock()
	d.exited = copyCh
	d.mu.Unlock()
	go func() {
		err := <-h.Exited()
		copyCh <- err
		tee.out <- err
		close(tee.out)
	}()
	return tee, nil
}

func (d *exitDriver) exit() <-chan error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.exited
}

type teeHandle struct {
	runtime.Handle
	out chan error
}

func (h *teeHandle) Exited() <-chan error { return h.out }

// recorder drains a session's events so the hub never sees a slow
// consumer, and lets the test wait on them.
type recorder struct {
	mu     sync.Mutex
	events []*harnessv1.FromHarness
	added  chan struct{}
	done   chan struct{}
}

func newRecorder(sess *hub.Session) *recorder {
	// A dispatch_agent request (IMM-2655) has no server behind it here, so the
	// recorder answers it with a fixed reply, as the server would a finished child.
	r := &recorder{added: make(chan struct{}, 1), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		for m := range sess.Events() {
			if d := m.GetDispatchRequested(); d != nil {
				go func() {
					_ = sess.RespondDispatch(context.Background(), &harnessv1.DispatchResult{RequestId: d.GetRequestId(), Text: noteToken})
				}()
			}
			r.mu.Lock()
			r.events = append(r.events, m)
			r.mu.Unlock()
			select {
			case r.added <- struct{}{}:
			default:
			}
		}
	}()
	return r
}

func (r *recorder) snapshot() []*harnessv1.FromHarness {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*harnessv1.FromHarness(nil), r.events...)
}

// waitFor returns the first recorded event matching ok, waiting up to d.
func (r *recorder) waitFor(t *testing.T, d time.Duration, what string, ok func(*harnessv1.FromHarness) bool) *harnessv1.FromHarness {
	t.Helper()
	deadline := time.After(d)
	seen := 0
	for {
		evs := r.snapshot()
		for ; seen < len(evs); seen++ {
			if ok(evs[seen]) {
				return evs[seen]
			}
		}
		select {
		case <-r.added:
		case <-r.done:
			if len(r.snapshot()) == seen {
				t.Fatalf("events closed waiting for %s; got %d events:\n%s", what, seen, kindCounts(r.snapshot()))
			}
		case <-deadline:
			t.Fatalf("timed out after %v waiting for %s; got %d events:\n%s", d, what, seen, kindCounts(r.snapshot()))
		}
	}
}

type toolOutcome struct {
	name   string
	agent  string
	status harnessv1.ToolStatus
}

// toolOutcomes maps each started tool call to how it finished
// (TOOL_STATUS_UNSPECIFIED when it never did).
func toolOutcomes(events []*harnessv1.FromHarness) map[string]*toolOutcome {
	out := map[string]*toolOutcome{}
	for _, m := range events {
		ev := m.GetAgentEvent()
		if s := ev.GetToolStarted(); s != nil {
			out[s.GetToolCallId()] = &toolOutcome{name: s.GetName(), agent: ev.GetAgentId()}
		}
	}
	for _, m := range events {
		if f := m.GetAgentEvent().GetToolFinished(); f != nil {
			if o := out[f.GetToolCallId()]; o != nil {
				o.status = f.GetStatus()
			}
		}
	}
	return out
}

func countTool(tools map[string]*toolOutcome, name string) int {
	n := 0
	for _, o := range tools {
		if o.name == name {
			n++
		}
	}
	return n
}

func countToolStatus(tools map[string]*toolOutcome, name string, status harnessv1.ToolStatus) int {
	n := 0
	for _, o := range tools {
		if o.name == name && o.status == status {
			n++
		}
	}
	return n
}

func countHook(events []*harnessv1.FromHarness, name string) int {
	n := 0
	for _, m := range events {
		if m.GetAgentEvent().GetHook().GetName() == name {
			n++
		}
	}
	return n
}

func subAgents(events []*harnessv1.FromHarness) []*harnessv1.AgentEvent {
	var out []*harnessv1.AgentEvent
	for _, m := range events {
		ev := m.GetAgentEvent()
		if s := ev.GetAgentStarted(); s != nil && ev.GetAgentId() != rootAgentID {
			out = append(out, ev)
		}
	}
	return out
}

// kind names one FromHarness message for the summary.
func kind(m *harnessv1.FromHarness) string {
	switch {
	case m.GetHello() != nil:
		return "Hello"
	case m.GetHeartbeat() != nil:
		return "Heartbeat"
	case m.GetSnapshot() != nil:
		return "Snapshot"
	}
	ev := m.GetAgentEvent()
	switch {
	case ev.GetAgentStarted() != nil:
		return "AgentStarted"
	case ev.GetStateChanged() != nil:
		return "StateChanged(" + ev.GetStateChanged().GetState().String() + ")"
	case ev.GetToolStarted() != nil:
		return "ToolStarted(" + ev.GetToolStarted().GetName() + ")"
	case ev.GetToolFinished() != nil:
		return "ToolFinished(" + ev.GetToolFinished().GetStatus().String() + ")"
	case ev.GetTurnStarted() != nil:
		return "TurnStarted"
	case ev.GetTurnCompleted() != nil:
		return fmt.Sprintf("TurnCompleted(success=%v)", ev.GetTurnCompleted().GetSuccess())
	case ev.GetMessage() != nil:
		return "Message"
	case ev.GetAgentFinished() != nil:
		return "AgentFinished(" + ev.GetAgentFinished().GetState().String() + ")"
	case ev.GetHook() != nil:
		return "Hook(" + ev.GetHook().GetName() + "/" + strings.TrimPrefix(ev.GetHook().GetCategory().String(), "HOOK_CATEGORY_") + ")"
	case ev.GetProviderError() != nil:
		return fmt.Sprintf("ProviderError(%d, retrying=%v)", ev.GetProviderError().GetStatusCode(), ev.GetProviderError().GetRetrying())
	case ev.GetCompaction() != nil:
		return "Compaction(" + ev.GetCompaction().GetPhase().String() + ")"
	case ev.GetWorkspaceChanged() != nil:
		return "WorkspaceChanged"
	case ev.GetTaskUpdated() != nil:
		return "TaskUpdated(" + ev.GetTaskUpdated().GetStatus().String() + ")"
	}
	return "unknown"
}

func kindCounts(events []*harnessv1.FromHarness) string {
	counts := map[string]int{}
	for _, m := range events {
		counts[kind(m)]++
	}
	names := make([]string, 0, len(counts))
	for k := range counts {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, k := range names {
		fmt.Fprintf(&b, "  %-44s %d\n", k, counts[k])
	}
	return b.String()
}

func summarize(events []*harnessv1.FromHarness, v state.View) string {
	var b strings.Builder
	fmt.Fprintf(&b, "events: %d\n%s", len(events), kindCounts(events))
	b.WriteString("agent tree:\n")
	b.WriteString(formatTree(v))
	return b.String()
}

func formatTree(v state.View) string {
	var b strings.Builder
	var walk func(ns []*state.Node, depth int)
	walk = func(ns []*state.Node, depth int) {
		for _, n := range ns {
			fmt.Fprintf(&b, "  %s%s state=%v model=%s provider=%s last_seq=%d",
				strings.Repeat("  ", depth), n.ID, n.State, n.Model, n.Provider, n.LastSeq)
			if n.ParentToolCallID != "" {
				fmt.Fprintf(&b, " parent_tool_call=%s", n.ParentToolCallID)
			}
			b.WriteString("\n")
			walk(n.Children, depth+1)
		}
	}
	walk(v.Roots, 0)
	if len(v.Roots) == 0 {
		b.WriteString("  (empty)\n")
	}
	return b.String()
}

// lockedBuffer is a zap sink the test can read back on failure.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedBuffer) logger() *zap.Logger {
	enc := zap.NewDevelopmentEncoderConfig()
	return zap.New(zapcore.NewCore(zapcore.NewConsoleEncoder(enc), zapcore.AddSync(l), zap.InfoLevel))
}
