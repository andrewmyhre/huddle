package server

import (
	"context"
	"errors"
	"fmt"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// An organization's agent instructions (IMM-2567): text shared by every
// project in the organization, edited on the organization's settings page
// and layered with each project's own (IMM-2566, docs/agent-instructions.md).
// At every launch the organization's text comes first and the project's
// after it, each under a heading that names its source
// (composeAgentInstructions). A project cannot remove or override the
// organization's text, only add to it.
//
// Reading needs Organizations: Read and editing Organizations: Patch, an
// Organization Admin or Owner (the permission that renames the organization).
// Neither project token role holds either. Each change writes an
// organization_audit_events row (kind instructions) with the text it replaced
// kept beside it (organization_instruction_revisions).
//
// The same 32768 byte cap as a project's applies, and the organization's
// text and any one project's of it are capped together at
// maxCombinedInstructionBytes: an organization text that would leave some
// project no room is refused here, and a project text that does not fit
// beside the organization's is refused by the project's route.

// organizationInstructionsAuditSubject is the audit row's subject.
const organizationInstructionsAuditSubject = "agent instructions"

// organizationInstructionStore is what the organization instructions API
// reads and writes through. pgOrganizationInstructionStore is Postgres; a
// test uses a fake.
type organizationInstructionStore interface {
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	GetOrganizationInstructions(ctx context.Context, organizationID pgtype.UUID) (sqlc.OrganizationInstruction, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(organizationInstructionTx) error) error
}

// organizationInstructionTx is a write's transaction.
type organizationInstructionTx interface {
	LockOrganizationForInstructions(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	GetOrganizationInstructions(ctx context.Context, organizationID pgtype.UUID) (sqlc.OrganizationInstruction, error)
	UpsertOrganizationInstructions(ctx context.Context, arg sqlc.UpsertOrganizationInstructionsParams) (sqlc.OrganizationInstruction, error)
	DeleteOrganizationInstructions(ctx context.Context, organizationID pgtype.UUID) (int64, error)
	LongestProjectInstructionsInOrganization(ctx context.Context, organizationID pgtype.UUID) (int32, error)
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
	InsertOrganizationInstructionRevision(ctx context.Context, arg sqlc.InsertOrganizationInstructionRevisionParams) error
}

// pgOrganizationInstructionStore is organizationInstructionStore over a pool.
type pgOrganizationInstructionStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgOrganizationInstructionStore) inTx(ctx context.Context, fn func(organizationInstructionTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// OrganizationInstructionsInput names an organization's instructions.
type OrganizationInstructionsInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// SetOrganizationInstructionsInput is the request of PUT .../instructions.
type SetOrganizationInstructionsInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  struct {
		Body string `json:"body" doc:"The instructions: at most 32768 bytes of UTF-8 with no NUL, and with the longest of the organization's projects' own at most 40960 bytes. Empty clears them."`
	}
}

// OrganizationInstructionAPI serves the organization instructions routes.
type OrganizationInstructionAPI struct {
	store organizationInstructionStore
	log   *zap.Logger
}

// NewOrganizationInstructionAPI returns the handlers. pool is used only when
// a handler runs, so the OpenAPI command passes nil.
func NewOrganizationInstructionAPI(pool *pgxpool.Pool, log *zap.Logger) *OrganizationInstructionAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &OrganizationInstructionAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgOrganizationInstructionStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

func (a *OrganizationInstructionAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the organization instructions store failed; try again")
}

func organizationInstructionsAnswer(r sqlc.OrganizationInstruction) *ProjectInstructionsOutput {
	at := r.UpdatedAt.Time
	return &ProjectInstructionsOutput{Body: ProjectInstructions{Body: r.Body, UpdatedBy: r.UpdatedBy, UpdatedAt: &at}}
}

// Get is GET /api/v1/orgs/{orgID}/instructions.
func (a *OrganizationInstructionAPI) Get(ctx context.Context, in *OrganizationInstructionsInput) (*ProjectInstructionsOutput, error) {
	id, err := parseUUID(in.OrgID)
	if err != nil {
		return nil, errNoSuchOrganization()
	}
	if _, err := a.store.GetOrganization(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchOrganization()
	} else if err != nil {
		return nil, a.internal(ctx, "read organization", err)
	}
	row, err := a.store.GetOrganizationInstructions(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return &ProjectInstructionsOutput{}, nil
	} else if err != nil {
		return nil, a.internal(ctx, "read organization instructions", err)
	}
	return organizationInstructionsAnswer(row), nil
}

// Set is PUT /api/v1/orgs/{orgID}/instructions. It replaces the text and,
// when it changed, writes the audit row and the text it replaced in the same
// transaction. The same text again changes nothing and writes no row. Empty
// text clears them (audit action delete). A text that would leave one of the
// organization's projects over the combined cap is 422.
func (a *OrganizationInstructionAPI) Set(ctx context.Context, in *SetOrganizationInstructionsInput) (*ProjectInstructionsOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can change an organization's agent instructions")
	}
	org, err := parseUUID(in.OrgID)
	if err != nil {
		return nil, errNoSuchOrganization()
	}
	text := in.Body.Body
	if err := validateInstructions(text); err != nil {
		return nil, err
	}
	out := &ProjectInstructionsOutput{}
	changed := false
	err = a.store.inTx(ctx, func(tx organizationInstructionTx) error {
		if _, err := tx.LockOrganizationForInstructions(ctx, org); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchOrganization()
		} else if err != nil {
			return a.internal(ctx, "lock organization", err)
		}
		prev, err := tx.GetOrganizationInstructions(ctx, org)
		had := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return a.internal(ctx, "read organization instructions", err)
		}
		if prev.Body == text {
			if had {
				out = organizationInstructionsAnswer(prev)
			}
			return nil
		}
		// The organization's text goes first in every project's launch, so
		// it has to fit beside the longest of theirs.
		longest, err := tx.LongestProjectInstructionsInOrganization(ctx, org)
		if err != nil {
			return a.internal(ctx, "read the projects' instructions", err)
		}
		if len(text)+int(longest) > maxCombinedInstructionBytes {
			return errInstructions(fmt.Sprintf("these instructions are %d bytes and one of the organization's projects has %d bytes of its own: %d together, and the most is %d. Shorten these, or ask that project to shorten its own",
				len(text), longest, len(text)+int(longest), maxCombinedInstructionBytes))
		}
		action := "set"
		if text == "" {
			action = "delete"
			if _, err := tx.DeleteOrganizationInstructions(ctx, org); err != nil {
				return a.internal(ctx, "delete organization instructions", err)
			}
		} else {
			row, err := tx.UpsertOrganizationInstructions(ctx, sqlc.UpsertOrganizationInstructionsParams{OrganizationID: org, Body: text, UpdatedBy: s.UserID})
			if err != nil {
				return a.internal(ctx, "store organization instructions", err)
			}
			out = organizationInstructionsAnswer(row)
		}
		changed = true
		id, err := newUUID()
		if err != nil {
			return a.internal(ctx, "mint audit id", err)
		}
		if err := tx.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: org, Actor: s.UserID,
			Kind: "instructions", Action: action, Subject: organizationInstructionsAuditSubject}); err != nil {
			return a.internal(ctx, "write organization audit event", err)
		}
		if err := tx.InsertOrganizationInstructionRevision(ctx, sqlc.InsertOrganizationInstructionRevisionParams{AuditEventID: id, PreviousBody: prev.Body}); err != nil {
			return a.internal(ctx, "keep the replaced instructions", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if changed {
		a.log.Info("organization agent instructions changed",
			zap.String("request_id", RequestIDFromContext(ctx)), zap.String("organization", uuidString(org)),
			zap.Int("bytes", len(text)), zap.String("by", s.UserID))
	}
	return out, nil
}
