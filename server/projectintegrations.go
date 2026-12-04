package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/secretbox"
)

// A project's integration links (IMM-2999, epic IMM-2989, ADR 0004 sections
// 3.4 and 7.1): the routes under /api/v1/projects/{projectID}/integrations
// that associate a project with a resource an organization integration offers
// (a repository, a channel), one project_integration_links row each.
//
// Every member reads the links (ProjectIntegrations: Read). Linking and
// unlinking is a Project Manager's (Create and Delete; there is no Patch: a
// link is made or removed, never edited). A link is only ever made within
// what the organization's admin installed and turned on: the integration is
// looked up in the project's own organization, never named by the client, so
// a Project Manager cannot widen reach.
//
// Which resources may be linked is the integration's own answer
// (integrations.Linker), asked on the server at link time. The client names a
// kind, a resource kind and a resource id; the server accepts it only when
// Linker.Candidates offers that exact pair to the caller and Linker.Allowed
// agrees, and stores the label the integration gave, never one the client
// sent. A resource the integration does not offer, one that does not exist
// and one the caller cannot see are refused with the same words (ADR 0004
// section 7.3).
//
// Listing what a kind offers (GET .../candidates/{kind}) asks the provider
// as the caller and shows its repositories or channels, so it needs
// ProjectIntegrations: Create, the same right as linking, not the members'
// Read. The links list shows only what is already linked.
//
// Each link and unlink writes an organization_audit_events row (kind
// integration, action set or delete, the subject naming the integration, the
// resource kind and its id) in the same transaction as the change. The audit
// kind of project_audit_events has no integration value and this story adds
// no migration, so the organization's trail holds it, beside the integration's
// own edits.

// linkerTimeout bounds one call into an integration's Linker.
const linkerTimeout = 15 * time.Second

// maxLinkField bounds a resource kind, id and label as stored.
const maxLinkField = 200

type projectIntegrationStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	ListOrganizationIntegrations(ctx context.Context, organizationID pgtype.UUID) ([]sqlc.OrganizationIntegration, error)
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	ListProjectIntegrationLinks(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectIntegrationLinksRow, error)
	GetProjectIntegrationConfig(ctx context.Context, arg sqlc.GetProjectIntegrationConfigParams) (sqlc.ProjectIntegrationConfig, error)
	ListProjectIntegrationConfigs(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectIntegrationConfigsRow, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(projectIntegrationTx) error) error
}

type projectIntegrationTx interface {
	LockOrganizationForIntegrations(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	InsertProjectIntegrationLink(ctx context.Context, arg sqlc.InsertProjectIntegrationLinkParams) (sqlc.ProjectIntegrationLink, error)
	GetProjectIntegrationLink(ctx context.Context, arg sqlc.GetProjectIntegrationLinkParams) (sqlc.GetProjectIntegrationLinkRow, error)
	DeleteProjectIntegrationLink(ctx context.Context, arg sqlc.DeleteProjectIntegrationLinkParams) (int64, error)
	GetProjectIntegrationConfig(ctx context.Context, arg sqlc.GetProjectIntegrationConfigParams) (sqlc.ProjectIntegrationConfig, error)
	UpsertProjectIntegrationConfig(ctx context.Context, arg sqlc.UpsertProjectIntegrationConfigParams) (sqlc.ProjectIntegrationConfig, error)
	DeleteProjectIntegrationConfig(ctx context.Context, arg sqlc.DeleteProjectIntegrationConfigParams) (int64, error)
	LockProjectForShare(ctx context.Context, id pgtype.UUID) (sqlc.LockProjectForShareRow, error)
	ListOtherProjectIntegrationConfigs(ctx context.Context, arg sqlc.ListOtherProjectIntegrationConfigsParams) ([]sqlc.ListOtherProjectIntegrationConfigsRow, error)
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
}

type pgProjectIntegrationStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgProjectIntegrationStore) inTx(ctx context.Context, fn func(projectIntegrationTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// ProjectIntegrationLink is one resource a project has linked.
type ProjectIntegrationLink struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind" doc:"The integration kind."`
	ResourceKind  string    `json:"resource_kind"`
	ResourceID    string    `json:"resource_id"`
	ResourceLabel string    `json:"resource_label" doc:"The label the integration gave when the link was made."`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
	// Check is the integration's read-only look at the resource when it was
	// linked (IMM-2983: a repository's branch protection). Only a link
	// answer carries it; it never blocks the link.
	Check *ProjectIntegrationLinkCheck `json:"check,omitempty" doc:"What the integration found when the link was made, for the manager to read. Never blocks the link."`
}

// ProjectIntegrationLinkCheck is a LinkChecker's answer.
type ProjectIntegrationLinkCheck struct {
	Status  string `json:"status" doc:"A short word: for a GitHub repository protected, not_protected or unknown."`
	Message string `json:"message"`
}

// ProjectLinkableIntegration is an integration the project's organization has
// installed and turned on, of a kind that offers resources to link.
type ProjectLinkableIntegration struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ProjectIntegrationsOutput is the answer of the list.
type ProjectIntegrationsOutput struct {
	Body struct {
		Links    []ProjectIntegrationLink     `json:"links"`
		Linkable []ProjectLinkableIntegration `json:"linkable" doc:"The enabled organization integrations a link can be made to. Empty while the organization has installed none."`
		// Configurable is the project level (IMM-3025).
		Configurable []ProjectConfigurableIntegration `json:"configurable" doc:"The enabled organization integrations whose kind lists the project level, each with its project-level schema and the project's config (no secret). Empty when none does."`
	}
}

// ProjectIntegrationResource is one resource an integration offers.
type ProjectIntegrationResource struct {
	ResourceKind  string `json:"resource_kind"`
	ResourceID    string `json:"resource_id"`
	ResourceLabel string `json:"resource_label"`
	Linked        bool   `json:"linked" doc:"Whether the project has linked it already."`
	// Attributes are display facts the integration gave (a repository's
	// visibility and default branch). They are not stored with the link.
	Attributes map[string]string `json:"attributes,omitempty"`
}

// ProjectIntegrationCandidatesOutput is the answer of the candidates route.
type ProjectIntegrationCandidatesOutput struct {
	Body struct {
		Kind      string                       `json:"kind"`
		Truncated bool                         `json:"truncated" doc:"True when the integration's listing stopped at its cap, so a resource the provider has may be missing here."`
		Resources []ProjectIntegrationResource `json:"resources"`
	}
}

// ProjectIntegrationLinkOutput is the answer of a link.
type ProjectIntegrationLinkOutput struct {
	Status int
	Body   ProjectIntegrationLink
}

// ProjectIntegrationsInput names a project's integrations.
type ProjectIntegrationsInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ProjectIntegrationCandidatesInput names the kind whose resources to list.
type ProjectIntegrationCandidatesInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Kind      string `path:"kind" doc:"The integration kind: github, email, slack or google."`
}

// CreateProjectIntegrationLinkInput is the request of POST .../integrations.
type CreateProjectIntegrationLinkInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		Kind         string `json:"kind" doc:"The integration kind."`
		ResourceKind string `json:"resource_kind" doc:"The kind of resource, as the candidates route lists it."`
		ResourceID   string `json:"resource_id" doc:"The resource's id, as the candidates route lists it. The label is never taken from the request."`
	}
}

// ProjectIntegrationLinkInput names one link.
type ProjectIntegrationLinkInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	LinkID    string `path:"linkID" doc:"The link's id."`
}

// ProjectIntegrationsAPI serves the project integration link routes.
type ProjectIntegrationsAPI struct {
	store projectIntegrationStore
	box   *secretbox.Box
	reg   *integrations.Registry
	log   *zap.Logger
	// client is the public-address client a Linker's Host hands out. Nil
	// fails closed: every request is refused.
	client *http.Client
}

// WithHTTPClient replaces the client a Linker's Host hands out. Tests point
// it at a local server; production keeps the public-address client.
func (a *ProjectIntegrationsAPI) WithHTTPClient(c *http.Client) *ProjectIntegrationsAPI {
	a.client = c
	return a
}

// NewProjectIntegrationsAPI returns the handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil.
func NewProjectIntegrationsAPI(pool *pgxpool.Pool, box *secretbox.Box, reg *integrations.Registry, log *zap.Logger) *ProjectIntegrationsAPI {
	if log == nil {
		log = zap.NewNop()
	}
	if reg == nil {
		reg = integrations.NewRegistry()
	}
	// The same client the provider fetches use: a public address only, checked
	// after DNS on every connection, no proxy and no redirect followed, so an
	// integration's Linker cannot be steered at a private address.
	a := &ProjectIntegrationsAPI{box: box, reg: reg, log: log.With(zap.String("scope", logging.ScopeAPI)), client: newProviderClient(nil)}
	if pool != nil {
		a.store = pgProjectIntegrationStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

func (a *ProjectIntegrationsAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the project integration store failed; try again")
}

func linkAnswer(id pgtype.UUID, kind, resKind, resID, label, by string, at pgtype.Timestamptz) ProjectIntegrationLink {
	return ProjectIntegrationLink{ID: uuidString(id), Kind: kind, ResourceKind: resKind, ResourceID: resID, ResourceLabel: label, CreatedBy: by, CreatedAt: at.Time}
}

// linkHost is the Host an integration's Linker is handed for one installed
// row: it opens that row's sealed secrets and nothing else. It has no audit
// sink (a link lookup records nothing of its own) and its HTTP client refuses
// every request until a story wires the public-address client, so a Linker
// that needs the network fails closed rather than reaching a private address.
type linkHost struct {
	box    *secretbox.Box
	id     pgtype.UUID
	client *http.Client
}

func (h linkHost) Open(sealed []byte) (map[string]string, error) {
	if h.box == nil {
		return nil, errors.New("no credentials key")
	}
	plain, err := h.box.Open(sealed, integrationAAD(h.id, integrationColSecrets))
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	return m, json.Unmarshal(plain, &m)
}

// Audit fails closed: a link lookup has no audit sink until a real host is
// wired, so it always returns an error. A Linker must treat an Audit error as
// fatal for the call, never as something to ignore.
func (linkHost) Audit(string, string) error {
	return errors.New("a link lookup has no audit sink")
}

// HTTP is the public-address client (IMM-2983). A host built without one
// fails closed: every request is refused, so a Linker that needs the network
// errors rather than reaching a private address.
func (h linkHost) HTTP() *http.Client {
	if h.client != nil {
		return h.client
	}
	return &http.Client{Transport: denyTransport{}, Timeout: linkerTimeout}
}

type denyTransport struct{}

func (denyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("the integration HTTP client is not available yet")
}

// linkTarget is a project's organization's integration of a kind, with the
// Linker and Config it needs.
type linkTarget struct {
	org    pgtype.UUID
	row    sqlc.OrganizationIntegration
	linker integrations.Linker
	cfg    integrations.Config
	secret map[string]string
}

// target finds the integration the project's organization has installed for
// kind, refusing one that is not installed, is turned off or offers nothing to
// link. The integration is never named by the client beyond its kind, and is
// read in the project's own organization.
func (a *ProjectIntegrationsAPI) target(ctx context.Context, project pgtype.UUID, kind string) (*linkTarget, error) {
	p, err := a.store.GetProject(ctx, project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	integ, err := a.reg.Get(kind)
	if err != nil {
		return nil, huma.Error404NotFound("there is no integration of kind " + quoteKind(kind))
	}
	row, err := a.store.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: p.OrganizationID, Kind: kind})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error404NotFound("this project's organization has not installed " + quoteKind(kind))
	} else if err != nil {
		return nil, a.internal(ctx, "read the organization integration", err)
	}
	if !row.Enabled {
		return nil, errIntegration(quoteKind(kind) + " is turned off for this organization")
	}
	linker, ok := integ.(integrations.Linker)
	if !ok {
		return nil, errIntegration(quoteKind(kind) + " has nothing to link")
	}
	cfg := map[string]any{}
	if len(row.Config) > 0 {
		if err := json.Unmarshal(row.Config, &cfg); err != nil {
			return nil, a.internal(ctx, "read the stored config", err)
		}
	}
	secrets := map[string]string{}
	if len(row.SecretsCiphertext) > 0 {
		if secrets, err = (linkHost{box: a.box, id: row.ID, client: a.client}).Open(row.SecretsCiphertext); err != nil {
			return nil, a.internal(ctx, "open the stored integration secrets", err)
		}
	}
	return &linkTarget{org: p.OrganizationID, row: row, linker: linker, cfg: integrations.Config{Public: cfg, Secrets: secrets}, secret: secrets}, nil
}

func (t *linkTarget) host(a *ProjectIntegrationsAPI) integrations.Host {
	return linkHost{box: a.box, id: t.row.ID, client: a.client}
}

// candidates asks the integration what the caller may link, bounded in time.
func (a *ProjectIntegrationsAPI) candidates(ctx context.Context, t *linkTarget, user string) ([]integrations.Resource, bool, error) {
	cctx, cancel := context.WithTimeout(ctx, linkerTimeout)
	defer cancel()
	var rs []integrations.Resource
	var truncated bool
	var err error
	if tl, ok := t.linker.(integrations.TruncatingLinker); ok {
		rs, truncated, err = tl.CandidatesTruncated(cctx, t.host(a), t.cfg, user)
	} else {
		rs, err = t.linker.Candidates(cctx, t.host(a), t.cfg, user)
	}
	var refusal integrations.Refusal
	if errors.As(err, &refusal) {
		// The kind's own rule (GitHub not installed, or suspended): say it.
		return nil, false, errIntegration(redactSecrets(string(refusal), t.secret))
	}
	if err != nil {
		a.log.Warn("list integration candidates failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("kind", t.row.Kind), zap.String("error", redactSecrets(err.Error(), t.secret)))
		return nil, false, huma.Error502BadGateway("the integration could not list its resources: " + redactSecrets(err.Error(), t.secret))
	}
	return rs, truncated, nil
}

func linkResourceKey(kind, id string) string { return kind + "\x00" + id }

// List is GET /api/v1/projects/{projectID}/integrations.
func (a *ProjectIntegrationsAPI) List(ctx context.Context, in *ProjectIntegrationsInput) (*ProjectIntegrationsOutput, error) {
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	p, err := a.store.GetProject(ctx, project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	links, err := a.store.ListProjectIntegrationLinks(ctx, project)
	if err != nil {
		return nil, a.internal(ctx, "list the project integration links", err)
	}
	rows, err := a.store.ListOrganizationIntegrations(ctx, p.OrganizationID)
	if err != nil {
		return nil, a.internal(ctx, "list the organization integrations", err)
	}
	out := &ProjectIntegrationsOutput{}
	out.Body.Links = make([]ProjectIntegrationLink, 0, len(links))
	for _, l := range links {
		out.Body.Links = append(out.Body.Links, linkAnswer(l.ID, l.IntegrationKind, l.ResourceKind, l.ResourceID, l.ResourceLabel, l.CreatedBy, l.CreatedAt))
	}
	out.Body.Linkable = []ProjectLinkableIntegration{}
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		integ, err := a.reg.Get(r.Kind)
		if err != nil {
			continue // installed once, no longer compiled in
		}
		if _, ok := integ.(integrations.Linker); !ok {
			continue
		}
		d := integ.Display()
		name := d.Name
		if name == "" {
			name = r.Kind
		}
		out.Body.Linkable = append(out.Body.Linkable, ProjectLinkableIntegration{Kind: r.Kind, Name: name, Description: d.Description})
	}
	if out.Body.Configurable, err = a.configurable(ctx, project, rows); err != nil {
		return nil, err
	}
	return out, nil
}

// Candidates is GET /api/v1/projects/{projectID}/integrations/candidates/{kind}.
func (a *ProjectIntegrationsAPI) Candidates(ctx context.Context, in *ProjectIntegrationCandidatesInput) (*ProjectIntegrationCandidatesOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can list what an integration offers")
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	t, err := a.target(ctx, project, in.Kind)
	if err != nil {
		return nil, err
	}
	rs, truncated, err := a.candidates(ctx, t, s.UserID)
	if err != nil {
		return nil, err
	}
	links, err := a.store.ListProjectIntegrationLinks(ctx, project)
	if err != nil {
		return nil, a.internal(ctx, "list the project integration links", err)
	}
	linked := map[string]bool{}
	for _, l := range links {
		if l.IntegrationID == t.row.ID {
			linked[linkResourceKey(l.ResourceKind, l.ResourceID)] = true
		}
	}
	out := &ProjectIntegrationCandidatesOutput{}
	out.Body.Kind = in.Kind
	out.Body.Truncated = truncated
	out.Body.Resources = make([]ProjectIntegrationResource, 0, len(rs))
	for _, r := range rs {
		out.Body.Resources = append(out.Body.Resources, ProjectIntegrationResource{ResourceKind: r.Kind, ResourceID: r.ID, ResourceLabel: r.Label,
			Linked: linked[linkResourceKey(r.Kind, r.ID)], Attributes: r.Attrs})
	}
	return out, nil
}

func validLinkField(s string) bool {
	if s == "" || len(s) > maxLinkField || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

var errNotOffered = func() error {
	return errIntegration("that resource is not available to link")
}

// Create is POST /api/v1/projects/{projectID}/integrations.
func (a *ProjectIntegrationsAPI) Create(ctx context.Context, in *CreateProjectIntegrationLinkInput) (*ProjectIntegrationLinkOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can link a resource")
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	b := &in.Body
	if !validLinkField(b.ResourceKind) || !validLinkField(b.ResourceID) {
		return nil, errIntegration("resource_kind and resource_id are required, at most 200 characters, with no control character")
	}
	t, err := a.target(ctx, project, b.Kind)
	if err != nil {
		return nil, err
	}
	rs, _, err := a.candidates(ctx, t, s.UserID)
	if err != nil {
		return nil, err
	}
	var res *integrations.Resource
	for i := range rs {
		if rs[i].Kind == b.ResourceKind && rs[i].ID == b.ResourceID {
			res = &rs[i]
			break
		}
	}
	if res == nil {
		return nil, errNotOffered()
	}
	actx, cancel := context.WithTimeout(ctx, linkerTimeout)
	defer cancel()
	if err := t.linker.Allowed(actx, t.host(a), t.cfg, *res); err != nil {
		a.log.Info("integration refused a link", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("kind", b.Kind), zap.String("reason", redactSecrets(err.Error(), t.secret)))
		return nil, errNotOffered()
	}
	// The label is the integration's, not the request's.
	label := truncateRunes(strings.TrimSpace(res.Label), maxLinkField)
	if label == "" {
		label = res.ID
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint link id", err)
	}
	check := a.checkLink(ctx, t, *res)
	var out *ProjectIntegrationLinkOutput
	err = a.store.inTx(ctx, func(tx projectIntegrationTx) error {
		if _, err := tx.LockOrganizationForIntegrations(ctx, t.org); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchOrganization()
		} else if err != nil {
			return a.internal(ctx, "lock organization", err)
		}
		// The integration may have been removed or turned off since the lookup.
		cur, err := tx.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: t.org, Kind: b.Kind})
		if errors.Is(err, pgx.ErrNoRows) {
			return huma.Error404NotFound("this project's organization has not installed " + quoteKind(b.Kind))
		} else if err != nil {
			return a.internal(ctx, "read the organization integration", err)
		}
		if cur.ID != t.row.ID || !cur.Enabled {
			return errIntegration(quoteKind(b.Kind) + " changed while linking; try again")
		}
		row, err := tx.InsertProjectIntegrationLink(ctx, sqlc.InsertProjectIntegrationLinkParams{ID: id, ProjectID: project, IntegrationID: cur.ID,
			ResourceKind: res.Kind, ResourceID: res.ID, ResourceLabel: label, CreatedBy: s.UserID, ResourceExternalID: res.ExternalID})
		if isUniqueViolation(err) {
			return huma.Error409Conflict("that resource is already linked to this project")
		} else if err != nil {
			return a.internal(ctx, "store the project integration link", err)
		}
		if err := a.audit(ctx, tx, t.org, s.UserID, "set", b.Kind, res.Kind, res.ID); err != nil {
			return err
		}
		out = &ProjectIntegrationLinkOutput{Status: http.StatusCreated, Body: linkAnswer(row.ID, b.Kind, row.ResourceKind, row.ResourceID, row.ResourceLabel, row.CreatedBy, row.CreatedAt)}
		out.Body.Check = check
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project integration linked", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("kind", b.Kind), zap.String("resource_kind", res.Kind), zap.String("by", s.UserID))
	return out, nil
}

// checkLink runs the integration's read-only LinkChecker when it has one. An
// error or a timeout is an unknown answer, never a failure of the link: the
// check only tells the manager something.
func (a *ProjectIntegrationsAPI) checkLink(ctx context.Context, t *linkTarget, r integrations.Resource) *ProjectIntegrationLinkCheck {
	c, ok := t.linker.(integrations.LinkChecker)
	if !ok {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, linkerTimeout)
	defer cancel()
	res, err := c.CheckLink(cctx, t.host(a), t.cfg, r)
	if err != nil {
		a.log.Info("integration link check failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("kind", t.row.Kind), zap.String("reason", redactSecrets(err.Error(), t.secret)))
		return &ProjectIntegrationLinkCheck{Status: "unknown", Message: "The check could not be made."}
	}
	return &ProjectIntegrationLinkCheck{Status: res.Status, Message: redactSecrets(res.Message, t.secret)}
}

// Delete is DELETE /api/v1/projects/{projectID}/integrations/links/{linkID}.
func (a *ProjectIntegrationsAPI) Delete(ctx context.Context, in *ProjectIntegrationLinkInput) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can unlink a resource")
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var link pgtype.UUID
	if err := link.Scan(in.LinkID); err != nil || !link.Valid {
		return nil, errNoSuchLink()
	}
	p, err := a.store.GetProject(ctx, project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	var kind string
	err = a.store.inTx(ctx, func(tx projectIntegrationTx) error {
		l, err := tx.GetProjectIntegrationLink(ctx, sqlc.GetProjectIntegrationLinkParams{ID: link, ProjectID: project})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchLink()
		} else if err != nil {
			return a.internal(ctx, "read the project integration link", err)
		}
		if n, err := tx.DeleteProjectIntegrationLink(ctx, sqlc.DeleteProjectIntegrationLinkParams{ID: link, ProjectID: project}); err != nil {
			return a.internal(ctx, "delete the project integration link", err)
		} else if n == 0 {
			return errNoSuchLink()
		}
		kind = l.IntegrationKind
		return a.audit(ctx, tx, p.OrganizationID, s.UserID, "delete", l.IntegrationKind, l.ResourceKind, l.ResourceID)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project integration unlinked", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("kind", kind), zap.String("by", s.UserID))
	return &struct{}{}, nil
}

func errNoSuchLink() error { return huma.Error404NotFound("this project has no such link") }

// audit writes the organization's audit row for a link or unlink. The subject
// is the integration kind, the resource kind and its id, cut to the column's
// 200 characters.
func (a *ProjectIntegrationsAPI) audit(ctx context.Context, tx projectIntegrationTx, org pgtype.UUID, actor, action, kind, resKind, resID string) error {
	auditID, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	subject := truncateRunes(kind+" link "+resKind+":"+resID, 200)
	if err := tx.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: auditID, OrganizationID: org, Actor: actor,
		Kind: "integration", Action: action, Subject: subject}); err != nil {
		return a.internal(ctx, "write organization audit event", err)
	}
	return nil
}
