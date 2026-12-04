package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/state"
)

// Held-call deadlines (IMM-2012, IMM-2177). A held call is a tool call an
// agent is holding open for a person: a permission prompt or a question. While it is held its
// turn stays open, and an open turn keeps its provider slot (IMM-2017), so an
// ignored prompt would block every other session on that
// provider until the session's deadline, and then end it failed. So a
// call nobody answers within the timeout is decided for them, with
// answered_by TIMEOUT: a permission prompt is denied, and a question is
// answered as unanswered (one discuss reply per question, which the harness
// turns into "nobody answered in time" for the model). Either way the agent
// is told why and goes on, its turn completes and the slot is released.
// Both kinds share one timeout, HUDDLE_PERMISSION_TIMEOUT.
//
// The deadline lives on the server, not in the harness, so it holds for a
// harness that never answers. It is measured from the hub's ListedAt, the
// moment the hub first listed the call on its own clock (not the harness's
// event time, which a harness may leave unset or stamp from a skewed clock),
// and a reconnect or a resync snapshot keeps it (state.snapshotPermissions),
// so neither resets it. Nothing
// here keeps timer state: each sweep reads the hub's view afresh and decides
// whatever is overdue and unanswered, so there is nothing to cancel when a
// person answers, nothing to re-arm after a resync, and a decision a lost
// stream swallowed (the resync lists the call again, unanswered) is simply
// made again. Exactly one decision wins a race with a person: both go
// through the same path (decidePermission, or answerQuestion for a
// question), and the hub records the first answer under its lock and refuses
// the second (hub.ErrNotPending).
//
// Another kind of held call needs a heldCallKind, a case in heldCalls
// listing it from the view and a case in expireHeldCall deciding it.

// heldCallKind is what kind of call an agent is holding.
type heldCallKind int

const (
	// heldPermission is a permission prompt (state.PermissionRequest).
	heldPermission heldCallKind = iota + 1
	// heldQuestion is an agent question (state.QuestionRequest, IMM-2177).
	heldQuestion
)

func (k heldCallKind) String() string {
	switch k {
	case heldPermission:
		return "permission"
	case heldQuestion:
		return "question"
	}
	return fmt.Sprintf("held_call_kind_%d", int(k))
}

// heldCall is one call an agent holds for a person, as the hub's view lists
// it.
type heldCall struct {
	kind heldCallKind
	// id is the call's request id within its kind.
	id string
	// listedAt is when the hub first listed it, on the hub's clock
	// (state.PermissionRequest.ListedAt), and answered whether a decision is
	// already on its way to the harness.
	listedAt time.Time
	answered bool
	// toolName, input and truncated are a heldPermission's tool, its input
	// as JSON and whether the harness cut that input; Auto-accept edits
	// decides on them (IMM-2579).
	toolName  string
	input     string
	truncated bool
	// cwd is the working directory the owning agent reported, and
	// targetReal and cwdReal are the harness's own resolution of a file
	// edit's target and that directory, symlinks followed; Auto-accept edits
	// decides on them (IMM-2579). Any of them may be empty.
	cwd        string
	targetReal string
	cwdReal    string
	// rootReal is the harness's resolution of the target's /repos/<name>
	// folder (IMM-3055); empty from a harness that does not report it.
	rootReal string
	// questions is how many questions a heldQuestion asks, so its timeout
	// answer has one reply for each.
	questions int
}

// heldCallDeadline is when a call listed at listedAt is decided for nobody.
// A zero listedAt (a view that does not say) has no deadline.
func heldCallDeadline(listedAt time.Time, timeout time.Duration) time.Time {
	if listedAt.IsZero() || timeout <= 0 {
		return time.Time{}
	}
	return listedAt.Add(timeout)
}

// heldCalls lists every call the view's agents hold, children included.
func heldCalls(v state.View) []heldCall {
	var out []heldCall
	var walk func([]*state.Node)
	walk = func(ns []*state.Node) {
		for _, n := range ns {
			for _, p := range n.PermissionRequests {
				out = append(out, heldCall{kind: heldPermission, id: p.RequestID, listedAt: p.ListedAt, answered: p.Answer != nil,
					toolName: p.ToolName, input: p.InputJSON, truncated: p.InputTruncated,
					cwd: n.Cwd, targetReal: p.TargetRealPath, cwdReal: p.CwdRealPath, rootReal: p.TargetRootRealPath})
			}
			for _, q := range n.QuestionRequests {
				out = append(out, heldCall{kind: heldQuestion, id: q.RequestID, listedAt: q.ListedAt, answered: q.Answer != nil,
					questions: len(q.Questions)})
			}
			walk(n.Children)
		}
	}
	walk(v.Roots)
	return out
}

// overdueHeldCalls are the calls of v that nobody has answered and whose
// deadline is at or before now.
func overdueHeldCalls(v state.View, now time.Time, timeout time.Duration) []heldCall {
	var out []heldCall
	for _, c := range heldCalls(v) {
		if c.answered {
			continue
		}
		if d := heldCallDeadline(c.listedAt, timeout); !d.IsZero() && !now.Before(d) {
			out = append(out, c)
		}
	}
	return out
}

// heldCallSweepEvery is how often a run looks for overdue calls under
// timeout: a tenth of it, between 10 ms and 5 s, so a call is decided at most
// that late.
func heldCallSweepEvery(timeout time.Duration) time.Duration {
	return min(max(timeout/10, 10*time.Millisecond), 5*time.Second)
}

// timeoutDecision is the denial of permission request id after nobody
// answered it within timeout. The message is what the agent is told.
func timeoutDecision(id string, timeout time.Duration) *harnessv1.PermissionDecision {
	return &harnessv1.PermissionDecision{
		RequestId:  id,
		Allow:      false,
		Message:    fmt.Sprintf("Nobody answered this permission prompt within %s, so Huddle denied it. Do not retry the call; say what you needed it for instead.", spokenDuration(timeout)),
		AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT,
	}
}

// timeoutAnswer is the answer to question request id, asking questions
// questions, after nobody answered it in time: one discuss reply per
// question (the form of "no answer", which checkReplies accepts), answered
// by TIMEOUT. The harness gives the model its own "nobody answered in time"
// text for it, not the discuss text.
func timeoutAnswer(id string, questions int) *harnessv1.QuestionAnswer {
	a := &harnessv1.QuestionAnswer{RequestId: id, AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT}
	for range questions {
		a.Replies = append(a.Replies, &harnessv1.QuestionReply{Discuss: true})
	}
	return a
}

// spokenDuration is d in words for the model, such as "10 minutes" or "1
// hour and 30 minutes", to whole seconds. Under a second (only tests set
// one) it is Go's form.
func spokenDuration(d time.Duration) string {
	if d < time.Second {
		return d.String()
	}
	d = d.Round(time.Second)
	var parts []string
	for _, u := range []struct {
		n    time.Duration
		name string
	}{{time.Hour, "hour"}, {time.Minute, "minute"}, {time.Second, "second"}} {
		k := d / u.n
		d -= k * u.n
		switch {
		case k == 1:
			parts = append(parts, "1 "+u.name)
		case k > 1:
			parts = append(parts, fmt.Sprintf("%d %ss", k, u.name))
		}
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// watchHeldCalls decides the run's overdue held calls until ctx ends. It
// runs beside the run's event loop, so a slow send never holds up events.
func (r *sessionRun) watchHeldCalls(ctx context.Context, sess LabSession) {
	timeout := r.c.heldTimeout
	if timeout <= 0 {
		return
	}
	t := time.NewTicker(heldCallSweepEvery(timeout))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.expireHeldCalls(ctx, sess.View(), time.Now(), timeout)
		}
	}
}

// expireHeldCalls decides every call of v overdue at now. now must be on the
// hub's clock, since the deadlines are measured from the hub's ListedAt.
// It returns how many it decided.
func (r *sessionRun) expireHeldCalls(ctx context.Context, v state.View, now time.Time, timeout time.Duration) int {
	n := 0
	for _, c := range overdueHeldCalls(v, now, timeout) {
		err := r.expireHeldCall(ctx, c, timeout)
		switch {
		case err == nil:
			n++
			r.log.Info("held call timed out",
				zap.String("scope", logging.ScopeAPI),
				zap.String("session_id", r.idStr),
				zap.Stringer("kind", c.kind),
				zap.String("request_id", c.id),
				zap.Duration("timeout", timeout))
		case errors.Is(err, errPermissionNotPending), errors.Is(err, errQuestionNotPending), errors.Is(err, errPermissionNoHarness):
			// A person answered first, the agent is LOST (the next sweep
			// tries again once it is back) or the run is ending.
		default:
			// The send failed and the call is still pending; the next
			// sweep tries again.
			r.log.Warn("held call timeout not delivered", zap.String("session_id", r.idStr),
				zap.Stringer("kind", c.kind), zap.String("request_id", c.id), zap.Error(err))
		}
	}
	return n
}

// expireHeldCall decides one overdue call for nobody.
func (r *sessionRun) expireHeldCall(ctx context.Context, c heldCall, timeout time.Duration) error {
	switch c.kind {
	case heldPermission:
		return r.decidePermission(ctx, timeoutDecision(c.id, timeout))
	case heldQuestion:
		return r.answerQuestion(ctx, timeoutAnswer(c.id, c.questions))
	}
	return fmt.Errorf("no timeout for held call kind %s", c.kind)
}
