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
// The session's own cloned repositories (IMM-3055) count as inside too. The
// server knows them (repoClones at launch: /repos/<folder> for each linked
// repository) and the harness reports one more resolution, the real path of
// the target's /repos/<name> folder. An edit is allowed there when the text
// is strictly under a clone folder, the real target is strictly under the
// same folder, and the folder's own real path is the folder (a symlinked
// folder is asked). A clone that failed or was skipped is still in the list,
// because the server cannot see the outcome: with no clone there is no repo
// content to edit, and a folder the agent made itself at that path is the
// agent's own scratch space on its own volume, reachable by the same edit
// tools in the working directory anyway; symlinks out of it fail the real
// path checks.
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

// cloneRootsOf is the folder of each clone in a launch's list.
func cloneRootsOf(clones []RepoClone) []string {
	var out []string
	for _, c := range clones {
		out = append(out, c.Path)
	}
	return out
}

// cloneEditAllows reports whether the edit of clean raw target is inside one
// of the session's own clone folders (IMM-3055). The roots are the server's
// (repoClones at launch), never the harness's. It needs the same two checks
// as the working directory, with one more for the root itself: the raw
// target is strictly under a root; the harness's real target is strictly
// under that same root; and the harness's real path of the target's
// /repos/<name> folder equals the root exactly, which a symlinked root
// (/repos/x pointing at /etc, or at another clone) never does. A harness that
// does not report the root real path is asked.
func cloneEditAllows(c heldCall, target string, cloneRoots []string) bool {
	if c.rootReal == "" || c.targetReal == "" || hasDotDot(c.rootReal) || hasDotDot(c.targetReal) {
		return false
	}
	for _, root := range cloneRoots {
		if root == "" || hasDotDot(root) || path.Clean(root) != root {
			continue
		}
		if !strictlyInside(target, root) {
			continue
		}
		return c.rootReal == root && strictlyInside(path.Clean(c.targetReal), root)
	}
	return false
}

// acceptEditsAllows reports whether held call c is a file edit that
// Auto-accept edits allows: an edit tool, whole input, a target that is
// inside the working directory, or inside one of the session's clone
// folders (cloneRoots), by its text and by the harness's resolution.
func acceptEditsAllows(c heldCall, cloneRoots []string) bool {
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
		return cloneEditAllows(c, path.Clean(target), cloneRoots)
	}
	if c.targetReal == "" || c.cwdReal == "" || hasDotDot(c.targetReal) || hasDotDot(c.cwdReal) {
		return false
	}
	return strictlyInside(path.Clean(c.targetReal), path.Clean(c.cwdReal))
}
