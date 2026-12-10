package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/integrations"
)

// IMM-3182: a session lists its volume mounts at its start, one volume_mount
// event per mount per run, and the harness is told them in
// HUDDLE_VOLUME_MOUNTS. With no volumes, neither. Each event names its run
// (IMM-3183), and a resumed run with no mounts stores a marker so the view
// stops showing the earlier run's mounts.
// Kills: not recording at the first Hello (no events); recording at every
// Hello, a reconnect's included (count after the second Hello of one run,
// IMM-3183); not once per run (count after a resume); a missing or wrong run
// (exact bodies); no marker for a resume with no mounts (marker assertion);
// not setting the env, or setting it with no mounts (env assertions).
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
	gen := rig.storedRow(c.ID).Generation
	all := rig.db.everything()
	for _, want := range []string{
		fmt.Sprintf(`{"volume_mount":{"name":"data","path":"/mnt/data","read_only":false,"run":%d}}`, gen),
		fmt.Sprintf(`{"volume_mount":{"name":"cache","path":"/mnt/cache","read_only":true,"run":%d}}`, gen),
	} {
		if !strings.Contains(all, want) {
			t.Errorf("stored events lack %s", want)
		}
	}
	// A second Hello in the same run is a reconnect (IMM-3183): it is
	// stored, but lists no mounts again.
	hellos := strings.Count(all, `"hello":{`)
	rig.launcher.all()[0].send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{HarnessId: "reconnect", HarnessKind: LabHarnessClaude, HarnessVersion: "1"}}})
	waitUntil(t, "the reconnect's Hello", func() bool { return strings.Count(rig.db.everything(), `"hello":{`) > hellos })
	if n := strings.Count(rig.db.everything(), `"volume_mount":{`); n != 2 {
		t.Errorf("%d mount events after a reconnect, want 2", n)
	}
	// A resume is a new run and lists them again.
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	waitUntil(t, "the resume's mount events", func() bool { return strings.Count(rig.db.everything(), `"volume_mount":{`) == 4 })
	if gen2 := rig.storedRow(c.ID).Generation; gen2 == gen || !strings.Contains(rig.db.everything(), fmt.Sprintf(`"read_only":false,"run":%d}`, gen2)) {
		t.Errorf("the resume's events do not name its run %d", gen2)
	}
	// A resume whose volumes were unlinked stores the marker of its run.
	stub.set(nil, nil)
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "once more"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 3)
	gen3 := rig.storedRow(c.ID).Generation
	marker := fmt.Sprintf(`{"volume_mount":{"run":%d}}`, gen3)
	waitUntil(t, "the marker of a run with no mounts", func() bool { return strings.Contains(rig.db.everything(), marker) })
	if n := strings.Count(rig.db.everything(), `"volume_mount":{`); n != 5 {
		t.Errorf("%d mount events after a resume with none, want 5", n)
	}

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

// Kills: keeping a mount with no name, a path outside /mnt/, or a path that
// is not one folder under /mnt/ (nested, dot first, IMM-3183) (assertion);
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
		{Name: "nested", Path: "/mnt/data/sub"},
		{Name: "dot", Path: "/mnt/.hidden"},
		{Name: "dots", Path: "/mnt/a..b"},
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
	// The env takes the same rule (IMM-3183): a nested path is not passed on.
	applyVolumeMounts(env, []integrations.Mount{{Name: "nested", Path: "/mnt/data/sub"}})
	if v, ok := env[VolumeMountsEnv]; ok {
		t.Errorf("%s = %q for a nested path, want unset", VolumeMountsEnv, v)
	}
}

// IMM-3183: only a resume stores the marker of a run with no mounts; a first
// run with none stores no volume_mount event at all.
// Kills: storing the marker on a first run (dropping the resume check).
func TestVolumeMountFirstRunWithNoMountsStoresNoMarker(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	// The turn's end is stored after the Hello's events, so by then any
	// marker of the first Hello is stored too.
	waitUntil(t, "the turn's end stored", func() bool { return strings.Contains(rig.db.everything(), `"turn_completed":{`) })
	if all := rig.db.everything(); strings.Contains(all, `"volume_mount":{`) {
		t.Errorf("a first run with no mounts stored a volume_mount event: %s", all)
	}
}
