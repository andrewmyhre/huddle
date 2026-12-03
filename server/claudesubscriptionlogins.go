package server

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// ClaudeSubscriptionLogins is the login relay's view of the subscription
// registry (IMM-2956): the relay's SubscriptionLoginStore over the owner-scoped
// ClaudeSubscriptionAPI. It does two things the registry does not.
//
//   - The registry's ErrNoSubscription is the relay's ErrSubscriptionNotFound,
//     so another user's subscription is the same 404 as a missing one.
//   - MarkError has no reason: the registry has no column for it (the reason
//     is the CLI's output, and storing it would store text the CLI may have
//     echoed a code into). The reason is shown only in the 422 of the code
//     route, so it is dropped here.
type ClaudeSubscriptionLogins struct{ A *ClaudeSubscriptionAPI }

var _ SubscriptionLoginStore = ClaudeSubscriptionLogins{}

func notFound(err error) error {
	if errors.Is(err, ErrNoSubscription) {
		return ErrSubscriptionNotFound
	}
	return err
}

// CheckOwner answers nil when owner has subscription id, in any status.
func (l ClaudeSubscriptionLogins) CheckOwner(ctx context.Context, owner, id string) error {
	uid, err := parseSubscriptionID(id)
	if err != nil {
		return ErrSubscriptionNotFound
	}
	_, err = l.A.q.GetClaudeSubscription(ctx, sqlc.GetClaudeSubscriptionParams{OwnerUserID: owner, ID: uid})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSubscriptionNotFound
	}
	return err
}

func (l ClaudeSubscriptionLogins) MarkLoginStarted(ctx context.Context, owner, id string) error {
	return notFound(l.A.MarkLoginStarted(ctx, owner, id))
}

func (l ClaudeSubscriptionLogins) MarkActive(ctx context.Context, owner, id, email, org string) error {
	return notFound(l.A.MarkActive(ctx, owner, id, email, org))
}

func (l ClaudeSubscriptionLogins) MarkSignedOut(ctx context.Context, owner, id string) error {
	return notFound(l.A.MarkSignedOut(ctx, owner, id))
}

// MarkError records the failure without the reason (see the type's comment).
func (l ClaudeSubscriptionLogins) MarkError(ctx context.Context, owner, id, _ string) error {
	return notFound(l.A.MarkError(ctx, owner, id))
}

// LoginMarker reads the row's status and attempt timestamps.
func (l ClaudeSubscriptionLogins) LoginMarker(ctx context.Context, owner, id string) (LoginMarker, error) {
	uid, err := parseSubscriptionID(id)
	if err != nil {
		return LoginMarker{}, ErrSubscriptionNotFound
	}
	row, err := l.A.q.GetClaudeSubscription(ctx, sqlc.GetClaudeSubscriptionParams{OwnerUserID: owner, ID: uid})
	if errors.Is(err, pgx.ErrNoRows) {
		return LoginMarker{}, ErrSubscriptionNotFound
	}
	if err != nil {
		return LoginMarker{}, err
	}
	return LoginMarker{Status: row.Status, StartedAt: row.LoginStartedAt, ErrorAt: row.LoginErrorAt}, nil
}

// RestoreLoginMarker puts the row back to prior while login_started_at still
// equals written's. A row that moved on is left alone, and is not an error.
func (l ClaudeSubscriptionLogins) RestoreLoginMarker(ctx context.Context, owner, id string, prior, written LoginMarker) error {
	uid, err := parseSubscriptionID(id)
	if err != nil {
		return ErrSubscriptionNotFound
	}
	if !written.StartedAt.Valid {
		return nil
	}
	_, err = l.A.q.RestoreClaudeSubscriptionLoginMarker(ctx, sqlc.RestoreClaudeSubscriptionLoginMarkerParams{
		Status: prior.Status, LoginStartedAt: prior.StartedAt, LoginErrorAt: prior.ErrorAt,
		OwnerUserID: owner, ID: uid, WrittenStartedAt: written.StartedAt})
	return err
}
