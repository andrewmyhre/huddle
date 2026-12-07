package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/skills"
)

// The named sub-agent profiles API (IMM-2891, epic IMM-2889): list, read,
// create, replace and delete profiles at the project, organization and
// install tiers, a project's effective profiles (the narrowest tier winning a
// name) and a project's switch-off of an inherited one. It mirrors the skills
// API (skills.go, projecteffectiveskills.go), over the schema of IMM-2890.
//
// Who may do what, as for skills:
//
//   - ProjectProfiles: every member reads (a Contributor's Read); a Project
//     Manager creates, replaces (Patch) and deletes, and switches an
//     inherited profile off or on (Patch).
//   - OrganizationProfiles: an Organization Admin, under /orgs/{orgID}.
//   - InstallProfiles: the global Admin, under /admin/profiles.
//
// No token holds any of them. A profile is found only through the realm its
// row is in: the id of another project's, another organization's or another
// tier's profile is 404.
//
// A profile's model must be one its tier may use (checkProfileModel). The
// allowance changes after a profile is saved, so this is a check at save
// time, not a guarantee at launch.

const profileKind = "profile"

var (
	errProfileNameTaken    = errors.New("profile name taken")
	errProfileNotFound     = errors.New("profile not found")
	errProfileNotInherited = errors.New("profile not inherited by the project")
)

// profileRealm is the tier a request works in. project holds the project row
// for the project tier, which the model check needs.
type profileRealm struct {
	tier    string
	project pgtype.UUID
	org     pgtype.UUID
	row     sqlc.Project
}

// profileAuditFunc runs in a write's transaction, after the write.
type profileAuditFunc func(ctx context.Context, q skills.AuditTx, p, prev sqlc.Profile) error

// profileStore is what the API reads and writes through. pgProfileStore is
// Postgres; a test uses a fake.
type profileStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	ListProvidersOfProject(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ProjectProvider, error)
	GetProviderForProject(ctx context.Context, arg sqlc.GetProviderForProjectParams) (sqlc.Provider, error)
	List(ctx context.Context, project, org pgtype.UUID) ([]sqlc.Profile, error)
	Get(ctx context.Context, project, org, id pgtype.UUID) (sqlc.Profile, error)
	Create(ctx context.Context, p sqlc.InsertProfileParams, after profileAuditFunc) (sqlc.Profile, error)
	Update(ctx context.Context, p sqlc.UpdateProfileInRealmParams, after profileAuditFunc) (sqlc.Profile, error)
	Delete(ctx context.Context, project, org, id pgtype.UUID, after profileAuditFunc) error
	Effective(ctx context.Context, project pgtype.UUID) ([]sqlc.ListEffectiveProfilesRow, error)
	SwitchOff(ctx context.Context, project, profile pgtype.UUID, by string) error
	SwitchOn(ctx context.Context, project, profile pgtype.UUID, by string) error
}

type pgProfileStore struct {
	pool *pgxpool.Pool
	*sqlc.Queries
}

func (s pgProfileStore) tx(ctx context.Context, f func(q *sqlc.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := f(sqlc.New(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s pgProfileStore) List(ctx context.Context, project, org pgtype.UUID) ([]sqlc.Profile, error) {
	return s.Queries.ListProfilesInRealm(ctx, sqlc.ListProfilesInRealmParams{ProjectID: project, OrganizationID: org})
}

func (s pgProfileStore) Get(ctx context.Context, project, org, id pgtype.UUID) (sqlc.Profile, error) {
	p, err := s.Queries.GetProfileInRealm(ctx, sqlc.GetProfileInRealmParams{ID: id, ProjectID: project, OrganizationID: org})
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errProfileNotFound
	}
	return p, err
}

func (s pgProfileStore) Create(ctx context.Context, p sqlc.InsertProfileParams, after profileAuditFunc) (sqlc.Profile, error) {
	var out sqlc.Profile
	err := s.tx(ctx, func(q *sqlc.Queries) error {
		var err error
		if out, err = q.InsertProfile(ctx, p); err != nil {
			if isUniqueViolation(err) {
				return errProfileNameTaken
			}
			return err
		}
		return after(ctx, q, out, sqlc.Profile{})
	})
	return out, err
}

func (s pgProfileStore) Update(ctx context.Context, p sqlc.UpdateProfileInRealmParams, after profileAuditFunc) (sqlc.Profile, error) {
	var out sqlc.Profile
	err := s.tx(ctx, func(q *sqlc.Queries) error {
		prev, err := q.GetProfileInRealm(ctx, sqlc.GetProfileInRealmParams{ID: p.ID, ProjectID: p.ProjectID, OrganizationID: p.OrganizationID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errProfileNotFound
		} else if err != nil {
			return err
		}
		if out, err = q.UpdateProfileInRealm(ctx, p); err != nil {
			if isUniqueViolation(err) {
				return errProfileNameTaken
			}
			if errors.Is(err, pgx.ErrNoRows) {
				return errProfileNotFound
			}
			return err
		}
		return after(ctx, q, out, prev)
	})
	return out, err
}

func (s pgProfileStore) Delete(ctx context.Context, project, org, id pgtype.UUID, after profileAuditFunc) error {
	return s.tx(ctx, func(q *sqlc.Queries) error {
		prev, err := q.GetProfileInRealm(ctx, sqlc.GetProfileInRealmParams{ID: id, ProjectID: project, OrganizationID: org})
		if errors.Is(err, pgx.ErrNoRows) {
			return errProfileNotFound
		} else if err != nil {
			return err
		}
		if _, err := q.DeleteProfileInRealm(ctx, sqlc.DeleteProfileInRealmParams{ID: id, ProjectID: project, OrganizationID: org}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errProfileNotFound
			}
			return err
		}
		return after(ctx, q, prev, prev)
	})
}

func (s pgProfileStore) Effective(ctx context.Context, project pgtype.UUID) ([]sqlc.ListEffectiveProfilesRow, error) {
	return s.Queries.ListEffectiveProfiles(ctx, project)
}

func (s pgProfileStore) inherited(ctx context.Context, project, profile pgtype.UUID) (sqlc.ListEffectiveProfilesRow, error) {
	eff, err := s.Effective(ctx, project)
	if err != nil {
		return sqlc.ListEffectiveProfilesRow{}, err
	}
	for _, e := range eff {
		if e.ID == profile && e.Tier != MCPTierProject {
			return e, nil
		}
	}
	return sqlc.ListEffectiveProfilesRow{}, errProfileNotInherited
}

// change runs write and, when it changed a row, the project audit event in
// the same transaction.
func (s pgProfileStore) change(ctx context.Context, project pgtype.UUID, name, by, action string, write func(q *sqlc.Queries) (int64, error)) error {
	return s.tx(ctx, func(q *sqlc.Queries) error {
		n, err := write(q)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		id, err := newUUID()
		if err != nil {
			return err
		}
		return q.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: project, Actor: by, Kind: profileKind, Action: action, Subject: name})
	})
}

func (s pgProfileStore) SwitchOff(ctx context.Context, project, profile pgtype.UUID, by string) error {
	e, err := s.inherited(ctx, project, profile)
	if err != nil {
		return err
	}
	return s.change(ctx, project, e.Name, by, "disable", func(q *sqlc.Queries) (int64, error) {
		n, err := q.PutProfileOverride(ctx, sqlc.PutProfileOverrideParams{ProjectID: project, ProfileID: profile, CreatedBy: by})
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23514" {
			return 0, errProfileNotInherited
		}
		return n, err
	})
}

func (s pgProfileStore) SwitchOn(ctx context.Context, project, profile pgtype.UUID, by string) error {
	e, err := s.inherited(ctx, project, profile)
	if err != nil {
		return err
	}
	return s.change(ctx, project, e.Name, by, "enable", func(q *sqlc.Queries) (int64, error) {
		return q.DeleteProfileOverride(ctx, sqlc.DeleteProfileOverrideParams{ProjectID: project, ProfileID: profile})
	})
}

// ProfileAPI serves the profile routes of the three tiers and a project's
// effective profiles.
type ProfileAPI struct {
	store profileStore
	log   *zap.Logger
	// bounds is what a save's pod limits are held to (IMM-3094); nil holds
	// them to the driver's defaults.
	bounds ResourceBounds
}

// WithResourceBounds holds the pod limits a profile sets to the image's and
// the install ceiling (ResourceCeilingAPI.Bounds).
func (a *ProfileAPI) WithResourceBounds(b ResourceBounds) *ProfileAPI {
	a.bounds = b
	return a
}

// NewProfileAPI returns the handlers. pool is used only when a handler runs,
// so the OpenAPI command passes nil.
func NewProfileAPI(pool *pgxpool.Pool, log *zap.Logger) *ProfileAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &ProfileAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgProfileStore{pool: pool, Queries: sqlc.New(pool)}
	}
	return a
}

// Profile is a profile as the API shows it.
type Profile struct {
	ID            string    `json:"id" format:"uuid"`
	Name          string    `json:"name" doc:"1 to 64 lowercase letters, digits and single hyphens. Unique in its tier (a project, an organization or the installation). A skill asks for a sub-agent by this name."`
	Description   string    `json:"description" doc:"What the profile is for."`
	Tier          string    `json:"tier" enum:"install,organization,project" doc:"Whose profile it is: the project's, an organization's (every project of the organization inherits it) or the installation's."`
	ProviderID    *string   `json:"provider_id" format:"uuid" doc:"The provider the sub-agent runs on; null means the dispatching session's own. Null with a model set means the provider was deleted."`
	Model         *string   `json:"model" doc:"The model the sub-agent runs; null means the dispatching session's own."`
	AllowedTools  *[]string `json:"allowed_tools" doc:"The tools the sub-agent may use. null means the launch default; an empty list means no tools."`
	SystemPrompt  string    `json:"system_prompt" doc:"The sub-agent's system prompt. Empty means none."`
	MemoryLimit   string    `json:"memory_limit" doc:"The memory limit of the sub-agent's pod, a Kubernetes quantity such as 6Gi. Empty means the image's (or the driver's default). A workflow step's own value overrides it."`
	MemoryRequest string    `json:"memory_request" doc:"The memory request of the sub-agent's pod. Empty means the image's (or the driver's default)."`
	CPULimit      string    `json:"cpu_limit" doc:"The cpu limit of the sub-agent's pod, a Kubernetes quantity such as 2 or 1500m. Empty means the image's (or the driver's default)."`
	CreatedBy     string    `json:"created_by" doc:"The OIDC subject of the person who created it."`
	UpdatedBy     string    `json:"updated_by" doc:"The OIDC subject of the person who last saved it."`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func profileTier(project, org pgtype.UUID) string {
	switch {
	case project.Valid:
		return MCPTierProject
	case org.Valid:
		return MCPTierOrganization
	}
	return MCPTierInstall
}

func optUUID(u pgtype.UUID) *string {
	if !u.Valid {
		return nil
	}
	s := uuidString(u)
	return &s
}

func optText(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	return &t.String
}

func optTools(t []string) *[]string {
	if t == nil {
		return nil
	}
	return &t
}

func profileOut(p sqlc.Profile) Profile {
	return Profile{
		ID: uuidString(p.ID), Name: p.Name, Description: p.Description, Tier: profileTier(p.ProjectID, p.OrganizationID),
		ProviderID: optUUID(p.ProviderID), Model: optText(p.Model), AllowedTools: optTools(p.AllowedTools), SystemPrompt: p.SystemPrompt,
		MemoryLimit: p.MemoryLimit.String, MemoryRequest: p.MemoryRequest.String, CPULimit: p.CpuLimit.String,
		CreatedBy: p.CreatedBy, UpdatedBy: p.UpdatedBy, CreatedAt: p.CreatedAt.Time, UpdatedAt: p.UpdatedAt.Time,
	}
}

// ProfileBody is a profile's editable fields. A PUT replaces every one, so an
// omitted optional field is cleared.
type ProfileBody struct {
	Name          string    `json:"name" pattern:"^[a-z0-9]+(-[a-z0-9]+)*$" maxLength:"64" doc:"1 to 64 lowercase letters, digits and single hyphens. Unique in the tier; 409 if taken."`
	Description   string    `json:"description,omitempty" required:"false" maxLength:"1024" doc:"What the profile is for."`
	ProviderID    *string   `json:"provider_id,omitempty" required:"false" nullable:"false" format:"uuid" doc:"The provider's id. Omit it, with model, for the dispatching session's own. Needs model. It must be a provider this tier may use: the project's (and not outside its allowed_providers), the organization's or the install's for a project or organization profile, and an install provider for an install profile."`
	Model         *string   `json:"model,omitempty" required:"false" nullable:"false" minLength:"1" maxLength:"200" doc:"Trimmed. Needs provider_id. It must be allowed by the provider and, for a project profile, by the project's allowed_providers; 422 otherwise."`
	AllowedTools  *[]string `json:"allowed_tools,omitempty" required:"false" nullable:"false" maxItems:"64" doc:"The tools the sub-agent may use, by name: a built-in tool's own name (letters, digits and _) or an exact MCP tool, mcp__<server>__<tool>. Omit for the launch default; an empty list means no tools."`
	SystemPrompt  string    `json:"system_prompt,omitempty" required:"false" maxLength:"32768" doc:"The sub-agent's system prompt."`
	MemoryLimit   string    `json:"memory_limit,omitempty" required:"false" maxLength:"32" doc:"Optional memory limit of the sub-agent's pod, a Kubernetes quantity at most 8Gi (IMM-3094). Empty keeps the image's (or the driver's default). A workflow step's own value overrides it. 422 if invalid."`
	MemoryRequest string    `json:"memory_request,omitempty" required:"false" maxLength:"32" doc:"Optional memory request of the sub-agent's pod, a Kubernetes quantity no more than the memory limit (the driver's default limit, 2Gi, when none is set here)."`
	CPULimit      string    `json:"cpu_limit,omitempty" required:"false" maxLength:"32" doc:"Optional cpu limit of the sub-agent's pod, a Kubernetes quantity at most 4."`
}

// ProfileOutput is one profile.
type ProfileOutput struct {
	Status int
	Body   struct {
		Profile Profile `json:"profile"`
	}
}

// ListProfilesOutput is a tier's profiles by name.
type ListProfilesOutput struct {
	Body struct {
		Profiles []Profile `json:"profiles" nullable:"false"`
	}
}

type ProjectProfilesInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}
type ProjectProfileInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	ProfileID string `path:"profileID" format:"uuid" doc:"The profile's id."`
}
type SaveProjectProfileInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      ProfileBody
}
type ReplaceProjectProfileInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	ProfileID string `path:"profileID" format:"uuid" doc:"The profile's id."`
	Body      ProfileBody
}
type OrganizationProfilesInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}
type OrganizationProfileInput struct {
	OrgID     string `path:"orgID" doc:"The organization's id or its slug."`
	ProfileID string `path:"profileID" format:"uuid" doc:"The profile's id."`
}
type SaveOrganizationProfileInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  ProfileBody
}
type ReplaceOrganizationProfileInput struct {
	OrgID     string `path:"orgID" doc:"The organization's id or its slug."`
	ProfileID string `path:"profileID" format:"uuid" doc:"The profile's id."`
	Body      ProfileBody
}
type InstallProfileInput struct {
	ProfileID string `path:"profileID" format:"uuid" doc:"The profile's id."`
}
type SaveInstallProfileInput struct {
	Body ProfileBody
}
type ReplaceInstallProfileInput struct {
	ProfileID string `path:"profileID" format:"uuid" doc:"The profile's id."`
	Body      ProfileBody
}

func errNoSuchProfile() error { return huma.Error404NotFound("no such profile") }

func (a *ProfileAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the profile store failed; try again")
}

func parseProfileID(raw string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(raw); err != nil || !u.Valid {
		return u, errNoSuchProfile()
	}
	return u, nil
}

func (a *ProfileAPI) projectRealm(ctx context.Context, raw string) (profileRealm, error) {
	id, err := parseProjectID(raw)
	if err != nil {
		return profileRealm{}, err
	}
	row, err := a.store.GetProject(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return profileRealm{}, errNoSuchProject()
	} else if err != nil {
		return profileRealm{}, a.internal(ctx, "read project", err)
	}
	return profileRealm{tier: MCPTierProject, project: id, row: row}, nil
}

// orgRealm resolves an organization route's id, as SkillAPI.orgRealm does.
func (a *ProfileAPI) orgRealm(ctx context.Context, raw string) (profileRealm, error) {
	id, err := parseUUID(raw)
	if err != nil || !id.Valid || uuidString(id) == db.InstallOrganizationID {
		return profileRealm{}, errNoSuchOrganization()
	}
	if _, err := a.store.GetOrganization(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return profileRealm{}, errNoSuchOrganization()
	} else if err != nil {
		return profileRealm{}, a.internal(ctx, "read organization", err)
	}
	return profileRealm{tier: MCPTierOrganization, org: id}, nil
}

func installProfileRealm() profileRealm { return profileRealm{tier: MCPTierInstall} }

// profileActor is the signed-in person, or the refusal. A token is refused
// first: no allow-list holds a profile permission, and this keeps it that way
// if one ever does.
func profileActor(ctx context.Context, what string) (string, error) {
	if err := refuseToken(ctx, what); err != nil {
		return "", err
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return "", huma.Error403Forbidden("only a signed-in user can " + what)
	}
	return s.UserID, nil
}

// audit writes the change's audit event in the write's transaction: kind
// profile, the profile's name as subject ("old -> new" when a replace renamed
// it) and an action the tier's table allows.
func (r profileRealm) audit(actor, action string) profileAuditFunc {
	return func(ctx context.Context, q skills.AuditTx, p, prev sqlc.Profile) error {
		subject := p.Name
		if prev.Name != "" && prev.Name != p.Name {
			subject = prev.Name + " -> " + p.Name
		}
		id, err := newUUID()
		if err != nil {
			return err
		}
		switch r.tier {
		case MCPTierProject:
			return q.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: r.project, Actor: actor, Kind: profileKind, Action: action, Subject: subject})
		case MCPTierOrganization:
			if action == "replace" {
				action = "set"
			}
			return q.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: r.org, Actor: actor, Kind: profileKind, Action: action, Subject: subject})
		}
		if action == "replace" {
			action = "patch"
		}
		return q.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: actor, Kind: profileKind, Action: action, Subject: subject})
	}
}

// validateProfileTool reports why name may not be in a profile's tool list:
// the same names a permission rule may take (validateAlwaysAllow with no
// content), so a built-in tool by its own name or an exact MCP tool, and not
// the tools no rule may name (the question tool and the SDK sub-agent tools).
func validateProfileTool(name string) error {
	if err := validateAlwaysAllow(name, ""); err != nil {
		return err
	}
	return nil
}

func profileRefusal(msg string) error { return huma.Error422UnprocessableEntity(msg) }

// checkProfileModel is nil when the profile's provider and model may be saved
// in realm r, and otherwise the 422 to give. A provider that does not exist
// and one the tier may not use get the same answer, so a caller cannot probe
// for another organization's providers.
func (a *ProfileAPI) checkProfileModel(ctx context.Context, r profileRealm, provider *string, model string) error {
	if provider == nil {
		return nil
	}
	var id pgtype.UUID
	if err := id.Scan(*provider); err != nil || !id.Valid {
		return profileRefusal("provider_id is not a provider this tier may use")
	}
	org := r.org
	if r.tier == MCPTierProject {
		org = r.row.OrganizationID
	}
	var p sqlc.Provider
	if r.tier == MCPTierInstall {
		var err error
		if org, err = parseUUID(db.InstallOrganizationID); err != nil {
			return a.internal(ctx, "parse install organization", err)
		}
	}
	p, err := a.store.GetProviderForProject(ctx, sqlc.GetProviderForProjectParams{ID: id, OrganizationID: org})
	if errors.Is(err, pgx.ErrNoRows) {
		return profileRefusal("provider_id is not a provider this tier may use")
	} else if err != nil {
		return a.internal(ctx, "read provider", err)
	}
	// For the install tier org is the install organization, so the lookup
	// finds install providers only: an install profile reaches every
	// organization, so its provider must be one every organization can use.
	switch r.tier {
	case MCPTierProject:
		rows, err := a.store.ListProvidersOfProject(ctx, r.project)
		if err != nil {
			return a.internal(ctx, "read the project's providers", err)
		}
		access := db.ProjectAccessFromRows(r.row, rows)
		if !(access.AllProviders || accessLists(access, uuidString(p.ID))) {
			return profileRefusal("provider_id is not a provider this tier may use")
		}
		if !db.ProjectModelAllowed(access, p, model) {
			return profileRefusal("model " + model + " is not allowed on that provider for this project")
		}
		return nil
	}
	if !db.ProviderModelAllowed(p, model) {
		return profileRefusal("model " + model + " is not allowed on that provider")
	}
	return nil
}

// cleanBody validates the parts of a body that need no store and returns the
// model, trimmed.
func cleanBody(b ProfileBody) (string, error) {
	model := ""
	if b.Model != nil {
		model = strings.TrimSpace(*b.Model)
		if model == "" {
			return "", profileRefusal("model must not be blank")
		}
	}
	switch {
	case b.ProviderID != nil && model == "":
		return "", profileRefusal("provider_id needs a model")
	case b.ProviderID == nil && model != "":
		return "", profileRefusal("model needs a provider_id")
	}
	if b.AllowedTools != nil {
		seen := map[string]bool{}
		for _, t := range *b.AllowedTools {
			if err := validateProfileTool(t); err != nil {
				return "", profileRefusal(fmt.Sprintf("allowed_tools: %q: %s", t, err.Error()))
			}
			if seen[t] {
				return "", profileRefusal(fmt.Sprintf("allowed_tools: %q is listed twice", t))
			}
			seen[t] = true
		}
	}
	return model, nil
}

func (a *ProfileAPI) storeErr(ctx context.Context, what string, err error) error {
	switch {
	case errors.Is(err, errProfileNameTaken):
		return huma.Error409Conflict("a profile with that name already exists in this tier")
	case errors.Is(err, errProfileNotFound):
		return errNoSuchProfile()
	}
	return a.internal(ctx, what, err)
}

func (a *ProfileAPI) list(ctx context.Context, r profileRealm) (*ListProfilesOutput, error) {
	rows, err := a.store.List(ctx, r.project, r.org)
	if err != nil {
		return nil, a.internal(ctx, "list profiles", err)
	}
	out := &ListProfilesOutput{}
	out.Body.Profiles = make([]Profile, 0, len(rows))
	for _, p := range rows {
		out.Body.Profiles = append(out.Body.Profiles, profileOut(p))
	}
	return out, nil
}

func (a *ProfileAPI) get(ctx context.Context, r profileRealm, rawID string) (*ProfileOutput, error) {
	id, err := parseProfileID(rawID)
	if err != nil {
		return nil, err
	}
	p, err := a.store.Get(ctx, r.project, r.org, id)
	if err != nil {
		return nil, a.storeErr(ctx, "read profile", err)
	}
	out := &ProfileOutput{}
	out.Body.Profile = profileOut(p)
	return out, nil
}

func (a *ProfileAPI) create(ctx context.Context, r profileRealm, b ProfileBody) (*ProfileOutput, error) {
	actor, err := profileActor(ctx, "create profiles")
	if err != nil {
		return nil, err
	}
	model, err := cleanBody(b)
	if err != nil {
		return nil, err
	}
	res, err := checkResources(ctx, a.bounds, "the profile's", b.MemoryLimit, b.MemoryRequest, b.CPULimit)
	if err != nil {
		return nil, err
	}
	if err := a.checkProfileModel(ctx, r, b.ProviderID, model); err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint profile id", err)
	}
	prov, _ := optionalUUID(b.ProviderID)
	ml, mr, cl := resourceText(res)
	p, err := a.store.Create(ctx, sqlc.InsertProfileParams{
		ID: id, ProjectID: r.project, OrganizationID: r.org, Name: b.Name, Description: b.Description,
		ProviderID: prov, Model: pgtype.Text{String: model, Valid: model != ""}, AllowedTools: derefTools(b.AllowedTools),
		SystemPrompt: b.SystemPrompt, CreatedBy: actor,
		MemoryLimit: ml, MemoryRequest: mr, CpuLimit: cl,
	}, r.audit(actor, "create"))
	if err != nil {
		return nil, a.storeErr(ctx, "store profile", err)
	}
	a.log.Info("profile created", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("tier", r.tier), zap.String("name", p.Name), zap.String("by", actor))
	out := &ProfileOutput{}
	out.Body.Profile = profileOut(p)
	return out, nil
}

func optionalUUID(s *string) (pgtype.UUID, bool) {
	var u pgtype.UUID
	if s == nil {
		return u, false
	}
	return u, u.Scan(*s) == nil
}

func derefTools(t *[]string) []string {
	if t == nil {
		return nil
	}
	return *t
}

func (a *ProfileAPI) replace(ctx context.Context, r profileRealm, rawID string, b ProfileBody) (*ProfileOutput, error) {
	actor, err := profileActor(ctx, "change profiles")
	if err != nil {
		return nil, err
	}
	id, err := parseProfileID(rawID)
	if err != nil {
		return nil, err
	}
	model, err := cleanBody(b)
	if err != nil {
		return nil, err
	}
	res, err := checkResources(ctx, a.bounds, "the profile's", b.MemoryLimit, b.MemoryRequest, b.CPULimit)
	if err != nil {
		return nil, err
	}
	if err := a.checkProfileModel(ctx, r, b.ProviderID, model); err != nil {
		return nil, err
	}
	prov, _ := optionalUUID(b.ProviderID)
	ml, mr, cl := resourceText(res)
	p, err := a.store.Update(ctx, sqlc.UpdateProfileInRealmParams{
		ID: id, ProjectID: r.project, OrganizationID: r.org, Name: b.Name, Description: b.Description,
		ProviderID: prov, Model: pgtype.Text{String: model, Valid: model != ""}, AllowedTools: derefTools(b.AllowedTools),
		SystemPrompt: b.SystemPrompt, UpdatedBy: actor,
		MemoryLimit: ml, MemoryRequest: mr, CpuLimit: cl,
	}, r.audit(actor, "replace"))
	if err != nil {
		return nil, a.storeErr(ctx, "replace profile", err)
	}
	a.log.Info("profile replaced", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("tier", r.tier), zap.String("name", p.Name), zap.String("by", actor))
	out := &ProfileOutput{}
	out.Body.Profile = profileOut(p)
	return out, nil
}

func (a *ProfileAPI) del(ctx context.Context, r profileRealm, rawID string) (*struct{}, error) {
	actor, err := profileActor(ctx, "delete profiles")
	if err != nil {
		return nil, err
	}
	id, err := parseProfileID(rawID)
	if err != nil {
		return nil, err
	}
	if err := a.store.Delete(ctx, r.project, r.org, id, r.audit(actor, "delete")); err != nil {
		return nil, a.storeErr(ctx, "delete profile", err)
	}
	a.log.Info("profile deleted", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("tier", r.tier), zap.String("profile", rawID), zap.String("by", actor))
	return &struct{}{}, nil
}

// ---- project tier ----

func (a *ProfileAPI) ListProject(ctx context.Context, in *ProjectProfilesInput) (*ListProfilesOutput, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.list(ctx, r)
}
func (a *ProfileAPI) GetProject(ctx context.Context, in *ProjectProfileInput) (*ProfileOutput, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.get(ctx, r, in.ProfileID)
}
func (a *ProfileAPI) CreateProject(ctx context.Context, in *SaveProjectProfileInput) (*ProfileOutput, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.create(ctx, r, in.Body)
}
func (a *ProfileAPI) ReplaceProject(ctx context.Context, in *ReplaceProjectProfileInput) (*ProfileOutput, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.replace(ctx, r, in.ProfileID, in.Body)
}
func (a *ProfileAPI) DeleteProject(ctx context.Context, in *ProjectProfileInput) (*struct{}, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.del(ctx, r, in.ProfileID)
}

// ---- organization tier ----

func (a *ProfileAPI) ListOrganization(ctx context.Context, in *OrganizationProfilesInput) (*ListProfilesOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.list(ctx, r)
}
func (a *ProfileAPI) GetOrganization(ctx context.Context, in *OrganizationProfileInput) (*ProfileOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.get(ctx, r, in.ProfileID)
}
func (a *ProfileAPI) CreateOrganization(ctx context.Context, in *SaveOrganizationProfileInput) (*ProfileOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.create(ctx, r, in.Body)
}
func (a *ProfileAPI) ReplaceOrganization(ctx context.Context, in *ReplaceOrganizationProfileInput) (*ProfileOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.replace(ctx, r, in.ProfileID, in.Body)
}
func (a *ProfileAPI) DeleteOrganization(ctx context.Context, in *OrganizationProfileInput) (*struct{}, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.del(ctx, r, in.ProfileID)
}

// ---- install tier ----

func (a *ProfileAPI) ListInstall(ctx context.Context, _ *struct{}) (*ListProfilesOutput, error) {
	return a.list(ctx, installProfileRealm())
}
func (a *ProfileAPI) GetInstall(ctx context.Context, in *InstallProfileInput) (*ProfileOutput, error) {
	return a.get(ctx, installProfileRealm(), in.ProfileID)
}
func (a *ProfileAPI) CreateInstall(ctx context.Context, in *SaveInstallProfileInput) (*ProfileOutput, error) {
	return a.create(ctx, installProfileRealm(), in.Body)
}
func (a *ProfileAPI) ReplaceInstall(ctx context.Context, in *ReplaceInstallProfileInput) (*ProfileOutput, error) {
	return a.replace(ctx, installProfileRealm(), in.ProfileID, in.Body)
}
func (a *ProfileAPI) DeleteInstall(ctx context.Context, in *InstallProfileInput) (*struct{}, error) {
	return a.del(ctx, installProfileRealm(), in.ProfileID)
}
