package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Lock rule (IMM-3102): agentRegistry.mu is a leaf. Code holding it never
// takes a run's mu, calls into a run, or takes any other lock, so it copies
// what it needs (a run pointer, a flag) and unlocks first. A run's mu may be
// held while taking agentRegistry.mu (finishDispatch, requestStopMarked), and
// a parent's mu may be held while taking a child's (stoppedOutcome), never
// the reverse: the order is ancestor mu, then descendant mu, then
// agentRegistry.mu.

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

// The registry's memory bounds apply to ended children's snapshots only. A
// child still running (or ending, its snapshot not yet taken) is never
// evicted: it is always listable and stoppable by its parent.
// agentSnapshotsPerParent caps the ended snapshots of one parent;
// agentSnapshotBytesKept caps the stored snapshot bytes server-wide (a few
// MiB, not the 256 MiB the old count caps allowed). Eviction takes the
// oldest ended snapshot of the parent least recently active.
const (
	agentSnapshotsPerParent = 64
	agentSnapshotBytesKept  = 4 << 20
	agentSnapshotOverhead   = 512
)

// agentsHarnessWait is how long the harness waits for an agents result
// (AGENTS_WAIT_MS in harnesses/claude/src/agents.ts). A stop_agent answer
// takes at most the stop bound (2 x stopTimeout), so this must exceed it:
// pinned by TestAgentsHarnessWaitCoversTheStopBound.
const agentsHarnessWait = 70 * time.Second

// childStoppedError is dispatchOutcome's error for a child a stop ended.
const childStoppedError = "the sub-agent was stopped before it finished"

// agentAlreadyFinished and agentFinishedFirst answer a stop that found the
// child ended: nothing was stopped, and its result is delivered as usual.
const (
	agentAlreadyFinished = "the sub-agent had already finished, so nothing was stopped. A background sub-agent's result arrives as a [Sub-agent finished] message as usual."
	agentFinishedFirst   = "the sub-agent finished on its own as the stop arrived, so nothing was stopped. A background sub-agent's result arrives as a [Sub-agent finished] message as usual."
)

// agentAlreadyStopping answers a stop that found the child already stopping
// (a person stopped it): the stop is not this call's, so the result is delivered.
const agentAlreadyStopping = "the sub-agent was already being stopped by someone else, so nothing more was stopped. Its result arrives as a [Sub-agent finished] message as usual."

// agentAlreadyEnding: the child was ending normally (closing) when stop_agent
// arrived; nothing was stopped and its result is delivered as usual.
const agentAlreadyEnding = "the sub-agent was already ending, so nothing more was stopped. Its result arrives as a [Sub-agent finished] message as usual."

// agentCancelledAfterWait answers a stop of a child someone else was already
// ending or stopping, when it had not ended after the wait and was cancelled.
const agentCancelledAfterWait = "the sub-agent was already ending or being stopped by someone else, but it had not ended in time, so it was cancelled."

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
	// call was detached. Under agentRegistry.mu.
	background bool
}

// agentSnapshot is a finished child's state, kept after its run is dropped.
type agentSnapshot struct {
	info      *harnessv1.AgentInfo
	text      string
	truncated bool
	ended     time.Time
}

// size is the snapshot's accounted bytes.
func (s *agentSnapshot) size() int {
	return agentSnapshotOverhead + len(s.text) + len(s.info.GetTitle()) + len(s.info.GetError()) + len(s.info.GetBranch()) + len(s.info.GetHead())
}

// agentRegistry holds the children each session dispatched, under mu.
type agentRegistry struct {
	mu      sync.Mutex
	byOwner map[string][]*dispatchedChild
	// active is each owner's last activity (a counter, not a clock), so
	// eviction takes the least recently used parent.
	active    map[string]uint64
	tick      uint64
	snapBytes int
	// stopped holds the children stop_agent stopped, by child id, until
	// their delivery is skipped or they end without one. It is not part of
	// the evictable snapshots: a stopped child whose snapshot was evicted
	// is still not delivered.
	stopped map[string]struct{}
}

func (g *agentRegistry) touchLocked(owner string) {
	g.tick++
	if g.active == nil {
		g.active = map[string]uint64{}
	}
	g.active[owner] = g.tick
}

// add registers ch under owner.
func (g *agentRegistry) add(owner string, ch *dispatchedChild) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byOwner == nil {
		g.byOwner = map[string][]*dispatchedChild{}
	}
	g.byOwner[owner] = append(g.byOwner[owner], ch)
	g.touchLocked(owner)
}

// setSnapshot stores ch's snapshot, drops its run, and evicts what the bounds
// no longer allow.
func (g *agentRegistry) setSnapshot(owner string, ch *dispatchedChild, snap *agentSnapshot) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ch.snap, ch.run = snap, nil
	g.snapBytes += snap.size()
	g.touchLocked(owner)
	g.evictLocked()
}

// evictLocked drops ended snapshots (never a live child) until each parent is
// within agentSnapshotsPerParent and the total within agentSnapshotBytesKept.
func (g *agentRegistry) evictLocked() {
	for owner, kids := range g.byOwner {
		for g.endedCount(kids) > agentSnapshotsPerParent {
			g.dropOldestEnded(owner)
			kids = g.byOwner[owner]
		}
	}
	for g.snapBytes > agentSnapshotBytesKept {
		var victim string
		var best uint64
		found := false
		for owner, kids := range g.byOwner {
			if g.endedCount(kids) == 0 {
				continue
			}
			if at := g.active[owner]; !found || at < best {
				victim, best, found = owner, at, true
			}
		}
		if !found {
			return
		}
		g.dropOldestEnded(victim)
	}
}

func (g *agentRegistry) endedCount(kids []*dispatchedChild) int {
	n := 0
	for _, ch := range kids {
		if ch.snap != nil {
			n++
		}
	}
	return n
}

// dropOldestEnded removes owner's oldest ended child; an owner left with no
// children is forgotten.
func (g *agentRegistry) dropOldestEnded(owner string) {
	kids := g.byOwner[owner]
	for i, ch := range kids {
		if ch.snap == nil {
			continue
		}
		g.snapBytes -= ch.snap.size()
		kids = append(kids[:i:i], kids[i+1:]...)
		break
	}
	if len(kids) == 0 {
		delete(g.byOwner, owner)
		delete(g.active, owner)
		return
	}
	g.byOwner[owner] = kids
}

// list is a copy of owner's children, oldest first.
func (g *agentRegistry) list(owner string) []*dispatchedChild {
	g.mu.Lock()
	defer g.mu.Unlock()
	// An owner with no children is not touched: its entry in active would
	// never be removed (dropOldestEnded only forgets an owner it emptied).
	if len(g.byOwner[owner]) == 0 {
		return nil
	}
	g.touchLocked(owner)
	return append([]*dispatchedChild(nil), g.byOwner[owner]...)
}

// find is owner's own child id, or nil: no other session's child, no grandchild.
func (g *agentRegistry) find(owner, id string) *dispatchedChild {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, ch := range g.byOwner[owner] {
		if ch.id == id {
			g.touchLocked(owner)
			return ch
		}
	}
	return nil
}

// markBackground notes that owner's child id is a background child.
func (g *agentRegistry) markBackground(owner, id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, ch := range g.byOwner[owner] {
		if ch.id == id {
			ch.background = true
		}
	}
}

// stoppedByParent reports whether stop_agent stopped child id.
func (g *agentRegistry) stoppedByParent(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.stopped[id]
	return ok
}

// stoppedChildOutcome reports whether owner's child id carries the stopped
// mark and its outcome is a stop (or it is still running, the stop pending):
// the stop_agent answer was its word on it, so its result is not delivered. A
// child that finished on its own as the stop arrived is delivered.
func (g *agentRegistry) stoppedChildOutcome(owner, id string) bool {
	g.mu.Lock()
	if _, ok := g.stopped[id]; !ok {
		g.mu.Unlock()
		return false
	}
	var run *sessionRun
	for _, ch := range g.byOwner[owner] {
		if ch.id != id {
			continue
		}
		switch {
		case ch.snap != nil:
			stopped := ch.snap.info.GetState() == "stopped"
			g.mu.Unlock()
			return stopped
		case ch.run == nil:
			g.mu.Unlock()
			return true
		}
		run = ch.run
		break
	}
	g.mu.Unlock()
	if run == nil {
		return true
	}
	// The run's own lock is taken with the registry's released (see the lock
	// rule at the top of this file).
	select {
	case <-run.finished:
		return run.stoppedOutcome()
	default:
		return true
	}
}

// markStopped records that stop_agent stopped child id.
func (g *agentRegistry) markStopped(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped == nil {
		g.stopped = map[string]struct{}{}
	}
	g.stopped[id] = struct{}{}
}

// clearStopped forgets the stopped mark of child id.
func (g *agentRegistry) clearStopped(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.stopped, id)
}

func (g *agentRegistry) isBackground(ch *dispatchedChild) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return ch.background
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
		r.c.agents.setSnapshot(r.idStr, ch, snap)
		// A blocking child's stopped mark is cleared by finishDispatch, once
		// its dispatch call is gone: a detach that crosses the child's end
		// still reads it (IMM-3102). A background child's is the watcher's.
		// A blocking call that ended abandoned, its child still running, is
		// past finishDispatch: the mark made later is cleared here.
		if !r.c.agents.isBackground(ch) && !r.hasDispatchFor(child.idStr) {
			r.c.agents.clearStopped(child.idStr)
		}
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
	r.c.agents.markBackground(r.idStr, childID)
}

// snapshotChild reads a finished child's run into a snapshot.
func (c *sessionRunner) snapshotChild(ch *dispatchedChild) *agentSnapshot {
	info, text, truncated := ch.run.agentView(ch, c.now())
	info.Background = c.agents.isBackground(ch)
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
		// Classified before worktreeOutcome appends its note to the error.
		stopped := r.stoppedOutcome()
		r.worktreeOutcome(res)
		info.Branch, info.Head = res.GetBranch(), res.GetHead()
		text = res.GetText()
		switch {
		case res.GetError() == "":
			info.State = "finished"
		case stopped:
			// The worktree note stays in the text.
			info.State, info.Error = "stopped", childStoppedError
			text = strings.TrimSpace(strings.TrimPrefix(res.GetError(), childStoppedError))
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
	bg := c.agents.isBackground(ch)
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
// far as the stop bound allows, for its run to end. The stop is accepted and
// the child marked in one step under the child's lock (requestStopMarked), so
// a stopped child's result is not delivered to the parent as a new message,
// and a child a person already stopped is not marked.
func (r *sessionRun) stopAgent(sid string) *harnessv1.AgentsResult {
	ch := r.c.agents.find(r.idStr, sid)
	if ch == nil {
		return agentRefusal(sid)
	}
	r.c.agents.mu.Lock()
	run := ch.run
	r.c.agents.mu.Unlock()
	var note string
	cancelled := false
	verdict := stopFinished
	if run != nil {
		// The stop is accepted and the mark set in one step under the
		// child's lock, so a child a person already stopped is never marked
		// and its result is delivered (IMM-3102).
		verdict = run.requestStopMarked(func() { r.c.agents.markStopped(sid) })
	}
	if verdict == stopFinished {
		note = agentAlreadyFinished
	} else {
		t := time.NewTimer(2 * r.c.stopTimeout)
		select {
		case <-run.finished:
			note = stopAgentSent
		case <-t.C:
			run.cancel()
			cancelled = true
			r.log.Error("session: a sub-agent did not stop in time", zap.String("child_id", sid))
			note = "the stop was requested but the sub-agent had not ended in time; it was cancelled. " + stopAgentSent
		}
		t.Stop()
		switch {
		case verdict == stopAlreadyEnding:
			// Closing normally when the stop arrived: nothing was stopped.
			note = agentAlreadyEnding
			if cancelled {
				note = agentCancelledAfterWait
			}
		case !run.stoppedOutcome():
			// It ended on its own as the stop arrived: its result stands and
			// is delivered as usual.
			note = agentFinishedFirst
		case verdict == stopAlreadyStopping:
			note = agentAlreadyStopping
			if cancelled {
				note = agentCancelledAfterWait
			}
		}
	}
	info, _, _ := r.c.childInfo(ch)
	return &harnessv1.AgentsResult{Agents: []*harnessv1.AgentInfo{info}, Text: note}
}

// stoppedOutcome reports whether this finished run's outcome is a stop, the
// case dispatchOutcome reports as childStoppedError (same precedence).
func (r *sessionRun) stoppedOutcome() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.prompts) > 0 {
		first := r.prompts[0]
		if first.done && (first.ok || first.turnError != "") {
			return false
		}
	}
	return r.endReason != SessionEndOutOfMemory && r.userStopped
}

// hasDispatchFor reports whether a dispatch request of r is still serving
// child id (finishDispatch then owns its stopped mark).
func (r *sessionRun) hasDispatchFor(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, call := range r.dispatching {
		if call.childID == id {
			return true
		}
	}
	return false
}
