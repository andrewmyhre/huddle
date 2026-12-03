package server

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

var _ networkUpdater = (*hub.Session)(nil)

// Live egress changes (IMM-2771, epic IMM-2769).
//
// A run's network rules used to be fixed at launch. Now a write to the
// project's egress allow-list (an entry added or removed, a custom CIDR rule
// included) or its internet toggle reads the rules as a launch would
// (withProjectEgress, the code a create and a resume use) and gives each
// running session of the project, children included, a NetworkPolicy built
// from them:
//
//   - the spec sent is the run's own launch spec with only ServiceEgress and
//     InternetEgress replaced (the provider's addresses stay as the launch
//     resolved them), and the driver builds the policy with the builder a
//     launch uses and the checks a launch passes (runtime.PolicyUpdater), so
//     an update has the same shape and the same floor as a fresh launch and is
//     never wider than one;
//   - an update that fails must not leave a session with more access than its
//     rules give it. A widening that fails leaves the old, narrower policy and
//     posts a notice. A narrowing that fails (or whose rules could not be read)
//     would leave a rule the project has removed, so the session is stopped,
//     as an undeliverable rule deletion stops one (pushProjectRules); a
//     message resumes it with the true rules;
//   - the run then gets an "egress updated" notice.
//
// A run that has no harness yet picks the rules up when its launch ends
// (catchUpNetwork), which closes the gap between a launch reading the
// rules and the driver applying them.

// The notice codes of a live egress change.
const (
	// NoticeEgressUpdated: the running session's network rules were changed.
	NoticeEgressUpdated = "egress_updated"
	// NoticeEgressUpdateFailed: the change could not be applied.
	NoticeEgressUpdateFailed = "egress_update_failed"
)

// egressRunTimeout bounds one run's update, so a slow cluster for one run
// does not make the rest read as unreadable.
const egressRunTimeout = 20 * time.Second

// NoticeEgressRestart: the change could not be applied to the running session
// and applies when it is restarted.
const NoticeEgressRestart = "egress_restart_needed"

// egressPushAttempts is how many times one run's update is tried.
const egressPushAttempts = 2

// networkUpdater is a session whose network policy can be changed: the hub's
// Session is one (Session.UpdateNetwork).
type networkUpdater interface {
	UpdateNetwork(ctx context.Context, spec runtime.Spec) error
	// NetworkUpdatesLive is false when the driver cannot change a policy in
	// place, which the API found at startup (kube.Driver.CheckPolicyAccess):
	// the old behaviour then holds, a change applies at the next launch and
	// the session is told to restart.
	NetworkUpdatesLive() bool
}

// runBound is the bound on one run's update.
func (c *sessionRunner) runBound() time.Duration {
	if c.egressRunBound > 0 {
		return c.egressRunBound
	}
	return egressRunTimeout
}

// EgressChanged gives every running session of project the project's current
// network rules (IMM-2771). It returns once each has been tried.
func (a *SessionAPI) EgressChanged(ctx context.Context, project pgtype.UUID) {
	if a.runner == nil || !project.Valid {
		return
	}
	c := a.runner
	// A client that goes away must not stop the push halfway.
	ctx = context.WithoutCancel(ctx)
	// One change at a time, so two close together reach a policy in order and
	// the newest list is the last one applied.
	c.egressPushMu.Lock()
	defer c.egressPushMu.Unlock()
	for _, r := range c.activeOfProject(uuidString(project)) {
		// Its own bound for each run.
		rctx, cancel := context.WithTimeout(ctx, c.runBound())
		a.refreshRunNetwork(rctx, r)
		cancel()
	}
}

// catchUpNetwork is refreshRunNetwork for a run whose harness has just been
// launched: rules that changed between the launch's read and its pod would
// otherwise be lost.
func (a *SessionAPI) catchUpNetwork(ctx context.Context, r *sessionRun) {
	// A launch where policies cannot be updated has nothing to catch up: its
	// launch read is all it gets, and a fresh launch is not stale.
	r.mu.Lock()
	sess := r.session
	r.mu.Unlock()
	if u, ok := sess.(networkUpdater); !ok || !u.NetworkUpdatesLive() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), egressRunTimeout)
	defer cancel()
	a.runner.egressPushMu.Lock()
	defer a.runner.egressPushMu.Unlock()
	a.refreshRunNetwork(ctx, r)
}

// sameEgress reports whether two lists of rules are the same, in order.
func sameEgress(a, b []runtime.ServiceEndpoint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !reflect.DeepEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

// narrowsEgress reports whether moving from one set of rules to the other
// takes anything away: the internet rule, or a rule the new list lacks. A
// rule that changed counts as taken away and added.
func narrowsEgress(oldRules []runtime.ServiceEndpoint, oldInternet bool, newRules []runtime.ServiceEndpoint, newInternet bool) bool {
	if oldInternet && !newInternet {
		return true
	}
	for _, o := range oldRules {
		found := false
		for _, n := range newRules {
			if reflect.DeepEqual(o, n) {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

// refreshRunNetwork gives one run the project's current network rules. A run
// whose harness is not launched yet is left to catchUpNetwork.
func (a *SessionAPI) refreshRunNetwork(ctx context.Context, r *sessionRun) {
	r.mu.Lock()
	sess := r.session
	spec := r.spec
	r.mu.Unlock()
	u, ok := sess.(networkUpdater)
	if !ok {
		return
	}
	live := u.NetworkUpdatesLive()
	plan, err := a.withProjectEgress(ctx, r.projectID2(), labPlan{})
	if !live {
		// The change cannot be applied here. Only a run whose launched rules
		// differ from the project's now is told to restart; one that already
		// has them gets nothing. Rules that cannot be read count as differing.
		if err == nil && sameEgress(spec.ServiceEgress, plan.serviceEgress) && spec.InternetEgress == plan.internetEgress {
			return
		}
		a.restartNeeded(r, "this server cannot change a running session's network policy")
		return
	}
	if err != nil {
		// The rules cannot be read, so it is not known whether this narrows
		// the session: it is treated as if it does.
		a.failedNetworkUpdate(r, true, fmt.Errorf("the project's rules could not be read: %w", err))
		return
	}
	if sameEgress(spec.ServiceEgress, plan.serviceEgress) && spec.InternetEgress == plan.internetEgress {
		return
	}
	for _, n := range plan.egressNotices {
		if n.Code == NoticeEgressUnavailable {
			// Discovery's rules are missing from the plan, so pushing it
			// would strip every Service rule the session has while a CIDR or
			// internet change is the only thing that changed.
			a.restartNeeded(r, "egress discovery could not be read")
			return
		}
	}
	narrows := narrowsEgress(spec.ServiceEgress, spec.InternetEgress, plan.serviceEgress, plan.internetEgress)
	spec.ServiceEgress, spec.InternetEgress = plan.serviceEgress, plan.internetEgress
	for i := 0; i < egressPushAttempts; i++ {
		if err = u.UpdateNetwork(ctx, spec); err == nil || endedRun(err) || errors.Is(err, runtime.ErrPolicyUpdatesUnavailable) {
			break
		}
	}
	if endedRun(err) {
		// The harness is gone: nothing to update, nothing to say.
		return
	}
	if errors.Is(err, runtime.ErrPolicyUpdatesUnavailable) {
		a.restartNeeded(r, "this server cannot change a running session's network policy")
		return
	}
	if err != nil {
		a.failedNetworkUpdate(r, narrows, err)
		return
	}
	r.mu.Lock()
	r.spec.ServiceEgress, r.spec.InternetEgress = spec.ServiceEgress, spec.InternetEgress
	r.networkStale = false
	r.mu.Unlock()
	r.notice(SessionNotice{Code: NoticeEgressUpdated, Text: "Network rules updated: this session's access now follows the project's current egress settings."})
	// What the rules could not apply, as a launch tells it.
	for _, n := range plan.egressNotices {
		r.notice(n)
	}
	// Only now that the policy grants it, session.md says so (IMM-2776).
	if err := r.setSessionNetwork(ctx, spec.ServiceEgress, plan.egressServices, spec.InternetEgress); err != nil {
		r.log.Warn("session: refresh the session context after a network change failed", zap.Error(err))
	}
}

// endedRun reports whether err says the run's harness is gone.
func endedRun(err error) bool {
	return errors.Is(err, hub.ErrNotConnected) || errors.Is(err, runtime.ErrHarnessGone)
}

// restartNeeded tells a session that a change to the project's network rules
// did not reach it and applies when it restarts, and keeps its Restart button
// up (networkStale, read by settingsChanged).
func (a *SessionAPI) restartNeeded(r *sessionRun, why string) {
	r.mu.Lock()
	r.networkStale = true
	r.mu.Unlock()
	r.notice(SessionNotice{Code: NoticeEgressRestart, Text: "The project's network rules changed, but " + why + ", so this session keeps the rules it had. Restart it to apply them."})
}

// failedNetworkUpdate logs a change that could not be applied, tells the
// session, and, when it was a narrowing, stops it: the pod would otherwise keep
// a rule the project has taken away.
func (a *SessionAPI) failedNetworkUpdate(r *sessionRun, narrows bool, err error) {
	r.log.Warn("session: apply the project's network rules to a running session failed",
		zap.Bool("narrowing", narrows), zap.Error(err))
	if narrows {
		r.notice(SessionNotice{Code: NoticeEgressUpdateFailed, Text: "The project's network rules were narrowed but this session's could not be updated, so it was stopped rather than keep access the project removed. Send a message to resume it with the current rules."})
		r.requestStop()
		return
	}
	// The session keeps its old, narrower rules and its Restart button.
	r.mu.Lock()
	r.networkStale = true
	r.mu.Unlock()
	r.notice(SessionNotice{Code: NoticeEgressUpdateFailed, Text: "The project's network rules changed but this session's could not be updated. It keeps the rules it had, which are no wider than the project's; restart it to apply the change."})
}
