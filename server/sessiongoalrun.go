package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/agentdocs"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Running a session's goal (IMM-3058, epic IMM-2949). IMM-3057 stores the goal;
// here the server gives it to the harness and takes the agent's outcome back.
//
//   - At launch the active goal is in HUDDLE_SESSION_GOAL (JSON) and in
//     session.md, so the first turn already has it.
//   - A PUT or DELETE on a live session sends the harness a SessionGoal
//     (hub.Session.SetSessionGoal), and re-renders session.md. A harness that
//     reconnects is sent the latest goal after Attached.
//   - The harness holds the agent to the goal with a Stop hook and sends a
//     GoalOutcome when the agent reports met or blocked, or when the hook gave
//     up (the stop limit). A met or blocked report lands through
//     RecordGoalOutcome only on the goal version the harness was given; a
//     stale one is dropped with a log, never an error to the agent.

// SessionGoalEnv is the env var a launch carries the active goal in, as JSON
// {"objective", "criteria", "version"}. Absent when the session has no active
// goal. The HUDDLE_ prefix is reserved, so a project secret cannot set it.
const SessionGoalEnv = "HUDDLE_SESSION_GOAL"

// NoticeGoalStopLimit is the notice stored when the harness let the agent end
// its turn without a goal report, because it had already been held to the
// goal the configured number of times in a row.
const NoticeGoalStopLimit = "goal_stop_limit"

// goalOutcomeBy is who a goal outcome is recorded as: the agent.
const goalOutcomeBy = "agent"

// The statuses of a GoalOutcome besides met and blocked.
const goalStopLimit = "stop_limit"

// goalVersion is the version a goal is known by on the wire: its updated_at,
// UTC, with nanoseconds. Postgres keeps microseconds, so it round-trips
// exactly.
func goalVersion(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// activeGoal is g when it is an active goal, else nil.
func activeGoal(g *SessionGoal) *SessionGoal {
	if g == nil || g.Status != GoalActive {
		return nil
	}
	return g
}

// goalEnvValue is the HUDDLE_SESSION_GOAL value for g, "" for no active goal.
func goalEnvValue(g *SessionGoal) string {
	g = activeGoal(g)
	if g == nil {
		return ""
	}
	b, err := json.Marshal(map[string]string{"objective": g.Objective, "criteria": g.Criteria, "version": goalVersion(g.UpdatedAt)})
	if err != nil {
		return ""
	}
	return string(b)
}

// goalFactOf is g as session.md says it, nil for no active goal.
func goalFactOf(g *SessionGoal) *agentdocs.GoalFact {
	g = activeGoal(g)
	if g == nil {
		return nil
	}
	return &agentdocs.GoalFact{Objective: g.Objective, Criteria: g.Criteria}
}

// goalMessage is the SessionGoal sent for g: the goal, or cleared when g is
// not active.
func goalMessage(g *SessionGoal) *harnessv1.SessionGoal {
	if a := activeGoal(g); a != nil {
		return &harnessv1.SessionGoal{Objective: a.Objective, Criteria: a.Criteria, Version: goalVersion(a.UpdatedAt)}
	}
	return &harnessv1.SessionGoal{Cleared: true}
}

// goalSetter is a LabSession that takes the session's goal: the hub's Session.
type goalSetter interface {
	SetSessionGoal(ctx context.Context, goal *harnessv1.SessionGoal) error
}

// goalUnsupportedReporter is a LabSession that knows its harness has no goal
// tools: the hub's Session.
type goalUnsupportedReporter interface {
	SessionGoalUnsupported() bool
}

// goalToolsMissing says whether sess is known to lack the goal tools (IMM-3075):
// a live harness whose Hello did not advertise session_goal. Unknown is false.
func goalToolsMissing(sess any) bool {
	s, ok := sess.(goalUnsupportedReporter)
	return ok && s.SessionGoalUnsupported()
}

// setSessionGoal gives a running session's harness g (nil: the session has no
// goal) and re-renders session.md. An unattended run has no tools to report
// with, so it is never held to a goal. A run with no session yet keeps nothing:
// the launch reads the goal itself, and catchUpGoal covers a change between.
func (r *sessionRun) setSessionGoal(ctx context.Context, g *SessionGoal) error {
	if r.unattended {
		return nil
	}
	r.mu.Lock()
	sess := r.session
	r.mu.Unlock()
	noReport := goalToolsMissing(sess)
	err := r.refreshSessionContext(ctx, func(f *agentdocs.SessionFacts) {
		f.Goal = goalFactOf(g)
		if f.Goal != nil {
			f.Goal.NoReport = noReport
		}
	})
	if s, ok := sess.(goalSetter); ok {
		if e := s.SetSessionGoal(ctx, goalMessage(g)); e != nil && err == nil {
			err = e
		}
	}
	return err
}

// recordGoalOutcome handles the harness's GoalOutcome. A report whose version
// is not the active goal's is dropped with a log.
func (r *sessionRun) recordGoalOutcome(o *harnessv1.GoalOutcome) {
	text := strings.TrimSpace(r.scrub.text(o.GetText()))
	if utf8.RuneCountInString(text) > maxGoalText {
		text = string([]rune(text)[:maxGoalText])
	}
	text = strings.ReplaceAll(text, "\x00", "")
	switch o.GetStatus() {
	case goalStopLimit:
		if text == "" {
			text = "the agent was held to the goal and still tried to stop"
		}
		r.notice(SessionNotice{Code: NoticeGoalStopLimit, Action: "stop_limit", Text: "Goal not confirmed: " + cutRunes(text, 300)})
		return
	case GoalMet, GoalBlocked:
	default:
		r.log.Warn("session: a goal outcome with an unknown status was dropped", zap.String("status", o.GetStatus()))
		return
	}
	version, err := time.Parse(time.RFC3339Nano, o.GetGoalVersion())
	if err != nil || r.c.goalOutcome == nil {
		r.log.Warn("session: a goal outcome with no usable version was dropped", zap.String("version", o.GetGoalVersion()))
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, labWriteTimeout)
	defer cancel()
	switch err := r.c.goalOutcome(ctx, r.id, version, o.GetStatus(), text, goalOutcomeBy); {
	case err == nil:
	case errors.Is(err, ErrNoActiveGoal):
		r.log.Info("session: a goal outcome for a goal that is no longer active was dropped",
			zap.String("status", o.GetStatus()), zap.String("version", o.GetGoalVersion()))
	default:
		r.log.Warn("session: record the goal outcome failed", zap.String("status", o.GetStatus()), zap.Error(err))
	}
}

// readGoal is the session's goal, nil for none. The hook is the runner's, set
// by the API; nil reads none.
func (c *sessionRunner) readGoal(ctx context.Context, id pgtype.UUID) *SessionGoal {
	if c.loadGoal == nil {
		return nil
	}
	g, err := c.loadGoal(ctx, id)
	if err != nil {
		c.log.Warn("session: read the session goal failed", zap.String("session_id", uuidString(id)), zap.Error(err))
		return nil
	}
	return g
}

// catchUpGoal gives a run whose harness has just launched the goal as it is
// now: a PUT between the launch reading the goal and the pod attaching would
// otherwise be lost.
func (a *SessionAPI) catchUpGoal(ctx context.Context, r *sessionRun) {
	if r.unattended {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), labWriteTimeout)
	defer cancel()
	g := r.c.readGoal(ctx, r.id)
	if g == nil {
		return
	}
	if err := r.setSessionGoal(ctx, g); err != nil {
		r.log.Warn("session: give the harness its goal after launch failed", zap.Error(err))
	}
}

// pushGoal gives the live run of the session, if any, g: the goal after a PUT
// or DELETE. A session with no live run reads the goal itself when it starts.
func (a *SessionAPI) pushGoal(ctx context.Context, sessionID string, g *SessionGoal) {
	r := a.runner.activeSession(sessionID)
	if r == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), labWriteTimeout)
	defer cancel()
	if err := r.setSessionGoal(ctx, g); err != nil && !endedRun(err) {
		r.log.Warn("session: give the running harness the changed goal failed", zap.Error(err))
	}
}

// wireGoal gives the runner the two ways to reach the goal (IMM-3058): read it
// at a launch, and record the agent's outcome.
func (a *SessionAPI) wireGoal() {
	a.runner.loadGoal = a.loadSessionGoal
	a.runner.goalOutcome = func(ctx context.Context, id pgtype.UUID, expected time.Time, status, text, by string) error {
		_, err := a.RecordGoalOutcome(ctx, id, expected, status, text, by)
		return err
	}
	a.runner.goalProposal = a.RecordGoalProposal
}

// loadSessionGoal reads a session's goal for the runner: nil, nil for none.
func (a *SessionAPI) loadSessionGoal(ctx context.Context, id pgtype.UUID) (*SessionGoal, error) {
	g, err := a.q.GetSessionGoal(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return goalFromRow(g), nil
}
