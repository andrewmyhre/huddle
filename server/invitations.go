package server

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	huddlemail "github.com/andrewmyhre/huddle/mail"
)

// Invitations by email (IMM-2248, docs/self-service-organizations.md 2.3,
// decision Q3). An Owner or Organization Admin invites an email to a role in
// an organization or one of its projects. Creating one emails the invitee
// (IMM-2690) when a sender is configured; the email holds no token and a
// failed send never fails the invitation (see InvitationMailer). The invitation becomes a binding only at sign-in, when a
// Google account whose verified email matches signs in, and only if the
// inviter can still grant the role there (db.Bind asks CanGrant again). Then
// it is deleted: one use only.

// InvitationTTL is how long an invitation stays pending.
const InvitationTTL = 14 * 24 * time.Hour

// convertTimeout bounds the database reads of one conversion at sign-in.
const convertTimeout = 3 * time.Second

// maxEmailLength is the longest address RFC 5321 allows, and the table's CHECK.
const maxEmailLength = 254

// NormalizeEmail returns the form an email is stored and matched in:
// surrounding whitespace trimmed and lower-cased. Nothing else is touched
// (Gmail's dots and plus-tags are different addresses as far as the
// verified claim goes). It returns "" for a value that is not a bare
// address: empty, with a display name or a comment, without an @, or too
// long.
func NormalizeEmail(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > maxEmailLength {
		return ""
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || a.Name != "" {
		return ""
	}
	return s
}

// InvitationStore is the invitations' storage (sqlc.Queries in production).
type InvitationStore interface {
	DeleteExpiredInvitation(ctx context.Context, arg sqlc.DeleteExpiredInvitationParams) (int64, error)
	CreateInvitation(ctx context.Context, arg sqlc.CreateInvitationParams) (sqlc.OrganizationInvitation, error)
	ListPendingInvitations(ctx context.Context, arg sqlc.ListPendingInvitationsParams) ([]sqlc.OrganizationInvitation, error)
	GetInvitation(ctx context.Context, arg sqlc.GetInvitationParams) (sqlc.OrganizationInvitation, error)
	DeleteInvitation(ctx context.Context, arg sqlc.DeleteInvitationParams) (int64, error)
	ListPendingInvitationsByEmail(ctx context.Context, arg sqlc.ListPendingInvitationsByEmailParams) ([]sqlc.OrganizationInvitation, error)
	DeleteInvitationByID(ctx context.Context, id pgtype.UUID) (int64, error)
	SetInvitationEmailStatus(ctx context.Context, arg sqlc.SetInvitationEmailStatusParams) (int64, error)
	ClaimInvitationResend(ctx context.Context, arg sqlc.ClaimInvitationResendParams) (pgtype.UUID, error)
	GetUsersBySubject(ctx context.Context, subjects []string) ([]sqlc.User, error)
}

// GrantChecker answers db.CanGrant. CasbinAuthorizer implements it.
type GrantChecker interface {
	CanGrant(granter string, scope db.Scope, role string) (bool, error)
}

// CanGrant implements GrantChecker with db.CanGrant.
func (a CasbinAuthorizer) CanGrant(granter string, scope db.Scope, role string) (bool, error) {
	return db.CanGrant(a.Enforcer, granter, scope, role)
}

// Invitation is an invitation as the API shows it.
type Invitation struct {
	ID               string     `json:"id" format:"uuid"`
	Email            string     `json:"email" doc:"The invited address, lower-cased. It matches a Google account whose email Google reports as verified."`
	Role             string     `json:"role"`
	ProjectID        *string    `json:"project_id,omitempty" doc:"The project the role is for, or absent for the whole organization."`
	InvitedBy        string     `json:"invited_by" doc:"The Google account id (sub) of the inviter."`
	CreatedAt        time.Time  `json:"created_at"`
	ExpiresAt        time.Time  `json:"expires_at" doc:"After this the invitation grants nothing."`
	EmailStatus      string     `json:"email_status" enum:"none,sent,failed,not_configured" doc:"What became of the invitation email (IMM-2690): sent; failed (the invitation still stands, resend it); not_configured (this instance has no mail sender); none (no email was attempted, as for an invitation made before emails existed)."`
	EmailAttemptedAt *time.Time `json:"email_attempted_at,omitempty" required:"false" doc:"When the email was last attempted. Absent when none was."`
}

func invitationFromRow(r sqlc.OrganizationInvitation) Invitation {
	out := Invitation{ID: uuidString(r.ID), Email: r.Email, Role: r.Role, InvitedBy: r.InvitedBy, CreatedAt: r.CreatedAt.Time, ExpiresAt: r.ExpiresAt.Time, EmailStatus: r.EmailStatus}
	if r.EmailAttemptedAt.Valid {
		t := r.EmailAttemptedAt.Time
		out.EmailAttemptedAt = &t
	}
	if r.ProjectID.Valid {
		p := uuidString(r.ProjectID)
		out.ProjectID = &p
	}
	return out
}

// invitationScope is the Scope an invitation row grants in, from the row's
// own organization and project (the composite foreign key keeps them
// paired), never from request input.
func invitationScope(r sqlc.OrganizationInvitation) db.Scope {
	s := db.Scope{Organization: db.OrganizationDomain(r.OrganizationID)}
	if r.ProjectID.Valid {
		s.Project = uuidString(r.ProjectID)
	}
	return s
}

// InvitationAPI serves the invitation routes under an organization.
type InvitationAPI struct {
	orgs  *OrganizationAPI
	store InvitationStore
	grant GrantChecker
	log   *zap.Logger
	now   func() time.Time
	mail  InvitationMailer
}

// Email statuses of an invitation (organization_invitations.email_status).
const (
	EmailStatusNone          = "none"
	EmailStatusSent          = "sent"
	EmailStatusFailed        = "failed"
	EmailStatusNotConfigured = "not_configured"
)

// ResendInterval is the least time between two emails for one invitation,
// the first send included, so Resend cannot be used to mail someone in a loop.
const ResendInterval = time.Minute

// invitationEmailTimeout bounds one send, so a stalled SES cannot hold the request.
const invitationEmailTimeout = 10 * time.Second

// InvitationMailer is how invitation emails are sent. A zero value, or one
// with no Sender or no PublicURL, is "not configured": invitations are made
// and listed as before and carry the status not_configured.
type InvitationMailer struct {
	Sender huddlemail.Sender
	// From is the From address.
	From string
	// PublicURL is the instance's address, the sign-in link in the message.
	PublicURL string
	// Secrets are values an error must never show (the SES credential).
	Secrets []string
}

func (m InvitationMailer) configured() bool {
	return m.Sender != nil && m.PublicURL != "" && m.From != ""
}

// WithMailer sets the invitation sender.
func (a *InvitationAPI) WithMailer(m InvitationMailer) *InvitationAPI {
	a.mail = m
	return a
}

// NewInvitationAPI returns the invitation handlers. orgs resolves the
// organization and project of a request and maps binding errors; every
// argument is used only when a handler runs, so the OpenAPI command passes nil.
func NewInvitationAPI(orgs *OrganizationAPI, store InvitationStore, grant GrantChecker, log *zap.Logger) *InvitationAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &InvitationAPI{orgs: orgs, store: store, grant: grant, log: log, now: time.Now}
}

func pgTime(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// CreateInvitationInput is the request of POST /api/v1/orgs/{orgID}/invitations.
type CreateInvitationInput struct {
	OrganizationRef
	Body struct {
		Email   string `json:"email" minLength:"3" maxLength:"254" doc:"The address to invite. Matched without regard to case, against the email Google reports as verified."`
		Role    string `json:"role" minLength:"1" maxLength:"100" doc:"The role, under the same rules as a binding: the caller must hold RoleBindings: Create and every permission the role grants where it is made."`
		Project string `json:"project,omitempty" required:"false" maxLength:"100" doc:"A project of the organization, by id or slug. Left out, the role is for the whole organization."`
	}
}

// InvitationOutput is a response carrying one invitation.
type InvitationOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   Invitation
}

// ListInvitationsOutput is the response of GET .../invitations.
type ListInvitationsOutput struct {
	Body struct {
		Invitations []Invitation `json:"invitations" nullable:"false" doc:"The organization's pending invitations, its projects' included, newest first. Expired ones are not listed."`
	}
}

// InvitationRef is the path of one invitation.
type InvitationRef struct {
	OrganizationRef
	InvitationID string `path:"invitationID" doc:"The invitation's id."`
}

// Create is POST /api/v1/orgs/{orgID}/invitations. The guard has checked
// RoleBindings: Create in the organization; CanGrant is asked here in the
// place the role is for, as a binding would. A second invitation for the
// same place, email and role is 409 while the first is pending.
func (a *InvitationAPI) Create(ctx context.Context, in *CreateInvitationInput) (*InvitationOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	email := NormalizeEmail(in.Body.Email)
	if email == "" {
		return nil, huma.Error422UnprocessableEntity("email must be a plain address such as person@example.com")
	}
	scope, org, err := a.orgs.bindingScope(ctx, in.OrgID, in.Body.Project)
	if err != nil {
		return nil, err
	}
	if err := refusePersonalOrgLevelBinding(org, scope); err != nil {
		return nil, err
	}
	ok, err = a.grant.CanGrant(s.UserID, scope, in.Body.Role)
	if err != nil {
		return nil, a.orgs.bindError(ctx, in.Body.Role, err)
	}
	if !ok {
		return nil, a.orgs.bindError(ctx, in.Body.Role, db.ErrNotPermitted)
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.orgs.internal(ctx, "mint invitation id", err)
	}
	var project pgtype.UUID
	if scope.Project != "" {
		if project, err = parseUUID(scope.Project); err != nil {
			return nil, a.orgs.internal(ctx, "read project id", err)
		}
	}
	now := a.now()
	// An expired invitation for the same key would otherwise block this one.
	if _, err := a.store.DeleteExpiredInvitation(ctx, sqlc.DeleteExpiredInvitationParams{
		OrganizationID: org.ID, ProjectID: project, Email: email, Role: in.Body.Role, Now: pgTime(now),
	}); err != nil {
		return nil, a.orgs.internal(ctx, "clear expired invitation", err)
	}
	row, err := a.store.CreateInvitation(ctx, sqlc.CreateInvitationParams{
		ID: id, OrganizationID: org.ID, ProjectID: project, Email: email, Role: in.Body.Role,
		InvitedBy: s.UserID, CreatedAt: pgTime(now), ExpiresAt: pgTime(now.Add(InvitationTTL)),
	})
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		return nil, huma.Error409Conflict("that email already has a pending invitation to this role here; revoke it first to change it")
	case errors.As(err, &pgErr) && pgErr.Code == "23503":
		// The organization or the project was deleted since it was read.
		return nil, errNoSuchOrganization()
	case err != nil:
		return nil, a.orgs.internal(ctx, "create invitation", err)
	}
	row.EmailStatus, row.EmailAttemptedAt = a.deliver(ctx, row, org, now)
	return &InvitationOutput{Body: invitationFromRow(row)}, nil
}

// deliver sends the invitation's email and records what came of it, returning
// the status and attempt time to show. It never fails the caller: a failed
// send is logged and recorded as failed, and a failed record is logged and
// shown as it was meant to be.
func (a *InvitationAPI) deliver(ctx context.Context, row sqlc.OrganizationInvitation, org sqlc.Organization, now time.Time) (string, pgtype.Timestamptz) {
	status := EmailStatusNotConfigured
	attempted := pgtype.Timestamptz{}
	if a.mail.configured() {
		attempted = pgTime(now)
		status = EmailStatusSent
		if err := a.send(ctx, row, org); err != nil {
			status = EmailStatusFailed
			a.log.Warn("invitation email not sent", zap.String("request_id", RequestIDFromContext(ctx)),
				zap.String("invitation_id", uuidString(row.ID)), zap.String("error", huddlemail.Redact(err, a.mail.Secrets...)))
		}
	}
	// Recorded even if the client hung up while the email was sent.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := a.store.SetInvitationEmailStatus(rctx, sqlc.SetInvitationEmailStatusParams{ID: row.ID, EmailStatus: status, AttemptedAt: attempted}); err != nil {
		a.log.Error("record the invitation email status", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("invitation_id", uuidString(row.ID)), zap.Error(err))
	}
	return status, attempted
}

// send builds and sends the message for row.
func (a *InvitationAPI) send(ctx context.Context, row sqlc.OrganizationInvitation, org sqlc.Organization) error {
	// The reads and the send outlives a client that hangs up, but not a stalled backend.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), invitationEmailTimeout)
	defer cancel()
	msg := InvitationEmail{Organization: org.Name, Role: row.Role, Email: row.Email, SignInURL: a.mail.PublicURL}
	users, err := a.store.GetUsersBySubject(ctx, []string{row.InvitedBy})
	if err != nil {
		return fmt.Errorf("read the inviter: %w", err)
	}
	if len(users) > 0 {
		msg.Inviter = users[0].Name
	}
	if row.ProjectID.Valid {
		p, err := a.orgs.store.GetProject(ctx, row.ProjectID)
		if err != nil {
			return fmt.Errorf("read the project: %w", err)
		}
		msg.Project = p.Name
	}
	subject, text, htmlBody := msg.Render()
	_, err = a.mail.Sender.Send(ctx, huddlemail.Message{
		From: huddlemail.Address{Name: "Huddle", Email: a.mail.From}, To: []string{row.Email},
		Subject: subject, Text: text, HTML: htmlBody,
	})
	return err
}

// ResendInput is the request of POST .../invitations/{invitationID}/resend.
type ResendInput = InvitationRef

// Resend is POST /api/v1/orgs/{orgID}/invitations/{invitationID}/resend: it
// sends the invitation's email again and returns the invitation with the new
// status. The guard has checked RoleBindings: Create in the organization, and
// CanGrant on the role is asked here as Create asks it. At most one email per
// ResendInterval for each invitation (429 otherwise); an expired invitation
// is 404. With no mail sender it changes nothing and answers not_configured.
func (a *InvitationAPI) Resend(ctx context.Context, in *ResendInput) (*InvitationOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	org, err := a.orgs.organization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	var id pgtype.UUID
	if id.Scan(in.InvitationID) != nil {
		return nil, errNoSuchInvitation()
	}
	now := a.now()
	row, err := a.store.GetInvitation(ctx, sqlc.GetInvitationParams{ID: id, OrganizationID: org.ID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !row.ExpiresAt.Time.After(now)) {
		return nil, errNoSuchInvitation()
	}
	if err != nil {
		return nil, a.orgs.internal(ctx, "read invitation", err)
	}
	ok, err = a.grant.CanGrant(s.UserID, invitationScope(row), row.Role)
	if err != nil {
		return nil, a.orgs.bindError(ctx, row.Role, err)
	}
	if !ok {
		return nil, a.orgs.bindError(ctx, row.Role, db.ErrNotPermitted)
	}
	if !a.mail.configured() {
		row.EmailStatus = EmailStatusNotConfigured
		return &InvitationOutput{Body: invitationFromRow(row)}, nil
	}
	_, err = a.store.ClaimInvitationResend(ctx, sqlc.ClaimInvitationResendParams{
		ID: id, OrganizationID: org.ID, Now: pgTime(now), Cutoff: pgTime(now.Add(-ResendInterval)),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error429TooManyRequests("this invitation's email was sent a moment ago; wait a minute before sending it again")
	}
	if err != nil {
		return nil, a.orgs.internal(ctx, "claim the resend", err)
	}
	row.EmailStatus, row.EmailAttemptedAt = a.deliver(ctx, row, org, now)
	return &InvitationOutput{Body: invitationFromRow(row)}, nil
}

// List is GET /api/v1/orgs/{orgID}/invitations. The guard has checked
// RoleBindings: Read in the organization.
func (a *InvitationAPI) List(ctx context.Context, in *OrganizationRef) (*ListInvitationsOutput, error) {
	org, err := a.orgs.organization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.ListPendingInvitations(ctx, sqlc.ListPendingInvitationsParams{OrganizationID: org.ID, Now: pgTime(a.now())})
	if err != nil {
		return nil, a.orgs.internal(ctx, "list invitations", err)
	}
	out := &ListInvitationsOutput{}
	out.Body.Invitations = make([]Invitation, 0, len(rows))
	for _, r := range rows {
		out.Body.Invitations = append(out.Body.Invitations, invitationFromRow(r))
	}
	return out, nil
}

// Delete is DELETE /api/v1/orgs/{orgID}/invitations/{invitationID}: revokes
// an invitation, expired or not. The guard has checked RoleBindings: Delete
// in the organization, and CanGrant on the role is asked here, like removing
// a binding: nobody revokes a role they could not grant. A role CanGrant no
// longer knows, or that is too narrow for its place, can be revoked by
// anyone holding RoleBindings: Delete, since it can grant nothing anyway.
func (a *InvitationAPI) Delete(ctx context.Context, in *InvitationRef) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	org, err := a.orgs.organization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	var id pgtype.UUID
	if id.Scan(in.InvitationID) != nil {
		return nil, errNoSuchInvitation()
	}
	row, err := a.store.GetInvitation(ctx, sqlc.GetInvitationParams{ID: id, OrganizationID: org.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchInvitation()
	}
	if err != nil {
		return nil, a.orgs.internal(ctx, "read invitation", err)
	}
	ok, err = a.grant.CanGrant(s.UserID, invitationScope(row), row.Role)
	if err != nil && !errors.Is(err, db.ErrNotGrantable) && !errors.Is(err, db.ErrScopeTooNarrow) {
		return nil, a.orgs.bindError(ctx, row.Role, err)
	}
	if err == nil && !ok {
		return nil, a.orgs.bindError(ctx, row.Role, db.ErrNotPermitted)
	}
	n, err := a.store.DeleteInvitation(ctx, sqlc.DeleteInvitationParams{ID: id, OrganizationID: org.ID})
	if err != nil {
		return nil, a.orgs.internal(ctx, "delete invitation", err)
	}
	if n == 0 {
		return nil, errNoSuchInvitation()
	}
	return nil, nil
}

func errNoSuchInvitation() error { return huma.Error404NotFound("no such invitation") }

// Invitations converts pending invitations into bindings at sign-in
// (SignInGate.WithInvitations).
type Invitations struct {
	Store    InvitationStore
	Bindings OrganizationBindings
	Log      *zap.Logger
	// Now is the clock; nil reads time.Now.
	Now func() time.Time
}

// ConvertInvitations turns every pending invitation for email into a binding
// for sub, and deletes it. email must be the one Google reports as verified:
// the caller passes "" for an unverified or missing one, which converts
// nothing. Each invitation is bound as its inviter (db.Bind), so CanGrant is
// asked again now; if the inviter can no longer grant the role there
// (removed, demoted, the role gone) the invitation is void: dropped, logged
// with the reason, and grants nothing. A failure to write the policy or the
// store stops the run with the invitation still pending, so a later sign-in
// retries it.
//
// The first read is outside the binding lock, so a sign-in with no
// invitation never takes it; with one, the list is read again under the
// lock, and that list, each bind and each delete run under it, so two
// sign-ins for one invitation serialize and the second finds it gone; a
// second replica is stopped by the binding's own unique row, so it can only
// write the same binding twice, never two.
func (c Invitations) ConvertInvitations(ctx context.Context, sub, email string) (int, error) {
	email = NormalizeEmail(email)
	if email == "" || sub == "" {
		return 0, nil
	}
	log := c.Log
	if log == nil {
		log = zap.NewNop()
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	// The common sign-in has no invitation, so the lock is not taken for
	// it: a plain read first, and the lock only when it finds a row. The
	// reads are bounded so a stalled database cannot hold the binding lock.
	ctx, cancel := context.WithTimeout(ctx, convertTimeout)
	defer cancel()
	pending, err := c.Store.ListPendingInvitationsByEmail(ctx, sqlc.ListPendingInvitationsByEmailParams{Email: email, Now: pgTime(now())})
	if err != nil {
		return 0, err
	}
	if len(pending) == 0 {
		return 0, nil
	}
	converted := 0
	err = c.Bindings.Atomically(func() error {
		// Read again under the lock: a concurrent sign-in may have taken it.
		rows, err := c.Store.ListPendingInvitationsByEmail(ctx, sqlc.ListPendingInvitationsByEmailParams{Email: email, Now: pgTime(now())})
		if err != nil {
			return err
		}
		for _, r := range rows {
			scope := invitationScope(r)
			_, err := c.Bindings.Bind(r.InvitedBy, scope, sub, r.Role)
			if errors.Is(err, db.ErrPolicyWrite) {
				return err
			}
			if err != nil {
				log.Warn("invitation void: the inviter can no longer grant it",
					zap.String("invitation_id", uuidString(r.ID)), zap.String("organization", scope.Organization),
					zap.String("project", scope.Project), zap.String("role", r.Role),
					zap.String("invited_by", r.InvitedBy), zap.String("user_sub", sub), zap.Error(err))
			} else {
				converted++
			}
			if _, err := c.Store.DeleteInvitationByID(ctx, r.ID); err != nil {
				return err
			}
		}
		return nil
	})
	return converted, err
}
