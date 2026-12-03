package server

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// The migration that seeds the install tier holds exactly browseSafeRules,
// and each one is storable and matches its verb, not an unsafe one.
func TestBrowseInstallRulesMigrationMatchesTheList(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../db/migrations/000072_browse_install_rules.sql")
	if err != nil {
		t.Fatal(err)
	}
	var seeded []string
	for _, m := range regexp.MustCompile(`'Bash', '([^']+)', 'system'\)`).FindAllStringSubmatch(string(b), -1) {
		seeded = append(seeded, m[1])
	}
	if !slices.Equal(seeded, browseSafeRules) {
		t.Fatalf("migration seeds %v, browseSafeRules is %v", seeded, browseSafeRules)
	}
	for _, r := range browseSafeRules {
		if err := validateAlwaysAllow("Bash", r); err != nil {
			t.Errorf("%q is not storable: %v", r, err)
		}
	}
	rules := bashRules(browseSafeRules)
	for _, c := range []struct {
		cmd string
		ok  bool
	}{
		{"/opt/huddle-browser/browse go 3", true},
		{"/opt/huddle-browser/browse snapshot", true},
		{"/opt/huddle-browser/browse go 3 && rm -rf x", false},
		{"/opt/huddle-browser/browse press 3", false},
		{"/opt/huddle-browser/browse fill 3 x", false},
		{"/opt/huddle-browser/browse select 3 x", false},
		{"browse go 3", false},
		{"~/.local/bin/browse go 3", false},
		{"/opt/huddle-browser/../../tmp/browse go 3", false},
		{"/opt/huddle-browser/browsex go 3", false},
	} {
		if _, ok := bashAllowedByRules(rules, c.cmd, t.TempDir(), t.TempDir()); ok != c.ok {
			t.Errorf("%q allowed = %v, want %v", c.cmd, ok, c.ok)
		}
	}
}

// A command word with slashes is a valid rule and matches literally.
func TestAbsolutePathRuleMatchesLiterally(t *testing.T) {
	t.Parallel()
	rule := storedRule{Tool: "Bash", Content: "/opt/huddle-browser/browse go:*"}
	if validateAlwaysAllow(rule.Tool, rule.Content) != nil {
		t.Fatal("an absolute-path rule is refused")
	}
	for cmd, want := range map[string]bool{
		"/opt/huddle-browser/browse go 3":           true,
		"browse go 3":                               false,
		"~/.local/bin/browse go 3":                  false,
		"/opt/huddle-browser/../../tmp/browse go 3": false,
		"/opt/huddle-browser/browsex go 3":          false,
		"/opt/huddle-browser/browse go 3; y":        false,
	} {
		if _, ok := bashAllowedByRules([]storedRule{rule}, cmd, t.TempDir(), t.TempDir()); ok != want {
			t.Errorf("%q allowed = %v, want %v", cmd, ok, want)
		}
	}
}
