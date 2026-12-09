package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow groups API (IMM-3170) over the in-memory store. The SQL (the
// composite foreign key, ON DELETE SET NULL (group_id), the CHECKs) is
// db/workflow_groups_db_test.go's.

func (m *memStepStore) hasGroup(wf, id pgtype.UUID) bool {
	for _, g := range m.groups {
		if g.ID == id && g.WorkflowID == wf {
			return true
		}
	}
	return false
}

func (m *memStepStore) ListGroups(_ context.Context, org, wf pgtype.UUID) ([]sqlc.WorkflowStepGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["ListGroups"]; err != nil {
		return nil, err
	}
	var out []sqlc.WorkflowStepGroup
	for _, g := range m.groups {
		if g.WorkflowID == wf && m.flows[wf] == org {
			out = append(out, g)
		}
	}
	return out, nil
}

func (m *memStepStore) CreateGroup(_ context.Context, in createGroupIn) (sqlc.WorkflowStepGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.flows[in.Workflow] != in.Organization {
		return sqlc.WorkflowStepGroup{}, errWorkflowNotFound
	}
	n := 0
	for _, g := range m.groups {
		if g.WorkflowID == in.Workflow {
			n++
		}
	}
	if n >= maxWorkflowGroups {
		return sqlc.WorkflowStepGroup{}, errGroupLimit
	}
	m.now = m.now.Add(time.Minute)
	ts := pgtype.Timestamptz{Time: m.now, Valid: true}
	g := sqlc.WorkflowStepGroup{ID: in.ID, WorkflowID: in.Workflow, Label: in.Label, Color: in.Color, CreatedBy: in.Actor, UpdatedBy: in.Actor, CreatedAt: ts, UpdatedAt: ts}
	m.groups = append(m.groups, g)
	m.touched[in.Workflow] = in.Actor
	return g, nil
}

func (m *memStepStore) UpdateGroup(_ context.Context, in changeGroupIn) (sqlc.WorkflowStepGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, g := range m.groups {
		if g.ID == in.ID && g.WorkflowID == in.Workflow && m.flows[in.Workflow] == in.Organization {
			m.groups[i].Label, m.groups[i].Color, m.groups[i].UpdatedBy = in.Label, in.Color, in.Actor
			m.touched[in.Workflow] = in.Actor
			return m.groups[i], nil
		}
	}
	return sqlc.WorkflowStepGroup{}, errGroupNotFound
}

func (m *memStepStore) DeleteGroup(_ context.Context, org, wf, id pgtype.UUID, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, g := range m.groups {
		if g.ID == id && g.WorkflowID == wf && m.flows[wf] == org {
			m.groups = append(m.groups[:i], m.groups[i+1:]...)
			for j := range m.rows {
				if m.rows[j].GroupID == id {
					m.rows[j].GroupID = pgtype.UUID{}
				}
			}
			m.touched[wf] = actor
			return nil
		}
	}
	return errGroupNotFound
}

func (rig *stepRig) groupPath(org, wf pgtype.UUID, id string) string {
	p := "/api/v1/orgs/" + uuidString(org) + "/workflows/" + uuidString(wf) + "/groups"
	if id != "" {
		p += "/" + id
	}
	return p
}

func decodeGroup(t *testing.T, body string) WorkflowGroup {
	t.Helper()
	var out struct {
		Group WorkflowGroup `json:"group"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out.Group
}

func (rig *stepRig) addGroup(wf pgtype.UUID, body map[string]any) WorkflowGroup {
	rig.t.Helper()
	rec := rig.send(http.MethodPost, rig.groupPath(rig.orgA, wf, ""), body)
	rig.want(rec, http.StatusCreated)
	return decodeGroup(rig.t, rec.Body.String())
}

func TestWorkflowGroupCRUDAndMembership(t *testing.T) {
	rig := newStepRig(t)
	g := rig.addGroup(rig.flowA, map[string]any{"label": "  Plan  "})
	if g.Label != "Plan" || g.Color != "gray" || g.WorkflowID != uuidString(rig.flowA) || g.CreatedBy != testSub {
		t.Fatalf("created = %+v, want a trimmed label, the default colour and the caller", g)
	}
	rec := rig.send(http.MethodPatch, rig.groupPath(rig.orgA, rig.flowA, g.ID), map[string]any{"color": "blue"})
	rig.want(rec, http.StatusOK)
	if got := decodeGroup(t, rec.Body.String()); got.Label != "Plan" || got.Color != "blue" {
		t.Errorf("recoloured = %+v, want the label kept", got)
	}
	rec = rig.send(http.MethodPatch, rig.groupPath(rig.orgA, rig.flowA, g.ID), map[string]any{"label": "Build"})
	rig.want(rec, http.StatusOK)
	if got := decodeGroup(t, rec.Body.String()); got.Label != "Build" || got.Color != "blue" {
		t.Errorf("renamed = %+v, want the colour kept", got)
	}

	// A step joins the group through its PATCH, and null clears it.
	s := rig.add(rig.flowA, map[string]any{"name": "Code"})
	if s.GroupID != nil {
		t.Fatalf("a new step is in group %v, want none", *s.GroupID)
	}
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"group_id": g.ID})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); got.GroupID == nil || *got.GroupID != g.ID {
		t.Fatalf("group_id = %v, want %s", got.GroupID, g.ID)
	}
	// Other edits keep the membership.
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"prompt": "x"})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); got.GroupID == nil || *got.GroupID != g.ID {
		t.Errorf("group_id after another edit = %v, want it kept", got.GroupID)
	}
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"group_id": nil})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); got.GroupID != nil || !strings.Contains(rec.Body.String(), `"group_id":null`) {
		t.Errorf("cleared = %s, want group_id null", rec.Body)
	}

	// Deleting a group keeps its steps.
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"group_id": g.ID}), http.StatusOK)
	rig.want(rig.send(http.MethodDelete, rig.groupPath(rig.orgA, rig.flowA, g.ID), nil), http.StatusNoContent)
	rec = rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, s.ID), nil)
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); got.GroupID != nil || got.Name != "Code" {
		t.Errorf("after the group's delete the step = %+v, want it kept and in no group", got)
	}
	rig.want(rig.send(http.MethodDelete, rig.groupPath(rig.orgA, rig.flowA, g.ID), nil), http.StatusNotFound)
	rec = rig.send(http.MethodGet, rig.groupPath(rig.orgA, rig.flowA, ""), nil)
	rig.want(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"groups":[]`) {
		t.Errorf("list = %s, want an empty array", rec.Body)
	}
}

func TestWorkflowGroupValidation(t *testing.T) {
	rig := newStepRig(t)
	for name, body := range map[string]map[string]any{
		"blank label":    {"label": "   "},
		"long label":     {"label": strings.Repeat("a", 101)},
		"NUL label":      {"label": "a\x00b"},
		"unknown colour": {"label": "x", "color": "#ff0000"},
	} {
		rec := rig.send(http.MethodPost, rig.groupPath(rig.orgA, rig.flowA, ""), body)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d, want 422: %s", name, rec.Code, rec.Body)
		}
	}
	g := rig.addGroup(rig.flowA, map[string]any{"label": "ok", "color": "teal"})
	for name, body := range map[string]map[string]any{
		"null label":  {"label": nil},
		"null color":  {"color": nil},
		"bad colour":  {"color": "plaid"},
		"blank label": {"label": " "},
	} {
		rec := rig.send(http.MethodPatch, rig.groupPath(rig.orgA, rig.flowA, g.ID), body)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("patch %s: status %d, want 422: %s", name, rec.Code, rec.Body)
		}
	}
	for i := 1; i < maxWorkflowGroups; i++ {
		rig.addGroup(rig.flowA, map[string]any{"label": "g"})
	}
	rig.want(rig.send(http.MethodPost, rig.groupPath(rig.orgA, rig.flowA, ""), map[string]any{"label": "one too many"}), http.StatusUnprocessableEntity)
}

func TestWorkflowGroupIsolation(t *testing.T) {
	rig := newStepRig(t)
	g := rig.addGroup(rig.flowA, map[string]any{"label": "mine"})
	other := rig.addGroup(rig.flowA2, map[string]any{"label": "sibling"})
	s := rig.add(rig.flowA, map[string]any{"name": "Code"})
	// A step cannot join another workflow's group (422) or a malformed one.
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"group_id": other.ID}), http.StatusUnprocessableEntity)
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"group_id": "not-a-uuid"}), http.StatusUnprocessableEntity)
	// Another workflow's group is no group here, and another organization's
	// workflow is no workflow.
	rig.want(rig.send(http.MethodPatch, rig.groupPath(rig.orgA, rig.flowA, other.ID), map[string]any{"label": "x"}), http.StatusNotFound)
	rig.want(rig.send(http.MethodDelete, rig.groupPath(rig.orgA, rig.flowA, other.ID), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodGet, rig.groupPath(rig.orgA, rig.flowB, ""), nil), http.StatusNotFound)
	rig.want(rig.send(http.MethodDelete, rig.groupPath(rig.orgA, rig.flowA, g.ID), nil), http.StatusNoContent)
}

func TestWorkflowGroupPermissionsAndStoreFailure(t *testing.T) {
	rig := newStepRig(t)
	g := rig.addGroup(rig.flowA, map[string]any{"label": "g"})
	rig.grant(rig.orgA, Read)
	rig.want(rig.send(http.MethodGet, rig.groupPath(rig.orgA, rig.flowA, ""), nil), http.StatusOK)
	rig.want(rig.send(http.MethodPost, rig.groupPath(rig.orgA, rig.flowA, ""), map[string]any{"label": "x"}), http.StatusForbidden)
	rig.want(rig.send(http.MethodPatch, rig.groupPath(rig.orgA, rig.flowA, g.ID), map[string]any{"label": "x"}), http.StatusForbidden)
	rig.want(rig.send(http.MethodDelete, rig.groupPath(rig.orgA, rig.flowA, g.ID), nil), http.StatusForbidden)
	rig.grant(rig.orgA, Read, Create, Patch, Delete)
	rig.store.fail = map[string]error{"ListGroups": context.DeadlineExceeded}
	rec := rig.send(http.MethodGet, rig.groupPath(rig.orgA, rig.flowA, ""), nil)
	rig.want(rec, http.StatusInternalServerError)
	if strings.Contains(rec.Body.String(), "deadline") {
		t.Errorf("body = %s, want the cause hidden", rec.Body)
	}
}

// A step edit that does not name a group leaves the group the store holds when
// it writes, so a name edit cannot undo a regroup that landed after the step
// was read. Kills: an Update that writes the caller's stale group (assertion).
func TestWorkflowStepUpdateWithoutGroupKeepsTheStoredGroup(t *testing.T) {
	rig := newStepRig(t)
	g := rig.addGroup(rig.flowA, map[string]any{"label": "Plan"})
	s := rig.add(rig.flowA, map[string]any{"name": "Code"})
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, s.ID), map[string]any{"group_id": g.ID}), http.StatusOK)
	id, _ := parseUUID(s.ID)
	cur, err := rig.store.Get(context.Background(), rig.orgA, rig.flowA, id)
	if err != nil {
		t.Fatal(err)
	}
	// The caller read the step before the regroup, so it carries no group.
	got, err := rig.store.Update(context.Background(), changeStepIn{ID: id, Workflow: rig.flowA, Organization: rig.orgA, Name: "Renamed", Prompt: cur.Prompt, Skill: cur.SkillName, Profile: cur.ProfileName, Actor: testSub})
	if err != nil {
		t.Fatal(err)
	}
	if !got.GroupID.Valid || uuidString(got.GroupID) != g.ID {
		t.Errorf("group after a name edit = %v, want %s kept", got.GroupID, g.ID)
	}
}
