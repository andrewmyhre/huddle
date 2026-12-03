package mcpauth

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The package must never log: a token, secret or code could ride along.
func TestPackageNeverLogs(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	bad := regexp.MustCompile(`"log"|slog\.(Info|Warn|Error|Debug|Log|Default|New)|fmt\.Print|fmt\.Fprint\(os\.Std|println\(`)
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		n++
		b, _ := os.ReadFile(f)
		if m := bad.FindString(string(b)); m != "" {
			t.Errorf("%s uses %s", f, m)
		}
	}
	if n < 5 {
		t.Fatalf("scanned only %d source files", n)
	}
}
