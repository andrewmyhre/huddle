// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Command fakeharness is a scripted harness for the hub tests. It dials the
// hub with HUDDLE_HUB_ADDR, HUDDLE_HUB_TOKEN and HUDDLE_LAUNCH_ID, the way a
// real harness container does, and plays the script named by FAKE_SCRIPT:
//
//   - basic: Hello, a root agent that goes IDLE, heartbeats. Each Prompt
//     opens a turn, says one message and completes it. A Prompt whose text
//     is "drop" makes the root WORKING without telling the hub, drops the
//     stream, waits FAKE_REDIAL_DELAY and redials; the hub only learns the
//     new state from the Snapshot it requests. Every SnapshotRequest is
//     answered with the full tree.
//   - midtool: as basic, then the root starts a Task tool, a child agent
//     under it starts a Bash tool, and it prints "midtool ready". It keeps
//     heartbeating until it is killed.
//   - FAKE_DIAL_DELAY (any script) sleeps before dialing, and FAKE_HEARTBEAT
//     sets the heartbeat interval; together they model a dial slower than a
//     heartbeat tick (IMM-2544).
//   - FAKE_CRASH_DELAY sets how long a "crash" prompt holds its request
//     before exiting (default 100ms).
//   - nohello: dials and sends nothing.
//   - echoenv: prints FAKE_SECRET and HUDDLE_HUB_TOKEN to stdout and
//     stderr, then runs basic.
//   - permission (IMM-2011): as basic, but a Prompt whose text is
//     "run <command>" starts a Bash tool call for it. With
//     HUDDLE_ASK_PERMISSION set (Hello then advertises permission_requests)
//     the call is held: the root goes AWAITING_PERMISSION and sends a
//     PermissionRequested, and the matching PermissionDecision runs it (the
//     tool succeeds and the root says "ran <command>") or denies it (the
//     tool finishes DENIED and the root says "denied: <message>"), each
//     confirmed with a PermissionResolved echoing the decision's audit,
//     and the turn completes. Without the env the call is denied at once.
//     With it set Hello also advertises project_permission_rules (IMM-2417):
//     a PermissionRules message replaces the rules, and a "run <command>" a
//     rule names (exactly, or as `prefix:*`) is allowed with no hold, as a
//     PermissionRequested then a PermissionResolved answered by RULE with
//     the rule's text.
//     A Prompt "crash <command>" holds the call the same way, then exits 3.
//     A Prompt "redial <command>" holds the call the same way, then drops
//     the stream and redials as "drop" does (IMM-2012), still holding it.
//   - question (IMM-2015): as basic, but a Prompt "ask" starts an
//     AskUserQuestion tool call that asks two questions: "Which colour?"
//     (Red, Blue) and "Which sizes?" (S, M, L; multi_select). With
//     HUDDLE_ASK_PERMISSION set (Hello then advertises question_requests)
//     the root goes AWAITING_PERMISSION and sends a QuestionAsked; the
//     matching QuestionAnswer is confirmed with a QuestionAnswered carrying
//     each reply and the answer text (fakeAnswerText, or "timed out" for an
//     answer by TIMEOUT, IMM-2177), the tool succeeds,
//     and the root says "answers: <first> | <second>". Without the env the
//     call is denied at once. A Prompt "ask crash" holds the question the
//     same way, then exits 3.
//
// With FAKE_ON_TERM=finish, SIGTERM finishes every agent STOPPED, closes the
// stream and exits 0 once the hub has ended it, the way the real harness
// stops; otherwise SIGTERM kills it (the Go default).
//
// When an Attach stream ends, it prints "stream ended code=<gRPC code>".
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

type harness struct {
	client harnessv1.HarnessHubClient
	script string
	echo   bool

	mu sync.Mutex
	// cwdSent is whether the root reported FAKE_CWD yet (IMM-2579).
	cwdSent bool
	seqs    map[string]uint64
	nodes   map[string]*harnessv1.AgentNode
	order   []string
	stream  harnessv1.HarnessHub_AttachClient
	cancel  context.CancelFunc
	// ask is HUDDLE_ASK_PERMISSION; held are the calls held for a decision,
	// by request id (the permission script).
	ask  bool
	held map[string]heldCall
	// asked are the questions held for an answer (the question script).
	asked map[string]heldQuestion
	// rules are the project's always-allow rules last received (the
	// permission script, IMM-2417): a Bash call whose command a rule names
	// exactly, or by a `prefix:*`, is allowed without a hold.
	rules []*harnessv1.PermissionRule
}

// heldQuestion is an AskUserQuestion call the question script holds.
type heldQuestion struct {
	promptID, callID string
	questions        []*harnessv1.Question
}

// heldCall is a Bash call the permission script holds for a decision.
type heldCall struct {
	promptID, callID, command string
}

func main() {
	conn, err := grpc.NewClient("passthrough:///"+os.Getenv("HUDDLE_HUB_ADDR"),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		fmt.Println("dial failed:", err)
		os.Exit(2)
	}
	h := &harness{
		client: harnessv1.NewHarnessHubClient(conn),
		script: os.Getenv("FAKE_SCRIPT"),
		seqs:   map[string]uint64{},
		nodes:  map[string]*harnessv1.AgentNode{},
		ask:    os.Getenv("HUDDLE_ASK_PERMISSION") != "",
		held:   map[string]heldCall{},
		asked:  map[string]heldQuestion{},
	}
	if h.script == "echoenv" {
		fmt.Println("secret on stdout:", os.Getenv("FAKE_SECRET"), "token:", os.Getenv("HUDDLE_HUB_TOKEN"))
		fmt.Fprintln(os.Stderr, "secret on stderr:", os.Getenv("FAKE_SECRET"), "token:", os.Getenv("HUDDLE_HUB_TOKEN"))
		h.echo = true
		h.script = "basic"
	}
	if h.script == "nohello" {
		st := h.dial()
		var m harnessv1.ToHarness
		err := st.RecvMsg(&m)
		fmt.Println("stream ended code=" + status.Code(err).String())
		os.Exit(0)
	}
	h.run()
}

// crashDelay is how long a "crash" prompt holds its request before the process
// exits: FAKE_CRASH_DELAY, default 100ms. It is the only window in which a
// test can see the request pending, so a test run on a loaded node sets it
// long (IMM-2544: at 100ms the observer missed it and waited out 30s).
func crashDelay() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("FAKE_CRASH_DELAY")); err == nil {
		return d
	}
	return 100 * time.Millisecond
}

func (h *harness) dial() harnessv1.HarnessHub_AttachClient {
	ctx, cancel := context.WithCancel(context.Background())
	ctx = metadata.AppendToOutgoingContext(ctx,
		"huddle-launch-id", os.Getenv("HUDDLE_LAUNCH_ID"),
		"authorization", "Bearer "+os.Getenv("HUDDLE_HUB_TOKEN"))
	st, err := h.client.Attach(ctx)
	if err != nil {
		fmt.Println("attach failed:", err)
		os.Exit(2)
	}
	h.mu.Lock()
	h.stream, h.cancel = st, cancel
	h.mu.Unlock()
	return st
}

func (h *harness) send(m *harnessv1.FromHarness) {
	h.mu.Lock()
	defer h.mu.Unlock()
	_ = h.stream.Send(m)
}

func (h *harness) hello() {
	h.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{
		HarnessId: "fake-1", HarnessKind: "fake-harness", HarnessVersion: "1",
		Capabilities: &harnessv1.Capabilities{SubagentTools: true, SubagentState: true, ExactParentLinks: true,
			PermissionRequests:     h.script == "permission" && h.ask,
			ProjectPermissionRules: h.script == "permission" && h.ask && os.Getenv("FAKE_NO_RULES") == "",
			QuestionRequests:       h.script == "question" && h.ask},
	}}})
}

// event records ev in the local tree (so snapshots are true) and, when
// tell is set, sends it.
func (h *harness) event(id string, tell bool, fill func(*harnessv1.AgentEvent), node func(*harnessv1.AgentNode)) {
	h.mu.Lock()
	h.seqs[id]++
	ev := &harnessv1.AgentEvent{AgentId: id, Seq: h.seqs[id]}
	fill(ev)
	n := h.nodes[id]
	if n == nil {
		n = &harnessv1.AgentNode{AgentId: id, State: harnessv1.AgentState_STARTING}
		h.nodes[id] = n
		h.order = append(h.order, id)
	}
	node(n)
	n.LastSeq = ev.Seq
	h.mu.Unlock()
	if tell {
		h.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}})
	}
}

func (h *harness) started(id, parent, parentTool string) {
	h.event(id, true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_AgentStarted{AgentStarted: &harnessv1.AgentStarted{
			ParentAgentId: parent, ParentToolCallId: parentTool, Name: id, Model: "m", Provider: "p",
		}}
	}, func(n *harnessv1.AgentNode) {
		n.ParentAgentId, n.ParentToolCallId, n.Name, n.Model, n.Provider = parent, parentTool, id, "m", "p"
	})
}

func (h *harness) setState(id string, s harnessv1.AgentState, tell bool) {
	h.event(id, tell, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_StateChanged{StateChanged: &harnessv1.StateChanged{State: s}}
	}, func(n *harnessv1.AgentNode) { n.State = s })
}

func (h *harness) tool(id, callID, name string) {
	h.event(id, true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_ToolStarted{ToolStarted: &harnessv1.ToolStarted{ToolCallId: callID, Name: name}}
	}, func(n *harnessv1.AgentNode) {
		n.ToolsInFlight = append(n.ToolsInFlight, &harnessv1.ToolCall{ToolCallId: callID, Name: name})
	})
}

func (h *harness) turn(promptID string) {
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_TurnStarted{TurnStarted: &harnessv1.TurnStarted{TurnId: "t-" + promptID, PromptId: promptID}}
	}, func(*harnessv1.AgentNode) {})
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_Message{Message: &harnessv1.Message{Text: "reply to " + promptID}}
	}, func(*harnessv1.AgentNode) {})
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{TurnId: "t-" + promptID, PromptId: promptID, Success: true}}
	}, func(*harnessv1.AgentNode) {})
}

// finishAll sends AgentFinished{STOPPED} for every agent, then half-closes
// the stream; the main loop exits when the hub ends it.
func (h *harness) finishAll() {
	h.mu.Lock()
	ids := append([]string(nil), h.order...)
	h.mu.Unlock()
	for _, id := range ids {
		h.event(id, true, func(ev *harnessv1.AgentEvent) {
			ev.Kind = &harnessv1.AgentEvent_AgentFinished{AgentFinished: &harnessv1.AgentFinished{State: harnessv1.AgentState_STOPPED}}
		}, func(n *harnessv1.AgentNode) { n.State = harnessv1.AgentState_STOPPED })
	}
	h.mu.Lock()
	_ = h.stream.CloseSend()
	h.mu.Unlock()
}

func (h *harness) snapshot(reqID string) {
	h.mu.Lock()
	snap := &harnessv1.Snapshot{RequestId: reqID}
	for _, id := range h.order {
		snap.Agents = append(snap.Agents, h.nodes[id])
	}
	m := &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Snapshot{Snapshot: snap}}
	_ = h.stream.Send(m)
	h.mu.Unlock()
}

func (h *harness) run() {
	interval := 50 * time.Millisecond
	if d, err := time.ParseDuration(os.Getenv("FAKE_HEARTBEAT")); err == nil {
		interval = d
	}
	if d, err := time.ParseDuration(os.Getenv("FAKE_DIAL_DELAY")); err == nil {
		time.Sleep(d)
	}
	st := h.dial()
	// Started after the dial: h.stream is nil until it returns, and a tick
	// before that (a dial slower than interval, as on a starved CI node)
	// dereferenced it and killed the process with exit status 2 before
	// Hello (IMM-2544).
	go func() {
		for range time.Tick(interval) {
			h.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Heartbeat{Heartbeat: &harnessv1.Heartbeat{}}})
		}
	}()
	if os.Getenv("FAKE_ON_TERM") == "finish" {
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		go func() {
			<-term
			h.finishAll()
		}()
	}
	h.hello()
	h.started("root", "", "")
	h.setState("root", harnessv1.AgentState_IDLE, true)
	if h.script == "midtool" {
		h.setState("root", harnessv1.AgentState_WORKING, true)
		h.tool("root", "task-1", "Task")
		h.started("child", "root", "task-1")
		h.setState("child", harnessv1.AgentState_WORKING, true)
		h.tool("child", "bash-1", "Bash")
		fmt.Println("midtool ready")
	}
	for {
		var m harnessv1.ToHarness
		if err := st.RecvMsg(&m); err != nil {
			fmt.Println("stream ended code=" + status.Code(err).String())
			os.Exit(0)
		}
		switch {
		case m.GetPrompt() != nil:
			p := m.GetPrompt()
			if h.echo {
				fmt.Println("prompt received")
			}
			if p.GetText() == "drop" {
				st = h.redial()
				continue
			}
			if h.script == "permission" {
				if cmd, ok := strings.CutPrefix(p.GetText(), "run "); ok {
					h.gated(p.GetPromptId(), "Bash", cmd)
					continue
				}
				// "write <path>" and "read <path>" hold a Write or Read call
				// whose only suggestion is the whole-tool rule (IMM-2417).
				if path, ok := strings.CutPrefix(p.GetText(), "write "); ok {
					// "write <path> -> <real>" is a path whose real target
					// (a symlink followed) is <real>; plain "write <path>"
					// resolves to itself (IMM-2579).
					path, real, _ := strings.Cut(path, " -> ")
					h.gated(p.GetPromptId(), "Write", path, real)
					continue
				}
				// "mcp <tool name>" holds a call of that tool, such as
				// mcp__monarch__list_accounts (IMM-2676).
				if name, ok := strings.CutPrefix(p.GetText(), "mcp "); ok {
					h.gated(p.GetPromptId(), name, "args")
					continue
				}
				if path, ok := strings.CutPrefix(p.GetText(), "read "); ok {
					h.gated(p.GetPromptId(), "Read", path)
					continue
				}
				if cmd, ok := strings.CutPrefix(p.GetText(), "redial "); ok {
					// Held across a reconnect: the hub only sees the
					// request again in the snapshot it asks for.
					h.gated(p.GetPromptId(), "Bash", cmd)
					// Long enough for the hub to list the request first.
					time.Sleep(300 * time.Millisecond)
					st = h.redial()
					h.setState("root", harnessv1.AgentState_AWAITING_PERMISSION, false)
					continue
				}
				if cmd, ok := strings.CutPrefix(p.GetText(), "crash "); ok {
					h.gated(p.GetPromptId(), "Bash", cmd)
					time.Sleep(crashDelay())
					os.Exit(3)
				}
			}
			if h.script == "question" && strings.HasPrefix(p.GetText(), "ask") {
				h.asking(p.GetPromptId())
				if p.GetText() == "ask crash" {
					time.Sleep(crashDelay())
					os.Exit(3)
				}
				continue
			}
			h.turn(p.GetPromptId())
		case m.GetPermissionRules() != nil:
			h.mu.Lock()
			h.rules = m.GetPermissionRules().GetRules()
			n := len(h.rules)
			h.mu.Unlock()
			fmt.Printf("rules received: %d\n", n)
		case m.GetPermissionDecision() != nil:
			h.decided(m.GetPermissionDecision())
		case m.GetQuestionAnswer() != nil:
			h.answered(m.GetQuestionAnswer())
		case m.GetSnapshotRequest() != nil:
			h.snapshot(m.GetSnapshotRequest().GetRequestId())
		}
	}
}

// gated opens a turn for promptID and starts a Bash call for command,
// holding it for a decision when asking is on and denying it otherwise.
//
// With FAKE_CWD set the root reports that working directory once, before its
// first call, and a Write request carries the real paths a real harness
// reports (IMM-2579): the target's (real, when given, else the path itself)
// and the working directory's (FAKE_CWD_REAL, else FAKE_CWD).
func (h *harness) gated(promptID, tool, command string, real ...string) {
	callID := "call-" + promptID
	if cwd := os.Getenv("FAKE_CWD"); cwd != "" {
		h.mu.Lock()
		sent := h.cwdSent
		h.cwdSent = true
		h.mu.Unlock()
		if !sent {
			h.event("root", true, func(ev *harnessv1.AgentEvent) {
				ev.Kind = &harnessv1.AgentEvent_WorkspaceChanged{WorkspaceChanged: &harnessv1.WorkspaceChanged{Cwd: cwd}}
			}, func(n *harnessv1.AgentNode) { n.Cwd = cwd })
		}
	}
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_TurnStarted{TurnStarted: &harnessv1.TurnStarted{TurnId: "t-" + promptID, PromptId: promptID}}
	}, func(*harnessv1.AgentNode) {})
	h.tool("root", callID, tool)
	if !h.ask {
		h.finishCall("root", callID, harnessv1.ToolStatus_DENIED, "permission prompts are off")
		h.say(promptID, "denied: permission prompts are off")
		return
	}
	reqID := "req-" + promptID
	key := "command"
	if tool != "Bash" {
		key = "file_path"
	}
	input, _ := json.Marshal(map[string]string{key: command})
	if rule, ok := h.ruleFor(tool, command); ok {
		// A project rule allows it: the pair the real harness sends, held
		// for nothing (IMM-2417).
		h.event("root", true, func(ev *harnessv1.AgentEvent) {
			ev.Kind = &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: &harnessv1.PermissionRequested{
				RequestId: reqID, ToolCallId: callID, ToolName: tool, InputJson: string(input)}}
		}, func(*harnessv1.AgentNode) {})
		// FAKE_RULE_RESOLVE_DELAY widens the gap between the pair, which
		// the real harness also has: a reader sees the request pending
		// until the resolution lands (IMM-2448).
		if d, err := time.ParseDuration(os.Getenv("FAKE_RULE_RESOLVE_DELAY")); err == nil {
			time.Sleep(d)
		}
		h.event("root", true, func(ev *harnessv1.AgentEvent) {
			ev.Kind = &harnessv1.AgentEvent_PermissionResolved{PermissionResolved: &harnessv1.PermissionResolved{
				RequestId: reqID, Outcome: harnessv1.PermissionOutcome_PERMISSION_OUTCOME_ALLOWED,
				AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_RULE, Rule: rule}}
		}, func(*harnessv1.AgentNode) {})
		h.finishCall("root", callID, harnessv1.ToolStatus_SUCCEEDED, "")
		h.say(promptID, "ran "+command)
		return
	}
	sg := &harnessv1.PermissionSuggestion{Allow: true, Rule: "allow Bash(" + command + ") for this session", SuggestionId: "s0",
		ToolName: "Bash", RuleContent: command}
	if tool != "Bash" {
		sg = &harnessv1.PermissionSuggestion{Allow: true, Rule: "allow " + tool + " for this session", SuggestionId: "s0", ToolName: tool}
	}
	pr := &harnessv1.PermissionRequested{RequestId: reqID, ToolCallId: callID, ToolName: tool, InputJson: string(input),
		Suggestions: []*harnessv1.PermissionSuggestion{sg}}
	if cwd := os.Getenv("FAKE_CWD"); cwd != "" && tool == "Write" {
		pr.TargetRealPath = command
		if len(real) > 0 && real[0] != "" {
			pr.TargetRealPath = real[0]
		}
		pr.CwdRealPath = cwd
		pr.TargetRootRealPath = os.Getenv("FAKE_ROOT_REAL")
		if r := os.Getenv("FAKE_CWD_REAL"); r != "" {
			pr.CwdRealPath = r
		}
	}
	h.mu.Lock()
	h.held[reqID] = heldCall{promptID: promptID, callID: callID, command: command}
	h.mu.Unlock()
	h.setState("root", harnessv1.AgentState_AWAITING_PERMISSION, true)
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: pr}
	}, func(n *harnessv1.AgentNode) { n.PendingPermissions = append(n.PendingPermissions, pr) })
}

// ruleFor is the text of the project rule that allows a Bash command: a rule
// naming it exactly, or `prefix:*` for a command that is the prefix or
// starts with it and a space. The fake's own matcher, for tests; the real
// harness's is harnesses/claude's ruleMatches.
func (h *harness) ruleFor(tool, command string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.rules {
		if r.GetToolName() != tool {
			continue
		}
		c := r.GetRuleContent()
		if c == "" {
			return tool, true
		}
		if tool != "Bash" {
			continue
		}
		if p, ok := strings.CutSuffix(c, ":*"); ok {
			if command == p || strings.HasPrefix(command, p+" ") {
				return "Bash(" + c + ")", true
			}
		} else if c == command {
			return "Bash(" + c + ")", true
		}
	}
	return "", false
}

// decided applies a PermissionDecision to the call it names; one for no
// held call is dropped, as the real harness does.
func (h *harness) decided(d *harnessv1.PermissionDecision) {
	h.mu.Lock()
	c, ok := h.held[d.GetRequestId()]
	delete(h.held, d.GetRequestId())
	h.mu.Unlock()
	if !ok {
		return
	}
	outcome := harnessv1.PermissionOutcome_PERMISSION_OUTCOME_DENIED
	if d.GetAllow() {
		outcome = harnessv1.PermissionOutcome_PERMISSION_OUTCOME_ALLOWED
	}
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_PermissionResolved{PermissionResolved: &harnessv1.PermissionResolved{
			RequestId: d.GetRequestId(), Outcome: outcome, AnsweredBy: d.GetAnsweredBy(), Answerer: d.GetAnswerer(),
		}}
	}, func(n *harnessv1.AgentNode) { n.PendingPermissions = nil })
	h.setState("root", harnessv1.AgentState_WORKING, true)
	if d.GetAllow() {
		h.finishCall("root", c.callID, harnessv1.ToolStatus_SUCCEEDED, "")
		h.say(c.promptID, "ran "+c.command)
		return
	}
	h.finishCall("root", c.callID, harnessv1.ToolStatus_DENIED, d.GetMessage())
	h.say(c.promptID, "denied: "+d.GetMessage())
}

// asking opens a turn for promptID and asks the two questions, holding them
// for an answer when asking is on and denying the call otherwise.
func (h *harness) asking(promptID string) {
	callID := "ask-" + promptID
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_TurnStarted{TurnStarted: &harnessv1.TurnStarted{TurnId: "t-" + promptID, PromptId: promptID}}
	}, func(*harnessv1.AgentNode) {})
	h.tool("root", callID, "AskUserQuestion")
	if !h.ask {
		h.finishCall("root", callID, harnessv1.ToolStatus_DENIED, "questions are off")
		h.say(promptID, "denied: questions are off")
		return
	}
	reqID := "q-" + promptID
	qs := []*harnessv1.Question{
		{Question: "Which colour?", Header: "Colour", Options: []*harnessv1.QuestionOption{
			{Label: "Red", Description: "warm"}, {Label: "Blue", Description: "cool"}}},
		{Question: "Which sizes?", Header: "Sizes", MultiSelect: true, Options: []*harnessv1.QuestionOption{
			{Label: "S"}, {Label: "M"}, {Label: "L"}}},
	}
	qa := &harnessv1.QuestionAsked{RequestId: reqID, ToolCallId: callID, Questions: qs}
	h.mu.Lock()
	h.asked[reqID] = heldQuestion{promptID: promptID, callID: callID, questions: qs}
	h.mu.Unlock()
	h.setState("root", harnessv1.AgentState_AWAITING_PERMISSION, true)
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: qa}
	}, func(n *harnessv1.AgentNode) { n.PendingQuestions = append(n.PendingQuestions, qa) })
}

// fakeAnswerText is the text the fake gives its agent for one reply:
// "discuss" (with ": <custom>" when there is a note), else the picked labels
// and the custom answer joined with ", ".
func fakeAnswerText(r *harnessv1.QuestionReply) string {
	if r.GetDiscuss() {
		if r.GetCustom() != "" {
			return "discuss: " + r.GetCustom()
		}
		return "discuss"
	}
	parts := append([]string(nil), r.GetSelected()...)
	if r.GetCustom() != "" {
		parts = append(parts, r.GetCustom())
	}
	return strings.Join(parts, ", ")
}

// answered applies a QuestionAnswer to the question it names; one for no
// held question is dropped, as the real harness does.
func (h *harness) answered(a *harnessv1.QuestionAnswer) {
	h.mu.Lock()
	q, ok := h.asked[a.GetRequestId()]
	delete(h.asked, a.GetRequestId())
	h.mu.Unlock()
	if !ok {
		return
	}
	var texts []string
	var responses []*harnessv1.QuestionResponse
	for i, qq := range q.questions {
		r := &harnessv1.QuestionReply{Discuss: true}
		if i < len(a.GetReplies()) {
			r = a.GetReplies()[i]
		}
		text := fakeAnswerText(r)
		if a.GetAnsweredBy() == harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT {
			// As the Claude harness does (IMM-2177), a timeout's answer is
			// its own text, not the discuss one.
			text = "timed out"
		}
		texts = append(texts, text)
		responses = append(responses, &harnessv1.QuestionResponse{
			Question: qq.GetQuestion(), Selected: r.GetSelected(), Custom: r.GetCustom(), Discuss: r.GetDiscuss(), Answer: text,
		})
	}
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_QuestionAnswered{QuestionAnswered: &harnessv1.QuestionAnswered{
			RequestId: a.GetRequestId(), Outcome: harnessv1.QuestionOutcome_QUESTION_OUTCOME_ANSWERED,
			Answers: responses, AnsweredBy: a.GetAnsweredBy(), Answerer: a.GetAnswerer(),
		}}
	}, func(n *harnessv1.AgentNode) { n.PendingQuestions = nil })
	h.setState("root", harnessv1.AgentState_WORKING, true)
	h.finishCall("root", q.callID, harnessv1.ToolStatus_SUCCEEDED, "")
	h.say(q.promptID, "answers: "+strings.Join(texts, " | "))
}

// finishCall ends a tool call of id with status.
func (h *harness) finishCall(id, callID string, status harnessv1.ToolStatus, errText string) {
	h.event(id, true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_ToolFinished{ToolFinished: &harnessv1.ToolFinished{ToolCallId: callID, Status: status, Error: errText}}
	}, func(n *harnessv1.AgentNode) {
		kept := n.ToolsInFlight[:0]
		for _, tc := range n.ToolsInFlight {
			if tc.GetToolCallId() != callID {
				kept = append(kept, tc)
			}
		}
		n.ToolsInFlight = kept
	})
}

// say sends the root's message and completes promptID's turn, leaving the
// root IDLE.
func (h *harness) say(promptID, text string) {
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_Message{Message: &harnessv1.Message{Text: text}}
	}, func(*harnessv1.AgentNode) {})
	h.event("root", true, func(ev *harnessv1.AgentEvent) {
		ev.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{TurnId: "t-" + promptID, PromptId: promptID, Success: true}}
	}, func(*harnessv1.AgentNode) {})
	h.setState("root", harnessv1.AgentState_IDLE, true)
}

// redial changes state the hub is not told about, drops the stream and
// dials again.
func (h *harness) redial() harnessv1.HarnessHub_AttachClient {
	h.setState("root", harnessv1.AgentState_WORKING, false)
	h.mu.Lock()
	h.cancel()
	h.mu.Unlock()
	if d, err := time.ParseDuration(os.Getenv("FAKE_REDIAL_DELAY")); err == nil {
		time.Sleep(d)
	}
	fmt.Println("redialing")
	st := h.dial()
	h.hello()
	return st
}
