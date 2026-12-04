// Package integrations is the core of the Integration framework (ADR 0004,
// IMM-2989). An integration is an in-tree Go package under
// integrations/<kind>/ that owns protocol logic only; the core here owns
// persistence, permissions, audit and routing. The types below pass plain
// values and a narrow Host, so an integration never sees a database handle.
package integrations

import (
	"context"
	"net/http"
)

// Kinds are the closed set of integration kinds. The set is compiled in and
// mirrored by the check on organization_integrations.kind, so a new kind needs
// a migration.
const (
	KindGitHub = "github"
	KindEmail  = "email"
	KindSlack  = "slack"
	KindGoogle = "google"
)

// AuthModel says how an integration's connection is made.
type AuthModel string

const (
	AuthKeys       AuthModel = "keys"        // secrets typed in by an admin
	AuthAppInstall AuthModel = "app_install" // an app installed on the provider
	AuthOrgOAuth   AuthModel = "org_oauth"   // one OAuth grant for the organization
	AuthUserOAuth  AuthModel = "user_oauth"  // one OAuth grant per user
)

// Display is what a settings screen shows for an integration.
type Display struct {
	Name        string
	Description string
	Icon        string
	DocsURL     string
}

// Field is one setting an admin provides. Secret fields are write-only: the
// core seals them and never returns one. A ServerSet field is public but is
// written only by the server (a GitHub installation id bound through GitHub's
// own setup callback, ADR 0004 G1): an admin's request never sets it, and a
// save keeps the value already stored.
type Field struct {
	Name      string
	Label     string
	Secret    bool
	Required  bool
	ServerSet bool
}

// ConfigSchema describes what an admin sets: public fields and write-only
// secret fields.
type ConfigSchema struct {
	Fields []Field
}

// Config is an integration's settings, public and secret fields by name.
type Config struct {
	Public  map[string]any
	Secrets map[string]string
}

// TestResult is the outcome of a connection test.
type TestResult struct {
	OK      bool
	Message string
}

// Integration is what every integration implements. Optional capabilities are
// the separate interfaces below, discovered by interface assertion.
type Integration interface {
	Kind() string
	Display() Display

	// Config describes the fields; the core validates, seals and stores.
	Config() ConfigSchema
	// Validate adds the kind's own rules (an SMTP host is public, a Slack
	// token has the right shape).
	Validate(ctx context.Context, cfg Config) error
	Test(ctx context.Context, h Host, cfg Config) (TestResult, error)

	AuthModel() AuthModel
}

// Host is what the core hands an integration. It carries no database handle.
type Host interface {
	// Open unseals the integration's own sealed secrets.
	Open(sealed []byte) (map[string]string, error)
	// Audit records an integration event for the organization.
	Audit(kind, subject string) error
	// HTTP is a client with the public-address dialer rules.
	HTTP() *http.Client
}

// Call identifies who a capability call is for. Requester is the user the
// call acts for (ADR 0004 section 5.2).
type Call struct {
	OrganizationID string
	ProjectID      string
	SessionID      string
	Requester      string
}

// Tool describes one agent tool.
type Tool struct {
	Name        string
	Description string
	InputSchema []byte
}

// ToolResult is a tool call's outcome.
type ToolResult struct {
	Content []byte
	IsError bool
}

// Event is a verified inbound event.
type Event struct {
	Kind       string
	ReplayKey  string
	Payload    []byte
	Org        string
	ExternalID string
}

// Notification is an outbound message fed by the outbox.
type Notification struct {
	Kind    string
	Subject string
	Body    []byte
}

// Resource is something a project may associate with an integration (a
// repository, a channel).
type Resource struct {
	Kind  string
	ID    string
	Label string
}

// ToolProvider serves agent tools as a built-in MCP server.
type ToolProvider interface {
	ServerName() string
	Tools(ctx context.Context, h Host, c Call) ([]Tool, error)
	// CallTool runs one tool. An implementation must reject a name not in
	// Tools(); the server also checks, but this is the provider's own guard.
	CallTool(ctx context.Context, h Host, c Call, name string, args []byte) (ToolResult, error)
}

// EventReceiver handles inbound webhooks or sockets.
type EventReceiver interface {
	// Verify checks signature, timestamp and replay key.
	Verify(r *http.Request, body []byte, cfg Config) (Event, error)
	// Handle does the work of a verified event. Delivery is at-least-once: a
	// pod that dies mid-Handle leaves a claim the provider's redelivery takes
	// over after a stale window, so Handle must be idempotent.
	Handle(ctx context.Context, h Host, ev Event) error
}

// Notifier is an outbound sink fed by the outbox.
type Notifier interface {
	Notify(ctx context.Context, h Host, cfg Config, n Notification) error
}

// Linker lists and checks the resources a project may associate.
type Linker interface {
	Candidates(ctx context.Context, h Host, cfg Config, userID string) ([]Resource, error)
	Allowed(ctx context.Context, h Host, cfg Config, r Resource) error
}

// Mount is one volume an integration adds to a session pod (IMM-3028). It is
// generic: nothing here names a storage class. Name is the volume's name, a
// DNS label; ClaimName is the claim that backs it; Path is where the session
// sees it. A driver that honours mounts holds each to its own rules (the
// Kubernetes driver requires ClaimName to be the project's own claim for Name
// and Path to be /mnt/<Name>), so an integration cannot mount another
// project's storage.
type Mount struct {
	Name      string
	ClaimName string
	Path      string
	ReadOnly  bool
}

// SessionMounter adds mounts to a session's pod. It is optional, discovered
// by interface assertion; the other capabilities do not change how a session
// runs and this one does.
type SessionMounter interface {
	SessionMounts(ctx context.Context, h Host, c Call) ([]Mount, error)
}
