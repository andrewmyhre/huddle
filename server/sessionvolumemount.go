package server

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/andrewmyhre/huddle/integrations"
)

// The volume_mount session event (IMM-3182): one per project volume the
// session's pod mounts, stored once per run (a launch or a resume, not a
// reconnect) so the session view lists the mounts at its start, the way it
// lists repository clones. The server knows the mounts itself, so no harness
// report is needed; the text is cleaned like a clone report's all the same.

// volumeMountEventKind is the stored kind of a volume mount.
const volumeMountEventKind = "volume_mount"

// VolumeMountsEnv tells the harness which volumes are mounted (IMM-3182), so
// its system prompt can name them: a JSON list of {name, path, read_only}.
// It is unset when the launch mounts none.
const VolumeMountsEnv = "HUDDLE_VOLUME_MOUNTS"

// volumeMountRoot is where project volumes are mounted (/mnt/<name>).
const volumeMountRoot = "/mnt/"

// volumeMountFolder is the one folder under /mnt/ a mount may name, the
// harness's rule (IMM-3183): no nesting, no dot first, no "..".
var volumeMountFolder = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

const (
	maxVolumeMountText = 200
	// maxVolumeMountEvents bounds the events one run stores.
	maxVolumeMountEvents = 100
)

// VolumeMountEvent is the stored event body, {"volume_mount": {...}}, and one
// entry of VolumeMountsEnv.
type VolumeMountEvent struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"read_only"`
	// Run is the session generation of the run that stored the event
	// (IMM-3183), so the session view shows only the latest run's mounts.
	// It is not in VolumeMountsEnv.
	Run int64 `json:"run,omitempty"`
}

// volumeMountRunMarker is the body a resumed run with no mounts stores
// (IMM-3183): {"volume_mount": {"run": N}}, no name, so the session view
// knows a newer run mounts nothing and stops showing the earlier rows.
type volumeMountRunMarker struct {
	Run int64 `json:"run"`
}

// validVolumeMountPath reports whether path is /mnt/<folder>, one folder
// that volumeMountFolder allows (IMM-3183), as the harness requires.
func validVolumeMountPath(path string) bool {
	folder, ok := strings.CutPrefix(path, volumeMountRoot)
	return ok && volumeMountFolder.MatchString(folder) && !strings.Contains(folder, "..")
}

// volumeMountEvents are the mounts as events (IMM-3182): a mount with no name,
// or a path that is not /mnt/<folder> (IMM-3183), is skipped.
func volumeMountEvents(mounts []integrations.Mount, scrub func(string) string) []VolumeMountEvent {
	var out []VolumeMountEvent
	for _, m := range mounts {
		ev := VolumeMountEvent{
			Name:     cleanRepoCloneText(m.Name, maxVolumeMountText, scrub),
			Path:     cleanRepoCloneText(m.Path, maxVolumeMountText, scrub),
			ReadOnly: m.ReadOnly,
		}
		if ev.Name == "" || !validVolumeMountPath(ev.Path) {
			continue
		}
		out = append(out, ev)
		if len(out) == maxVolumeMountEvents {
			break
		}
	}
	return out
}

// applyVolumeMounts sets VolumeMountsEnv for the launch's mounts (IMM-3182),
// and removes it when there are none, so a project secret of that name does
// not pass for one.
func applyVolumeMounts(env map[string]string, mounts []integrations.Mount) {
	delete(env, VolumeMountsEnv)
	evs := volumeMountEvents(mounts, nil)
	if len(evs) == 0 {
		return
	}
	if b, err := json.Marshal(evs); err == nil {
		env[VolumeMountsEnv] = string(b)
	}
}

// recordVolumeMounts stores one volume_mount event per mount of the run
// (IMM-3182). The run calls it once, at its first Hello. Each event carries
// the run's generation (IMM-3183); a resumed run with no mounts stores one
// marker instead, so the earlier run's mounts stop showing. A first run with
// none stores nothing: there is nothing earlier to hide.
func (r *sessionRun) recordVolumeMounts() {
	evs := volumeMountEvents(r.mountList, r.scrub.text)
	var bodies [][]byte
	for _, ev := range evs {
		ev.Run = r.gen
		if body, err := json.Marshal(map[string]VolumeMountEvent{"volume_mount": ev}); err == nil {
			bodies = append(bodies, body)
		}
	}
	if len(evs) == 0 && r.resumedFrom != "" {
		if body, err := json.Marshal(map[string]volumeMountRunMarker{"volume_mount": {Run: r.gen}}); err == nil {
			bodies = append(bodies, body)
		}
	}
	if len(bodies) == 0 {
		return
	}
	now := r.c.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, body := range bodies {
		r.seq++
		r.pending = append(r.pending, sessionEvent{seq: r.seq, receivedAt: now, kind: volumeMountEventKind, event: body})
	}
}
