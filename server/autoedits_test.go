package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Auto-accept edits (IMM-2579): the edit rule call by call, then end to end
// through the real hub and the fake harness.

func editInput(field, p string) string {
	b, _ := json.Marshal(map[string]string{field: p})
	return string(b)
}

// editCall is a held Write at target with the harness's resolution of it.
func editCall(target, targetReal string) heldCall {
	return heldCall{kind: heldPermission, id: "r", toolName: "Write", input: editInput("file_path", target),
		cwd: "/work", targetReal: targetReal, cwdReal: "/work"}
}

func TestAcceptEditsAllows(t *testing.T) {
	t.Parallel()
	nb := heldCall{toolName: "NotebookEdit", input: editInput("notebook_path", "/work/n.ipynb"), cwd: "/work", targetReal: "/work/n.ipynb", cwdReal: "/work"}
	for _, tc := range []struct {
		name string
		c    heldCall
		want bool
	}{
		{"a file in the working directory", editCall("/work/a.go", "/work/a.go"), true},
		{"a nested new file", editCall("/work/x/y/z.go", "/work/x/y/z.go"), true},
		{"a doubled slash and a dot segment clean to inside", editCall("/work//x/./a.go", "/work/x/a.go"), true},
		{"a notebook", nb, true},
		{"outside by text", editCall("/etc/passwd", "/etc/passwd"), false},
		{"a sibling directory sharing the prefix", editCall("/workshop/a.go", "/workshop/a.go"), false},
		{"the working directory itself", editCall("/work", "/work"), false},
		{"a dot-dot that stays inside", editCall("/work/x/../a.go", "/work/a.go"), false},
		{"a dot-dot that leaves", editCall("/work/../etc/passwd", "/etc/passwd"), false},
		{"a symlink inside that leads out (real path outside)", editCall("/work/link/a.go", "/etc/a.go"), false},
		{"outside by text though the harness says inside", editCall("/etc/passwd", "/work/passwd"), false},
		{"a real path with an uncleaned dot-dot that stays inside", editCall("/work/a.go", "/work/x/../a.go"), false},
		{"a real path with a dot-dot", editCall("/work/a.go", "/work/x/../../etc/a.go"), false},
		{"no real target reported", editCall("/work/a.go", ""), false},
		{"a relative path", editCall("a.go", "/work/a.go"), false},
		{"an empty path", editCall("", "/work/a.go"), false},
	} {
		if got := acceptEditsAllows(tc.c, nil); got != tc.want {
			t.Errorf("%s: allowed = %v, want %v", tc.name, got, tc.want)
		}
	}
	// Fields of the call itself.
	noCwd := editCall("/work/a.go", "/work/a.go")
	noCwd.cwd = ""
	noRealCwd := editCall("/work/a.go", "/work/a.go")
	noRealCwd.cwdReal = ""
	realCwdElsewhere := editCall("/work/a.go", "/work/a.go")
	realCwdElsewhere.cwdReal = "/mnt/other"
	cwdDots := editCall("/work/a.go", "/work/a.go")
	cwdDots.cwd = "/work/../work"
	trunc := editCall("/work/a.go", "/work/a.go")
	trunc.truncated = true
	bad := editCall("/work/a.go", "/work/a.go")
	bad.input = "{"
	bash := editCall("/work/a.go", "/work/a.go")
	bash.toolName = "Bash"
	read := editCall("/work/a.go", "/work/a.go")
	read.toolName = "Read"
	wrongField := editCall("/work/a.go", "/work/a.go")
	wrongField.toolName = "NotebookEdit"
	for name, c := range map[string]heldCall{"no cwd reported": noCwd, "no real cwd": noRealCwd, "the real cwd is elsewhere": realCwdElsewhere,
		"a cwd with a dot-dot": cwdDots, "a truncated input": trunc, "unreadable input": bad, "Bash": bash, "Read": read, "the wrong path field": wrongField} {
		if acceptEditsAllows(c, nil) {
			t.Errorf("%s: allowed, want asked", name)
		}
	}
}

// modeResolutions counts the stored resolutions answered by Auto or Auto-accept edits.
func (rig *convAPIRig) modeResolutions(t *testing.T, id string) int {
	t.Helper()
	n := 0
	for _, r := range rig.resolutions(t, id) {
		if strings.Contains(r, "ANSWERER_AUTO") {
			n++
		}
	}
	return n
}

// waitHeld waits for a pending permission request and fails at once, with an
// assertion, if the call was allowed by a mode instead (a wrong allow would
// otherwise show only as a 30 second timeout).
func (rig *convAPIRig) waitHeld(t *testing.T, id string, autoBefore int) LabPermissionRequest {
	t.Helper()
	var held []LabPermissionRequest
	waitUntil(t, "the call to be held or allowed", func() bool {
		held = pendingRequests(rig.get(t, id))
		if len(held) > 0 {
			return true
		}
		if n := rig.modeResolutions(t, id); n > autoBefore {
			t.Fatalf("the call was allowed by a mode (%d resolutions by a mode, %d before it), want it held", n, autoBefore)
		}
		return false
	})
	return held[0]
}

// editsRig is a permission rig whose harness reports /work as its working
// directory and sweeps only on demand.
func editsRig(t *testing.T) *convAPIRig {
	t.Helper()
	rig := newPermissionRig(t, map[string]string{"FAKE_CWD": "/work"})
	rig.api.runner.permissionModeSweepEvery = time.Hour
	return rig
}

const editsResolution = "PERMISSION_OUTCOME_ALLOWED/PERMISSION_ANSWERER_AUTO_EDITS"

// TestAcceptEditsModeAllowsAnEditInsideAndAsksAboutTheRest: in the mode a
// Write inside /work runs with no prompt, recorded as a requested and
// resolved pair answered by AUTO_EDITS; a Write outside, one through a
// symlink, a Bash call and a Read are held as in Ask mode.
func TestAcceptEditsModeAllowsAnEditInsideAndAsksAboutTheRest(t *testing.T) {
	t.Parallel()
	rig := editsRig(t)
	c := rig.create(t, "write /work/a.go")
	rig.waitPending(t, c.ID)
	code, out := rig.setMode(t, c.ID, PermissionModeAcceptEdits)
	if code != http.StatusOK || out.Body.Mode != PermissionModeAcceptEdits || out.Body.PreviousMode != PermissionModeAsk || out.Body.AllowedPending != 1 {
		t.Fatalf("set = %d %+v, want 200 accept_edits from ask with the pending edit allowed", code, out.Body)
	}
	rig.waitTurns(t, c.ID, 1)
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAcceptEdits {
		t.Fatalf("mode = %q, want accept_edits", got)
	}

	// A new edit inside is never held.
	rig.send(t, c.ID, "write /work/sub/b.go")
	rig.waitTurns(t, c.ID, 2)
	if got := rig.answeredBy(t, c.ID, 2); len(got) != 2 || got[0] != editsResolution || got[1] != editsResolution {
		t.Fatalf("resolutions = %v, want both allowed by AUTO_EDITS", got)
	}
	pollFor(5*time.Second, func() bool {
		k := rig.storedKinds(c.ID)
		return k["permission_requested"] == 2 && k["permission_resolved"] == 2
	})
	if k := rig.storedKinds(c.ID); k["permission_requested"] != 2 || k["permission_resolved"] != 2 {
		t.Fatalf("stored kinds = %v, want both edits visible as a requested and resolved pair", k)
	}
	if got := pendingRequests(rig.get(t, c.ID)); len(got) != 0 {
		t.Fatalf("pending = %+v, want none", got)
	}

	run := rig.api.runner.activeSession(c.ID)
	for _, held := range []string{"write /etc/passwd", "write /work/link/c.go -> /etc/c.go", "run ls", "read /work/a.go"} {
		before := rig.modeResolutions(t, c.ID)
		rig.send(t, c.ID, held)
		req := rig.waitHeld(t, c.ID, before)
		if n := run.autoAllowPending(t.Context()); n != 0 {
			t.Fatalf("%q: autoAllowPending allowed %d, want it held", held, n)
		}
		if got := pendingRequests(rig.get(t, c.ID)); len(got) != 1 || got[0].RequestID != req.RequestID {
			t.Fatalf("%q: pending = %+v, want it still held", held, got)
		}
		if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": false}); code != http.StatusOK {
			t.Fatalf("%q: deny = %d", held, code)
		}
		waitUntil(t, "the held call to close", func() bool { return len(pendingRequests(rig.get(t, c.ID))) == 0 })
	}
	for _, got := range rig.answeredBy(t, c.ID, 6)[2:] {
		if strings.Contains(got, "AUTO") {
			t.Fatalf("a held call was answered by a mode: %v", got)
		}
	}
}

// TestAcceptEditsModeAllowsAGitHookInside: with the config-path rule gone
// (IMM-2622), an edit to .git/hooks/x inside the working directory runs with
// no prompt and no notice, and is recorded as allowed by AUTO_EDITS.
func TestAcceptEditsModeAllowsAGitHookInside(t *testing.T) {
	t.Parallel()
	rig := editsRig(t)
	c := rig.create(t, "write /work/.git/hooks/x")
	rig.waitHeld(t, c.ID, 0)
	if code, out := rig.setMode(t, c.ID, PermissionModeAcceptEdits); code != http.StatusOK || out.Body.AllowedPending != 1 {
		t.Fatalf("set = %d %+v, want the hook edit allowed", code, out.Body)
	}
	waitUntil(t, "no pending", func() bool { return len(pendingRequests(rig.get(t, c.ID))) == 0 })
	if got := rig.answeredBy(t, c.ID, 1); got[0] != editsResolution {
		t.Fatalf("resolutions = %v, want allowed by AUTO_EDITS", got)
	}
}

// TestAcceptEditsModeAllowsACredentialPathInside: with the deny list gone
// (IMM-2622) nothing holds an in-directory edit back.
func TestAcceptEditsModeAllowsACredentialPathInside(t *testing.T) {
	t.Parallel()
	rig := editsRig(t)
	c := rig.create(t, "write /work/.ssh/id_rsa")
	rig.waitHeld(t, c.ID, 0)
	if code, out := rig.setMode(t, c.ID, PermissionModeAcceptEdits); code != http.StatusOK || out.Body.AllowedPending != 1 {
		t.Fatalf("set = %d %+v, want the in-directory edit allowed", code, out.Body)
	}
	waitUntil(t, "no pending", func() bool { return len(pendingRequests(rig.get(t, c.ID))) == 0 })
}

// TestAcceptEditsModeRereadsTheModeBeforeEachSend: with two edits held and
// the mode reading accept_edits once and ask after, only the first is sent.
func TestAcceptEditsModeRereadsTheModeBeforeEachSend(t *testing.T) {
	t.Parallel()
	rig := editsRig(t)
	c := rig.create(t, "write /work/one.go")
	rig.waitPending(t, c.ID)
	rig.send(t, c.ID, "write /work/two.go")
	run := rig.api.runner.activeSession(c.ID)
	waitUntil(t, "two prompts held", func() bool {
		v, ok := run.liveView()
		n := 0
		if ok {
			for _, h := range heldCalls(v) {
				if h.kind == heldPermission && !h.answered {
					n++
				}
			}
		}
		return n == 2
	})
	rig.setModeInStore(t, c.ID, PermissionModeAcceptEdits)
	rig.db.mu.Lock()
	rig.db.askAfterReads = 1
	rig.db.mu.Unlock()
	if n := run.autoAllowPending(t.Context()); n != 1 {
		t.Fatalf("autoAllowPending allowed %d, want 1: the mode went back to ask before the second send", n)
	}
}

// TestAcceptEditsRights: the same rights as Auto. Create alone and Answer
// alone are refused for turning it on, Answer alone turns it off.
func TestAcceptEditsRights(t *testing.T) {
	t.Parallel()
	rig := editsRig(t)
	c := rig.create(t, "write /work/a.go")
	rig.waitPending(t, c.ID)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer))
	if code, _ := rig.setMode(t, c.ID, PermissionModeAcceptEdits); code != http.StatusForbidden {
		t.Fatalf("accept_edits with Answer only = %d, want 403", code)
	}
	if code := rig.setProjectMode(t, PermissionModeAcceptEdits); code != http.StatusForbidden {
		t.Fatalf("default accept_edits with Answer only = %d, want 403", code)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, rulesCreate))
	if code, _ := rig.setMode(t, c.ID, PermissionModeAcceptEdits); code != http.StatusForbidden {
		t.Fatalf("accept_edits with Create only = %d, want 403", code)
	}
	if got := pendingRequests(rig.get(t, c.ID)); len(got) != 1 {
		t.Fatalf("a refused change released the prompt: %+v", got)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesCreate, rulesRead))
	if code, _ := rig.setMode(t, c.ID, PermissionModeAcceptEdits); code != http.StatusOK {
		t.Fatalf("accept_edits with both = %d, want 200", code)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer))
	if code, out := rig.setMode(t, c.ID, PermissionModeAsk); code != http.StatusOK || out.Body.PreviousMode != PermissionModeAcceptEdits {
		t.Fatalf("turning it off with Answer only = %d %+v, want 200 from accept_edits", code, out.Body)
	}
}

// TestAcceptEditsIsNotInheritedByATokenAndResetsOnRelaunch: the project
// default accept_edits starts a person's session in it and a token's in
// Ask; and a relaunch puts it back to Ask with an audit row.
func TestAcceptEditsIsNotInheritedByATokenAndResetsOnRelaunch(t *testing.T) {
	t.Parallel()
	rig := editsRig(t)
	if code := rig.setProjectMode(t, PermissionModeAcceptEdits); code != http.StatusOK {
		t.Fatalf("set default = %d", code)
	}
	person := rig.create(t, "write /work/a.go")
	rig.waitTurns(t, person.ID, 1)
	if got := rig.get(t, person.ID).Body.Conversation.PermissionMode; got != PermissionModeAcceptEdits {
		t.Fatalf("a person's session = %q, want accept_edits", got)
	}
	if got := rig.answeredBy(t, person.ID, 1); got[0] != editsResolution {
		t.Fatalf("resolutions = %v, want the first edit allowed by AUTO_EDITS", got)
	}

	auth := "Bearer " + rig.mint(t, rig.project, "ci-bot")
	rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "write /work/a.go"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with token = %d: %s", rec.Code, rec.Body)
	}
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	rig.waitPending(t, created.Body.Conversation.ID)
	if got := rig.get(t, created.Body.Conversation.ID).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("a token's session = %q, want ask", got)
	}

	rig.waitHarnessGone(t, person.ID)
	rig.send(t, person.ID, "write /work/b.go")
	rig.waitPending(t, person.ID)
	if got := rig.get(t, person.ID).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("mode after the relaunch = %q, want ask", got)
	}
	audits := rig.modeAudits()
	want := "relaunch|permission_mode|set|conversation " + person.ID + ": accept_edits -> ask"
	if len(audits) == 0 || audits[len(audits)-1] != want {
		t.Fatalf("audits = %v, want the last to be %q", audits, want)
	}
}

// cloneCall is a held Write at target, outside the working directory, with the
// harness's resolution of it and of its /repos/<name> folder (IMM-3055).
func cloneCall(target, targetReal, rootReal string) heldCall {
	c := editCall(target, targetReal)
	c.rootReal = rootReal
	return c
}

func TestAcceptEditsAllowsClones(t *testing.T) {
	t.Parallel()
	roots := cloneRootsOf(repoClones([]string{"acme/x", "acme/web"}))
	if len(roots) != 2 || roots[0] != "/repos/x" || roots[1] != "/repos/web" {
		t.Fatalf("roots = %v", roots)
	}
	for _, tc := range []struct {
		name  string
		c     heldCall
		roots []string
		want  bool
	}{
		{"a file in a clone", cloneCall("/repos/x/a.go", "/repos/x/a.go", "/repos/x"), roots, true},
		{"a new nested file in the second clone", cloneCall("/repos/web/s/n/a.go", "/repos/web/s/n/a.go", "/repos/web"), roots, true},
		{"uncleaned slashes clean to inside", cloneCall("/repos/x//s/./a.go", "/repos/x/s/a.go", "/repos/x"), roots, true},
		{"a symlink inside the clone leading out", cloneCall("/repos/x/link/a.go", "/etc/a.go", "/repos/x"), roots, false},
		{"a symlink inside the clone leading to a sibling clone", cloneCall("/repos/x/link/a.go", "/repos/web/a.go", "/repos/x"), roots, false},
		{"a symlinked clone root (real root elsewhere)", cloneCall("/repos/x/a.go", "/etc/a.go", "/etc"), roots, false},
		{"a symlinked clone root, harness lies about the target", cloneCall("/repos/x/a.go", "/repos/x/a.go", "/etc"), roots, false},
		{"an old harness: no root real path", cloneCall("/repos/x/a.go", "/repos/x/a.go", ""), roots, false},
		{"no real target", cloneCall("/repos/x/a.go", "", "/repos/x"), roots, false},
		{"a dot-dot that stays inside", cloneCall("/repos/x/s/../a.go", "/repos/x/a.go", "/repos/x"), roots, false},
		{"a dot-dot that leaves", cloneCall("/repos/x/../../etc/a", "/etc/a", "/repos/x"), roots, false},
		{"a real path with a dot-dot", cloneCall("/repos/x/a.go", "/repos/x/s/../a.go", "/repos/x"), roots, false},
		{"a prefix sibling", cloneCall("/repos/x2/a.go", "/repos/x2/a.go", "/repos/x2"), roots, false},
		{"a partial clone folder", cloneCall("/repos/.x.partial/a.go", "/repos/.x.partial/a.go", "/repos/.x.partial"), roots, false},
		{"a repo not in the list", cloneCall("/repos/other/a.go", "/repos/other/a.go", "/repos/other"), roots, false},
		{"the clone folder itself", cloneCall("/repos/x", "/repos/x", "/repos/x"), roots, false},
		{"real target outside the root though raw is inside", cloneCall("/repos/x/a.go", "/repos/web/a.go", "/repos/x"), roots, false},
		{"real target is the root", cloneCall("/repos/x/a.go", "/repos/x", "/repos/x"), roots, false},
		{"the session has no clones", cloneCall("/repos/x/a.go", "/repos/x/a.go", "/repos/x"), nil, false},
		{"a root that is not clean is not a root", cloneCall("/repos/x/a.go", "/repos/x/a.go", "/repos/x"), []string{"/repos//x"}, false},
		{"a root of /", cloneCall("/etc/a.go", "/etc/a.go", "/"), []string{"/"}, false},
	} {
		if got := acceptEditsAllows(tc.c, tc.roots); got != tc.want {
			t.Errorf("%s: allowed = %v, want %v", tc.name, got, tc.want)
		}
	}
	// A tool that is not an edit, or a truncated input, never reaches the clone rule.
	bash := cloneCall("/repos/x/a.go", "/repos/x/a.go", "/repos/x")
	bash.toolName = "Bash"
	trunc := cloneCall("/repos/x/a.go", "/repos/x/a.go", "/repos/x")
	trunc.truncated = true
	for name, c := range map[string]heldCall{"Bash": bash, "truncated": trunc} {
		if acceptEditsAllows(c, roots) {
			t.Errorf("%s: allowed, want asked", name)
		}
	}
	// The working directory still allows by itself when the roots do not apply.
	if !acceptEditsAllows(editCall("/work/a.go", "/work/a.go"), roots) {
		t.Error("an edit in the working directory is asked once clones exist")
	}
}
