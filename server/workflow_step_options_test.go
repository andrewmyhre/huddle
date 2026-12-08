package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// fakeStepOptions answers the same names for every organization: an unsorted
// list with a name repeated (an organization skill that shares its name with
// an install one).
type fakeStepOptions struct{}

func (fakeStepOptions) SkillNames(context.Context, pgtype.UUID) ([]string, error) {
	return []string{"review", "audit", "review"}, nil
}
func (fakeStepOptions) ProfileNames(context.Context, pgtype.UUID) ([]string, error) {
	return []string{"fast"}, nil
}

// TestStepOptionsAreNamesOnly (IMM-3107): the answer is sorted names and
// nothing else, so a role that may not read skills or profiles learns no content.
func TestStepOptionsAreNamesOnly(t *testing.T) {
	rig := newStepRig(t)
	rec := rig.send(http.MethodGet, "/api/v1/orgs/"+uuidString(rig.orgA)+"/workflow-step-options", nil)
	rig.want(rec, http.StatusOK)
	var raw map[string][]map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	delete(raw, "$schema")
	want := map[string][]map[string]any{
		"skills":   {{"name": "audit"}, {"name": "review"}},
		"profiles": {{"name": "fast"}},
	}
	if !reflect.DeepEqual(raw, want) {
		t.Errorf("got %v, want %v", raw, want)
	}
}

func TestStepOptionsNeedTheStepWritePermission(t *testing.T) {
	rig := newStepRig(t)
	rig.grant(rig.orgA, Read) // read steps, as an Organization Manager does
	rig.want(rig.send(http.MethodGet, "/api/v1/orgs/"+uuidString(rig.orgA)+"/workflow-step-options", nil), http.StatusForbidden)
	rig.grant(rig.orgA, Patch)
	rig.want(rig.send(http.MethodGet, "/api/v1/orgs/"+uuidString(rig.orgA)+"/workflow-step-options", nil), http.StatusOK)
	// Another organization's id, without a grant there.
	rig.want(rig.send(http.MethodGet, "/api/v1/orgs/"+uuidString(rig.orgB)+"/workflow-step-options", nil), http.StatusForbidden)
}

func TestOptionNamesSortsAndDedupes(t *testing.T) {
	got := optionNames([]string{"b", "a", "b"})
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
		t.Errorf("got %v", got)
	}
	if got := optionNames(nil); got == nil || len(got) != 0 {
		t.Errorf("nil input gave %#v, want an empty non-nil list", got)
	}
}
