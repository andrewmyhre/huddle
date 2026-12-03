package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The Admin's directory (IMM-2931): the global Admin can list every
// organization, project and session, and the people in each, though it holds
// no role in any of them. Read-only and metadata only: a name, a count, a
// state, a time, a person and their role. Never a transcript, message, event,
// file, prompt or secret; reading a session's content stays behind the
// project roles. Global Admin only (InstallDirectory: Read, refused to every
// token), every list is paged with a cursor, and every list writes an audit
// event in the instance's audit (kind directory, action list).
//
// Names are not unique (every personal organization is "Personal"), so every
// order ends in the row's id and every cursor carries the whole key.

// Page sizes of every directory list.
const (
	DefaultDirectoryPage = 50
	MaxDirectoryPage     = 200
)

// directorySessionStates are the states a session can be in (the sessions
// table's own status check).
const directorySessionStates = "running,idle,failed,interrupted,stopped"

// DirectoryStore is the directory's storage (*sqlc.Queries).
type DirectoryStore interface {
	ListDirectoryOrganizations(ctx context.Context, arg sqlc.ListDirectoryOrganizationsParams) ([]sqlc.ListDirectoryOrganizationsRow, error)
	ListDirectoryProjects(ctx context.Context, arg sqlc.ListDirectoryProjectsParams) ([]sqlc.ListDirectoryProjectsRow, error)
	ListDirectorySessions(ctx context.Context, arg sqlc.ListDirectorySessionsParams) ([]sqlc.ListDirectorySessionsRow, error)
	ListDirectoryMembers(ctx context.Context, arg sqlc.ListDirectoryMembersParams) ([]sqlc.ListDirectoryMembersRow, error)
	ListDirectoryParticipants(ctx context.Context, arg sqlc.ListDirectoryParticipantsParams) ([]sqlc.ListDirectoryParticipantsRow, error)
	DirectoryOrganizationExists(ctx context.Context, id pgtype.UUID) (bool, error)
	DirectoryProjectExists(ctx context.Context, id pgtype.UUID) (bool, error)
	DirectorySessionExists(ctx context.Context, id pgtype.UUID) (bool, error)
	InsertInstanceAuditEvent(ctx context.Context, arg sqlc.InsertInstanceAuditEventParams) error
}

// DirectoryAPI serves the Admin's directory.
type DirectoryAPI struct {
	store DirectoryStore
	log   *zap.Logger
}

// NewDirectoryAPI returns the handlers. store is used only when a handler
// runs, so the OpenAPI command passes nil.
func NewDirectoryAPI(store DirectoryStore, log *zap.Logger) *DirectoryAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &DirectoryAPI{store: store, log: log}
}

// DirectoryPage is the paging every directory list takes.
type DirectoryPage struct {
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"50" doc:"How many rows to return, at most 200."`
	Cursor string `query:"cursor" maxLength:"1000" doc:"The nextCursor of the previous page, to read the rows after it. Opaque: pass it back unchanged. Left out for the first page."`
}

func (p DirectoryPage) size() int {
	if p.Limit < 1 || p.Limit > MaxDirectoryPage {
		return DefaultDirectoryPage
	}
	return p.Limit
}

// DirectoryOrganization is one organization: counts and metadata only.
type DirectoryOrganization struct {
	ID           string    `json:"id" format:"uuid" doc:"Organization id."`
	Slug         string    `json:"slug" doc:"DNS label, unique across the instance."`
	Name         string    `json:"name" doc:"Display name. Not unique: every personal organization is named Personal."`
	CreatedAt    time.Time `json:"createdAt"`
	ProjectCount int64     `json:"projectCount" doc:"How many projects the organization has."`
	MemberCount  int64     `json:"memberCount" doc:"How many distinct people hold a role in the organization itself (the people GET .../members lists). A person whose role is only in one of its projects is counted in that project."`
}

// DirectoryProject is one project: counts and metadata only.
type DirectoryProject struct {
	ID               string    `json:"id" format:"uuid" doc:"The project's id."`
	Name             string    `json:"name" doc:"The project's name. Not unique across organizations."`
	OrganizationID   string    `json:"organizationId" format:"uuid" doc:"The id of the organization the project belongs to."`
	OrganizationName string    `json:"organizationName" doc:"The name of that organization."`
	OrganizationSlug string    `json:"organizationSlug" doc:"That organization's slug, which its page is addressed by."`
	CreatedAt        time.Time `json:"createdAt"`
	MemberCount      int64     `json:"memberCount" doc:"How many distinct people hold a role in the project."`
	SessionCount     int64     `json:"sessionCount" doc:"How many sessions the project has."`
}

// DirectorySession is one session: its name and state, never what was said.
type DirectorySession struct {
	ID               string    `json:"id" format:"uuid" doc:"The session's id."`
	Title            string    `json:"title" doc:"The session's title: its name, not its content."`
	State            string    `json:"state" enum:"running,idle,failed,interrupted,stopped" doc:"The session's state."`
	ProjectID        string    `json:"projectId" format:"uuid"`
	ProjectName      string    `json:"projectName"`
	OrganizationID   string    `json:"organizationId" format:"uuid"`
	OrganizationName string    `json:"organizationName"`
	OrganizationSlug string    `json:"organizationSlug"`
	CreatedBy        string    `json:"createdBy" doc:"The subject of whoever started the session."`
	CreatedByName    string    `json:"createdByName,omitempty" doc:"That person's display name, when they have signed in."`
	CreatedAt        time.Time `json:"createdAt"`
	LastActivityAt   time.Time `json:"lastActivityAt" doc:"When the session last changed."`
}

// DirectoryMember is one person's role in an organization or a project.
type DirectoryMember struct {
	User string `json:"user" doc:"The person's subject."`
	Name string `json:"name,omitempty" doc:"Their display name, when they have signed in."`
	Role string `json:"role" doc:"The role they hold there."`
}

// DirectoryParticipant is one person in a session.
type DirectoryParticipant struct {
	User  string `json:"user" doc:"The person's subject."`
	Name  string `json:"name,omitempty" doc:"Their display name, when they have signed in."`
	Role  string `json:"role" enum:"owner,participant" doc:"owner started the session; participant was invited."`
	State string `json:"state" enum:"joined,invited" doc:"joined is in the session; invited has not answered."`
}

// ListDirectoryOrganizationsInput is the request of GET .../directory/organizations.
type ListDirectoryOrganizationsInput struct{ DirectoryPage }

// ListDirectoryOrganizationsOutput is its response.
type ListDirectoryOrganizationsOutput struct {
	Body struct {
		Organizations []DirectoryOrganization `json:"organizations" nullable:"false" doc:"By slug."`
		NextCursor    string                  `json:"nextCursor,omitempty" doc:"Pass it as cursor for the next page. Absent on the last page."`
	}
}

// ListDirectoryProjectsInput is the request of GET .../directory/projects.
type ListDirectoryProjectsInput struct {
	DirectoryPage
	OrganizationID string `query:"organizationId" format:"uuid" doc:"Only this organization's projects."`
}

// ListDirectoryProjectsOutput is its response.
type ListDirectoryProjectsOutput struct {
	Body struct {
		Projects   []DirectoryProject `json:"projects" nullable:"false" doc:"By organization name, organization id, project name, then project id."`
		NextCursor string             `json:"nextCursor,omitempty" doc:"Pass it as cursor for the next page. Absent on the last page."`
	}
}

// ListDirectorySessionsInput is the request of GET .../directory/sessions.
type ListDirectorySessionsInput struct {
	DirectoryPage
	OrganizationID string `query:"organizationId" format:"uuid" doc:"Only this organization's sessions."`
	ProjectID      string `query:"projectId" format:"uuid" doc:"Only this project's sessions."`
	State          string `query:"state" enum:"running,idle,failed,interrupted,stopped" doc:"Only sessions in this state."`
}

// ListDirectorySessionsOutput is its response.
type ListDirectorySessionsOutput struct {
	Body struct {
		Sessions   []DirectorySession `json:"sessions" nullable:"false" doc:"Newest activity first, then by id."`
		NextCursor string             `json:"nextCursor,omitempty" doc:"Pass it as cursor for the next page. Absent on the last page."`
	}
}

// DirectoryOrganizationInput names an organization.
type DirectoryOrganizationInput struct {
	DirectoryPage
	ID string `path:"targetOrganizationID" format:"uuid" doc:"The organization's id."`
}

// DirectoryProjectInput names a project.
type DirectoryProjectInput struct {
	DirectoryPage
	ID string `path:"targetProjectID" format:"uuid" doc:"The project's id (not its slug)."`
}

// DirectorySessionInput names a session.
type DirectorySessionInput struct {
	DirectoryPage
	ID string `path:"targetSessionID" format:"uuid" doc:"The session's id."`
}

// DirectoryMembersOutput is the response of the two members routes.
type DirectoryMembersOutput struct {
	Body struct {
		Members    []DirectoryMember `json:"members" nullable:"false" doc:"By person, then role; a person with two roles is two rows."`
		NextCursor string            `json:"nextCursor,omitempty" doc:"Pass it as cursor for the next page. Absent on the last page."`
	}
}

// DirectoryParticipantsOutput is the response of the participants route.
type DirectoryParticipantsOutput struct {
	Body struct {
		Participants []DirectoryParticipant `json:"participants" nullable:"false" doc:"By person. A person who left or declined is not listed."`
		NextCursor   string                 `json:"nextCursor,omitempty" doc:"Pass it as cursor for the next page. Absent on the last page."`
	}
}

// ---- cursors ----

// dirCursor is the whole key of the last row a page ended on. Which fields
// are set depends on the list; the list rejects a cursor that lacks one.
type dirCursor struct {
	S []string `json:"s,omitempty"`
	T int64    `json:"t,omitempty"`
}

func encodeCursor(c dirCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// decodeCursor reads a cursor that must hold exactly n strings (and a time
// when wantTime). The empty cursor is the first page and returns ok false.
func decodeCursor(raw string, n int, wantTime bool) (c dirCursor, ok bool, err error) {
	if raw == "" {
		return c, false, nil
	}
	bad := huma.Error422UnprocessableEntity("cursor is not one this list returned; start again without it")
	b, derr := base64.RawURLEncoding.DecodeString(raw)
	if derr != nil || json.Unmarshal(b, &c) != nil || len(c.S) != n || (wantTime && c.T == 0) {
		return c, false, bad
	}
	return c, true, nil
}

func cursorUUID(s string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(s); err != nil {
		return u, huma.Error422UnprocessableEntity("cursor is not one this list returned; start again without it")
	}
	return u, nil
}

// dirFilterUUID parses an optional filter; empty means no filter.
func dirFilterUUID(s, name string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if s == "" {
		return u, nil
	}
	if err := u.Scan(s); err != nil {
		return u, huma.Error422UnprocessableEntity(name + " is not an id")
	}
	return u, nil
}

// ---- shared ----

func (a *DirectoryAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Error("directory: "+what, zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("could not " + what)
}

// actor is the signed-in person, or the refusal: a token is refused first,
// as no allow-list holds InstallDirectory and this keeps it that way.
func (a *DirectoryAPI) actor(ctx context.Context, what string) (string, error) {
	return grantActor(ctx, what)
}

// audit writes the list's audit event. A list that cannot be audited is not
// answered: the caller sees a 500 and no rows.
func (a *DirectoryAPI) audit(ctx context.Context, actor, subject, detail string) error {
	id, err := newUUID()
	if err == nil {
		err = a.store.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{
			ID: id, Actor: actor, Kind: "directory", Action: "list", Subject: subject, Detail: detail,
		})
	}
	if err != nil {
		return a.internal(ctx, "record the directory list in the audit", err)
	}
	return nil
}

func found(ok bool, err error, a *DirectoryAPI, ctx context.Context, what string) error {
	if err != nil {
		return a.internal(ctx, what, err)
	}
	if !ok {
		return huma.Error404NotFound("no such " + what)
	}
	return nil
}

func detailOf(n int, more bool, filters ...string) string {
	d := fmt.Sprintf("returned %d", n)
	if more {
		d += " (more)"
	}
	for _, f := range filters {
		if f != "" {
			d += "; " + f
		}
	}
	return d
}

func filterOf(name, v string) string {
	if v == "" {
		return ""
	}
	return name + " " + v
}

// ---- organizations ----

// ListOrganizations is GET /api/v1/admin/directory/organizations.
func (a *DirectoryAPI) ListOrganizations(ctx context.Context, in *ListDirectoryOrganizationsInput) (*ListDirectoryOrganizationsOutput, error) {
	actor, err := a.actor(ctx, "list the organizations")
	if err != nil {
		return nil, err
	}
	limit := in.size()
	cur, _, err := decodeCursor(in.Cursor, 1, false)
	if err != nil {
		return nil, err
	}
	var after string
	if len(cur.S) == 1 {
		after = cur.S[0]
	}
	rows, err := a.store.ListDirectoryOrganizations(ctx, sqlc.ListDirectoryOrganizationsParams{AfterSlug: after, PageSize: int32(limit) + 1})
	if err != nil {
		return nil, a.internal(ctx, "list the organizations", err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := &ListDirectoryOrganizationsOutput{}
	out.Body.Organizations = make([]DirectoryOrganization, 0, len(rows))
	for _, r := range rows {
		out.Body.Organizations = append(out.Body.Organizations, DirectoryOrganization{
			ID: uuidString(r.ID), Slug: r.Slug, Name: r.Name, CreatedAt: r.CreatedAt.Time,
			ProjectCount: r.ProjectCount, MemberCount: r.MemberCount,
		})
	}
	if more {
		out.Body.NextCursor = encodeCursor(dirCursor{S: []string{rows[len(rows)-1].Slug}})
	}
	if err := a.audit(ctx, actor, "organizations", detailOf(len(rows), more)); err != nil {
		return nil, err
	}
	return out, nil
}

// ListOrganizationMembers is GET /api/v1/admin/directory/organizations/{targetOrganizationID}/members.
func (a *DirectoryAPI) ListOrganizationMembers(ctx context.Context, in *DirectoryOrganizationInput) (*DirectoryMembersOutput, error) {
	actor, err := a.actor(ctx, "list an organization's members")
	if err != nil {
		return nil, err
	}
	id, err := dirPathUUID(in.ID, "organization")
	if err != nil {
		return nil, err
	}
	ok, err := a.store.DirectoryOrganizationExists(ctx, id)
	if err := found(ok, err, a, ctx, "organization"); err != nil {
		return nil, err
	}
	return a.members(ctx, actor, db.OrganizationDomain(id), "organization "+uuidString(id)+" members", in.DirectoryPage)
}

// ---- projects ----

// ListProjects is GET /api/v1/admin/directory/projects.
func (a *DirectoryAPI) ListProjects(ctx context.Context, in *ListDirectoryProjectsInput) (*ListDirectoryProjectsOutput, error) {
	actor, err := a.actor(ctx, "list the projects")
	if err != nil {
		return nil, err
	}
	org, err := dirFilterUUID(in.OrganizationID, "organizationId")
	if err != nil {
		return nil, err
	}
	limit := in.size()
	p := sqlc.ListDirectoryProjectsParams{OrganizationID: org, PageSize: int32(limit) + 1}
	cur, has, err := decodeCursor(in.Cursor, 4, false)
	if err != nil {
		return nil, err
	}
	if has {
		if p.AfterOrgID, err = cursorUUID(cur.S[1]); err != nil {
			return nil, err
		}
		if p.AfterID, err = cursorUUID(cur.S[3]); err != nil {
			return nil, err
		}
		p.HasAfter, p.AfterOrgName, p.AfterName = true, cur.S[0], cur.S[2]
	}
	rows, err := a.store.ListDirectoryProjects(ctx, p)
	if err != nil {
		return nil, a.internal(ctx, "list the projects", err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := &ListDirectoryProjectsOutput{}
	out.Body.Projects = make([]DirectoryProject, 0, len(rows))
	for _, r := range rows {
		out.Body.Projects = append(out.Body.Projects, DirectoryProject{
			ID: uuidString(r.ID), Name: r.Name, OrganizationID: uuidString(r.OrganizationID), OrganizationName: r.OrganizationName, OrganizationSlug: r.OrganizationSlug,
			CreatedAt: r.CreatedAt.Time, MemberCount: r.MemberCount, SessionCount: r.SessionCount,
		})
	}
	if more {
		l := rows[len(rows)-1]
		out.Body.NextCursor = encodeCursor(dirCursor{S: []string{l.OrganizationName, uuidString(l.OrganizationID), l.Name, uuidString(l.ID)}})
	}
	if err := a.audit(ctx, actor, "projects", detailOf(len(rows), more, filterOf("organization", in.OrganizationID))); err != nil {
		return nil, err
	}
	return out, nil
}

// ListProjectMembers is GET /api/v1/admin/directory/projects/{targetProjectID}/members.
func (a *DirectoryAPI) ListProjectMembers(ctx context.Context, in *DirectoryProjectInput) (*DirectoryMembersOutput, error) {
	actor, err := a.actor(ctx, "list a project's members")
	if err != nil {
		return nil, err
	}
	id, err := dirPathUUID(in.ID, "project")
	if err != nil {
		return nil, err
	}
	ok, err := a.store.DirectoryProjectExists(ctx, id)
	if err := found(ok, err, a, ctx, "project"); err != nil {
		return nil, err
	}
	return a.members(ctx, actor, uuidString(id), "project "+uuidString(id)+" members", in.DirectoryPage)
}

func dirPathUUID(raw, what string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(raw); err != nil {
		return u, huma.Error404NotFound("no such " + what)
	}
	return u, nil
}

// members lists the people bound in a casbin domain.
func (a *DirectoryAPI) members(ctx context.Context, actor, domain, subject string, page DirectoryPage) (*DirectoryMembersOutput, error) {
	limit := page.size()
	p := sqlc.ListDirectoryMembersParams{Domain: domain, PageSize: int32(limit) + 1}
	cur, has, err := decodeCursor(page.Cursor, 2, false)
	if err != nil {
		return nil, err
	}
	if has {
		p.HasAfter, p.AfterSubject, p.AfterRole = true, cur.S[0], cur.S[1]
	}
	rows, err := a.store.ListDirectoryMembers(ctx, p)
	if err != nil {
		return nil, a.internal(ctx, "list the members", err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := &DirectoryMembersOutput{}
	out.Body.Members = make([]DirectoryMember, 0, len(rows))
	for _, r := range rows {
		out.Body.Members = append(out.Body.Members, DirectoryMember{User: r.Subject, Name: r.Name, Role: r.Role})
	}
	if more {
		l := rows[len(rows)-1]
		out.Body.NextCursor = encodeCursor(dirCursor{S: []string{l.Subject, l.Role}})
	}
	if err := a.audit(ctx, actor, subject, detailOf(len(rows), more)); err != nil {
		return nil, err
	}
	return out, nil
}

// ---- sessions ----

// ListSessions is GET /api/v1/admin/directory/sessions.
func (a *DirectoryAPI) ListSessions(ctx context.Context, in *ListDirectorySessionsInput) (*ListDirectorySessionsOutput, error) {
	actor, err := a.actor(ctx, "list the sessions")
	if err != nil {
		return nil, err
	}
	org, err := dirFilterUUID(in.OrganizationID, "organizationId")
	if err != nil {
		return nil, err
	}
	project, err := dirFilterUUID(in.ProjectID, "projectId")
	if err != nil {
		return nil, err
	}
	limit := in.size()
	p := sqlc.ListDirectorySessionsParams{OrganizationID: org, ProjectID: project, PageSize: int32(limit) + 1}
	if in.State != "" {
		p.Status = pgtype.Text{String: in.State, Valid: true}
	}
	cur, has, err := decodeCursor(in.Cursor, 1, true)
	if err != nil {
		return nil, err
	}
	if has {
		if p.AfterID, err = cursorUUID(cur.S[0]); err != nil {
			return nil, err
		}
		p.HasAfter = true
		p.AfterUpdatedAt = pgtype.Timestamptz{Time: time.UnixMicro(cur.T).UTC(), Valid: true}
	}
	rows, err := a.store.ListDirectorySessions(ctx, p)
	if err != nil {
		return nil, a.internal(ctx, "list the sessions", err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := &ListDirectorySessionsOutput{}
	out.Body.Sessions = make([]DirectorySession, 0, len(rows))
	for _, r := range rows {
		out.Body.Sessions = append(out.Body.Sessions, DirectorySession{
			ID: uuidString(r.ID), Title: r.Title, State: r.Status,
			ProjectID: uuidString(r.ProjectID), ProjectName: r.ProjectName,
			OrganizationID: uuidString(r.OrganizationID), OrganizationName: r.OrganizationName, OrganizationSlug: r.OrganizationSlug,
			CreatedBy: r.CreatedBy, CreatedByName: r.CreatedByName,
			CreatedAt: r.CreatedAt.Time, LastActivityAt: r.UpdatedAt.Time,
		})
	}
	if more {
		l := rows[len(rows)-1]
		out.Body.NextCursor = encodeCursor(dirCursor{S: []string{uuidString(l.ID)}, T: l.UpdatedAt.Time.UnixMicro()})
	}
	if err := a.audit(ctx, actor, "sessions", detailOf(len(rows), more,
		filterOf("organization", in.OrganizationID), filterOf("project", in.ProjectID), filterOf("state", in.State))); err != nil {
		return nil, err
	}
	return out, nil
}

// ListSessionParticipants is GET /api/v1/admin/directory/sessions/{targetSessionID}/participants.
func (a *DirectoryAPI) ListSessionParticipants(ctx context.Context, in *DirectorySessionInput) (*DirectoryParticipantsOutput, error) {
	actor, err := a.actor(ctx, "list a session's participants")
	if err != nil {
		return nil, err
	}
	id, err := dirPathUUID(in.ID, "session")
	if err != nil {
		return nil, err
	}
	ok, err := a.store.DirectorySessionExists(ctx, id)
	if err := found(ok, err, a, ctx, "session"); err != nil {
		return nil, err
	}
	limit := in.size()
	p := sqlc.ListDirectoryParticipantsParams{SessionID: id, PageSize: int32(limit) + 1}
	cur, has, err := decodeCursor(in.Cursor, 1, false)
	if err != nil {
		return nil, err
	}
	if has {
		p.AfterUser = cur.S[0]
	}
	rows, err := a.store.ListDirectoryParticipants(ctx, p)
	if err != nil {
		return nil, a.internal(ctx, "list the participants", err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := &DirectoryParticipantsOutput{}
	out.Body.Participants = make([]DirectoryParticipant, 0, len(rows))
	for _, r := range rows {
		out.Body.Participants = append(out.Body.Participants, DirectoryParticipant{User: r.UserID, Name: r.Name, Role: r.Role, State: r.State})
	}
	if more {
		out.Body.NextCursor = encodeCursor(dirCursor{S: []string{rows[len(rows)-1].UserID}})
	}
	if err := a.audit(ctx, actor, "session "+uuidString(id)+" participants", detailOf(len(rows), more)); err != nil {
		return nil, err
	}
	return out, nil
}
