package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Dispatch (IMM-2653, child B of IMM-2650; design docs/design/subagent-pods.md):
// a harness's dispatch_agent tool sends DispatchRequested, and the server
// runs the request as a child session in its own harness pod, waits for
// it, and answers with DispatchResult carrying the child's final reply or an
// error. A child that fails, is killed for memory, is refused by a cap or by
// the cluster's quota, or is stopped, answers an error result: the parent's
// tool call fails and the parent carries on. Nothing a child does fails its
// parent.
//
// The caps are enforced here, on the server, not by the model:
//
//   - Fan-out: at most DispatchMaxFanOut live children per session.
//   - Depth: a child may dispatch once more, so at most DispatchMaxDepth
//     levels below the root: a depth-2 session cannot dispatch.
//   - Per project: at most DispatchMaxPerProject live children across all of
//     a project's sessions. One session's worst case is 1 + 5 + 25 = 31
//     pods, more than the agents namespace's 20-pod quota (IMM-2651), so a
//     cap that keeps the quota available is required. 8 is 40% of the quota:
//     one project's sub-agents can never take it all, leaving at least 12
//     pods for every root session of every project (one pod each) and for
//     the other projects' sub-agents. It counts children only, because roots
//     are the user's own starts and are not refused.
//
// The counts are of runs in flight on this server, taken under the runner's
// mutex together with the launch's registration, so five simultaneous
// requests cannot all pass a check of four. A session is in flight on
// one server at a time and launches its children there, so a parent's
// fan-out is exact; the per-project count sees only this server's children,
// which is exact for the single api replica the deploy runs and an
// undercount (never an overcount) with more.
//
// Provider and model: the parent's unless the request names others
// (dispatchChoice), which createPlan then checks like a new session's.
//
// Rights: a child never gets more than its parent. It is built from the
// parent's own row by the same checks a create makes (createPlan): the
// parent's provider and model, which must still be allowed, the project's
// secrets, egress and instructions, an image the project allows (the
// parent's by default), the parent's author, the parent's unattended flag,
// and the parent's permission mode, copied once at launch (a later change of
// the parent's mode does not follow it). It is a single-reply session:
// it runs its one prompt, then its run ends.

// The dispatch caps. See the block above for the reasoning.
const (
	DispatchMaxFanOut     = 5
	DispatchMaxDepth      = 2
	DispatchMaxPerProject = 8
)

// dispatchLimits are the three caps; a zero field is its default above.
type dispatchLimits struct{ fanOut, depth, perProject int }

func (l dispatchLimits) withDefaults() dispatchLimits {
	if l.fanOut <= 0 {
		l.fanOut = DispatchMaxFanOut
	}
	if l.depth <= 0 {
		l.depth = DispatchMaxDepth
	}
	if l.perProject <= 0 {
		l.perProject = DispatchMaxPerProject
	}
	return l
}

// childLauncher starts the child session of a dispatch request: it
// checks, writes the row and launches the run (SessionAPI.dispatchChild).
type childLauncher func(ctx context.Context, parent *sessionRun, req *harnessv1.DispatchRequested) (*sessionRun, error)

// dispatchReservations are the children being created (past their cap check,
// not yet registered in c.active), counted with the live ones so two
// requests racing cannot both take the last place. Guarded by the runner's
// mu. A reservation ends exactly once, when its child registers (the launch
// takes it, so the child is never counted twice) or when the request's
// launch has failed or returned.
type dispatchReservations struct {
	byParent, byProject map[string]int
	pending             map[string][]*childReservation
}

type childReservation struct {
	parent, project string
	// toolCall is the request's tool call id: the child's row carries it as
	// parent_tool_call_id, which is how its registration finds its own
	// reservation.
	toolCall string
	released bool
}

// releaseReservationLocked ends res; a second call does nothing. c.mu held.
func (c *sessionRunner) releaseReservationLocked(res *childReservation) {
	if res.released {
		return
	}
	res.released = true
	c.reserved.byParent[res.parent]--
	c.reserved.byProject[res.project]--
	q := c.reserved.pending[res.parent]
	for i, x := range q {
		if x == res {
			c.reserved.pending[res.parent] = append(q[:i:i], q[i+1:]...)
			break
		}
	}
}

// takeReservationLocked is called as a child registers in c.active: the
// reservation of its parent made for its own tool call becomes the child
// itself. A child with no matching one (no tool call id, or a repeated id)
// takes the oldest of its parent's, which is only ever the same count.
// c.mu held.
func (c *sessionRunner) takeReservationLocked(parent, toolCall string) {
	q := c.reserved.pending[parent]
	for _, res := range q {
		if res.toolCall == toolCall && toolCall != "" {
			c.releaseReservationLocked(res)
			return
		}
	}
	if len(q) > 0 {
		c.releaseReservationLocked(q[0])
	}
}

// reserveChild checks the caps for one more child of parent and takes its
// place. The caller calls release once its launch has returned. The error's
// text is for the model.
func (c *sessionRunner) reserveChild(parent *sessionRun, toolCall string) (release func(), err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	lim := c.dispatchLimits.withDefaults()
	if parent.childrenClosed {
		return nil, errParentEnded
	}
	if int(parent.depth) >= lim.depth {
		return nil, fmt.Errorf("dispatch refused: this agent is already %d levels below the session's first agent, the deepest a sub-agent may go. Do this work yourself", parent.depth)
	}
	if n := len(c.owedChildrenLocked(parent.idStr)) + c.reserved.byParent[parent.idStr]; n >= lim.fanOut {
		return nil, fmt.Errorf("dispatch refused: %d sub-agents of this session are already running, the most allowed at once. Wait for one to finish, or do the work yourself", n)
	}
	inProject := c.reserved.byProject[parent.projectID]
	for _, r := range c.active {
		if r.projectID == parent.projectID && r.parentID != "" && r.singleReply {
			inProject++
		}
	}
	if inProject >= lim.perProject {
		return nil, fmt.Errorf("dispatch refused: the project already has %d sub-agents running, the most allowed at once (the cluster has a limited number of pods). Try again later, or do the work yourself", inProject)
	}
	if c.reserved.byParent == nil {
		c.reserved.byParent, c.reserved.byProject = map[string]int{}, map[string]int{}
		c.reserved.pending = map[string][]*childReservation{}
	}
	res := &childReservation{parent: parent.idStr, project: parent.projectID, toolCall: toolCall}
	c.reserved.byParent[res.parent]++
	c.reserved.byProject[res.project]++
	c.reserved.pending[res.parent] = append(c.reserved.pending[res.parent], res)
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.releaseReservationLocked(res)
	}, nil
}

// dispatchResponder is a session that can answer a DispatchRequested; the
// hub's Session does.
type dispatchResponder interface {
	RespondDispatch(ctx context.Context, result *harnessv1.DispatchResult) error
}

// serveDispatch handles one DispatchRequested of the run's harness without
// holding the drive loop: the loop keeps recording events, answering stops
// and prompts while the child works. A repeat of a request id still pending
// is ignored.
func (r *sessionRun) serveDispatch(sess LabSession, req *harnessv1.DispatchRequested) {
	id := req.GetRequestId()
	if id == "" {
		r.log.Warn("session: a dispatch request with no request id was ignored")
		return
	}
	r.mu.Lock()
	if r.dispatching[id] != nil {
		r.mu.Unlock()
		return
	}
	if r.dispatching == nil {
		r.dispatching = map[string]*dispatchCall{}
	}
	r.dispatching[id] = &dispatchCall{cancelC: make(chan struct{}), detachC: make(chan struct{}), background: r.dispatchBackground(req), title: dispatchTitle(req)}
	r.mu.Unlock()
	r.c.wg.Add(1)
	go func() {
		defer r.c.wg.Done()
		res := r.dispatchOne(req)
		r.mu.Lock()
		answered := ""
		if call := r.dispatching[id]; call != nil {
			answered = call.answered
		}
		r.mu.Unlock()
		// The blocking result is sent only if no detach reached the request
		// first (IMM-3096); the check and the table's removal are one critical
		// section, as detachDispatch's is, so a detach lands on one side of it.
		out, deliver := r.finishDispatch(id, res)
		r.respond(sess, out)
		if deliver != nil {
			r.c.deliverSubagentResult(r, deliver.childID, deliver.text)
		}
		// The child's first result is with the parent (answered on the tool
		// call, or delivered by the detach that crossed it).
		r.c.openChildSession(r, answered)
	}()
}

// dispatchBackground is whether req runs in the background (IMM-3103): the
// request's own value when it set one. Unset is the server's to decide only
// for a harness whose Hello advertised dispatch_background_default: background
// for a session that can receive the result, blocking for a single-reply one
// (a sub-agent, a workflow step session), which ends with its turn. A harness
// without the capability (IMM-3096 to IMM-3102 wrote background: false as an
// absent proto3 bool) gets a blocking wait, as it expects. An explicit true
// from a single-reply session is refused by dispatchOne.
func (r *sessionRun) dispatchBackground(req *harnessv1.DispatchRequested) bool {
	if req.Background != nil {
		return req.GetBackground()
	}
	return r.dispatchBackgroundDefault.Load() && !r.singleReply
}

// registeredBackground is the decision serveDispatch recorded for req at
// registration, so a Hello that changes the capability between registration
// and launch cannot make the call run differently from its record. A request
// with no record (dispatchOne called directly) is decided now.
func (r *sessionRun) registeredBackground(req *harnessv1.DispatchRequested) bool {
	r.mu.Lock()
	call := r.dispatching[req.GetRequestId()]
	var bg bool
	if call != nil {
		bg = call.background
	}
	r.mu.Unlock()
	if call != nil {
		return bg
	}
	return r.dispatchBackground(req)
}

// respond sends res to the harness on its live stream, logging a failure.
func (r *sessionRun) respond(sess LabSession, res *harnessv1.DispatchResult) {
	responder, ok := sess.(dispatchResponder)
	if !ok {
		r.log.Warn("session: the harness session cannot be sent a dispatch result", zap.String("request_id", res.GetRequestId()))
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
	defer cancel()
	if err := responder.RespondDispatch(ctx, res); err != nil {
		// The harness is gone or reconnecting: its tool call died with it, or,
		// for the answer to a detach, the harness asks again after it
		// reconnects.
		r.log.Warn("session: a dispatch result was not delivered", zap.String("request_id", res.GetRequestId()), zap.Error(err))
	}
}

// subagentDelivery is a child's result to hand to the parent as a new prompt.
type subagentDelivery struct{ childID, text string }

// sentDispatchKept is how many blocking results one run remembers having sent
// (see sentDispatch).
const sentDispatchKept = 16

// sentDispatch is a blocking result already sent to the harness, kept for a
// detach that crosses it (IMM-3096): the harness detached before the result
// reached it, so the tool call is settled and the result must reach the parent
// as a prompt instead. Held in memory only, the newest sentDispatchKept per run.
type sentDispatch struct {
	childID, text string
	delivered     bool
	// stopped: stop_agent stopped the child, so a detach does not deliver it.
	stopped bool
}

// finishDispatch is the end of a request's serving: it removes the request and
// decides what the harness is sent. A request detached meanwhile is answered
// with the detach's ack, never the blocking result, and the child's result is
// delivered to the parent as a prompt (unless its background watcher already
// does, or the session is single-reply and the child was stopped). A request
// not detached has its result remembered, for a detach that is still on its way.
func (r *sessionRun) finishDispatch(id string, res *harnessv1.DispatchResult) (*harnessv1.DispatchResult, *subagentDelivery) {
	r.mu.Lock()
	defer r.mu.Unlock()
	call := r.dispatching[id]
	delete(r.dispatching, id)
	if call == nil {
		return res, nil
	}
	// Read once, under the lock detachDispatch also takes: the stop_agent
	// mark of the child, which a delivery must respect (IMM-3102). It is
	// cleared here, when this call is gone, unless the watcher owns the child.
	stoppedByParent := call.childID != "" && r.c.agents.stoppedChildOutcome(r.idStr, call.childID)
	if call.childID != "" && !call.bgWatching && !call.background {
		defer r.c.agents.clearStopped(call.childID)
	}
	final := res
	if call.final != nil {
		// The child's own outcome, before a slot error replaced it.
		final = call.final
	}
	text := ""
	if call.childID != "" || final.GetError() != "" {
		text = subagentResultText(call.title, call.childID, final)
	}
	if !call.detached {
		if call.childID != "" && !call.background {
			// Never a background call: its answer is not the child's result,
			// and its watcher delivers that.
			r.rememberSentLocked(id, &sentDispatch{childID: call.childID, text: text, stopped: stoppedByParent})
		}
		return res, nil
	}
	ack := &harnessv1.DispatchResult{RequestId: id, Detached: true, Text: detachKeptText}
	switch {
	case call.stopped:
		ack.Text = detachStoppedText
		return ack, nil
	case call.bgWatching || call.background:
		// The background watcher owns the child's result.
		return ack, nil
	case call.childID == "":
		// No child was ever launched (a cap refusal, an empty prompt, a failed
		// launch): there is nothing to deliver, and a "finished" prompt would
		// start a turn about a sub-agent that never ran.
		r.log.Warn("session: a detached dispatch request ended with no sub-agent", zap.String("request_id", id), zap.String("error", final.GetError()))
		ack.Text = "no sub-agent was started: " + final.GetError()
		return ack, nil
	case call.abandoned || r.childrenEndingLocked():
		// The wait ended on a stop, the run's end or a newer launch, or this
		// run is stopping its children: the watcher returns in these cases
		// too, so nothing is delivered to a resumed parent (IMM-3102).
		return ack, nil
	case stoppedByParent:
		ack.Text = detachStopAgentText
		return ack, nil
	}
	return ack, &subagentDelivery{childID: call.childID, text: text}
}

// What the server tells the harness a detach came to (informational: the
// harness has settled the tool call already).
const (
	detachKeptText    = "the sub-agent was not stopped; its result will arrive later as a new message"
	detachStoppedText = "the sub-agent was stopped: this conversation ends with its turn and cannot receive a background result"
	// detachStopAgentText: stop_agent stopped the child, so no result is sent.
	detachStopAgentText = "the sub-agent was stopped by stop_agent: its result will not arrive"
)

func (r *sessionRun) rememberSentLocked(id string, d *sentDispatch) {
	if r.sentDispatches == nil {
		r.sentDispatches = map[string]*sentDispatch{}
	}
	if _, dup := r.sentDispatches[id]; !dup {
		r.sentOrder = append(r.sentOrder, id)
		for len(r.sentOrder) > sentDispatchKept {
			delete(r.sentDispatches, r.sentOrder[0])
			r.sentOrder = r.sentOrder[1:]
		}
	}
	r.sentDispatches[id] = d
}

// dispatchCall is one request of this run's harness being served. Only this
// run's own table holds it, so only the run that sent a request can cancel
// it (IMM-2659).
type dispatchCall struct {
	cancelC chan struct{}
	once    sync.Once
	// detachC closes when the harness detaches the request (IMM-3096): its
	// turn was interrupted, so the wait ends and the child carries on as a
	// background child.
	detachC    chan struct{}
	detachOnce sync.Once
	// The fields below are guarded by the run's mu. detached is set by a
	// detach that reached the request in flight; stopped, by one that stopped
	// the child because the session is single-reply; bgWatching, once
	// watchBackground owns the child's result; childID and title, once the
	// child exists; final, the child's own outcome when it ended before the
	// wait did (a later slot error would replace it in the answer).
	detached, stopped, bgWatching bool
	// abandoned is set when the wait ended on a stop, the run's end or a
	// newer launch: a detach that crossed it delivers nothing.
	abandoned bool
	// background is set at registration from the request: a background call is
	// answered at once and its child belongs to the watcher.
	background     bool
	childID, title string
	final          *harnessv1.DispatchResult
	// answered is the child whose own outcome a blocking wait has read
	// (IMM-3101): its first result is on its way to the parent as the tool
	// call's answer, after which the child takes messages.
	answered string
}

// subagentSubjectPrefix starts the created_by of a message a finished
// background sub-agent's result became in its parent session (IMM-3096):
// "subagent:<child session id>". It is not a person, so the message carries
// no "[From ...]" prefix and acts for no one's personal MCP servers.
const subagentSubjectPrefix = "subagent:"

// subagentDeliveryAttempts and the delay between them: a result that cannot
// be handed to the parent yet (the server cannot launch, the parent is busy
// resuming) is tried again a few times before it is given up with a warning.
const subagentDeliveryAttempts = 3

const subagentDeliveryDelay = 5 * time.Second

// detachDispatch is the harness detaching request id because the turn that
// waited for it was interrupted (IMM-3096): the child is kept, and the wait
// ends. Every detach is answered (DispatchResult.detached) and the child's
// result is never lost:
//   - the request is in flight: it is marked detached under the lock, so
//     serveDispatch's goroutine, which checks it before sending a blocking
//     result, answers the ack instead, and the result reaches the parent as a
//     prompt (the background watcher when the wait was still on, else the
//     goroutine). The ack goes out when the request ends.
//   - the blocking result was sent already (the detach crossed it): the
//     remembered result is delivered as a prompt, once, and the ack is sent now.
//   - nothing is known of it (a repeat, a finished request): the ack is sent.
//
// A single-reply session ends once its turn completes and so could never
// receive the result, so for it a detach is a cancel and the child stops.
// It reports whether a request in flight was detached.
func (r *sessionRun) detachDispatch(sess LabSession, id string) bool {
	r.mu.Lock()
	call := r.dispatching[id]
	if call != nil && call.background {
		// A background call has no wait to end and its watcher owns the
		// result: a detach only acks, and the request stays as it is.
		r.mu.Unlock()
		r.c.wg.Add(1)
		go func() {
			defer r.c.wg.Done()
			r.respond(sess, &harnessv1.DispatchResult{RequestId: id, Detached: true, Text: detachKeptText})
		}()
		return true
	}
	if call != nil {
		call.detached = true
		if r.singleReply {
			call.stopped = true
		}
		r.mu.Unlock()
		if r.singleReply {
			r.cancelDispatch(id)
		} else {
			call.detachOnce.Do(func() { close(call.detachC) })
		}
		return true
	}
	ack := &harnessv1.DispatchResult{RequestId: id, Detached: true, Text: detachKeptText}
	var deliver *subagentDelivery
	if sent := r.sentDispatches[id]; sent != nil && !sent.delivered {
		sent.delivered = true
		if r.singleReply {
			ack.Text = detachStoppedText
		} else if sent.stopped {
			ack.Text = detachStopAgentText
		} else {
			deliver = &subagentDelivery{childID: sent.childID, text: sent.text}
		}
	}
	r.mu.Unlock()
	r.c.wg.Add(1)
	go func() {
		defer r.c.wg.Done()
		r.respond(sess, ack)
		if deliver != nil {
			r.c.deliverSubagentResult(r, deliver.childID, deliver.text)
		}
	}()
	return false
}

// dispatchDetachC is the channel that closes when request id is detached;
// nil (never ready) for a request this run is not serving.
func (r *sessionRun) dispatchDetachC(id string) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if call := r.dispatching[id]; call != nil {
		return call.detachC
	}
	return nil
}

// cancelDispatch is the harness withdrawing request id because its tool call
// was aborted (IMM-2659): the child it started is stopped, and the wait ends.
// An unknown or finished id does nothing, and so does a repeat. It reports
// whether a request in flight was cancelled.
func (r *sessionRun) cancelDispatch(id string) bool {
	r.mu.Lock()
	call := r.dispatching[id]
	r.mu.Unlock()
	if call == nil {
		return false
	}
	call.once.Do(func() { close(call.cancelC) })
	return true
}

// dispatchCancelC is the channel that closes when request id is cancelled;
// nil (never ready) for a request this run is not serving.
func (r *sessionRun) dispatchCancelC(id string) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if call := r.dispatching[id]; call != nil {
		return call.cancelC
	}
	return nil
}

// dispatchOne runs one request to its result. It never returns without a
// result, and never fails the run.
func (r *sessionRun) dispatchOne(req *harnessv1.DispatchRequested) *harnessv1.DispatchResult {
	res := &harnessv1.DispatchResult{RequestId: req.GetRequestId()}
	if strings.TrimSpace(req.GetPrompt()) == "" {
		res.Error = "dispatch refused: the prompt is empty"
		return res
	}
	if r.c.launchChild == nil {
		res.Error = "dispatch refused: this server cannot start sub-agents"
		return res
	}
	// A request from a session that runs under a profile is refused before
	// anything is reserved (IMM-2883): the harness offers it no dispatch tool.
	// The name a request carries is resolved in dispatchChild, which has the
	// project's profiles (IMM-2892).
	if r.spec.Env[ProfileEnv] != "" {
		res.Error = "dispatch refused: a " + r.spec.Env[ProfileEnv] + " sub-agent cannot start sub-agents of its own"
		return res
	}
	// An unattended session is offered no tools (IMM-2217), so a request
	// from one is a harness that broke that rule: refused before anything is
	// reserved, created or launched.
	r.mu.Lock()
	unattended := r.unattended
	r.mu.Unlock()
	if unattended {
		res.Error = "dispatch refused: an unattended conversation cannot start sub-agents"
		return res
	}
	// A background child's result is a new prompt to this session, which a
	// single-reply session (it stops once its first turn completes, and takes
	// no other message) could never receive. Refusing is simpler than keeping
	// its run alive, and the model can dispatch without background, which waits.
	if req.Background != nil && req.GetBackground() && r.singleReply {
		res.Error = "dispatch refused: this conversation is itself a sub-agent and ends once its turn completes, so a background sub-agent's result could not reach it. Dispatch without background: the call then waits for the sub-agent"
		return res
	}
	release, err := r.c.reserveChild(r, req.GetToolCallId())
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if r.registeredBackground(req) {
		// Answered at once, with no provider slot given back (IMM-3096): the
		// parent's turn is not held open by this call.
		r.startBackground(req, release, res)
		return res
	}
	// The parent's turn stays open while its tool waits, so it gives its
	// provider slot back for the wait (IMM-2654): with concurrency_limit 1
	// the child could never run otherwise. Every yield is paired with one
	// reacquire below, on every path, and the result is sent only after it.
	if err := r.yieldSlot(r.ctx); err != nil {
		release()
		res.Error = "this conversation ended before the sub-agent could start"
		return res
	}
	r.waitForChild(req, release, res)
	if err := r.reacquireSlot(r.ctx); err != nil {
		switch {
		case errors.Is(err, errSlotTurnOver):
			res.Text, res.Error = "", "your turn ended before the sub-agent finished, so its result cannot be used"
		case errors.Is(err, errLabRunEnded), r.ctx.Err() != nil:
			// The run is over: nobody reads the result. An error already
			// set (the stop that ended the wait) says more, so it stays.
			if res.Error == "" {
				res.Text, res.Error = "", "this conversation ended before the sub-agent finished"
			}
		default:
			r.log.Warn("session: taking the provider slot back after a dispatch failed", zap.Error(err))
			res.Text, res.Error = "", "the provider slot could not be taken back after the sub-agent: "+err.Error()
		}
	}
	return res
}

// startBackground launches the child of a background request, answers res
// with its id and title, and watches it for its end.
func (r *sessionRun) startBackground(req *harnessv1.DispatchRequested, release func(), res *harnessv1.DispatchResult) {
	id := req.GetRequestId()
	cancelC := r.dispatchCancelC(id)
	cancelled := func() bool {
		select {
		case <-cancelC:
			return cancelC != nil
		default:
			return false
		}
	}
	if cancelled() {
		release()
		res.Error = "the dispatch was cancelled before the sub-agent started"
		return
	}
	child, err := r.c.launchChild(r.ctx, r, req)
	release()
	if err != nil {
		r.log.Warn("session: a background sub-agent was refused", zap.String("request_id", id), zap.Error(err))
		res.Error = "the sub-agent could not be started: " + dispatchErrorText(err)
		return
	}
	title := dispatchTitle(req)
	res.ChildSessionId, res.ChildTitle = child.idStr, title
	if cancelled() {
		// Cancel turn landed during the launch: stop the child as soon as it
		// exists, and deliver nothing.
		r.stopCancelledChild(child)
		res.ChildSessionId, res.ChildTitle = "", ""
		res.Error = "the dispatch was cancelled, so the sub-agent was stopped"
		child.worktreeOutcome(res)
		return
	}
	if hook := r.c.afterBackgroundCheck; hook != nil {
		hook(r, id)
	}
	r.mu.Lock()
	if call := r.dispatching[id]; call != nil {
		call.childID, call.bgWatching = child.idStr, true
	}
	r.mu.Unlock()
	r.registerChild(child, title, true)
	// The watcher also reads cancelC: a cancel that lands after the check
	// above and before the request is removed still stops the child (IMM-3102).
	r.watchBackground(child, title, cancelC)
}

// stopCancelledChild stops child as a parent's stop does and waits for it, as
// far as the stop bound allows.
func (r *sessionRun) stopCancelledChild(child *sessionRun) {
	child.requestStop()
	t := time.NewTimer(2 * r.c.stopTimeout)
	defer t.Stop()
	select {
	case <-child.finished:
	case <-t.C:
		child.cancel()
		r.log.Error("session: a cancelled sub-agent did not stop in time", zap.String("child_id", child.idStr))
	}
}

// watchBackground waits for a background (or detached) child's run to end and
// delivers its result to this session as a new prompt (IMM-3096). Nothing is
// delivered when this session is stopping or ended: its children end with it,
// and a stopped session is not woken.
func (r *sessionRun) watchBackground(child *sessionRun, title string, cancelC <-chan struct{}) {
	r.c.wg.Add(1)
	go func() {
		defer r.c.wg.Done()
		defer r.c.agents.clearStopped(child.idStr)
		select {
		case <-child.finished:
		case <-cancelC:
			// A late dispatch_cancel: stop the child, deliver nothing.
			r.stopCancelledChild(child)
			return
		case <-r.ctx.Done():
			// Not opened: the child may still be running, owed to a parent
			// that is ending, and its stop is what finishes it. A finished
			// child stays marked until a person's next visit finds it so.
			return
		case <-r.supersededC:
			return
		}
		if r.childrenEnding() {
			// Skipped: the parent is ending, so the result goes nowhere, and the
			// child's first turn is over all the same (IMM-3101).
			r.c.openChildSession(r, child.idStr)
			return
		}
		if r.c.agents.stoppedByParent(child.idStr) && child.stoppedOutcome() {
			// The parent stopped this child with stop_agent (IMM-3097): the
			// stop's own answer was its word on it, so nothing more is sent.
			// A child that finished on its own as the stop arrived is
			// delivered. Its first turn is over all the same, so it is opened.
			r.c.openChildSession(r, child.idStr)
			return
		}
		res := &harnessv1.DispatchResult{}
		child.dispatchOutcome(res)
		child.worktreeOutcome(res)
		text := subagentResultText(title, child.idStr, res)
		r.c.deliverSubagentResult(r, child.idStr, text)
		r.c.openChildSession(r, child.idStr)
	}()
}

// openChildSession makes the child a session that takes messages (IMM-3101),
// once its first result has been handed to parent: answered on the blocking
// tool call, or delivered or skipped as a "[Sub-agent finished]" message. The
// result is delivered once, for the first turn only: the watcher and the
// blocking wait belong to the first run, and a resumed child has neither.
func (c *sessionRunner) openChildSession(parent *sessionRun, childID string) {
	if childID == "" || c.openChild == nil {
		return
	}
	c.openChild(context.WithoutCancel(parent.ctx), childID)
}

// childrenEnding reports whether this run is stopping its children or ending,
// so a child's end is not news for it: a stop, a delete or the run's end.
func (r *sessionRun) childrenEnding() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.childrenEndingLocked()
}

// childrenEndingLocked is childrenEnding with r.mu held.
func (r *sessionRun) childrenEndingLocked() bool {
	return r.userStopped || r.closing || r.childrenStopping || r.ctx.Err() != nil
}

// subagentResultText is the prompt a finished background child becomes in its
// parent, phrased for the model (IMM-3096).
func subagentResultText(title, id string, res *harnessv1.DispatchResult) string {
	var b strings.Builder
	if id == "" {
		// A detached request that never got a child (its launch failed).
		fmt.Fprintf(&b, "[Sub-agent finished] %q ended: failed.\n\n%s", title, res.GetError())
	} else if res.GetError() != "" {
		fmt.Fprintf(&b, "[Sub-agent finished] %q (session %s) ended: failed.\n\n%s", title, id, res.GetError())
	} else {
		text := res.GetText()
		if text == "" {
			text = "(the sub-agent finished with no reply)"
		}
		fmt.Fprintf(&b, "[Sub-agent finished] %q (session %s) ended: completed.\n\n%s", title, id, text)
	}
	if res.GetBranch() != "" {
		fmt.Fprintf(&b, "\n\n[The sub-agent committed to branch %s", res.GetBranch())
		if res.GetHead() != "" {
			fmt.Fprintf(&b, " at %s", res.GetHead())
		}
		b.WriteString(".]")
	}
	return b.String()
}

// deliverSubagentResult hands a finished background child's result to its
// parent session as a new prompt (IMM-3096), retried a few times when the
// parent cannot take it yet. Failure is logged: the child's own session still
// holds the reply.
func (c *sessionRunner) deliverSubagentResult(parent *sessionRun, childID, text string) {
	if c.deliverSubagent == nil {
		return
	}
	if childID == "" && text == "" {
		parent.log.Warn("session: an empty sub-agent result was not delivered")
		return
	}
	delay := c.subagentDeliveryDelay
	if delay <= 0 {
		delay = subagentDeliveryDelay
	}
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent.ctx), 2*time.Minute)
		err := c.deliverSubagent(ctx, parent.idStr, childID, text)
		cancel()
		if err == nil {
			return
		}
		if attempt >= subagentDeliveryAttempts {
			parent.log.Warn("session: a background sub-agent's result was not delivered", zap.String("child_id", childID), zap.Error(err))
			return
		}
		select {
		case <-time.After(delay):
		case <-parent.ctx.Done():
			return
		}
	}
}

// waitForChild launches the child of req and waits for its result into res.
// release ends the request's reservation once the launch has returned.
func (r *sessionRun) waitForChild(req *harnessv1.DispatchRequested, release func(), res *harnessv1.DispatchResult) {
	child, err := r.c.launchChild(r.ctx, r, req)
	release()
	if err != nil {
		r.log.Warn("session: a sub-agent was refused", zap.String("request_id", req.GetRequestId()), zap.Error(err))
		res.Error = "the sub-agent could not be started: " + dispatchErrorText(err)
		return
	}
	id := req.GetRequestId()
	r.mu.Lock()
	if call := r.dispatching[id]; call != nil {
		call.childID, call.title = child.idStr, dispatchTitle(req)
	}
	r.mu.Unlock()
	r.registerChild(child, dispatchTitle(req), false)
	// The wait ends when the child's run does, or when this run is asked to
	// stop, is cancelled or superseded: a session that is itself a
	// child answers its own stop here, so its parent's bounded stopChildren
	// never waits on a goroutine that waits on a grandchild (IMM-2652). The
	// grandchild is stopped by the cascade, not by this wait.
	select {
	case <-child.finished:
	case <-r.dispatchDetachC(req.GetRequestId()):
		// The turn was interrupted (IMM-3096): the child is kept and treated
		// as a background child from here on. The harness has settled its tool
		// call; serveDispatch answers the detach's ack, not a result.
		r.mu.Lock()
		if call := r.dispatching[id]; call != nil {
			call.bgWatching = true
		}
		r.mu.Unlock()
		r.markChildBackground(child.idStr)
		r.watchBackground(child, dispatchTitle(req), nil)
		return
	case <-r.dispatchCancelC(req.GetRequestId()):
		// The harness aborted the call (IMM-2659): stop the child as a
		// parent's stop does, and wait for it, so its slot and counters are
		// released and its worktree has been reported before the answer.
		// The bound is stopChildren's.
		r.stopCancelledChild(child)
		res.Error = "the dispatch was cancelled, so the sub-agent was stopped"
		child.worktreeOutcome(res)
		return
	case <-r.stopReq:
		r.abandonDispatch(id)
		res.Error = "this conversation was stopped before the sub-agent finished"
		return
	case <-r.ctx.Done():
		r.abandonDispatch(id)
		res.Error = "this conversation ended before the sub-agent finished"
		return
	case <-r.supersededC:
		r.abandonDispatch(id)
		res.Error = "this conversation was taken over by a newer launch before the sub-agent finished"
		return
	}
	child.dispatchOutcome(res)
	child.worktreeOutcome(res)
	r.mu.Lock()
	if call := r.dispatching[id]; call != nil {
		call.answered = child.idStr
	}
	r.mu.Unlock()
	// Kept as the child's own outcome: the slot the caller takes back may
	// replace res with an error, and a detach that crosses the answer must
	// still deliver the child's result.
	r.mu.Lock()
	if call := r.dispatching[id]; call != nil {
		call.final = proto.Clone(res).(*harnessv1.DispatchResult)
	}
	r.mu.Unlock()
}

// abandonDispatch notes that the wait for request id ended on a stop, the
// run's end or a newer launch (IMM-3102).
func (r *sessionRun) abandonDispatch(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if call := r.dispatching[id]; call != nil {
		call.abandoned = true
	}
}

// NoticeWorktreeKept is the notice of a dispatched child whose git worktree
// was not removed (IMM-2656): it holds uncommitted or untracked files or
// commits, or could not be checked. The text names its path and branch.
const NoticeWorktreeKept = "worktree_kept"

// NoticeWorktreeShared is the notice of a dispatched child that could not get
// a git worktree (no repository, no commits, the add failed; IMM-2935) and so
// works in its parent's directory, where its commits land in the parent's
// checkout. The harness says why in the report's error, at the child's start.
const NoticeWorktreeShared = "worktree_shared"

// recordWorktree folds the harness's end-of-run word on its git worktree
// into the run (IMM-2656). A report from a run with no parent is ignored:
// only a dispatched child is told to make a worktree. "removed" and
// "shared" are only noted as received (the child cleaned up, so nothing
// needs saying); a kept one is stored for the dispatch result and the user
// is told where it is. Every field is scrubbed: the text came from a pod.
func (r *sessionRun) recordWorktree(w *harnessv1.WorktreeReport) {
	if r.parentID == "" {
		r.log.Warn("session: a worktree report from a session with no parent was ignored")
		return
	}
	r.mu.Lock()
	r.worktreeReported = true
	if w.GetState() == "shared" && w.GetError() != "" {
		r.mu.Unlock()
		r.notice(SessionNotice{Code: NoticeWorktreeShared, Text: r.scrub.text("The sub-agent has no git worktree of its own (" + w.GetError() + "), so it works in its parent's directory and its commits land in the parent's checkout.")})
		return
	}
	if w.GetState() == "removed" || w.GetState() == "shared" {
		r.mu.Unlock()
		return
	}
	r.worktree = w
	r.mu.Unlock()
	r.notice(SessionNotice{Code: NoticeWorktreeKept, Text: r.scrub.text(worktreeText(w))})
}

// worktreeRoot is where a child's worktrees live in the workspace as the
// kube driver mounts it; the harness derives the same path.
const worktreeRoot = "/workspace/.huddle/worktrees"

// worktreeExpected is whether this child's harness was told to make a
// worktree, so it owes the server a report at its end.
func (r *sessionRun) worktreeExpected() bool {
	return r.parentID != "" && r.spec.Env[WorktreeIDEnv] != ""
}

// orphanedWorktreeText is the note for a child that ended with no word on
// its worktree: it was killed (out of memory, a lost pod) before it could
// clean up, so a worktree may remain. The id and so the path and branch are
// deterministic. It says "may": a workspace with no repository has none.
func (r *sessionRun) orphanedWorktreeText() string {
	id := r.spec.Env[WorktreeIDEnv]
	return fmt.Sprintf("the sub-agent ended without cleanup; its worktree may remain at %s/%s on branch huddle/%s", worktreeRoot, id, id)
}

// noteMissingWorktreeReport is called when the harness's stream has ended:
// a dispatched child that never reported gets a notice.
func (r *sessionRun) noteMissingWorktreeReport() {
	r.mu.Lock()
	orphan := r.worktreeExpected() && !r.worktreeReported
	r.worktreeOrphan = orphan
	r.mu.Unlock()
	if orphan {
		r.notice(SessionNotice{Code: NoticeWorktreeKept, Text: r.orphanedWorktreeText() + "."})
	}
}

// worktreeText says where a kept worktree is and why it was kept.
func worktreeText(w *harnessv1.WorktreeReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The sub-agent's git worktree was kept at %s on branch %s", w.GetPath(), w.GetBranch())
	if h := w.GetHead(); h != "" {
		fmt.Fprintf(&b, " (head %s)", h)
	}
	var why []string
	if w.GetDirty() {
		why = append(why, "it has uncommitted or untracked changes")
	}
	if w.GetHasCommits() {
		why = append(why, "it has commits the main branch lacks")
	}
	if e := w.GetError(); e != "" {
		why = append(why, e)
	}
	if len(why) > 0 {
		b.WriteString(": " + strings.Join(why, "; "))
	}
	b.WriteString(".")
	return b.String()
}

// worktreeOutcome adds this finished child's kept worktree to res, so the
// parent (a reply or an error alike) and through it the user can find the
// work. A removed or absent worktree adds nothing. Branch and head are set
// only when the branch holds commits: the harness words them as committed
// work.
func (r *sessionRun) worktreeOutcome(res *harnessv1.DispatchResult) {
	r.mu.Lock()
	w, orphan := r.worktree, r.worktreeOrphan
	r.mu.Unlock()
	if w == nil && !orphan {
		return
	}
	note := r.orphanedWorktreeText()
	if w != nil {
		note = worktreeText(w)
	}
	note = r.scrub.text(note)
	if w == nil {
		w = &harnessv1.WorktreeReport{}
	}
	if w.GetHasCommits() {
		res.Branch, res.Head = r.scrub.text(w.GetBranch()), r.scrub.text(w.GetHead())
	}
	if res.Error != "" {
		res.Error += "\n\n[" + note + "]"
		return
	}
	res.Text += "\n\n[" + note + "]"
}

// dispatchOutcome fills res from this finished child run: its first
// message's reply, or why there is none. The text is scrubbed already (the
// reply by replyText, errors by the counter).
func (r *sessionRun) dispatchOutcome(res *harnessv1.DispatchResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var first *labPrompt
	if len(r.prompts) > 0 {
		first = &r.prompts[0]
	}
	switch {
	case first != nil && first.done && first.ok:
		res.Text = first.reply
	case r.endReason == SessionEndOutOfMemory:
		res.Error = "the sub-agent ran out of memory and was killed, so its work is lost. Your own pod was not affected. Try a smaller task"
	case first != nil && first.done && first.turnError != "":
		// Before userStopped: a single-reply run stops itself once its turn
		// has completed, failed or not.
		res.Error = "the sub-agent's turn failed: " + first.turnError
	case r.userStopped:
		res.Error = childStoppedError
	case len(r.counter.s.Errors) > 0:
		res.Error = "the sub-agent failed: " + r.counter.s.Errors[0]
	default:
		res.Error = "the sub-agent ended without a reply"
	}
}

// dispatchErrorText is err as a sentence for the model.
func dispatchErrorText(err error) string {
	var se huma.StatusError
	if errors.As(err, &se) {
		return se.Error()
	}
	return err.Error()
}

// singleLine turns each control character (a newline, a tab, a NUL) into a
// space and collapses every run of whitespace to one space, so the result
// has no control character and no doubled or edge space.
func singleLine(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)), " ")
}

// dispatchTitle is the title of a dispatched child (IMM-3101): the agent type
// and the prompt's first line, "coder: IMM-3097 parent tools", so children of
// one type can be told apart; the prompt's first line alone when the request
// gave no agent type, and the agent type alone when the prompt is empty. The
// protocol carries no description, so the prompt's first line stands in for it.
func dispatchTitle(req *harnessv1.DispatchRequested) string {
	// What the model sent is untrusted text: control characters become
	// spaces, and the result must pass the rule a rename's title does
	// (validSessionTitle); a title that cannot is the generic one.
	t := singleLine(req.GetAgentType())
	first, _, _ := strings.Cut(strings.TrimSpace(req.GetPrompt()), "\n")
	first = singleLine(first)
	switch {
	case t == "":
		t = first
	case first != "":
		t += ": " + first
	}
	if v, why := validSessionTitle(truncateRunes(t, 80)); why == "" {
		return v
	}
	return "Sub-agent"
}

// dispatchSubscriptionChoice is the choice of a child of a conversation on a
// Claude subscription (IMM-2958): the parent's subscription, owned by the
// parent's starter, with the model the request names or the parent's. A request
// that names a provider is refused: the child spends the same plan, and moving
// it to a provider would be a different bill the owner did not choose.
func dispatchSubscriptionChoice(req *harnessv1.DispatchRequested, prow sqlc.Session) (sessionChoice, error) {
	if strings.TrimSpace(req.GetProvider()) != "" {
		return sessionChoice{}, errors.New("dispatch refused: a sub-agent of a conversation on a Claude subscription runs on that subscription, not a provider")
	}
	model := strings.TrimSpace(req.GetModel())
	if model == "" {
		model = prow.Model
	}
	return sessionChoice{subscription: uuidString(prow.SubscriptionID), model: model, owner: prow.CreatedBy}, nil
}

// dispatchChoice is the provider and model of a child (IMM-2882). Nothing
// named: the parent's, as ever. Only a model: the parent's provider with that
// model. A provider needs a model, as a create does (createChoice), since a
// model on one provider says nothing about another. A named choice is then
// checked by createPlan like a new session's: the provider must exist and be
// listed for the project, and the project must allow the model. A child of a
// child is built from its own parent's row, so it follows the same rule and
// inherits that parent's choice, not the root's.
//
// A profile (IMM-2892) sets the choice a request leaves open. An explicit
// provider and model on the request win over the profile's, as they win over
// the parent's (IMM-2882: the call names what it wants, and createPlan allows
// it or refuses it): the profile is the default for the role, not a lock, and
// refusing the combination would make "this role, on that model, for this one
// task" impossible without editing the profile. A request with only a model
// keeps the profile's provider when the profile has one, else the parent's.
// The choice either way passes through createPlan, so the project's allowance
// is checked for what actually runs, and a refusal of the profile's own choice
// names the profile (sessionChoice.profile).
func dispatchChoice(req *harnessv1.DispatchRequested, prow sqlc.Session, prof *sqlc.ListEffectiveProfilesRow) (sessionChoice, error) {
	provider, model := strings.TrimSpace(req.GetProvider()), strings.TrimSpace(req.GetModel())
	if prof != nil && prof.Model.Valid && (provider == "" || model == "") {
		if !prof.ProviderID.Valid {
			return sessionChoice{}, fmt.Errorf("dispatch refused: profile %q (%s tier) names model %q but its provider has been deleted; ask a manager to pick a new provider for it", prof.Name, prof.Tier, prof.Model.String)
		}
		switch {
		case provider == "" && model == "":
			return sessionChoice{provider: uuidString(prof.ProviderID), model: prof.Model.String, profile: prof.Name, profileTier: prof.Tier}, nil
		case provider == "":
			// Only a model: the profile's provider, since the profile says which provider the role runs on.
			return sessionChoice{provider: uuidString(prof.ProviderID), model: model}, nil
		}
	}
	if provider == "" && model == "" {
		return sessionChoice{provider: uuidString(prow.ProviderID), model: prow.Model}, nil
	}
	if provider == "" {
		return sessionChoice{provider: uuidString(prow.ProviderID), model: model}, nil
	}
	if model == "" {
		return sessionChoice{}, huma.Error422UnprocessableEntity("model is required when provider is given")
	}
	return sessionChoice{provider: provider, model: model}, nil
}

// dispatchChild starts the child session of a dispatch request
// (sessionRunner.launchChild). It reads the parent's row and builds the
// child from it through the checks a create makes, so the child has nothing
// the parent lacks (see the block at the top of this file). Any refusal
// leaves no session, or one marked failed when the run could not
// launch.
func (a *SessionAPI) dispatchChild(ctx context.Context, parent *sessionRun, req *harnessv1.DispatchRequested) (*sessionRun, error) {
	prow, err := a.q.GetSession(ctx, parent.id)
	if err != nil {
		return nil, fmt.Errorf("read the parent conversation: %w", err)
	}
	switch {
	case prow.SubscriptionID.Valid:
		// A sub-agent runs on its parent's subscription (IMM-2958), opened for
		// the owner again below: it is the same plan being spent.
	case !prow.ProviderID.Valid:
		return nil, errors.New("the parent's provider has been deleted (or its Claude subscription)")
	}
	// The lists show the new child once it is stored (IMM-2649); its end is
	// woken by the run's own final write.
	defer a.listingChanged(prow.ProjectID, prow.CreatedBy)
	project, err := a.project(ctx, parent.projectID)
	if err != nil {
		return nil, err
	}
	// The profile the request named, resolved now through the project's
	// effective profiles (IMM-2892), before anything is created.
	var prof *sqlc.ListEffectiveProfilesRow
	if name := strings.TrimSpace(req.GetProfile()); name != "" {
		row, err := a.resolveProfile(ctx, prow.ProjectID, name)
		if err != nil {
			return nil, err
		}
		prof = &row
	}
	var choice sessionChoice
	if prow.SubscriptionID.Valid {
		choice, err = dispatchSubscriptionChoice(req, prow)
	} else {
		choice, err = dispatchChoice(req, prow, prof)
	}
	if err != nil {
		return nil, err
	}
	// The parent's own image unless the request names another, which the
	// project must allow (createImage).
	image := strings.TrimSpace(req.GetImage())
	if image == "" && prow.ImageID.Valid {
		image = uuidString(prow.ImageID)
	}
	p, launched, imageID, err := a.createPlan(ctx, project, prow.HarnessKind, choice, nil, image,
		// A child takes its parent's starter and its parent's unattended flag,
		// so it never has more than its parent (IMM-2747).
		mcpLaunch{starter: prow.CreatedBy, unattended: prow.Unattended})
	if err != nil {
		return nil, err
	}
	// The child's skills are its parent's, as the parent launched with them
	// (IMM-2878): not a fresh resolution, so a switch-off or an upload since
	// then cannot give a child a skill its parent does not have.
	p.skills = parent.skills
	// The launch profile the request named, as resolved above (IMM-2883,
	// IMM-2892).
	if prof != nil {
		p.profile = profileLaunch(*prof)
	}
	// Its personal-server calls act for whoever asked for the parent's turn
	// that dispatched it, and the child's own message changes nothing
	// (IMM-2782).
	p.mcpRequester = parent.requesterNow(ctx)
	p.mcpRequester.fixed = true
	mode, err := a.storedPermissionMode(ctx, parent.id)
	if err != nil {
		// An unreadable mode is Ask, the safe side.
		a.log.Warn("session: read the parent's permission mode failed; the sub-agent starts in Ask mode", zap.Error(err))
		mode = PermissionModeAsk
	}
	id, err := newUUID()
	if err != nil {
		return nil, fmt.Errorf("mint conversation id: %w", err)
	}
	created, err := a.q.CreateChildSession(ctx, sqlc.CreateChildSessionParams{
		ID: id, ProjectID: prow.ProjectID, CreatedBy: prow.CreatedBy, Title: dispatchTitle(req),
		HarnessKind: p.cfg.Harness, ProviderID: p.provider.ID, ProviderName: p.provider.Name, SubscriptionID: subscriptionUUID(p),
		Model: p.cfg.Model, Status: SessionRunning, SingleReply: true, Unattended: prow.Unattended,
		ImageID: imageID, ImageReference: launched.Reference,
		ParentToolCallID: pgtype.Text{String: req.GetToolCallId(), Valid: req.GetToolCallId() != ""},
		ParentID:         prow.ID,
		// Stored in the same statement as the row (IMM-2883): a crash between
		// the two would relaunch the child with no profile.
		Profile: p.profile.Name, ProfileTier: p.profile.Tier,
		ProfileAllowedTools: p.profile.AllowedTools, ProfileSystemPrompt: p.profile.SystemPrompt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errors.New("the parent conversation no longer exists")
	}
	if err != nil {
		return nil, fmt.Errorf("create the sub-agent's conversation: %w", err)
	}
	row := sqlc.Session(created)
	if mode != PermissionModeAsk {
		// The parent's mode, never wider: copied from the parent, not read
		// from the project's default.
		auditID, aerr := newUUID()
		if aerr == nil {
			_, aerr = a.q.SetSessionPermissionMode(ctx, sqlc.SetSessionPermissionModeParams{
				SessionID: row.ID, Mode: mode, SetBy: "dispatch", AuditID: auditID, ProjectID: row.ProjectID,
				Subject: "conversation " + uuidString(row.ID), // stored audit subject text: kept as written
			})
		}
		if aerr != nil {
			// Ask is the safe side: the child asks where the parent would not.
			a.log.Warn("session: copy the parent's permission mode to a sub-agent failed; it starts in Ask mode", zap.Error(aerr))
		}
	}
	r, _, err := a.runner.launchSession(row, p, req.GetPrompt(), nil, nil, false, nil)
	if err != nil {
		if _, serr := a.q.SetSessionStatus(context.WithoutCancel(ctx), sqlc.SetSessionStatusParams{ID: row.ID, Generation: row.Generation, Status: SessionFailed}); serr != nil {
			a.log.Warn("session: mark an unstarted sub-agent failed", zap.Error(serr))
		}
		return nil, err
	}
	return r, nil
}

// deliverSubagentResult hands text, a finished background child's result, to
// its parent session as a new prompt (IMM-3096), the way a person's message
// reaches it: through the parent's live run (queued behind an open turn, or a
// new turn when idle), else by resuming the parent, which launches its pod.
// The message is stored as the parent's, created_by "subagent:<child id>",
// with no "[From ...]" prefix. A parent that was stopped, failed or deleted
// gets nothing (nil): a stop is final and a stopped session is not woken.
func (a *SessionAPI) deliverSubagentResult(ctx context.Context, parentID, childID, text string) error {
	by := subagentSubjectPrefix + childID
	pid, err := parseUUID(parentID)
	if err != nil {
		return err
	}
	for range sessionSendRounds {
		if r := a.runner.activeSession(parentID); r != nil {
			res, taken, err := r.sendTaken(ctx, labPromptReq{text: text, author: by})
			if err != nil && taken {
				// The run took the message and ctx ended before its answer: it
				// accepts it regardless, so sending again would send it twice.
				return nil
			}
			if err == nil {
				err = res.err
			}
			switch {
			case errors.Is(err, errLabRunEnded):
				// It is ending: once its final status is written it may be
				// resumable, so wait for that and look again.
				select {
				case <-r.finished:
				case <-ctx.Done():
					return ctx.Err()
				}
				continue
			case err != nil:
				return err
			}
			return nil
		}
		if ch := a.runner.resumingC(parentID); ch != nil {
			select {
			case <-ch:
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		row, err := a.q.GetSession(ctx, pid)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return fmt.Errorf("read the parent conversation: %w", err)
		case !sessionResumable(row.Status):
			// Stopped, failed or still running elsewhere: nothing is delivered.
			return nil
		}
		_, _, err = a.resume(ctx, row, text, by, nil, nil, false, keyedSend{})
		if errors.Is(err, errResumeBusy) {
			continue
		}
		return err
	}
	return errSessionBusy
}

// openChild clears a dispatched child's single_reply flag (IMM-3101): its
// first result is with its parent, so it is an ordinary session from here and
// a message to it resumes it like any other. Persisted, so it survives a
// restart. A failure is logged: the child stays single-reply, as it was.
func (a *SessionAPI) openChild(ctx context.Context, childID string) {
	id, err := parseUUID(childID)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := a.q.ClearChildSingleReply(ctx, id); err != nil {
		a.log.Warn("session: a finished sub-agent could not be opened to messages", zap.String("child_id", childID), zap.Error(err))
		return
	}
	// Wake the open streams of the child and of its parent so the composer appears without waiting for the poll.
	a.wakeStream(childID)
	if row, err := a.q.GetSession(ctx, id); err == nil && row.ParentSessionID.Valid {
		a.wakeStream(uuidString(row.ParentSessionID))
	}
}
