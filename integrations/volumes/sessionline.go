package volumes

import (
	"sort"
	"strings"

	"github.com/andrewmyhre/huddle/integrations"
)

var _ integrations.SessionDescriber = (*Integration)(nil)

// SessionLine is the volumes line in session.md (IMM-3054): each mounted
// volume's name and path. It is left out when the launch mounts none.
func (*Integration) SessionLine(in integrations.SessionLaunch) (string, bool) {
	if len(in.Mounts) == 0 {
		return "", false
	}
	parts := make([]string, len(in.Mounts))
	for i, m := range in.Mounts {
		parts[i] = integrations.CodeSpan(m.Name) + " at " + integrations.CodeSpan(m.Path)
		if m.ReadOnly {
			parts[i] += " (read-only)"
		}
	}
	sort.Strings(parts)
	return "mounted volumes: " + strings.Join(parts, ", ") + ". They persist across sessions of the project.", true
}
