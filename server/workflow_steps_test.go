package server

import (
	"context"
	"encoding/json"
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

	"errors"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow steps API (IMM-2029) over an in-memory store. The SQL itself
// (the organization and workflow predicates, the unique name, the CHECKs, the
// renumbering) is workflow_steps_db_test.go's, which runs only where
// HUDDLE_TEST_DATABASE_URL is set. Who may call which route, by role, is
// cmd/huddle-go's TestWorkflowStepRoutesPermissionMatrix.

type memStepStore struct {
	mu    sync.Mutex
	orgs  map[pgtype.UUID]bool
	flows map[pgtype.UUID]pgtype.UUID // workflow id -> organization id
	rows  []stepRow
	now   time.Time
	fail  map[string]error
	// touched is the last actor to change each workflow's steps.
	touched map[pgtype.UUID]string
	// links are the workflow step links (IMM-2030).
	links []sqlc.WorkflowStepLink
	// groups are the visual step groups (IMM-3170).
	groups []sqlc.WorkflowStepGroup
	// inputs are each workflow's declared inputs, for the variable rules (IMM-3233).
	inputs map[pgtype.UUID][]WorkflowDeclaredInput
	// sections are the workflow sections (IMM-3258), which a delete or a move
	// into a body hands on or drops.
	sections []sqlc.WorkflowSection
}

// reanchor applies sectionMoves for the step id leaving the top level, as
// reanchorSections does in the transaction (IMM-3258). The caller holds mu.
func (m *memStepStore) reanchor(wf, id pgtype.UUID) {
	var mine []sqlc.WorkflowSection
	for _, s := range m.sections {
		if s.WorkflowID == wf {
			mine = append(mine, s)
		}
	}
	moves, drops := sectionMoves(mine, m.sorted(wf), func(x pgtype.UUID) bool { return x == id })
	dropped := map[pgtype.UUID]bool{}
	for _, d := range drops {
		dropped[d] = true
	}
	kept := m.sections[:0:0]
	for _, s := range m.sections {
		if dropped[s.ID] {
			continue
		}
		if to, ok := moves[s.ID]; ok {
			s.FirstStepID = to
		}
		kept = append(kept, s)
	}
	m.sections = kept
}

func (m *memStepStore) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	if err := m.fail["GetOrganization"]; err != nil {
		return sqlc.Organization{}, err
	}
	if !m.orgs[id] {
		return sqlc.Organization{}, pgx.ErrNoRows
	}
	return sqlc.Organization{ID: id}, nil
}

func (m *memStepStore) GetWorkflow(_ context.Context, org, id pgtype.UUID) (sqlc.Workflow, error) {
	if err := m.fail["GetWorkflow"]; err != nil {
		return sqlc.Workflow{}, err
	}
	if o, ok := m.flows[id]; ok && o == org {
		return sqlc.Workflow{ID: id, OrganizationID: org}, nil
	}
	return sqlc.Workflow{}, errWorkflowNotFound
}

// sorted is the workflow's steps in order. The caller holds mu.
func (m *memStepStore) sorted(wf pgtype.UUID) []stepRow {
	var out []stepRow
	for _, s := range m.rows {
		if s.WorkflowID == wf {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Position < out[j].Position })
	return out
}

func (m *memStepStore) List(_ context.Context, org, wf pgtype.UUID) ([]stepRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["List"]; err != nil {
		return nil, err
	}
	if m.flows[wf] != org {
		return nil, nil
	}
	return m.sorted(wf), nil
}

func (m *memStepStore) Get(_ context.Context, org, wf, id pgtype.UUID) (stepRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Get"]; err != nil {
		return stepRow{}, err
	}
	for _, s := range m.rows {
		if s.ID == id && s.WorkflowID == wf && m.flows[wf] == org {
			return s, nil
		}
	}
	return stepRow{}, errStepNotFound
}

func (m *memStepStore) taken(wf pgtype.UUID, name string, except pgtype.UUID) bool {
	for _, s := range m.rows {
		if s.WorkflowID == wf && strings.EqualFold(s.Name, name) && s.ID != except {
			return true
		}
	}
	return false
}

func (m *memStepStore) Create(_ context.Context, in createStepIn) (stepRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Create"]; err != nil {
		return stepRow{}, err
	}
	if m.flows[in.Workflow] != in.Organization {
		return stepRow{}, errWorkflowNotFound
	}
	if m.taken(in.Workflow, in.Name, pgtype.UUID{}) {
		return stepRow{}, errStepNameTaken
	}
	if err := checkStepScope(m.sorted(in.Workflow), in.ID, in.Kind, in.CallWorkflow, in.Parent, pgtype.UUID{}, in.Yield); err != nil {
		return stepRow{}, err
	}
	if err := checkStepVariables(m.sorted(in.Workflow), m.inputs[in.Workflow], in.ID, in.OutputFields, in.Yield); err != nil {
		return stepRow{}, err
	}
	m.now = m.now.Add(time.Minute)
	ts := pgtype.Timestamptz{Time: m.now, Valid: true}
	s := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: in.ID, WorkflowID: in.Workflow, Kind: in.Kind, Name: in.Name, Prompt: in.Prompt, SkillName: in.Skill,
		CallWorkflowID: in.CallWorkflow, InputMap: inputMapJSON(in.InputMap), ListPath: in.ListPath, Concurrency: concurrencyOf(in.Concurrency), JoinRule: joinRuleOf(in.JoinRule), OutputFields: outputFieldsJSON(in.OutputFields),
		ParentStepID: in.Parent, Yield: in.Yield, Position: int32(len(m.sorted(in.Workflow))), CreatedBy: in.Actor, UpdatedBy: in.Actor, CreatedAt: ts, UpdatedAt: ts}}
	s.Answers = m.answers(s.ID, nil, in.Answers)
	m.rows = append(m.rows, s)
	m.touched[in.Workflow] = in.Actor
	return s, nil
}

// answers is the answer list for entries: a kept id keeps its row, the rest are new.
func (m *memStepStore) answers(step pgtype.UUID, have []sqlc.WorkflowStepAnswer, in []answerIn) []sqlc.WorkflowStepAnswer {
	out := []sqlc.WorkflowStepAnswer{}
	for i, e := range in {
		id := e.ID
		if !id.Valid {
			id, _ = newUUID()
		}
		cond := deref(e.Condition)
		if e.Condition == nil {
			for _, h := range have {
				if h.ID == id {
					cond = h.Condition
				}
			}
		}
		out = append(out, sqlc.WorkflowStepAnswer{ID: id, StepID: step, Label: e.Label, Condition: cond, Position: int32(i)})
	}
	return out
}

func (m *memStepStore) Update(_ context.Context, in changeStepIn) (out stepRow, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Update"]; err != nil {
		return stepRow{}, err
	}
	if in.ReplaceBody && m.flows[in.Workflow] == in.Organization {
		if err := checkExpectBody(m.sorted(in.Workflow), in.ID, in.ExpectBody); err != nil {
			return stepRow{}, err
		}
		// The body goes first, as dropBody does in the transaction, and comes
		// back if the change is refused (IMM-3239).
		rows, links := append([]stepRow(nil), m.rows...), append([]sqlc.WorkflowStepLink(nil), m.links...)
		defer func() {
			if err != nil {
				m.rows, m.links = rows, links
			}
		}()
		for _, r := range m.sorted(in.Workflow) {
			if r.ParentStepID == in.ID {
				m.remove(in.Workflow, r.ID)
			}
		}
	}
	for i, s := range m.rows {
		if s.ID != in.ID || s.WorkflowID != in.Workflow || m.flows[s.WorkflowID] != in.Organization {
			continue
		}
		if m.taken(in.Workflow, in.Name, in.ID) {
			return stepRow{}, errStepNameTaken
		}
		var order []pgtype.UUID
		if in.Position != nil {
			var ids []pgtype.UUID
			for _, r := range m.sorted(in.Workflow) {
				ids = append(ids, r.ID)
			}
			var err error
			if order, err = moveOrder(ids, in.ID, *in.Position); err != nil {
				return stepRow{}, err
			}
		}
		if in.SetAnswers {
			have := map[pgtype.UUID]bool{}
			for _, a := range s.Answers {
				have[a.ID] = true
			}
			for _, e := range in.Answers {
				if e.ID.Valid && !have[e.ID] {
					return stepRow{}, errAnswerID
				}
			}
			s.Answers = m.answers(s.ID, s.Answers, in.Answers)
		}
		group, parent := s.GroupID, s.ParentStepID
		if in.SetGroup {
			if in.Group.Valid && !m.hasGroup(in.Workflow, in.Group) {
				return stepRow{}, errGroupNotFound
			}
			group = in.Group
		}
		if in.SetParent {
			parent = in.Parent
		}
		if err := checkStepScope(m.sorted(in.Workflow), in.ID, s.Kind, in.CallWorkflow, parent, group, in.Yield); err != nil {
			return stepRow{}, err
		}
		if err := checkStepVariables(m.sorted(in.Workflow), m.inputs[in.Workflow], in.ID, in.OutputFields, in.Yield); err != nil {
			return stepRow{}, err
		}
		moved := parent != s.ParentStepID
		if !s.ParentStepID.Valid && parent.Valid {
			m.reanchor(in.Workflow, in.ID)
		}
		s.GroupID, s.ParentStepID, s.Yield = group, parent, in.Yield
		m.now = m.now.Add(time.Minute)
		s.Name, s.Prompt, s.SkillName, s.UpdatedBy = in.Name, in.Prompt, in.Skill, in.Actor
		s.CallWorkflowID, s.InputMap, s.ListPath, s.Concurrency = in.CallWorkflow, inputMapJSON(in.InputMap), in.ListPath, concurrencyOf(in.Concurrency)
		s.JoinRule = joinRuleOf(in.JoinRule)
		s.OutputFields = outputFieldsJSON(in.OutputFields)
		s.UpdatedAt = pgtype.Timestamptz{Time: m.now, Valid: true}
		m.rows[i] = s
		if moved {
			m.dropCrossingLinks(in.Workflow, in.ID)
		}
		for pos, id := range order {
			for j := range m.rows {
				if m.rows[j].ID == id && m.rows[j].WorkflowID == in.Workflow {
					m.rows[j].Position = int32(pos)
				}
			}
		}
		m.touched[in.Workflow] = in.Actor
		for _, r := range m.rows {
			if r.ID == in.ID {
				return r, nil
			}
		}
	}
	return stepRow{}, errStepNotFound
}

// dropCrossingLinks removes the step's links whose ends are now in different
// scopes, as DeleteWorkflowStepLinksAcrossScopes does (IMM-3217). The caller
// holds mu.
func (m *memStepStore) dropCrossingLinks(wf, step pgtype.UUID) {
	parent := map[pgtype.UUID]pgtype.UUID{}
	for _, r := range m.rows {
		if r.WorkflowID == wf {
			parent[r.ID] = r.ParentStepID
		}
	}
	kept := m.links[:0:0]
	for _, l := range m.links {
		if l.WorkflowID == wf && (l.FromStepID == step || l.ToStepID == step) && l.ToStepID.Valid && parent[l.FromStepID] != parent[l.ToStepID] {
			continue
		}
		kept = append(kept, l)
	}
	m.links = kept
}

func (m *memStepStore) SetLayout(_ context.Context, org, wf pgtype.UUID, in []layoutIn) ([]stepRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.flows[wf] != org {
		return nil, errWorkflowNotFound
	}
	idx := map[pgtype.UUID]int{}
	for i, r := range m.rows {
		if r.WorkflowID == wf {
			idx[r.ID] = i
		}
	}
	for _, e := range in {
		if _, ok := idx[e.ID]; !ok {
			return nil, errLayoutStep
		}
	}
	for _, e := range in {
		m.rows[idx[e.ID]].CanvasX, m.rows[idx[e.ID]].CanvasY = pgtype.Float8{Float64: e.X, Valid: true}, pgtype.Float8{Float64: e.Y, Valid: true}
	}
	return m.sorted(wf), nil
}

func (m *memStepStore) Delete(_ context.Context, org, wf, id pgtype.UUID, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Delete"]; err != nil {
		return err
	}
	for _, s := range m.rows {
		if s.ID == id && s.WorkflowID == wf && m.flows[wf] == org {
			m.reanchor(wf, id)
			m.remove(wf, id)
			m.touched[wf] = actor
			return nil
		}
	}
	return errStepNotFound
}

// remove deletes the step with its body and their links and closes the gaps
// in the positions. The caller holds mu.
func (m *memStepStore) remove(wf, id pgtype.UUID) {
	// The body goes with its for-each, as the foreign key cascades
	// (IMM-3217), and so do the links of every removed step.
	gone := map[pgtype.UUID]bool{id: true}
	for grew := true; grew; {
		grew = false
		for _, r := range m.rows {
			if r.WorkflowID == wf && r.ParentStepID.Valid && gone[r.ParentStepID] && !gone[r.ID] {
				gone[r.ID], grew = true, true
			}
		}
	}
	kept := m.rows[:0:0]
	for _, r := range m.rows {
		if !gone[r.ID] {
			kept = append(kept, r)
		}
	}
	m.rows = kept
	links := m.links[:0:0]
	for _, l := range m.links {
		if !gone[l.FromStepID] && !(l.ToStepID.Valid && gone[l.ToStepID]) {
			links = append(links, l)
		}
	}
	m.links = links
	for pos, r := range m.sorted(wf) {
		for j := range m.rows {
			if m.rows[j].ID == r.ID {
				m.rows[j].Position = int32(pos)
			}
		}
	}
}

type stepRig struct {
	t      *testing.T
	store  *memStepStore
	api    *WorkflowStepAPI
	authz  *domainGrants
	h      http.Handler
	orgA   pgtype.UUID
	orgB   pgtype.UUID
	flowA  pgtype.UUID // in orgA
	flowA2 pgtype.UUID // in orgA, a second workflow
	flowB  pgtype.UUID // in orgB
}

func stepPerm(v Verb) Permission {
	return InOrganization(Permission{Resource: WorkflowSteps, Verb: v})
}

func newStepRig(t *testing.T) *stepRig {
	t.Helper()
	rig := &stepRig{t: t, authz: &domainGrants{}, store: &memStepStore{orgs: map[pgtype.UUID]bool{}, flows: map[pgtype.UUID]pgtype.UUID{}, touched: map[pgtype.UUID]string{}, now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}}
	mk := func(p *pgtype.UUID) {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		*p = id
	}
	for _, p := range []*pgtype.UUID{&rig.orgA, &rig.orgB, &rig.flowA, &rig.flowA2, &rig.flowB} {
		mk(p)
	}
	rig.store.orgs[rig.orgA], rig.store.orgs[rig.orgB] = true, true
	rig.store.flows[rig.flowA], rig.store.flows[rig.flowA2], rig.store.flows[rig.flowB] = rig.orgA, rig.orgA, rig.orgB
	log := zap.NewNop()
	rig.api = &WorkflowStepAPI{store: rig.store, log: log, options: fakeStepOptions{}}
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	a := rig.api
	reg := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	op := func(id, method, path string, v Verb, status int) Operation {
		return Operation{OperationID: id, Method: method, Path: path, Permission: stepPerm(v), DefaultStatus: status}
	}
	reg(Register(r, op("ls", http.MethodGet, WorkflowStepsPath, Read, 0), a.List))
	reg(Register(r, op("cs", http.MethodPost, WorkflowStepsPath, Create, http.StatusCreated), a.Create))
	reg(Register(r, op("gs", http.MethodGet, WorkflowStepPath, Read, 0), a.Get))
	reg(Register(r, op("so", http.MethodGet, WorkflowStepOptionsPath, Patch, 0), a.Options))
	reg(Register(r, op("ps", http.MethodPatch, WorkflowStepPath, Patch, 0), a.Patch))
	reg(Register(r, op("xs", http.MethodDelete, WorkflowStepPath, Delete, 0), a.Delete))
	linkOp := func(id, method, path string, perm Permission, status int) Operation {
		return Operation{OperationID: id, Method: method, Path: path, Permission: perm, DefaultStatus: status}
	}
	reg(Register(r, op("lg", http.MethodGet, WorkflowGroupsPath, Read, 0), a.ListGroups))
	reg(Register(r, op("cg", http.MethodPost, WorkflowGroupsPath, Create, http.StatusCreated), a.CreateGroup))
	reg(Register(r, op("pg", http.MethodPatch, WorkflowGroupPath, Patch, 0), a.PatchGroup))
	reg(Register(r, op("xg", http.MethodDelete, WorkflowGroupPath, Delete, 0), a.DeleteGroup))
	reg(Register(r, linkOp("ll", http.MethodGet, WorkflowLinksPath, stepPerm(Read), 0), a.ListLinks))
	reg(Register(r, linkOp("cl", http.MethodPost, WorkflowLinksPath, linkPerm(Create), http.StatusCreated), a.CreateLink))
	reg(Register(r, linkOp("xl", http.MethodDelete, WorkflowLinkPath, linkPerm(Delete), 0), a.DeleteLink))
	rig.grant(rig.orgA, Read, Create, Patch, Delete)
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *stepRig) grant(org pgtype.UUID, verbs ...Verb) {
	out := map[string]bool{}
	for _, v := range verbs {
		out["|"+organizationDomainOf(uuidString(org))+"|"+string(WorkflowSteps)+"|"+string(v)] = true
		if v == Create || v == Delete {
			out["|"+organizationDomainOf(uuidString(org))+"|"+string(WorkflowLink)+"|"+string(v)] = true
		}
	}
	rig.authz.setScoped(out)
}

func (rig *stepRig) path(org, wf pgtype.UUID, id string) string {
	p := "/api/v1/orgs/" + uuidString(org) + "/workflows/" + uuidString(wf) + "/steps"
	if id != "" {
		p += "/" + id
	}
	return p
}

func (rig *stepRig) send(method, path string, body any) *httptest.ResponseRecorder {
	rig.t.Helper()
	var rd *strings.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			rig.t.Fatal(err)
		}
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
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

func (rig *stepRig) want(rec *httptest.ResponseRecorder, code int) {
	rig.t.Helper()
	if rec.Code != code {
		rig.t.Fatalf("status %d, want %d: %s", rec.Code, code, rec.Body)
	}
}

func decodeStep(t *testing.T, body string) WorkflowStep {
	t.Helper()
	var out struct {
		Step WorkflowStep `json:"step"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out.Step
}

func (rig *stepRig) add(wf pgtype.UUID, body map[string]any) WorkflowStep {
	rig.t.Helper()
	rec := rig.send(http.MethodPost, rig.path(rig.orgA, wf, ""), body)
	rig.want(rec, http.StatusCreated)
	return decodeStep(rig.t, rec.Body.String())
}

// names is the workflow's step names in list order, over the API.
func (rig *stepRig) names(wf pgtype.UUID) string {
	rig.t.Helper()
	rec := rig.send(http.MethodGet, rig.path(rig.orgA, wf, ""), nil)
	rig.want(rec, http.StatusOK)
	var out struct {
		Steps []WorkflowStep `json:"steps"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		rig.t.Fatal(err)
	}
	var n []string
	for i, s := range out.Steps {
		if s.Position != i {
			rig.t.Errorf("step %s has position %d at index %d: positions must be dense", s.Name, s.Position, i)
		}
		n = append(n, s.Name)
	}
	return strings.Join(n, ",")
}

func TestWorkflowStepCRUD(t *testing.T) {
	rig := newStepRig(t)
	s := rig.add(rig.flowA, map[string]any{"name": "  Code  ", "prompt": "write it", "answers": lab(" done ", "stuck"), "skill": "issue-flow"})
	if s.Name != "Code" || s.Prompt != "write it" || labels(s.Answers) != "done|stuck" || s.Skill != "issue-flow" ||
		s.Position != 0 || s.WorkflowID != uuidString(rig.flowA) || s.CreatedBy != testSub || s.UpdatedBy != testSub || s.ID == "" || s.CreatedAt.IsZero() {
		t.Fatalf("created = %+v (trimmed name and answers, skill kept, first position, caller recorded)", s)
	}
	// A step with only a name: empty prompt, an empty array (not null) of answers, no skill.
	rec := rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "Check"})
	rig.want(rec, http.StatusCreated)
	if !strings.Contains(rec.Body.String(), `"answers":[]`) || !strings.Contains(rec.Body.String(), `"skill":""`) {
		t.Errorf("bare step = %s, want an empty answers array and an empty skill", rec.Body)
	}
	rig.add(rig.flowA, map[string]any{"name": "Ship"})
	if got := rig.names(rig.flowA); got != "Code,Check,Ship" {
		t.Fatalf("order = %s, want appended in order", got)
	}
	// The same name in another case is the same name; another workflow may have it.
	rig.want(rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "CODE"}), http.StatusConflict)
	rig.add(rig.flowA2, map[string]any{"name": "Code"})

	rec = rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, s.ID), nil)
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); got.ID != s.ID || got.Name != "Code" {
		t.Errorf("get = %+v", got)
	}

	// PATCH changes only what is sent.
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"name": "Build"})
	rig.want(rec, http.StatusOK)
	got := decodeStep(t, rec.Body.String())
	if got.Name != "Build" || got.Prompt != "write it" || labels(got.Answers) != "done|stuck" || got.Skill != "issue-flow" || !got.UpdatedAt.After(s.UpdatedAt) {
		t.Errorf("rename = %+v, want the rest kept and updated_at moved", got)
	}
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"answers": lab("ok")})
	rig.want(rec, http.StatusOK)
	if got = decodeStep(t, rec.Body.String()); labels(got.Answers) != "ok" || got.Name != "Build" {
		t.Errorf("answers = %+v, want the list replaced and the name kept", got)
	}
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"answers": lab()})
	rig.want(rec, http.StatusOK)
	if got = decodeStep(t, rec.Body.String()); len(got.Answers) != 0 || !strings.Contains(rec.Body.String(), `"answers":[]`) {
		t.Errorf("an empty list = %s, want no answers as an array", rec.Body)
	}
	for _, clear := range []any{nil, ""} {
		rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"prompt": "p", "skill": "some-skill"}), http.StatusOK)
		rec = rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"prompt": clear, "skill": clear})
		rig.want(rec, http.StatusOK)
		if got = decodeStep(t, rec.Body.String()); got.Prompt != "" || got.Skill != "" {
			t.Errorf("clearing with %v left prompt %q skill %q", clear, got.Prompt, got.Skill)
		}
	}
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{})
	rig.want(rec, http.StatusOK)
	// A rename onto another step's name is 409; onto its own in another case is fine.
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"name": "SHIP"}), http.StatusConflict)
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"name": "BUILD"}), http.StatusOK)

	// Delete closes the gap.
	rig.want(rig.send(http.MethodDelete, rig.path(rig.orgA, rig.flowA, s.ID), nil), http.StatusNoContent)
	if got := rig.names(rig.flowA); got != "Check,Ship" {
		t.Errorf("after delete = %s, want Check,Ship at positions 0 and 1", got)
	}
	rig.want(rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, s.ID), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodDelete, rig.path(rig.orgA, rig.flowA, s.ID), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"name": "x"}), http.StatusNotFound)
	if got := rig.names(rig.flowA2); got != "Code" {
		t.Errorf("the other workflow = %s, want untouched", got)
	}
}

func TestWorkflowStepListIsAnArrayWhenEmpty(t *testing.T) {
	rig := newStepRig(t)
	rec := rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, ""), nil)
	rig.want(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"steps":[]`) {
		t.Errorf("empty list = %s, want an empty array and not null", rec.Body)
	}
}

func TestWorkflowStepMove(t *testing.T) {
	rig := newStepRig(t)
	var ids []string
	for _, n := range []string{"a", "b", "c", "d"} {
		ids = append(ids, rig.add(rig.flowA, map[string]any{"name": n}).ID)
	}
	rig.add(rig.flowA2, map[string]any{"name": "other"})
	move := func(id string, to int) *httptest.ResponseRecorder {
		return rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, id), map[string]any{"position": to})
	}
	byName := map[string]string{"a": ids[0], "b": ids[1], "c": ids[2], "d": ids[3]}
	for _, c := range []struct {
		name string
		to   int
		want string
	}{
		{"d", 0, "d,a,b,c"}, {"d", 3, "a,b,c,d"}, {"a", 1, "b,a,c,d"}, {"c", 2, "b,a,c,d"}, {"b", 3, "a,c,d,b"},
	} {
		rec := move(byName[c.name], c.to)
		rig.want(rec, http.StatusOK)
		if got := decodeStep(t, rec.Body.String()); got.Position != c.to {
			t.Errorf("moving %s to %d answered position %d", c.name, c.to, got.Position)
		}
		if got := rig.names(rig.flowA); got != c.want {
			t.Errorf("moving %s to %d = %s, want %s", c.name, c.to, got, c.want)
		}
	}
	// A move together with a rename changes both.
	rec := rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, byName["a"]), map[string]any{"position": 0, "name": "z"})
	rig.want(rec, http.StatusOK)
	if got := rig.names(rig.flowA); got != "z,c,d,b" {
		t.Errorf("move and rename = %s, want z,c,d,b", got)
	}
	// Out of range or null is 422 and changes nothing.
	for _, to := range []any{-1, 4, 99, nil} {
		before := rig.names(rig.flowA)
		if rec := rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, ids[0]), map[string]any{"position": to}); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("position %v: %d %s, want 422", to, rec.Code, rec.Body)
		}
		if after := rig.names(rig.flowA); after != before {
			t.Errorf("a refused move changed the order: %s -> %s", before, after)
		}
	}
	if got := rig.names(rig.flowA2); got != "other" {
		t.Errorf("another workflow = %s", got)
	}
}

func TestWorkflowStepValidation(t *testing.T) {
	rig := newStepRig(t)
	keep := rig.add(rig.flowA, map[string]any{"name": "keep", "answers": lab("yes")})
	long := func(n int) string { return strings.Repeat("a", n) }
	bad := map[string]map[string]any{
		"missing name":      {"prompt": "x"},
		"blank name":        {"name": "   "},
		"101 characters":    {"name": long(101)},
		"101 wide runes":    {"name": strings.Repeat("é", 101)},
		"prompt 20001":      {"name": "ok", "prompt": long(20001)},
		"Any":               {"name": "ok", "answers": lab("Any")},
		"any lower":         {"name": "ok", "answers": lab("x", "any")},
		"ANY padded":        {"name": "ok", "answers": lab("  ANY ")},
		"duplicate":         {"name": "ok", "answers": lab("Yes", "no", "yes")},
		"duplicate padded":  {"name": "ok", "answers": lab("yes", " YES ")},
		"blank answer":      {"name": "ok", "answers": lab("yes", "  ")},
		"answer 51":         {"name": "ok", "answers": lab(long(51))},
		"21 answers":        {"name": "ok", "answers": manyAnswers(21)},
		"skill uppercase":   {"name": "ok", "skill": "Issue-Flow"},
		"skill space":       {"name": "ok", "skill": "issue flow"},
		"skill double dash": {"name": "ok", "skill": "a--b"},
		"skill 65":          {"name": "ok", "skill": long(65)},
	}
	for name, body := range bad {
		if rec := rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("create %s: %d %s, want 422", name, rec.Code, rec.Body)
		}
	}
	for name, body := range map[string]map[string]any{
		"blank name":    {"name": " "},
		"null name":     {"name": nil},
		"null answers":  {"answers": nil},
		"Any":           {"answers": lab("Any")},
		"duplicate":     {"answers": lab("a", "A")},
		"skill":         {"skill": "Bad Name"},
		"prompt 20001":  {"prompt": long(20001)},
		"21 answers":    {"answers": manyAnswers(21)},
		"answer 51":     {"answers": lab(long(51))},
		"101 chars":     {"name": long(101)},
		"position null": {"position": nil},
	} {
		if rec := rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, keep.ID), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("patch %s: %d %s, want 422", name, rec.Code, rec.Body)
		}
	}
	// "Any" has its own, informative refusal.
	rec := rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "ok", "answers": lab("any")})
	if !strings.Contains(rec.Body.String(), "reserved") {
		t.Errorf("Any refusal = %s, want it to say the name is reserved", rec.Body)
	}
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, keep.ID), map[string]any{"name": nil})
	if !strings.Contains(rec.Body.String(), "left out but not null") {
		t.Errorf("null name = %s", rec.Body)
	}
	// Nothing above changed anything.
	if got := decodeStep(t, rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, keep.ID), nil).Body.String()); got.Name != "keep" || labels(got.Answers) != "yes" {
		t.Errorf("a refused call changed it: %+v", got)
	}
	if got := rig.names(rig.flowA); got != "keep" {
		t.Errorf("a refused create added a step: %s", got)
	}
	// Controls: the limits themselves, counted in characters, and answers near "Any".
	rig.want(rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{
		"name": strings.Repeat("é", 100), "prompt": strings.Repeat("p", 20000), "skill": long(64),
		"answers": append(manyAnswers(19), map[string]any{"label": strings.Repeat("é", 50)}),
	}), http.StatusCreated)
	rig.want(rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "near", "answers": lab("Anyone", "many", "Any thing")}), http.StatusCreated)
}

// lab is answers as the API takes them: new entries with these labels.
func lab(labels ...string) []map[string]any {
	out := []map[string]any{}
	for _, l := range labels {
		out = append(out, map[string]any{"label": l})
	}
	return out
}

// labels is a step's answer labels, joined.
func labels(a []StepAnswer) string {
	var out []string
	for _, x := range a {
		out = append(out, x.Label)
	}
	return strings.Join(out, "|")
}

func manyAnswers(n int) []map[string]any {
	var l []string
	for i := 0; i < n; i++ {
		l = append(l, "answer "+strings.Repeat("x", i))
	}
	return lab(l...)
}

func TestWorkflowStepIsolation(t *testing.T) {
	rig := newStepRig(t)
	s := rig.add(rig.flowA, map[string]any{"name": "mine"})
	rig.grant(rig.orgB, Read, Create, Patch, Delete)
	// Another organization's route does not find the workflow, so no step of it.
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, rig.path(rig.orgB, rig.flowA, ""), nil},
		{http.MethodPost, rig.path(rig.orgB, rig.flowA, ""), map[string]any{"name": "x"}},
		{http.MethodGet, rig.path(rig.orgB, rig.flowA, s.ID), nil},
		{http.MethodPatch, rig.path(rig.orgB, rig.flowA, s.ID), map[string]any{"name": "stolen"}},
		{http.MethodDelete, rig.path(rig.orgB, rig.flowA, s.ID), nil},
		// Org B's own workflow, org A's step id.
		{http.MethodGet, rig.path(rig.orgB, rig.flowB, s.ID), nil},
		{http.MethodPatch, rig.path(rig.orgB, rig.flowB, s.ID), map[string]any{"name": "stolen"}},
		{http.MethodDelete, rig.path(rig.orgB, rig.flowB, s.ID), nil},
	} {
		if rec := rig.send(c.method, c.path, c.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d %s, want 404", c.method, c.path, rec.Code, rec.Body)
		}
	}
	// Another workflow of the same organization does not find the step either.
	rig.grant(rig.orgA, Read, Create, Patch, Delete)
	for _, c := range []struct {
		method string
		body   any
	}{{http.MethodGet, nil}, {http.MethodPatch, map[string]any{"name": "stolen"}}, {http.MethodDelete, nil}} {
		if rec := rig.send(c.method, rig.path(rig.orgA, rig.flowA2, s.ID), c.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s through another workflow: %d, want 404", c.method, rec.Code)
		}
	}
	// A position move through another workflow reorders nothing.
	if got := rig.names(rig.flowA); got != "mine" {
		t.Errorf("after the refused calls: %s", got)
	}
	if got := decodeStep(t, rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, s.ID), nil).Body.String()); got.Name != "mine" || got.UpdatedBy != testSub {
		t.Errorf("another route changed the step: %+v", got)
	}
	// An unknown workflow, a malformed id, an unknown organization and the install organization.
	ghost, _ := newUUID()
	rig.want(rig.send(http.MethodGet, rig.path(rig.orgA, ghost, ""), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, "not-a-uuid"), nil), http.StatusUnprocessableEntity)
	rig.want(rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, uuidString(ghost)), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodGet, "/api/v1/orgs/"+uuidString(rig.orgA)+"/workflows/not-a-uuid/steps", nil), http.StatusUnprocessableEntity)
	rig.authz.setScoped(map[string]bool{
		"|" + organizationDomainOf(uuidString(ghost)) + "|WorkflowSteps|Read":                      true,
		"|" + organizationDomainOf("00000000-0000-4000-8000-000000000001") + "|WorkflowSteps|Read": true,
	})
	rig.want(rig.send(http.MethodGet, rig.path(ghost, rig.flowA, ""), nil), http.StatusNotFound)
	if _, _, err := rig.api.route(context.Background(), "garbage", uuidString(rig.flowA)); err == nil || !strings.Contains(err.Error(), "no such organization") {
		t.Errorf("route(garbage) = %v, want 404", err)
	}
	if _, err := parseStepID("nope"); err == nil {
		t.Error("a malformed step id parsed")
	}
}

func TestWorkflowStepPermissionsPerVerb(t *testing.T) {
	rig := newStepRig(t)
	s := rig.add(rig.flowA, map[string]any{"name": "target"})
	type call struct {
		verb   Verb
		method string
		path   string
		body   any
		ok     int
	}
	calls := []call{
		{Read, http.MethodGet, rig.path(rig.orgA, rig.flowA, ""), nil, http.StatusOK},
		{Read, http.MethodGet, rig.path(rig.orgA, rig.flowA, s.ID), nil, http.StatusOK},
		{Create, http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "fresh"}, http.StatusCreated},
		{Patch, http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"name": "renamed"}, http.StatusOK},
		{Delete, http.MethodDelete, rig.path(rig.orgA, rig.flowA, s.ID), nil, http.StatusNoContent},
	}
	all := []Verb{Read, Create, Patch, Delete}
	snap := func() string {
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		var out []string
		for _, r := range rig.store.rows {
			out = append(out, r.Name+"/"+r.UpdatedBy)
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	for _, c := range calls {
		for _, held := range all {
			rig.grant(rig.orgA, held)
			before := snap()
			rec := rig.send(c.method, c.path, c.body)
			if held == c.verb {
				if rec.Code != c.ok {
					t.Errorf("%s %s with only %s: %d %s, want %d", c.method, c.path, held, rec.Code, rec.Body, c.ok)
				}
				continue
			}
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s with only %s: %d, want 403", c.method, c.path, held, rec.Code)
			}
			if after := snap(); after != before {
				t.Errorf("%s %s with only %s changed the store: %s -> %s", c.method, c.path, held, before, after)
			}
		}
		// The Workflows verbs of the same organization are not step verbs.
		rig.authz.setScoped(map[string]bool{
			"|" + organizationDomainOf(uuidString(rig.orgA)) + "|Workflows|Read": true, "|" + organizationDomainOf(uuidString(rig.orgA)) + "|Workflows|Create": true,
			"|" + organizationDomainOf(uuidString(rig.orgA)) + "|Workflows|Patch": true, "|" + organizationDomainOf(uuidString(rig.orgA)) + "|Workflows|Delete": true,
		})
		if rec := rig.send(c.method, c.path, c.body); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with Workflows verbs only: %d, want 403", c.method, c.path, rec.Code)
		}
		rig.grant(rig.orgB, all...)
		if rec := rig.send(c.method, c.path, c.body); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with grants only in another organization: %d, want 403", c.method, c.path, rec.Code)
		}
	}
	if got := snap(); got != "fresh/"+testSub {
		t.Errorf("final store = %q, want only fresh", got)
	}
	rec := httptest.NewRecorder()
	rig.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, rig.path(rig.orgA, rig.flowA, ""), nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("no session: %d, want 401", rec.Code)
	}
}

func TestWorkflowStepHandlersRefuseATokenAndNeedASession(t *testing.T) {
	rig := newStepRig(t)
	s := rig.add(rig.flowA, map[string]any{"name": "target"})
	org, wf, id := uuidString(rig.orgA), uuidString(rig.flowA), s.ID
	tok := context.WithValue(context.Background(), tokenKey{}, &Token{ID: "t1", Name: "bot", ProjectID: "p1"})
	calls := map[string]func(ctx context.Context) error{
		"list": func(ctx context.Context) error {
			_, err := rig.api.List(ctx, &WorkflowStepsInput{OrgID: org, WorkflowID: wf})
			return err
		},
		"get": func(ctx context.Context) error {
			_, err := rig.api.Get(ctx, &WorkflowStepInput{OrgID: org, WorkflowID: wf, StepID: id})
			return err
		},
		"create": func(ctx context.Context) error {
			_, err := rig.api.Create(ctx, &CreateWorkflowStepInput{OrgID: org, WorkflowID: wf})
			return err
		},
		"patch": func(ctx context.Context) error {
			_, err := rig.api.Patch(ctx, &PatchWorkflowStepInput{OrgID: org, WorkflowID: wf, StepID: id})
			return err
		},
		"delete": func(ctx context.Context) error {
			_, err := rig.api.Delete(ctx, &WorkflowStepInput{OrgID: org, WorkflowID: wf, StepID: id})
			return err
		},
	}
	for name, call := range calls {
		if err := call(tok); err == nil || !strings.Contains(err.Error(), "cannot") {
			t.Errorf("%s with a token: %v, want a refusal", name, err)
		}
		if name != "list" && name != "get" {
			if err := call(context.Background()); err == nil || !strings.Contains(err.Error(), "signed-in") {
				t.Errorf("%s without a session: %v, want the signed-in refusal", name, err)
			}
		}
	}
	if len(rig.store.rows) != 1 || rig.store.rows[0].Name != "target" {
		t.Errorf("a refused call reached the store: %+v", rig.store.rows)
	}
}

func TestWorkflowStepStoreFailureIs500AndHidesTheCause(t *testing.T) {
	rig := newStepRig(t)
	s := rig.add(rig.flowA, map[string]any{"name": "a"})
	rig.add(rig.flowA, map[string]any{"name": "b"})
	rig.store.fail = map[string]error{}
	for _, c := range []struct {
		fails, method, path string
		body                any
	}{
		{"List", http.MethodGet, rig.path(rig.orgA, rig.flowA, ""), nil},
		{"Get", http.MethodGet, rig.path(rig.orgA, rig.flowA, s.ID), nil},
		{"Create", http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "new"}},
		{"Get", http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"name": "new"}},
		{"Update", http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"name": "new"}},
		{"Delete", http.MethodDelete, rig.path(rig.orgA, rig.flowA, s.ID), nil},
		{"GetOrganization", http.MethodGet, rig.path(rig.orgA, rig.flowA, ""), nil},
		{"GetWorkflow", http.MethodGet, rig.path(rig.orgA, rig.flowA, ""), nil},
	} {
		rig.store.fail[c.fails] = errors.New("secret connection string")
		rec := rig.send(c.method, c.path, c.body)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s %s failing %s: %d %s, want a 500 that hides the cause", c.method, c.path, c.fails, rec.Code, rec.Body)
		}
		delete(rig.store.fail, c.fails)
	}
}

func TestNewWorkflowStepAPIWithoutAPool(t *testing.T) {
	a := NewWorkflowStepAPI(nil, nil)
	if a == nil || a.store != nil || a.log == nil {
		t.Errorf("NewWorkflowStepAPI(nil, nil) = %+v", a)
	}
}

func TestStepErrMapsTheStoreErrors(t *testing.T) {
	if stepErr(nil) != nil {
		t.Error("nil mapped to an error")
	}
	if !errors.Is(stepErr(pgx.ErrNoRows), errStepNotFound) {
		t.Error("no rows is not a missing step")
	}
	if got := stepErr(errors.New("x")); got == nil || errors.Is(got, errStepNotFound) {
		t.Errorf("an unknown error became %v", got)
	}
}

// Answers have stable ids (IMM-2029): links between steps (IMM-2030) key on
// them, so a rename must keep the id and a removed answer's id must be gone.
func TestWorkflowStepAnswerIDs(t *testing.T) {
	rig := newStepRig(t)
	s := rig.add(rig.flowA, map[string]any{"name": "Review", "answers": lab("clean", "blocking", "unsure")})
	if len(s.Answers) != 3 || s.Answers[0].ID == "" || s.Answers[0].ID == s.Answers[1].ID {
		t.Fatalf("created answers = %+v, want three with distinct ids", s.Answers)
	}
	clean, blocking, unsure := s.Answers[0], s.Answers[1], s.Answers[2]
	patch := func(answers any) *httptest.ResponseRecorder {
		return rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"answers": answers})
	}
	entry := func(a StepAnswer, label string) map[string]any { return map[string]any{"id": a.ID, "label": label} }
	// A rename keeps the id; a reorder keeps ids; a new entry gets a new id; an id left out is gone.
	rec := patch([]map[string]any{entry(blocking, "has blockers"), entry(clean, "clean"), {"label": "partly"}})
	rig.want(rec, http.StatusOK)
	got := decodeStep(t, rec.Body.String()).Answers
	if len(got) != 3 || got[0].ID != blocking.ID || got[0].Label != "has blockers" || got[1].ID != clean.ID || got[1].Label != "clean" {
		t.Fatalf("after rename and reorder = %+v, want blocking's id under its new label first, then clean's", got)
	}
	if got[2].Label != "partly" || got[2].ID == "" || got[2].ID == unsure.ID {
		t.Errorf("new entry = %+v, want a fresh id", got[2])
	}
	for _, a := range got {
		if a.ID == unsure.ID {
			t.Errorf("the removed answer's id %s is still there", unsure.ID)
		}
	}
	// Two answers may swap labels.
	rec = patch([]map[string]any{entry(got[0], "clean"), entry(got[1], "has blockers")})
	rig.want(rec, http.StatusOK)
	swapped := decodeStep(t, rec.Body.String()).Answers
	if len(swapped) != 2 || swapped[0].ID != blocking.ID || swapped[0].Label != "clean" || swapped[1].ID != clean.ID {
		t.Errorf("after the swap = %+v", swapped)
	}
	// The removed answer's id is not the step's any more: 422, and nothing changes.
	for name, body := range map[string]any{
		"a removed id":        []map[string]any{entry(unsure, "unsure")},
		"another step's id":   []map[string]any{{"id": uuidString(rig.flowA), "label": "x"}},
		"a malformed id":      []map[string]any{{"id": "nope", "label": "x"}},
		"the same id twice":   []map[string]any{entry(clean, "a"), entry(clean, "b")},
		"a renamed Any":       []map[string]any{entry(clean, "any")},
		"a rename onto other": []map[string]any{entry(clean, "HAS BLOCKERS"), entry(blocking, "has blockers")},
	} {
		if rec := patch(body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s, want 422", name, rec.Code, rec.Body)
		}
	}
	if now := decodeStep(t, rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, s.ID), nil).Body.String()).Answers; labels(now) != "clean|has blockers" {
		t.Errorf("refused patches changed the answers: %s", labels(now))
	}
	// A new step takes no id: it has no answers yet.
	if rec := rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "fresh", "answers": []map[string]any{{"id": clean.ID, "label": "x"}}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("an id on create: %d, want 422", rec.Code)
	}
	// Omitting answers keeps them with their ids; an empty list removes every one.
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"name": "Review 2"}), http.StatusOK)
	if now := decodeStep(t, rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, s.ID), nil).Body.String()).Answers; len(now) != 2 || now[0].ID != blocking.ID {
		t.Errorf("a patch without answers changed them: %+v", now)
	}
	rec = patch([]map[string]any{})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()).Answers; len(got) != 0 || !strings.Contains(rec.Body.String(), `"answers":[]`) {
		t.Errorf("an empty list = %s", rec.Body)
	}
}

// A NUL character is a 422, not the driver's 500 (IMM-2029).
func TestWorkflowStepNULIs422(t *testing.T) {
	rig := newStepRig(t)
	keep := rig.add(rig.flowA, map[string]any{"name": "keep"})
	for name, body := range map[string]map[string]any{
		"name": {"name": "a\u0000b"}, "prompt": {"name": "ok", "prompt": "a\u0000b"}, "answer": {"name": "ok", "answers": lab("a\u0000b")},
	} {
		if rec := rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), body); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "NUL") {
			t.Errorf("create with a NUL in the %s: %d %s, want a 422 naming it", name, rec.Code, rec.Body)
		}
	}
	for name, body := range map[string]map[string]any{
		"name": {"name": "a\u0000b"}, "prompt": {"prompt": "a\u0000b"}, "answer": {"answers": lab("a\u0000b")},
	} {
		if rec := rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, keep.ID), body); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "NUL") {
			t.Errorf("patch with a NUL in the %s: %d %s, want a 422 naming it", name, rec.Code, rec.Body)
		}
	}
}

// Every step write names the person who made it on the workflow, so the
// workflow's updated_by moves with its steps.
func TestWorkflowStepWritesTouchTheWorkflow(t *testing.T) {
	rig := newStepRig(t)
	s := rig.add(rig.flowA, map[string]any{"name": "a"})
	if rig.store.touched[rig.flowA] != testSub {
		t.Errorf("create did not touch the workflow: %v", rig.store.touched)
	}
	rig.store.touched = map[pgtype.UUID]string{}
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"name": "b"}), http.StatusOK)
	if rig.store.touched[rig.flowA] != testSub {
		t.Error("patch did not touch the workflow")
	}
	rig.store.touched = map[pgtype.UUID]string{}
	rig.want(rig.send(http.MethodDelete, rig.path(rig.orgA, rig.flowA, s.ID), nil), http.StatusNoContent)
	if rig.store.touched[rig.flowA] != testSub {
		t.Error("delete did not touch the workflow")
	}
}
