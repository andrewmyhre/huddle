package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// SessionStepRunner is the engine's session layer (StepSessions) on the real
// SessionAPI: a workflow step is an ordinary session of the run's project,
// created as the person who started the run through the same checks and
// resolutions a create makes (createPlan), so a step has nothing a create by
// that person would have refused. It differs from a create in three ways:
//
//   - the session is single-reply: it ends (stopped) when its one turn does,
//     so the engine reads the result from the stored first message;
//   - its id is chosen by the engine, and a StartStep for an id that exists is
//     a no-op, which is what makes a restart not start a step twice;
//   - a profile is stored with the session in the same statement, as a
//     dispatched child's is (CreateProfiledSession), so a resume reapplies it.
//
// A profiled session is offered no skills (launchSkillsOf), so a step that
// names both a profile and a skill is refused rather than run without the skill.
type SessionStepRunner struct {
	api  *SessionAPI
	q    *sqlc.Queries
	poll time.Duration
	// betweenReads, when set, runs in AwaitStep between reading the messages
	// and reading the session row (a test seam for the race below).
	betweenReads func()
	// providerSecret, when set, is the session's provider secret for its
	// notices' scrubbing (a test seam; the provider is resolved otherwise).
	providerSecret func(context.Context, sqlc.Session) ([]byte, error)
	// getSession and storeNotice, when set, replace the session read and the
	// notice store in NoticeStep (test seams).
	getSession  func(context.Context, pgtype.UUID) (sqlc.Session, error)
	storeNotice func(context.Context, sqlc.Session, SessionNotice)
}

// NewSessionStepRunner returns the runner over api.
func NewSessionStepRunner(api *SessionAPI, pool *pgxpool.Pool) *SessionStepRunner {
	return &SessionStepRunner{api: api, q: sqlc.New(pool), poll: time.Second}
}

// MayHold is whether sub holds p in project, for the engine's checks.
func (s *SessionStepRunner) MayHold(ctx context.Context, sub string, project pgtype.UUID, p Permission) bool {
	return s.api.mayHold(ctx, sub, project, p)
}

// StartStep implements StepSessions.
func (s *SessionStepRunner) StartStep(ctx context.Context, l StepLaunch) error {
	a := s.api
	if _, err := s.q.GetSession(ctx, l.SessionID); err == nil {
		return nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the session: %w", err)
	}
	if !a.runner.launchable() {
		return errSessionsUnavailable
	}
	project, err := a.q.GetProject(ctx, l.Project)
	if err != nil {
		return fmt.Errorf("read the project: %w", err)
	}
	schema, err := checkOutputSchema(ctx, l.Schema)
	if err != nil {
		return fmt.Errorf("the step's reply schema: %w", err)
	}
	var prof *sqlc.ListEffectiveProfilesRow
	if name := strings.TrimSpace(l.Profile); name != "" {
		row, err := a.resolveProfile(ctx, project.ID, name)
		if err != nil {
			return err
		}
		prof = &row
	}
	var choice sessionChoice
	switch {
	case prof != nil && prof.Model.Valid:
		if !prof.ProviderID.Valid {
			return fmt.Errorf("profile %q (%s tier) names model %q but its provider has been deleted", prof.Name, prof.Tier, prof.Model.String)
		}
		choice = sessionChoice{provider: uuidString(prof.ProviderID), model: prof.Model.String, profile: prof.Name, profileTier: prof.Tier}
	default:
		if choice, err = a.resolveChoice(ctx, project, "", "", "", l.StartedBy); err != nil {
			return err
		}
	}
	p, image, imageID, err := a.createPlan(ctx, project, LabHarnessClaude, choice, nil, "", mcpLaunch{starter: l.StartedBy})
	if err != nil {
		return err
	}
	if skill := strings.TrimSpace(l.Skill); skill != "" {
		if prof != nil {
			return fmt.Errorf("the step names both profile %q and skill %q, and a profiled session is offered no skills", prof.Name, skill)
		}
		found := false
		for _, k := range p.skills {
			found = found || k.Name == skill
		}
		if !found {
			return fmt.Errorf("skill %q is not available in this project", skill)
		}
	}
	title := strings.TrimSpace(l.Title)
	if title == "" {
		title = defaultSessionTitle(project.Name)
	}
	// The pod limits (IMM-3094): the step's over its profile's over the image's.
	var profRes runtime.Resources
	if prof != nil {
		profRes = resourcesOf(prof.MemoryLimit, prof.MemoryRequest, prof.CpuLimit)
	}
	// held to the install ceiling, whatever the profile or step saved.
	if p.resources, err = a.launchResources(ctx, l.SessionID, p.resources, profRes, l.Resources); err != nil {
		return err
	}
	var row sqlc.Session
	if prof != nil {
		p.profile = profileLaunch(*prof)
		var created sqlc.CreateProfiledSessionRow
		created, err = s.q.CreateProfiledSession(ctx, sqlc.CreateProfiledSessionParams{
			ID: l.SessionID, ProjectID: project.ID, CreatedBy: l.StartedBy, Title: title,
			HarnessKind: p.cfg.Harness, ProviderID: p.provider.ID, ProviderName: p.provider.Name, SubscriptionID: subscriptionUUID(p),
			Model: p.cfg.Model, Status: SessionRunning, SingleReply: true, ImageID: imageID, ImageReference: image.Reference,
			Profile: p.profile.Name, ProfileTier: p.profile.Tier, ProfileAllowedTools: p.profile.AllowedTools, ProfileSystemPrompt: p.profile.SystemPrompt,
		})
		row = sqlc.Session(created)
	} else {
		row, err = a.q.CreateSession(ctx, sqlc.CreateSessionParams{
			ID: l.SessionID, ProjectID: project.ID, CreatedBy: l.StartedBy, Title: title,
			HarnessKind: p.cfg.Harness, ProviderID: p.provider.ID, ProviderName: p.provider.Name, SubscriptionID: subscriptionUUID(p),
			Model: p.cfg.Model, Status: SessionRunning, SingleReply: true, ImageID: imageID, ImageReference: image.Reference,
		})
	}
	if s.createdElsewhere(ctx, l.SessionID, err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create the session: %w", err)
	}
	defer a.listingChanged(project.ID, l.StartedBy)
	if err := a.storeResources(ctx, row.ID, overlayResources(profRes, l.Resources)); err != nil {
		if _, serr := a.q.SetSessionStatus(context.WithoutCancel(ctx), sqlc.SetSessionStatusParams{ID: row.ID, Generation: row.Generation, Status: SessionFailed}); serr != nil {
			a.log.Warn("workflow step: mark an unstarted session failed", zap.Error(serr))
		}
		return fmt.Errorf("store the session's pod limits: %w", err)
	}
	if l.PermissionMode != "" {
		a.runPermissionMode(ctx, row.ID, project.ID, l.StartedBy, l.PermissionMode)
	} else {
		a.inheritDefaultPermissionMode(ctx, row.ID, project.ID, l.StartedBy)
	}
	// No run of the session is live yet, so these are stored straight.
	scrub := newLabScrubber(append([][]byte{p.secret}, secretValues(p.projectEnv)...)...)
	for _, n := range l.Notices {
		a.storedNotice(ctx, row, n.scrubbed(scrub))
	}
	if _, _, err := a.runner.launchSession(row, p, l.Prompt, schema, nil, false, nil); err != nil {
		if _, serr := a.q.SetSessionStatus(context.WithoutCancel(ctx), sqlc.SetSessionStatusParams{ID: row.ID, Generation: row.Generation, Status: SessionFailed}); serr != nil {
			a.log.Warn("workflow step: mark an unstarted session failed", zap.Error(serr))
		}
		return err
	}
	return nil
}

// AwaitStep implements StepSessions. It reads the stored first message of the
// session until its turn has completed, so it answers at once for a session
// that finished before an API restart.
func (s *SessionStepRunner) AwaitStep(ctx context.Context, session pgtype.UUID) (StepResult, error) {
	for {
		if res, ok, err := s.completed(ctx, session); err != nil || ok {
			return res, err
		}
		if s.betweenReads != nil {
			s.betweenReads()
		}
		row, err := s.q.GetSession(ctx, session)
		if errors.Is(err, pgx.ErrNoRows) {
			return StepResult{Error: "its session was deleted before it answered"}, nil
		}
		if err != nil {
			return StepResult{}, fmt.Errorf("read the session: %w", err)
		}
		if !sessionInFlightStatus(row.Status) {
			// The turn may have completed and the single-reply session
			// stopped between the two reads, so the messages are read once
			// more before the step is called unanswered.
			if res, ok, err := s.completed(ctx, session); err != nil || ok {
				return res, err
			}
			// Over with no completed turn: failed, stopped, interrupted by a
			// restart, or idle. The step is not run again (one session per
			// step), so the run fails with that said.
			return StepResult{Error: fmt.Sprintf("its session ended (%s) before it answered", row.Status)}, nil
		}
		select {
		case <-ctx.Done():
			return StepResult{}, ctx.Err()
		case <-time.After(s.poll):
		}
	}
}

// NoticeStep implements StepNoticer: a session with a live run takes the
// notice through the run, which numbers its own events (as goalNotice does).
// A notice is stored scrubbed or not at all: if the secrets to scrub with
// cannot be read, it is dropped with a warning.
func (s *SessionStepRunner) NoticeStep(ctx context.Context, session pgtype.UUID, n SessionNotice) {
	read := func(ctx context.Context, id pgtype.UUID) (sqlc.Session, error) { return s.q.GetSession(ctx, id) }
	if s.getSession != nil {
		read = s.getSession
	}
	row, err := read(ctx, session)
	if err != nil {
		return
	}
	// A notice marks a change of the run (a step began, the run ended): wake the lists that group by run status (IMM-3173).
	defer s.api.listingChanged(row.ProjectID)
	if r := s.api.runner.activeSession(uuidString(session)); r != nil {
		r.notice(n.scrubbed(r.scrub))
		return
	}
	scrub, err := s.noticeScrubber(ctx, row)
	if err != nil {
		s.api.log.Warn("workflow step: a notice was not stored, its secrets could not be read",
			zap.String("session_id", uuidString(session)), zap.String("notice", n.Code), zap.Error(err))
		return
	}
	n = n.scrubbed(scrub)
	if s.storeNotice != nil {
		s.storeNotice(ctx, row, n)
		return
	}
	s.api.storedNotice(ctx, row, n)
}

// noticeScrubber is the scrubber for a step session's stored notices: the
// session's provider secret and the project's secrets, the ones StartStep
// scrubs with. An error means one of them could not be read.
func (s *SessionStepRunner) noticeScrubber(ctx context.Context, row sqlc.Session) (labScrubber, error) {
	var plan func(context.Context, sqlc.Session) ([]byte, error)
	if s.providerSecret != nil {
		plan = s.providerSecret
	} else {
		plan = func(ctx context.Context, row sqlc.Session) ([]byte, error) {
			project, err := s.api.q.GetProject(ctx, row.ProjectID)
			if err != nil {
				return nil, fmt.Errorf("read the project: %w", err)
			}
			p, err := s.api.resumePlan(ctx, project, row)
			if err != nil {
				return nil, fmt.Errorf("resolve the provider: %w", err)
			}
			return p.secret, nil
		}
	}
	secret, err := plan(ctx, row)
	if err != nil {
		return labScrubber{}, err
	}
	var env map[string]string
	if open := s.api.projectSecrets; open != nil {
		if env, err = open(ctx, row.ProjectID); err != nil {
			return labScrubber{}, fmt.Errorf("read the project's secrets: %w", err)
		}
	}
	return newLabScrubber(append([][]byte{secret}, secretValues(env)...)...), nil
}

// secretValues are the values of a project's secrets.
func secretValues(env map[string]string) [][]byte {
	out := make([][]byte, 0, len(env))
	for _, v := range env {
		out = append(out, []byte(v))
	}
	return out
}

// completed is the result of the session's first message when its turn has
// completed.
func (s *SessionStepRunner) completed(ctx context.Context, session pgtype.UUID) (StepResult, bool, error) {
	msgs, err := s.q.ListSessionMessages(ctx, session)
	if err != nil {
		return StepResult{}, false, fmt.Errorf("read the session's messages: %w", err)
	}
	if len(msgs) > 0 && msgs[0].CompletedAt.Valid {
		m := msgs[0]
		return StepResult{Succeeded: m.Success.Valid && m.Success.Bool, Output: m.StructuredOutput, Reply: m.Reply, Error: m.Error}, true, nil
	}
	return StepResult{}, false, nil
}

// createdElsewhere reports whether a failed create of session id is only
// because the session already exists: two servers overlapping in a rolling
// update both resume the same in-flight step, and the second create hits the
// primary key. The step is then the other server's to start, and awaiting it
// is right.
func (s *SessionStepRunner) createdElsewhere(ctx context.Context, id pgtype.UUID, err error) bool {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23505" {
		return false
	}
	_, gerr := s.q.GetSession(ctx, id)
	return gerr == nil
}

// StopStep implements StepSessions.
func (s *SessionStepRunner) StopStep(ctx context.Context, session pgtype.UUID) error {
	a := s.api
	if r := a.runner.activeSession(uuidString(session)); r != nil {
		r.requestStop()
		select {
		case <-r.finished:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	row, err := s.q.GetSession(ctx, session)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.Status == SessionIdle || row.Status == SessionInterrupted {
		_, run, err := a.stopDormant(ctx, row)
		if err != nil {
			return err
		}
		if run != nil {
			run.requestStop()
			select {
			case <-run.finished:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}
