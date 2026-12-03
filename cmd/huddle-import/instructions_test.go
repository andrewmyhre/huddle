package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runInstr(t *testing.T, f *fakeAPI, files map[string]string, mode string, cookie bool) (string, error) {
	t.Helper()
	root := tree(t, files)
	o := opts(root)
	o.Instructions = mode
	var out bytes.Buffer
	err := Run(context.Background(), o, f.api(cookie), &out)
	return out.String(), err
}

func putCount(f *fakeAPI) int {
	n := 0
	for _, r := range f.reqs {
		if r == "PUT /api/v1/projects/media/instructions" {
			n++
		}
	}
	return n
}

func TestInstructionsClaudeOnly(t *testing.T) {
	f := newFake(t)
	out, err := runInstr(t, f, map[string]string{"CLAUDE.md": "be kind\n"}, "", true)
	if err != nil || f.instr != "be kind" || !strings.Contains(out, "set from CLAUDE.md (7 bytes)") {
		t.Fatalf("err=%v instr=%q\n%s", err, f.instr, out)
	}
	if string(f.files["CLAUDE.md"]) != "be kind\n" {
		t.Errorf("file not imported too")
	}
}

func TestInstructionsAgentsOnly(t *testing.T) {
	f := newFake(t)
	_, err := runInstr(t, f, map[string]string{"AGENTS.md": "agents"}, "", true)
	if err != nil || f.instr != "agents" {
		t.Fatalf("err=%v instr=%q", err, f.instr)
	}
}

func TestInstructionsIdenticalUsesOneCopy(t *testing.T) {
	f := newFake(t)
	root := tree(t, map[string]string{"CLAUDE.md": "same\n"})
	if err := os.Symlink("CLAUDE.md", filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	o := opts(root)
	if err := Run(context.Background(), o, f.api(true), &bytes.Buffer{}); err != nil || f.instr != "same" {
		t.Fatalf("symlink: err=%v instr=%q", err, f.instr)
	}
	f2 := newFake(t)
	if _, err := runInstr(t, f2, map[string]string{"CLAUDE.md": "same\n", "AGENTS.md": "same"}, "", true); err != nil || f2.instr != "same" {
		t.Fatalf("copies: err=%v instr=%q", err, f2.instr)
	}
}

func TestInstructionsDifferingUseBothUnderHeadings(t *testing.T) {
	f := newFake(t)
	_, err := runInstr(t, f, map[string]string{"CLAUDE.md": "one", "AGENTS.md": "two"}, "", true)
	want := "# CLAUDE.md\n\none\n\n# AGENTS.md\n\ntwo"
	if err != nil || f.instr != want {
		t.Fatalf("err=%v instr=%q", err, f.instr)
	}
}

func TestInstructionsExistingKeptAndOverwrite(t *testing.T) {
	f := newFake(t)
	f.instr = "edited in Huddle"
	out, err := runInstr(t, f, map[string]string{"CLAUDE.md": "from file"}, "", true)
	if err != nil || f.instr != "edited in Huddle" || putCount(f) != 0 || !strings.Contains(out, "instructions: kept") {
		t.Fatalf("kept: err=%v instr=%q\n%s", err, f.instr, out)
	}
	out, err = runInstr(t, f, map[string]string{"CLAUDE.md": "from file"}, InstrOverwrite, true)
	if err != nil || f.instr != "from file" || !strings.Contains(out, "set from CLAUDE.md") {
		t.Fatalf("overwrite: err=%v instr=%q\n%s", err, f.instr, out)
	}
}

func TestInstructionsSkipTouchesNothing(t *testing.T) {
	f := newFake(t)
	_, err := runInstr(t, f, map[string]string{"CLAUDE.md": "x"}, InstrSkip, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range f.reqs {
		if strings.HasSuffix(r, "/instructions") {
			t.Errorf("skip sent %q", r)
		}
	}
	if string(f.files["CLAUDE.md"]) != "x" {
		t.Errorf("file not imported")
	}
}

func TestInstructionsTooLargeRefusedFilesStillImported(t *testing.T) {
	f := newFake(t)
	big := strings.Repeat("a", MaxInstructionBytes+1)
	out, err := runInstr(t, f, map[string]string{"CLAUDE.md": big, "x.txt": "x"}, "", true)
	if err == nil || !strings.Contains(err.Error(), "limit is 32768") {
		t.Fatalf("err=%v", err)
	}
	if f.instr != "" || putCount(f) != 0 {
		t.Errorf("instructions sent: %d", len(f.instr))
	}
	if string(f.files["x.txt"]) != "x" || len(f.files["CLAUDE.md"]) != len(big) {
		t.Errorf("file import did not run\n%s", out)
	}
	// Exactly at the limit is accepted.
	f2 := newFake(t)
	if _, err := runInstr(t, f2, map[string]string{"CLAUDE.md": big[:MaxInstructionBytes]}, "", true); err != nil || len(f2.instr) != MaxInstructionBytes {
		t.Errorf("at limit: err=%v len=%d", err, len(f2.instr))
	}
}

func TestInstructionsServerRefusesLength(t *testing.T) {
	f := newFake(t)
	f.instrMax = 3
	_, err := runInstr(t, f, map[string]string{"CLAUDE.md": "long text"}, "", true)
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 422 {
		t.Fatalf("err=%v", err)
	}
}

func TestInstructionsMissingPermissionNamesRole(t *testing.T) {
	for _, mode := range []string{"", InstrOverwrite} {
		f := newFake(t)
		f.instrDeny = true
		out, err := runInstr(t, f, map[string]string{"CLAUDE.md": "x", "a.txt": "a"}, mode, false)
		if err == nil || !strings.Contains(err.Error(), "Organization Manager") || !strings.Contains(err.Error(), "Projects: Patch") {
			t.Fatalf("mode %q: err=%v", mode, err)
		}
		if string(f.files["a.txt"]) != "a" {
			t.Errorf("files not imported\n%s", out)
		}
	}
}

func TestInstructionsDryRun(t *testing.T) {
	f := newFake(t)
	root := tree(t, map[string]string{"CLAUDE.md": "one", "AGENTS.md": "two"})
	o := opts(root)
	o.Dry = true
	var out bytes.Buffer
	if err := Run(context.Background(), o, f.api(true), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "instructions: would set from CLAUDE.md and AGENTS.md (") || len(f.reqs) != 0 {
		t.Errorf("reqs=%v\n%s", f.reqs, out.String())
	}
	o.Instructions = InstrSkip
	out.Reset()
	Run(context.Background(), o, f.api(true), &out)
	if !strings.Contains(out.String(), "instructions: skipped") {
		t.Errorf("skip not shown:\n%s", out.String())
	}
	big := tree(t, map[string]string{"CLAUDE.md": strings.Repeat("a", MaxInstructionBytes+1)})
	o = opts(big)
	o.Dry = true
	out.Reset()
	if err := Run(context.Background(), o, f.api(true), &out); err != nil || !strings.Contains(out.String(), "would be refused") {
		t.Errorf("err=%v\n%s", err, out.String())
	}
}

func TestInstructionsBlankAndOutsideSymlink(t *testing.T) {
	f := newFake(t)
	if _, err := runInstr(t, f, map[string]string{"CLAUDE.md": " \n"}, "", true); err != nil || putCount(f) != 0 {
		t.Errorf("blank: err=%v puts=%d", err, putCount(f))
	}
	root := tree(t, map[string]string{"a.txt": "a"})
	outside := filepath.Join(t.TempDir(), "secret.md")
	os.WriteFile(outside, []byte("outside"), 0o644)
	os.Symlink(outside, filepath.Join(root, "CLAUDE.md"))
	f2 := newFake(t)
	err := Run(context.Background(), opts(root), f2.api(true), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "outside the folder") || f2.instr != "" {
		t.Errorf("err=%v instr=%q", err, f2.instr)
	}
}

func TestInstructionsFlagValidated(t *testing.T) {
	var o, e bytes.Buffer
	err := run([]string{"-dir", t.TempDir(), "-dry-run", "-instructions=bogus"}, &o, &e)
	if err == nil || !strings.Contains(err.Error(), "-instructions must be") {
		t.Errorf("err=%v", err)
	}
}
