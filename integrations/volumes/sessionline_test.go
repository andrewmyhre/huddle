package volumes

import (
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

// IMM-3054. Kills: listing a kind with no mounts, dropping a path, losing the
// read-only mark.
func TestSessionLine(t *testing.T) {
	t.Parallel()
	i := &Integration{}
	if _, ok := i.SessionLine(integrations.SessionLaunch{}); ok {
		t.Error("a launch with no mounts is listed")
	}
	line, ok := i.SessionLine(integrations.SessionLaunch{Mounts: []integrations.Mount{
		{Name: "data", ClaimName: "claim-data", Path: "/mnt/data"},
		{Name: "cache", Path: "/mnt/cache", ReadOnly: true},
	}})
	want := "mounted volumes: `cache` at `/mnt/cache` (read-only), `data` at `/mnt/data`. They persist across sessions of the project."
	if !ok || line != want {
		t.Errorf("line = %q, want %q", line, want)
	}
}
