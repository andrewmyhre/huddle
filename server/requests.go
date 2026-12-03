package server

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The request queue (IMM-2024, epic IMM-1996): GET /api/v1/requests lists
// the requests, a request being a session message that is queued (the
// agent has not taken it in) or in progress (its turn is running), per
// provider: the running ones first, then the queued ones in the order they
// will be served (rankRequests).
//
// Visibility follows the plan: a caller sees a request in a project where
// its role grants Requests: Read, or where it holds Requests: ReadOwn and
// sent the message itself (created_by). The route is Authenticated and the
// rows are filtered in SQL, as Activity's are (activityReadable); a project
// token never passes.
//
// The queue itself is in memory, per server (sessionRun, providerSlots),
// so the list is derived from the stored rows, with the live state of the
// runs on this server laid over them: a message this server's run says is
// queued or running is shown as that, and one it says is finished is left
// out. A session in flight on another server shows what the store says.

// The states of a request (RequestItem.State).
const (
	// RequestQueued: the agent has not taken the message in yet.
	RequestQueued = "queued"
	// RequestRunning: the agent took the message in and its turn is open.
	RequestRunning = "running"
)

// maxRequestPrompt bounds RequestItem.Prompt, in characters.
const maxRequestPrompt = 200

// maxRequests is the most rows one listing reads (a variable so a test can
// lower it). A listing that reaches it says so (ListRequestsOutput.Truncated)
// rather than ending silently.
var maxRequests int32 = 1000

var (
	requestsRead     = Permission{Resource: Requests, Verb: Read}
	requestsReadOwn  = Permission{Resource: Requests, Verb: ReadOwn}
	requestsPatch    = Permission{Resource: Requests, Verb: Patch}
	requestsPatchOwn = Permission{Resource: Requests, Verb: PatchOwn}
)

// requestScope is the set of projects a caller may list requests in.
type requestScope struct {
	// all, orgs and projects are where the caller reads every request.
	all            bool
	orgs, projects []pgtype.UUID
	// ownAll, ownOrgs and ownProjects are where it reads only the requests
	// it sent.
	ownAll               bool
	ownOrgs, ownProjects []pgtype.UUID
}

// requestScopeOf is where sub may list requests: for each distinct domain
// of its role bindings, whether the authorizer grants Requests: Read there,
// else Requests: ReadOwn. A domain the authorizer errors on, or that names
// no valid id, adds nothing; with no access configured it is empty (it
// fails closed).
func (a *SessionAPI) requestScopeOf(ctx context.Context, sub string) (requestScope, error) {
	return a.requestScopeFor(ctx, sub, requestsRead, requestsReadOwn)
}

// requestScopeFor is where sub holds full (e.g. Requests: Read), else own
// (its Own variant): requestScopeOf for any pair of verbs, so the same walk
// answers "may read" and "may patch".
func (a *SessionAPI) requestScopeFor(ctx context.Context, sub string, full, ownPerm Permission) (requestScope, error) {
	var sc requestScope
	if a.activity.Authorizer == nil || a.activity.Roles == nil {
		return sc, nil
	}
	bindings, err := a.activity.Roles.RoleBindingsOf(sub)
	if err != nil {
		return sc, err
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
		own := false
		ok, err := a.activity.Authorizer.Authorize(sub, scope, string(full.Resource), string(full.Verb))
		if err == nil && !ok {
			own = true
			ok, err = a.activity.Authorizer.Authorize(sub, scope, string(ownPerm.Resource), string(ownPerm.Verb))
		}
		if err != nil {
			a.log.Warn("requests rbac check failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("domain", b.Domain), zap.Error(err))
			continue
		}
		if !ok {
			continue
		}
		switch {
		case b.Domain == db.Global && own:
			sc.ownAll = true
		case b.Domain == db.Global:
			sc.all = true
		case db.IsOrganizationDomain(b.Domain) && own:
			sc.ownOrgs = append(sc.ownOrgs, id)
		case db.IsOrganizationDomain(b.Domain):
			sc.orgs = append(sc.orgs, id)
		case own:
			sc.ownProjects = append(sc.ownProjects, id)
		default:
			sc.projects = append(sc.projects, id)
		}
	}
	return sc, nil
}

// coversAll reports whether the scope reaches every request of project (in
// organization), whoever sent it: the full verb, not its Own variant.
func (sc requestScope) coversAll(project, organization pgtype.UUID) bool {
	return sc.all || slices.Contains(sc.orgs, organization) || slices.Contains(sc.projects, project)
}

// covers reports whether the scope reaches a request of project (in
// organization) that sender sent, for the caller: it holds the full verb
// there, or the Own variant and sent the message itself.
func (sc requestScope) covers(project, organization pgtype.UUID, sender, caller string) bool {
	if sc.coversAll(project, organization) {
		return true
	}
	return sender == caller && (sc.ownAll || slices.Contains(sc.ownOrgs, organization) || slices.Contains(sc.ownProjects, project))
}

// nonNil is s, or an empty slice for nil: the SQL's array arguments must
// not be NULL.
func nonNil(s []pgtype.UUID) []pgtype.UUID {
	if s == nil {
		return []pgtype.UUID{}
	}
	return s
}

// Requests is GET /api/v1/requests.
func (a *SessionAPI) Requests(ctx context.Context, in *ListRequestsInput) (*ListRequestsOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	sc, err := a.requestScopeOf(ctx, s.UserID)
	if err != nil {
		return nil, a.internal(ctx, "read requests access", err)
	}
	params := sqlc.ListRequestsParams{
		AllProjects: sc.all, ReadableOrganizationIds: nonNil(sc.orgs), ReadableProjectIds: nonNil(sc.projects),
		RowLimit: maxRequests, Sender: s.UserID, OwnAllProjects: sc.ownAll, OwnOrganizationIds: nonNil(sc.ownOrgs), OwnProjectIds: nonNil(sc.ownProjects),
	}
	if in.ProjectID != "" {
		id, err := parseUUID(in.ProjectID)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("project_id must be a uuid")
		}
		params.ProjectID = id
	}
	if in.ProviderID != "" {
		id, err := parseUUID(in.ProviderID)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("provider_id must be a uuid")
		}
		params.ProviderID = id
	}
	if in.ConversationID != "" && in.SessionID != "" && in.ConversationID != in.SessionID {
		return nil, huma.Error422UnprocessableEntity("session_id and conversation_id name different sessions")
	}
	sessionFilter, sessionFilterName := in.ConversationID, "conversation_id"
	if in.SessionID != "" {
		sessionFilter, sessionFilterName = in.SessionID, "session_id"
	}
	if sessionFilter != "" {
		id, err := parseUUID(sessionFilter)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity(sessionFilterName + " must be a uuid")
		}
		params.SessionID = id
	}
	rows, err := a.q.ListRequests(ctx, params)
	if err != nil {
		return nil, a.internal(ctx, "list requests", err)
	}
	// Who may move which request. A failure only hides the buttons: the
	// route's own guard decides again when one is pressed.
	patch, err := a.requestScopeFor(ctx, s.UserID, requestsPatch, requestsPatchOwn)
	if err != nil {
		a.log.Warn("requests patch scope failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		patch = requestScope{}
	}
	out := &ListRequestsOutput{}
	out.Body.Requests = rankRequests(rows, a.runner.activeSession, patch, s.UserID, a.queuedAllMine(ctx, s.UserID))
	out.Body.Truncated = len(rows) >= int(maxRequests)
	return out, nil
}

// queuedAllMine is the check a redirect makes for a caller holding only
// Requests: PatchOwn: every queued message of the session is the
// caller's, as the store has it (the listing may not show the others'). It
// reads only the queued messages' senders, once per session for one
// listing. A failed read says no, which only hides the button.
func (a *SessionAPI) queuedAllMine(ctx context.Context, caller string) func(sessionID string) bool {
	memo := map[string]bool{}
	return func(sessionID string) bool {
		if v, ok := memo[sessionID]; ok {
			return v
		}
		ok := false
		if id, err := parseUUID(sessionID); err == nil {
			if senders, err := a.q.ListQueuedMessageSenders(ctx, id); err == nil {
				ok = !slices.ContainsFunc(senders, func(by string) bool { return by != caller })
			}
		}
		memo[sessionID] = ok
		return ok
	}
}

// liveRequest is what a run on this server says about its message n.
type liveRequest struct {
	known, done, running, waiting bool
	// queued is the run's own flag (the agent has not taken the message
	// in), sent that the harness holds the message, closing that the
	// session is ending.
	queued, sent, closing bool
	// idle: the run has no turn open and its harness said Hello
	// (a closing run is excluded by the caller): the state a redirect needs.
	idle bool
	// priority is the run's, which "process next" raises.
	priority int64
	// holds: the session already holds a granted provider slot (the
	// harness has the message, or the wait was granted), so its next
	// message goes at once.
	holds bool
	// line is the index of the session's wait in its provider's slot
	// line (0: the next one granted), -1 when it is not in the line.
	line int
	// turnOpen: a message sent to the harness has not completed, so send
	// now would interrupt (IMM-2026); interruptible says it could (the
	// harness can, a turn has started, none is being cut already).
	turnOpen, interruptible bool
	// interrupting: a send now is cutting a turn; cutBy are the senders of
	// what it would cut.
	interrupting bool
	cutBy        []string
	// singleReply: the session stops after its one reply, so its message
	// cannot be cancelled (IMM-2786).
	singleReply bool
}

// liveRequestOf reads message n of run, nil when the session is not in
// flight here.
func liveRequestOf(run *sessionRun, n int, positions func(*providerSlot) (int, bool)) liveRequest {
	if run == nil {
		return liveRequest{line: -1}
	}
	run.mu.Lock()
	var out liveRequest
	for i := range run.prompts {
		p := run.prompts[i]
		if p.n != n {
			continue
		}
		out = liveRequest{
			known:    true,
			done:     p.done,
			running:  !p.consumedAt.IsZero() && !p.done,
			waiting:  !p.sent && !p.done,
			queued:   p.queued,
			sent:     p.sent,
			closing:  run.closing,
			priority: p.priority,
		}
		break
	}
	run.mu.Unlock()
	out.line = -1
	if out.known {
		run.mu.Lock()
		out.turnOpen = run.turnOpenLocked()
		out.idle = (run.helloed || run.launchWaiting) && !out.turnOpen
		if out.turnOpen {
			_, by, err := run.sendNowTurnLocked()
			out.interruptible, out.cutBy = err == nil, by
		}
		out.interrupting = run.interrupting != ""
		out.singleReply = run.singleReply
		run.mu.Unlock()
	}
	if out.known && out.waiting {
		slot := run.slotWait.Load()
		out.line = -1
		if slot != nil {
			if i, ok := positions(slot); ok {
				out.line = i
			}
		}
		out.holds = out.line < 0 && slot.isGranted()
	}
	out.holds = out.holds || (out.known && out.sent && !out.done)
	return out
}

// rankRequests turns the stored rows (oldest accepted first) into the
// listing: each row's state is the live run's where this server has one, a
// finished message is dropped, and each provider's requests are numbered in
// the order they will be served, as far as this server knows it:
//
//   - the running requests first, oldest accepted first;
//   - then the queued ones, by round. A session serves its queued
//     messages one after another, the one the harness already holds first,
//     then by priority (highest first, "process next" raises it) and, on a
//     tie, by n. Round 0 is every session's next message, round 1 its
//     second, and so on, because a session takes a fresh place at the
//     back of the provider's line for each turn.
//   - within a round, the sessions that already hold a granted slot
//     come first (their message goes at once), then the sessions whose
//     wait is in this server's slot line, in the line's order (the order they will be granted,
//     so a promoted wait leads); the others (the store's view, a
//     session on another server, a message riding on a turn already
//     open) follow, oldest accepted first.
//
// Providers are listed in the order of their names (then ids), so the
// output is stable. Each item says whether the caller may process it next
// (CanProcessNext) and redirect it (CanRedirect). allMine answers, for a
// caller with only the Own variant of the patch verb, whether every queued
// message of a session is its own.
func rankRequests(rows []sqlc.ListRequestsRow, active func(id string) *sessionRun, patch requestScope, caller string, allMine func(sessionID string) bool) []RequestItem {
	type keyed struct {
		key              string
		priority         int64
		held             bool // the harness already holds the message
		holds            bool // the session holds a granted slot
		line             int  // the session's index in the slot line, -1 for none
		round            int
		can              bool // before the no-op test below
		redirect         bool // CanRedirect
		cancel           bool // CanCancel (IMM-2786)
		interrupt        bool // a turn is running, so send now would interrupt it (IMM-2026)
		canInterrupt     bool // and it could
		sendOK           bool // queued (a message the harness holds counts), the caller may patch it
		cutBy            []string
		projectID, orgID pgtype.UUID
		seq              int // the store's order
		item             RequestItem
	}
	// The slot lines' places, read once per set of slots for the whole
	// listing: a waiting run's place is its slot's index in the line, and
	// thousands wait (IMM-2438).
	places := map[*providerSlots]map[*providerSlot]int{}
	positions := func(slot *providerSlot) (int, bool) {
		m, ok := places[slot.s]
		if !ok {
			m = slot.s.positions()
			places[slot.s] = m
		}
		i, found := m[slot]
		return i, found
	}
	var all []keyed
	for _, r := range rows {
		cid := uuidString(r.SessionID)
		live := liveRequestOf(active(cid), int(r.N), positions)
		if live.done {
			continue
		}
		state := RequestQueued
		if !r.Queued {
			state = RequestRunning
		}
		waiting := false
		k := keyed{priority: r.Priority, line: -1, seq: len(all)}
		can, redirect := false, false
		if live.known {
			state = RequestQueued
			if live.running {
				state = RequestRunning
			}
			waiting = live.waiting
			k.priority, k.held, k.line, k.holds = live.priority, live.sent, live.line, live.holds
			// The run moves a message that is queued, not sent yet, in a
			// session not ending.
			can = state == RequestQueued && live.queued && !live.sent && !live.closing
			// A redirect also needs the whole session between turns.
			redirect = can && live.idle
			k.interrupt, k.canInterrupt, k.cutBy = live.turnOpen, live.interruptible, live.cutBy
			// A move waits while a send now is cutting the turn.
			can = can && !live.interrupting
			k.sendOK = state == RequestQueued && live.queued && !live.closing && patch.covers(r.ProjectID, r.OrganizationID, r.CreatedBy, caller)
		} else {
			// No run here: a stored queued message of a session that
			// will resume. A running session with no run here is
			// another server's, which owns its queue.
			can = state == RequestQueued && sessionResumable(r.SessionStatus)
			redirect = can
		}
		k.projectID, k.orgID = r.ProjectID, r.OrganizationID
		// A single-reply conversation cannot drop its only message.
		k.cancel = can && !live.singleReply && patch.covers(r.ProjectID, r.OrganizationID, r.CreatedBy, caller)
		k.can = can && patch.covers(r.ProjectID, r.OrganizationID, r.CreatedBy, caller)
		// A redirect moves every queued message of the session, so the
		// Own variant is enough only if they are all the caller's.
		k.redirect = redirect && (patch.coversAll(r.ProjectID, r.OrganizationID) ||
			(patch.covers(r.ProjectID, r.OrganizationID, r.CreatedBy, caller) && allMine != nil && allMine(cid)))
		k.key = uuidString(r.ProviderID)
		k.item = RequestItem{
			ProjectID: uuidString(r.ProjectID), ProjectSlug: r.ProjectSlug, ProjectName: r.ProjectName, OrganizationSlug: r.OrganizationSlug,
			ConversationID: cid, SessionID: cid, N: int(r.N), Sender: r.CreatedBy, Prompt: truncatePrompt(r.Prompt),
			ProviderID: uuidString(r.ProviderID), ProviderName: r.ProviderName, Model: r.Model,
			State: state, Waiting: waiting, CreatedAt: r.SentAt.Time,
		}
		all = append(all, k)
	}
	// Each session's queued messages in service order, to number the
	// rounds.
	byConv := map[string][]int{}
	for i, k := range all {
		if k.item.State == RequestQueued {
			byConv[k.item.SessionID] = append(byConv[k.item.SessionID], i)
		}
	}
	for _, idx := range byConv {
		sort.SliceStable(idx, func(x, y int) bool {
			a, b := all[idx[x]], all[idx[y]]
			if a.held != b.held {
				return a.held
			}
			if a.priority != b.priority {
				return a.priority > b.priority
			}
			return a.item.N < b.item.N
		})
		for round, i := range idx {
			all[i].round = round
		}
	}
	// Moving the message a session serves next, with nothing ahead of
	// its session in the slot line, changes nothing: no button.
	for i := range all {
		k := &all[i]
		k.item.CanProcessNext = k.can && (k.round > 0 || k.line > 0)
		k.item.CanRedirect = k.redirect
		// Cancel: the same walk as process next, but it changes something
		// even for the message already next, so the no-op test above does
		// not apply (IMM-2786).
		k.item.CanCancel = k.cancel
		// Send now: with a turn running it cuts the turn, so it needs the
		// interrupt to be possible and the caller to be allowed to change
		// every message the cut would fail (PatchOwn: only its own); without
		// one it is process next and shows exactly when that does.
		if k.interrupt {
			cutOK := k.sendOK && k.canInterrupt
			for _, by := range k.cutBy {
				cutOK = cutOK && patch.covers(k.projectID, k.orgID, by, caller)
			}
			k.item.CanSendNow, k.item.WillInterrupt = cutOK, cutOK
		} else {
			k.item.CanSendNow = k.item.CanProcessNext
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.item.ProviderName != b.item.ProviderName {
			return a.item.ProviderName < b.item.ProviderName
		}
		if a.key != b.key {
			return a.key < b.key
		}
		if ar, br := a.item.State == RequestRunning, b.item.State == RequestRunning; ar != br {
			return ar
		}
		if a.item.State == RequestRunning {
			return a.seq < b.seq
		}
		if a.round != b.round {
			return a.round < b.round
		}
		if a.holds != b.holds {
			return a.holds
		}
		if aIn, bIn := a.line >= 0, b.line >= 0; aIn != bIn {
			return aIn
		}
		if a.line != b.line {
			return a.line < b.line
		}
		return a.seq < b.seq
	})
	out := make([]RequestItem, 0, len(all))
	pos, prev := 0, ""
	for _, k := range all {
		group := k.item.ProviderName + "\x00" + k.key
		if group != prev {
			pos, prev = 0, group
		}
		pos++
		k.item.Position = pos
		out = append(out, k.item)
	}
	return out
}

// truncatePrompt cuts s to maxRequestPrompt characters, marking the cut.
func truncatePrompt(s string) string {
	if utf8.RuneCountInString(s) <= maxRequestPrompt {
		return s
	}
	r := []rune(s)
	return string(r[:maxRequestPrompt]) + "..."
}

// ListRequestsInput is the request of GET /api/v1/requests.
type ListRequestsInput struct {
	ProjectID      string `query:"project_id" format:"uuid" doc:"Only this project's requests."`
	ProviderID     string `query:"provider_id" format:"uuid" doc:"Only requests of conversations on this provider."`
	ConversationID string `query:"conversation_id" format:"uuid" doc:"Only this conversation's requests (the open conversation's queued messages, IMM-2404). Same as session_id; the old name stays until the /conversations aliases go (IMM-2666)."`
	SessionID      string `query:"session_id" format:"uuid" doc:"IMM-2662. Only this session's requests; the session name of conversation_id. When both are given they must name the same session."`
}

// RequestItem is one request in the queue.
type RequestItem struct {
	ProjectID        string    `json:"project_id" format:"uuid"`
	ProjectSlug      string    `json:"project_slug"`
	ProjectName      string    `json:"project_name"`
	OrganizationSlug string    `json:"organization_slug" doc:"The project's organization, for building the UI path of its conversation."`
	ConversationID   string    `json:"conversation_id" format:"uuid"`
	SessionID        string    `json:"session_id" format:"uuid" doc:"IMM-2662. The same value as conversation_id under its session name; the old key stays until the /conversations aliases go (IMM-2666)."`
	N                int       `json:"n" doc:"The message's number in its conversation."`
	Sender           string    `json:"sender" doc:"Who sent the message: a user's subject or token:<name>."`
	Prompt           string    `json:"prompt" doc:"The message text, cut to 200 characters (then ending in ...)."`
	ProviderID       string    `json:"provider_id" doc:"The conversation's provider; empty if the provider has since been deleted."`
	ProviderName     string    `json:"provider_name"`
	Model            string    `json:"model"`
	State            string    `json:"state" enum:"queued,running" doc:"running: the agent took the message in and its turn is open. queued: it has not."`
	Waiting          bool      `json:"waiting" doc:"Queued on this server and not yet handed to the harness: it waits for the provider's free slot or for an earlier message. False for a conversation in flight on another server, whose state is the stored one."`
	Position         int       `json:"position" doc:"1-based place in its provider's queue: running requests first, then queued ones in the order this server expects to serve them (see docs/request-queue.md)."`
	CanProcessNext   bool      `json:"can_process_next" doc:"True when the caller may move this request to the top (Requests: Patch in its project, or PatchOwn and it sent the message) and the server would accept it: queued, not yet with the harness, in a conversation this server runs or will resume. The Process next button shows on it."`
	CanSendNow       bool      `json:"can_send_now" doc:"True when the caller may send this request now (Requests: Patch in its project, or PatchOwn and it sent the message) and the server would accept it and something would change: it is queued and waits for the turn running in its conversation (held by the server or sent to the harness and not yet taken in) and that turn can be cut (the harness supports interrupting, a turn is started, none is being cut already; with only PatchOwn every message the cut would fail is the caller's), or no turn is running and it is process next (not already next). The Send now button shows on it; pressing it never interrupts another conversation."`
	WillInterrupt    bool      `json:"will_interrupt" doc:"True when can_send_now is true and sending the request now would stop the turn running in its conversation. False when send now is only process next. Send now acts on the first press either way, with no confirmation step."`
	CanRedirect      bool      `json:"can_redirect" doc:"True when the caller may move the conversation to another provider or model from this request (Requests: Patch in its project, or PatchOwn when every queued message of the conversation is the caller's) and the server would accept it: queued, not yet with the harness, no turn of the conversation running, in a conversation this server runs or will resume. The Redirect button shows on it."`
	CanCancel        bool      `json:"can_cancel" doc:"IMM-2786. True when the caller may cancel this request (the walk of can_process_next: Requests: Patch in its project, or PatchOwn and it sent the message) and the server would accept it: queued, not yet with the harness, in a conversation this server runs or will resume that is not single-reply. Unlike can_process_next it stays true for the request already next. The Cancel item of the menu shows on it."`
	CreatedAt        time.Time `json:"created_at" doc:"When the server accepted the message."`
}

// ListRequestsOutput is the response of GET /api/v1/requests.
type ListRequestsOutput struct {
	Body struct {
		Requests  []RequestItem `json:"requests" nullable:"false" doc:"Grouped by provider (by name), each provider's requests in the order they will be served."`
		Truncated bool          `json:"truncated" doc:"True when the listing reached its cap of 1000 stored rows, so older-accepted requests are shown and later ones are missing."`
	}
}
