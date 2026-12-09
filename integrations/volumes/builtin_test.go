package volumes

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
	kv "github.com/andrewmyhre/huddle/volumes"
)

func builtinRig(t *testing.T, builtin map[string]any) *rig {
	t.Helper()
	r := newRig(t, map[string]any{"builtin": builtin})
	r.k.SetAdmission(fakeAdmission{classes: []string{"longhorn", "nfs"}, known: true})
	return r
}

func validate(r *rig, builtin map[string]any) error {
	return r.k.Validate(integrations.WithAdmissionCheck(context.Background()), integrations.LevelGlobal, integrations.Config{Public: map[string]any{"builtin": builtin}})
}

func TestBuiltinOnlyGlobalConfigIsValid(t *testing.T) {
	r := builtinRig(t, nil)
	reg := integrations.NewRegistry()
	if err := reg.Register(r.k); err != nil {
		t.Fatal(err)
	}
	pub := map[string]any{"builtin": BuiltinPublic(kv.Builtin{
		Sessions: kv.Volume{StorageClass: "longhorn", AccessMode: "ReadWriteMany", Size: "1Gi"},
		Repos:    kv.SessionRepos{Class: "longhorn", Size: "10Gi"},
	})}
	if err := integrations.Check(context.Background(), reg, Kind, pub, nil); err != nil {
		t.Fatalf("a config of only builtin was refused: %v", err)
	}
	// It leaves extra volumes off.
	if _, on, err := (&Integration{global: func() (integrations.Config, bool) { return integrations.Config{Public: pub}, true }}).limits(); err != nil || on {
		t.Errorf("on = %v, err = %v, want extras off and no error", on, err)
	}
}

func TestBuiltinValidation(t *testing.T) {
	r := builtinRig(t, nil)
	cases := []struct {
		name string
		in   map[string]any
		want string // empty: valid
	}{
		{"valid", map[string]any{"sessions": map[string]any{"class": "nfs", "access_mode": "ReadWriteOnce", "size": "2Gi"}, "repos": map[string]any{"class": "longhorn", "size": "20Gi"}}, ""},
		{"class outside the cap", map[string]any{"sessions": map[string]any{"class": "ebs"}}, `"ebs"`},
		{"repos class outside the cap", map[string]any{"repos": map[string]any{"class": "ebs"}}, `"ebs"`},
		{"empty class", map[string]any{"sessions": map[string]any{"class": "  "}}, "is empty"},
		{"bad access mode", map[string]any{"sessions": map[string]any{"access_mode": "ReadOnlyMany"}}, "access_mode"},
		{"size over max", map[string]any{"repos": map[string]any{"size": "2Ti"}}, "max_size"},
		{"size over a lowered max", map[string]any{"max_size": "100Gi", "sessions": map[string]any{"size": "200Gi"}}, "max_size"},
		{"size not a quantity", map[string]any{"sessions": map[string]any{"size": "lots"}}, "not a size"},
		{"zero size", map[string]any{"sessions": map[string]any{"size": "0"}}, "more than zero"},
		{"fractional size", map[string]any{"repos": map[string]any{"size": "1n"}}, "whole number"},
		{"bad max_size", map[string]any{"max_size": "huge"}, "max_size"},
	}
	for _, c := range cases {
		err := validate(r, c.in)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
	}
}

// The schema carries what the IMM-3147 form needs to show pickers.
func TestBuiltinSchemaMarkers(t *testing.T) {
	r := builtinRig(t, nil)
	s := string(r.k.Schema(integrations.LevelGlobal))
	for _, want := range []string{`"x-options": "storage-classes"`, `"examples": ["1Gi", "5Gi"]`, `"examples": ["10Gi", "20Gi"]`, `"enum": ["ReadWriteMany", "ReadWriteOnce"]`} {
		if !strings.Contains(s, want) {
			t.Errorf("global schema lacks %s", want)
		}
	}
	if strings.Count(s, `"x-options": "storage-classes"`) < 3 {
		t.Error("the sessions and repos class properties must both carry x-options")
	}
}

func TestSaveRefusesABuiltinClassThePlatformDoesNotAdmit(t *testing.T) {
	r := builtinRig(t, nil)
	r.k.SetAdmission(fakeAdmission{classes: []string{"longhorn"}, known: true})
	err := validate(r, map[string]any{"sessions": map[string]any{"class": "nfs"}})
	if err == nil || !strings.Contains(err.Error(), "admittedStorageClasses") {
		t.Fatalf("err = %v, want the platform cap named", err)
	}
	r.k.SetAdmission(fakeAdmission{err: errors.New("boom")})
	if err := validate(r, map[string]any{"sessions": map[string]any{"class": "longhorn"}}); err == nil {
		t.Error("an unreadable admitted list must not let a class through")
	}
}

// Per field: the stored builtin, then the deployment's own values, then the
// code defaults.
func TestBuiltinPrecedence(t *testing.T) {
	var stored map[string]any
	i := New(nil, func() (integrations.Config, bool) {
		if stored == nil {
			return integrations.Config{}, false
		}
		return integrations.Config{Public: stored}, true
	}, nil)

	b, ok := i.Builtin()
	if !ok || b.Sessions.StorageClass != "longhorn" || b.Sessions.AccessMode != "ReadWriteMany" || b.Sessions.Size != "1Gi" || b.Repos.Class != "longhorn" || b.Repos.Size != "10Gi" {
		t.Fatalf("code defaults: %+v", b)
	}

	i.SetBuiltinFallback(kv.Builtin{
		Sessions: kv.Volume{StorageClass: "nfs", AccessMode: "ReadWriteOnce", Size: "4Gi"},
		Repos:    kv.SessionRepos{Class: "nfs", Size: "30Gi"},
	})
	b, _ = i.Builtin()
	if b.Sessions.StorageClass != "nfs" || b.Sessions.AccessMode != "ReadWriteOnce" || b.Sessions.Size != "4Gi" || b.Repos.Size != "30Gi" || b.Repos.Class != "nfs" {
		t.Fatalf("deployment values: %+v", b)
	}

	stored = map[string]any{"builtin": map[string]any{"sessions": map[string]any{"size": "6Gi"}, "repos": map[string]any{"class": "longhorn"}}}
	b, _ = i.Builtin()
	if b.Sessions.Size != "6Gi" || b.Sessions.StorageClass != "nfs" || b.Repos.Class != "longhorn" || b.Repos.Size != "30Gi" {
		t.Fatalf("stored builtin over the deployment's, per field: %+v", b)
	}
	if !HasBuiltin(stored) || HasBuiltin(map[string]any{"enabled": true}) {
		t.Error("HasBuiltin must key on the builtin key")
	}
}

func TestBuiltinPublicLeavesEmptyFieldsOut(t *testing.T) {
	m := BuiltinPublic(kv.Builtin{Sessions: kv.Volume{StorageClass: "longhorn"}, Repos: kv.SessionRepos{Size: "10Gi"}})
	if s := m["sessions"].(map[string]any); len(s) != 1 || s["class"] != "longhorn" {
		t.Errorf("sessions = %v", s)
	}
	if r := m["repos"].(map[string]any); len(r) != 1 || r["size"] != "10Gi" {
		t.Errorf("repos = %v", r)
	}
}

// Loading a stored row (no admission mark) does not read the cluster's list for
// refusal: an unreadable list, or a class that left the cap, still loads, and
// the second only warns.
func TestLoadAcceptsAStoredBuiltinWhateverTheClusterSays(t *testing.T) {
	r := builtinRig(t, nil)
	cfg := integrations.Config{Public: map[string]any{"builtin": map[string]any{"sessions": map[string]any{"class": "nfs"}}}}
	r.k.SetAdmission(fakeAdmission{err: errors.New("boom")})
	if err := r.k.Validate(context.Background(), integrations.LevelGlobal, cfg); err != nil {
		t.Fatalf("an unreadable admitted list refused a stored row: %v", err)
	}
	var warned string
	r.k.OnWarning(func(m string) { warned = m })
	r.k.SetAdmission(fakeAdmission{classes: []string{"longhorn"}, known: true})
	if err := r.k.Validate(context.Background(), integrations.LevelGlobal, cfg); err != nil {
		t.Fatalf("a class outside the cap refused a stored row: %v", err)
	}
	if !strings.Contains(warned, "no longer admitted") {
		t.Errorf("warning = %q", warned)
	}
	// Schema-level checks still apply at load.
	bad := integrations.Config{Public: map[string]any{"builtin": map[string]any{"sessions": map[string]any{"size": "lots"}}}}
	if err := r.k.Validate(context.Background(), integrations.LevelGlobal, bad); err == nil {
		t.Error("an invalid size loaded")
	}
	// A save is still refused.
	if err := r.k.Validate(integrations.WithAdmissionCheck(context.Background()), integrations.LevelGlobal, cfg); err == nil {
		t.Error("a save of a class outside the cap was accepted")
	}
}
