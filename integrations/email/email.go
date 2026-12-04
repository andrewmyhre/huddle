// Package email is the email integration kind (IMM-3005, IMM-3006, epic
// IMM-2991, ADR 0004 sections 3 and 7.1). An organization's email backend,
// AWS SES or SMTP, is its organization_integrations row of kind email: the
// public sender and server settings in config, the SES secret access key or
// the SMTP password in the row's one sealed secrets box.
//
// The row is edited at /api/v1/orgs/{orgID}/email, not through the generic
// PUT and DELETE, which refuse it with 409 (integrations.RouteManaged): the
// email route checks what a schema cannot (an SMTP host that resolves only to
// public addresses, the sender identity, which secret may be kept when the
// destination changes) and writes the audit row of kind email. The generic
// routes list and read it like any other kind.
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

// Integration is the email kind. Build it with New.
type Integration struct{}

var (
	_ integrations.Integration  = (*Integration)(nil)
	_ integrations.RouteManaged = (*Integration)(nil)
)

// New returns the kind.
func New() *Integration { return &Integration{} }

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

// Levels is the organization: one backend per organization.
func (*Integration) Levels() []integrations.Level {
	return []integrations.Level{integrations.LevelOrg}
}

// orgSchema is the stored shape of the backend. The route holds the rules a
// schema cannot express (a kind's own fields, the host check), so the schema
// is the closed list of properties and their types and bounds.
const orgSchema = `{
 "type": "object",
 "required": ["kind", "sender_address"],
 "additionalProperties": false,
 "properties": {
  "kind": {"type": "string", "title": "Backend", "enum": ["ses", "smtp"]},
  "sender_address": {"type": "string", "title": "From address", "minLength": 3, "maxLength": 254},
  "sender_domain": {"type": "string", "title": "Sender domain", "maxLength": 253},
  "address_template": {"type": "string", "title": "Project address template", "maxLength": 64},
  "ses_region": {"type": "string", "title": "SES region", "maxLength": 32},
  "ses_access_key_id": {"type": "string", "title": "SES access key id", "maxLength": 128},
  "ses_secret_access_key": {"type": "string", "title": "SES secret access key", "writeOnly": true, "maxLength": 8192},
  "smtp_host": {"type": "string", "title": "SMTP host", "maxLength": 253},
  "smtp_port": {"type": "integer", "title": "SMTP port", "minimum": 1, "maximum": 65535},
  "smtp_tls": {"type": "string", "title": "SMTP encryption", "enum": ["starttls", "implicit"]},
  "smtp_username": {"type": "string", "title": "SMTP username", "maxLength": 256},
  "smtp_password": {"type": "string", "title": "SMTP password", "writeOnly": true, "maxLength": 8192}
 }
}`

// Schema is the organization's backend document.
func (*Integration) Schema(level integrations.Level) json.RawMessage {
	if level == integrations.LevelOrg {
		return json.RawMessage(orgSchema)
	}
	return json.RawMessage(`{"type":"object","additionalProperties":false}`)
}

// Requires is nothing.
func (*Integration) Requires() []integrations.Kind { return nil }

// Validate accepts what the schema accepts: the email route checks the rest.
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
