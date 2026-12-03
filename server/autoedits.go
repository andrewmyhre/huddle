package server

import (
	"encoding/json"
	"path"
	"strings"
)

// Auto-accept edits (IMM-2579). In this mode a file edit runs without a
// prompt when its target is inside the session's working directory, and
// every other call is asked as in Ask mode. It is decided in the same place
// as Auto, autoAllowPending, so an allowed edit is recorded the same way (a
// permission_requested and a permission_resolved, here answered_by
// PERMISSION_ANSWERER_AUTO_EDITS).
//
// "Inside the working directory" is checked twice, because Huddle cannot see
// the harness's filesystem and a path's text does not say where a symlink
// leads:
//
//   - By text, here: the path the model gave is absolute, has no ".."
//     segment (not even one that would cancel out), and after cleaning is
//     strictly under the working directory the agent reported.
//   - By the harness's own resolution: it reports the real path of the target
//     (symlinks followed; a file not yet created resolves through its parent)
//     and of the working directory, and the first must be strictly under the
//     second. A harness that reports neither, a relative path, a dangling
//     symlink and every other case it cannot resolve leave the pair empty,
//     and an empty pair is asked.
//
// Not covered, and said plainly: a symlink swapped in after the harness
// resolved the path and before the tool wrote (a race inside the agent's own
// container), and an edit made through Bash, which is not an edit tool here
// and is asked.

// editTools are the tools Auto-accept edits may allow, and the input field
// that names each one's target.
var editTools = map[string]string{
	"Write":        "file_path",
	"Edit":         "file_path",
	"MultiEdit":    "file_path",
	"NotebookEdit": "notebook_path",
}

// isEditTool reports whether tool is one Auto-accept edits may allow.
func isEditTool(tool string) bool {
	_, ok := editTools[tool]
	return ok
}

// strictlyInside reports whether p is a path under dir, not dir itself. Both
// must be absolute and already clean.
func strictlyInside(p, dir string) bool {
	if !path.IsAbs(p) || !path.IsAbs(dir) || dir == "/" {
		return false
	}
	return strings.HasPrefix(p, dir+"/")
}

// hasDotDot reports whether p has a ".." segment.
func hasDotDot(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// acceptEditsAllows reports whether held call c is a file edit that
// Auto-accept edits allows: an edit tool, whole input, a target that is
// inside the working directory by its text and by the harness's resolution.
func acceptEditsAllows(c heldCall) bool {
	field, ok := editTools[c.toolName]
	if !ok || c.truncated {
		return false
	}
	var in map[string]any
	if err := json.Unmarshal([]byte(c.input), &in); err != nil {
		return false
	}
	target, _ := in[field].(string)
	if target == "" || !path.IsAbs(target) || hasDotDot(target) {
		return false
	}
	if c.cwd == "" || !path.IsAbs(c.cwd) || hasDotDot(c.cwd) {
		return false
	}
	if !strictlyInside(path.Clean(target), path.Clean(c.cwd)) {
		return false
	}
	if c.targetReal == "" || c.cwdReal == "" || hasDotDot(c.targetReal) || hasDotDot(c.cwdReal) {
		return false
	}
	return strictlyInside(path.Clean(c.targetReal), path.Clean(c.cwdReal))
}
