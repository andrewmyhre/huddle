package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/skills"
)

// The skills management API (IMM-2877, epic IMM-2875): list, read, upload,
// replace the bundle of, download and delete skills at the project,
// organization and install tiers, over the realm-scoped skills.Store.
//
// Who may do what, as for the MCP servers (docs/mcp-servers.md):
//
//   - ProjectSkills: every member reads (a Contributor's Read); a Project
//     Manager creates, replaces (Patch) and deletes.
//   - OrganizationSkills (Read, Create, Patch, Delete): an Organization Admin,
//     under /orgs/{orgID}, which the guard answers 404 for the install
//     organization's id.
//   - InstallSkills (the same four): the global Admin, under /admin/skills.
//
// A skill's name and description are SKILL.md's, so there is no rename or
// describe route: a re-upload (PUT .../bundle) replaces the bundle and the
// skill follows the new frontmatter. Uploads are multipart (one zip in the
// "bundle" field) and are refused for every token, even for one the guard
// would let through. A skill is found only through the realm its row is in:
// the id of another project's, another organization's or another tier's skill
// is 404.

const skillKind = "skill"

// SkillRealm is the tier a request works in.
type skillRealm struct {
	tier    string
	project pgtype.UUID
	org     pgtype.UUID
}

func (r skillRealm) realm() skills.Realm {
	return skills.Realm{ProjectID: r.project, OrganizationID: r.org}
}

// skillStore is what the API reads and writes through. pgSkillStore is
// Postgres; a test uses a fake.
type skillStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	List(ctx context.Context, realm skills.Realm) ([]sqlc.Skill, error)
	Get(ctx context.Context, realm skills.Realm, id pgtype.UUID) (sqlc.Skill, error)
	Bundle(ctx context.Context, realm skills.Realm, id pgtype.UUID) ([]byte, error)
	CreateAudited(ctx context.Context, realm skills.Realm, id pgtype.UUID, b *skills.Bundle, actor string, after skills.AuditFunc) (sqlc.Skill, error)
	ReplaceAudited(ctx context.Context, realm skills.Realm, id pgtype.UUID, b *skills.Bundle, actor string, allowRename bool, after skills.AuditFunc) (sqlc.Skill, error)
	DeleteAudited(ctx context.Context, realm skills.Realm, id pgtype.UUID, after skills.AuditFunc) error
}

type pgSkillStore struct {
	*skills.Store
	*sqlc.Queries
}

// SkillAPI serves the skill routes of the three tiers.
type SkillAPI struct {
	store skillStore
	log   *zap.Logger
}

// NewSkillAPI returns the handlers. pool is used only when a handler runs, so
// the OpenAPI command passes nil.
func NewSkillAPI(pool *pgxpool.Pool, log *zap.Logger) *SkillAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &SkillAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgSkillStore{Store: skills.NewStore(pool), Queries: sqlc.New(pool)}
	}
	return a
}

// Skill is a skill as the API shows it. The bundle is a separate route.
type Skill struct {
	ID          string    `json:"id" format:"uuid"`
	Name        string    `json:"name" doc:"SKILL.md's name: 1 to 64 lowercase letters, digits and single hyphens. Unique in its tier (a project, an organization or the installation); a re-upload whose SKILL.md names another skill renames this one."`
	Description string    `json:"description" doc:"SKILL.md's description."`
	Tier        string    `json:"tier" enum:"install,organization,project" doc:"Whose skill it is: the project's, an organization's (every project of the organization inherits it) or the installation's."`
	FileCount   int       `json:"file_count" doc:"The files in the bundle (directories are not counted)."`
	SizeBytes   int64     `json:"size_bytes" doc:"The files' total uncompressed size."`
	SHA256      string    `json:"sha256" doc:"The SHA-256 (lowercase hex) of the stored bundle, a normalised zip: the same files always give the same digest."`
	CreatedBy   string    `json:"created_by" doc:"The OIDC subject of the person who uploaded it."`
	UpdatedBy   string    `json:"updated_by" doc:"The OIDC subject of the person who last uploaded it."`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func skillOut(s sqlc.Skill) Skill {
	tier := MCPTierInstall
	switch {
	case s.ProjectID.Valid:
		tier = MCPTierProject
	case s.OrganizationID.Valid:
		tier = MCPTierOrganization
	}
	return Skill{
		ID: uuidString(s.ID), Name: s.Name, Description: s.Description, Tier: tier, FileCount: int(s.FileCount),
		SizeBytes: s.SizeBytes, SHA256: hexString(s.Sha256), CreatedBy: s.CreatedBy, UpdatedBy: s.UpdatedBy,
		CreatedAt: s.CreatedAt.Time, UpdatedAt: s.UpdatedAt.Time,
	}
}

func hexString(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&0xf])
	}
	return string(out)
}

// SkillOutput is one skill.
type SkillOutput struct {
	Status int
	Body   struct {
		Skill Skill `json:"skill"`
	}
}

// ListSkillsOutput is a tier's skills by name.
type ListSkillsOutput struct {
	Body struct {
		Skills []Skill `json:"skills"`
	}
}

// SkillBundleOutput is a skill's stored zip.
type SkillBundleOutput struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	ContentLength      string `header:"Content-Length"`
	// NoSniff keeps a browser from treating the zip as anything else.
	NoSniff string `header:"X-Content-Type-Options"`
	Body    []byte
}

// SkillUploadForm is the multipart form of an upload.
type SkillUploadForm struct {
	Bundle huma.FormFile `form:"bundle" contentType:"application/zip,application/x-zip-compressed,application/octet-stream" required:"true" doc:"The skill as a zip archive (agentskills.io): SKILL.md at its root (or inside the one folder that holds everything) with a name and description in its frontmatter, and the skill's files."`
}

// Project tier inputs.

type ProjectSkillsInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}
type ProjectSkillInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SkillID   string `path:"skillID" format:"uuid" doc:"The skill's id."`
}
type UploadProjectSkillInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	RawBody   huma.MultipartFormFiles[SkillUploadForm]
}
type ReplaceProjectSkillInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SkillID   string `path:"skillID" format:"uuid" doc:"The skill's id."`
	Rename    bool   `query:"rename" required:"false" doc:"Allow the bundle's SKILL.md to name a different skill than the stored one, which renames the skill. Without it a differing name is 409: SKILL.md is the source of truth, and there is no rename route."`
	RawBody   huma.MultipartFormFiles[SkillUploadForm]
}

// Organization tier inputs.

type OrganizationSkillsInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}
type OrganizationSkillInput struct {
	OrgID   string `path:"orgID" doc:"The organization's id or its slug."`
	SkillID string `path:"skillID" format:"uuid" doc:"The skill's id."`
}
type UploadOrganizationSkillInput struct {
	OrgID   string `path:"orgID" doc:"The organization's id or its slug."`
	RawBody huma.MultipartFormFiles[SkillUploadForm]
}
type ReplaceOrganizationSkillInput struct {
	OrgID   string `path:"orgID" doc:"The organization's id or its slug."`
	SkillID string `path:"skillID" format:"uuid" doc:"The skill's id."`
	Rename  bool   `query:"rename" required:"false" doc:"Allow the bundle's SKILL.md to name a different skill than the stored one, which renames the skill. Without it a differing name is 409."`
	RawBody huma.MultipartFormFiles[SkillUploadForm]
}

// Install tier inputs.

type InstallSkillInput struct {
	SkillID string `path:"skillID" format:"uuid" doc:"The skill's id."`
}
type UploadInstallSkillInput struct {
	RawBody huma.MultipartFormFiles[SkillUploadForm]
}
type ReplaceInstallSkillInput struct {
	SkillID string `path:"skillID" format:"uuid" doc:"The skill's id."`
	Rename  bool   `query:"rename" required:"false" doc:"Allow the bundle's SKILL.md to name a different skill than the stored one, which renames the skill. Without it a differing name is 409."`
	RawBody huma.MultipartFormFiles[SkillUploadForm]
}

func errNoSuchSkill() error { return huma.Error404NotFound("no such skill") }

func (a *SkillAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the skill store failed; try again")
}

func parseSkillID(raw string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(raw); err != nil || !u.Valid {
		return u, errNoSuchSkill()
	}
	return u, nil
}

func (a *SkillAPI) projectRealm(ctx context.Context, raw string) (skillRealm, error) {
	id, err := parseProjectID(raw)
	if err != nil {
		return skillRealm{}, err
	}
	if _, err := a.store.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return skillRealm{}, errNoSuchProject()
	} else if err != nil {
		return skillRealm{}, a.internal(ctx, "read project", err)
	}
	return skillRealm{tier: MCPTierProject, project: id}, nil
}

// orgRealm resolves an organization route's id. The guard has already turned
// a slug into the id and answered 404 for the install organization; the check
// here keeps a caller that reaches the handler another way from the install
// tier through it.
func (a *SkillAPI) orgRealm(ctx context.Context, raw string) (skillRealm, error) {
	id, err := parseUUID(raw)
	if err != nil || !id.Valid || uuidString(id) == db.InstallOrganizationID {
		return skillRealm{}, errNoSuchOrganization()
	}
	if _, err := a.store.GetOrganization(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return skillRealm{}, errNoSuchOrganization()
	} else if err != nil {
		return skillRealm{}, a.internal(ctx, "read organization", err)
	}
	return skillRealm{tier: MCPTierOrganization, org: id}, nil
}

func installSkillRealm() skillRealm { return skillRealm{tier: MCPTierInstall} }

// actor is the signed-in person, or the refusal. A token is refused first: the
// guard cannot let one through (no allow-list holds a skills permission), and
// this keeps it that way if one ever does.
func skillActor(ctx context.Context, what string) (string, error) {
	if err := refuseToken(ctx, what); err != nil {
		return "", err
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return "", huma.Error403Forbidden("only a signed-in user can " + what)
	}
	return s.UserID, nil
}

// audit writes the change's audit event in the write's transaction: the
// project's, the organization's or the instance's own audit, kind skill, the
// skill's name as subject and an action the tier's table allows.
// auditSubject is the skill's name, or "old -> new" when a replace renamed it,
// so the audit says what the skill was called as well as what it is now. Names
// are at most 64 characters each, inside the audit tables' 200.
func auditSubject(sk, prev sqlc.Skill) string {
	if prev.Name != "" && prev.Name != sk.Name {
		return prev.Name + " -> " + sk.Name
	}
	return sk.Name
}

func (r skillRealm) audit(actor, action string) skills.AuditFunc {
	return func(ctx context.Context, q skills.AuditTx, sk, prev sqlc.Skill) error {
		subject := auditSubject(sk, prev)
		id, err := newUUID()
		if err != nil {
			return err
		}
		switch r.tier {
		case MCPTierProject:
			return q.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: r.project, Actor: actor, Kind: skillKind, Action: action, Subject: subject})
		case MCPTierOrganization:
			if action == "replace" {
				action = "set"
			}
			return q.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: r.org, Actor: actor, Kind: skillKind, Action: action, Subject: subject})
		}
		if action == "replace" {
			action = "patch"
		}
		return q.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: actor, Kind: skillKind, Action: action, Subject: subject})
	}
}

func (a *SkillAPI) list(ctx context.Context, r skillRealm) (*ListSkillsOutput, error) {
	rows, err := a.store.List(ctx, r.realm())
	if err != nil {
		return nil, a.internal(ctx, "list skills", err)
	}
	out := &ListSkillsOutput{}
	out.Body.Skills = make([]Skill, 0, len(rows))
	for _, s := range rows {
		out.Body.Skills = append(out.Body.Skills, skillOut(s))
	}
	return out, nil
}

func (a *SkillAPI) get(ctx context.Context, r skillRealm, rawID string) (*SkillOutput, error) {
	id, err := parseSkillID(rawID)
	if err != nil {
		return nil, err
	}
	s, err := a.store.Get(ctx, r.realm(), id)
	if errors.Is(err, skills.ErrNotFound) {
		return nil, errNoSuchSkill()
	} else if err != nil {
		return nil, a.internal(ctx, "read skill", err)
	}
	out := &SkillOutput{}
	out.Body.Skill = skillOut(s)
	return out, nil
}

func (a *SkillAPI) download(ctx context.Context, r skillRealm, rawID string) (*SkillBundleOutput, error) {
	id, err := parseSkillID(rawID)
	if err != nil {
		return nil, err
	}
	s, err := a.store.Get(ctx, r.realm(), id)
	if errors.Is(err, skills.ErrNotFound) {
		return nil, errNoSuchSkill()
	} else if err != nil {
		return nil, a.internal(ctx, "read skill", err)
	}
	zip, err := a.store.Bundle(ctx, r.realm(), id)
	if errors.Is(err, skills.ErrNotFound) {
		return nil, errNoSuchSkill()
	} else if err != nil {
		return nil, a.internal(ctx, "read skill bundle", err)
	}
	return &SkillBundleOutput{ContentType: "application/zip", ContentDisposition: `attachment; filename="` + s.Name + `.zip"`,
		ContentLength: strconv.Itoa(len(zip)), NoSniff: "nosniff", Body: zip}, nil
}

// parseUpload reads the zip out of the form and validates it. The size cap is
// enforced twice: skillUploadLimit refuses a body over the cap before it is
// read, and the read here is bounded again.
func parseUpload(form *huma.MultipartFormFiles[SkillUploadForm]) (*skills.Bundle, error) {
	data := form.Data()
	if data == nil || data.Bundle.File == nil {
		return nil, huma.Error400BadRequest("the form needs a bundle file (a zip)")
	}
	defer data.Bundle.Close()
	if data.Bundle.Size > skills.MaxUploadBytes {
		return nil, huma.NewError(http.StatusRequestEntityTooLarge, "a skill upload may be at most "+strconv.Itoa(skills.MaxUploadBytes)+" bytes")
	}
	raw, err := io.ReadAll(io.LimitReader(data.Bundle, skills.MaxUploadBytes+1))
	if err != nil {
		return nil, huma.Error400BadRequest("cannot read the bundle: " + err.Error())
	}
	b, err := skills.Parse(raw)
	if errors.Is(err, skills.ErrInvalid) {
		if len(raw) > skills.MaxUploadBytes {
			return nil, huma.NewError(http.StatusRequestEntityTooLarge, err.Error())
		}
		return nil, huma.Error400BadRequest(err.Error())
	} else if err != nil {
		return nil, err
	}
	return b, nil
}

func (a *SkillAPI) storeErr(ctx context.Context, what string, err error) error {
	switch {
	case errors.Is(err, skills.ErrNameTaken):
		return huma.Error409Conflict("a skill with that name already exists in this " + "tier")
	case errors.Is(err, skills.ErrNameChanged):
		return huma.Error409Conflict("the bundle's SKILL.md names a different skill than this one; SKILL.md is the source of truth for the name, so pass rename=true to rename the skill by re-uploading it")
	case errors.Is(err, skills.ErrNotFound):
		return errNoSuchSkill()
	}
	return a.internal(ctx, what, err)
}

func (a *SkillAPI) upload(ctx context.Context, r skillRealm, form *huma.MultipartFormFiles[SkillUploadForm]) (*SkillOutput, error) {
	actor, err := skillActor(ctx, "upload skills")
	if err != nil {
		return nil, err
	}
	b, err := parseUpload(form)
	if err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint skill id", err)
	}
	s, err := a.store.CreateAudited(ctx, r.realm(), id, b, actor, r.audit(actor, "create"))
	if err != nil {
		return nil, a.storeErr(ctx, "store skill", err)
	}
	a.log.Info("skill uploaded", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("tier", r.tier), zap.String("name", s.Name), zap.String("by", actor))
	out := &SkillOutput{}
	out.Body.Skill = skillOut(s)
	return out, nil
}

func (a *SkillAPI) replace(ctx context.Context, r skillRealm, rawID string, rename bool, form *huma.MultipartFormFiles[SkillUploadForm]) (*SkillOutput, error) {
	actor, err := skillActor(ctx, "upload skills")
	if err != nil {
		return nil, err
	}
	id, err := parseSkillID(rawID)
	if err != nil {
		return nil, err
	}
	b, err := parseUpload(form)
	if err != nil {
		return nil, err
	}
	s, err := a.store.ReplaceAudited(ctx, r.realm(), id, b, actor, rename, r.audit(actor, "replace"))
	if err != nil {
		return nil, a.storeErr(ctx, "replace skill", err)
	}
	a.log.Info("skill replaced", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("tier", r.tier), zap.String("name", s.Name), zap.String("by", actor))
	out := &SkillOutput{}
	out.Body.Skill = skillOut(s)
	return out, nil
}

func (a *SkillAPI) del(ctx context.Context, r skillRealm, rawID string) (*struct{}, error) {
	actor, err := skillActor(ctx, "delete skills")
	if err != nil {
		return nil, err
	}
	id, err := parseSkillID(rawID)
	if err != nil {
		return nil, err
	}
	if err := a.store.DeleteAudited(ctx, r.realm(), id, r.audit(actor, "delete")); err != nil {
		return nil, a.storeErr(ctx, "delete skill", err)
	}
	a.log.Info("skill deleted", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("tier", r.tier), zap.String("skill", rawID), zap.String("by", actor))
	return &struct{}{}, nil
}

// ---- project tier ----

func (a *SkillAPI) ListProject(ctx context.Context, in *ProjectSkillsInput) (*ListSkillsOutput, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.list(ctx, r)
}
func (a *SkillAPI) GetProject(ctx context.Context, in *ProjectSkillInput) (*SkillOutput, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.get(ctx, r, in.SkillID)
}
func (a *SkillAPI) DownloadProject(ctx context.Context, in *ProjectSkillInput) (*SkillBundleOutput, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.download(ctx, r, in.SkillID)
}
func (a *SkillAPI) UploadProject(ctx context.Context, in *UploadProjectSkillInput) (*SkillOutput, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.upload(ctx, r, &in.RawBody)
}
func (a *SkillAPI) ReplaceProject(ctx context.Context, in *ReplaceProjectSkillInput) (*SkillOutput, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.replace(ctx, r, in.SkillID, in.Rename, &in.RawBody)
}
func (a *SkillAPI) DeleteProject(ctx context.Context, in *ProjectSkillInput) (*struct{}, error) {
	r, err := a.projectRealm(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.del(ctx, r, in.SkillID)
}

// ---- organization tier ----

func (a *SkillAPI) ListOrganization(ctx context.Context, in *OrganizationSkillsInput) (*ListSkillsOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.list(ctx, r)
}
func (a *SkillAPI) GetOrganization(ctx context.Context, in *OrganizationSkillInput) (*SkillOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.get(ctx, r, in.SkillID)
}
func (a *SkillAPI) DownloadOrganization(ctx context.Context, in *OrganizationSkillInput) (*SkillBundleOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.download(ctx, r, in.SkillID)
}
func (a *SkillAPI) UploadOrganization(ctx context.Context, in *UploadOrganizationSkillInput) (*SkillOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.upload(ctx, r, &in.RawBody)
}
func (a *SkillAPI) ReplaceOrganization(ctx context.Context, in *ReplaceOrganizationSkillInput) (*SkillOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.replace(ctx, r, in.SkillID, in.Rename, &in.RawBody)
}
func (a *SkillAPI) DeleteOrganization(ctx context.Context, in *OrganizationSkillInput) (*struct{}, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.del(ctx, r, in.SkillID)
}

// ---- install tier ----

func (a *SkillAPI) ListInstall(ctx context.Context, _ *struct{}) (*ListSkillsOutput, error) {
	return a.list(ctx, installSkillRealm())
}
func (a *SkillAPI) GetInstall(ctx context.Context, in *InstallSkillInput) (*SkillOutput, error) {
	return a.get(ctx, installSkillRealm(), in.SkillID)
}
func (a *SkillAPI) DownloadInstall(ctx context.Context, in *InstallSkillInput) (*SkillBundleOutput, error) {
	return a.download(ctx, installSkillRealm(), in.SkillID)
}
func (a *SkillAPI) UploadInstall(ctx context.Context, in *UploadInstallSkillInput) (*SkillOutput, error) {
	return a.upload(ctx, installSkillRealm(), &in.RawBody)
}
func (a *SkillAPI) ReplaceInstall(ctx context.Context, in *ReplaceInstallSkillInput) (*SkillOutput, error) {
	return a.replace(ctx, installSkillRealm(), in.SkillID, in.Rename, &in.RawBody)
}
func (a *SkillAPI) DeleteInstall(ctx context.Context, in *InstallSkillInput) (*struct{}, error) {
	return a.del(ctx, installSkillRealm(), in.SkillID)
}

// ---- the upload cap ----

// skillUploadRE matches the skill upload routes: POST of a tier's skills and
// PUT of a skill's bundle.
var skillUploadRE = regexp.MustCompile(`^` + regexp.QuoteMeta(APIPrefix) + `/(projects/[^/]+|orgs/[^/]+|admin)/skills(/[^/]+/bundle)?$`)

// skillUploadOverhead is room for the multipart framing around the zip.
const skillUploadOverhead = 64 << 10

// skillUploadLimit refuses an upload whose body is over the bundle cap before
// anything reads it: 413 for a Content-Length that is over, and a reader that
// stops at the cap for a body that lies about its length or is chunked.
func skillUploadLimit() func(http.Handler) http.Handler {
	const limit = skills.MaxUploadBytes + skillUploadOverhead
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.Method == http.MethodPost || r.Method == http.MethodPut) && skillUploadRE.MatchString(r.URL.Path) {
				if r.ContentLength > limit {
					w.Header().Set("Content-Type", "application/problem+json")
					w.WriteHeader(http.StatusRequestEntityTooLarge)
					_, _ = io.WriteString(w, `{"title":"Request Entity Too Large","status":413,"detail":"a skill upload may be at most `+strconv.Itoa(skills.MaxUploadBytes)+` bytes"}`)
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
			next.ServeHTTP(w, r)
		})
	}
}
