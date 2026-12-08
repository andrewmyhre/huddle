package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The harness image catalog and project image routes (IMM-2482) over an
// in-memory store, through a router with the permissions cmd/huddle-go
// registers them with (cmd/huddle-go/harnessimages_test.go pins them). The
// SQL is tested in harnessimages_db_test.go and db/harness_images_test.go,
// where HUDDLE_TEST_DATABASE_URL is set (CI); the real role graph in
// harnessimages_roles_test.go.

var (
	imagesRead    = Permission{Resource: HarnessImages, Verb: Read}
	imagesCreate  = Permission{Resource: HarnessImages, Verb: Create}
	imagesPatch   = Permission{Resource: HarnessImages, Verb: Patch}
	imagesDelete  = Permission{Resource: HarnessImages, Verb: Delete}
	projImgRead   = Permission{Resource: ProjectImages, Verb: Read}
	projImgCreate = Permission{Resource: ProjectImages, Verb: Create}
	projImgPatch  = Permission{Resource: ProjectImages, Verb: Patch}
	projImgDelete = Permission{Resource: ProjectImages, Verb: Delete}
)

// tag is a catalog image's full tag reference under the test prefix, what
// the name column holds.
func tag(repo string) string { return testImagePrefix + repo + ":main" }

// fullBody is a create request for the full tag reference name, split into
// its registry, name and tag (a name that is not a tag goes as it is).
func fullBody(name, ref string) map[string]any {
	body := map[string]any{"name": name, "reference": ref}
	if m := splitImageNameRE.FindStringSubmatch(name); m != nil {
		body["registry"], body["name"], body["tag"] = m[1], m[2], m[3]
	}
	return body
}

// testRegistry is the test prefix's registry host.
const testRegistry = "192.168.77.10:30500"

// parts is an image's registry, name and tag as a request sends them: repo
// under the test prefix at tag main, plus the extra fields.
func parts(repo string, extra map[string]any) map[string]any {
	m := map[string]any{"name": "huddle-go-harness-" + repo, "tag": "main"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

// splitImageName is what migration 000113 generates from an image's name
// column: its registry, repository and tag.
var splitImageNameRE = regexp.MustCompile(`^([^/]+)/([^:]+):([^:/]+)$`)

func withParts(h sqlc.HarnessImage) sqlc.HarnessImage {
	h.Registry, h.Repository, h.Tag = "", h.Name, ""
	if m := splitImageNameRE.FindStringSubmatch(h.Name); m != nil && !h.Builtin {
		h.Registry, h.Repository, h.Tag = m[1], m[2], m[3]
	}
	return h
}

const (
	testImagePrefix = "192.168.77.10:30500/huddle-go-harness-"
	testStockImage  = "192.168.77.10:30500/huddle-go-harness-claude:abc123"
	testDigest      = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testDigest2     = "@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

// memImageStore is harnessImageStore in memory. A transaction works on a
// copy that replaces the state only when fn returns nil, as a rollback
// would leave it. It enforces the schema's unique name, one default per
// project and the RESTRICT foreign key, as Postgres would.
type memImageStore struct {
	mu       sync.Mutex
	projects map[pgtype.UUID]sqlc.Project
	state    memImageState
	// failAudit makes both audit inserts fail.
	failAudit bool
}

type memImageState struct {
	images  []sqlc.HarnessImage
	allowed []sqlc.ProjectImage
	audit   []sqlc.InstanceAuditEvent
	paudit  []sqlc.ProjectAuditEvent
}

func (s memImageState) clone() memImageState {
	return memImageState{
		images:  append([]sqlc.HarnessImage(nil), s.images...),
		allowed: append([]sqlc.ProjectImage(nil), s.allowed...),
		audit:   append([]sqlc.InstanceAuditEvent(nil), s.audit...),
		paudit:  append([]sqlc.ProjectAuditEvent(nil), s.paudit...),
	}
}

func (m *memImageStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.projects[id]
	if !ok {
		return p, pgx.ErrNoRows
	}
	return p, nil
}

func (s *memImageState) listImages() []sqlc.HarnessImage {
	out := append([]sqlc.HarnessImage(nil), s.images...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Builtin != out[j].Builtin {
			return out[i].Builtin
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (s *memImageState) listProject(project pgtype.UUID) []sqlc.ListProjectImagesRow {
	var out []sqlc.ListProjectImagesRow
	for _, a := range s.allowed {
		if a.ProjectID != project {
			continue
		}
		for _, h := range s.images {
			if h.ID == a.ImageID {
				out = append(out, sqlc.ListProjectImagesRow{ID: h.ID, Name: h.Name, Description: h.Description, Reference: h.Reference,
					Builtin: h.Builtin, IsDefault: a.IsDefault, AllowedBy: a.CreatedBy, AllowedAt: a.CreatedAt})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (m *memImageStore) ListHarnessImages(context.Context) ([]sqlc.HarnessImage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.listImages(), nil
}

func (m *memImageStore) ListInstanceAuditEvents(_ context.Context, arg sqlc.ListInstanceAuditEventsParams) ([]sqlc.InstanceAuditEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.InstanceAuditEvent
	for i := len(m.state.audit) - 1; i >= 0 && len(out) < int(arg.RowLimit); i-- {
		if m.state.audit[i].Kind == arg.Kind {
			out = append(out, m.state.audit[i])
		}
	}
	return out, nil
}

func (m *memImageStore) ListProjectImages(_ context.Context, project pgtype.UUID) ([]sqlc.ListProjectImagesRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.listProject(project), nil
}

func (m *memImageStore) inTx(_ context.Context, fn func(harnessImageTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memImageTx{m: m, s: m.state.clone()}
	if err := fn(tx); err != nil {
		return err
	}
	m.state = tx.s
	return nil
}

type memImageTx struct {
	m *memImageStore
	s memImageState
}

func pgErr(code, constraint string) error {
	return &pgconn.PgError{Code: code, ConstraintName: constraint}
}

func (s *memImageStore) GetHarnessImage(ctx context.Context, id pgtype.UUID) (sqlc.HarnessImage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return (&memImageTx{s: s.state}).GetHarnessImage(ctx, id)
}

func (t *memImageTx) GetHarnessImage(_ context.Context, id pgtype.UUID) (sqlc.HarnessImage, error) {
	for _, h := range t.s.images {
		if h.ID == id {
			return h, nil
		}
	}
	return sqlc.HarnessImage{}, pgx.ErrNoRows
}

func (t *memImageTx) GetHarnessImageForUpdate(ctx context.Context, id pgtype.UUID) (sqlc.HarnessImage, error) {
	return t.GetHarnessImage(ctx, id)
}

func (t *memImageTx) InsertHarnessImage(_ context.Context, arg sqlc.InsertHarnessImageParams) (sqlc.HarnessImage, error) {
	for _, h := range t.s.images {
		if h.Name == arg.Name {
			return sqlc.HarnessImage{}, pgx.ErrNoRows
		}
	}
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	h := sqlc.HarnessImage{ID: arg.ID, Name: arg.Name, Description: arg.Description, Reference: arg.Reference,
		CreatedBy: arg.CreatedBy, UpdatedBy: arg.CreatedBy, CreatedAt: now, UpdatedAt: now,
		MemoryLimit: arg.MemoryLimit, MemoryRequest: arg.MemoryRequest, CpuLimit: arg.CpuLimit}
	h = withParts(h)
	t.s.images = append(t.s.images, h)
	return h, nil
}

func (t *memImageTx) UpdateHarnessImage(_ context.Context, arg sqlc.UpdateHarnessImageParams) (sqlc.HarnessImage, error) {
	for _, h := range t.s.images {
		if h.Name == arg.Name && h.ID != arg.ID {
			return sqlc.HarnessImage{}, pgErr("23505", "harness_images_name_unique")
		}
	}
	for i, h := range t.s.images {
		if h.ID == arg.ID {
			h.Name, h.Description, h.Reference, h.UpdatedBy = arg.Name, arg.Description, arg.Reference, arg.UpdatedBy
			h.MemoryLimit, h.MemoryRequest, h.CpuLimit = arg.MemoryLimit, arg.MemoryRequest, arg.CpuLimit
			h.UpdatedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
			h = withParts(h)
			t.s.images[i] = h
			return h, nil
		}
	}
	return sqlc.HarnessImage{}, pgx.ErrNoRows
}

func (t *memImageTx) CountHarnessImageProjects(_ context.Context, image pgtype.UUID) (int64, error) {
	var n int64
	for _, a := range t.s.allowed {
		if a.ImageID == image {
			n++
		}
	}
	return n, nil
}

func (t *memImageTx) DeleteHarnessImage(ctx context.Context, id pgtype.UUID) (int64, error) {
	if n, _ := t.CountHarnessImageProjects(ctx, id); n > 0 {
		return 0, pgErr("23503", "project_images_image_fkey")
	}
	for i, h := range t.s.images {
		if h.ID == id && !h.Builtin {
			t.s.images = append(t.s.images[:i:i], t.s.images[i+1:]...)
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memImageTx) CarryOverHarnessImageType(_ context.Context, arg sqlc.CarryOverHarnessImageTypeParams) (int64, error) {
	for i, h := range t.s.images {
		if h.ID == arg.ID && h.ImageType.Valid && !h.Builtin {
			t.s.images[i].Reference, t.s.images[i].ImageType, t.s.images[i].UpdatedBy = arg.Reference, pgtype.Text{}, "system"
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memImageTx) InsertInstanceAuditEvent(_ context.Context, arg sqlc.InsertInstanceAuditEventParams) error {
	if t.m.failAudit {
		return errors.New("audit write failed")
	}
	t.s.audit = append(t.s.audit, sqlc.InstanceAuditEvent{ID: arg.ID, Actor: arg.Actor, Kind: arg.Kind, Action: arg.Action,
		Subject: arg.Subject, Detail: arg.Detail, At: pgtype.Timestamptz{Time: time.Now(), Valid: true}})
	return nil
}

func (t *memImageTx) LockProjectForImages(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	if _, ok := t.m.projects[id]; !ok {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	return id, nil
}

func (t *memImageTx) ListProjectImages(_ context.Context, project pgtype.UUID) ([]sqlc.ListProjectImagesRow, error) {
	return t.s.listProject(project), nil
}

func (t *memImageTx) InsertProjectImage(_ context.Context, arg sqlc.InsertProjectImageParams) (sqlc.ProjectImage, error) {
	found := false
	for _, h := range t.s.images {
		found = found || h.ID == arg.ImageID
	}
	if !found {
		return sqlc.ProjectImage{}, pgErr("23503", "project_images_image_fkey")
	}
	for _, a := range t.s.allowed {
		if a.ProjectID == arg.ProjectID && a.ImageID == arg.ImageID {
			return sqlc.ProjectImage{}, pgx.ErrNoRows
		}
	}
	r := sqlc.ProjectImage{ProjectID: arg.ProjectID, ImageID: arg.ImageID, CreatedBy: arg.CreatedBy, CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}}
	t.s.allowed = append(t.s.allowed, r)
	return r, nil
}

func (t *memImageTx) DeleteProjectImage(_ context.Context, arg sqlc.DeleteProjectImageParams) (sqlc.ProjectImage, error) {
	for i, a := range t.s.allowed {
		if a.ProjectID == arg.ProjectID && a.ImageID == arg.ImageID && !a.IsDefault {
			t.s.allowed = append(t.s.allowed[:i:i], t.s.allowed[i+1:]...)
			return a, nil
		}
	}
	return sqlc.ProjectImage{}, pgx.ErrNoRows
}

func (t *memImageTx) ClearProjectDefaultImage(_ context.Context, project pgtype.UUID) error {
	for i, a := range t.s.allowed {
		if a.ProjectID == project {
			t.s.allowed[i].IsDefault = false
		}
	}
	return nil
}

func (t *memImageTx) SetProjectDefaultImage(_ context.Context, arg sqlc.SetProjectDefaultImageParams) (int64, error) {
	for _, a := range t.s.allowed {
		if a.ProjectID == arg.ProjectID && a.IsDefault {
			return 0, pgErr("23505", "project_images_one_default")
		}
	}
	for i, a := range t.s.allowed {
		if a.ProjectID == arg.ProjectID && a.ImageID == arg.ImageID {
			t.s.allowed[i].IsDefault = true
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memImageTx) InsertProjectAuditEvent(_ context.Context, arg sqlc.InsertProjectAuditEventParams) error {
	if t.m.failAudit {
		return errors.New("audit write failed")
	}
	t.s.paudit = append(t.s.paudit, sqlc.ProjectAuditEvent{ID: arg.ID, ProjectID: arg.ProjectID, Actor: arg.Actor, Kind: arg.Kind,
		Action: arg.Action, Subject: arg.Subject, At: pgtype.Timestamptz{Time: time.Now(), Valid: true}})
	return nil
}

type imageRig struct {
	store   *memImageStore
	api     *HarnessImageAPI
	authz   *domainGrants
	h       http.Handler
	project string
	other   string
	// registry answers the catalog's registry check; every reference
	// exists until a test says otherwise.
	registry *fakeRegistry
}

// registerImageRoutes registers the image routes on r with the permissions
// cmd/huddle-go uses.
func registerImageRoutes(t *testing.T, r *Router, a *HarnessImageAPI) {
	t.Helper()
	for _, err := range []error{
		Register(r, op(http.MethodGet, AdminImagesPath, imagesRead), a.List),
		Register(r, Operation{Method: http.MethodPost, Path: AdminImagesPath, Permission: imagesCreate, DefaultStatus: http.StatusCreated}, a.Create),
		Register(r, op(http.MethodPatch, AdminImagePath, imagesPatch), a.Patch),
		Register(r, op(http.MethodPost, AdminImageUpdateToLatestPath, imagesPatch), a.UpdateToLatest),
		Register(r, op(http.MethodDelete, AdminImagePath, imagesDelete), a.Delete),
		Register(r, op(http.MethodGet, AdminImageAuditEventsPath, imagesRead), a.AuditEvents),
		Register(r, op(http.MethodGet, ProjectImagesPath, InProject(projImgRead)), a.ListProject),
		Register(r, op(http.MethodGet, ProjectImagesCatalogPath, InProject(projImgCreate)), a.Catalog),
		Register(r, Operation{Method: http.MethodPost, Path: ProjectImagesPath, Permission: InProject(projImgCreate), DefaultStatus: http.StatusCreated}, a.Allow),
		Register(r, op(http.MethodDelete, ProjectImagePath, InProject(projImgDelete)), a.Remove),
		Register(r, op(http.MethodPut, ProjectImageDefaultPath, InProject(projImgPatch)), a.SetDefault),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// newImageRig is the API over a store holding the stock image, allowed as
// the default in two projects of one organization, as migration 000012
// leaves them.
func newImageRig(t *testing.T, prefix string) *imageRig {
	t.Helper()
	rig := &imageRig{store: &memImageStore{projects: map[pgtype.UUID]sqlc.Project{}}, authz: &domainGrants{}, registry: &fakeRegistry{}}
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	var stock pgtype.UUID
	if err := stock.Scan(StockImageID); err != nil {
		t.Fatal(err)
	}
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	rig.store.state.images = []sqlc.HarnessImage{withParts(sqlc.HarnessImage{ID: stock, Name: "stock", Builtin: true, CreatedBy: "system", UpdatedBy: "system", CreatedAt: now, UpdatedAt: now})}
	for _, p := range []*string{&rig.project, &rig.other} {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		rig.store.projects[id] = sqlc.Project{ID: id, OrganizationID: org}
		rig.store.state.allowed = append(rig.store.state.allowed, sqlc.ProjectImage{ProjectID: id, ImageID: stock, IsDefault: true, CreatedBy: "system", CreatedAt: now})
		*p = uuidString(id)
	}
	rig.api = NewHarnessImageAPI(nil, testStockImage, prefix, "", zap.NewNop()).WithRegistryChecker(rig.registry)
	rig.api.store = rig.store
	rig.grantAll()
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(zap.NewNop())
	registerImageRoutes(t, r, rig.api)
	rig.h = mustBuild(t, r, zap.NewNop())
	return rig
}

// grantAll grants the catalog globally, the project permissions in the
// rig's project and reading in the other.
func (rig *imageRig) grantAll() {
	g := grantsIn(rig.project, projImgRead, projImgCreate, projImgPatch, projImgDelete)
	g[rig.other+"|ProjectImages|Read"] = true
	for k, v := range grantsIn("global", imagesRead, imagesCreate, imagesPatch, imagesDelete) {
		g[k] = v
	}
	rig.authz.set(g)
}

func (rig *imageRig) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return serveJSON(rig.h, method, path, body, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	})
}

func serveJSON(h http.Handler, method, path, body string, auth func(*http.Request)) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	auth(req)
	h.ServeHTTP(rec, req)
	return rec
}

func projectImagesPath(project string) string {
	return strings.Replace(ProjectImagesPath, "{"+ProjectIDParam+"}", project, 1)
}

func jsonBody(m map[string]any) string {
	b, _ := json.Marshal(m)
	return string(b)
}

// create adds a catalog image through the API and is its id.
func (rig *imageRig) create(t *testing.T, name, ref string) string {
	t.Helper()
	rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(fullBody(name, ref)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s = %d: %s", name, rec.Code, rec.Body)
	}
	var out struct {
		Image HarnessImage `json:"image"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Image.ID
}

func (rig *imageRig) projectImages(t *testing.T, project string) (ids []string, def string) {
	t.Helper()
	rec := rig.do(t, http.MethodGet, projectImagesPath(project), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list project images = %d: %s", rec.Code, rec.Body)
	}
	var out ListProjectImagesOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	for _, i := range out.Body.Images {
		ids = append(ids, i.ID)
		if i.Default != (i.ID == out.Body.DefaultImageID) {
			t.Errorf("image %s default %v, default_image_id %s", i.ID, i.Default, out.Body.DefaultImageID)
		}
	}
	return ids, out.Body.DefaultImageID
}

// TestHarnessImageCatalog: the stock image is listed with the deploy's
// reference, a digest under the prefix is added, and every other reference
// is refused with 422 before anything is stored; a duplicate name is 409;
// with no prefix set, adding is 503. Each write is audited.
func TestHarnessImageCatalog(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	rec := rig.do(t, http.MethodGet, AdminImagesPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var list ListHarnessImagesOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &list.Body); err != nil {
		t.Fatal(err)
	}
	if len(list.Body.Images) != 1 || list.Body.Images[0].ID != StockImageID || !list.Body.Images[0].Builtin || list.Body.Images[0].Reference != testStockImage {
		t.Fatalf("catalog = %+v, want the stock image with reference %s", list.Body.Images, testStockImage)
	}
	if st := list.Body.Images[0]; st.Name != "stock" || st.Registry != "" || st.Tag != "" {
		t.Errorf("the stock image = %+v, want its label as its name and no registry or tag", st)
	}
	if list.Body.DefaultRegistry != testRegistry || list.Body.NamePrefix != "huddle-go-harness-" {
		t.Errorf("default registry %q, name prefix %q, want %s and huddle-go-harness-", list.Body.DefaultRegistry, list.Body.NamePrefix, testRegistry)
	}

	// No registry: the prefix's. The answer gives the three parts.
	rec = rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("go", map[string]any{"reference": testImagePrefix + "go" + testDigest})))
	var made HarnessImageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &made.Body); rec.Code != http.StatusCreated || err != nil {
		t.Fatalf("create with no registry = %d: %s", rec.Code, rec.Body)
	}
	if m := made.Body.Image; m.Registry != testRegistry || m.Name != "huddle-go-harness-go" || m.Tag != "main" {
		t.Errorf("created %+v, want the prefix's registry, the name and the tag", m)
	}
	if rec := rig.do(t, http.MethodDelete, strings.Replace(AdminImagePath, "{imageID}", made.Body.Image.ID, 1), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete go = %d: %s", rec.Code, rec.Body)
	}
	rig.store.state.audit = nil
	good := testImagePrefix + "python" + testDigest
	id := rig.create(t, tag("python"), good)
	for name, ref := range map[string]string{
		"a tag":                     testImagePrefix + "python:latest",
		"a tag and a digest":        testImagePrefix + "python:1" + testDigest,
		"another registry":          "docker.io/library/python" + testDigest,
		"the prefix's parent":       "192.168.77.10:30500/huddle-go-other" + testDigest,
		"a path below the prefix":   testImagePrefix + "a/b" + testDigest,
		"a short digest":            testImagePrefix + "python" + testDigest[:len(testDigest)-1],
		"an upper case digest":      testImagePrefix + "python@sha256:" + strings.ToUpper(testDigest[8:]),
		"no name after the prefix":  testImagePrefix + testDigest,
		"an upper case name":        testImagePrefix + "Python" + testDigest,
		"a digest of another algo":  testImagePrefix + "python@sha512:" + testDigest[8:],
		"the stock image's own tag": testStockImage,
	} {
		rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("python", map[string]any{"reference": ref})))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s (%q) = %d, want 422: %s", name, ref, rec.Code, rec.Body)
		}
	}
	if rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("python", map[string]any{"reference": testImagePrefix + "python" + testDigest2}))); rec.Code != http.StatusConflict {
		t.Errorf("a duplicate name = %d, want 409", rec.Code)
	}
	for name, n := range map[string]string{"empty": "", "padded": " python2", "control": "py\tthon", "long": strings.Repeat("n", 65)} {
		if rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(map[string]any{"name": n, "tag": "main", "reference": testImagePrefix + "n" + testDigest})); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("name %s = %d, want 422", name, rec.Code)
		}
	}
	if got := len(rig.store.state.images); got != 2 {
		t.Errorf("%d catalog rows, want the stock image and python", got)
	}
	if a := rig.store.state.audit; len(a) != 1 || a[0].Action != "create" || a[0].Kind != "image" || a[0].Actor != testSub ||
		a[0].Subject != tag("python")+" ("+id+")" || a[0].Detail != "registry "+testRegistry+", name huddle-go-harness-python, tag main; reference "+good {
		t.Errorf("audit = %+v, want one create of python", a)
	}

	off := newImageRig(t, "")
	if rec := off.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("python", map[string]any{"reference": good}))); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("create with no prefix = %d, want 503", rec.Code)
	}
}

// TestHarnessImagePatchAndDelete: a patch changes what it names and audits
// each change; the stock image's reference cannot be set; the stock image
// and an image a project allows cannot be deleted; a free one can.
func TestHarnessImagePatchAndDelete(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	id := rig.create(t, tag("python"), testImagePrefix+"python"+testDigest)
	path := strings.Replace(AdminImagePath, "{imageID}", id, 1)
	stockPath := strings.Replace(AdminImagePath, "{imageID}", StockImageID, 1)

	rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"reference": testImagePrefix + "python" + testDigest2, "description": "py"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("patch = %d: %s", rec.Code, rec.Body)
	}
	last := rig.store.state.audit[len(rig.store.state.audit)-1]
	if last.Action != "patch" || !strings.Contains(last.Detail, "reference "+testImagePrefix+"python"+testDigest+" -> "+testImagePrefix+"python"+testDigest2) ||
		!strings.Contains(last.Detail, "description changed") {
		t.Errorf("patch audit = %+v", last)
	}
	n := len(rig.store.state.audit)
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"description": "py"})); rec.Code != http.StatusOK || len(rig.store.state.audit) != n {
		t.Errorf("a no-op patch = %d with %d audit rows, want 200 and still %d", rec.Code, len(rig.store.state.audit), n)
	}
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"reference": testImagePrefix + "python:2"})); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("patching to a tag = %d, want 422", rec.Code)
	}
	rig.create(t, tag("other"), testImagePrefix+"other"+testDigest)
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(parts("other", map[string]any{"reference": testImagePrefix + "other" + testDigest2}))); rec.Code != http.StatusConflict {
		t.Errorf("renaming onto the stock image's name = %d, want 409", rec.Code)
	}
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"name": " padded"})); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("patching to a padded name = %d, want 422", rec.Code)
	}
	if rec := rig.do(t, http.MethodPatch, path, `{"name": null}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a null name = %d, want 422", rec.Code)
	}
	if rec := rig.do(t, http.MethodPatch, stockPath, jsonBody(map[string]any{"reference": testImagePrefix + "python" + testDigest})); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("setting the stock image's reference = %d, want 422", rec.Code)
	}
	if rec := rig.do(t, http.MethodPatch, stockPath, jsonBody(map[string]any{"description": "the stock one"})); rec.Code != http.StatusOK {
		t.Errorf("describing the stock image = %d, want 200", rec.Code)
	}
	if rec := rig.do(t, http.MethodPatch, strings.Replace(AdminImagePath, "{imageID}", "7f000000-0000-4000-8000-000000000000", 1), jsonBody(map[string]any{"description": "x"})); rec.Code != http.StatusNotFound {
		t.Errorf("patching no such image = %d, want 404", rec.Code)
	}

	if rec := rig.do(t, http.MethodDelete, stockPath, ""); rec.Code != http.StatusConflict {
		t.Errorf("deleting the stock image = %d, want 409", rec.Code)
	}
	if rec := rig.do(t, http.MethodPost, projectImagesPath(rig.project), jsonBody(map[string]any{"image_id": id})); rec.Code != http.StatusCreated {
		t.Fatalf("allow = %d: %s", rec.Code, rec.Body)
	}
	// Allowed in both projects: the count, not the foreign key's fallback
	// (which knows of one), answers.
	rig.authz.set(grantsIn(rig.other, projImgCreate))
	if rec := rig.do(t, http.MethodPost, projectImagesPath(rig.other), jsonBody(map[string]any{"image_id": id})); rec.Code != http.StatusCreated {
		t.Fatalf("allow in the other project = %d: %s", rec.Code, rec.Body)
	}
	rig.grantAll()
	rec = rig.do(t, http.MethodDelete, path, "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "2 projects allow") {
		t.Errorf("deleting an image two projects allow = %d %s, want 409 naming 2 projects", rec.Code, rec.Body)
	}
	rig.store.state.allowed = rig.store.state.allowed[:len(rig.store.state.allowed)-1]
	if rec := rig.do(t, http.MethodDelete, projectImagesPath(rig.project)+"/"+id, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("remove = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Errorf("deleting a free image = %d, want 204: %s", rec.Code, rec.Body)
	}
	last = rig.store.state.audit[len(rig.store.state.audit)-1]
	if last.Action != "delete" || last.Subject != tag("python")+" ("+id+")" {
		t.Errorf("delete audit = %+v", last)
	}
	if rec := rig.do(t, http.MethodDelete, path, ""); rec.Code != http.StatusNotFound {
		t.Errorf("deleting it again = %d, want 404", rec.Code)
	}
	// The stock image with no project allowing it is still refused, by its
	// own guard rather than the in-use one.
	saved := rig.store.state.allowed
	rig.store.state.allowed = nil
	if rec := rig.do(t, http.MethodDelete, stockPath, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "stock image cannot") {
		t.Errorf("deleting the unused stock image = %d %s, want 409", rec.Code, rec.Body)
	}
	rig.store.state.allowed = saved

	// The audit list, newest first.
	rec = rig.do(t, http.MethodGet, AdminImageAuditEventsPath, "")
	var events ListInstanceAuditEventsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &events.Body); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("audit = %d %v", rec.Code, err)
	}
	var actions []string
	for _, e := range events.Body.Events {
		actions = append(actions, e.Action)
	}
	if got := strings.Join(actions, ","); got != "delete,patch,create,patch,create" {
		t.Errorf("audit actions = %s, want delete,patch,create,patch,create", got)
	}
}

// TestProjectImages: a project starts with the stock image as its
// default; a manager allows another, makes it the default, cannot remove
// it while it is the default, and can remove the stock image once it is
// not. Each change is audited in the project; the other project is
// untouched.
func TestProjectImages(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	id := rig.create(t, tag("python"), testImagePrefix+"python"+testDigest)
	path := projectImagesPath(rig.project)

	if ids, def := rig.projectImages(t, rig.project); len(ids) != 1 || def != StockImageID {
		t.Fatalf("a new project's images = %v default %s, want the stock image", ids, def)
	}
	rec := rig.do(t, http.MethodGet, path+"/catalog", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"allowed":true`) || !strings.Contains(rec.Body.String(), `"allowed":false`) {
		t.Errorf("catalog = %d %s, want the stock image allowed and python not", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodPost, path, jsonBody(map[string]any{"image_id": id})); rec.Code != http.StatusCreated {
		t.Fatalf("allow = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodPost, path, jsonBody(map[string]any{"image_id": id})); rec.Code != http.StatusConflict {
		t.Errorf("allow again = %d, want 409", rec.Code)
	}
	if rec := rig.do(t, http.MethodPost, path, jsonBody(map[string]any{"image_id": "7f000000-0000-4000-8000-000000000000"})); rec.Code != http.StatusNotFound {
		t.Errorf("allow no such image = %d, want 404", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, path+"/"+StockImageID, ""); rec.Code != http.StatusConflict {
		t.Errorf("removing the default = %d, want 409", rec.Code)
	}
	rec = rig.do(t, http.MethodPut, path+"/default", jsonBody(map[string]any{"image_id": id}))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"default":true`) {
		t.Fatalf("set default = %d: %s", rec.Code, rec.Body)
	}
	if ids, def := rig.projectImages(t, rig.project); len(ids) != 2 || def != id || ids[0] != id {
		t.Errorf("after set default: %v default %s, want python first and default", ids, def)
	}
	n := len(rig.store.state.paudit)
	if rec := rig.do(t, http.MethodPut, path+"/default", jsonBody(map[string]any{"image_id": id})); rec.Code != http.StatusOK || len(rig.store.state.paudit) != n {
		t.Errorf("setting the default again = %d with %d audit rows, want 200 and still %d", rec.Code, len(rig.store.state.paudit), n)
	}
	if rec := rig.do(t, http.MethodDelete, path+"/"+id, ""); rec.Code != http.StatusConflict {
		t.Errorf("removing the new default = %d, want 409", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, path+"/"+StockImageID, ""); rec.Code != http.StatusNoContent {
		t.Errorf("removing the stock image once not the default = %d, want 204: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodDelete, path+"/"+StockImageID, ""); rec.Code != http.StatusNotFound {
		t.Errorf("removing it again = %d, want 404", rec.Code)
	}
	if rec := rig.do(t, http.MethodPut, path+"/default", jsonBody(map[string]any{"image_id": StockImageID})); rec.Code != http.StatusNotFound {
		t.Errorf("defaulting to an image the project does not allow = %d, want 404", rec.Code)
	}
	if ids, def := rig.projectImages(t, rig.project); len(ids) != 1 || def != id {
		t.Errorf("after removing the stock image: %v default %s, want only python", ids, def)
	}
	var got []string
	for _, a := range rig.store.state.paudit {
		if a.ProjectID != mustUUID(t, rig.project) || a.Kind != "image" || a.Actor != testSub {
			t.Errorf("audit row %+v", a)
		}
		got = append(got, a.Action+" "+a.Subject)
	}
	want := []string{"enable " + tag("python") + " (" + id + ")", "default " + tag("python") + " (" + id + ")", "disable stock (" + StockImageID + ")"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("project audit = %v, want %v", got, want)
	}
	if ids, def := rig.projectImages(t, rig.other); len(ids) != 1 || def != StockImageID {
		t.Errorf("the other project = %v default %s, want untouched", ids, def)
	}
	if rec := rig.do(t, http.MethodGet, projectImagesPath("7f000000-0000-4000-8000-000000000000"), ""); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("no such project = %d", rec.Code)
	}
}

// TestImageWritesRollBackWithTheirAudit: a failed audit write fails the
// change and stores nothing.
func TestImageWritesRollBackWithTheirAudit(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	id := rig.create(t, tag("python"), testImagePrefix+"python"+testDigest)
	rig.store.failAudit = true
	before := rig.store.state.clone()
	for _, r := range []struct{ method, path, body string }{
		{http.MethodPost, AdminImagesPath, jsonBody(parts("go", map[string]any{"reference": testImagePrefix + "go" + testDigest}))},
		{http.MethodPatch, strings.Replace(AdminImagePath, "{imageID}", id, 1), jsonBody(parts("py", map[string]any{"reference": testImagePrefix + "py" + testDigest}))},
		{http.MethodDelete, strings.Replace(AdminImagePath, "{imageID}", id, 1), ""},
		{http.MethodPost, projectImagesPath(rig.project), jsonBody(map[string]any{"image_id": id})},
	} {
		if rec := rig.do(t, r.method, r.path, r.body); rec.Code != http.StatusInternalServerError {
			t.Errorf("%s %s with the audit failing = %d, want 500", r.method, r.path, rec.Code)
		}
	}
	if len(rig.store.state.images) != len(before.images) || rig.store.state.images[1].Name != tag("python") || len(rig.store.state.allowed) != len(before.allowed) {
		t.Errorf("state changed with the audit failing: %+v", rig.store.state)
	}
}

// TestLaunchImage: no choice is the project's default; a choice the
// project allows is that image; one it does not, or a project with no
// default, is ErrImageNotAllowed. The stock image resolves to the deploy's
// reference.
func TestLaunchImage(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	id := rig.create(t, tag("python"), testImagePrefix+"python"+testDigest)
	ctx := context.Background()
	project := mustUUID(t, rig.project)
	got, err := rig.api.LaunchImage(ctx, project, "")
	if err != nil || got.ID != StockImageID || got.Reference != testStockImage || !got.Builtin {
		t.Errorf("default = %+v, %v; want the stock image at %s", got, err, testStockImage)
	}
	if _, err := rig.api.LaunchImage(ctx, project, id); !errors.Is(err, ErrImageNotAllowed) {
		t.Errorf("an image the project does not allow: %v, want ErrImageNotAllowed", err)
	}
	if rec := rig.do(t, http.MethodPost, projectImagesPath(rig.project), jsonBody(map[string]any{"image_id": id})); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body)
	}
	if got, err := rig.api.LaunchImage(ctx, project, id); err != nil || got.ID != id || got.Reference != testImagePrefix+"python"+testDigest || got.Name != tag("python") {
		t.Errorf("a chosen image = %+v, %v", got, err)
	}
	if got, err := rig.api.LaunchImage(ctx, project, ""); err != nil || got.ID != StockImageID {
		t.Errorf("default after allowing another = %+v, %v; want still the stock image", got, err)
	}
	var none pgtype.UUID
	if err := none.Scan("7f000000-0000-4000-8000-000000000000"); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.LaunchImage(ctx, none, ""); !errors.Is(err, ErrImageNotAllowed) {
		t.Errorf("a project with no images: %v, want ErrImageNotAllowed", err)
	}
}

// resourcesOf reads an image back through the list route.
func (rig *imageRig) imageByID(t *testing.T, id string) HarnessImage {
	t.Helper()
	rec := rig.do(t, http.MethodGet, AdminImagesPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var out ListHarnessImagesOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	for _, i := range out.Body.Images {
		if i.ID == id {
			return i
		}
	}
	t.Fatalf("image %s not listed", id)
	return HarnessImage{}
}

// TestHarnessImageResources pins IMM-2619's API: an image may carry its own
// memory limit, memory request and cpu limit; none is the default; nonsense,
// zero, a value over the ceiling and a request over the limit are 422 and
// store nothing; a patch merges with the row, null or an empty string clears
// a field, and every change is audited.
func TestHarnessImageResources(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	ref := testImagePrefix + "coding" + testDigest

	// An image with none keeps every default.
	plain := rig.create(t, tag("plain"), testImagePrefix+"plain"+testDigest)
	if got := rig.imageByID(t, plain); got.MemoryLimit != "" || got.MemoryRequest != "" || got.CPULimit != "" {
		t.Errorf("an image with no resources reads %+v, want all empty (the defaults)", got)
	}
	ctx := context.Background()
	if got, err := rig.api.ImageResources(ctx, plain); err != nil || !got.IsZero() {
		t.Errorf("ImageResources of a plain image = %+v, %v; want none", got, err)
	}

	// Create with resources.
	rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("coding", map[string]any{"reference": ref, "memory_limit": "4Gi", "cpu_limit": "3"})))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with resources = %d: %s", rec.Code, rec.Body)
	}
	var created struct {
		Image HarnessImage `json:"image"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Image.ID
	if i := created.Image; i.MemoryLimit != "4Gi" || i.CPULimit != "3" || i.MemoryRequest != "" {
		t.Errorf("created image = %+v", i)
	}
	if got, err := rig.api.ImageResources(ctx, id); err != nil || got != (runtime.Resources{MemoryLimit: "4Gi", CPULimit: "3"}) {
		t.Errorf("ImageResources = %+v, %v", got, err)
	}
	if got, err := rig.api.ImageResources(ctx, "7f000000-0000-4000-8000-000000000000"); err != nil || !got.IsZero() {
		t.Errorf("ImageResources of a deleted image = %+v, %v; want none", got, err)
	}
	if got, err := rig.api.ImageResources(ctx, ""); err != nil || !got.IsZero() {
		t.Errorf("ImageResources of no image (the stock one) = %+v, %v; want none", got, err)
	}

	// Refusals on create, each leaving the catalog as it was.
	n := len(rig.store.state.images)
	for name, body := range map[string]map[string]any{
		"not a quantity":                 {"memory_limit": "lots"},
		"memory over ceiling":            {"memory_limit": "9Gi"},
		"cpu over ceiling":               {"cpu_limit": "5"},
		"zero":                           {"memory_limit": "0"},
		"negative":                       {"cpu_limit": "-1"},
		"request over limit":             {"memory_limit": "1Gi", "memory_request": "2Gi"},
		"request over the default limit": {"memory_request": "5Gi"},
		"request over ceiling":           {"memory_limit": "8Gi", "memory_request": "9Gi"},
	} {
		body["name"], body["tag"], body["reference"] = "huddle-go-harness-bad", "main", ref
		if rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(body)); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("create with %s = %d, want 422: %s", name, rec.Code, rec.Body)
		}
	}
	if len(rig.store.state.images) != n {
		t.Errorf("refused creates stored %d images", len(rig.store.state.images)-n)
	}
	// The ceiling itself is fine.
	if rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("max", map[string]any{"reference": testImagePrefix + "max" + testDigest, "memory_limit": "8Gi", "memory_request": "8Gi", "cpu_limit": "4"}))); rec.Code != http.StatusCreated {
		t.Errorf("create at the ceiling = %d: %s", rec.Code, rec.Body)
	}

	// Patch: merged with the row, audited.
	path := strings.Replace(AdminImagePath, "{imageID}", id, 1)
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"memory_request": "1Gi"})); rec.Code != http.StatusOK {
		t.Fatalf("patch request = %d: %s", rec.Code, rec.Body)
	}
	got := rig.imageByID(t, id)
	if got.MemoryLimit != "4Gi" || got.MemoryRequest != "1Gi" || got.CPULimit != "3" {
		t.Errorf("after patching the request: %+v (the limit and cpu must survive)", got)
	}
	last := rig.store.state.audit[len(rig.store.state.audit)-1]
	if last.Action != "patch" || !strings.Contains(last.Detail, "memory request default -> 1Gi") {
		t.Errorf("patch audit = %+v", last)
	}
	// A request over the merged limit is refused, even though each field alone is fine.
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"memory_limit": "512Mi"})); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("lowering the limit under the stored request = %d, want 422", rec.Code)
	}
	if got := rig.imageByID(t, id); got.MemoryLimit != "4Gi" {
		t.Errorf("a refused patch changed the limit to %q", got.MemoryLimit)
	}
	// An empty string and null return a field to the default.
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"memory_request": ""})); rec.Code != http.StatusOK {
		t.Fatalf("clear with empty = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodPatch, path, `{"cpu_limit": null}`); rec.Code != http.StatusOK {
		t.Fatalf("clear with null = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.imageByID(t, id); got.MemoryRequest != "" || got.CPULimit != "" || got.MemoryLimit != "4Gi" {
		t.Errorf("after clearing: %+v", got)
	}
	// Setting what is already stored is a no-op, not an audit row.
	n2 := len(rig.store.state.audit)
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"memory_limit": "4Gi"})); rec.Code != http.StatusOK || len(rig.store.state.audit) != n2 {
		t.Errorf("an unchanged resource = %d with %d audit rows, want 200 and %d", rec.Code, len(rig.store.state.audit), n2)
	}
	// Patch refusals.
	for name, body := range map[string]string{
		"not a quantity": `{"memory_limit": "lots"}`,
		"over ceiling":   `{"cpu_limit": "4001m"}`,
	} {
		if rec := rig.do(t, http.MethodPatch, path, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("patch %s = %d, want 422", name, rec.Code)
		}
	}
	// The stock image may carry resources too.
	stockPath := strings.Replace(AdminImagePath, "{imageID}", StockImageID, 1)
	if rec := rig.do(t, http.MethodPatch, stockPath, jsonBody(map[string]any{"memory_limit": "3Gi"})); rec.Code != http.StatusOK {
		t.Errorf("resources on the stock image = %d: %s", rec.Code, rec.Body)
	}
	if got, err := rig.api.ImageResources(ctx, ""); err != nil || got.MemoryLimit != "3Gi" {
		t.Errorf("a session with no image runs the stock image's resources: %+v, %v", got, err)
	}
}

// TestHarnessImageResourcesNeedImageRights: setting resources takes the
// same rights as managing the image (HarnessImages: Create and Patch).
func TestHarnessImageResourcesNeedImageRights(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	id := rig.create(t, tag("coding"), testImagePrefix+"coding"+testDigest)
	path := strings.Replace(AdminImagePath, "{imageID}", id, 1)
	// A project manager manages a project's images, not the catalog.
	rig.authz.set(grantsIn(rig.project, projImgRead, projImgCreate, projImgPatch, projImgDelete))
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"memory_limit": "4Gi"})); rec.Code != http.StatusForbidden {
		t.Errorf("patch resources without HarnessImages: Patch = %d, want 403", rec.Code)
	}
	if rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("x", map[string]any{"reference": testImagePrefix + "x" + testDigest, "memory_limit": "4Gi"}))); rec.Code != http.StatusForbidden {
		t.Errorf("create with resources without HarnessImages: Create = %d, want 403", rec.Code)
	}
	if got := rig.imageByID2(t, id); got != "" {
		t.Errorf("a refused patch stored memory_limit %q", got)
	}
}

// imageByID2 reads an image's stored memory limit straight from the store.
func (rig *imageRig) imageByID2(t *testing.T, id string) string {
	t.Helper()
	for _, h := range rig.store.state.images {
		if uuidString(h.ID) == id {
			return h.MemoryLimit.String
		}
	}
	t.Fatalf("image %s not stored", id)
	return ""
}

// TestHarnessImageRegistryCheck (IMM-2924): an add or a reference change
// asks the registry first. Found saves; not found, and a registry that
// answers for another digest, are 422 naming the reference; a registry that
// cannot be asked is 503 saying the check could not run. Nothing is saved
// and nothing audited on a refusal, and an update that leaves the
// reference alone never asks.
func TestHarnessImageRegistryCheck(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	ref := testImagePrefix + "python" + testDigest
	post := func(name, ref string) *httptest.ResponseRecorder {
		return rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(fullBody(name, ref)))
	}
	refused := func(rec *httptest.ResponseRecorder, code int, words ...string) {
		t.Helper()
		if rec.Code != code {
			t.Fatalf("status = %d, want %d: %s", rec.Code, code, rec.Body)
		}
		for _, w := range words {
			if !strings.Contains(rec.Body.String(), w) {
				t.Errorf("body %s lacks %q", rec.Body, w)
			}
		}
	}

	rig.registry.set(ref, ErrManifestNotFound)
	refused(post(tag("python"), ref), http.StatusUnprocessableEntity, ref)
	rig.registry.set(ref, fmt.Errorf("%w: it answered with sha256:ff", ErrManifestNotFound))
	refused(post(tag("python"), ref), http.StatusUnprocessableEntity, ref)
	rig.registry.set(ref, errors.New("dial tcp: connection refused"))
	refused(post(tag("python"), ref), http.StatusServiceUnavailable, "could not check", ref, "nothing was saved")
	if n, a := len(rig.store.state.images), len(rig.store.state.audit); n != 1 || a != 0 {
		t.Fatalf("after three refusals: %d catalog rows and %d audit rows, want the stock image only and none", n, a)
	}

	rig.registry.set(ref, nil)
	id := rig.create(t, tag("python"), ref)
	if got := rig.registry.asked(); got[len(got)-1] != ref {
		t.Errorf("the registry was asked %v, want the created reference last", got)
	}

	// A malformed reference is refused by shape before the registry is asked.
	before := len(rig.registry.asked())
	if rec := post("tagged", testImagePrefix+"python:latest"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a tag = %d, want 422", rec.Code)
	}
	if got := len(rig.registry.asked()); got != before {
		t.Errorf("a malformed reference asked the registry (%d -> %d questions)", before, got)
	}

	path := strings.Replace(AdminImagePath, "{imageID}", id, 1)
	patch := func(body map[string]any) *httptest.ResponseRecorder {
		return rig.do(t, http.MethodPatch, path, jsonBody(body))
	}
	before = len(rig.registry.asked())
	for _, body := range []map[string]any{{"tag": "3"}, {"description": "d"}, {"reference": ref}} {
		if rec := patch(body); rec.Code != http.StatusOK {
			t.Fatalf("patch %v = %d: %s", body, rec.Code, rec.Body)
		}
	}
	if got := len(rig.registry.asked()); got != before {
		t.Errorf("a patch that leaves the reference alone asked the registry (%d -> %d questions)", before, got)
	}

	next := testImagePrefix + "python" + testDigest2
	rig.registry.set(next, ErrManifestNotFound)
	refused(patch(map[string]any{"reference": next}), http.StatusUnprocessableEntity, next)
	rig.registry.set(next, errors.New("timeout"))
	refused(patch(map[string]any{"reference": next, "tag": "main"}), http.StatusServiceUnavailable, "could not check", next)
	for _, img := range rig.store.state.images {
		if uuidString(img.ID) == id && (img.Reference != ref || img.Name != testImagePrefix+"python:3") {
			t.Errorf("a refused patch left %q at %q, want python:3 at %q", img.Name, img.Reference, ref)
		}
	}
	rig.registry.set(next, nil)
	if rec := patch(map[string]any{"reference": next}); rec.Code != http.StatusOK {
		t.Fatalf("patch to a reference that exists = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.registry.asked(); got[len(got)-1] != next {
		t.Errorf("the registry was asked %v, want the new reference last", got)
	}
}

// testDigestOf is the registry's form (no @) of a test digest suffix.
func testDigestOf(d string) string { return strings.TrimPrefix(d, "@") }

// updateToLatest posts to the update-to-latest route.
func (rig *imageRig) updateToLatest(t *testing.T, id string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.do(t, http.MethodPost, strings.Replace(AdminImageUpdateToLatestPath, "{imageID}", id, 1), "")
}

// TestHarnessImageNameIsATag (IMM-3109): a name must be a well-formed tag
// reference under the prefix whose tag exists, or the create is a 422 that
// stores nothing; a registry that cannot be asked is 503. With no reference
// the image starts at the tag's current digest; a given one must be in the
// tag's repository.
func TestHarnessImageNameIsATag(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	ref := testImagePrefix + "ops" + testDigest
	const repo = "huddle-go-harness-ops"
	for name, n := range map[string]map[string]any{
		"a name not under the prefix":  {"name": "ops", "tag": "main"},
		"no tag":                       {"name": repo},
		"another registry":             {"registry": "docker.io", "name": repo, "tag": "main"},
		"a registry with a path":       {"registry": testRegistry + "/x", "name": repo, "tag": "main"},
		"a path below":                 {"name": "huddle-go-harness-a/b", "tag": "main"},
		"an upper case name":           {"name": "huddle-go-harness-Ops", "tag": "main"},
		"an empty tag":                 {"name": repo, "tag": ""},
		"a tag with a slash":           {"name": repo, "tag": "a/b"},
		"a tag from a dot":             {"name": repo, "tag": ".x"},
		"a digest, not a tag":          {"name": repo, "tag": testDigest[1:]},
		"registry/name:tag over 64":    {"name": repo, "tag": strings.Repeat("t", 30)},
		"the full reference as a name": {"name": tag("ops"), "tag": "main"},
	} {
		n["reference"] = ref
		if rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(n)); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s (%v) = %d, want 422: %s", name, n, rec.Code, rec.Body)
		}
	}
	// A tag the registry does not have.
	rig.registry.setTag(tag("gone"), "", fmt.Errorf("%w", ErrManifestNotFound))
	rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("gone", nil)))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "no tag "+tag("gone")) {
		t.Errorf("a tag that does not exist = %d: %s, want 422 naming it", rec.Code, rec.Body)
	}
	// A registry that cannot be asked.
	rig.registry.setTag(tag("down"), "", errors.New("connection refused"))
	if rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("down", nil))); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("an unreachable registry = %d, want 503", rec.Code)
	}
	// A reference in another repository than the tag.
	if rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("ops", map[string]any{"reference": testImagePrefix + "coding" + testDigest}))); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "repository") {
		t.Errorf("a reference in another repository = %d: %s, want 422", rec.Code, rec.Body)
	}
	// A tag as the reference is still never accepted.
	if rec := rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("ops", map[string]any{"reference": testImagePrefix + "ops:main"}))); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a tag as the reference = %d, want 422", rec.Code)
	}
	if n := len(rig.store.state.images); n != 1 || len(rig.store.state.audit) != 0 {
		t.Fatalf("%d rows and %d audit events after the refusals, want the stock image only", n, len(rig.store.state.audit))
	}

	// No reference: the tag's current digest.
	rig.registry.setTag(tag("ops"), testDigestOf(testDigest2), nil)
	rec = rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("ops", nil)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with no reference = %d: %s", rec.Code, rec.Body)
	}
	var out HarnessImageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if want := testImagePrefix + "ops" + testDigest2; out.Body.Image.Reference != want || out.Body.Image.UpdateAvailable {
		t.Errorf("created %+v, want reference %s and no update", out.Body.Image, want)
	}
	// A given reference is kept, though the tag is elsewhere.
	rec = rig.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("ops2", map[string]any{"reference": testImagePrefix + "ops2" + testDigest2})))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with a reference = %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil || out.Body.Image.Reference != testImagePrefix+"ops2"+testDigest2 {
		t.Errorf("created %+v (%v), want the given reference", out.Body.Image, err)
	}
	// With no prefix set, adding stays 503.
	off := newImageRig(t, "")
	if rec := off.do(t, http.MethodPost, AdminImagesPath, jsonBody(parts("ops", nil))); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("create with no prefix = %d, want 503", rec.Code)
	}
}

// TestHarnessImagePatchName (IMM-3109): a rename is held to the create rules,
// the stock image's name stays a free label, and a patch that leaves the
// name alone never asks about the tag.
func TestHarnessImagePatchName(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	id := rig.create(t, tag("ops"), testImagePrefix+"ops"+testDigest)
	path := strings.Replace(AdminImagePath, "{imageID}", id, 1)
	asked := rig.registry.tagAsks()
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"description": "d"})); rec.Code != http.StatusOK || rig.registry.tagAsks() != asked {
		t.Errorf("a description patch = %d, asked %d tags more", rec.Code, rig.registry.tagAsks()-asked)
	}
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"name": "ops"})); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a rename to a bare word = %d, want 422", rec.Code)
	}
	rig.registry.setTag(tag("ops")+"x", "", fmt.Errorf("%w", ErrManifestNotFound))
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"tag": "mainx"})); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a rename to a missing tag = %d, want 422", rec.Code)
	}
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(map[string]any{"tag": "v2"})); rec.Code != http.StatusOK {
		t.Errorf("a rename to another tag of the repository = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(parts("coding", nil))); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a rename into another repository than the reference = %d, want 422", rec.Code)
	}
	if rec := rig.do(t, http.MethodPatch, path, jsonBody(parts("coding", map[string]any{"reference": testImagePrefix + "coding" + testDigest2}))); rec.Code != http.StatusOK {
		t.Errorf("a rename with a reference in the new repository = %d: %s", rec.Code, rec.Body)
	}
	// A legacy row whose name is no tag reference (000110 leaves untyped rows
	// so) keeps its name through a description or resources edit.
	legacy, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	rig.store.state.images = append(rig.store.state.images, withParts(sqlc.HarnessImage{ID: legacy, Name: "legacy-label", Reference: testImagePrefix + "legacy" + testDigest, CreatedBy: "system", UpdatedBy: "system", CreatedAt: now, UpdatedAt: now}))
	lpath := strings.Replace(AdminImagePath, "{imageID}", uuidString(legacy), 1)
	if rec := rig.do(t, http.MethodPatch, lpath, jsonBody(map[string]any{"description": "kept", "memory_limit": "1Gi"})); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"legacy-label"`) {
		t.Errorf("a description and resources patch of a legacy row = %d: %s", rec.Code, rec.Body)
	}
	stock := strings.Replace(AdminImagePath, "{imageID}", StockImageID, 1)
	if rec := rig.do(t, http.MethodPatch, stock, jsonBody(map[string]any{"name": "Stock harness"})); rec.Code != http.StatusOK {
		t.Errorf("renaming the stock image to a label = %d: %s", rec.Code, rec.Body)
	}
}

// TestHarnessImageUpdateAvailable (IMM-3109): the list says when the tag has
// moved on, resolves each tag once per TTL (a failure too), and never
// reports an update for the stock image or for a name that is not a tag.
func TestHarnessImageUpdateAvailable(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	clock := time.Now()
	rig.api.now = func() time.Time { return clock }
	id := rig.create(t, tag("ops"), testImagePrefix+"ops"+testDigest)
	legacy := mustUUID(t, id)
	legacy.Bytes[0] ^= 0xff
	rig.store.state.images = append(rig.store.state.images, withParts(sqlc.HarnessImage{ID: legacy, Name: "Legacy coding", Reference: testImagePrefix + "coding" + testDigest}))
	rig.api.latest = map[string]latestDigest{}
	asked0 := rig.registry.tagAsks()

	img := rig.imageByID(t, id)
	if img.UpdateAvailable || img.LatestReference != testImagePrefix+"ops"+testDigest {
		t.Errorf("a current image = %+v, want latest_reference its own and no update", img)
	}
	if s := rig.imageByID(t, StockImageID); s.LatestReference != "" || s.UpdateAvailable {
		t.Errorf("the stock image = %+v, want no latest", s)
	}
	if l := rig.imageByID(t, uuidString(legacy)); l.LatestReference != "" || l.UpdateAvailable {
		t.Errorf("a name that is not a tag = %+v, want no latest", l)
	}
	if n := rig.registry.tagAsks() - asked0; n != 1 {
		t.Errorf("%d tag lookups for three lists of one tag, want 1", n)
	}

	// The tag moves; the list keeps its cached answer until the TTL passes.
	rig.registry.setTag(tag("ops"), testDigestOf(testDigest2), nil)
	if img := rig.imageByID(t, id); img.UpdateAvailable {
		t.Errorf("inside the TTL the list says %+v, want the cached answer", img)
	}
	clock = clock.Add(latestTTL + time.Second)
	img = rig.imageByID(t, id)
	if !img.UpdateAvailable || img.LatestReference != testImagePrefix+"ops"+testDigest2 || img.Reference != testImagePrefix+"ops"+testDigest {
		t.Errorf("after the tag moved = %+v, want an update to %s with the reference unchanged", img, testDigest2)
	}

	// A registry that cannot be read: no latest, no update, asked once.
	rig.registry.setTag(tag("ops"), "", errors.New("connection refused"))
	clock = clock.Add(latestTTL + time.Second)
	before := rig.registry.tagAsks()
	for range 3 {
		if img := rig.imageByID(t, id); img.LatestReference != "" || img.UpdateAvailable {
			t.Errorf("with the registry down = %+v, want no latest and no update", img)
		}
	}
	if n := rig.registry.tagAsks() - before; n != 1 {
		t.Errorf("%d lookups while the registry is down, want 1 within the TTL", n)
	}
}

// TestHarnessImageUpdateToLatest (IMM-3109): the route resolves the tag now
// (past the cache), sets the reference to that digest and audits
// reference A -> B; a current image changes and audits nothing; the stock
// image, a name that is not a tag, a missing tag, an unreadable registry and
// an unknown id are refused; it needs HarnessImages: Patch.
func TestHarnessImageUpdateToLatest(t *testing.T) {
	t.Parallel()
	rig := newImageRig(t, testImagePrefix)
	old := testImagePrefix + "ops" + testDigest
	next := testImagePrefix + "ops" + testDigest2
	id := rig.create(t, tag("ops"), old)
	rig.imageByID(t, id) // fills the cache with the old digest
	rig.registry.setTag(tag("ops"), testDigestOf(testDigest2), nil)

	rec := rig.updateToLatest(t, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("update to latest = %d: %s", rec.Code, rec.Body)
	}
	var out HarnessImageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if out.Body.Image.Reference != next || out.Body.Image.UpdateAvailable || out.Body.Image.LatestReference != next {
		t.Errorf("answer %+v, want reference %s and no update", out.Body.Image, next)
	}
	if got := rig.imageByID(t, id); got.Reference != next || got.UpdateAvailable {
		t.Errorf("listed %+v, want the new reference", got)
	}
	last := rig.store.state.audit[len(rig.store.state.audit)-1]
	if last.Action != "patch" || last.Kind != "image" || last.Actor != testSub || last.Detail != "reference "+old+" -> "+next {
		t.Errorf("audit = %+v, want a patch %q", last, "reference "+old+" -> "+next)
	}
	n := len(rig.store.state.audit)
	if rec := rig.updateToLatest(t, id); rec.Code != http.StatusOK || len(rig.store.state.audit) != n {
		t.Errorf("a current image = %d with %d audit rows, want 200 and %d", rec.Code, len(rig.store.state.audit), n)
	}

	if rec := rig.updateToLatest(t, StockImageID); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("the stock image = %d, want 422", rec.Code)
	}
	legacy := mustUUID(t, id)
	legacy.Bytes[0] ^= 0xff
	rig.store.state.images = append(rig.store.state.images, withParts(sqlc.HarnessImage{ID: legacy, Name: "Legacy coding", Reference: testImagePrefix + "coding" + testDigest}))
	if rec := rig.updateToLatest(t, uuidString(legacy)); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "not a valid tag") {
		t.Errorf("a name that is not a tag = %d: %s, want 422", rec.Code, rec.Body)
	}
	rig.registry.setTag(tag("ops"), "", fmt.Errorf("%w", ErrManifestNotFound))
	if rec := rig.updateToLatest(t, id); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a tag that was deleted = %d, want 422", rec.Code)
	}
	rig.registry.setTag(tag("ops"), "", errors.New("timeout"))
	if rec := rig.updateToLatest(t, id); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("an unreadable registry = %d, want 503", rec.Code)
	}
	if got := rig.store.state.images[1].Reference; got != next {
		t.Errorf("the reference is %s after refused updates, want %s", got, next)
	}
	if rec := rig.updateToLatest(t, "00000000-0000-4000-8000-0000000000ff"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown image = %d, want 404", rec.Code)
	}
	rig.authz.set(grantsIn("global", imagesRead))
	if rec := rig.updateToLatest(t, id); rec.Code != http.StatusForbidden {
		t.Errorf("without HarnessImages: Patch = %d, want 403", rec.Code)
	}
}
