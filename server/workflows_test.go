package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflows API (IMM-2028) over an in-memory store. The SQL itself (the
// organization predicate, the case-insensitive unique name, the CHECKs) is
// db/workflows_test.go's, which runs only where HUDDLE_TEST_DATABASE_URL is
// set. Who may call which route, by role, is cmd/huddle-go's
// TestWorkflowRoutesPermissionMatrix.

type memWorkflowStore struct {
	mu   sync.Mutex
	orgs map[pgtype.UUID]bool
	rows []sqlc.Workflow
	now  time.Time
	// fail maps a store method to the error it answers, ahead of its work.
	fail map[string]error
	// graphs are the steps and links an import wrote (workflow_import_test.go).
	graphs map[pgtype.UUID]workflowGraph
}

func (m *memWorkflowStore) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	if err := m.fail["GetOrganization"]; err != nil {
		return sqlc.Organization{}, err
	}
	if !m.orgs[id] {
		return sqlc.Organization{}, pgx.ErrNoRows
	}
	return sqlc.Organization{ID: id}, nil
}

func (m *memWorkflowStore) List(_ context.Context, org pgtype.UUID) ([]sqlc.Workflow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["List"]; err != nil {
		return nil, err
	}
	var out []sqlc.Workflow
	for _, w := range m.rows {
		if w.OrganizationID == org {
			out = append(out, w)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

func (m *memWorkflowStore) Get(_ context.Context, org, id pgtype.UUID) (sqlc.Workflow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Get"]; err != nil {
		return sqlc.Workflow{}, err
	}
	for _, w := range m.rows {
		if w.ID == id && w.OrganizationID == org {
			return w, nil
		}
	}
	return sqlc.Workflow{}, errWorkflowNotFound
}

func (m *memWorkflowStore) taken(org pgtype.UUID, name string, except pgtype.UUID) bool {
	for _, w := range m.rows {
		if w.OrganizationID == org && strings.EqualFold(w.Name, name) && w.ID != except {
			return true
		}
	}
	return false
}

func (m *memWorkflowStore) Create(_ context.Context, p sqlc.InsertWorkflowParams) (sqlc.Workflow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Create"]; err != nil {
		return sqlc.Workflow{}, err
	}
	if m.taken(p.OrganizationID, p.Name, pgtype.UUID{}) {
		return sqlc.Workflow{}, errWorkflowNameTaken
	}
	m.now = m.now.Add(time.Minute)
	ts := pgtype.Timestamptz{Time: m.now, Valid: true}
	w := sqlc.Workflow{ID: p.ID, OrganizationID: p.OrganizationID, Name: p.Name, Description: p.Description,
		CreatedBy: p.CreatedBy, UpdatedBy: p.CreatedBy, CreatedAt: ts, UpdatedAt: ts}
	m.rows = append(m.rows, w)
	return w, nil
}

func (m *memWorkflowStore) Update(_ context.Context, p sqlc.UpdateWorkflowParams) (sqlc.Workflow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Update"]; err != nil {
		return sqlc.Workflow{}, err
	}
	return m.update(p)
}

// UpdateLocked checks the change against the steps of the workflow's graph
// and updates under the one lock, as the Postgres store does under the
// workflow's row lock (IMM-3233, IMM-3249).
func (m *memWorkflowStore) UpdateLocked(_ context.Context, p workflowUpdate, check workflowUpdateCheck) (sqlc.Workflow, []sqlc.WorkflowSection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Update"]; err != nil {
		return sqlc.Workflow{}, nil, err
	}
	// The PATCH reads the row it keeps fields of under the lock (IMM-3253).
	if err := m.fail["Get"]; err != nil {
		return sqlc.Workflow{}, nil, err
	}
	get := func(_ context.Context, org, id pgtype.UUID) (sqlc.Workflow, error) {
		for _, w := range m.rows {
			if w.ID == id && w.OrganizationID == org {
				return w, nil
			}
		}
		return sqlc.Workflow{}, errWorkflowNotFound
	}
	if _, err := get(context.Background(), p.OrganizationID, p.ID); err != nil {
		return sqlc.Workflow{}, nil, err
	}
	g := m.graphs[p.ID]
	if err := check(workflowGraph{Steps: g.Steps, Sections: g.Sections}, get, &p); err != nil {
		return sqlc.Workflow{}, nil, err
	}
	w, err := m.update(p.UpdateWorkflowParams)
	if err != nil {
		return w, nil, err
	}
	if p.SetSections {
		// The whole list replaces the stored one; a kept section keeps its
		// created_at (IMM-3258).
		created := map[pgtype.UUID]pgtype.Timestamptz{}
		for _, s := range g.Sections {
			created[s.ID] = s.CreatedAt
		}
		g.Sections = nil
		for _, s := range p.Sections {
			ts := pgtype.Timestamptz{Time: m.now, Valid: true}
			c := ts
			if !s.New {
				c = created[s.ID]
			}
			g.Sections = append(g.Sections, sqlc.WorkflowSection{ID: s.ID, WorkflowID: p.ID, Name: s.Name, Color: s.Color, FirstStepID: s.FirstStep, CreatedAt: c, UpdatedAt: ts})
		}
		sortSections(g.Sections, g.Steps)
		if m.graphs == nil {
			m.graphs = map[pgtype.UUID]workflowGraph{}
		}
		m.graphs[p.ID] = g
	}
	return w, append([]sqlc.WorkflowSection(nil), g.Sections...), nil
}

func (m *memWorkflowStore) Sections(_ context.Context, org, id pgtype.UUID) ([]sqlc.WorkflowSection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Sections"]; err != nil {
		return nil, err
	}
	return append([]sqlc.WorkflowSection(nil), m.graphs[id].Sections...), nil
}

func (m *memWorkflowStore) OrganizationSections(_ context.Context, org pgtype.UUID) (map[pgtype.UUID][]sqlc.WorkflowSection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Sections"]; err != nil {
		return nil, err
	}
	out := map[pgtype.UUID][]sqlc.WorkflowSection{}
	for _, w := range m.rows {
		if w.OrganizationID == org && len(m.graphs[w.ID].Sections) > 0 {
			out[w.ID] = append([]sqlc.WorkflowSection(nil), m.graphs[w.ID].Sections...)
		}
	}
	return out, nil
}

// update changes the row; the caller holds m.mu.
func (m *memWorkflowStore) update(p sqlc.UpdateWorkflowParams) (sqlc.Workflow, error) {
	for i, w := range m.rows {
		if w.ID != p.ID || w.OrganizationID != p.OrganizationID {
			continue
		}
		if m.taken(p.OrganizationID, p.Name, p.ID) {
			return sqlc.Workflow{}, errWorkflowNameTaken
		}
		m.now = m.now.Add(time.Minute)
		w.Name, w.Description, w.UpdatedBy = p.Name, p.Description, p.UpdatedBy
		if p.Inputs != nil {
			w.Inputs = p.Inputs
		}
		if p.Outputs != nil {
			w.Outputs = p.Outputs
		}
		w.UpdatedAt = pgtype.Timestamptz{Time: m.now, Valid: true}
		m.rows[i] = w
		return w, nil
	}
	return sqlc.Workflow{}, errWorkflowNotFound
}

func (m *memWorkflowStore) Delete(_ context.Context, org, id pgtype.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Delete"]; err != nil {
		return err
	}
	for i, w := range m.rows {
		if w.ID == id && w.OrganizationID == org {
			m.rows = append(m.rows[:i], m.rows[i+1:]...)
			return nil
		}
	}
	return errWorkflowNotFound
}

type workflowRig struct {
	t     *testing.T
	store *memWorkflowStore
	api   *WorkflowAPI
	authz *domainGrants
	h     http.Handler
	orgA  pgtype.UUID
	orgB  pgtype.UUID
}

func wfPerm(v Verb) Permission {
	return InOrganization(Permission{Resource: Workflows, Verb: v})
}

func newWorkflowRig(t *testing.T) *workflowRig {
	t.Helper()
	rig := &workflowRig{t: t, authz: &domainGrants{}, store: &memWorkflowStore{orgs: map[pgtype.UUID]bool{}, now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}}
	for _, p := range []*pgtype.UUID{&rig.orgA, &rig.orgB} {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		*p = id
		rig.store.orgs[id] = true
	}
	log := zap.NewNop()
	rig.api = &WorkflowAPI{store: rig.store, log: log}
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	a := rig.api
	reg := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	op := func(id, method, path string, v Verb, status int) Operation {
		return Operation{OperationID: id, Method: method, Path: path, Permission: wfPerm(v), DefaultStatus: status}
	}
	reg(Register(r, op("lw", http.MethodGet, OrganizationWorkflowsPath, Read, 0), a.List))
	reg(Register(r, op("cw", http.MethodPost, OrganizationWorkflowsPath, Create, http.StatusCreated), a.Create))
	reg(Register(r, op("gw", http.MethodGet, OrganizationWorkflowPath, Read, 0), a.Get))
	reg(Register(r, op("pw", http.MethodPatch, OrganizationWorkflowPath, Patch, 0), a.Patch))
	reg(Register(r, op("ew", http.MethodGet, WorkflowExportPath, Read, 0), a.Export))
	reg(Register(r, op("iw", http.MethodPost, OrganizationWorkflowImportPath, Create, http.StatusCreated), a.Import))
	reg(Register(r, op("xw", http.MethodDelete, OrganizationWorkflowPath, Delete, 0), a.Delete))
	rig.grant(rig.orgA, Read, Create, Patch, Delete)
	rig.h = mustBuild(t, r, log)
	return rig
}

// grant makes the caller hold exactly these verbs of Workflows in org, and
// nothing else anywhere.
func (rig *workflowRig) grant(org pgtype.UUID, verbs ...Verb) {
	out := map[string]bool{}
	for _, v := range verbs {
		out["|"+organizationDomainOf(uuidString(org))+"|"+string(Workflows)+"|"+string(v)] = true
	}
	rig.authz.setScoped(out)
}

// snapshot is every stored workflow's name, id order, with a rename's old
// name not kept: enough to tell a call changed the store.
func (rig *workflowRig) snapshot() string {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	var out []string
	for _, w := range rig.store.rows {
		out = append(out, w.Name+"/"+w.Description+"/"+w.UpdatedBy)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func (rig *workflowRig) path(org pgtype.UUID, id string) string {
	p := "/api/v1/orgs/" + uuidString(org) + "/workflows"
	if id != "" {
		p += "/" + id
	}
	return p
}

func (rig *workflowRig) send(method, path string, body any) *httptest.ResponseRecorder {
	rig.t.Helper()
	var rd = bytes.NewReader(nil)
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			rig.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *workflowRig) want(rec *httptest.ResponseRecorder, code int) {
	rig.t.Helper()
	if rec.Code != code {
		rig.t.Fatalf("status %d, want %d: %s", rec.Code, code, rec.Body)
	}
}

func (rig *workflowRig) create(org pgtype.UUID, name, desc string) Workflow {
	rig.t.Helper()
	rec := rig.send(http.MethodPost, rig.path(org, ""), map[string]any{"name": name, "description": desc})
	rig.want(rec, http.StatusCreated)
	return decodeWorkflow(rig.t, rec.Body.String())
}

func decodeWorkflow(t *testing.T, body string) Workflow {
	t.Helper()
	var out struct {
		Workflow Workflow `json:"workflow"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out.Workflow
}

func TestWorkflowCRUD(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "  Issue flow  ", "code, review, ship")
	if w.Name != "Issue flow" || w.Description != "code, review, ship" || w.OrganizationID != uuidString(rig.orgA) ||
		w.CreatedBy != testSub || w.UpdatedBy != testSub || w.ID == "" || w.CreatedAt.IsZero() {
		t.Fatalf("created = %+v (the name must be trimmed and the signed-in person recorded)", w)
	}
	rig.create(rig.orgA, "alpha", "")
	// The same name in another case is the same name.
	rig.want(rig.send(http.MethodPost, rig.path(rig.orgA, ""), map[string]any{"name": "ISSUE FLOW"}), http.StatusConflict)
	// Another organization may use it.
	rig.grant(rig.orgB, Create)
	rig.want(rig.send(http.MethodPost, rig.path(rig.orgB, ""), map[string]any{"name": "Issue flow"}), http.StatusCreated)
	rig.grant(rig.orgA, Read, Create, Patch, Delete)

	rec := rig.send(http.MethodGet, rig.path(rig.orgA, ""), nil)
	rig.want(rec, http.StatusOK)
	var list struct {
		Workflows []Workflow `json:"workflows"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Workflows) != 2 || list.Workflows[0].Name != "alpha" || list.Workflows[1].Name != "Issue flow" {
		t.Fatalf("list = %s (%v), want alpha then Issue flow, and not the other organization's", rec.Body, err)
	}
	rec = rig.send(http.MethodGet, rig.path(rig.orgA, w.ID), nil)
	rig.want(rec, http.StatusOK)
	if got := decodeWorkflow(t, rec.Body.String()); got.ID != w.ID || got.Name != "Issue flow" {
		t.Errorf("get = %+v", got)
	}

	// PATCH changes only what is sent.
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"name": "Issue pipeline"})
	rig.want(rec, http.StatusOK)
	got := decodeWorkflow(t, rec.Body.String())
	if got.Name != "Issue pipeline" || got.Description != "code, review, ship" || !got.UpdatedAt.After(w.UpdatedAt) {
		t.Errorf("rename = %+v, want the description kept and updated_at moved", got)
	}
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"description": "new words"})
	rig.want(rec, http.StatusOK)
	if got = decodeWorkflow(t, rec.Body.String()); got.Name != "Issue pipeline" || got.Description != "new words" {
		t.Errorf("describe = %+v, want the name kept", got)
	}
	// Null or empty clears the description.
	for _, clear := range []any{nil, ""} {
		rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"description": "again"}), http.StatusOK)
		rec = rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"description": clear})
		rig.want(rec, http.StatusOK)
		if got = decodeWorkflow(t, rec.Body.String()); got.Description != "" {
			t.Errorf("description %v left %q", clear, got.Description)
		}
	}
	// An empty patch changes nothing and succeeds.
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{})
	rig.want(rec, http.StatusOK)
	if got = decodeWorkflow(t, rec.Body.String()); got.Name != "Issue pipeline" {
		t.Errorf("empty patch = %+v", got)
	}
	// A rename onto another workflow's name is 409; onto its own name (a
	// no-op rename, or a case change) is fine.
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"name": "ALPHA"}), http.StatusConflict)
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"name": "issue PIPELINE"}), http.StatusOK)

	rig.want(rig.send(http.MethodDelete, rig.path(rig.orgA, w.ID), nil), http.StatusNoContent)
	rig.want(rig.send(http.MethodGet, rig.path(rig.orgA, w.ID), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodDelete, rig.path(rig.orgA, w.ID), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"name": "x"}), http.StatusNotFound)
	// The other workflow is still there.
	rec = rig.send(http.MethodGet, rig.path(rig.orgA, ""), nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Workflows) != 1 {
		t.Errorf("after delete: %s", rec.Body)
	}
}

func TestWorkflowListIsAnArrayWhenEmpty(t *testing.T) {
	rig := newWorkflowRig(t)
	rec := rig.send(http.MethodGet, rig.path(rig.orgA, ""), nil)
	rig.want(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"workflows":[]`) {
		t.Errorf("empty list = %s, want an empty array and not null", rec.Body)
	}
}

func TestWorkflowValidation(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "keep", "")
	for name, body := range map[string]map[string]any{
		"missing name":     {"description": "x"},
		"blank name":       {"name": "   "},
		"empty name":       {"name": ""},
		"101 characters":   {"name": strings.Repeat("a", 101)},
		"2001 description": {"name": "ok", "description": strings.Repeat("d", 2001)},
		"101 wide runes":   {"name": strings.Repeat("é", 101)},
	} {
		if rec := rig.send(http.MethodPost, rig.path(rig.orgA, ""), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("create %s: %d %s, want 422", name, rec.Code, rec.Body)
		}
	}
	for name, body := range map[string]map[string]any{
		"blank name":       {"name": "  "},
		"null name":        {"name": nil},
		"101 characters":   {"name": strings.Repeat("a", 101)},
		"2001 description": {"description": strings.Repeat("d", 2001)},
	} {
		if rec := rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("patch %s: %d %s, want 422", name, rec.Code, rec.Body)
		}
	}
	// A null name has its own refusal, not the blank-name one.
	if rec := rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"name": nil}); !strings.Contains(rec.Body.String(), "left out but not null") {
		t.Errorf("null name: %s, want the left-out-but-not-null refusal", rec.Body)
	}
	// Nothing above changed the workflow.
	if got := decodeWorkflow(t, rig.send(http.MethodGet, rig.path(rig.orgA, w.ID), nil).Body.String()); got.Name != "keep" {
		t.Errorf("a refused patch changed it: %+v", got)
	}
	// Controls: the limits themselves are fine, counted in characters not bytes.
	rig.want(rig.send(http.MethodPost, rig.path(rig.orgA, ""), map[string]any{"name": strings.Repeat("é", 100), "description": strings.Repeat("d", 2000)}), http.StatusCreated)
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"description": strings.Repeat("ü", 2000)}), http.StatusOK)
}

func TestWorkflowNotFound(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "mine", "")
	rig.grant(rig.orgB, Read, Create, Patch, Delete)
	// Another organization's route does not find it, for every verb.
	rig.want(rig.send(http.MethodGet, rig.path(rig.orgB, w.ID), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgB, w.ID), map[string]any{"name": "stolen"}), http.StatusNotFound)
	rig.want(rig.send(http.MethodDelete, rig.path(rig.orgB, w.ID), nil), http.StatusNotFound)
	rig.grant(rig.orgA, Read)
	if got := decodeWorkflow(t, rig.send(http.MethodGet, rig.path(rig.orgA, w.ID), nil).Body.String()); got.Name != "mine" {
		t.Errorf("another organization's route changed it: %+v", got)
	}
	// A malformed workflow id and an unknown or install organization are 404.
	rig.grant(rig.orgA, Read, Create, Patch, Delete)
	rig.want(rig.send(http.MethodGet, rig.path(rig.orgA, "not-a-uuid"), nil), http.StatusUnprocessableEntity)
	ghost, _ := newUUID()
	rig.authz.setScoped(map[string]bool{
		"|" + organizationDomainOf(uuidString(ghost)) + "|Workflows|Read":        true,
		"|" + organizationDomainOf(db.InstallOrganizationID) + "|Workflows|Read": true,
	})
	rig.want(rig.send(http.MethodGet, rig.path(ghost, ""), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodGet, "/api/v1/orgs/"+db.InstallOrganizationID+"/workflows", nil), http.StatusNotFound)
	// An organization the guard lets by but the store does not know is 404
	// on every route, and so is a malformed organization id.
	for _, v := range []Verb{Read, Create, Patch, Delete} {
		rig.authz.scoped["|"+organizationDomainOf(uuidString(ghost))+"|Workflows|"+string(v)] = true
	}
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, rig.path(ghost, ""), map[string]any{"name": "x"}},
		{http.MethodGet, rig.path(ghost, w.ID), nil},
		{http.MethodPatch, rig.path(ghost, w.ID), map[string]any{"name": "x"}},
		{http.MethodDelete, rig.path(ghost, w.ID), nil},
	} {
		if rec := rig.send(c.method, c.path, c.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d %s, want 404", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if _, err := rig.api.workflowOrg(context.Background(), "garbage"); err == nil || !strings.Contains(err.Error(), "no such organization") {
		t.Errorf("workflowOrg(garbage) = %v, want 404", err)
	}
}

func TestWorkflowParseWorkflowID(t *testing.T) {
	if _, err := parseWorkflowID("nope"); err == nil {
		t.Error("a malformed id parsed")
	}
	if _, err := parseWorkflowID(""); err == nil {
		t.Error("an empty id parsed")
	}
}

// Each verb is its own permission: holding the other three never lets a call
// through, and holding it alone lets exactly its routes through. A grant in
// another organization reaches nothing here.
func TestWorkflowPermissionsPerVerb(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "target", "")
	type call struct {
		verb   Verb
		method string
		path   string
		body   any
		ok     int
	}
	calls := []call{
		{Read, http.MethodGet, rig.path(rig.orgA, ""), nil, http.StatusOK},
		{Read, http.MethodGet, rig.path(rig.orgA, w.ID), nil, http.StatusOK},
		{Create, http.MethodPost, rig.path(rig.orgA, ""), map[string]any{"name": "fresh"}, http.StatusCreated},
		{Patch, http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"name": "renamed"}, http.StatusOK},
		{Delete, http.MethodDelete, rig.path(rig.orgA, w.ID), nil, http.StatusNoContent},
	}
	all := []Verb{Read, Create, Patch, Delete}
	for _, c := range calls {
		for _, held := range all {
			rig.grant(rig.orgA, held)
			before := rig.snapshot()
			rec := rig.send(c.method, c.path, c.body)
			if held == c.verb {
				if rec.Code != c.ok {
					t.Errorf("%s %s with only %s: %d %s, want %d", c.method, c.path, held, rec.Code, rec.Body, c.ok)
				}
				continue
			}
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s with only %s: %d %s, want 403", c.method, c.path, held, rec.Code, rec.Body)
			}
			if after := rig.snapshot(); after != before {
				t.Errorf("%s %s with only %s changed the store: %s -> %s", c.method, c.path, held, before, after)
			}
		}
		// Every verb held in the other organization, none here.
		rig.grant(rig.orgB, all...)
		before := rig.snapshot()
		if rec := rig.send(c.method, c.path, c.body); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with grants only in another organization: %d, want 403", c.method, c.path, rec.Code)
		}
		if after := rig.snapshot(); after != before {
			t.Errorf("%s %s with grants only elsewhere changed the store: %s -> %s", c.method, c.path, before, after)
		}
	}
	// The allowed calls ran in order: "fresh" was created, "target" renamed and then deleted.
	if got := rig.snapshot(); got != "fresh//"+testSub {
		t.Errorf("final store = %q, want only fresh, by the caller", got)
	}
	// Nobody signed in is 401.
	rec := httptest.NewRecorder()
	rig.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, rig.path(rig.orgA, ""), nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("no session: %d, want 401", rec.Code)
	}
}

// A token is refused by every handler, even if the guard were to let it
// through, and never reaches the store.
func TestWorkflowHandlersRefuseATokenAndNeedASession(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "target", "")
	org, id := uuidString(rig.orgA), w.ID
	tok := context.WithValue(context.Background(), tokenKey{}, &Token{ID: "t1", Name: "bot", ProjectID: "p1"})
	noSession := context.Background()
	calls := map[string]func(ctx context.Context) error{
		"list": func(ctx context.Context) error { _, err := rig.api.List(ctx, &WorkflowsInput{OrgID: org}); return err },
		"get": func(ctx context.Context) error {
			_, err := rig.api.Get(ctx, &WorkflowInput{OrgID: org, WorkflowID: id})
			return err
		},
		"create": func(ctx context.Context) error {
			in := &CreateWorkflowInput{OrgID: org}
			in.Body.Name = "x"
			_, err := rig.api.Create(ctx, in)
			return err
		},
		"patch": func(ctx context.Context) error {
			_, err := rig.api.Patch(ctx, &PatchWorkflowInput{OrgID: org, WorkflowID: id})
			return err
		},
		"delete": func(ctx context.Context) error {
			_, err := rig.api.Delete(ctx, &WorkflowInput{OrgID: org, WorkflowID: id})
			return err
		},
	}
	for name, call := range calls {
		err := call(tok)
		if err == nil || !strings.Contains(err.Error(), "cannot") {
			t.Errorf("%s with a token: %v, want a refusal", name, err)
		}
		// Writes also need a signed-in person.
		if name != "list" && name != "get" {
			if err := call(noSession); err == nil || !strings.Contains(err.Error(), "signed-in") {
				t.Errorf("%s without a session: %v, want the signed-in refusal", name, err)
			}
		}
	}
	if len(rig.store.rows) != 1 || rig.store.rows[0].Name != "target" {
		t.Errorf("a refused call reached the store: %+v", rig.store.rows)
	}
}

func TestWorkflowStoreFailureIs500AndHidesTheCause(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "target", "")
	rig.store.fail = map[string]error{}
	for _, c := range []struct {
		fails, method, path string
		body                any
	}{
		{"List", http.MethodGet, rig.path(rig.orgA, ""), nil},
		{"Get", http.MethodGet, rig.path(rig.orgA, w.ID), nil},
		{"Create", http.MethodPost, rig.path(rig.orgA, ""), map[string]any{"name": "new"}},
		{"Get", http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"name": "new"}},
		{"Update", http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"name": "new"}},
		{"Delete", http.MethodDelete, rig.path(rig.orgA, w.ID), nil},
		{"GetOrganization", http.MethodGet, rig.path(rig.orgA, ""), nil},
		{"GetOrganization", http.MethodPost, rig.path(rig.orgA, ""), map[string]any{"name": "new"}},
	} {
		rig.store.fail[c.fails] = errors.New("secret connection string")
		rec := rig.send(c.method, c.path, c.body)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s %s failing %s: %d %s, want a 500 that hides the cause", c.method, c.path, c.fails, rec.Code, rec.Body)
		}
		delete(rig.store.fail, c.fails)
	}
}

func TestNewWorkflowAPIWithoutAPool(t *testing.T) {
	a := NewWorkflowAPI(nil, nil)
	if a == nil || a.store != nil || a.log == nil {
		t.Errorf("NewWorkflowAPI(nil, nil) = %+v", a)
	}
}

// A NUL character is a 422, not the driver's 500 (IMM-2029, found in review
// of the steps and fixed here for the workflow routes too).
func TestWorkflowNULIs422(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "keep", "")
	for name, body := range map[string]map[string]any{
		"name": {"name": "a\u0000b"}, "description": {"name": "ok", "description": "a\u0000b"},
	} {
		if rec := rig.send(http.MethodPost, rig.path(rig.orgA, ""), body); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "NUL") {
			t.Errorf("create with a NUL in the %s: %d %s, want a 422 naming it", name, rec.Code, rec.Body)
		}
	}
	for name, body := range map[string]map[string]any{
		"name": {"name": "a\u0000b"}, "description": {"description": "a\u0000b"},
	} {
		if rec := rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), body); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "NUL") {
			t.Errorf("patch with a NUL in the %s: %d %s, want a 422 naming it", name, rec.Code, rec.Body)
		}
	}
}
