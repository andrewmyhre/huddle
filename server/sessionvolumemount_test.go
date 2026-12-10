package server

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

// IMM-3182: a session lists its volume mounts at its start, one volume_mount
// event per mount per run, and the harness is told them in
// HUDDLE_VOLUME_MOUNTS. With no volumes, neither.
// Kills: not recording at the first Hello (no events); recording at every
// Hello or not once per run (count after a resume); not setting the env, or
// setting it with no mounts (env assertions).
func TestVolumeMountEventsAreStoredOncePerRun(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	stub := &mounterStub{}
	ms := mountsOf("data", "cache")
	ms[1].ReadOnly = true
	stub.set(ms, nil)
	rig.api.WithSessionMounters(registryOf(t, stub), nil)

	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	waitUntil(t, "the mount events", func() bool { return strings.Count(rig.db.everything(), `"volume_mount":{`) == 2 })
	all := rig.db.everything()
	for _, want := range []string{
		`{"volume_mount":{"name":"data","path":"/mnt/data","read_only":false}}`,
		`{"volume_mount":{"name":"cache","path":"/mnt/cache","read_only":true}}`,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("stored events lack %s", want)
		}
	}
	// A resume is a new run and lists them again.
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	waitUntil(t, "the resume's mount events", func() bool { return strings.Count(rig.db.everything(), `"volume_mount":{`) == 4 })

	env := rig.launcher.all()[0].spec.Env[VolumeMountsEnv]
	var got []VolumeMountEvent
	if err := json.Unmarshal([]byte(env), &got); err != nil {
		t.Fatalf("%s = %q: %v", VolumeMountsEnv, env, err)
	}
	want := []VolumeMountEvent{{Name: "data", Path: "/mnt/data"}, {Name: "cache", Path: "/mnt/cache", ReadOnly: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %+v, want %+v", VolumeMountsEnv, got, want)
	}

	// A project with no volumes stores no event and sets no env.
	none := newConvAPIRig(t, nil)
	c2 := none.create(t, "hi")
	none.waitTurns(t, c2.ID, 1)
	if strings.Contains(none.db.everything(), volumeMountEventKind) {
		t.Error("a session with no volumes stored a volume_mount event")
	}
	if v, ok := none.launcher.all()[0].spec.Env[VolumeMountsEnv]; ok {
		t.Errorf("%s = %q with no volumes, want unset", VolumeMountsEnv, v)
	}
}

// Kills: keeping a mount with no name or a path outside /mnt/ (assertion);
// not cleaning control characters (assertion); a project secret named
// HUDDLE_VOLUME_MOUNTS surviving a launch with no mounts (assertion).
func TestVolumeMountEventsSkipMalformedMounts(t *testing.T) {
	t.Parallel()
	got := volumeMountEvents([]integrations.Mount{
		{Name: "ok", Path: "/mnt/ok"},
		{Name: "", Path: "/mnt/noname"},
		{Name: "etc", Path: "/etc"},
		{Name: "root", Path: "/mnt/"},
		{Name: "up", Path: "/mnt/../etc"},
		{Name: "a\nb", Path: "/mnt/ab", ReadOnly: true},
	}, nil)
	want := []VolumeMountEvent{{Name: "ok", Path: "/mnt/ok"}, {Name: "a b", Path: "/mnt/ab", ReadOnly: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events = %+v, want %+v", got, want)
	}
	env := map[string]string{VolumeMountsEnv: "planted"}
	applyVolumeMounts(env, nil)
	if v, ok := env[VolumeMountsEnv]; ok {
		t.Errorf("%s = %q with no mounts, want unset", VolumeMountsEnv, v)
	}
}
