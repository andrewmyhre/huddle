// Package integrations is the core of the Integration framework (ADR 0004,
// IMM-2989). An integration is an in-tree Go package under
// integrations/<kind>/ that owns protocol logic only; the core here owns
// persistence, permissions, audit and routing. The types below pass plain
// values and a narrow Host, so an integration never sees a database handle.
package integrations

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// Kinds are the closed set of integration kinds. The set is compiled in and
// mirrored by the check on organization_integrations.kind, so a new kind needs
// a migration.
const (
	KindGitHub  = "github"
	KindEmail   = "email"
	KindSlack   = "slack"
	KindGoogle  = "google"
	KindVolumes = "volumes"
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

// Level is one place an integration is configured. A kind lists the levels it
// needs (Levels) and a JSON Schema for each (Schema); the core stores one
// document per level. IMM-3025.
type Level string

const (
	// LevelGlobal is the deployment's own config (environment or mounted file,
	// read at startup). It is never stored in the database and never returned
	// by an API.
	LevelGlobal Level = "global"
	// LevelOrg is an organization's config, set by its admins.
	LevelOrg Level = "org"
	// LevelProject is a project's config, set by its managers.
	LevelProject Level = "project"
	// LevelUser is one person's config for the kind.
	LevelUser Level = "user"
)

// AllLevels lists the four levels, widest first.
var AllLevels = []Level{LevelGlobal, LevelOrg, LevelProject, LevelUser}

// Valid reports whether l is one of the four levels.
func (l Level) Valid() bool {
	for _, a := range AllLevels {
		if a == l {
			return true
		}
	}
	return false
}

// Kind names an integration kind (the Kind* constants).
type Kind = string

// Config is one level's settings, public and secret fields by name.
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

	// Levels lists the levels this kind needs configured, in any order. A
	// kind may list any subset of the four, including none.
	Levels() []Level
	// Schema is the JSON Schema (an object schema) of the config at one level.
	// A property marked "writeOnly": true is a secret: the core seals it and
	// returns only whether it is set. A property marked "readOnly": true is set
	// by the server only (a GitHub installation id bound through GitHub's own
	// callback, ADR 0004 G1): a request never sets it and a save keeps the
	// stored value. The core validates every document against it on write. It
	// is called for the levels Levels lists, and returns the same bytes each
	// time.
	Schema(level Level) json.RawMessage
	// Requires lists the kinds that must be installed and enabled in the same
	// organization before this one can be installed or enabled, and that
	// cannot be disabled or removed while this one is enabled.
	Requires() []Kind
	// Validate adds the kind's own rules for one level (an SMTP host is
	// public, a Slack token has the right shape), after the schema passed.
	Validate(ctx context.Context, level Level, cfg Config) error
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
	// Type is the provider's own name for the event (GitHub's
	// X-GitHub-Event). Empty when the provider has no such notion.
	Type string
	// NoRoute marks a verified event that names no organization and needs
	// none (GitHub's ping). The route answers 200 without routing, claiming
	// or handling it.
	NoRoute bool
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
	// ExternalID is the provider's own stable id when the ID is a name that
	// can change (a GitHub repository's numeric id, IMM-2983). It is stored
	// with the link so a rename finds it again. Empty when ID is stable.
	ExternalID string
	// Attrs are display facts the candidates list shows beside the label (a
	// repository's visibility and default branch). They are not stored.
	Attrs map[string]string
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

// Linker lists and checks the resources a project may associate. A Linker
// holds the integration's stored secrets (cfg.Secrets): it must send them
// only to URLs it built itself from its own configuration, never to one that
// came from a request or from a provider answer.
type Linker interface {
	Candidates(ctx context.Context, h Host, cfg Config, userID string) ([]Resource, error)
	Allowed(ctx context.Context, h Host, cfg Config, r Resource) error
}

// TruncatingLinker is an optional capability of a Linker whose listing is
// capped: it says whether the answer stopped short. The candidates route then
// sets truncated, so a manager is told a repository may be missing.
type TruncatingLinker interface {
	CandidatesTruncated(ctx context.Context, h Host, cfg Config, userID string) ([]Resource, bool, error)
}

// LinkCheck is what a LinkChecker says about a resource that was just linked.
// Status is a short word a client can switch on; Message is for the manager.
type LinkCheck struct {
	Status  string
	Message string
}

// LinkChecker is an optional capability of a Linker: a read-only look at a
// resource the project is linking (IMM-2983 reads a repository's branch
// protection). Its answer is reported with the link and never blocks it; an
// error is reported as an unknown check, never as a refusal.
type LinkChecker interface {
	CheckLink(ctx context.Context, h Host, cfg Config, r Resource) (LinkCheck, error)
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

// SessionLaunch is what a launch already knows, handed to a SessionDescriber
// so a kind describes itself for session.md without a query of its own
// (IMM-3054). It holds names and paths, never a credential value.
type SessionLaunch struct {
	// Mounts are the volumes the launch mounts.
	Mounts []Mount
	// Repositories are the project's linked repositories and where each is
	// cloned in the session's repository workspace.
	Repositories []SessionRepository
	// GitHubToken: the launch holds a scoped GitHub token (GH_TOKEN).
	GitHubToken bool
	// MCPServers are the MCP server names attached to the session.
	MCPServers []string
}

// SessionRepository is one linked repository (owner/name) and its clone path.
type SessionRepository struct {
	Name, Path string
}

// CodeSpan is v as an inline code span for a session.md line: backticks and
// line breaks are removed first, so a value cannot close the span or start a
// new line of the file.
func CodeSpan(v string) string {
	v = strings.NewReplacer("`", "", "\n", " ", "\r", " ").Replace(v)
	return "`" + v + "`"
}

// SessionDescriber is an optional capability: the line session.md carries for
// the kind. ok false leaves the kind out of the file (it has nothing for this
// launch). A kind without it is listed as "<Name>: enabled". The line must not
// carry a secret value.
type SessionDescriber interface {
	SessionLine(in SessionLaunch) (line string, ok bool)
}

// ClassOffer is one storage class a project may pick for a volume: detected
// in the cluster and allowed by the global config.
type ClassOffer struct {
	Name        string
	Provisioner string
	// Default marks the cluster's default class.
	Default bool
	// Smallest and Largest are the volume sizes the global config allows for
	// the class, as quantities such as 1Gi and 50Gi.
	Smallest string
	Largest  string
}

// ClassLister lists the storage classes a project picks from. It is
// optional, discovered by interface assertion, and answers only what is both
// detected and allowed; it is empty while the kind is off.
type ClassLister interface {
	OfferedClasses(ctx context.Context) ([]ClassOffer, error)
}

// Refusal is an error a kind returns when the user's request breaks one of
// the kind's rules (a size over a limit, a name already used). The core
// answers it as a 422 carrying the text. Any other error from a hook is a
// failure of the kind's own backend (a cluster call) and is answered as a 502.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// StoredProjectConfig is another project's saved public config of the same
// kind, in the same organization.
type StoredProjectConfig struct {
	ProjectID string
	Public    map[string]any
}

// ProjectConfigSave is what a kind sees when a project-level save is about to
// be stored (IMM-3029). It runs after the schema and Validate passed, inside
// the transaction that holds the organization's integration lock, so a limit
// that spans the organization's projects cannot be crossed by two requests.
type ProjectConfigSave struct {
	OrganizationID string
	ProjectID      string
	// Old is the project's stored public config (nil when it has none).
	Old map[string]any
	// New is the config to store: the request's, with the server-set values
	// the project already had.
	New map[string]any
	// Others is every other project's stored config of this kind.
	Others []StoredProjectConfig
}

// ProjectConfigGuard is an optional capability: a kind that must check or
// complete a project-level save against state outside the document itself.
// GuardProjectConfig returns the public config to store (it may set the
// kind's server-set properties), or a Refusal. It may act on the outside
// world (provision a claim): an error leaves nothing stored, and what it did
// must be safe to repeat, because the transaction can still fail afterwards.
type ProjectConfigGuard interface {
	GuardProjectConfig(ctx context.Context, in ProjectConfigSave) (map[string]any, error)
	// GuardProjectConfigRemove is asked before a project's saved config is
	// removed, under the same lock. A Refusal keeps it.
	GuardProjectConfigRemove(ctx context.Context, in ProjectConfigSave) error
}

// OrganizationRemove is what a kind sees before its organization integration
// is removed.
type OrganizationRemove struct {
	OrganizationID string
	// Projects is every project's stored config of this kind.
	Projects []StoredProjectConfig
}

// OrganizationRemoveGuard is an optional capability: a kind whose project
// configs record state that outlives the integration row (a claim kept for
// its data). Removing the integration cascades its project configs, so the
// core asks first, under the organization lock, and a Refusal keeps the
// integration. Turning the integration off is not asked: the row and its
// project configs are kept.
type OrganizationRemoveGuard interface {
	GuardOrganizationRemove(ctx context.Context, in OrganizationRemove) error
}

// OrganizationState is an organization's state of a kind whose configuration
// lives outside organization_integrations (IMM-3005: the email backend, until
// its rows move into the table). It carries what the list shows and nothing
// secret: SecretsSet names the secret properties that have a stored value.
type OrganizationState struct {
	// ID is a stable id for the stored state (the email backend's key is the
	// organization id).
	ID         string
	Enabled    bool
	Config     map[string]any
	SecretsSet []string
	UpdatedBy  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// ExternalOrganizationState is an optional capability: a kind whose
// organization-level state is read from its own store, and edited through
// its own routes, rather than from organization_integrations. The core lists
// it with the installed integrations (a configured one only) and refuses to
// install, replace or remove it through the generic routes, which would
// write a second copy that nothing reads. ManagedPath is the route that does
// edit it.
type ExternalOrganizationState interface {
	// ManagedPath names the route that edits the kind, for the refusal text.
	ManagedPath() string
	// OrganizationState reads the organization's state. ok is false when the
	// organization has not configured the kind.
	OrganizationState(ctx context.Context, organizationID string) (st OrganizationState, ok bool, err error)
}
