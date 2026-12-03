package server

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/skills"
)

// Skills in a session's launch (IMM-2878, epic IMM-2875; docs/skills.md).
//
// A launch lists the project's resolved skills (skills.Resolver: its own, its
// organization's and the install's, the narrowest tier winning a name, minus
// the ones the project switched off) in SkillsEnv, as a JSON array of id,
// name and content sha256. The bytes are not in the env: the harness asks for
// each bundle with a SkillFetch on its own hub stream (the way it reaches the
// server for MCP proxying), and the server answers only for an id in that
// run's launch set.
//
//   - An unattended session gets none (IMM-2217: no tools of any kind).
//   - A dispatched child gets its PARENT's resolved set as the parent
//     launched it, not a fresh resolution, so it never has a skill its
//     parent lacks. A child on the coder profile (IMM-2883) gets none.
//   - A create and a resume resolve afresh. With no versioning a re-upload
//     reaches the next launch or resume, not a running query.
//
// A failed resolution launches the session with none and logs: skills never
// block a launch, as MCP does not.

// SkillsEnv is the harness env var carrying the launch's resolved skills: a
// JSON array of {"id","name","sha256"} (sha256 in lower-case hex), by name.
// Unset for none and for an unattended session.
const SkillsEnv = "HUDDLE_SKILLS"

// SkillSource resolves a project's skills for a launch and reads a bundle for
// a session's fetch. skills.Resolver is the one in production.
type SkillSource interface {
	Launch(ctx context.Context, project pgtype.UUID) ([]skills.Launched, error)
	Fetch(ctx context.Context, id pgtype.UUID) (skills.Fetched, error)
}

// Fixed texts of a refused or failed fetch.
const (
	skillNotInSetText = "that skill is not part of this session's skills"
	skillGoneText     = "that skill no longer exists"
	skillInternalText = "the skill could not be read; try again"
	skillBusyText     = "too many skill requests are in flight; try again when one finishes"
	skillMaxInFlight  = 4
)

// WithSkills has every launch list the project's resolved skills (SkillsEnv)
// and the session's hub stream serve their bundles.
func (a *SessionAPI) WithSkills(src SkillSource) *SessionAPI {
	a.skills = src
	a.runner.skills = src
	return a
}

// withSkills is p with the project's resolved skills as its launch set. None
// for an unattended launch, and none when they cannot be read.
func (a *SessionAPI) withSkills(ctx context.Context, project pgtype.UUID, unattended bool, p labPlan) labPlan {
	p.skills = nil
	if a.skills == nil || unattended {
		return p
	}
	set, err := a.skills.Launch(ctx, project)
	if err != nil {
		a.log.Warn("session: read the project's skills failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("project_id", uuidString(project)), zap.Error(err))
		return p
	}
	p.skills = set
	return p
}

// launchSkillsOf is the skills a launch lists: the plan's, and none for an
// unattended session. This is the one place every launch (create, resume and
// a dispatched child) passes through, so it is where a launch that is offered
// no skills is decided.
func launchSkillsOf(row sqlc.Session, p labPlan) []skills.Launched {
	// A profile offers a child no skills (IMM-2883, the coder profile), on
	// resume too: storedProfile puts it back on the plan before the launch.
	if row.Unattended || p.profile.set() {
		return nil
	}
	return p.skills
}

// skillIDs is the set of ids of a launch's skills.
func skillIDs(set []skills.Launched) map[string]bool {
	m := make(map[string]bool, len(set))
	for _, s := range set {
		m[s.ID] = true
	}
	return m
}

// skillResponder is a session that can answer a SkillFetch; the hub's Session
// does.
type skillResponder interface {
	RespondSkillBundle(ctx context.Context, result *harnessv1.SkillBundle) error
}

// serveSkill handles a SkillFetch of the run's harness, reporting whether m
// was one. Only an id in this run's launch set is read; any other is refused
// with a fixed text and nothing is read. The read runs on its own goroutine so
// the drive loop keeps going while a bundle is fetched.
func (r *sessionRun) serveSkill(sess LabSession, m *harnessv1.FromHarness) bool {
	q := m.GetSkillFetch()
	if q == nil {
		return false
	}
	rid, sid := q.GetRequestId(), q.GetSkillId()
	if rid == "" {
		r.log.Warn("session: a skill request with no request id was ignored")
		return true
	}
	rs, ok := sess.(skillResponder)
	if !ok {
		r.log.Warn("session: the harness session cannot be sent a skill bundle", zap.String("request_id", rid))
		return true
	}
	reply := func(res *harnessv1.SkillBundle) {
		res.RequestId, res.SkillId = rid, sid
		sctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
		defer cancel()
		if err := rs.RespondSkillBundle(sctx, res); err != nil {
			r.log.Warn("session: a skill bundle was not delivered", zap.String("request_id", rid), zap.Error(err))
		}
	}
	fail := func(kind harnessv1.SkillErrorKind, text string) {
		reply(&harnessv1.SkillBundle{Error: text, ErrorKind: kind})
	}
	// The guard: the launch's own set, fixed at launch. An unattended run, a
	// coder child and a server with no skills have an empty one.
	if !r.skillSet[sid] {
		fail(harnessv1.SkillErrorKind_SKILL_ERROR_KIND_NOT_IN_SET, skillNotInSetText)
		return true
	}
	var id pgtype.UUID
	if err := id.Scan(sid); err != nil || !id.Valid || r.c.skills == nil {
		fail(harnessv1.SkillErrorKind_SKILL_ERROR_KIND_INTERNAL, skillInternalText)
		return true
	}
	if r.skillsBusy.Add(1) > skillMaxInFlight {
		r.skillsBusy.Add(-1)
		fail(harnessv1.SkillErrorKind_SKILL_ERROR_KIND_INTERNAL, skillBusyText)
		return true
	}
	r.c.wg.Add(1)
	go func() {
		defer r.c.wg.Done()
		defer r.skillsBusy.Add(-1)
		f, err := r.c.skills.Fetch(r.ctx, id)
		switch {
		case r.ctx.Err() != nil:
			return
		case errors.Is(err, skills.ErrNotFound):
			fail(harnessv1.SkillErrorKind_SKILL_ERROR_KIND_GONE, skillGoneText)
		case err != nil:
			r.log.Warn("session: read a skill bundle failed", zap.String("request_id", rid), zap.String("skill_id", sid), zap.Error(err))
			fail(harnessv1.SkillErrorKind_SKILL_ERROR_KIND_INTERNAL, skillInternalText)
		default:
			reply(&harnessv1.SkillBundle{Bundle: f.Bundle, Sha256: f.SHA256})
		}
	}()
	return true
}

// noteSkillsLoaded logs what the harness reported it did with the launch's
// skills (IMM-2879). Names and fixed reasons only; nothing is stored.
func (r *sessionRun) noteSkillsLoaded(sl *harnessv1.SkillsLoaded) {
	for _, k := range sl.GetSkipped() {
		r.log.Warn("session: the harness skipped a skill",
			zap.String("skill_id", k.GetSkillId()), zap.String("name", k.GetName()), zap.String("reason", k.GetReason()))
	}
	r.log.Info("session: the harness loaded skills", zap.Strings("loaded", sl.GetLoaded()), zap.Int("skipped", len(sl.GetSkipped())))
}
