package server

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// The harness image catalog and each project's allowed images (IMM-2482,
// epic IMM-2481).
//
// The catalog is instance-level: the global Admin lists, adds, edits and
// deletes its images (HarnessImages, held only by Admin). An image is a
// name, a description and a reference that is digest-pinned and under the
// allowed registry path prefix (HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX,
// runtime.CheckCatalogImage). One builtin entry, the stock image, has no
// stored reference: it is whatever the deploy sets (HUDDLE_LAB_CLAUDE_IMAGE),
// so every deploy keeps updating it, and it can be neither deleted nor
// pointed elsewhere. Every catalog change writes an instance_audit_events
// row (kind image) in the same transaction, and a log line.
//
// Per project, every member reads the allowed images and the default
// (ProjectImages: Read, a Contributor's), and a Project Manager and above
// allows a catalog image, removes one and sets the default (ProjectImages:
// Create, Delete, Patch). Every project allows the stock image as its
// default from its creation (CreateProject) or migration 000012. The
// default cannot be removed while it is the default. Removing an image
// affects new sessions only. Each change writes a project_audit_events
// row (kind image: enable, disable, default) in the same transaction.
//
// LaunchImage is what a session's launch reads (IMM-2483): the image
// it asked for when the project allows it, or the project's default.

// StockImageID is the builtin catalog entry's id, seeded by migration
// 000012.
const StockImageID = "00000000-0000-4000-8000-000000000001"

// maxImageAuditEvents is the most audit rows one read returns.
const maxImageAuditEvents = 100

// harnessImageStore is what the image routes read and write through.
type harnessImageStore interface {
	ListHarnessImages(ctx context.Context) ([]sqlc.HarnessImage, error)
	ListInstanceAuditEvents(ctx context.Context, arg sqlc.ListInstanceAuditEventsParams) ([]sqlc.InstanceAuditEvent, error)
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	ListProjectImages(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectImagesRow, error)
	// GetHarnessImage reads one image outside any transaction, no lock.
	GetHarnessImage(ctx context.Context, id pgtype.UUID) (sqlc.HarnessImage, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(harnessImageTx) error) error
}

// harnessImageTx is a write's transaction.
type harnessImageTx interface {
	GetHarnessImageForUpdate(ctx context.Context, id pgtype.UUID) (sqlc.HarnessImage, error)
	InsertHarnessImage(ctx context.Context, arg sqlc.InsertHarnessImageParams) (sqlc.HarnessImage, error)
	UpdateHarnessImage(ctx context.Context, arg sqlc.UpdateHarnessImageParams) (sqlc.HarnessImage, error)
	CountHarnessImageProjects(ctx context.Context, imageID pgtype.UUID) (int64, error)
	DeleteHarnessImage(ctx context.Context, id pgtype.UUID) (int64, error)
	CarryOverHarnessImageType(ctx context.Context, arg sqlc.CarryOverHarnessImageTypeParams) (int64, error)
	InsertInstanceAuditEvent(ctx context.Context, arg sqlc.InsertInstanceAuditEventParams) error
	LockProjectForImages(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	ListProjectImages(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectImagesRow, error)
	GetHarnessImage(ctx context.Context, id pgtype.UUID) (sqlc.HarnessImage, error)
	InsertProjectImage(ctx context.Context, arg sqlc.InsertProjectImageParams) (sqlc.ProjectImage, error)
	DeleteProjectImage(ctx context.Context, arg sqlc.DeleteProjectImageParams) (sqlc.ProjectImage, error)
	ClearProjectDefaultImage(ctx context.Context, projectID pgtype.UUID) error
	SetProjectDefaultImage(ctx context.Context, arg sqlc.SetProjectDefaultImageParams) (int64, error)
	InsertProjectAuditEvent(ctx context.Context, arg sqlc.InsertProjectAuditEventParams) error
}

// pgImageStore is harnessImageStore over a pool.
type pgImageStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgImageStore) inTx(ctx context.Context, fn func(harnessImageTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// HarnessImage is one image of the catalog.
type HarnessImage struct {
	ID              string    `json:"id" format:"uuid"`
	Name            string    `json:"name" doc:"A floating tag reference under the allowed registry prefix, such as <registry>/huddle-go-harness-ops:main (IMM-3109). The stock image's name is a label."`
	Description     string    `json:"description"`
	Reference       string    `json:"reference" doc:"The image a launch runs: a digest, which only Update to latest or an edit moves. For the builtin stock image, the image the deploy sets (HUDDLE_LAB_CLAUDE_IMAGE), empty when the server sets none."`
	LatestReference string    `json:"latest_reference" doc:"The digest the name (a floating tag reference) resolves to in the registry now (IMM-3109), as a full reference. Empty for the stock image, for a name that is not a tag reference, and when the registry cannot be read. Cached for a short time."`
	UpdateAvailable bool      `json:"update_available" doc:"True when latest_reference is set and differs from reference: the tag has moved on, and Update to latest would change the reference."`
	Builtin         bool      `json:"builtin" doc:"True for the stock image: it cannot be deleted and its reference cannot be set."`
	Toolbox         bool      `json:"toolbox" doc:"True for a toolbox image (IMM-3087): it holds no harness, and a launch injects one from the harness CLI image (HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE) with an init container. False keeps the harness baked into the image, as the stock image has it."`
	MemoryLimit     string    `json:"memory_limit" doc:"The memory limit of a pod running this image, a Kubernetes quantity such as 4Gi. Empty is the driver's default, 4Gi."`
	MemoryRequest   string    `json:"memory_request" doc:"The memory request of a pod running this image. Empty is the driver's default, 512Mi."`
	CPULimit        string    `json:"cpu_limit" doc:"The cpu limit of a pod running this image, such as 2 or 1500m. Empty is the driver's default, 2."`
	CreatedBy       string    `json:"created_by" doc:"The OIDC subject who added it; system for the stock image."`
	UpdatedBy       string    `json:"updated_by"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// ProjectImage is one image a project allows.
type ProjectImage struct {
	ID          string    `json:"id" format:"uuid" doc:"The catalog image's id."`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Reference   string    `json:"reference" doc:"The image a launch runs (for the stock image, the one the deploy sets)."`
	Builtin     bool      `json:"builtin"`
	Default     bool      `json:"default" doc:"The project's default: what a new conversation runs when it does not choose."`
	AllowedBy   string    `json:"allowed_by" doc:"The OIDC subject who allowed it in the project; system for the stock image's seeding."`
	AllowedAt   time.Time `json:"allowed_at"`
}

// ProjectCatalogImage is one catalog image as a project's picker sees it.
type ProjectCatalogImage struct {
	ID          string `json:"id" format:"uuid"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Reference   string `json:"reference"`
	Builtin     bool   `json:"builtin"`
	Allowed     bool   `json:"allowed" doc:"Whether the project already allows it."`
}

// InstanceAuditEvent is one change to the catalog.
type InstanceAuditEvent struct {
	ID      string    `json:"id" format:"uuid"`
	Actor   string    `json:"actor" doc:"The OIDC subject of the person who made the change."`
	Kind    string    `json:"kind" enum:"image"`
	Action  string    `json:"action" enum:"create,patch,delete"`
	Subject string    `json:"subject" doc:"The image's name and id."`
	Detail  string    `json:"detail" doc:"What changed: the reference for create and delete, each changed field for patch."`
	At      time.Time `json:"at"`
}

// ListHarnessImagesOutput is the response of GET /api/v1/admin/images.
type ListHarnessImagesOutput struct {
	Body struct {
		Images []HarnessImage `json:"images" nullable:"false" doc:"The stock image first, then by name."`
	}
}

// CreateHarnessImageInput is the request of POST /api/v1/admin/images.
type CreateHarnessImageInput struct {
	Body struct {
		Name          string `json:"name" minLength:"1" maxLength:"64" doc:"A floating tag reference under the allowed registry prefix (HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX), such as <registry>/huddle-go-harness-ops:main. The tag must exist in the registry (422 if not, 503 when it cannot be asked). Unique in the catalog."`
		Description   string `json:"description,omitempty" maxLength:"500"`
		Reference     string `json:"reference,omitempty" maxLength:"255" doc:"Optional. A digest in the same repository as the name's tag: the allowed registry path prefix, one lowercase repository name component and @sha256: with 64 hex digits. Never a tag. The registry must hold it (422 if not, 503 when it cannot be asked). Omit it to start at the tag's current digest."`
		MemoryLimit   string `json:"memory_limit,omitempty" maxLength:"32" doc:"Optional memory limit of a pod running this image, a Kubernetes quantity at most 8Gi (IMM-2619). Empty is the driver's default."`
		MemoryRequest string `json:"memory_request,omitempty" maxLength:"32" doc:"Optional memory request, at most the memory limit (the default limit, 4Gi, when none is set)."`
		CPULimit      string `json:"cpu_limit,omitempty" maxLength:"32" doc:"Optional cpu limit, a Kubernetes quantity at most 4."`
		Toolbox       bool   `json:"toolbox,omitempty" doc:"Optional (IMM-3087): the image is a toolbox with no harness in it, which a launch injects from the harness CLI image. Default false."`
	}
}

// HarnessImageOutput is the response of a catalog write.
type HarnessImageOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Image HarnessImage `json:"image"`
	}
}

// HarnessImageIDInput names one catalog image.
type HarnessImageIDInput struct {
	ImageID string `path:"imageID" format:"uuid" doc:"The catalog image's id."`
}

// PatchHarnessImageInput is the request of PATCH /api/v1/admin/images/{imageID}.
type PatchHarnessImageInput struct {
	ImageID string `path:"imageID" format:"uuid" doc:"The catalog image's id."`
	Body    struct {
		Name          Omittable[string] `json:"name,omitempty" required:"false" minLength:"1" maxLength:"64" doc:"Omit to keep."`
		Description   Omittable[string] `json:"description,omitempty" required:"false" maxLength:"500" doc:"Omit to keep."`
		Reference     Omittable[string] `json:"reference,omitempty" required:"false" maxLength:"255" doc:"Omit to keep. A digest in the same repository as the name's tag. Refused for the stock image. Projects that allow the image run the new reference from their next launch."`
		MemoryLimit   Omittable[string] `json:"memory_limit,omitempty" required:"false" maxLength:"32" doc:"Omit to keep. Null or an empty string returns to the driver's default (4Gi). A Kubernetes quantity at most 8Gi. It applies from each conversation's next launch."`
		MemoryRequest Omittable[string] `json:"memory_request,omitempty" required:"false" maxLength:"32" doc:"Omit to keep. Null or an empty string returns to the default (512Mi)."`
		CPULimit      Omittable[string] `json:"cpu_limit,omitempty" required:"false" maxLength:"32" doc:"Omit to keep. Null or an empty string returns to the default (2). A Kubernetes quantity at most 4."`
		Toolbox       *bool             `json:"toolbox,omitempty" required:"false" doc:"Omit to keep. true marks the image a toolbox (IMM-3087); false returns it to carrying its own harness. Refused for the stock image. A session that started injected keeps its recorded harness on resume whatever the flag says later."`
	}
}

// ListInstanceAuditEventsOutput is the response of GET /api/v1/admin/images/audit-events.
type ListInstanceAuditEventsOutput struct {
	Body struct {
		Events []InstanceAuditEvent `json:"events" nullable:"false" doc:"Newest first, at most 100."`
	}
}

// ProjectImagesInput names a project's images.
type ProjectImagesInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ListProjectImagesOutput is the response of GET .../images.
type ListProjectImagesOutput struct {
	Body struct {
		Images         []ProjectImage `json:"images" nullable:"false" doc:"The default first, then by name."`
		DefaultImageID string         `json:"default_image_id" doc:"The default image's id; empty only for a project with no image."`
	}
}

// ListProjectCatalogOutput is the response of GET .../images/catalog.
type ListProjectCatalogOutput struct {
	Body struct {
		Images []ProjectCatalogImage `json:"images" nullable:"false" doc:"The whole catalog, the stock image first, then by name."`
	}
}

// AllowProjectImageInput is the request of POST .../images.
type AllowProjectImageInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		ImageID string `json:"image_id" format:"uuid" doc:"A catalog image's id."`
	}
}

// ProjectImageOutput is the response of a project image write.
type ProjectImageOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Image ProjectImage `json:"image"`
	}
}

// ProjectImageInput names one image a project allows.
type ProjectImageInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	ImageID   string `path:"imageID" format:"uuid" doc:"The catalog image's id."`
}

// SetProjectDefaultImageInput is the request of PUT .../images/default.
type SetProjectDefaultImageInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		ImageID string `json:"image_id" format:"uuid" doc:"An image the project allows."`
	}
}

// HarnessImageAPI serves the catalog and project image routes, and
// resolves a launch's image.
type HarnessImageAPI struct {
	store harnessImageStore
	// stock is the stock image's reference, the deploy's
	// HUDDLE_LAB_CLAUDE_IMAGE.
	stock string
	// prefix is HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX; empty allows no
	// catalog image but the stock one.
	prefix string
	// registry answers whether a reference's manifest exists (IMM-2924);
	// the API asks before it saves a reference.
	registry RegistryChecker
	log      *zap.Logger
	// latest caches what each name's tag resolved to, so listing the
	// catalog does not ask the registry every time (IMM-3109).
	latestMu sync.Mutex
	latest   map[string]latestDigest
	now      func() time.Time
}

// latestTTL is how long a resolved tag, or a failure to resolve one, is
// remembered by the list. Update to latest always resolves afresh.
const latestTTL = 30 * time.Second

// latestDigest is one cached resolution: digest is empty when the registry
// could not be read.
type latestDigest struct {
	digest string
	at     time.Time
}

// NewHarnessImageAPI returns the image handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil.
// scheme is http or https, how the registry the prefix names is reached
// (HUDDLE_RUNTIME_KUBERNETES_IMAGE_REGISTRY_SCHEME); empty is http.
func NewHarnessImageAPI(pool *pgxpool.Pool, stock, prefix, scheme string, log *zap.Logger) *HarnessImageAPI {
	if log == nil {
		log = zap.NewNop()
	}
	if scheme == "" {
		scheme = "http"
	}
	a := &HarnessImageAPI{stock: stock, prefix: prefix, registry: NewHTTPRegistry(scheme, RegistryCheckTimeout), now: time.Now, latest: map[string]latestDigest{}, log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgImageStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

func errImageCaller() error {
	return huma.Error403Forbidden("only a signed-in user can change harness images")
}

func errNoSuchImage() error { return huma.Error404NotFound("no such harness image") }

// reference is an image's launch reference: the stock setting for the
// builtin row, its own otherwise.
func (a *HarnessImageAPI) reference(builtin bool, ref string) string {
	if builtin {
		return a.stock
	}
	return ref
}

func (a *HarnessImageAPI) imageAnswer(r sqlc.HarnessImage, latest string) HarnessImage {
	ref := a.reference(r.Builtin, r.Reference)
	return HarnessImage{ID: uuidString(r.ID), Name: r.Name, Description: r.Description, Reference: ref,
		LatestReference: latest, UpdateAvailable: !r.Builtin && latest != "" && latest != ref,
		Builtin: r.Builtin, CreatedBy: r.CreatedBy, UpdatedBy: r.UpdatedBy, CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time,
		Toolbox:     r.Toolbox,
		MemoryLimit: r.MemoryLimit.String, MemoryRequest: r.MemoryRequest.String, CPULimit: r.CpuLimit.String}
}

// textOrNull is s trimmed as a nullable column: empty is NULL, the default.
func textOrNull(s string) pgtype.Text {
	s = strings.TrimSpace(s)
	return pgtype.Text{String: s, Valid: s != ""}
}

// imageResources is a row's resource overrides.
func imageResources(r sqlc.HarnessImage) runtime.Resources {
	return runtime.Resources{MemoryLimit: r.MemoryLimit.String, MemoryRequest: r.MemoryRequest.String, CPULimit: r.CpuLimit.String}
}

// checkImageResources is why r cannot be an image's resources (422), or nil:
// each field a Kubernetes quantity above zero, memory at most 8Gi and cpu at
// most 4, the memory request no more than the memory limit.
func checkImageResources(r runtime.Resources) error {
	if err := r.Check(runtime.DefaultMemoryLimit); err != nil {
		return huma.Error422UnprocessableEntity("the image's resources are invalid: " + err.Error())
	}
	return nil
}

// resourceChange names a changed resource field for an audit row.
func resourceChange(name, old, next string) string {
	show := func(s string) string {
		if s == "" {
			return "default"
		}
		return s
	}
	return name + " " + show(old) + " -> " + show(next)
}

func (a *HarnessImageAPI) projectImageAnswer(r sqlc.ListProjectImagesRow) ProjectImage {
	return ProjectImage{ID: uuidString(r.ID), Name: r.Name, Description: r.Description, Reference: a.reference(r.Builtin, r.Reference),
		Builtin: r.Builtin, Default: r.IsDefault, AllowedBy: r.AllowedBy, AllowedAt: r.AllowedAt.Time}
}

// imageSubject is an image as an audit row names it: its name and id.
func imageSubject(name string, id pgtype.UUID) string {
	s := name + " (" + uuidString(id) + ")"
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// parseImageID is s as an image id, or 404.
func parseImageID(s string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(s); err != nil || !u.Valid {
		return u, errNoSuchImage()
	}
	return u, nil
}

// checkImageName is why name cannot be an image's name, or nil.
func checkImageName(name string) error {
	if strings.TrimSpace(name) != name || name == "" {
		return huma.Error422UnprocessableEntity("an image's name must not be empty or start or end with a space")
	}
	if len([]rune(name)) > 64 {
		return huma.Error422UnprocessableEntity("an image's name is at most 64 characters")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return huma.Error422UnprocessableEntity("an image's name must not hold control characters")
		}
	}
	return nil
}

// checkImageDescription is why d cannot be a description, or nil.
func checkImageDescription(d string) error {
	if len([]rune(d)) > 500 {
		return huma.Error422UnprocessableEntity("an image's description is at most 500 characters")
	}
	return nil
}

// checkReference is why ref cannot be a catalog image's reference, or nil:
// 503 while no prefix is set, 422 for a reference not under it, not a
// digest, or malformed.
func (a *HarnessImageAPI) checkReference(ref string) error {
	if a.prefix == "" {
		return huma.Error503ServiceUnavailable("catalog images are off on this server (HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX is not set), so only the stock image is available")
	}
	if err := runtime.CheckCatalogImage(a.prefix, ref); err != nil {
		return huma.Error422UnprocessableEntity(err.Error() + "; a catalog image must be digest-pinned and under the allowed prefix")
	}
	return nil
}

// WithRegistryChecker replaces the registry check, for tests.
func (a *HarnessImageAPI) WithRegistryChecker(c RegistryChecker) *HarnessImageAPI {
	a.registry = c
	return a
}

// checkRegistry is why the registry does not hold ref, or nil: 422 naming
// the reference when the registry says the manifest is not there, 503 when
// the check could not run (the registry did not answer or answered
// something that is neither found nor not found). 503 and not 422 for the
// second: nothing is wrong with what the Admin sent, so they should retry
// rather than edit. Only a reference that passed checkReference gets here.
func (a *HarnessImageAPI) checkRegistry(ctx context.Context, ref string) error {
	err := a.registry.Exists(ctx, ref)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrManifestNotFound):
		return huma.Error422UnprocessableEntity("the registry has no image " + ref + "; check the digest, or push the image first")
	default:
		a.log.Warn("registry check could not run", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("reference", ref), zap.Error(err))
		return huma.Error503ServiceUnavailable("could not check that " + ref + " exists, because the registry could not be asked (" + err.Error() + "); nothing was saved, try again")
	}
}

// List is GET /api/v1/admin/images. Each entry's tag is resolved (at most
// once per latestTTL, all at once) to say whether a newer build exists.
func (a *HarnessImageAPI) List(ctx context.Context, _ *struct{}) (*ListHarnessImagesOutput, error) {
	rows, err := a.store.ListHarnessImages(ctx)
	if err != nil {
		return nil, a.internal(ctx, "list harness images", err)
	}
	latest := make([]string, len(rows))
	var wg sync.WaitGroup
	for i, r := range rows {
		if r.Builtin || a.prefix == "" || checkTagName(a.prefix, r.Name) != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			latest[i] = a.latestReference(ctx, r.Name)
		}()
	}
	wg.Wait()
	out := &ListHarnessImagesOutput{}
	out.Body.Images = make([]HarnessImage, 0, len(rows))
	for i, r := range rows {
		out.Body.Images = append(out.Body.Images, a.imageAnswer(r, latest[i]))
	}
	return out, nil
}

// checkTagName is why name is not a well-formed tag reference under the
// prefix, or nil: the prefix, one lowercase repository name component
// (the rule a catalog reference follows), a colon and a tag. A digest is
// not a tag, and a name without a tag would mean latest, which is never
// what an Admin means.
func checkTagName(prefix, name string) error {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return fmt.Errorf("%q is not under %s", name, prefix)
	}
	comp, tag, ok := strings.Cut(rest, ":")
	if !ok {
		return fmt.Errorf("%q has no tag", name)
	}
	if err := runtime.CheckCatalogImage(prefix, prefix+comp+"@sha256:"+strings.Repeat("0", 64)); err != nil {
		return fmt.Errorf("%q is not %s<name>:<tag>", name, prefix)
	}
	if !tagRE.MatchString(tag) {
		return fmt.Errorf("the tag %q is not valid (letters, digits, _ . -, at most 128, not starting with . or -)", tag)
	}
	return nil
}

// tagRE is a registry tag.
var tagRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// tagRepository is the registry path (host and repository) of a tag name
// checkTagName admitted.
func tagRepository(name string) string {
	return name[:strings.LastIndex(name, ":")]
}

// referenceRepository is the registry path of a digest reference.
func referenceRepository(ref string) string {
	repo, _, _ := strings.Cut(ref, "@")
	return repo
}

// checkName is why name cannot be a catalog image's name, or a 422 or 503:
// it must be a well-formed tag reference under the allowed prefix (503 while
// no prefix is set), the tag must exist in the registry, and the reference
// the image will hold (ref, empty to start at the tag) must be in the tag's
// repository. It returns the digest the tag resolves to now.
func (a *HarnessImageAPI) checkName(ctx context.Context, name, ref string) (digest string, err error) {
	if a.prefix == "" {
		return "", huma.Error503ServiceUnavailable("catalog images are off on this server (HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX is not set), so only the stock image is available")
	}
	if err := checkTagName(a.prefix, name); err != nil {
		return "", huma.Error422UnprocessableEntity("an image's name is a tag reference such as " + a.prefix + "ops:main: " + err.Error())
	}
	if ref != "" && referenceRepository(ref) != tagRepository(name) {
		return "", huma.Error422UnprocessableEntity("the reference " + ref + " is not in the repository of the name " + name + " (" + tagRepository(name) + ")")
	}
	return a.resolveTag(ctx, name)
}

// resolveTag is the digest the name's tag names in the registry now: 422
// when the tag is not there, 503 when the registry could not be asked. It
// refreshes the list's cache.
func (a *HarnessImageAPI) resolveTag(ctx context.Context, name string) (string, error) {
	digest, err := a.registry.ResolveTag(ctx, name)
	switch {
	case err == nil:
		a.remember(name, digest)
		return digest, nil
	case errors.Is(err, ErrManifestNotFound):
		return "", huma.Error422UnprocessableEntity("the registry has no tag " + name + "; push the image with that tag first")
	default:
		a.log.Warn("registry tag resolve could not run", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("name", name), zap.Error(err))
		return "", huma.Error503ServiceUnavailable("could not resolve " + name + ", because the registry could not be asked (" + err.Error() + "); nothing was saved, try again")
	}
}

func (a *HarnessImageAPI) remember(name, digest string) {
	a.latestMu.Lock()
	defer a.latestMu.Unlock()
	a.latest[name] = latestDigest{digest: digest, at: a.now()}
}

// latestReference is the full reference the name's tag resolves to, from the
// cache while it is fresh, or empty when the registry cannot be read (which
// is cached too, so a down registry is asked once per latestTTL).
func (a *HarnessImageAPI) latestReference(ctx context.Context, name string) string {
	if d, ok := a.cachedDigest(name); ok {
		return digestReference(name, d)
	}
	digest, err := a.registry.ResolveTag(ctx, name)
	if err != nil {
		a.log.Debug("registry tag resolve failed", zap.String("name", name), zap.Error(err))
		digest = ""
	}
	a.remember(name, digest)
	return digestReference(name, digest)
}

// cachedLatest is the cache's answer for name without asking the registry.
func (a *HarnessImageAPI) cachedLatest(name string) string {
	if d, ok := a.cachedDigest(name); ok {
		return digestReference(name, d)
	}
	return ""
}

func (a *HarnessImageAPI) cachedDigest(name string) (string, bool) {
	a.latestMu.Lock()
	defer a.latestMu.Unlock()
	c, ok := a.latest[name]
	if !ok || a.now().Sub(c.at) > latestTTL {
		return "", false
	}
	return c.digest, true
}

// digestReference is the reference of name's repository at digest, empty for
// no digest.
func digestReference(name, digest string) string {
	if digest == "" {
		return ""
	}
	return tagRepository(name) + "@" + digest
}

// Create is POST /api/v1/admin/images: it adds an image to the catalog and
// writes the audit row in the same transaction. No project allows it until
// a Project Manager does.
func (a *HarnessImageAPI) Create(ctx context.Context, in *CreateHarnessImageInput) (*HarnessImageOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errImageCaller()
	}
	b := in.Body
	if err := checkImageName(b.Name); err != nil {
		return nil, err
	}
	if err := checkImageDescription(b.Description); err != nil {
		return nil, err
	}
	ref := strings.TrimSpace(b.Reference)
	if ref != "" {
		if err := a.checkReference(ref); err != nil {
			return nil, err
		}
	}
	digest, err := a.checkName(ctx, b.Name, ref)
	if err != nil {
		return nil, err
	}
	if ref == "" {
		ref = digestReference(b.Name, digest)
		if err := a.checkReference(ref); err != nil {
			return nil, err
		}
	}
	if err := a.checkRegistry(ctx, ref); err != nil {
		return nil, err
	}
	res := runtime.Resources{MemoryLimit: strings.TrimSpace(b.MemoryLimit), MemoryRequest: strings.TrimSpace(b.MemoryRequest), CPULimit: strings.TrimSpace(b.CPULimit)}
	if err := checkImageResources(res); err != nil {
		return nil, err
	}
	var row sqlc.HarnessImage
	err = a.store.inTx(ctx, func(tx harnessImageTx) error {
		id, err := newUUID()
		if err != nil {
			return a.internal(ctx, "mint image id", err)
		}
		row, err = tx.InsertHarnessImage(ctx, sqlc.InsertHarnessImageParams{ID: id, Name: b.Name, Description: b.Description,
			Reference: ref, CreatedBy: s.UserID,
			MemoryLimit: textOrNull(res.MemoryLimit), MemoryRequest: textOrNull(res.MemoryRequest), CpuLimit: textOrNull(res.CPULimit), Toolbox: b.Toolbox})
		if errors.Is(err, pgx.ErrNoRows) {
			return huma.Error409Conflict("the catalog already has an image named " + b.Name)
		} else if err != nil {
			return a.internal(ctx, "store harness image", err)
		}
		detail := "reference " + row.Reference
		if b.Toolbox {
			detail += "; toolbox"
		}
		if !res.IsZero() {
			detail += "; memory limit " + res.MemoryLimit + ", memory request " + res.MemoryRequest + ", cpu limit " + res.CPULimit + " (empty is the default)"
		}
		return a.auditCatalog(ctx, tx, s.UserID, "create", row, detail)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("harness image created", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("image", uuidString(row.ID)), zap.String("reference", row.Reference), zap.String("by", s.UserID))
	out := &HarnessImageOutput{}
	out.Body.Image = a.imageAnswer(row, a.cachedLatest(row.Name))
	return out, nil
}

// Patch is PATCH /api/v1/admin/images/{imageID}.
func (a *HarnessImageAPI) Patch(ctx context.Context, in *PatchHarnessImageInput) (*HarnessImageOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errImageCaller()
	}
	id, err := parseImageID(in.ImageID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	if b.Name.Null || b.Description.Null || b.Reference.Null {
		return nil, huma.Error422UnprocessableEntity("name, description and reference cannot be null; omit one to keep it")
	}
	for _, f := range []Omittable[string]{b.MemoryLimit, b.MemoryRequest, b.CPULimit} {
		if f.Sent && !f.Null && len(strings.TrimSpace(f.Value)) > 32 {
			return nil, huma.Error422UnprocessableEntity("a resource is at most 32 characters")
		}
	}
	if b.Name.Sent {
		if err := checkImageName(b.Name.Value); err != nil {
			return nil, err
		}
	}
	if b.Description.Sent {
		if err := checkImageDescription(b.Description.Value); err != nil {
			return nil, err
		}
	}
	// The registry is asked before the transaction opens, so its row lock
	// is never held across a network call. The values checked are the
	// request's, and the transaction writes exactly those, even if the
	// stored ones changed in between. The stock image is left to the
	// transaction, which refuses its reference with its own message, and
	// its name is a label, not a tag.
	if b.Reference.Sent || b.Name.Sent {
		cur, err := a.store.GetHarnessImage(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errNoSuchImage()
		} else if err != nil {
			return nil, a.internal(ctx, "read harness image", err)
		}
		name, ref := cur.Name, cur.Reference
		if b.Name.Sent {
			name = b.Name.Value
		}
		if b.Reference.Sent {
			ref = b.Reference.Value
		}
		if !cur.Builtin && (name != cur.Name || ref != cur.Reference) {
			if ref != cur.Reference {
				if err := a.checkReference(ref); err != nil {
					return nil, err
				}
			}
			if _, err := a.checkName(ctx, name, ref); err != nil {
				return nil, err
			}
			if ref != cur.Reference {
				if err := a.checkRegistry(ctx, ref); err != nil {
					return nil, err
				}
			}
		}
	}
	var row sqlc.HarnessImage
	err = a.store.inTx(ctx, func(tx harnessImageTx) error {
		old, err := tx.GetHarnessImageForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchImage()
		} else if err != nil {
			return a.internal(ctx, "read harness image", err)
		}
		next := sqlc.UpdateHarnessImageParams{ID: id, Name: old.Name, Description: old.Description, Reference: old.Reference, UpdatedBy: s.UserID}
		var changes []string
		if b.Name.Sent && b.Name.Value != old.Name {
			next.Name = b.Name.Value
			changes = append(changes, "name "+old.Name+" -> "+next.Name)
		}
		if b.Description.Sent && b.Description.Value != old.Description {
			next.Description = b.Description.Value
			changes = append(changes, "description changed")
		}
		if b.Reference.Sent && b.Reference.Value != old.Reference {
			if old.Builtin {
				return huma.Error422UnprocessableEntity("the stock image's reference is the one the deploy sets (HUDDLE_LAB_CLAUDE_IMAGE) and cannot be changed here")
			}
			if err := a.checkReference(b.Reference.Value); err != nil {
				return err
			}
			next.Reference = b.Reference.Value
			changes = append(changes, "reference "+old.Reference+" -> "+next.Reference)
		}
		next.Toolbox = old.Toolbox
		if b.Toolbox != nil && *b.Toolbox != old.Toolbox {
			if old.Builtin {
				return huma.Error422UnprocessableEntity("the stock image carries its own harness and cannot be a toolbox")
			}
			next.Toolbox = *b.Toolbox
			changes = append(changes, fmt.Sprintf("toolbox %t -> %t", old.Toolbox, next.Toolbox))
		}
		// The resources, merged with what the row has, are checked whole: a
		// request is no more than the limit it ends up beside.
		nextRes := imageResources(old)
		for _, f := range []struct {
			name string
			in   Omittable[string]
			dst  *string
		}{{"memory limit", b.MemoryLimit, &nextRes.MemoryLimit}, {"memory request", b.MemoryRequest, &nextRes.MemoryRequest}, {"cpu limit", b.CPULimit, &nextRes.CPULimit}} {
			if !f.in.Sent {
				continue
			}
			v := ""
			if !f.in.Null {
				v = strings.TrimSpace(f.in.Value)
			}
			if v != *f.dst {
				changes = append(changes, resourceChange(f.name, *f.dst, v))
				*f.dst = v
			}
		}
		if nextRes != imageResources(old) {
			if err := checkImageResources(nextRes); err != nil {
				return err
			}
		}
		next.MemoryLimit, next.MemoryRequest, next.CpuLimit = textOrNull(nextRes.MemoryLimit), textOrNull(nextRes.MemoryRequest), textOrNull(nextRes.CPULimit)
		if len(changes) == 0 {
			row = old
			return nil
		}
		row, err = tx.UpdateHarnessImage(ctx, next)
		if isUniqueViolation(err) {
			return huma.Error409Conflict("the catalog already has an image named " + next.Name)
		} else if err != nil {
			return a.internal(ctx, "update harness image", err)
		}
		return a.auditCatalog(ctx, tx, s.UserID, "patch", row, strings.Join(changes, "; "))
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("harness image patched", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("image", uuidString(row.ID)), zap.String("by", s.UserID))
	out := &HarnessImageOutput{}
	out.Body.Image = a.imageAnswer(row, a.cachedLatest(row.Name))
	return out, nil
}

// UpdateToLatest is POST /api/v1/admin/images/{imageID}/update-to-latest:
// it resolves the image's name (a tag reference) now and sets the reference
// to the digest it names, audited like any other change (reference A -> B).
// Nothing else moves an image to a newer build: no environment follows a tag
// by itself. The stock image follows the deploy and takes no update.
func (a *HarnessImageAPI) UpdateToLatest(ctx context.Context, in *HarnessImageIDInput) (*HarnessImageOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errImageCaller()
	}
	id, err := parseImageID(in.ImageID)
	if err != nil {
		return nil, err
	}
	cur, err := a.store.GetHarnessImage(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchImage()
	} else if err != nil {
		return nil, a.internal(ctx, "read harness image", err)
	}
	if cur.Builtin {
		return nil, huma.Error422UnprocessableEntity("the stock image follows the deploy and has nothing to update")
	}
	if a.prefix == "" {
		return nil, huma.Error503ServiceUnavailable("catalog images are off on this server (HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX is not set)")
	}
	if err := checkTagName(a.prefix, cur.Name); err != nil {
		return nil, huma.Error422UnprocessableEntity("this image's name is not a tag reference, so there is no tag to update from (" + err.Error() + "); rename it to a tag such as " + a.prefix + "ops:main first")
	}
	// The registry is asked before the transaction opens, as for a patch.
	digest, err := a.resolveTag(ctx, cur.Name)
	if err != nil {
		return nil, err
	}
	next := digestReference(cur.Name, digest)
	if err := a.checkReference(next); err != nil {
		return nil, err
	}
	var row sqlc.HarnessImage
	err = a.store.inTx(ctx, func(tx harnessImageTx) error {
		old, err := tx.GetHarnessImageForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchImage()
		} else if err != nil {
			return a.internal(ctx, "read harness image", err)
		}
		if old.Name != cur.Name {
			return huma.Error409Conflict("the image was renamed while its tag was being resolved; try again")
		}
		if old.Reference == next {
			row = old
			return nil
		}
		row, err = tx.UpdateHarnessImage(ctx, sqlc.UpdateHarnessImageParams{ID: id, Name: old.Name, Description: old.Description, Reference: next,
			MemoryLimit: old.MemoryLimit, MemoryRequest: old.MemoryRequest, CpuLimit: old.CpuLimit, UpdatedBy: s.UserID})
		if err != nil {
			return a.internal(ctx, "update harness image", err)
		}
		return a.auditCatalog(ctx, tx, s.UserID, "patch", row, "reference "+old.Reference+" -> "+next)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("harness image updated to latest", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("image", uuidString(row.ID)), zap.String("reference", row.Reference), zap.String("by", s.UserID))
	out := &HarnessImageOutput{}
	out.Body.Image = a.imageAnswer(row, a.cachedLatest(row.Name))
	return out, nil
}

// Delete is DELETE /api/v1/admin/images/{imageID}. 409 for the stock image
// and for an image any project allows: each project's managers remove it
// first, so no project loses an image, or its default, without its
// managers' choice.
func (a *HarnessImageAPI) Delete(ctx context.Context, in *HarnessImageIDInput) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errImageCaller()
	}
	id, err := parseImageID(in.ImageID)
	if err != nil {
		return nil, err
	}
	var row sqlc.HarnessImage
	err = a.store.inTx(ctx, func(tx harnessImageTx) error {
		row, err = tx.GetHarnessImageForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchImage()
		} else if err != nil {
			return a.internal(ctx, "read harness image", err)
		}
		if row.Builtin {
			return huma.Error409Conflict("the stock image cannot be deleted")
		}
		n, err := tx.CountHarnessImageProjects(ctx, id)
		if err != nil {
			return a.internal(ctx, "count harness image projects", err)
		}
		if n > 0 {
			return errImageInUse(n)
		}
		deleted, err := tx.DeleteHarnessImage(ctx, id)
		if isForeignKeyViolation(err) {
			// A project allowed it between the count and the delete.
			return errImageInUse(1)
		} else if err != nil {
			return a.internal(ctx, "delete harness image", err)
		}
		if deleted == 0 {
			return errNoSuchImage()
		}
		return a.auditCatalog(ctx, tx, s.UserID, "delete", row, "reference "+row.Reference)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("harness image deleted", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("image", uuidString(row.ID)), zap.String("by", s.UserID))
	return nil, nil
}

func errImageInUse(n int64) error {
	return huma.Error409Conflict(fmt.Sprintf("%d %s this image; it can be deleted once no project does",
		n, plural(int(n), "project allows", "projects allow")))
}

// AuditEvents is GET /api/v1/admin/images/audit-events.
func (a *HarnessImageAPI) AuditEvents(ctx context.Context, _ *struct{}) (*ListInstanceAuditEventsOutput, error) {
	rows, err := a.store.ListInstanceAuditEvents(ctx, sqlc.ListInstanceAuditEventsParams{Kind: "image", RowLimit: maxImageAuditEvents})
	if err != nil {
		return nil, a.internal(ctx, "list image audit events", err)
	}
	out := &ListInstanceAuditEventsOutput{}
	out.Body.Events = make([]InstanceAuditEvent, 0, len(rows))
	for _, r := range rows {
		out.Body.Events = append(out.Body.Events, InstanceAuditEvent{ID: uuidString(r.ID), Actor: r.Actor, Kind: r.Kind,
			Action: r.Action, Subject: r.Subject, Detail: r.Detail, At: r.At.Time})
	}
	return out, nil
}

// auditCatalog writes a catalog change's row in tx.
func (a *HarnessImageAPI) auditCatalog(ctx context.Context, tx harnessImageTx, actor, action string, r sqlc.HarnessImage, detail string) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if len(detail) > 1000 {
		detail = detail[:1000]
	}
	if err := tx.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: actor, Kind: "image",
		Action: action, Subject: imageSubject(r.Name, r.ID), Detail: detail}); err != nil {
		return a.internal(ctx, "write instance audit event", err)
	}
	return nil
}

// ListProject is GET /api/v1/projects/{projectID}/images.
func (a *HarnessImageAPI) ListProject(ctx context.Context, in *ProjectImagesInput) (*ListProjectImagesOutput, error) {
	id, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.ListProjectImages(ctx, id)
	if err != nil {
		return nil, a.internal(ctx, "list project images", err)
	}
	out := &ListProjectImagesOutput{}
	out.Body.Images = make([]ProjectImage, 0, len(rows))
	for _, r := range rows {
		img := a.projectImageAnswer(r)
		if img.Default {
			out.Body.DefaultImageID = img.ID
		}
		out.Body.Images = append(out.Body.Images, img)
	}
	return out, nil
}

// Catalog is GET /api/v1/projects/{projectID}/images/catalog: the whole
// catalog, each image marked allowed or not, for the managers who choose.
func (a *HarnessImageAPI) Catalog(ctx context.Context, in *ProjectImagesInput) (*ListProjectCatalogOutput, error) {
	id, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	allowed, err := a.store.ListProjectImages(ctx, id)
	if err != nil {
		return nil, a.internal(ctx, "list project images", err)
	}
	have := make(map[pgtype.UUID]bool, len(allowed))
	for _, r := range allowed {
		have[r.ID] = true
	}
	rows, err := a.store.ListHarnessImages(ctx)
	if err != nil {
		return nil, a.internal(ctx, "list harness images", err)
	}
	out := &ListProjectCatalogOutput{}
	out.Body.Images = make([]ProjectCatalogImage, 0, len(rows))
	for _, r := range rows {
		out.Body.Images = append(out.Body.Images, ProjectCatalogImage{ID: uuidString(r.ID), Name: r.Name, Description: r.Description,
			Reference: a.reference(r.Builtin, r.Reference), Builtin: r.Builtin, Allowed: have[r.ID]})
	}
	return out, nil
}

// Allow is POST /api/v1/projects/{projectID}/images: the project may run a
// catalog image from its next new session. It is not the default
// until set.
func (a *HarnessImageAPI) Allow(ctx context.Context, in *AllowProjectImageInput) (*ProjectImageOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errImageCaller()
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	image, err := parseImageID(in.Body.ImageID)
	if err != nil {
		return nil, err
	}
	var answer ProjectImage
	err = a.store.inTx(ctx, func(tx harnessImageTx) error {
		if err := a.lockProject(ctx, tx, project); err != nil {
			return err
		}
		img, err := tx.GetHarnessImage(ctx, image)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchImage()
		} else if err != nil {
			return a.internal(ctx, "read harness image", err)
		}
		pi, err := tx.InsertProjectImage(ctx, sqlc.InsertProjectImageParams{ProjectID: project, ImageID: image, CreatedBy: s.UserID})
		if errors.Is(err, pgx.ErrNoRows) {
			return huma.Error409Conflict("the project already allows " + img.Name)
		} else if isForeignKeyViolation(err) {
			// The Admin deleted it after the read.
			return errNoSuchImage()
		} else if err != nil {
			return a.internal(ctx, "store project image", err)
		}
		answer = a.projectImageAnswer(sqlc.ListProjectImagesRow{ID: img.ID, Name: img.Name, Description: img.Description,
			Reference: img.Reference, Builtin: img.Builtin, IsDefault: pi.IsDefault, AllowedBy: pi.CreatedBy, AllowedAt: pi.CreatedAt})
		return a.auditProject(ctx, tx, project, s.UserID, "enable", img.Name, img.ID)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project image allowed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("image", answer.ID), zap.String("by", s.UserID))
	out := &ProjectImageOutput{}
	out.Body.Image = answer
	return out, nil
}

// Remove is DELETE /api/v1/projects/{projectID}/images/{imageID}. 409 for
// the default: set another first. A running session keeps its image.
func (a *HarnessImageAPI) Remove(ctx context.Context, in *ProjectImageInput) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errImageCaller()
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	image, err := parseImageID(in.ImageID)
	if err != nil {
		return nil, err
	}
	err = a.store.inTx(ctx, func(tx harnessImageTx) error {
		if err := a.lockProject(ctx, tx, project); err != nil {
			return err
		}
		cur, err := a.allowed(ctx, tx, project, image)
		if err != nil {
			return err
		}
		if cur.IsDefault {
			return huma.Error409Conflict(cur.Name + " is the project's default image; make another image the default first")
		}
		if _, err := tx.DeleteProjectImage(ctx, sqlc.DeleteProjectImageParams{ProjectID: project, ImageID: image}); errors.Is(err, pgx.ErrNoRows) {
			return errImageNotAllowed()
		} else if err != nil {
			return a.internal(ctx, "delete project image", err)
		}
		return a.auditProject(ctx, tx, project, s.UserID, "disable", cur.Name, cur.ID)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project image removed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("image", uuidString(image)), zap.String("by", s.UserID))
	return nil, nil
}

// SetDefault is PUT /api/v1/projects/{projectID}/images/default. The image
// must be one the project allows. Setting the current default changes
// nothing and writes no audit row.
func (a *HarnessImageAPI) SetDefault(ctx context.Context, in *SetProjectDefaultImageInput) (*ProjectImageOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errImageCaller()
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	image, err := parseImageID(in.Body.ImageID)
	if err != nil {
		return nil, err
	}
	var cur sqlc.ListProjectImagesRow
	err = a.store.inTx(ctx, func(tx harnessImageTx) error {
		if err := a.lockProject(ctx, tx, project); err != nil {
			return err
		}
		if cur, err = a.allowed(ctx, tx, project, image); err != nil {
			return err
		}
		if cur.IsDefault {
			return nil
		}
		if err := tx.ClearProjectDefaultImage(ctx, project); err != nil {
			return a.internal(ctx, "clear project default image", err)
		}
		n, err := tx.SetProjectDefaultImage(ctx, sqlc.SetProjectDefaultImageParams{ProjectID: project, ImageID: image})
		if err != nil {
			return a.internal(ctx, "set project default image", err)
		}
		if n != 1 {
			return errImageNotAllowed()
		}
		cur.IsDefault = true
		return a.auditProject(ctx, tx, project, s.UserID, "default", cur.Name, cur.ID)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("project default image set", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("image", uuidString(image)), zap.String("by", s.UserID))
	out := &ProjectImageOutput{}
	out.Body.Image = a.projectImageAnswer(cur)
	return out, nil
}

func errImageNotAllowed() error {
	return huma.Error404NotFound("the project does not allow that image")
}

// ErrImageNotAllowed is LaunchImage's error for an image the project does
// not allow, or a project with no default.
var ErrImageNotAllowed = errors.New("the project does not allow that harness image")

// LaunchedImage is the image a launch runs.
type LaunchedImage struct {
	// ID is the catalog image's id.
	ID string
	// Name is its catalog name, for a notice.
	Name string
	// Reference is what runtime.Spec.Image gets.
	Reference string
	// Builtin is true for the stock image.
	Builtin bool
}

// LaunchImage is the image a new session of project runs (IMM-2483):
// imageID when the project allows it, or the project's default when
// imageID is empty. ErrImageNotAllowed for an image the project does not
// allow (removed since, or never allowed) or, with no imageID, a project
// with no default.
func (a *HarnessImageAPI) LaunchImage(ctx context.Context, project pgtype.UUID, imageID string) (LaunchedImage, error) {
	rows, err := a.store.ListProjectImages(ctx, project)
	if err != nil {
		return LaunchedImage{}, err
	}
	for _, r := range rows {
		if (imageID == "" && r.IsDefault) || (imageID != "" && uuidString(r.ID) == imageID) {
			return LaunchedImage{ID: uuidString(r.ID), Name: r.Name, Reference: a.reference(r.Builtin, r.Reference), Builtin: r.Builtin}, nil
		}
	}
	return LaunchedImage{}, ErrImageNotAllowed
}

// StockReference is the stock image's current reference, the deploy's
// HUDDLE_LAB_CLAUDE_IMAGE.
func (a *HarnessImageAPI) StockReference() string { return a.stock }

// InCatalog reports whether imageID is still an image of the catalog
// (IMM-2483): a session on a catalog image the global Admin deleted
// is not resumed.
func (a *HarnessImageAPI) InCatalog(ctx context.Context, imageID string) (bool, error) {
	rows, err := a.store.ListHarnessImages(ctx)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if uuidString(r.ID) == imageID {
			return true, nil
		}
	}
	return false, nil
}

// ImageResources is the pod resources a launch of imageID gets (IMM-2619):
// the catalog row's overrides as they are now, so an edit applies from each
// session's next launch, a resume included. An id the catalog no longer
// holds, and an empty id, give none: the driver's defaults. imageID empty is
// a session from before images, which runs the stock image.
func (a *HarnessImageAPI) ImageResources(ctx context.Context, imageID string) (runtime.Resources, error) {
	if imageID == "" {
		imageID = StockImageID
	}
	rows, err := a.store.ListHarnessImages(ctx)
	if err != nil {
		return runtime.Resources{}, err
	}
	for _, r := range rows {
		if uuidString(r.ID) == imageID {
			return imageResources(r), nil
		}
	}
	return runtime.Resources{}, nil
}

// project is in's project, 404 when there is none.
func (a *HarnessImageAPI) project(ctx context.Context, s string) (pgtype.UUID, error) {
	id, err := parseProjectID(s)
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

// lockProject locks the project's row in tx, 404 when there is none.
func (a *HarnessImageAPI) lockProject(ctx context.Context, tx harnessImageTx, project pgtype.UUID) error {
	if _, err := tx.LockProjectForImages(ctx, project); errors.Is(err, pgx.ErrNoRows) {
		return errNoSuchProject()
	} else if err != nil {
		return a.internal(ctx, "lock project", err)
	}
	return nil
}

// allowed is the project's row for image, read under the project's lock,
// or 404 when the project does not allow it.
func (a *HarnessImageAPI) allowed(ctx context.Context, tx harnessImageTx, project, image pgtype.UUID) (sqlc.ListProjectImagesRow, error) {
	rows, err := tx.ListProjectImages(ctx, project)
	if err != nil {
		return sqlc.ListProjectImagesRow{}, a.internal(ctx, "list project images", err)
	}
	for _, r := range rows {
		if r.ID == image {
			return r, nil
		}
	}
	return sqlc.ListProjectImagesRow{}, errImageNotAllowed()
}

// auditProject writes a project image change's row in tx.
func (a *HarnessImageAPI) auditProject(ctx context.Context, tx harnessImageTx, project pgtype.UUID, actor, action, name string, image pgtype.UUID) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := tx.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: project, Actor: actor,
		Kind: "image", Action: action, Subject: imageSubject(name, image)}); err != nil {
		return a.internal(ctx, "write project audit event", err)
	}
	return nil
}

// internal logs err and returns a generic 500.
func (a *HarnessImageAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the harness image store failed; try again")
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
