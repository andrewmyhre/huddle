package db

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The 365-day install-token maximum, the install allow-list and the
// per-scope target rules live in Go (MintTokenWith), not in the table, so a
// second insert path would bypass them (IMM-2838, from the IMM-2837 review).
// The install API (IMM-2840) and rotation (IMM-2842) must mint through
// MintTokenWith; this pins that no other non-test code calls the sqlc insert
// or writes the INSERT itself.
func TestEveryTokenInsertGoesThroughMintTokenWith(t *testing.T) {
	t.Parallel()
	root := ".."
	var callers []string
	count := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "ui", "sqlc", "migrations":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		count++
		src := string(b)
		if strings.Contains(src, ".CreateProjectToken(") || strings.Contains(strings.ToLower(src), "insert into project_tokens") {
			callers = append(callers, filepath.ToSlash(path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The control: the walk saw the tree, and the one legitimate caller.
	if count < 50 {
		t.Fatalf("the walk read only %d non-test Go files; it is not looking at the repo", count)
	}
	if len(callers) != 1 || callers[0] != "../db/project_tokens.go" {
		t.Errorf("project_tokens is inserted into from %v, want only ../db/project_tokens.go (MintTokenWith)", callers)
	}
	// And that one caller is MintTokenWith: its INSERT sits after the install
	// maximum is checked.
	b, err := os.ReadFile("project_tokens.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	max, ins := strings.Index(src, "ErrTokenExpiryTooFar\n\t\t}"), strings.Index(src, "q.CreateProjectToken(")
	if max < 0 || ins < 0 || max > ins {
		t.Errorf("the install maximum (%d) is not checked before the insert (%d)", max, ins)
	}
}
