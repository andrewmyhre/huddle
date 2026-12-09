package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type fakeCatalog struct {
	classes []AdminStorageClass
	err     error
}

func (f fakeCatalog) StorageClasses(context.Context) ([]AdminStorageClass, error) {
	return f.classes, f.err
}

// IMM-3146: the answer is the contract the UI is built against.
func TestAdminVolumeClassesAnswersTheContractShape(t *testing.T) {
	a := NewAdminVolumeClassesAPI(fakeCatalog{classes: []AdminStorageClass{
		{Name: "longhorn", Provisioner: "driver.longhorn.io", ReclaimPolicy: "Delete", BindingMode: "Immediate", Admitted: true},
		{Name: "nfs", Provisioner: "nfs.csi.k8s.io", ReclaimPolicy: "Retain", BindingMode: "Immediate", Reason: "not admitted"},
	}}, nil)
	out, err := a.List(context.Background(), &struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out.Body)
	var got struct {
		Classes []map[string]any `json:"classes"`
	}
	if err := json.Unmarshal(b, &got); err != nil || len(got.Classes) != 2 {
		t.Fatalf("body %s: %v", b, err)
	}
	for _, k := range []string{"name", "provisioner", "reclaim_policy", "binding_mode", "default", "admitted", "reason"} {
		if _, ok := got.Classes[0][k]; !ok {
			t.Errorf("class has no %q: %s", k, b)
		}
	}
	if got.Classes[0]["admitted"] != true || got.Classes[0]["reason"] != "" || got.Classes[1]["admitted"] != false || got.Classes[1]["reason"] != "not admitted" {
		t.Errorf("admission fields wrong: %s", b)
	}
}

func TestAdminVolumeClassesEmptyIsAListNotNull(t *testing.T) {
	out, err := NewAdminVolumeClassesAPI(fakeCatalog{}, nil).List(context.Background(), &struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(out.Body); string(b) != `{"classes":[]}` {
		t.Errorf("body = %s, want {\"classes\":[]}", b)
	}
}

func TestAdminVolumeClassesClusterFailureIs502WithoutTheError(t *testing.T) {
	_, err := NewAdminVolumeClassesAPI(fakeCatalog{err: errors.New("secret internals")}, nil).List(context.Background(), &struct{}{})
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != 502 || se.Error() == "" || strings.Contains(se.Error(), "secret internals") {
		t.Fatalf("err = %v, want a 502 that hides the cause", err)
	}
}
