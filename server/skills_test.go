package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/skills"
)

// The skills API (IMM-2877) over an in-memory store. The SQL itself (the realm
// predicates, the cascade, the CHECKs) is skills.Store's and
// db/skills_test.go's, which run only where HUDDLE_TEST_DATABASE_URL is set.

type memSkillStore struct {
	mu       sync.Mutex
	projects map[pgtype.UUID]bool
	orgs     map[pgtype.UUID]bool
	rows     []sqlc.Skill
	bundles  map[pgtype.UUID][]byte
	audit    []string // "<table> <kind> <action> <subject> <actor>"
}

func inSkillRealm(s sqlc.Skill, r skills.Realm) bool {
	return s.ProjectID == r.ProjectID && s.OrganizationID == r.OrganizationID
}

func (m *memSkillStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	if !m.projects[id] {
		return sqlc.Project{}, pgx.ErrNoRows
	}
	return sqlc.Project{ID: id}, nil
}
func (m *memSkillStore) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	if !m.orgs[id] {
		return sqlc.Organization{}, pgx.ErrNoRows
	}
	return sqlc.Organization{ID: id}, nil
}
func (m *memSkillStore) List(_ context.Context, r skills.Realm) ([]sqlc.Skill, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.Skill
	for _, s := range m.rows {
		if inSkillRealm(s, r) {
			out = append(out, s)
		}
	}
	return out, nil
}
func (m *memSkillStore) Get(_ context.Context, r skills.Realm, id pgtype.UUID) (sqlc.Skill, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.rows {
		if s.ID == id && inSkillRealm(s, r) {
			return s, nil
		}
	}
	return sqlc.Skill{}, skills.ErrNotFound
}
func (m *memSkillStore) Bundle(_ context.Context, r skills.Realm, id pgtype.UUID) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.rows {
		if s.ID == id && inSkillRealm(s, r) {
			return m.bundles[id], nil
		}
	}
	return nil, skills.ErrNotFound
}

// memAudit records the audit rows the store's after-function writes.
type memAudit struct{ m *memSkillStore }

func (a memAudit) InsertProjectAuditEvent(_ context.Context, p sqlc.InsertProjectAuditEventParams) error {
	a.m.audit = append(a.m.audit, "project "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor+" "+uuidString(p.ProjectID))
	return nil
}
func (a memAudit) InsertOrganizationAuditEvent(_ context.Context, p sqlc.InsertOrganizationAuditEventParams) error {
	a.m.audit = append(a.m.audit, "organization "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor+" "+uuidString(p.OrganizationID))
	return nil
}
func (a memAudit) InsertInstanceAuditEvent(_ context.Context, p sqlc.InsertInstanceAuditEventParams) error {
	a.m.audit = append(a.m.audit, "instance "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor)
	return nil
}

func (m *memSkillStore) nameTaken(r skills.Realm, name string, except pgtype.UUID) bool {
	for _, s := range m.rows {
		if inSkillRealm(s, r) && s.Name == name && s.ID != except {
			return true
		}
	}
	return false
}

func (m *memSkillStore) CreateAudited(ctx context.Context, r skills.Realm, id pgtype.UUID, b *skills.Bundle, actor string, after skills.AuditFunc) (sqlc.Skill, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.nameTaken(r, b.Name, pgtype.UUID{}) {
		return sqlc.Skill{}, skills.ErrNameTaken
	}
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	s := sqlc.Skill{ID: id, ProjectID: r.ProjectID, OrganizationID: r.OrganizationID, Name: b.Name, Description: b.Description,
		FileCount: int32(b.FileCount), SizeBytes: b.Size, Sha256: b.SHA256[:], CreatedBy: actor, UpdatedBy: actor, CreatedAt: now, UpdatedAt: now}
	if err := after(ctx, memAudit{m}, s, sqlc.Skill{}); err != nil {
		return sqlc.Skill{}, err
	}
	m.rows = append(m.rows, s)
	m.bundles[id] = b.Zip
	return s, nil
}

func (m *memSkillStore) ReplaceAudited(ctx context.Context, r skills.Realm, id pgtype.UUID, b *skills.Bundle, actor string, allowRename bool, after skills.AuditFunc) (sqlc.Skill, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, s := range m.rows {
		if s.ID != id || !inSkillRealm(s, r) {
			continue
		}
		if !allowRename && s.Name != b.Name {
			return sqlc.Skill{}, skills.ErrNameChanged
		}
		if m.nameTaken(r, b.Name, id) {
			return sqlc.Skill{}, skills.ErrNameTaken
		}
		prev := s
		s.Name, s.Description, s.FileCount, s.SizeBytes, s.Sha256, s.UpdatedBy = b.Name, b.Description, int32(b.FileCount), b.Size, b.SHA256[:], actor
		if err := after(ctx, memAudit{m}, s, prev); err != nil {
			return sqlc.Skill{}, err
		}
		m.rows[i] = s
		m.bundles[id] = b.Zip
		return s, nil
	}
	return sqlc.Skill{}, skills.ErrNotFound
}

func (m *memSkillStore) DeleteAudited(ctx context.Context, r skills.Realm, id pgtype.UUID, after skills.AuditFunc) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, s := range m.rows {
		if s.ID == id && inSkillRealm(s, r) {
			if err := after(ctx, memAudit{m}, s, s); err != nil {
				return err
			}
			m.rows = append(m.rows[:i:i], m.rows[i+1:]...)
			delete(m.bundles, id)
			return nil
		}
	}
	return skills.ErrNotFound
}

type skillRig struct {
	t     *testing.T
	store *memSkillStore
	api   *SkillAPI
	authz *domainGrants
	h     http.Handler
	orgA  pgtype.UUID
	orgB  pgtype.UUID
	projA pgtype.UUID
	projB pgtype.UUID
}

var (
	projSkillPerm = func(v Verb) Permission { return InProject(Permission{Resource: ProjectSkills, Verb: v}) }
	orgSkillPerm  = func(v Verb) Permission { return InOrganization(Permission{Resource: OrganizationSkills, Verb: v}) }
	instSkillPerm = func(v Verb) Permission { return Permission{Resource: InstallSkills, Verb: v} }
)

func newSkillRig(t *testing.T) *skillRig {
	t.Helper()
	rig := &skillRig{t: t, authz: &domainGrants{}, store: &memSkillStore{projects: map[pgtype.UUID]bool{}, orgs: map[pgtype.UUID]bool{}, bundles: map[pgtype.UUID][]byte{}}}
	for _, p := range []*pgtype.UUID{&rig.orgA, &rig.orgB, &rig.projA, &rig.projB} {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		*p = id
	}
	rig.store.orgs[rig.orgA], rig.store.orgs[rig.orgB] = true, true
	rig.store.projects[rig.projA], rig.store.projects[rig.projB] = true, true
	log := zap.NewNop()
	rig.api = &SkillAPI{store: rig.store, log: log}
	rig.grantAll()
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	for _, err := range func() []error {
		var errs []error
		reg := func(id, method, path string, p Permission, status int, h any) {
			o := Operation{OperationID: id, Method: method, Path: path, Permission: p, DefaultStatus: status}
			switch f := h.(type) {
			case func(context.Context, *ProjectSkillsInput) (*ListSkillsOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *ProjectSkillInput) (*SkillOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *ProjectSkillInput) (*SkillBundleOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *ProjectSkillInput) (*struct{}, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *UploadProjectSkillInput) (*SkillOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *ReplaceProjectSkillInput) (*SkillOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *OrganizationSkillsInput) (*ListSkillsOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *OrganizationSkillInput) (*SkillOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *OrganizationSkillInput) (*SkillBundleOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *OrganizationSkillInput) (*struct{}, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *UploadOrganizationSkillInput) (*SkillOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *ReplaceOrganizationSkillInput) (*SkillOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *struct{}) (*ListSkillsOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *InstallSkillInput) (*SkillOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *InstallSkillInput) (*SkillBundleOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *InstallSkillInput) (*struct{}, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *UploadInstallSkillInput) (*SkillOutput, error):
				errs = append(errs, Register(r, o, f))
			case func(context.Context, *ReplaceInstallSkillInput) (*SkillOutput, error):
				errs = append(errs, Register(r, o, f))
			default:
				t.Fatalf("no registration for %s", id)
			}
		}
		a := rig.api
		reg("lp", http.MethodGet, ProjectSkillsPath, projSkillPerm(Read), 0, a.ListProject)
		reg("cp", http.MethodPost, ProjectSkillsPath, projSkillPerm(Create), http.StatusCreated, a.UploadProject)
		reg("gp", http.MethodGet, ProjectSkillPath, projSkillPerm(Read), 0, a.GetProject)
		reg("dlp", http.MethodGet, ProjectSkillBundlePath, projSkillPerm(Read), 0, a.DownloadProject)
		reg("rp", http.MethodPut, ProjectSkillBundlePath, projSkillPerm(Patch), 0, a.ReplaceProject)
		reg("xp", http.MethodDelete, ProjectSkillPath, projSkillPerm(Delete), 0, a.DeleteProject)
		reg("lo", http.MethodGet, OrganizationSkillsPath, orgSkillPerm(Read), 0, a.ListOrganization)
		reg("co", http.MethodPost, OrganizationSkillsPath, orgSkillPerm(Create), http.StatusCreated, a.UploadOrganization)
		reg("go", http.MethodGet, OrganizationSkillPath, orgSkillPerm(Read), 0, a.GetOrganization)
		reg("dlo", http.MethodGet, OrganizationSkillBundlePath, orgSkillPerm(Read), 0, a.DownloadOrganization)
		reg("ro", http.MethodPut, OrganizationSkillBundlePath, orgSkillPerm(Patch), 0, a.ReplaceOrganization)
		reg("xo", http.MethodDelete, OrganizationSkillPath, orgSkillPerm(Delete), 0, a.DeleteOrganization)
		reg("li", http.MethodGet, AdminSkillsPath, instSkillPerm(Read), 0, a.ListInstall)
		reg("ci", http.MethodPost, AdminSkillsPath, instSkillPerm(Create), http.StatusCreated, a.UploadInstall)
		reg("gi", http.MethodGet, AdminSkillPath, instSkillPerm(Read), 0, a.GetInstall)
		reg("dli", http.MethodGet, AdminSkillBundlePath, instSkillPerm(Read), 0, a.DownloadInstall)
		reg("ri", http.MethodPut, AdminSkillBundlePath, instSkillPerm(Patch), 0, a.ReplaceInstall)
		reg("xi", http.MethodDelete, AdminSkillPath, instSkillPerm(Delete), 0, a.DeleteInstall)
		return errs
	}() {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

// grants keys perms: a Project* one in proj, an Organization* one in org, an
// Install* one globally.
func (rig *skillRig) grants(proj, org string, perms ...Permission) map[string]bool {
	out := map[string]bool{}
	for _, p := range perms {
		pr, o := "", ""
		switch {
		case strings.HasPrefix(string(p.Resource), "Project"):
			pr = proj
		case strings.HasPrefix(string(p.Resource), "Organization"):
			o = organizationDomainOf(org)
		}
		out[pr+"|"+o+"|"+string(p.Resource)+"|"+string(p.Verb)] = true
	}
	return out
}

func allSkillPerms() []Permission {
	var out []Permission
	for _, v := range []Verb{Read, Create, Patch, Delete} {
		out = append(out, Permission{Resource: ProjectSkills, Verb: v}, Permission{Resource: OrganizationSkills, Verb: v}, Permission{Resource: InstallSkills, Verb: v})
	}
	return out
}

// grantAll lets the caller do everything in projA, orgA and at the install tier.
func (rig *skillRig) grantAll() {
	rig.authz.setScoped(rig.grants(uuidString(rig.projA), uuidString(rig.orgA), allSkillPerms()...))
}

// mkzip builds a skill archive: SKILL.md with name and description, plus files.
func mkzip(t *testing.T, name string, extra map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string]string{"SKILL.md": "---\nname: " + name + "\ndescription: Does " + name + ".\n---\n# Body\n"}
	for k, v := range extra {
		files[k] = v
	}
	for k, v := range files {
		w, err := zw.Create(k)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func multipartBody(t *testing.T, field string, data []byte) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fw, err := w.CreateFormFile(field, "skill.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return w.FormDataContentType(), &buf
}

func (rig *skillRig) do(method, path string) *httptest.ResponseRecorder {
	return rig.send(method, path, "", nil)
}

func (rig *skillRig) upload(method, path string, zipData []byte) *httptest.ResponseRecorder {
	ct, body := multipartBody(rig.t, "bundle", zipData)
	return rig.send(method, path, ct, body)
}

func (rig *skillRig) send(method, path, ct string, body io.Reader) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, body)
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func decodeSkill(t *testing.T, body string) Skill {
	t.Helper()
	var out struct {
		Skill Skill `json:"skill"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out.Skill
}

type skillTier struct {
	name, tier, list string
}

func (rig *skillRig) tiers() []skillTier {
	return []skillTier{
		{"project", MCPTierProject, "/api/v1/projects/" + uuidString(rig.projA) + "/skills"},
		{"organization", MCPTierOrganization, "/api/v1/orgs/" + uuidString(rig.orgA) + "/skills"},
		{"install", MCPTierInstall, AdminSkillsPath},
	}
}

func TestSkillsCRUDAtEveryTier(t *testing.T) {
	for _, tc := range []string{"project", "organization", "install"} {
		t.Run(tc, func(t *testing.T) {
			rig := newSkillRig(t)
			var tr skillTier
			for _, x := range rig.tiers() {
				if x.name == tc {
					tr = x
				}
			}
			up := mkzip(t, "pdf-tools", map[string]string{"scripts/run.sh": "echo hi"})
			rec := rig.upload(http.MethodPost, tr.list, up)
			if rec.Code != http.StatusCreated {
				t.Fatalf("upload %d %s", rec.Code, rec.Body)
			}
			s := decodeSkill(t, rec.Body.String())
			if s.Tier != tr.tier || s.Name != "pdf-tools" || s.Description != "Does pdf-tools." || s.FileCount != 2 || s.CreatedBy != testSub || len(s.SHA256) != 64 {
				t.Fatalf("created %+v", s)
			}
			if rec := rig.do(http.MethodGet, tr.list); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"pdf-tools"`) {
				t.Fatalf("list %d %s", rec.Code, rec.Body)
			}
			if rec := rig.do(http.MethodGet, tr.list+"/"+s.ID); rec.Code != 200 || decodeSkill(t, rec.Body.String()).ID != s.ID {
				t.Fatalf("get %d %s", rec.Code, rec.Body)
			}
			rec = rig.do(http.MethodGet, tr.list+"/"+s.ID+"/bundle")
			if rec.Code != 200 || rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Content-Type") != "application/zip" || !strings.Contains(rec.Header().Get("Content-Disposition"), "pdf-tools.zip") {
				t.Fatalf("download %d %v", rec.Code, rec.Header())
			}
			zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
			if err != nil || len(zr.File) != 2 {
				t.Fatalf("downloaded bundle is not the stored zip: %v", err)
			}
			// A second upload of the same name is a conflict; the first stays.
			if rec := rig.upload(http.MethodPost, tr.list, up); rec.Code != http.StatusConflict {
				t.Fatalf("duplicate upload %d %s", rec.Code, rec.Body)
			}
			// A replace with the same name swaps the bundle.
			up2 := mkzip(t, "pdf-tools", map[string]string{"scripts/run.sh": "echo two", "extra.md": "x"})
			rec = rig.upload(http.MethodPut, tr.list+"/"+s.ID+"/bundle", up2)
			if rec.Code != 200 || decodeSkill(t, rec.Body.String()).FileCount != 3 || decodeSkill(t, rec.Body.String()).SHA256 == s.SHA256 {
				t.Fatalf("replace %d %s", rec.Code, rec.Body)
			}
			// A bundle that names another skill is refused unless rename=true.
			other := mkzip(t, "renamed", nil)
			rec = rig.upload(http.MethodPut, tr.list+"/"+s.ID+"/bundle", other)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "rename=true") {
				t.Fatalf("renaming replace without rename %d %s", rec.Code, rec.Body)
			}
			if got := decodeSkill(t, rig.do(http.MethodGet, tr.list+"/"+s.ID).Body.String()); got.Name != "pdf-tools" {
				t.Fatalf("a refused rename changed the skill: %+v", got)
			}
			rec = rig.upload(http.MethodPut, tr.list+"/"+s.ID+"/bundle?rename=true", other)
			if rec.Code != 200 || decodeSkill(t, rec.Body.String()).Name != "renamed" {
				t.Fatalf("rename %d %s", rec.Code, rec.Body)
			}
			if rec := rig.do(http.MethodDelete, tr.list+"/"+s.ID); rec.Code != http.StatusNoContent {
				t.Fatalf("delete %d %s", rec.Code, rec.Body)
			}
			if rec := rig.do(http.MethodGet, tr.list+"/"+s.ID); rec.Code != http.StatusNotFound {
				t.Fatalf("get after delete %d", rec.Code)
			}
			if rec := rig.do(http.MethodGet, tr.list+"/"+s.ID+"/bundle"); rec.Code != http.StatusNotFound {
				t.Fatalf("bundle after delete %d", rec.Code)
			}
			// The audit: every change, in the tier's own table, with the actor.
			table, scope := tc, ""
			if tc == "install" {
				table = "instance"
			}
			switch tc {
			case "project":
				scope = " " + uuidString(rig.projA)
			case "organization":
				scope = " " + uuidString(rig.orgA)
			}
			actions := []string{"create", "replace", "replace", "delete"}
			subjects := []string{"pdf-tools", "pdf-tools", "pdf-tools -> renamed", "renamed"}
			if tc == "organization" {
				actions = []string{"create", "set", "set", "delete"}
			}
			if tc == "install" {
				actions = []string{"create", "patch", "patch", "delete"}
			}
			var want []string
			for i := range actions {
				want = append(want, table+" skill "+actions[i]+" "+subjects[i]+" "+testSub+scope)
			}
			if strings.Join(rig.store.audit, "\n") != strings.Join(want, "\n") {
				t.Errorf("audit\n%s\nwant\n%s", strings.Join(rig.store.audit, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// Another project's, another organization's and another tier's skill is 404
// through every route, for a caller who may do everything.
func TestSkillRealmsAreIsolated(t *testing.T) {
	rig := newSkillRig(t)
	mk := func(list, name string) string {
		rec := rig.upload(http.MethodPost, list, mkzip(t, name, nil))
		if rec.Code != 201 {
			t.Fatalf("upload %d %s", rec.Code, rec.Body)
		}
		return decodeSkill(t, rec.Body.String()).ID
	}
	projSkill := mk(rig.tiers()[0].list, "same-name")
	orgSkill := mk(rig.tiers()[1].list, "same-name") // one name at three tiers is fine
	instSkill := mk(rig.tiers()[2].list, "same-name")
	// Skills of projB and orgB, put in the store directly.
	put := func(r skills.Realm, name string) string {
		id, _ := newUUID()
		rig.store.rows = append(rig.store.rows, sqlc.Skill{ID: id, ProjectID: r.ProjectID, OrganizationID: r.OrganizationID, Name: name})
		rig.store.bundles[id] = []byte("z")
		return uuidString(id)
	}
	projB := put(skills.Realm{ProjectID: rig.projB}, "b-skill")
	orgB := put(skills.Realm{OrganizationID: rig.orgB}, "b-skill")
	own := map[string]string{"project": projSkill, "organization": orgSkill, "install": instSkill}
	foreign := []string{projB, orgB}
	for _, tr := range rig.tiers() {
		ids := append([]string{}, foreign...)
		for k, id := range own {
			if k != tr.name {
				ids = append(ids, id)
			}
		}
		for _, id := range ids {
			for _, m := range []struct{ method, suffix string }{{http.MethodGet, ""}, {http.MethodGet, "/bundle"}, {http.MethodDelete, ""}} {
				if rec := rig.do(m.method, tr.list+"/"+id+m.suffix); rec.Code != http.StatusNotFound {
					t.Errorf("%s %s of %s through the %s tier: %d %s, want 404", m.method, m.suffix, id, tr.name, rec.Code, rec.Body)
				}
			}
			if rec := rig.upload(http.MethodPut, tr.list+"/"+id+"/bundle", mkzip(t, "same-name", nil)); rec.Code != http.StatusNotFound {
				t.Errorf("replace of %s through the %s tier: %d %s, want 404", id, tr.name, rec.Code, rec.Body)
			}
		}
	}
	// Nothing of the foreign realms was touched.
	if len(rig.store.rows) != 5 {
		t.Errorf("%d rows left, want 5", len(rig.store.rows))
	}
	// A list shows only its own realm.
	for _, tr := range rig.tiers() {
		rec := rig.do(http.MethodGet, tr.list)
		var out struct{ Skills []Skill }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Skills) != 1 || out.Skills[0].Tier != tr.tier {
			t.Errorf("%s list = %s", tr.name, rec.Body)
		}
	}
	// A project or organization that does not exist is 404.
	ghost, _ := newUUID()
	if _, err := rig.api.projectRealm(context.Background(), uuidString(ghost)); err == nil || !strings.Contains(err.Error(), "no such project") {
		t.Errorf("projectRealm(ghost) = %v, want no such project", err)
	}
	if _, err := rig.api.orgRealm(context.Background(), uuidString(ghost)); err == nil || !strings.Contains(err.Error(), "no such organization") {
		t.Errorf("orgRealm(ghost) = %v, want no such organization", err)
	}
}

// Each route needs its own permission, at its own scope: a caller holding
// everything else is refused (403), and a permission in another project or
// organization does not count.
func TestSkillRoutesNeedTheirPermission(t *testing.T) {
	rig := newSkillRig(t)
	ids := map[string]string{}
	for _, tr := range rig.tiers() {
		rec := rig.upload(http.MethodPost, tr.list, mkzip(t, "needs-perm", nil))
		ids[tr.name] = decodeSkill(t, rec.Body.String()).ID
	}
	type route struct {
		method, suffix string
		res            Resource
		verb           Verb
		upload         bool
	}
	routes := []route{
		{http.MethodGet, "", "", Read, false}, {http.MethodGet, "/{id}", "", Read, false}, {http.MethodGet, "/{id}/bundle", "", Read, false},
		{http.MethodPost, "", "", Create, true}, {http.MethodPut, "/{id}/bundle", "", Patch, true}, {http.MethodDelete, "/{id}", "", Delete, false},
	}
	res := map[string]Resource{"project": ProjectSkills, "organization": OrganizationSkills, "install": InstallSkills}
	for _, tr := range rig.tiers() {
		for _, rt := range routes {
			var rest []Permission
			for _, p := range allSkillPerms() {
				if !(p.Resource == res[tr.name] && p.Verb == rt.verb) {
					rest = append(rest, p)
				}
			}
			rig.authz.setScoped(rig.grants(uuidString(rig.projA), uuidString(rig.orgA), rest...))
			path := tr.list + strings.ReplaceAll(rt.suffix, "{id}", ids[tr.name])
			var rec *httptest.ResponseRecorder
			if rt.upload {
				rec = rig.upload(rt.method, path, mkzip(t, "needs-perm", nil))
			} else {
				rec = rig.do(rt.method, path)
			}
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s without %s: %d %s, want 403", rt.method, path, rt.verb, rec.Code, rec.Body)
			}
		}
	}
	// The grant for another project or organization does not reach this one.
	rig.authz.setScoped(rig.grants(uuidString(rig.projB), uuidString(rig.orgB), allSkillPerms()...))
	for _, tr := range rig.tiers()[:2] {
		if rec := rig.do(http.MethodGet, tr.list); rec.Code != http.StatusForbidden {
			t.Errorf("%s list with grants elsewhere: %d, want 403", tr.name, rec.Code)
		}
	}
	// Control: with every grant the same routes answer.
	rig.grantAll()
	for _, tr := range rig.tiers() {
		if rec := rig.do(http.MethodGet, tr.list); rec.Code != 200 {
			t.Errorf("%s list with all grants: %d", tr.name, rec.Code)
		}
	}
}

// The install organization is no organization: its id answers 404 on the
// organization routes.
func TestSkillOrgRouteRefusesTheInstallOrganization(t *testing.T) {
	rig := newSkillRig(t)
	rig.store.orgs[mustUUID(t, db.InstallOrganizationID)] = true
	_, err := rig.api.orgRealm(context.Background(), db.InstallOrganizationID)
	if err == nil || !strings.Contains(err.Error(), "no such organization") {
		t.Fatalf("orgRealm(install) = %v, want no such organization", err)
	}
}

func TestSkillUploadRefusals(t *testing.T) {
	rig := newSkillRig(t)
	list := rig.tiers()[2].list
	good := mkzip(t, "ok-skill", nil)

	// A token is refused by the handler even if the guard let it through.
	tokCtx := noteRequestToken(context.Background(), &Token{Name: "t"})
	for name, call := range map[string]func() error{
		"upload": func() error { _, err := rig.api.UploadInstall(tokCtx, &UploadInstallSkillInput{}); return err },
		"replace": func() error {
			_, err := rig.api.ReplaceInstall(tokCtx, &ReplaceInstallSkillInput{SkillID: uuidString(rig.orgA)})
			return err
		},
		"delete": func() error {
			_, err := rig.api.DeleteInstall(tokCtx, &InstallSkillInput{SkillID: uuidString(rig.orgA)})
			return err
		},
	} {
		err := call()
		if err == nil || !strings.Contains(err.Error(), "cannot") {
			t.Errorf("%s with a token = %v, want a refusal", name, err)
		}
	}
	if len(rig.store.rows) != 0 || len(rig.store.audit) != 0 {
		t.Errorf("a refused token wrote %d rows and %d audit events", len(rig.store.rows), len(rig.store.audit))
	}

	// No signed-in user at all: refused too.
	if _, err := rig.api.UploadInstall(context.Background(), &UploadInstallSkillInput{}); err == nil {
		t.Error("an upload with no caller was accepted")
	}

	// 413 before the body is read: a Content-Length over the cap, with a body
	// that is never consumed.
	huge := &neverRead{}
	req := httptest.NewRequest(http.MethodPost, list, huge)
	req.ContentLength = skills.MaxUploadBytes + skillUploadOverhead + 1
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rec := httptest.NewRecorder()
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge || huge.read {
		t.Errorf("oversize Content-Length: %d (body read: %v), want 413 with the body untouched", rec.Code, huge.read)
	}
	// An honest body just inside the form cap but with a zip over the cap is
	// 413 too (the zip is one byte over the upload cap).
	over := append(good[:len(good):len(good)], make([]byte, skills.MaxUploadBytes)...)
	if rec := rig.upload(http.MethodPost, list, over); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize zip: %d %s, want 413", rec.Code, rec.Body)
	}
	// A body with no Content-Length (chunked) is cut at the cap: refused,
	// and the server stops reading near the cap instead of taking all of it.
	ct, body := multipartBody(t, "bundle", make([]byte, 3*skills.MaxUploadBytes))
	total := body.Len()
	cr := &skillCountReader{r: body}
	req = httptest.NewRequest(http.MethodPost, list, cr)
	req.ContentLength = -1
	req.Header.Set("Content-Type", ct)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rec = httptest.NewRecorder()
	rig.h.ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Errorf("chunked oversize body: %d, want a refusal", rec.Code)
	}
	if limit := skills.MaxUploadBytes + skillUploadOverhead; cr.n > limit+(64<<10) || cr.n >= total {
		t.Errorf("read %d of %d bytes of an oversize chunked body, want it cut near %d", cr.n, total, limit)
	}

	// Bad uploads are 400 with the reason: not a zip, no SKILL.md, a bad name,
	// a path that leaves the folder, a missing form field.
	var bad bytes.Buffer
	zw := zip.NewWriter(&bad)
	w, _ := zw.Create("../evil.txt")
	_, _ = w.Write([]byte("x"))
	_ = zw.Close()
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"not a zip":     {[]byte("hello"), "not a zip"},
		"no SKILL.md":   {mkzipFiles(t, map[string]string{"a.txt": "x"}), "SKILL.md"},
		"bad name":      {mkzip(t, "Bad_Name", nil), "name"},
		"path escapes":  {bad.Bytes(), ".."},
		"empty archive": {mkzipFiles(t, nil), "SKILL.md"},
	} {
		rec := rig.upload(http.MethodPost, list, tc.data)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s: %d %s, want 400 mentioning %q", name, rec.Code, rec.Body, tc.want)
		}
	}
	ct, body = multipartBody(t, "wrong-field", good)
	if rec := rig.send(http.MethodPost, list, ct, body); rec.Code < 400 || rec.Code >= 500 {
		t.Errorf("missing bundle field: %d %s, want a 4xx", rec.Code, rec.Body)
	}
	if len(rig.store.rows) != 0 {
		t.Errorf("a refused upload stored %d rows", len(rig.store.rows))
	}
}

func mkzipFiles(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for k, v := range files {
		w, _ := zw.Create(k)
		_, _ = io.WriteString(w, v)
	}
	_ = zw.Close()
	return buf.Bytes()
}

type skillCountReader struct {
	r io.Reader
	n int
}

func (c *skillCountReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

type neverRead struct{ read bool }

func (n *neverRead) Read([]byte) (int, error) { n.read = true; return 0, io.EOF }

// skillUploadLimit only touches the skill upload routes.
func TestSkillUploadLimitMatchesOnlyUploadRoutes(t *testing.T) {
	for path, want := range map[string]bool{
		"/api/v1/projects/p/skills":           true,
		"/api/v1/projects/p/skills/s/bundle":  true,
		"/api/v1/orgs/o/skills":               true,
		"/api/v1/orgs/o/skills/s/bundle":      true,
		"/api/v1/admin/skills":                true,
		"/api/v1/admin/skills/s/bundle":       true,
		"/api/v1/admin/skills/s":              false,
		"/api/v1/projects/p/files/content":    false,
		"/api/v1/projects/p/skills/s/bundle/": false,
		"/api/v1/me/skills":                   false,
	} {
		if got := skillUploadRE.MatchString(path); got != want {
			t.Errorf("skillUploadRE(%s) = %v, want %v", path, got, want)
		}
	}
}
