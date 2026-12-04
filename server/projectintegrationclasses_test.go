package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/roles"
)

// volumesIntegration is a volumes kind that lists classes without a cluster.
type volumesIntegration struct {
	*fakeIntegration
	classes []integrations.ClassOffer
	err     error
}

func (v *volumesIntegration) OfferedClasses(context.Context) ([]integrations.ClassOffer, error) {
	return v.classes, v.err
}

// classesRig is the link rig with a volumes kind installed in organization A
// and the classes route registered as cmd/huddle-go registers it.
func classesRig(t *testing.T, enabled bool) (*linkRig, *volumesIntegration) {
	t.Helper()
	rig := newLinkRig(t)
	vi := &volumesIntegration{
		fakeIntegration: &fakeIntegration{kind: integrations.KindVolumes, schemas: map[integrations.Level]string{integrations.LevelProject: projectFakeSchema}},
		classes: []integrations.ClassOffer{
			{Name: "longhorn", Provisioner: "driver.longhorn.io", Default: true, Smallest: "1Gi", Largest: "20Gi"},
			{Name: "nfs", Provisioner: "nfs.csi.k8s.io", Smallest: "1Gi", Largest: "100Gi"},
		},
	}
	if err := rig.api.reg.Register(vi); err != nil {
		t.Fatal(err)
	}
	rig.install(t, rig.orgA, integrations.KindVolumes, enabled)
	return rig, vi
}

func TestProjectVolumeClasses(t *testing.T) {
	t.Parallel()
	rig, _ := classesRig(t, true)
	path := pathOf(ProjectVolumeClassesPath, rig.project)
	rec := rig.do(http.MethodGet, path, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("classes = %d: %s", rec.Code, rec.Body)
	}
	var out ProjectVolumeClassesOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if len(out.Body.Classes) != 2 || out.Body.Classes[0] != (ProjectVolumeClass{Name: "longhorn", Provisioner: "driver.longhorn.io", Default: true, Smallest: "1Gi", Largest: "20Gi"}) {
		t.Errorf("classes = %+v", out.Body.Classes)
	}
	// A Contributor (every member) reads it too.
	rig.bind(t, roles.Contributor, rig.project)
	if rec := rig.do(http.MethodGet, path, ""); rec.Code != http.StatusOK {
		t.Errorf("a Contributor = %d", rec.Code)
	}
	// A stranger does not.
	if _, err := rig.enforcer.RemoveFilteredGroupingPolicy(0, testSub); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(http.MethodGet, path, ""); rec.Code != http.StatusForbidden {
		t.Errorf("a stranger = %d, want 403", rec.Code)
	}
}

func TestProjectVolumeClassesIntegrationStates(t *testing.T) {
	t.Parallel()
	// Turned off: 422, and the kind is never asked.
	rig, vi := classesRig(t, false)
	vi.err = errors.New("must not be asked")
	rec := rig.do(http.MethodGet, pathOf(ProjectVolumeClassesPath, rig.project), "")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "turned off") {
		t.Errorf("disabled = %d %s", rec.Code, rec.Body)
	}
	// Not installed in the other organization: 404.
	rec = rig.do(http.MethodGet, pathOf(ProjectVolumeClassesPath, rig.other), "")
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
		t.Errorf("other organization = %d", rec.Code)
	}
	// A cluster failure is a 502 that does not carry the cluster's error.
	rig, vi = classesRig(t, true)
	vi.err = errors.New("dial tcp 10.0.0.1: boom")
	rec = rig.do(http.MethodGet, pathOf(ProjectVolumeClassesPath, rig.project), "")
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("cluster failure = %d %s", rec.Code, rec.Body)
	}
}
