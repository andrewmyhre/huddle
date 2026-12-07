package server

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// IMM-3094: a step's value overrides its profile's, which overrides the
// image's, each field on its own.
func TestResolveResourcesPrecedence(t *testing.T) {
	image := runtime.Resources{MemoryLimit: "2Gi", MemoryRequest: "512Mi", CPULimit: "2"}
	profile := runtime.Resources{MemoryLimit: "4Gi", CPULimit: "3"}
	step := runtime.Resources{MemoryLimit: "6Gi"}
	for name, c := range map[string]struct{ image, profile, step, want runtime.Resources }{
		"none":       {want: runtime.Resources{}},
		"image only": {image: image, want: image},
		"profile over image, per field": {image: image, profile: profile,
			want: runtime.Resources{MemoryLimit: "4Gi", MemoryRequest: "512Mi", CPULimit: "3"}},
		"step over profile over image, per field": {image: image, profile: profile, step: step,
			want: runtime.Resources{MemoryLimit: "6Gi", MemoryRequest: "512Mi", CPULimit: "3"}},
		"step without a profile": {image: image, step: step,
			want: runtime.Resources{MemoryLimit: "6Gi", MemoryRequest: "512Mi", CPULimit: "2"}},
		"profile with no image values": {profile: profile, want: profile},
	} {
		if got := resolveResources(c.image, c.profile, c.step); got != c.want {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
}

func TestCleanResourcesChecks(t *testing.T) {
	if res, err := cleanResources("the step's", " 6Gi ", "", "1500m"); err != nil || res.MemoryLimit != "6Gi" || res.CPULimit != "1500m" {
		t.Fatalf("valid: %+v %v", res, err)
	}
	for name, in := range map[string][3]string{
		"over the memory ceiling":        {"9Gi", "", ""},
		"over the cpu ceiling":           {"", "", "5"},
		"not a quantity":                 {"lots", "", ""},
		"request over limit":             {"2Gi", "3Gi", ""},
		"request over the default limit": {"", "3Gi", ""},
	} {
		if _, err := cleanResources("the profile's", in[0], in[1], in[2]); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestResourcesRoundTripColumns(t *testing.T) {
	want := runtime.Resources{MemoryLimit: "4Gi", CPULimit: "2"}
	ml, mr, cl := resourceText(want)
	if mr != (pgtype.Text{}) || !ml.Valid || !cl.Valid {
		t.Fatalf("columns %+v %+v %+v", ml, mr, cl)
	}
	if got := resourcesOf(ml, mr, cl); got != want {
		t.Fatalf("got %+v", got)
	}
}
