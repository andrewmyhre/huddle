// Package email is the email integration kind (IMM-3005, epic IMM-2991, ADR
// 0004 sections 3 and 7.1). It exposes an organization's existing email
// backend (table organization_email_backends, edited at
// /api/v1/orgs/{orgID}/email) in the organization integrations list, so the
// framework shows one place for everything an organization connects.
//
// Nothing moves. The backend keeps its own table, its own routes, its own
// sealing and its own sender (server.OrganizationEmailAPI.SenderFor); this
// kind only reads its state. It lists no level, so the generic PUT and DELETE
// have nothing to write: the core refuses them and points at ManagedPath
// (integrations.ExternalOrganizationState). IMM-3006 migrates the rows into
// organization_integrations and reserves the built-in server names.
//
// It adds no session.md line (no SessionDescriber): the agent-facing part of
// email is the huddle_mail built-in MCP server, which session.md already
// lists with the launch's MCP servers, and an integration line would restate
// it. It adds no tools of its own either.
package email

import (
	"context"
	"encoding/json"

	"github.com/andrewmyhre/huddle/integrations"
)

// Kind is this integration's kind.
const Kind = integrations.KindEmail

// ManagedPath is the route that reads and replaces the backend.
const ManagedPath = "/api/v1/orgs/{orgID}/email"

// Reader reads an organization's email backend as integration state. ok is
// false when the organization has none.
type Reader func(ctx context.Context, organizationID string) (st integrations.OrganizationState, ok bool, err error)

// Integration is the email kind. Build it with New.
type Integration struct {
	read Reader
}

var (
	_ integrations.Integration               = (*Integration)(nil)
	_ integrations.ExternalOrganizationState = (*Integration)(nil)
)

// New returns the kind. read is the server's reader of the backend table.
func New(read Reader) *Integration { return &Integration{read: read} }

// Kind is "email".
func (*Integration) Kind() string { return Kind }

// Display is what the settings screen shows.
func (*Integration) Display() integrations.Display {
	return integrations.Display{
		Name:        "Email",
		Description: "The organization's own email backend, AWS SES or SMTP, that Huddle Mail sends through. Configured on the Email tab.",
		Icon:        "mail",
	}
}

// Levels is empty: the backend is configured through its own route, not
// through a level document of the framework.
func (*Integration) Levels() []integrations.Level { return nil }

// Schema is never asked for: no level is listed.
func (*Integration) Schema(integrations.Level) json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false}`)
}

// Requires is nothing.
func (*Integration) Requires() []integrations.Kind { return nil }

// Validate accepts nothing to validate: there is no level to write.
func (*Integration) Validate(context.Context, integrations.Level, integrations.Config) error {
	return nil
}

// Test does not send: the test send is POST /api/v1/orgs/{orgID}/email/test,
// which needs the caller's own verified address.
func (*Integration) Test(context.Context, integrations.Host, integrations.Config) (integrations.TestResult, error) {
	return integrations.TestResult{Message: "send the test message from the Email tab"}, nil
}

// AuthModel is keys: an SES access key or an SMTP password typed in.
func (*Integration) AuthModel() integrations.AuthModel { return integrations.AuthKeys }

// ManagedPath is the email backend route.
func (*Integration) ManagedPath() string { return ManagedPath }

// OrganizationState reads the backend. With no reader it reports none.
func (i *Integration) OrganizationState(ctx context.Context, organizationID string) (integrations.OrganizationState, bool, error) {
	if i.read == nil {
		return integrations.OrganizationState{}, false, nil
	}
	return i.read(ctx, organizationID)
}
