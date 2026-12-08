package huddle

import (
	"github.com/andrewmyhre/huddle/secretbox"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-3124: docs/install.md carries a values reference for each chart. This
// test fails when a key of a chart's values.yaml has no row there, so the
// reference cannot drift silently.

// valuePaths returns every dotted path of a values mapping to a leaf. A
// "resources" map is one entry (it is requests and limits of cpu and memory),
// and so is a list.
func valuePaths(prefix string, n *yaml.Node, out *[]string) {
	if n.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i].Value, n.Content[i+1]
		p := prefix + k
		if v.Kind == yaml.MappingNode && k != "resources" && len(v.Content) > 0 {
			valuePaths(p+".", v, out)
			continue
		}
		*out = append(*out, p)
	}
}

func chartValuePaths(t *testing.T, file string) []string {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(readFile(t, file)), &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	valuePaths("", doc.Content[0], &out)
	if len(out) == 0 {
		t.Fatalf("%s has no values", file)
	}
	return out
}

// referenceSection returns the part of the doc under the heading.
func referenceSection(t *testing.T, doc, heading string) string {
	t.Helper()
	i := strings.Index(doc, "\n### "+heading+"\n")
	if i < 0 {
		t.Fatalf("docs/install.md has no heading %q", heading)
	}
	rest := doc[i+1:]
	if j := strings.Index(rest[4:], "\n#"); j >= 0 {
		rest = rest[:j+4]
	}
	return rest
}

func missingFromReference(section string, paths []string) []string {
	var missing []string
	for _, p := range paths {
		if !strings.Contains(section, "| `"+p+"` |") {
			missing = append(missing, p)
		}
	}
	return missing
}

func TestInstallDocsListEveryChartValue(t *testing.T) {
	doc, err := os.ReadFile("docs/install.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ heading, values string }{
		{"Values reference: huddle-platform", "charts/huddle-platform/values.yaml"},
		{"Values reference: huddle", "charts/huddle/values.yaml"},
	} {
		sec := referenceSection(t, string(doc), c.heading)
		if m := missingFromReference(sec, chartValuePaths(t, c.values)); len(m) > 0 {
			t.Errorf("docs/install.md, %q, has no table row for %s keys: %s", c.heading, c.values, strings.Join(m, ", "))
		}
	}
}

// TestInstallDocsReferenceCheckFires proves the check can fail: a key the
// section does not list is reported, and a listed one is not.
func TestInstallDocsReferenceCheckFires(t *testing.T) {
	got := missingFromReference("| `a.b` | x | y |\n", []string{"a.b", "a.c"})
	if len(got) != 1 || got[0] != "a.c" {
		t.Fatalf("want [a.c], got %v", got)
	}
}

// TestInstallDocsCredentialsKeyCommandMakesAValidKey runs the documented
// command for the credentials key and feeds its output to secretbox.FromBase64,
// the parser the api uses. The first draft documented `rand -hex 16`, which is
// 24 bytes once decoded, and the api refused to start.
func TestInstallDocsCredentialsKeyCommandMakesAValidKey(t *testing.T) {
	doc := readFile(t, "docs/install.md")
	m := regexp.MustCompile(`create secret generic huddle-go-credentials-key \\\n\s+--from-literal=key="\$\((openssl rand [^)]*)\)"`).FindStringSubmatch(doc)
	if m == nil {
		t.Fatal("docs/install.md has no credentials key command in the expected shape")
	}
	args := strings.Fields(m[1])[1:]
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Fatal("openssl is needed to run the documented command: ", err)
	}
	out, err := exec.Command("openssl", args...).Output()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secretbox.FromBase64(strings.TrimSpace(string(out))); err != nil {
		t.Fatalf("the documented command %q gives a key the api rejects: %v", m[1], err)
	}
}
