package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The Claude subscription routes (IMM-2956): the signed-in user's own Claude
// subscriptions, under /api/v1/me. They are Authenticated and
// nothing more: the handlers key every read and write by the caller's own
// subject, so there is no permission to hold, and the guard refuses a project
// token on every Authenticated route. An Admin has no more reach here than
// anyone else.
var subscriptionOwn = server.Authenticated

const subscriptionNote = " Only the signed-in user's own subscriptions: another user's is 404, for an Organization Owner and the Admin too. Every token is refused. Huddle stores no credential: it lives in the subscription's own volume, written by Claude Code at sign-in."

// registerClaudeSubscriptions registers the subscription routes.
func registerClaudeSubscriptions(router *server.Router, a *server.ClaudeSubscriptionAPI) error {
	tags := []string{"subscriptions"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-my-subscriptions", Method: http.MethodGet, Path: server.MeSubscriptionsPath,
			Summary:     "List the signed-in user's own Claude subscriptions",
			Description: "Each with its optional name, status, the account its sign-in reported and whether it is the default." + subscriptionNote,
			Tags:        tags, Permission: subscriptionOwn,
		}, a.List),
		server.Register(router, server.Operation{
			OperationID: "create-my-subscription", Method: http.MethodPost, Path: server.MeSubscriptionsPath,
			Summary:     "Register a Claude subscription",
			Description: "Creates the subscription and its auth volume (claude-auth-<id>), status pending_login; the user signs in afterwards. 422 for a name over 64 characters or with a control character; 409 for a name the user already uses and when the user has 5 subscriptions; 503 when volumes are not enabled. The row is stored before the volume is made, so a refused create makes no volume. The user's first subscription becomes the default." + subscriptionNote,
			Tags:        tags, Permission: subscriptionOwn, DefaultStatus: http.StatusCreated,
		}, a.Create),
		server.Register(router, server.Operation{
			OperationID: "patch-my-subscription", Method: http.MethodPatch, Path: server.MeSubscriptionPath,
			Summary:     "Rename a subscription or make it the default",
			Description: "name (empty clears it) and is_default; making one the default clears the previous default. 404 for a subscription the user does not have; 409 for a name the user already uses." + subscriptionNote,
			Tags:        tags, Permission: subscriptionOwn,
		}, a.Patch),
		server.Register(router, server.Operation{
			OperationID: "delete-my-subscription", Method: http.MethodDelete, Path: server.MeSubscriptionPath,
			Summary:     "Remove a subscription",
			Description: "Deletes the subscription and its auth volume; the volume's storage class (longhorn, reclaim policy Delete) deletes the credential with it. Deleting the default leaves no default. 404 for a subscription the user does not have; 503 when volumes are not enabled (the row is kept, so no volume is orphaned)." + subscriptionNote,
			Tags:        tags, Permission: subscriptionOwn,
		}, a.Delete),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
