package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The Claude subscription login relay (IMM-2961, docs/subscriptions.md):
// the signed-in user's own subscriptions, under /api/v1/me. Authenticated and
// nothing more, as the personal MCP routes are: every call is keyed by the
// caller's subject, and the guard refuses every token on an Authenticated
// route.
var claudeLoginOwn = server.Authenticated

const claudeLoginNote = " Only the signed-in user's own subscriptions: another user's is 404, for an Admin too. Every token (project, organization and install) is refused."

// registerClaudeLogin registers the login relay routes.
func registerClaudeLogin(router *server.Router, a *server.ClaudeLoginAPI) error {
	tags := []string{"subscriptions"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "start-my-subscription-login", Method: http.MethodPost, Path: server.MeSubscriptionLoginPath,
			Summary:     "Start signing a Claude subscription in",
			Description: "Starts Claude Code's own sign-in (claude auth login --claudeai) in a short-lived pod whose credential store is the subscription's volume, and answers with the address to open in a browser once the sign-in has printed it. After signing in, the page shows a code; send it with POST .../login/code before expires_at (ten minutes). The subscription is pending_login meanwhile. 409 while a sign-in or sign-out of the subscription runs; 502 when the sign-in could not start or ended without an address; 504 when it gave none in time; 503 while sign-in is not available." + claudeLoginNote,
			Tags:        tags, Permission: claudeLoginOwn,
		}, a.StartLogin),
		server.Register(router, server.Operation{
			OperationID: "submit-my-subscription-login-code", Method: http.MethodPost, Path: server.MeSubscriptionLoginCodePath,
			Summary:     "Finish a subscription's sign-in with the code the page showed",
			Description: "Relays the code (code#state) to the running sign-in and answers with the outcome: status active and the account Claude Code reported. The code is never logged, stored or returned. One code per sign-in: a wrong one fails it (422, and the subscription is error), and a new sign-in is needed. 404 when no sign-in of the subscription is running; 422 for something that is not a code; 504 when the sign-in has not finished in time (read the subscription's status)." + claudeLoginNote,
			Tags:        tags, Permission: claudeLoginOwn,
		}, a.SubmitLoginCode),
		server.Register(router, server.Operation{
			OperationID: "cancel-my-subscription-login", Method: http.MethodDelete, Path: server.MeSubscriptionLoginPath,
			Summary:     "Cancel a subscription's sign-in",
			Description: "Ends the running sign-in and its pod; the subscription is error (cancelled). 404 when none is running." + claudeLoginNote,
			Tags:        tags, Permission: claudeLoginOwn,
		}, a.CancelLogin),
		server.Register(router, server.Operation{
			OperationID: "logout-my-subscription", Method: http.MethodPost, Path: server.MeSubscriptionLogoutPath,
			Summary:     "Sign a Claude subscription out",
			Description: "Runs Claude Code's claude auth logout against the subscription's volume, which removes the credential, and answers status signed_out. 409 while a sign-in or sign-out of the subscription runs; 502 when the sign-out failed (the subscription keeps its status)." + claudeLoginNote,
			Tags:        tags, Permission: claudeLoginOwn,
		}, a.Logout),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
