package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// registerIntegrationEvents registers POST /integrations/{kind}/events
// (IMM-2997): the shared inbound webhook route. It is Public because GitHub
// and Slack sign with their own scheme and cannot hold a Huddle token; the
// handler verifies the signature before it parses anything.
func registerIntegrationEvents(router *server.Router, a *server.IntegrationEventsAPI) error {
	return server.RegisterHandler(router, server.Operation{
		OperationID: "integration-events",
		Method:      http.MethodPost,
		Path:        server.IntegrationEventsPath,
		Summary:     "Receive an integration's webhook",
		Permission:  server.Public,
	}, a.Handler())
}
