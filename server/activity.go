package server

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/state"
)

// The Activity listing (IMM-2153): GET /api/v1/activity, the sessions
// of the projects the caller reads sessions in, as session rows, for
// the Activity dashboard (epic IMM-2152). Since IMM-2251 the route is
// Authenticated and the rows are filtered in SQL by permission, not by
// membership: a project counts when the caller holds AgentConversations:
// Read in it (activityReadable). A project token never passes.
//
// A row is the stored session plus what the live view adds while the
// session is in flight on this server: whether a person is being
// waited for (waiting), whether the harness has gone quiet (lost), the
// waiting command, and the sub-agents. A session in flight on another
// server, or not in flight at all, has no live view, so it is never
// waiting or lost and lists no sub-agents.

// The derived session states of an Activity row (ActivitySession.State),
// beyond the session statuses it shares.
const (
	// ActivityWaiting: a permission prompt or a question is open and
	// unanswered, somewhere in the session's agent tree.
	ActivityWaiting = "waiting"
	// ActivityLost: nothing has arrived from the harness for longer than
	// the liveness timeout (the live view's lost, "not responding").
	ActivityLost = "lost"
	// ActivityStopping: a stop of the in-flight run has been accepted (a
	// person's, the run cap, a lost or superseded harness) and the final
	// status is not written yet (IMM-2263). An shutdown between turns never
	// shows it. Lost outranks it; it outranks waiting.
	ActivityStopping = "stopping"
	// ActivityStarting: the session's turn is in flight (status running) but
	// its harness has not said Hello yet: the pod is being scheduled, the
	// image pulled or the harness started (IMM-2722). Lost and stopping
	// outrank it. A launch whose harness never connects ends the session
	// failed (no_hello), so Starting is never a final state.
	ActivityStarting = "starting"
	// ActivityDone is a sub-agent that finished cleanly (STOPPED).
	ActivityDone = "done"
)

// activityLiveStatuses is the default status filter: the sessions
// that are still live. waiting and lost are not statuses; a waiting or
// lost session is running or idle. queued (IMM-2413) is a running
// session whose next turn waits for a slot of its provider.
var activityLiveStatuses = []string{SessionRunning, SessionQueued, SessionIdle}

// maxActivityDetail bounds ActivitySession.Detail, in characters.
const maxActivityDetail = 500

// activityRead is the permission a session's project must grant the caller
// for the session to be listed.
var activityRead = Permission{Resource: AgentConversations, Verb: Read}

// ActivityAccess is what the Activity listing reads to find the projects a
// caller may read sessions in: the caller's role bindings and the
// authorizer that says what a binding grants.
type ActivityAccess struct {
	Authorizer Authorizer
	Roles      RoleReader
}

// WithActivityAccess sets how the Activity listing finds the caller's
// readable projects. Without it the listing is empty for everyone (it
// fails closed).
func (a *SessionAPI) WithActivityAccess(x ActivityAccess) *SessionAPI {
	a.activity = x
	return a
}

// activityReadable is the set of projects sub reads sessions in:
// all, when a global binding grants it, else the organizations and the
// projects whose own binding grants it. It starts from sub's bindings and
// asks the authorizer for each distinct domain, so the answer is by
// permission and a binding whose role lacks it (Provider Manager) adds
// nothing. A domain the authorizer errors on, or that names no valid id,
// adds nothing.
func (a *SessionAPI) activityReadable(ctx context.Context, sub string) (all bool, orgs, projects []pgtype.UUID, err error) {
	if a.activity.Authorizer == nil || a.activity.Roles == nil {
		return false, nil, nil, nil
	}
	bindings, err := a.activity.Roles.RoleBindingsOf(sub)
	if err != nil {
		return false, nil, nil, err
	}
	seen := map[string]bool{}
	for _, b := range bindings {
		if seen[b.Domain] {
			continue
		}
		seen[b.Domain] = true
		var (
			scope db.Scope
			id    pgtype.UUID
		)
		switch {
		case b.Domain == db.Global:
		case db.IsOrganizationDomain(b.Domain):
			scope = db.Scope{Organization: b.Domain}
			id, err = parseUUID(strings.TrimPrefix(b.Domain, "org:"))
		default:
			scope = db.Scope{Project: b.Domain}
			id, err = parseUUID(b.Domain)
		}
		if err != nil {
			continue
		}
		ok, err := a.activity.Authorizer.Authorize(sub, scope, string(activityRead.Resource), string(activityRead.Verb))
		if err != nil {
			a.log.Warn("activity rbac check failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("domain", b.Domain), zap.Error(err))
			continue
		}
		if !ok {
			continue
		}
		switch {
		case b.Domain == db.Global:
			return true, nil, nil, nil
		case db.IsOrganizationDomain(b.Domain):
			orgs = append(orgs, id)
		default:
			projects = append(projects, id)
		}
	}
	return false, orgs, projects, nil
}

// Activity is GET /api/v1/activity.
//
// An organization token (IMM-2841) lists the sessions of its own
// organization's projects: the guard has checked that it holds
// AgentConversations: Read, so no binding lookup is made for it, and the
// readable set is its organization alone, whatever organization_id asks for.
func (a *SessionAPI) Activity(ctx context.Context, in *ListActivityInput) (*ListActivityOutput, error) {
	var (
		viewer   string
		all      bool
		orgs     []pgtype.UUID
		projects []pgtype.UUID
	)
	if t, ok := TokenFromContext(ctx); ok {
		id, err := parseUUID(t.OrganizationID)
		if t.Scope != db.TokenScopeOrganization || err != nil {
			return nil, huma.Error403Forbidden(tokenArticle(t) + " does not have " + activityRead.String() + " here")
		}
		viewer, orgs = t.Actor(), []pgtype.UUID{id}
	} else {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, huma.Error401Unauthorized("not signed in")
		}
		var err error
		viewer = s.UserID
		if all, orgs, projects, err = a.activityReadable(ctx, s.UserID); err != nil {
			return nil, a.internal(ctx, "read activity access", err)
		}
	}
	params := sqlc.ListActivityParams{Statuses: activityLiveStatuses, Viewer: viewer, RowLimit: in.Limit, RowOffset: in.Offset,
		AllProjects: all, ReadableOrganizationIds: orgs, ReadableProjectIds: projects, Mine: in.Mine}
	if orgs == nil {
		params.ReadableOrganizationIds = []pgtype.UUID{}
	}
	if projects == nil {
		params.ReadableProjectIds = []pgtype.UUID{}
	}
	if len(in.Status) > 0 {
		params.Statuses = in.Status
	}
	if in.OrganizationID != "" {
		id, err := parseUUID(in.OrganizationID)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("organization_id must be a uuid")
		}
		params.OrganizationID = id
	}
	if in.ProjectID != "" {
		id, err := parseUUID(in.ProjectID)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("project_id must be a uuid")
		}
		params.ProjectID = id
	}
	if in.SessionID != "" {
		id, err := parseUUID(in.SessionID)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("session_id must be a uuid")
		}
		params.SessionID = id
	}
	if in.Model != "" {
		params.Model = pgtype.Text{String: in.Model, Valid: true}
	}
	if !in.UpdatedSince.IsZero() {
		params.UpdatedSince = pgtype.Timestamptz{Time: in.UpdatedSince, Valid: true}
	}
	if in.Dismissed != "" {
		params.Dismissed = pgtype.Bool{Bool: in.Dismissed == "true", Valid: true}
	}
	rows, err := a.listActivity(ctx, params)
	if err != nil {
		return nil, a.internal(ctx, "list activity", err)
	}
	out := &ListActivityOutput{}
	if in.Counts {
		if out.Body.Counts, err = a.activityStateCounts(ctx, params); err != nil {
			return nil, a.internal(ctx, "count activity by state", err)
		}
	}
	out.Body.Sessions = make([]ActivitySession, 0, len(rows))
	ids := make([]pgtype.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
		out.Body.Sessions = append(out.Body.Sessions, activitySessionFrom(r, a.runner.activeSession(uuidString(r.ID))))
	}
	// The parent links (IMM-2652) are read for this page's rows only, and
	// only when the page has rows, so a listing with no sessions costs
	// nothing more. A child then follows its parent on the page.
	if len(ids) > 0 {
		// The branch (IMM-2952), for this page's rows only, which the caller
		// may already read.
		branches, err := a.branchesOf(ctx, ids)
		if err != nil {
			return nil, err
		}
		for i := range out.Body.Sessions {
			out.Body.Sessions[i].Branch = branches[out.Body.Sessions[i].ID]
		}
		prs, err := a.pullRequestsOf(ctx, ids)
		if err != nil {
			return nil, err
		}
		for i := range out.Body.Sessions {
			out.Body.Sessions[i].PullRequest = prs[out.Body.Sessions[i].ID]
		}
		runs, err := a.workflowRunsOf(ctx, ids)
		if err != nil {
			return nil, err
		}
		for i := range out.Body.Sessions {
			out.Body.Sessions[i].WorkflowRun = runs[out.Body.Sessions[i].ID]
		}
		links, err := a.q.ListSessionParentLinks(ctx, ids)
		if err != nil {
			return nil, a.internal(ctx, "list session parent links", err)
		}
		out.Body.Sessions = nestActivityChildren(out.Body.Sessions, links)
	}
	return out, nil
}

// activityStateCounts is the counts of an Activity request (IMM-2947): the
// listing's readable set and filters with the status, session and page left
// off. The stored statuses are counted in SQL, so the numbers cover every page
// and every ended session; the states only the live view knows (lost, stopping,
// waiting, attention) are derived for the live sessions in flight on this
// server, by the rules ActivityCounts uses.
func (a *SessionAPI) activityStateCounts(ctx context.Context, p sqlc.ListActivityParams) (*ActivityStateCounts, error) {
	rows, err := a.q.CountActivityByStatus(ctx, sqlc.CountActivityByStatusParams{
		Viewer: p.Viewer, AllProjects: p.AllProjects, ReadableOrganizationIds: p.ReadableOrganizationIds, ReadableProjectIds: p.ReadableProjectIds,
		OrganizationID: p.OrganizationID, ProjectID: p.ProjectID, Model: p.Model, UpdatedSince: p.UpdatedSince, Mine: p.Mine, Dismissed: p.Dismissed,
	})
	if err != nil {
		return nil, err
	}
	c := &ActivityStateCounts{}
	for _, r := range rows {
		n := int(r.Total)
		switch r.Status {
		case SessionRunning:
			c.Running = n
		case SessionQueued:
			c.Queued = n
		case SessionIdle:
			c.Idle = n
		case SessionFailed:
			c.Failed = n
		case SessionInterrupted:
			c.Interrupted = n
		case SessionStopped:
			c.Stopped = n
		}
	}
	live, err := a.q.ListLiveActivityIDs(ctx, sqlc.ListLiveActivityIDsParams{
		Viewer: p.Viewer, AllProjects: p.AllProjects, ReadableOrganizationIds: p.ReadableOrganizationIds, ReadableProjectIds: p.ReadableProjectIds,
		OrganizationID: p.OrganizationID, ProjectID: p.ProjectID, Model: p.Model, UpdatedSince: p.UpdatedSince, Mine: p.Mine, Dismissed: p.Dismissed,
	})
	if err != nil {
		return nil, err
	}
	for _, id := range live {
		run := a.runner.activeSession(uuidString(id))
		if run == nil {
			continue
		}
		d := activityDerive(run)
		if d.lost {
			c.Lost++
		}
		if d.stopping {
			c.Stopping++
		}
		if d.waiting {
			c.Waiting++
		}
		if d.attention {
			c.Attention++
		}
	}
	return c, nil
}

// nestActivityChildren sets the parent link on each session that has one and
// moves a child to follow its parent when the parent is on the same page
// (IMM-2652), after the children listed before it, each parent's children in
// the order they came. A child whose parent is not on the page (it is on
// another page, or in a status the filter leaves out) keeps its place. The
// rows are the caller's to read already: a child is in its parent's project,
// so a caller who cannot read the project gets neither.
func nestActivityChildren(sessions []ActivitySession, links []sqlc.ListSessionParentLinksRow) []ActivitySession {
	if len(links) == 0 {
		return sessions
	}
	byID := make(map[string]sqlc.ListSessionParentLinksRow, len(links))
	for _, l := range links {
		byID[uuidString(l.ID)] = l
	}
	onPage := make(map[string]bool, len(sessions))
	for _, s := range sessions {
		onPage[s.ID] = true
	}
	kids := map[string][]ActivitySession{}
	var roots []ActivitySession
	for i := range sessions {
		s := sessions[i]
		if l, ok := byID[s.ID]; ok {
			parent := uuidString(l.ParentSessionID)
			s.ParentConversationID, s.ParentSessionID, s.Depth = &parent, &parent, int(l.Depth)
			if l.ParentToolCallID.Valid {
				tc := l.ParentToolCallID.String
				s.ParentToolCallID = &tc
			}
			if onPage[parent] {
				kids[parent] = append(kids[parent], s)
				continue
			}
		}
		roots = append(roots, s)
	}
	out := make([]ActivitySession, 0, len(sessions))
	var add func(s ActivitySession)
	add = func(s ActivitySession) {
		out = append(out, s)
		for _, c := range kids[s.ID] {
			add(c)
		}
	}
	for _, s := range roots {
		add(s)
	}
	return out
}

// listActivity reads the rows. Two status sets go through queries with the
// statuses as constants, so the cached statement's generic plan still reads
// the status index (IMM-2495): the open sessions (running, queued and idle,
// in any order: the default, and the Sessions dashboard's four states,
// IMM-2505) through ListOpenActivity, and running and queued alone through
// ListRunningActivity. Any other set goes through ListActivity, and so does
// any request with a dismissed filter (IMM-2618), which the two fixed
// variants do not take.
func (a *SessionAPI) listActivity(ctx context.Context, p sqlc.ListActivityParams) ([]sqlc.ListActivityRow, error) {
	switch {
	case !p.Dismissed.Valid && isStatusSet(p.Statuses, SessionRunning, SessionQueued, SessionIdle):
		rows, err := a.q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{
			Viewer: p.Viewer, AllProjects: p.AllProjects, ReadableOrganizationIds: p.ReadableOrganizationIds, ReadableProjectIds: p.ReadableProjectIds,
			OrganizationID: p.OrganizationID, ProjectID: p.ProjectID, SessionID: p.SessionID, Model: p.Model, Mine: p.Mine,
			UpdatedSince: p.UpdatedSince, RowOffset: p.RowOffset, RowLimit: p.RowLimit,
		})
		if err != nil {
			return nil, err
		}
		out := make([]sqlc.ListActivityRow, len(rows))
		for i, r := range rows {
			out[i] = sqlc.ListActivityRow(r)
		}
		return out, nil
	case !p.Dismissed.Valid && isStatusSet(p.Statuses, SessionRunning, SessionQueued):
		rows, err := a.q.ListRunningActivity(ctx, sqlc.ListRunningActivityParams{
			Viewer: p.Viewer, AllProjects: p.AllProjects, ReadableOrganizationIds: p.ReadableOrganizationIds, ReadableProjectIds: p.ReadableProjectIds,
			OrganizationID: p.OrganizationID, ProjectID: p.ProjectID, SessionID: p.SessionID, Model: p.Model, Mine: p.Mine,
			UpdatedSince: p.UpdatedSince, RowOffset: p.RowOffset, RowLimit: p.RowLimit,
		})
		if err != nil {
			return nil, err
		}
		out := make([]sqlc.ListActivityRow, len(rows))
		for i, r := range rows {
			out[i] = sqlc.ListActivityRow(r)
		}
		return out, nil
	}
	return a.q.ListActivity(ctx, p)
}

// isStatusSet reports whether statuses is exactly want, in any order and
// without repeats or extras.
func isStatusSet(statuses []string, want ...string) bool {
	if len(statuses) != len(want) {
		return false
	}
	for _, w := range want {
		if !slices.Contains(statuses, w) {
			return false
		}
	}
	return true
}

// ActivityCountsWindow is the default updated_since of the counts: failed,
// interrupted and stopped sessions are counted from this long before now.
const ActivityCountsWindow = 24 * time.Hour

// ActivityCounts is GET /api/v1/activity/counts (IMM-2252, design 2.7): for
// each organization in which the caller cannot read sessions
// everywhere, how many sessions are in each state, and nothing else. The
// counted set is the complement of what Activity lists (the same
// activityReadable, so the two cannot overlap or leave a gap): an
// organization the caller reads in full is left out, and in one it reads
// only some projects of, those projects are left out of its counts. The
// route's permission is ActivityCounts: Read, held globally by the Admin
// only; the handler adds no check of its own.
func (a *SessionAPI) ActivityCounts(ctx context.Context, in *ActivityCountsInput) (*ActivityCountsOutput, error) {
	var (
		all            bool
		orgs, projects []pgtype.UUID
		err            error
	)
	if t, isToken := TokenFromContext(ctx); isToken {
		// An install token (IMM-2841) holds ActivityCounts: Read and reads
		// no session content, so it reads no organization in full: the
		// counts cover every organization, exactly as for the Admin. Any
		// other scope is refused by the guard, so only this one gets here.
		if t.Scope != db.TokenScopeInstall {
			return nil, huma.Error403Forbidden(tokenArticle(t) + " does not have " + (Permission{Resource: ActivityCounts, Verb: Read}).String() + " here")
		}
	} else {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, huma.Error401Unauthorized("not signed in")
		}
		if all, orgs, projects, err = a.activityReadable(ctx, s.UserID); err != nil {
			return nil, a.internal(ctx, "read activity access", err)
		}
	}
	if orgs == nil {
		orgs = []pgtype.UUID{}
	}
	if projects == nil {
		projects = []pgtype.UUID{}
	}
	var only pgtype.UUID
	if in.OrganizationID != "" {
		only, err = parseUUID(in.OrganizationID)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("organization_id must be a uuid")
		}
	}
	asOf := a.runner.now()
	since := asOf.Add(-ActivityCountsWindow)
	if !in.UpdatedSince.IsZero() {
		since = in.UpdatedSince
	}
	rows, err := a.q.CountActivityByOrganization(ctx, sqlc.CountActivityByOrganizationParams{
		AllProjects: all, ReadableOrganizationIds: orgs, ReadableProjectIds: projects,
		OrganizationID: only, UpdatedSince: pgtype.Timestamptz{Time: since, Valid: true},
	})
	if err != nil {
		return nil, a.internal(ctx, "count activity", err)
	}
	out := &ActivityCountsOutput{}
	out.Body.AsOf = asOf
	out.Body.Organizations = make([]ActivityOrganizationCounts, 0, len(rows))
	index := map[pgtype.UUID]int{}
	for _, r := range rows {
		i, seen := index[r.OrganizationID]
		if !seen {
			i = len(out.Body.Organizations)
			index[r.OrganizationID] = i
			out.Body.Organizations = append(out.Body.Organizations, ActivityOrganizationCounts{
				ID: uuidString(r.OrganizationID), Slug: r.OrganizationSlug, Name: r.OrganizationName})
		}
		c := &out.Body.Organizations[i].Counts
		switch r.Status.String {
		case SessionRunning:
			c.Running = int(r.Total)
		case SessionQueued:
			c.Queued = int(r.Total)
		case SessionIdle:
			c.Idle = int(r.Total)
		case SessionFailed:
			c.Failed = int(r.Total)
		case SessionInterrupted:
			c.Interrupted = int(r.Total)
		case SessionStopped:
			c.Stopped = int(r.Total)
		}
	}
	// The states derived from the live view, for the live sessions in
	// flight on this server (as /activity derives them). The ids stay here.
	live, err := a.q.ListLiveActivityScope(ctx, sqlc.ListLiveActivityScopeParams{
		AllProjects: all, ReadableOrganizationIds: orgs, ReadableProjectIds: projects, OrganizationID: only})
	if err != nil {
		return nil, a.internal(ctx, "list live activity", err)
	}
	for _, l := range live {
		i, ok := index[l.OrganizationID]
		if !ok {
			continue
		}
		run := a.runner.activeSession(uuidString(l.ID))
		if run == nil {
			continue
		}
		d := activityDerive(run)
		c := &out.Body.Organizations[i].Counts
		if d.lost {
			c.Lost++
		}
		if d.stopping {
			c.Stopping++
		}
		if d.waiting {
			c.Waiting++
		}
		if d.attention {
			c.Attention++
		}
	}
	return out, nil
}

// activityDerivation is the live-view states of one session in flight here.
type activityDerivation struct {
	lost, stopping, waiting, attention bool
}

// activityDerive is the lost, stopping, waiting and attention states of a
// session in flight here, by the rules activitySessionFrom applies to a
// row (lost outranks stopping, which outranks waiting; a stopping session
// waits for nobody and needs no attention). A run with no session yet has
// none of them.
func activityDerive(live *sessionRun) activityDerivation {
	live.mu.Lock()
	sess := live.session
	live.mu.Unlock()
	if sess == nil {
		return activityDerivation{}
	}
	l := activityLiveFrom(sess.View(), live.scrub)
	stopping, _ := live.stoppingNow()
	switch {
	case l.lost:
		return activityDerivation{lost: true, attention: l.attention}
	case stopping:
		return activityDerivation{stopping: true}
	}
	return activityDerivation{waiting: l.waiting, attention: l.attention}
}

// activitySessionFrom is one Activity row: row as stored, with what the
// live view adds while live (the session in flight here) is set.
func activitySessionFrom(r sqlc.ListActivityRow, live *sessionRun) ActivitySession {
	c := sessionFromRow(sqlc.Session{
		ID: r.ID, ProjectID: r.ProjectID, CreatedBy: r.CreatedBy, Title: r.Title, HarnessKind: r.HarnessKind,
		ProviderID: r.ProviderID, ProviderName: r.ProviderName, Model: r.Model, Status: r.Status,
		Summary: r.Summary, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, SingleReply: r.SingleReply,
	}, live)
	out := ActivitySession{
		ID:               c.ID,
		Organization:     ActivityRef{ID: uuidString(r.OrganizationID), Slug: r.OrganizationSlug, Name: r.OrganizationName},
		Project:          ActivityRef{ID: c.ProjectID, Slug: r.ProjectSlug, Name: r.ProjectName},
		Title:            c.Title,
		Status:           c.Status,
		State:            c.Status,
		SingleReply:      c.SingleReply,
		ProviderName:     c.ProviderName,
		Model:            c.Model,
		CreatedBy:        c.CreatedBy,
		CreatedAt:        c.CreatedAt,
		UpdatedAt:        c.UpdatedAt,
		StateSince:       c.UpdatedAt,
		SubAgents:        []ActivitySubAgent{},
		ImageName:        r.ImageName,
		Unread:           r.Unread,
		ParticipantCount: int(r.ParticipantCount),
	}
	if r.ImageID.Valid {
		id := uuidString(r.ImageID)
		out.ImageID = &id
	}
	out.LastTurnFailed, out.LastTurnError = lastTurnFailure(r.LastTurnEnded, r.LastTurnSuccess, r.LastTurnFailure, r.LastTurnError)
	if c.Status == SessionFailed && c.Summary != nil {
		out.Detail = clip(failureDetail(c.Summary.Errors))
	}
	if live == nil {
		return out
	}
	live.mu.Lock()
	sess := live.session
	live.mu.Unlock()
	starting := live.startingNow()
	if sess == nil {
		// The pod is being created: no harness has connected yet.
		if starting {
			out.State = ActivityStarting
		}
		return out
	}
	l := activityLiveFrom(sess.View(), live.scrub)
	stopping, since := live.stoppingNow()
	out.SubAgents = l.subAgents
	out.Attention = l.attention
	out.BackgroundTasks = l.backgroundTasks
	switch {
	case l.lost:
		out.Lost, out.State, out.StateSince = true, ActivityLost, l.lostSince
	case stopping:
		// Its open prompts can no longer be answered, so nothing waits.
		out.State, out.StateSince, out.Attention = ActivityStopping, since, false
		out.BackgroundTasks = nil
		for i := range l.subAgents {
			sa := &l.subAgents[i]
			if sa.State == SessionRunning || sa.State == SessionIdle || sa.State == ActivityWaiting {
				sa.State, sa.Waiting, sa.Detail, sa.StateSince = ActivityStopping, false, "", since
			}
		}
		out.SubAgents = l.subAgents
	case starting:
		out.State = ActivityStarting
	case l.waiting:
		out.Waiting, out.State, out.StateSince, out.Detail = true, ActivityWaiting, l.waitingSince, l.detail
	}
	return out
}

// activityLive is what the live view adds to an Activity row.
type activityLive struct {
	lost      bool
	lostSince time.Time
	// waiting: an unanswered permission request or question is open in a
	// root agent (one with no parent); waitingSince is when the earliest
	// was listed and detail says what it is. A sub-agent's requests are on
	// its own ActivitySubAgent, as mockup v5 shows them.
	waiting      bool
	waitingSince time.Time
	detail       string
	// attention: an unanswered request is open anywhere in the tree, a
	// sub-agent's included.
	attention bool
	subAgents []ActivitySubAgent
	// backgroundTasks are the root agents' live background tasks (IMM-2926).
	backgroundTasks []BackgroundTask
}

// activityLiveFrom derives an Activity row's live fields from v. scrub
// redacts the session's credential from every text taken from it.
func activityLiveFrom(v state.View, scrub labScrubber) activityLive {
	out := activityLive{lost: v.Lost, lostSince: v.LostSince, subAgents: []ActivitySubAgent{}}
	var walk func(ns []*state.Node)
	walk = func(ns []*state.Node) {
		for _, n := range ns {
			since, detail, open := openRequest(n, scrub)
			out.attention = out.attention || open
			if n.ParentID == "" {
				out.backgroundTasks = append(out.backgroundTasks, backgroundTasksFrom(n.BackgroundTasks, &scrub)...)
				if open && (!out.waiting || since.Before(out.waitingSince)) {
					out.waiting, out.waitingSince, out.detail = true, since, detail
				}
			} else {
				sa := ActivitySubAgent{ID: n.ID, ParentID: n.ParentID, Name: scrub.text(n.Name), Model: n.Model,
					State: subAgentState(n, open), StateSince: n.StateSince}
				if open {
					sa.Waiting, sa.Detail, sa.StateSince = true, clip(detail), since
				}
				out.subAgents = append(out.subAgents, sa)
			}
			walk(n.Children)
		}
	}
	// A lost tree lists no request (rule 6, IMM-2011), so a lost session
	// is never waiting as well: nothing can answer while it is silent.
	walk(v.Roots)
	out.detail = clip(out.detail)
	return out
}

// isStorageNote reports whether e is one of the notes the runner adds to
// a summary's errors when it could not store something (summaryJSONLocked,
// the message insert), which say nothing of why a session failed.
func isStorageNote(e string) bool {
	if strings.HasPrefix(e, "message ") && strings.Contains(e, " was accepted but could not be stored") {
		return true
	}
	n, rest, ok := strings.Cut(e, " ")
	if !ok || strings.Trim(n, "0123456789") != "" || n == "" {
		return false
	}
	return rest == "events could not be stored" || rest == "message or status writes could not be stored"
}

// lastTurnFailure is last_turn_failed and last_turn_error from a session's
// latest completed turn (IMM-2867; ended false: it has had none). The turn
// failed unless it succeeded or a person ended it: failure stopped,
// cancelled or turn_interrupted, the rule of the UI's turnOutcome. The error
// was redacted when it was stored; it is clipped here as detail is.
func lastTurnFailure(ended bool, success pgtype.Bool, failure, errText string) (bool, string) {
	if !ended || (success.Valid && success.Bool) {
		return false, ""
	}
	switch failure {
	case "stopped", "cancelled", "turn_interrupted":
		return false, ""
	}
	return true, clip(errText)
}

// failureDetail is the cause a failed session's summary errors give: the
// first that is not a storage note, else the first, else "".
func failureDetail(errs []string) string {
	for _, e := range errs {
		if !isStorageNote(e) {
			return e
		}
	}
	if len(errs) > 0 {
		return errs[0]
	}
	return ""
}

// openRequest is the earliest unanswered permission request or question
// n holds: when it was listed and what it asks, scrubbed. A request with
// an answer sent, awaiting the harness's confirmation, waits for nobody.
func openRequest(n *state.Node, scrub labScrubber) (time.Time, string, bool) {
	var (
		since  time.Time
		detail string
		found  bool
	)
	consider := func(at time.Time, d string) {
		if !found || at.Before(since) {
			since, detail, found = at, d, true
		}
	}
	for _, p := range n.PermissionRequests {
		if p.Answer == nil {
			consider(p.ListedAt, permissionDetail(p.ToolName, p.InputJSON, scrub))
		}
	}
	for _, q := range n.QuestionRequests {
		if q.Answer == nil {
			text := ""
			if len(q.Questions) > 0 {
				text = q.Questions[0].Text
			}
			consider(q.ListedAt, scrub.text(text))
		}
	}
	return since, detail, found
}

// permissionDetail is a permission request in a line, scrubbed: the
// tool, and its command when the input has one (Bash, decoded, so scrubbed
// as text), else the input JSON as sent (scrubbed as JSON, where the
// credential may appear escaped, as view() scrubs it).
func permissionDetail(tool, input string, scrub labScrubber) string {
	var in struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(input), &in); err == nil && in.Command != "" {
		return tool + ": " + scrub.text(in.Command)
	}
	input = strings.TrimSpace(input)
	if input == "" || input == "{}" {
		return tool
	}
	return tool + ": " + string(scrub.json([]byte(input)))
}

// subAgentState is a sub-agent's Activity state: waiting while it holds
// an unanswered request (open), else its live-view state in the
// dashboard's words.
func subAgentState(n *state.Node, open bool) string {
	switch n.State {
	case harnessv1.AgentState_LOST:
		return ActivityLost
	case harnessv1.AgentState_STOPPED:
		return ActivityDone
	case harnessv1.AgentState_FAILED:
		return SessionFailed
	}
	if open {
		return ActivityWaiting
	}
	if n.State == harnessv1.AgentState_IDLE {
		return SessionIdle
	}
	return SessionRunning
}

// clipMark ends a clipped detail.
const clipMark = "..."

// clip cuts s to at most maxActivityDetail characters, clipMark included.
func clip(s string) string {
	if utf8.RuneCountInString(s) <= maxActivityDetail {
		return s
	}
	r := []rune(s)
	return string(r[:maxActivityDetail-len(clipMark)]) + clipMark
}

// ActivityRef names an organization or a project of an Activity row.
type ActivityRef struct {
	ID   string `json:"id" format:"uuid"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// ActivitySession is one row of the Activity listing: a session, one
// agent run, which today is a session. It never carries a credential.
type ActivitySession struct {
	ID                   string              `json:"id" format:"uuid" doc:"The conversation's id."`
	Organization         ActivityRef         `json:"organization" doc:"The organization of the session's project."`
	Project              ActivityRef         `json:"project"`
	Title                string              `json:"title"`
	Status               string              `json:"status" enum:"running,queued,idle,failed,interrupted,stopped" doc:"The conversation's status, live while it is in flight on this server (as in the project listing)."`
	SingleReply          bool                `json:"single_reply,omitempty" required:"false" doc:"Absent unless true. A single-reply session (IMM-2222): it stops itself once its first message's turn completes, so it is listed under the default running,idle filter only while that turn runs."`
	State                string              `json:"state" enum:"running,starting,queued,waiting,stopping,idle,lost,failed,interrupted,stopped" doc:"The state the dashboard shows: lost when the harness has missed its heartbeats, else stopping while a stop of the in-flight run has been accepted and its final status is not written (a person's stop, the run cap, a lost or superseded harness; never a shutdown between turns), else starting (IMM-2722) when the turn is in flight but its harness has not said Hello yet (pod scheduling, image pull, harness start; the status stays running), else waiting when the root agent holds an unanswered permission prompt or question, else status. A sub-agent waiting does not make the session waiting (see attention)."`
	Waiting              bool                `json:"waiting" doc:"The root agent holds an unanswered permission prompt or question. A sub-agent's are on its sub_agents row. Only a conversation in flight on this server can be waiting; never while lost, when nothing can answer it."`
	Attention            bool                `json:"attention" doc:"An unanswered permission prompt or question is open anywhere in the agent tree, the root agent or any sub-agent: what a Waiting filter should look for. Never while lost."`
	Lost                 bool                `json:"lost" doc:"Not responding: nothing has arrived from the harness for longer than the liveness timeout (the live view's lost). Only a conversation in flight on this server can be lost."`
	ParticipantCount     int                 `json:"participant_count,omitempty" required:"false" doc:"IMM-2713. Absent when 0. The people in the session, its starter included: the participants in state invited or joined, so a pending invitation counts and one who left does not. A session a project token started has no owner row, so the token counts as its starter. More than one means the session is shared, which the lists mark with the participants glyph."`
	Unread               bool                `json:"unread,omitempty" required:"false" doc:"Absent unless true (IMM-2505). The caller's own read marker (PUT .../conversations/{id}/read) is behind a message, a completed turn, a permission request, a question or a provider error the agent stored, so there is something here the caller has not seen. A conversation the caller never marked is unread when it has any such event. Private to the caller: another person's marker never changes it. With state idle it is the Sessions dashboard's idle-with-unread state."`
	LastTurnFailed       bool                `json:"last_turn_failed,omitempty" required:"false" doc:"Absent unless true (IMM-2867). The session is idle and its latest completed turn failed: it did not succeed and was not a person's stop or cancel (failure stopped, cancelled or turn_interrupted). A later turn that succeeds clears it. The session is still resumable: the next message runs a new turn. A failed session (status failed) is not this: it cannot be resumed."`
	LastTurnError        string              `json:"last_turn_error,omitempty" required:"false" doc:"With last_turn_failed, why that turn failed: its stored error, redacted when it was stored, at most 500 characters. Absent when the turn recorded none."`
	Detail               string              `json:"detail" doc:"While waiting, what the root agent waits for: its earliest open request's tool and command (Bash: go test ./...), its tool and input, or a question's text. For a failed session, the first error its summary recorded that is not a note about storage. Empty otherwise. At most 500 characters, with the conversation's credential redacted."`
	ProviderName         string              `json:"provider_name" doc:"The provider's name when the conversation started."`
	Model                string              `json:"model"`
	ImageID              *string             `json:"image_id,omitempty" required:"false" format:"uuid" doc:"The catalog image the conversation runs (IMM-2483), as on the conversation's read. Absent on a conversation started before images could be chosen, which runs the stock image."`
	ImageName            string              `json:"image_name,omitempty" required:"false" doc:"The name of that image in the catalog (IMM-2495): the stock image's name when image_id is absent. Absent when the image has since been deleted from the catalog (the conversation keeps running it, and image_id is still given)."`
	CreatedBy            string              `json:"created_by" doc:"Who started it: the OIDC subject of a user, or token:<name> for a project token."`
	CreatedAt            time.Time           `json:"created_at"`
	UpdatedAt            time.Time           `json:"updated_at" doc:"When the status last changed; the list is ordered by it."`
	StateSince           time.Time           `json:"state_since" doc:"When the session entered state, for its time in that state: when the harness went quiet (the last contact plus the liveness timeout) while lost, when the root agent's earliest open request was listed while waiting, else updated_at."`
	SubAgents            []ActivitySubAgent  `json:"sub_agents" nullable:"false" doc:"Every agent below the root in the live view, depth first in start order; empty when the conversation is not in flight on this server."`
	ParentConversationID *string             `json:"parent_conversation_id,omitempty" required:"false" format:"uuid" doc:"IMM-2652. The conversation that started this one (a sub-agent in its own pod, IMM-2650); absent on a root session. A child is listed straight after its parent when the parent is on the same page, so the dashboard can nest it; a parent on another page, or one the filters leave out, leaves the child where its order puts it."`
	ParentSessionID      *string             `json:"parent_session_id,omitempty" required:"false" format:"uuid" doc:"IMM-2662. The same value as parent_conversation_id under its session name; the old key stays until the /conversations aliases go (IMM-2666)."`
	ParentToolCallID     *string             `json:"parent_tool_call_id,omitempty" required:"false" doc:"IMM-2652. The tool call of the parent's that started this one. Absent on a root session, and on a child whose starter recorded none."`
	BackgroundTasks      []BackgroundTask    `json:"background_tasks,omitempty" required:"false" doc:"IMM-2926. The root agent's live background tasks: shell commands, monitors, workflows and background sub-agents, with a kind each. Absent when none is live and while the session is lost, stopping or not in flight on this server. A session that is idle with some is waiting on them: the UI says so and sorts it with the working sessions. sub_agents still lists sub-agents only; a shell task is no openable session."`
	PullRequest          *SessionPullRequest `json:"pull_request,omitempty" required:"false" doc:"IMM-2954. The same value as the session's own read."`
	WorkflowRun          *SessionWorkflowRun `json:"workflow_run,omitempty" required:"false" doc:"IMM-3173. The workflow run the session is a step of: absent for an ordinary session, and for a caller who does not hold WorkflowRuns: Read in the session's project."`
	Branch               string              `json:"branch,omitempty" required:"false" doc:"IMM-2952. The git branch the session's workspace is on, as its harness last reported it; the same value as the session's own read. Absent when it has none or has not reported."`
	Depth                int                 `json:"depth,omitempty" required:"false" doc:"IMM-2652. How many parents are above this session: absent (0) on a root, 1 on a child of a root, 2 on its child."`
}

// ActivitySubAgent is one sub-agent of an Activity row, from the live view.
type ActivitySubAgent struct {
	ID         string    `json:"id"`
	ParentID   string    `json:"parent_id" doc:"The agent that started it: the root agent or another sub-agent."`
	Name       string    `json:"name"`
	Model      string    `json:"model"`
	State      string    `json:"state" enum:"running,waiting,stopping,idle,lost,done,failed" doc:"stopping while the session is stopping (a live sub-agent that is not lost); waiting while it holds an unanswered permission prompt or question; done once it finished cleanly; lost while the harness is not responding."`
	Waiting    bool      `json:"waiting" doc:"It holds an unanswered permission prompt or question."`
	Detail     string    `json:"detail" doc:"While waiting, what it waits for, as the session's detail: its earliest open request's tool and command, its tool and input, or a question's text. Empty otherwise. At most 500 characters, with the conversation's credential redacted."`
	StateSince time.Time `json:"state_since" doc:"When it entered state, on the server's clock: when its open request was listed while waiting, when the harness went quiet while lost, else when its live-view state last changed."`
}

// ListActivityInput is the request of GET /api/v1/activity.
type ListActivityInput struct {
	Status         []string  `query:"status" enum:"running,queued,idle,failed,interrupted,stopped" doc:"The statuses to list, comma separated. Default running,queued,idle: the open sessions, waiting and lost ones included (they are running, queued or idle), which is what the Sessions dashboard asks for. Matched against the stored status, which can lag the live one by a moment."`
	OrganizationID string    `query:"organization_id" format:"uuid" doc:"Only sessions in this organization's projects."`
	ProjectID      string    `query:"project_id" format:"uuid" doc:"Only this project's sessions."`
	SessionID      string    `query:"session_id" format:"uuid" doc:"Only this session (a conversation id): the full view's row, with the other filters still applied, so pass every status to find it whatever its state."`
	Model          string    `query:"model" maxLength:"200" doc:"Only sessions on exactly this model."`
	Mine           bool      `query:"mine" doc:"Only the caller's own sessions (IMM-2606): the ones they started and the ones they joined as a participant. A session a project token started is never the caller's, and one they were invited to and have not joined is not yet. The filter is in SQL, so a page is a page of them. Default false: every session of the projects the caller reads."`
	UpdatedSince   time.Time `query:"updated_since" doc:"Only sessions whose updated_at is at or after this time."`
	Dismissed      string    `query:"dismissed" enum:"true,false" doc:"IMM-2618. false lists only sessions a person has not moved to History: with failed and interrupted among the statuses, the Sessions dashboard's active list. true lists only the ones they moved (POST .../dismiss). Absent lists both. Only a failed or interrupted session can be dismissed, and a dismissal ends when its status next changes."`
	Counts         bool      `query:"counts" doc:"IMM-2947. true adds counts to the answer: how many sessions the caller reads are in each state, under every filter above except status, session_id, limit and offset, so a state's count is the size of the list that state would show. Default false: no counts, and no extra read."`
	Limit          int32     `query:"limit" default:"50" minimum:"1" maximum:"200"`
	Offset         int32     `query:"offset" default:"0" minimum:"0"`
}

// ListActivityOutput is the response of GET /api/v1/activity.
type ListActivityOutput struct {
	Body struct {
		Sessions []ActivitySession    `json:"sessions" nullable:"false" doc:"Newest first, by updated_at, then by id."`
		Counts   *ActivityStateCounts `json:"counts,omitempty" doc:"Present when counts=true: the sessions in each state, as ActivityStateCounts says, over the readable set and the request's filters. A session can be in two of them (a running one that waits), so the numbers are not a partition."`
	}
}

// ActivityCountsInput is the request of GET /api/v1/activity/counts.
type ActivityCountsInput struct {
	OrganizationID string    `query:"organization_id" format:"uuid" doc:"Only this organization."`
	UpdatedSince   time.Time `query:"updated_since" doc:"Count failed, interrupted and stopped sessions whose updated_at is at or after this time. Default 24 hours before as_of."`
}

// ActivityStateCounts is the number of sessions of an organization in each
// state. Nothing else: no session, project, title or person.
type ActivityStateCounts struct {
	Running     int `json:"running" doc:"Live sessions whose stored status is running, now."`
	Queued      int `json:"queued" doc:"Live sessions whose stored status is queued, now: their next turn waits for a slot of the provider (IMM-2413)."`
	Idle        int `json:"idle" doc:"Live sessions whose stored status is idle, now."`
	Waiting     int `json:"waiting" doc:"Running or idle sessions whose root agent holds an unanswered permission prompt or question, as /activity derives it. Only sessions in flight on the serving server count."`
	Attention   int `json:"attention" doc:"Running or idle sessions with an unanswered prompt or question anywhere in the agent tree, as /activity derives it."`
	Lost        int `json:"lost" doc:"Running or idle sessions whose harness is not responding, as /activity derives it."`
	Stopping    int `json:"stopping" doc:"Running or idle sessions with an accepted stop whose final status is not written yet, as /activity derives it."`
	Failed      int `json:"failed" doc:"Sessions that failed at or after updated_since."`
	Interrupted int `json:"interrupted" doc:"Sessions that were interrupted at or after updated_since."`
	Stopped     int `json:"stopped" doc:"Sessions that stopped at or after updated_since."`
}

// ActivityOrganizationCounts is one organization's counts.
type ActivityOrganizationCounts struct {
	ID     string              `json:"id" format:"uuid"`
	Slug   string              `json:"slug"`
	Name   string              `json:"name"`
	Counts ActivityStateCounts `json:"counts"`
}

// ActivityCountsOutput is the response of GET /api/v1/activity/counts.
type ActivityCountsOutput struct {
	Body struct {
		AsOf          time.Time                    `json:"as_of" doc:"When the counts were taken."`
		Organizations []ActivityOrganizationCounts `json:"organizations" nullable:"false" doc:"By name, then id. An organization the caller reads in full is left out; one with nothing to count is listed with zeros."`
	}
}

// backgroundKinds is the API name of each BackgroundTaskKind (IMM-2926); a
// kind this server does not know reads as other.
var backgroundKinds = map[harnessv1.BackgroundTaskKind]string{
	harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_SHELL:    "shell",
	harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_MONITOR:  "monitor",
	harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_AGENT:    "agent",
	harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_WORKFLOW: "workflow",
}

// backgroundTasksFrom is the API form of an agent's live background tasks
// (IMM-2926); nil when it has none. scrub, when set, redacts each
// description's credential, as an Activity row's other texts are.
func backgroundTasksFrom(in []state.BackgroundTask, scrub *labScrubber) []BackgroundTask {
	if len(in) == 0 {
		return []BackgroundTask{}
	}
	out := make([]BackgroundTask, 0, len(in))
	for _, t := range in {
		kind := backgroundKinds[t.Kind]
		if kind == "" {
			kind = "other"
		}
		d := t.Description
		if scrub != nil {
			d = scrub.text(d)
		}
		out = append(out, BackgroundTask{ID: t.ID, Kind: kind, Description: d, StartedAt: t.StartedAt})
	}
	return out
}
