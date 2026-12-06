package server

import (
	"context"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// The harness's list_agents, read_agent and stop_agent tools (IMM-3097): a
// parent that dispatched background children (IMM-3096) holds no pending call
// for each, so it asks the server about them by request and response, as
// dispatch_agent does (docs/sessions.md). Not stored in the event log.
//
// Scope: a request is served only for the direct children the requesting
// session dispatched. The server keeps them in an in-memory registry keyed by
// the parent's session id (agentRegistry), filled as each child launches. A
// session id that is not in the caller's own list (another session's child, a
// grandchild, a made-up id) is refused with an error result in words. A
// grandchild is registered under its own parent, so the lookup misses it. The
// registry lives in this server process: after a restart the old children are
// gone with their runs (a restart ends them), and a parent resumed later
// starts with an empty list.

// agentReadMaxBytes caps the text read_agent returns; a longer reply is cut
// at a character boundary and the answer says so.
const agentReadMaxBytes = 16 * 1024

// agentsKeptPerParent and agentParentsKept bound the registry's memory: the
// newest agentsKeptPerParent children of a parent, and the newest
// agentParentsKept parents.
const (
	agentsKeptPerParent = 64
	agentParentsKept    = 256
)

// childStoppedError is dispatchOutcome's error for a child a stop ended.
const childStoppedError = "the sub-agent was stopped before it finished"

// stopAgentSent is what the answer to stop_agent says of a child it stopped.
const stopAgentSent = "the sub-agent was stopped. Its result will not arrive as a [Sub-agent finished] message."

// dispatchedChild is one child a session dispatched, as the registry holds it.
type dispatchedChild struct {
	id, title string
	started   time.Time
	// run is the child's run until it has ended; snap holds what it came to.
	run  *sessionRun
	snap *agentSnapshot
	// background: it was dispatched with background: true, or its blocking
	// call was detached. stopped: stop_agent stopped it, so its result is not
	// delivered to the parent. Both under agentRegistry.mu.
	background, stopped bool
}

// agentSnapshot is a finished child's state, kept after its run is dropped.
type agentSnapshot struct {
	info      *harnessv1.AgentInfo
	text      string
	truncated bool
	ended     time.Time
}

// agentRegistry holds the children each session dispatched, under mu.
type agentRegistry struct {
	mu      sync.Mutex
	byOwner map[string][]*dispatchedChild
	order   []string
}

// add registers ch under owner.
func (g *agentRegistry) add(owner string, ch *dispatchedChild) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byOwner == nil {
		g.byOwner = map[string][]*dispatchedChild{}
	}
	kids, known := g.byOwner[owner]
	if !known {
		g.order = append(g.order, owner)
		if len(g.order) > agentParentsKept {
			delete(g.byOwner, g.order[0])
			g.order = g.order[1:]
		}
	}
	kids = append(kids, ch)
	if len(kids) > agentsKeptPerParent {
		kids = kids[len(kids)-agentsKeptPerParent:]
	}
	g.byOwner[owner] = kids
}

// list is a copy of owner's children, oldest first.
func (g *agentRegistry) list(owner string) []*dispatchedChild {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]*dispatchedChild(nil), g.byOwner[owner]...)
}

// find is owner's own child id, or nil: no other session's child, no grandchild.
func (g *agentRegistry) find(owner, id string) *dispatchedChild {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, ch := range g.byOwner[owner] {
		if ch.id == id {
			return ch
		}
	}
	return nil
}

// setFlags sets background and stopped on owner's child id when given.
func (g *agentRegistry) setFlags(owner, id string, background, stopped bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, ch := range g.byOwner[owner] {
		if ch.id == id {
			ch.background = ch.background || background
			ch.stopped = ch.stopped || stopped
		}
	}
}

// stoppedByParent reports whether stop_agent stopped child id (any owner).
func (g *agentRegistry) stoppedByParent(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, kids := range g.byOwner {
		for _, ch := range kids {
			if ch.id == id && ch.stopped {
				return true
			}
		}
	}
	return false
}

func (g *agentRegistry) flags(ch *dispatchedChild) (background, stopped bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return ch.background, ch.stopped
}

// registerChild records child as dispatched by r, and snapshots it when its
// run ends so the registry does not hold the run.
func (r *sessionRun) registerChild(child *sessionRun, title string, background bool) {
	ch := &dispatchedChild{id: child.idStr, title: title, started: r.c.now(), run: child, background: background}
	r.c.agents.add(r.idStr, ch)
	r.c.wg.Add(1)
	go func() {
		defer r.c.wg.Done()
		select {
		case <-child.finished:
		case <-r.c.agentsDone():
			return
		}
		snap := r.c.snapshotChild(ch)
		r.c.agents.mu.Lock()
		ch.snap, ch.run = snap, nil
		r.c.agents.mu.Unlock()
	}()
}

// agentsDone is closed when the runner shuts down; nil (never) when it has no
// context.
func (c *sessionRunner) agentsDone() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.base == nil {
		return nil
	}
	return c.base.Done()
}

// markChildBackground notes that r's blocking call for child was detached: it
// is a background child from here on.
func (r *sessionRun) markChildBackground(childID string) {
	r.c.agents.setFlags(r.idStr, childID, true, false)
}

// snapshotChild reads a finished child's run into a snapshot.
func (c *sessionRunner) snapshotChild(ch *dispatchedChild) *agentSnapshot {
	info, text, truncated := ch.run.agentView(ch, c.now())
	bg, _ := c.agents.flags(ch)
	info.Background = bg
	return &agentSnapshot{info: info, text: text, truncated: truncated, ended: c.now()}
}

// agentView describes a child run now: its info, and its reply (finished) or
// latest message (running), cut to agentReadMaxBytes.
func (r *sessionRun) agentView(ch *dispatchedChild, now time.Time) (*harnessv1.AgentInfo, string, bool) {
	info := &harnessv1.AgentInfo{SessionId: ch.id, Title: ch.title, StartedUnixMs: ch.started.UnixMilli()}
	ended := false
	select {
	case <-r.finished:
		ended = true
	default:
	}
	var text string
	if ended {
		res := &harnessv1.DispatchResult{}
		r.dispatchOutcome(res)
		r.worktreeOutcome(res)
		info.Branch, info.Head = res.GetBranch(), res.GetHead()
		text = res.GetText()
		switch {
		case res.GetError() == "":
			info.State = "finished"
		case res.GetError() == childStoppedError:
			info.State, info.Error = "stopped", res.GetError()
		default:
			info.State, info.Error, text = "failed", res.GetError(), ""
		}
	} else {
		starting := r.startingNow()
		status, _ := r.live()
		r.mu.Lock()
		done, ok, reply, stopped := false, false, "", r.userStopped
		if len(r.prompts) > 0 {
			done, ok, reply = r.prompts[0].done, r.prompts[0].ok, r.prompts[0].reply
		}
		r.mu.Unlock()
		switch {
		case done && ok:
			info.State, text = "finished", reply
		case stopped:
			info.State, info.Error = "stopped", "a stop was requested; the sub-agent is winding down"
		case starting:
			info.State = "starting"
		case status == SessionIdle:
			info.State = "idle"
		default:
			info.State = "running"
		}
		if text == "" && !(done && ok) {
			if v := r.view(); v != nil && len(v.Roots) > 0 {
				text = v.Roots[0].LastMessage
			}
		}
	}
	end := now
	if ended {
		end = r.c.now()
	}
	if d := end.Sub(ch.started); d > 0 {
		info.ElapsedMs = d.Milliseconds()
	}
	text, truncated := capAgentText(text)
	return info, text, truncated
}

// capAgentText cuts s to agentReadMaxBytes at a character boundary.
func capAgentText(s string) (string, bool) {
	if len(s) <= agentReadMaxBytes {
		return s, false
	}
	cut := agentReadMaxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// childInfo is the registry entry's info, text and truncation now.
func (c *sessionRunner) childInfo(ch *dispatchedChild) (*harnessv1.AgentInfo, string, bool) {
	c.agents.mu.Lock()
	snap, run := ch.snap, ch.run
	c.agents.mu.Unlock()
	bg, _ := c.agents.flags(ch)
	if snap != nil {
		return proto.Clone(snap.info).(*harnessv1.AgentInfo), snap.text, snap.truncated
	}
	if run == nil {
		return &harnessv1.AgentInfo{SessionId: ch.id, Title: ch.title, State: "failed", Error: "the sub-agent's state is not available"}, "", false
	}
	info, text, truncated := run.agentView(ch, c.now())
	info.Background = bg
	return info, text, truncated
}

// agentsResponder is what a harness session offers to answer agent requests
// (hub.Session.RespondAgents).
type agentsResponder interface {
	RespondAgents(ctx context.Context, result *harnessv1.AgentsResult) error
}

// serveAgents serves a list_agents, read_agent or stop_agent request in m, and
// reports whether m was one. It runs on its own goroutine, so a stop waiting
// for its child does not hold the drive loop. Not recorded.
func (r *sessionRun) serveAgents(sess LabSession, m *harnessv1.FromHarness) bool {
	var id string
	var serve func() *harnessv1.AgentsResult
	switch {
	case m.GetListAgentsRequested() != nil:
		id = m.GetListAgentsRequested().GetRequestId()
		serve = r.listAgents
	case m.GetReadAgentRequested() != nil:
		id = m.GetReadAgentRequested().GetRequestId()
		sid := m.GetReadAgentRequested().GetSessionId()
		serve = func() *harnessv1.AgentsResult { return r.readAgent(sid) }
	case m.GetStopAgentRequested() != nil:
		id = m.GetStopAgentRequested().GetRequestId()
		sid := m.GetStopAgentRequested().GetSessionId()
		serve = func() *harnessv1.AgentsResult { return r.stopAgent(sid) }
	default:
		return false
	}
	if id == "" {
		r.log.Warn("session: an agents request with no request id was ignored")
		return true
	}
	r.c.wg.Add(1)
	go func() {
		defer r.c.wg.Done()
		res := serve()
		res.RequestId = id
		responder, ok := sess.(agentsResponder)
		if !ok {
			r.log.Warn("session: the harness session cannot be sent an agents result", zap.String("request_id", id))
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
		defer cancel()
		if err := responder.RespondAgents(ctx, res); err != nil {
			r.log.Warn("session: an agents result was not delivered", zap.String("request_id", id), zap.Error(err))
		}
	}()
	return true
}

// agentRefusal is the answer to a session id that is not the caller's own child.
func agentRefusal(sid string) *harnessv1.AgentsResult {
	if sid == "" {
		return &harnessv1.AgentsResult{Error: "session_id is required: use list_agents to see your sub-agents"}
	}
	return &harnessv1.AgentsResult{Error: fmt.Sprintf("session %q is not one of your sub-agents: you can only read and stop the sub-agents you dispatched yourself (use list_agents)", sid)}
}

func (r *sessionRun) listAgents() *harnessv1.AgentsResult {
	res := &harnessv1.AgentsResult{}
	for _, ch := range r.c.agents.list(r.idStr) {
		info, _, _ := r.c.childInfo(ch)
		res.Agents = append(res.Agents, info)
	}
	return res
}

func (r *sessionRun) readAgent(sid string) *harnessv1.AgentsResult {
	ch := r.c.agents.find(r.idStr, sid)
	if ch == nil {
		return agentRefusal(sid)
	}
	info, text, truncated := r.c.childInfo(ch)
	return &harnessv1.AgentsResult{Agents: []*harnessv1.AgentInfo{info}, Text: text, Truncated: truncated}
}

// stopAgent stops the caller's child sid the way a parent's stop stops its
// children (requestStop, cascading to the child's own children) and waits, as
// far as the stop bound allows, for its run to end. The child is marked first,
// so its result is not delivered to the parent as a new message.
func (r *sessionRun) stopAgent(sid string) *harnessv1.AgentsResult {
	ch := r.c.agents.find(r.idStr, sid)
	if ch == nil {
		return agentRefusal(sid)
	}
	r.c.agents.mu.Lock()
	run := ch.run
	r.c.agents.mu.Unlock()
	var note string
	if run == nil {
		note = "the sub-agent had already ended, so nothing was stopped."
	} else {
		select {
		case <-run.finished:
			note = "the sub-agent had already ended, so nothing was stopped."
		default:
			r.c.agents.setFlags(r.idStr, sid, false, true)
			run.requestStop()
			t := time.NewTimer(2 * r.c.stopTimeout)
			select {
			case <-run.finished:
				note = stopAgentSent
			case <-t.C:
				run.cancel()
				r.log.Error("session: a sub-agent did not stop in time", zap.String("child_id", sid))
				note = "the stop was requested but the sub-agent had not ended in time; it was cancelled. " + stopAgentSent
			}
			t.Stop()
		}
	}
	info, _, _ := r.c.childInfo(ch)
	return &harnessv1.AgentsResult{Agents: []*harnessv1.AgentInfo{info}, Text: note}
}
