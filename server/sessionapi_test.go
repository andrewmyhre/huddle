package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests serve the session routes (IMM-2107) through the real
// router and guard, over an in-memory store (memConvDB) and the lab's fake
// launcher and scripted harness. No Postgres is needed: the runner's own
// Postgres test (sessionrun_test.go) covers the SQL in CI.

// memConvDB is sessionQueries over maps. updated_at moves by one
// second per write, so the listing order is determined.
type memConvDB struct {
	mu sync.Mutex
	// personalAudits are the rows InsertPersonalTokenMessageAudit wrote (IMM-2871).
	personalAudits []sqlc.InsertPersonalTokenMessageAuditParams
	// eventOverlap makes ListSessionEventsAfter also return that many
	// seqs at or before the cursor (IMM-2407).
	eventOverlap int64
	// afterList, when set, runs once after the next ListSessionEventsAfter
	// has read its rows, with the lock released (IMM-2407).
	afterList func()
	// listCalls counts ListSessionEventsAfter calls.
	listCalls int
	// shares are the sessions the owner shared a subscription of (IMM-2958).
	shares map[pgtype.UUID]sqlc.SessionSubscriptionShare
	// released are when each session's repository workspace was released (IMM-3136).
	released map[pgtype.UUID]time.Time
	// goals are the sessions' goals (IMM-3057).
	goals map[pgtype.UUID]sqlc.SessionGoal
	// proposals are the sessions' pending goal proposals (IMM-3060).
	proposals map[pgtype.UUID]sqlc.SessionGoalProposal
	// subRows are the registered subscriptions of every user and userSettings
	// the launch_on_subscription of each (IMM-2959); failSubs and failSettings
	// fail their reads.
	subRows                []sqlc.UserClaudeSubscription
	userSubDefault         map[string]bool
	failSubs, failSettings bool
	clock                  time.Time
	// settingsChangedAt is what ProjectSettingsChangedAt answers (IMM-2641):
	// when a secret, instructions or image resources last changed; zero for never.
	settingsChangedAt time.Time
	convs             map[pgtype.UUID]sqlc.Session
	// ends is session_ends (IMM-3115): when each ended child ended, as the
	// triggers of migration 000114 stamp it; a test sets it.
	ends map[pgtype.UUID]time.Time
	// undelivered is session_undelivered_results (IMM-3115).
	undelivered map[pgtype.UUID]bool
	// branches are the stored branches (IMM-2952); failBranches fails the read.
	branches     map[pgtype.UUID]string
	failBranches bool
	// pullRequests are what ListSessionPullRequests answers by session (IMM-2954).
	pullRequests map[pgtype.UUID]sqlc.ListSessionPullRequestsRow
	// workflowRuns are what ListSessionWorkflowRuns answers by session (IMM-3173).
	workflowRuns map[pgtype.UUID]sqlc.ListSessionWorkflowRunsRow
	reportedPRs  map[pgtype.UUID]sqlc.SetSessionPullRequestParams
	// failBranchWrite fails SetSessionBranch.
	failBranchWrite bool
	messages        map[pgtype.UUID][]sqlc.SessionMessage
	// senderReads counts ListQueuedMessageSenders calls.
	senderReads int
	// fullReads and sinceReads count ListSessionMessages and
	// ListSessionMessagesSince calls (IMM-2456).
	fullReads, sinceReads int
	// endedTurnReads counts LastEndedSessionTurn calls (IMM-2867).
	endedTurnReads int
	events         map[pgtype.UUID][]sqlc.SessionEvent
	projects       map[pgtype.UUID]sqlc.Project
	providers      map[pgtype.UUID][]sqlc.ProjectProvider
	// providerNames is the providers table's name column, for
	// GetProviderIDByName; failProviderName makes that lookup fail.
	providerNames map[string]pgtype.UUID
	// redirectNoRows and redirects: see RedirectSession (IMM-2027).
	redirectNoRows, redirects int
	// providerOrg, when valid, is the organization the fake providers belong
	// to, so a project of another organization finds none of them (IMM-2239);
	// when it is not set every organization sees them.
	providerOrg      pgtype.UUID
	failProviderName bool
	// rules are the projects' always-allow rules (IMM-2417); failRules
	// makes every rule query fail.
	rules     map[pgtype.UUID][]sqlc.ProjectPermissionRule
	failRules bool
	// inheritedRules are the rows an organization's or the install's rule adds
	// to a project's list (IMM-2906), as the SQL view returns them.
	inheritedRules map[pgtype.UUID][]sqlc.ListProjectPermissionRuleViewRow
	// dismissals is session_dismissals: when each was dismissed
	// (IMM-2618).
	dismissals map[pgtype.UUID]time.Time
	// failRulesList makes only ListProjectPermissionRules fail.
	failRulesList bool
	// Rules above the project, as ListEffectivePermissionRules reads them
	// (IMM-2907): an organization's by organization, the install's, and the
	// switch-offs by {project, rule}. effectiveReads counts the reads.
	orgTierRules     map[pgtype.UUID][]sqlc.OrgPermissionRule
	installTierRules []sqlc.InstallPermissionRule
	tierOff          map[[2]pgtype.UUID]bool
	effectiveReads   int
	// Permission modes (IMM-2581): session rows by id, project defaults
	// by id, the audit rows the mode writes made, and failModes, which makes
	// every mode read and write fail.
	modes        map[pgtype.UUID]sqlc.SessionPermissionMode
	projectModes map[pgtype.UUID]sqlc.ProjectPermissionMode
	// orgDefaultMode and installDefaultMode are the organization's and the
	// install's own default permission mode (IMM-2928), seen by every project.
	orgDefaultMode, installDefaultMode pgtype.Text
	modeAudits                         []sqlc.InsertProjectAuditEventParams
	// personalSwitches is project_mcp_settings and organization_mcp_settings
	// as the launch reads them (IMM-2749), by project; a project with no entry
	// is in a personal organization with no choice made, which allows. failSwitches fails its reads.
	personalSwitches map[pgtype.UUID]sqlc.GetProjectPersonalMCPSwitchesRow
	failSwitches     bool
	// modelAudits are the session_model audit rows ChangeSessionModel wrote (IMM-2716).
	modelAudits []sqlc.InsertProjectAuditEventParams
	// titleAudits are the conversation_title audit rows a rename wrote (IMM-2610).
	titleAudits []sqlc.InsertProjectAuditEventParams
	failModes   bool
	// profiles are the launch profiles stored for children (IMM-2883); failProfile makes the profile queries fail.
	profiles    map[pgtype.UUID]sqlc.SessionProfile
	failProfile bool
	// effProfiles is what ListEffectiveProfiles answers, for any project (IMM-2892).
	effProfiles []sqlc.ListEffectiveProfilesRow
	// askAfterReads, when above zero, makes the session's mode ask once
	// that many reads of it have been answered (a change made mid-loop).
	askAfterReads, modeReads int
	// failProjectProviders makes ListProvidersOfProject fail.
	failProjectProviders bool
	// choices is the providers table as ListProviderChoices reads it
	// (IMM-2180); failChoices makes that read fail.
	choices     []sqlc.ListProviderChoicesRow
	failChoices bool
	// install is the install_settings row (IMM-2728); nil is no row, and
	// failInstall makes GetInstallSettings fail. installReads counts its
	// calls.
	install      *sqlc.GetInstallSettingsRow
	failInstall  bool
	installReads int
	// orgDefault is the organization_settings row (IMM-2730); nil is no
	// row. failOrg makes GetOrganizationSettings fail, orgReads counts its
	// calls and orgAsked is the organization it was last asked for.
	orgDefault *sqlc.GetOrganizationSettingsRow
	failOrg    bool
	orgReads   int
	orgAsked   pgtype.UUID
	// slugLookups counts GetProjectIDBySlug calls; failSlugs fails them.
	slugLookups int
	failSlugs   bool
	swept       int
	// getErr, when set, fails GetSession.
	getErr error
	// orgs are the organizations ListActivity joins (IMM-2153), by id;
	// activity records each ListActivity's params, and failActivity makes
	// it fail.
	orgs          map[pgtype.UUID]sqlc.Organization
	activity      []sqlc.ListActivityParams
	counted       []sqlc.CountActivityByOrganizationParams
	liveScoped    []sqlc.ListLiveActivityScopeParams
	statusCounted []sqlc.CountActivityByStatusParams
	liveIDsRead   []sqlc.ListLiveActivityIDsParams
	failActivity  bool
	// failParentLinks makes ListSessionParentLinks fail (IMM-2652).
	failParentLinks bool
	// requests records each ListRequests's params (IMM-2024), and
	// failRequests makes it fail.
	requests     []sqlc.ListRequestsParams
	failRequests bool
	// onCreate, when set, runs once as either create begins, before it
	// takes the lock: a test seam for a racing create, or for the server
	// stopping part way through one.
	onCreate func()
	// insertGate, when set, runs as InsertSessionMessage begins,
	// before it takes the lock: a test seam that holds a run's store
	// write (its flush) for as long as it does not return.
	insertGate func(sqlc.InsertSessionMessageParams)
	// claims counts ResumeSession calls, refused ones included.
	claims int
	// images are session_attachments (IMM-2220); failAttachmentInsert fails
	// InsertSessionAttachment.
	images               map[pgtype.UUID]sqlc.SessionAttachment
	failAttachmentInsert bool
	// catalog is harness_images' names by id, for ListActivity's image_name
	// (IMM-2495); it starts with the builtin stock row, as migration 000012
	// seeds it.
	catalog map[pgtype.UUID]string
	// runningActivity counts ListRunningActivity calls (IMM-2495).
	runningActivity int
	// openActivity counts ListOpenActivity calls (IMM-2505); reads are the
	// read markers, and failRead makes UpsertSessionRead fail.
	openActivity int
	reads        map[readKey]int64
	failRead     bool
	// participants, mentions and participantAudits are the participants
	// model (IMM-2606), see participants_fake_test.go.
	participants      map[readKey]sqlc.SessionParticipant
	mentions          []sqlc.SessionMessageMention
	participantAudits []participantAudit
}

func newMemConvDB() *memConvDB {
	return &memConvDB{
		clock: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC),
		convs: map[pgtype.UUID]sqlc.Session{}, messages: map[pgtype.UUID][]sqlc.SessionMessage{},
		events: map[pgtype.UUID][]sqlc.SessionEvent{}, projects: map[pgtype.UUID]sqlc.Project{},
		orgs:      map[pgtype.UUID]sqlc.Organization{},
		providers: map[pgtype.UUID][]sqlc.ProjectProvider{}, providerNames: map[string]pgtype.UUID{},
		images:  map[pgtype.UUID]sqlc.SessionAttachment{},
		catalog: map[pgtype.UUID]string{stockImageUUID: "stock"},
	}
}

// stockImageUUID is StockImageID as the store holds it.
var stockImageUUID = func() pgtype.UUID {
	var u pgtype.UUID
	if err := u.Scan(StockImageID); err != nil {
		panic(err)
	}
	return u
}()

func (m *memConvDB) InsertSessionAttachment(_ context.Context, a sqlc.InsertSessionAttachmentParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failAttachmentInsert {
		return errStoreDown
	}
	if _, ok := m.convs[a.SessionID]; !ok {
		return fmt.Errorf("foreign key: no conversation %s", uuidString(a.SessionID))
	}
	m.images[a.ID] = sqlc.SessionAttachment{ID: a.ID, SessionID: a.SessionID, MediaType: a.MediaType, Data: a.Data}
	return nil
}

func (m *memConvDB) DeleteSessionAttachments(_ context.Context, a sqlc.DeleteSessionAttachmentsParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, id := range a.Ids {
		if im, ok := m.images[id]; ok && im.SessionID == a.SessionID && !m.namedLocked(im) {
			delete(m.images, id)
			n++
		}
	}
	return n, nil
}

// namedLocked reports whether a stored message names im. m.mu must be held.
func (m *memConvDB) namedLocked(im sqlc.SessionAttachment) bool {
	for _, msg := range m.messages[im.SessionID] {
		for _, at := range attachmentsFromJSON(msg.Attachments) {
			if at.ID == uuidString(im.ID) {
				return true
			}
		}
	}
	return false
}

func (m *memConvDB) SessionAttachmentBytes(_ context.Context, conv pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, im := range m.images {
		if im.SessionID == conv {
			n += int64(len(im.Data))
		}
	}
	return n, nil
}

func (m *memConvDB) ListSessionAttachments(_ context.Context, a sqlc.ListSessionAttachmentsParams) ([]sqlc.ListSessionAttachmentsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ListSessionAttachmentsRow
	for _, id := range a.Ids {
		if im, ok := m.images[id]; ok && im.SessionID == a.SessionID {
			out = append(out, sqlc.ListSessionAttachmentsRow{ID: im.ID, MediaType: im.MediaType, Data: im.Data})
		}
	}
	return out, nil
}

// DeleteSpentSessionAttachments is the query without its hour-old rule:
// an image a stored message names and no queued one does is deleted, and
// one no message names is kept.
func (m *memConvDB) DeleteSpentSessionAttachments(_ context.Context, conv pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for id, im := range m.images {
		if conv.Valid && im.SessionID != conv {
			continue
		}
		named, queued := false, false
		for _, msg := range m.messages[im.SessionID] {
			for _, at := range attachmentsFromJSON(msg.Attachments) {
				if at.ID == uuidString(id) {
					named = true
					queued = queued || msg.Queued
				}
			}
		}
		if named && !queued {
			delete(m.images, id)
			n++
		}
	}
	return n, nil
}

// attachmentCount is how many images are kept.
func (m *memConvDB) attachmentCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.images)
}

// providerVisible reports whether the fake providers are in org.
func (m *memConvDB) providerVisible(org pgtype.UUID) bool {
	return !m.providerOrg.Valid || org == m.providerOrg
}

func (m *memConvDB) GetProviderIDByName(_ context.Context, arg sqlc.GetProviderIDByNameParams) (pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failProviderName {
		return pgtype.UUID{}, errStoreDown
	}
	id, ok := m.providerNames[arg.Name]
	if !ok || !m.providerVisible(arg.OrganizationID) {
		return id, pgx.ErrNoRows
	}
	return id, nil
}

// GetProjectIDBySlug is the guard's slug lookup (ProjectSlugs) over the
// rig's projects; failSlugs makes it fail.
func (m *memConvDB) GetProjectIDBySlug(_ context.Context, a sqlc.GetProjectIDBySlugParams) (pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.slugLookups++
	if m.failSlugs {
		return pgtype.UUID{}, errStoreDown
	}
	// The rig's projects carry no organization: every one is the default
	// organization's, which is where a guard with no organization stores
	// resolves a slug.
	for id, p := range m.projects {
		if p.Slug == a.Slug && (p.OrganizationID == a.OrganizationID || (!p.OrganizationID.Valid && a.OrganizationID == db.DefaultOrganization())) {
			return id, nil
		}
	}
	return pgtype.UUID{}, pgx.ErrNoRows
}

func (m *memConvDB) tickLocked() pgtype.Timestamptz {
	m.clock = m.clock.Add(time.Second)
	return pgtype.Timestamptz{Time: m.clock, Valid: true}
}

func (m *memConvDB) CreateSession(_ context.Context, a sqlc.CreateSessionParams) (sqlc.Session, error) {
	m.runOnCreate()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.createSessionLocked(a)
}

// runOnCreate runs and clears onCreate.
func (m *memConvDB) runOnCreate() {
	m.mu.Lock()
	hook := m.onCreate
	m.onCreate = nil
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
}

func (m *memConvDB) createSessionLocked(a sqlc.CreateSessionParams) (sqlc.Session, error) {
	if _, ok := m.projects[a.ProjectID]; !ok {
		return sqlc.Session{}, fmt.Errorf("foreign key: no project %s", uuidString(a.ProjectID))
	}
	now := m.tickLocked()
	c := sqlc.Session{
		ID: a.ID, ProjectID: a.ProjectID, CreatedBy: a.CreatedBy, Title: a.Title, HarnessKind: a.HarnessKind,
		ProviderID: a.ProviderID, ProviderName: a.ProviderName, Model: a.Model, Status: a.Status,
		CreatedAt: now, UpdatedAt: now, Generation: 1, SingleReply: a.SingleReply, Unattended: a.Unattended,
		ImageID: a.ImageID, ImageReference: a.ImageReference, SubscriptionID: a.SubscriptionID,
	}
	m.convs[a.ID] = c
	m.ownerLocked(c)
	return c, nil
}

func (m *memConvDB) GetSession(_ context.Context, id pgtype.UUID) (sqlc.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getErr != nil {
		return sqlc.Session{}, m.getErr
	}
	c, ok := m.convs[id]
	if !ok {
		return c, pgx.ErrNoRows
	}
	return c, nil
}

func (m *memConvDB) ListSessionsByProject(_ context.Context, a sqlc.ListSessionsByProjectParams) ([]sqlc.ListSessionsByProjectRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.Session
	for _, c := range m.convs {
		if c.ProjectID != a.ProjectID || (a.CreatedBy.Valid && c.CreatedBy != a.CreatedBy.String) {
			continue
		}
		if a.Participant.Valid && !m.joinedLocked(a.Participant.String, c.ID) {
			continue
		}
		if a.Status.Valid && c.Status != a.Status.String {
			continue
		}
		if a.TopLevel && c.ParentSessionID.Valid {
			continue
		}
		// The keyset cursor: strictly after (updated_at, id) in the sort order.
		if a.BeforeUpdatedAt.Valid {
			at, id := c.UpdatedAt.Time, uuidString(c.ID)
			before := a.BeforeUpdatedAt.Time
			if !(at.Before(before) || (at.Equal(before) && id > uuidString(a.BeforeID))) {
				continue
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Time.Equal(out[j].UpdatedAt.Time) {
			return out[i].UpdatedAt.Time.After(out[j].UpdatedAt.Time)
		}
		return uuidString(out[i].ID) < uuidString(out[j].ID)
	})
	lo := min(int(a.RowOffset), len(out))
	hi := min(lo+int(a.RowLimit), len(out))
	rows := make([]sqlc.ListSessionsByProjectRow, 0, hi-lo)
	for _, c := range out[lo:hi] {
		lt, ended := m.lastEndedTurnLocked(c)
		rows = append(rows, sqlc.ListSessionsByProjectRow{
			ID: c.ID, ProjectID: c.ProjectID, CreatedBy: c.CreatedBy, Title: c.Title, HarnessKind: c.HarnessKind,
			ProviderID: c.ProviderID, ProviderName: c.ProviderName, Model: c.Model, Status: c.Status, Summary: c.Summary,
			CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, Generation: c.Generation, SingleReply: c.SingleReply,
			Unattended: c.Unattended, IdempotencyKey: c.IdempotencyKey, RequestHash: c.RequestHash, ImageID: c.ImageID,
			ImageReference: c.ImageReference, ParentSessionID: c.ParentSessionID, ParentToolCallID: c.ParentToolCallID, Depth: c.Depth,
			LastTurnEnded: ended, LastTurnSuccess: lt.Success, LastTurnFailure: lt.Failure, LastTurnError: lt.Error,
		})
	}
	return rows, nil
}

func (m *memConvDB) SetSessionStatus(_ context.Context, a sqlc.SetSessionStatusParams) (sqlc.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[a.ID]
	if !ok || c.Generation != a.Generation {
		return sqlc.Session{}, pgx.ErrNoRows
	}
	c.Status, c.Summary, c.UpdatedAt = a.Status, a.Summary, m.tickLocked()
	m.convs[a.ID] = c
	return c, nil
}

func (m *memConvDB) MarkRunningSessionsInterrupted(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.swept++
	var n int64
	for id, c := range m.convs {
		if c.Status == SessionRunning {
			// As the query: a single-reply one cannot be resumed (IMM-2222).
			status := SessionInterrupted
			if c.SingleReply {
				// A single-reply child is an orphan once its parent's run
				// died (IMM-2652).
				status = SessionFailed
			}
			c.Status, c.Generation, c.UpdatedAt = status, c.Generation+1, m.tickLocked()
			if !c.SingleReply {
				// As the query: summary.end_reason rollout (IMM-2635).
				var s map[string]any
				if len(c.Summary) > 0 {
					_ = json.Unmarshal(c.Summary, &s)
				}
				if s == nil {
					s = map[string]any{}
				}
				s["end_reason"] = SessionEndRollout
				c.Summary, _ = json.Marshal(s)
			}
			m.convs[id] = c
			n++
		}
	}
	return n, nil
}

// fencedLocked reports whether a write at gen to session id is
// refused, as the fenced queries refuse it. m.mu must be held.
func (m *memConvDB) fencedLocked(id pgtype.UUID, gen int64) bool {
	c, ok := m.convs[id]
	return !ok || c.Generation != gen
}

func (m *memConvDB) InsertSessionMessage(_ context.Context, a sqlc.InsertSessionMessageParams) (int64, error) {
	m.mu.Lock()
	gate := m.insertGate
	m.mu.Unlock()
	if gate != nil {
		gate(a)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fencedLocked(a.SessionID, a.Generation) {
		return 0, nil
	}
	if a.IdempotencyKey.Valid {
		// The partial unique index on (conversation_id, idempotency_key).
		for _, have := range m.messages[a.SessionID] {
			if have.IdempotencyKey.Valid && have.IdempotencyKey.String == a.IdempotencyKey.String {
				return 0, &pgconn.PgError{Code: "23505", ConstraintName: "session_messages_idempotency_key"}
			}
		}
	}
	m.messages[a.SessionID] = append(m.messages[a.SessionID], sqlc.SessionMessage{
		SessionID: a.SessionID, N: a.N, PromptID: a.PromptID, Prompt: a.Prompt, SentAt: a.SentAt, CreatedBy: a.CreatedBy,
		OutputSchema: a.OutputSchema, Queued: true, Temperature: a.Temperature, Fresh: a.Fresh, Attachments: a.Attachments,
		IdempotencyKey: a.IdempotencyKey, RequestHash: a.RequestHash,
	})
	return 1, nil
}

func (m *memConvDB) ConsumeSessionMessage(_ context.Context, a sqlc.ConsumeSessionMessageParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fencedLocked(a.SessionID, a.Generation) {
		return 0, nil
	}
	ms := m.messages[a.SessionID]
	var n int64
	for i := range ms {
		if ms[i].N == a.N && !ms[i].ConsumedAt.Valid {
			ms[i].ConsumedAt, ms[i].Queued = a.ConsumedAt, false
			n++
		}
	}
	return n, nil
}

// RedirectSession is the query of the same name. redirectNoRows is
// how many calls still answer no rows, as a resume claiming the row first
// would; redirects counts the writes that changed it.
func (m *memConvDB) RedirectSession(_ context.Context, a sqlc.RedirectSessionParams) (sqlc.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.redirectNoRows > 0 {
		m.redirectNoRows--
		return sqlc.Session{}, pgx.ErrNoRows
	}
	c, ok := m.convs[a.ID]
	if !ok || c.Generation != a.Generation || (!sessionInFlightStatus(c.Status) && !sessionResumable(c.Status)) {
		return sqlc.Session{}, pgx.ErrNoRows
	}
	c.ProviderID, c.ProviderName, c.Model = a.ProviderID, a.ProviderName, a.Model
	m.convs[a.ID] = c
	m.redirects++
	return c, nil
}

// SetSessionBranch is the query's: fenced on the generation, stored as sent.
func (m *memConvDB) SetSessionBranch(_ context.Context, a sqlc.SetSessionBranchParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failBranchWrite {
		return 0, errStoreDown
	}
	if m.fencedLocked(a.SessionID, a.Generation) {
		return 0, nil
	}
	if m.branches == nil {
		m.branches = map[pgtype.UUID]string{}
	}
	m.branches[a.SessionID] = a.Branch
	return 1, nil
}

// SetSessionPullRequest is the query's without the link check (the Postgres
// test covers that): fenced on the generation, the latest one kept.
func (m *memConvDB) SetSessionPullRequest(_ context.Context, a sqlc.SetSessionPullRequestParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fencedLocked(a.SessionID, a.Generation) {
		return 0, nil
	}
	if m.reportedPRs == nil {
		m.reportedPRs = map[pgtype.UUID]sqlc.SetSessionPullRequestParams{}
	}
	m.reportedPRs[a.SessionID] = a
	return 1, nil
}

// ListSessionPullRequests answers the rows a test set for ids.
func (m *memConvDB) ListSessionPullRequests(_ context.Context, ids []pgtype.UUID) ([]sqlc.ListSessionPullRequestsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ListSessionPullRequestsRow
	for _, id := range ids {
		if r, ok := m.pullRequests[id]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// ListSessionBranches is the query's: the non-empty branches of ids.
func (m *memConvDB) ListSessionBranches(_ context.Context, ids []pgtype.UUID) ([]sqlc.ListSessionBranchesRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failBranches {
		return nil, errStoreDown
	}
	var out []sqlc.ListSessionBranchesRow
	for _, id := range ids {
		if b := m.branches[id]; b != "" {
			out = append(out, sqlc.ListSessionBranchesRow{SessionID: id, Branch: b})
		}
	}
	return out, nil
}

func (m *memConvDB) SetSessionMessagePriority(_ context.Context, a sqlc.SetSessionMessagePriorityParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fencedLocked(a.SessionID, a.Generation) {
		return 0, nil
	}
	ms := m.messages[a.SessionID]
	var n int64
	for i := range ms {
		if ms[i].N == a.N && ms[i].Queued {
			ms[i].Priority = a.Priority
			n++
		}
	}
	return n, nil
}

// PrioritizeSessionMessage is the query of the same name: the message
// goes above every queued one, while the session is idle or
// interrupted.
func (m *memConvDB) PrioritizeSessionMessage(_ context.Context, a sqlc.PrioritizeSessionMessageParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.convs[a.SessionID]; !ok || !sessionResumable(c.Status) {
		return 0, nil
	}
	ms := m.messages[a.SessionID]
	var top int64
	for _, m := range ms {
		if m.Queued {
			top = max(top, m.Priority)
		}
	}
	var n int64
	for i := range ms {
		if ms[i].N == a.N && ms[i].Queued {
			ms[i].Priority = top + 1
			n++
		}
	}
	return n, nil
}

// CancelQueuedSessionMessage is the query of the same name: the message is
// settled as failed "cancelled", while the session is idle or interrupted.
func (m *memConvDB) CancelQueuedSessionMessage(_ context.Context, a sqlc.CancelQueuedSessionMessageParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.convs[a.SessionID]; !ok || !sessionResumable(c.Status) {
		return 0, nil
	}
	ms := m.messages[a.SessionID]
	var n int64
	for i := range ms {
		if ms[i].N == a.N && ms[i].Queued && !ms[i].CompletedAt.Valid {
			ms[i].Queued, ms[i].CompletedAt, ms[i].Error, ms[i].Failure = false, a.CompletedAt, a.Error, "cancelled"
			ms[i].Success = pgtype.Bool{Bool: false, Valid: true}
			n++
		}
	}
	return n, nil
}

func (m *memConvDB) UnqueueSessionMessages(_ context.Context, a sqlc.UnqueueSessionMessagesParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fencedLocked(a.SessionID, a.Generation) {
		return 0, nil
	}
	ms := m.messages[a.SessionID]
	var n int64
	for i := range ms {
		if ms[i].Queued {
			ms[i].Queued = false
			n++
		}
	}
	return n, nil
}

func (m *memConvDB) ListSessionsWithQueuedMessages(context.Context) ([]pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []pgtype.UUID
	for id, ms := range m.messages {
		if c, ok := m.convs[id]; !ok || c.SingleReply || (c.Status != SessionIdle && c.Status != SessionInterrupted) {
			continue
		}
		for _, msg := range ms {
			if msg.Queued {
				out = append(out, id)
				break
			}
		}
	}
	return out, nil
}

func (m *memConvDB) StartSessionMessage(_ context.Context, a sqlc.StartSessionMessageParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fencedLocked(a.SessionID, a.Generation) {
		return 0, nil
	}
	ms := m.messages[a.SessionID]
	var n int64
	for i := range ms {
		if ms[i].N == a.N && ms[i].TurnID == "" {
			ms[i].TurnID = a.TurnID
			n++
		}
	}
	return n, nil
}

func (m *memConvDB) CompleteSessionMessage(_ context.Context, a sqlc.CompleteSessionMessageParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fencedLocked(a.SessionID, a.Generation) {
		return 0, nil
	}
	ms := m.messages[a.SessionID]
	var n int64
	for i := range ms {
		if ms[i].N == a.N {
			ms[i].TurnID, ms[i].CompletedAt, ms[i].Success = a.TurnID, a.CompletedAt, a.Success
			ms[i].Error, ms[i].Failure, ms[i].StructuredOutput, ms[i].Reply = a.Error, a.Failure, a.StructuredOutput, a.Reply
			ms[i].Queued = false
			n++
		}
	}
	return n, nil
}

func (m *memConvDB) ListSessionMessages(_ context.Context, id pgtype.UUID) ([]sqlc.SessionMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fullReads++
	return append([]sqlc.SessionMessage(nil), m.messages[id]...), nil
}

// ListSessionMessagesSince mirrors the query (IMM-2456): the messages
// from the lowest n with the prompt id on, none when no message has it.
func (m *memConvDB) ListSessionMessagesSince(_ context.Context, a sqlc.ListSessionMessagesSinceParams) ([]sqlc.SessionMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sinceReads++
	ms := m.messages[a.SessionID]
	from := int32(-1)
	for _, msg := range ms {
		if msg.PromptID == a.Since && (from < 0 || msg.N < from) {
			from = msg.N
		}
	}
	var out []sqlc.SessionMessage
	for _, msg := range ms {
		if from >= 0 && msg.N >= from {
			out = append(out, msg)
		}
	}
	return out, nil
}

func (m *memConvDB) ListQueuedMessageSenders(_ context.Context, id pgtype.UUID) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.senderReads++
	var out []string
	for _, msg := range m.messages[id] {
		if msg.Queued {
			out = append(out, msg.CreatedBy)
		}
	}
	return out, nil
}

func (m *memConvDB) AppendSessionEvents(_ context.Context, a sqlc.AppendSessionEventsParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fencedLocked(a.SessionID, a.Generation) {
		return 0, nil
	}
	for i := range a.Seqs {
		for _, e := range m.events[a.SessionID] {
			if e.Seq == a.Seqs[i] {
				// The primary key: the whole batch fails.
				return 0, fmt.Errorf("duplicate key (conversation_id, seq) = %d", e.Seq)
			}
		}
	}
	for i := range a.Seqs {
		m.events[a.SessionID] = append(m.events[a.SessionID], sqlc.SessionEvent{
			SessionID: a.SessionID, Seq: a.Seqs[i], ReceivedAt: a.ReceivedAts[i], Kind: a.Kinds[i], Event: []byte(a.Events[i]),
		})
	}
	return int64(len(a.Seqs)), nil
}

func (m *memConvDB) ListSessionEventsAfter(_ context.Context, a sqlc.ListSessionEventsAfterParams) ([]sqlc.SessionEvent, error) {
	m.mu.Lock()
	hook := m.afterList
	m.afterList = nil
	m.listCalls++
	defer func() {
		m.mu.Unlock()
		if hook != nil {
			hook()
		}
	}()
	var out []sqlc.SessionEvent
	for _, e := range m.events[a.SessionID] {
		if e.Seq > a.After-m.eventOverlap && len(out) < int(a.RowLimit) {
			out = append(out, e)
		}
	}
	return out, nil
}

// ListSessionEventsBefore mirrors the SQL (IMM-2585): the anchor is the
// newest event before before_seq, the floor the newest event at or before
// anchor - window, and the rows the events between them, newest first.
func (m *memConvDB) ListSessionEventsBefore(_ context.Context, a sqlc.ListSessionEventsBeforeParams) ([]sqlc.SessionEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var anchor *sqlc.SessionEvent
	for i, e := range m.events[a.SessionID] {
		if e.Seq < a.BeforeSeq && e.Kind != "heartbeat" && (anchor == nil || e.Seq > anchor.Seq) {
			anchor = &m.events[a.SessionID][i]
		}
	}
	if anchor == nil {
		return nil, nil
	}
	bound := anchor.ReceivedAt.Time.Add(-time.Duration(a.WindowSeconds) * time.Second)
	// The floor is the seq of the newest event by (received_at, seq) at or before the bound, as the SQL orders it.
	var floor int64
	var floorAt time.Time
	for _, e := range m.events[a.SessionID] {
		if e.Seq >= a.BeforeSeq || e.Kind == "heartbeat" || e.ReceivedAt.Time.After(bound) {
			continue
		}
		if floor == 0 || e.ReceivedAt.Time.After(floorAt) || (e.ReceivedAt.Time.Equal(floorAt) && e.Seq > floor) {
			floor, floorAt = e.Seq, e.ReceivedAt.Time
		}
	}
	var out []sqlc.SessionEvent
	for _, e := range m.events[a.SessionID] {
		if e.Seq < a.BeforeSeq && e.Seq > floor && e.Kind != "heartbeat" {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq > out[j].Seq })
	if len(out) > int(a.RowLimit) {
		out = out[:a.RowLimit]
	}
	return out, nil
}

func (m *memConvDB) SessionHasEventsBefore(_ context.Context, a sqlc.SessionHasEventsBeforeParams) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.events[a.SessionID] {
		if e.Seq < a.BeforeSeq && e.Kind != "heartbeat" {
			return true, nil
		}
	}
	return false, nil
}

// GetSessionSubscriptionShare: the opt-in rows are in shares, keyed by session
// (IMM-2958); a session with none is not shared.
func (m *memConvDB) GetSessionSubscriptionShare(_ context.Context, id pgtype.UUID) (sqlc.SessionSubscriptionShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.shares[id]; ok {
		return s, nil
	}
	return sqlc.SessionSubscriptionShare{}, pgx.ErrNoRows
}

func (m *memConvDB) SetSessionSubscriptionShare(_ context.Context, a sqlc.SetSessionSubscriptionShareParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shares == nil {
		m.shares = map[pgtype.UUID]sqlc.SessionSubscriptionShare{}
	}
	if _, ok := m.shares[a.SessionID]; !ok {
		m.shares[a.SessionID] = sqlc.SessionSubscriptionShare{SessionID: a.SessionID, SharedBy: a.SharedBy}
	}
	return nil
}

func (m *memConvDB) DeleteSessionSubscriptionShare(_ context.Context, id pgtype.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.shares, id)
	return nil
}

func (m *memConvDB) LatestSessionContextUsage(_ context.Context, id pgtype.UUID) (sqlc.LatestSessionContextUsageRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out sqlc.LatestSessionContextUsageRow
	found := false
	for _, e := range m.events[id] {
		if e.Kind == contextUsageKind && (!found || e.Seq > out.Seq) {
			out, found = sqlc.LatestSessionContextUsageRow{Seq: e.Seq, ReceivedAt: e.ReceivedAt, Event: e.Event}, true
		}
	}
	if !found {
		return out, pgx.ErrNoRows
	}
	return out, nil
}

func (m *memConvDB) ResumeSession(_ context.Context, id pgtype.UUID) (sqlc.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.claims++
	c, ok := m.convs[id]
	if !ok || !sessionResumable(c.Status) {
		return sqlc.Session{}, pgx.ErrNoRows
	}
	c.Status, c.Generation, c.UpdatedAt = SessionRunning, c.Generation+1, m.tickLocked()
	m.convs[id] = c
	return c, nil
}

func (m *memConvDB) UnclaimSession(_ context.Context, a sqlc.UnclaimSessionParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[a.ID]
	if !ok || c.Generation != a.Generation || c.Generation <= 1 {
		return 0, nil
	}
	c.Status, c.Generation, c.UpdatedAt = a.Status, c.Generation-1, m.tickLocked()
	m.convs[a.ID] = c
	return 1, nil
}

// ReopenStoppedSession mirrors the query: idle at the next generation,
// only while the row is stopped, at the generation read, and not single-reply.
func (m *memConvDB) ReopenStoppedSession(_ context.Context, a sqlc.ReopenStoppedSessionParams) (sqlc.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[a.ID]
	if !ok || c.Generation != a.Generation || c.Status != SessionStopped || c.SingleReply {
		return sqlc.Session{}, pgx.ErrNoRows
	}
	c.Status, c.Summary, c.Generation, c.UpdatedAt = SessionIdle, a.Summary, c.Generation+1, m.tickLocked()
	m.convs[a.ID] = c
	return c, nil
}

// DismissSession mirrors the query: a stamp for a failed or interrupted
// session, no row for any other.
func (m *memConvDB) DismissSession(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[id]
	if !ok || (c.Status != SessionFailed && c.Status != SessionInterrupted) {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	if m.dismissals == nil {
		m.dismissals = map[pgtype.UUID]time.Time{}
	}
	m.dismissals[id] = m.tickLocked().Time
	return id, nil
}

// ListDismissedSessionIDs mirrors the query: a dismissal not older than
// the session's updated_at.
func (m *memConvDB) ListDismissedSessionIDs(_ context.Context, ids []pgtype.UUID) ([]pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []pgtype.UUID
	for _, id := range ids {
		at, ok := m.dismissals[id]
		if ok && !at.Before(m.convs[id].UpdatedAt.Time) {
			out = append(out, id)
		}
	}
	return out, nil
}

func (m *memConvDB) LastSessionEventSeq(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var last int64
	for _, e := range m.events[id] {
		last = max(last, e.Seq)
	}
	return last, nil
}

func (m *memConvDB) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.orgs[id]
	if !ok {
		return o, pgx.ErrNoRows
	}
	return o, nil
}

func (m *memConvDB) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.projects[id]
	if !ok {
		return p, pgx.ErrNoRows
	}
	return p, nil
}

func (m *memConvDB) ListProvidersOfProject(_ context.Context, id pgtype.UUID) ([]sqlc.ProjectProvider, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failProjectProviders {
		return nil, errStoreDown
	}
	return append([]sqlc.ProjectProvider(nil), m.providers[id]...), nil
}

func (m *memConvDB) ListClaudeSubscriptions(_ context.Context, owner string) ([]sqlc.UserClaudeSubscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSubs {
		return nil, errStoreDown
	}
	var out []sqlc.UserClaudeSubscription
	for _, r := range m.subRows {
		if r.OwnerUserID == owner {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memConvDB) GetUserSettings(_ context.Context, user string) (sqlc.UserSetting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSettings {
		return sqlc.UserSetting{}, errStoreDown
	}
	on, ok := m.userSubDefault[user]
	if !ok {
		return sqlc.UserSetting{}, pgx.ErrNoRows
	}
	return sqlc.UserSetting{UserID: user, LaunchOnSubscription: on}, nil
}

func (m *memConvDB) GetInstallSettings(context.Context) (sqlc.GetInstallSettingsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.installReads++
	if m.failInstall {
		return sqlc.GetInstallSettingsRow{}, errStoreDown
	}
	if m.install == nil {
		return sqlc.GetInstallSettingsRow{}, pgx.ErrNoRows
	}
	return *m.install, nil
}

func (m *memConvDB) GetOrganizationSettings(_ context.Context, org pgtype.UUID) (sqlc.GetOrganizationSettingsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.orgReads++
	m.orgAsked = org
	if m.failOrg {
		return sqlc.GetOrganizationSettingsRow{}, errStoreDown
	}
	if m.orgDefault == nil {
		return sqlc.GetOrganizationSettingsRow{}, pgx.ErrNoRows
	}
	return *m.orgDefault, nil
}

func (m *memConvDB) ListProviderChoices(_ context.Context, org pgtype.UUID) ([]sqlc.ListProviderChoicesRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failChoices {
		return nil, errStoreDown
	}
	if !m.providerVisible(org) {
		return nil, nil
	}
	return append([]sqlc.ListProviderChoicesRow(nil), m.choices...), nil
}

func (m *memConvDB) eventCount(id string) int {
	var u pgtype.UUID
	_ = u.Scan(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.events[u])
}

// everything is every stored byte, for the credential check.
func (m *memConvDB) everything() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	for _, es := range m.events {
		for _, e := range es {
			b.Write(e.Event)
		}
	}
	for _, c := range m.convs {
		b.Write(c.Summary)
	}
	return b.String()
}

// domainGrants allows exactly the "domain|object|action" entries it holds,
// whoever the subject.
type domainGrants struct {
	mu      sync.Mutex
	allowed map[string]bool
	// perSub, when a subject has an entry, replaces allowed for that subject
	// (IMM-2606: tests of who may do what in a shared session).
	perSub map[string]map[string]bool
	// bound are subjects bound to a role who have no perSub entry (IMM-2607:
	// SubjectsIn lists them with the perSub ones).
	bound []string
	// listErr, when set, is what SubjectsIn answers.
	listErr error
	// scoped, when set, replaces allowed for every subject without a perSub
	// entry: the keys are "project|organization|object|action" of the
	// db.Scope asked about, so a test can tell one organization from
	// another and from the install tier (IMM-2742).
	scoped map[string]bool
}

// SubjectsIn is every subject the fake knows: the perSub ones and bound.
func (g *domainGrants) SubjectsIn(db.Scope) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.listErr != nil {
		return nil, g.listErr
	}
	out := append([]string(nil), g.bound...)
	for s := range g.perSub {
		out = append(out, s)
	}
	return out, nil
}

func (g *domainGrants) Authorize(sub string, scope db.Scope, object, action string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := scopeProject(scope) + "|" + object + "|" + action
	if m, ok := g.perSub[sub]; ok {
		return m[key], nil
	}
	if g.scoped != nil {
		project := scope.Project
		if project == db.Global {
			project = ""
		}
		return g.scoped[project+"|"+scope.Organization+"|"+object+"|"+action], nil
	}
	return g.allowed[key], nil
}

// setFor gives one subject its own grants.
func (g *domainGrants) setFor(sub string, allowed map[string]bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.perSub == nil {
		g.perSub = map[string]map[string]bool{}
	}
	g.perSub[sub] = allowed
}

// setScoped is set for scoped.
func (g *domainGrants) setScoped(scoped map[string]bool) {
	g.mu.Lock()
	g.scoped = scoped
	g.mu.Unlock()
}

func (g *domainGrants) set(allowed map[string]bool) {
	g.mu.Lock()
	g.allowed = allowed
	g.mu.Unlock()
}

// The four session permissions, as cmd/huddle-go registers them.
var (
	// activityCountsRead is the Admin's Activity counts (IMM-2252).
	activityCountsRead = Permission{Resource: ActivityCounts, Verb: Read}
	convCreate         = Permission{Resource: AgentConversations, Verb: Create}
	convRead           = Permission{Resource: AgentConversations, Verb: Read}
	msgCreate          = Permission{Resource: AgentMessages, Verb: Create}
	reqPatch           = Permission{Resource: Requests, Verb: Patch}
	msgRead            = Permission{Resource: AgentMessages, Verb: Read}
	// promptAnswer answers permission prompts (IMM-2011).
	promptAnswer = Permission{Resource: PermissionPrompts, Verb: Answer}
	// The project's always-allow rules (IMM-2417).
	rulesRead   = Permission{Resource: PermissionRules, Verb: Read}
	rulesCreate = Permission{Resource: PermissionRules, Verb: Create}
	rulesDelete = Permission{Resource: PermissionRules, Verb: Delete}
	// convDelete deletes sessions (IMM-2449).
	convDelete = Permission{Resource: AgentConversations, Verb: Delete}
	// convPatch renames a session (IMM-2610).
	convPatch = Permission{Resource: AgentConversations, Verb: Patch}
)

// grantsIn is every permission in perms, held in the project domain.
func grantsIn(project string, perms ...Permission) map[string]bool {
	out := map[string]bool{}
	for _, p := range perms {
		out[project+"|"+string(p.Resource)+"|"+string(p.Verb)] = true
	}
	return out
}

type convAPIRig struct {
	db  *memConvDB
	api *SessionAPI
	// resolver is the subscription egress rig's resolver (IMM-2958).
	resolver *subResolver
	launcher *fakeLabLauncher
	plan     *sessionPlan
	authz    *domainGrants
	// tokens holds the project tokens bearer requests resolve against
	// (IMM-2149); the router authorizes them with the real role table.
	tokens *memTokens
	h      http.Handler
	logs   *lockedLog
	// sessions is the session store the router reads the cookie from.
	sessions *memStore
	// project and other are two projects; provider is a provider that
	// allows claude-test and claude-other.
	project, other, provider string
	// second is another provider with the same models (IMM-2027).
	second string
	// stop ends the runner's base context, as the server shutting down.
	stop     context.CancelFunc
	bodiesMu sync.Mutex
	bodies   []string
	// noInline makes the provider's inline_attachments false (IMM-2220).
	noInline atomic.Bool
	// limit is the provider's concurrency limit (IMM-2017), nil for none.
	limit atomic.Pointer[int32]
}

func newConvAPIRig(t *testing.T, plan *sessionPlan) *convAPIRig {
	t.Helper()
	return newConvAPIRigWith(t, plan, nil)
}

// newConvAPIRigWith is newConvAPIRig with sessions launched through
// launcher instead of the rig's fake one, when it is set.
func newConvAPIRigWith(t *testing.T, plan *sessionPlan, launcher LabLauncher) *convAPIRig {
	t.Helper()
	if plan == nil {
		plan = &sessionPlan{}
	}
	rig := &convAPIRig{db: newMemConvDB(), plan: plan, launcher: &fakeLabLauncher{onPrompt: plan.answer}, logs: &lockedLog{}, sessions: newMemStore()}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	var pids [2]pgtype.UUID
	for i := range pids {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		pids[i] = id
		rig.db.projects[id] = sqlc.Project{ID: id, Slug: fmt.Sprintf("p%d", i), Name: fmt.Sprintf("P%d", i)}
	}
	rig.project, rig.other = uuidString(pids[0]), uuidString(pids[1])
	provID, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.provider = uuidString(provID)
	secondID, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.second = uuidString(secondID)
	rig.db.providerNames["Claude"] = provID
	rig.db.choices = []sqlc.ListProviderChoicesRow{{ID: provID, Name: "Claude", AllowedModels: []byte(`["claude-test","claude-other"]`)}}
	provider := sqlc.Provider{ID: provID, Name: "Claude", Kind: string(KindAnthropicAPIKey),
		BaseUrl: "https://api.anthropic.com", AllowedModels: []byte(`["claude-test","claude-other"]`)}
	rig.api = &SessionAPI{q: rig.db, runner: newSessionRunner(rig.db, log), log: log}
	rig.api.runner.flushEvery = 5 * time.Millisecond
	// The lab's plan without Postgres: the same harness check, provider
	// lookup and LabEnv (which checks the provider allows the model).
	rig.api.plan = func(_ context.Context, org pgtype.UUID, c LabConfig) (labPlan, error) {
		if c.Harness != LabHarnessClaude {
			return labPlan{}, fmt.Errorf("unexpected harness %q", c.Harness)
		}
		if (c.ProviderID != rig.provider && c.ProviderID != rig.second) || !rig.db.providerVisible(org) {
			return labPlan{}, errNoSuchProvider()
		}
		c.Model = strings.TrimSpace(c.Model)
		env, err := LabEnv(provider, []byte(convSecret), c.Model)
		if err != nil {
			return labPlan{}, labEnvError(err)
		}
		provider := provider
		if c.ProviderID == rig.second {
			provider.ID, provider.Name = secondID, "Second"
		}
		provider.InlineAttachments = !rig.noInline.Load()
		provider.ConcurrencyLimit = rig.limit.Load()
		return labPlan{cfg: c, provider: provider, env: env, secret: []byte(convSecret),
			harness: LabHarness{Image: "registry.invalid/harness:1"}}, nil
	}
	rig.authz = &domainGrants{}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, reqPatch))
	rig.tokens = newMemTokens()
	r := NewRouter("t", "0").WithAuth(rig.sessions, rig.authz).WithTokens(rig.tokens, roleTable{}).WithProjectSlugs(rig.db).WithLog(log)
	for _, err := range []error{
		Register(r, Operation{OperationID: "create", Method: http.MethodPost, Path: ConversationsPath, Permission: InProject(convCreate), DefaultStatus: http.StatusCreated}, rig.api.Create),
		Register(r, op(http.MethodGet, ConversationsPath, InProject(convRead)), rig.api.List),
		// The Activity listing (IMM-2153): Authenticated and filtered by the
		// caller's readable projects (IMM-2251), as cmd/huddle-go registers it.
		Register(r, op(http.MethodGet, ActivityPath, Authenticated), rig.api.Activity),
		Register(r, op(http.MethodGet, ActivityCountsPath, activityCountsRead), rig.api.ActivityCounts),
		// The request queue (IMM-2024), Authenticated like Activity.
		Register(r, op(http.MethodGet, RequestsPath, Authenticated), rig.api.Requests),
		Register(r, op(http.MethodGet, ProjectProvidersPath, InProject(convCreate)), rig.api.ListProviders),
		Register(r, op(http.MethodGet, ConversationPath, InProject(convRead)), rig.api.Get),
		Register(r, Operation{OperationID: "send", Method: http.MethodPost, Path: ConversationMessagesPath, Permission: InProject(msgCreate), DefaultStatus: http.StatusAccepted}, rig.api.SendMessage),
		Register(r, op(http.MethodGet, ConversationEventsPath, InProject(msgRead)), rig.api.Events),
		Register(r, op(http.MethodPut, ConversationReadPath, InProject(convRead)), rig.api.MarkRead),
		Register(r, Operation{OperationID: "stream", Method: http.MethodGet, Path: ConversationEventsStreamPath, Permission: InProject(msgRead), EventStream: true}, rig.api.StreamEvents),
		Register(r, op(http.MethodPost, ConversationStopPath, InProject(msgCreate)), rig.api.Stop),
		Register(r, op(http.MethodPost, ConversationResumePath, InProject(msgCreate)), rig.api.Resume),
		Register(r, op(http.MethodPost, ConversationRestartPath, InProject(msgCreate)), rig.api.Restart),
		Register(r, op(http.MethodPut, ConversationModelPath, InProject(msgCreate)), rig.api.ChangeModel),
		Register(r, op(http.MethodPut, ConversationImagePath, InProject(msgCreate)), rig.api.ChangeImage),
		Register(r, op(http.MethodGet, ConversationGoalPath, InProject(msgRead)), rig.api.GetGoal),
		Register(r, op(http.MethodPut, ConversationGoalPath, InProject(msgCreate)), rig.api.SetGoal),
		Register(r, op(http.MethodDelete, ConversationGoalPath, InProject(msgCreate)), rig.api.ClearGoal),
		Register(r, op(http.MethodPost, ConversationGoalProposalApprovePath, InProject(msgCreate)), rig.api.ApproveGoalProposal),
		Register(r, op(http.MethodPost, ConversationGoalProposalRejectPath, InProject(msgCreate)), rig.api.RejectGoalProposal),
		Register(r, op(http.MethodPost, ConversationDismissPath, InProject(msgCreate)), rig.api.Dismiss),
		Register(r, op(http.MethodPut, ConversationSubscriptionSharePath, InProject(msgCreate)), rig.api.ShareSubscription),
		Register(r, op(http.MethodDelete, ConversationSubscriptionSharePath, InProject(msgCreate)), rig.api.UnshareSubscription),
		Register(r, Operation{OperationID: "cancel-turn", Method: http.MethodPost, Path: ConversationCancelTurnPath, Permission: InProject(msgCreate), DefaultStatus: http.StatusAccepted}, rig.api.CancelTurn),
		Register(r, Operation{OperationID: "compact", Method: http.MethodPost, Path: ConversationCompactPath, Permission: InProject(msgCreate), DefaultStatus: http.StatusAccepted}, rig.api.Compact),
		Register(r, Operation{OperationID: "dismiss-agent", Method: http.MethodPost, Path: ConversationAgentDismissPath, Permission: InProject(msgCreate)}, rig.api.DismissAgent),
		Register(r, op(http.MethodDelete, ConversationPath, InProject(convDelete)), rig.api.Delete),
		Register(r, op(http.MethodPatch, ConversationPath, InProject(convPatch)), rig.api.Rename),
		Register(r, op(http.MethodDelete, ConversationsPath, InProject(convDelete)), rig.api.DeleteMany),
		Register(r, op(http.MethodPost, ConversationMessageProcessNextPath, InProject(reqPatch)), rig.api.ProcessNext),
		Register(r, op(http.MethodPost, ConversationMessageRedirectPath, InProject(reqPatch)), rig.api.Redirect),
		Register(r, op(http.MethodPost, ConversationMessageSendNowPath, InProject(reqPatch)), rig.api.SendNow),
		Register(r, op(http.MethodPost, ConversationMessageCancelPath, InProject(reqPatch)), rig.api.CancelQueued),
		Register(r, op(http.MethodPost, ConversationPermissionPath, InProject(promptAnswer)), rig.api.AnswerPermission),
		Register(r, op(http.MethodPost, ConversationAlwaysAllowPath, InProject(rulesCreate)), rig.api.AlwaysAllow),
		Register(r, Operation{OperationID: "create-rule", Method: http.MethodPost, Path: ProjectPermissionRulesPath, Permission: InProject(rulesCreate), DefaultStatus: http.StatusCreated}, rig.api.CreatePermissionRule),
		Register(r, op(http.MethodGet, ProjectPermissionRulesPath, InProject(rulesRead)), rig.api.ListPermissionRules),
		Register(r, op(http.MethodDelete, ProjectPermissionRulePath, InProject(rulesDelete)), rig.api.DeletePermissionRule),
		Register(r, op(http.MethodPut, ConversationPermissionModePath, InProject(promptAnswer)), rig.api.SetSessionPermissionMode),
		Register(r, op(http.MethodGet, ProjectPermissionModePath, InProject(rulesRead)), rig.api.GetProjectPermissionMode),
		Register(r, op(http.MethodPut, ProjectPermissionModePath, InProject(promptAnswer)), rig.api.SetProjectPermissionMode),
		Register(r, op(http.MethodDelete, ProjectPermissionModePath, InProject(promptAnswer)), rig.api.ClearProjectPermissionMode),
		Register(r, op(http.MethodPost, ConversationQuestionPath, InProject(msgCreate)), rig.api.AnswerQuestion),
		// The participants model (IMM-2606).
		Register(r, op(http.MethodGet, ConversationParticipantsPath, InProject(convRead)), rig.api.ListParticipants),
		Register(r, Operation{OperationID: "invite", Method: http.MethodPost, Path: ConversationParticipantsPath, Permission: InProject(msgCreate), DefaultStatus: http.StatusCreated}, rig.api.InviteParticipant),
		Register(r, op(http.MethodPost, ConversationParticipantJoinPath, InProject(convRead)), rig.api.JoinSession),
		Register(r, op(http.MethodPost, ConversationParticipantDismissPath, InProject(convRead)), rig.api.DismissInvitation),
		Register(r, op(http.MethodPost, ConversationParticipantLeavePath, InProject(convRead)), rig.api.LeaveSession),
		Register(r, op(http.MethodDelete, ConversationParticipantPath, InProject(msgCreate)), rig.api.RemoveParticipant),
		Register(r, op(http.MethodGet, SessionInvitationsPath, Authenticated), rig.api.ListSessionInvitations),
		Register(r, op(http.MethodGet, ProjectMembersPath, InProject(convRead)), rig.api.ListProjectMembers),
		// Three routes that are not sessions, for the token tests: a
		// project route, a global one and an Authenticated one.
		Register(r, op(http.MethodGet, ProjectPath, InProject(Permission{Resource: Projects, Verb: Read})), okHandler),
		Register(r, op(http.MethodGet, ProvidersPath, Permission{Resource: Providers, Verb: Read}), okHandler),
		Register(r, op(http.MethodGet, MePath, Authenticated), okHandler),
		// The project list's permission (IMM-2179), which lets a token in.
		Register(r, op(http.MethodGet, ProjectsPath, Authenticated), okHandler),
		// A plain handler on a project path, echoing the {projectID} it
		// is handed, for the slug tests (slugs_test.go).
		RegisterHandler(r, op(http.MethodGet, rawProjectPath, InProject(convRead)), http.HandlerFunc(echoProjectParam)),
		// Last: every /conversations route above, also at /sessions (IMM-2661).
		rig.api.RegisterSessionAliases(r),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	if err := NewStreamReauth(r.Access, rig.sessions, rig.api); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rig.stop = cancel
	var l LabLauncher = rig.launcher
	if launcher != nil {
		l = launcher
	}
	if err := rig.api.Start(ctx, l); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		rig.api.Wait()
		rig.bodiesMu.Lock()
		all := strings.Join(rig.bodies, "\n")
		rig.bodiesMu.Unlock()
		if strings.Contains(all+rig.db.everything()+rig.logs.String(), convSecret) {
			t.Error("the credential was served, stored or logged")
		}
	})
	return rig
}

func (rig *convAPIRig) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	rig.bodiesMu.Lock()
	rig.bodies = append(rig.bodies, rec.Body.String())
	rig.bodiesMu.Unlock()
	return rec
}

func convPath(tmpl, project, session string) string {
	p := strings.Replace(tmpl, "{"+ProjectIDParam+"}", project, 1)
	return strings.Replace(p, "{conversationID}", session, 1)
}

// sessionPath is convPath for a template of either family.
func sessionPath(tmpl, project, id string) string {
	return strings.Replace(convPath(tmpl, project, id), "{sessionID}", id, 1)
}

func createBody(provider, model, message string) string {
	b, _ := json.Marshal(map[string]string{"provider_id": provider, "model": model, "message": message, "title": "First"})
	return string(b)
}

// create starts a session in the rig's project and fails unless 201.
func (rig *convAPIRig) create(t *testing.T, message string) Conversation {
	t.Helper()
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", message))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Conversation
}

func (rig *convAPIRig) get(t *testing.T, id string) ConversationOutput {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ConversationPath, rig.project, id), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out
}

// waitTurns waits until n messages' turns have completed and the
// session is idle.
func (rig *convAPIRig) waitTurns(t *testing.T, id string, n int) ConversationOutput {
	t.Helper()
	var out ConversationOutput
	waitUntil(t, fmt.Sprintf("%d turns completed", n), func() bool {
		out = rig.get(t, id)
		done := 0
		for _, m := range out.Body.Messages {
			if m.CompletedAt != nil {
				done++
			}
		}
		return done == n && out.Body.Conversation.Status == SessionIdle
	})
	return out
}

func (rig *convAPIRig) send(t *testing.T, id, message string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"message": message})
	return rig.do(t, http.MethodPost, convPath(ConversationMessagesPath, rig.project, id), string(b))
}

// TestSessionAPILifecycle: create answers 201 running on the
// project's volumes with the caller as creator; the first message's turn
// completes and the session goes idle; a follow-up answers 202 with
// the next prompt id; list and get show it; stop answers stopped, and after
// it a message and a second stop answer 409. Turn 1 is held open until the
// test completes it, so create's running status is not a race against the
// fake harness answering.
func TestSessionAPILifecycle(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	c := rig.create(t, "hello")
	if c.Status != SessionRunning || c.ProjectID != rig.project || c.CreatedBy != testSub ||
		c.Harness != LabHarnessClaude || c.Model != "claude-test" || c.ProviderName != "Claude" ||
		c.ProviderID == nil || *c.ProviderID != rig.provider || c.Title != "First" {
		t.Errorf("created = %+v", c)
	}
	waitUntil(t, "launch", func() bool { return len(rig.launcher.all()) == 1 })
	if spec := rig.launcher.all()[0].spec; spec.ProjectID != rig.project || spec.Scratch {
		t.Errorf("launch spec ProjectID=%q Scratch=%v, want the project's volumes", spec.ProjectID, spec.Scratch)
	}
	// Release turn 1: answer it and complete it, as the plan would have.
	sess := rig.launcher.all()[0]
	pid := "conv-" + c.ID + "-1"
	waitUntil(t, "prompt 1 sent", func() bool { return len(sess.promptList()) == 1 })
	sess.send(
		agentEvent("main", rig.plan.next(), &harnessv1.Message{Text: "answer 1"}),
		agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: pid, Success: true}),
	)
	out := rig.waitTurns(t, c.ID, 1)
	if out.Body.Conversation.Status != SessionIdle {
		t.Errorf("status after turn 1 = %s, want idle", out.Body.Conversation.Status)
	}
	if m := out.Body.Messages[0]; m.N != 1 || m.Message != "hello" || m.PromptID != "conv-"+c.ID+"-1" || m.Success == nil || !*m.Success {
		t.Errorf("first message = %+v", m)
	}
	if out.Body.View == nil {
		t.Error("view = null, want the live view while in flight")
	}

	rec := rig.send(t, c.ID, "again")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	var sent SendConversationMessageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &sent.Body); err != nil {
		t.Fatal(err)
	}
	if sent.Body.Message.N != 2 || sent.Body.Message.PromptID != "conv-"+c.ID+"-2" || sent.Body.Message.Message != "again" {
		t.Errorf("sent = %+v", sent.Body.Message)
	}
	rig.waitTurns(t, c.ID, 2)

	rec = rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.project, "")+"?limit=10", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var list ListConversationsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &list.Body); err != nil {
		t.Fatal(err)
	}
	if len(list.Body.Sessions) != 1 || list.Body.Sessions[0].ID != c.ID {
		t.Errorf("list = %+v, want the one session", list.Body.Sessions)
	}

	rec = rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, c.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("stop = %d: %s", rec.Code, rec.Body)
	}
	var stopped ConversationOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &stopped.Body); err != nil {
		t.Fatal(err)
	}
	s := stopped.Body.Conversation
	if s.Status != SessionStopped || s.Summary == nil || s.Summary.EndReason != LabEndStopped || s.Summary.Messages != 2 {
		t.Errorf("stopped = %+v summary %+v", s, s.Summary)
	}
	if len(stopped.Body.Messages) != 2 || stopped.Body.View != nil {
		t.Errorf("stopped messages = %d view = %v, want 2 stored and no view", len(stopped.Body.Messages), stopped.Body.View)
	}
	if rec := rig.send(t, c.ID, "late"); rec.Code != http.StatusConflict {
		t.Errorf("send after stop = %d, want 409", rec.Code)
	}
	if rec := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, c.ID), ""); rec.Code != http.StatusConflict {
		t.Errorf("second stop = %d, want 409", rec.Code)
	}
	if rig.db.swept != 1 {
		t.Errorf("startup sweep ran %d times, want 1", rig.db.swept)
	}
}

// TestSessionAPICreateAnswersFirstMessage (IMM-2198): create answers
// the first message beside the session, as stored: n 1, the prompt id
// its turn carries, its text, its sender and, for a structured create, its
// schema. It is queued, since the harness has not said Hello, and the
// prompt id is the one the harness is then sent and the stored message
// keeps. Turn 1 is held open so the message is still in flight.
func TestSessionAPICreateAnswersFirstMessage(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hello"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 2 || raw["conversation"] == nil || raw["message"] == nil {
		t.Fatalf("create body keys = %v, want session and message", raw)
	}
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	c, m := created.Body.Conversation, created.Body.Message
	pid := "conv-" + c.ID + "-1"
	if m.N != 1 || m.PromptID != pid || m.Message != "hello" || m.CreatedBy != testSub || !m.Queued ||
		m.CompletedAt != nil || m.Success != nil || string(m.OutputSchema) != "null" || m.SentAt.IsZero() {
		t.Errorf("first message = %+v, want n 1, %s, hello, by %s, queued, open, unstructured", m, pid, testSub)
	}
	waitUntil(t, "prompt 1 sent", func() bool {
		ss := rig.launcher.all()
		return len(ss) == 1 && len(ss[0].promptList()) == 1
	})
	if got := rig.launcher.all()[0].promptList()[0]; got != m.PromptID+"|hello" {
		t.Errorf("harness was sent prompt %q, create answered %q", got, m.PromptID)
	}
	if got := rig.get(t, c.ID).Body.Messages; len(got) != 1 || got[0].PromptID != m.PromptID || !got[0].SentAt.Equal(m.SentAt) {
		t.Errorf("stored messages = %+v, want the one create answered", got)
	}

	// A structured create answers the schema on its first message.
	b, _ := json.Marshal(map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "count", "output_schema": json.RawMessage(`{"type":"object"}`)})
	rec = rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(b))
	if rec.Code != http.StatusCreated {
		t.Fatalf("structured create = %d: %s", rec.Code, rec.Body)
	}
	created = ConversationCreatedOutput{}
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	if m := created.Body.Message; string(m.OutputSchema) != `{"type":"object"}` || m.PromptID != "conv-"+created.Body.Conversation.ID+"-1" {
		t.Errorf("structured first message = %+v", m)
	}
}

// TestSessionAPISendWhileTurnInFlight: the first message's turn never
// TestSessionAPISendWhileTurnInFlight: a follow-up mid-turn answers
// 202 with the next n and queued, is not sent while the turn is open, and
// is sent once it completes (IMM-2017). The session stays running
// meanwhile.
func TestSessionAPISendWhileTurnInFlight(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	h := newSerialHarness(func(id string) bool { return strings.HasSuffix(id, "-1") })
	h.install(rig.launcher)
	c := rig.create(t, "hello")
	waitUntil(t, "first prompt", func() bool {
		ss := rig.launcher.all()
		return len(ss) == 1 && len(ss[0].promptList()) == 1
	})
	rec := rig.send(t, c.ID, "meanwhile")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("send mid-turn = %d %s, want 202", rec.Code, rec.Body)
	}
	var sent SendConversationMessageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &sent.Body); err != nil {
		t.Fatal(err)
	}
	if m := sent.Body.Message; m.N != 2 || !m.Queued || m.TurnID != "" {
		t.Errorf("message = %+v, want n 2, queued", m)
	}
	// Sent to the harness at once (IMM-2209), queued until the agent
	// takes it in.
	s := rig.launcher.all()[0]
	if p := s.promptList(); len(p) != 2 || p[1] != "conv-"+c.ID+"-2|meanwhile" {
		t.Errorf("prompts = %v, want the second sent mid-turn", p)
	}
	got := rig.get(t, c.ID).Body
	if got.Conversation.Status != SessionRunning || len(got.Messages) != 2 || got.Messages[0].Queued || !got.Messages[1].Queued ||
		got.Messages[0].ConsumedAt == nil || got.Messages[1].ConsumedAt != nil {
		t.Errorf("mid-turn: status %s messages %+v, want running, the second queued", got.Conversation.Status, got.Messages)
	}
	// The first turn completes; the harness runs the second, which
	// completes at once.
	h.complete(s)
	out := rig.waitTurns(t, c.ID, 2)
	for _, m := range out.Body.Messages {
		if m.Queued || m.ConsumedAt == nil {
			t.Errorf("message %d after its turn: queued %v consumed_at %v", m.N, m.Queued, m.ConsumedAt)
		}
	}
}

// TestSessionAPIEventsPageByCursor: pages of two follow on from
// next_after_seq, cover every stored event once in seq order, and an empty
// page returns the cursor unchanged.
func TestSessionAPIEventsPageByCursor(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{tools: map[int]int{1: 3}})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	// waitTurns reads the runner's live state; the events reach the store
	// on the writer's next flush.
	waitUntil(t, "events stored", func() bool { return rig.db.eventCount(c.ID) >= 5 })
	stored := rig.db.eventCount(c.ID)
	var seqs []int64
	after := int64(0)
	for range 100 {
		rec := rig.do(t, http.MethodGet, convPath(ConversationEventsPath, rig.project, c.ID)+fmt.Sprintf("?after_seq=%d&limit=2", after), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("events = %d: %s", rec.Code, rec.Body)
		}
		var page ListConversationEventsOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &page.Body); err != nil {
			t.Fatal(err)
		}
		if len(page.Body.Events) > 2 {
			t.Fatalf("page of %d events, want at most 2", len(page.Body.Events))
		}
		if len(page.Body.Events) == 0 {
			if page.Body.NextAfterSeq != after {
				t.Errorf("empty page next_after_seq = %d, want %d", page.Body.NextAfterSeq, after)
			}
			break
		}
		for _, e := range page.Body.Events {
			seqs = append(seqs, e.Seq)
			if e.Event == nil || e.Kind == "" {
				t.Errorf("event %d = %+v, want a kind and a body", e.Seq, e)
			}
		}
		after = page.Body.NextAfterSeq
	}
	if len(seqs) != stored {
		t.Errorf("paged %d events, want %d", len(seqs), stored)
	}
	for i, s := range seqs {
		if s != int64(i+1) {
			t.Fatalf("seqs = %v, want 1..%d", seqs, stored)
		}
	}
}

// TestSessionAPIEventsPageByteBudget (IMM-2409): a page stops adding
// events once it passes eventsPageBudget, always holds at least one, sets
// has_more, and next_after_seq lets the client cover every event once.
func TestSessionAPIEventsPageByteBudget(t *testing.T) {
	// Serial: sets the package variable eventsPageBudget.
	rig := newConvAPIRig(t, &sessionPlan{tools: map[int]int{1: 3}})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	waitUntil(t, "events stored", func() bool { return rig.db.eventCount(c.ID) >= 5 })
	// The turn can still be storing events when it reads as finished, so take
	// the count only once it has held for a moment. The wait is the
	// measurement: a poll would return at the first count and miss a later one.
	stored := rig.db.eventCount(c.ID)
	for settled := time.Now(); time.Since(settled) < 300*time.Millisecond; {
		if n := rig.db.eventCount(c.ID); n != stored {
			stored, settled = n, time.Now()
		}
		time.Sleep(10 * time.Millisecond)
	}
	get := func(after int64, limit int) ListConversationEventsOutput {
		rec := rig.do(t, http.MethodGet, convPath(ConversationEventsPath, rig.project, c.ID)+fmt.Sprintf("?after_seq=%d&limit=%d", after, limit), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("events = %d: %s", rec.Code, rec.Body)
		}
		var page ListConversationEventsOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &page.Body); err != nil {
			t.Fatal(err)
		}
		return page
	}
	old := eventsPageBudget
	t.Cleanup(func() { eventsPageBudget = old })

	// Under the default budget a short page is whole and has no more.
	if p := get(0, 1000); len(p.Body.Events) != stored || p.Body.HasMore {
		t.Fatalf("default budget: %d events (want %d), has_more %v", len(p.Body.Events), stored, p.Body.HasMore)
	}

	// A budget below one event still returns one, and pages cover all.
	eventsPageBudget = 1
	var seqs []int64
	after := int64(0)
	for range stored + 2 {
		p := get(after, 1000)
		if len(p.Body.Events) == 0 {
			break
		}
		if len(p.Body.Events) != 1 {
			t.Fatalf("budget 1: page of %d events, want 1", len(p.Body.Events))
		}
		if stored > len(seqs)+1 && !p.Body.HasMore {
			t.Fatalf("budget 1: has_more false with events left (seq %d)", p.Body.Events[0].Seq)
		}
		seqs = append(seqs, p.Body.Events[0].Seq)
		after = p.Body.NextAfterSeq
	}
	if len(seqs) != stored {
		t.Fatalf("paged %d events, want %d (%v)", len(seqs), stored, seqs)
	}
	for i, sq := range seqs {
		if sq != int64(i+1) {
			t.Fatalf("seqs = %v", seqs)
		}
	}

	// The budget is a boundary: exactly the first two events fit, one byte
	// less does not.
	rig.db.mu.Lock()
	ev := rig.db.events[mustUUID(t, c.ID)]
	two := len(ev[0].Event) + len(ev[1].Event) + 2*eventEnvelopeBytes
	rig.db.mu.Unlock()
	eventsPageBudget = two
	if p := get(0, 1000); len(p.Body.Events) != 2 || !p.Body.HasMore || p.Body.NextAfterSeq != 2 {
		t.Errorf("budget = two events: %d events, has_more %v, next %d", len(p.Body.Events), p.Body.HasMore, p.Body.NextAfterSeq)
	}
	eventsPageBudget = two - 1
	if p := get(0, 1000); len(p.Body.Events) != 1 {
		t.Errorf("budget one byte short: %d events, want 1", len(p.Body.Events))
	}
	// A full page by limit says more may follow.
	eventsPageBudget = old
	if p := get(0, 2); len(p.Body.Events) != 2 || !p.Body.HasMore {
		t.Errorf("limit 2: %d events, has_more %v", len(p.Body.Events), p.Body.HasMore)
	}
}

// TestSessionAPIOtherProjectIs404: a session is found only
// through its own project, even by a caller who holds every permission in
// both; the other project's list does not show it.
func TestSessionAPIOtherProjectIs404(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	all := grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead)
	for k := range grantsIn(rig.other, convCreate, convRead, msgCreate, msgRead) {
		all[k] = true
	}
	rig.authz.set(all)
	for _, r := range []struct{ method, path, body string }{
		{http.MethodGet, ConversationPath, ""},
		{http.MethodGet, ConversationEventsPath, ""},
		{http.MethodPost, ConversationMessagesPath, `{"message":"hi"}`},
		{http.MethodPost, ConversationStopPath, ""},
		{http.MethodPost, ConversationResumePath, ""},
		{http.MethodPost, ConversationRestartPath, ""},
		{http.MethodPost, ConversationDismissPath, ""},
		{http.MethodPost, ConversationCancelTurnPath, ""},
		{http.MethodPost, ConversationCompactPath, ""},
		{http.MethodPost, ConversationAgentDismissPath, ""},
	} {
		if rec := rig.do(t, r.method, convPath(r.path, rig.other, c.ID), r.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s in the other project = %d, want 404: %s", r.method, r.path, rec.Code, rec.Body)
		}
	}
	rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.other, ""), "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), c.ID) {
		t.Errorf("other project's list = %d %s, want 200 without it", rec.Code, rec.Body)
	}
	if got := rig.get(t, c.ID).Body.Conversation.Status; got == "" {
		t.Error("the session is not readable in its own project")
	}
}

// TestSessionAPIPermissionDenials: for each of the four permissions, a
// caller holding the other three in the project is refused 403 on exactly
// the routes that need it and passes the others; and holding all four in
// another project passes none of them.
func TestSessionAPIPermissionDenials(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	routes := []struct {
		method, path, body string
		perm               Permission
	}{
		{http.MethodPost, ConversationsPath, createBody(rig.provider, "claude-test", "x"), convCreate},
		{http.MethodGet, ConversationsPath, "", convRead},
		{http.MethodGet, ConversationPath, "", convRead},
		{http.MethodPost, ConversationMessagesPath, `{"message":"hi"}`, msgCreate},
		{http.MethodGet, ConversationEventsPath, "", msgRead},
		{http.MethodPost, ConversationStopPath, "", msgCreate},
		{http.MethodPost, ConversationResumePath, "", msgCreate},
		{http.MethodPost, ConversationRestartPath, "", msgCreate},
		{http.MethodPost, ConversationCancelTurnPath, "", msgCreate},
		{http.MethodPost, ConversationCompactPath, "", msgCreate},
		{http.MethodPost, ConversationAgentDismissPath, "", msgCreate},
	}
	all := []Permission{convCreate, convRead, msgCreate, msgRead}
	for _, missing := range all {
		var held []Permission
		for _, p := range all {
			if p != missing {
				held = append(held, p)
			}
		}
		rig.authz.set(grantsIn(rig.project, held...))
		for _, r := range routes {
			// Only the refusals are sent: a permitted create or stop would
			// change what the later rounds see.
			if r.perm != missing {
				continue
			}
			rec := rig.do(t, r.method, convPath(r.path, rig.project, c.ID), r.body)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s without %s = %d, want 403", r.method, r.path, missing, rec.Code)
			}
		}
		// A read the caller does hold still passes.
		for _, r := range routes {
			if r.method != http.MethodGet || r.perm == missing {
				continue
			}
			if rec := rig.do(t, r.method, convPath(r.path, rig.project, c.ID), ""); rec.Code != http.StatusOK {
				t.Errorf("%s %s with %s held = %d, want 200", r.method, r.path, r.perm, rec.Code)
			}
		}
	}
	rig.authz.set(grantsIn(rig.other, all...))
	for _, r := range routes {
		if rec := rig.do(t, r.method, convPath(r.path, rig.project, c.ID), r.body); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with grants only in another project = %d, want 403", r.method, r.path, rec.Code)
		}
	}
}

// TestSessionAPICreateRefusals: an unknown project is 404; an unknown
// provider, a model the provider does not allow, a model the project does
// not allow and a blank message are 422; none starts a harness or stores a
// row.
func TestSessionAPICreateRefusals(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	var pid pgtype.UUID
	_ = pid.Scan(rig.project)
	provID := pgtype.UUID{}
	_ = provID.Scan(rig.provider)
	// The project allows only claude-test on the provider.
	rig.db.mu.Lock()
	p := rig.db.projects[pid]
	p.RestrictProviders = true
	rig.db.projects[pid] = p
	rig.db.providers[pid] = []sqlc.ProjectProvider{{ProjectID: pid, ProviderID: provID, Models: []byte(`["claude-test"]`)}}
	rig.db.mu.Unlock()
	missing, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.authz.set(grantsIn(uuidString(missing), convCreate))
	if rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, uuidString(missing), ""), createBody(rig.provider, "claude-test", "x")); rec.Code != http.StatusNotFound {
		t.Errorf("create in a missing project = %d, want 404: %s", rec.Code, rec.Body)
	}
	rig.authz.set(grantsIn(rig.project, convCreate))
	for _, c := range []struct{ name, body string }{
		{"unknown provider", createBody(uuidString(missing), "claude-test", "x")},
		{"model the provider does not allow", createBody(rig.provider, "claude-nope", "x")},
		{"model the project does not allow", createBody(rig.provider, "claude-other", "x")},
		{"blank message", createBody(rig.provider, "claude-test", "   ")},
	} {
		if rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), c.body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d, want 422: %s", c.name, rec.Code, rec.Body)
		}
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Errorf("%d harnesses launched, want none", n)
	}
	rig.db.mu.Lock()
	n := len(rig.db.convs)
	rig.db.mu.Unlock()
	if n != 0 {
		t.Errorf("%d sessions stored, want none", n)
	}
	// The model the project does allow still starts.
	rig.create(t, "allowed")
}

// endIdle ends the session id idle between turns (the rig's
// runner must use idle's timers) and waits until it is no longer in flight.
func (rig *convAPIRig) endIdle(t *testing.T, id string, timer int) {
	t.Helper()
	waitUntil(t, "the session is live", func() bool { return rig.api.runner.activeSession(id) != nil })
	endBetweenTurns(t, rig.api.runner.activeSession(id))
	waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(id) == nil })
	if got := rig.get(t, id).Body.Conversation.Status; got != SessionIdle {
		t.Fatalf("status after ending between turns = %q, want idle", got)
	}
}

// TestSessionAPIResume (IMM-2010): a message to a session that
// ended idle answers 202 with the next message, relaunches the harness on
// the same SDK session, and the session then shows both messages; the
// events of both launches page as one seq-ordered stream. It can be resumed
// again after that.
func TestSessionAPIResume(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "my name is Ada")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	stored := rig.db.eventCount(c.ID)

	rec := rig.send(t, c.ID, "what is my name?")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("send to an idle session = %d: %s", rec.Code, rec.Body)
	}
	var sent SendConversationMessageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &sent.Body); err != nil {
		t.Fatal(err)
	}
	if m := sent.Body.Message; m.N != 2 || m.PromptID != "conv-"+c.ID+"-2" || m.Message != "what is my name?" {
		t.Errorf("sent = %+v", m)
	}
	out := rig.waitTurns(t, c.ID, 2)
	if len(out.Body.Messages) != 2 || out.Body.Messages[0].Message != "my name is Ada" || out.Body.View == nil {
		t.Errorf("after the resume: messages %+v view %v", out.Body.Messages, out.Body.View)
	}
	if s := out.Body.Conversation.Summary; s == nil || s.Messages != 2 || s.Turns != 2 {
		t.Errorf("summary = %+v, want 2 messages and 2 turns", s)
	}
	sessions := rig.launcher.all()
	if len(sessions) != 2 {
		t.Fatalf("launched %d harnesses, want 2", len(sessions))
	}
	for i, s := range sessions {
		if s.spec.Env[SessionIDEnv] != c.ID {
			t.Errorf("launch %d: %s = %q, want %q", i, SessionIDEnv, s.spec.Env[SessionIDEnv], c.ID)
		}
	}

	// A second resume continues after both.
	rig.endIdle(t, c.ID, 1)
	if rec := rig.send(t, c.ID, "and again"); rec.Code != http.StatusAccepted {
		t.Fatalf("second resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 3)
	rig.endIdle(t, c.ID, 2)

	rec = rig.do(t, http.MethodGet, convPath(ConversationEventsPath, rig.project, c.ID)+"?limit=1000", "")
	var page ListConversationEventsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &page.Body); err != nil {
		t.Fatal(err)
	}
	if len(page.Body.Events) <= stored {
		t.Fatalf("%d events after resuming, want more than the %d before", len(page.Body.Events), stored)
	}
	hellos := 0
	for i, e := range page.Body.Events {
		if e.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d", i, e.Seq)
		}
		if e.Kind == "hello" {
			hellos++
		}
	}
	if hellos != 3 {
		t.Errorf("hello events = %d, want one per launch (3)", hellos)
	}
	ms := rig.get(t, c.ID).Body.Messages
	if len(ms) != 3 || ms[2].N != 3 || ms[2].Success == nil || !*ms[2].Success {
		t.Errorf("stored messages = %+v", ms)
	}
}

// TestSessionAPIResumeRefusals: only idle and interrupted
// sessions resume. Stopped and failed ones answer 409, as does one
// whose provider was deleted, and none of them launches a harness. An
// interrupted one resumes.
func TestSessionAPIResumeRefusals(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	mk := func(status string, provider bool) string {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		var pid, prov pgtype.UUID
		_ = pid.Scan(rig.project)
		if provider {
			_ = prov.Scan(rig.provider)
		}
		rig.db.mu.Lock()
		rig.db.convs[id] = sqlc.Session{ID: id, ProjectID: pid, HarnessKind: LabHarnessClaude, ProviderID: prov,
			ProviderName: "Claude", Model: "claude-test", Status: status, CreatedAt: rig.db.tickLocked(), UpdatedAt: rig.db.tickLocked(), Generation: 1}
		rig.db.mu.Unlock()
		return uuidString(id)
	}
	for _, tc := range []struct {
		name, status string
		provider     bool
	}{
		{"stopped", SessionStopped, true},
		{"failed", SessionFailed, true},
		{"running elsewhere", SessionRunning, true},
		{"provider deleted", SessionIdle, false},
	} {
		id := mk(tc.status, tc.provider)
		if rec := rig.send(t, id, "hello?"); rec.Code != http.StatusConflict {
			t.Errorf("%s: send = %d, want 409: %s", tc.name, rec.Code, rec.Body)
		}
		if got := rig.get(t, id).Body.Conversation.Status; got != tc.status {
			t.Errorf("%s: status after a refused resume = %q, want %q", tc.name, got, tc.status)
		}
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Fatalf("launched %d harnesses for refused resumes", n)
	}

	id := mk(SessionInterrupted, true)
	rec := rig.send(t, id, "where were we?")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("send to an interrupted session = %d: %s", rec.Code, rec.Body)
	}
	out := rig.waitTurns(t, id, 1)
	if len(out.Body.Messages) != 1 || out.Body.Messages[0].PromptID != "conv-"+id+"-1" {
		t.Errorf("messages = %+v", out.Body.Messages)
	}
}

// TestSessionAPIMessageWhileEnding (IMM-2010): a message that reaches a
// session while it is ending (its end between turns was requested and the harness
// is still going away) is not refused: the request waits for the final
// status, idle, and then resumes the session.
func TestSessionAPIMessageWhileEnding(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	hold := make(chan struct{})
	var release sync.Once
	// Registered after the rig's cleanup, so it runs first: a failed test
	// must not leave the first harness stopping forever.
	t.Cleanup(func() { release.Do(func() { close(hold) }) })
	rig.launcher.mu.Lock()
	rig.launcher.holdStop = hold
	rig.launcher.mu.Unlock()
	c := rig.create(t, "my name is Ada")
	rig.waitTurns(t, c.ID, 1)
	// Only the first harness takes its time to stop.
	rig.launcher.mu.Lock()
	rig.launcher.holdStop = nil
	rig.launcher.mu.Unlock()

	endBetweenTurns(t, rig.api.runner.activeSession(c.ID))
	first := rig.launcher.all()[0]
	waitUntil(t, "stop requested", func() bool { return first.stopCount() == 1 })
	if rig.api.runner.activeSession(c.ID) == nil {
		t.Fatal("the session finished before the stop was released")
	}

	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- rig.send(t, c.ID, "what is my name?") }()
	// The session cannot finish while its harness is still stopping, so
	// the request must still be waiting. A refusal would answer at once.
	select {
	case rec := <-answer:
		t.Fatalf("answered %d while the session was ending, want it to wait for the end: %s", rec.Code, rec.Body)
	case <-time.After(300 * time.Millisecond):
	}
	release.Do(func() { close(hold) })
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-answer:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the message was not answered after the session ended")
	}
	if rec.Code != http.StatusAccepted {
		t.Fatalf("send while ending = %d, want 202: %s", rec.Code, rec.Body)
	}
	var sent SendConversationMessageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &sent.Body); err != nil {
		t.Fatal(err)
	}
	if sent.Body.Message.N != 2 {
		t.Errorf("sent = %+v, want message 2", sent.Body.Message)
	}
	rig.waitTurns(t, c.ID, 2)
	if n := len(rig.launcher.all()); n != 2 {
		t.Errorf("launched %d harnesses, want 2", n)
	}
	rig.endIdle(t, c.ID, 1)
}

// TestCreateLaunchFailureMarksFailed: a create whose harness cannot launch
// after its row was written (the server began stopping in between) marks
// the session failed, at the row's generation: the status write is
// fenced, so a write at generation 0 is refused and the row would stay
// running until the next startup's sweep. With a key, the key is cleared,
// so a retry is a new create.
func TestCreateLaunchFailureMarksFailed(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "k"} {
		rig := newConvAPIRig(t, &sessionPlan{})
		rig.db.onCreate = rig.stop
		a := readCreate(t, rig.keyedCreate(t, key, "hello", nil))
		if a.code != http.StatusServiceUnavailable {
			t.Fatalf("key %q: create while stopping = %d %s, want 503", key, a.code, a.body)
		}
		rig.db.mu.Lock()
		for _, c := range rig.db.convs {
			if c.Status != SessionFailed || c.Generation != 1 {
				t.Errorf("key %q: session = %s gen %d, want failed at gen 1", key, c.Status, c.Generation)
			}
			if c.IdempotencyKey.Valid || c.RequestHash != nil {
				t.Errorf("key %q: the refused create kept its key", key)
			}
		}
		if len(rig.db.convs) != 1 {
			t.Errorf("key %q: %d sessions, want 1", key, len(rig.db.convs))
		}
		rig.db.mu.Unlock()
	}
}

// The project permission rules (IMM-2417), in memory.

func (m *memConvDB) AddProjectPermissionRule(_ context.Context, a sqlc.AddProjectPermissionRuleParams) (sqlc.ProjectPermissionRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRules {
		return sqlc.ProjectPermissionRule{}, errStoreDown
	}
	for _, r := range m.rules[a.ProjectID] {
		if r.ToolName == a.ToolName && r.RuleContent == a.RuleContent {
			return r, nil
		}
	}
	if m.rules == nil {
		m.rules = map[pgtype.UUID][]sqlc.ProjectPermissionRule{}
	}
	r := sqlc.ProjectPermissionRule{ID: a.ID, ProjectID: a.ProjectID, ToolName: a.ToolName, RuleContent: a.RuleContent,
		CreatedBy: a.CreatedBy, CreatedAt: m.tickLocked()}
	m.rules[a.ProjectID] = append(m.rules[a.ProjectID], r)
	return r, nil
}

func (m *memConvDB) ListProjectPermissionRules(_ context.Context, project pgtype.UUID) ([]sqlc.ProjectPermissionRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRules || m.failRulesList {
		return nil, errStoreDown
	}
	return append([]sqlc.ProjectPermissionRule(nil), m.rules[project]...), nil
}

// ListEffectivePermissionRules mirrors the query: one row per tool and
// content at the narrowest tier, picked before switch-offs, minus the
// switched-off ones.
func (m *memConvDB) ListEffectivePermissionRules(ctx context.Context, project pgtype.UUID) ([]sqlc.ListEffectivePermissionRulesRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.effectiveReads++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.failRules || m.failRulesList {
		return nil, errStoreDown
	}
	seen := map[string]bool{}
	var out []sqlc.ListEffectivePermissionRulesRow
	add := func(id pgtype.UUID, tier, tool, content string, off bool) {
		k := tool + "\x00" + content
		if seen[k] {
			return
		}
		seen[k] = true
		if !off {
			out = append(out, sqlc.ListEffectivePermissionRulesRow{ID: id, Tier: tier, ToolName: tool, RuleContent: content})
		}
	}
	for _, r := range m.rules[project] {
		add(r.ID, MCPTierProject, r.ToolName, r.RuleContent, false)
	}
	for _, r := range m.orgTierRules[m.projects[project].OrganizationID] {
		add(r.ID, MCPTierOrganization, r.ToolName, r.RuleContent, m.tierOff[[2]pgtype.UUID{project, r.ID}])
	}
	for _, r := range m.installTierRules {
		add(r.ID, MCPTierInstall, r.ToolName, r.RuleContent, m.tierOff[[2]pgtype.UUID{project, r.ID}])
	}
	return out, nil
}

// ListProjectPermissionRuleView is the project's own rules as tier project,
// then inheritedRules (the organization's and the install's, which a test
// sets), as the SQL view lists them, oldest first.
func (m *memConvDB) ListProjectPermissionRuleView(_ context.Context, project pgtype.UUID) ([]sqlc.ListProjectPermissionRuleViewRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRules || m.failRulesList {
		return nil, errStoreDown
	}
	var out []sqlc.ListProjectPermissionRuleViewRow
	for _, r := range m.rules[project] {
		out = append(out, sqlc.ListProjectPermissionRuleViewRow{ID: r.ID, Tier: MCPTierProject, ToolName: r.ToolName,
			RuleContent: r.RuleContent, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt})
	}
	return append(out, m.inheritedRules[project]...), nil
}

func (m *memConvDB) DeleteProjectPermissionRule(_ context.Context, a sqlc.DeleteProjectPermissionRuleParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := m.rules[a.ProjectID]
	for i, r := range rs {
		if r.ID == a.ID {
			m.rules[a.ProjectID] = append(append([]sqlc.ProjectPermissionRule(nil), rs[:i]...), rs[i+1:]...)
			return 1, nil
		}
	}
	return 0, nil
}

// ProjectSettingsChangedAt answers settingsChangedAt (IMM-2641).
func (m *memConvDB) ProjectSettingsChangedAt(_ context.Context, _ sqlc.ProjectSettingsChangedAtParams) (pgtype.Timestamptz, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return pgtype.Timestamptz{Time: m.settingsChangedAt, Valid: !m.settingsChangedAt.IsZero()}, nil
}

// ListSessionWorkflowRuns answers the rows a test set for ids (IMM-3173).
func (m *memConvDB) ListSessionWorkflowRuns(_ context.Context, ids []pgtype.UUID) ([]sqlc.ListSessionWorkflowRunsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ListSessionWorkflowRunsRow
	for _, id := range ids {
		if r, ok := m.workflowRuns[id]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}
