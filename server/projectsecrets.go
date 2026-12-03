package server

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/secretbox"
)

// Project secrets (IMM-2461, ADR 0002 sections 4 to 6). A project's
// Secrets Manager (or anyone above, a Project Manager first) sets values a
// session's harness receives as environment variables. The API is
// write-only: a value goes in through PUT and never comes back out. No
// answer, error, log line or audit row carries one; the list shows names.
//
// A value is sealed with the credentials key (secretbox), bound to its
// row's id, exactly as a provider's credential is (ProviderAPI). It is
// opened only by LaunchEnv, when a session is launched
// (SessionAPI.withProjectSecrets), into that launch's own Secret,
// and every value is added to the run's scrubber and named in
// ProjectSecretNamesEnv so the harness redacts it whatever its name.
//
// Every change writes a project_audit_events row in the same transaction,
// and a log line in the api scope, each with the name only.

// ProjectSecretNamesEnv is the env var a launch names its project secrets
// in, comma separated, so the harness redacts their values from its logs
// and from tool input and output whatever the names look like
// (harnesses/claude, secretValues). It carries names, never values.
const ProjectSecretNamesEnv = "HUDDLE_SECRET_NAMES"

// The limits of ADR 0002, 4.1.
const (
	// maxProjectSecrets is the most secrets a project may hold.
	maxProjectSecrets = 50
	// maxSecretValue is the longest value, in bytes.
	maxSecretValue = 8192
	// maxAuditEvents is the most audit rows a list returns.
	maxAuditEvents = 100
)

// secretNamePattern is what a secret's name may be: an environment
// variable name in upper case, at most 64 characters. The migration's
// CHECK is the same expression.
const secretNamePattern = `^[A-Z_][A-Z0-9_]{0,63}$`

var secretName = regexp.MustCompile(secretNamePattern)

// reservedSecretNames are names a project secret may not take, beyond the
// prefixes: the kube driver's own (harness/runtime/kube, reserved) and the
// ones that change how the harness itself runs rather than what the agent
// can reach. A server-set value wins on any collision regardless
// (launchSession), so these refusals say so at the door instead.
//
// The second group would let a value turn off or redirect TLS checking,
// route the harness's traffic (the provider's credential with it) through
// another host, or run a script in every shell the agent starts. The
// lower-case proxy names, which curl and node also read, are refused by
// the name pattern already; they are listed so the set says what it means.
var reservedSecretNames = map[string]bool{
	"HOME": true, "PATH": true, "NODE_OPTIONS": true, "NODE_PATH": true,

	"NODE_TLS_REJECT_UNAUTHORIZED": true, "NODE_EXTRA_CA_CERTS": true, "NODE_DEBUG": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	"HTTPS_PROXY": true, "HTTP_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true,
	"https_proxy": true, "http_proxy": true, "all_proxy": true, "no_proxy": true,
	"BASH_ENV": true, "ENV": true,
}

// reservedSecretPrefixes: HUDDLE_ is the hub's and the harness's own
// switches, ANTHROPIC_ the provider's credential and endpoint, CLAUDE_ the
// SDK's; LD_ would let a value load code into the harness.
var reservedSecretPrefixes = []string{"HUDDLE_", "ANTHROPIC_", "CLAUDE_", "LD_"}

// errSecretRule is why a secret cannot be stored; the answer is 422. It
// never carries a value.
type errSecretRule string

func (e errSecretRule) Error() string { return string(e) }

// validateSecretName reports why name may not be a project secret's, or nil.
func validateSecretName(name string) error {
	if !secretName.MatchString(name) {
		return errSecretRule("a secret's name must be 1 to 64 upper-case letters, digits or underscores, not starting with a digit")
	}
	if reservedSecretNames[name] {
		return errSecretRule(name + " is reserved: it changes how the harness itself runs")
	}
	for _, p := range reservedSecretPrefixes {
		if strings.HasPrefix(name, p) {
			return errSecretRule("names starting " + p + " are reserved for the server and the harness")
		}
	}
	return nil
}

// validateSecretValue reports why value may not be stored, or nil. The
// message never quotes it.
func validateSecretValue(value string) error {
	switch {
	case value == "":
		return errSecretRule("the value is empty; delete the secret instead")
	case len(value) > maxSecretValue:
		return errSecretRule(fmt.Sprintf("the value is longer than %d bytes", maxSecretValue))
	case !utf8.ValidString(value):
		return errSecretRule("the value is not valid UTF-8")
	case strings.ContainsRune(value, 0):
		return errSecretRule("the value contains a NUL character, which an environment variable cannot hold")
	}
	return nil
}

// projectSecretStore is what the secrets API reads and writes through.
// pgSecretStore is Postgres; a test uses a fake.
type projectSecretStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	ListProjectSecretNames(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectSecretNamesRow, error)
	ListProjectSecretValues(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectSecretValuesRow, error)
	ListProjectAuditEvents(ctx context.Context, arg sqlc.ListProjectAuditEventsParams) ([]sqlc.ProjectAuditEvent, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(projectSecretTx) error) error
}

// projectSecretTx is a write's transaction.
type projectSecretTx interface {
	LockProjectForSecrets(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	GetProjectSecretID(ctx context.Context, arg sqlc.GetProjectSecretIDParams) (pgtype.UUID, error)
	CountProjectSecrets(ctx context.Context, projectID pgtype.UUID) (int64, error)
	InsertProjectSecret(ctx context.Context, arg sqlc.InsertProjectSecretParams) error
	ReplaceProjectSecret(ctx context.Context, arg sqlc.ReplaceProjectSecretParams) (int64, error)
	DeleteProjectSecret(ctx context.Context, arg sqlc.DeleteProjectSecretParams) (int64, error)
	InsertProjectAuditEvent(ctx context.Context, arg sqlc.InsertProjectAuditEventParams) error
}

// pgSecretStore is projectSecretStore over a pool.
type pgSecretStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgSecretStore) inTx(ctx context.Context, fn func(projectSecretTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// ProjectSecret is a project secret as the API shows it: never its value.
type ProjectSecret struct {
	Name      string    `json:"name"`
	ValueSet  bool      `json:"value_set" doc:"Always true: a secret exists only with a value. The value itself is write-only and never returned."`
	CreatedBy string    `json:"created_by" doc:"The OIDC subject of the person who first set it."`
	UpdatedBy string    `json:"updated_by" doc:"The OIDC subject of the person who last set it."`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ProjectAuditEvent is one change to a project's secrets (or, later, its
// egress). Never a value.
type ProjectAuditEvent struct {
	ID      string    `json:"id" format:"uuid"`
	Actor   string    `json:"actor" doc:"The OIDC subject of the person who made the change."`
	Kind    string    `json:"kind" enum:"secret,egress,image,permission_mode,instructions,conversation_title,participant,mcp_server,session_model,session_image,token"`
	Action  string    `json:"action" enum:"set,replace,delete,enable,disable,default,invite,join,dismiss,leave,remove,create,revoke,rotate,message" doc:"For a participant (IMM-2606): invite, join, dismiss (an invitation declined), leave, or remove (a participant removed or an invitation cancelled). For a secret: set (a new name), replace (a new value for a name it had) or delete. For egress: enable (an entry added to the allow-list) or disable (one removed). For an image: enable (allowed), disable (removed) or default (made the default). For instructions: set (new text) or delete (cleared). For a token (IMM-2839): create, revoke or rotate, the subject being the token's name and role; message (IMM-2871) is a message sent with a personal token, the actor being the user it acts as and the subject the token's name, id and the session. For an MCP server (IMM-2673): set (registered), replace (edited, enabled or disabled) or delete."`
	Subject string    `json:"subject" doc:"The secret's name, the egress target, the image's name and id, an MCP server's name, or agent instructions. Never a value, and never the instructions' text."`
	At      time.Time `json:"at"`
}

// ProjectSecretsInput names a project's secrets.
type ProjectSecretsInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ListProjectSecretsOutput is the response of GET .../secrets.
type ListProjectSecretsOutput struct {
	Body struct {
		Secrets []ProjectSecret `json:"secrets" nullable:"false" doc:"By name. Never a value."`
	}
}

// ProjectSecretInput names one secret of a project.
type ProjectSecretInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Name      string `path:"name" minLength:"1" maxLength:"64" doc:"The environment variable the harness receives it as: upper-case letters, digits and underscores, not starting with a digit. Names starting HUDDLE_, ANTHROPIC_, CLAUDE_ or LD_, and HOME, PATH, NODE_OPTIONS and NODE_PATH, are reserved."`
}

// SetProjectSecretInput is the request of PUT .../secrets/{name}.
type SetProjectSecretInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Name      string `path:"name" minLength:"1" maxLength:"64" doc:"The environment variable the harness receives it as: upper-case letters, digits and underscores, not starting with a digit. Names starting HUDDLE_, ANTHROPIC_, CLAUDE_ or LD_, and HOME, PATH, NODE_OPTIONS and NODE_PATH, are reserved."`
	Body      struct {
		// No schema bounds on the value: the handler checks it, so no
		// validation error can be about the value (huma's are scrubbed of
		// values anyway, router.go).
		Value string `json:"value" writeOnly:"true" doc:"The value. Write-only: it is never returned. 1 to 8192 bytes of UTF-8 with no NUL. A value shorter than 8 characters is not redacted from the agent's output."`
	}
}

// SetProjectSecretOutput is the response of PUT .../secrets/{name}.
type SetProjectSecretOutput struct {
	Body struct {
		Secret  ProjectSecret `json:"secret" doc:"The secret as stored. Never its value."`
		Created bool          `json:"created" doc:"True when the name was new, false when an existing value was replaced."`
	}
}

// ProjectAuditEventsInput is the request of GET .../audit-events.
type ProjectAuditEventsInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Kind      string `query:"kind" enum:"secret,egress,image,instructions,participant,mcp_server,session_model,session_image,token" default:"secret" doc:"Which changes to list."`
}

// ListProjectAuditEventsOutput is the response of GET .../audit-events.
type ListProjectAuditEventsOutput struct {
	Body struct {
		Events []ProjectAuditEvent `json:"events" nullable:"false" doc:"Newest first, at most 100."`
	}
}

// ProjectSecretAPI serves the project secret routes.
type ProjectSecretAPI struct {
	store projectSecretStore
	box   *secretbox.Box
	// authz decides the replace's own check (Secrets: Patch); nil refuses
	// every replace.
	authz Authorizer
	log   *zap.Logger
}

// NewProjectSecretAPI returns the project secret handlers. pool and box are
// used only when a handler runs, so the OpenAPI command passes nil.
func NewProjectSecretAPI(pool *pgxpool.Pool, box *secretbox.Box, authz Authorizer, log *zap.Logger) *ProjectSecretAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &ProjectSecretAPI{box: box, authz: authz, log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgSecretStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

func errSecretCaller() error {
	return huma.Error403Forbidden("only a signed-in user can manage project secrets")
}

func errNoSuchSecret() error { return huma.Error404NotFound("no such secret") }

// secretsPatch is the permission a replace needs on top of the route's
// Secrets: Create (ADR 0002, section 5).
var secretsPatch = Permission{Resource: Secrets, Verb: Patch}

// project is the project in, or 404.
func (a *ProjectSecretAPI) project(ctx context.Context, raw string) (pgtype.UUID, error) {
	id, err := parseProjectID(raw)
	if err != nil {
		return id, err
	}
	if _, err := a.store.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return id, errNoSuchProject()
	} else if err != nil {
		return id, a.internal(ctx, "read project", err)
	}
	return id, nil
}

// List is GET /api/v1/projects/{projectID}/secrets: the names, never a
// value.
func (a *ProjectSecretAPI) List(ctx context.Context, in *ProjectSecretsInput) (*ListProjectSecretsOutput, error) {
	if err := refuseToken(ctx, "list a project's secrets"); err != nil {
		return nil, err
	}
	id, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.ListProjectSecretNames(ctx, id)
	if err != nil {
		return nil, a.internal(ctx, "list project secrets", err)
	}
	out := &ListProjectSecretsOutput{}
	out.Body.Secrets = make([]ProjectSecret, 0, len(rows))
	for _, r := range rows {
		out.Body.Secrets = append(out.Body.Secrets, ProjectSecret{Name: r.Name, ValueSet: true,
			CreatedBy: r.CreatedBy, UpdatedBy: r.UpdatedBy, CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time})
	}
	return out, nil
}

// Set is PUT /api/v1/projects/{projectID}/secrets/{name}: it stores a new
// secret or replaces an existing one's value, and writes the audit row in
// the same transaction. A new name needs the route's Secrets: Create; an
// existing one also Secrets: Patch, checked here (403 without it). 422 for
// a name or value the rules refuse, or a 51st secret.
func (a *ProjectSecretAPI) Set(ctx context.Context, in *SetProjectSecretInput) (*SetProjectSecretOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errSecretCaller()
	}
	if err := validateSecretName(in.Name); err != nil {
		return nil, huma.Error422UnprocessableEntity(err.Error())
	}
	if err := validateSecretValue(in.Body.Value); err != nil {
		return nil, huma.Error422UnprocessableEntity(err.Error())
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if a.box == nil {
		return nil, huma.Error503ServiceUnavailable("project secrets cannot be stored on this server: it has no credentials key")
	}
	var created bool
	err = a.store.inTx(ctx, func(tx projectSecretTx) error {
		org, err := tx.LockProjectForSecrets(ctx, project)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchProject()
		} else if err != nil {
			return a.internal(ctx, "lock project", err)
		}
		id, err := tx.GetProjectSecretID(ctx, sqlc.GetProjectSecretIDParams{ProjectID: project, Name: in.Name})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			created = true
		case err != nil:
			return a.internal(ctx, "read project secret", err)
		}
		if created {
			n, err := tx.CountProjectSecrets(ctx, project)
			if err != nil {
				return a.internal(ctx, "count project secrets", err)
			}
			if n >= maxProjectSecrets {
				return huma.Error422UnprocessableEntity(fmt.Sprintf("the project already has %d secrets, the most it may hold", maxProjectSecrets))
			}
			if id, err = newUUID(); err != nil {
				return a.internal(ctx, "mint secret id", err)
			}
		} else if !a.mayPatch(s.UserID, project, org) {
			return huma.Error403Forbidden("replacing a secret's value needs " + secretsPatch.String())
		}
		sealed, err := a.box.Seal([]byte(in.Body.Value), secretAAD(id, project, in.Name))
		if err != nil {
			return a.internal(ctx, "seal project secret", err)
		}
		action := "replace"
		if created {
			action = "set"
			err = tx.InsertProjectSecret(ctx, sqlc.InsertProjectSecretParams{ID: id, ProjectID: project, Name: in.Name, ValueCiphertext: sealed, CreatedBy: s.UserID})
		} else {
			var n int64
			n, err = tx.ReplaceProjectSecret(ctx, sqlc.ReplaceProjectSecretParams{ID: id, ProjectID: project, ValueCiphertext: sealed, UpdatedBy: s.UserID})
			if err == nil && n == 0 {
				err = errors.New("the secret row vanished under its project's lock")
			}
		}
		if err != nil {
			return a.internal(ctx, "store project secret", err)
		}
		return a.audit(ctx, tx, project, s.UserID, action, in.Name)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project secret "+map[bool]string{true: "set", false: "replaced"}[created],
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(project)),
		zap.String("name", in.Name), zap.String("by", s.UserID))
	// Read back for the answer, so it carries the stored times.
	rows, err := a.store.ListProjectSecretNames(ctx, project)
	if err != nil {
		return nil, a.internal(ctx, "list project secrets", err)
	}
	out := &SetProjectSecretOutput{}
	out.Body.Created = created
	for _, r := range rows {
		if r.Name == in.Name {
			out.Body.Secret = ProjectSecret{Name: r.Name, ValueSet: true, CreatedBy: r.CreatedBy, UpdatedBy: r.UpdatedBy,
				CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time}
		}
	}
	if out.Body.Secret.Name == "" {
		// Deleted between the commit and the read: say what was stored.
		out.Body.Secret = ProjectSecret{Name: in.Name, ValueSet: true, CreatedBy: s.UserID, UpdatedBy: s.UserID}
	}
	return out, nil
}

// Delete is DELETE /api/v1/projects/{projectID}/secrets/{name}: it removes
// the secret and writes the audit row in the same transaction. A running
// session keeps the value it was launched with; the next launch does
// not get it. 404 for a name the project does not have.
func (a *ProjectSecretAPI) Delete(ctx context.Context, in *ProjectSecretInput) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errSecretCaller()
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	err = a.store.inTx(ctx, func(tx projectSecretTx) error {
		if _, err := tx.LockProjectForSecrets(ctx, project); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchProject()
		} else if err != nil {
			return a.internal(ctx, "lock project", err)
		}
		n, err := tx.DeleteProjectSecret(ctx, sqlc.DeleteProjectSecretParams{ProjectID: project, Name: in.Name})
		if err != nil {
			return a.internal(ctx, "delete project secret", err)
		}
		if n == 0 {
			return errNoSuchSecret()
		}
		return a.audit(ctx, tx, project, s.UserID, "delete", in.Name)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project secret deleted",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(project)),
		zap.String("name", in.Name), zap.String("by", s.UserID))
	return nil, nil
}

// AuditEvents is GET /api/v1/projects/{projectID}/audit-events: the
// project's changes of one kind, newest first.
func (a *ProjectSecretAPI) AuditEvents(ctx context.Context, in *ProjectAuditEventsInput) (*ListProjectAuditEventsOutput, error) {
	if err := refuseToken(ctx, "read a project's audit events"); err != nil {
		return nil, err
	}
	id, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	kind := in.Kind
	if kind == "" {
		kind = "secret"
	}
	rows, err := a.store.ListProjectAuditEvents(ctx, sqlc.ListProjectAuditEventsParams{ProjectID: id, Kind: kind, RowLimit: maxAuditEvents})
	if err != nil {
		return nil, a.internal(ctx, "list project audit events", err)
	}
	out := &ListProjectAuditEventsOutput{}
	out.Body.Events = make([]ProjectAuditEvent, 0, len(rows))
	for _, r := range rows {
		out.Body.Events = append(out.Body.Events, ProjectAuditEvent{ID: uuidString(r.ID), Actor: r.Actor, Kind: r.Kind,
			Action: r.Action, Subject: r.Subject, At: r.At.Time})
	}
	return out, nil
}

// audit writes the change's row in tx.
func (a *ProjectSecretAPI) audit(ctx context.Context, tx projectSecretTx, project pgtype.UUID, actor, action, name string) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := tx.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: project, Actor: actor,
		Kind: "secret", Action: action, Subject: name}); err != nil {
		return a.internal(ctx, "write project audit event", err)
	}
	return nil
}

// mayPatch reports whether sub holds Secrets: Patch in the project. It
// fails closed: no authorizer or an error is a no.
func (a *ProjectSecretAPI) mayPatch(sub string, project, org pgtype.UUID) bool {
	if a.authz == nil {
		return false
	}
	scope := db.Scope{Project: uuidString(project), Organization: organizationDomainOf(uuidString(org))}
	ok, err := a.authz.Authorize(sub, scope, string(secretsPatch.Resource), string(secretsPatch.Verb))
	return err == nil && ok
}

// errSecretUnopenable is a launch refused because a stored secret does not
// open with this server's key (it was sealed under another, or tampered
// with). The text names the secret, never its bytes.
type errSecretUnopenable struct{ name string }

func (e errSecretUnopenable) Error() string {
	return "the project's secret " + e.name + " cannot be decrypted with this server's credentials key; set it again or delete it"
}

// LaunchEnv opens the project's secrets for a session's launch: name
// to value. It is the only reader of a value. A secret that does not open
// fails the whole launch (errSecretUnopenable): a launch silently missing a
// variable is a harder failure to see. Nothing here logs a value.
func (a *ProjectSecretAPI) LaunchEnv(ctx context.Context, project pgtype.UUID) (map[string]string, error) {
	if a.store == nil {
		return nil, nil
	}
	rows, err := a.store.ListProjectSecretValues(ctx, project)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	if a.box == nil {
		return nil, errors.New("project secrets: this server has no credentials key")
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		plain, err := a.box.Open(r.ValueCiphertext, secretAAD(r.ID, project, r.Name))
		if err != nil {
			return nil, errSecretUnopenable{name: r.Name}
		}
		out[r.Name] = string(plain)
	}
	return out, nil
}

// secretAADVersion opens a sealed value's additional data. A later change
// to what the value is bound to takes a new version, so a row sealed under
// this one can still be told apart.
const secretAADVersion = "huddle-go/project-secret/v1\x00"

// secretAAD binds a sealed value to its row id, its project and its name,
// so a ciphertext copied onto another row, a row moved to another project
// and a row renamed all fail to open. The name is last and the ids are
// fixed-length, so the encoding is unambiguous.
func secretAAD(id, project pgtype.UUID, name string) []byte {
	b := make([]byte, 0, len(secretAADVersion)+32+len(name))
	b = append(b, secretAADVersion...)
	b = append(b, id.Bytes[:]...)
	b = append(b, project.Bytes[:]...)
	return append(b, name...)
}

// internal logs err and returns a generic 500. No write's error carries a
// value: the value is sealed before any query sees it.
func (a *ProjectSecretAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the project secret store failed; try again")
}
