package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Permission modes (IMM-2581). A session is in Ask mode (every tool call
// its harness gates waits for a person, as before) or Auto mode (every call
// the harness holds is allowed at once). A project has a default that a new
// session starts in.
//
// Where Auto takes effect: on the server, not in the harness. The harness
// keeps holding each gated call and reporting PermissionRequested, and the
// server answers it with an allow, answered_by AUTO, through the same
// decidePermission a person's answer and the timeout go through. So an
// auto-approved call is in the event log and the live stream exactly like a
// prompt a person allowed (PermissionRequested, then PermissionResolved
// naming AUTO), the mode is one row the server reads rather than a setting
// pushed into a running harness, and it works for every harness that holds
// calls. The price is one round trip through the hub for each gated call,
// in-cluster, against a model call that takes seconds.
//
// What Auto does not touch: it only answers calls the harness HOLDS. A call
// the harness decides itself never reaches it: the PreToolUse hook's denial
// of a default tool the session's allowlist (HUDDLE_HARNESS_ALLOWED_TOOLS)
// leaves out, a session deny rule, an unattended session (which holds
// nothing), and the pod's own limits (sandbox, egress, read-only root), none
// of which is a prompt. A project's always-allow rule (IMM-2417) is matched
// by the harness before it holds anything, so a call a rule allows is
// answered by RULE and Auto never sees it. An agent's question
// (AskUserQuestion) is not a permission prompt and is never auto-answered.
//
// The mode is read from the database every time a prompt is pending, so a
// change made on another server reaches a run within one sweep, and a
// failed read leaves the prompt for a person (Ask is the safe side).

// The permission modes.
const (
	PermissionModeAsk  = "ask"
	PermissionModeAuto = "auto"
	// PermissionModeAcceptEdits allows a file edit inside the session's
	// working directory without a prompt and asks about everything else
	// (IMM-2579).
	PermissionModeAcceptEdits = "accept_edits"
)

// validPermissionMode reports whether m is one of the three modes.
func validPermissionMode(m string) bool {
	return m == PermissionModeAsk || m == PermissionModeAcceptEdits || m == PermissionModeAuto
}

// normalPermissionMode is a stored mode as the server acts on it: anything
// unrecognised is Ask, the safe side.
func normalPermissionMode(m string) string {
	if m == PermissionModeAuto || m == PermissionModeAcceptEdits {
		return m
	}
	return PermissionModeAsk
}

// permissionModeRelaunch is the actor of the audit row a relaunch writes when
// it puts a session back in Ask mode (IMM-2591).
const permissionModeRelaunch = "relaunch"

// permissionModeSweepEvery is how often a run looks for pending prompts it
// should allow, besides the moments it is told to (a prompt arriving, a
// change of mode here). It is the backstop for a change made on another
// server and for a decision a lost stream swallowed. A field of the runner
// so a test shortens it.
const defaultPermissionModeSweepEvery = 5 * time.Second

// autoDecision is the allow Auto mode sends for request id.
func autoDecision(id string) *harnessv1.PermissionDecision {
	return &harnessv1.PermissionDecision{
		RequestId:  id,
		Allow:      true,
		AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_AUTO,
	}
}

// editsDecision is the allow Auto-accept edits mode sends for request id.
func editsDecision(id string) *harnessv1.PermissionDecision {
	return &harnessv1.PermissionDecision{
		RequestId:  id,
		Allow:      true,
		AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_AUTO_EDITS,
	}
}

// permissionMode is the session's mode as stored. A session with
// no row is in Ask mode, and so is one whose row cannot be read: an
// unreadable mode must never allow a call.
func (r *sessionRun) permissionMode(ctx context.Context) string {
	row, err := r.c.store.GetSessionPermissionMode(ctx, r.id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return PermissionModeAsk
	case err != nil:
		r.log.Warn("read session permission mode failed; asking", zap.String("session_id", r.idStr), zap.Error(err))
		return PermissionModeAsk
	}
	return normalPermissionMode(row.Mode)
}

// autoAllowPending allows the permission prompts the run's agents hold that
// the session's mode allows, and returns how many it allowed. In Auto
// mode that is every one but an MCP tool's (mcp__*, IMM-2676); in Auto-accept edits mode it is the file edits
// inside the working directory (acceptEditsAllows); in Ask mode none. It is safe to call at any time and from
// any goroutine: it reads the hub's view afresh, the hub records only the
// first answer to a request, and one that someone else answered first (or
// whose agent ended) is skipped, not an error.
func (r *sessionRun) autoAllowPending(ctx context.Context) int {
	r.mu.Lock()
	sess, closing := r.session, r.closing
	r.mu.Unlock()
	if sess == nil || closing {
		return 0
	}
	var held []heldCall
	for _, c := range heldCalls(sess.View()) {
		if c.kind == heldPermission && !c.answered {
			held = append(held, c)
		}
	}
	if len(held) == 0 {
		return 0
	}
	mode := r.permissionMode(ctx)
	if mode == PermissionModeAsk {
		return 0
	}
	var ids []string
	for _, c := range held {
		if strings.HasPrefix(c.toolName, "mcp__") {
			// An MCP tool is never allowed by a mode (IMM-2676): it acts as
			// the person who connected the server, so it waits for a person
			// in every mode. The dispatch tool, mcp__huddle__dispatch_agent,
			// is on the harness's allowlist and is never held, so this
			// changes nothing for it.
			continue
		}
		if mode == PermissionModeAcceptEdits && !isEditTool(c.toolName) {
			// Asked, as in Ask mode, and not worth a notice: it is the
			// mode working as named.
			continue
		}
		if mode == PermissionModeAcceptEdits {
			if !acceptEditsAllows(c, r.cloneRoots) {
				continue
			}
		}
		ids = append(ids, c.id)
	}
	n := 0
	for i, id := range ids {
		// The mode is read again before every send but the first (just read),
		// so turning the mode off, or changing it, stops the rest of the loop.
		if i > 0 && r.permissionMode(ctx) != mode {
			break
		}
		decision := autoDecision(id)
		if mode == PermissionModeAcceptEdits {
			decision = editsDecision(id)
		}
		err := r.decidePermission(ctx, decision)
		switch {
		case err == nil:
			n++
			r.log.Info("permission prompt allowed by permission mode",
				zap.String("scope", logging.ScopeAPI),
				zap.String("session_id", r.idStr),
				zap.String("mode", mode),
				zap.String("permission_request_id", id))
		case errors.Is(err, errPermissionNotPending), errors.Is(err, errPermissionsUnsupported), errors.Is(err, errPermissionNoHarness):
			// Answered first, or nothing to send it to: the next sweep reads
			// the view again.
		default:
			r.log.Warn("permission mode decision not delivered", zap.String("session_id", r.idStr),
				zap.String("mode", mode), zap.String("permission_request_id", id), zap.Error(err))
		}
	}
	return n
}

// kickAuto asks watchAutoMode for a sweep now. It never blocks: a sweep
// already asked for covers this one.
func (r *sessionRun) kickAuto() {
	select {
	case r.autoKick <- struct{}{}:
	default:
	}
}

// watchAutoMode sweeps for prompts Auto mode allows, when kicked and every
// sweepEvery, until ctx ends. It runs beside the run's event loop so a slow
// send never holds up events.
func (r *sessionRun) watchAutoMode(ctx context.Context) {
	every := r.c.permissionModeSweepEvery
	if every <= 0 {
		every = defaultPermissionModeSweepEvery
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.autoKick:
		case <-t.C:
		}
		r.autoAllowPending(ctx)
	}
}

// PermissionModeBody is a permission mode.
type PermissionModeBody struct {
	Mode string `json:"mode" enum:"ask,accept_edits,auto" doc:"ask: every call the agent is held on waits for a person. auto: every such call is allowed at once, recorded as allowed by Auto mode."`
}

// SetPermissionModeBody is the request body of the mode routes.
type SetPermissionModeBody = PermissionModeBody

// SessionPermissionModeInput is the request of PUT .../conversations/{conversationID}/permission-mode.
type SessionPermissionModeInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	Body      SetPermissionModeBody
}

// ConversationPermissionModeOutput is the response of PUT .../conversations/{conversationID}/permission-mode.
type ConversationPermissionModeOutput struct {
	Body struct {
		Mode           string `json:"mode" enum:"ask,accept_edits,auto" doc:"The mode now."`
		PreviousMode   string `json:"previous_mode" enum:"ask,accept_edits,auto" doc:"The mode before this call; equal to mode for a repeat, which writes no audit row."`
		AllowedPending int    `json:"allowed_pending" doc:"How many permission prompts the conversation was holding that this call allowed (only when it turned Auto on and the conversation's harness runs on this server). A prompt answered meanwhile is not counted."`
	}
}

// SetSessionPermissionMode is PUT /api/v1/projects/{projectID}/conversations/{conversationID}/permission-mode.
// The route's own permission is PermissionPrompts: Answer, all that going
// back to Ask needs (the safe direction, and a person who may answer prompts
// may always go back to being asked); turning Auto or Auto-accept edits ON also
// needs PermissionRules: Create, checked here, as Always allow needs both. A
// project token holds neither. The change and
// its audit row (kind permission_mode) are one statement. Prompts the
// session already holds are allowed at once when it runs on this
// server; a run on another server allows them within one sweep, and a
// session with no harness takes the mode at its next launch.
func (a *SessionAPI) SetSessionPermissionMode(ctx context.Context, in *SessionPermissionModeInput) (*ConversationPermissionModeOutput, error) {
	defer a.wakeStream(in.SessionID)
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	mode := in.Body.Mode
	if !validPermissionMode(mode) {
		return nil, huma.Error422UnprocessableEntity("mode must be ask, accept_edits or auto")
	}
	if mode != PermissionModeAsk && !a.mayHold(ctx, by, row.ProjectID, rulesCreatePermission) {
		return nil, huma.Error403Forbidden("you do not have " + rulesCreatePermission.String() + ", which turning Auto or Auto-accept edits on needs as well as " + promptAnswerPermission.String())
	}
	// Turning Auto or Auto-accept edits on stays with the person who started
	// the session or a Project Manager (IMM-2606): it answers prompts for
	// everyone in it. Going back to Ask is any participant's.
	if mode != PermissionModeAsk {
		if err := a.requireStarter(ctx, row); err != nil {
			return nil, err
		}
	}
	auditID, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint audit id", err)
	}
	set, err := a.q.SetSessionPermissionMode(ctx, sqlc.SetSessionPermissionModeParams{
		SessionID: row.ID, Mode: mode, SetBy: by, Actor: by, AuditID: auditID, ProjectID: row.ProjectID,
		Subject: "conversation " + uuidString(row.ID), // stored audit subject text: kept as written
	})
	if err != nil {
		return nil, a.internal(ctx, "set session permission mode", err)
	}
	a.log.Info("session permission mode set",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("from", set.PreviousMode), zap.String("to", set.Mode), zap.String("by", by))
	out := &ConversationPermissionModeOutput{}
	out.Body.Mode, out.Body.PreviousMode = set.Mode, set.PreviousMode
	if r := a.runner.activeSession(uuidString(row.ID)); r != nil && set.Mode != PermissionModeAsk {
		out.Body.AllowedPending = r.autoAllowPending(ctx)
	}
	return out, nil
}

// ProjectPermissionModeInput names a project.
type ProjectPermissionModeInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// SetProjectPermissionModeInput is the request of PUT .../permission-mode on a project.
type SetProjectPermissionModeInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      SetPermissionModeBody
}

// The tiers a default permission mode can come from (IMM-2928), nearest first.
const (
	PermissionDefaultProject      = "project"
	PermissionDefaultOrganization = "organization"
	PermissionDefaultInstall      = "install"
	// PermissionDefaultBuiltin is no tier at all: nothing set a default, so
	// a new session asks.
	PermissionDefaultBuiltin = "default"
)

// resolvePermissionDefault is the mode a new session starts in and the tier
// it came from: the nearest tier that has a value (project, then
// organization, then install), else ask. NULL means inherit at every tier. A
// stored value that is not a mode is treated as unset, the safe side: it
// cannot happen through the API and the tables' CHECKs refuse it.
func resolvePermissionDefault(project, organization, install pgtype.Text) (mode, source string) {
	for _, t := range []struct {
		v      pgtype.Text
		source string
	}{
		{project, PermissionDefaultProject},
		{organization, PermissionDefaultOrganization},
		{install, PermissionDefaultInstall},
	} {
		if t.v.Valid && validPermissionMode(t.v.String) {
			return t.v.String, t.source
		}
	}
	return PermissionModeAsk, PermissionDefaultBuiltin
}

// permissionModeSetBy is the set_by of a session row that copied a default.
func permissionModeSetBy(source string) string { return source + " default" }

// permissionModeCappedSuffix ends the set_by of a session whose default was
// capped to ask because its creator may not hold it. It is in set_by, not a
// column: set_by already says why a row has the mode it has, a column would
// need a migration for one flag, and any later change of the mode rewrites
// set_by, which clears the flag exactly when it stops being true.
const permissionModeCappedSuffix = " (capped: needs permission)"

// inheritDefaultPermissionMode starts a new session in the effective default
// (IMM-2928: project, then organization, then install, else ask). It is
// called once, at create, and never again: resume and relaunch do not read
// the defaults (a relaunch puts the session back in Ask, IMM-2591), and a
// dispatched child copies its parent's mode instead of reading them. A
// failure leaves the session in Ask, the safe side.
func (a *SessionAPI) inheritDefaultPermissionMode(ctx context.Context, session, project pgtype.UUID, by string) {
	d, err := a.q.GetPermissionModeDefaults(ctx, project)
	if err != nil {
		a.log.Warn("session: read the default permission mode failed; it starts in Ask mode", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return
	}
	mode, source := resolvePermissionDefault(d.ProjectMode, d.OrganizationMode, d.InstallMode)
	if mode == PermissionModeAsk {
		return // no row means ask
	}
	setBy := permissionModeSetBy(source)
	// The owner's rule (2026-12-01): a default never gives a creator a mode
	// they could not choose themselves. Anything but ask needs the right
	// turning it on later needs, so a creator without it starts in ask, in a
	// row that says why (set_by), since no row would read as "the default was
	// ask".
	if !a.mayHold(ctx, by, project, rulesCreatePermission) {
		mode, setBy = PermissionModeAsk, setBy+permissionModeCappedSuffix
	}
	if err := a.q.InheritPermissionMode(ctx, sqlc.InheritPermissionModeParams{SessionID: session, Mode: mode, SetBy: setBy}); err != nil {
		a.log.Warn("session: copy the default permission mode failed; it starts in Ask mode", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	}
}

// startPermissionMode starts a new session in the mode its create request
// named (IMM-2928), audited as a later change is: set_by is by and the
// audit row's actor is actor (the same but for a workflow step, IMM-3235).
// Ask is no row, so it is only the absence of a default copy. A failure leaves the session in Ask.
func (a *SessionAPI) startPermissionMode(ctx context.Context, session, project pgtype.UUID, actor, by, mode string) {
	if mode == PermissionModeAsk {
		return
	}
	auditID, err := newUUID()
	if err == nil {
		_, err = a.q.SetSessionPermissionMode(ctx, sqlc.SetSessionPermissionModeParams{
			SessionID: session, Mode: mode, SetBy: by, Actor: actor, AuditID: auditID, ProjectID: project,
			Subject: "conversation " + uuidString(session),
		})
	}
	if err != nil {
		a.log.Warn("session: set the requested permission mode failed; it starts in Ask mode", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	}
}

// permissionModeWorkflowRun is the set_by of a step session's mode when its
// run chose one (IMM-3235), as a dispatched child's reads dispatch. The audit
// row's actor is the run's starter (started_by), as is the session's own
// created_by.
const permissionModeWorkflowRun = "workflow run"

// stepPermissionMode starts a workflow step session in its run's mode
// (IMM-3235): "" (the run chose none) is the effective default, exactly as
// before, and anything else is runPermissionMode.
func (a *SessionAPI) stepPermissionMode(ctx context.Context, session, project pgtype.UUID, by, mode string) {
	if mode == "" {
		a.inheritDefaultPermissionMode(ctx, session, project, by)
		return
	}
	a.runPermissionMode(ctx, session, project, by, mode)
}

// runPermissionMode starts a workflow step session in the mode its run chose
// (IMM-3235), through startPermissionMode, so it is audited as a create naming
// a mode is, set by permissionModeWorkflowRun with by (the starter) as the
// audit actor. The start route checked the starter's right; it is checked
// again here, per step, because a run can outlive it. A starter who no longer holds PermissionRules: Create gets ask,
// in a row whose set_by says it was capped, as inheritDefaultPermissionMode
// caps a default: the step runs in Ask and the run does not fail.
func (a *SessionAPI) runPermissionMode(ctx context.Context, session, project pgtype.UUID, by, mode string) {
	if !validPermissionMode(mode) {
		return // a stored mode the CHECK should have refused: Ask, the safe side
	}
	if mode != PermissionModeAsk && !a.mayHold(ctx, by, project, rulesCreatePermission) {
		if err := a.q.InheritPermissionMode(ctx, sqlc.InheritPermissionModeParams{SessionID: session, Mode: PermissionModeAsk, SetBy: permissionModeWorkflowRun + permissionModeCappedSuffix}); err != nil {
			a.log.Warn("workflow step: record the capped permission mode failed; it starts in Ask mode", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		}
		return
	}
	a.startPermissionMode(ctx, session, project, by, permissionModeWorkflowRun, mode)
}

// PermissionDefaultBody is a default permission mode with where it comes
// from, as the project, organization and install routes show it.
type PermissionDefaultBody struct {
	// Mode is what a new session started here gets.
	Mode string `json:"mode" enum:"ask,accept_edits,auto" doc:"The mode a new session starts in here: the nearest tier that is set (project, organization, install), else ask."`
	// OwnMode is this tier's own setting; null is inherit.
	OwnMode         *string `json:"own_mode" required:"false" nullable:"true" doc:"This tier's own default: ask, accept_edits or auto. Null means unset: it inherits."`
	Source          string  `json:"source" enum:"project,organization,install,default" doc:"The tier mode comes from; default is none (the built-in ask)."`
	InheritedMode   string  `json:"inherited_mode" enum:"ask,accept_edits,auto" doc:"What mode would be if this tier were unset, for a label such as Inherit (auto from organization)."`
	InheritedSource string  `json:"inherited_source" enum:"organization,install,default" doc:"The tier inherited_mode comes from."`
}

func permissionDefaultBody(own pgtype.Text, project, organization, install pgtype.Text, tier string) PermissionDefaultBody {
	b := PermissionDefaultBody{}
	if own.Valid {
		m := own.String
		b.OwnMode = &m
	}
	switch tier {
	case PermissionDefaultProject:
		b.Mode, b.Source = resolvePermissionDefault(project, organization, install)
		b.InheritedMode, b.InheritedSource = resolvePermissionDefault(pgtype.Text{}, organization, install)
	case PermissionDefaultOrganization:
		b.Mode, b.Source = resolvePermissionDefault(pgtype.Text{}, organization, install)
		b.InheritedMode, b.InheritedSource = resolvePermissionDefault(pgtype.Text{}, pgtype.Text{}, install)
	default:
		b.Mode, b.Source = resolvePermissionDefault(pgtype.Text{}, pgtype.Text{}, install)
		b.InheritedMode, b.InheritedSource = PermissionModeAsk, PermissionDefaultBuiltin
	}
	return b
}

// ProjectPermissionModeOutput is the response of the project's mode routes.
type ProjectPermissionModeOutput struct {
	Body struct {
		PermissionDefaultBody
		PreviousMode string `json:"previous_mode,omitempty" required:"false" enum:"ask,accept_edits,auto,inherit" doc:"On a write: the project's own default before it (inherit when it had none)."`
	}
}

func (a *SessionAPI) projectPermissionModeOutput(ctx context.Context, project pgtype.UUID) (*ProjectPermissionModeOutput, error) {
	d, err := a.q.GetPermissionModeDefaults(ctx, project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.ruleStoreError(ctx, "read project permission mode", err)
	}
	out := &ProjectPermissionModeOutput{}
	out.Body.PermissionDefaultBody = permissionDefaultBody(d.ProjectMode, d.ProjectMode, d.OrganizationMode, d.InstallMode, PermissionDefaultProject)
	return out, nil
}

// GetProjectPermissionMode is GET /api/v1/projects/{projectID}/permission-mode.
func (a *SessionAPI) GetProjectPermissionMode(ctx context.Context, in *ProjectPermissionModeInput) (*ProjectPermissionModeOutput, error) {
	id, err := a.ruleProject(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.projectPermissionModeOutput(ctx, id)
}

// SetProjectPermissionMode is PUT /api/v1/projects/{projectID}/permission-mode:
// the mode a new session of the project starts in (a copy: existing
// sessions keep theirs). It needs PermissionRules: Create, plus
// PermissionPrompts: Answer to make Auto the default. A project may choose a
// mode more permissive than its organization's: the right it needs is the
// one a session's starter needs to turn Auto on in that project, so it
// grants nothing a Project Manager did not have (IMM-2928).
func (a *SessionAPI) SetProjectPermissionMode(ctx context.Context, in *SetProjectPermissionModeInput) (*ProjectPermissionModeOutput, error) {
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	project, err := a.ruleProject(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	mode := in.Body.Mode
	if !validPermissionMode(mode) {
		return nil, huma.Error422UnprocessableEntity("mode must be ask, accept_edits or auto")
	}
	// Ask is the safe direction (including as an override of an inherited
	// auto), so it needs only what the route does; anything else also needs
	// the right to store an always-allow rule.
	if mode != PermissionModeAsk && !a.mayHold(ctx, by, project, rulesCreatePermission) {
		return nil, huma.Error403Forbidden("you do not have " + rulesCreatePermission.String() + ", which making Auto or Auto-accept edits the default needs as well as " + promptAnswerPermission.String())
	}
	auditID, err := newUUID()
	if err != nil {
		return nil, a.ruleStoreError(ctx, "mint audit id", err)
	}
	set, err := a.q.SetProjectPermissionMode(ctx, sqlc.SetProjectPermissionModeParams{
		ProjectID: project, Mode: mode, SetBy: by, AuditID: auditID,
	})
	if err != nil {
		return nil, a.ruleStoreError(ctx, "set project permission mode", err)
	}
	prev := set.PreviousMode
	if set.Inserted {
		prev = "inherit"
	}
	a.log.Info("project permission mode set",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)),
		zap.String("from", prev), zap.String("to", set.Mode), zap.String("by", by))
	out, err := a.projectPermissionModeOutput(ctx, project)
	if err != nil {
		return nil, err
	}
	out.Body.PreviousMode = prev
	return out, nil
}

// ClearProjectPermissionMode is DELETE /api/v1/projects/{projectID}/permission-mode:
// back to inherit. It needs what setting a mode needs, because inheriting can
// land on auto.
func (a *SessionAPI) ClearProjectPermissionMode(ctx context.Context, in *ProjectPermissionModeInput) (*ProjectPermissionModeOutput, error) {
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	project, err := a.ruleProject(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	if !a.mayHold(ctx, by, project, rulesCreatePermission) {
		return nil, huma.Error403Forbidden("you do not have " + rulesCreatePermission.String() + ", which clearing a project's default permission mode needs as well as " + promptAnswerPermission.String())
	}
	auditID, err := newUUID()
	if err != nil {
		return nil, a.ruleStoreError(ctx, "mint audit id", err)
	}
	prev := "inherit"
	cleared, err := a.q.DeleteProjectPermissionMode(ctx, sqlc.DeleteProjectPermissionModeParams{ProjectID: project, SetBy: by, AuditID: auditID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Already unset: nothing changed, nothing audited.
	case err != nil:
		return nil, a.ruleStoreError(ctx, "clear project permission mode", err)
	default:
		prev = cleared
		a.log.Info("project permission mode cleared",
			zap.String("scope", logging.ScopeAPI),
			zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("project", uuidString(project)), zap.String("from", cleared), zap.String("by", by))
	}
	out, err := a.projectPermissionModeOutput(ctx, project)
	if err != nil {
		return nil, err
	}
	out.Body.PreviousMode = prev
	return out, nil
}

// storedPermissionMode is a session's stored mode for a read of it: Ask
// when none was set.
func (a *SessionAPI) storedPermissionMode(ctx context.Context, id pgtype.UUID) (string, error) {
	row, err := a.q.GetSessionPermissionMode(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return PermissionModeAsk, nil
	case err != nil:
		return "", err
	}
	return normalPermissionMode(row.Mode), nil
}

// storedPermissionModeCapped is storedPermissionMode and whether the session
// started in ask because its default was capped (IMM-2928).
func (a *SessionAPI) storedPermissionModeCapped(ctx context.Context, id pgtype.UUID) (string, bool, error) {
	row, err := a.q.GetSessionPermissionMode(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return PermissionModeAsk, false, nil
	case err != nil:
		return "", false, err
	}
	return normalPermissionMode(row.Mode), strings.HasSuffix(row.SetBy, permissionModeCappedSuffix), nil
}
