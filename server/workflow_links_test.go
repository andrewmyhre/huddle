package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow links API (IMM-2030) over the in-memory store of
// workflow_steps_test.go, and the graph checker. The SQL (unique outputs,
// cross-workflow keys, cascades, organization predicates) is
// workflow_links_db_test.go's.

func linkPerm(v Verb) Permission {
	return InOrganization(Permission{Resource: WorkflowLink, Verb: v})
}

func (m *memStepStore) Graph(_ context.Context, org, wf pgtype.UUID) (workflowGraph, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Graph"]; err != nil {
		return workflowGraph{}, err
	}
	g := workflowGraph{}
	if m.flows[wf] != org {
		return g, nil
	}
	g.Steps = m.sorted(wf)
	for _, l := range m.links {
		if l.WorkflowID == wf {
			g.Links = append(g.Links, l)
		}
	}
	return g, nil
}

func (m *memStepStore) CreateLink(_ context.Context, in createLinkIn) (sqlc.WorkflowStepLink, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["CreateLink"]; err != nil {
		return sqlc.WorkflowStepLink{}, err
	}
	if m.flows[in.Workflow] != in.Organization {
		return sqlc.WorkflowStepLink{}, errWorkflowNotFound
	}
	if err := checkLinkEnds(m.sorted(in.Workflow), in); err != nil {
		return sqlc.WorkflowStepLink{}, err
	}
	kept := m.links[:0:0]
	var have []sqlc.WorkflowStepLink
	for _, l := range m.links {
		if l.FromStepID == in.From && l.AnswerID == in.Answer {
			have = append(have, l)
			if in.Add {
				kept = append(kept, l)
			}
		} else {
			kept = append(kept, l)
		}
	}
	if in.Add {
		if err := checkAddLink(have, in.To); err != nil {
			return sqlc.WorkflowStepLink{}, err
		}
	}
	l := sqlc.WorkflowStepLink{ID: in.ID, WorkflowID: in.Workflow, FromStepID: in.From, AnswerID: in.Answer, ToStepID: in.To, CreatedBy: in.Actor}
	m.links = append(kept, l)
	m.touched[in.Workflow] = in.Actor
	return l, nil
}

func (m *memStepStore) DeleteLink(_ context.Context, org, wf, id pgtype.UUID, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["DeleteLink"]; err != nil {
		return err
	}
	for i, l := range m.links {
		if l.ID == id && l.WorkflowID == wf && m.flows[wf] == org {
			m.links = append(m.links[:i], m.links[i+1:]...)
			m.touched[wf] = actor
			return nil
		}
	}
	return errLinkNotFound
}

func (rig *stepRig) linkPath(org, wf pgtype.UUID, id string) string {
	p := "/api/v1/orgs/" + uuidString(org) + "/workflows/" + uuidString(wf) + "/links"
	if id != "" {
		p += "/" + id
	}
	return p
}

type linkListed struct {
	Links      []WorkflowStepLink `json:"links"`
	Validation WorkflowValidation `json:"validation"`
}

func (rig *stepRig) listLinks(wf pgtype.UUID) linkListed {
	rig.t.Helper()
	rec := rig.send(http.MethodGet, rig.linkPath(rig.orgA, wf, ""), nil)
	rig.want(rec, http.StatusOK)
	var out linkListed
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		rig.t.Fatal(err)
	}
	return out
}

// link sets a link over the API: answer "" is Any, to "" is End.
func (rig *stepRig) link(wf pgtype.UUID, from, answer, to string) *struct{ Link WorkflowStepLink } {
	rig.t.Helper()
	body := map[string]any{"from_step_id": from}
	if answer != "" {
		body["answer_id"] = answer
	}
	if to != "" {
		body["to_step_id"] = to
	}
	rec := rig.send(http.MethodPost, rig.linkPath(rig.orgA, wf, ""), body)
	rig.want(rec, http.StatusCreated)
	var out struct{ Link WorkflowStepLink }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		rig.t.Fatal(err)
	}
	return &out
}

func TestWorkflowLinkCreateListDelete(t *testing.T) {
	rig := newStepRig(t)
	a := rig.add(rig.flowA, map[string]any{"name": "a", "answers": lab("yes", "no")})
	b := rig.add(rig.flowA, map[string]any{"name": "b"})

	empty := rig.listLinks(rig.flowA)
	if empty.Links == nil || len(empty.Links) != 0 {
		t.Errorf("no links must list as an empty array, got %#v", empty.Links)
	}
	if empty.Validation.Warnings == nil || len(empty.Validation.Warnings) != 1 || empty.Validation.Warnings[0].Kind != warnUnreachable || empty.Validation.OK {
		t.Errorf("unlinked outputs end the run, so only b is unreachable, and warnings is an array: %+v", empty.Validation)
	}

	toB := rig.link(rig.flowA, a.ID, a.Answers[0].ID, b.ID).Link
	if toB.FromStepID != a.ID || toB.AnswerID == nil || *toB.AnswerID != a.Answers[0].ID || toB.ToStepID == nil || *toB.ToStepID != b.ID || toB.CreatedBy != testSub || toB.WorkflowID != uuidString(rig.flowA) {
		t.Errorf("link = %+v", toB)
	}
	anyLink := rig.link(rig.flowA, a.ID, "", "").Link
	if anyLink.AnswerID != nil || anyLink.ToStepID != nil {
		t.Errorf("an Any link to End must show null answer and target: %+v", anyLink)
	}
	if got := rig.listLinks(rig.flowA); len(got.Links) != 2 {
		t.Fatalf("links = %d, want 2", len(got.Links))
	}
	if rig.store.touched[rig.flowA] != testSub {
		t.Error("a link write must touch the workflow")
	}

	// Linking an output again replaces the link: still one per output.
	again := rig.link(rig.flowA, a.ID, a.Answers[0].ID, "").Link
	if again.ID == toB.ID || again.ToStepID != nil {
		t.Errorf("replacement = %+v", again)
	}
	if got := rig.listLinks(rig.flowA); len(got.Links) != 2 {
		t.Errorf("a relink must replace, links = %d, want 2", len(got.Links))
	}

	rig.want(rig.send(http.MethodDelete, rig.linkPath(rig.orgA, rig.flowA, again.ID), nil), http.StatusNoContent)
	if got := rig.listLinks(rig.flowA); len(got.Links) != 1 {
		t.Errorf("after delete links = %d, want 1", len(got.Links))
	}
	rig.want(rig.send(http.MethodDelete, rig.linkPath(rig.orgA, rig.flowA, again.ID), nil), http.StatusNotFound)
	ghost, _ := newUUID()
	rig.want(rig.send(http.MethodDelete, rig.linkPath(rig.orgA, rig.flowA, uuidString(ghost)), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodDelete, rig.linkPath(rig.orgA, rig.flowA, "not-a-uuid"), nil), http.StatusUnprocessableEntity)
	if _, err := rig.api.DeleteLink(withSession(), &WorkflowLinkInput{OrgID: uuidString(rig.orgA), WorkflowID: uuidString(rig.flowA), LinkID: "garbage"}); err == nil || !strings.Contains(err.Error(), "no such workflow link") {
		t.Errorf("a malformed link id = %v, want 404", err)
	}
}

func withSession() context.Context {
	return noteRequestSession(context.Background(), &Session{UserID: testSub})
}

func TestWorkflowLinkRefusals(t *testing.T) {
	rig := newStepRig(t)
	a := rig.add(rig.flowA, map[string]any{"name": "a", "answers": lab("yes")})
	other := rig.add(rig.flowA2, map[string]any{"name": "other", "answers": lab("x")})
	b := rig.add(rig.flowA, map[string]any{"name": "b"})
	post := func(body map[string]any) *struct{ code int } {
		rec := rig.send(http.MethodPost, rig.linkPath(rig.orgA, rig.flowA, ""), body)
		return &struct{ code int }{rec.Code}
	}
	ghost, _ := newUUID()
	g := uuidString(ghost)
	for name, c := range map[string]struct {
		body map[string]any
		want int
	}{
		"no from step":              {map[string]any{}, 422},
		"from step in no workflow":  {map[string]any{"from_step_id": g}, 422},
		"from step of another flow": {map[string]any{"from_step_id": other.ID}, 422},
		"target of another flow":    {map[string]any{"from_step_id": a.ID, "to_step_id": other.ID}, 422},
		"unknown target":            {map[string]any{"from_step_id": a.ID, "to_step_id": g}, 422},
		"answer of another step":    {map[string]any{"from_step_id": b.ID, "answer_id": a.Answers[0].ID}, 422},
		"answer of another flow":    {map[string]any{"from_step_id": a.ID, "answer_id": other.Answers[0].ID}, 422},
		"unknown answer":            {map[string]any{"from_step_id": a.ID, "answer_id": g}, 422},
		"malformed from":            {map[string]any{"from_step_id": "nope"}, 422},
		"NUL in a uuid":             {map[string]any{"from_step_id": a.ID, "to_step_id": "a\x00b"}, 422},
		"malformed answer":          {map[string]any{"from_step_id": a.ID, "answer_id": "nope"}, 422},
	} {
		if got := post(c.body).code; got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	if n := len(rig.listLinks(rig.flowA).Links) + len(rig.listLinks(rig.flowA2).Links); n != 0 {
		t.Errorf("a refused link was stored: %d", n)
	}
	// A body field direct to the handler, past the schema: a blank id is "not set".
	if _, err := bodyUUID("x", "00000000-0000-0000-0000-000000000000"); err != nil {
		t.Errorf("the nil uuid parses: %v", err)
	}
	if _, err := bodyUUID("x", "zz"); err == nil {
		t.Error("a malformed uuid parsed")
	}
	in := &CreateWorkflowLinkInput{OrgID: uuidString(rig.orgA), WorkflowID: uuidString(rig.flowA)}
	in.Body.FromStepID = "\x00"
	if _, err := rig.api.CreateLink(withSession(), in); err == nil || !strings.Contains(err.Error(), "uuid") {
		t.Errorf("a NUL from_step_id = %v, want a 422", err)
	}
}

func TestWorkflowLinkIsolation(t *testing.T) {
	rig := newStepRig(t)
	a := rig.add(rig.flowA, map[string]any{"name": "a"})
	l := rig.link(rig.flowA, a.ID, "", "").Link
	rig.grant(rig.orgB, Read, Create, Patch, Delete)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, rig.linkPath(rig.orgB, rig.flowA, "")},
		{http.MethodPost, rig.linkPath(rig.orgB, rig.flowA, "")},
		{http.MethodDelete, rig.linkPath(rig.orgB, rig.flowA, l.ID)},
		{http.MethodDelete, rig.linkPath(rig.orgB, rig.flowB, l.ID)},
	} {
		var body any
		if c.method == http.MethodPost {
			body = map[string]any{"from_step_id": a.ID}
		}
		if rec := rig.send(c.method, c.path, body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404", c.method, c.path, rec.Code)
		}
	}
	rig.grant(rig.orgA, Read, Create, Patch, Delete)
	// Another workflow of the same organization does not find the link either.
	rig.want(rig.send(http.MethodDelete, rig.linkPath(rig.orgA, rig.flowA2, l.ID), nil), http.StatusNotFound)
	if got := rig.listLinks(rig.flowA); len(got.Links) != 1 {
		t.Errorf("a refused call changed the links: %d", len(got.Links))
	}
	if got := rig.listLinks(rig.flowA2); len(got.Links) != 0 {
		t.Errorf("another workflow of the organization sees links: %d", len(got.Links))
	}
}

func TestWorkflowLinkPermissionsPerVerb(t *testing.T) {
	rig := newStepRig(t)
	a := rig.add(rig.flowA, map[string]any{"name": "a"})
	b := rig.add(rig.flowA, map[string]any{"name": "b"})
	l := rig.link(rig.flowA, b.ID, "", "").Link
	dom := organizationDomainOf(uuidString(rig.orgA))
	grant := func(res Resource, v Verb) {
		rig.authz.setScoped(map[string]bool{"|" + dom + "|" + string(res) + "|" + string(v): true})
	}
	type call struct {
		res    Resource
		verb   Verb
		method string
		path   string
		body   any
		ok     int
	}
	calls := []call{
		{WorkflowSteps, Read, http.MethodGet, rig.linkPath(rig.orgA, rig.flowA, ""), nil, http.StatusOK},
		{WorkflowLink, Create, http.MethodPost, rig.linkPath(rig.orgA, rig.flowA, ""), map[string]any{"from_step_id": a.ID}, http.StatusCreated},
		{WorkflowLink, Delete, http.MethodDelete, rig.linkPath(rig.orgA, rig.flowA, l.ID), nil, http.StatusNoContent},
	}
	every := []struct {
		res  Resource
		verb Verb
	}{{WorkflowSteps, Read}, {WorkflowSteps, Create}, {WorkflowSteps, Patch}, {WorkflowSteps, Delete}, {WorkflowLink, Create}, {WorkflowLink, Delete}, {Workflows, Read}, {Workflows, Create}, {Workflows, Delete}}
	for _, c := range calls {
		for _, h := range every {
			grant(h.res, h.verb)
			rec := rig.send(c.method, c.path, c.body)
			if h.res == c.res && h.verb == c.verb {
				if rec.Code != c.ok {
					t.Errorf("%s with %s: %s: %d, want %d", c.method, h.res, h.verb, rec.Code, c.ok)
				}
			} else if rec.Code != http.StatusForbidden {
				t.Errorf("%s needs %s: %s but %s: %s gave %d, want 403", c.method, c.res, c.verb, h.res, h.verb, rec.Code)
			}
		}
	}
}

func TestWorkflowLinkHandlersRefuseATokenAndNeedASession(t *testing.T) {
	rig := newStepRig(t)
	a := rig.add(rig.flowA, map[string]any{"name": "a"})
	org, wf := uuidString(rig.orgA), uuidString(rig.flowA)
	tok := context.WithValue(context.Background(), tokenKey{}, &Token{ID: "t1", Name: "bot", ProjectID: "p1"})
	calls := map[string]func(ctx context.Context) error{
		"list": func(ctx context.Context) error {
			_, err := rig.api.ListLinks(ctx, &WorkflowStepsInput{OrgID: org, WorkflowID: wf})
			return err
		},
		"create": func(ctx context.Context) error {
			in := &CreateWorkflowLinkInput{OrgID: org, WorkflowID: wf}
			in.Body.FromStepID = a.ID
			_, err := rig.api.CreateLink(ctx, in)
			return err
		},
		"delete": func(ctx context.Context) error {
			_, err := rig.api.DeleteLink(ctx, &WorkflowLinkInput{OrgID: org, WorkflowID: wf, LinkID: a.ID})
			return err
		},
	}
	for name, call := range calls {
		if err := call(tok); err == nil || !strings.Contains(err.Error(), "cannot") {
			t.Errorf("%s with a token: %v, want a refusal", name, err)
		}
		if name != "list" {
			if err := call(context.Background()); err == nil || !strings.Contains(err.Error(), "signed-in") {
				t.Errorf("%s without a session: %v, want the signed-in refusal", name, err)
			}
		}
	}
	if len(rig.store.links) != 0 {
		t.Errorf("a refused call reached the store: %+v", rig.store.links)
	}
}

func TestWorkflowLinkStoreFailureIs500AndHidesTheCause(t *testing.T) {
	rig := newStepRig(t)
	a := rig.add(rig.flowA, map[string]any{"name": "a"})
	l := rig.link(rig.flowA, a.ID, "", "").Link
	rig.store.fail = map[string]error{}
	for _, c := range []struct {
		fails, method, path string
		body                any
	}{
		{"Graph", http.MethodGet, rig.linkPath(rig.orgA, rig.flowA, ""), nil},
		{"CreateLink", http.MethodPost, rig.linkPath(rig.orgA, rig.flowA, ""), map[string]any{"from_step_id": a.ID}},
		{"DeleteLink", http.MethodDelete, rig.linkPath(rig.orgA, rig.flowA, l.ID), nil},
	} {
		rig.store.fail[c.fails] = errors.New("secret connection string")
		rec := rig.send(c.method, c.path, c.body)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s %s failing %s: %d %s, want a 500 that hides the cause", c.method, c.path, c.fails, rec.Code, rec.Body)
		}
		delete(rig.store.fail, c.fails)
	}
}

func TestWorkflowLinkValidationOverTheAPI(t *testing.T) {
	rig := newStepRig(t)
	code := rig.add(rig.flowA, map[string]any{"name": "code"})
	review := rig.add(rig.flowA, map[string]any{"name": "review", "answers": lab("blocking")})
	pr := rig.add(rig.flowA, map[string]any{"name": "pr"})
	kinds := func() string {
		var k []string
		for _, p := range rig.listLinks(rig.flowA).Validation.Warnings {
			k = append(k, p.Kind)
		}
		return strings.Join(k, ",")
	}
	// Nothing linked: every output ends the run, so only the unreachable steps are worth a word.
	if got := kinds(); got != "unreachable,unreachable" {
		t.Errorf("nothing linked: %s", got)
	}
	rig.link(rig.flowA, code.ID, "", review.ID)
	rig.link(rig.flowA, review.ID, review.Answers[0].ID, code.ID) // the review loop
	rig.link(rig.flowA, review.ID, "", pr.ID)
	rig.link(rig.flowA, pr.ID, "", "")
	if v := rig.listLinks(rig.flowA).Validation; !v.OK || len(v.Warnings) != 0 || v.Warnings == nil {
		t.Errorf("issue-flow shaped graph: %+v", v)
	}
	// Point review's Any back into the loop too: no output leaves it.
	rig.link(rig.flowA, review.ID, "", code.ID)
	if got := kinds(); got != "no_exit,no_exit,unreachable" {
		t.Errorf("loop closed: %s", got)
	}
	// Unlink review's Any again: an unlinked output ends the run, so the loop has its exit and the warning goes.
	for _, l := range rig.listLinks(rig.flowA).Links {
		if l.FromStepID == review.ID && l.AnswerID == nil {
			rig.want(rig.send(http.MethodDelete, rig.linkPath(rig.orgA, rig.flowA, l.ID), nil), http.StatusNoContent)
		}
	}
	if got := kinds(); got != "unreachable" {
		t.Errorf("exit by an unlinked Any: %s", got)
	}
}

func step(id, name string, answers ...string) graphStep {
	s := graphStep{ID: id, Name: name}
	for _, a := range answers {
		s.Answers = append(s.Answers, graphAnswer{ID: id + ":" + a, Label: a})
	}
	return s
}

func kindsOf(ps []GraphWarning) string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Kind+"/"+p.StepID)
	}
	return strings.Join(out, " ")
}

func TestValidateGraph(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		steps []graphStep
		links []graphLink
		want  string
	}{
		{"no steps", nil, nil, "no_steps/"},
		{"one step, no links: it ends the run", []graphStep{step("a", "A")}, nil, ""},
		{"one step with answers and no links", []graphStep{step("a", "A", "x", "y")}, nil, ""},
		{"one step, Any to End", []graphStep{step("a", "A")}, []graphLink{{"a", "", ""}}, ""},
		{"line a to b, b unlinked", []graphStep{step("a", "A"), step("b", "B")}, []graphLink{{"a", "", "b"}}, ""},
		{"Any unlinked with some answers linked", []graphStep{step("a", "A", "x", "y"), step("b", "B")},
			[]graphLink{{"a", "a:x", "b"}}, ""},
		{"unreachable step", []graphStep{step("a", "A"), step("b", "B")}, nil, "unreachable/b"},
		{"unreachable island of two", []graphStep{step("a", "A"), step("b", "B"), step("c", "C")},
			[]graphLink{{"b", "", "c"}, {"c", "", "b"}}, "unreachable/b no_exit/b unreachable/c no_exit/c"},
		{"an island that ends is only unreachable", []graphStep{step("a", "A"), step("b", "B"), step("c", "C")},
			[]graphLink{{"b", "", "c"}}, "unreachable/b unreachable/c"},
		{"an answer follows Any", []graphStep{step("a", "A", "x"), step("b", "B")},
			[]graphLink{{"a", "", "b"}}, ""},
		{"answer overrides Any", []graphStep{step("a", "A", "x"), step("b", "B"), step("c", "C")},
			[]graphLink{{"a", "a:x", "b"}, {"a", "", "c"}}, ""},
		{"a step only the answer link reaches", []graphStep{step("a", "A", "x"), step("b", "B")},
			[]graphLink{{"a", "a:x", "b"}, {"a", "", ""}}, ""},
		{"a step only the Any link reaches", []graphStep{step("a", "A", "x"), step("b", "B")},
			[]graphLink{{"a", "a:x", ""}, {"a", "", "b"}}, ""},
		{"cycle with an exit (review loop), Any to End", []graphStep{step("code", "Code"), step("review", "Review", "blocking")},
			[]graphLink{{"code", "", "review"}, {"review", "review:blocking", "code"}, {"review", "", ""}}, ""},
		{"cycle with an exit: one output left unlinked", []graphStep{step("code", "Code"), step("review", "Review", "blocking")},
			[]graphLink{{"code", "", "review"}, {"review", "review:blocking", "code"}}, ""},
		{"cycle where every output is linked inside it", []graphStep{step("a", "A"), step("b", "B")},
			[]graphLink{{"a", "", "b"}, {"b", "", "a"}}, "no_exit/a no_exit/b"},
		{"answers that follow a linked Any stay inside the loop", []graphStep{step("a", "A", "x"), step("b", "B")},
			[]graphLink{{"a", "", "b"}, {"b", "", "a"}}, "no_exit/a no_exit/b"},
		{"self loop through every output", []graphStep{step("a", "A")}, []graphLink{{"a", "", "a"}}, "no_exit/a"},
		{"self loop on an answer with Any unlinked: valid, Any ends the run", []graphStep{step("a", "A", "again")},
			[]graphLink{{"a", "a:again", "a"}}, ""},
		{"self loop on every output of a step with answers", []graphStep{step("a", "A", "again")},
			[]graphLink{{"a", "a:again", "a"}, {"a", "", "a"}}, "no_exit/a"},
		{"a step leading into a closed loop", []graphStep{step("a", "A"), step("b", "B"), step("c", "C")},
			[]graphLink{{"a", "", "b"}, {"b", "", "c"}, {"c", "", "b"}}, "no_exit/a no_exit/b no_exit/c"},
		{"a branch that ends and one that loops forever", []graphStep{step("a", "A", "ok", "bad"), step("b", "B")},
			[]graphLink{{"a", "a:ok", ""}, {"a", "a:bad", "b"}, {"a", "", ""}, {"b", "", "b"}}, "no_exit/b"},
		{"a link to an unknown step leads nowhere and is no exit", []graphStep{step("a", "A")},
			[]graphLink{{"a", "", "ghost"}}, "no_exit/a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := kindsOf(validateGraph(c.steps, c.links, nil)); got != c.want {
				t.Errorf("warnings = %q, want %q", got, c.want)
			}
		})
	}
}

func TestValidateGraphMessagesNameTheStep(t *testing.T) {
	t.Parallel()
	ps := validateGraph([]graphStep{step("a", "A"), step("b", "Lost")}, nil, nil)
	if len(ps) != 1 || !strings.Contains(ps[0].Message, `"Lost"`) || !strings.Contains(ps[0].Message, "first step") || ps[0].StepID != "b" {
		t.Errorf("unreachable message = %+v", ps)
	}
	ps = validateGraph([]graphStep{step("a", "Spin")}, []graphLink{{"a", "", "a"}}, nil)
	if len(ps) != 1 || !strings.Contains(ps[0].Message, `"Spin"`) || !strings.Contains(ps[0].Message, "loop") || ps[0].StepID != "a" {
		t.Errorf("no_exit message = %+v", ps)
	}
	if ps := validateGraph(nil, nil, nil); len(ps) != 1 || !strings.Contains(ps[0].Message, "no steps") || ps[0].StepID != "" {
		t.Errorf("no_steps message = %+v", ps)
	}
}

func TestLinkErrMapsTheStoreErrors(t *testing.T) {
	rig := newStepRig(t)
	for err, want := range map[error]int{errLinkFrom: 422, errLinkAnswer: 422, errLinkTarget: 422, errLinkNotFound: 404, errWorkflowNotFound: 404, errors.New("x"): 500} {
		var se interface{ GetStatus() int }
		got := rig.api.linkErr(context.Background(), "t", err)
		if !errors.As(got, &se) || se.GetStatus() != want {
			t.Errorf("%v -> %v, want %d", err, got, want)
		}
	}
}
